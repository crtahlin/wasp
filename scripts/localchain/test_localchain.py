#!/usr/bin/env python3
"""Offline tests for the local test chain tooling. Standard library only.

  python3 -m unittest scripts/localchain/test_localchain.py

The live checks (anvil, contracts, faults on a running chain) are in
`localchain.sh selftest`.
"""
import datetime
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import chainctl  # noqa: E402
import collect  # noqa: E402
import rpcproxy  # noqa: E402
import selftest  # noqa: E402


class PhaseTest(unittest.TestCase):
    def test_phases_follow_the_contract(self):
        # Redistribution.sol: commit below L/4, reveal below L/2, claim from L/2.
        cases = {
            152: [(0, "commit"), (37, "commit"), (38, "reveal"), (75, "reveal"), (76, "claim"), (151, "claim"), (152, "commit")],
            76: [(18, "commit"), (19, "reveal"), (37, "reveal"), (38, "claim"), (75, "claim"), (76, "commit")],
            # 150 is not a multiple of 4: the claim starts at L/2 = 75, not 2*(L/4) = 74.
            150: [(36, "commit"), (37, "reveal"), (74, "reveal"), (75, "claim")],
            380: [(94, "commit"), (95, "reveal"), (189, "reveal"), (190, "claim"), (380 + 95, "reveal")],
        }
        for length, rows in cases.items():
            for block, want in rows:
                self.assertEqual(chainctl.phase_of(block, length), want, f"L={length} block={block}")

    def test_last_commit_block(self):
        # PhaseLastBlock() at L/4 - 1, so the last good block is L/4 - 2.
        self.assertEqual(chainctl.last_commit_block(152), 36)
        self.assertEqual(chainctl.last_commit_block(76), 17)

    def test_error_names(self):
        self.assertEqual(chainctl.error_name("0x6f118d82"), "NotClaimPhase")
        self.assertEqual(chainctl.error_name("0x5baef6b600"), "PhaseLastBlock")
        self.assertEqual(chainctl.error_name("0x4e487b710000000000000000000000000000000000000000000000000000000000000011"), "Panic")
        self.assertEqual(chainctl.error_name("0x12345678"), "0x12345678")
        self.assertEqual(chainctl.error_name(""), "")

    def test_word(self):
        self.assertEqual(chainctl.word(1), "0" * 63 + "1")
        self.assertEqual(chainctl.word("0xAbC"), "0" * 61 + "abc")


T0 = time.mktime(time.strptime("2026-12-11 20:00:00", "%Y-%m-%d %H:%M:%S"))


def logline(sec, msg, **kv):
    t = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(T0 + sec))
    parts = [f'"time"="{t}.000000"', '"level"="info"', '"logger"="node/storageincentives"', f'"msg"="{msg}"']
    for k, v in kv.items():
        parts.append(f'"{k}"={v}' if isinstance(v, int) else f'"{k}"="{v}"')
    return " ".join(parts)


class ParseTest(unittest.TestCase):
    def test_parse_line(self):
        d = collect.parse_line('"time"="2026-12-11 20:00:01.500000" "level"="info" "logger"="node/storageincentives" "msg"="entered new phase" "phase"="claim" "round"=3 "block"=532')
        self.assertEqual(d["msg"], "entered new phase")
        self.assertEqual(d["phase"], "claim")
        self.assertEqual(d["block"], "532")
        self.assertAlmostEqual(d["_ts"], T0 + 1.5, places=3)

    def test_trailing_newline_is_not_part_of_the_value(self):
        # Lines read from a file keep their newline; the last value is a number.
        d = collect.parse_line('"msg"="entered new phase" "phase"="commit" "round"=3 "block"=456\n')
        self.assertEqual(d["block"], "456")

    def test_parse_escaped_error(self):
        d = collect.parse_line('"level"="error" "logger"="node/storageincentives" "msg"="phase failed" "error"="IsWinner: execution reverted: custom error 0x6f118d82: \\"x\\"" "phase"="claim" "round"=5')
        self.assertIn("0x6f118d82", d["error"])
        self.assertTrue(d["error"].endswith('"x"'))

    def test_not_a_log_line(self):
        self.assertIsNone(collect.parse_line("DISCLAIMER: this software is provided as is"))


def heads_every_second(n):
    # block b seen at T0 + b
    return collect.Heads([(b, T0 + b) for b in range(n)])


def phase(sec, ph, block, rnd=0):
    return logline(sec, "entered new phase", phase=ph, round=rnd, block=block)


PLAY_UNDERFLOW = "IsPlaying: owner 0x6bb2 depth 0: execution reverted: panic: arithmetic underflow or overflow (0x11)"


