package mail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func scanRecipientMessage(id, recipient string) Message {
	status := RecipientFieldStatus{State: "available", Source: "disk"}
	return Message{ID: id, ToRecipients: []string{recipient}, RecipientStatus: RecipientStatus{To: status, Cc: status, Bcc: status}}
}

func TestRecipientScanZeroMatchesAdvanceRawBoundary(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Recipient: "TARGET@example.com", Limit: 1}
	reads := 0
	read := func(_ SearchMailbox, limit int, after *ScanPosition) (scanPage, error) {
		reads++
		if reads == 1 {
			if after != nil || limit != 1 {
				t.Fatalf("initial read %v %d", after, limit)
			}
			return scanPage{Messages: []Message{scanRecipientMessage("2", "other@example.com")}, Remaining: 1, Last: &ScanPosition{ReceivedUnix: 20, ID: 2}}, nil
		}
		if after == nil || after.ID != 2 {
			t.Fatalf("zero-match page lost raw boundary: %+v", after)
		}
		return scanPage{Messages: []Message{scanRecipientMessage("1", "target@example.com")}}, nil
	}
	first, err := scanMessages(req, read)
	if err != nil || first.Complete || len(first.Messages) != 0 || first.Coverage[0].Inspected != 1 || first.Coverage[0].Remaining != 1 || first.NextCursor == "" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	req.Cursor = first.NextCursor
	req.Recipient = "target@EXAMPLE.com"
	last, err := scanMessages(req, read)
	if err != nil || !last.Complete || len(last.Messages) != 1 || last.Coverage[0].Count != 1 {
		t.Fatalf("last=%+v err=%v", last, err)
	}
}

func TestRecipientScanPermanentUnknownAdvancesAndContinuesScopes(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}, {"Work", "Archive"}}, Recipient: "target@example.com", Limit: 1}
	inboxReads := 0
	read := func(scope SearchMailbox, _ int, after *ScanPosition) (scanPage, error) {
		if scope.Mailbox == "Archive" {
			if after == nil {
				return scanPage{Messages: []Message{scanRecipientMessage("9", "target@example.com")}, Remaining: 2, Last: &ScanPosition{ID: 9}}, nil
			}
			if after.ID == 9 {
				return scanPage{Messages: []Message{scanRecipientMessage("8", "target@example.com")}, Remaining: 1, Last: &ScanPosition{ID: 8}}, nil
			}
			return scanPage{Messages: []Message{scanRecipientMessage("7", "target@example.com")}}, nil
		}
		inboxReads++
		if inboxReads == 1 {
			return scanPage{Messages: []Message{{ID: "3"}}, Remaining: 1, Last: &ScanPosition{ID: 3}}, nil
		}
		if inboxReads != 2 || after == nil || after.ID != 3 {
			t.Fatalf("unknown row stalled traversal: reads=%d after=%+v", inboxReads, after)
		}
		return scanPage{Messages: []Message{scanRecipientMessage("2", "target@example.com")}}, nil
	}

	for i := 0; i < 3; i++ {
		result, err := scanMessages(req, read)
		if err != nil {
			t.Fatal(err)
		}
		c := result.Coverage[0]
		var wantIDs []string
		if i == 0 {
			wantIDs = []string{"3"}
		}
		if result.Complete || c.Error != "" || c.RecipientUnknown != 1 || !slices.Equal(c.UnknownRecipientIDs, wantIDs) {
			t.Fatalf("page %d lost incomplete coverage: %+v", i+1, result)
		}
		if c.Exhausted != (i > 0) || c.Truncated != (i == 0) || (result.NextCursor == "") != (i == 2) {
			t.Fatalf("page %d has wrong traversal state: %+v", i+1, result)
		}
		if i == 1 && (len(result.Messages) != 2 || c.Count != 1 || result.Messages[0].ID != "2") {
			t.Fatalf("later inbox match missing: %+v", result)
		}
		req.Cursor = result.NextCursor
	}
}

