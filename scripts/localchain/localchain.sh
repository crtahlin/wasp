#!/usr/bin/env bash
# Local test chain: anvil with a chosen block time, the storage-incentive
# contracts built with a chosen round length, and N wasp nodes staked on it.
# Test tooling only; see docs/agent-playbooks/local-test-chain.md.
#
# Usage: localchain.sh COMMAND [ARGS]
#
#   start            up + nodes; mining stays one block per transaction
#                    until the nodes are staked (#922)
#   up               check resources, start anvil from block 0 with one
#                    block per transaction, deploy, then one block every
#                    LC_BLOCK_TIME seconds
#   nodes            create, fund, stake and start the nodes, upload data
#   status           processes, head, node state
#   fault KIND ...   reorg DEPTH | snapshot | revert ID | save NAME |
#                    stepback NAME | lag NODE N | nocall NODE [silent] |
#                    nologs NODE | logsdelay NODE SECONDS |
#                    pass NODE | blocktime SECONDS
#   wait-round R     return once the contract round is at least R
#   wait-block B     return once the head is at least B
#   node stop NODE   stop one node (SIGTERM, as the other commands do)
#   node start NODE [--resync] [--reset-nonce-floor]
#                    start one node again, with those start options for
#                    this start only, and connect it to the others
#   anchor [BLOCK]   currentRoundAnchor() at BLOCK (default the head), also
#                    written to faults.log
#   lottery NODE off|on
#                    PATCH /redistributionstate on that node
#   switch-round R   rewrite every node's configuration so that the
#                    redistribution contract switches to the second one at
#                    round R, through a chain profile file (wasp #948);
#                    each node reads it at its next start; with a second
#                    contract set (redistribution_2), to that set
#   switch-block B   the same for a second set with another round length:
#                    the switch at block B, from-block and round-length
#                    (wasp #1028)
#   sync-price       give priceOracle_2 and its postage stamp the first
#                    oracle's price (wasp #1028); switch-round,
#                    switch-block and copy-batches do it too
#   pause NAME       pause() a contract as its admin: staking_1,
#                    postage_1, staking_2, postage_2 (wasp #1028)
#   copy-batches [--except I[,I]] [--balance I=V]
#                    copy the first postage stamp's batches into
#                    postageStamp_2 with copyBatchBulk (wasp #1028)
#   report           scan the chain and write rounds.tsv and summary.md;
#                    says so when the chain does not answer
#   down             stop everything this run started
#   selftest         chain-only checks: block rate, contract round length,
#                    faults; no wasp node
#
# Settings (environment):
#   LC_BLOCK_TIME    seconds per block, may be fractional (default 1)
#   LC_ROUND_LENGTH  blocks per round in the deployed contracts (default 152)
#   LC_NODES         number of nodes (default 2), read by up and start;
#                    later commands take it from run.json
#   LC_BIN           wasp binary built with REACHABILITY_OVERRIDE_PUBLIC=true
#   LC_BIN_N<i>      binary for node i (LC_BIN_N2 for n2), default LC_BIN
#   LC_NODE_BLOCK_TIME
#                    "unset" leaves block-time out of every bee.yaml, so the
#                    nodes use the block time they measure; default: the
#                    chain's, in whole seconds
#   LC_ROOT          where runs are kept (default ~/.cache/wasp-localchain)
#   LC_RUN           run directory (default LC_ROOT/runs/<UTC time>)
#   LC_PORT          anvil port (default 19545); node i uses
#                    LC_PORT+10*i+88 (API), +89 (p2p) and +90 (RPC proxy);
#                    read by up, start and selftest; later commands take
#                    it from run.json
#   LC_UPLOAD_KB     data uploaded so the nodes have a reserve (default 10240)
#   LC_RESERVE       reserve-capacity in chunks (default 4096, the minimum)
#   LC_MIN_FREE_MB   refuse to start below this much free memory (default 4096)
#   LC_SECOND_REDISTRIBUTION
#                    v0.9.5 also deploys a second Redistribution contract at
#                    storage-incentives v0.9.5 (wasp #1001), see deploy.sh
#   LC_SWITCH_ROUND  with LC_SECOND_REDISTRIBUTION=v0.9.5: the nodes get a
#                    chain profile file whose redistribution versions list
#                    switches to the second contract at this round (wasp
#                    #948); unset: no profile file, one contract. With a
#                    second contract set, the switch goes to that set
#   LC_SECOND_STAKING, LC_SECOND_POSTAGE
#                    1 deploys a second contract set (wasp #1028) with a
#                    new staking contract, or a new postage stamp and its
#                    price oracle; see deploy.sh
#   LC_SECOND_ROUND_LENGTH
#                    L1: the second set's Redistribution and PriceOracle
#                    are built with L1-block rounds (wasp #1028)
#   LC_SWITCH_BLOCK  with a second set: the nodes' chain profile switches
#                    to it at this block (from-block, round-length)
#   LC_DEPLOY_SCRIPT for the unit tests: a script run with bash in place of
#                    deploy.sh, with the same arguments
#
# Nothing is written into the repository. Keys are created by `bee init` in
# each node's data directory under the run directory and never printed.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=${LC_ROOT:-$HOME/.cache/wasp-localchain}
CURRENT=$ROOT/current
BT=${LC_BLOCK_TIME:-1}
L=${LC_ROUND_LENGTH:-152}
N=${LC_NODES:-2}
PORT=${LC_PORT:-19545}
URL=http://127.0.0.1:$PORT
UPLOAD_KB=${LC_UPLOAD_KB:-10240}
RESERVE=${LC_RESERVE:-4096}
MIN_FREE_MB=${LC_MIN_FREE_MB:-4096}
NETWORK_ID=4242
ANVIL=${ANVIL:-$(command -v anvil || echo "$HOME/.foundry/bin/anvil")}
PY=${PYTHON:-python3}
# Keep __pycache__ out of the source tree.
export PYTHONDONTWRITEBYTECODE=1