class BuildRowsTest(unittest.TestCase):
    L = 152

    def rows(self, lines, txs=(), polls=(), checks=None, length=None, nblocks=1200):
        logs = {"n1": [collect.parse_line(x) for x in lines]}
        return collect.build_rows(length or self.L, logs, list(txs), heads_every_second(nblocks), list(polls), checks or {})

    def test_noticed_block_and_offset(self):
        r = self.rows([phase(456, "commit", 456, 3)])
        self.assertEqual(r[("n1", 3)]["noticed_commit"], "456(+0,commit,head=456)")

    def test_noticed_uses_the_contract_round_length(self):
        # A node with 152 compiled in on a 76-block chain: block 228 is
        # contract round 3, phase block 0.
        r = self.rows([phase(228, "reveal", 228, 1)], length=76)
        self.assertIn(("n1", 3), r)
        self.assertEqual(r[("n1", 3)]["noticed_reveal"], "228(+0,commit,head=228)")

    # The node's estimate runs one block ahead of the chain (the #855
    # condition): it logs a phase change, and the lines that follow, while
    # the chain is still on the block before. Each line must count for the
    # round the node was acting in, not for the chain head at that moment.

    def test_play_check_at_the_claim_boundary_with_the_node_one_ahead(self):
        lines = [phase(227, "claim", 228, 1), logline(227, "phase failed", error=PLAY_UNDERFLOW, phase="sample", round=1),
                 phase(303, "commit", 304, 2)]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 2)]["not_played_reason"], "play check reverted: arithmetic underflow (Panic 0x11)")
        self.assertEqual(r.get(("n1", 1), collect.empty_row("n1", 1))["not_played_reason"], "")

    def test_skip_at_the_claim_boundary_with_the_node_one_ahead(self):
        lines = [phase(379, "claim", 380, 2), logline(379, "skipping round because node is not fully synced")]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 3)]["not_played_reason"], "skipping round because node is not fully synced")

    def test_round_disagreement_at_the_first_block_with_the_node_one_ahead(self):
        # 76-block chain, 152 compiled in: the node's round 2 starts at
        # block 304, which is contract round 4.
        msg = "the node's round disagrees with the redistribution contract's; not committing in this round"
        r = self.rows([phase(303, "commit", 304, 2), logline(303, msg, node_round=2, contract_round=4)], length=76)
        self.assertEqual(r[("n1", 4)]["round_disagreement"], 1)
        self.assertNotIn(("n1", 3), r)

    def test_round_disagreement_without_contract_round_uses_the_phase_event(self):
        msg = "the node's round disagrees with the redistribution contract's; not committing in this round"
        r = self.rows([phase(303, "commit", 304, 2), logline(303, msg)], length=76)
        self.assertEqual(r[("n1", 4)]["round_disagreement"], 1)

    def test_not_committing_at_the_first_block_with_the_node_one_ahead(self):
        r = self.rows([phase(455, "commit", 456, 3), logline(455, "not committing", round=3, reason="x")])
        self.assertEqual(r[("n1", 3)]["not_played_reason"], "not committing: x")
        self.assertNotIn(("n1", 2), r)

    def test_winner_check_revert_and_retry(self):
        lines = [
            phase(531, "claim", 532, 3),
            logline(531, "phase failed", error="IsWinner: execution reverted: custom error 0x6f118d82", phase="claim", round=3),
            phase(683, "claim", 684, 4),
            logline(683, "winner check failed, asking again after one block", attempt=1, error="execution reverted: custom error 0x6f118d82"),
        ]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 3)]["winner_check_reverts"], 1)
        self.assertEqual(r[("n1", 4)]["winner_check_retries"], 1)

    def test_a_check_that_gives_up_after_retries_counts_once(self):
        err = "IsWinner: execution reverted: custom error 0x6f118d82"
        lines = [phase(531, "claim", 532, 3),
                 logline(531, "winner check failed, asking again after one block", attempt=1, error=err),
                 logline(536, "winner check failed after retries", attempts=6, error=err),
                 logline(536, "phase failed", error=err, phase="claim", round=3),
                 phase(683, "claim", 684, 4),
                 logline(683, "phase failed", error=err, phase="claim", round=4)]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 3)]["winner_check_reverts"], 1)
        self.assertEqual(r[("n1", 3)]["winner_check_retries"], 1)
        # A later failure without the give-up line (a build without #855)
        # still counts.
        self.assertEqual(r[("n1", 4)]["winner_check_reverts"], 1)

    def test_other_claim_errors_are_not_winner_check_reverts(self):
        lines = [phase(532, "claim", 532, 3),
                 logline(533, "phase failed", error="IsWinner: execution reverted: custom error 0x039f2e18", phase="claim", round=3)]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 3)]["winner_check_reverts"], 0)

    def test_panic_needs_the_panic_text_not_0x11_anywhere(self):
        err = "IsPlaying: owner 0x11ab0000000000000000000000000000000000ff depth 0: execution reverted: custom error 0x039f2e18"
        r = self.rows([phase(228, "claim", 228, 1), logline(229, "phase failed", error=err, phase="sample", round=1)])
        self.assertEqual(r[("n1", 2)]["not_played_reason"], "play check reverted: NotStaked")

    def test_panic_needs_the_panic_text_not_any_code_in_parentheses(self):
        err = "IsPlaying: owner (0x11) depth 0: execution reverted: custom error 0x039f2e18"
        self.assertEqual(collect.revert_reason(err), "NotStaked")

    def test_only_the_first_noticed_phase_change_is_kept(self):
        # A node restarted inside a round logs the phase change again.
        r = self.rows([phase(457, "commit", 457, 3), phase(470, "commit", 470, 3)])
        self.assertEqual(r[("n1", 3)]["noticed_commit"], "457(+1,commit,head=457)")

    def test_panic_code_is_the_one_after_the_panic_text(self):
        # #923: the code in the parentheses that end the panic text, not a
        # later one, and only 0x11 is named an underflow.
        err = "execution reverted: panic: arithmetic underflow or overflow (0x11) in call (0x32)"
        self.assertEqual(collect.revert_reason(err), "arithmetic underflow (Panic 0x11)")
        self.assertEqual(collect.revert_reason("execution reverted: panic: assertion failed (0x01) at (0x11)"), "Panic 0x01")
        self.assertEqual(collect.revert_reason("execution reverted: panic: array out-of-bounds access (0x32)"), "Panic 0x32")

    def test_revert_reason(self):
        self.assertEqual(collect.revert_reason(PLAY_UNDERFLOW), "arithmetic underflow (Panic 0x11)")
        self.assertEqual(collect.revert_reason("execution reverted: panic: division or modulo by zero (0x12)"), "Panic 0x12")
        self.assertEqual(collect.revert_reason("owner 0x11ff execution reverted: custom error 0x0a0744c5"), "MustStake2Rounds")

    def test_sample_finishing_after_the_boundary_counts_for_its_round(self):
        lines = [phase(228, "claim", 228, 1), phase(304, "commit", 304, 2), logline(306, "produced sample", round=2)]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 2)]["sample_seconds"], "logged")
        self.assertNotIn(("n1", 3), r)

    def test_late_sample_with_a_later_round_in_the_log(self):
        # 76-block chain, 152 compiled in. The sample of the claim phase at
        # block 228 finishes after the commit phase at 304 began; it belongs
        # to contract round 4, not to the round of a later commit phase.
        lines = [phase(228, "claim", 228, 1), phase(304, "commit", 304, 2), logline(306, "produced sample", round=2),
                 phase(380, "claim", 380, 2), phase(456, "commit", 456, 3)]
        r = self.rows(lines, length=76)
        self.assertEqual(r[("n1", 4)]["sample_seconds"], "logged")
        self.assertEqual(r[("n1", 6)]["sample_seconds"], "")

    def test_sample_seconds_on_a_chain_whose_length_is_not_152(self):
        # 76-block chain, node round 1 is contract rounds 2 and 3; its
        # claim phase starts at block 228 (contract round 3), its next
        # commit at 304 (contract round 4).
        lines = [phase(228, "claim", 228, 1), logline(230, "produced sample", round=2), phase(304, "commit", 304, 2)]
        polls = [{"ts": T0 + 231, "node": "n1", "block": 231, "lastPlayedRound": 1, "lastSampleDurationSeconds": 0.75}]
        r = self.rows(lines, polls=polls, length=76)
        self.assertEqual(r[("n1", 4)]["sample_seconds"], "0.75")

    def test_an_unchanged_sample_duration_is_not_given_to_a_new_sample(self):
        # Two samples; the poll after the second still shows the first
        # duration until the node records the new one.
        lines = [phase(228, "claim", 228, 1), logline(230, "produced sample", round=2), phase(304, "commit", 304, 2),
                 phase(380, "claim", 380, 2), logline(382, "produced sample", round=3), phase(456, "commit", 456, 3)]
        polls = [
            {"ts": T0 + 231, "node": "n1", "block": 231, "lastSampleDurationSeconds": 0.75},
            {"ts": T0 + 390, "node": "n1", "block": 390, "lastSampleDurationSeconds": 0.75},
            {"ts": T0 + 400, "node": "n1", "block": 400, "lastSampleDurationSeconds": 0.5},
        ]
        r = self.rows(lines, polls=polls, length=76)
        self.assertEqual(r[("n1", 4)]["sample_seconds"], "0.75")
        self.assertEqual(r[("n1", 6)]["sample_seconds"], "0.50")

    def test_a_second_duration_without_a_new_sample_keeps_the_first(self):
        # #923: the value changes twice before the node logs another
        # sample; the round of the last logged sample keeps the first one.
        lines = [phase(228, "claim", 228, 1), logline(230, "produced sample", round=2), phase(304, "commit", 304, 2)]
        polls = [
            {"ts": T0 + 231, "node": "n1", "block": 231, "lastSampleDurationSeconds": 0.75},
            {"ts": T0 + 240, "node": "n1", "block": 240, "lastSampleDurationSeconds": 0.5},
        ]
        r = self.rows(lines, polls=polls, length=76)
        self.assertEqual(r[("n1", 4)]["sample_seconds"], "0.75")

    def test_transactions(self):
        txs = [
            {"block": "460", "round": "3", "phase_block": "4", "phase": "commit", "kind": "commit", "node": "n1", "status": "ok", "error": ""},
            {"block": "500", "round": "3", "phase_block": "44", "phase": "reveal", "kind": "reveal", "node": "n1", "status": "ok", "error": ""},
            {"block": "600", "round": "3", "phase_block": "144", "phase": "claim", "kind": "claim", "node": "n1", "status": "reverted", "error": "NotClaimPhase"},
            {"block": "610", "round": "4", "phase_block": "2", "phase": "commit", "kind": "commit", "node": "other", "status": "ok", "error": ""},
        ]
        r = self.rows([], txs=txs)
        self.assertEqual(r[("n1", 3)]["played"], "yes")
        self.assertEqual(r[("n1", 3)]["claim"], "600(+144,claim,reverted,NotClaimPhase)")
        self.assertNotIn(("other", 4), r)

    def test_reverted_commit_is_not_played(self):
        txs = [{"block": "236", "round": "3", "phase_block": "8", "phase": "commit", "kind": "commit", "node": "n1", "status": "reverted", "error": "MustStake2Rounds"}]
        r = self.rows([], txs=txs, length=76)
        self.assertEqual(r[("n1", 3)]["played"], "no")

    def test_batch_ttl(self):
        polls = [{"node": "n1", "block": 470, "batchTTL": -1}, {"node": "n1", "block": 620, "batchTTL": 1234}]
        r = self.rows([], polls=polls)
        self.assertEqual(r[("n1", 3)]["batch_ttl"], "-1")
        self.assertEqual(r[("n1", 4)]["batch_ttl"], "1234")

    def test_round_check(self):
        r = self.rows([phase(456, "commit", 456, 3)], checks={3: "ok"})
        self.assertEqual(r[("n1", 3)]["round_check"], "ok")
        self.assertEqual(r[("n1", 3)]["learned_length"], "n/a")


REDIS = "0x" + "aa" * 20
NODE = "0x" + "11" * 20


class FakeLotteryChain(BaseHTTPRequestHandler):
    """Blocks 0 to 160 on a 76-block chain; three node transactions to
    Redistribution and one from another sender, and two node transactions
    to other contracts, one of them reverted (#923)."""
    protocol_version = "HTTP/1.1"
    TXS = {
        70: [("0xd1", NODE, chainctl.SEL_APPROVE, 1)],
        80: [("0xc1", NODE, chainctl.SEL_COMMIT, 1)],
        90: [("0xd2", NODE, chainctl.SEL_MANAGE_STAKE, 0)],
        100: [("0xc2", NODE, chainctl.SEL_REVEAL, 1)],
        152: [("0xc3", NODE, chainctl.SEL_CLAIM, 0), ("0xc4", "0x" + "22" * 20, chainctl.SEL_COMMIT, 1)],
    }
    # the BZZ token and the staking contract; every other transaction
    # goes to Redistribution
    TO = {"0xd1": "0x" + "dd" * 20, "0xd2": "0x" + "ee" * 20}
    # the commit's input: obfuscated hash, then round 1
    INPUT = {"0xc1": chainctl.SEL_COMMIT + "ee" * 32 + chainctl.word(1)}
    # Revealed(round, overlay, stake, density, hash, depth) and
    # TruthSelected(hash, depth); one log from another contract first
    LOGS = {
        "0xc2": [{"address": "0x" + "bb" * 20, "topics": [chainctl.TOPIC_REVEALED], "data": "0x" + "00" * 192},
                 {"address": REDIS, "topics": [chainctl.TOPIC_REVEALED],
                  "data": "0x" + chainctl.word(1) + "11" * 32 + chainctl.word(5) + chainctl.word(6) + "ab" * 32 + chainctl.word(3)}],
        "0xc3": [{"address": REDIS, "topics": [chainctl.TOPIC_TRUTH], "data": "0x" + "cd" * 32 + chainctl.word(2)}],
    }

    def log_message(self, *a):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        m, p = req["method"], req["params"]
        res = None
        if m == "eth_blockNumber":
            res = hex(160)
        elif m == "eth_getBlockByNumber":
            b = int(p[0], 16)
            res = {"number": p[0], "transactions": [{"hash": h, "from": f, "to": self.TO.get(h, REDIS), "input": self.INPUT.get(h, sel + "00" * 4)} for h, f, sel, _ in self.TXS.get(b, [])]}
        elif m == "eth_getTransactionReceipt":
            for txs in self.TXS.values():
                for h, _, _, st in txs:
                    if h == p[0]:
                        res = {"status": hex(st), "logs": self.LOGS.get(h, [])}
        elif m == "debug_traceTransaction":
            res = {"output": "0x6f118d82"}
        body = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": res}).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def make_run(blocks=None):
    d = tempfile.mkdtemp()
    os.makedirs(os.path.join(d, "contracts"))
    os.makedirs(os.path.join(d, "nodes", "n1"))
    b = blocks or {"redistribution": 92, "priceOracle": 60}
    with open(os.path.join(d, "contracts", "deployed.json"), "w") as f:
        json.dump({"contracts": {"redistribution": {"address": REDIS, "block": b["redistribution"]},
                                 "priceOracle": {"address": "0x" + "bb" * 20, "block": b["priceOracle"]}}}, f)
    with open(os.path.join(d, "contracts", "deployer.txt"), "w") as f:
        f.write("0x" + "cc" * 20 + "\n")
    with open(os.path.join(d, "nodes", "n1", "address"), "w") as f:
        f.write(NODE + "\n")
    return d