func TestRecipientScanCursorSizeIsIndependentOfUnknownHistory(t *testing.T) {
	const pageSize, pages = 1200, 12
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Recipient: "target@example.com", Limit: pageSize}
	read := func(_ SearchMailbox, limit int, after *ScanPosition) (scanPage, error) {
		newest := pageSize * pages
		if after != nil {
			newest = int(after.ID) - 1
		}
		page := scanPage{Messages: make([]Message, limit), Remaining: newest - limit}
		for i := range page.Messages {
			page.Messages[i].ID = strconv.Itoa(newest - i)
		}
		page.Last = &ScanPosition{ID: int64(newest - limit + 1)}
		return page, nil
	}
	for i := 1; i <= pages; i++ {
		result, err := scanMessages(req, read)
		if err != nil {
			t.Fatal(err)
		}
		c := result.Coverage[0]
		if result.Complete || c.RecipientUnknown != i*pageSize || len(c.UnknownRecipientIDs) != pageSize ||
			c.UnknownRecipientIDs[0] != strconv.Itoa((pages-i+1)*pageSize) || (result.NextCursor == "") != (i == pages) {
			t.Fatalf("page %d: incomplete coverage/count/traversal mismatch", i)
		}
		if len(result.NextCursor) > 512 {
			t.Fatalf("page %d carried ID history in a %d-byte cursor", i, len(result.NextCursor))
		}
		if result.NextCursor != "" {
			validated, err := validatedScanRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			cursor, err := decodeScanCursor(result.NextCursor, validated, req.Scopes)
			if err != nil || cursor.Version != scanRecipientCursorVersion {
				t.Fatalf("page %d cursor could lose its count on an older binary: %+v, %v", i, cursor, err)
			}
		}
		req.Cursor = result.NextCursor
	}
}

func TestRecipientScanCheckpointRetryPreservesCandidatesAndCountsEachOnce(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}, {"Work", "Archive"}}, Recipient: "target@example.com", Flagged: true, Limit: 3, Checkpoint: filepath.Join(t.TempDir(), "scan.json")}
	attempt := 0
	read := func(scope SearchMailbox, limit int, after *ScanPosition) (scanPage, error) {
		if scope.Mailbox == "Archive" {
			return scanPage{Messages: []Message{scanRecipientMessage("3", "target@example.com")}}, nil
		}
		attempt++
		switch attempt {
		case 1:
			if after != nil || limit != 3 {
				t.Fatalf("initial read: %v, limit %d", after, limit)
			}
			return scanPage{
				Messages:  []Message{scanRecipientMessage("3", "target@example.com"), {ID: "2"}, scanRecipientMessage("1", "target@example.com")},
				positions: []ScanPosition{{ReceivedUnix: 10, ID: 3}, {ReceivedUnix: 10, ID: 2}, {ReceivedUnix: 10, ID: 1}},
				Last:      &ScanPosition{ReceivedUnix: 10, ID: 1}, recipientFailures: map[string]error{"2": context.DeadlineExceeded},
			}, nil
		case 2:
			if after == nil || *after != (ScanPosition{ReceivedUnix: 10, ID: 3}) || limit != 1 {
				t.Fatalf("retry read: %v, limit %d", after, limit)
			}
			return scanPage{
				Messages: []Message{{ID: "2"}}, Remaining: 1, Last: &ScanPosition{ReceivedUnix: 10, ID: 2},
				recipientFailures: map[string]error{"2": context.DeadlineExceeded},
			}, nil
		default:
			if after == nil || *after != (ScanPosition{ReceivedUnix: 10, ID: 3}) || limit != 2 {
				t.Fatalf("recovered read: %v, limit %d", after, limit)
			}
			return scanPage{Messages: []Message{scanRecipientMessage("2", "target@example.com"), scanRecipientMessage("1", "target@example.com")}}, nil
		}
	}
	for i := 0; i < 2; i++ {
		result, err := scanMessages(req, read)
		if err != nil {
			t.Fatal(err)
		}
		c := result.Coverage[0]
		if result.Complete || result.NextCursor == "" || c.Exhausted || c.Truncated || c.Inspected != 1 || c.Remaining != 2 ||
			c.Count != 1 || c.RecipientUnknown != 0 || !strings.Contains(c.Error, "deadline exceeded") || len(c.Errors) != i+1 ||
			result.Coverage[1].Count != 1 || len(result.Messages) != 1 || len(result.Messages[0].Mailboxes) != 2 {
			t.Fatalf("attempt=%d result=%+v", i, result)
		}
		req.Limit = 1
	}
	for _, change := range []func(*ScanRequest){func(r *ScanRequest) { r.Recipient = "different@example.com" }, func(r *ScanRequest) { r.Flagged = false }, func(r *ScanRequest) { r.Unread = true }} {
		changed := req
		change(&changed)
		if _, err := scanMessages(changed, read); !errors.Is(err, ErrInvalidScanCheckpoint) {
			t.Fatalf("changed filter err=%v", err)
		}
	}
	req.Recipient, req.Limit = "TARGET@EXAMPLE.COM", 2
	final, err := scanMessages(req, read)
	if err != nil {
		t.Fatal(err)
	}
	c := final.Coverage[0]
	if !final.Complete || final.NextCursor != "" || !c.Exhausted || c.Inspected != 3 || c.Count != 3 || c.Error != "" ||
		c.RecipientUnknown != 0 || len(c.Errors) != 2 || len(final.Messages) != 3 || final.Messages[0].RecipientStatus.To.State != "available" {
		t.Fatalf("final=%+v", final)
	}
}

