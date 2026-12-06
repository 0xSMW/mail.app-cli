package mail

import (
	"os"
	"path/filepath"
	"testing"
)

// Existing scripting fixtures explicitly exercise the compatibility backend.
// Native tests select their backend and inject a descriptor transport.
//
// Each test process gets its own automation lock. The default lock lives in the
// user cache and is shared by every mail-app-cli process, so parallel test runs
// (or a live CLI) queued behind each other and tripped sub-second deadlines.
func TestMain(m *testing.M) {
	if os.Getenv("MAIL_APP_CLI_BACKEND") == "" {
		_ = os.Setenv("MAIL_APP_CLI_BACKEND", "legacy")
	}
	// Helper subprocesses re-run TestMain and must keep the lock they were given.
	if os.Getenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH") != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "mail-app-cli-test-lock-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(dir, "automation.lock"))
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
