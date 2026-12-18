#!/usr/bin/env python3
"""Chain helper for the local test chain. Python 3 standard library only.

Test tooling, see docs/agent-playbooks/local-test-chain.md. Every account it
sends from is a local test account: the image's deployer or a node address,
both through anvil impersonation, so no private key is read or written.

  chainctl.py head URL [L]               latest block; with L also its
                                         round and phase
  chainctl.py headers URL OUT STOPFILE   append "block, timestamp, seen" for
                                         every new block until STOPFILE exists
  chainctl.py setup URL RUNDIR           sample limit, then fund and stake
                                         every node under RUNDIR/nodes
  chainctl.py roundcheck URL RUNDIR L STOPFILE
                                         at every boundary kL read
                                         currentRound() on Redistribution and
                                         PriceOracle at kL-1 and kL, and the
                                         phase split at kL+L/4 and kL+L/2
  chainctl.py boundary URL RUNDIR L K|auto
                                         one boundary check: exit 1 on a
                                         mismatch, 2 when it cannot be read
  chainctl.py txscan URL RUNDIR L        every transaction to Redistribution:
                                         RUNDIR/txs.tsv, with the revealed
                                         hash and depth of each reveal, the
                                         truth of each claim and the round
                                         argument of each commit
  chainctl.py anchor URL RUNDIR [BLOCK]  currentRoundAnchor() at BLOCK
                                         (default the head)
  chainctl.py wait-block URL N           return once the head is at least N
  chainctl.py reorg URL DEPTH            replace the last DEPTH blocks
  chainctl.py snapshot URL               evm_snapshot, prints the id
  chainctl.py revert URL ID              evm_revert to a snapshot
  chainctl.py save URL FILE              dump the state for a later step back
  chainctl.py blocktime URL SECONDS      mine a block every SECONDS from now
                                         on (evm_setIntervalMining)
  chainctl.py profile DEPLOYED ROUND BLOCK_TIME L OUT
                                         write a chain profile file whose
                                         redistribution versions list
                                         switches to the second contract at
                                         ROUND (wasp #948); URL is not used
"""
import gzip
import json
import os
import sys
import time
import urllib.request

# Function selectors (keccak-256 of the signature, first 4 bytes), from the
# v0.9.4 ABI in the ethersphere/bee-localchain:0.9.4 image.
SEL_COMMIT = "0x5838d673"  # commit(bytes32,uint64)
SEL_REVEAL = "0xb6cd5822"  # reveal(uint8,bytes32,bytes32)
SEL_CLAIM = "0x63f5cf7c"  # claim(...)
SEL_CURRENT_ROUND = "0x8a19c8bc"  # currentRound()
SEL_PHASE_COMMIT = "0xd1e8b63d"  # currentPhaseCommit()
SEL_PHASE_REVEAL = "0x2f3906da"  # currentPhaseReveal()
SEL_PHASE_CLAIM = "0x8d8b6428"  # currentPhaseClaim()
SEL_CURRENT_ROUND_ANCHOR = "0x64c34a85"  # currentRoundAnchor()
SEL_SET_SAMPLE_MAX = "0xf69ee1d1"  # setSampleMaxValue(uint256)
SEL_MANAGE_STAKE = "0x663e54f9"  # manageStake(bytes32,uint256,uint8)
SEL_APPROVE = "0x095ea7b3"  # approve(address,uint256)
SEL_TRANSFER = "0xa9059cbb"  # transfer(address,uint256)
SEL_BALANCE_OF = "0x70a08231"  # balanceOf(address)

# Event topics (keccak-256 of the signature), from the same ABI. Neither
# event has an indexed field: every value is in the data.
TOPIC_REVEALED = "0x13fc17fd71632266fe82092de6dd91a06b4fa68d8dc950492e5421cbed55a6a5"  # Revealed(uint256,bytes32,uint256,uint256,bytes32,uint8)
TOPIC_TRUTH = "0x34e8eda4cd857cd2865becf58a47748f31415f4a382cbb2cc0c64b9a27c717be"  # TruthSelected(bytes32,uint8)

