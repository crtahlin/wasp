#!/usr/bin/env python3
"""Offline tests for the local test chain tooling. Standard library only.

  python3 -m unittest scripts/localchain/test_localchain.py

The live checks (anvil, contracts, faults on a running chain) are in
`localchain.sh selftest`.
"""
import json
import os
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


class BuildRowsTest(unittest.TestCase):
    L = 152

    def rows(self, lines, txs=(), polls=(), checks=None, length=None, nblocks=1200):
        logs = {"n1": [collect.parse_line(x) for x in lines]}
        return collect.build_rows(length or self.L, logs, list(txs), heads_every_second(nblocks), list(polls), checks or {})

    def test_noticed_block_and_offset(self):
        r = self.rows([logline(456, "entered new phase", phase="commit", round=3, block=456)])
        self.assertEqual(r[("n1", 3)]["noticed_commit"], "456(+0,commit,head=456)")

    def test_noticed_uses_the_contract_round_length(self):
        # A node with 152 compiled in on a 76-block chain: block 228 is
        # contract round 3, phase block 0.
        r = self.rows([logline(228, "entered new phase", phase="reveal", round=1, block=228)], length=76)
        self.assertIn(("n1", 3), r)
        self.assertEqual(r[("n1", 3)]["noticed_reveal"], "228(+0,commit,head=228)")

    def test_play_check_revert_counts_for_the_next_round(self):
        err = "IsPlaying: owner x depth 0: execution reverted: panic: arithmetic underflow or overflow (0x11)"
        r = self.rows([logline(230, "phase failed", error=err, phase="sample", round=1)])
        self.assertIn("play check reverted", r[("n1", 2)]["not_played_reason"])
        self.assertNotIn(("n1", 1), {k for k, v in r.items() if v["not_played_reason"]})

    def test_skip_in_claim_counts_for_the_next_round(self):
        r = self.rows([logline(400, "skipping round because node is not fully synced")])
        self.assertEqual(r[("n1", 3)]["not_played_reason"], "skipping round because node is not fully synced")

    def test_round_disagreement_counts_in_its_round(self):
        r = self.rows([logline(240, "the node's round disagrees with the redistribution contract's; not committing in this round")], length=76)
        self.assertEqual(r[("n1", 3)]["round_disagreement"], 1)

    def test_winner_check_revert_and_retry(self):
        lines = [
            logline(532, "phase failed", error="IsWinner: execution reverted: custom error 0x6f118d82", phase="claim", round=3),
            logline(684, "winner check failed, asking again after one block", attempt=1, error="execution reverted: custom error 0x6f118d82"),
        ]
        r = self.rows(lines)
        self.assertEqual(r[("n1", 3)]["winner_check_reverts"], 1)
        self.assertEqual(r[("n1", 4)]["winner_check_retries"], 1)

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

    def test_polls(self):
        polls = [
            {"node": "n1", "block": 470, "batchTTL": -1, "lastPlayedRound": 0, "lastSampleDurationSeconds": 0},
            {"node": "n1", "block": 620, "batchTTL": 1234, "lastPlayedRound": 3, "lastSampleDurationSeconds": 0.75},
        ]
        txs = [{"block": "460", "round": "3", "phase_block": "4", "phase": "commit", "kind": "commit", "node": "n1", "status": "ok", "error": ""}]
        r = self.rows([], txs=txs, polls=polls)
        self.assertEqual(r[("n1", 3)]["batch_ttl"], "-1")
        self.assertEqual(r[("n1", 4)]["batch_ttl"], "1234")
        self.assertEqual(r[("n1", 3)]["sample_seconds"], "0.75")

    def test_round_check(self):
        r = self.rows([logline(456, "entered new phase", phase="commit", round=3, block=456)], checks={3: "ok"})
        self.assertEqual(r[("n1", 3)]["round_check"], "ok")
        self.assertEqual(r[("n1", 3)]["learned_length"], "n/a")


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

    def test_newer_receipt_is_not_there(self):
        self.assertIsNone(self.lag("eth_getTransactionReceipt", ["0xabc"])["result"])

    def test_other_methods_pass(self):
        self.assertEqual(self.lag("eth_sendRawTransaction", ["0x01"])["result"], "upstream")


class FakeChain(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        res = {"eth_blockNumber": hex(500), "eth_call": "0x01"}.get(req["method"], None)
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

    def test_nocall_silent_never_answers(self):
        self.set_mode({"mode": "nocall-silent", "hold": 0.5})
        with self.assertRaises(Exception):
            self.call("eth_call", timeout=3)
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(500))

    def test_lag_mode(self):
        self.set_mode({"mode": "lag", "lag": 10})
        self.assertEqual(self.call("eth_blockNumber")["result"], hex(490))


if __name__ == "__main__":
    unittest.main()
