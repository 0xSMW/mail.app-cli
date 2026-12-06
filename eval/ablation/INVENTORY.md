# Agent-facing text inventory (before the prune)

Sizes are bytes at `36e230c`. Classes: restates (code, tests, or `.surface` already say it), enforceable (now a check), judgment (code cannot say it), stale (shipped plan, contradicted claim, or past-run evidence), user doc (how-to for people and runtime agents).

| File | Bytes | Verdict | Where its content went |
|---|---:|---|---|
| CLAUDE.md | 1,956 | 8 of 19 lessons restate existing tests, 4 became new checks, 7 are judgment | Judgment candidates went to condition B; see the scorecard |
| AGENTS.md | 445 | Surface rule restates `TestSurfaceSnapshot`, whose failure prints the regen command; release rule is judgment; plans pointer died with the plans | Deleted |
| skills/mail-app-cli/SKILL.md | 14,397 | Shipped product: embedded with `go:embed`, printed by `skill`, installed by `skill install`. Commands, flags, exit codes and JSON fields are now checked | Kept, lint-covered |
| README.md | 42,930 | User doc | Kept, lint-covered; stale plan pointer removed |
| docs/gmail-labels.md | 12,967 | User doc | Kept; status table checked against `gmail.AuthStatuses()`; gained the receipt-baseline rule from a deleted plan |
| docs/cleanup-manifest.md | 4,189 | User doc | Kept, lint-covered |
| docs/resumable-reads.md | 5,252 | User doc | Kept, lint-covered |
| docs/publication/README.md | 4,335 | User doc for the screenshot set | Kept, lint-covered |
| docs/cli-ergonomics-plan.md | 15,606 | Stale 2.0 plan; cites a missing `cmd/output.go:26`; real account name in examples | Deleted |
| docs/tui-plan.md | 10,214 | Stale; documents a `show --open` flag that does not exist | Deleted |
| docs/3.0.0-improvements.md | 8,293 | Release notes for a superseded version | Deleted |
| docs/archive-sync-validation.md | 9,245 | Operator runbook that duplicates the script's argparse | Deleted; no-replay rule moved into the script docstring |
| PERFORMANCE.md | 5,413 | Describes the 2.x JXA path; benchmark numbers from past runs | Deleted |
| plans/native-mail-v3-refactor.md | 34,320 | 56 shipped checkboxes, a 17 KB progress log, private hostname and automation names | Deleted |
| plans/enhancements-roadmap.md | 15,112 | Every row shipped; two claims contradicted by code | Deleted |
| plans/native-mail-v3-validation.md | 7,977 | Past-run latency tables | Deleted |
| plans/tars-real-world-reliability.md | 7,753 | 47 open boxes, most shipped under other names or contradicted | Deleted |
| plans/gmail-labels-validation.md | 6,466 | Past-run evidence | Deleted; receipt-baseline rule moved to docs/gmail-labels.md |
| plans/native-mail-v3.md | 6,338 | Boundaries restate code; two judgment lines | Deleted |

No `.cursor/` rules and no repo-level `.claude/skills` exist.

## CLAUDE.md lessons, one by one

| Lesson | Class | Check |
|---|---|---|
| Build from a fresh clone | enforceable | CI checkout; `TestEmbeddedFilesAreTracked` |
| Anchor gitignore names | enforceable | `TestGitignoreMatchesNoTrackedFile` |
| No live inbox data in docs | enforceable (emails) + judgment (names) | `TestTrackedTextUsesReservedEmailDomains`; it found real sender domains and a real account name in tests |
| Never guess a mutation target | judgment; one site tested | `TestResolveLocatedMessagesIndexMissFailsClosed` |
| Read failed vs absent | judgment | none |
| Notices never replace receipts | judgment; tested per command | `TestLabelsFailedReadbackRetainsReceiptInErrorEnvelope`, `TestSyncFailureWritesSingleFailedEnvelopeWithReceipt` |
| Validate jq after mutation | restates | `TestJQRuntimeFailureStopsAnnotatedMutationBeforeRunE`, `TestStateChangingCommandsRejectJQBeforeRun` |
| Identity bypasses caches | judgment; one site tested | `TestRequireAccountUsesLiveInventoryInsteadOfCachedAccounts` |
| Encode cache keys | judgment (generic) | none |
| Honor injected writers | enforceable | `TestNoDirectStdStreams` (found `messages batch --stdin` reading `os.Stdin`) |
| Idempotent entrypoints | restates | `TestRunResetsFlagsBetweenInvocations`, `TestRunConcurrentInvocationsKeepCommandsAndWritersIndependent` |
| Fallback reuses the real resolver | judgment | none |
| Substring error classification | judgment (generic) | none |
| Round-trip own outputs | restates | `TestParseImportMessagesAcceptsExportStdoutEnvelope` |
| Complete inventories | restates | `TestSurfaceSnapshot` includes help and completion |
| Uniform scope sources | restates | `TestConfigRoundTripAndPrecedence`, `TestRunPreRunErrorFallbackOutputPrecedence` |
| Fix findings fully, re-run reviewers | process judgment | none |
| Unit-test error paths with a fake | process judgment | none |
| Deferred findings need rationale | process judgment | none |