class TxScanTest(unittest.TestCase):
    def test_txscan(self):
        srv = serve(FakeLotteryChain)
        try:
            d = make_run()
            chainctl.txscan(f"http://127.0.0.1:{srv.server_address[1]}", d, 76)
            rows = collect.read_tsv(os.path.join(d, "txs.tsv"))
        finally:
            srv.shutdown()
            srv.server_close()
        got = [(r["block"], r["round"], r["phase_block"], r["phase"], r["kind"], r["node"], r["status"], r["error"]) for r in rows]
        self.assertEqual(got, [
            ("80", "1", "4", "commit", "commit", "n1", "ok", ""),
            ("100", "1", "24", "reveal", "reveal", "n1", "ok", ""),
            ("152", "2", "0", "commit", "claim", "n1", "reverted", "NotClaimPhase"),
            ("152", "2", "0", "commit", "commit", "other", "ok", ""),
        ])
        # #933: the revealed hash and depth from Revealed, the truth from
        # TruthSelected, the commit's round from its input
        detail = [(r["kind"], r["hash"], r["depth"], r["arg_round"]) for r in rows[:3]]
        self.assertEqual(detail, [
            ("commit", "", "", "1"),
            ("reveal", "0x" + "ab" * 32, "3", "1"),
            ("claim", "0x" + "cd" * 32, "2", ""),
        ])


class FirstBoundaryTest(unittest.TestCase):
    def test_first_boundary_needs_both_contracts_at_kl_minus_1(self):
        cases = [
            ({"redistribution": 92, "priceOracle": 60}, 76, 2),  # 75 is before the deploy, 151 is after
            ({"redistribution": 74, "priceOracle": 60}, 76, 1),  # both exist at block 75
            ({"redistribution": 75, "priceOracle": 60}, 76, 2),  # block 75 is the deploy block itself
            ({"redistribution": 5, "priceOracle": 3}, 152, 1),
            ({"redistribution": 151, "priceOracle": 3}, 152, 2),
            ({"redistribution": 92, "priceOracle": 60}, 380, 1),
        ]
        for blocks, length, want in cases:
            self.assertEqual(chainctl.first_boundary(make_run(blocks), length), want, f"{blocks} L={length}")


class WatchTest(unittest.TestCase):
    def test_stops_on_stop_file_missing_run_or_dead_anvil(self):
        d = make_run()
        os.makedirs(os.path.join(d, "chain"))
        with open(os.path.join(d, "chain", "anvil.pid"), "w") as f:
            f.write(str(os.getpid()))
        w = chainctl.Watch(os.path.join(d, "STOP"), grace=10)
        self.assertFalse(w.stop(now=0))
        with open(os.path.join(d, "chain", "anvil.pid"), "w") as f:
            f.write("999999")  # no such process
        self.assertFalse(w.stop(now=100))  # within the grace period
        self.assertTrue(w.stop(now=111))
        w2 = chainctl.Watch(os.path.join(d, "STOP"))
        with open(os.path.join(d, "STOP"), "w"):
            pass
        self.assertTrue(w2.stop())
        self.assertTrue(chainctl.Watch("/nonexistent/run/STOP").stop())


class SummaryTest(unittest.TestCase):
    def test_first_commit_round_and_commits_in_rounds_0_to_2(self):
        def row(rnd, commit):
            d = collect.empty_row("n1", rnd)
            d["commit"] = commit
            return d
        rows = {
            ("n1", 1): row(1, ""),
            ("n1", 2): row(2, "310(+6,commit,reverted,MustStake2Rounds)"),
            ("n1", 3): row(3, "457(+1,commit,ok)"),
            ("n1", 4): row(4, "609(+1,commit,ok)"),
        }
        text = collect.summarise({"run": "t"}, rows, ["n1"], [], [])
        line = [x for x in text.splitlines() if x.startswith("| n1 |")][0]
        cells = [c.strip() for c in line.strip("|").split("|")]
        self.assertEqual(cells[1], "3")  # first successful commit
        self.assertEqual(cells[2], "1")  # one commit sent in rounds 0 to 2