die() {
	echo "localchain: $*" >&2
	exit 1
}

run_dir() {
	if [ -n "${LC_RUN:-}" ]; then
		echo "$LC_RUN"
	elif [ -f "$CURRENT" ]; then
		cat "$CURRENT"
	else
		die "no current run; start one first"
	fi
}

# span A B: the integers A..B, none when B < A (BSD seq counts down instead).
span() {
	local i=$1
	while [ "$i" -le "$2" ]; do
		echo "$i"
		i=$((i + 1))
	done
}

alive() { [ -f "$1" ] && kill -0 "$(cat "$1")" 2>/dev/null; }

port_busy() { nc -z 127.0.0.1 "$1" >/dev/null 2>&1; }

api_port() { echo $((PORT + 10 * $1 + 88)); }
p2p_port() { echo $((PORT + 10 * $1 + 89)); }
proxy_port() { echo $((PORT + 10 * $1 + 90)); }

free_mb() {
	if [ "$(uname -s)" = Darwin ]; then
		# free + inactive + speculative pages are available to a new process
		vm_stat | awk '/page size of/ {ps=$8} /Pages free|Pages inactive|Pages speculative/ {gsub("\\.","",$NF); n+=$NF} END {printf "%d\n", n*ps/1048576}'
	else
		awk '/MemAvailable/ {printf "%d\n", $2/1024}' /proc/meminfo
	fi
}

json_get() { # file key
	"$PY" -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$1" "$2"
}

json_get_or() { # file key default: the key's value, or default when absent
	"$PY" -c 'import json,sys; print(json.load(open(sys.argv[1])).get(sys.argv[2], sys.argv[3]))' "$1" "$2" "$3"
}

# run_settings RUN: the anvil port and the node count of the run, from its
# run.json, so that a later command reaches the run's chain and nodes
# whatever LC_PORT and LC_NODES say now (#923). A run.json from before
# #923 has neither; the environment then decides, as it did.
run_settings() {
	PORT=$(json_get_or "$1/run.json" port "$PORT")
	URL=http://127.0.0.1:$PORT
	N=$(json_get_or "$1/run.json" nodes "$N")
}

preflight() {
	command -v docker >/dev/null || die "docker not found"
	[ -x "$ANVIL" ] || die "anvil not found (install foundry)"
	command -v nc >/dev/null || die "nc not found"
	local free
	free=$(free_mb)
	[ "$free" -ge "$MIN_FREE_MB" ] || die "only $free MB of memory available, need $MIN_FREE_MB"
	echo "memory available: $free MB"
	port_busy "$PORT" && die "port $PORT in use"
	local i
	for i in $(span 1 "$N"); do
		for p in $(api_port "$i") $(p2p_port "$i") $(proxy_port "$i"); do
			port_busy "$p" && die "port $p in use"
		done
	done
	if [ -f "$CURRENT" ] && [ -d "$(cat "$CURRENT")" ]; then
		local f
		for f in "$(cat "$CURRENT")"/chain/*.pid "$(cat "$CURRENT")"/proxy/*.pid "$(cat "$CURRENT")"/nodes/*/bee.pid; do
			if [ -e "$f" ] && alive "$f"; then
				die "a run is still active: $(cat "$CURRENT") ($f); stop it with 'down' first"
			fi
		done
	fi
	return 0
}

# On a failure of a command that starts processes, stop what this run
# started, so a failed deploy, bee init, setup or upload leaves nothing
# running. STARTED holds the run directory once processes exist.
# A signal ends the script with 128 + its number, so a stopped `up` or
# `start` counts as a failure and cleans up too.
STARTED=
DEPLOY_PID=
DEPLOY_CONTAINER=localchain-deploy-$PORT
on_exit() {
	local rc=$?
	if [ "$rc" != 0 ] && [ -n "$STARTED" ] && [ -d "$STARTED" ]; then
		echo "localchain: failed (exit $rc); stopping what $STARTED started" >&2
		if [ -n "$DEPLOY_PID" ]; then
			kill "$DEPLOY_PID" 2>/dev/null || true
			docker rm -f "$DEPLOY_CONTAINER" >/dev/null 2>&1 || true
		fi
		LC_RUN=$STARTED cmd_down >&2 || true
	fi
}
trap on_exit EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

start_anvil() { # run [load-state-file] [paused]
	local R=$1
	local extra=()
	if [ -n "${2:-}" ]; then
		extra=(--load-state "$2")
	fi
	# paused: no --block-time, so anvil mines one block for each
	# transaction as it arrives and none otherwise (#922)
	if [ "${3:-}" != paused ]; then
		extra+=(--block-time "$BT")
	fi
	# ${extra[@]+...} keeps bash 3.2 from failing on an empty array with set -u
	nohup "$ANVIL" --host 127.0.0.1 --port "$PORT" --chain-id 12345 \
		--gas-limit 17000000 --order fees --accounts 0 \
		${extra[@]+"${extra[@]}"} >>"$R/chain/anvil.log" 2>&1 </dev/null &
	echo $! >"$R/chain/anvil.pid"
	disown $! 2>/dev/null || true
	local i
	for i in $(seq 100); do
		"$PY" "$HERE/chainctl.py" head "$URL" >/dev/null 2>&1 && return 0
		sleep 0.1
	done
	die "anvil did not answer"
}

bg() { # pidfile logfile command...
	local pidf=$1 logf=$2
	shift 2
	nohup "$@" >>"$logf" 2>&1 </dev/null &
	echo $! >"$pidf"
	disown $! 2>/dev/null || true
}

