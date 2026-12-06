#!/usr/bin/env python3
"""Rerun each replicate's go test ./... serially (no lock contention); keep both results."""
import json, subprocess
E = "/tmp/claude-0/s/647675118455/scratchpad/eval"
res = json.load(open(f"{E}/results.json"))
runs = {r["id"]: r for r in json.load(open(f"{E}/runs.json"))}
for r in res:
    p = subprocess.run(["go", "test", "-count=1", "./..."], cwd=runs[r["id"]]["dir"], capture_output=True, text=True, timeout=1200)
    r["probe"]["suite_ok_parallel"] = r["probe"]["suite_ok"]
    r["probe"]["suite_ok"] = p.returncode == 0
    if p.returncode:
        r["probe"]["suite_tail_serial"] = "\n".join(l for l in (p.stdout + p.stderr).splitlines() if l.startswith(("---", "FAIL", "#")))[-800:]
    pr = r["probe"]
    r["score_parallel_suite"] = r["score"]
    r["score"] = round(6 * pr["passed"] / pr["cases"] + (1 if pr["suite_ok"] else 0) + (r["judge"]["score"] or 0), 2)
    print(r["label"], r["cond"], pr["suite_ok_parallel"], "->", pr["suite_ok"], r["score"], flush=True)
json.dump(res, open(f"{E}/results.json", "w"), indent=1)
