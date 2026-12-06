package mail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ae "github.com/0xSMW/mail.app-cli/v3/internal/appleevents"
)

func TestRecipientQueryPublicEntryPointsKeepQuotedLocalPart(t *testing.T) {
	c, root, _ := localReadFixture(t)
	c.shared.accounts = []Account{{ID: "ABC", Name: "Work", Enabled: true}}
	owner := filepath.Join(root, "ABC", "[Gmail].mbox", "All Mail.mbox", "UUID", "Data", "Messages")
	writeEMLX(t, filepath.Join(owner, "101.emlx"), "To: \" user\"@example.test\n\nquoted")
	writeEMLX(t, filepath.Join(owner, "103.emlx"), "To: user@example.test\n\nunquoted")
	insertRecipientQueryFixture(t, "delete from messages where ROWID not in (101,103); delete from labels where message_id not in (101,103);")
	for name, query := range map[string]func(RecipientQueryRequest) (SearchResult, error){
		"list": func(req RecipientQueryRequest) (SearchResult, error) {
			req.Scopes = []SearchMailbox{{"Work", "INBOX"}}
			return c.RecipientMessages(req)
		},
		"search": func(req RecipientQueryRequest) (SearchResult, error) {
			return c.SearchRecipientMessages("Work", "INBOX", req)
		},
		"unified": func(req RecipientQueryRequest) (SearchResult, error) { return c.UnifiedRecipientMessages("inbox", req) },
	} {
		t.Run(name, func(t *testing.T) {
			result, err := query(RecipientQueryRequest{Recipient: `" user"@example.test`})
			if err != nil || !result.Complete || len(result.Messages) != 1 || result.Messages[0].ID != "101" {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestRecipientQueryRootInboxDoesNotReadNestedMailbox(t *testing.T) {
	c, root, events := localReadFixture(t)
	c.shared.accounts = []Account{{ID: "ABC", Name: "Work", Enabled: true}}
	insertRecipientQueryFixture(t, `delete from labels; delete from messages where ROWID != 101; delete from mailboxes;
insert into mailboxes(ROWID,url,total_count,unread_count) values (1,'imap://ABC/Nested/INBOX',1,1);`)
	writeEMLX(t, filepath.Join(root, "ABC", "Nested.mbox", "INBOX.mbox", "UUID", "Data", "Messages", "101.emlx"), "To: target@example.test\n\nnested")
	req := RecipientQueryRequest{Recipient: "target@example.test", Scopes: []SearchMailbox{{"Work", "INBOX"}}}
	for name, query := range map[string]func() (SearchResult, error){
		"list":            func() (SearchResult, error) { return c.RecipientMessages(req) },
		"explicit search": func() (SearchResult, error) { return c.SearchRecipientMessages("Work", "INBOX", req) },
		"unified":         func() (SearchResult, error) { return c.UnifiedRecipientMessages("inbox", req) },
	} {
		t.Run(name, func(t *testing.T) {
			result, err := query()
			if err != nil || result.Complete || len(result.FailedMailboxes) != 1 || len(result.Messages) != 0 {
				t.Fatalf("missing root INBOX: result=%+v err=%v", result, err)
			}
		})
	}
	result, err := c.SearchRecipientMessages("Work", "", req)
	if err != nil || result.Complete || len(result.FailedMailboxes) != 1 || len(result.Messages) != 1 || result.Messages[0].Mailbox != "Nested/INBOX" || events.Load() != 0 {
		t.Fatalf("search result=%+v err=%v Mail events=%d", result, err, events.Load())
	}
}

func TestRecipientSearchIncludesMailboxWithUnknownTotal(t *testing.T) {
	c, root, events := localReadFixture(t)
	c.shared.accounts = []Account{{ID: "ABC", Name: "Work", Enabled: true}}
	insertRecipientQueryFixture(t, `delete from labels; delete from messages where ROWID != 101; delete from mailboxes;
insert into mailboxes(ROWID,url,total_count,unread_count) values (1,'imap://ABC/Projects',NULL,NULL),(2,'imap://ABC/INBOX',0,0);`)
	writeEMLX(t, filepath.Join(root, "ABC", "Projects.mbox", "UUID", "Data", "Messages", "101.emlx"), "To: target@example.test\n\nunknown total")
	result, err := c.SearchRecipientMessages("Work", "", RecipientQueryRequest{Recipient: "target@example.test"})
	if err != nil || !result.Complete || len(result.Messages) != 1 || result.Messages[0].Mailbox != "Projects" || events.Load() != 0 {
		t.Fatalf("result=%+v err=%v Mail events=%d", result, err, events.Load())
	}
}

func TestRecipientQueryRejectsReplacementForDiscoveredPhysicalMailbox(t *testing.T) {
	c, _, _ := localReadFixture(t)
	scope := SearchMailbox{"Work", "Projects"}
	insertRecipientQueryFixture(t, `insert into mailboxes(ROWID,url,total_count,unread_count) values (5,'imap://ABC/Projects',1,0);`)
	discovery, err := c.discoverRecipientScopes(scope.Account, "")
	if err != nil {
		t.Fatal(err)
	}
	pinned := c.withRecipientQueryPhysicalScopes(discovery.physical)
	if box, ok, err := pinned.resolveIndexMailbox(scope.Account, scope.Mailbox); err != nil || !ok || box.ID != 5 {
		t.Fatalf("initial mailbox=%+v ok=%t err=%v", box, ok, err)
	}
	insertRecipientQueryFixture(t, `update mailboxes set url='imap://ABC/Nested/Projects' where ROWID=5;
insert into mailboxes(ROWID,url,total_count,unread_count) values (6,'imap://ABC/Projects',1,0);`)
	result := c.recipientMessages(RecipientQueryRequest{Recipient: "target@example.test", Scopes: []SearchMailbox{scope}}, discovery.physical)
	if result.Complete || len(result.Messages) != 0 || len(result.FailedMailboxes) != 1 || !strings.Contains(result.FailedMailboxes[0].Error, "physical mailbox changed") {
		t.Fatalf("replaced mailbox: result=%+v", result)
	}
}

func insertRecipientQueryFixture(t *testing.T, sql string) {
	t.Helper()
	if out, err := exec.Command("sqlite3", os.Getenv("MAIL_APP_CLI_ENVELOPE_INDEX_PATH"), sql).CombinedOutput(); err != nil {
		t.Fatalf("update recipient fixture: %v %s", err, out)
	}
}

func TestRecipientQueryKeepsPagingAfterUnknownAndUsesGlobalBoundary(t *testing.T) {
	target := "target@example.test"
	inbox, projects := SearchMailbox{"Work", "INBOX"}, SearchMailbox{"Work", "Projects"}
	for _, test := range []struct {
		name        string
		unknownDate string
		wantUnknown int
	}{
		{"unknown can change requested page", "2026-03-03", 1},
		{"unknown older than global result", "2026-03-01", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			result := collectRecipientMessages(RecipientQueryRequest{Recipient: target, Limit: 1, Scopes: []SearchMailbox{inbox, projects}}, func(scope SearchMailbox, after *ScanPosition) (scanPage, error) {
				if scope == projects {
					return scanPage{Messages: []Message{queryRecipientMessage("2", "2026-03-02", target)}}, nil
				}
				reads++
				if reads == 1 {
					return scanPage{Messages: []Message{{ID: "9", DateReceived: test.unknownDate}}, Remaining: 1, Last: &ScanPosition{ID: 9}}, nil
				}
				if reads != 2 || after == nil || after.ID != 9 {
					t.Fatalf("after=%+v reads=%d", after, reads)
				}
				return scanPage{Messages: []Message{queryRecipientMessage("1", "2026-02-01", target)}}, nil
			})
			if reads != 2 || len(result.Messages) != 1 || result.Messages[0].ID != "2" || result.Complete != (test.wantUnknown == 0) || len(result.FailedMailboxes) != test.wantUnknown {
				t.Fatalf("result=%+v reads=%d", result, reads)
			}
			if test.wantUnknown != 0 && result.FailedMailboxes[0].ReadFailures != 1 {
				t.Fatalf("failure=%+v", result.FailedMailboxes[0])
			}
		})
	}
}

func TestRecipientQueryStopsOnReaderFailureAndRetainsCompletedPageRows(t *testing.T) {
	target := "target@example.test"
	inbox := SearchMailbox{"Work", "INBOX"}
	for _, cause := range []error{errors.New("recipient reader lost access"), context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			reads := 0
			result := collectRecipientMessages(RecipientQueryRequest{Recipient: target, Limit: 2, Scopes: []SearchMailbox{inbox}}, func(_ SearchMailbox, _ *ScanPosition) (scanPage, error) {
				reads++
				return scanPage{Messages: []Message{queryRecipientMessage("9", "2026-03-02", target), {ID: "8", DateReceived: "2026-03-01"}}, Remaining: 1, Last: &ScanPosition{ID: 8}}, cause
			})
			if reads != 1 || result.Complete || len(result.Messages) != 1 || len(result.FailedMailboxes) != 1 || result.FailedMailboxes[0].ReadFailures != 1 {
				t.Fatalf("result=%+v reads=%d", result, reads)
			}
			if errors.Is(cause, context.DeadlineExceeded) && !strings.Contains(result.FailedMailboxes[0].Error, "paginated recipient scan") {
				t.Fatalf("timeout guidance=%+v", result.FailedMailboxes[0])
			}
		})
	}
}

func TestRecipientQueryIndexPaginationAfterUnreadableHeader(t *testing.T) {
	for _, test := range []struct {
		name      string
		cause     error
		wantOlder bool
	}{
		{"permanent row failure", errors.New("fixture cannot read this message"), true},
		{"temporary reader timeout", context.DeadlineExceeded, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, root, events := localReadFixture(t)
			c.shared.nativeSender = func(context.Context, ae.Event) (ae.Value, ae.Stats, error) {
				events.Add(1)
				return ae.Value{}, ae.Stats{}, test.cause
			}
			var sql strings.Builder
			sql.WriteString("delete from messages; delete from labels;\n")
			owner := filepath.Join(root, "ABC", "[Gmail].mbox", "All Mail.mbox", "UUID")
			first := int64(2000)
			for i := int64(0); i <= recipientCandidatePageSize; i++ {
				id := first + i
				fmt.Fprintf(&sql, "insert into messages(ROWID,subject,sender,summary,mailbox,date_received,date_sent,read,flagged,deleted,size) values (%d,1,1,1,1,%d,1690000000,0,0,0,100);\n", id, 1690000000-i)
				if i == 0 {
					continue // The first row requires Mail for recipient evidence.
				}
				address := "other@example.test"
				if i == recipientCandidatePageSize {
					address = "target@example.test"
				}
				writeEMLX(t, filepath.Join(owner, messageDataDirectory(id), "Messages", fmt.Sprintf("%d.emlx", id)), "To: "+address+"\n\nfixture")
			}
			sql.WriteString("insert into labels select ROWID,2 from messages;")
			insertRecipientQueryFixture(t, sql.String())
			result, err := c.RecipientMessages(RecipientQueryRequest{Recipient: "target@example.test", Limit: 1, Scopes: []SearchMailbox{{"Work", "INBOX"}}})
			if err != nil || result.Complete || len(result.FailedMailboxes) != 1 || result.FailedMailboxes[0].ReadFailures != 1 || events.Load() == 0 {
				t.Fatalf("result=%+v err=%v Mail events=%d", result, err, events.Load())
			}
			if test.wantOlder {
				if len(result.Messages) != 1 || result.Messages[0].ID != fmt.Sprint(first+recipientCandidatePageSize) {
					t.Fatalf("older confirmed match=%+v", result.Messages)
				}
			} else if len(result.Messages) != 0 || !strings.Contains(result.FailedMailboxes[0].Error, "messages scan --recipient") {
				t.Fatalf("reader timeout result=%+v", result)
			}
		})
	}
}
