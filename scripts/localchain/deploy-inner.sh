#!/bin/sh
# Runs inside the ethersphere/bee-localchain image (busybox sh), started by
# deploy.sh. Usage: deploy-inner.sh ROUND_LENGTH RPC_URL NETWORK_ID [SECOND]
# SECOND v0.9.5 also builds and deploys the storage-incentives v0.9.5
# Redistribution mounted at /si-v095 (wasp #1001). The environment
# variable SET_LENGTH also builds the second contract set of wasp #1028
# with that round length, from the same file.
set -eu
L=$1
URL=$2
NETWORK_ID=$3
SECOND=${4:-}
H=/lc/deploy-helpers.js
cd /app

echo "source_commit $(cat .git/HEAD)" >/out/build.txt
mkdir -p /tmp/orig
cp src/Redistribution.sol src/PriceOracle.sol hardhat.config.ts helper-hardhat-config.ts /tmp/orig/
cp -R artifacts /tmp/orig-artifacts
# a clean copy of the v0.9.4 tree, with node_modules, for the second build
# and the second set's
if [ -n "$SECOND${SET_LENGTH:-}" ]; then
	mkdir -p /tmp/orig-app
	cp -R /app/. /tmp/orig-app/
fi

# edit FILE OLD NEW: replace a text that must occur exactly once.
edit() {
	n=$(grep -cF "$2" "$1" || true)
	if [ "$n" != 1 ]; then
		echo "expected one '$2' in $1, found $n" >&2
		exit 3
	fi
	sed -i "s|$2|$3|" "$1"
	if ! grep -qF "$3" "$1"; then
		echo "edit of $1 not applied" >&2
		exit 3
	fi
}

edit src/Redistribution.sol "uint256 private constant ROUND_LENGTH = 152;" "uint256 private constant ROUND_LENGTH = $L;"
if [ "$L" -gt 255 ]; then
	edit src/PriceOracle.sol "uint8 private constant ROUND_LENGTH = 152;" "uint16 private constant ROUND_LENGTH = $L;"
else
	edit src/PriceOracle.sol "uint8 private constant ROUND_LENGTH = 152;" "uint8 private constant ROUND_LENGTH = $L;"
fi
edit helper-hardhat-config.ts "localhost: { swarmNetworkId: 0," "localhost: { swarmNetworkId: $NETWORK_ID,"
# GAS_BURN_REVEAL and GAS_BURN_CLAIM (wasp #910): reveal() and claim()
# write that many fresh storage slots, so Redistribution's bytecode no
# longer reproduces the image's; the check below accepts that for this
# build only
BURN=
if [ -n "${GAS_BURN_REVEAL:-}${GAS_BURN_CLAIM:-}" ]; then
	BURN=1
	node "$H" burn-gas src/Redistribution.sol "${GAS_BURN_REVEAL:-0}" "${GAS_BURN_CLAIM:-0}" >>/out/build.txt
fi
node "$H" patch-config "$URL"

for f in Redistribution.sol PriceOracle.sol; do
	diff -u "/tmp/orig/$f" "src/$f" || true
done >/out/diff.patch
for f in hardhat.config.ts helper-hardhat-config.ts; do
	diff -u "/tmp/orig/$f" "$f" || true
done | sed -E 's/0x[0-9a-fA-F]{64}/<test key from the image>/g' >>/out/diff.patch

if ! npx hardhat compile --force >/out/compile.log 2>&1; then
	tail -20 /out/compile.log >&2
	exit 4
fi
node "$H" compare-bytecode /app/artifacts /tmp/orig-artifacts >>/out/build.txt
if [ -n "$BURN" ]; then
	# only PriceOracle is unchanged, and it must still reproduce the image
	if [ "$L" = 152 ] && grep -q '^same_bytecode_as_image_PriceOracle false$' /out/build.txt; then
		echo "unchanged sources did not reproduce the image bytecode" >&2
		exit 5
	fi
elif [ "$L" = 152 ] && grep -q ' false$' /out/build.txt; then
	echo "unchanged sources did not reproduce the image bytecode" >&2
	exit 5
fi

if [ "$URL" = dry ]; then
	DRY=1
else
	DRY=
fi
if [ -z "$DRY" ]; then
node "$H" fund "$URL" >/out/deployer.txt
rm -f /tmp/keys.json
rm -rf deployments/localhost
if ! npx hardhat deploy --network localhost >/out/deploy.log 2>&1; then
	tail -20 /out/deploy.log >&2
	exit 6
fi
node "$H" summarise localhost_deployed.json >/out/deployed.json
fi

