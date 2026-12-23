#!/usr/bin/env python3
"""JSON-RPC proxy between one node and the local anvil, for endpoint faults.

Test tooling, see docs/agent-playbooks/local-test-chain.md. Python 3 standard
library only. Listens on 127.0.0.1 only.

  rpcproxy.py PORT UPSTREAM CONTROL LOG

CONTROL is a JSON file read again whenever it changes:
  {"mode": "pass"}                    forward everything unchanged
  {"mode": "lag", "lag": N}           act as an endpoint N blocks behind:
                                      the head is the real head minus N,
                                      newer blocks (by number or by hash),
                                      receipts and logs are not there, and
                                      "latest" means that head
  {"mode": "nocall-error"}            eth_call answers with an error; every
                                      other method is forwarded
  {"mode": "nocall-silent", "hold": S}
                                      eth_call gets no answer for S seconds
                                      (default 60), then the connection closes
  {"mode": "nologs-error"}            eth_getLogs answers with an error;
                                      every other method is forwarded (wasp
                                      #1001)
  {"mode": "logs-delay", "delay": S}  every eth_getLogs is held S seconds,
                                      then forwarded; every other method
                                      is forwarded at once. The answer is
                                      complete, only late, so a node's
                                      postage view falls behind by about
                                      S / block time blocks without losing
                                      an event (wasp #1028, condition M9)

Every eth_sendRawTransaction passed on, in any mode, is written to LOG as
one line: "<unix time> sent" with the transaction hash the upstream
answered (or its error), the nonce, the target, the method selector and,
for a commit(bytes32,uint64), its round argument. Every eth_call of
currentRoundAnchor() or commit(bytes32,uint64) is written as one line too:
"<unix time> call NAME block=TAG".
"""
import json
import os
import sys
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LATEST_TAGS = ("latest", "pending", "safe", "finalized")

# Methods whose last parameter is a block tag or number.
BLOCK_PARAM_METHODS = {
    "eth_call": 1,
    "eth_estimateGas": 1,
    "eth_getBalance": 1,
    "eth_getCode": 1,
    "eth_getTransactionCount": 1,
    "eth_getStorageAt": 2,
}


class Control:
    def __init__(self, path):
        self.path = path
        self.mtime = None
        self.value = {"mode": "pass"}
        self.lock = threading.Lock()

    def get(self):
        with self.lock:
            try:
                m = os.stat(self.path).st_mtime_ns
                if m != self.mtime:
                    with open(self.path) as f:
                        self.value = json.load(f)
                    self.mtime = m
            except (OSError, ValueError):
                pass
            return dict(self.value)


SEL_COMMIT = "0x5838d673"  # commit(bytes32,uint64)


def rlp_item(b, i):
    """Decodes the RLP item at offset i: (value, next offset). A value is
    bytes, or a list of values."""
    p = b[i]
    if p < 0x80:
        return b[i:i + 1], i + 1
    if p < 0xb8:
        n = p - 0x80
        return b[i + 1:i + 1 + n], i + 1 + n
    if p < 0xc0:
        ln = p - 0xb7
        n = int.from_bytes(b[i + 1:i + 1 + ln], "big")
        return b[i + 1 + ln:i + 1 + ln + n], i + 1 + ln + n
    if p < 0xf8:
        n, start = p - 0xc0, i + 1
    else:
        ln = p - 0xf7
        n, start = int.from_bytes(b[i + 1:i + 1 + ln], "big"), i + 1 + ln
    out, j = [], start
    while j < start + n:
        v, j = rlp_item(b, j)
        out.append(v)
    return out, start + n


def decode_raw_tx(raw):
    """Nonce, target and input of a signed transaction (legacy, EIP-2930 or
    EIP-1559) given as 0x hex. No signature check."""
    b = bytes.fromhex(raw[2:] if raw.startswith("0x") else raw)
    if b and b[0] < 0x7f:  # typed: the type byte, then the RLP list
        fields, _ = rlp_item(b, 1)
        nonce_i, to_i, data_i = (1, 5, 7) if b[0] == 2 else (1, 4, 6)
    else:
        fields, _ = rlp_item(b, 0)
        nonce_i, to_i, data_i = 0, 3, 5
    nonce = int.from_bytes(fields[nonce_i], "big")
    to = "0x" + fields[to_i].hex() if fields[to_i] else ""
    return nonce, to, "0x" + fields[data_i].hex()


