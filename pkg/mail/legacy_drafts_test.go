package mail

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func legacyDraftsFixture(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := filepath.Abs("testdata/legacy_drafts_mock.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mutations := filepath.Join(dir, "mutations")
	t.Setenv("MAIL_APP_CLI_BACKEND", "legacy")
	t.Setenv("MAIL_APP_CLI_ENVELOPE_INDEX_PATH", filepath.Join(dir, "absent-envelope-index"))
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(dir, "automation.lock"))
	t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", "")
	t.Setenv("LEGACY_DRAFT_FIXTURE_MUTATIONS", mutations)
	t.Setenv("LEGACY_DRAFT_FIXTURE_NODE", node)
	t.Setenv("LEGACY_DRAFT_FIXTURE_SCRIPT", fixture)
	writeFakeOsaScript(t, `exec "$LEGACY_DRAFT_FIXTURE_NODE" "$LEGACY_DRAFT_FIXTURE_SCRIPT" "$@"`+"\n")
	return mutations
}

func TestLegacyDraftsUseAccountRoleWithoutIndex(t *testing.T) {
	mutations := legacyDraftsFixture(t)
	client := NewClient()
	messages, err := client.ListDrafts("Workspace", 1)
	if err != nil || len(messages) != 1 || messages[0].ID != "42" || messages[0].Mailbox != "Bozze" || messages[0].Subject != "[Gmail]/Bozze 42" {
		t.Fatalf("scoped drafts = %+v, %v", messages, err)
	}
	for _, account := range []string{"Workspace", ""} {
		draft, err := client.GetDraft(account, messages[0].ID)
		if err != nil || draft == nil || draft.Account != "Workspace" || draft.Mailbox != "Bozze" || draft.Subject != "[Gmail]/Bozze 42" ||
			draft.Content != "Draft body https://example.test/" || draft.ContentSource != BodySourceMail || draft.MessageSize != 123 ||
			draft.RFCMessageID != "<draft-42@example.test>" || len(draft.ToRecipients) != 1 || draft.ToRecipients[0] != "reader@example.test" || len(draft.Links) == 0 {
			t.Fatalf("draft in %q = %+v, %v", account, draft, err)
		}
	}
	all, err := client.ListDrafts("", 2)
	if err != nil || len(all) != 2 || all[0].ID != "42" || all[1].ID != "50" {
		t.Fatalf("global drafts = %+v, %v", all, err)
	}
	empty, err := client.ListDrafts("Unused", 2)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("role-less account drafts = %+v, %v", empty, err)
	}
	if _, err = client.ListDrafts("Unknown", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account error = %v", err)
	}
	if err = client.DeleteDraft("Workspace", messages[0].ID); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(mutations)
	if err != nil || string(log) != "[Gmail]/Bozze:42\n" {
		t.Fatalf("fixture mutations = %q, %v", log, err)
	}
	t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", "body-unavailable")
	draft, err := client.GetDraft("Workspace", "42")
	if err != nil || draft == nil || draft.ID != "42" || !strings.Contains(draft.ContentError, "Body unavailable") {
		t.Fatalf("draft with unavailable body = %+v, %v", draft, err)
	}
}

