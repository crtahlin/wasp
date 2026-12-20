#!/usr/bin/env python3
"""Checks used by `localchain.sh selftest`. Each exits 0 when the check
passes and prints what it observed. Python 3 standard library only.

  selftest.py roundcheck ROUNDCHECK_TSV MIN_BOUNDARIES WAIT_SECONDS
  selftest.py rate HEADERS_TSV BLOCK_TIME [PAUSED_UNTIL_BLOCK]
  selftest.py stepback LOCALCHAIN_SH ANVIL_URL
  selftest.py lag LOCALCHAIN_SH ANVIL_URL PROXY_URL
  selftest.py nocall LOCALCHAIN_SH ANVIL_URL PROXY_URL
  selftest.py blocktime LOCALCHAIN_SH ANVIL_URL SECONDS
"""
import os
import subprocess
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chainctl import RPCError, head, rpc  # noqa: E402


def check_roundcheck(path, minimum, wait):
    end = time.time() + wait
    while True:
        rows = [line.rstrip("\n").split("\t") for line in open(path)] if os.path.exists(path) else []
        rows = [r for r in rows if r and r[0].isdigit() and r[2] != "error"]
        if len(rows) >= minimum or time.time() > end:
            break
        time.sleep(1)
    for r in rows:
        print("\t".join(r))
    return len(rows) >= minimum and all(r[-1] == "ok" for r in rows)


def check_rate(path, block_time, paused_until=None):
    """The seconds per block of the timed blocks, by the time the recorder
    saw them and by their header timestamps, each within 10 % of
    block_time. With paused_until (the last block mined one per
    transaction, #922) the timed blocks are those after it; without it,
    the last two thirds of the blocks recorded. Header timestamps must
    never decrease, across the switch as well."""
    rows = []
    with open(path) as f:
        for line in f:
            p = line.rstrip("\n").split("\t")
            if len(p) == 3 and p[1].isdigit():
                rows.append((int(p[0]), int(p[1]), float(p[2])))
    backwards = [(a[0], b[0]) for a, b in zip(rows, rows[1:]) if b[0] == a[0] + 1 and b[1] < a[1]]
    if paused_until is None:
        # Skip the deploy, whose many quick reads can delay the recorder.
        rows = rows[len(rows) // 3:]
    else:
        rows = [r for r in rows if r[0] > paused_until]
    if len(rows) < 20:
        print("too few blocks recorded")
        return False
    blocks = rows[-1][0] - rows[0][0]
    span = rows[-1][2] - rows[0][2]
    per_block = span / blocks
    per_block_ts = (rows[-1][1] - rows[0][1]) / blocks
    steps = sorted({b[1] - a[1] for a, b in zip(rows, rows[1:])})
    print(f"{blocks} blocks from block {rows[0][0]} in {span:.1f} s: {per_block:.3f} s per block; "
          f"{per_block_ts:.3f} s per block by header timestamps; header timestamp steps seen: {steps}; "
          f"timestamps going back: {backwards or 'none'}")
    return (abs(per_block - block_time) <= 0.1 * block_time and abs(per_block_ts - block_time) <= 0.1 * block_time
            and not backwards)


def sh(script, *args):
    r = subprocess.run(["bash", script, *args], capture_output=True, text=True)
    print(r.stdout.strip(), r.stderr.strip())
    return r.returncode == 0


def check_stepback(script, url):
    if not sh(script, "fault", "save", "selftest"):
        return False
    saved = head(url)
    target = saved + 20
    while head(url) < target:
        time.sleep(0.2)
    before = head(url)
    if not sh(script, "fault", "stepback", "selftest"):
        return False
    after = head(url)
    print(f"saved at {saved}, head {before} before the step back, {after} after")
    return after < before and after <= saved + 5


def check_lag(script, url, proxy):
    if not sh(script, "fault", "lag", "n1", "10"):
        return False
    time.sleep(0.5)
    real, lagged = head(url), head(proxy)
    latest = int(rpc(proxy, "eth_getBlockByNumber", ["latest", False])["number"], 16)
    newer = rpc(proxy, "eth_getBlockByNumber", [hex(real), False])
    sh(script, "fault", "pass", "n1")
    time.sleep(0.5)
    back = head(proxy)
    print(f"real head {real}, through the proxy {lagged}, latest header {latest}, block {real} through the proxy: {newer}, after pass {back}")
    return real - 12 <= lagged <= real - 9 and latest == lagged and newer is None and back >= real


def check_nocall(script, url, proxy):
    if not sh(script, "fault", "nocall", "n1"):
        return False
    time.sleep(0.5)
    call = {"to": "0x" + "00" * 20, "data": "0x"}
    refused = False
    try:
        rpc(proxy, "eth_call", [call, "latest"])
    except RPCError as e:
        refused = "refused" in str(e)
    heads_ok = head(proxy) > 0
    direct = rpc(url, "eth_call", [call, "latest"]) is not None
    sh(script, "fault", "pass", "n1")
    time.sleep(0.5)
    restored = rpc(proxy, "eth_call", [call, "latest"]) is not None
    print(f"eth_call refused through the proxy: {refused}; heads answered: {heads_ok}; direct eth_call answered: {direct}; after pass: {restored}")
    return refused and heads_ok and direct and restored


def check_blocktime(script, url, seconds, blocks=15):
    """`fault blocktime SECONDS`, then the header timestamps of the next
    blocks must be SECONDS apart on average, within 10 %."""
    if not sh(script, "fault", "blocktime", str(seconds)):
        return False
    # the first block after the command can still be on the old interval
    start = head(url) + 1
    while head(url) < start:
        time.sleep(0.2)
    end = start + blocks
    deadline = time.time() + 3 * blocks * seconds + 30
    while head(url) < end and time.time() < deadline:
        time.sleep(0.2)
    if head(url) < end:
        print(f"only reached block {head(url)} of {end}")
        return False
    first = int(rpc(url, "eth_getBlockByNumber", [hex(start), False])["timestamp"], 16)
    last = int(rpc(url, "eth_getBlockByNumber", [hex(end), False])["timestamp"], 16)
    per_block = (last - first) / blocks
    print(f"blocks {start} to {end}: {per_block:.3f} s per block from header timestamps, asked for {seconds}")
    return abs(per_block - seconds) <= 0.1 * seconds


def main(argv):
    cmd, a = argv[1], argv[2:]
    ok = {
        "roundcheck": lambda: check_roundcheck(a[0], int(a[1]), float(a[2])),
        "rate": lambda: check_rate(a[0], float(a[1]), int(a[2]) if len(a) > 2 else None),
        "stepback": lambda: check_stepback(a[0], a[1]),
        "lag": lambda: check_lag(a[0], a[1], a[2]),
        "nocall": lambda: check_nocall(a[0], a[1], a[2]),
        "blocktime": lambda: check_blocktime(a[0], a[1], int(a[2])),
    }[cmd]()
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
