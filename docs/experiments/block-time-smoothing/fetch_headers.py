#!/usr/bin/env python3
"""Fetches the number and timestamp of every block in a time range from an
Ethereum JSON-RPC endpoint, for the read-only replay of measurement C
(spec.md, "Measurement", C). Python 3 standard library only.

  fetch_headers.py RPC_URL START_UTC HOURS OUT_TSV

START_UTC is an ISO time such as 2026-12-12T10:00:00. The endpoint is given
on the command line and is not recorded anywhere: results name no endpoint
(rule 10 of AGENTS.md). OUT_TSV gets one "number<TAB>timestamp" line per
block, from the first block at or after START_UTC to the last block before
START_UTC + HOURS.
"""
import calendar
import json
import sys
import time
import urllib.request


def rpc(url, calls):
    body = json.dumps([{"jsonrpc": "2.0", "id": i, "method": m, "params": p} for i, (m, p) in enumerate(calls)]).encode()
    for attempt in range(6):
        try:
            req = urllib.request.Request(url, body, {"Content-Type": "application/json", "User-Agent": "replay"})
            with urllib.request.urlopen(req, timeout=60) as r:
                out = json.load(r)
            out = sorted(out, key=lambda x: x["id"])
            if any("result" not in x for x in out):
                raise RuntimeError(str([x for x in out if "result" not in x][:1]))
            return [x["result"] for x in out]
        except Exception as e:  # noqa: BLE001
            print(f"retrying after: {e}", file=sys.stderr)
            time.sleep(2 * (attempt + 1))
    raise SystemExit("endpoint keeps failing")


def stamp(url, n):
    return int(rpc(url, [("eth_getBlockByNumber", [hex(n), False])])[0]["timestamp"], 16)


def first_at_or_after(url, ts):
    """The lowest block number whose timestamp is at least ts."""
    head = rpc(url, [("eth_getBlockByNumber", ["latest", False])])[0]
    lo, hi = 0, int(head["number"], 16)
    while lo < hi:
        mid = (lo + hi) // 2
        if stamp(url, mid) < ts:
            lo = mid + 1
        else:
            hi = mid
    return lo


def main(argv):
    if len(argv) != 5:
        print(__doc__)
        return 2
    url, start, hours, out = argv[1], argv[2], float(argv[3]), argv[4]
    t0 = calendar.timegm(time.strptime(start, "%Y-%m-%dT%H:%M:%S"))
    t1 = t0 + int(hours * 3600)
    first, last = first_at_or_after(url, t0), first_at_or_after(url, t1) - 1
    rows = []
    for lo in range(first, last + 1, 100):
        res = rpc(url, [("eth_getBlockByNumber", [hex(n), False]) for n in range(lo, min(lo + 100, last + 1))])
        rows += [(int(b["number"], 16), int(b["timestamp"], 16)) for b in res]
        time.sleep(0.2)
    with open(out, "w") as f:
        for n, ts in rows:
            f.write(f"{n}\t{ts}\n")
    print(f"{len(rows)} blocks {first}..{last}, {start} for {hours} h, into {out}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