func TestLegacyDraftsRefuseMissingAmbiguousAndStaleTargets(t *testing.T) {
	for _, test := range []struct {
		mode, account, id, want string
		missing                 bool
	}{
		{account: "Workspace", id: "99", want: "draft not found", missing: true},
		{account: "Workspace", id: "43", want: "draft not found", missing: true},
		{account: "Unknown", id: "42", want: "account not found", missing: true},
		{mode: "ambiguous-id", id: "42", want: "Draft ID is ambiguous"},
		{mode: "duplicate-mailbox-id", account: "Workspace", id: "42", want: "duplicate IDs"},
		{mode: "duplicate-account", account: "Workspace", id: "42", want: "Draft account cannot be identified uniquely"},
		{mode: "duplicate-owner", account: "Workspace", id: "42", want: "Draft account cannot be identified uniquely"},
		{mode: "duplicate-role", account: "Workspace", id: "42", want: "Drafts mailbox cannot be identified uniquely"},
		{mode: "malformed-deleted", account: "Workspace", id: "42", want: "Draft deleted status is not a Boolean"},
		{mode: "stale", account: "Workspace", id: "42", want: "Draft identity changed before deletion"},
		{mode: "moved-message", account: "Workspace", id: "42", want: "Draft moved outside the designated mailbox"},
		{mode: "outside-mailbox", account: "Workspace", id: "42", want: "Draft moved outside the designated mailbox"},
		{mode: "role-swapped", account: "Workspace", id: "42", want: "Draft role path changed before deletion"},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s", test.mode, test.account, test.id), func(t *testing.T) {
			mutations := legacyDraftsFixture(t)
			t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", test.mode)
			client := NewClient()
			err := client.DeleteDraft(test.account, test.id)
			if err == nil || !strings.Contains(err.Error(), test.want) || errors.Is(err, ErrNotFound) != test.missing {
				t.Fatalf("delete error = %v, want %q (not found = %t)", err, test.want, test.missing)
			}
			if _, err := os.Stat(mutations); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected fixture mutation output, stat error = %v", err)
			}
			if test.mode == "malformed-deleted" || test.mode == "outside-mailbox" {
				if _, err := client.ListDrafts(test.account, 1); err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("list error = %v, want %q", err, test.want)
				}
				if _, err := client.GetDraft(test.account, test.id); err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("show error = %v, want %q", err, test.want)
				}
			}
		})
	}
}

func TestLegacyDraftsReturnMetadataWhenOptionalBodyFails(t *testing.T) {
	for mode, detail := range map[string]string{
		"body-timeout":      "timed out",
		"body-transport":    "Body transport unavailable",
		"body-role-swapped": "Draft role changed before reading content",
	} {
		t.Run(mode, func(t *testing.T) {
			legacyDraftsFixture(t)
			t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", mode)
			t.Setenv("MAIL_APP_CLI_CONTENT_TIMEOUT", "1")
			client := NewClient()
			rows, err := client.ListDrafts("Workspace", 1)
			if err != nil || len(rows) != 1 {
				t.Fatalf("list = %+v, %v", rows, err)
			}
			draft, err := client.GetDraft("Workspace", "42")
			if err != nil || draft == nil {
				t.Fatalf("show = %+v, %v", draft, err)
			}
			for _, message := range []*Message{&rows[0], draft} {
				if message.ID != "42" || message.Subject != "[Gmail]/Bozze 42" || message.Content != "" ||
					message.ContentSource != "" || !strings.Contains(message.ContentError, detail) {
					t.Fatalf("draft with unavailable body = %+v, want %q", message, detail)
				}
			}
		})
	}
}

func TestLegacyDraftListKeepsEarlierBodiesWhenLaterChunkTimesOut(t *testing.T) {
	legacyDraftsFixture(t)
	t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", "second-body-chunk-timeout")
	t.Setenv("MAIL_APP_CLI_CONTENT_TIMEOUT", "2")
	rows, err := NewClient().ListDrafts("Workspace", 11)
	if err != nil || len(rows) != 11 {
		t.Fatalf("list = %+v, %v", rows, err)
	}
	for i, message := range rows {
		id := fmt.Sprint(110 - i)
		if message.ID != id || message.Subject != "[Gmail]/Bozze "+id {
			t.Fatalf("row %d metadata = %+v", i, message)
		}
		if i < 10 {
			if message.Content != "Draft body https://example.test/" || message.ContentSource != BodySourceMail || message.ContentError != "" {
				t.Fatalf("first chunk row %d = %+v", i, message)
			}
		} else if message.Content != "" || message.ContentSource != "" || !strings.Contains(message.ContentError, "timed out") {
			t.Fatalf("timed out row = %+v", message)
		}
	}
}

