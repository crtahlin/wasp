# Versioned redistribution contracts and the round-329983 switch

Status: spec, 2026-12-17. Nothing here is implemented.

Issue: [#945](https://github.com/crtahlin/wasp/issues/945), item A1 of the epic [#964](https://github.com/crtahlin/wasp/issues/964) (compatibility with Bee v2.8.4). This spec decides the design for [#946](https://github.com/crtahlin/wasp/issues/946) (versioned contracts in the chain configuration), [#947](https://github.com/crtahlin/wasp/issues/947) (the contract per round in the lottery code), [#948](https://github.com/crtahlin/wasp/issues/948) (versioned contracts in chain-profile presets and files) and [#949](https://github.com/crtahlin/wasp/issues/949) (the revert table for both ABI versions), and states what [#950](https://github.com/crtahlin/wasp/issues/950) (bench) measures and what [#951](https://github.com/crtahlin/wasp/issues/951) (release) must say. It builds on the [chain profile spec](../chain-profile/spec.md) (#901, epic [#900](https://github.com/crtahlin/wasp/issues/900)) and leaves room for [#914](https://github.com/crtahlin/wasp/issues/914), the general switch to a new contract set.

**How claims are labelled.** **Code** means checked in source, with the file and the version. **Measured** means read from a live chain or a run, with the date. **Calculated** means arithmetic on code or measured values. **Inference** means reasoned, not checked. Line numbers are at `origin/main` `21e6d234d` unless stated otherwise. "Bee" means upstream Bee v2.8.5; its files named here are identical to v2.8.4 (**code**: `diff -r` of `pkg/config`, `pkg/storageincentives` and `pkg/node/contractversions.go` between the two tags is empty). "The ABI module" means `github.com/ethersphere/go-storage-incentives-abi`.

**Terms used in this spec**
- **ABI**: application binary interface, the description of a contract's functions, events and errors.
- **Version list**: an ordered list of `ContractVersion{Address, ABI, FromRound}` for one contract, as Bee defines it.
- **S**: the switch round, the first round in which the second version is used. Mainnet S = 329983, Sepolia S = 81023.
- **L**: the round length in blocks that the node plays with, stated by the chain profile or learned from the contracts (chain profile spec, section 5.3). 152 on Gnosis and Sepolia.
- **Owed reveal**: a reveal the node must still send for a round it committed in (a stored commit key and no reveal).
- **rc.1**: wasp v0.1.6-rc.1, the latest pre-release (tag commit `ae3046f5f`).
- **Play check**: the `isParticipatingInUpcomingRound` call (`IsPlaying`) that tells the node whether its neighbourhood plays the next round.

## Summary

Bee v2.8.4 moves the storage lottery to a new Redistribution contract at a fixed round. wasp has one redistribution address for the life of the process, so after the switch a wasp node would keep playing on the old contract. This spec copies Bee's shape: version lists in the chain configuration, and a `ForRound(round)` selection for every lottery call, with `ForRound(round + 1)` for the play check and the sample salt. Unlike Bee, rounds map to blocks with the node's own round length `L`, not a fixed 152. Staking does not switch. No new operator setting, no new state-store key, and no wire change apart from the ABI module version line. Before round S the node sends exactly what rc.1 sends, so a rollback before S is safe. After S it is not safe for a staked node.

## Problem

### The switch

Table: the redistribution contract switch (code: Bee `pkg/config/chain.go` 19-27 and 118-146; ABI module v0.9.5 `abi_main/abi_v0.9.4.go`, `abi_main/abi_v0.9.5.go`, `abi_test/abi_v0.9.3-rc5.go`, `abi_test/abi_v0.9.5-rc1.go`)

| Network | Version 0 (from round 0) | Version 1 | S | First block of S |
|---|---|---|---|---|
| Mainnet (Gnosis Chain, chain ID 100) | 0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d, ABI v0.9.4 | 0xf33A7b949C077b5c88534180B84876E07F8A4d06, ABI v0.9.5 | 329983 | 50157416 |
| Testnet (Sepolia, chain ID 11155111) | 0x5b718E36F5Ce2F2F7e25A397040436Ce6af3e89e, ABI v0.9.3-rc5 | 0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea, ABI v0.9.5-rc1 | 81023 | 12315496 |

**Calculated:** 329983 × 152 = 50157416 and 81023 × 152 = 12315496, the blocks Bee's comments name. Round S-1 on mainnet is blocks 50157264 to 50157415: commit phase 50157264 to 50157301, reveal phase 50157302 to 50157339, claim phase 50157340 to 50157415 (phases `[0, L/4)`, `[L/4, L/2)`, `[L/2, L)` with L = 152, chain profile spec section 5.1).

**When the mainnet switch happens.** Bee's comment estimates block 50157416 at about 2027-01-05 01:13 UTC (**code**, Bee `pkg/config/chain.go` 24-27). **Measured** on 2026-12-17 on a public Gnosis endpoint: block 49837514 has timestamp 2026-12-17 15:20:55 UTC, and the last 500,000 blocks took 2,544,560 s, an average of 5.089 s per block (the last 100,000: 5.088 s). **Calculated** from that: 319902 blocks remain, which is about 2027-01-05 11:30 UTC at 5.089 s per block, and 03:39 UTC at exactly 5 s. Both estimates assume 5-second slots until block 50157416. With 5-second slots a block can come later than its slot, not earlier, so Bee's 01:13 is earlier than the chain can reach under that assumption (inference). The repository documents Gnosis's planned move to 2-second blocks (EEZ, GIP-153; [chain profile spec](../chain-profile/spec.md) line 100, and the `gnosis-eez` preset in `presets.go`). If that move activates before block 50157416, the switch comes earlier than both estimates. The block number is the fact the code uses; the time only sets the rollout calendar, so #951 re-checks the EEZ activation block against 50157416 before the rollout calendar is fixed. The Sepolia switch is past: Bee estimates 2026-12-11 11:50 UTC (**code**, Bee `pkg/config/chain.go` 19-22).

**Mainnet version 1 is deployed.** **Measured** on 2026-12-17: `eth_getCode` at the latest block returns 38,976 hex characters for 0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d and 38,412 for 0xf33A7b949C077b5c88534180B84876E07F8A4d06. The ABI module gives its deploy block as 49735535 (**code**, `abi_main/abi_v0.9.5.go` 2765).

### What changes between the two ABIs

**Code** (parsed with go-ethereum's ABI parser, ABI module v0.9.5): the Redistribution ABI v0.9.5 lacks the function `currentMinimumDepth()` and the error `OutOfDepth()` of v0.9.4. Nothing else differs: 36 against 37 functions, 32 against 33 errors, identical events. The Sepolia pair is the same: v0.9.3-rc5 is byte-identical to mainnet v0.9.4, and v0.9.5-rc1 to mainnet v0.9.5. The Staking, PostageStamp and PriceOracle ABIs are byte-identical between v0.9.4 and v0.9.5. The radius-floor spec lists `currentMinimumDepth()` as a possible future data source ([radius-floor spec](../radius-floor/spec.md) line 57); on the v0.9.5 contract it no longer exists, which that work must take into account (that spec is not edited here). wasp calls neither removed item today: `currentMinimumDepth` has no caller in `pkg`, `cmd` or `docs`, and the functions wasp calls on Redistribution (`pkg/chaincheck/selectors.go` 40-44) are in both ABIs.

### The ABI module trap

In ABI module v0.9.5, `abi.MainnetRedistributionAddress` is 0xf33A7b949C077b5c88534180B84876E07F8A4d06 and `abi.TestnetRedistributionAddress` is 0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea, the new contracts; `abi.MainnetRedistributionABI` and `abi.TestnetRedistributionABI` are the v0.9.5 ABI (**code**, v0.9.5 `abi/abi_mainnet.go` 2767, `abi/abi_testnet.go` 3014, and string comparison). wasp builds its configuration from exactly those names (`pkg/config/chain.go` 64, 71, 87, 94). A build that only bumps `go.mod` therefore sends every lottery transaction to the new contract from the moment it starts, before round S (inference from the code). Before S the new contract is not the game the network plays.

### Places in wasp that assume one contract

Table: places that assume one redistribution contract (code, `origin/main` `21e6d234d`; the #945 table's line numbers, re-checked)

| # | File:line now | #945 said | What it does |
|---|---|---|---|
| 1 | `pkg/node/node.go` 873-897 | 860-883 | `planLottery` gives one address; `redistribution.New` (886), `SetLotteryContract` (889) and `NewRoundReader` (897) take it |
| 2 | `pkg/node/node.go` 1757-1777 | 1740-1760 | `staking.New`, the overlay check and `staking.NewLegacyStakeService` take `chainCfg.StakingAddress` and `chainCfg.StakingABI` |
| 3 | `pkg/node/node.go` 2420-2431 and 2515-2550 | 2398-2535 | `revealerContractAddress` picks one contract; `planLottery` persists it in `ChainState` |
| 4 | `pkg/storageincentives/chainstate.go` 29-46 | 29-45 | `ChainState.RedistributionAddress` (33); `sameCommitValues` compares it (45) |
| 5 | `pkg/transaction/cancelreveal.go` 23-50 | 23 | `SetLotteryContract` stores one address; `IsLotteryTransaction` compares a stored transaction's target with it (38) |
| 6 | `pkg/chainprofile/profile.go` 184-185 | 184-185 | the profile overrides one redistribution and one staking address |
| 7 | `pkg/chainprofile/presets.go` 88-92 | 88-92 | presets set `ABI: ABIV094` and copy one address each |
| 8 | `pkg/chainprofile/load.go` 200-201 | 200 | any `contracts.abi` other than "v0.9.4" is refused |
| 9 | `pkg/storageincentives/redistribution/estimaterevert.go` 68 | 68 | the revert table lists `OutOfDepth()` |
| 10 | `docs/experiments/lottery-fee-pricing/replay/main.go` 563 | 563 | the replay tool binds `chaincfg.Mainnet.RedistributionABI` |

Other readers of the single-contract fields, found with a search for `RedistributionAddress|RedistributionABI|StakingAddress|StakingABI` (**code**): the start checks (`pkg/node/startchecks.go` 37-45), the agent wiring (`pkg/node/node.go` 1894-1897, which passes the one contract built at 886), the chain-profile flag tests and `pkg/chaincheck/realchain_test.go`. The lottery code that calls the one contract is in `pkg/storageincentives/agent.go` (`CurrentRound` 577, `ReserveSalt` 705 and 1027, `Claim` 761, `IsWinner` 775, `IsPlaying` 813, `Commit` 1130) and `pkg/storageincentives/revealer.go` (`Reveal` 824).

## Hypothesis

If every lottery call goes to the contract of the round it belongs to, as Bee's does, a wasp node plays round S-1 and earlier exactly as rc.1 does and round S and later on the new contract, including a reveal owed from a commit just before the switch. Copying Bee's names and shapes keeps the later full merge of Bee v2.8.4 (epic Track B, #954) mostly mechanical. Mapping rounds to blocks with the node's own `L` instead of Bee's 152 keeps the switch at the right block on a chain whose round length is not 152, such as the local test chain with 76-block rounds.

## Design

### 1. Version lists in the chain configuration (#946)

**Copied from Bee** (**code**, Bee `pkg/config/chain.go` 29-60 and 79-82): `type ContractVersion struct { Address common.Address; ABI string; FromRound uint64 }`, `ErrInvalidContractVersions`, `ValidateContractVersions` (non-empty, version 0 from round 0, `FromRound` strictly increasing, a non-zero address from version 1 on), and the `ChainConfig` fields `RedistributionVersions` and `StakingVersions`. The compiled-in values are Bee's, with the explicit per-version constants of the ABI module:

- Mainnet redistribution: `abimain.RedistributionAddressv0_9_4` with `abimain.RedistributionABIv0_9_4` from round 0; `abimain.RedistributionAddressv0_9_5` with `abimain.RedistributionABIv0_9_5` from round 329983.
- Testnet redistribution: `abitest.RedistributionAddressv0_9_3_rc5` with `abitest.RedistributionABIv0_9_3_rc5` from round 0; `abitest.RedistributionAddressv0_9_5_rc1` with `abitest.RedistributionABIv0_9_5_rc1` from round 81023.
- Staking on both networks: one entry, `abi.MainnetStakingAddress` or `abi.TestnetStakingAddress` with its ABI, from round 0. These names are safe: the staking address and ABI are the same in v0.9.4 and v0.9.5 (**code**).
- An unknown chain (`GetByChainID` default): one redistribution entry with a zero address and the v0.9.3-rc5 ABI, and one staking entry with a zero address, as in Bee (**code**, Bee `pkg/config/chain.go` 160-167). The v0.9.3-rc5 ABI is byte-identical to the v0.9.4 one wasp uses there today, so a custom chain keeps today's ABI after the bump (calculated: today's default is `abi.TestnetRedistributionABI` of v0.9.4, equal to it).

The constants `testnetRedistributionV095Round = 81023` and `mainnetRedistributionV095Round = 329983` keep Bee's names and comments, with the comment on the mainnet time corrected as in "The switch" above.

The `ChainID:` and `NetworkID:` lines and the `mustHash(` lines of `pkg/config/chain.go` stay textually unchanged, because `scripts/protocol-freeze.sh` 70-73 fingerprints them.

**The move from single fields to lists in two steps.** #946 adds the lists and keeps `RedistributionAddress`, `RedistributionABI`, `StakingAddress` and `StakingABI`, set from version 0 of each list, so every reader in the problem table is untouched and the build behaves as rc.1 on every round. #947 moves every reader to the lists and deletes the four fields, as Bee did, so the compiler finds any reader left. #946 alone is therefore safe to merge and release: it fixes the module trap and changes nothing a node sends.

`ValidateContractVersions` runs at start on the lists the node will use (compiled-in, or from the profile), and a failure refuses the start with the reason, as in Bee (**code**, Bee `pkg/node/node.go` 1325-1331 and 1436-1442). The compiled-in lists pass it, which a test asserts.

**Room for #914.** The lists are per contract and keyed by round. #914 can add lists for PostageStamp and a second staking entry with the same type and the same validation, instead of a second mechanism. The chain profile spec's section 15 key `cutover: {block, contracts}` is replaced by this shape; that is recorded in the profile text of section 9 below.

### 2. Selection per round with the node's round length (#947)

**Copied from Bee** (**code**, Bee `pkg/storageincentives/redistribution/versioned.go`): a `redistribution.Contracts` interface with `ForRound(round uint64) Contract`, a `Single(c)` form for a one-entry list, and a versioned form. One `redistribution.Contract` is built per version, each with its own address and parsed ABI, as Bee does in `pkg/node/node.go` 1443-1452.

**Not copied: the block mapping.** Bee converts `FromRound` to a block with `round * storageincentives.DefaultBlocksPerRound` (152) and selects with `Select(round * 152)` (**code**, Bee `pkg/node/contractversions.go` 34-37 and `versioned.go` 47-49). wasp selects by round directly, with a free function in `pkg/config`: `func ForRound(versions []ContractVersion, round uint64) ContractVersion` returns the last entry whose `FromRound` is at most `round`. It keeps Bee's `[]ContractVersion` type and adds no named slice type. It panics only on an empty list, which `ValidateContractVersions` rejects at start. #946 adds it with its boundary test (`TestMainnetBeforeSwitchIsRC1`, section 6); #947's `redistribution.Contracts` uses it. No block is involved, so there is nothing to map, and the selection cannot depend on a block estimate. Where wasp needs the round of a block, it already has one: `block / L` with the round tracker's `L` (stated, learned, or the startup length for a round committed before this start; `revealer.go` 388-412). The standing rule applies: wasp's learned round length stays, because Bee's fixed 152 would put the switch at the wrong block on any chain where `L` is not 152 (calculated: with L = 76, round 329983 starts at block 25078708, not 50157416).

**Which round each call uses.** The rule is Bee's: a call that belongs to round `r` goes to `ForRound(r)`; the play check and the sample's salt, which prepare the commit of round `r + 1` during round `r`'s claim phase, go to `ForRound(r + 1)` (**code**, Bee `agent.go` 326, 347, 424, 562). In wasp the round is always the round the step is for, never the round of the current head:

Table: the contract each lottery step uses, by the round in which the step runs (design; S is the switch round)

| Step | wasp code | Round passed to `ForRound` | Run in S-2 | Run in S-1 | Run in S | Run in S+1 |
|---|---|---|---|---|---|---|
| Play check (`IsPlaying`), sample salt (`ReserveSalt`, anchor 1) | `agent.go` 813, 1027 (`handleSample`, round `r` = claim phase's round) | `r + 1` | old | **new** | new | new |
| Commit-round read (`CurrentRound`) | `agent.go` 577 | commit round | old | old | new | new |
| Commit | `agent.go` 1130 | commit round | old | old | new | new |
| Reveal, including the reveal guard's resend and replacement | `revealer.go` 824; `revealguard.go` | the contract the commit went to (owed-reveal rule below); for a commit by this build, the commit round | old | old | new | new |
| Winner check, claim salt (anchor 2), claim | `agent.go` 775, 705, 761 | claimed round | old | old | new | new |
| Round-structure reads (pins, phase split) | `redistribution/roundreads.go` | round of the block read, `block / L` | old | old | new | new |
| Stake reads, overlay check, stake changes | `staking` package, `node.go` 1757-1777 | not versioned: staking list has one entry | staking | staking | staking | staking |
| Freeze read (`IsOverlayFrozen`) | `agent.go` 399, staking contract | not versioned | staking | staking | staking | staking |
| Expire batches before a claim | `postagecontract` | not versioned | postage | postage | postage | postage |

"Old" is version 0, "new" is version 1. The one place where round S-1 touches the new contract is the play check and the sample salt in S-1's claim phase: they prepare the commit of round S, which goes to the new contract, so the neighbourhood selection and the anchor must be the new contract's (**code**, Bee `agent.go` 421-424 says the same). A sample taken with the old contract's anchor would be committed to the new contract with a reserve sample that disagrees with the neighbours' (inference), which is a stake risk (R7 below).

**A sample that runs into the next round** keeps its round. `handleSample` reads the round once at its start (`agent.go` 289-291) and the commit it triggers later uses `SampleData(round - 1)` (`agent.go` 451), so a sample started in S-1's claim phase uses `ForRound(S)` even when it ends in S's commit phase.

**Owed reveal.** A reveal goes to the contract its commit went to, never to one chosen from the head; for a commit made by this build that is the contract of the commit round (the full rule follows below). A commit in round `r` can only be revealed in `r`'s reveal phase (blocks `r·L + L/4` to `r·L + L/2 - 1`; the contract rejects it outside that phase, chain profile spec section 5.1). So a reveal "owed across the switch" is a reveal of round S-1 sent late within S-1's reveal phase, for example by the early reveal after a restart inside that phase. It goes to the old contract. If the node is started only in round S, the reveal of S-1 is already missed, whatever the code does: no build can send it in time (inference from the phase rule). This corrects #950 condition 3 (see "Corrections").

**A sample that crosses builds.** The sample for round S is taken in S-1's claim phase and persisted with its anchor (`SampleData.Anchor1`, saved by `SetSampleData`, `redistributionstate.go` 297-307; the same field at v0.1.6-rc.1). `handleCommit` (`agent.go` 428) commits `SampleData(round - 1)` (451) in the commit phase, triggered by the phase loop (264-269) after the claim phase published the sample (280-283). So if an older build took the sample with version 0's anchor and the node is upgraded during S's commit phase before that commit is sent, this build would commit a version-0-anchored sample to version 1. The reverse happens on a rollback inside S-1's claim phase: rc.1 commits a sample anchored to version 1 to version 0 in S. A wrong-anchor sample disagrees with the neighbourhood's, which risks a freeze (inference, R16). So before committing in round `r`, the agent compares `SampleData(r - 1).Anchor1` with the current anchor (`ReserveSalt`) of `ForRound(r)`. If they differ, it drops the sample and does not commit that round, with one warning. That costs one round, which is better than a freeze. A rollback performed by rc.1 cannot get this protection; the #951 runbook covers it: do not upgrade or roll back between the start of round S-1's claim phase and the end of round S's commit phase, nor during a reveal phase after S.

**The owed-reveal rule: reveal to the contract the commit went to.** For a commit this build makes, that is `ForRound(r)`. But a commit can also come from another build: a node still on rc.1 or older after round S commits to version 0, the only contract older builds know, and writes no `redistribution_chain` record. If it is upgraded during that round's reveal phase, `ForRound(r)` would name version 1 while the commit sits on version 0, and the reveal would be missed. The same happens on the roll-forward after the R10 rollback: the record still holds version 1, written before the rollback, while rc.1 committed the owed round to version 0. So the revealer does not take the contract from the round alone. For an owed round `r` it uses, in this order:

1. The target (`To`) of the stored transaction of the round's newest commit, `CommitTx(r)` in `redistribution_state`, when that transaction is in the transaction store and its target is a listed version. **Code:** rc.1 stores `CommitTx` per round (`redistributionstate.go` 73-81 at v0.1.6-rc.1) and every build stores the signed transaction with its `To` before the broadcast (`transaction.go` 510, `StoredTransaction.To` 167); no code deletes a stored transaction (search for `storedTransactionKey`). This is exact for every commit made by rc.1 or later, including the late-upgrade and roll-forward cases. When the stored target is known but is not a listed version (for example an address an older configuration overrode), the reveal still goes to that stored target, with version 0's ABI: the reveal must go where the commit went, and the reveal call is encoded the same way in both ABIs.
2. Version 0, when the round has a commit key and no `CommitTx`. **Code:** v0.1.5 and v0.1.4 have no `CommitTx` field, so such a commit was made by a build before rc.1, which knows only version 0 (its compiled-in v0.9.4 address, or a `redistribution-address` override, which under the single-address rule is also version 0).
3. The persisted `redistribution_chain` address, when the commit hash is set but its stored transaction cannot be read, and a record exists. Otherwise version 0.

An upgrade in round S's commit phase, after an older build's commit to version 0 was already mined, sends no second commit: `beginCommit` refuses a commit when the round already has a commit key (`revealer.go` 482-484, `errAlreadyCommitted`), and the owed-reveal rule then reveals that round to version 0, the commit's own target. This one rule serves the normal start and the refused start; the refused start differs only in which list it reads (the network-ID profile's, see below).

**What the plan holds at start (#947).** Once the single field is gone, `lotteryPlan.contract` is replaced by `lotteryPlan.contracts`, the version list the node plays with (on a refused start, the network-ID profile's list), and by `lotteryPlan.revealContract`, the fallback address of step 3 of the owed-reveal rule: the persisted `RedistributionAddress` when a record exists, otherwise version 0 of that list. `plan.persist.RedistributionAddress` is seeded at start from the persisted record when one exists. Without a record it is set from `ForRound` of the round of the first real head the revealer observes (`ObserveHead`), with the startup length (persisted, or 152) while `L` is still being learned. The revealer's `recordChain(round)` sets it to `ForRound(round)`'s address before each commit's write. A zero address is never stored (`LoadChainState` refuses one, `chainstate.go` 67).

Seeding from the record keeps today's behaviour of `ConfirmChain` (`revealer.go` 290-313): after a restart whose stored record matches the node's length, chain and contract, a confirming check persists a new `ConfirmedAtBlock` before any commit of the run (code: it compares with the stored record and writes when the values match). Without a record, `ConfirmChain` writes nothing (code: `LoadChainState` not ok returns at 297-301), so the seed from the head only prepares the comparison for the first commit. Test `TestConfirmChainAfterRestartKeepsRecord`: a stored record with version 0's address and an earlier confirmation block; after a restart, `ConfirmChain(later block)` before any commit writes the later block with the same address. Mutation: seed a zero address (nothing is written).

**Refused start.** On a refused start (chain profile spec section 12) the early reveal uses the owed-reveal rule above with the network-ID profile's list. In step 3 it uses the persisted address, the contract of the newest commit made by this build (section 4), which is what today's `revealerContractAddress` (`node.go` 2420-2431) does with the single address. The ABI for a persisted address is the ABI of the listed version with that address, or version 0's ABI when no version has it. Reveal is encoded the same way in both ABIs (code, ABI comparison above), so the choice only affects how a revert is decoded.

**Round-structure reads.** `NewRoundReader` takes the version list and a function that gives the round of a block: `block / L` with the tracker's `L` when known, otherwise the startup length (persisted, or 152; `startupRoundLength`, `node.go` 2437-2442). A pin at the boundary of round S reads `currentRound()` at block `S·L - 1` from the old contract and at `S·L` from the new one. That is consistent only if both contracts derive the round from the block number alone (inference: the round reads in wasp, the chain profile spec section 5.2 and Bee's fixed mapping all rest on it). #950 Part 3 measures whether the old contract's `currentRound()` still advances after its switch. While `auto` is still learning `L` on a chain with two versions, the startup length decides which contract is read; on a chain that switches before the length is learned, a read of the wrong version would give a round that disagrees, which the tracker treats as a disagreement (chain profile spec section 5.4), and the node does not commit or claim (inference). A reveal owed in that window is still sent: the revealer takes only the round length from the tracker (`UseRoundTracker`, `revealer.go` 323-330) and never asks `MayPlay` or `Stopped` (code: no such call in `revealer.go` or `revealguard.go`), a stop does not clear a known length (code: `roundtracker.go` 451 and 767 set only `stopped`), and the reveal's contract comes from the owed-reveal rule, not from the round reader. Test `TestRoundReadsNearSwitch` (risk R15). `OracleContract()`, when `contracts.storage-price-oracle` is not set, is read from the version of the round of the block passed to the read (`OracleRoundAt(ctx, block, ...)`), the same rule as for `RoundAt` and `PhaseAt`; this is correct also for a read of a past round. Both Sepolia contracts hold the price-updater role on the same PriceOracle (**measured** for #928, stated on the epic on 2026-12-17). The two mainnet contracts name the same PriceOracle: **measured** on 2026-12-17 with `eth_call` on a public Gnosis endpoint at block 49837921, `OracleContract()` answers 0x47EeF336e7fE5bED98499A4696bce8f28c1B0a8b on both, `PostageContract()` answers 0x45a1502382541Cd610CC9068e88727426b696293 on both, and `currentRound()` answers 327881 on both, which equals 49837921 / 152 (calculated). That also supports, for the present, the assumption above that both contracts derive the round from the block, and start check 3 compares `OracleContract()` of each listed version (section 7). Today `roundReader` caches the oracle address after its first read (`roundreads.go` 66-82, 146-150). The cache becomes per version: one cached address for each listed Redistribution address, filled from that version's `OracleContract()`, so a reader that read the old contract's oracle before S reads the new contract's own answer after S. A configured `contracts.storage-price-oracle` still wins for every version. Test `TestRoundReaderOraclePerVersion`: two versions whose `OracleContract()` answer different addresses; `OracleRoundAt` at a block of round S-1 calls the first oracle and at a block of round S the second, whatever the head is. Mutation: one cache shared by all versions (the second call goes to the first oracle).

**Interfaces.** The agent, the revealer and the reveal guard take a `redistribution.Contracts` instead of a `redistribution.Contract`. `redistribution.New` keeps its signature, including the swarm-address argument, and is called once per version. `phasetx.go` has no contract of its own: it runs the send loop with the function the caller passes (**code**, no `contract.` call in `phasetx.go`), so it changes only through its callers.

### 3. Watchdog and cancellation (#947)

`transaction.Service.SetLotteryContract(address)` becomes `SetLotteryContracts(addresses ...common.Address)`, called with every address in the redistribution list. `IsLotteryTransaction` returns true for a stored transaction whose target is any of them, as well as in today's other cases. The mock in `pkg/transaction/mock` and the replay tool's call (`replay/main.go` 614) follow.

How much this matters, carried as a correction: #945 and #947 say a commit to the new contract "could be treated as a non-lottery transaction and cancelled". **Code:** `IsLotteryTransaction` (`cancelreveal.go` 33-50) also returns true for a transaction marked `SelfReplacing` and for one whose description starts with "commit transaction", "reveal transaction" or "claim win transaction", and this build sets both on every commit, reveal and claim (`redistribution.go` 154, 178, 202, 223). Its only caller is the reveal guard (`revealguard.go` 119). So a lottery transaction this build sends is protected whatever its target. rc.1 already sets the three descriptions and `SelfReplacing` (code: `redistribution.go` 154, 178, 202 and 223 at v0.1.6-rc.1), and v0.1.5 and v0.1.4 set the descriptions (code). So the address check matters only for a transaction stored by a build older than those, or one stored without its description. Every listed address is still recognised: it costs nothing and keeps the protection independent of descriptions.

### 4. Persisted chain state (#947)

**No new key and no new field.** The state-store key `redistribution_chain` keeps its four JSON fields `roundLength`, `confirmedAtBlock`, `chainId` and `redistributionAddress` (`chainstate.go` 20, 29-34). What changes is what `redistributionAddress` holds: the address of `ForRound(r)` for the round `r` being committed, set by the revealer before each commit, instead of one address fixed at start. `recordChain` (`revealer.go` 445-470) takes the round; `sameCommitValues` then compares the contract of that round with the stored one, and the first commit in round S makes one synced write with the new address. `ConfirmChain` (`revealer.go` 290-313) is unchanged: it compares with the state of the last commit.

Why the newest commit's address is enough: the state is written before every commit whose values differ from the stored ones, so the stored address is always the contract of the newest commit (code, `recordChain`). The owed round is the newest round with a commit key and no reveal (`OwedRound`, `redistributionstate.go`). For a commit made by this build these are the same commit, so the record names the contract the owed reveal must go to. The owed-reveal rule (section 2) still asks the commit's own stored transaction first and uses the record only as its step-3 fallback, because a commit made by an older build after a rollback writes no record. Everything else the node needs, such as which contract the next round uses, is recomputed from the version list.

**What each build reads.**

Table: who reads which lottery state key (code: `git grep` at tag v0.1.6-rc.1 and at `21e6d234d`)

| Key | Written by this design | Read by this design | rc.1 |
|---|---|---|---|
| `redistribution_state` (status and per-round data with commit keys) | as today, format unchanged | as today | reads and writes it; its format is the same at rc.1 and at `21e6d234d` |
| `redistribution_chain` | as today, with the address of the committed round | as today | does not exist in rc.1; rc.1 never reads it (introduced by #902, after rc.1) |
| `redistribution_highest_head` | unchanged | unchanged | does not exist in rc.1 |

**Rollback to rc.1 before round S.** rc.1 reads only `redistribution_state`, which this change does not touch. Its owed reveal and every commit go to its compiled-in 0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d, which is version 0, the contract the newer build also used before S. So rc.1 continues the same game with the same state: safe (calculated from the table). Rolling forward again, the newer build finds `redistribution_chain` as it left it, still holding version 0's address. A roll-forward after a rollback past S is covered by the owed-reveal rule (section 2): the reveal follows the commit's own target, not the record.

**Rollback to rc.1 after a commit in round S or later.** rc.1 plays on the old contract. A reveal owed for a commit in round S goes to the old contract, where there is no such commit, so the reveal on the new contract is missed (inference). That is the stake risk R10 below. It is why rollback after S is unsafe for a staked node.

**Why this meets the goal behind "new keys are added".** The issue asked for new keys so that the old keys stay readable by rc.1 after a rollback before the switch. The goal is rollback safety. With no new key and no format change, there is nothing for an older build to misread: before S the bytes of every key this change touches are the same as the build without this change writes, and rc.1 does not read the one key whose meaning widens. A new key would add state that every later build must keep writing, for no reader that needs it.

### 5. Staking (#946, #947)

Bee's staking list has one entry on each network (**code**, Bee `pkg/config/chain.go` 117, 142), and the staking ABI is the same in v0.9.4 and v0.9.5. So staking does not switch now. `staking.New`, the overlay check (`chaincheck.NewOverlayCheck`) and `staking.NewLegacyStakeService` take address and ABI from version 0 of `StakingVersions` (`node.go` 1757-1777). A staking list with more than one entry, which only a profile file could give, refuses the start with the message "contracts.staking: more than one version is not supported by this build (#914)". The freeze read and the stake reads therefore use the one staking contract in every round. The new Redistribution contract is linked to that same staking contract: **measured** on 2026-12-17 with `eth_call` on a public Gnosis endpoint at block 49837921, `Stakes()` answers 0xda2a16EE889E7F04980A8d597b48c8D51B9518F4, the compiled-in staking address, on both mainnet contracts. That it freezes stake through it is inference from that link; start check 3 keeps reading it (section 7).

### 6. The module bump and the guard against reading the trap constants (#946)

go-storage-incentives-abi goes from v0.9.4 to v0.9.5 in `go.mod`. In `.github/protocol-freeze.lock` two lines change: line 2, the surface line, becomes `go.mod github.com/ethersphere/go-storage-incentives-abi v0.9.5`, and line 1, the sha256 of the whole surface, changes with it. No other surface line changes (protocol impact below).

No code in the module may read `abi.MainnetRedistributionAddress`, `abi.TestnetRedistributionAddress`, `abi.MainnetRedistributionABI`, `abi.TestnetRedistributionABI`, `abi.MainnetRedistributionBlockNumber` or `abi.TestnetRedistributionBlockNumber`. Their meaning moved with the module version once already, and the version lists name each contract explicitly.

Two tests enforce it. The search for these names finds one reader outside `pkg/config/chain.go`: `pkg/chaincheck/start_test.go` 33 binds `sio.MainnetRedistributionABI` for its selector checks (code). #946 changes it to `config.Mainnet.RedistributionVersions[0].ABI`, the v0.9.4 ABI the test meant, instead of allowlisting it; the guard then has no exceptions.
- **`TestNoUnversionedRedistributionConstants`** in `pkg/config`: parses every `.go` file of the repository (skipping `.git` and the test's own file) with `go/parser`, resolves the import path of each file's `go-storage-incentives-abi/abi` import, whatever its local name, and fails on any selector of that import whose name starts with `MainnetRedistribution` or `TestnetRedistribution`. Mutation: set version 0 of the mainnet list from `abi.MainnetRedistributionAddress`; the test fails and names the file and line.
- **`TestMainnetBeforeSwitchIsRC1`** in `pkg/config`: for rounds 0, 1, 329981 and 329982, `ForRound` on the mainnet list gives 0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d and an ABI that has the error `OutOfDepth()` (the v0.9.4 ABI); for 329983, 329984 and 2^32, 0xf33A7b949C077b5c88534180B84876E07F8A4d06 and an ABI without it. The same at 81022 and 81023 on testnet with the two testnet addresses. The addresses in the test are literals, not module constants. Mutations: the version 0 address from `abi.MainnetRedistributionAddress` (fails at 329982); `FromRound` 329982 or 329984 (fails at the edge); the comparison `<=` changed to `<` in `ForRound` (fails at 329983).

### 7. Start checks (#947)

The start checks (`startchecks.go` 32-59; chain profile spec section 12, checks 2, 3, 9 and 12) look at one Redistribution address today. With a list, `runStartChecks` reads the head once before it calls `chaincheck.Start`, to choose the active version: the version for the round of that head (`head / L`, with the startup length while `L` is not known). It passes that head into `chaincheck.Start` (new `StartOptions.Head`), which today reads it itself (`start.go` 152), so the head is read once. That version is checked exactly as today, and a disagreement refuses the start as today. Every other listed version is checked too, but a disagreement there is logged at error level and counted, and never refuses the start. That way a problem with the next contract is visible before the switch without making a node that works today refuse to start (seamless criterion 1). A single pinned `contracts.bytecode-hashes.redistribution` applies to version 0 only, the same rule as the single address (section 9). A later version is checked against its own compiled-in hash where one exists (none does today: no preset or compiled-in list sets one, code: `presets.go` sets only `ChequebookBytecodeHashes`, line 95), and otherwise only by the warn-only checks. If the head read fails, version 0 is the version that can refuse, as today, and the other versions are checked in the warn-only mode below.

**The `pkg/chaincheck` change.** `chaincheck.Start` today takes one `Addresses.Redistribution` and one `ABIs.Redistribution`, and every disagreement goes through `refusef` and refuses the start (`pkg/chaincheck/start.go` 34-45, 127-131, 143-175). #947 adds `StartOptions.OtherRedistribution []ContractRef`, with `type ContractRef struct { Address common.Address; ABI abi.ABI }`, for the listed versions other than the one of the start head's round. Each runs the code, selector and link checks (`run.contract`, `run.links`) in a warn-only mode: a disagreement is logged at error level with the version's address and counted in `Failures`, but is not added to the refusals and does not change the outcome of checks 2 and 3 for the active version. `Result` gains `Warnings []string` so the start report (`startchecks.go` 71-110) lists them. `runStartChecks` (`startchecks.go` 32-59) fills both fields from the list. Test `TestStartChecksOtherVersionWarnsOnly` (`pkg/chaincheck`): an active version that passes and another version without code; the start is not refused and one warning names that address. Mutation: route the other version through `refusef`.

**A pinned bytecode hash after the switch.** A profile that pins `contracts.bytecode-hashes.redistribution` to the old contract's code hash keeps starting after round S: the pin applies to version 0 only, and version 1, whose code differs (measured: 38,976 against 38,412 hex characters of code on 2026-12-17), is checked separately in warn-only mode. Without this rule the pin would refuse every start from round S on, which seamless criterion 2 forbids. Test `TestPinnedHashAppliesToVersionZero` (`pkg/node` with `pkg/chaincheck`): a profile with the old contract's hash pinned and a start head in round S starts; version 1 is checked and reported separately. Mutation: apply the pinned hash to the active version (the start is refused).

### 8. The revert table (#949)

The revert table (`estimaterevert.go` 55-101) classifies by error signature and selector, computed from the signature string, not from a bound ABI (**code**, `revertSelectors` 108-117). It covers the union of both ABIs: `OutOfDepth()` stays with class `RevertRetry` and a comment that only v0.9.4 has it. A reveal sent to the old contract during S-1 is classified exactly as in rc.1. The coverage test (`redistribution/estimaterevert_test.go` 53-66) runs once per distinct ABI in the compiled-in lists (v0.9.4, v0.9.3-rc5, v0.9.5, v0.9.5-rc1), each with its own expected error set: 33 errors for v0.9.4 and v0.9.3-rc5, 32 for v0.9.5 and v0.9.5-rc1. Today's test compares the error count of one ABI with the size of one expected map (code, 53-56); with the table holding the union (33 entries), the comparison must be per ABI against that ABI's expected set, never against the table's size. A second test lists table entries that no compiled-in ABI has, so an entry left behind when an old version leaves the lists is noticed. A third test compares every class with a literal copy of the v0.1.6-rc.1 table, so no class changes. The ABI that `redistribution_test.go` 31 and `phasetx_test.go` 46 bind moves from `chaincfg.Testnet.RedistributionABI` to version 0 of the testnet list.

`UnwrapABIError` decodes reverts with the ABI of the contract the call went to (`redistribution.go` 277), which is now the version's own ABI. Its scope is unchanged: the `PriceAlreadyAdjusted()` revert of the PriceOracle (#928) is still not decoded; #928 owns that.

### 9. Chain profile: presets, files and the single-address rule (#948)

**Presets.** `fromChainConfig` (`presets.go` 77-127) copies the two version lists into the profile instead of one address each. So `gnosis` and `gnosis-eez` switch at 329983 and `sepolia` at 81023, from the same lists as the compiled-in configuration. `ethereum` and `custom` carry the unknown-chain lists of section 1.

**ABI names.** The accepted names become `v0.9.4` and `v0.9.5` (`profile.go` 40-41, `load.go` 200-201). Each name means the same Redistribution ABI on every chain: `v0.9.4` is the ABI shared by mainnet v0.9.4 and Sepolia v0.9.3-rc5, and `v0.9.5` the one shared by mainnet v0.9.5 and Sepolia v0.9.5-rc1 (code: byte-identical, section "What changes between the two ABIs"). Any other name is refused at start with the list of accepted names. The top-level `contracts.abi` applies only to a one-entry list, that is, a single-address form on a chain with no compiled-in later version (a local or custom chain). It never changes the ABIs of a list with later versions, whether compiled in or inherited from a `base`: there it must equal version 0's ABI, so a file with `base: gnosis` and `abi: v0.9.4` loads as today, and a different value is refused with a message naming version 0's ABI. A `contracts.abi` written in the same file as a `versions` list is refused (an ABI inherited from `base` is not); each entry names its own ABI.

**The versioned form in a profile file.** `contracts.redistribution` and `contracts.staking` accept, next to today's `address`, a `versions` list. Each entry has `address`, `abi` and `from-round`, all required. A key may give `address` or `versions`, not both. The list must pass `ValidateContractVersions`, or the start is refused with its reason. A file without `base` must name the redistribution and staking contracts (`missingRequired`, `pkg/chainprofile/file.go` 383-388, today requires `contracts.redistribution.address` and `contracts.staking.address`); a `versions` list satisfies that requirement in place of `address`, and the error for a file with neither names both forms. A no-base file with a `versions` list is exactly what a local test chain with a switch needs (#950 Part 2). A file with `versions` cannot be read by rc.1, or by any build before #948 (inference from `load.go`, which knows no such key); the release notes say so (#951).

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

**The single-address rule.** A single redistribution or staking address, from the `redistribution-address` or `staking-address` flag (`cmd/bee/cmd/cmd.go` 497-498) or from `contracts.<name>.address` in a profile file, replaces the address of version 0 only. Later versions of the list the node would otherwise use stay. This is Bee's rule (**code**, Bee `pkg/node/contractversions.go` 15-32, `applyAddressOverride`). On mainnet and Sepolia a node that names the old address in `bee.yaml` or in a profile file therefore still switches at S, with no change to its configuration. On a chain with no compiled-in later version (a local or custom chain) the list has one entry, so the single address is a one-entry list from round 0. When the override replaces version 0 of a list that has later versions, the node logs one info line at start, for example:

`redistribution-address replaces version 0 of the redistribution contract list; later versions stay old=0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d new=0x... later="0xf33A7b949C077b5c88534180B84876E07F8A4d06 from round 329983"`

When a single-address override equals the address of a later version of the list, for example a file with `base: gnosis` that names 0xf33A7b949C077b5c88534180B84876E07F8A4d06, the node would play that contract from round 0, before S. The rule stays (version 0 is replaced), but the node logs a warning at start: "redistribution-address is the address of version 1, which starts at round 329983; with it this node plays that contract before the network switches to it". Test `TestOverrideEqualToLaterVersionWarns` (`pkg/chainprofile`): the override with version 1's address logs the warning once; the old address and an unrelated address log none. Mutation: compare the override only with version 0. Risk R1 lists this case.

This corrects the #948 issue text, which says a single address is "read as a list with one entry from round 0". That holds only on a chain with no compiled-in later versions. On mainnet and Sepolia the #948 test becomes "a single address replaces version 0, and the switch round and version 1 are unchanged". The issue text is not edited; a comment on #948 records the correction.

Reasons for the rule: seamless criterion 2 says existing `bee.yaml` and profile files work unchanged, and a one-entry reading would make a configuration that names the old address stop at the old contract after S without a word. The standing rule takes Bee's behaviour unless wasp's is better, and Bee does exactly this.

**Where the chain-profile spec text goes.** The merged chain profile spec is not edited. Its section 15 ("Room left for a contract cutover") and section 3 (schema) need the versioned contracts. That text goes in a new file in this folder, `docs/experiments/redistribution-contract-switch/chain-profile-versions.md`, written in #948's pull request. It holds the schema above, the single-address rule, the preset lists and the cost table of the Configuration section, and states that the `cutover` key of section 15 is replaced by version lists. #948 posts a new comment on #900 and on #917 that links this spec and that file. Earlier comments and the merged spec are not changed.

### 10. The replay tool (#946)

`replay/main.go` 563 binds `chaincfg.Mainnet.RedistributionABI`, a field #947 removes. The replay binds, per job, the ABI of `ForRound(j.round)` of the mainnet list, so it encodes calls with the ABI of the round it replays, and calls `SetLotteryContracts` with its fake address (614). The two steps land in different issues: #946 changes only the ABI binding (to the ABI of `config.ForRound` of the mainnet list for `j.round`); #947 changes the `SetLotteryContract` call at 614 to `SetLotteryContracts`, together with the interface. Its node-side half, `pkg/storageincentives/replay_export.go`, has `NewReplayAgent(contract redistribution.Contract, ...)` (32); it follows the interface change of #947 and takes a `redistribution.Contracts`, which the replay builds per job from its one fake address with `redistribution.Single`. Both files carry `//go:build replay` (code), so `make build` does not compile them and no CI workflow builds with that tag (code: no `replay` tag in `Makefile` or `.github/workflows`). The pull requests of #946 and #947 therefore run `go build -tags replay ./pkg/storageincentives/ ./docs/experiments/lottery-fee-pricing/replay/` and `go vet -tags replay` on the same packages, and say so.

### 11. Not changed

- The lottery fee logic, the reveal guard's timing, the watchdog's rules, the round tracker and the learned round length (standing rule).
- The PostageStamp contract, the storage PriceOracle and the swap contracts.
- The phase layout and every block count of the chain profile spec section 5.1.
- The commit, reveal and claim encoding: the functions are the same in both ABIs.

## Changes and tests per row of the #945 table

Each test has a mutation that removes the behaviour; the experiment lifecycle's "Mutation checks" apply (the mutation must compile and must be shown applied). S below is a test switch round; tests use both the real mainnet values and a small list with `L` = 76 so that `L` is not 152.

Table: change, test and mutation for each row of the #945 table

| # | Change | Issue | Test | Mutation the test catches |
|---|---|---|---|---|
| 1 | `node.go` 873-897: build one contract per version and a `redistribution.Contracts`; pass it to the revealer and the agent (1894-1897); `SetLotteryContracts` with every address; `NewRoundReader` with the list | #947 | `TestLotteryWiringUsesEveryVersion` (`pkg/node`): with a recording transaction mock, the mainnet wiring gives `ForRound(329982)` the old address and `ForRound(329983)` the new, and `SetLotteryContracts` receives both | build only version 0; pass only `ForRound(current round)` to `SetLotteryContracts` |
| 2 | `node.go` 1757-1777: staking from version 0 of `StakingVersions`; a list of more than one entry refuses the start | #946, #947 | `TestStakingVersionZero`: mainnet staking address and ABI equal rc.1's literals; a two-entry staking list refuses the start with the #914 message | read version 1 when present; drop the length check |
| 3 | `node.go` 2420-2550: `planLottery` carries the list (`lotteryPlan.contracts`) and the step-3 fallback (`lotteryPlan.revealContract`); the owed reveal, on a normal and on a refused start alike, follows the owed-reveal rule of section 2: the `CommitTx` target if it is a listed version, else version 0 when there is a commit key and no `CommitTx`, else the record, else version 0 | #947 | extend the table test in `pkg/node/chainprofile_test.go` (around 230-370) and the revealer tests: an owed round whose `CommitTx` went to version 0, with a record holding version 1, reveals to version 0 on a normal and on a refused start; the same round with the stored transaction unreadable reveals to the record's version 1; a round with a commit key and no `CommitTx` reveals to version 0 | prefer the record over the `CommitTx` target; skip the commit-key-without-`CommitTx` step; choose by `ForRound(owedRound)` or by the head's round |
| 4 | `chainstate.go`, `revealer.go` 445-470: no format change; `recordChain(round)` stores `ForRound(round)`'s address | #947 | `TestChainStateAcrossSwitch`: commits in S-2 and S-1 leave the stored JSON byte-identical to a golden value with the old address; the first commit in S writes the new address once; a second commit in S writes nothing | store `ForRound(round + 1)`; store version 0 always |
| 5 | `cancelreveal.go` 23-50: `SetLotteryContracts(...)`; `IsLotteryTransaction` matches any listed address | #947 | `TestIsLotteryTransactionEveryContract`: a stored transaction without description and without `SelfReplacing` (as an older build stores it) to either address is a lottery transaction; to a third address it is not | keep only the first address |
| 6 | `profile.go` 184-185: `ChainConfig` starts from the profile's lists; a single address replaces version 0 and logs the line of section 9 | #948 | `TestSingleAddressReplacesVersionZero`: the flag with the old address on chain 100 gives `ForRound(329983)` = new; on a custom chain, a one-entry list; the log line is written once | treat a single address as a one-entry list |
| 7 | `presets.go` 77-127: presets copy the lists | #948 | `TestPresetSwitchRounds`: `gnosis` old at 329982 and new at 329983; `gnosis-eez` the same; `sepolia` at 81022 and 81023 | copy version 0 only |
| 8 | `load.go` 200-201, `file.go`: accept `v0.9.5`, the `versions` form, `ValidateContractVersions` | #948 | load every profile file under `docs/` and `testdata/` without error; `abi: v0.9.5` loads; a file without `base` that gives `contracts.redistribution.versions` and no `address` loads, and one with neither is refused naming both forms; an unknown ABI is refused with the accepted names; a list with `from-round` not increasing is refused with the reason | drop `v0.9.5` from the accepted names; skip validation; leave `missingRequired` asking for `address` only |
| 9 | `estimaterevert.go` 68: keep `OutOfDepth()`, comment it; coverage per ABI | #949 | coverage test per ABI; stale-entry test; comparison with the rc.1 table | remove the `OutOfDepth()` row (fails the v0.9.4 run); drop one v0.9.5 error (fails the v0.9.5 run); change one class (fails the comparison) |
| 10 | `replay/main.go` 563: ABI of `ForRound(j.round)`; `replay_export.go` 32 takes `redistribution.Contracts` | #946, #947 | `go build -tags replay` and `go vet -tags replay` on both packages (not covered by `make build`); a unit test, under the same tag, of the replay's ABI choice at rounds 329982 and 329983 | bind version 0 for every round |

Tests across the rows, for the agent and the revealer (#947), each with its mutation:
- **Commit and reveal in S-1** go to the old contract. Mutation: the agent commits with `ForRound(round + 1)`.
- **The first commit in S** goes to the new contract. Mutation: `ForRound(round - 1)`.
- **A node restarted in round S** commits to the new contract, and a node restarted in S-1's reveal phase with S-1 owed reveals to the contract its `CommitTx` went to, the old one. Mutation: the revealer picks by the head's round.
- **A claim in S-1** goes to the old contract and one in S to the new, including the winner check and the claim salt. Mutation: the claim salt read from `ForRound(round + 1)`.
- **The play check and the sample salt in S-1's claim phase** use the new contract. Mutation: `ForRound(round)` in `handleSample`.
- **The reveal guard** does not cancel a pending claim of S-1 to the old contract that blocks the reveal of S, when that claim carries no description and no `SelfReplacing`. Mutation: `SetLotteryContracts` with the current version only.
- **The switch at L = 76**: with `L` = 76 and S = 10, the first commit to the new contract is sent in the commit phase of round 10, blocks 760 to 778. A 152-block mapping would put the switch at block 1520, which is round 20 under `L` = 76, and the first new-contract commit would wrongly fall in blocks 1520 to 1538 (`L/4` = 19). Mutation: map rounds to blocks with 152.

## Stake-risk list

Every path where a wrong contract choice could cost a reward, freeze stake or lose it, with its test. "Freeze" follows the contract rule wasp's code relies on throughout, that a missed or non-truthful reveal freezes the stake (inference from the code comments at `agent.go` 131 and `revealer.go` 849; not checked in the contract source).

Table: stake risks of a wrong contract choice

| # | Path | What happens | Covered by |
|---|---|---|---|
| R1 | a commit in S-1 sent to the new contract (early switch, for example a `from-round` too low, the module trap, or a single-address override set to the new contract's address) | the commit counts in no game played that round; the round's reward is lost; no freeze on the old contract, since nothing was committed there (inference) | `TestMainnetBeforeSwitchIsRC1`; the S-1 commit test; module-trap test; `TestOverrideEqualToLaterVersionWarns` |
| R2 | a commit in S or later sent to the old contract (late switch, or a node not upgraded) | the reward is lost; if the old contract still accepts commits and can still freeze through the staking contract, a later miss there could freeze stake (inference; #950 Part 3 measures it) | the first-commit-in-S test; rollout check in #951 |
| R3 | the reveal of an S-1 commit sent to the new contract | it reverts there; the reveal on the old contract is missed; freeze (inference) | owed-reveal tests (row 3); revealer test with the head in S-1 |
| R4 | a refused start inside S-1's reveal phase that reveals to a contract other than the one the commit went to | the reveal reverts; the reveal on the right contract is missed; freeze (inference) | the owed-reveal rule (section 2) on the refused-start path: row 3's refused-start cases (`CommitTx` target first, then version 0 without `CommitTx`, then the record); row 4 |
| R5 | a claim of S-1 sent to the new contract, or a claim of S sent to the old | the claim reverts; the reward is lost; no freeze. After S, a claim on the old contract also meets `PriceAlreadyAdjusted()` once the new contract has claimed, and the reverse: a claim on the new contract can revert with it in rounds where a node on an older build claims first on the old contract (measured on Sepolia for #928). The second is not caused by wasp's contract choice; it is an operator note in the release notes | claim tests in S-1 and S |
| R6 | the reveal guard treats a lottery transaction as ordinary and cancels it, or cancels nothing and the reveal stays blocked | a cancelled commit or claim loses a reward; a blocked reveal can be missed; freeze (inference) | row 5; reveal guard test |
| R7 | the play check or the sample salt for round S read from the old contract | the node may commit in S without being selected (the commit reverts, gas lost), or commit a sample built on the wrong anchor; that reveal disagrees with its neighbourhood and counts as not truthful; freeze (inference) | the play-check test in S-1's claim phase |
| R8 | the switch mapped with 152 on a chain with another `L` | R1 or R2 on that chain | the `L` = 76 test; #950 Part 2 |
| R9 | a revert of the old contract classified differently from rc.1 | the reveal loop stops early; missed reveal; freeze (inference) | #949 comparison test |
| R10 | rollback to rc.1 or older after a commit in S | the owed reveal of S goes to the old contract; missed on the new; freeze (inference). Later rounds are played on the old contract | runbook and release notes (#951): "Do not downgrade a staked node after round 329983." |
| R11 | a profile `from-round` set wrong | R1 or R2 | validation test (row 8); cost table in Configuration |
| R12 | a start check of version 1 refuses a node before S | the node does not play; any owed reveal is still sent by the refused-start path (chain profile spec section 12), so no freeze, but rewards are lost | start-check test: a disagreement on a later version logs and does not refuse |
| R13 | a profile pins `contracts.bytecode-hashes.redistribution` to the old contract's hash (resolved by design) | would have refused every start from round S on; with the pin applied to version 0 only, the node still starts after S and version 1 is checked separately (section 7) | `TestPinnedHashAppliesToVersionZero`: a profile pinning the old hash still starts after S, and version 1 is checked separately. Mutation: apply the pinned hash to the active version |
| R14 | a node still on rc.1 or older after round S commits to version 0, and is upgraded in that round's reveal phase; or the roll-forward after the R10 rollback, with the record still holding version 1 | a reveal sent to `ForRound(r)` (version 1) reverts; the reveal on version 0 is missed; freeze (inference) | owed-reveal rule (section 2); test `TestOwedRevealFollowsCommitTarget`: a round S commit stored with `To` = version 0 and no record, and a second case with a record holding version 1, both reveal to version 0; a round with a commit key and no `CommitTx` reveals to version 0. Mutations: reveal to `ForRound(r)`; prefer the record over the commit's target. Second guard: the #951 runbook |
| R15 | round-structure reads near the switch pick the wrong version, while `auto` learns `L` or under the startup length | a disagreement stops commits and claims for the round or the run; rewards lost; no freeze, because an owed reveal is still sent (section 2) | `TestRoundReadsNearSwitch`: with a startup length that maps a block of round S-1 into S, the reads go to the version of the mapped round, the tracker reports a disagreement, and an owed reveal of S-1 is still sent to version 0. Mutation: the revealer waits for `MayPlay` before revealing |
| R16 | a sample taken by one build with one contract's anchor and committed by another build to the other contract (upgrade in S's commit phase after an older build sampled in S-1's claim phase, or rollback inside S-1's claim phase) | a wrong-anchor sample; its reveal disagrees with the neighbourhood; freeze (inference) | anchor comparison before commit (section 2), test `TestCommitDropsSampleWithOtherAnchor`: a persisted sample for round S with version 0's anchor and `ForRound(S)` = version 1 sends no commit and logs one warning; a matching anchor commits. Mutation: skip the comparison. The rc.1 side: the #951 runbook window |

## Seamless criteria

### Criterion 1: no change before the switch

For every round below S, `ForRound` gives version 0, which is the address and ABI rc.1 uses (`TestMainnetBeforeSwitchIsRC1`). The only call in a round below S that goes to version 1 is the play check and sample salt in S-1's claim phase; it is a read that prepares round S, sends no transaction and costs no fee. Commit, reveal and claim in rounds up to S-1 go to the same contract, at the same blocks, with the same fee logic as rc.1, because the fee logic and timing code are not touched (section 11). The persisted state before S is byte-identical (row 4). The start checks refuse nothing new (section 7). The release canary (`mainnet-canary`, #950 condition 7 and #951) measures the same contract, timing and fees as rc.1 over at least 3 rounds.

The comparison is with rc.1 for the lottery's contract, timing and fees. `main` already differs from rc.1 in other ways (the chain profile work of #900 merged after rc.1); those are measured by their own gates.

### Criterion 2: no migration and no new configuration

No operator setting is added. No state is migrated: no key and no format changes (section 4). Every `bee.yaml` that rc.1 accepts loads unchanged, including one that sets `redistribution-address` or `staking-address` (section 9, single-address rule). Every profile file that the current `main` accepts loads unchanged; the `versions` form is optional. A profile that pins `contracts.bytecode-hashes.redistribution` to the old contract keeps starting after S, because the pin applies to version 0 only (section 7, R13). `ValidateContractVersions` rejects nothing that exists today: a single address always forms a valid list (version 0 from round 0).

### Criterion 3: rollback safe before the switch, unsafe after it for staked nodes

Before S the newer build sends only to version 0 and writes nothing rc.1 reads differently (section 4), so a rollback is safe. Exception: a profile file that uses the `versions` form cannot be loaded by rc.1. A rollback before S then needs the single-address form; the runbook says so (#951). After a commit in S the rollback is unsafe for a staked node (R10).

### Criterion 4: owed reveal and every lottery transaction go to the contract of their round

Section 2 gives the rule and the table. For an owed reveal, "the contract of its round" means the contract its commit went to (the owed-reveal rule), which differs from `ForRound` of the round only when an older build made the commit after the switch (R14). Section 3 makes the reveal guard recognise every listed contract. The tests are the agent and revealer tests listed above and rows 3 to 5.

### Criterion 5: no wire change apart from the ABI version line

See Protocol impact.

### Criterion 6: old versions keep working until the switch

Nodes on v0.1.5 or rc.1 keep playing on 0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d until S, as they do today; nothing in this change affects them. From S on they face the old contract after its switch: whether it still accepts commits and whether a claim there reverts with `PriceAlreadyAdjusted()` is measured in #950 Part 3 and reported in the release notes (#951). The Sepolia measurement for #928 already shows the claim reverts there in most rounds after the switch (measured, 225 of 266 rounds, stated on the epic 2026-12-17).

## Protocol impact

**Code:** `scripts/protocol-freeze.sh` 76 adds the `go-storage-incentives-abi` line of `go.mod` to the surface, and `.github/protocol-freeze.lock` line 2 holds it. The script writes the sha256 of the whole sorted surface as line 1 of the lock and the surface lines after it (`protocol-freeze.sh` 111-112), and `--check` compares that hash with line 1 (91-92). So the bump changes two lines of the lock: line 1, the hash, and line 2, from v0.9.4 to v0.9.5. No other surface line changes. The `ChainID:`, `NetworkID:` and `mustHash(` lines (script lines 70-73, lock lines 3-8) must stay textually the same, which section 1 requires; `ChainID: abi.MainnetChainID` resolves to 100 in both module versions (code). No protocol ID, message format, handshake field or overlay derivation changes. The change is reviewed as an ABI bump with the `protocol-change` label (AGENTS.md rule 6). Contract addresses are not part of the wire surface; peers do not exchange them.

## Measurement

Unit tests show which contract each step picks. They cannot show that a node plays a whole round on each contract or crosses a switch without a missed reveal. That is #950, with its pass rules fixed in `measurement.md` before the first run and at least three runs per condition (rule 7):

- **Part 1, Sepolia:** a node on the #947 build plays on 0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea; every commit, reveal and claim goes there.
- **Part 2, local test chain:** a switch a few rounds ahead with `L` other than 152. Needs, beyond #947: the #948 profile `versions` form (a local chain has no compiled-in versions, so its list comes from a profile file), and a harness change that deploys a second Redistribution contract built from v0.9.5 sources and grants it the roles the first one has on the staking contract, the PriceOracle and the PostageStamp contract (`docs/agent-playbooks/local-test-chain.md` builds one set from the v0.9.4 image today). Condition 3 is changed as in "Corrections".
- **Part 3:** the old Sepolia contract after round 81023, measured with reads only: `paused()`, an `eth_call` of a commit, its commit events since block 12315496, and whether `currentRound()` still advances. The last point tests this spec's assumption in section 2 on round-structure reads.
- **Condition 7, `mainnet-canary`** before S: same contract, timing and fees as rc.1 on the same rounds.

A negative result looks like: a commit, reveal or claim to the wrong contract in any run; a missed reveal at the switch; a watchdog cancellation of a lottery transaction; or any difference from rc.1 on the canary before S. Any of them blocks the release (#951).

## Rollout and rollback

Nothing to turn on: the lists are compiled in, and presets carry them. #946 is safe to release alone (it changes nothing a node sends). #947 to #949 complete the switch. The release (#951) is v0.1.6-rc.2, then v0.1.6, on `mainnet-canary` first, then the other staked nodes in small groups, all by 2026-12-31. After S, each node's first commit must go to 0xf33A7b949C077b5c88534180B84876E07F8A4d06, checked from the node's own transaction records.

Table: rollback window around the mainnet switch

| When | Roll back to rc.1 or older? | Why |
|---|---|---|
| Before round 329983 | Safe, provided every profile file in use has the single-address form, and not between the start of round 329982's claim phase and the end of round 329983's commit phase (R16; rc.1 has no anchor check) | both builds use version 0; no state is read differently (section 4) |
| From round 329983 on | Unsafe for staked nodes | the older build plays the old contract, and a reveal owed to the new contract is missed (R10) |

The release notes and runbook state the switch round 329983, block 50157416, both time estimates (Bee's 01:13 UTC and the measured about 11:30 UTC on 2027-01-05), the two addresses, that no configuration change is needed, the single-address rule, that a `versions` profile is not readable by rc.1, the rollback table with the sentence "Do not downgrade a staked node after round 329983.", the line "Do not upgrade or roll back between the start of round 329982's claim phase and the end of round 329983's commit phase, nor during a reveal phase after round 329983." as a second guard for R14 and R16, the #950 Part 3 result, that staking does not switch, and that a pinned `contracts.bytecode-hashes.redistribution` applies to the old contract only and keeps working after the switch, that after the switch claims on the new contract can revert with `PriceAlreadyAdjusted()` in rounds where a node on an older build claims first on the old contract (#928; not caused by wasp's contract choice), the EEZ check of the switch time, `docs/DIFFERENCES.md` gets a row for what differs from Bee v2.8.5: the round-to-block mapping uses `L` instead of 152, and the reveal guard recognises every listed contract (rule 13, in #947's pull request).

## Upstream portability

Bee already has the version lists; this spec copies them. Two parts are wasp's own:
- **The round mapping.** Bee's `fromBlock(round) = round * 152` is correct on every chain Bee supports today, which all have 152-block rounds, so it is not an upstream defect and is not tagged `affects-upstream` (rule 11). Bee would need the change only if it supported other round lengths: select by round, or pass the configured length to `NewVersioned`.
- **The reveal guard's address set** has no Bee counterpart, because Bee has no reveal guard.

Track B (#954) replaces this code with Bee's where they overlap. Keeping Bee's names (`ContractVersion`, `ValidateContractVersions`, `RedistributionVersions`, `StakingVersions`, `Contracts`, `ForRound`, `Single`) keeps that merge mechanical; the per-change keep or adopt decision goes in the #952 table.

## Configuration

**No new operator setting** (rule 8). The version lists are compiled in. The meaning of the existing `redistribution-address` and `staking-address` flags is narrowed to version 0, as in Bee; before S that is no change.

The chain profile gains the optional `versions` form of `contracts.redistribution` and `contracts.staking` (#948). It is a profile key, not a tuning constant, but rule 8's cost statement applies:

Table: cost of the profile's versioned redistribution list

| Change | What it costs this node | What it costs other nodes |
|---|---|---|
| a later `from-round` than the network's switch, or no later entry | the node stays on the old contract after the network switched: its commits there earn nothing, its claims there can revert with `PriceAlreadyAdjusted()`, and an owed reveal to the new contract can be missed | nothing |
| an earlier `from-round` than the network's switch | the node moves to the new contract before the network: its commits there count in no game played, and its rewards are lost until the network switches | nothing |
| a wrong address or ABI name | the start is refused by the start checks or by the ABI name check, or the node plays a contract no one else plays | nothing |

Which values are write-once: none. The lists are read at start and can change with a restart.

## Work split

Table: what each issue implements, in order

| Issue | Implements | Depends on |
|---|---|---|
| #946 | section 1 (lists, constants, `ValidateContractVersions` at start, single fields kept from version 0), `config.ForRound` with its boundary test (section 2), section 6 (module bump, lock lines 1 and 2, both config tests, the `pkg/chaincheck/start_test.go` change), section 10 (the replay's ABI binding only) | this spec |
| #947 | section 2 (`Contracts` on top of `config.ForRound`, the agent with the anchor check before a commit, revealer, reveal guard, round reader with its per-version oracle cache, the owed-reveal rule and refused start, `replay_export.go`), section 3, section 4, section 5, section 7 including the `pkg/chaincheck` change (`OtherRedistribution`, warn-only mode, `Result.Warnings`); deletes the single fields, which about 12 test files reference with the `ChainState` field (mainly `cmd/bee/cmd/chainprofile_test.go`, `pkg/chaincheck/realchain_test.go`, `pkg/node/blockorder_test.go`, `pkg/node/roundtracker_test.go`, `pkg/node/startchecks_test.go`, `pkg/node/chainprofile_test.go` and `pkg/storageincentives/staking/contract_test.go`; the compiler finds the rest); the replay's `SetLotteryContracts` call (section 10); rows 1 to 5; rewrites the source-text test in `pkg/node/chainprofile_test.go` 137-170, which pins `redistributionContractAddress := plan.contract` and the `NewRoundReader` call with `chainCfg.RedistributionABI`, and `TestRevealerContractAddress` (178), which uses `config.Mainnet.RedistributionAddress`, around `lotteryPlan.contracts` and `lotteryPlan.revealContract`; `docs/DIFFERENCES.md` row | #946 |
| #948 | section 9 (presets, ABI names, `versions` form, single-address rule and its log line, the new `chain-profile-versions.md`, comments on #900, #917 and #948); rows 6 to 8 | #946 |
| #949 | section 8; row 9 | #946 |
| #950 | the Measurement section; Part 2 also needs #948 | #947, #948 |
| #951 | the Rollout and rollback section | #950 |

## Corrections to earlier documents

Carried with the findings:
- **Switch time.** #945, #951 and the epic give "about 2027-01-05 01:13 UTC", Bee's estimate. The measured block time gives about 11:30 UTC on 2027-01-05 (measured and calculated on 2026-12-17, section "The switch"). The block, 50157416, is unchanged.
- **Watchdog.** #945 and #947 say a commit to the new contract could be cancelled by the watchdog. A lottery transaction from this build is protected by its description and its `SelfReplacing` flag whatever its target; the address check matters for transactions stored by older builds (section 3).
- **#950 condition 3** asks for a stop after the commit in S-1 and a start in round S, with the reveal mined in S-1's reveal phase. That cannot happen: S-1's reveal phase ends before S starts. The condition becomes a stop after the commit in S-1 and a start inside S-1's reveal phase, with the reveal mined on the old contract in that phase.
- **#950 dependencies.** Part 2 needs #948 as well as #947, and a harness that deploys a second Redistribution contract.
- **#948 single address.** "Read as a list with one entry from round 0" holds only on chains without compiled-in later versions; on mainnet and Sepolia a single address replaces version 0 (section 9).
- **#945 persisted state.** "New keys are added" is not needed; section 4 explains why rollback safety holds without them.
- **#946's lock acceptance.** #946 says "the protocol-freeze lock diff shows only the ABI version line". The lock's line 1 is the sha256 of the whole surface, so the diff shows two lines: the hash on line 1 and the ABI module line on line 2, and no other surface line (section 6, Protocol impact).
- **The module trap covers testnet and the ABIs too.** In v0.9.5, `abi.TestnetRedistributionAddress` and both `Redistribution*ABI` constants already have the new values, not only the mainnet address.

Generated with help of AI.
