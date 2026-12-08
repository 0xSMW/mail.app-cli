package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/0xSMW/mail.app-cli/v3/pkg/mail"
)

func TestDraftsListFindsLocalizedMailbox(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is required to run the Mail automation fixture")
	}
	fixture, err := filepath.Abs("../pkg/mail/testdata/legacy_drafts_mock.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("MAIL_APP_CLI_DISABLE_ENVELOPE_INDEX", "1")
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(dir, "automation.lock"))
	t.Setenv("MAIL_APP_CLI_DRAFT_FIXTURE_NODE", node)
	t.Setenv("MAIL_APP_CLI_DRAFT_FIXTURE_SCRIPT", fixture)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	bridge := "#!/bin/sh\nexec \"$MAIL_APP_CLI_DRAFT_FIXTURE_NODE\" \"$MAIL_APP_CLI_DRAFT_FIXTURE_SCRIPT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "osascript"), []byte(bridge), 0755); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := run(t, "drafts", "list", "-a", "Workspace", "--limit", "1", "--backend", "legacy", "--json")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	var envelope struct {
		Data []mail.Message `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Data) != 1 || envelope.Data[0].ID != "42" || envelope.Data[0].Account != "Workspace" || envelope.Data[0].Mailbox != "Bozze" {
		t.Fatalf("unexpected drafts: %+v", envelope.Data)
	}
}
