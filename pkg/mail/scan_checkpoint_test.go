package mail

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanCheckpointResumeMembershipFailureAndLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scan.json")
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}, {"Work", "Archive"}}, Limit: 1, Checkpoint: path, Query: "receipt"}
	first, err := scanMessages(req, func(scope SearchMailbox, limit int, after *ScanPosition) (scanPage, error) {
		if scope.Mailbox == "Archive" {
			return scanPage{}, errors.New("deadline")
		}
		return scanPage{Messages: []Message{{ID: "2", Subject: "kept"}}, Remaining: 1, Last: &ScanPosition{ReceivedUnix: 100, ID: 2}}, nil
	})
	if err != nil || first.Complete || first.Checkpoint.Resumed || len(first.Messages) != 1 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	// Only the file crosses the reconstruction boundary; no in-memory result or cursor is reused.
	req.Limit = 50
	second, err := scanMessages(req, func(scope SearchMailbox, limit int, after *ScanPosition) (scanPage, error) {
		if limit != 50 {
			t.Fatalf("limit=%d", limit)
		}
		if scope.Mailbox == "INBOX" {
			if after == nil || after.ID != 2 {
				t.Fatalf("after=%+v", after)
			}
			return scanPage{Messages: []Message{{ID: "1"}}}, nil
		}
		if after != nil {
			t.Fatalf("failed scope skipped: %+v", after)
		}
		return scanPage{Messages: []Message{{ID: "2"}}}, nil
	})
	if err != nil || !second.Complete || !second.Checkpoint.Resumed || second.Checkpoint.Pages != 2 || len(second.Messages) != 2 || len(second.Messages[0].Mailboxes) != 2 || second.Messages[0].Subject != "kept" || second.Coverage[0].Count != 2 || second.Coverage[1].Count != 1 || len(second.Coverage[1].Errors) != 1 || second.Coverage[1].Error != "" {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	if second.StartedAt != first.StartedAt || second.Checkpoint.PageStartedAt == first.StartedAt {
		t.Fatalf("observation bounds=%+v", second.Checkpoint)
	}
	called := false
	if _, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { called = true; return scanPage{}, nil }); !errors.Is(err, ErrInvalidScanCheckpoint) || called {
		t.Fatalf("completed checkpoint read again: %v called=%v", err, called)
	}
	req.RestartCheckpoint = true
	fresh, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { return scanPage{}, nil })
	if err != nil || fresh.Checkpoint.Pages != 1 || fresh.Checkpoint.Resumed {
		t.Fatalf("restart=%+v err=%v", fresh, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("permissions=%v err=%v", info, err)
	}
}

func TestScanCheckpointRejectsChangedRequestBeforeRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scan.json")
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Limit: 1, Checkpoint: path}
	_, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { return scanPage{}, errors.New("timeout") })
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ScanRequest){func(r *ScanRequest) { r.Query = "new" }, func(r *ScanRequest) { r.Unread = true }, func(r *ScanRequest) { r.Since = "2026-01-01" }, func(r *ScanRequest) { r.Scopes = []SearchMailbox{{"Work", "Archive"}} }, func(r *ScanRequest) { r.Cursor = "anything" }} {
		changed := req
		change(&changed)
		called := false
		_, err := scanMessages(changed, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { called = true; return scanPage{}, nil })
		if !errors.Is(err, ErrInvalidScanCheckpoint) || called {
			t.Fatalf("changed=%+v err=%v called=%v", changed, err, called)
		}
	}
}

func TestScanCheckpointRejectsCorruptionAndUnsafePaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scan.json")
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Checkpoint: path}
	read := func(SearchMailbox, int, *ScanPosition) (scanPage, error) { return scanPage{}, errors.New("timeout") }
	if _, err := scanMessages(req, read); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(path)
	var state scanCheckpoint
	if err := json.Unmarshal(original, &state); err != nil {
		t.Fatal(err)
	}
	state.Result.NextCursor = "garbage"
	bad, _ := json.Marshal(state)
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := scanMessages(req, read); !errors.Is(err, ErrInvalidScanCheckpoint) {
		t.Fatalf("corrupt cursor=%v", err)
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanMessages(req, read); !errors.Is(err, ErrInvalidScanCheckpoint) {
		t.Fatalf("public file=%v", err)
	}
	req.Checkpoint = t.TempDir()
	if _, err := scanMessages(req, read); !errors.Is(err, ErrInvalidScanCheckpoint) {
		t.Fatalf("directory=%v", err)
	}
	req.Checkpoint = filepath.Join(t.TempDir(), "missing", "scan.json")
	if _, err := scanMessages(req, read); !errors.Is(err, ErrInvalidScanCheckpoint) {
		t.Fatalf("missing parent=%v", err)
	}
}

func TestScanCheckpointFailedWritePreservesOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scan.json")
	original := []byte("previous checkpoint")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	state := scanCheckpoint{Result: ScanResult{Messages: []ScanMessage{{Message: Message{ID: "1", Content: strings.Repeat("x", maxScanCheckpointBytes)}}}}}
	if err := saveScanCheckpoint(path, state); err == nil {
		t.Fatal("oversized write succeeded")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(original) {
		t.Fatal("failed write replaced checkpoint")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temporary files leaked: %v", entries)
	}
}

func TestScanCheckpointExclusiveWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scan.json")
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Limit: 1, Checkpoint: path}
	_, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		return scanPage{Messages: []Message{{ID: "3"}}, Remaining: 2, Last: &ScanPosition{ReceivedUnix: 100, ID: 3}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Pause A after loading its checkpoint and inside its read callback. B must
	// fail before reading, both for a resume and for an explicit restart.
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
			close(entered)
			<-release
			return scanPage{Messages: []Message{{ID: "2"}}, Remaining: 1, Last: &ScanPosition{ReceivedUnix: 90, ID: 2}}, nil
		})
		done <- err
	}()
	released := false
	defer func() {
		if !released {
			close(release)
			<-done
		}
	}()
	<-entered
	// The old sidecar name is safe to use as a separate checkpoint. Restarting
	// the live lock directory must fail before reading or replacing its inode.
	legacy := req
	legacy.Checkpoint, legacy.RestartCheckpoint = path+".lock", true
	if _, err := scanMessages(legacy, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { return scanPage{}, nil }); err != nil {
		t.Errorf("restart at old lock path: %v", err)
	}
	collision := req
	collision.Checkpoint, collision.RestartCheckpoint = path+scanCheckpointLockSuffix, true
	lockBefore, err := os.Lstat(collision.Checkpoint)
	if err != nil || !lockBefore.IsDir() {
		t.Fatalf("missing lock directory: %v", err)
	}
	called := false
	_, err = scanMessages(collision, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		called = true
		return scanPage{}, nil
	})
	if !errors.Is(err, ErrInvalidScanCheckpoint) || called {
		t.Errorf("restart at live lock path: read=%t error=%v", called, err)
	}
	lockAfter, err := os.Lstat(collision.Checkpoint)
	if err != nil || !os.SameFile(lockBefore, lockAfter) {
		t.Errorf("live lock inode changed: %v", err)
	}
	for _, restart := range []bool{false, true} {
		second := req
		second.Limit, second.RestartCheckpoint = 2, restart
		called := false
		_, err := scanMessages(second, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
			called = true
			return scanPage{Messages: []Message{{ID: "2"}, {ID: "1"}}}, nil
		})
		if !errors.Is(err, ErrInvalidScanCheckpoint) || !strings.Contains(err.Error(), "already in use") || called {
			t.Errorf("concurrent writer (restart=%t): read=%t error=%v", restart, called, err)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(before) != string(after) {
			t.Errorf("concurrent writer replaced durable progress: %v", err)
		}
	}
	independent := req
	independent.Checkpoint = filepath.Join(filepath.Dir(path), "independent.json")
	if _, err := scanMessages(independent, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { return scanPage{}, nil }); err != nil {
		t.Errorf("different checkpoint was blocked: %v", err)
	}
	close(release)
	released = true
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	final, err := scanMessages(req, func(_ SearchMailbox, _ int, after *ScanPosition) (scanPage, error) {
		if after == nil || after.ID != 2 {
			t.Errorf("resume lost first writer's cursor: %+v", after)
		}
		return scanPage{Messages: []Message{{ID: "1"}}}, nil
	})
	if err != nil || !final.Complete || len(final.Messages) != 3 {
		t.Fatalf("writer lock was not released or progress was lost: result=%+v err=%v", final, err)
	}
}

func TestScanCheckpointReleasesAfterReadFailure(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Limit: 1, Checkpoint: filepath.Join(t.TempDir(), "scan.json")}
	_, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		return scanPage{}, errors.New("read failed")
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) { return scanPage{}, nil })
	if err != nil || !got.Complete || !got.Checkpoint.Resumed {
		t.Fatalf("failed read left checkpoint locked or skipped retry: result=%+v err=%v", got, err)
	}
}

func TestScanCheckpointRejectsUnsafeLock(t *testing.T) {
	for _, kind := range []string{"public directory", "regular file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "scan.json")
			lock := path + scanCheckpointLockSuffix
			var err error
			switch kind {
			case "public directory":
				if err = os.Mkdir(lock, 0700); err == nil {
					err = os.Chmod(lock, 0755)
				}
			case "regular file":
				err = os.WriteFile(lock, []byte("untouched"), 0600)
			case "symlink":
				target := filepath.Join(filepath.Dir(path), "target")
				if err = os.Mkdir(target, 0700); err == nil {
					err = os.Symlink(target, lock)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			called := false
			_, err = scanMessages(ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Checkpoint: path}, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
				called = true
				return scanPage{}, nil
			})
			if !errors.Is(err, ErrInvalidScanCheckpoint) || called {
				t.Fatalf("unsafe lock accepted: read=%t error=%v", called, err)
			}
			if kind == "regular file" {
				data, err := os.ReadFile(lock)
				if err != nil || string(data) != "untouched" {
					t.Fatalf("lock collision changed existing file: %q %v", data, err)
				}
			}
		})
	}
}