def sent_line(raw, resp):
    """The LOG line of a passed-on eth_sendRawTransaction."""
    try:
        nonce, to, data = decode_raw_tx(raw)
    except (ValueError, IndexError, TypeError):
        nonce, to, data = "?", "?", ""
    sel = data[:10]
    rnd = ""
    if sel == SEL_COMMIT and len(data) >= 10 + 128:
        rnd = str(int(data[10 + 64:10 + 128], 16))
    if "error" in resp:
        res = "error:" + str(resp["error"].get("message", "")).replace(" ", "_")
    else:
        res = str(resp.get("result"))
    return f"{time.time():.3f} sent hash={res} nonce={nonce} to={to} selector={sel} round={rnd}\n"


# eth_call selectors recorded in LOG (#933): the round anchor read before a
# commit and the commit simulation of a stale key check.
RECORDED_CALLS = {"0x64c34a85": "currentRoundAnchor", SEL_COMMIT: "commit"}


def call_line(req):
    """The LOG line of an eth_call to a recorded selector, or ""."""
    p = req.get("params") or []
    data = (p[0].get("data") or p[0].get("input") or "") if p and isinstance(p[0], dict) else ""
    name = RECORDED_CALLS.get(data[:10])
    if not name:
        return ""
    block = p[1] if len(p) > 1 else "latest"
    if isinstance(block, dict):
        block = block.get("blockNumber") or block.get("blockHash") or "latest"
    return f"{time.time():.3f} call {name} block={block}\n"


def error(req_id, message, code=-32000):
    return {"jsonrpc": "2.0", "id": req_id, "error": {"code": code, "message": message}}


def result(req_id, value):
    return {"jsonrpc": "2.0", "id": req_id, "result": value}


def is_latest(tag):
    return tag is None or (isinstance(tag, str) and tag in LATEST_TAGS)


def tag_number(tag):
    if isinstance(tag, str) and tag.startswith("0x"):
        return int(tag, 16)
    return None


def apply_lag(req, h, forward):
    """Answers one request as an endpoint whose head is h. forward(req)
    sends a request upstream and returns its response object."""
    m, p, rid = req.get("method"), list(req.get("params") or []), req.get("id")
    if m == "eth_blockNumber":
        return result(rid, hex(h))
    if m in ("eth_getBlockByNumber", "eth_getHeaderByNumber"):
        tag = p[0] if p else "latest"
        if not p:
            p = ["latest", False]
        if is_latest(tag):
            p[0] = hex(h)
        elif tag_number(tag) is not None and tag_number(tag) > h:
            return result(rid, None)
        return forward(dict(req, params=p))
    if m in BLOCK_PARAM_METHODS:
        i = BLOCK_PARAM_METHODS[m]
        tag = p[i] if len(p) > i else None
        if is_latest(tag):
            while len(p) <= i:
                p.append(None)
            p[i] = hex(h)
        elif tag_number(tag) is not None and tag_number(tag) > h:
            return error(rid, "header not found")
        return forward(dict(req, params=p))
    if m == "eth_getLogs":
        f = dict(p[0]) if p else {}
        if "blockHash" not in f:
            fb = f.get("fromBlock")
            if tag_number(fb) is not None and tag_number(fb) > h:
                return result(rid, [])
            tb = f.get("toBlock")
            if is_latest(tb) or (tag_number(tb) is not None and tag_number(tb) > h):
                f["toBlock"] = hex(h)
        return forward(dict(req, params=[f]))
    if m in ("eth_getBlockByHash", "eth_getHeaderByHash"):
        resp = forward(req)
        r = resp.get("result")
        if r and r.get("number") and int(r["number"], 16) > h:
            return result(rid, None)
        return resp
    if m in ("eth_getTransactionReceipt", "eth_getTransactionByHash"):
        resp = forward(req)
        r = resp.get("result")
        if r and r.get("blockNumber") and int(r["blockNumber"], 16) > h:
            return result(rid, None)
        return resp
    if m == "eth_feeHistory":
        if len(p) > 1 and (is_latest(p[1]) or (tag_number(p[1]) or 0) > h):
            p[1] = hex(h)
        return forward(dict(req, params=p))
    return forward(req)


