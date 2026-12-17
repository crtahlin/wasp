#!/usr/bin/env python3
"""How often currentRoundAnchor() at a round's first block fails on real
endpoints (docs/experiments/stale-round-data/spec.md, "How often the anchor
read fails on real endpoints"; #933). Python 3 standard library only.

  anchor-probe.py --contract ADDRESS [--round-length 152] [--block-time 5]
                  [--hours 24 | --rounds N] [--out DIR] ENDPOINT [ENDPOINT ...]

For every round r and every endpoint it reads Redistribution's
currentRoundAnchor():

- once at "latest" in the claim phase of round r - 1 (the anchor of
  round r, as makeSample reads it);
- at block r x L when the endpoint's head is at phase blocks 1, 2, 5 and 19
  of round r, one read each;
- as the node does before a commit: from phase block 1, a read at block
  r x L, again once per block time after each failure, until an answer or
  until the head reaches phase block L/8 (19 at L = 152).

The schedule follows the highest head any endpoint reports, so that an
endpoint that is down or behind still gets its reads; each read records the
head of the endpoint it was made on.

Each read is recorded with its outcome (value, JSON-RPC error answer with
its message, transport failure, timeout), its latency, the endpoint's head
when it was made, and whether a value read at r x L equals the one read in
the claim phase of r - 1.

Endpoints are given on the command line and are never printed or written:
the output names them endpoint-1, endpoint-2, and so on, in the order given.
The output goes to DIR (default ~/.cache/wasp-anchor-probe/<UTC time>):
reads.tsv, one line per read, and summary.txt, rewritten after every round.

summary.txt reports, per endpoint and for all endpoints together, the
rounds probed, the rounds in which the node-like read got no answer by the
deadline (for "all": no endpoint answered by then), and every round in
which a value at r x L differed from the claim-phase value of r - 1.
"""
import argparse
import json
import os
import socket
import sys
import threading
import time
import urllib.error
import urllib.request

SEL_CURRENT_ROUND_ANCHOR = "0x64c34a85"  # currentRoundAnchor()
SCHEDULED = (1, 2, 5, 19)


def redact(text, url):
    """text with the endpoint URL, and its host part, replaced: an error
    message, such as urllib's for a malformed URL, can carry the URL, and
    endpoint URLs often carry an access key."""
    if not url:
        return text
    text = text.replace(url, "<endpoint>")
    rest = url.split("://", 1)[-1]
    for part in {rest, rest.split("/", 1)[0]}:
        if len(part) >= 4:
            text = text.replace(part, "<endpoint>")
    return text


def classify(fn, url=""):
    """Runs one JSON-RPC call; returns (outcome, value or message, latency
    in ms). outcome is value, rpc-error, transport or timeout. A message
    never contains url."""
    t0 = time.monotonic()

    def done(outcome, detail):
        if outcome != "value":
            detail = redact(str(detail), url)[:80]
        return outcome, detail, (time.monotonic() - t0) * 1000

    try:
        res = fn()
    except RPCAnswer as e:
        return done("rpc-error", e)
    except (socket.timeout, TimeoutError) as e:
        return done("timeout", type(e).__name__)
    except urllib.error.URLError as e:
        if isinstance(e.reason, (socket.timeout, TimeoutError)):
            return done("timeout", "timeout")
        return done("transport", e.reason)
    except (OSError, ValueError) as e:
        return done("transport", e)
    return done("value", res)


class RPCAnswer(Exception):
    """A JSON-RPC error answer."""


