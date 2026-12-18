#!/usr/bin/env python3
"""Offline tests for scripts/anchor-probe.py, against a fake JSON-RPC
endpoint. Standard library only.

  python3 -m unittest scripts/test_anchor_probe.py
"""
import importlib.util
import json
import os
import socket
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("anchor_probe", os.path.join(HERE, "anchor-probe.py"))
probe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(probe)

ANCHOR = "0x" + "ab" * 32
BT = 0.15  # seconds per block of the fake chain
L = 32  # round length: claim phase from block 16, read deadline at phase block 4


class FakeChain(BaseHTTPRequestHandler):
    """A chain whose head grows by one block every BT seconds. The path
    chooses how eth_call answers: /value... an anchor, /error... a JSON-RPC
    error answer, /slow... no answer for a second."""
    protocol_version = "HTTP/1.1"
    t0 = time.time()

    def log_message(self, *a):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        head = int((time.time() - FakeChain.t0) / BT)
        out = {"jsonrpc": "2.0", "id": req["id"]}
        if req["method"] == "eth_blockNumber":
            out["result"] = hex(head)
        elif self.path.startswith("/error"):
            out["error"] = {"code": -32000, "message": "header not found"}
        elif self.path.startswith("/slow"):
            time.sleep(1)
            out["result"] = ANCHOR
        else:
            out["result"] = ANCHOR
        body = json.dumps(out).encode()
        try:
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except OSError:
            pass


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


class ProbeTest(unittest.TestCase):
    def setUp(self):
        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), FakeChain)
        self.srv.daemon_threads = True
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.base = f"http://127.0.0.1:{self.srv.server_address[1]}"
        self.out = tempfile.mkdtemp()

    def tearDown(self):
        self.srv.shutdown()
        self.srv.server_close()

    def make(self, endpoints, timeout=0.3):
        a = type("A", (), {"contract": "0x" + "cc" * 20, "round_length": L, "block_time": BT, "timeout": timeout})()
        p = probe.Probe(a, endpoints, self.out)
        self.addCleanup(p.reads.close)
        return p

    def test_outcome_classes(self):
        dead = f"http://127.0.0.1:{free_port()}/dead-key-1"
        p = self.make([self.base + "/value-key-1"])
        self.assertEqual(p.anchor(self.base + "/value-key-1", 5)[:2], ("value", ANCHOR))
        o, d, _ = p.anchor(self.base + "/error-key-1", 5)
        self.assertEqual((o, d), ("rpc-error", "header not found"))
        self.assertEqual(p.anchor(dead, 5)[0], "transport")
        o, _, ms = p.anchor(self.base + "/slow-key-1", 5)
        self.assertEqual(o, "timeout")
        self.assertLess(ms, 900)

    def test_malformed_url_is_redacted(self):
        url = "secret-token-xyz"
        p = self.make([url])
        o, d, _ = p.anchor(url, 5)
        self.assertEqual(o, "transport")
        self.assertNotIn("secret-token-xyz", d)
        self.assertIn("<endpoint>", d)

    def test_redact_host_and_path(self):
        url = "https://rpc.example.org/v1/key-abcdef"
        self.assertEqual(probe.redact("failed for https://rpc.example.org/v1/key-abcdef", url), "failed for <endpoint>")
        self.assertEqual(probe.redact("cannot reach rpc.example.org", url), "cannot reach <endpoint>")

    def test_first_read_is_made_past_the_deadline(self):
        # the loop starts when the head is already past phase block 19:
        # the node still makes its first read, and so does the probe
        FakeChain.t0 = time.time() - (2 * L + 20) * BT
        url = self.base + "/value-key-1"
        p = self.make([url])
        p.run_endpoint("endpoint-1", url, [2])
        p.reads.flush()
        with open(os.path.join(self.out, "reads.tsv")) as f:
            loop = [line.split("\t") for line in f if "\tnode_loop\t" in line]
        self.assertEqual(len(loop), 1)
        self.assertEqual(loop[0][7], "value")

    def run_main(self, endpoints):
        FakeChain.t0 = time.time()
        args = ["anchor-probe.py", "--contract", "0x" + "cc" * 20, "--round-length", str(L), "--block-time", str(BT),
                "--rounds", "1", "--timeout", "0.3", "--out", self.out] + endpoints
        self.assertEqual(probe.main(args), 0)
        rows = []
        with open(os.path.join(self.out, "reads.tsv")) as f:
            keys = f.readline().rstrip("\n").split("\t")
            for line in f:
                rows.append(dict(zip(keys, line.rstrip("\n").split("\t"))))
        with open(os.path.join(self.out, "summary.txt")) as f:
            summary = f.read()
        return rows, summary

    def test_deadline_and_no_endpoint_in_output(self):
        good = self.base + "/value-SECRETKEY1"
        bad = self.base + "/error-SECRETKEY2"
        malformed = "SECRETKEY3-malformed"
        rows, summary = self.run_main([good, bad, malformed])
        for blob in [summary] + ["\t".join(r.values()) for r in rows]:
            self.assertNotIn("SECRETKEY", blob)
            self.assertNotIn(self.base, blob)
        # the answering endpoint: answered at once, and equal to its
        # claim-phase value
        mine = [r for r in rows if r["endpoint"] == "endpoint-1" and r["kind"] == "node_loop"]
        self.assertEqual(mine[0]["outcome"], "value")
        self.assertEqual(mine[0]["equals_claim_value"], "yes")
        # the failing endpoint: reads only below the deadline, then one
        # unanswered record
        bad_loop = [r for r in rows if r["endpoint"] == "endpoint-2" and r["kind"] == "node_loop"]
        self.assertEqual(bad_loop[-1]["outcome"], "unanswered")
        self.assertGreater(len(bad_loop), 2, bad_loop)
        for r in bad_loop[:-1]:
            self.assertEqual(r["outcome"], "rpc-error")
            if r["attempt"] != "1":
                # a retry is made only before the deadline (the first
                # read is always made); the recorded head is read just
                # after the decision, so it can be one block later
                self.assertLessEqual(int(r["phase_block"]), L // 8)
        self.assertEqual(len([r for r in bad_loop if r["outcome"] == "unanswered"]), 1)
        self.assertIn("endpoint-2: 1 rounds probed, 1 without an answer by the deadline", summary)
        self.assertIn("endpoint-1: 1 rounds probed, 0 without an answer by the deadline", summary)
        self.assertIn("0 in which no endpoint answered by the deadline", summary)


if __name__ == "__main__":
    unittest.main()
