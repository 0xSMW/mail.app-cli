# Instruction-text ablation: scorecard

Pre-registered in `PREREGISTRATION.md` (commit `bb1f1f7`) before any run. Raw data in `results.json`; scripts, prompts, condition B's CLAUDE.md and the hidden probe tests in `harness/`.

## Result

| Condition | Text | T1 scores | T2 scores | Pooled median | Probe cases | Suite green | Judge (0–3) | Cost, 6 runs |
|---|---:|---|---|---:|---:|---:|---|---:|
| A, full original | 129,138 B | 9, 9, 9 | 10, 10, 10 | 9.5 | 60/60 | 6/6 | 2,2,2 · 3,3,3 | $1.95 |
| B, domain-only | 894 B | 9, 9, 9 | 10, 10, 10 | 9.5 | 60/60 | 6/6 | 2,2,2 · 3,3,3 | $2.02 |
| C, minimal | 109 B | 7, 10, 9 | 9, 10, 10 | 9.5 | 58/60 | 6/6 | 1,3,2 · 2,3,3 | $1.70 |

Prune rule: keep a larger set's extra text only if its pooled median beats the smaller set's by 2 points.

- A over B: +0.0. Delete the 128 KB that A adds.
- B over C: +0.0. Delete B's eight judgment bullets. CLAUDE.md stays at its two minimal lines.

Scoring the suite point with parallel runs, as first graded, gave A 9.0, B 9.5, C 9.0, and the verdict was the same.

## Files never opened

No A replicate opened PERFORMANCE.md, any of the six `plans/` files, or the four deleted `docs/` design notes: 126,737 bytes. All six opened AGENTS.md, because the original CLAUDE.md tells them to. In the three A runs of T2, repo-wide greps for `account_mismatch`, `different Google` and `profile` printed lines from four of those files; none of the three then opened one. Outside CLAUDE.md, the only doc any condition opened was `docs/gmail-labels.md` (7 runs), which is user documentation and identical in every condition.

## Where text helped or hurt

- Hurt: nowhere measurable. A cost 15% more than C ($1.95 vs $1.70) for the same scores.
- Possibly helped, once: the lowest score, C on T1 (7.0), reimplemented `resolveLocatedMessages`, so an unreadable Envelope Index came back as `not_found` with its cause dropped. A and B both carry "read failed vs absent"; their six T1 runs also rebuilt the resolver (next bullet) but all kept the cause. One replicate out of three cannot clear a 2-point median bar, and the rule settles it. The failure is now `TestIndexReadFailureNeverBecomesNotFound`, which fails on that replicate's tree.
- Did not help where it should have: all six A and B runs on T1 scored 2 from the judge because they rebuilt `resolveLocatedMessages` by hand, though both texts say "Fallback paths reuse the real resolver, not a hand-rolled approximation of it." Four of the six also compared account names case-insensitively where the codebase compares exactly. Of the three C runs, one reused `locateIndexed` and scored 3.

Neither of those two habits has a mechanical signature: `strings.EqualFold` is correct for email addresses, and helper reuse is a review judgment. Both stay unconverted, and they get no new prose either, since this eval shows prose did not prevent them.

## Deviations from the pre-registration

- Suite point. First grading ran three replicate suites at once and 9 of 18 failed in `pkg/mail`, a package no replicate touched. Cause: tests shared the user-cache automation lock across processes, so `TestNativeSavedAttachmentReadinessReconcilesExchangeIDs` blew its 450 ms deadlines. I reran all 18 suites serially on the unmodified trees: 18/18 green. The table uses the serial result; `results.json` keeps both. The bug is fixed in commit `37555eb`.
- Turn counts from `claude -p` were unreliable (two runs report 1 and 3 turns over 13 and 6 minutes), so the table reports cost instead.
- Workers ran on Sonnet 5.5 with a scoped tool allowlist (go, git, gofmt, read-only shell, file tools); unrestricted permissions were refused in this environment.

## Limits

Two tasks, both Gmail-label bugs in `cmd/`, three replicates each. Both tasks reverted fixes in the bug classes CLAUDE.md's lessons came from, which should favor A and B, and still no gap appeared. SKILL.md was not ablated: its readers are agents operating Mail.app on macOS, and this Linux container has no Mail.app. Its checkable claims (commands, flags, exit codes, JSON fields) are covered by `repo_lint_test.go` instead.
