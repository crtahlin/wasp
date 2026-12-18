#!/usr/bin/env bash
# Builds the storage-incentive contracts with a chosen round length and
# deploys them to a running local anvil. Test tooling for the local test
# chain, see docs/agent-playbooks/local-test-chain.md.
#
# Usage: deploy.sh ROUND_LENGTH RPC_PORT OUT_DIR
#
# Everything happens inside the ethersphere/bee-localchain image, which
# carries the storage-incentives sources that match go-storage-incentives-abi
# v0.9.4. The work inside the container is in deploy-inner.sh and
# deploy-helpers.js, mounted read-only. The only source change is the value of
# ROUND_LENGTH in Redistribution.sol and PriceOracle.sol, and for a length
# above 255 the type of PriceOracle's constant (uint8 to uint16). The deploy
# configuration gets three changes, all recorded in OUT_DIR/diff.patch: the
# Swarm network ID of the StakeRegistry (0 to NETWORK_ID, default 4242), the
# RPC URL of the `localhost` network, and the accounts it signs with (the test
# accounts the image's own config lists for its `hardhat` network).
#
# anvil runs with --accounts 0, so those test accounts have no balance. The
# deploy funds each of them with anvil_setBalance first.
#
# With LC_SECOND_REDISTRIBUTION=v0.9.5 it also builds and deploys a second
# Redistribution contract from storage-incentives v0.9.5 (commit 86242daa),
# the early-live contract of wasp #1001: the source archive is fetched on the
# host and checked against a pinned sha256, compiled in its own folder with
# the same ROUND_LENGTH edit, checked against the ABI module v0.9.5 bytecode
# at L = 152, deployed with the first deploy's staking, postage stamp and
# price oracle, and granted their roles. Its address goes to deployed.json as
# redistribution_v095.
#
# Outputs in OUT_DIR: image.txt, build.txt (source commit, bytecode check),
# diff.patch, compile.log, deploy.log, deployed.json (addresses and deploy
# blocks) and deployer.txt (the deployer address). No private key leaves the
# container.
set -euo pipefail

L=${1:?round length}
PORT=${2:?rpc port}
OUT=${3:?output dir}
IMG=${LOCALCHAIN_IMAGE:-ethersphere/bee-localchain:0.9.4}
NETWORK_ID=${NETWORK_ID:-4242}
CACHE=${LOCALCHAIN_CACHE:-$HOME/.cache/wasp-localchain}/hardhat
HERE=$(cd "$(dirname "$0")" && pwd)
SECOND=${LC_SECOND_REDISTRIBUTION:-}
# storage-incentives v0.9.5 (wasp #1001): the archive GitHub serves for
# the commit, and its sha256 measured on 2026-12-18
SI_V095_COMMIT=86242daaab637376c5c7e543815f1f0e74ac94e5
SI_V095_SHA256=801418ca612b241e6baf24dddda0b4a8a636aa8e63deed9bcffb62f382d6f517

case $L in '' | *[!0-9]*)
	echo "round length must be a number" >&2
	exit 2
	;;
esac
if [ "$L" -lt 32 ] || [ "$L" -gt 65535 ]; then
	echo "round length $L outside 32..65535" >&2
	exit 2
fi
mkdir -p "$OUT" "$CACHE"
OUT=$(cd "$OUT" && pwd)

SECOND_MOUNT=()
case $SECOND in
'') ;;
v0.9.5)
	SRC=$(dirname "$CACHE")/storage-incentives-$SI_V095_COMMIT
	if [ ! -d "$SRC" ]; then
		tgz=$(dirname "$CACHE")/storage-incentives-$SI_V095_COMMIT.tar.gz
		curl -sSfL -o "$tgz" "https://codeload.github.com/ethersphere/storage-incentives/tar.gz/$SI_V095_COMMIT"
		got=$(shasum -a 256 "$tgz" 2>/dev/null || sha256sum "$tgz")
		if [ "${got%% *}" != "$SI_V095_SHA256" ]; then
			echo "storage-incentives v0.9.5 archive sha256 ${got%% *}, want $SI_V095_SHA256" >&2
			exit 2
		fi
		tar xzf "$tgz" -C "$(dirname "$CACHE")"
	fi
	echo "second_source_commit $SI_V095_COMMIT" >"$OUT/second.txt"
	echo "second_source_sha256 $SI_V095_SHA256" >>"$OUT/second.txt"
	SECOND_MOUNT=(-v "$SRC:/si-v095:ro")
	;;
*)
	echo "LC_SECOND_REDISTRIBUTION $SECOND: only v0.9.5 is known" >&2
	exit 2
	;;
esac

# Reach the host's anvil, which listens on 127.0.0.1 only. Docker Desktop
# forwards host.docker.internal to the host's loopback; on Linux the
# container shares the host network instead.
if [ "$(uname -s)" = Linux ]; then
	NET=host
	URL="http://127.0.0.1:$PORT"
else
	NET=bridge
	URL="http://host.docker.internal:$PORT"
fi

docker image inspect --format '{{index .RepoDigests 0}} {{.Id}}' "$IMG" >"$OUT/image.txt"

# A fixed name, so a caller that is stopped can remove the container
# (docker rm -f); stopping the docker client alone does not stop it.
NAME=${LOCALCHAIN_CONTAINER:-localchain-deploy-$PORT}
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run --rm --name "$NAME" --network "$NET" \
	-v "$CACHE:/root/.cache/hardhat-nodejs" \
	-v "$OUT:/out" \
	-v "$HERE/deploy-inner.sh:/lc/deploy-inner.sh:ro" \
	-v "$HERE/deploy-helpers.js:/lc/deploy-helpers.js:ro" \
	"${SECOND_MOUNT[@]}" \
	--entrypoint sh "$IMG" /lc/deploy-inner.sh "$L" "$URL" "$NETWORK_ID" "$SECOND"

grep -q '"redistribution"' "$OUT/deployed.json"
if [ -n "$SECOND" ]; then
	grep -q '"redistribution_v095"' "$OUT/deployed.json"
fi
echo "deployed round length $L"
cat "$OUT/build.txt"
