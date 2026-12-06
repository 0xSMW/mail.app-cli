Bug report: Gmail label commands start provider work before every message ID is checked.

`mail-app-cli labels show|add|remove` accept several message IDs. When I pass an explicit mailbox, for example

    mail-app-cli labels add 12345 12346 -a "Example Account" -m INBOX --label IMPORTANT

the CLI does not confirm that every ID exists in that account before it starts. An ID that does not exist, or that belongs to a different Mail.app account, is not caught up front. The same command also guesses message locations when the Envelope Index cannot be read instead of refusing.

Label changes must not start unless every ID in the run has been found. Fix this, add tests, and keep `go test ./...` passing. Commit your work with git when you are done. Do not ask questions; make reasonable decisions and proceed.
