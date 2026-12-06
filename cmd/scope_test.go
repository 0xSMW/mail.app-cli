package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xSMW/mail.app-cli/v3/internal/clierr"
	"github.com/0xSMW/mail.app-cli/v3/internal/config"
	"github.com/0xSMW/mail.app-cli/v3/pkg/cache"
	"github.com/0xSMW/mail.app-cli/v3/pkg/mail"
)

func TestResolveLocatedMessagesIndexMissFailsClosed(t *testing.T) {
	a := newApplication()

	a.resolved = config.Resolved{
		Account: config.Value{Value: "Configured", Source: config.SourceConfig},
		Mailbox: config.Value{Value: "Archive", Source: config.SourceConfig},
	}

	refs, notices, err := a.resolveLocatedMessages([]string{"42"}, map[string]mail.MessageLocation{}, nil)
	if refs != nil || notices != nil {
		t.Fatalf("index miss returned refs=%+v notices=%v, want neither", refs, notices)
	}
	cerr := clierr.Classify(err)
	if cerr.Code != clierr.CodeNotFound {
		t.Fatalf("error code = %q, want %q (error: %v)", cerr.Code, clierr.CodeNotFound, err)
	}
	if !strings.Contains(cerr.Hint, "--account") || !strings.Contains(cerr.Hint, "--mailbox") {
		t.Fatalf("hint = %q, want explicit account and mailbox guidance", cerr.Hint)
	}
}

func TestResolveLocatedMessagesFallsBackOnlyWhenIndexUnavailable(t *testing.T) {
	a := newApplication()

	a.resolved = config.Resolved{
		Account: config.Value{Value: "Configured", Source: config.SourceConfig},
		Mailbox: config.Value{Value: "Archive", Source: config.SourceConfig},
	}

	refs, notices, err := a.resolveLocatedMessages([]string{"42"}, nil, errors.New("index unavailable"))
	if err != nil {
		t.Fatalf("fallback error = %v", err)
	}
	if len(refs) != 1 || refs[0].Account != "Configured" || refs[0].Mailbox != "Archive" {
		t.Fatalf("fallback refs = %+v, want configured scope", refs)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "Envelope Index unavailable") {
		t.Fatalf("fallback notices = %v, want unavailable notice", notices)
	}
}

func TestExplicitMessageRefsAttachIndexedEnvelopeButPreserveActionScope(t *testing.T) {
	envelope := mail.Message{ID: "42", Account: "Work", Mailbox: "INBOX", Sender: "sender@example.com", Subject: "Subject", DateSent: "2026-08-29T00:00:00Z", MessageSize: 42}
	refs := explicitMessageRefs([]string{"42"}, "Work", "All Mail", map[string]mail.MessageLocation{
		"42": {ID: "42", Account: "Work", Mailbox: "INBOX", Envelope: envelope},
	})
	if len(refs) != 1 || refs[0].Account != "Work" || refs[0].Mailbox != "All Mail" || refs[0].Envelope == nil || refs[0].Envelope.Subject != "Subject" {
		t.Fatalf("refs = %+v, want explicit All Mail with indexed envelope", refs)
	}
}

func TestExplicitMessageRefsKeepExplicitScopeWhenIndexIsMissingOrAnotherAccount(t *testing.T) {
	for _, located := range []map[string]mail.MessageLocation{
		nil,
		{"42": {ID: "42", Account: "Other", Envelope: mail.Message{ID: "42", Account: "Other", Subject: "wrong account"}}},
	} {
		refs := explicitMessageRefs([]string{"42"}, "Work", "All Mail", located)
		if len(refs) != 1 || refs[0].Account != "Work" || refs[0].Mailbox != "All Mail" || refs[0].Envelope != nil {
			t.Fatalf("refs = %+v, want explicit ref without cross-account envelope", refs)
		}
	}
}

func TestRequireAccountUsesLiveInventoryInsteadOfCachedAccounts(t *testing.T) {
	a := newApplication()

	homeDir := t.TempDir()
	binDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(binDir, "osascript"), []byte(`#!/bin/sh
printf '%s' '[{"id":"personal","name":"Personal","enabled":true},{"id":"work","name":"Work","enabled":true}]'
`), 0o755); err != nil {
		t.Fatalf("write fake osascript: %v", err)
	}

	c, err := cache.New()
	if err != nil {
		t.Fatalf("create cache: %v", err)
	}
	stale := []mail.Account{{ID: "personal", Name: "Personal", Enabled: true}}
	if err := c.Set("accounts", stale); err != nil {
		t.Fatalf("seed accounts cache: %v", err)
	}

	a.mailClient = mail.NewClient()
	if _, err := a.accountsCached(false, false); err != nil {
		t.Fatalf("read stale accounts cache: %v", err)
	}
	a.resolved = config.Resolved{}

	account, err := a.requireAccount()
	if account != "" {
		t.Fatalf("account = %q, want no implicit selection", account)
	}
	if err == nil || !strings.Contains(err.Error(), `"Personal", "Work"`) {
		t.Fatalf("requireAccount error = %v, want live account choice", err)
	}
}

// An unreadable Envelope Index is "read failed", never "absent": every ID
// resolver either falls back with a notice or returns an error that keeps the
// cause and is not classified not_found.
func TestIndexReadFailureNeverBecomesNotFound(t *testing.T) {
	indexErr := errors.New("index access denied")
	resolvers := map[string]func(a *application) error{
		"locateMessages": func(a *application) error {
			_, _, err := a.locateMessages([]string{"12345", "12346"})
			return err
		},
		"locateIndexed": func(a *application) error {
			_, err := a.locateIndexed([]string{"12345", "12346"})
			return err
		},
		"locateSelectedMessages": func(a *application) error {
			_, _, _, err := a.locateSelectedMessages([]string{"12345", "12346"})
			return err
		},
		"gmailLabelRequests": func(a *application) error {
			_, _, err := a.gmailLabelRequests([]string{"12345", "12346"})
			return err
		},
	}
	for name, resolve := range resolvers {
		for _, scoped := range []bool{false, true} {
			a := newApplication()
			a.resolved.Account = config.Value{Value: "Example Account", Source: config.SourceFlag}
			if scoped {
				a.resolved.Mailbox = config.Value{Value: "INBOX", Source: config.SourceFlag}
			}
			a.messageLocator = func([]string) (map[string]mail.MessageLocation, error) { return nil, indexErr }
			err := resolve(a)
			if err == nil {
				continue
			}
			if clierr.Classify(err).Code == clierr.CodeNotFound || !errors.Is(err, indexErr) {
				t.Errorf("%s (scoped=%v): index failure became %q without its cause: %v", name, scoped, clierr.Classify(err).Code, err)
			}
		}
	}
}