def round_chain(length, early=False, false_phase=None):
    """A fake endpoint whose contracts change round at kL, or one block
    early when early is set; every phase function answers true, except
    the selector false_phase."""
    class Chain(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *a):
            pass

        def do_POST(self):
            req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            data, block = req["params"][0]["data"], int(req["params"][1], 16)
            if data == chainctl.SEL_CURRENT_ROUND:
                res = "0x" + chainctl.word((block + (1 if early else 0)) // length)
            else:
                res = "0x" + chainctl.word(0 if data == false_phase else 1)
            body = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": res}).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
    return Chain


class BoundaryTest(unittest.TestCase):
    def check(self, early, false_phase=None):
        srv = serve(round_chain(76, early, false_phase))
        try:
            c = {"redistribution": "0x" + "aa" * 20, "priceOracle": "0x" + "bb" * 20}
            return chainctl.check_boundary(f"http://127.0.0.1:{srv.server_address[1]}", c, 76, 3)
        finally:
            srv.shutdown()
            srv.server_close()

    def test_a_boundary_at_kl_passes(self):
        ok, desc = self.check(False)
        self.assertTrue(ok, desc)

    def test_a_round_that_changes_one_block_early_fails(self):
        ok, desc = self.check(True)
        self.assertFalse(ok, desc)

    def test_a_phase_split_that_disagrees_fails(self):
        # Rounds change at kL, but the contract does not report the claim
        # phase at kL + L/2.
        ok, desc = self.check(False, chainctl.SEL_PHASE_CLAIM)
        self.assertFalse(ok, desc)
        self.assertIn("split:1110", desc)


class HeadersTest(unittest.TestCase):
    def test_a_head_below_the_last_one_is_marked_as_a_step_back(self):
        rows = self.record([3, 3, 1, 1])
        self.assertEqual(rows[:4], [["0", "1000"], ["1", "1001"], ["2", "1002"], ["3", "1003"]])
        self.assertIn(["1", "step-back-from-3"], rows)

    def test_a_step_back_of_one_block(self):
        # #923: the smallest step back, head 3 then head 2
        rows = self.record([3, 3, 2, 2])
        self.assertIn(["2", "step-back-from-3"], rows)

    def record(self, heads):
        calls = {"n": 0}

        class Chain(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):
                pass

            def do_POST(self):
                req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                if req["method"] == "eth_blockNumber":
                    res = hex(heads[min(calls["n"], len(heads) - 1)])
                    calls["n"] += 1
                else:
                    res = {"timestamp": hex(1000 + int(req["params"][0], 16))}
                body = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": res}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        srv = serve(Chain)
        d = make_run()
        os.makedirs(os.path.join(d, "chain"))
        with open(os.path.join(d, "chain", "anvil.pid"), "w") as f:
            f.write(str(os.getpid()))
        out, stop = os.path.join(d, "headers.tsv"), os.path.join(d, "STOP")
        t = threading.Thread(target=chainctl.headers, args=(f"http://127.0.0.1:{srv.server_address[1]}", out, stop))
        t.start()
        try:
            end = time.time() + 10
            while calls["n"] < len(heads) + 1 and time.time() < end:
                time.sleep(0.05)
        finally:
            open(stop, "w").close()
            t.join(5)
            srv.shutdown()
            srv.server_close()
        return [line.rstrip("\n").split("\t")[:2] for line in open(out)]


class StreakTest(unittest.TestCase):
    def cell(self, status):
        return f"1(+1,commit,{status})"

    def test_full_rounds_need_every_node_and_one_claim(self):
        def row(c, r, cl):
            d = collect.empty_row("x", 0)
            d.update(commit=c, reveal=r, claim=cl)
            return d
        ok, bad = self.cell("ok"), self.cell("reverted")
        rows = {
            ("n1", 3): row(ok, ok, ok), ("n2", 3): row(ok, ok, ""),
            ("n1", 4): row(ok, ok, ""), ("n2", 4): row(ok, ok, ""),  # no claim
            ("n1", 5): row(ok, ok, ""), ("n2", 5): row(ok, bad, ok),  # a reveal reverted
            ("n1", 6): row(ok, ok, ok), ("n2", 6): row(ok, ok, ""),
        }
        self.assertEqual(collect.full_rounds(rows, ["n1", "n2"]), [3, 6])

    def test_longest_streak(self):
        self.assertEqual(collect.longest_streak([3, 4, 5, 7, 8]), 3)
        self.assertEqual(collect.longest_streak([]), 0)
        self.assertEqual(collect.longest_streak([3, 5, 7]), 1)


class LagTest(unittest.TestCase):
    def setUp(self):
        self.sent = []

        def forward(req):
            self.sent.append(req)
            m = req["method"]
            if m == "eth_getTransactionReceipt":
                return {"jsonrpc": "2.0", "id": req["id"], "result": {"blockNumber": hex(105)}}
            return {"jsonrpc": "2.0", "id": req["id"], "result": "upstream"}
        self.forward = forward

    def lag(self, method, params):
        return rpcproxy.apply_lag({"jsonrpc": "2.0", "id": 7, "method": method, "params": params}, 100, self.forward)

    def test_head_is_lagged(self):
        self.assertEqual(self.lag("eth_blockNumber", [])["result"], hex(100))

    def test_latest_header_is_the_lagged_head(self):
        self.lag("eth_getBlockByNumber", ["latest", False])
        self.assertEqual(self.sent[-1]["params"][0], hex(100))

    def test_newer_header_is_not_there(self):
        self.assertIsNone(self.lag("eth_getBlockByNumber", [hex(101), False])["result"])
        self.assertEqual(self.sent, [])

    def test_call_at_latest_runs_at_the_lagged_head(self):
        self.lag("eth_call", [{"to": "0x0"}, "latest"])
        self.assertEqual(self.sent[-1]["params"][1], hex(100))
        self.lag("eth_call", [{"to": "0x0"}])
        self.assertEqual(self.sent[-1]["params"][1], hex(100))

    def test_call_above_the_lagged_head_fails(self):
        self.assertIn("error", self.lag("eth_call", [{"to": "0x0"}, hex(150)]))

    def test_logs_are_clamped(self):
        self.lag("eth_getLogs", [{"fromBlock": hex(90), "toBlock": "latest"}])
        self.assertEqual(self.sent[-1]["params"][0]["toBlock"], hex(100))
        self.assertEqual(self.lag("eth_getLogs", [{"fromBlock": hex(120), "toBlock": hex(130)}])["result"], [])

    def test_logs_from_the_lagged_head_itself(self):
        # #923: fromBlock at the lagged head is there, one above it is not
        self.lag("eth_getLogs", [{"fromBlock": hex(100), "toBlock": "latest"}])
        self.assertEqual(self.sent[-1]["params"][0], {"fromBlock": hex(100), "toBlock": hex(100)})
        n = len(self.sent)
        self.assertEqual(self.lag("eth_getLogs", [{"fromBlock": hex(101), "toBlock": "latest"}])["result"], [])
        self.assertEqual(len(self.sent), n)

    def test_newer_receipt_is_not_there(self):
        self.assertIsNone(self.lag("eth_getTransactionReceipt", ["0xabc"])["result"])

    def test_latest_header_with_no_params(self):
        self.lag("eth_getBlockByNumber", [])
        self.assertEqual(self.sent[-1]["params"][0], hex(100))

    def test_newer_block_by_hash_is_not_there(self):
        def forward(req):
            return {"jsonrpc": "2.0", "id": req["id"], "result": {"number": hex(105)}}
        self.forward = forward
        self.assertIsNone(self.lag("eth_getBlockByHash", ["0xabc", False])["result"])

    def test_older_block_by_hash_is_there(self):
        def forward(req):
            return {"jsonrpc": "2.0", "id": req["id"], "result": {"number": hex(99)}}
        self.forward = forward
        self.assertEqual(self.lag("eth_getBlockByHash", ["0xabc", False])["result"], {"number": hex(99)})

    def test_fee_history_ends_at_the_lagged_head(self):
        self.lag("eth_feeHistory", [20, "latest", [10, 50]])
        self.assertEqual(self.sent[-1]["params"][1], hex(100))
        self.lag("eth_feeHistory", [20, hex(150), []])
        self.assertEqual(self.sent[-1]["params"][1], hex(100))
        self.lag("eth_feeHistory", [20, hex(90), []])
        self.assertEqual(self.sent[-1]["params"][1], hex(90))

    def test_other_methods_pass(self):
        self.assertEqual(self.lag("eth_sendRawTransaction", ["0x01"])["result"], "upstream")


class FakeChain(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    calls = []

    def log_message(self, *a):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        FakeChain.calls.append(req)
        res = {"eth_blockNumber": hex(500), "eth_call": "0x01", "eth_sendRawTransaction": "0x" + "ab" * 32}.get(req["method"], None)
        body = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": res}).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def serve(handler):
    srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


class ProxyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.ctl = os.path.join(self.tmp, "ctl.json")
        self.set_mode({"mode": "pass"})
        self.up = serve(FakeChain)
        self.proxy = proxy = rpcproxy.Proxy(f"http://127.0.0.1:{self.up.server_address[1]}", rpcproxy.Control(self.ctl), os.path.join(self.tmp, "log"))
        self.px = serve(rpcproxy.make_handler(proxy))
        self.url = f"http://127.0.0.1:{self.px.server_address[1]}"

    def tearDown(self):
        for srv in (self.up, self.px):
            srv.shutdown()
            srv.server_close()
        self.proxy.log.close()

    def set_mode(self, v):
        with open(self.ctl, "w") as f:
            json.dump(v, f)
        # A new modification time even on file systems with coarse clocks.
        st = os.stat(self.ctl)
        os.utime(self.ctl, ns=(st.st_atime_ns, st.st_mtime_ns + 10**9 * int(time.time() % 1000)))

    def call(self, method, timeout=5):
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": [{"to": "0x0"}, "latest"]}).encode()
        req = urllib.request.Request(self.url, body, {"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.load(r)

    def test_pass(self):
        self.assertEqual(self.call("eth_call")["result"], "0x01")
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(500))

    def test_nocall_error_refuses_only_eth_call(self):
        self.set_mode({"mode": "nocall-error"})
        self.assertIn("error", self.call("eth_call"))
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(500))

    def test_nologs_error_refuses_only_eth_getlogs(self):
        self.set_mode({"mode": "nologs-error"})
        self.assertIn("error", self.call("eth_getLogs"))
        self.assertEqual(self.call("eth_call")["result"], "0x01")
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(500))

    def test_nocall_silent_never_answers(self):
        self.set_mode({"mode": "nocall-silent", "hold": 0.5})
        with self.assertRaises(Exception):
            self.call("eth_call", timeout=3)
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(500))

    def test_lag_mode(self):
        self.set_mode({"mode": "lag", "lag": 10})
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(490))

    def send_raw(self, raw):
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "eth_sendRawTransaction", "params": [raw]}).encode()
        req = urllib.request.Request(self.url, body, {"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=5) as r:
            return json.load(r)

    def test_sent_transactions_are_recorded(self):
        # #933: a commit sent through the proxy is in its log with its
        # round, whether or not it is mined
        commit = bytes.fromhex(chainctl.SEL_COMMIT[2:]) + b"\xee" * 32 + (1234).to_bytes(32, "big")
        raw = eip1559(nonce=7, to=bytes.fromhex("aa" * 20), data=commit)
        self.assertEqual(self.send_raw(raw)["result"], "0x" + "ab" * 32)
        other = legacy(nonce=300, to=bytes.fromhex("cc" * 20), data=bytes.fromhex(chainctl.SEL_REVEAL[2:]) + b"\x00" * 96)
        self.send_raw(other)
        with open(os.path.join(self.tmp, "log")) as f:
            lines = [ln for ln in f.read().splitlines() if " sent " in ln]
        self.assertEqual(len(lines), 2)
        self.assertTrue(lines[0].endswith(f"sent hash=0x{'ab' * 32} nonce=7 to=0x{'aa' * 20} selector={chainctl.SEL_COMMIT} round=1234"), lines[0])
        self.assertTrue(lines[1].endswith(f"nonce=300 to=0x{'cc' * 20} selector={chainctl.SEL_REVEAL} round="), lines[1])
        got = collect.read_sent(os.path.join(self.tmp, "log"))
        self.assertEqual([(r, h, n) for _, r, h, n in got], [(1234, "0x" + "ab" * 32, "7")])

    def test_anchor_reads_and_commit_simulations_are_recorded(self):
        def call(data, block):
            body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "eth_call", "params": [{"to": "0x0", "data": data}, block]}).encode()
            req = urllib.request.Request(self.url, body, {"Content-Type": "application/json"})
            with urllib.request.urlopen(req, timeout=5) as r:
                return json.load(r)
        call(chainctl.SEL_CURRENT_ROUND_ANCHOR, hex(1520))
        call(chainctl.SEL_COMMIT + "00" * 64, "latest")
        call(chainctl.SEL_CURRENT_ROUND, "latest")
        with open(os.path.join(self.tmp, "log")) as f:
            lines = [ln.split(" ", 1)[1] for ln in f.read().splitlines() if " call " in ln]
        self.assertEqual(lines, ["call currentRoundAnchor block=0x5f0", "call commit block=latest"])
        self.assertEqual(collect.read_calls(os.path.join(self.tmp, "log")), [("currentRoundAnchor", "0x5f0"), ("commit", "latest")])


