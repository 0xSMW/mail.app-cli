#!/usr/bin/env python3
"""Run all replicates headless, 3 at a time, in the randomized order of runs.json."""
import json, os, subprocess, time
from concurrent.futures import ThreadPoolExecutor
E = "/tmp/claude-0/s/647675118455/scratchpad/eval"
os.makedirs(f"{E}/transcripts", exist_ok=True)
runs = json.load(open(f"{E}/runs.json"))
TOOLS = ["Read", "Edit", "Write", "Glob", "Grep", "Bash(go *)", "Bash(git *)", "Bash(gofmt *)", "Bash(ls *)",
         "Bash(cat *)", "Bash(grep *)", "Bash(sed -n *)", "Bash(find *)", "Bash(head *)", "Bash(tail *)", "Bash(wc *)"]
env = {k: v for k, v in os.environ.items() if k not in ("CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD", "CLAUDE_ADDITIONAL_DIRECTORIES")}

def run(r):
    out = f"{E}/transcripts/{r['id']}.jsonl"
    if os.path.exists(out) and os.path.getsize(out) > 0 and '"type":"result"' in open(out).read():
        return r["id"], "cached"
    prompt = open(f"{E}/tasks/{r['task']}/prompt.md").read()
    start = time.time()
    with open(out, "w") as f:
        p = subprocess.run(["timeout", "2700", "claude", "-p", "--model", "sonnet", "--setting-sources", "project",
                            "--strict-mcp-config", "--permission-mode", "acceptEdits", "--allowedTools", *TOOLS,
                            "--output-format", "stream-json", "--verbose"],
                           cwd=r["dir"], input=prompt, stdout=f, stderr=subprocess.STDOUT, text=True, env=env)
    with open(f"{E}/transcripts/{r['id']}.meta.json", "w") as f:
        json.dump({"exit": p.returncode, "wall_s": round(time.time() - start)}, f)
    return r["id"], p.returncode

with ThreadPoolExecutor(3) as pool:
    for rid, code in pool.map(run, runs):
        print(time.strftime("%H:%M:%S"), rid, code, flush=True)
print("ALL DONE")