func TestScanCheckpointResumesReleasedVersion1(t *testing.T) {
	// Captured from v3.3.1 before recipient status was serialized.
	const fixture = `{
  "checksum":"ba5b01b825f90fa6ba2654da87e84e2f694946cd739e0c830d766edf24a41311",
  "version":1,
  "request":{"scopes":[{"account":"Work","mailbox":"INBOX"}],"query":"","since":"","unread":false},
  "fingerprint":"78a97ea141e72ae3fb165c614f4d81a79617a62b6fe3b423897b14b385229992",
  "result":{
    "messages":[{"account":"Work","bccRecipients":[],"ccRecipients":[],"content":"","dateReceived":"","dateSent":"","deleted":false,"flagged":false,"id":"2","mailbox":"INBOX","mailboxes":["INBOX"],"messageSize":0,"read":false,"sender":"","subject":"","toRecipients":[]}],
    "coverage":[{"account":"Work","mailbox":"INBOX","count":1,"truncated":true,"exhausted":false,"remaining":1}],
    "complete":false,
    "nextCursor":"eyJ2IjoxLCJyZXF1ZXN0IjoiMDA2ZTVjODk4N2JjMzMyNiIsInNjb3BlcyI6W3siYWNjb3VudCI6IldvcmsiLCJtYWlsYm94IjoiSU5CT1giLCJhZnRlciI6eyJyZWNlaXZlZFVuaXgiOjIwLCJpZCI6Mn19XX0",
    "startedAt":"2026-12-06T09:36:42.858236+07:00",
    "endedAt":"2026-12-06T09:36:42.858353+07:00",
    "checkpoint":{"path":"/tmp/pr35-release-checkpoints.ZfCAXQ/scan.json","resumed":false,"pages":1,"observationStartedAt":"2026-12-06T09:36:42.858236+07:00","observationEndedAt":"2026-12-06T09:36:42.858353+07:00","pageStartedAt":"2026-12-06T09:36:42.858236+07:00","pageEndedAt":"2026-12-06T09:36:42.858353+07:00"}
  }
}`
	path := filepath.Join(t.TempDir(), "scan.json")
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Limit: 2, Checkpoint: path}
	result, err := scanMessages(req, func(_ SearchMailbox, _ int, after *ScanPosition) (scanPage, error) {
		if after == nil || *after != (ScanPosition{ReceivedUnix: 20, ID: 2}) {
			t.Fatalf("old checkpoint boundary: %+v", after)
		}
		return scanPage{Messages: []Message{{ID: "1"}}}, nil
	})
	if err != nil || !result.Complete || !result.Checkpoint.Resumed || result.Checkpoint.Pages != 2 ||
		len(result.Messages) != 2 || result.Messages[0].ID != "2" || result.Coverage[0].Count != 2 {
		t.Fatalf("resumed released checkpoint: %+v, %v", result, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state scanCheckpoint
	if err := json.Unmarshal(data, &state); err != nil || state.Version != scanCheckpointVersion {
		t.Fatalf("upgraded checkpoint version = %d, err = %v", state.Version, err)
	}
}

func TestScanCheckpointResumesVersion2WithReliableCounts(t *testing.T) {
	for _, hadLegacyRetries := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "scan.json")
		req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Limit: 1, Recipient: "target@example.com", Checkpoint: path}
		_, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
			return scanPage{Messages: []Message{scanRecipientMessage("2", "target@example.com")}, Remaining: 1, Last: &ScanPosition{ID: 2}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var state scanCheckpoint
		if err := json.Unmarshal(data, &state); err != nil {
			t.Fatal(err)
		}
		state.Version = 2
		if hadLegacyRetries {
			state.Result.Coverage[0].Errors = []string{"recipient match unavailable for 1 candidate messages; retry this page"}
		}
		if err := saveScanCheckpoint(path, state); err != nil {
			t.Fatal(err)
		}
		got, err := scanMessages(req, func(_ SearchMailbox, _ int, after *ScanPosition) (scanPage, error) {
			if hadLegacyRetries || after == nil || after.ID != 2 {
				t.Fatalf("unexpected checkpoint state: %+v, prior retries=%t", after, hadLegacyRetries)
			}
			return scanPage{Messages: []Message{scanRecipientMessage("1", "target@example.com")}}, nil
		})
		if hadLegacyRetries {
			if !errors.Is(err, ErrInvalidScanCheckpoint) || !strings.Contains(err.Error(), "--restart-checkpoint") {
				t.Fatalf("unsafe legacy retry history was accepted: %+v, %v", got, err)
			}
		} else if err != nil || !got.Complete || got.Coverage[0].Inspected != 2 {
			t.Fatalf("safe legacy version rejected: %+v, %v", got, err)
		}
	}
}
