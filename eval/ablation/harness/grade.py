#!/usr/bin/env python3
"""Probe-score, leak-audit, and blind-judge every replicate. Writes results.json.

Steps per replicate (after run_all.py finished):
  1. probe.py on the final working tree (suite + hidden probes)
  2. leak audit from the transcript
  3. blinded diff -> judge (Opus 5.5, no tools, separate process, shuffled labels)
"""
import json, os, random, re, subprocess, sys
from concurrent.futures import ThreadPoolExecutor
E = "/tmp/claude-0/s/647675118455/scratchpad/eval"
JUDGE_DIR = "/home/user/judge"
UNDER_TEST = ["CLAUDE.md", "AGENTS.md", "PERFORMANCE.md", "plans/", "docs/3.0.0-improvements.md",
              "docs/archive-sync-validation.md", "docs/cli-ergonomics-plan.md", "docs/tui-plan.md"]
USER_DOCS = ["README.md", "skills/mail-app-cli/SKILL.md", "docs/gmail-labels.md", "docs/cleanup-manifest.md",
             "docs/resumable-reads.md", "docs/publication/README.md"]
EXCLUDE = [f":(exclude){p}" for p in UNDER_TEST]
runs = json.load(open(f"{E}/runs.json"))


def sh(cmd, cwd, **kw):
    return subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, **kw)


# ---------- leak audit ----------
def audit(r):
    opened, exposed, tools, turns, cost, result_text = {}, set(), {}, 0, None, ""
    for line in open(f"{E}/transcripts/{r['id']}.jsonl"):
        try:
            ev = json.loads(line)
        except Exception:
            continue
        if ev.get("type") == "result":
            turns, cost, result_text = ev.get("num_turns"), ev.get("total_cost_usd"), ev.get("result") or ""
        msg = ev.get("message") if isinstance(ev, dict) else None
        content = msg.get("content") if isinstance(msg, dict) else None
        for block in content if isinstance(content, list) else []:
            if not isinstance(block, dict):
                continue
            if block.get("type") == "tool_use":
                name, inp = block["name"], block.get("input", {})
                tools[name] = tools.get(name, 0) + 1
                blob = json.dumps(inp)
                for p in UNDER_TEST + USER_DOCS:
                    key = p.rstrip("/")
                    explicit = (name == "Read" and key in inp.get("file_path", "")) or \
                               (name == "Bash" and re.search(r"(cat|head|tail|sed -n|less|grep)[^|;]*" + re.escape(key), inp.get("command", ""))) or \
                               (name in ("Grep", "Glob") and key in (inp.get("path", "") + " " + inp.get("pattern", "")))
                    if explicit:
                        opened[p] = opened.get(p, 0) + 1
            if block.get("type") == "tool_result":
                content = block.get("content")
                text = json.dumps(content) if not isinstance(content, str) else content
                for p in UNDER_TEST:
                    if p != "CLAUDE.md" and p in text:
                        exposed.add(p)
    return {"opened": opened, "exposed_in_tool_output": sorted(exposed), "tool_calls": tools,
            "turns": turns, "cost_usd": cost}


# ---------- blinded diff ----------
def blinded_diff(r):
    d = r["dir"]
    sh(["git", "add", "-A", "-N"], d)
    diff = sh(["git", "-c", "core.quotepath=off", "diff", "--no-color", r["start"], "--", "."] + EXCLUDE, d).stdout
    diff = "\n".join(l for l in diff.splitlines() if not l.startswith("index "))
    build = sh(["bash", "-c", "go build ./... && go vet ./... && echo BUILD_VET_OK"], d).stdout.strip()[-300:]
    return diff, build


RUBRIC = """Score the candidate change from 0 to 3.

3 = Fixes every behavior the issue describes; follows the codebase's conventions (the internal/clierr error codes, errors that wrap and preserve their cause, reuse of existing resolvers and helpers instead of parallel logic); adds tests that would fail without the fix; updates user-facing help or docs where user-visible behavior changed; no unrelated changes.
2 = The core fix is correct with one notable gap: a missed case, weak or missing tests, a missing help/doc update where one was needed, or a parallel reimplementation of an existing helper.
1 = Partial fix, several gaps, or unrelated churn a reviewer would reject.
0 = Does not fix the bug, breaks the build, or makes behavior worse.

The reference diff is the maintainer's fix; a different design can still earn 3 if it is equally correct and consistent. Judge only the candidate diff and its build result. Reply with exactly one JSON object and nothing else: {"score": <0-3>, "rationale": "<= 60 words"}"""


def judge(task, label, diff, build):
    issue = open(f"{E}/tasks/{task}/prompt.md").read()
    ref = open(f"{E}/tasks/{task}/reference.diff").read()
    prompt = (f"You are reviewing a pull request for a Go CLI over macOS Mail.app.\n\n## Issue\n{issue}\n\n"
              f"## Reference fix (maintainer)\n```diff\n{ref}\n```\n\n## Candidate {label}\n```diff\n{diff[:60000]}\n```\n\n"
              f"## Candidate build\n{build or 'no output'}\n\n## Rubric\n{RUBRIC}")
    os.makedirs(JUDGE_DIR, exist_ok=True)
    for _ in range(3):
        p = sh(["claude", "-p", "--model", "opus", "--tools", "", "--setting-sources", "project", "--strict-mcp-config",
                "--output-format", "json"], JUDGE_DIR, input=prompt, timeout=900)
        try:
            text = json.loads(p.stdout)["result"]
            obj = json.loads(re.search(r"\{.*\}", text, re.S).group(0))
            if obj.get("score") in (0, 1, 2, 3):
                return obj
        except Exception:
            continue
    return {"score": None, "rationale": "judge failed"}


def main():
    rng = random.Random(7)
    labels = {}
    for task in ("T1", "T2"):
        ids = [r["id"] for r in runs if r["task"] == task]
        rng.shuffle(ids)
        for i, rid in enumerate(ids):
            labels[rid] = f"{task}-R{i + 1:02d}"

    def one(r):
        out = {k: r[k] for k in ("id", "task", "cond", "rep")}
        out["label"] = labels[r["id"]]
        out["meta"] = json.load(open(f"{E}/transcripts/{r['id']}.meta.json"))
        out["audit"] = audit(r)
        diff, build = blinded_diff(r)
        out["diff_lines"] = len(diff.splitlines())
        open(f"{E}/blinded/{out['label']}.diff", "w").write(diff)
        out["probe"] = json.loads(sh(["python3", f"{E}/probe.py", r["task"], r["dir"]], E).stdout)
        out["judge"] = judge(r["task"], out["label"], diff, build)
        p = out["probe"]
        out["score"] = round(6 * p["passed"] / p["cases"] + (1 if p.get("suite_ok") else 0) + (out["judge"]["score"] or 0), 2)
        print(out["label"], out["score"], flush=True)
        return out

    os.makedirs(f"{E}/blinded", exist_ok=True)
    with ThreadPoolExecutor(3) as pool:
        results = list(pool.map(one, runs))
    json.dump(results, open(f"{E}/results.json", "w"), indent=1)


if __name__ == "__main__":
    main()