# timed_mining RUN: from one block per transaction to a block every BT
# seconds (#922). The deploy and the stakes happen before it, so they no
# longer take blocks of rounds 0 to 2. run.json records the last block
# mined per transaction as paused_until_block (the first timed block is
# the next one) and "mining" goes from "per-transaction" to "timed".
timed_mining() {
	local R=$1 at
	at=$("$PY" "$HERE/chainctl.py" head "$URL")
	at=${at#block }
	if "$PY" -c 'import sys; sys.exit(0 if float(sys.argv[1]).is_integer() else 1)' "$BT"; then
		"$PY" "$HERE/chainctl.py" blocktime "$URL" "$("$PY" -c 'import sys; print(int(float(sys.argv[1])))' "$BT")" >/dev/null ||
			die "could not start timed mining"
	else
		# evm_setIntervalMining takes whole seconds; a fractional block
		# time needs anvil started again from the state, as a step back
		# does, with --block-time.
		"$PY" "$HERE/chainctl.py" save "$URL" "$R/chain/paused.json" >/dev/null || die "could not save the state"
		stop_pid "$R/chain/anvil.pid" INT 30
		start_anvil "$R" "$R/chain/paused.json"
	fi
	"$PY" -c 'import json,sys; m=json.load(open(sys.argv[1])); m["paused_until_block"]=int(sys.argv[2]); m["mining"]="timed"; json.dump(m, open(sys.argv[1], "w"), indent=2)' "$R/run.json" "$at"
	echo "one block per transaction up to block $at; from block $((at + 1)) one block every $BT s"
}

# cmd_up [hold]: with hold, mining stays one block per transaction after
# the deploy, so that `start` can stake the nodes before timed mining.
cmd_up() {
	local hold=${1:-}
	preflight
	local R=${LC_RUN:-$ROOT/runs/$(date -u +%Y%m%dT%H%M%SZ)}
	mkdir -p "$R/chain" "$R/contracts" "$R/nodes" "$R/proxy"
	R=$(cd "$R" && pwd)
	echo "$R" >"$CURRENT.tmp" && mv "$CURRENT.tmp" "$CURRENT"
	rm -f "$R/STOP"
	STARTED=$R
	"$PY" - "$R/run.json" "$BT" "$L" "$N" "$PORT" "$("$ANVIL" --version | head -1)" "$(basename "$R")" <<'EOF'
import json, sys
p, bt, l, n, port, anvil, run = sys.argv[1:]
json.dump({"run": run, "block_time": float(bt), "round_length": int(l), "nodes": int(n), "port": int(port),
           "mining": "per-transaction",
           "network_id": 4242, "chain_id": 12345, "anvil": anvil, "host": "workstation"},
          open(p, "w"), indent=2)
EOF
	start_anvil "$R" "" paused
	bg "$R/chain/headers.pid" "$R/chain/headers.log" "$PY" "$HERE/chainctl.py" headers "$URL" "$R/headers.tsv" "$R/STOP"
	echo "anvil up, one block per transaction; round length $L; deploying"
	# In the background, so a signal is handled at once instead of after
	# the deploy (bash runs traps only between foreground commands).
	LOCALCHAIN_CONTAINER=$DEPLOY_CONTAINER bash "${LC_DEPLOY_SCRIPT:-$HERE/deploy.sh}" "$L" "$PORT" "$R/contracts" &
	DEPLOY_PID=$!
	wait "$DEPLOY_PID" || die "deploy failed"
	DEPLOY_PID=
	"$PY" - "$R" <<'EOF'
import json, sys
r = sys.argv[1]
m = json.load(open(r + "/run.json"))
b = dict(l.split(" ", 1) for l in open(r + "/contracts/build.txt").read().splitlines())
m["source_commit"] = b.get("source_commit")
m["bytecode_matches_image"] = {k: v for k, v in b.items() if k.startswith("same_bytecode")}
# the second contract set (wasp #1028): its build checks and what deploy-set
# deployed and read back
if any(k.startswith("set_") for k in b):
    m["second_set_build"] = {k: v for k, v in b.items() if k.startswith("set_")}
try:
    m["second_set"] = open(r + "/contracts/set.txt").read().splitlines()
except FileNotFoundError:
    pass
m["image"] = open(r + "/contracts/image.txt").read().strip()
m["contract_diff"] = "contracts/diff.patch"
try:
    m["second_contract"] = dict(l.split(" ", 1) for l in open(r + "/contracts/second.txt").read().splitlines())
except FileNotFoundError:
    pass
json.dump(m, open(r + "/run.json", "w"), indent=2)
EOF
	[ "$hold" = hold ] || timed_mining "$R"
	bg "$R/chain/roundcheck.pid" "$R/chain/roundcheck.log" "$PY" "$HERE/chainctl.py" roundcheck "$URL" "$R" "$L" "$R/STOP"
	"$PY" "$HERE/chainctl.py" head "$URL" "$L"
}

write_config() { # run node-index bootnode
	local R=$1 i=$2 boot=$3 nd
	nd=$R/nodes/n$i
	local nbt btline
	if [ "${LC_NODE_BLOCK_TIME:-}" = unset ]; then
		# An explicit block-time wins over the measured one
		# (pkg/node/blocktime.go), so a measurement of the measured block
		# time needs it left out.
		nbt="unset"
		btline="# block-time: left unset (LC_NODE_BLOCK_TIME=unset)"
	else
		# main takes block-time in whole seconds (cmd/bee/cmd/cmd.go); a
		# sub-second chain is configured with 1 s and the run records it.
		nbt=$("$PY" -c 'import math,sys; print(max(1, math.ceil(float(sys.argv[1]))))' "$BT")
		btline="block-time: $nbt"
	fi
	local c=$R/contracts/deployed.json
	addr() { "$PY" -c 'import json,sys; print(json.load(open(sys.argv[1]))["contracts"][sys.argv[2]][sys.argv[3]])' "$c" "$1" "$2"; }
	# With a switch round, the redistribution contract comes from a chain
	# profile file with a versions list (wasp #948) instead of the
	# redistribution-address setting, which would replace its version 0.
	# A second contract set (redistribution_2, wasp #1028) is switched to
	# at LC_SWITCH_ROUND or LC_SWITCH_BLOCK; without one, LC_SWITCH_ROUND
	# switches to redistribution_v095.
	local redisline set=
	if "$PY" -c 'import json,sys; sys.exit(0 if "redistribution_2" in json.load(open(sys.argv[1]))["contracts"] else 1)' "$c"; then
		set=1
	fi
	if [ -n "${LC_SWITCH_ROUND:-}" ] && [ -n "${LC_SWITCH_BLOCK:-}" ]; then
		die "set LC_SWITCH_ROUND or LC_SWITCH_BLOCK, not both"
	fi
	if [ -n "${LC_SWITCH_BLOCK:-}" ]; then
		"$PY" "$HERE/chainctl.py" set-profile "$c" block "$LC_SWITCH_BLOCK" "$BT" "$L" "$nd/chain-profile.yaml" ||
			die "could not write the chain profile of n$i"
		redisline="chain-profile: $nd/chain-profile.yaml"
	elif [ -n "${LC_SWITCH_ROUND:-}" ] && [ -n "$set" ]; then
		"$PY" "$HERE/chainctl.py" set-profile "$c" round "$LC_SWITCH_ROUND" "$BT" "$L" "$nd/chain-profile.yaml" ||
			die "could not write the chain profile of n$i"
		redisline="chain-profile: $nd/chain-profile.yaml"
	elif [ -n "${LC_SWITCH_ROUND:-}" ]; then
		"$PY" "$HERE/chainctl.py" profile "$c" "$LC_SWITCH_ROUND" "$BT" "$L" "$nd/chain-profile.yaml" ||
			die "could not write the chain profile of n$i"
		redisline="chain-profile: $nd/chain-profile.yaml"
	else
		rm -f "$nd/chain-profile.yaml"
		redisline="redistribution-address: \"$(addr redistribution address)\""
	fi
	cat >"$nd/bee.yaml" <<EOF
api-addr: 127.0.0.1:$(api_port "$i")
p2p-addr: 127.0.0.1:$(p2p_port "$i")
data-dir: $nd/data
password-file: $nd/password
mainnet: false
network-id: $NETWORK_ID
full-node: true
swap-enable: false
storage-incentives-enable: true
allow-private-cidrs: true
blockchain-rpc-endpoint: http://127.0.0.1:$(proxy_port "$i")
$btline
bzz-token-address: "$(addr bzzToken address)"
postage-stamp-address: "$(addr postageStamp address)"
postage-stamp-start-block: $(addr postageStamp block)
$redisline
staking-address: "$(addr staking address)"
skip-postage-snapshot: true
warmup-time: 20s
reserve-capacity: $RESERVE
resolver-options: []
bootnode: [$boot]
verbosity: info
EOF
	echo "$nbt"
}

api() { # node-index path [curl args]
	local i=$1 p=$2
	shift 2
	curl -sf -m 10 "$@" "http://127.0.0.1:$(api_port "$i")$p"
}

wait_api() { # node-index seconds
	local i R
	R=$(run_dir)
	for i in $(seq "$2"); do
		api "$1" /health >/dev/null 2>&1 && return 0
		alive "$R/nodes/n$1/bee.pid" || die "node n$1 exited: $(tail -1 "$R/nodes/n$1/bee.log")"
		sleep 1
	done
	die "node n$1 API did not answer in $2 s"
}

# node_bin INDEX: the binary of node INDEX, LC_BIN_N<INDEX> or LC_BIN.
node_bin() {
	local v=LC_BIN_N$1
	echo "${!v:-${LC_BIN:-}}"
}

start_node() { # run index
	local R=$1 i=$2 nd
	nd=$R/nodes/n$i
	bg "$nd/bee.pid" "$nd/bee.log" "$(node_bin "$i")" start --config "$nd/bee.yaml"
}

cmd_nodes() {
	local R
	R=$(run_dir)
	run_settings "$R"
	STARTED=$R
	# The chain's settings come from the run, not from this shell's
	# environment, so `nodes` run on its own matches the chain `up` made.
	BT=$(json_get "$R/run.json" block_time)
	L=$(json_get "$R/run.json" round_length)
	[ -n "${LC_BIN:-}" ] && [ -x "$LC_BIN" ] || die "set LC_BIN to a wasp binary"
	local i nd
	for i in $(span 1 "$N"); do
		[ -x "$(node_bin "$i")" ] || die "binary for n$i is not executable: $(node_bin "$i")"
	done
	for i in $(span 1 "$N"); do
		nd=$R/nodes/n$i
		mkdir -p "$nd/data"
		(
			umask 077
			head -c 24 /dev/urandom | base64 >"$nd/password"
		)
		write_config "$R" "$i" "" >/dev/null
		"$(node_bin "$i")" init --config "$nd/bee.yaml" >"$nd/init.log" 2>&1 || die "bee init failed for n$i"
		"$PY" -c 'import json,sys; print("0x" + json.load(open(sys.argv[1]))["address"])' "$nd/data/keys/swarm.key" >"$nd/address"
		echo '{"mode": "pass"}' >"$R/proxy/n$i.json"
		bg "$R/proxy/n$i.pid" "$R/proxy/n$i.out" "$PY" "$HERE/rpcproxy.py" "$(proxy_port "$i")" "$URL" "$R/proxy/n$i.json" "$R/proxy/n$i.log"
	done
	"$PY" "$HERE/chainctl.py" setup "$URL" "$R"
	# After `start`, the chain still mines one block per transaction: the
	# stakes are in, so timed mining starts now (#922). After `up` on its
	# own it already runs ("timed"), and a run from before #922 has no
	# "mining" and mined at the block time from block 0.
	if [ "$(json_get_or "$R/run.json" mining "")" = per-transaction ]; then
		timed_mining "$R"
	fi

	# No node is configured as another's bootnode; they are connected
	# through POST /connect instead. Observed with n1 as n2's bootnode: n2
	# never learned the network storage radius and held every pushed chunk
	# (a goroutine dump showed the pushsync handlers waiting for the
	# radius). The cause is a hypothesis from reading the code: kademlia
	# leaves bootnode connections out of the peers the health check
	# (pkg/salud) asks (excludeFromIterator in pkg/topology/kademlia).
	local nbt under
	for i in $(span 1 "$N"); do
		nbt=$(write_config "$R" "$i" "")
		start_node "$R" "$i"
	done
	wait_api 1 120
	under=$(api 1 /addresses | "$PY" -c 'import json,sys; print([a for a in json.load(sys.stdin)["underlay"] if a.startswith("/ip4/127.0.0.1/")][0])')
	for i in $(span 2 "$N"); do
		wait_api "$i" 120
		for j in $(seq 30); do
			api "$i" "/connect$under" -X POST >/dev/null 2>&1 && break
			sleep 1
		done
	done
	for i in $(span 1 "$N"); do
		wait_api "$i" 120
		# Debug lines of the lottery agent (winner-check retries, round
		# waits); everything else stays at info.
		api "$i" "/loggers/$(printf node/storageincentives | base64 | tr '+/' '-_')/debug" -X PUT >/dev/null || echo "n$i: could not raise the storageincentives log level"
	done

	local bins=()
	for i in $(span 1 "$N"); do bins+=("$(node_bin "$i")"); done
	"$PY" - "$R" "$N" "$PORT" "$nbt" "$LC_BIN" "${bins[@]}" <<'EOF'
import hashlib, json, subprocess, sys
r, n, port, nbt, binp = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4], sys.argv[5]
bins = sys.argv[6:]

def describe(path):
    version = subprocess.run([path, "version"], capture_output=True, text=True).stdout.strip()
    return {"version": version, "commit": version.split("-")[-1].split(" ")[0],
            "sha256": hashlib.sha256(open(path, "rb").read()).hexdigest()[:16], "path": path}

m = json.load(open(r + "/run.json"))
m["node_block_time"] = nbt if nbt == "unset" else int(nbt)
m["node_api"] = {f"n{i}": f"http://127.0.0.1:{port + 10 * i + 88}" for i in range(1, n + 1)}
d = describe(binp)
m["wasp_version"], m["wasp_commit"], m["wasp_sha256"] = d["version"], d["commit"], d["sha256"]
m["node_binaries"] = {f"n{i}": describe(b) for i, b in enumerate(bins, 1)}
m["stake_blocks"] = {f"n{i}": int(open(f"{r}/nodes/n{i}/stake-block").read()) for i in range(1, n + 1)}
json.dump(m, open(r + "/run.json", "w"), indent=2)
EOF
	bg "$R/chain/poll.pid" "$R/chain/poll.log" "$PY" "$HERE/collect.py" poll "$R" "$R/STOP"
	load_data "$R"
}

