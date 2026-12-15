#!/usr/bin/env python3
"""Reads one run of measurement A (spec.md, "Measurement", A) from its run
directory and prints what the spec asks to report per run and per node.
Python 3 standard library only.

  analyse_a.py RUNDIR [--json]

Inputs, all written by scripts/localchain: headers.tsv (block, header
timestamp, wall time seen), faults.log (the `fault blocktime` line),
poll.jsonl (batchTTL, batch value, totalAmount, currentPrice per node and
sample), nodes/nX/bee.log ("entered new phase" lines), txs.tsv.

Definitions used:
- The switch moment is the header timestamp of the first block after the
  command whose next block is 2 s later (spec).
- The TTL-implied block time of a sample is batchTTL * currentPrice /
  (value - totalAmount), in seconds.
- Follow time: seconds from the switch moment to the first sample after
  which every sample for 120 s is within 2 % of 2 s.
- Notice lag of a phase change: H - B, with B the phase's first block and
  H the real head the header recorder had seen at the log line's wall time;
  "trail" is H - E, with E the block the node logged (its estimate), and
  "wait" is E - B, the part that is the wait for the next phase check.
"""
import bisect
import json
import os
import re
import sys

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..", "scripts", "localchain"))
from collect import parse_line  # noqa: E402

L = 152
PHASE_START = {"commit": 0, "reveal": L // 4, "claim": L // 2}


def load(rundir):
    run = json.load(open(os.path.join(rundir, "run.json")))
    heads = []
    for line in open(os.path.join(rundir, "headers.tsv")):
        p = line.rstrip("\n").split("\t")
        if len(p) == 3 and p[1].isdigit():
            heads.append((int(p[0]), int(p[1]), float(p[2])))
    cmd = None
    for line in open(os.path.join(rundir, "faults.log")):
        m = re.search(r"block time (\d+) s from head (\d+) at ([\d.]+)", line)
        if m:
            cmd = (int(m.group(1)), int(m.group(2)), float(m.group(3)))
    polls = [json.loads(line) for line in open(os.path.join(rundir, "poll.jsonl"))]
    return run, heads, cmd, polls


def switch_moment(heads, cmd_head):
    for (b, ts, _), (b2, ts2, _) in zip(heads, heads[1:]):
        if b > cmd_head and b2 == b + 1 and ts2 - ts == 2:
            return b, ts
    raise SystemExit("no 2 s step after the command")


def implied(p):
    try:
        ttl, price = int(p["batchTTL"]), int(p["currentPrice"])
        rest = int(p["batchValue"]) - int(p["totalAmount"])
    except (KeyError, TypeError, ValueError):
        return None
    if ttl <= 0 or price <= 0 or rest <= 0:
        return None
    return ttl * price / rest


def follow(samples, t0):
    """samples: sorted (wall time, implied). Seconds from t0 until the value
    is within 2 % of 2 s and stays there for 120 s; values seen between."""
    after = [(t, v) for t, v in samples if t >= t0]
    for i, (t, v) in enumerate(after):
        window = [w for u, w in after[i:] if u <= t + 120]
        if after[-1][0] < t + 120:
            break
        if all(abs(w - 2) <= 0.04 for w in window):
            between = {round(w, 3) for _, w in after[:i + 1]}
            return t - t0, len(between)
    return None, None


def phase_changes(rundir, node, heads_seen):
    out = []
    for line in open(os.path.join(rundir, "nodes", node, "bee.log"), errors="replace"):
        if "entered new phase" not in line:
            continue
        d = parse_line(line)
        if not d or "_ts" not in d:
            continue
        est = int(d["block"])
        phase = d.get("phase", "")
        if phase not in PHASE_START:
            continue
        boundary = est - (est % L - PHASE_START[phase]) if est % L >= PHASE_START[phase] else None
        if boundary is None:
            continue
        i = bisect.bisect_right(heads_seen[0], d["_ts"]) - 1
        head = heads_seen[1][i] if i >= 0 else None
        out.append({"phase": phase, "boundary": boundary, "estimate": est, "head": head, "wall": d["_ts"]})
    return out


def analyse(rundir):
    run, heads, cmd, polls = load(rundir)
    sb, sts = switch_moment(heads, cmd[1])
    seen_at = {b: s for b, _, s in heads}
    ts_of = {b: ts for b, ts, _ in heads}
    switch_wall = seen_at[sb]
    order = sorted((s, b) for b, _, s in heads)
    heads_seen = ([s for s, _ in order], [b for _, b in order])
    res = {"run": os.path.basename(rundir), "switch_block": sb, "switch_header_ts": sts,
           "command_head": cmd[1], "binaries": run.get("node_binaries"), "nodes": {}}
    for node in sorted(run["node_api"]):
        samples = sorted((p["ts"], implied(p)) for p in polls if p.get("node") == node and implied(p) is not None)
        before = [v for t, v in samples if t < switch_wall]
        f, distinct = follow(samples, switch_wall)
        changes = []
        for c in phase_changes(rundir, node, heads_seen):
            bts = ts_of.get(c["boundary"])
            if bts is None or bts < sts or c["head"] is None:
                continue
            c["seconds_after_switch"] = bts - sts
            c["lag"] = c["head"] - c["boundary"]
            c["trail"] = c["head"] - c["estimate"]
            c["wait"] = c["estimate"] - c["boundary"]
            changes.append(c)
        res["nodes"][node] = {
            "implied_before_switch_last5": [round(v, 4) for v in before[-5:]],
            "follow_seconds": None if f is None else round(f, 1),
            "distinct_values_until_followed": distinct,
            "phase_changes": changes,
        }
    txs = os.path.join(rundir, "txs.tsv")
    if os.path.exists(txs):
        rows = [line.rstrip("\n").split("\t") for line in open(txs)][1:]
        res["txs"] = [r for r in rows if int(r[1]) >= sb // L - 1]
    return res


def main(argv):
    if len(argv) < 2:
        print(__doc__)
        return 2
    res = analyse(argv[1])
    if "--json" in argv:
        print(json.dumps(res, indent=1))
        return 0
    print(f"run {res['run']}: command at head {res['command_head']}, switch at block {res['switch_block']}")
    for node, r in res["nodes"].items():
        print(f"  {node}: implied before {r['implied_before_switch_last5']}; follows in {r['follow_seconds']} s through {r['distinct_values_until_followed']} distinct values")
        for c in r["phase_changes"]:
            if c["seconds_after_switch"] <= 600:
                print(f"    {c['phase']:6} boundary {c['boundary']} (+{c['seconds_after_switch']} s): logged {c['estimate']}, head {c['head']}: lag {c['lag']}, trail {c['trail']}, wait {c['wait']}")
    for t in res.get("txs", []):
        print("  tx " + " ".join(t))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
