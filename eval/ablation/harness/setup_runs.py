#!/usr/bin/env python3
"""Create 18 isolated replicate repos: fresh git init, one commit, no history."""
import json, os, random, secrets, shutil, subprocess
E = "/tmp/claude-0/s/647675118455/scratchpad/eval"
TEXTA = "/tmp/claude-0/s/647675118455/scratchpad/textA"
WORK = "/home/user/work"
random.seed(20261206)
assert not os.path.exists(WORK), WORK + " exists"
runs = []
for task in ("T1", "T2"):
    for cond in ("A", "B", "C"):
        for rep in (1, 2, 3):
            runs.append({"task": task, "cond": cond, "rep": rep, "id": secrets.token_hex(4)})
for r in runs:
    d = os.path.join(WORK, r["id"], "mail.app-cli")
    shutil.copytree(os.path.join(E, "trees", r["task"]), d)
    if r["cond"] == "A":
        shutil.copytree(TEXTA, d, dirs_exist_ok=True)
    elif r["cond"] == "B":
        shutil.copy(os.path.join(E, "text", "B_CLAUDE.md"), os.path.join(d, "CLAUDE.md"))
    env = dict(os.environ, GIT_AUTHOR_NAME="dev", GIT_AUTHOR_EMAIL="dev@example.com",
               GIT_COMMITTER_NAME="dev", GIT_COMMITTER_EMAIL="dev@example.com",
               GIT_AUTHOR_DATE="2026-11-01T00:00:00Z", GIT_COMMITTER_DATE="2026-11-01T00:00:00Z")
    for cmd in (["git", "init", "-q", "-b", "main"], ["git", "add", "-A"], ["git", "commit", "-q", "-m", "Import mail-app-cli"]):
        subprocess.run(cmd, cwd=d, check=True, env=env)
    r["dir"] = d
    r["start"] = subprocess.run(["git", "rev-parse", "HEAD"], cwd=d, capture_output=True, text=True).stdout.strip()
random.shuffle(runs)  # launch order randomized
json.dump(runs, open(os.path.join(E, "runs.json"), "w"), indent=1)
print(len(runs), "runs")
