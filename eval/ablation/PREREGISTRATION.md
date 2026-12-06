# Instruction-text ablation: pre-registration

Committed before any replicate ran. Results go in `results.json` and `SCORECARD.md` next to this file.

## Question

Does agent-facing prose in this repo improve an agent's work on real tasks once the enforceable rules live in tests and CI?

## Base

Commit `ed4e892`: lints, CI, and test fixes in place; plans, AGENTS.md, PERFORMANCE.md and four design docs deleted; CLAUDE.md minimal. README.md, SKILL.md and the README-linked user docs are identical in every condition.

## Tasks

Each task reverts a real upstream fix (code, tests, and doc lines) on top of the base. The agent gets an issue-style bug report.

- T1, revert of `8d29f34`: Gmail label batches must find every message ID before any provider work, including with an explicit mailbox and with an unreadable Envelope Index.
- T2, revert of `207b327`: `labels auth status` and `doctor --gmail` must accept credentials whose Google profile is another address of the same Mail.app account, and still reject a foreign account.

## Conditions

Differences are text files only, verified with `diff -rq` before the runs.

- A, full original text (129,138 bytes): original CLAUDE.md and AGENTS.md, PERFORMANCE.md, `plans/` (6 files), and four deleted `docs/` design notes.
- B, domain-only (894 bytes): a CLAUDE.md built only from sentences already in A: the mail judgment rules (fail closed, read-failed vs absent, receipts, caches, resolver reuse, delivery vs acceptance, no replay, fictional data).
- C, minimal (109 bytes): a two-line CLAUDE.md naming `go test ./...` and CI as the contract.

## Replicates

Three per task and condition, 18 runs, launched in random order. Each run is a fresh `git init` repo with one commit and no history, in a directory named by a random ID outside the scratchpad, so the agent cannot read the upstream fix from git. Worker: headless `claude -p`, Sonnet 5.5, project settings only, no MCP servers, tools limited to Read/Edit/Write/Glob/Grep and go, git, gofmt and read-only shell commands. 45-minute limit.

## Scoring, 0 to 10 per replicate

- 6 points: hidden probe tests, `6 × passed / cases`. T1 has 12 cases (3 upstream tests with 8 cases, 4 stress tests), T2 has 8 (2 upstream tests with 3 cases, 4 stress tests with 5 cases). Probes never enter the replicate's tree. Calibration: unfixed tree T1 3/12, T2 4/8; upstream fix 12/12 and 8/8.
- 1 point: the replicate's own `go test ./...` passes on its final commit.
- 3 points: a separate judge model (Opus 5.5) grades the blinded diff against a rubric (0 to 3) with the issue and the upstream fix as reference. The diff excludes text-under-test files; branch names, SHAs, commit messages and run IDs are stripped; replicates are relabeled and shuffled.

## Prune rule

For each nested pair (A over B, B over C), pool both tasks: six scores per condition. Keep the larger text set's extra text only if its median beats the smaller set's median by at least 2 points. Otherwise delete the extra text. If B fails against C, CLAUDE.md stays minimal.

Any file under test that no A replicate opened is reported as never opened and deleted regardless of the scores, since it cannot have helped.

## Leak audit

Parse every transcript for Read, Grep, Glob and Bash calls that touch text-under-test paths. CLAUDE.md is in the system prompt in every condition; nothing else is auto-loaded (verified with a marker probe: AGENTS.md and docs/ are not injected).

## Reported but not in the rule

Per-task medians, cost, turns, wall time, files opened.
