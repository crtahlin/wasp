#!/usr/bin/env python3
"""A scripted early player on the second Redistribution contract (wasp #1001).

Test tooling for the local test chain, see
docs/agent-playbooks/local-test-chain.md. Python 3 standard library only;
every transaction is sent through anvil's account impersonation, so no key
exists. It never touches the first contract's play.

  earlyplayer.py stake URL RUNDIR NAME [STAKE_WEI]
      fund an account derived from NAME with ETH and BZZ, approve, and
      stake it with nonce 0 and height 0; writes RUNDIR/players/NAME.json
  earlyplayer.py play URL RUNDIR NAME SCHEDULE STOPFILE
      play the second contract (deployed.json redistribution_v095) each
      round: SCHEDULE is a comma list used round after round, each item
      a block-in-round to commit at, or "none"; the reveal carries a hash
      that differs from any node's sample, at depth 0, sent at the first
      reveal block. One line per round goes to RUNDIR/players/NAME.tsv:
      round, item, commit block or error, reveal block or error, frozen.
      A commit refused with MustStake2Rounds() is logged as frozen.
  earlyplayer.py frozen URL RUNDIR NAME
      print the staking contract's lastUpdatedBlockNumberOfAddress and the
      head: a value above the head minus 2 rounds means frozen
"""
import hashlib
import json
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import chainctl  # noqa: E402

SEL_WRAP_COMMIT = "0xce987745"  # wrapCommit(bytes32,uint8,bytes32,bytes32)
SEL_OVERLAY_OF = "0x97adedb5"  # overlayOfAddress(address)
SEL_LAST_UPDATED = "0xd1052d1f"  # lastUpdatedBlockNumberOfAddress(address)
MIN_STAKE = 10**17  # Staking.sol MIN_STAKE at height 0


def account(name):
    return "0x" + hashlib.sha256(("wasp-1001-early-player-" + name).encode()).hexdigest()[:40]


def players_dir(rundir):
    d = os.path.join(rundir, "players")
    os.makedirs(d, exist_ok=True)
    return d


def contracts(rundir):
    with open(os.path.join(rundir, "contracts", "deployed.json")) as f:
        d = json.load(f)["contracts"]
    with open(os.path.join(rundir, "contracts", "deployer.txt")) as f:
        deployer = f.read().strip()
    return {k: v["address"] for k, v in d.items()}, deployer


def send(url, frm, tx, wait=60):
    """Send as frm; returns (block, ok, error)."""
    chainctl.rpc(url, "anvil_impersonateAccount", [frm])
    try:
        try:
            h = chainctl.rpc(url, "eth_sendTransaction", [dict(tx, **{"from": frm, "gas": hex(3_000_000)})])
        except chainctl.RPCError as e:
            return None, False, chainctl.error_name(e.data if isinstance(e.data, str) else "") or str(e)
    finally:
        chainctl.rpc(url, "anvil_stopImpersonatingAccount", [frm])
    end = time.time() + wait
    while time.time() < end:
        rc = chainctl.rpc(url, "eth_getTransactionReceipt", [h])
        if rc:
            ok = int(rc["status"], 16) == 1
            err = "" if ok else chainctl.error_name(chainctl.revert_data(url, h) or "")
            return int(rc["blockNumber"], 16), ok, err
        time.sleep(0.1)
    return None, False, "not mined"


def stake(url, rundir, name, amount):
    c, deployer = contracts(rundir)
    addr = account(name)
    chainctl.rpc(url, "anvil_setBalance", [addr, hex(chainctl.ETH_PER_NODE)])
    chainctl.send_as(url, deployer, {"to": c["bzzToken"], "data": chainctl.SEL_TRANSFER + chainctl.word(addr) + chainctl.word(amount)})
    chainctl.send_as(url, addr, {"to": c["bzzToken"], "data": chainctl.SEL_APPROVE + chainctl.word(c["staking"]) + chainctl.word(amount)})
    b = chainctl.send_as(url, addr, {"to": c["staking"], "data": chainctl.SEL_MANAGE_STAKE + chainctl.word(0) + chainctl.word(amount) + chainctl.word(0)})
    overlay = chainctl.call(url, c["staking"], SEL_OVERLAY_OF + chainctl.word(addr))
    out = {"name": name, "address": addr, "overlay": overlay, "stake": amount, "stake_block": b}
    with open(os.path.join(players_dir(rundir), name + ".json"), "w") as f:
        json.dump(out, f, indent=2)
    print(json.dumps(out))


def frozen(url, rundir, name):
    c, _ = contracts(rundir)
    with open(os.path.join(players_dir(rundir), name + ".json")) as f:
        p = json.load(f)
    last = int(chainctl.call(url, c["staking"], SEL_LAST_UPDATED + chainctl.word(p["address"])), 16)
    print(json.dumps({"name": name, "last_updated": last, "head": chainctl.head(url)}))


def play(url, rundir, name, schedule, stopfile):
    c, _ = contracts(rundir)
    redis = c["redistribution_v095"]
    with open(os.path.join(rundir, "run.json")) as f:
        length = json.load(f)["round_length"]
    with open(os.path.join(players_dir(rundir), name + ".json")) as f:
        p = json.load(f)
    addr, overlay = p["address"], p["overlay"]
    items = schedule.split(",")
    tsv = open(os.path.join(players_dir(rundir), name + ".tsv"), "a", buffering=1)
    reveal_at = length // 4
    k = 0
    done = set()
    while not os.path.exists(stopfile):
        head = chainctl.head(url)
        rnd, bir = divmod(head, length)
        if rnd in done or bir > reveal_at + 2:
            time.sleep(0.2)
            continue
        item = items[k % len(items)]
        k += 1
        done.add(rnd)
        if item == "none":
            tsv.write(f"{rnd}\tnone\t\t\t\n")
            continue
        at = int(item)
        while chainctl.head(url) % length < at and chainctl.head(url) // length == rnd:
            time.sleep(0.1)
        nonce = hashlib.sha256(f"{name}-{rnd}-nonce".encode()).hexdigest()
        h = hashlib.sha256(f"{name}-{rnd}-wrong-sample".encode()).hexdigest()
        obf = chainctl.call(url, redis, SEL_WRAP_COMMIT + overlay[2:].rjust(64, "0") + chainctl.word(0) + h + nonce)
        cb, cok, cerr = send(url, addr, {"to": redis, "data": chainctl.SEL_COMMIT + obf[2:] + chainctl.word(rnd)})
        if not cok:
            tsv.write(f"{rnd}\t{item}\terror:{cerr}\t\t{'frozen' if 'MustStake2Rounds' in cerr else ''}\n")
            continue
        while chainctl.head(url) < rnd * length + reveal_at:
            time.sleep(0.1)
        rb, rok, rerr = send(url, addr, {"to": redis, "data": chainctl.SEL_REVEAL + chainctl.word(0) + h + nonce})
        tsv.write(f"{rnd}\t{item}\t{cb}\t{rb if rok else 'error:' + rerr}\t\n")


def main(argv):
    if len(argv) < 2:
        raise SystemExit(__doc__)
    cmd = argv[1]
    if cmd == "stake":
        stake(argv[2], argv[3], argv[4], int(argv[5]) if len(argv) > 5 else MIN_STAKE)
    elif cmd == "play":
        play(argv[2], argv[3], argv[4], argv[5], argv[6])
    elif cmd == "frozen":
        frozen(argv[2], argv[3], argv[4])
    else:
        raise SystemExit(__doc__)


if __name__ == "__main__":
    main(sys.argv)
