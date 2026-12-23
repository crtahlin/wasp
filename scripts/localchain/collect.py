#!/usr/bin/env python3
"""Per-node, per-round collection for the local test chain.

Test tooling, see docs/agent-playbooks/local-test-chain.md. Python 3 standard
library only.

  collect.py poll RUNDIR STOPFILE   poll each node's API until STOPFILE exists:
                                    RUNDIR/poll.jsonl
  collect.py report RUNDIR [URL]    join node logs, RUNDIR/txs.tsv,
                                    RUNDIR/headers.tsv, RUNDIR/poll.jsonl and
                                    RUNDIR/roundcheck.tsv into
                                    RUNDIR/rounds.tsv and RUNDIR/summary.md;
                                    URL: the chain that did not answer, so
                                    summary.md says the scan was not made

Rounds are the contract's rounds (block // L, with L the deployed length),
not the node's: on a chain whose length differs from the node's compiled-in
152, the two disagree, and the contract's is the one that decides.

The stale round data columns (#933): `samples` lists each "produced sample"
hash of the round, marked `before` or `after` the last step back in
RUNDIR/faults.log; `revealed` and `truth` the hash and depth of the node's
Revealed event and of the round's TruthSelected; `commit_sent` each commit
the node's endpoint proxy passed on for that round (from
RUNDIR/proxy/<node>.log), mined or not; `blocked_skip` the "skipping round
... nonce ... blocked" lines; `stale` the stale round data lines by kind,
with `anchor_match` for each debug line that found the anchor equal; and
`stale_counter` the node's bee_storageincentives_stale_round_data_total as
last polled in the round.
"""
import bisect
import calendar
import json
import os
import re
import sys
import time
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chainctl import ERRORS, Watch, phase_of  # noqa: E402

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

# The lines of the stale round data checks (#933), by kind. Each carries
# the round of the commit it is about in its "round" field. sample,
# sample_unverified, commit_key and commit_key_kept are the kinds of the
# node's counter; unchecked_commit and anchor_match label log lines the
# node does not count.
STALE_MESSAGES = {
    "not committing: the stored sample was taken against a different round anchor than the contract's; round data from before a renumbering or step back of the chain causes this": "sample",
    "not committing: the round anchor of a sample from before a restart or step back could not be read": "sample_unverified",
    "removed a stored commit key made against a different round anchor than the contract's for this round; round data from before a renumbering or step back of the chain causes this": "commit_key",
    "a stored commit key differs from the round's anchor, but one of its commit transactions is pending or mined; keeping the key": "commit_key_kept",
    "a stored commit key differs from the round's anchor, but the contract reports a commit by this overlay in the round; keeping the key": "commit_key_kept",
    "committing without checking the sample's round anchor: the read failed": "unchecked_commit",
    "the round anchor matches the sample's": "anchor_match",
    "the round anchor matches the stored commit key's": "anchor_match",
}

_BLOCKED_SKIP = re.compile(r"^skipping round (\d+): nonce \d+ blocked")
_SENT = re.compile(r"^([0-9.]+) sent hash=(\S*) nonce=(\S*) to=(\S*) selector=(\S*) round=(\S*)$")
_STEP_BACK = re.compile(r"^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ) step back: ")
SEL_COMMIT = "0x5838d673"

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
        "samples": "", "revealed": "", "truth": "", "commit_sent": "",
        "blocked_skip": 0, "stale": "", "stale_counter": "",
        "epoch": 0, "contract_round": rnd,
    }


def read_step_backs(path):
    """Unix times of the step backs logged in faults.log."""
    out = []
    if os.path.exists(path):
        with open(path) as f:
            for line in f:
                m = _STEP_BACK.match(line)
                if m:
                    out.append(calendar.timegm(time.strptime(m.group(1), "%Y-%m-%dT%H:%M:%SZ")))
    return out