TX_KIND = {SEL_COMMIT: "commit", SEL_REVEAL: "reveal", SEL_CLAIM: "claim", SEL_SET_SAMPLE_MAX: "setSampleMaxValue"}

# Custom errors of Redistribution and StakeRegistry v0.9.4, and Solidity's
# Panic, which a checked subtraction below zero raises.
ERRORS = {
    "0x646cf558": "AlreadyClaimed",
    "0xbfec5558": "AlreadyCommitted",
    "0xa89ac151": "AlreadyRevealed",
    "0x7a0c0fd6": "CommitRoundNotStarted",
    "0x50ff7c00": "CommitRoundOver",
    "0x36b7884b": "FirstRevealDone",
    "0x0a0744c5": "MustStake2Rounds",
    "0x842a9e0a": "NoCommitsReceived",
    "0xd9500915": "NoMatchingCommit",
    "0x6fbabc77": "NoReveals",
    "0x6f118d82": "NotClaimPhase",
    "0xdc816a87": "NotCommitPhase",
    "0xb78fd5c6": "NotMatchingOwner",
    "0xd1088db6": "NotRevealPhase",
    "0x039f2e18": "NotStaked",
    "0x83d9b7bd": "OutOfDepth",
    "0x3b5f43a3": "OutOfDepthClaim",
    "0x14ebbbe4": "OutOfDepthReveal",
    "0x5baef6b6": "PhaseLastBlock",
    "0xb6052cdf": "ReserveCheckFailed",
    "0xe2586bcc": "WrongPhase",
    "0xa8cab3d1": "Frozen",
    "0x8ecf3d03": "BelowMinimumStake",
    "0x4e487b71": "Panic",
}

ETH_PER_NODE = 10 * 10**18
BZZ_PER_NODE = 10**20  # 10,000 BZZ (16 decimals)
STAKE = 10**18  # 100 BZZ, ten times the contract minimum
MAX_UINT = 2**256 - 1


def phase_of(block, length):
    """The contract's phase of a block (Redistribution.sol:818-933)."""
    p = block % length
    if p < length // 4:
        return "commit"
    if p < length // 2:
        return "reveal"
    return "claim"


def last_commit_block(length):
    """The phase block of the last block a commit can succeed in; a commit at
    length/4 - 1 reverts with PhaseLastBlock (Redistribution.sol:319-320)."""
    return length // 4 - 2


def error_name(data):
    if not data or len(data) < 10:
        return ""
    sel = data[:10].lower()
    return ERRORS.get(sel, sel)


class RPCError(Exception):
    def __init__(self, err):
        super().__init__(err.get("message", str(err)))
        self.data = err.get("data")


