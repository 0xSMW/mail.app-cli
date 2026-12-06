# mail-app-cli

Go CLI over macOS Mail.app. `go test ./...` and `.github/workflows/ci.yml` are the contract.

Mail judgment the checks cannot see:

- Never guess a mutation target; an ID missing from a healthy index fails closed.
- Verification must separate "read failed" from "absent"; never collapse an error into success.
- Once side effects happen, supplemental failures become notices; they never replace the receipt.
- Identity and not-found answers bypass long-lived caches; stale lists misroute commands.
- Fallback paths reuse the real resolver, not a hand-rolled approximation of it.
- Submission acceptance is not delivery; a sync request is not completed synchronization.
- Never replay the original ID after a timeout or ID change; never replace an archive failure with deletion.
- Docs, fixtures, and release notes are user-facing: fictional data only, no verification evidence.