def rlp(v):
    """RLP encoding of bytes, an int or a list, for the tests."""
    if isinstance(v, int):
        v = v.to_bytes((v.bit_length() + 7) // 8, "big") if v else b""
    if isinstance(v, list):
        body = b"".join(rlp(x) for x in v)
        return rlp_len(len(body), 0xc0) + body
    if len(v) == 1 and v[0] < 0x80:
        return v
    return rlp_len(len(v), 0x80) + v


def rlp_len(n, base):
    if n < 56:
        return bytes([base + n])
    b = n.to_bytes((n.bit_length() + 7) // 8, "big")
    return bytes([base + 55 + len(b)]) + b


def eip1559(nonce, to, data):
    fields = [12345, nonce, 2, 100, 800000, to, 0, data, [], 1, b"\x01" * 32, b"\x02" * 32]
    return "0x02" + rlp(fields).hex()


def legacy(nonce, to, data):
    return "0x" + rlp([nonce, 100, 800000, to, 0, data, 27, b"\x01" * 32, b"\x02" * 32]).hex()


class StaleColumnsTest(unittest.TestCase):
    """The rounds.tsv columns of the stale round data runs (#933)."""
    L = 152

    def rows(self, lines, txs=(), polls=(), step_backs=(), sent=None):
        logs = {"n1": [collect.parse_line(x) for x in lines]}
        return collect.build_rows(self.L, logs, list(txs), heads_every_second(1200), list(polls), {}, list(step_backs), sent)

    def test_samples_before_and_after_the_last_step_back(self):
        lines = [phase(530, "claim", 532, 3), logline(540, "produced sample", hash="aa11", round=3),
                 phase(608, "commit", 608, 4), phase(682, "claim", 684, 4), logline(700, "produced sample", hash="bb22", round=4)]
        r = self.rows(lines, step_backs=[T0 + 600])
        self.assertEqual(r[("n1", 4)]["samples"], "aa11@before")
        self.assertEqual(r[("n1", 5)]["samples"], "bb22@after")
        r = self.rows(lines)
        self.assertEqual(r[("n1", 4)]["samples"], "aa11")

    def test_stale_lines_by_kind_and_round(self):
        lines = [
            logline(10, "not committing: the stored sample was taken against a different round anchor than the contract's; round data from before a renumbering or step back of the chain causes this", round=7),
            logline(11, "the round anchor matches the sample's", round=6),
            logline(12, "the round anchor matches the stored commit key's", round=6),
            logline(13, "removed a stored commit key made against a different round anchor than the contract's for this round; round data from before a renumbering or step back of the chain causes this", round=6),
            logline(14, "not committing: the round anchor of a sample from before a restart or step back could not be read", round=8),
            logline(15, "a stored commit key differs from the round's anchor, but the contract reports a commit by this overlay in the round; keeping the key", round=8),
        ]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 7)]["stale"], "sample=1")
        self.assertEqual(r[("n1", 6)]["stale"], "anchor_match=2,commit_key=1")
        self.assertEqual(r[("n1", 8)]["stale"], "commit_key_kept=1,sample_unverified=1")

    def test_blocked_nonce_skip(self):
        r = self.rows([logline(10, "skipping round 9: nonce 41 blocked (nonce too low)", round=9)])
        self.assertEqual(r[("n1", 9)]["blocked_skip"], 1)

    def test_revealed_truth_and_sent_commits(self):
        txs = [
            {"block": "500", "round": "3", "phase_block": "44", "phase": "reveal", "kind": "reveal", "node": "n1", "status": "ok", "error": "", "hash": "0xab", "depth": "0", "arg_round": "3"},
            {"block": "600", "round": "3", "phase_block": "144", "phase": "claim", "kind": "claim", "node": "n1", "status": "ok", "error": "", "hash": "0xcd", "depth": "0", "arg_round": ""},
            {"block": "510", "round": "3", "phase_block": "54", "phase": "reveal", "kind": "reveal", "node": "n1", "status": "reverted", "error": "OutOfDepth", "hash": "", "depth": "", "arg_round": ""},
        ]
        r = self.rows([], txs=txs, sent={"n1": [(1.0, 4, "0x" + "ef" * 32, "12")]})
        self.assertEqual(r[("n1", 3)]["revealed"], "0xab:0")
        self.assertEqual(r[("n1", 3)]["truth"], "0xcd:0")
        self.assertEqual(r[("n1", 4)]["commit_sent"], "0xefefefef(nonce 12)")

    def test_stale_counter(self):
        text = ('# HELP x\nbee_storageincentives_stale_round_data_total{kind="sample"} 2\n'
                'bee_storageincentives_stale_round_data_total{kind="commit_key"} 1\nbee_other 5\n')
        self.assertEqual(collect.stale_counter(text), {"sample": 2, "commit_key": 1})
        r = self.rows([], polls=[{"node": "n1", "block": 470, "stale": {"sample": 2, "commit_key": 1}}])
        self.assertEqual(r[("n1", 3)]["stale_counter"], "commit_key=1,sample=2")

    def test_step_back_times(self):
        d = tempfile.mkdtemp()
        p = os.path.join(d, "faults.log")
        with open(p, "w") as f:
            f.write("2026-12-16T10:00:00Z n1 {\"mode\": \"pass\"}\n")
            f.write("2026-12-16T10:05:00Z step back: block 900 round 5 -> block 700 round 4\n")
        self.assertEqual(collect.read_step_backs(p), [datetime.datetime(2026, 12, 16, 10, 5, tzinfo=datetime.timezone.utc).timestamp()])


SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "localchain.sh")


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def sh(env, *args, timeout=60):
    e = dict(os.environ, **env)
    return subprocess.run(["bash", SCRIPT, *args], capture_output=True, text=True, env=e, timeout=timeout)


class FakeAPI(BaseHTTPRequestHandler):
    """A node API: /health, /loggers, /addresses, /connect and PATCH
    /redistributionstate, with the requests recorded."""
    protocol_version = "HTTP/1.1"
    seen = []

    def log_message(self, *a):
        pass

    def answer(self, obj):
        body = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        FakeAPI.seen.append(("GET", self.path, None))
        if self.path == "/addresses":
            self.answer({"underlay": ["/ip4/127.0.0.1/tcp/1/p2p/x"]})
        else:
            self.answer({"status": "ok"})

    def do_PUT(self):
        FakeAPI.seen.append(("PUT", self.path, None))
        self.answer({})

    def do_POST(self):
        FakeAPI.seen.append(("POST", self.path, None))
        self.answer({})

    def do_PATCH(self):
        n = int(self.headers.get("Content-Length") or 0)
        FakeAPI.seen.append(("PATCH", self.path, json.loads(self.rfile.read(n))))
        self.answer({})


FAKE_BEE = '''#!/usr/bin/env python3
# A stand-in for the wasp binary: records its arguments and serves a node
# API until it is stopped.
import json, sys
sys.path.insert(0, {here!r})
from http.server import ThreadingHTTPServer
import test_localchain as t
open({out!r}, "a").write(json.dumps(sys.argv[1:]) + "\\n")
srv = ThreadingHTTPServer(("127.0.0.1", {port}), t.FakeAPI)
srv.serve_forever()
'''


