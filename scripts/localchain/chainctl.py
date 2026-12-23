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
  chainctl.py txscan URL RUNDIR L        every transaction to a
                                         Redistribution of deployed.json
                                         (every redistribution_* too, wasp
                                         #1028): RUNDIR/txs.tsv, with the
                                         contract's name, the revealed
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
  chainctl.py deploy-set URL OUTDIR STAKING POSTAGE LENGTH BASE_L
                                         deploy the second contract set
                                         (wasp #1028) from OUTDIR/set/;
                                         STAKING, POSTAGE 0 or 1, LENGTH
                                         a round length or -
  chainctl.py set-profile DEPLOYED round|block N BLOCK_TIME L OUT
                                         a chain profile file that switches
                                         to the second set at round N or
                                         block N; URL is not used
  chainctl.py pause URL RUNDIR NAME      pause() a contract: staking_1,
                                         postage_1, staking_2, postage_2
                                         or a deployed.json name
  chainctl.py sync-price URL RUNDIR      give priceOracle_2 and its postage
                                         stamp the first oracle's price
  chainctl.py copy-batches URL RUNDIR [--except I[,I]] [--balance I=V]
                                         copy the first postage stamp's
                                         batches into postageStamp_2 with
                                         copyBatchBulk; I is a batch's
                                         index in creation order, V its
                                         copied remaining balance per chunk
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


def send_receipt(url, frm, tx, wait=120):
    """Sends tx from frm through anvil impersonation and returns its
    receipt once mined; a revert or no receipt in wait seconds exits."""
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
            return rc
        time.sleep(0.2)
    raise SystemExit(f"transaction from {frm} not mined in {wait} s")


def send_as(url, frm, tx, wait=120):
    return int(send_receipt(url, frm, tx, wait)["blockNumber"], 16)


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


def redistribution_contracts(rundir, length):
    """Every Redistribution contract of deployed.json (redistribution and
    each redistribution_* added later, wasp #1028), as {address: (name,
    round length)}; a contract without round_length has the run's."""
    with open(os.path.join(rundir, "contracts", "deployed.json")) as f:
        d = json.load(f)["contracts"]
    out = {}
    for name, v in d.items():
        if name == "redistribution" or name.startswith("redistribution_"):
            out[v["address"].lower()] = (name, int(v.get("round_length", length)))
    return out


def txscan(url, rundir, length):
    """Every transaction to a Redistribution contract of the run, with the
    contract's name, and its round and phase by that contract's round
    length."""
    contracts = redistribution_contracts(rundir, length)
    names = {}
    for nd in node_dirs(rundir):
        with open(os.path.join(nd, "address")) as f:
            names[f.read().strip().lower()] = os.path.basename(nd)
    n = head(url)
    out = os.path.join(rundir, "txs.tsv")
    with open(out, "w") as f:
        f.write("block\tround\tphase_block\tphase\tkind\tnode\tstatus\terror\thash\tdepth\targ_round\ttx\tcontract\n")
        for b in range(0, n + 1):
            blk = rpc(url, "eth_getBlockByNumber", [hex(b), True])
            for t in blk["transactions"]:
                to = (t.get("to") or "").lower()
                if to not in contracts:
                    continue
                cname, cl = contracts[to]
                rc = rpc(url, "eth_getTransactionReceipt", [t["hash"]])
                ok = int(rc["status"], 16) == 1
                kind = TX_KIND.get(t["input"][:10], t["input"][:10])
                err = "" if ok else error_name(revert_data(url, t["hash"]))
                who = names.get(t["from"].lower(), "other")
                h, depth, arg = tx_detail(kind, t["input"], rc.get("logs"), to)
                f.write(f"{b}\t{b // cl}\t{b % cl}\t{phase_of(b, cl)}\t{kind}\t{who}\t{'ok' if ok else 'reverted'}\t{err}\t{h}\t{depth}\t{arg}\t{t['hash']}\t{cname}\n")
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


# ---------------------------------------------------------------------------
# The second contract set of the contract switch measurements (wasp #1028,
# docs/experiments/contract-set-switch/spec.md, Measurement): a second
# staking contract, a second postage stamp, a second round length, or any
# of them together, always with a new Redistribution, because every link
# between the contracts is set in a constructor.

# Selectors and role hashes, keccak-256 of the signature or the role name,
# computed with Foundry's cast; TestCastConstants checks them again.
SEL_STAKES = "0x5d4844ea"  # Stakes()
SEL_POSTAGE_CONTRACT = "0x18350096"  # PostageContract()
SEL_ORACLE_CONTRACT = "0x69da9114"  # OracleContract()
SEL_POSTAGE_STAMP = "0xe0632c64"  # postageStamp()
SEL_HAS_ROLE = "0x91d14854"  # hasRole(bytes32,address)
SEL_GRANT_ROLE = "0x2f2ff15d"  # grantRole(bytes32,address)
SEL_PAUSE = "0x8456cb59"  # pause()
SEL_PAUSED = "0x5c975abb"  # paused()
SEL_COPY_BATCH_BULK = "0x4bb13e34"  # copyBatchBulk((bytes32,address,uint8,uint8,bool,uint256)[])
SEL_BATCHES = "0xc81e25ab"  # batches(bytes32)
SEL_REMAINING_BALANCE = "0xd71ba7c4"  # remainingBalance(bytes32)
SEL_CURRENT_PRICE = "0x9d1b464a"  # currentPrice() of PriceOracle
SEL_ORACLE_SET_PRICE = "0xdaafe0a5"  # setPrice(uint32) of PriceOracle
SEL_LAST_PRICE = "0x053f14da"  # lastPrice() of PostageStamp
SEL_BZZ_TOKEN = "0x420fc4db"  # bzzToken()
ROLE_ADMIN = "0x" + "00" * 32  # DEFAULT_ADMIN_ROLE
ROLE_REDISTRIBUTOR = "0x3e35b14a9f4fef84b59f9bdcd3044fc28783144b7e42bfb2cd075e6a02cb0828"
ROLE_PRICE_UPDATER = "0xd96ba01d6560c2ab35f2940dd8d70c5f5fe06236c72674237120515918198fb0"
ROLE_PRICE_ORACLE = "0x1337d7d57528a8879766fdf2d0456253114c66c4fc263c97168bfdb007c64c66"
# BatchCreated(bytes32,uint256,uint256,address,uint8,uint8,bool), batch ID
# indexed; CopyBatchFailed(uint256,bytes32), nothing indexed
TOPIC_BATCH_CREATED = "0x9b088e2c89b322a3c1d81515e1c88db3d386d022926f0e2d0b9b5813b7413d58"
TOPIC_COPY_BATCH_FAILED = "0x7ded044f9ef68a0ffb6bdb48c80387f300787e7492659224ad140db77893950d"

NETWORK_ID = 4242  # the StakeRegistry's network ID, as in deploy.sh
MIN_BUCKET_DEPTH = 16  # PostageStamp's, as the image's deploy/local/001 sets it

# The names the second set gets in deployed.json; pause takes the spec's
# names for the first contracts too.
PAUSE_NAMES = {"staking_1": "staking", "postage_1": "postageStamp", "staking_2": "staking_2", "postage_2": "postageStamp_2"}


def set_plan(staking, postage, length, base_length, network_id=NETWORK_ID):
    """The second contract set as a list of steps, and a warning or "":

      ("deploy", NAME, ARTIFACT, ARGS)  ARGS: ("addr", NAME) or ("uint", N)
      ("grant", NAME, ROLE, GRANTEE)    NAME.grantRole(ROLE, GRANTEE),
                                        read back with hasRole
      ("call", NAME, DATA)
      ("link", NAME, SELECTOR, WANT)    NAME's getter must answer WANT
      ("round", NAME)                   NAME's currentRound() at the head
                                        must be head / its round length

    The new Redistribution is always redistribution_2. A new postage stamp
    or a new round length needs a new PriceOracle (its postage stamp link
    and its ROUND_LENGTH are fixed at deploy), priceOracle_2. The warning
    says when the set's staking contract keeps the first PriceOracle while
    the set has another: wasp compares Staking.OracleContract() with
    Redistribution.OracleContract() (pkg/chaincheck, start.go), and wasp
    before #1042 does not play such a set. network_id is the StakeRegistry's
    network ID, swarmNetworkId of deployed.json."""
    if not (staking or postage or length):
        raise ValueError("no second contract set asked for")
    if length is not None and length == base_length:
        raise ValueError(f"LC_SECOND_ROUND_LENGTH {length} is the run's round length; leave it unset for no length change")
    new_oracle = bool(postage) or length is not None
    p = "postageStamp_2" if postage else "postageStamp"
    o = "priceOracle_2" if new_oracle else "priceOracle"
    s = "staking_2" if staking else "staking"
    r = "redistribution_2"
    steps = []
    if postage:
        steps.append(("deploy", p, "PostageStamp", [("addr", "bzzToken"), ("uint", MIN_BUCKET_DEPTH)]))
    if new_oracle:
        steps.append(("deploy", o, "PriceOracle", [("addr", p)]))
    if staking:
        steps.append(("deploy", s, "StakeRegistry", [("addr", "bzzToken"), ("uint", network_id), ("addr", o)]))
    steps.append(("deploy", r, "Redistribution", [("addr", s), ("addr", p), ("addr", o)]))
    steps.append(("grant", o, ROLE_PRICE_UPDATER, r))
    steps.append(("grant", s, ROLE_REDISTRIBUTOR, r))
    steps.append(("grant", p, ROLE_REDISTRIBUTOR, r))
    if new_oracle:
        # the new oracle sets the price on the set's postage stamp
        steps.append(("grant", p, ROLE_PRICE_ORACLE, o))
    if postage:
        # copyBatchBulk calls this.copyBatch, whose admin check then sees
        # the postage stamp itself as the caller; without this role every
        # copy fails with CopyBatchFailed (PostageStamp.sol 252-330 of
        # v0.9.4; seen on the local chain on 2026-12-23)
        steps.append(("grant", p, ROLE_ADMIN, p))
    # the same sample limit change as for the first contract (setup)
    steps.append(("call", r, SEL_SET_SAMPLE_MAX + word(MAX_UINT)))
    staking_oracle = o if staking else "priceOracle"
    steps += [("link", r, SEL_STAKES, s), ("link", r, SEL_POSTAGE_CONTRACT, p), ("link", r, SEL_ORACLE_CONTRACT, o),
              ("link", o, SEL_POSTAGE_STAMP, p), ("link", s, SEL_ORACLE_CONTRACT, staking_oracle)]
    if staking:
        steps.append(("link", s, SEL_BZZ_TOKEN, "bzzToken"))
    steps.append(("round", r))
    if new_oracle:
        steps.append(("round", o))
    warning = ""
    if staking_oracle != o:
        warning = ("the set's staking contract is the first one, whose OracleContract() is priceOracle, not priceOracle_2; "
                   "wasp before #1042 compares the two at start and will not play redistribution_2 (with LC_SECOND_STAKING=1 it does)")
    return steps, warning


def encode_args(args, addrs):
    out = ""
    for kind, v in args:
        out += word(addrs[v]) if kind == "addr" else word(int(v))
    return out


def deploy_set(url, outdir, staking, postage, length, base_length):
    """Deploys the second set of set_plan from the deployer of
    OUTDIR/deployer.txt, with the artifacts of OUTDIR/set/ (built by
    deploy-inner.sh), checks every role and link, and adds each new
    contract to OUTDIR/deployed.json with its deploy block and, for
    Redistribution and PriceOracle, its round length. OUTDIR/set.txt gets
    one line per contract and the warning, if any."""
    path = os.path.join(outdir, "deployed.json")
    with open(path) as f:
        d = json.load(f)
    steps, warning = set_plan(staking, postage, length, base_length, int(d.get("swarmNetworkId", NETWORK_ID)))
    with open(os.path.join(outdir, "deployer.txt")) as f:
        deployer = f.read().strip()
    addrs = {k: v["address"] for k, v in d["contracts"].items()}
    set_length = length if length is not None else base_length
    lines = []
    for st in steps:
        if st[0] == "deploy":
            _, name, art, args = st
            with open(os.path.join(outdir, "set", art + ".json")) as f:
                code = json.load(f)["bytecode"]
            rc = send_receipt(url, deployer, {"data": code + encode_args(args, addrs), "gas": hex(16_000_000)})
            addr = rc.get("contractAddress")
            if not addr:
                raise SystemExit(f"deploy of {name}: no contract address in the receipt")
            addrs[name] = addr
            entry = {"address": addr, "block": int(rc["blockNumber"], 16)}
            if art in ("Redistribution", "PriceOracle"):
                entry["round_length"] = set_length
            d["contracts"][name] = entry
            lines.append(f"{name} {addr} block {entry['block']}")
        elif st[0] == "grant":
            _, name, role, grantee = st
            send_as(url, deployer, {"to": addrs[name], "data": SEL_GRANT_ROLE + word(role) + word(addrs[grantee])})
            if int(call(url, addrs[name], SEL_HAS_ROLE + word(role) + word(addrs[grantee])), 16) != 1:
                raise SystemExit(f"role {role} on {name} not granted to {grantee}")
        elif st[0] == "call":
            send_as(url, deployer, {"to": addrs[st[1]], "data": st[2]})
        elif st[0] == "link":
            _, name, sel, want = st
            got = "0x" + call(url, addrs[name], sel)[-40:]
            if got.lower() != addrs[want].lower():
                raise SystemExit(f"link {name} {sel} answered {got}, want {want} {addrs[want]}")
            lines.append(f"link {name} {sel} = {want}")
        elif st[0] == "round":
            name = st[1]
            n = head(url)
            got = int(call(url, addrs[name], SEL_CURRENT_ROUND, n), 16)
            if got != n // set_length:
                raise SystemExit(f"{name}.currentRound() at block {n} answered {got}, want {n // set_length} for {set_length}-block rounds")
            lines.append(f"round {name} at block {n} = {got}")
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(d, f, indent=2)
        f.write("\n")
    os.replace(tmp, path)
    if warning:
        lines.append("warning " + warning)
    with open(os.path.join(outdir, "set.txt"), "w") as f:
        f.write("\n".join(lines) + "\n")
    print("\n".join(lines))
    return d


def pause(url, rundir, name):
    """pause() on a contract of the run, sent by the deployer (the admin,
    and the postage stamp's pauser), then paused() must be true. NAME is a
    deployed.json name or staking_1, postage_1, staking_2, postage_2."""
    c = load_run(rundir)
    key = PAUSE_NAMES.get(name, name)
    if key not in c or key == "deployer":
        raise SystemExit(f"pause: no contract {name} in deployed.json")
    b = send_as(url, c["deployer"], {"to": c[key], "data": SEL_PAUSE})
    if int(call(url, c[key], SEL_PAUSED), 16) != 1:
        raise SystemExit(f"pause: {name} does not report paused after block {b}")
    print(f"{time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())} paused {name} ({key}) in block {b}")


def sync_price(url, rundir):
    """Gives priceOracle_2, and through it the set's postage stamp, the
    first PriceOracle's current price, sent as the deployer (the oracles'
    admin) with setPrice(uint32), then reads both back. Without it a new
    PostageStamp has price 0, so copied batches lose no balance before the
    switch, and the first adjustPrice after it starts from the oracle's
    minimum. The first oracle adjusts its price at every claim and
    priceOracle_2 does not before the switch, so run it again shortly
    before the switch block."""
    c = load_run(rundir)
    if "priceOracle_2" not in c:
        raise SystemExit("sync-price: deployed.json has no priceOracle_2: the second set has the first price oracle")
    want = int(call(url, c["priceOracle"], SEL_CURRENT_PRICE), 16)
    b = send_as(url, c["deployer"], {"to": c["priceOracle_2"], "data": SEL_ORACLE_SET_PRICE + word(want)})
    got = int(call(url, c["priceOracle_2"], SEL_CURRENT_PRICE), 16)
    stamp = "0x" + call(url, c["priceOracle_2"], SEL_POSTAGE_STAMP)[-40:]
    stamp_price = int(call(url, stamp, SEL_LAST_PRICE), 16)
    first = int(call(url, c["postageStamp"], SEL_LAST_PRICE), 16)
    if got != want or stamp_price != want:
        raise SystemExit(f"sync-price: priceOracle_2 reads {got} and its postage stamp {stamp_price} after setPrice({want}) in block {b}")
    now = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    print(f"{now} price {want} set on priceOracle_2 and its postage stamp in block {b}")
    if first != want:
        print(f"{now} note: the first postage stamp's price is {first}, not the first oracle's {want}" +
              (" (no claim has set it yet)" if first == 0 else ""))
    return want


def parse_copy_args(args):
    """copy-batches options: --except I[,I...] and --balance I=V
    (repeatable). Returns (set of indexes, {index: balance})."""
    skip, balances = set(), {}
    i = 0
    while i < len(args):
        a = args[i]
        if a in ("--except", "--balance") and i + 1 >= len(args):
            raise ValueError(f"copy-batches: {a} needs a value: {'--except I[,I]' if a == '--except' else '--balance I=V'}")
        if a in ("--except", "--balance"):
            v = args[i + 1]
            i += 2
            try:
                if a == "--except":
                    skip |= {int(x) for x in v.split(",")}
                else:
                    k, bal = v.split("=", 1)
                    if int(k) in balances:
                        raise KeyError(int(k))
                    balances[int(k)] = int(bal)
            except ValueError:
                raise ValueError(f"copy-batches: {a} {v}: give numbers")
            except KeyError as e:
                raise ValueError(f"copy-batches: --balance given twice for batch {e.args[0]}")
        else:
            raise ValueError(f"copy-batches: unknown option {a}")
    if any(x < 0 for x in skip) or any(k < 0 or v < 1 for k, v in balances.items()):
        raise ValueError("copy-batches: indexes from 0, balances from 1")
    if skip & set(balances):
        raise ValueError("copy-batches: a batch is both left out and given a balance")
    return skip, balances


def batch_ids(url, postage, from_block):
    """The IDs of every batch created on postage, in the order of their
    BatchCreated events."""
    logs = rpc(url, "eth_getLogs", [{"address": postage, "topics": [TOPIC_BATCH_CREATED], "fromBlock": hex(from_block), "toBlock": "latest"}])
    logs = sorted(logs, key=lambda lg: (int(lg["blockNumber"], 16), int(lg["logIndex"], 16)))
    return ["0x" + lg["topics"][1][2:].lower().rjust(64, "0") for lg in logs]


def import_list(url, postage, ids, skip, balances, copied_to=None):
    """The ImportBatch tuples (id, owner, depth, bucket depth, immutable,
    remaining balance) of the batches of ids, read from postage now: the
    current depth from batches(id), the remaining balance from
    remainingBalance(id) unless balances gives another. Batches in skip,
    and batches postage no longer has (owner 0), are left out, as are
    batches with no balance left (unless balances gives one) and, with
    copied_to, batches that postage stamp already has (a run again after a
    partial failure). An index of skip or balances that is not a batch is
    refused."""
    bad = [i for i in sorted(skip | set(balances)) if i >= len(ids)]
    if bad:
        raise ValueError(f"copy-batches: no batch with index {bad[0]}; the postage stamp has {len(ids)}")
    out, left = [], []
    for i, bid in enumerate(ids):
        if i in skip:
            left.append((i, bid, "left out"))
            continue
        w = data_words(call(url, postage, SEL_BATCHES + word(bid)))
        owner = "0x" + w[0][-40:]
        if int(owner, 16) == 0:
            left.append((i, bid, "not on the first postage stamp any more"))
            continue
        if copied_to and int(data_words(call(url, copied_to, SEL_BATCHES + word(bid)))[0], 16) != 0:
            left.append((i, bid, "already on postageStamp_2"))
            continue
        if i in balances:
            rem = balances[i]
        else:
            rem = int(call(url, postage, SEL_REMAINING_BALANCE + word(bid)), 16)
            if rem == 0:
                left.append((i, bid, "no balance left on the first postage stamp"))
                continue
        out.append((i, bid, owner, int(w[1], 16), int(w[2], 16), int(w[3], 16) != 0, rem))
    return out, left


def encode_copy_batch_bulk(batches):
    """copyBatchBulk calldata for (id, owner, depth, bucket depth,
    immutable, remaining) tuples: a dynamic array of static tuples, so the
    offset, the length, then six words per batch."""
    data = SEL_COPY_BATCH_BULK + word(32) + word(len(batches))
    for bid, owner, depth, bucket, immutable, rem in batches:
        data += word(bid) + word(owner) + word(depth) + word(bucket) + word(1 if immutable else 0) + word(rem)
    return data


def copy_batches(url, rundir, args):
    """Copies the batches of the first postage stamp into postageStamp_2
    with copyBatchBulk, sent by the deployer, after funding postageStamp_2
    with the BZZ the copies represent (sum of remaining balance times
    2^depth), because copyBatch moves none. Every copy must emit
    BatchCreated on postageStamp_2; a CopyBatchFailed exits. Batches
    postageStamp_2 already has are skipped and not paid for again. Then
    sync_price gives postageStamp_2 the first oracle's price."""
    skip, balances = parse_copy_args(args)
    c = load_run(rundir)
    if "postageStamp_2" not in c:
        raise SystemExit("copy-batches: deployed.json has no postageStamp_2: deploy with LC_SECOND_POSTAGE=1")
    with open(os.path.join(rundir, "contracts", "deployed.json")) as f:
        start = int(json.load(f)["contracts"]["postageStamp"]["block"])
    ids = batch_ids(url, c["postageStamp"], start)
    todo, left = import_list(url, c["postageStamp"], ids, skip, balances, c["postageStamp_2"])
    if not todo:
        raise SystemExit("copy-batches: no batch to copy")
    total = sum(rem << depth for _, _, _, depth, _, _, rem in todo)
    send_as(url, c["deployer"], {"to": c["bzzToken"], "data": SEL_TRANSFER + word(c["postageStamp_2"]) + word(total)})
    rc = send_receipt(url, c["deployer"], {"to": c["postageStamp_2"], "data": encode_copy_batch_bulk([t[1:] for t in todo]), "gas": hex(16_000_000)})
    p2 = c["postageStamp_2"].lower()
    created = [lg["topics"][1] for lg in rc.get("logs") or [] if (lg.get("address") or "").lower() == p2 and lg["topics"][0].lower() == TOPIC_BATCH_CREATED]
    failed = [lg for lg in rc.get("logs") or [] if (lg.get("address") or "").lower() == p2 and lg["topics"][0].lower() == TOPIC_COPY_BATCH_FAILED]
    b = int(rc["blockNumber"], 16)
    now = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    for i, bid, owner, depth, bucket, imm, rem in todo:
        print(f"{now} copy batch {i} {bid} depth {depth} remaining {rem}{' (given)' if i in balances else ''}")
    for i, bid, why in left:
        print(f"{now} copy batch {i} {bid} {why}")
    print(f"{now} copyBatchBulk in block {b}: {len(created)} of {len(todo)} copied, {total} BZZ units sent to postageStamp_2")
    if failed or len(created) != len(todo):
        raise SystemExit(f"copy-batches: {len(failed)} CopyBatchFailed events, {len(created)} of {len(todo)} batches created; "
                         "copy-batches can be run again, it skips the batches already copied")
    sync_price(url, rundir)


def set_profile_yaml(deployed, block_time, length, switch_round=None, switch_block=None):
    """A chain profile file for a switch to the second set (wasp #1028):
    the redistribution versions list switches from redistribution (ABI
    v0.9.4) to redistribution_2 (ABI v0.9.5) at switch_round, or at
    switch_block with redistribution_2's round length; with staking_2, the
    staking list switches at the same point. The block must be a first
    block of a round under both lengths (rule V4 of the spec). The reveal
    guard's cancel-at-remaining-blocks is set as profile_yaml does, for the
    shorter of the two lengths. postageStamp_2 is not listed: a postage
    versions list needs wasp #1027."""
    c = deployed["contracts"]
    if "redistribution_2" not in c:
        raise ValueError("deployed.json has no redistribution_2: deploy with LC_SECOND_STAKING, LC_SECOND_POSTAGE or LC_SECOND_ROUND_LENGTH")
    if (switch_round is None) == (switch_block is None):
        raise ValueError("give either a switch round or a switch block")
    l2 = int(c["redistribution_2"].get("round_length", length))
    if switch_round is not None:
        if l2 != length:
            raise ValueError(f"redistribution_2 has {l2}-block rounds and the run {length}: give a switch block (switch-block), not a round")
        if switch_round < 1:
            raise ValueError("the switch round must be at least 1")
        at = [f"from-round: {switch_round}"]
        what = f"round {switch_round}"
    else:
        if switch_block < 1 or switch_block % length or switch_block % l2:
            raise ValueError(f"the switch block {switch_block} must be a multiple of both round lengths, {length} and {l2}")
        at = [f"from-block: {switch_block}", f"round-length: {l2}"]
        what = f"block {switch_block} ({l2}-block rounds from there)"
    ind = "        "
    lines = [
        "# Written by scripts/localchain (wasp #1028): the contracts switch",
        f"# to the second set at {what}.",
    ]
    if "postageStamp_2" in c:
        lines.append("# postageStamp_2 is not listed: postage versions need wasp #1027.")
    lines += [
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
        f"{ind}abi: v0.9.4",
        f"{ind}from-round: 0",
        f"      - address: \"{c['redistribution_2']['address']}\"",
        f"{ind}abi: v0.9.5",
    ] + [ind + a for a in at] + ["  staking:"]
    if "staking_2" in c:
        lines += [
            "    versions:",
            f"      - address: \"{c['staking']['address']}\"",
            f"{ind}abi: v0.9.4",
            f"{ind}from-round: 0",
            f"      - address: \"{c['staking_2']['address']}\"",
            f"{ind}abi: v0.9.4",
        ] + [ind + a for a in at]
    else:
        lines.append(f"    address: \"{c['staking']['address']}\"")
    lines += [
        "tokens:",
        "  swarm:",
        f"    address: \"{c['bzzToken']['address']}\"",
        "storage-incentives:",
        f"  blocks-per-round: {length}",
    ]
    shortest = min(length, l2)
    if shortest // 4 <= 20:
        cancel = max(5, min(10, shortest // 4 - 1))
        lines += ["  reveal-guard:", f"    cancel-at-remaining-blocks: {cancel}"]
    lines += ["postage:", "  snapshot: off"]
    return "\n".join(lines) + "\n"


def write_atomic(path, text):
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        f.write(text)
    os.replace(tmp, path)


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
        write_atomic(a[4], text)
        return 0
    if cmd == "set-profile":
        # chainctl.py set-profile DEPLOYED round|block N BLOCK_TIME L OUT
        a = argv[2:]
        try:
            if len(a) != 6 or a[1] not in ("round", "block"):
                raise ValueError("usage: set-profile DEPLOYED round|block N BLOCK_TIME L OUT")
            n = int(a[2])
            kw = {"switch_round": n} if a[1] == "round" else {"switch_block": n}
            text = set_profile_yaml(json.load(open(a[0])), float(a[3]), int(a[4]), **kw)
        except ValueError as e:
            print(f"set-profile: {e}", file=sys.stderr)
            return 2
        write_atomic(a[5], text)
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
    elif cmd == "deploy-set":
        # deploy-set URL OUTDIR STAKING POSTAGE LENGTH BASE_L; STAKING and
        # POSTAGE 0 or 1, LENGTH a round length or - for none
        try:
            deploy_set(url, a[0], a[1] == "1", a[2] == "1", None if a[3] == "-" else int(a[3]), int(a[4]))
        except ValueError as e:
            print(f"deploy-set: {e}", file=sys.stderr)
            return 2
    elif cmd == "pause":
        pause(url, a[0], a[1])
    elif cmd == "sync-price":
        sync_price(url, a[0])
    elif cmd == "copy-batches":
        try:
            copy_batches(url, a[0], a[1:])
        except ValueError as e:
            print(e, file=sys.stderr)
            return 2
    else:
        print(__doc__)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