def read_sent(path):
    """The commits a node's endpoint proxy passed on: [(time, round, hash,
    nonce)]."""
    out = []
    if os.path.exists(path):
        with open(path) as f:
            for line in f:
                m = _SENT.match(line.rstrip("\n"))
                if m and m.group(5) == SEL_COMMIT and m.group(6).isdigit():
                    out.append((float(m.group(1)), int(m.group(6)), m.group(2), m.group(3)))
    return out


def read_calls(path):
    """The recorded eth_calls of a node's endpoint proxy: [(name, block)]."""
    out = []
    if os.path.exists(path):
        with open(path) as f:
            for line in f:
                m = re.match(r"^[0-9.]+ call (\S+) block=(\S+)$", line.rstrip("\n"))
                if m:
                    out.append((m.group(1), m.group(2)))
    return out


def stale_counter(text):
    """bee_storageincentives_stale_round_data_total by kind, from /metrics."""
    out = {}
    for line in text.splitlines():
        m = re.match(r'^bee_storageincentives_stale_round_data_total\{kind="([a-z_]+)"\} ([0-9.e+]+)$', line)
        if m:
            out[m.group(1)] = int(float(m.group(2)))
    return out


def count_kind(cell, kind):
    """Adds one to kind in a "kind=n,kind=n" cell."""
    d = dict(p.split("=") for p in cell.split(",") if p)
    d[kind] = str(int(d.get(kind, "0")) + 1)
    return ",".join(f"{k}={d[k]}" for k in sorted(d))


# Lines about the round the node is in (its own commit, its winner check).
CURRENT_ROUND_MESSAGES = (
    "not committing",
    "winner check failed, asking again after one block",
    "winner check failed after retries",
)

# Lines the node writes in its claim phase about the round that follows:
# the play check, the sample and the reasons for skipping them.
NEXT_ROUND_MESSAGES = tuple(m for m in NOT_PLAYED_MESSAGES if m not in CURRENT_ROUND_MESSAGES
                            and not m.startswith("the node's round")) + ("produced sample",)

_PANIC = re.compile(r"panic: [^()]*\((0x[0-9a-fA-F]+)\)")
_CUSTOM = re.compile(r"custom error (0x[0-9a-fA-F]{8})")


def revert_reason(err):
    """A short name for the revert in an error string: Solidity's Panic with
    its code, a custom error by name, or the end of the text."""
    m = _PANIC.search(err)
    if m:
        code = m.group(1).lower()
        return "arithmetic underflow (Panic 0x11)" if code == "0x11" else f"Panic {code}"
    m = _CUSTOM.search(err)
    if m:
        return ERRORS.get(m.group(1).lower(), m.group(1).lower())
    return err[-60:]