class NodeCommandTest(unittest.TestCase):
    """localchain.sh node stop|start, lottery, wait-block and anchor
    (#933), against stand-ins for the node and the chain."""

    def setUp(self):
        self.run_dir = make_run()
        self.api = free_port()
        self.env = {"LC_RUN": self.run_dir, "LC_PORT": str(self.api - 98), "LC_NODES": "1", "PYTHONDONTWRITEBYTECODE": "1"}
        nd = os.path.join(self.run_dir, "nodes", "n1")
        with open(os.path.join(nd, "bee.yaml"), "w") as f:
            f.write("api-addr: x\n")
        self.args = os.path.join(self.run_dir, "args.jsonl")
        self.bin = os.path.join(self.run_dir, "fakebee")
        with open(self.bin, "w") as f:
            f.write(FAKE_BEE.format(here=os.path.dirname(os.path.abspath(__file__)), out=self.args, port=self.api))
        os.chmod(self.bin, 0o755)
        self.env["LC_BIN"] = self.bin
        with open(os.path.join(self.run_dir, "run.json"), "w") as f:
            json.dump({"round_length": 152, "block_time": 1}, f)

    def tearDown(self):
        sh(self.env, "node", "stop", "n1")

    def starts(self):
        with open(self.args) as f:
            return [json.loads(x) for x in f.read().splitlines()]

    def test_start_with_options_then_stop(self):
        r = sh(self.env, "node", "start", "n1", "--resync", "--reset-nonce-floor")
        self.assertEqual(r.returncode, 0, r.stderr)
        cfg = os.path.join(self.run_dir, "nodes", "n1", "bee.yaml")
        self.assertEqual(self.starts(), [["start", "--config", cfg, "--resync", "--transaction-reset-nonce-floor"]])
        self.assertNotEqual(sh(self.env, "node", "start", "n1").returncode, 0, "a running node started twice")
        with open(os.path.join(self.run_dir, "nodes", "n1", "bee.pid")) as f:
            pid = int(f.read())
        self.assertEqual(sh(self.env, "node", "stop", "n1").returncode, 0)
        with self.assertRaises(OSError):
            os.kill(pid, 0)
        # the options apply to that start only
        self.assertEqual(sh(self.env, "node", "start", "n1").returncode, 0)
        self.assertEqual(self.starts()[-1], ["start", "--config", cfg])
        with open(os.path.join(self.run_dir, "faults.log")) as f:
            log = f.read()
        self.assertIn("n1 started --resync --transaction-reset-nonce-floor", log)
        self.assertIn("n1 stopped", log)

    def test_unknown_start_option(self):
        self.assertNotEqual(sh(self.env, "node", "start", "n1", "--fast").returncode, 0)

    def test_lottery_off_and_on(self):
        srv = ThreadingHTTPServer(("127.0.0.1", self.api), FakeAPI)
        srv.daemon_threads = True
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        try:
            FakeAPI.seen.clear()
            self.assertEqual(sh(self.env, "lottery", "n1", "off").returncode, 0)
            self.assertEqual(sh(self.env, "lottery", "n1", "on").returncode, 0)
            self.assertNotEqual(sh(self.env, "lottery", "n1", "maybe").returncode, 0)
        finally:
            srv.shutdown()
            srv.server_close()
        patches = [x for x in FakeAPI.seen if x[0] == "PATCH"]
        self.assertEqual(patches, [("PATCH", "/redistributionstate", {"enabled": False}),
                                   ("PATCH", "/redistributionstate", {"enabled": True})])

    def test_wait_block(self):
        srv = serve(FakeChain)
        env = dict(self.env, LC_PORT=str(srv.server_address[1]))
        try:
            self.assertEqual(sh(env, "wait-block", "400", timeout=10).returncode, 0)
            with self.assertRaises(subprocess.TimeoutExpired):
                sh(env, "wait-block", "600", timeout=3)
        finally:
            srv.shutdown()
            srv.server_close()

    def test_anchor(self):
        srv = serve(FakeChain)
        env = dict(self.env, LC_PORT=str(srv.server_address[1]))
        try:
            FakeChain.calls.clear()
            r = sh(env, "anchor", "1520")
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("anchor at block 1520: 0x01", r.stdout)
        calls = [c for c in FakeChain.calls if c["method"] == "eth_call"]
        self.assertEqual(calls[0]["params"], [{"to": REDIS, "data": chainctl.SEL_CURRENT_ROUND_ANCHOR}, hex(1520)])
        with open(os.path.join(self.run_dir, "faults.log")) as f:
            self.assertIn("anchor at block 1520: 0x01", f.read())


# deployed.json of a run with the second Redistribution contract; the
# addresses match pkg/chainprofile/testdata/localchain-switch.yaml
SWITCH_DEPLOYED = {"contracts": {
    "postageStamp": {"address": "0x1000000000000000000000000000000000000001", "block": 7},
    "redistribution": {"address": "0x1000000000000000000000000000000000000002", "block": 9},
    "staking": {"address": "0x1000000000000000000000000000000000000003", "block": 8},
    "bzzToken": {"address": "0x1000000000000000000000000000000000000004", "block": 5},
    "redistribution_v095": {"address": "0x1000000000000000000000000000000000000005", "block": 12},
}}
GO_TESTDATA = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "pkg", "chainprofile", "testdata", "localchain-switch.yaml")


def without_second(deployed):
    return {"contracts": {k: v for k, v in deployed["contracts"].items() if k != "redistribution_v095"}}


BURN_SOURCE = """contract Redistribution {
    uint256 private constant ROUND_LENGTH = 152;

    // Maximum value of the keccack256 hash.
    bytes32 private constant MAX_H = 0x0;

    function reveal(uint8 _depth, bytes32 _hash, bytes32 _revealNonce) external whenNotPaused {
        uint64 cr = currentRound();
    }

    function claim() external whenNotPaused {
        winnerSelection();
    }
}
"""


@unittest.skipUnless(shutil.which("node"), "node is not installed")
class BurnGasTest(unittest.TestCase):
    """The contract patch of #910 (deploy-helpers.js burn-gas), which makes
    reveal() and claim() write a fixed number of fresh storage slots."""

    def burn(self, source, reveal, claim):
        path = os.path.join(tempfile.mkdtemp(), "Redistribution.sol")
        with open(path, "w") as f:
            f.write(source)
        here = os.path.dirname(os.path.abspath(__file__))
        p = subprocess.run(["node", os.path.join(here, "deploy-helpers.js"), "burn-gas", path, reveal, claim],
                           capture_output=True, text=True, timeout=30)
        with open(path) as f:
            return p, f.read()

    def test_patch(self):
        p, out = self.burn(BURN_SOURCE, "60", "7")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(p.stdout.strip(), "gas_burn_slots reveal 60 claim 7")
        self.assertEqual(out.count("mapping(uint256 => uint256) private gasBurnSlots; uint256 private gasBurnNext;"), 1)
        reveal = out.split("function reveal")[1].split("\n")[0]
        self.assertIn("gasBurnI < 60; gasBurnI++) { gasBurnSlots[++gasBurnNext] = 1; }", reveal)
        claim = out.split("winnerSelection();")[1].split("\n")[0]
        self.assertIn("gasBurnI < 7; gasBurnI++) { gasBurnSlots[++gasBurnNext] = 1; }", claim)
        # everything else is unchanged
        self.assertIn("uint256 private constant ROUND_LENGTH = 152;", out)
        self.assertIn("// Maximum value of the keccack256 hash.\n    bytes32 private constant MAX_H = 0x0;", out)

    def test_refusals(self):
        for source, reveal, claim, want in [
            (BURN_SOURCE.replace("        winnerSelection();\n", ""), "1", "1", "expected one claim line"),
            (BURN_SOURCE + BURN_SOURCE, "1", "1", "found 2"),
            (BURN_SOURCE, "x", "1", "must be numbers"),
            (BURN_SOURCE, "1", "1001", "must be numbers"),
        ]:
            p, out = self.burn(source, reveal, claim)
            self.assertNotEqual(p.returncode, 0)
            self.assertIn(want, p.stderr)
            self.assertNotIn("gasBurnSlots", out)


class ProfileTest(unittest.TestCase):
    """The chain profile file the harness writes for a contract switch
    (wasp #948). pkg/chainprofile loads the same text from its testdata in
    TestTestdataProfilesLoad, so the harness writes what the node loads."""

    def test_matches_the_file_the_go_test_loads(self):
        with open(GO_TESTDATA) as f:
            self.assertEqual(chainctl.profile_yaml(SWITCH_DEPLOYED, 26, 1.0, 76), f.read())

    def test_versions_and_round_length(self):
        text = chainctl.profile_yaml(SWITCH_DEPLOYED, 40, 0.25, 152)
        self.assertIn('      - address: "0x1000000000000000000000000000000000000002"\n        abi: v0.9.4\n        from-round: 0\n', text)
        self.assertIn('      - address: "0x1000000000000000000000000000000000000005"\n        abi: v0.9.5\n        from-round: 40\n', text)
        self.assertIn("  fallback: 0.25s\n", text)
        self.assertIn("  blocks-per-round: 152\n", text)
        # a 38-block reveal phase keeps the default reveal guard
        self.assertNotIn("cancel-at-remaining-blocks", text)
        # it must be below L/4: 10 at L = 76, 9 at L = 40 (L/4 = 10)
        self.assertIn("cancel-at-remaining-blocks: 10\n", chainctl.profile_yaml(SWITCH_DEPLOYED, 40, 1, 76))
        self.assertIn("cancel-at-remaining-blocks: 9\n", chainctl.profile_yaml(SWITCH_DEPLOYED, 40, 1, 40))

    def test_refused_without_the_second_contract_or_round(self):
        with self.assertRaises(ValueError):
            chainctl.profile_yaml(without_second(SWITCH_DEPLOYED), 26, 1.0, 152)
        with self.assertRaises(ValueError):
            chainctl.profile_yaml(SWITCH_DEPLOYED, 0, 1.0, 152)


class SwitchRoundCommandTest(unittest.TestCase):
    """localchain.sh switch-round R rewrites each node's bee.yaml to load
    a chain profile with the switch at R, in place of the
    redistribution-address setting (wasp #948)."""

    def setUp(self):
        self.run_dir = make_run()
        with open(os.path.join(self.run_dir, "contracts", "deployed.json"), "w") as f:
            json.dump(SWITCH_DEPLOYED, f)
        with open(os.path.join(self.run_dir, "run.json"), "w") as f:
            json.dump({"round_length": 76, "block_time": 1}, f)
        self.nd = os.path.join(self.run_dir, "nodes", "n1")
        with open(os.path.join(self.nd, "bee.yaml"), "w") as f:
            f.write("api-addr: x\n")
        self.vars = {"LC_RUN": self.run_dir, "LC_PORT": str(free_port()), "LC_NODES": "1", "PYTHONDONTWRITEBYTECODE": "1"}

    def read(self, name):
        with open(os.path.join(self.nd, name)) as f:
            return f.read()

    def test_switch_round_writes_the_profile(self):
        r = sh(self.vars, "switch-round", "26")
        self.assertEqual(r.returncode, 0, r.stderr)
        bee = self.read("bee.yaml")
        self.assertIn("chain-profile: " + os.path.join(self.nd, "chain-profile.yaml") + "\n", bee)
        self.assertNotIn("redistribution-address", bee)
        self.assertIn('staking-address: "0x1000000000000000000000000000000000000003"', bee)
        self.assertEqual(self.read("chain-profile.yaml"), chainctl.profile_yaml(SWITCH_DEPLOYED, 26, 1.0, 76))
        with open(os.path.join(self.run_dir, "run.json")) as f:
            self.assertEqual(json.load(f)["switch_round"], 26)
        with open(os.path.join(self.run_dir, "faults.log")) as f:
            self.assertIn("switch round 26 written", f.read())
        # a later switch round replaces the earlier one
        self.assertEqual(sh(self.vars, "switch-round", "31").returncode, 0)
        self.assertIn("from-round: 31\n", self.read("chain-profile.yaml"))

    def test_refusals(self):
        self.assertNotEqual(sh(self.vars, "switch-round", "x").returncode, 0)
        self.assertNotEqual(sh(self.vars, "switch-round").returncode, 0)
        with open(os.path.join(self.run_dir, "contracts", "deployed.json"), "w") as f:
            json.dump(without_second(SWITCH_DEPLOYED), f)
        r = sh(self.vars, "switch-round", "26")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("redistribution_v095", r.stderr)


