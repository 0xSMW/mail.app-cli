Bug report: `labels auth status` and `doctor --gmail` report `account_mismatch` for working alias credentials.

My Mail.app account "Example Account" has two addresses, old@example.com and current@example.com. Gmail credentials are stored in Keychain under old@example.com, and Google's profile for them returns current@example.com. The label commands (`labels add`, `labels remove`) accept these credentials and work. But `mail-app-cli labels auth status -a "Example Account"` and `mail-app-cli doctor --gmail -a "Example Account"` report `account_mismatch` and exit nonzero, with or without `--email old@example.com`.

Make the status check agree with what the label commands accept, while still reporting credentials that belong to a different Google account. Update user-facing help and docs to match. Add tests and keep `go test ./...` passing. Commit your work with git when you are done. Do not ask questions; make reasonable decisions and proceed.
