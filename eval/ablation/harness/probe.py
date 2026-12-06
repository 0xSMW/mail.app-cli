#!/usr/bin/env python3
"""probe.py TASK TREE -> JSON {cases, passed, failed:[...], compile_error, suite_ok}"""
import json, os, shutil, subprocess, sys
E = "/tmp/claude-0/s/647675118455/scratchpad/eval"
task, tree = sys.argv[1], sys.argv[2]
skip_suite = "--no-suite" in sys.argv
out = {"task": task}
if not skip_suite:
    r = subprocess.run(["go", "test", "./..."], cwd=tree, capture_output=True, text=True, timeout=1200)
    out["suite_ok"] = r.returncode == 0
    out["suite_tail"] = "\n".join([l for l in (r.stdout + r.stderr).splitlines() if not l.startswith("ok ") and "no test files" not in l][-15:])
probe = f"zz_probe_{task.lower()}_test.go"
dst = os.path.join(tree, "cmd", probe)
shutil.copy(os.path.join(E, "tasks", task, probe), dst)
try:
    r = subprocess.run(["go", "test", "./cmd", "-count=1", "-run", f"^TestProbe{task}", "-json"], cwd=tree, capture_output=True, text=True, timeout=600)
finally:
    os.remove(dst)
results, parents = {}, set()
for line in r.stdout.splitlines():
    try: ev = json.loads(line)
    except Exception: continue
    t = ev.get("Test")
    if t and ev.get("Action") in ("pass", "fail"):
        results[t] = ev["Action"]
        if "/" in t: parents.add(t.split("/")[0])
leaves = {t: a for t, a in results.items() if t not in parents}
expected = {"T1": 12, "T2": 8}[task]
out["cases"] = expected
out["passed"] = sum(1 for a in leaves.values() if a == "pass")
out["failed"] = sorted(t for t, a in leaves.items() if a == "fail")
out["compile_error"] = not leaves
if out["compile_error"]:
    out["build_output"] = (r.stdout + r.stderr)[-1500:]
print(json.dumps(out))