class Schedule:
    """How a run numbers its rounds (wasp #1028). With one round length a
    round is the contract round, block / L. After a switch to a contract
    set with another length at block B, the contracts number rounds as
    block / L1 from block 0, so their numbers jump at B and, when L1 > L,
    repeat numbers of earlier rounds. The report therefore keys rounds by a
    run round: the contract round before B, and after it B / L plus the
    rounds of L1 blocks since B. It is ordered like the rounds themselves,
    and consecutive rounds have consecutive run rounds across B.
    contract_round gives a run round's (epoch, contract round)."""

    def __init__(self, length, switches=(), contracts=None):
        self.epochs = [(0, int(length), 0)]  # (first block, length, run round of the first block)
        for b, ln in sorted(switches):
            fb, fl, fr = self.epochs[-1]
            self.epochs.append((int(b), int(ln), fr + (int(b) - fb) // fl))
        # contract name -> epoch of its round numbers
        self.contracts = dict(contracts or {})

    def epoch(self, block):
        i = 0
        for j, (fb, _, _) in enumerate(self.epochs):
            if block >= fb:
                i = j
        return i

    def length_at(self, block):
        return self.epochs[self.epoch(block)][1]

    def key(self, block):
        fb, ln, fr = self.epochs[self.epoch(block)]
        return fr + (block - fb) // ln

    def key_of(self, epoch, rnd):
        """The run round of contract round rnd of epoch."""
        fb, ln, fr = self.epochs[epoch]
        return fr + rnd - fb // ln

    def key_at(self, rnd, block):
        """The run round of a contract round a node named while at block
        (its epoch); without a block, the first epoch's."""
        return self.key_of(self.epoch(block) if block is not None else 0, rnd)

    def contract_round(self, key):
        i = 0
        for j, (_, _, fr) in enumerate(self.epochs):
            if key >= fr:
                i = j
        fb, ln, fr = self.epochs[i]
        return i, fb // ln + key - fr


def schedule_of(rundir, meta):
    """The run's Schedule: run.json's round_length and, when run.json has a
    switch_block and deployed.json a redistribution_2 with another
    round_length, a second epoch from that block."""
    length = int(meta["round_length"])
    try:
        with open(os.path.join(rundir, "contracts", "deployed.json")) as f:
            c = json.load(f)["contracts"]
    except (OSError, ValueError, KeyError):
        c = {}
    l2 = int((c.get("redistribution_2") or {}).get("round_length", length))
    if meta.get("switch_block") is not None and l2 != length:
        return Schedule(length, [(int(meta["switch_block"]), l2)], {"redistribution_2": 1})
    return Schedule(length)


class PhaseEvents:
    """One node's "entered new phase" lines, in log order. Log lines are
    attributed to rounds through them, not through the chain head at the
    line's wall time: the node's estimate of the block can run ahead of the
    chain, and the line then belongs to the phase the node believes it is
    in."""

    def __init__(self, entries, sched):
        self.sched = sched if isinstance(sched, Schedule) else Schedule(sched)
        self.events = []  # (index in entries, block, node phase)
        for i, d in enumerate(entries):
            if d["msg"] == "entered new phase" and d.get("block", "").isdigit():
                self.events.append((i, int(d["block"]), d.get("phase", "")))

    def _last(self, i, phase=None):
        found = None
        for e in self.events:
            if e[0] > i:
                break
            if phase is None or e[2] == phase:
                found = e
        return found

    def last_event(self, i):
        """The node's most recent phase change at or before line i."""
        return self._last(i)

    def current_round(self, i):
        """Contract round of the node's most recent phase change."""
        e = self._last(i)
        return self.sched.key(e[1]) if e else None

    def block(self, i):
        """The block of the node's most recent phase change, or None."""
        e = self._last(i)
        return e[1] if e else None

    def next_round(self, i):
        """Contract round in which the node's next commit phase starts after
        its most recent claim phase: the round its play check and sample in
        that claim phase are for. A sample that finishes after the next
        commit phase began still belongs to that round."""
        anchor = self._last(i, "claim")
        if anchor is None:
            return self.current_round(i)
        for e in self.events:
            if e[0] > anchor[0] and e[2] == "commit":
                return self.sched.key(e[1])
        return self.sched.key(anchor[1]) + 1


def add_reason(r, why):
    if why not in r["not_played_reason"]:
        r["not_played_reason"] = (r["not_played_reason"] + "; " + why).strip("; ")


def build_rows(length, logs, txs, heads, polls, checks, step_backs=(), sent=None):
    """logs: {node: [parsed log dicts]}; txs: txs.tsv rows; heads: Heads
    (only for the head shown next to a noticed phase change); polls:
    poll.jsonl records; checks: {round: "ok"|"MISMATCH"}; step_backs: unix
    times of the step backs in faults.log; sent: {node: read_sent rows}.
    length may be a Schedule (wasp #1028). Returns rows keyed (node, run
    round), the contract round unless the round length changed."""
    sched = length if isinstance(length, Schedule) else Schedule(length)
    rows = {}
    last_step = max(step_backs) if step_backs else None

    def row(node, rnd):
        return rows.setdefault((node, rnd), empty_row(node, rnd))

    sample_at = {}  # node: [(time, round)] of "produced sample" lines
    for node, entries in logs.items():
        ev = PhaseEvents(entries, sched)
        gave_up = None  # phase event of the node's last "after retries" line
        for i, d in enumerate(entries):
            msg = d["msg"]
            if msg == "entered new phase" and d.get("block", "").isdigit():
                b = int(d["block"])
                real = heads.at(d["_ts"]) if "_ts" in d and heads else None
                r = row(node, sched.key(b))
                # The node's estimated block, its offset into the contract
                # round, the contract's phase there and the recorder's head.
                ln = sched.length_at(b)
                cell = f"{b}(+{b % ln},{phase_of(b, ln)},head={real if real is not None else '?'})"
                key = "noticed_" + d.get("phase", "")
                if key in r and not r[key]:
                    r[key] = cell
                continue
            err = d.get("error", "")
            if msg in STALE_MESSAGES and d.get("round", "").isdigit():
                r = row(node, sched.key_at(int(d["round"]), ev.block(i)))
                r["stale"] = count_kind(r["stale"], STALE_MESSAGES[msg])
                continue
            m = _BLOCKED_SKIP.match(msg)
            if m:
                row(node, sched.key_at(int(m.group(1)), ev.block(i)))["blocked_skip"] += 1
                continue
            if msg.startswith("the node's round disagrees"):
                rnd = sched.key_at(int(d["contract_round"]), ev.block(i)) if d.get("contract_round", "").isdigit() else ev.current_round(i)
                if rnd is not None:
                    row(node, rnd)["round_disagreement"] += 1
                    add_reason(row(node, rnd), msg)
                continue
            if msg == "phase failed" and "IsPlaying" in err:
                rnd = ev.next_round(i)
                if rnd is not None:
                    add_reason(row(node, rnd), "play check reverted: " + revert_reason(err))
                continue
            if msg in ("phase failed", "winner check failed after retries") and WINNER_REVERT in err:
                # A build with #855 that gives up logs "winner check failed
                # after retries" and then "phase failed" with the same error
                # (agent.go); that is one lost check, counted once.
                phase_event = ev.last_event(i)
                if msg == "winner check failed after retries":
                    gave_up = phase_event
                elif gave_up is not None and gave_up == phase_event:
                    continue
                rnd = ev.current_round(i)
                if rnd is not None:
                    row(node, rnd)["winner_check_reverts"] += 1
                continue
            if msg == "winner check failed, asking again after one block":
                rnd = ev.current_round(i)
                if rnd is not None:
                    row(node, rnd)["winner_check_retries"] += 1
                continue
            if msg in CURRENT_ROUND_MESSAGES:
                rnd = ev.current_round(i)
                if rnd is not None:
                    add_reason(row(node, rnd), "not committing: " + d.get("reason", "") if msg == "not committing" else msg)
                continue
            if msg in NEXT_ROUND_MESSAGES:
                rnd = ev.next_round(i)
                if rnd is None:
                    continue
                if msg == "produced sample":
                    r = row(node, rnd)
                    r["sample_seconds"] = r["sample_seconds"] or "logged"
                    sample_at.setdefault(node, []).append((d.get("_ts", 0), rnd))
                    when = ""
                    if last_step is not None and "_ts" in d:
                        when = "@before" if d["_ts"] < last_step else "@after"
                    r["samples"] = (r["samples"] + " " + d.get("hash", "?") + when).strip()
                else:
                    add_reason(row(node, rnd), msg)

    for t in txs:
        if t.get("node") in (None, "", "other"):
            continue
        # the round in the numbering of the transaction's contract
        r = row(t["node"], sched.key_of(sched.contracts.get(t.get("contract") or "redistribution", 0), int(t["round"])))
        cell = f"{t['block']}(+{t['phase_block']},{t['phase']},{t['status']}{(',' + t['error']) if t['error'] else ''})"
        # a transaction to a later Redistribution (wasp #1028) names it
        if t.get("contract") not in (None, "", "redistribution"):
            cell += "@" + t["contract"]
        k = t["kind"]
        if k in ("commit", "reveal", "claim"):
            r[k] = (r[k] + " " + cell).strip()
            if k == "commit" and t["status"] == "ok":
                r["played"] = "yes"
        if t["status"] == "ok" and t.get("hash"):
            if k == "reveal":
                r["revealed"] = (r["revealed"] + f" {t['hash']}:{t.get('depth', '')}").strip()
            elif k == "claim":
                r["truth"] = (r["truth"] + f" {t['hash']}:{t.get('depth', '')}").strip()

    for node, commits in (sent or {}).items():
        for ts, rnd, h, nonce in commits:
            r = row(node, sched.key_at(rnd, heads.at(ts) if heads else None))
            r["commit_sent"] = (r["commit_sent"] + f" {h[:10]}(nonce {nonce})").strip()

    last_sample = {}
    for p in polls:
        node, blk = p.get("node"), p.get("block")
        if node is None or blk is None:
            continue
        r = row(node, sched.key(int(blk)))
        if p.get("batchTTL") is not None:
            r["batch_ttl"] = str(p["batchTTL"])
        # A new lastSampleDurationSeconds belongs to the latest sample the
        # node logged before this poll (lastPlayedRound counts the node's
        # own rounds, which differ from the contract's when L is not 152).
        if p.get("stale") is not None:
            r["stale_counter"] = ",".join(f"{k}={v}" for k, v in sorted(p["stale"].items()))
        s = p.get("lastSampleDurationSeconds")
        if s and s != last_sample.get(node):
            last_sample[node] = s
            before = [rnd for ts, rnd in sample_at.get(node, []) if ts <= p.get("ts", 0)]
            if before:
                r2 = row(node, before[-1])
                if r2["sample_seconds"] in ("", "logged"):
                    r2["sample_seconds"] = f"{s:.2f}" if isinstance(s, (int, float)) else str(s)

    for (node, rnd), r in rows.items():
        epoch, cr = sched.contract_round(rnd)
        r["epoch"], r["contract_round"] = epoch, cr
        # roundcheck.tsv checks the first contracts' boundaries only
        r["round_check"] = checks.get(rnd, "") if epoch == 0 else ""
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
           "learned_length", "length_source", "round_check", "batch_ttl", "sample_seconds", "budget_warning",
           "samples", "revealed", "truth", "commit_sent", "blocked_skip", "stale", "stale_counter",
           "epoch", "contract_round"]


def summarise(meta, rows, nodes, txs, header_rows, no_chain=None, sched=None):
    """no_chain: the chain URL when report could not reach it, so that the
    summary says its transactions are from an earlier scan, or missing."""
    lines = [f"# Local test chain run {meta.get('run', '')}", ""]
    for k in ("block_time", "round_length", "node_block_time", "wasp_commit", "wasp_sha256", "image", "source_commit", "anvil"):
        lines.append(f"- {k}: {meta.get(k, '')}")
    lines.append("")
    if no_chain:
        lines.append(f"- **chain scan: not made**, the chain at {no_chain} did not answer; "
                     + (f"transactions from an earlier txs.tsv ({len(txs)} rows)" if txs else "no transactions"))
    if header_rows:
        ts = [r for r in header_rows]
        span = ts[-1][1] - ts[0][1] if len(ts) > 1 else 0
        lines.append(f"- blocks recorded: {len(ts)}, wall time {span:.0f} s, mean {span / max(1, len(ts) - 1):.3f} s per block")
        # From #922 the deploy and the stakes are mined one block per
        # transaction; the block time is measured on the blocks after them,
        # and after the last step back, whose blocks repeat numbers already
        # recorded (the mean above counts every recorded row).
        paused = meta.get("paused_until_block")
        last_back = max([i for i in range(1, len(ts)) if ts[i][0] <= ts[i - 1][0]], default=0)
        timed = [r for r in ts[last_back:] if paused is not None and r[0] > paused]
        if len(timed) > 1:
            tspan = timed[-1][1] - timed[0][1]
            since = "after the last step back, " if last_back else ""
            lines.append(f"- one block per transaction up to block {paused}; {since}from block {timed[0][0]}: "
                         f"{tspan / (timed[-1][0] - timed[0][0]):.3f} s per block")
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
    if sched is not None and len(sched.epochs) > 1:
        for i, (fb, ln, frr) in enumerate(sched.epochs[1:], 1):
            lines.append(f"- from block {fb}: {ln}-block rounds; the rounds below count on from run round {frr} "
                         f"(contract round {fb // ln}); rounds.tsv gives each round's epoch and contract_round")
    lines.append(f"- rounds with every commit and reveal ok and a claim ok: {fr}; longest run of consecutive rounds: {longest_streak(fr)}")
    per = {}
    for t in txs:
        k = t.get("contract") or "redistribution"
        per[k] = per.get(k, 0) + 1
    if len(per) > 1:
        # wasp #1028: every listed Redistribution is scanned, and the round
        # of a transaction is that contract's round
        lines.append("- lottery transactions per contract: " + ", ".join(f"{k} {v}" for k, v in sorted(per.items())))
    reverted = [t for t in txs if t["status"] != "ok"]
    lines.append(f"- reverted lottery transactions: {len(reverted)}")
    for t in reverted:
        on = f" on {t['contract']}" if t.get("contract") not in (None, "", "redistribution") else ""
        lines.append(f"  - round {t['round']} block {t['block']} (+{t['phase_block']}, contract phase {t['phase']}): {t['kind']} by {t['node']}{on}, {t['error'] or 'no data'}")
    return "\n".join(lines) + "\n"


def report(rundir, no_chain=None):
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
    sent = {n: read_sent(os.path.join(rundir, "proxy", n + ".log")) for n in nodes}
    sched = schedule_of(rundir, meta)
    rows = build_rows(sched, logs, txs, heads, polls, checks,
                      read_step_backs(os.path.join(rundir, "faults.log")), sent)
    with open(os.path.join(rundir, "rounds.tsv"), "w") as f:
        f.write("\t".join(COLUMNS) + "\n")
        for key in sorted(rows):
            f.write("\t".join(str(rows[key][c]) for c in COLUMNS) + "\n")
    s = summarise(meta, rows, nodes, txs, header_rows, no_chain, sched)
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
    w = Watch(stopfile)
    while not w.stop():
        for n, api in meta.get("node_api", {}).items():
            rec = {"ts": round(time.time(), 3), "node": n}
            try:
                st = get_json(api + "/redistributionstate")
                for k in ("block", "round", "phase", "lastPlayedRound", "lastSampleDurationSeconds", "isFullySynced", "isHealthy", "isFrozen", "hasSufficientFunds"):
                    rec[k] = st.get(k)
                # The batch as every node sees it (/stamps lists only the
                # node's own), with the chain state of the same moment, so
                # the block time the TTL implies can be computed per
                # sample: batchTTL / ((value - totalAmount) / currentPrice).
                batches = get_json(api + "/batches").get("batches") or []
                if batches:
                    b = batches[0]
                    rec["batchID"] = b.get("batchID")
                    rec["batchTTL"] = b.get("batchTTL")
                    rec["batchValue"] = b.get("value")
                cs = get_json(api + "/chainstate")
                for k in ("chainTip", "totalAmount", "currentPrice"):
                    rec[k] = cs.get(k)
                with urllib.request.urlopen(api + "/metrics", timeout=3) as mr:
                    rec["stale"] = stale_counter(mr.read().decode(errors="replace"))
            except Exception as e:
                rec["error"] = str(e)[:120]
            out.write(json.dumps(rec) + "\n")
        time.sleep(interval)


def main(argv):
    if len(argv) >= 3 and argv[1] == "report":
        report(argv[2], argv[3] if len(argv) > 3 else None)
    elif len(argv) >= 4 and argv[1] == "poll":
        poll(argv[2], argv[3])
    else:
        print(__doc__)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
