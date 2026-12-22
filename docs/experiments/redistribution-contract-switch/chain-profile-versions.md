# Versioned contracts in the chain profile

Status: implemented in [#948](https://github.com/crtahlin/wasp/issues/948), on top of [#946](https://github.com/crtahlin/wasp/issues/946) and [#947](https://github.com/crtahlin/wasp/issues/947).

This file extends the [chain profile spec](../chain-profile/spec.md) (#901, epic [#900](https://github.com/crtahlin/wasp/issues/900)) with the versioned redistribution and staking contracts that the [contract switch spec](spec.md) (#945) decides. The merged chain profile spec is not edited; where the two differ, this file applies. Section numbers below are those of the contract switch spec unless stated otherwise.

**Terms.** A **version list** is an ordered list of entries, each a contract address, an ABI and the first round (`from-round`) in which the entry is used. For each round the node uses the last entry whose `from-round` is at most that round. **S** is the switch round, the `from-round` of the second entry.

## What replaces the `cutover` key

Section 15 of the chain profile spec left room for a key `cutover: {block, contracts}`. It is replaced by version lists per contract, keyed by round, as Bee v2.8.4 has them. A later general contract switch (#914) adds lists for other contracts with the same shape and the same validation, not a second mechanism.

The chain profile spec, section 15, also planned round tracker state per contract set. The node keeps one round tracker for all versions instead, because both Redistribution contracts derive their round from the block number with the same round length (measured on mainnet on 2026-12-17: `currentRound()` answers 327881 on both at block 49837921, which is 49837921 / 152). A version with another round length would need its own tracker; that is #914's case.

## Schema

`contracts.redistribution` and `contracts.staking` take either `address`, as before, or a `versions` list. A key that gives both is refused.

```yaml
contracts:
  redistribution:
    versions:
      - address: "0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d"
        abi: v0.9.4
        from-round: 0
      - address: "0xf33A7b949C077b5c88534180B84876E07F8A4d06"
        abi: v0.9.5
        from-round: 329983
```

Every entry needs `address`, `abi` and `from-round`. The list must pass the same check the compiled-in lists pass at start (`ValidateContractVersions`): at least one entry, the first from round 0, `from-round` strictly increasing, and no zero address after the first entry.

A file without `base` must name the redistribution and staking contracts, by `address` or by `versions`. A file with its own `versions` list does not take a single address from its `base`: that address would otherwise replace version 0 of the file's list.

`pkg/chainprofile/testdata` holds complete example files, among them a file for a local test chain with a switch and the gnosis preset with its list written out. A test loads each of them.

## ABI names

The accepted names are `v0.9.4` and `v0.9.5`. Each means one Redistribution ABI on every chain: `v0.9.4` is the ABI of mainnet v0.9.4 and of Sepolia v0.9.3-rc5, and `v0.9.5` the ABI of mainnet v0.9.5 and of Sepolia v0.9.5-rc1; the two pairs are byte-identical (spec, "What changes between the two ABIs"). For a staking entry both names give the one staking ABI, which is the same in both module versions and on both networks. Any other name is refused with the list of accepted names.

A `versions` entry's `abi` sets the ABI of that entry. The top-level `contracts.abi` sets the ABI of a one-entry list only, that is a single address on a chain with no compiled-in later version, such as a local or custom chain. On a list with later versions, compiled in or inherited from `base`, it must name version 0's ABI: a file with `base: gnosis` and `abi: v0.9.4` loads as before, and `abi: v0.9.5` there is refused with a message naming version 0's ABI. `contracts.abi` in the same file as a `versions` list is refused; an ABI inherited from `base` is ignored when the file has its own list.

## The single-address rule

A single redistribution or staking address, from the `redistribution-address` or `staking-address` setting or from `contracts.<name>.address` in a file, replaces the address of version 0 only. Later versions of the list the node would otherwise use stay. This is Bee's rule. So on mainnet and Sepolia a configuration that names the old address still switches at S with no change, and on a chain with no compiled-in later version the single address is a one-entry list from round 0. When the address replaces version 0 of a list with later versions, the node logs one info line at start.

When the single address equals the address of a later version, for example a file with `base: gnosis` that names 0xf33A7b949C077b5c88534180B84876E07F8A4d06, the rule still applies, so the node would play that contract from round 0, before the network switches to it (risk R1). The node then logs one warning at start: `redistribution-address is the address of a later version of the redistribution contract list; with it this node plays that contract before the network switches to it`, with the address, the version and its `from-round`. The start is not refused, because the rule is Bee's and an operator may want it on a test chain.

## Presets and other chains

The `gnosis` and `gnosis-eez` presets carry the mainnet lists, and `sepolia` the Sepolia lists, copied from the compiled-in configuration, so they switch at rounds 329983 and 81023. `ethereum` and `custom` carry no list: on a chain the node knows, the compiled-in lists apply, and on any other chain one entry with a zero address, which a single address fills.

A file with a `base` preset and its own `chain-id` does not inherit the preset's lists. It takes the lists of the chain it names, or its own `versions` list.

## Refusals

Each is a refusal at profile load, so it is raised after the early reveal of a restart has started, like every other profile refusal, and a reveal owed from before the restart is still sent.

Table: refusals of the versioned form

| Refusal | Why |
|---|---|
| A staking entry other than version 0 whose `from-round` is not a switch point of the redistribution list (rule V2 of the [contract set switch spec](../contract-set-switch/spec.md), #1025) | A Redistribution contract's `Stakes()` link is fixed when it is deployed, so a new staking contract can only start where a new Redistribution contract starts. The message names the nearest redistribution switch point. |
| A list shorter than the compiled-in one on chain 100 or 11155111 | The compiled-in list is the network's; a shorter list would stop at the old contract. |
| A list longer than the compiled-in one on chain 100 or 11155111 that does not start with the compiled-in list, with the same addresses and switch points (rule V3, #1025) | A longer list may add later versions, but must not drop or move a compiled-in switch. A list of the compiled-in length loads with any addresses, as before. |
| A list that fails the version-list check | The node could not select a contract for every round. |
| `address` and `versions` for one contract | It is not clear which applies. |
| `contracts.abi` next to a `versions` list, an unknown ABI name, or a top-level ABI other than version 0's on a list with later versions | Each entry names its own ABI. |

## What the versioned list costs

Table: cost of the profile's versioned redistribution list

| Change | What it costs this node | What it costs other nodes |
|---|---|---|
| a later `from-round` than the network's switch, or no later entry | the node stays on the old contract after the network switched: its commits there earn nothing, its claims there can revert with `PriceAlreadyAdjusted()`, and an owed reveal to the new contract can be missed | in a round where this node claims first on version 0 after the switch, the real winner's claim on version 1 can revert with `PriceAlreadyAdjusted()` (measured on Sepolia for #928) |
| an earlier `from-round` than the network's switch | the node moves to the new contract before the network: its commits there count in no game played, and its rewards are lost until the network switches | the real winner of a round in which this node claims first on version 1 can see its version-0 claim revert with `PriceAlreadyAdjusted()`, because both contracts share one PriceOracle that allows one price adjustment per round (the outcome is inference; its precondition is measured: version 1 holds the price updater role on the shared oracle before S, 2026-12-17) |
| a wrong address or ABI name | the start is refused by the start checks or by the ABI name check, or the node plays a contract no one else plays | nothing |

The lists are read at start; a change takes effect at the next start.

## Rollback

A file with a `versions` list, or with `abi: v0.9.5`, cannot be read by any build before #948. Before a rollback to such a build, remove those keys; before a rollback to v0.1.6-rc.1, which has no chain profile support, remove the `chain-profile` setting and the other settings it does not know (spec, section 9 and the rollback table).

## Local test chain

`scripts/localchain` uses this form for a switch run: with `LC_SECOND_REDISTRIBUTION=v0.9.5` and `LC_SWITCH_ROUND`, or the `switch-round` command, each node gets a profile file whose redistribution list switches to the second contract at the chosen round. See `docs/agent-playbooks/local-test-chain.md`.

Generated with help of AI.