def rpc(url, method, params, timeout):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
    req = urllib.request.Request(url, body, {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        res = json.load(r)
    if "error" in res:
        raise RPCAnswer(str(res["error"].get("message", res["error"]))[:120])
    return res["result"]


class Probe:
    def __init__(self, args, endpoints, out):
        self.a = args
        self.endpoints = endpoints
        self.L = args.round_length
        self.deadline = self.L // 8
        self.bt = args.block_time
        self.lock = threading.Lock()
        self.reads = open(os.path.join(out, "reads.tsv"), "a", buffering=1)
        if self.reads.tell() == 0:
            self.reads.write("utc\tendpoint\tround\tkind\thead\tphase_block\tattempt\toutcome\tdetail\tlatency_ms\tequals_claim_value\n")
        self.summary_path = os.path.join(out, "summary.txt")
        self.claim = {}  # (endpoint, round): value read in the claim phase of round - 1
        self.answered = {}  # (endpoint, round): phase block of the node-like answer, or None
        self.mismatch = []  # (endpoint, round, kind)
        self.stop = threading.Event()
        self.ref = (0.0, None)

    def record(self, name, rnd, kind, head, attempt, outcome, detail, ms, equals="na"):
        pb = head % self.L if head is not None else ""
        short = detail
        if outcome == "value" and isinstance(detail, str) and len(detail) > 20:
            short = detail[:10] + ".." + detail[-6:]
        with self.lock:
            self.reads.write(f"{time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())}\t{name}\t{rnd}\t{kind}\t{head if head is not None else ''}\t{pb}\t{attempt}\t{outcome}\t{short}\t{ms:.0f}\t{equals}\n")

    def head(self, url):
        out, v, _ = classify(lambda: int(rpc(url, "eth_blockNumber", [], self.a.timeout), 16), url)
        return v if out == "value" else None

    def anchor(self, url, block):
        tag = block if isinstance(block, str) else hex(block)
        return classify(lambda: rpc(url, "eth_call", [{"to": self.a.contract, "data": SEL_CURRENT_ROUND_ANCHOR}, tag], self.a.timeout), url)

    def equals(self, name, rnd, outcome, value):
        if outcome != "value":
            return "na"
        c = self.claim.get((name, rnd))
        if c is None:
            return "na"
        if c != value:
            with self.lock:
                self.mismatch.append((name, rnd))
            return "no"
        return "yes"

    def ref_head(self):
        """The highest head any endpoint reports, read at most every quarter
        block time. The schedule follows it, so that an endpoint that is down
        or behind still gets its reads, which then fail or lag."""
        with self.lock:
            t, h = self.ref
            if time.monotonic() - t < self.bt / 4:
                return h
        heads = [self.head(u) for u in self.endpoints]
        best = max((x for x in heads if x is not None), default=None)
        with self.lock:
            if best is not None and (self.ref[1] is None or best > self.ref[1]):
                self.ref = (time.monotonic(), best)
            else:
                self.ref = (time.monotonic(), self.ref[1])
            return self.ref[1]

    def wait_ref(self, target):
        """Waits until the reference head is at least target; returns it, or
        None when the probe stops."""
        while not self.stop.is_set():
            h = self.ref_head()
            if h is not None and h >= target:
                return h
            time.sleep(max(0.2, self.bt / 4))
        return None

    def run_endpoint(self, name, url, rounds):
        for rnd in rounds:
            if self.stop.is_set():
                return
            start = rnd * self.L
            # the claim phase of r - 1, at latest
            h = self.wait_ref(start - self.L // 2 + 1)
            if h is None:
                return
            if h < start:
                o, v, ms = self.anchor(url, "latest")
                self.record(name, rnd, "claim_latest", self.head(url), 1, o, v, ms)
                if o == "value":
                    self.claim[(name, rnd)] = v
            # the node-like loop from phase block 1, with the scheduled
            # reads made when the reference head passes 1, 2, 5 and 19
            if self.wait_ref(start + 1) is None:
                return
            done = set()
            got, attempt, gave_up = None, 0, False
            while not self.stop.is_set():
                ref = self.ref_head()
                if ref is None:
                    time.sleep(self.bt)
                    continue
                pb = ref - start
                own = self.head(url)
                for s in SCHEDULED:
                    if s not in done and pb >= s:
                        done.add(s)
                        o, v, ms = self.anchor(url, start)
                        self.record(name, rnd, f"at_rL_pb{s}", own, 1, o, v, ms, self.equals(name, rnd, o, v))
                # the first read is always made, as the node's is; only
                # the retries stop at the deadline
                if got is None and (pb < self.deadline or attempt == 0):
                    attempt += 1
                    o, v, ms = self.anchor(url, start)
                    self.record(name, rnd, "node_loop", own, attempt, o, v, ms, self.equals(name, rnd, o, v))
                    if o == "value":
                        got = pb
                if got is None and pb >= self.deadline and not gave_up:
                    gave_up = True
                    self.record(name, rnd, "node_loop", own, attempt, "unanswered", f"no answer by phase block {self.deadline}", 0)
                if len(done) == len(SCHEDULED) and (got is not None or pb >= self.deadline):
                    break
                time.sleep(self.bt)
            with self.lock:
                self.answered[(name, rnd)] = got
            self.write_summary()

    def write_summary(self):
        with self.lock:
            names = [f"endpoint-{i}" for i in range(1, len(self.endpoints) + 1)]
            lines = [f"anchor probe, round length {self.L}, read deadline phase block {self.deadline}, block time {self.bt} s",
                     f"written {time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())}", ""]
            rounds = sorted({r for (_, r) in self.answered})
            for n in names:
                mine = {r: v for (nn, r), v in self.answered.items() if nn == n}
                miss = sorted(r for r, v in mine.items() if v is None)
                lines.append(f"{n}: {len(mine)} rounds probed, {len(miss)} without an answer by the deadline {miss}")
            complete = [r for r in rounds if all((n, r) in self.answered for n in names)]
            none = [r for r in complete if all(self.answered[(n, r)] is None for n in names)]
            lines.append(f"all endpoints: {len(complete)} rounds probed by every endpoint, {len(none)} in which no endpoint answered by the deadline {none}")
            share = (len(none) / len(complete)) if complete else 0
            lines.append(f"share of rounds without an answer by the deadline: {share:.4f}")
            lines.append(f"rounds in which a value at r x L differed from the claim-phase value of r - 1: {sorted(set(self.mismatch))}")
            with open(self.summary_path + ".tmp", "w") as f:
                f.write("\n".join(lines) + "\n")
            os.replace(self.summary_path + ".tmp", self.summary_path)


def main(argv):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--contract", required=True, help="the Redistribution contract's address")
    p.add_argument("--round-length", type=int, default=152)
    p.add_argument("--block-time", type=float, default=5.0, help="seconds; the retry pacing")
    p.add_argument("--hours", type=float, default=24.0)
    p.add_argument("--rounds", type=int, default=0, help="probe this many rounds instead of --hours")
    p.add_argument("--timeout", type=float, default=10.0, help="seconds per call")
    p.add_argument("--out", default="")
    p.add_argument("endpoints", nargs="+")
    a = p.parse_args(argv[1:])
    out = a.out or os.path.join(os.path.expanduser("~"), ".cache", "wasp-anchor-probe", time.strftime("%Y%m%dT%H%M%SZ", time.gmtime()))
    os.makedirs(out, exist_ok=True)
    probe = Probe(a, a.endpoints, out)
    first = probe.ref_head()
    if first is None:
        print("no endpoint answers eth_blockNumber", file=sys.stderr)
        return 1
    # the first round whose claim phase of r - 1 is still ahead
    r0 = first // a.round_length + 2
    n = a.rounds or int(a.hours * 3600 / (a.round_length * a.block_time)) + 1
    rounds = list(range(r0, r0 + n))
    print(f"probing rounds {rounds[0]} to {rounds[-1]} on {len(a.endpoints)} endpoints; output in {out}")
    threads = []
    for i, url in enumerate(a.endpoints, 1):
        t = threading.Thread(target=probe.run_endpoint, args=(f"endpoint-{i}", url, rounds), daemon=True)
        t.start()
        threads.append(t)
    try:
        for t in threads:
            t.join()
    except KeyboardInterrupt:
        probe.stop.set()
    probe.write_summary()
    probe.reads.close()
    with open(probe.summary_path) as f:
        print(f.read())
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