def rpc(url, method, params=None, timeout=30):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params or []}).encode()
    req = urllib.request.Request(url, body, {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        res = json.load(r)
    if "error" in res:
        raise RPCError(res["error"])
    return res["result"]


def head(url):
    return int(rpc(url, "eth_blockNumber"), 16)


def word(v):
    if isinstance(v, str):
        return v.lower().replace("0x", "").rjust(64, "0")
    return format(v, "064x")


def call(url, to, data, block="latest"):
    tag = block if isinstance(block, str) else hex(block)
    return rpc(url, "eth_call", [{"to": to, "data": data}, tag])


def send_as(url, frm, tx, wait=120):
    rpc(url, "anvil_impersonateAccount", [frm])
    try:
        h = rpc(url, "eth_sendTransaction", [dict(tx, **{"from": frm})])
    finally:
        rpc(url, "anvil_stopImpersonatingAccount", [frm])
    end = time.time() + wait
    while time.time() < end:
        rc = rpc(url, "eth_getTransactionReceipt", [h])
        if rc:
            if int(rc["status"], 16) != 1:
                raise SystemExit(f"transaction from {frm} to {tx.get('to')} reverted")
            return int(rc["blockNumber"], 16)
        time.sleep(0.2)
    raise SystemExit(f"transaction from {frm} not mined in {wait} s")


def load_run(rundir):
    with open(os.path.join(rundir, "contracts", "deployed.json")) as f:
        d = json.load(f)
    c = {k: v["address"] for k, v in d["contracts"].items()}
    with open(os.path.join(rundir, "contracts", "deployer.txt")) as f:
        c["deployer"] = f.read().strip()
    return c


def node_dirs(rundir):
    base = os.path.join(rundir, "nodes")
    if not os.path.isdir(base):
        return []
    return [os.path.join(base, n) for n in sorted(os.listdir(base)) if os.path.isfile(os.path.join(base, n, "address"))]


def setup(url, rundir):
    c = load_run(rundir)
    # The deployed sample limit makes a claim pass the reserve-size estimate
    # only with about 1.4 M chunks at depth 0; the local nodes hold a few
    # thousand. The same change was made on the bench-1 private chain.
    b = send_as(url, c["deployer"], {"to": c["redistribution"], "data": SEL_SET_SAMPLE_MAX + word(MAX_UINT)})
    print(f"setSampleMaxValue mined in block {b}")
    for nd in node_dirs(rundir):
        with open(os.path.join(nd, "address")) as f:
            addr = f.read().strip()
        rpc(url, "anvil_setBalance", [addr, hex(ETH_PER_NODE)])
        send_as(url, c["deployer"], {"to": c["bzzToken"], "data": SEL_TRANSFER + word(addr) + word(BZZ_PER_NODE)})
        send_as(url, addr, {"to": c["bzzToken"], "data": SEL_APPROVE + word(c["staking"]) + word(STAKE)})
        # Nonce 0: a fresh node derives its overlay with a zero nonce
        # (pkg/node/statestore.go overlayNonceExists), so the staked overlay
        # is the node's own and it does not change its stake at start.
        b = send_as(url, addr, {"to": c["staking"], "data": SEL_MANAGE_STAKE + word(0) + word(STAKE) + word(0)})
        with open(os.path.join(nd, "stake-block"), "w") as f:
            f.write(f"{b}\n")
        print(f"{os.path.basename(nd)} funded and staked in block {b}")


class Watch:
    """When a background loop of a run must stop: the run's STOP file
    exists, the run directory is gone, or the run's anvil has not been
    running for `grace` seconds (a step back restarts it, briefly)."""

    def __init__(self, stopfile, grace=120):
        self.stopfile = stopfile
        self.rundir = os.path.dirname(os.path.abspath(stopfile))
        self.grace = grace
        self.dead_since = None

    def anvil_alive(self):
        try:
            with open(os.path.join(self.rundir, "chain", "anvil.pid")) as f:
                os.kill(int(f.read().strip()), 0)
            return True
        except (OSError, ValueError):
            return False

    def stop(self, now=None):
        now = time.time() if now is None else now
        if os.path.exists(self.stopfile) or not os.path.isdir(self.rundir):
            return True
        if self.anvil_alive():
            self.dead_since = None
            return False
        if self.dead_since is None:
            self.dead_since = now
        return now - self.dead_since > self.grace


def headers(url, out, stopfile):
    last = -1
    w = Watch(stopfile)
    with open(out, "a", buffering=1) as f:
        while not w.stop():
            try:
                n = head(url)
                for b in range(last + 1, n + 1):
                    blk = rpc(url, "eth_getBlockByNumber", [hex(b), False])
                    if blk is None:
                        continue
                    f.write(f"{b}\t{int(blk['timestamp'], 16)}\t{time.time():.3f}\n")
                    last = b
                if n < last:  # step back or restart from an earlier state
                    f.write(f"{n}\tstep-back-from-{last}\t{time.time():.3f}\n")
                    last = n
            except Exception:  # anvil restarting; keep trying
                pass
            time.sleep(0.05)


def check_boundary(url, c, length, k):
    """Reads both contracts around boundary kL and the phase split of round
    k. Returns (ok, description)."""
    b = k * length
    res = []
    for name in ("redistribution", "priceOracle"):
        lo = int(call(url, c[name], SEL_CURRENT_ROUND, b - 1), 16)
        hi = int(call(url, c[name], SEL_CURRENT_ROUND, b), 16)
        res.append((name, lo, hi))
    r4, r2 = b + length // 4, b + length // 2
    split = [
        int(call(url, c["redistribution"], SEL_PHASE_COMMIT, r4 - 1), 16),
        int(call(url, c["redistribution"], SEL_PHASE_REVEAL, r4), 16),
        int(call(url, c["redistribution"], SEL_PHASE_REVEAL, r2 - 1), 16),
        int(call(url, c["redistribution"], SEL_PHASE_CLAIM, r2), 16),
    ]
    ok = all(lo == k - 1 and hi == k for _, lo, hi in res) and all(split)
    return ok, "\t".join(f"{n}:{lo}->{hi}" for n, lo, hi in res) + f"\tsplit:{''.join(map(str, split))}"


def first_boundary(rundir, length):
    """The first k for which both contracts exist at block kL - 1; on a fast
    chain with short rounds the deploy outlasts the first rounds."""
    with open(os.path.join(rundir, "contracts", "deployed.json")) as f:
        d = json.load(f)["contracts"]
    deployed = max(d["redistribution"]["block"], d["priceOracle"]["block"])
    return max(1, (deployed + 1 + length) // length)


def roundcheck(url, rundir, length, stopfile):
    c = load_run(rundir)
    out = os.path.join(rundir, "roundcheck.tsv")
    k = first_boundary(rundir, length)
    w = Watch(stopfile)
    with open(out, "a", buffering=1) as f:
        while not w.stop():
            b = k * length
            try:
                if head(url) < b + length // 2 + 1:
                    time.sleep(0.2)
                    continue
                ok, desc = check_boundary(url, c, length, k)
                f.write(f"{k}\t{b}\t{desc}\t{'ok' if ok else 'MISMATCH'}\n")
                k += 1
            except Exception as e:
                f.write(f"{k}\t{b}\terror\t{e}\n")
                time.sleep(1)


def revert_data(url, txhash):
    try:
        t = rpc(url, "debug_traceTransaction", [txhash, {"tracer": "callTracer"}])
    except RPCError:
        return ""
    return t.get("output") or ""


def data_words(data):
    """The 32-byte words of hex data, as hex strings without 0x."""
    d = (data or "")[2:] if (data or "").startswith("0x") else (data or "")
    return [d[i:i + 64] for i in range(0, len(d) - 63, 64)]


def tx_detail(kind, tx_input, logs, redis):
    """What a lottery transaction carried: (hash, depth, round). A reveal's
    revealed hash and depth come from its Revealed event, a claim's from
    TruthSelected (the round's truth), a commit's round from its input."""
    if kind == "commit":
        w = data_words("0x" + tx_input[10:])
        return "", "", str(int(w[1], 16)) if len(w) > 1 else ""
    topic = {"reveal": TOPIC_REVEALED, "claim": TOPIC_TRUTH}.get(kind)
    for lg in logs or []:
        if (lg.get("address") or "").lower() != redis or not lg.get("topics") or lg["topics"][0].lower() != topic:
            continue
        w = data_words(lg.get("data"))
        if kind == "reveal" and len(w) >= 6:
            return "0x" + w[4], str(int(w[5], 16)), str(int(w[0], 16))
        if kind == "claim" and len(w) >= 2:
            return "0x" + w[0], str(int(w[1], 16)), ""
    return "", "", ""


def round_anchor(url, rundir, block="latest"):
    """currentRoundAnchor() of the run's Redistribution at block."""
    c = load_run(rundir)
    return call(url, c["redistribution"], SEL_CURRENT_ROUND_ANCHOR, block)


def txscan(url, rundir, length):
    c = load_run(rundir)
    redis = c["redistribution"].lower()
    names = {}
    for nd in node_dirs(rundir):
        with open(os.path.join(nd, "address")) as f:
            names[f.read().strip().lower()] = os.path.basename(nd)
    n = head(url)
    out = os.path.join(rundir, "txs.tsv")
    with open(out, "w") as f:
        f.write("block\tround\tphase_block\tphase\tkind\tnode\tstatus\terror\thash\tdepth\targ_round\ttx\n")
        for b in range(0, n + 1):
            blk = rpc(url, "eth_getBlockByNumber", [hex(b), True])
            for t in blk["transactions"]:
                if (t.get("to") or "").lower() != redis:
                    continue
                rc = rpc(url, "eth_getTransactionReceipt", [t["hash"]])
                ok = int(rc["status"], 16) == 1
                kind = TX_KIND.get(t["input"][:10], t["input"][:10])
                err = "" if ok else error_name(revert_data(url, t["hash"]))
                who = names.get(t["from"].lower(), "other")
                h, depth, arg = tx_detail(kind, t["input"], rc.get("logs"), redis)
                f.write(f"{b}\t{b // length}\t{b % length}\t{phase_of(b, length)}\t{kind}\t{who}\t{'ok' if ok else 'reverted'}\t{err}\t{h}\t{depth}\t{arg}\t{t['hash']}\n")
    print(f"scanned blocks 0..{n} into {out}")


# A marker transaction goes into the first replaced block, so the new
# blocks differ from the old ones even when anvil would build an identical
# empty block (same parent, same whole-second timestamp).
REORG_MARKER = "0x000000000000000000000000000000000000dEaD"


def reorg(url, depth):
    """Replaces the last DEPTH blocks with new ones at the same height
    (anvil_reorg). Transactions in the replaced blocks are dropped; their
    hashes are printed so a run can tell what the nodes must resend."""
    n = head(url)
    nums = list(range(n - depth + 1, n + 1))
    before = {b: rpc(url, "eth_getBlockByNumber", [hex(b), False]) for b in nums}
    rpc(url, "anvil_setBalance", [REORG_MARKER, hex(10**18)])
    rpc(url, "anvil_impersonateAccount", [REORG_MARKER])
    try:
        rpc(url, "anvil_reorg", [depth, [[{"from": REORG_MARKER, "to": REORG_MARKER, "value": "0x1"}, 0]]])
    finally:
        rpc(url, "anvil_stopImpersonatingAccount", [REORG_MARKER])
    changed = 0
    for b in nums:
        after = rpc(url, "eth_getBlockByNumber", [hex(b), False])
        if after and after["hash"] != before[b]["hash"]:
            changed += 1
    dropped = [t for b in nums for t in before[b]["transactions"]]
    print(f"reorg depth {depth} at head {n}: {changed} of {depth} blocks replaced; dropped transactions: {dropped}")
    if changed != depth:
        raise SystemExit("reorg did not replace every block")


def save(url, path):
    """Writes the state in the JSON form anvil --load-state reads."""
    raw = rpc(url, "anvil_dumpState", [], timeout=120)
    data = bytes.fromhex(raw[2:] if raw.startswith("0x") else raw)
    try:
        data = gzip.decompress(data)
    except OSError:
        pass
    json.loads(data)  # must be the JSON state
    with open(path, "wb") as f:
        f.write(data)
    print(f"saved state at block {head(url)} to {path}")


def blocktime(url, seconds):
    """Changes anvil's block interval while the chain runs
    (evm_setIntervalMining, whole seconds). Prints the head and the wall
    time at the change, so a run can find the first block at the new
    interval."""
    if seconds < 1:
        raise SystemExit("blocktime: whole seconds, at least 1")
    before = head(url)
    rpc(url, "evm_setIntervalMining", [seconds])
    print(f"{time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())} block time {seconds} s from head {before} at {time.time():.3f}")


CHAIN_ID = 12345  # anvil --chain-id in localchain.sh


def profile_yaml(deployed, switch_round, block_time, length):
    """A chain profile file (wasp #948) for the local test chain: no base,
    every contract of deployed.json, and the redistribution contract as a
    versions list, the first contract (ABI v0.9.4) from round 0 and the
    second (redistribution_v095, ABI v0.9.5) from switch_round. It states
    the round length, and for a reveal phase of 20 blocks or less a reveal
    guard cancel-at-remaining-blocks that fits it: 10, or L/4 - 1 when
    that is smaller, but at least 5."""
    c = deployed["contracts"]
    if "redistribution_v095" not in c:
        raise ValueError("deployed.json has no redistribution_v095: deploy with LC_SECOND_REDISTRIBUTION=v0.9.5")
    if switch_round < 1:
        raise ValueError("the switch round must be at least 1")
    lines = [
        "# Written by scripts/localchain (wasp #948): the redistribution",
        f"# contract switches to the second one at round {switch_round}.",
        "name: localchain",
        f"chain-id: {CHAIN_ID}",
        "block-time:",
        f"  fallback: {block_time:g}s",
        "randomness: beacon",
        "contracts:",
        "  postage-stamp:",
        f"    address: \"{c['postageStamp']['address']}\"",
        f"    deploy-block: {int(c['postageStamp']['block'])}",
        "  redistribution:",
        "    versions:",
        f"      - address: \"{c['redistribution']['address']}\"",
        "        abi: v0.9.4",
        "        from-round: 0",
        f"      - address: \"{c['redistribution_v095']['address']}\"",
        "        abi: v0.9.5",
        f"        from-round: {switch_round}",
        "  staking:",
        f"    address: \"{c['staking']['address']}\"",
        "tokens:",
        "  swarm:",
        f"    address: \"{c['bzzToken']['address']}\"",
        "storage-incentives:",
        f"  blocks-per-round: {length}",
    ]
    if length // 4 <= 20:
        # it must be above 4 and below L/4 (pkg/storageincentives
        # ValidateRoundCounts); 10 for 76-block rounds
        cancel = max(5, min(10, length // 4 - 1))
        lines += ["  reveal-guard:", f"    cancel-at-remaining-blocks: {cancel}"]
    lines += ["postage:", "  snapshot: off"]
    return "\n".join(lines) + "\n"


def main(argv):
    if len(argv) < 3:
        print(__doc__)
        return 2
    cmd, url = argv[1], argv[2]
    a = argv[3:]
    if cmd == "profile":
        # chainctl.py profile DEPLOYED ROUND BLOCK_TIME L OUT: no URL
        a = argv[2:]
        try:
            text = profile_yaml(json.load(open(a[0])), int(a[1]), float(a[2]), int(a[3]))
        except ValueError as e:
            print(f"profile: {e}", file=sys.stderr)
            return 2
        tmp = a[4] + ".tmp"
        with open(tmp, "w") as f:
            f.write(text)
        os.replace(tmp, a[4])
        return 0
    if cmd == "head":
        n = head(url)
        if not a:
            # Without the run's round length there is no round to name.
            print(f"block {n}")
        else:
            length = int(a[0])
            print(f"block {n} round {n // length} phase_block {n % length} phase {phase_of(n, length)}")
    elif cmd == "headers":
        headers(url, a[0], a[1])
    elif cmd == "setup":
        setup(url, a[0])
    elif cmd == "roundcheck":
        roundcheck(url, a[0], int(a[1]), a[2])
    elif cmd == "boundary":
        length = int(a[1])
        k = first_boundary(a[0], length) if a[2] == "auto" else int(a[2])
        while head(url) < k * length + length // 2 + 1:
            time.sleep(0.2)
        try:
            ok, desc = check_boundary(url, load_run(a[0]), length, k)
        except Exception as e:
            print(f"error at boundary {k * length}: {e}")
            return 2
        print(("ok " if ok else "MISMATCH ") + f"L={length} boundary {k * length}: " + desc)
        return 0 if ok else 1
    elif cmd == "txscan":
        txscan(url, a[0], int(a[1]))
    elif cmd == "anchor":
        block = int(a[1]) if len(a) > 1 else head(url)
        print(f"{time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())} anchor at block {block}: {round_anchor(url, a[0], block)}")
    elif cmd == "wait-block":
        while head(url) < int(a[0]):
            time.sleep(0.5)
    elif cmd == "reorg":
        reorg(url, int(a[0]))
    elif cmd == "snapshot":
        print(rpc(url, "evm_snapshot"))
    elif cmd == "revert":
        print(rpc(url, "evm_revert", [a[0]]))
    elif cmd == "save":
        save(url, a[0])
    elif cmd == "blocktime":
        blocktime(url, int(a[0]))
    else:
        print(__doc__)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