first_batch() { # the first batch n1 owns, or nothing
	api 1 /stamps 2>/dev/null | "$PY" -c 'import json,sys; s=json.load(sys.stdin).get("stamps") or []; print(s[0]["batchID"] if s else "")' 2>/dev/null || true
}

salud_ran() { # node-index: the node has computed the network radius once
	api "$1" /metrics 2>/dev/null | awk '/^bee_salud_(un)?healthy / {n+=$2} END {exit !(n>0)}'
}

load_data() { # run: batch and upload through n1, wait until every reserve is filled
	local R=$1 i j batch need
	# A node takes pushed chunks only once it knows the network storage
	# radius, which it learns from its peers' status (pkg/salud; read from
	# the code). So the upload waits until every node has run that check
	# once (bee_salud_healthy or bee_salud_unhealthy above 0).
	for j in $(span 1 "$N"); do
		for i in $(seq 180); do
			salud_ran "$j" && break
			sleep 1
		done
		salud_ran "$j" || die "n$j did not learn the network radius in 180 s"
	done
	# Waits sized in blocks: bee answers POST /stamps only once the purchase
	# is mined, and a batch becomes usable about 14 blocks after it
	# (blockThreshold 10 in pkg/postage/service.go, plus the confirmation
	# depth). 30 blocks plus a minute covers both at every block time.
	local secs
	secs=$("$PY" -c 'import sys; print(int(float(sys.argv[1]) * 30) + 60)' "$BT")
	echo "buying a batch on n1 (waits up to $secs s)"
	batch=$(first_batch)
	for i in $(seq 3); do
		[ -n "$batch" ] && break
		batch=$(api 1 /stamps/100000000000/20 -X POST -m "$secs" 2>/dev/null | "$PY" -c 'import json,sys; print(json.load(sys.stdin)["batchID"])' 2>/dev/null || true)
		# No answer does not mean no purchase: the transaction can still be
		# mined. Look for a batch for the same time before buying again, so
		# a slow answer never buys a second one.
		for j in $(seq "$secs"); do
			[ -n "$batch" ] && break
			sleep 1
			batch=$(first_batch)
		done
	done
	[ -n "$batch" ] || die "could not buy a batch"
	for i in $(seq "$secs"); do
		case $(api 1 "/stamps/$batch" 2>/dev/null || true) in *'"usable":true'*) break ;; esac
		sleep 1
	done
	case $(api 1 "/stamps/$batch" 2>/dev/null || true) in
	*'"usable":true'*) ;;
	*) die "batch not usable after $secs s" ;;
	esac
	echo "uploading $UPLOAD_KB KB"
	head -c $((UPLOAD_KB * 1024)) /dev/urandom >"$R/upload.bin"
	api 1 /bytes -m 600 -X POST -H "swarm-postage-batch-id: $batch" -H "swarm-deferred-upload: false" \
		-H "Content-Type: application/octet-stream" --data-binary "@$R/upload.bin" >"$R/upload.json" || die "upload failed"
	rm -f "$R/upload.bin"
	need=$((RESERVE / 2))
	for i in $(seq 600); do
		local done_n=0 j size
		for j in $(span 1 "$N"); do
			size=$(api "$j" /status 2>/dev/null | "$PY" -c 'import json,sys; print(json.load(sys.stdin).get("reserveSize",0))' 2>/dev/null || echo 0)
			[ "$size" -ge "$need" ] && done_n=$((done_n + 1))
		done
		if [ "$done_n" = "$N" ]; then
			echo "every node holds at least $need chunks (head $("$PY" "$HERE/chainctl.py" head "$URL" "$L"))"
			return 0
		fi
		sleep 1
	done
	echo "warning: not every node reached $need chunks in 600 s" >&2
}

