package mail

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/0xSMW/mail.app-cli/v3/internal/mailindex"
)

func draftDiskFixture(t *testing.T, mailboxURL string, messageID int64, emlx string) string {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is required to create the synthetic draft cache")
	}
	root := filepath.Join(t.TempDir(), "V12")
	index := filepath.Join(root, "MailData", "Envelope Index")
	if err := os.MkdirAll(filepath.Dir(index), 0700); err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf(`create table mailboxes(url text);
insert into mailboxes(ROWID, url) values (1, %s);
create table messages(mailbox integer, deleted integer);
insert into messages(ROWID, mailbox, deleted) values (%d, 1, 0);`, sqlQuote(mailboxURL), messageID)
	if output, err := exec.Command(sqlite, index, schema).CombinedOutput(); err != nil {
		t.Fatalf("create draft cache: %v: %s", err, output)
	}
	mailbox, err := mailboxDirectory(root, mailboxURL)
	if err != nil {
		t.Fatal(err)
	}
	writeEMLX(t, filepath.Join(mailbox, "UUID", messageDataDirectory(messageID), "Messages", fmt.Sprintf("%d.emlx", messageID)), emlx)
	t.Setenv("MAIL_APP_CLI_DISABLE_ENVELOPE_INDEX", "")
	t.Setenv("MAIL_APP_CLI_ENVELOPE_INDEX_PATH", index)
	t.Cleanup(mailindex.Reset)
	return index
}

func TestDraftDiskBodiesRequireExactPhysicalOwner(t *testing.T) {
	draftDiskFixture(t, "imap://Workspace/%5BGmail%5D/Cafe%CC%81", 42,
		"Subject: Stale subject\nTo: old@example.test\nMessage-ID: <old@example.test>\nContent-Type: text/html; charset=utf-8\n\n<p>Cached draft <a href=\"https://example.test/html-only\">link</a></p>")
	c := NewClient()
	if err := c.SetBackend(BackendLegacy); err != nil {
		t.Fatal(err)
	}
	correct := &Message{
		ID: "42", Subject: "Live subject", RFCMessageID: "<new@example.test>",
		ToRecipients: []string{"new@example.test"}, BccRecipients: []string{"bcc@example.test"},
	}
	otherFolder, otherAccount := &Message{ID: "42"}, &Message{ID: "42"}
	rows := []draftDiskRead{
		{message: correct, accountID: "Workspace", path: []string{"[Gmail]", "Café"}},
		{message: otherFolder, accountID: "Workspace", path: []string{"Other", "Café"}},
		{message: otherAccount, accountID: "workspace", path: []string{"[Gmail]", "Café"}},
	}
	complete := c.enrichDraftsFromDisk(rows)
	if !complete[0] || complete[1] || complete[2] || otherFolder.Content != "" || otherAccount.Content != "" {
		t.Fatalf("wrong cache ownership: complete = %v", complete)
	}
	if correct.Content != "Cached draft link" || correct.ContentSource != BodySourceDisk || len(correct.Links) != 1 || correct.Links[0].URL != "https://example.test/html-only" {
		t.Fatalf("wrong cached draft body or links: %+v", correct)
	}
	if correct.Subject != "Live subject" || correct.RFCMessageID != "<new@example.test>" ||
		len(correct.ToRecipients) != 1 || correct.ToRecipients[0] != "new@example.test" ||
		len(correct.BccRecipients) != 1 || correct.BccRecipients[0] != "bcc@example.test" {
		t.Fatalf("cached MIME replaced live draft metadata: %+v", correct)
	}
	if err := c.SetBodySource(BodySourceMail); err != nil {
		t.Fatal(err)
	}
	rows[0].message = &Message{ID: "42"}
	if complete := c.enrichDraftsFromDisk(rows[:1]); complete[0] || rows[0].message.Content != "" {
		t.Fatal("Mail-only body source used the local draft cache")
	}
}