func TestRecipientScanCursorBindsFiltersAndValidatesBeforeRead(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Recipient: "target@example.com", Flagged: true, Limit: 1}
	read := func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		return scanPage{Messages: []Message{scanRecipientMessage("2", "target@example.com")}, Remaining: 1, Last: &ScanPosition{ID: 2}}, nil
	}
	first, err := scanMessages(req, read)
	if err != nil {
		t.Fatal(err)
	}
	req.Cursor = first.NextCursor
	for _, change := range []func(*ScanRequest){func(r *ScanRequest) { r.Recipient = "different@example.com" }, func(r *ScanRequest) { r.Flagged = false }, func(r *ScanRequest) { r.Unread = true }} {
		changed := req
		change(&changed)
		if _, err := scanMessages(changed, read); !errors.Is(err, ErrInvalidScanCursor) {
			t.Fatalf("changed filter err=%v", err)
		}
	}
	req.Recipient = "invalid address"
	if _, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		t.Fatal("read with invalid filter")
		return scanPage{}, nil
	}); err == nil {
		t.Fatal("invalid recipient accepted")
	}
}

func TestRecipientScanIndexFlaggedFiltersCandidatesAndRemaining(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "queries")
	script := `#!/bin/sh
printf '%s\n' "$4" >> "$MAIL_APP_CLI_SQL_LOG"
case "$4" in
 *"count(*) as Remaining"*) printf '%s' '[{"Remaining":1}]';;
 *) printf '%s' '[{"ID":3,"ReceivedUnix":30}]';;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "sqlite3"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", dir)
	t.Setenv("MAIL_APP_CLI_SQL_LOG", log)
	page, err := NewClient().scanMessagesFromIndex("Work", &indexMailbox{ID: 4, Name: "INBOX"}, ScanRequest{Flagged: true, Unread: true}, 1, nil)
	if err != nil || page.Remaining != 1 || page.Last == nil || page.Last.ID != 3 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "m.flagged != 0") != 2 || strings.Count(string(data), "m.read = 0") != 2 {
		t.Fatalf("filters absent from candidate/count query: %s", data)
	}
}

func TestRecipientScanCheckpointExhaustedPartialRetainsUnknowns(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Recipient: "target@example.com", Limit: 1, Checkpoint: filepath.Join(t.TempDir(), "scan.json")}
	read := func(_ SearchMailbox, _ int, after *ScanPosition) (scanPage, error) {
		switch {
		case after == nil:
			return scanPage{Messages: []Message{{ID: "3"}}, Remaining: 2, Last: &ScanPosition{ID: 3}}, nil
		case after.ID == 3:
			return scanPage{Messages: []Message{{ID: "2"}}, Remaining: 1, Last: &ScanPosition{ID: 2}}, nil
		case after.ID == 2:
			return scanPage{Messages: []Message{scanRecipientMessage("1", "target@example.com")}}, nil
		default:
			t.Fatalf("unexpected boundary %+v", after)
			return scanPage{}, nil
		}
	}
	for i := 0; i < 3; i++ {
		result, err := scanMessages(req, read)
		if err != nil {
			t.Fatal(err)
		}
		c := result.Coverage[0]
		wantUnknown := []string{"3", "2"}[:min(i+1, 2)]
		if result.Complete || c.Exhausted != (i == 2) || (result.NextCursor == "") != (i == 2) ||
			c.Remaining != 2-i || c.Inspected != i+1 || c.RecipientUnknown != len(wantUnknown) || !slices.Equal(c.UnknownRecipientIDs, wantUnknown) {
			t.Fatalf("page %d: %+v", i+1, result)
		}
	}
	if _, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		t.Fatal("exhausted checkpoint resumed")
		return scanPage{}, nil
	}); !errors.Is(err, ErrInvalidScanCheckpoint) || !strings.Contains(err.Error(), "--restart-checkpoint") {
		t.Fatalf("resume error = %v", err)
	}
	req.RestartCheckpoint = true
	result, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		return scanPage{Messages: []Message{scanRecipientMessage("3", "target@example.com")}}, nil
	})
	if err != nil || !result.Complete || result.Checkpoint.Pages != 1 || result.Coverage[0].RecipientUnknown != 0 {
		t.Fatalf("restart = %+v, %v", result, err)
	}
}

func TestRecipientScanParsesQuotedAddressOnceAcrossPages(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Recipient: `" user name"@EXAMPLE.COM`, Limit: 2}
	read := func(_ SearchMailbox, _ int, after *ScanPosition) (scanPage, error) {
		if after == nil {
			return scanPage{
				Messages:  []Message{scanRecipientMessage("3", "user name@example.com"), scanRecipientMessage("2", " user name@example.com")},
				Remaining: 1, Last: &ScanPosition{ID: 2},
			}, nil
		}
		return scanPage{Messages: []Message{scanRecipientMessage("1", " user name@example.com")}}, nil
	}
	first, err := scanMessages(req, read)
	if err != nil || first.NextCursor == "" || len(first.Messages) != 1 || first.Messages[0].ID != "2" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	req.Cursor, req.Recipient = first.NextCursor, `" USER NAME"@example.com`
	last, err := scanMessages(req, read)
	if err != nil || !last.Complete || len(last.Messages) != 1 || last.Messages[0].ID != "1" {
		t.Fatalf("last = %+v, %v", last, err)
	}
}

func TestRecipientScanRejectsUnlimitedCandidatesBeforeRead(t *testing.T) {
	req := ScanRequest{Scopes: []SearchMailbox{{"Work", "INBOX"}}, Recipient: "target@example.com"}
	if _, err := scanMessages(req, func(SearchMailbox, int, *ScanPosition) (scanPage, error) {
		t.Fatal("unlimited recipient scan attempted to read")
		return scanPage{}, nil
	}); err == nil || !strings.Contains(err.Error(), "positive scan --limit") {
		t.Fatalf("validation error = %v", err)
	}
}