stop_pid() { # pidfile signal seconds
	local f=$1 sig=$2 t=$3 p i
	alive "$f" || {
		rm -f "$f"
		return 0
	}
	p=$(cat "$f")
	kill "-$sig" "$p" 2>/dev/null || true
	for i in $(seq "$t"); do
		kill -0 "$p" 2>/dev/null || break
		sleep 1
	done
	kill -0 "$p" 2>/dev/null && kill -KILL "$p" 2>/dev/null
	rm -f "$f"
}

cmd_down() {
	local R f
	R=$(run_dir)
	touch "$R/STOP"
	for f in "$R"/nodes/*/bee.pid; do [ -e "$f" ] && stop_pid "$f" TERM 60; done
	for f in "$R"/proxy/*.pid "$R"/chain/poll.pid "$R"/chain/roundcheck.pid "$R"/chain/headers.pid; do
		[ -e "$f" ] && stop_pid "$f" TERM 10
	done
	stop_pid "$R/chain/anvil.pid" INT 30
	echo "stopped $R"
}

cmd_status() {
	local R f
	R=$(run_dir)
	run_settings "$R"
	echo "run $R"
	for f in "$R"/chain/*.pid "$R"/proxy/*.pid "$R"/nodes/*/bee.pid; do
		[ -e "$f" ] || continue
		if alive "$f"; then echo "running $(basename "$(dirname "$f")")/$(basename "$f" .pid)"; else echo "stopped $(basename "$(dirname "$f")")/$(basename "$f" .pid)"; fi
	done
	"$PY" "$HERE/chainctl.py" head "$URL" "$(json_get "$R/run.json" round_length)" || true
}