class RunSettingsTest(unittest.TestCase):
    """Later commands take the anvil port and the node count from run.json,
    not from LC_PORT and LC_NODES (#923)."""

    def setUp(self):
        self.run_dir = make_run()
        self.srv = serve(FakeChain)
        self.port = self.srv.server_address[1]
        self.write_run({"round_length": 152, "block_time": 1, "port": self.port, "nodes": 1})
        # the environment names a port nothing listens on, and 3 nodes
        self.vars = {"LC_RUN": self.run_dir, "LC_PORT": str(free_port()), "LC_NODES": "3", "PYTHONDONTWRITEBYTECODE": "1"}

    def tearDown(self):
        self.srv.shutdown()
        self.srv.server_close()

    def write_run(self, m):
        with open(os.path.join(self.run_dir, "run.json"), "w") as f:
            json.dump(m, f)

    def test_chain_commands_use_the_runs_port(self):
        FakeChain.calls.clear()
        r = sh(self.vars, "wait-block", "400", timeout=10)
        self.assertEqual(r.returncode, 0, r.stderr)
        r = sh(self.vars, "wait-round", "2", timeout=10)
        self.assertEqual(r.returncode, 0, r.stderr)
        r = sh(self.vars, "anchor", "1520")
        self.assertEqual(r.returncode, 0, r.stderr)
        r = sh(self.vars, "status")
        self.assertIn("block 500 round 3", r.stdout)
        r = sh(self.vars, "fault", "blocktime", "3")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn(("evm_setIntervalMining", [3]), [(c["method"], c["params"]) for c in FakeChain.calls])

    def test_node_api_commands_use_the_runs_port(self):
        api = free_port()
        self.write_run({"round_length": 152, "block_time": 1, "port": api - 98, "nodes": 1})
        srv = ThreadingHTTPServer(("127.0.0.1", api), FakeAPI)
        srv.daemon_threads = True
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        try:
            FakeAPI.seen.clear()
            r = sh(self.vars, "lottery", "n1", "off")
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn(("PATCH", "/redistributionstate", {"enabled": False}), FakeAPI.seen)

    def test_node_count_comes_from_the_run(self):
        with open(os.path.join(self.run_dir, "contracts", "deployed.json"), "w") as f:
            json.dump(SWITCH_DEPLOYED, f)
        with open(os.path.join(self.run_dir, "nodes", "n1", "bee.yaml"), "w") as f:
            f.write("api-addr: x\n")
        r = sh(self.vars, "switch-round", "26")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("written for 1 nodes", r.stdout)

    def test_a_run_without_them_uses_the_environment(self):
        self.write_run({"round_length": 152, "block_time": 1})
        r = sh(dict(self.vars, LC_PORT=str(self.port)), "wait-block", "400", timeout=10)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_report_says_when_the_chain_does_not_answer(self):
        self.write_run({"run": "t", "round_length": 152, "block_time": 1, "port": free_port(), "nodes": 1})
        r = sh(self.vars, "report")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("did not answer; no chain scan", r.stderr)
        with open(os.path.join(self.run_dir, "summary.md")) as f:
            self.assertIn("**chain scan: not made**", f.read())

    def test_report_scans_a_chain_that_answers(self):
        srv = serve(FakeLotteryChain)
        try:
            self.write_run({"run": "t", "round_length": 76, "block_time": 1, "port": srv.server_address[1], "nodes": 1})
            r = sh(self.vars, "report")
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertNotIn("did not answer", r.stderr)
        self.assertTrue(os.path.exists(os.path.join(self.run_dir, "txs.tsv")))
        with open(os.path.join(self.run_dir, "summary.md")) as f:
            self.assertNotIn("chain scan: not made", f.read())


    def test_wait_block_without_a_run_uses_lc_port(self):
        # as before #923: no LC_RUN and no current run, so LC_PORT decides
        env = {"LC_ROOT": tempfile.mkdtemp(), "LC_PORT": str(self.port), "PYTHONDONTWRITEBYTECODE": "1"}
        r = sh(env, "wait-block", "400", timeout=10)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_node_start_uses_the_runs_port(self):
        # #923, review of #1017: `node start` waits for the API on the port
        # of run.json, with LC_PORT naming another one
        api = free_port()
        self.write_run({"round_length": 152, "block_time": 1, "port": api - 98, "nodes": 1})
        with open(os.path.join(self.run_dir, "nodes", "n1", "bee.yaml"), "w") as f:
            f.write("api-addr: x\n")
        args = os.path.join(self.run_dir, "args.jsonl")
        stub = os.path.join(self.run_dir, "fakebee")
        with open(stub, "w") as f:
            f.write(FAKE_BEE.format(here=os.path.dirname(os.path.abspath(__file__)), out=args, port=api))
        os.chmod(stub, 0o755)
        env = dict(self.vars, LC_BIN_N1=stub)
        try:
            r = sh(env, "node", "start", "n1", timeout=180)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("n1 started", r.stdout)
        finally:
            sh(env, "node", "stop", "n1")


class StubChain(BaseHTTPRequestHandler):
    """The chain behind the stub anvil of MiningTest: it mines one block
    per transaction from head 13, as anvil without --block-time does, and
    appends every request to the file named by `log`."""
    protocol_version = "HTTP/1.1"
    log = None
    head = 13
    receipts = {}

    def log_message(self, *a):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        m, p = req["method"], req.get("params") or []
        with open(StubChain.log, "a") as f:
            f.write(json.dumps([m, p]) + "\n")
        res = None
        if m == "eth_blockNumber":
            res = hex(StubChain.head)
        elif m == "eth_sendTransaction":
            StubChain.head += 1
            h = "0x" + format(StubChain.head, "064x")
            StubChain.receipts[h] = StubChain.head
            res = h
        elif m == "eth_getTransactionReceipt":
            b = StubChain.receipts.get(p[0])
            res = {"status": "0x1", "blockNumber": hex(b), "logs": []} if b is not None else None
        elif m == "eth_getBlockByNumber":
            n = StubChain.head if p[0] == "latest" else int(p[0], 16)
            res = {"number": hex(n), "timestamp": hex(1000 + n), "transactions": []} if n <= StubChain.head else None
        elif m == "anvil_dumpState":
            res = "0x" + b'{"blocks": []}'.hex()
        body = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": res}).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class FakeNode(BaseHTTPRequestHandler):
    """The API of a stub node for `nodes`: healthy, holding a usable batch
    and a full reserve, so that the setup runs to its end."""
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def answer(self, body, ctype="application/json"):
        if not isinstance(body, bytes):
            body = json.dumps(body, separators=(",", ":")).encode()
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        p = self.path
        if p == "/addresses":
            self.answer({"underlay": ["/ip4/127.0.0.1/tcp/1/p2p/x"]})
        elif p == "/stamps":
            self.answer({"stamps": [{"batchID": "ab" * 32}]})
        elif p.startswith("/stamps/"):
            self.answer({"batchID": "ab" * 32, "usable": True})
        elif p == "/status":
            self.answer({"reserveSize": 4096})
        elif p == "/metrics":
            self.answer(b"bee_salud_healthy 1\n", "text/plain")
        else:
            self.answer({"status": "ok"})

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        self.answer({"reference": "00" * 32})

    def do_PUT(self):
        self.answer({})


STUB_ANVIL = '''#!/usr/bin/env python3
# A stand-in for anvil: records its arguments and serves StubChain.
import json, os, signal, sys
sys.path.insert(0, {here!r})
from http.server import ThreadingHTTPServer
import test_localchain as t
if "--version" in sys.argv:
    print("anvil Version: stub")
    sys.exit(0)
open({args!r}, "a").write(json.dumps(sys.argv[1:]) + "\\n")
# a background job of a non-interactive shell starts with SIGINT ignored
signal.signal(signal.SIGINT, lambda *a: os._exit(0))
signal.signal(signal.SIGTERM, lambda *a: os._exit(0))
t.StubChain.log = {calls!r}
srv = ThreadingHTTPServer(("127.0.0.1", int(sys.argv[sys.argv.index("--port") + 1])), t.StubChain)
srv.serve_forever()
'''

