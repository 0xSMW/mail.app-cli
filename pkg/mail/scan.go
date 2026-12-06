package mail

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ScanRequest names every mailbox explicitly. A scan always reads live state;
// its observations are sequential, not an atomic snapshot of Mail.app.
type ScanRequest struct {
	Scopes         []SearchMailbox
	Query          string
	Since          string
	Limit          int // candidates per mailbox and page; zero means unlimited without an exact recipient filter
	Unread         bool
	Flagged        bool
	Recipient      string
	WithRecipients bool
	// Cursor is a NextCursor from an earlier page of the same request.
	Cursor            string
	Checkpoint        string // durable private traversal state; incompatible with Cursor
	RestartCheckpoint bool
}

type ScanMessage struct {
	Message
	Mailboxes []string `json:"mailboxes"`
}

// Message has its own marshaler; explicitly merge membership so embedding it
// does not silently drop the scan-only field.
func (m ScanMessage) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(m.Message)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	fields["mailboxes"], err = json.Marshal(m.Mailboxes)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}

// ScanCoverage reports one requested mailbox. Remaining counts candidate
// messages still pending traversal; Exhausted means the traversal reached the
// end of the mailbox. With a recipient filter, RecipientUnknown counts all
// unresolved observations so far. Inspected and UnknownRecipientIDs describe
// this page in a cursor scan and the whole traversal in a checkpoint scan.
type ScanCoverage struct {
	SearchMailbox
	Count               int      `json:"count"`
	Inspected           int      `json:"inspected,omitempty"`
	RecipientUnknown    int      `json:"recipientUnknown,omitempty"`
	UnknownRecipientIDs []string `json:"unknownRecipientIDs,omitempty"`
	Truncated           bool     `json:"truncated"`
	Exhausted           bool     `json:"exhausted"`
	Remaining           int      `json:"remaining"`
	Error               string   `json:"error,omitempty"`
	Errors              []string `json:"errors,omitempty"` // checkpoint-only cumulative failed-page observations
}

// RecipientCoverage describes fields inspected on returned messages, separately
// from mailbox traversal completeness and pagination.
type RecipientCoverage struct {
	Inspected   int  `json:"inspected"`
	Unavailable int  `json:"unavailable"`
	Complete    bool `json:"complete"`
}

func updateScanRecipientCoverage(result *ScanResult, requested bool) {
	if !requested {
		return
	}
	coverage := &RecipientCoverage{Inspected: len(result.Messages), Complete: true}
	for _, message := range result.Messages {
		if !message.RecipientStatus.complete() {
			coverage.Unavailable++
			coverage.Complete = false
		}
	}
	result.RecipientCoverage = coverage
}

type ScanResult struct {
	RecipientCoverage *RecipientCoverage `json:"recipientCoverage,omitempty"`
	Messages          []ScanMessage      `json:"messages"`
	Coverage          []ScanCoverage     `json:"coverage"`
	Complete          bool               `json:"complete"`
	// NextCursor continues every mailbox that is not yet exhausted. It is
	// empty once the traversal has covered every requested mailbox.
	NextCursor string                    `json:"nextCursor,omitempty"`
	StartedAt  string                    `json:"startedAt"`
	EndedAt    string                    `json:"endedAt"`
	Checkpoint *ScanCheckpointProvenance `json:"checkpoint,omitempty"`
}

// ScanPosition is the last message a traversal returned from one mailbox.
type ScanPosition struct {
	ReceivedUnix int64 `json:"receivedUnix"`
	ID           int64 `json:"id"`
}

type scanPage struct {
	Messages  []Message
	Remaining int
	Last      *ScanPosition

	positions         []ScanPosition // raw index positions, in Messages order
	recipientFailures map[string]error
}

type scanCursorScope struct {
	Account          string        `json:"account"`
	Mailbox          string        `json:"mailbox"`
	Done             bool          `json:"done,omitempty"`
	After            *ScanPosition `json:"after,omitempty"`
	RecipientUnknown int           `json:"recipientUnknown,omitempty"`
}

