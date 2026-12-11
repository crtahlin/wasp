#!/usr/bin/env python3
"""Per-node, per-round collection for the local test chain.

Test tooling, see docs/agent-playbooks/local-test-chain.md. Python 3 standard
library only.

  collect.py poll RUNDIR STOPFILE   poll each node's API until STOPFILE exists:
                                    RUNDIR/poll.jsonl
  collect.py report RUNDIR          join node logs, RUNDIR/txs.tsv,
                                    RUNDIR/headers.tsv, RUNDIR/poll.jsonl and
                                    RUNDIR/roundcheck.tsv into
                                    RUNDIR/rounds.tsv and RUNDIR/summary.md

Rounds are the contract's rounds (block // L, with L the deployed length),
not the node's: on a chain whose length differs from the node's compiled-in
152, the two disagree, and the contract's is the one that decides.
"""
import bisect
import json
import os
import re
import sys
import time
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chainctl import phase_of  # noqa: E402

NOT_PLAYED_MESSAGES = (
    "play check failed after retries, skipping the round",
    "not playing in this round",
    "skipping round because node is not fully synced",
    "skipping round because node is unhealthy",
    "skipping round because node is frozen",
    "skipping round because node is evicting",
    "insufficient funds to play in next round",
    "the node's round disagrees with the redistribution contract's; not committing in this round",
    "not committing",
)

WINNER_REVERT = "0x6f118d82"  # NotClaimPhase()

_KV = re.compile(r'"([^"]+)"=("((?:[^"\\]|\\.)*)"|[^ ]+)')


def parse_line(line):
    """One wasp log line ("key"="value" pairs) into a dict. Returns None for a
    line that is not in that format."""
    d = {}
    for m in _KV.finditer(line.rstrip("\r\n")):
        k = m.group(1)
        v = m.group(3) if m.group(3) is not None else m.group(2)
        if m.group(3) is not None:
            v = v.replace('\\"', '"').replace("\\\\", "\\")
        d[k] = v
    if "msg" not in d:
        return None
    if "time" in d:
        try:
            whole, _, frac = d["time"].partition(".")
            d["_ts"] = time.mktime(time.strptime(whole, "%Y-%m-%d %H:%M:%S")) + float("0." + (frac or "0"))
        except ValueError:
            pass
    return d


class Heads:
    """Real head of the chain as seen at a wall-clock time, from headers.tsv."""

    def __init__(self, rows):
        rows = sorted((seen, block) for block, seen in rows)
        self.times = [r[0] for r in rows]
        self.blocks = [r[1] for r in rows]

    def at(self, ts):
        i = bisect.bisect_right(self.times, ts)
        return self.blocks[i - 1] if i else None


def read_headers(path):
    rows = []
    if os.path.exists(path):
        with open(path) as f:
            for line in f:
                parts = line.rstrip("\n").split("\t")
                if len(parts) == 3 and parts[1].isdigit():
                    rows.append((int(parts[0]), float(parts[2])))
    return rows


def read_tsv(path):
    if not os.path.exists(path):
        return []
    with open(path) as f:
        lines = f.read().splitlines()
    if not lines:
        return []
    keys = lines[0].split("\t")
    return [dict(zip(keys, line.split("\t"))) for line in lines[1:]]


def empty_row(node, rnd):
    return {
        "node": node, "round": rnd,
        "noticed_commit": "", "noticed_reveal": "", "noticed_claim": "",
        "commit": "", "reveal": "", "claim": "",
        "played": "no", "not_played_reason": "",
        "winner_check_reverts": 0, "winner_check_retries": 0,
        "round_disagreement": 0,
        "learned_length": "n/a", "length_source": "n/a",
        "round_check": "", "batch_ttl": "", "sample_seconds": "",
        "budget_warning": "n/a",
    }


