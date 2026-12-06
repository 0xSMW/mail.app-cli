package mail

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var ErrInvalidScanCheckpoint = errors.New("invalid scan checkpoint")

const maxScanCheckpointBytes = 64 << 20
const scanCheckpointLockSuffix = ".lck"
const scanCheckpointVersion = 3

type ScanCheckpointProvenance struct {
	Path                 string `json:"path"`
	Resumed              bool   `json:"resumed"`
	Pages                int    `json:"pages"`
	ObservationStartedAt string `json:"observationStartedAt"`
	ObservationEndedAt   string `json:"observationEndedAt"`
	PageStartedAt        string `json:"pageStartedAt"`
	PageEndedAt          string `json:"pageEndedAt"`
}

type checkpointRequest struct {
	Scopes         []SearchMailbox `json:"scopes"`
	Query          string          `json:"query"`
	Since          string          `json:"since"`
	Unread         bool            `json:"unread"`
	WithRecipients bool            `json:"withRecipients,omitempty"`
	Recipient      string          `json:"recipient,omitempty"`
	Flagged        bool            `json:"flagged,omitempty"`
}
type scanCheckpoint struct {
	Checksum    string            `json:"checksum"`
	Version     int               `json:"version"`
	Request     checkpointRequest `json:"request"`
	Fingerprint string            `json:"fingerprint"`
	Result      ScanResult        `json:"result"`
}

func checkpointIdentity(req ScanRequest) checkpointRequest {
	return checkpointRequest{req.Scopes, req.Query, req.Since, req.Unread, req.WithRecipients, req.Recipient, req.Flagged}
}
func checkpointFingerprint(req checkpointRequest) string {
	data, _ := json.Marshal(req)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func checkpointError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidScanCheckpoint, fmt.Sprintf(format, args...))
}