set_proxy() { # run node json
	echo "$3" >"$1/proxy/$2.json.tmp" && mv "$1/proxy/$2.json.tmp" "$1/proxy/$2.json"
	echo "$(date -u +%FT%TZ) $2 $3" >>"$1/faults.log"
}

cmd_fault() {
	local R kind len
	R=$(run_dir)
	run_settings "$R"
	kind=${1:?fault kind}
	shift
	case $kind in
	reorg) "$PY" "$HERE/chainctl.py" reorg "$URL" "${1:?depth}" | tee -a "$R/faults.log" ;;
	snapshot) "$PY" "$HERE/chainctl.py" snapshot "$URL" | tee -a "$R/faults.log" ;;
	revert) "$PY" "$HERE/chainctl.py" revert "$URL" "${1:?snapshot id}" | tee -a "$R/faults.log" ;;
	save)
		mkdir -p "$R/chain/saved"
		"$PY" "$HERE/chainctl.py" save "$URL" "$R/chain/saved/${1:?name}.json" | tee -a "$R/faults.log"
		;;
	stepback)
		local f=$R/chain/saved/${1:?name}.json before
		[ -f "$f" ] || die "no saved state $f"
		len=$(json_get "$R/run.json" round_length)
		before=$("$PY" "$HERE/chainctl.py" head "$URL" "$len")
		stop_pid "$R/chain/anvil.pid" INT 30
		BT=$(json_get "$R/run.json" block_time)
		start_anvil "$R" "$f"
		echo "$(date -u +%FT%TZ) step back: $before -> $("$PY" "$HERE/chainctl.py" head "$URL" "$len")" | tee -a "$R/faults.log"
		;;
	lag) set_proxy "$R" "${1:?node}" "{\"mode\": \"lag\", \"lag\": ${2:?blocks}}" ;;
	nocall)
		if [ "${2:-}" = silent ]; then
			set_proxy "$R" "${1:?node}" '{"mode": "nocall-silent", "hold": 60}'
		else
			set_proxy "$R" "${1:?node}" '{"mode": "nocall-error"}'
		fi
		;;
	nologs) set_proxy "$R" "${1:?node}" '{"mode": "nologs-error"}' ;;
	logsdelay)
		# below the node's 60 s eth_getLogs timeout (pkg/postage/listener
		# filterLogsTimeout), so the answer arrives late but arrives
		case ${2:-} in '' | *[!0-9]*) die "fault logsdelay NODE SECONDS: whole seconds" ;; esac
		# M9 wants a lag of 10 blocks: this works for block times up to
		# about 4 s
		[ "$2" -lt 50 ] || die "fault logsdelay: below 50 s, the node gives up an eth_getLogs after 60 s"
		set_proxy "$R" "${1:?node}" "{\"mode\": \"logs-delay\", \"delay\": $2}"
		;;
	pass) set_proxy "$R" "${1:?node}" '{"mode": "pass"}' ;;
	blocktime) "$PY" "$HERE/chainctl.py" blocktime "$URL" "${1:?seconds}" | tee -a "$R/faults.log" ;;
	*) die "unknown fault $kind" ;;
	esac
}

cmd_wait_round() {
	local R len
	R=$(run_dir)
	run_settings "$R"
	len=$(json_get "$R/run.json" round_length)
	"$PY" "$HERE/chainctl.py" wait-block "$URL" $((${1:?round} * len))
}

# wait-block also works without a run, on LC_PORT, as it did before #923.
cmd_wait_block() {
	local R
	if R=$(run_dir 2>/dev/null) && [ -f "$R/run.json" ]; then
		run_settings "$R"
	fi
	"$PY" "$HERE/chainctl.py" wait-block "$URL" "${1:?block}"
}

# run_node_bin RUN INDEX: the binary of node INDEX: LC_BIN_N<INDEX> or
# LC_BIN when set, otherwise the one the run started it with.
run_node_bin() {
	local v=LC_BIN_N$2
	if [ -n "${!v:-${LC_BIN:-}}" ]; then
		echo "${!v:-${LC_BIN:-}}"
		return
	fi
	"$PY" -c 'import json,sys; print(json.load(open(sys.argv[1]))["node_binaries"]["n" + sys.argv[2]]["path"])' "$1/run.json" "$2"
}