def build_rows(length, logs, txs, heads, polls, checks):
    """logs: {node: [parsed log dicts]}; txs: txs.tsv rows; heads: Heads;
    polls: poll.jsonl records; checks: {round: "ok"|"MISMATCH"}.
    Returns rows keyed (node, round)."""
    rows = {}

    def row(node, rnd):
        return rows.setdefault((node, rnd), empty_row(node, rnd))

    for node, entries in logs.items():
        for d in entries:
            msg = d["msg"]
            real = heads.at(d["_ts"]) if "_ts" in d and heads else None
            if msg == "entered new phase" and d.get("block", "").isdigit():
                b = int(d["block"])
                r = row(node, b // length)
                # The node's estimated block, its offset into the contract
                # round, the contract's phase there and the real head then.
                cell = f"{b}(+{b % length},{phase_of(b, length)},head={real if real is not None else '?'})"
                key = "noticed_" + d.get("phase", "")
                if key in r and not r[key]:
                    r[key] = cell
                continue
            if real is None:
                continue
            r = row(node, real // length)
            err = d.get("error", "")
            if msg in ("phase failed", "winner check failed after retries") and WINNER_REVERT in err:
                r["winner_check_reverts"] += 1
            elif msg == "winner check failed, asking again after one block":
                r["winner_check_retries"] += 1
            elif msg.startswith("the node's round disagrees"):
                r["round_disagreement"] += 1
            elif msg == "produced sample":
                # The sample for round n is taken in the claim phase of n-1.
                r2 = row(node, real // length + 1)
                r2["sample_seconds"] = r2["sample_seconds"] or "logged"
            if msg == "phase failed" and "IsPlaying" in err:
                # The play check for round n runs in the claim phase of n-1;
                # on a new chain it reverts until block 2L (section 7 of the
                # chain-profile spec).
                rr = row(node, real // length + (1 if phase_of(real, length) == "claim" else 0))
                why = "play check reverted: " + ("arithmetic underflow (Panic 0x11)" if "0x11" in err else err[-60:])
                if why not in rr["not_played_reason"]:
                    rr["not_played_reason"] = (rr["not_played_reason"] + "; " + why).strip("; ")
            if msg in NOT_PLAYED_MESSAGES:
                # A play check or a skip in the claim phase of n-1 is about
                # round n; a commit refusal is about the current round.
                target = real // length
                if msg not in ("not committing",) and not msg.startswith("the node's round"):
                    if phase_of(real, length) == "claim":
                        target += 1
                rr = row(node, target)
                reason = msg if msg != "not committing" else "not committing: " + d.get("reason", "")
                if reason not in rr["not_played_reason"]:
                    rr["not_played_reason"] = (rr["not_played_reason"] + "; " + reason).strip("; ")

    for t in txs:
        if t.get("node") in (None, "", "other"):
            continue
        r = row(t["node"], int(t["round"]))
        cell = f"{t['block']}(+{t['phase_block']},{t['phase']},{t['status']}{(',' + t['error']) if t['error'] else ''})"
        k = t["kind"]
        if k in ("commit", "reveal", "claim"):
            r[k] = (r[k] + " " + cell).strip()
            if k == "commit" and t["status"] == "ok":
                r["played"] = "yes"

    for p in polls:
        node, blk = p.get("node"), p.get("block")
        if node is None or blk is None:
            continue
        r = row(node, int(blk) // length)
        if p.get("batchTTL") is not None:
            r["batch_ttl"] = str(p["batchTTL"])
        s = p.get("lastSampleDurationSeconds")
        if s and p.get("lastPlayedRound") is not None:
            r2 = rows.get((node, int(p["lastPlayedRound"])))
            if r2 is not None and r2["sample_seconds"] in ("", "logged"):
                r2["sample_seconds"] = f"{s:.2f}" if isinstance(s, (int, float)) else str(s)

    for (node, rnd), r in rows.items():
        r["round_check"] = checks.get(rnd, "")
    return rows


def ok_tx(cell):
    return any(",ok" in part for part in cell.split())


def full_rounds(rows, nodes):
    """Rounds in which every node's commit and reveal were mined ok and one
    claim was mined ok."""
    rounds = sorted({rnd for (_, rnd) in rows})
    out = []
    for rnd in rounds:
        rs = [rows.get((n, rnd)) for n in nodes]
        if any(r is None for r in rs):
            continue
        if all(ok_tx(r["commit"]) and ok_tx(r["reveal"]) for r in rs) and any(ok_tx(r["claim"]) for r in rs):
            out.append(rnd)
    return out


def longest_streak(rounds):
    best = cur = 0
    prev = None
    for r in rounds:
        cur = cur + 1 if prev is not None and r == prev + 1 else 1
        best = max(best, cur)
        prev = r
    return best


COLUMNS = ["node", "round", "noticed_commit", "noticed_reveal", "noticed_claim", "commit", "reveal", "claim",
           "played", "not_played_reason", "winner_check_reverts", "winner_check_retries", "round_disagreement",
           "learned_length", "length_source", "round_check", "batch_ttl", "sample_seconds", "budget_warning"]


def summarise(meta, rows, nodes, txs, header_rows):
    lines = [f"# Local test chain run {meta.get('run', '')}", ""]
    for k in ("block_time", "round_length", "node_block_time", "wasp_commit", "wasp_sha256", "image", "source_commit", "anvil"):
        lines.append(f"- {k}: {meta.get(k, '')}")
    lines.append("")
    if header_rows:
        ts = [r for r in header_rows]
        span = ts[-1][1] - ts[0][1] if len(ts) > 1 else 0
        lines.append(f"- blocks recorded: {len(ts)}, wall time {span:.0f} s, mean {span / max(1, len(ts) - 1):.3f} s per block")
    lines.append("")
    lines.append("| Node | First commit round | Commits in rounds 0 to 2 | Round 2 reason | Winner-check reverts (NotClaimPhase) | Winner-check retries | Round disagreements |")
    lines.append("|---|---|---|---|---|---|---|")
    for n in nodes:
        mine = {rnd: r for (nn, rnd), r in rows.items() if nn == n}
        firsts = sorted(rnd for rnd, r in mine.items() if ok_tx(r["commit"]))
        early = sum(1 for rnd, r in mine.items() if rnd <= 2 and r["commit"])
        r2 = mine.get(2, {}).get("not_played_reason", "")
        wr = sum(r["winner_check_reverts"] for r in mine.values())
        wt = sum(r["winner_check_retries"] for r in mine.values())
        dis = sum(r["round_disagreement"] for r in mine.values())
        lines.append(f"| {n} | {firsts[0] if firsts else 'none'} | {early} | {r2 or '-'} | {wr} | {wt} | {dis} |")
    fr = full_rounds(rows, nodes)
    lines.append("")
    lines.append(f"- rounds with every commit and reveal ok and a claim ok: {fr}; longest run of consecutive rounds: {longest_streak(fr)}")
    reverted = [t for t in txs if t["status"] != "ok"]
    lines.append(f"- reverted lottery transactions: {len(reverted)}")
    for t in reverted:
        lines.append(f"  - round {t['round']} block {t['block']} (+{t['phase_block']}, contract phase {t['phase']}): {t['kind']} by {t['node']}, {t['error'] or 'no data'}")
    return "\n".join(lines) + "\n"


def report(rundir):
    with open(os.path.join(rundir, "run.json")) as f:
        meta = json.load(f)
    length = int(meta["round_length"])
    nodes = sorted(n for n in os.listdir(os.path.join(rundir, "nodes")) if os.path.isfile(os.path.join(rundir, "nodes", n, "bee.log")))
    logs = {}
    for n in nodes:
        with open(os.path.join(rundir, "nodes", n, "bee.log"), errors="replace") as f:
            logs[n] = [d for d in (parse_line(line) for line in f) if d]
    header_rows = read_headers(os.path.join(rundir, "headers.tsv"))
    heads = Heads(header_rows)
    txs = read_tsv(os.path.join(rundir, "txs.tsv"))
    polls = []
    pp = os.path.join(rundir, "poll.jsonl")
    if os.path.exists(pp):
        with open(pp) as f:
            for line in f:
                try:
                    polls.append(json.loads(line))
                except ValueError:
                    pass
    checks = {}
    cp = os.path.join(rundir, "roundcheck.tsv")
    if os.path.exists(cp):
        with open(cp) as f:
            for line in f:
                parts = line.rstrip("\n").split("\t")
                if len(parts) >= 5 and parts[0].isdigit():
                    checks[int(parts[0])] = parts[-1]
    rows = build_rows(length, logs, txs, heads, polls, checks)
    with open(os.path.join(rundir, "rounds.tsv"), "w") as f:
        f.write("\t".join(COLUMNS) + "\n")
        for key in sorted(rows):
            f.write("\t".join(str(rows[key][c]) for c in COLUMNS) + "\n")
    s = summarise(meta, rows, nodes, txs, header_rows)
    with open(os.path.join(rundir, "summary.md"), "w") as f:
        f.write(s)
    print(s)


def get_json(url, timeout=3):
    with urllib.request.urlopen(url, timeout=timeout) as r:
        return json.load(r)


def poll(rundir, stopfile):
    with open(os.path.join(rundir, "run.json")) as f:
        meta = json.load(f)
    interval = max(0.5, float(meta["block_time"]) / 2)
    out = open(os.path.join(rundir, "poll.jsonl"), "a", buffering=1)
    while not os.path.exists(stopfile):
        for n, api in meta.get("node_api", {}).items():
            rec = {"ts": round(time.time(), 3), "node": n}
            try:
                st = get_json(api + "/redistributionstate")
                for k in ("block", "round", "phase", "lastPlayedRound", "lastSampleDurationSeconds", "isFullySynced", "isHealthy", "isFrozen", "hasSufficientFunds"):
                    rec[k] = st.get(k)
                stamps = get_json(api + "/stamps").get("stamps") or []
                if stamps:
                    rec["batchTTL"] = stamps[0].get("batchTTL")
            except Exception as e:
                rec["error"] = str(e)[:120]
            out.write(json.dumps(rec) + "\n")
        time.sleep(interval)


def main(argv):
    if len(argv) >= 3 and argv[1] == "report":
        report(argv[2])
    elif len(argv) >= 4 and argv[1] == "poll":
        poll(argv[2], argv[3])
    else:
        print(__doc__)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