func validateCheckpointOptions(req ScanRequest) error {
	if req.RestartCheckpoint && req.Checkpoint == "" {
		return checkpointError("--restart-checkpoint requires --checkpoint")
	}
	if req.Checkpoint == "" {
		return nil
	}
	if req.Cursor != "" {
		return checkpointError("--cursor cannot be combined with --checkpoint")
	}
	path, err := filepath.Abs(req.Checkpoint)
	if err != nil {
		return checkpointError("resolve path: %v", err)
	}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return checkpointError("file must be a regular private file (0600)")
		}
		if info.Size() > maxScanCheckpointBytes {
			return checkpointError("file exceeds size limit")
		}
	} else if !os.IsNotExist(err) {
		return checkpointError("inspect file: %v", err)
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil || !parent.IsDir() {
		return checkpointError("parent directory must exist")
	}
	return nil
}
func loadScanCheckpoint(path string, req ScanRequest) (scanCheckpoint, bool, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return scanCheckpoint{}, false, nil
	}
	if err != nil {
		return scanCheckpoint{}, false, checkpointError("read file: %v", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxScanCheckpointBytes+1))
	if err != nil || len(data) > maxScanCheckpointBytes {
		return scanCheckpoint{}, false, checkpointError("read failed or size limit exceeded")
	}
	var state scanCheckpoint
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return state, false, checkpointError("corrupt file: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return state, false, checkpointError("trailing data")
	}
	if state.Version < 1 || state.Version > scanCheckpointVersion ||
		state.Fingerprint != checkpointFingerprint(state.Request) || state.Fingerprint != checkpointFingerprint(checkpointIdentity(req)) {
		return state, false, checkpointError("different scopes or filters, or unsupported/corrupt state; use original flags or --restart-checkpoint")
	}
	if state.Checksum != checkpointChecksum(state) {
		return state, false, checkpointError("checkpoint integrity check failed")
	}
	// Version 1 predates the recipient and flagged filters. Version 2 may
	// have counted the same recipient candidates on several failed pages.
	if state.Version == 1 && (req.WithRecipients || req.Recipient != "" || req.Flagged || state.Result.RecipientCoverage != nil) {
		return state, false, checkpointError("version 1 does not support recipient or flagged options")
	}
	if state.Version == 2 && req.Recipient != "" {
		for _, coverage := range state.Result.Coverage {
			if coverage.RecipientUnknown > 0 || slices.ContainsFunc(coverage.Errors, func(err string) bool {
				return strings.HasPrefix(err, "recipient match unavailable for ")
			}) {
				return state, false, checkpointError("legacy recipient retries may have counted candidates more than once; use --restart-checkpoint")
			}
		}
	}
	if err := validateCheckpointState(state, req); err != nil {
		return state, false, err
	}
	if state.Result.NextCursor == "" {
		return state, false, checkpointError("traversal already exhausted; use --restart-checkpoint for a fresh scan")
	}
	return state, true, nil
}
func checkpointChecksum(state scanCheckpoint) string {
	state.Checksum = ""
	data, _ := json.Marshal(state)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateCheckpointState(state scanCheckpoint, req ScanRequest) error {
	r := state.Result
	scopes := uniqueScanScopes(req.Scopes)
	if r.Checkpoint == nil || r.Checkpoint.Pages < 1 || len(r.Coverage) != len(scopes) || r.StartedAt != r.Checkpoint.ObservationStartedAt || r.EndedAt != r.Checkpoint.ObservationEndedAt {
		return checkpointError("missing or inconsistent traversal state")
	}
	for _, stamp := range []string{r.StartedAt, r.EndedAt, r.Checkpoint.PageStartedAt, r.Checkpoint.PageEndedAt} {
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
			return checkpointError("invalid observation timestamp")
		}
	}
	var cursor scanCursor
	if r.NextCursor != "" {
		var err error
		cursor, err = decodeScanCursor(r.NextCursor, req, scopes)
		if err != nil {
			return checkpointError("cursor mismatch: %v", err)
		}
	}
	allowed := map[string]map[string]bool{}
	exhausted, complete := true, true
	for i, scope := range scopes {
		c := r.Coverage[i]
		if c.SearchMailbox != scope || c.Count < 0 || c.Remaining < 0 || c.Inspected < 0 ||
			c.Exhausted && (c.Remaining != 0 || c.Error != "" || c.Truncated) {
			return checkpointError("invalid coverage")
		}
		if req.Recipient != "" {
			if c.RecipientUnknown < len(c.UnknownRecipientIDs) || (c.RecipientUnknown == 0) != (len(c.UnknownRecipientIDs) == 0) ||
				!validUnknownRecipientIDs(c.UnknownRecipientIDs) || c.Inspected-c.Count < c.RecipientUnknown {
				return checkpointError("invalid recipient coverage")
			}
		} else if c.Inspected != 0 || c.RecipientUnknown != 0 || len(c.UnknownRecipientIDs) > 0 {
			return checkpointError("unexpected recipient filter coverage")
		}
		if r.NextCursor != "" {
			s := cursor.Scopes[i]
			if s.Done != c.Exhausted || c.Truncated && s.After == nil || s.RecipientUnknown != c.RecipientUnknown {
				return checkpointError("cursor and coverage disagree")
			}
		}
		exhausted = exhausted && c.Exhausted
		complete = complete && c.Exhausted && c.RecipientUnknown == 0
		if allowed[scope.Account] == nil {
			allowed[scope.Account] = map[string]bool{}
		}
		allowed[scope.Account][scope.Mailbox] = true
	}
	if exhausted != (r.NextCursor == "") || r.Complete != complete {
		return checkpointError("invalid traversal completion")
	}
	seen := map[string]bool{}
	for _, m := range r.Messages {
		key := m.Account + "\x00" + m.ID
		if m.ID == "" || seen[key] || len(m.Mailboxes) == 0 || !allowed[m.Account][m.Mailbox] {
			return checkpointError("invalid message identity")
		}
		seen[key] = true
		memberships := map[string]bool{}
		for _, box := range m.Mailboxes {
			if !allowed[m.Account][box] || memberships[box] {
				return checkpointError("invalid membership")
			}
			memberships[box] = true
		}
	}
	return nil
}

