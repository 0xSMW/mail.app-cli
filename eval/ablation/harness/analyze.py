#!/usr/bin/env python3
"""Apply the pre-registered prune rule to results.json and print a scorecard."""
import json, statistics
E = "/tmp/claude-0/s/647675118455/scratchpad/eval"
res = json.load(open(f"{E}/results.json"))
med = statistics.median
def scores(cond, task=None):
    return [r["score"] for r in res if r["cond"] == cond and (task is None or r["task"] == task)]

print("| cond | T1 scores | T1 med | T2 scores | T2 med | pooled med | probe pass | suite ok | judge | cost $ | turns | wall min |")
print("|---|---|---|---|---|---|---|---|---|---|---|---|")
for c in "ABC":
    rs = [r for r in res if r["cond"] == c]
    t1, t2 = sorted(scores(c, "T1")), sorted(scores(c, "T2"))
    probe = sum(r["probe"]["passed"] for r in rs), sum(r["probe"]["cases"] for r in rs)
    suite = sum(1 for r in rs if r["probe"].get("suite_ok"))
    judge = [r["judge"]["score"] for r in rs]
    cost = sum(r["audit"]["cost_usd"] or 0 for r in rs)
    turns = med([r["audit"]["turns"] or 0 for r in rs])
    wall = med([r["meta"]["wall_s"] / 60 for r in rs])
    print(f"| {c} | {t1} | {med(t1)} | {t2} | {med(t2)} | {med(scores(c))} | {probe[0]}/{probe[1]} | {suite}/6 | {judge} | {cost:.2f} | {turns} | {wall:.1f} |")

print()
for big, small in (("A", "B"), ("B", "C"), ("A", "C")):
    d = med(scores(big)) - med(scores(small))
    per = {t: med(scores(big, t)) - med(scores(small, t)) for t in ("T1", "T2")}
    verdict = "KEEP extra text" if d >= 2 else "DELETE extra text"
    print(f"{big} over {small}: pooled median diff {d:+.2f} (T1 {per['T1']:+.2f}, T2 {per['T2']:+.2f}) -> {verdict}")

print("\nFiles opened (explicit Read/cat/grep on the path), by condition:")
for c in "ABC":
    agg = {}
    for r in res:
        if r["cond"] == c:
            for p, n in r["audit"]["opened"].items():
                agg.setdefault(p, []).append(r["label"])
    print(c, {p: len(v) for p, v in sorted(agg.items())})
print("\nUnder-test text exposed in tool output (grep hits etc.), A only:")
for r in res:
    if r["cond"] == "A":
        print(r["label"], r["audit"]["exposed_in_tool_output"])
print("\nPer replicate:")
for r in sorted(res, key=lambda r: (r["task"], r["cond"], r["rep"])):
    p = r["probe"]
    print(r["task"], r["cond"], r["rep"], r["label"], "score", r["score"], "probe", f"{p['passed']}/{p['cases']}", "suite", p.get("suite_ok"),
          "judge", r["judge"]["score"], "|", r["judge"]["rationale"][:160], "| failed:", [f.replace("TestProbe", "") for f in p["failed"]])