# A second Redistribution contract at storage-incentives v0.9.5 (wasp
# #1001): a copy of /app, the image's v0.9.4 configuration and node_modules,
# with only src/Redistribution.sol replaced by v0.9.5's (mounted at
# /si-v095/Redistribution.sol), the same ROUND_LENGTH edit, and its own
# bytecode check against the ABI module v0.9.5 bin at L = 152; then deployed
# and granted its roles. RPC_URL dry stops after the builds.
if [ "$SECOND" = v0.9.5 ]; then
	W=/tmp/si-v095
	rm -rf "$W"
	mkdir -p "$W"
	cp -R /tmp/orig-app/. "$W"/
	cp /si-v095/Redistribution.sol "$W/src/Redistribution.sol"
	cp /si-v095/Redistribution.sol /tmp/orig-v095.sol
	edit "$W/src/Redistribution.sol" "uint256 private constant ROUND_LENGTH = 152;" "uint256 private constant ROUND_LENGTH = $L;"
	diff -u /tmp/orig-v095.sol "$W/src/Redistribution.sol" >>/out/diff.patch || true
	if ! (cd "$W" && npx hardhat compile --force) >/out/compile-v095.log 2>&1; then
		tail -20 /out/compile-v095.log >&2
		exit 7
	fi
	ART=$W/artifacts/src/Redistribution.sol/Redistribution.json
	cp "$ART" /out/redistribution-v095.json
	# the executable code must match the ABI module's; the metadata trailer
	# differs because the compiler input is the v0.9.4 tree's (recorded,
	# not checked)
	node "$H" compare-bin "$ART" 80c1d9bad26847f5d33cf28e188876550be23356d47ad4c7e5871de907882ea0 586ee8f87e0dd38843bd208f6f229df38c76ff0b3343d562f2567e13beb3ae56 >>/out/build.txt
	if [ "$L" = 152 ] && grep -q '^same_code_as_abi_module_Redistribution_v095 false$' /out/build.txt; then
		echo "storage-incentives v0.9.5 did not reproduce the ABI module v0.9.5 code" >&2
		exit 8
	fi
	if [ "$URL" != dry ]; then
		if ! node "$H" deploy-second "$URL" "$ART" /out/deployed.json >/out/deploy-v095.log 2>&1; then
			tail -20 /out/deploy-v095.log >&2
			exit 9
		fi
	fi
fi

# The second contract set (wasp #1028), when SET_LENGTH is set: a copy of
# the v0.9.4 tree with the v0.9.5 Redistribution.sol and ROUND_LENGTH =
# SET_LENGTH in Redistribution.sol and PriceOracle.sol. Its StakeRegistry
# and PostageStamp must reproduce the image's bytecode; at 152 its
# PriceOracle must too, and its Redistribution the ABI module v0.9.5 code.
# The artifacts go to /out/set; chainctl.py deploy-set deploys them from
# the host.
if [ -n "${SET_LENGTH:-}" ]; then
	W=/tmp/si-set
	rm -rf "$W"
	mkdir -p "$W" /out/set
	cp -R /tmp/orig-app/. "$W"/
	cp /si-v095/Redistribution.sol "$W/src/Redistribution.sol"
	cp /si-v095/Redistribution.sol /tmp/orig-set-redis.sol
	cp "$W/src/PriceOracle.sol" /tmp/orig-set-oracle.sol
	edit "$W/src/Redistribution.sol" "uint256 private constant ROUND_LENGTH = 152;" "uint256 private constant ROUND_LENGTH = $SET_LENGTH;"
	if [ "$SET_LENGTH" -gt 255 ]; then
		edit "$W/src/PriceOracle.sol" "uint8 private constant ROUND_LENGTH = 152;" "uint16 private constant ROUND_LENGTH = $SET_LENGTH;"
	else
		edit "$W/src/PriceOracle.sol" "uint8 private constant ROUND_LENGTH = 152;" "uint8 private constant ROUND_LENGTH = $SET_LENGTH;"
	fi
	{
		echo "# second contract set (wasp #1028)"
		diff -u /tmp/orig-set-redis.sol "$W/src/Redistribution.sol" || true
		diff -u /tmp/orig-set-oracle.sol "$W/src/PriceOracle.sol" || true
	} >>/out/diff.patch
	if ! (cd "$W" && npx hardhat compile --force) >/out/compile-set.log 2>&1; then
		tail -20 /out/compile-set.log >&2
		exit 10
	fi
	echo "set_round_length $SET_LENGTH" >>/out/build.txt
	node "$H" export-set "$W/artifacts" /tmp/orig-artifacts /out/set >>/out/build.txt
	node "$H" compare-bin "$W/artifacts/src/Redistribution.sol/Redistribution.json" 80c1d9bad26847f5d33cf28e188876550be23356d47ad4c7e5871de907882ea0 586ee8f87e0dd38843bd208f6f229df38c76ff0b3343d562f2567e13beb3ae56 | sed 's/^/set_/' >>/out/build.txt
	for c in StakeRegistry PostageStamp; do
		if ! grep -q "^set_same_bytecode_as_image_$c true$" /out/build.txt; then
			echo "the second set's $c did not reproduce the image bytecode" >&2
			exit 11
		fi
	done
	if [ "$SET_LENGTH" = 152 ]; then
		if ! grep -q '^set_same_bytecode_as_image_PriceOracle true$' /out/build.txt ||
			! grep -q '^set_same_code_as_abi_module_Redistribution_v095 true$' /out/build.txt; then
			echo "the second set at 152 did not reproduce the image's PriceOracle or the ABI module v0.9.5 Redistribution" >&2
			exit 11
		fi
	fi
fi