func validUnknownRecipientIDs(ids []string) bool {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != id || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func mergeUnknownRecipientIDs(previous, current []string) []string {
	if len(current) == 0 {
		return previous
	}
	seen := make(map[string]bool, len(previous)+len(current))
	ids := make([]string, 0, len(previous)+len(current))
	for _, batch := range [][]string{previous, current} {
		for _, id := range batch {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func saveScanCheckpoint(path string, state scanCheckpoint) error {
	state.Checksum = checkpointChecksum(state)
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(data) > maxScanCheckpointBytes {
		return checkpointError("cumulative state exceeds size limit")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".mail-scan-checkpoint-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	defer os.Remove(temp)
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(temp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// The lock covers loading, observation, and replacement: atomic rename alone
// cannot prevent an older resume from overwriting a newer completed traversal.
// Keep the locked directory in place. A checkpoint file cannot replace it,
// even if another writer tries to save to the same path.
func lockScanCheckpoint(path string) (func(), error) {
	lockPath := path + scanCheckpointLockSuffix
	if err := os.Mkdir(lockPath, 0700); err != nil && !os.IsExist(err) {
		return nil, checkpointError("create lock directory: %v", err)
	}
	f, err := os.OpenFile(lockPath, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, checkpointError("open lock directory: %v", err)
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		f.Close()
		return nil, checkpointError("lock must be a private directory (0700)")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, checkpointError("checkpoint is already in use: %v", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

func scanCheckpointMessages(req ScanRequest, read func(SearchMailbox, int, *ScanPosition) (scanPage, error)) (ScanResult, error) {
	path, _ := filepath.Abs(req.Checkpoint)
	release, err := lockScanCheckpoint(path)
	if err != nil {
		return ScanResult{}, err
	}
	defer release()
	identity := checkpointIdentity(req)
	state := scanCheckpoint{Version: scanCheckpointVersion, Request: identity, Fingerprint: checkpointFingerprint(identity)}
	resumed := false
	if !req.RestartCheckpoint {
		old, found, err := loadScanCheckpoint(path, req)
		if err != nil {
			return ScanResult{}, err
		}
		if found {
			state.Result = old.Result
			resumed = true
		}
	}
	pageReq := req
	pageReq.Checkpoint = ""
	pageReq.RestartCheckpoint = false
	if resumed {
		pageReq.Cursor = state.Result.NextCursor
	}
	page, err := scanPageMessages(pageReq, read)
	if err != nil {
		return ScanResult{}, err
	}
	result := page
	for i := range result.Coverage {
		if result.Coverage[i].Error != "" {
			result.Coverage[i].Errors = []string{result.Coverage[i].Error}
		}
	}
	result.Checkpoint = &ScanCheckpointProvenance{Path: path, Resumed: resumed, Pages: 1, ObservationStartedAt: page.StartedAt, ObservationEndedAt: page.EndedAt, PageStartedAt: page.StartedAt, PageEndedAt: page.EndedAt}
	if resumed {
		old := state.Result
		result.StartedAt = old.StartedAt
		result.Checkpoint.ObservationStartedAt = old.StartedAt
		result.Checkpoint.Pages = old.Checkpoint.Pages + 1
		for i := range result.Coverage {
			coverage, previous := &result.Coverage[i], old.Coverage[i]
			if req.Recipient == "" {
				coverage.Count += previous.Count
			} else {
				coverage.UnknownRecipientIDs = mergeUnknownRecipientIDs(previous.UnknownRecipientIDs, coverage.UnknownRecipientIDs)
			}
			coverage.Inspected += previous.Inspected
			coverage.Errors = append(append([]string{}, previous.Errors...), coverage.Errors...)
		}
		result.Messages = append([]ScanMessage{}, old.Messages...)
		indices := map[string]int{}
		for i, m := range result.Messages {
			indices[m.Account+"\x00"+m.ID] = i
		}
		for _, m := range page.Messages {
			key := m.Account + "\x00" + m.ID
			if i, ok := indices[key]; ok {
				if req.WithRecipients {
					mergeRecipientEvidence(&result.Messages[i].Message, m.Message)
				}
				for _, box := range m.Mailboxes {
					if !slices.Contains(result.Messages[i].Mailboxes, box) {
						result.Messages[i].Mailboxes = append(result.Messages[i].Mailboxes, box)
					}
				}
			} else {
				indices[key] = len(result.Messages)
				result.Messages = append(result.Messages, m)
			}
		}
		sort.SliceStable(result.Messages, func(i, j int) bool { return result.Messages[i].DateReceived > result.Messages[j].DateReceived })
	}
	if req.Recipient != "" {
		// Retried pages can return already-confirmed matches. Count each
		// accumulated identity once per mailbox membership.
		for i := range result.Coverage {
			coverage := &result.Coverage[i]
			coverage.Count = 0
			for _, message := range result.Messages {
				if message.Account == coverage.Account && slices.Contains(message.Mailboxes, coverage.Mailbox) {
					coverage.Count++
				}
			}
		}
	}
	updateScanRecipientCoverage(&result, req.WithRecipients)
	state.Result = result
	if err := validateCheckpointState(state, req); err != nil {
		return ScanResult{}, err
	}
	if err := saveScanCheckpoint(path, state); err != nil {
		return ScanResult{}, fmt.Errorf("persist scan checkpoint: %w", err)
	}
	return result, nil
}