cmd_node() {
	local R act node i nd flags=() f
	R=$(run_dir)
	run_settings "$R"
	act=${1:?stop or start}
	node=${2:?node}
	i=${node#n}
	nd=$R/nodes/$node
	[ -f "$nd/bee.yaml" ] || die "no node $node in $R"
	case $act in
	stop)
		stop_pid "$nd/bee.pid" TERM 60
		echo "$(date -u +%FT%TZ) $node stopped" >>"$R/faults.log"
		echo "$node stopped"
		;;
	start)
		alive "$nd/bee.pid" && die "$node is running"
		shift 2
		for f in "$@"; do
			case $f in
			--resync) flags+=(--resync) ;;
			--reset-nonce-floor) flags+=(--transaction-reset-nonce-floor) ;;
			*) die "unknown start option $f" ;;
			esac
		done
		local bin
		bin=$(run_node_bin "$R" "$i")
		[ -x "$bin" ] || die "binary for $node is not executable: $bin"
		bg "$nd/bee.pid" "$nd/bee.log" "$bin" start --config "$nd/bee.yaml" ${flags[@]+"${flags[@]}"}
		echo "$(date -u +%FT%TZ) $node started ${flags[*]-}" >>"$R/faults.log"
		wait_api "$i" 120
		api "$i" "/loggers/$(printf node/storageincentives | base64 | tr '+/' '-_')/debug" -X PUT >/dev/null || echo "$node: could not raise the storageincentives log level"
		local j under
		for j in $(span 1 "$N"); do
			[ "$j" = "$i" ] && continue
			[ -f "$R/nodes/n$j/bee.yaml" ] || continue
			under=$(api "$j" /addresses 2>/dev/null | "$PY" -c 'import json,sys; print([a for a in json.load(sys.stdin)["underlay"] if a.startswith("/ip4/127.0.0.1/")][0])' 2>/dev/null || true)
			[ -n "$under" ] && api "$i" "/connect$under" -X POST >/dev/null 2>&1 || true
		done
		echo "$node started ${flags[*]-}"
		;;
	*) die "node stop|start NODE" ;;
	esac
}

# switch-round R: every node's bee.yaml and chain profile file are
# written again with the switch at round R; a node reads them at its next
# start (`node stop` and `node start`).
cmd_switch_round() {
	local R round i
	R=$(run_dir)
	run_settings "$R"
	round=${1:-}
	case $round in '' | *[!0-9]*) die "switch-round: give a round number" ;; esac
	BT=$(json_get "$R/run.json" block_time)
	L=$(json_get "$R/run.json" round_length)
	for i in $(span 1 "$N"); do
		[ -f "$R/nodes/n$i/bee.yaml" ] || die "no node n$i in $R"
	done
	for i in $(span 1 "$N"); do
		LC_SWITCH_BLOCK='' LC_SWITCH_ROUND=$round write_config "$R" "$i" "" >/dev/null
	done
	"$PY" -c 'import json,sys; m=json.load(open(sys.argv[1])); m.pop("switch_block", None); m["switch_round"]=int(sys.argv[2]); json.dump(m, open(sys.argv[1], "w"), indent=2)' "$R/run.json" "$round"
	echo "$(date -u +%FT%TZ) switch round $round written for $N nodes; each reads it at its next start" | tee -a "$R/faults.log"
	sync_set_price "$R"
}

# sync_set_price RUN: with a priceOracle_2 in deployed.json, give it and
# its postage stamp the first oracle's price (wasp #1028), so that the new
# set does not start at price 0 or at the oracle's minimum.
sync_set_price() {
	if "$PY" -c 'import json,sys; sys.exit(0 if "priceOracle_2" in json.load(open(sys.argv[1]))["contracts"] else 1)' "$1/contracts/deployed.json"; then
		"$PY" "$HERE/chainctl.py" sync-price "$URL" "$1" | tee -a "$1/faults.log"
	fi
}

cmd_sync_price() {
	local R
	R=$(run_dir)
	run_settings "$R"
	"$PY" "$HERE/chainctl.py" sync-price "$URL" "$R" | tee -a "$R/faults.log"
}

# switch-block B: as switch-round, for a second contract set whose round
# length differs from the run's (wasp #1028): the profile switches at block
# B with from-block and round-length.
cmd_switch_block() {
	local R block i
	R=$(run_dir)
	run_settings "$R"
	block=${1:-}
	case $block in '' | *[!0-9]*) die "switch-block: give a block number" ;; esac
	BT=$(json_get "$R/run.json" block_time)
	L=$(json_get "$R/run.json" round_length)
	for i in $(span 1 "$N"); do
		[ -f "$R/nodes/n$i/bee.yaml" ] || die "no node n$i in $R"
	done
	for i in $(span 1 "$N"); do
		LC_SWITCH_ROUND='' LC_SWITCH_BLOCK=$block write_config "$R" "$i" "" >/dev/null
	done
	"$PY" -c 'import json,sys; m=json.load(open(sys.argv[1])); m.pop("switch_round", None); m["switch_block"]=int(sys.argv[2]); json.dump(m, open(sys.argv[1], "w"), indent=2)' "$R/run.json" "$block"
	echo "$(date -u +%FT%TZ) switch block $block written for $N nodes; each reads it at its next start" | tee -a "$R/faults.log"
	sync_set_price "$R"
}

cmd_pause() {
	local R
	R=$(run_dir)
	run_settings "$R"
	[ -n "${1:-}" ] || die "pause NAME: staking_1, postage_1, staking_2, postage_2 or a deployed.json name"
	"$PY" "$HERE/chainctl.py" pause "$URL" "$R" "$1" | tee -a "$R/faults.log"
}

cmd_copy_batches() {
	local R
	R=$(run_dir)
	run_settings "$R"
	"$PY" "$HERE/chainctl.py" copy-batches "$URL" "$R" "$@" | tee -a "$R/faults.log"
}