func TestLegacyDraftReadsRequireLiveMembershipForDiskBody(t *testing.T) {
	path := os.Getenv("PATH")
	legacyDraftsFixture(t)
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+path)
	draftDiskFixture(t, "imap://workspace-id/%5BGmail%5D/Bozze", 42,
		"Message-ID: <draft-42@example.test>\nContent-Type: text/html\n\n<a href=\"https://disk.example.test/\">Cached draft</a>")
	client := NewClient()
	for _, mode := range []string{"body-unavailable", "body-moved-message"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", mode)
			rows, err := client.ListDrafts("Workspace", 1)
			if err != nil || len(rows) != 1 {
				t.Fatalf("list = %+v, %v", rows, err)
			}
			draft, err := client.GetDraft("Workspace", "42")
			if err != nil || draft == nil {
				t.Fatalf("show = %+v, %v", draft, err)
			}
			for _, message := range []*Message{&rows[0], draft} {
				if message.ID != "42" || message.Subject != "[Gmail]/Bozze 42" {
					t.Fatalf("nested draft metadata = %+v", message)
				}
				if mode == "body-moved-message" {
					if message.Content != "" || message.ContentSource != "" || len(message.Links) != 0 ||
						!strings.Contains(message.ContentError, "Draft moved outside the designated mailbox") {
						t.Fatalf("stale cache after move = %+v", message)
					}
					continue
				}
				if message.Content != "Cached draft" || message.ContentSource != BodySourceDisk || message.ContentError != "" ||
					message.LinkStatus == nil || !message.LinkStatus.Complete || len(message.Links) != 1 || message.Links[0].URL != "https://disk.example.test/" {
					t.Fatalf("cached nested draft = %+v", message)
				}
			}
		})
	}
}

func TestLegacyDraftListKeepsVerifiedCacheWhenRendererTimesOut(t *testing.T) {
	path := os.Getenv("PATH")
	legacyDraftsFixture(t)
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+path)
	t.Setenv("LEGACY_DRAFT_FIXTURE_MODE", "uncached-body-timeout")
	t.Setenv("MAIL_APP_CLI_CONTENT_TIMEOUT", "2")
	draftDiskFixture(t, "imap://workspace-id/%5BGmail%5D/Bozze", 42,
		"Content-Type: text/html\n\n<a href=\"https://disk.example.test/\">Cached draft</a>")
	rows, err := NewClient().ListDrafts("Workspace", 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("list = %+v, %v", rows, err)
	}
	cached, uncached := rows[0], rows[1]
	if cached.ID != "42" || cached.Content != "Cached draft" || cached.ContentSource != BodySourceDisk || cached.ContentError != "" ||
		len(cached.Links) != 1 || cached.Links[0].URL != "https://disk.example.test/" {
		t.Fatalf("cached draft = %+v", cached)
	}
	if uncached.ID != "41" || uncached.Subject != "[Gmail]/Bozze 41" || uncached.Content != "" ||
		uncached.ContentSource != "" || !strings.Contains(uncached.ContentError, "timed out") {
		t.Fatalf("timed out draft = %+v", uncached)
	}
}

func TestLegacyDraftsMalformedReplyDoesNotEstablishAbsence(t *testing.T) {
	t.Setenv("MAIL_APP_CLI_BACKEND", "legacy")
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(t.TempDir(), "automation.lock"))
	for _, reply := range []string{"null", "{}"} {
		t.Run(reply, func(t *testing.T) {
			writeFakeOsaScript(t, "printf '%s\\n' '"+reply+"'\n")
			client := NewClient()
			_, getErr := client.GetDraft("Workspace", "42")
			deleteErr := client.DeleteDraft("Workspace", "42")
			for _, err := range []error{getErr, deleteErr} {
				if err == nil || errors.Is(err, ErrNotFound) {
					t.Fatalf("malformed reply error = %v", err)
				}
			}
		})
	}
}
