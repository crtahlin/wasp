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
# Redistribution contract, the early-live contract of wasp #1001. Only one
# file differs from the image's v0.9.4 sources: src/Redistribution.sol of
# storage-incentives v0.9.5 (commit 86242daa; the src/echidna folder, which
# only v0.9.5 has, and its hardhat changes are not used). That file is
# fetched on the host and checked against a pinned sha256, then compiled in a
# copy of /app with the image's v0.9.4 configuration and node_modules and the
# same ROUND_LENGTH edit, checked against the ABI module v0.9.5 bytecode at
# L = 152, deployed with the first deploy's staking, postage stamp and price
# oracle, and granted their roles. Its address goes to deployed.json as
# redistribution_v095.
#
# With LC_SECOND_STAKING=1, LC_SECOND_POSTAGE=1 or LC_SECOND_ROUND_LENGTH=L1
# (any of them together) it also builds a second contract set for the
# contract switch measurements (wasp #1028): a copy of the image's tree with
# the v0.9.5 Redistribution.sol (the same pinned file) and ROUND_LENGTH set
# to L1, or to the run's length without LC_SECOND_ROUND_LENGTH, in both
# Redistribution.sol and PriceOracle.sol. Its StakeRegistry and PostageStamp
# must reproduce the image's bytecode, and at 152 its PriceOracle too and
# its Redistribution the ABI module v0.9.5 code. Their artifacts go to
# OUT_DIR/set/, and chainctl.py deploy-set deploys the set from the host:
# redistribution_2 always, staking_2, postageStamp_2 and priceOracle_2 as
# needed, each added to deployed.json, with every role and link read back
# (OUT_DIR/set.txt).
#
# RPC_PORT dry compiles every build and checks their bytecode without a
# chain: the step to run before a local-chain run. The container keeps
# network access for the compiler download.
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
# LC_GAS_BURN_REVEAL, LC_GAS_BURN_CLAIM (wasp #910): reveal() and claim()
# write that many fresh storage slots each. Redistribution then does not
# reproduce the image's bytecode, which the build accepts only with them.
BURN_REVEAL=${LC_GAS_BURN_REVEAL:-}
BURN_CLAIM=${LC_GAS_BURN_CLAIM:-}
for v in "$BURN_REVEAL" "$BURN_CLAIM"; do
	case $v in *[!0-9]*)
		echo "LC_GAS_BURN_REVEAL and LC_GAS_BURN_CLAIM must be numbers" >&2
		exit 2
		;;
	esac
done
# storage-incentives v0.9.5 (wasp #1001): the archive GitHub serves for
# the commit, and its sha256 measured on 2026-12-18
SI_V095_COMMIT=86242daaab637376c5c7e543815f1f0e74ac94e5
# sha256 of src/Redistribution.sol at that commit, measured on 2026-12-18
SI_V095_SHA256=421ec47147c1a4097a927bd43b9eca237f5a483c412b6a4e28f3717ed57d41f2

case $L in '' | *[!0-9]*)
	echo "round length must be a number" >&2
	exit 2
	;;
esac
if [ "$L" -lt 32 ] || [ "$L" -gt 65535 ]; then
	echo "round length $L outside 32..65535" >&2
	exit 2
fi
# The second contract set (wasp #1028): SET_LENGTH is the round length it
# is built with, empty when no set is asked for.
SET_STAKING=${LC_SECOND_STAKING:-}
SET_POSTAGE=${LC_SECOND_POSTAGE:-}
SET_L=${LC_SECOND_ROUND_LENGTH:-}
for v in "$SET_STAKING" "$SET_POSTAGE"; do
	case $v in '' | 1) ;; *)
		echo "LC_SECOND_STAKING and LC_SECOND_POSTAGE must be 1 or unset" >&2
		exit 2
		;;
	esac
done
case $SET_L in
'') ;;
*[!0-9]*)
	echo "LC_SECOND_ROUND_LENGTH must be a number" >&2
	exit 2
	;;
*)
	if [ "$SET_L" -lt 32 ] || [ "$SET_L" -gt 65535 ] || [ "$SET_L" = "$L" ]; then
		echo "LC_SECOND_ROUND_LENGTH $SET_L: 32..65535 and not the run's $L" >&2
		exit 2
	fi
	;;
esac
SET_LENGTH=
if [ -n "$SET_STAKING$SET_POSTAGE$SET_L" ]; then
	SET_LENGTH=${SET_L:-$L}
fi
mkdir -p "$OUT" "$CACHE"
OUT=$(cd "$OUT" && pwd)

case $SECOND in
'' | v0.9.5) ;;
*)
	echo "LC_SECOND_REDISTRIBUTION $SECOND: only v0.9.5 is known" >&2
	exit 2
	;;
esac
SECOND_MOUNT=()
if [ -n "$SECOND$SET_LENGTH" ]; then
	SRC=$(dirname "$CACHE")/Redistribution-$SI_V095_COMMIT.sol
	if [ ! -f "$SRC" ]; then
		curl -sSfL -o "$SRC.part" "https://raw.githubusercontent.com/ethersphere/storage-incentives/$SI_V095_COMMIT/src/Redistribution.sol"
		mv "$SRC.part" "$SRC"
	fi
	got=$(shasum -a 256 "$SRC" 2>/dev/null || sha256sum "$SRC")
	if [ "${got%% *}" != "$SI_V095_SHA256" ]; then
		echo "storage-incentives v0.9.5 Redistribution.sol sha256 ${got%% *}, want $SI_V095_SHA256" >&2
		exit 2
	fi
	echo "second_source_commit $SI_V095_COMMIT" >"$OUT/second.txt"
	echo "second_source_sha256 $SI_V095_SHA256" >>"$OUT/second.txt"
	SECOND_MOUNT=(-v "$SRC:/si-v095/Redistribution.sol:ro")
fi

if [ "$PORT" = dry ]; then
	# no chain; the network stays for hardhat's compiler download, which
	# a cold compiler cache needs
	NET=bridge
	URL=dry
else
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
	-e "GAS_BURN_REVEAL=$BURN_REVEAL" -e "GAS_BURN_CLAIM=$BURN_CLAIM" -e "SET_LENGTH=$SET_LENGTH" \
	${SECOND_MOUNT[@]+"${SECOND_MOUNT[@]}"} \
	--entrypoint sh "$IMG" /lc/deploy-inner.sh "$L" "$URL" "$NETWORK_ID" "$SECOND"

if [ "$URL" = dry ]; then
	echo "dry build of round length $L"
	cat "$OUT/build.txt"
	exit 0
fi
grep -q '"redistribution"' "$OUT/deployed.json"
if [ -n "$SECOND" ]; then
	grep -q '"redistribution_v095"' "$OUT/deployed.json"
fi
if [ -n "$SET_LENGTH" ]; then
	# from the host, which reaches anvil on its loopback
	PYTHONDONTWRITEBYTECODE=1 "${PYTHON:-python3}" "$HERE/chainctl.py" deploy-set "http://127.0.0.1:$PORT" "$OUT" \
		"${SET_STAKING:-0}" "${SET_POSTAGE:-0}" "${SET_L:--}" "$L" >"$OUT/deploy-set.log" 2>&1 || {
		tail -20 "$OUT/deploy-set.log" >&2
		exit 2
	}
	grep -q '"redistribution_2"' "$OUT/deployed.json"
fi
echo "deployed round length $L"
cat "$OUT/build.txt"