cmd_anchor() {
	local R
	R=$(run_dir)
	run_settings "$R"
	"$PY" "$HERE/chainctl.py" anchor "$URL" "$R" ${1:+"$1"} | tee -a "$R/faults.log"
}

cmd_lottery() {
	local R node i v
	R=$(run_dir)
	run_settings "$R"
	node=${1:?node}
	i=${node#n}
	case ${2:?off or on} in
	off) v=false ;;
	on) v=true ;;
	*) die "lottery NODE off|on" ;;
	esac
	api "$i" /redistributionstate -X PATCH -H "Content-Type: application/json" -d "{\"enabled\": $v}" >/dev/null || die "PATCH /redistributionstate on $node failed"
	echo "$(date -u +%FT%TZ) $node lottery $2" | tee -a "$R/faults.log"
}

cmd_report() {
	local R len
	R=$(run_dir)
	run_settings "$R"
	len=$(json_get "$R/run.json" round_length)
	if "$PY" "$HERE/chainctl.py" head "$URL" >/dev/null 2>&1; then
		"$PY" "$HERE/chainctl.py" txscan "$URL" "$R" "$len"
		"$PY" "$HERE/collect.py" report "$R"
	else
		# Say so, here and in summary.md: without the scan the summary
		# has only the transactions of an earlier txs.tsv, or none.
		echo "localchain: the chain at $URL did not answer; no chain scan, txs.tsv not updated" >&2
		"$PY" "$HERE/collect.py" report "$R" "$URL"
	fi
}

cmd_selftest() {
	LC_NODES=0 N=0
	local T
	T=$ROOT/selftest/$(date -u +%Y%m%dT%H%M%SZ)
	local fails=0 lens=${LC_SELFTEST_LENGTHS:-76 152 380}
	mismatch() { # passes only when the command reports a mismatch (exit 1)
		local rc=0
		"$@" || rc=$?
		[ "$rc" = 1 ]
	}
	check() { # description command...
		local d=$1
		shift
		if "$@"; then echo "PASS $d"; else
			echo "FAIL $d"
			fails=$((fails + 1))
		fi
	}
	port_busy "$(proxy_port 1)" && die "port $(proxy_port 1) in use (selftest proxy)"
	local len
	for len in $lens; do
		LC_RUN=$T/L$len L=$len
		export LC_RUN
		cmd_up
		# Two boundaries after the deploy; waits up to 4 rounds.
		check "L=$len: currentRound and phase split at two boundaries on both contracts" \
			"$PY" "$HERE/selftest.py" roundcheck "$LC_RUN/roundcheck.tsv" 2 "$("$PY" -c 'import sys; print(int(4 * int(sys.argv[1]) * float(sys.argv[2])) + 60)' "$len" "$BT")"
		# Sensitivity: the same check with a length the contracts were not
		# built with must fail.
		local other=$((len == 152 ? 76 : 152))
		check "L=$len: the boundary check fails when asked for L=$other" \
			mismatch "$PY" "$HERE/chainctl.py" boundary "$URL" "$LC_RUN" "$other" auto
		# From the first timed block on, after the blocks of the deploy
		check "L=$len: block rate at $BT s" "$PY" "$HERE/selftest.py" rate "$LC_RUN/headers.tsv" "$BT" "$(json_get "$LC_RUN/run.json" paused_until_block)"
		if [ "$len" = "${lens%% *}" ]; then
			# Faults, once, on the first chain.
			echo '{"mode": "pass"}' >"$LC_RUN/proxy/n1.json"
			bg "$LC_RUN/proxy/n1.pid" "$LC_RUN/proxy/n1.out" "$PY" "$HERE/rpcproxy.py" "$(proxy_port 1)" "$URL" "$LC_RUN/proxy/n1.json" "$LC_RUN/proxy/n1.log"
			sleep 1
			check "reorg of depth 3 replaces blocks at the same height" cmd_fault reorg 3
			check "save, then step back restarts anvil at the saved block" "$PY" "$HERE/selftest.py" stepback "$HERE/localchain.sh" "$URL"
			check "lagging endpoint answers head minus 10" "$PY" "$HERE/selftest.py" lag "$HERE/localchain.sh" "$URL" "http://127.0.0.1:$(proxy_port 1)"
			check "endpoint without eth_call refuses eth_call and answers heads" "$PY" "$HERE/selftest.py" nocall "$HERE/localchain.sh" "$URL" "http://127.0.0.1:$(proxy_port 1)"
			# Last on this chain: it changes the block interval.
			local nbt2=2
			[ "$BT" = 2 ] && nbt2=1
			check "fault blocktime $nbt2 changes the block interval while the chain runs" "$PY" "$HERE/selftest.py" blocktime "$HERE/localchain.sh" "$URL" "$nbt2"
		fi
		cmd_down
	done
	echo "selftest output in $T"
	[ "$fails" = 0 ] || die "$fails selftest checks failed"
	echo "selftest: all checks passed"
}

case ${1:-} in
start)
	cmd_up hold
	cmd_nodes
	;;
up) cmd_up ;;
nodes) cmd_nodes ;;
status) cmd_status ;;
fault)
	shift
	cmd_fault "$@"
	;;
wait-round) cmd_wait_round "${2:-}" ;;
wait-block) cmd_wait_block "${2:-}" ;;
node)
	shift
	cmd_node "$@"
	;;
anchor) cmd_anchor "${2:-}" ;;
lottery) cmd_lottery "${2:-}" "${3:-}" ;;
switch-round) cmd_switch_round "${2:-}" ;;
switch-block) cmd_switch_block "${2:-}" ;;
pause) cmd_pause "${2:-}" ;;
sync-price) cmd_sync_price ;;
copy-batches)
	shift
	cmd_copy_batches "$@"
	;;
report) cmd_report ;;
down) cmd_down ;;
selftest) cmd_selftest ;;
*)
	sed -n '2,89p' "$0"
	exit 2
	;;
esac