STUB_NODE = '''#!/usr/bin/env python3
# A stand-in for the wasp binary: init writes a key file, start serves
# FakeNode on the api-addr of the configuration.
import json, os, signal, sys
sys.path.insert(0, {here!r})
from http.server import ThreadingHTTPServer
import test_localchain as t
a = sys.argv[1:]
if a[0] == "version":
    print("wasp 0.0.0-stub")
    sys.exit(0)
conf = dict(ln.split(": ", 1) for ln in open(a[a.index("--config") + 1]).read().splitlines() if ": " in ln and not ln.startswith("#"))
if a[0] == "init":
    os.makedirs(conf["data-dir"] + "/keys", exist_ok=True)
    json.dump({{"address": "11" * 20}}, open(conf["data-dir"] + "/keys/swarm.key", "w"))
    sys.exit(0)
signal.signal(signal.SIGTERM, lambda *a: os._exit(0))
ThreadingHTTPServer(("127.0.0.1", int(conf["api-addr"].rsplit(":", 1)[1])), t.FakeNode).serve_forever()
'''


def free_base_port():
    """A port P with P, P+98, P+99 and P+100 free: anvil and node 1."""
    import random
    for _ in range(200):
        p = random.randint(20000, 60000)
        ok = True
        for q in (p, p + 98, p + 99, p + 100):
            s = socket.socket()
            try:
                s.bind(("127.0.0.1", q))
            except OSError:
                ok = False
            finally:
                s.close()
        if ok:
            return p
    raise RuntimeError("no free ports")


class MiningTest(unittest.TestCase):
    """The mining switch of #922 in `up`, `start` and `nodes`, against a
    stub anvil, a stub deploy and stub nodes."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        here = os.path.dirname(os.path.abspath(__file__))
        self.args, self.calls = os.path.join(self.tmp, "anvil-args.jsonl"), os.path.join(self.tmp, "calls.jsonl")
        bindir = os.path.join(self.tmp, "bin")
        os.makedirs(bindir)
        stubs = {"anvil": STUB_ANVIL.format(here=here, args=self.args, calls=self.calls),
                 "wasp": STUB_NODE.format(here=here),
                 # preflight wants docker on PATH; the stub deploy never calls it
                 "docker": "#!/bin/sh\nexit 0\n"}
        for name, text in stubs.items():
            with open(os.path.join(bindir, name), "w") as f:
                f.write(text)
            os.chmod(os.path.join(bindir, name), 0o755)
        tpl = os.path.join(self.tmp, "contracts")
        os.makedirs(tpl)
        deployed = {"contracts": dict(SWITCH_DEPLOYED["contracts"], priceOracle={"address": "0x" + "bb" * 20, "block": 6})}
        for name, text in {"deployed.json": json.dumps(deployed), "deployer.txt": "0x" + "cc" * 20 + "\n",
                           "build.txt": "source_commit stub\n", "image.txt": "stub\n"}.items():
            with open(os.path.join(tpl, name), "w") as f:
                f.write(text)
        deploy = os.path.join(self.tmp, "deploy.sh")
        with open(deploy, "w") as f:
            f.write(f'cp {tpl}/* "$3"/\n')
        self.port = free_base_port()
        self.run_dir = os.path.join(self.tmp, "run")
        self.vars = {"ANVIL": os.path.join(bindir, "anvil"), "LC_DEPLOY_SCRIPT": deploy, "LC_MIN_FREE_MB": "0",
                     "PATH": bindir + os.pathsep + os.environ["PATH"], "LC_ROOT": self.tmp, "LC_RUN": self.run_dir,
                     "LC_PORT": str(self.port), "LC_NODES": "0", "LC_ROUND_LENGTH": "76", "LC_BLOCK_TIME": "5",
                     "LC_BIN": os.path.join(bindir, "wasp"), "LC_UPLOAD_KB": "1", "PYTHONDONTWRITEBYTECODE": "1"}

    def tearDown(self):
        if os.path.exists(os.path.join(self.run_dir, "run.json")):
            sh(self.vars, "down", timeout=120)

    def run_json(self):
        with open(os.path.join(self.run_dir, "run.json")) as f:
            return json.load(f)

    def launches(self):
        with open(self.args) as f:
            return [json.loads(x) for x in f.read().splitlines()]

    def interval_calls(self):
        with open(self.calls) as f:
            return [json.loads(x)[1] for x in f.read().splitlines() if json.loads(x)[0] == "evm_setIntervalMining"]

    def test_up_with_whole_seconds(self):
        r = sh(self.vars, "up", timeout=120)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        launches = self.launches()
        self.assertEqual(len(launches), 1)
        self.assertNotIn("--block-time", launches[0])
        self.assertEqual(self.interval_calls(), [[5]])
        m = self.run_json()
        self.assertEqual((m["paused_until_block"], m["mining"], m["port"]), (13, "timed", self.port))

    def test_up_with_a_fractional_block_time_restarts_anvil(self):
        r = sh(dict(self.vars, LC_BLOCK_TIME="0.25"), "up", timeout=120)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        launches = self.launches()
        self.assertEqual(len(launches), 2)
        self.assertNotIn("--block-time", launches[0])
        second = launches[1]
        self.assertEqual(second[second.index("--load-state") + 1], os.path.join(self.run_dir, "chain", "paused.json"))
        self.assertEqual(second[second.index("--block-time") + 1], "0.25")
        self.assertEqual(self.interval_calls(), [])
        self.assertEqual(self.run_json()["paused_until_block"], 13)

    def test_start_mines_per_transaction_until_the_stakes(self):
        r = sh(dict(self.vars, LC_NODES="1"), "start", timeout=180)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(self.interval_calls(), [[5]])
        m = self.run_json()
        # setSampleMaxValue in 14, then transfer, approve and stake: 17
        self.assertEqual((m["paused_until_block"], m["mining"], m["stake_blocks"]), (17, "timed", {"n1": 17}))

    def test_nodes_on_a_run_from_before_922_does_not_switch(self):
        r = sh(self.vars, "up", timeout=120)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        m = self.run_json()
        for k in ("mining", "paused_until_block"):
            del m[k]
        m["nodes"] = 1
        with open(os.path.join(self.run_dir, "run.json"), "w") as f:
            json.dump(m, f)
        # the port and node count of the run, not of the environment
        r = sh(dict(self.vars, LC_PORT=str(free_port()), LC_NODES="3"), "nodes", timeout=180)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(self.interval_calls(), [[5]])  # the one of `up`
        m = self.run_json()
        self.assertNotIn("paused_until_block", m)
        self.assertEqual(m["stake_blocks"], {"n1": 17})


def write_headers(rows):
    d = tempfile.mkdtemp()
    p = os.path.join(d, "headers.tsv")
    with open(p, "w") as f:
        for b, ts, seen in rows:
            f.write(f"{b}\t{ts}\t{seen:.3f}\n")
    return p


def paused_then_timed(paused=60, timed=60, bt=5):
    """Blocks 0 to paused mined one per transaction, two a second, then timed
    blocks every bt seconds, as a run from #922 records them."""
    rows = [(b, 1000 + b // 2, 2000 + b * 0.5) for b in range(paused + 1)]
    t0, s0 = rows[-1][1] + 30, rows[-1][2] + 30
    rows += [(paused + i, t0 + (i - 1) * bt, s0 + (i - 1) * bt) for i in range(1, timed + 1)]
    return rows


class RateTest(unittest.TestCase):
    """The selftest's block rate check and the summary's block time use the
    blocks after the ones mined per transaction (#922)."""

    def test_rate_from_the_first_timed_block(self):
        p = write_headers(paused_then_timed())
        self.assertTrue(selftest.check_rate(p, 5, 60))
        # counted from a third of the way in, the deploy's blocks and the
        # pause before the switch are in the measurement
        self.assertFalse(selftest.check_rate(p, 5))

    def test_header_timestamps_must_match_too(self):
        rows = paused_then_timed()
        # seen every 5 s, but header timestamps 4 s apart
        rows = [(b, ts if b <= 60 else 1100 + (b - 60) * 4, seen) for b, ts, seen in rows]
        self.assertFalse(selftest.check_rate(write_headers(rows), 5, 60))

    def test_timestamps_going_back_fail(self):
        rows = paused_then_timed()
        rows[10] = (10, 990, rows[10][2])
        self.assertFalse(selftest.check_rate(write_headers(rows), 5, 60))

    def test_summary_block_time_after_the_switch(self):
        rows = [(b, seen) for b, _, seen in paused_then_timed()]
        text = collect.summarise({"run": "t", "paused_until_block": 60}, {}, [], [], rows)
        self.assertIn("- one block per transaction up to block 60; from block 61: 5.000 s per block", text)
        self.assertNotIn("one block per transaction", collect.summarise({"run": "t"}, {}, [], [], rows))

    def test_summary_block_time_after_a_step_back(self):
        # review of #1017: after a step back the recorder writes block
        # numbers again; the line measures from the last step back only
        rows = [(b, seen) for b, _, seen in paused_then_timed()]
        last_seen = rows[-1][1]
        # back to block 90, then 30 blocks at 2 s (a `fault blocktime 2`)
        rows += [(90 + i, last_seen + 10 + 2 * i) for i in range(30)]
        text = collect.summarise({"run": "t", "paused_until_block": 60}, {}, [], [], rows)
        self.assertIn("- one block per transaction up to block 60; after the last step back, from block 90: 2.000 s per block", text)


if __name__ == "__main__":
    unittest.main()