class Proxy:
    def __init__(self, upstream, control, logpath):
        self.upstream = upstream
        self.control = control
        self.log = open(logpath, "a", buffering=1)
        self.head = (0.0, 0)
        self.head_lock = threading.Lock()

    def forward(self, req):
        body = json.dumps(req).encode()
        r = urllib.request.Request(self.upstream, body, {"Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(r, timeout=60) as resp:
                return json.load(resp)
        except Exception as e:  # upstream down, for example during a restart
            return error(req.get("id"), f"upstream: {e}")

    def real_head(self):
        with self.head_lock:
            t, h = self.head
            if time.time() - t < 0.1:
                return h
        resp = self.forward({"jsonrpc": "2.0", "id": 0, "method": "eth_blockNumber", "params": []})
        h = int(resp.get("result", "0x0"), 16)
        with self.head_lock:
            self.head = (time.time(), h)
        return h

    def handle_one(self, req, ctl):
        mode = ctl.get("mode", "pass")
        m = req.get("method")
        if m == "eth_call":
            line = call_line(req)
            if line:
                self.log.write(line)
        if mode == "lag":
            h = max(0, self.real_head() - int(ctl.get("lag", 0)))
            resp = apply_lag(req, h, self.forward)
            if m == "eth_sendRawTransaction":
                p = req.get("params") or [""]
                self.log.write(sent_line(p[0] if p else "", resp))
            return resp
        if mode == "nocall-error" and m == "eth_call":
            self.log.write(f"{time.time():.3f} refused eth_call\n")
            return error(req.get("id"), "localchain proxy: eth_call refused", -32603)
        if mode == "nologs-error" and m == "eth_getLogs":
            self.log.write(f"{time.time():.3f} refused eth_getLogs\n")
            return error(req.get("id"), "localchain proxy: eth_getLogs refused", -32603)
        if mode == "logs-delay" and m == "eth_getLogs":
            d = float(ctl.get("delay", 0))
            self.log.write(f"{time.time():.3f} delayed eth_getLogs {d:g}s\n")
            time.sleep(d)
            return self.forward(req)
        if mode == "nocall-silent" and m == "eth_call":
            self.log.write(f"{time.time():.3f} held eth_call\n")
            time.sleep(float(ctl.get("hold", 60)))
            return None
        resp = self.forward(req)
        if m == "eth_sendRawTransaction":
            p = req.get("params") or [""]
            self.log.write(sent_line(p[0] if p else "", resp))
        return resp


def make_handler(proxy):
    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *args):
            pass

        def do_POST(self):
            n = int(self.headers.get("Content-Length") or 0)
            try:
                req = json.loads(self.rfile.read(n))
            except ValueError:
                self.send_error(400)
                return
            ctl = proxy.control.get()
            if isinstance(req, list):
                out = [proxy.handle_one(r, ctl) for r in req]
                if any(o is None for o in out):
                    self.close_connection = True
                    return
            else:
                out = proxy.handle_one(req, ctl)
                if out is None:
                    self.close_connection = True
                    return
            body = json.dumps(out).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    return Handler


def main(argv):
    if len(argv) != 5:
        print(__doc__)
        return 2
    port, upstream, control, logpath = int(argv[1]), argv[2], argv[3], argv[4]
    proxy = Proxy(upstream, Control(control), logpath)
    srv = ThreadingHTTPServer(("127.0.0.1", port), make_handler(proxy))
    srv.daemon_threads = True
    # CONTROL is RUN/proxy/<node>.json; stop with the run (see chainctl.Watch).
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    from chainctl import Watch

    w = Watch(os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(control))), "STOP"))

    def watch():
        while not w.stop():
            time.sleep(2)
        srv.shutdown()

    threading.Thread(target=watch, daemon=True).start()
    srv.serve_forever()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