type scanCursor struct {
	Version int               `json:"v"`
	Request string            `json:"request"`
	Scopes  []scanCursorScope `json:"scopes"`
}

// ErrInvalidScanCursor reports a cursor that is unreadable or that belongs
// to a different scan request.
var ErrInvalidScanCursor = errors.New("invalid scan cursor")

const scanCursorVersion = 1
const scanRecipientCursorVersion = 2

func uniqueScanScopes(scopes []SearchMailbox) []SearchMailbox {
	seen := map[SearchMailbox]bool{}
	unique := make([]SearchMailbox, 0, len(scopes))
	for _, scope := range scopes {
		if !seen[scope] {
			seen[scope] = true
			unique = append(unique, scope)
		}
	}
	return unique
}

// scanRequestFingerprint binds a cursor to the filters it was issued for.
// The page size is left out so a caller may change --limit between pages.
func scanRequestFingerprint(req ScanRequest, scopes []SearchMailbox) string {
	data, _ := json.Marshal(struct {
		Scopes         []SearchMailbox
		Query          []string
		Since          string
		Unread         bool
		WithRecipients bool   `json:",omitempty"`
		Recipient      string `json:",omitempty"`
		Flagged        bool   `json:",omitempty"`
	}{scopes, searchTerms(req.Query), strings.TrimSpace(req.Since), req.Unread, req.WithRecipients, req.Recipient, req.Flagged})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func encodeScanCursor(cursor scanCursor) string {
	data, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeScanCursor(value string, req ScanRequest, scopes []SearchMailbox) (scanCursor, error) {
	fresh := scanCursor{Version: scanCursorVersion, Request: scanRequestFingerprint(req, scopes), Scopes: make([]scanCursorScope, len(scopes))}
	for i, scope := range scopes {
		fresh.Scopes[i] = scanCursorScope{Account: scope.Account, Mailbox: scope.Mailbox}
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return fresh, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return scanCursor{}, fmt.Errorf("%w: not a cursor returned by scan", ErrInvalidScanCursor)
	}
	var cursor scanCursor
	if err := json.Unmarshal(data, &cursor); err != nil ||
		cursor.Version != scanCursorVersion && (req.Recipient == "" || cursor.Version != scanRecipientCursorVersion) {
		return scanCursor{}, fmt.Errorf("%w: not a cursor returned by this version of scan", ErrInvalidScanCursor)
	}
	if cursor.Request != fresh.Request || len(cursor.Scopes) != len(scopes) {
		return scanCursor{}, fmt.Errorf("%w: it was issued for different mailboxes or filters; repeat the original scan arguments", ErrInvalidScanCursor)
	}
	for i, scope := range scopes {
		s := cursor.Scopes[i]
		if s.Account != scope.Account || s.Mailbox != scope.Mailbox {
			return scanCursor{}, fmt.Errorf("%w: it was issued for different mailboxes or filters; repeat the original scan arguments", ErrInvalidScanCursor)
		}
		if s.Done && s.After != nil || s.After != nil && s.After.ID <= 0 ||
			s.RecipientUnknown < 0 || cursor.Version == scanCursorVersion && s.RecipientUnknown > 0 {
			return scanCursor{}, fmt.Errorf("%w: invalid mailbox traversal state", ErrInvalidScanCursor)
		}
	}
	return cursor, nil
}

func validatedScanRequest(req ScanRequest) (ScanRequest, error) {
	recipient, err := NormalizeRecipientFilter(req.Recipient)
	if err != nil {
		return req, err
	}
	req.Recipient = recipient
	if recipient != "" {
		req.WithRecipients = true
	}
	if len(req.Scopes) == 0 || req.Limit < 0 || req.Limit == int(^uint(0)>>1) {
		return req, fmt.Errorf("scan needs explicit mailboxes and a non-negative limit")
	}
	if req.Recipient != "" && req.Limit == 0 {
		return req, fmt.Errorf("--recipient requires a positive scan --limit")
	}
	if _, _, err := parseSinceUnix(req.Since); err != nil {
		return req, err
	}
	if strings.TrimSpace(req.Query) != "" && len(searchTerms(req.Query)) == 0 {
		return req, fmt.Errorf("query must contain a searchable term")
	}
	for _, scope := range req.Scopes {
		if strings.TrimSpace(scope.Account) == "" || strings.TrimSpace(scope.Mailbox) == "" {
			return req, fmt.Errorf("scan scopes need both account and mailbox")
		}
	}
	return req, validateCheckpointOptions(req)
}

func ValidateScanRequest(req ScanRequest) error {
	_, err := validatedScanRequest(req)
	return err
}

func (c *Client) ScanMessages(req ScanRequest) (ScanResult, error) {
	req, err := validatedScanRequest(req)
	if err != nil {
		return ScanResult{}, err
	}
	client := c
	if req.Recipient != "" {
		client = c.withRecipientQueryPhysicalScopes(nil)
	}
	return scanValidatedMessages(req, func(scope SearchMailbox, limit int, after *ScanPosition) (scanPage, error) {
		if err := client.Done(); err != nil {
			return scanPage{}, err
		}
		// Legacy JXA list/search fallbacks can skip inaccessible messages or
		// cap the mailbox enumeration. They cannot prove complete coverage.
		mbox, ok, err := client.resolveIndexMailbox(scope.Account, scope.Mailbox)
		if err != nil {
			return scanPage{}, err
		}
		if !ok {
			return scanPage{}, fmt.Errorf("mailbox unavailable in Envelope Index: %s/%s; check mailbox name and Full Disk Access", scope.Account, scope.Mailbox)
		}
		page, err := client.scanMessagesFromIndex(scope.Account, mbox, req, limit, after)
		if err != nil {
			return scanPage{}, err
		}
		if req.WithRecipients {
			page.Messages, page.recipientFailures = client.enrichMessagesWithRecipientFailures(scope.Account, scope.Mailbox, page.Messages, req.Recipient)
		}
		if recipientQueryPhysicalMailbox(client.Context(), scope.Account, scope.Mailbox) {
			if _, _, err := client.resolveIndexMailbox(scope.Account, scope.Mailbox); err != nil {
				return scanPage{}, err
			}
		}
		return page, nil
	})
}

func scanMessages(req ScanRequest, read func(SearchMailbox, int, *ScanPosition) (scanPage, error)) (ScanResult, error) {
	req, err := validatedScanRequest(req)
	if err != nil {
		return ScanResult{}, err
	}
	return scanValidatedMessages(req, read)
}

func scanValidatedMessages(req ScanRequest, read func(SearchMailbox, int, *ScanPosition) (scanPage, error)) (ScanResult, error) {
	if req.Checkpoint != "" {
		return scanCheckpointMessages(req, read)
	}
	return scanPageMessages(req, read)
}

func scanPageMessages(req ScanRequest, read func(SearchMailbox, int, *ScanPosition) (scanPage, error)) (ScanResult, error) {
	scopes := uniqueScanScopes(req.Scopes)
	cursor, err := decodeScanCursor(req.Cursor, req, scopes)
	if err != nil {
		return ScanResult{}, err
	}
	result := ScanResult{Messages: []ScanMessage{}, Coverage: []ScanCoverage{}, Complete: true, StartedAt: time.Now().Format(time.RFC3339Nano)}
	seenMessages := map[string]int{}
	unfinished := false
	for i, scope := range scopes {
		state := &cursor.Scopes[i]
		coverage := ScanCoverage{SearchMailbox: scope, Exhausted: state.Done}
		var messages []Message
		if !state.Done {
			page, err := read(scope, req.Limit, state.After)
			messages = advanceScanPage(page, err, req.Recipient, state, &coverage)
		}
		coverage.RecipientUnknown = state.RecipientUnknown
		if coverage.RecipientUnknown > 0 {
			// Older readers would ignore the count and claim complete coverage.
			cursor.Version = scanRecipientCursorVersion
		}
		unfinished = unfinished || !state.Done
		result.Complete = result.Complete && state.Done && coverage.RecipientUnknown == 0
		result.Coverage = append(result.Coverage, coverage)
		for _, message := range messages {
			key := scope.Account + "\x00" + message.ID
			if index, found := seenMessages[key]; found {
				result.Messages[index].Mailboxes = append(result.Messages[index].Mailboxes, scope.Mailbox)
				if req.WithRecipients {
					mergeRecipientEvidence(&result.Messages[index].Message, message)
				}
			} else {
				message.Account, message.Mailbox = scope.Account, scope.Mailbox
				seenMessages[key] = len(result.Messages)
				result.Messages = append(result.Messages, ScanMessage{Message: message, Mailboxes: []string{scope.Mailbox}})
			}
		}
	}
	if unfinished {
		result.NextCursor = encodeScanCursor(cursor)
	}
	sort.SliceStable(result.Messages, func(i, j int) bool { return result.Messages[i].DateReceived > result.Messages[j].DateReceived })
	result.EndedAt = time.Now().Format(time.RFC3339Nano)
	updateScanRecipientCoverage(&result, req.WithRecipients)
	return result, nil
}

func advanceScanPage(page scanPage, readErr error, recipient string, state *scanCursorScope, coverage *ScanCoverage) []Message {
	if readErr != nil {
		coverage.Error = readErr.Error()
		return nil
	}
	if page.Remaining < 0 || page.Remaining > 0 && !scanPositionAdvances(state.After, page.Last) {
		coverage.Error = "mailbox candidate traversal did not advance"
		return nil
	}
	messages := page.Messages
	if recipient != "" {
		messages = filterScanRecipientPage(page, recipient, state, coverage)
	} else {
		coverage.Remaining = page.Remaining
		state.After = page.Last
	}
	coverage.Count = len(messages)
	coverage.Exhausted = coverage.Remaining == 0
	coverage.Truncated = !coverage.Exhausted && coverage.Error == ""
	if coverage.Exhausted {
		state.Done, state.After = true, nil
	}
	return messages
}

func scanPositionAdvances(after, last *ScanPosition) bool {
	return last != nil && last.ID > 0 && (after == nil ||
		last.ReceivedUnix < after.ReceivedUnix || last.ReceivedUnix == after.ReceivedUnix && last.ID < after.ID)
}

func filterScanRecipientPage(page scanPage, recipient string, state *scanCursorScope, coverage *ScanCoverage) []Message {
	var matches []Message
	var unknown []string
	inspected := len(page.Messages)
	last := page.Last
	for i, message := range page.Messages {
		matched, known := MatchRecipient(message, recipient)
		if matched {
			matches = append(matches, message)
		}
		if known {
			continue
		}
		if err := page.recipientFailures[message.ID]; err != nil {
			// Commit only the prefix that can be accounted for. The first
			// interrupted candidate and every older row stay pending.
			coverage.Error = fmt.Sprintf("recipient lookup interrupted at candidate %s: %v; retry the remaining candidates", message.ID, err)
			last = nil
			inspected = i
			if i > 0 && len(page.positions) == len(page.Messages) && scanPositionAdvances(state.After, &page.positions[i-1]) {
				last = &page.positions[i-1]
			} else {
				inspected, matches, unknown = 0, nil, nil
			}
			break
		}
		unknown = append(unknown, message.ID)
	}
	if last != nil {
		state.After = last
	}
	coverage.Inspected = inspected
	coverage.Remaining = page.Remaining + len(page.Messages) - inspected
	coverage.UnknownRecipientIDs = unknown
	state.RecipientUnknown += len(unknown)
	return matches
}
