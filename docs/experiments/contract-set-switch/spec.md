# Switching the staking contract, the postage contract and the round length at a declared round

Status: spec, 2026-12-21. Nothing here is implemented.

Issue: [#914](https://github.com/crtahlin/wasp/issues/914), narrowed by the operator's decision of 2026-12-21 to what wasp does not support yet: (1) a switch of the **staking** contract, (2) a switch of the **postage** contract, (3) a change of the **round length** between contract versions. The operator decided that these may be needed and should be supported. The switch of the **redistribution** contract at a declared round is already supported: [redistribution switch spec](../redistribution-contract-switch/spec.md) (#945), merged as #1007 (#946, #947) and #1011 (#948), released in v0.1.6-rc.3. This spec builds on that work and adds no second mechanism. A move to another chain (another chain ID) is not part of it; `docs/operators/chain-switch.md` Part 2 keeps covering that.

**How claims are labelled.** **Code** means read in source, with the file and the version. **Measured** means read from a live chain or a run, with the date; this spec makes no new measurement. **Calculated** means arithmetic on code values. **Inference** means reasoned from code, not run. **Assumption** means a statement about what Swarm would do, with nothing in code or on chain to check it against. Line numbers are at `origin/main` `e88036997` unless stated otherwise. "The contract source" means the storage-incentives sources in the `ethersphere/bee-localchain:0.9.4` image, `/app/src`, copied out with `docker create`, `docker cp` and `docker rm` on 2026-12-21, no chain run (the same source the [chain profile spec](../chain-profile/spec.md) section "Contract facts" read, storage-incentives commit `169795d6`, matching ABI module v0.9.4). "The ABI module" means `github.com/ethersphere/go-storage-incentives-abi`; "Bee" means upstream Bee v2.8.5 (`upstream/v2.8.5`, present locally).

**Terms used in this spec**
- **Version list**: the ordered list `[]config.ContractVersion{Address, ABI, FromRound}` of one contract (`pkg/config/chain.go` 33-37), as #945 defined it.
- **Switch point**: the first block from which a later version is used. For an entry with `from-round` it is `from-round × L`; for an entry with `from-block` (new here) it is that block.
- **L**: the round length in blocks. **Epoch**: a stretch of blocks with one round length; epoch 0 starts at block 0, and each entry that changes `L` starts a new epoch at its switch point.
- **Round schedule**: the mapping between blocks and rounds over all epochs (section 4). Today it is `round = block / L` with one `L`.
- **Contract set**: the Redistribution, Staking, PostageStamp and storage PriceOracle contracts that play one round together. Redistribution names the other three through its links `Stakes()`, `PostageContract()` and `OracleContract()`.
- **Batch view**: the set of postage batches, with their balances, that the node treats as valid, built from one PostageStamp contract's events. Today there is one, in the batch store.
- **Freeze**: the staking contract's penalty that keeps a stake from playing for a number of blocks; the Redistribution contract applies it to a node whose reveal is missing or disagrees with the truth (code: `Redistribution.sol` 556-569, `Staking.sol` 211-218).
- **Owed reveal**: a reveal the node must still send for a round in which it committed.
- **Deposit**: a call of `manageStake` with a positive amount, which moves BZZ from the node's wallet into a staking contract.

## Summary

Every contract link that ties a contract set together is fixed when the contract is deployed: Redistribution's `Stakes`, `PostageContract` and `OracleContract`, PriceOracle's `postageStamp`, and Staking's `OracleContract` are set in the constructor, and neither the contract source nor the v0.9.5 ABIs have a function to change them (code). So a new staking contract, a new postage contract or a new round length can only take effect together with a new Redistribution contract. This spec therefore ties all three to the switch points of the existing redistribution version list:

- **Staking.** The staking version list may have more than one entry, each starting at a redistribution switch point. Every read and every lottery step for round `r` use the staking contract of `r`'s redistribution version. **No BZZ moves without an operator action**: the node never deposits, withdraws or migrates stake by itself. A stake in the new contract can play only 2.5 to 4 rounds after its deposit (calculated from `MustStake2Rounds()`), so an operator who wants no lost round deposits on the new contract at least 4 rounds before the switch, with extra BZZ; the API gains a way to do that. The old contract's stake is recovered through the existing stake-recovery path once Swarm pauses it.
- **Postage.** A postage version list with one batch view per version, kept in its own state-store keys. The view used for a round's sample and claim is the one of that round's postage version; the view used for incoming chunks and the stamps API switches at the switch block. All nodes must switch at the same block, because the batch view decides which chunks are in the reserve sample. How Swarm would move batches to a new contract is not announced; the contract has a `copyBatch` function for it (code), and the design follows it, with each Swarm decision it depends on listed as missing.
- **Round length.** A redistribution entry may start a new epoch with its own `L`, keyed by `from-block`. The contract numbers rounds as `block / L` from block 0 (code), so round numbers jump at the switch, forward when `L` falls and **backward when `L` rises**. Every place that maps rounds to blocks becomes piecewise, the round tracker keeps one state per epoch, and stored round data is ordered by first block instead of by round number.

Presets do not change: no new entry on Gnosis Chain or Sepolia, so every node without a profile file sends exactly what `main` sends. No change on the p2p wire and no line of `.github/protocol-freeze.lock` changes. The work is split into three implementation issues (staking, round schedule, postage) and a harness issue; the postage issue can be built and tested now, and its use on a real network waits for Swarm's announcement.

## Problem

### What #914 still lacks after rc.3

Read from code at `e88036997`:

1. **Staking cannot switch.** A profile file with more than one staking entry is refused with `ErrStakingVersions`, "contracts.staking: more than one version is not supported by this build (#914)" (`pkg/chainprofile/load.go` 241-259). The node builds one staking client from version 0 (`pkg/node/contractversions.go` 29-34, `pkg/node/node.go` 1799-1821), and the agent's freeze read, the overlay check, the start-up overlay and height updates, the stake API and the stake-recovery service all use it.
2. **Postage cannot switch.** The node has one postage address and start block (`node.go` 1296-1315), one listener filtering that address (`pkg/postage/listener/listener.go` 330-336), one batch store with fixed keys (`batchstore_batch_`, `batchstore_value_`, `batchstore_chainstate`, `pkg/postage/batchstore/store.go` 26-29) and one embedded snapshot for the mainnet contract (`node.go` 1447-1455). A `Paused` event on the postage contract stops the node (`listener.go` 406-408), and a paused contract refuses the start (`node.go` 1470-1479).
3. **The round length cannot change.** The node maps rounds to blocks with one `L` everywhere: the phase of a block (`pkg/storageincentives/roundtiming.go` 22-46), the revealer's phase blocks (`revealer.go` 466-511), the round tracker's start check, pins and phase-split reads (`roundtracker.go` 486-533, 566-581, 593-608), the #933 anchor read at `round × l` (`agent.go` 695), the batch-balance and stamp-time cut-offs (`agent.go` 1331, 1356-1357), the block-order skip (`blockorder.go` 258), the lane rounds (`redistributionstate.go` 314-319), the round reader (`node.go` 915-921) and the start checks' active version (`startchecks.go` 203-211). The #945 spec kept one round tracker for all versions because `L` was shared (its section 2, "One round tracker across versions") and left a version with another length to #914.

### Contract facts this spec relies on

Code, from the contract source (v0.9.4) unless stated:

- **Links are constructor-set.** `Redistribution` constructor sets `Stakes`, `PostageContract` and `OracleContract` (`Redistribution.sol` 271-275); `PriceOracle` sets `postageStamp` (`PriceOracle.sol` 60-63); `StakeRegistry` sets `OracleContract` (`Staking.sol` 103-108). No setter exists in the source. The v0.9.5 ABIs in the ABI module list no setter either: Redistribution's only `set*` functions are `setFreezingParams` and `setSampleMaxValue`, Staking has none, PriceOracle has `setPrice` only (code, ABI module v0.9.5 `abi_main/abi_v0.9.5.go`, parsed). The v0.9.5 Solidity source was not read; that its constructors behave the same is inference from the ABI.
- **The round length is a constant.** `ROUND_LENGTH = 152` in Redistribution (156) and PriceOracle (42); `currentRound()` is `block.number / ROUND_LENGTH` in both (811-812; `PriceOracle.sol` 188-192). A new length needs a new Redistribution and a new PriceOracle.
- **A new stake waits two rounds.** `commit` and `isParticipatingInUpcomingRound` revert with `MustStake2Rounds()` when `lastUpdatedBlockNumber >= block.number - 2 × ROUND_LENGTH` (303-305, 842-844). `manageStake` sets `lastUpdatedBlockNumber` to the current block on every call, also for an overlay change or a height update with no amount (`Staking.sol` 152-158).
- **A stake leaves a staking contract only through `migrateStake` when paused, or as surplus.** `migrateStake` is `whenPaused`, pays the whole `potentialStake` to the owner and deletes the entry, with no frozen check (198-204). `withdrawFromStake` pays only the part above the effective stake (182-192). `freezeDeposit` and the read functions have no pause check (211-218, 271-321), so a paused staking contract can still be played on and frozen through.
- **Batches can be copied into a new PostageStamp.** `copyBatch` and `copyBatchBulk` (admin only, `whenNotPaused` on the new contract) create a batch with a given ID, owner, depth, bucket depth and immutable flag, with normalised balance `currentTotalOutPayment() + remainingBalance`, and emit `BatchCreated` (`PostageStamp.sol` 252-330). `copyBatch` transfers no tokens (no `transferFrom` in 252-300), unlike `createBatch`. `totalPot()` pays at most the contract's token balance (504-508).
- **A batch balance is only meaningful against its own contract.** Validity is `normalisedBalance > currentTotalOutPayment()` (562-566, 576-588), and `currentTotalOutPayment()` is that contract's own sum of price over blocks since its own start. The node mirrors this: it adds price times blocks into `TotalAmount` (`pkg/postage/batchservice/batchservice.go` 316-334) and drops a batch whose value is at or below it (`batchstore/store.go` 308).
- **The claim checks stamps on the linked postage contract.** `stampFunction` reads `PostageContract.batches(id)` and reverts `BatchDoesNotExist` for a missing batch (1063-1076); the claim withdraws the pot from that contract (485-491).

### What Swarm has done before

Code, from the ABI module versions in the Go module cache (v0.6.2 to v0.9.5): the mainnet PostageStamp address (0x45a1502382541Cd610CC9068e88727426b696293) and start block (31305656) are the same in every version from v0.6.2 to v0.9.5, so no postage switch has happened in that range. The staking address changed three times (v0.9.1, v0.9.2, v0.9.3), and each time the Redistribution address changed in the same module version. wasp's catalog of retired staking contracts holds the v0.9.1 and v0.9.2 ones, verified paused with `migrateStake` (`pkg/config/legacy_staking.go` 44-94). Those switches were made with a Bee release that changed the compiled-in addresses, and stake was moved by the operator with `migrateStake` after Swarm paused the old contract (inference from the catalog and from `DELETE /stake`, `pkg/api/staking.go` 384). Bee's only live postage mechanism is to stop: `feat: stop events listener when postage contract is paused` (Bee commit `674449924`, #4748).

### How Bee v2.8.5 handles staking versions

Code, `upstream/v2.8.5`: `ChainConfig.StakingVersions` exists with one entry per network (`pkg/config/chain.go` 117, 142). With more than one entry, `node.go` 1325-1351 builds a `contractversion.Switch` with `FromBlock = FromRound × 152` (`pkg/node/contractversions.go`, `fromBlock`) and wraps it in `staking.NewVersioned` (`pkg/storageincentives/staking/versioned.go`): every call goes to the version active at the **current block** (`Switch.Active`, `pkg/contractversion/switch.go` 79), and `IsOverlayFrozen` to the version at the block asked (`versioned.go` 100-103). So a Bee node can deposit on a new staking contract only after its switch block, and then waits `MustStake2Rounds()`. Bee has no postage versions (`PostageStampAddress` is one field, Bee `node.go` 845, 880) and no round-length change (`storageincentives.DefaultBlocksPerRound` is a constant).

## Hypothesis

If every contract a round uses is chosen from that round's redistribution version, and its links are checked against the configuration before the node plays on it, a node can cross a declared switch of the staking contract, the postage contract or the round length without a restart and without a wrong-contract transaction. What cannot be made seamless is set by the contracts, not by the node: a new stake waits two rounds, a stake can only leave a contract the way the contract allows, and a postage switch changes which chunks are valid for every node at once. The node can make those costs visible and avoidable for an operator who acts in time, and must not move BZZ by itself.

## Design

### 1. One rule for all three: tie every switch to a redistribution switch point

Because the links are constructor-set (Problem), a staking version, a postage version or a new round length can take effect only where a new Redistribution version does. So:

- The redistribution version list stays the master list. Its entries keep `from-round`; an entry that changes the round length gives `from-block` and `round-length` instead (section 4).
- A staking or postage entry other than version 0 must start at a switch point of the redistribution list, given in the same form (`from-round` or `from-block`) with the same value. A staking or postage entry at a point where the redistribution list has none is refused at profile load. Reason: a staking contract that starts where no new Redistribution starts would never be the one the game reads, because the running Redistribution's `Stakes()` cannot change.
- **The contract set of round `r`** is: redistribution `ForRound(r)` (section 4 makes this epoch-aware), and the staking and postage versions whose switch point is the latest one at or before the start of `r`. One function in `pkg/config` returns it, so no caller pairs versions itself.
- **Link check.** At start and before the first commit of a round in a new set, the node reads `Stakes()`, `PostageContract()` and `OracleContract()` of that set's Redistribution and compares them with the set's staking address, postage address and, when `contracts.storage-price-oracle` is set, that address. It extends #947's start checks (`startchecks.go`, `pkg/chaincheck` `OtherRedistribution`, warn-only for versions other than the active one): a disagreement on the active version refuses the start as today; on a later version it is an error line and a counted warning, and when that version becomes active while the node runs, the node does not play in it (the same outcome as a round-structure disagreement, chain profile spec section 5.4), and an owed reveal is still sent. Mainnet today: `Stakes()` and `PostageContract()` of both Redistribution versions answer the compiled-in staking and postage addresses (measured for #945 on 2026-12-17, redistribution spec section 5 and section 2), so the check passes on today's lists (inference from that measurement).

**Validation at profile load** (all refuse the start through the deferred `ChainProfileRefusal`, so an owed reveal is still sent first, as #948 does):

| # | Rule | Message names |
|---|---|---|
| V1 | each list passes `ValidateContractVersions` (`chain.go` 46-62) | the list and the index |
| V2 | staking and postage switch points are a subset of the redistribution switch points, in the same form and value | the entry and the nearest redistribution switch point |
| V3 | on a chain `config.GetByChainID` knows, a profile list must **start with** the compiled-in list (same addresses and switch points) and may add later entries | the first entry that differs |
| V4 | an entry with `from-block` gives `round-length`; `from-block` is a multiple of the previous epoch's `L` and of the new `L` (section 4) | both lengths and the nearest valid block |
| V5 | every epoch's `L` passes `ValidateRoundCounts` (`roundtiming.go` 75) with the profile's `phase-check-blocks` and `cancel-at-remaining-blocks` | the epoch and the count |
| V6 | a postage entry other than version 0 gives `deploy-block`, at or below its switch point | the entry |
| V7 | `blocks-per-round: auto` applies to epoch 0 only; a later epoch always states its length | the epoch |

V3 replaces the list-length refusal of #948 (`load.go` 261-266) and the staking refusal `ErrStakingVersions` (`load.go` 241-259), which this spec removes. The length rule existed so that a file on mainnet could not silently drop the compiled-in round-329983 switch; the prefix rule keeps that protection and lets an operator declare a switch Swarm has announced before a wasp release carries it. Test `TestProfileListExtendsCompiled` (section "Tests").

**Presets do not change.** `gnosis`, `gnosis-eez` and `sepolia` keep the lists they carry today (two redistribution entries, one staking entry, no postage list, one length). `custom` and `ethereum` keep empty lists. A node with no profile file, or with a file that adds no entry, has one epoch, one staking version and one postage version, and every code path below reduces to today's: the schedule is `block / L`, the staking client is version 0, the batch view is today's store with today's keys. Test `TestPresetsUnchanged` compares every preset's lists with a literal copy of today's values.

### 2. Staking switch

#### 2.1 What the node does at the switch, automatically

The node may do, without any operator action, exactly what it does today for one staking contract, applied per round:

- **Reads**: the freeze read before each phase (`agent.go` 428, `IsOverlayFrozen(block+1)`) goes to the staking contract of the round of `block+1`; the overlay check (`chaincheck.NewOverlayCheck`, `node.go` 1809) runs against the staking contract of the round being played; `GET /stake` reports the stake of the staking contract of the current round and, new, of every listed staking version (read only).
- **The lottery** follows section 1: the play check, commit, reveal and claim for round `r` go to `ForRound(r)` as today; the stake the contract reads is the one in `ForRound(r).Stakes()`, which the link check guarantees is the configured staking version of `r`.
- **Start-up updates** (`node.go` 1831-1866): `ChangeStakeOverlay` and `UpdateHeight` run, as today, only on a staking contract in which the node has stake, now on each listed version that is not paused and holds the node's stake. These send `manageStake` with amount 0: no BZZ moves, but `lastUpdatedBlockNumber` is reset (code), which costs two rounds of play on that contract, as it does today for an overlay change.

**What the node never does by itself: move BZZ.** No deposit, no withdraw, no `migrateStake`, at the switch or after it. Argument: each of these is a transfer of the operator's funds with a cost that depends on facts the node cannot know, such as whether the operator has spare BZZ for a second deposit, whether Swarm will pause the old contract and when, and whether the operator wants the stake on the new contract at all. A wrong automatic move cannot be undone by the node: a deposit cannot be withdrawn except as surplus or after Swarm pauses the contract (Problem). The existing opt-in `stake-recovery-on-startup` (`off` by default, stake-recovery spec) stays the only path on which the node moves stake without a per-call request, and it is an operator decision.

**What happens with no operator action.** From the switch round `S` the node has no stake in the new staking contract, so the play check reverts with `NotStaked()` and the node does not commit (code: `Redistribution.sol` 838-840 and the existing handling of a failed play check). No commit means nothing to reveal and nothing to freeze on the new contract (inference). The reveal owed for round `S-1` goes to the old Redistribution, which freezes through the old staking contract only (code: links). The old stake stays in the old contract until the operator recovers it. The node logs one warning per round, from round `S-4` on while it has no stake in the version of round `S`, naming the switch round and the earliest round a deposit made now could play (section 2.2), and `GET /stake` shows the per-version stakes.

#### 2.2 When a stake on the new contract can play

Calculated from `MustStake2Rounds()`: a deposit mined at block `D` in round `c` (`c = D / L`) is eligible at a block `b` when `D < b - 2L`. A node plays round `r` only if both its play check (in round `r-1`'s claim phase, `b >= (r-1)·L + L/2`) and its commit (`b >= r·L`) pass. So the first playable round is `c + 3` when the deposit is mined in the first half of round `c` (`D mod L < L/2`), and `c + 4` otherwise. To play round `S` on the new contract, the deposit must be mined by the middle of round `S - 3`, so in practice by round `S - 4`.

Table: how many rounds an operator loses at a staking switch (calculated, rounds of the same length; "extra BZZ" means a second stake for a while)

| Operator | When the old stake can leave | Rounds lost |
|---|---|---|
| deposits on the new contract by round `S-4`, with extra BZZ | after Swarm pauses the old contract, any time after `S` | 0 |
| one stake only; Swarm pauses the old contract before `S-3` | migrates and deposits on the new contract in the first half of round `S-3` | the 3 rounds `S-3` to `S-1` (no stake on the old contract) |
| one stake only; Swarm pauses the old contract at or after `S` | migrates after the pause, then deposits | from `S` until 3 or 4 rounds after the deposit |
| no action | never, until paused and recovered | every round from `S` |

Whether Swarm pauses the old staking contract, and when, is not known (Assumption; "What is missing from Swarm"). Earlier staking switches ended with the old contracts paused (code: catalog check, Problem).

#### 2.3 What the operator does, and what the API offers

- **Deposit target.** `POST /stake/{amount}` today goes to the one staking contract (`pkg/api/staking.go` 51-62). It gets an optional query parameter `version` (the index in the staking list). Without it, the target is the staking version of round `c + 4`, `c` the current round: the first version in which a deposit made now is sure to count (section 2.2). Far from a switch this is today's contract; within four rounds of a switch it is the new one. The response names the version and its address, and the node logs one info line with both. A deposit to a version whose contract is paused is refused before sending (it would revert, `whenNotPaused`, `Staking.sol` 121). Test `TestDepositTargetRule`.
- **Reads and surplus.** `GET /stake`, `GET /stake/withdrawable` and `DELETE /stake/withdrawable` take the same optional `version`; without it, the version of the current round.
- **Migrate.** `DELETE /stake` (`staking.go` 384) takes `version`; without it, the version of the current round, as today. It is refused while a reveal is owed on a Redistribution version linked to that staking contract: `migrateStake` deletes the entry, the owed reveal then reads an overlay of zero and cannot match its commit, so the round's reward is lost (inference from `Redistribution.sol` 363-380 and `Staking.sol` 198-204). The refusal message names the owed round and the block after which the migrate is allowed.
- **Stake recovery.** Every listed staking version other than the deposit target is added to the legacy discovery of the stake-recovery service (`staking.NewLegacyStakeService`, `node.go` 1821; catalog `config.LegacyStakingDeployments`), with the ID `profile-staking-v<index>` and `RecoverByMigrate`, built from the profile's address and ABI. `GET /stake/legacy` then lists a stake left in the old version; `POST /stake/legacy/{id}/migrate` recovers it once Swarm has paused that contract and redeposits it into the deposit target, through the existing two-step state (`withdrawn`, `done`). Its redeposit target follows the deposit-target rule instead of "the one current contract". A recovery from the deposit target itself is refused. The same owed-reveal refusal as for `DELETE /stake` applies. `stake-recovery-on-startup: migrate` then also covers a switched staking contract; it stays `off` by default.
- **Every endpoint above stays behind `stakingAccessHandler`**, so two stake operations cannot run at once (stake-recovery spec).

These are additions to the HTTP API, which is not part of the frozen surface (protocol-compatibility playbook), and are documented in `openapi/Swarm.yaml`.

#### 2.4 Commit, reveal and claim around the switch

Table: the staking contract each step uses (S is the switch round of a staking and redistribution switch)

| Step | Round passed | In S-1 | In S | Why |
|---|---|---|---|---|
| Play check and sample salt for the next round | `r + 1` | new set | new set | #947 rule; the new Redistribution reads the new staking |
| Commit, reveal, claim of round `r` | `r` | old set | new set | #947 rule |
| Freeze read before a phase | round of `block + 1` | old staking until the last block of S-1 | new staking | the freeze that matters for the next step is on the contract that step reads |
| Owed reveal of S-1 sent late in S-1's reveal phase | commit target (#947 owed-reveal rule) | old set | not possible: S-1's reveal phase ends before S | chain profile spec section 5.1 |
| Overlay check | round played | old | new | the new contract derives the overlay from its own stored nonce |

A freeze on the old staking contract does not carry over: the new contract has its own entries, so a node frozen on the old contract can play on the new one once its new stake is eligible (code: separate `stakes` mappings). A freeze also does not block recovery from a paused contract (`migrateStake` has no frozen check, code).

#### 2.5 Where the code changes

- `pkg/config`: a function `ContractSet(round)` (section 1) and the staking per-round selection; `StakingVersions` may have more entries.
- `pkg/node/node.go` 1799-1866: build one `staking.Contract` per version (as Bee does, Bee `node.go` 1332-1341), a round-selecting `staking.Contracts` (like `redistribution.Contracts`), and the overlay check per version; start-up updates per version with stake. `contractversions.go` 29-34 `stakingVersion0` is removed.
- `pkg/storageincentives/agent.go` 428: the freeze read through the round-selecting form.
- `pkg/api/staking.go`: the `version` parameter, the deposit-target rule and the migrate refusal.
- `pkg/storageincentives/staking/legacy.go` and `pkg/config/legacy_staking.go`: profile versions as legacy entries; the redeposit target.
- `pkg/chainprofile/load.go` 241-266: remove `ErrStakingVersions` and the length rule; add V2 and V3. `TestStakingTwoEntriesRefused` (`fileversions_test.go` 197) is replaced.

### 3. Postage switch

#### 3.1 Why all nodes must switch at the same block

The reserve sample a node commits is computed over the chunks in its reserve whose stamps are valid in its batch view, with a minimum batch balance taken from the same view (`agent.go` 1325-1346). Nodes of one neighbourhood whose batch views differ can compute different samples; the contract then treats the minority as disagreeing and freezes it (code: `Redistribution.sol` 556-559; that different views give different samples is inference). A claim also proves stamps against the round's `PostageContract` (code, Problem), so a sample that includes a chunk whose batch the linked contract does not have makes the claim revert with `BatchDoesNotExist`. Incoming chunks are accepted or refused by the batch view (stamp validation in push sync and pull sync), so nodes that switched at different blocks refuse each other's chunks in between (inference). The switch is therefore a network-wide event at one declared point, and the view each step uses must be a function of the round or block, never of when a node happened to process an event.

#### 3.2 Configuration

`contracts.postage-stamp` (`pkg/chainprofile/file.go` 71-74, 254-266) accepts, next to today's `address` and `deploy-block`, a `versions` list. Each entry has `address`, `deploy-block` and a switch point (`from-round` or `from-block`, rule V2); version 0's `deploy-block` is today's start block and its switch point is 0. Optional per entry: `abi` (today one PostageStamp ABI, `chain.go` 102; the ABI module's PostageStamp ABI is the same in v0.9.4 and v0.9.5, code per the #945 spec), and `buy-until-block`, described below. The single-address rule of #945 applies: a single `address` replaces version 0 only.

#### 3.3 One batch view per version

- **Keys.** Version 0 keeps today's keys, so before a switch the bytes written are those `main` writes (rollback safety). Version `k >= 1` uses `batchstore_v<k>_batch_`, `batchstore_v<k>_value_`, `batchstore_v<k>_chainstate`, `batchservice_v<k>_checksum` and `batchservice_v<k>_dirty_db`. A copied batch has the same ID in both contracts but a different normalised balance (Problem), so the two views cannot share keys.
- **Listeners.** One listener per version that is still needed, each with its own address, ABI and start block (`listener.New`, `node.go` 1315). Version `k` is synced from its `deploy-block` as soon as the node starts, before its switch point, so its view is complete when the first round that uses it samples (pre-sync). Version `k-1` is followed until its view is no longer needed: up to its switch block plus the confirmation depth, after which its listener stops. Its keys are kept; deleting them is not part of this spec.
- **Snapshot.** The embedded mainnet snapshot is for version 0's contract only (`useEmbeddedSnapshot`, `node.go` 2424-2427); a version `k >= 1` always syncs from its `deploy-block`.
- **A pause of an earlier version** does not stop the node: `ErrPostagePaused` (`listener.go` 406-408, `node.go` 1475-1478) applies only to the latest listed version that has started. For an earlier version, the `Paused` event is logged at warning level once, and its listener continues to its stop block. Reason: a likely migration pauses the old contract to stop new batches on it (Assumption), and batches stay readable and the old game playable while it is paused (code: `batches()`, `withdraw` and `expireLimited` have no pause check). Test `TestPausedEarlierVersionKeepsListening`.
- **Own batches.** A copied batch arrives as `BatchCreated` with an existing ID; the stamp issuer keeps its existing entry and bucket counts, because `add` ignores an issuer whose batch ID it already has (code: `pkg/postage/service.go` 365-373). So stamps issued after the switch do not reuse an index (inference). Test `TestCopiedBatchKeepsIssuerCounts`.

#### 3.4 Which view each user reads

Table: the batch view per use (B is the postage switch block, S the round that starts at B)

| Use | View | Changes at |
|---|---|---|
| Reserve sample for round `r`, its minimum batch balance (`agent.go` 1325-1346) and its stamp checks | postage version of round `r` | the sample for S, taken in S-1's claim phase, uses version `k` |
| Claim of round `r` (inclusion proofs) | postage version of round `r` | round S |
| Expire batches before a claim (`postagecontract`) | postage contract of round `r` | round S |
| Stamp validation of incoming chunks (push sync, pull sync, upload), reserve radius and eviction | version of the **postage synced block**: version `k` once both version `k-1` is synced to `B - 1` and version `k` to `B` | block B, read from synced data, not from the head |
| Stamps API: list, buy, top up, dilute | version of the postage synced block | block B |

The reserve keeps the chunks of batches that exist only in version `k-1` until the claim of S-1 is over (they may be in S-1's proofs), then evicts them through the paced eviction that exists today. The sample for S already leaves them out, so the eviction speed does not affect the game (inference). Chunks of batches created on version `k` before B are refused until B, because the current view is still `k-1`; the stamps API therefore does not buy on version `k` before B.

**Buying on the old contract near the switch.** A batch bought on version `k-1` after Swarm made its copy is not in version `k` and loses its chunks at B (inference from `copyBatch`). The cut-off is Swarm's decision and unknown. When an entry gives `buy-until-block`, `POST /stamps`, top-up and dilute on version `k-1` are refused after that block with a message naming B; without it they log a warning from 4 rounds before B. The key is a fact from Swarm's announcement, not a tuning constant.

#### 3.5 What is missing from Swarm for postage

The mechanism above can be built and tested on a local chain now. Its use on Gnosis Chain or Sepolia depends on facts only Swarm can give; each is an Assumption until announced:

1. whether batches move by `copyBatchBulk`, with which `remainingBalance` (the old remaining balance, or another value), and which batches are left out;
2. the block of the batch list Swarm copies, after which a purchase on the old contract is not carried over (`buy-until-block`);
3. whether and when the old PostageStamp is paused, relative to the switch;
4. the new contract's first price: `currentTotalOutPayment()` grows only once `setPrice` was called (code, 417-428, 562-566), so batches on a contract with no price never expire;
5. that the new PostageStamp comes with a new PriceOracle (its `postageStamp` link is constructor-set, code) and a new Redistribution, at a round boundary;
6. whether the new contract holds the BZZ the copied batches represent, since `copyBatch` moves none; otherwise the pot is smaller than the batches imply (code: `totalPot()`);
7. whether stock Bee would switch at a declared block, or by a release with a new compiled-in address and a resync. If stock Bee switches by release, wasp nodes that switch at B disagree with stock Bee nodes that upgrade at another time (inference), so wasp must use the same moment as stock Bee, whatever it is.

Without these, the spec does not claim that a postage switch on a real network would be seamless. It claims only that a wasp node given correct facts in its profile switches its views at the declared point.

### 4. Round length change between versions

#### 4.1 What the contract does to round numbers

The contract's round is `block / L` from block 0 (code). At a switch block `B` from length `L0` to `L1`, the old contract's round is `B / L0` and the new one's is `B / L1`. Example, calculated: with `L0 = 152`, `L1 = 380` and `B = 50,157,720` (a multiple of both, see below), the old round is 329,985 and the new round 131,994: the round number falls by 197,991. With `L1 = 76` it doubles to 659,970. The new contract does **not** continue the old numbering, and does not start at round 0, unless Swarm deploys a contract with another formula; the v0.9.4 source has none (code), and a contract that numbers rounds from `B` is not supported by this spec (it would show as a round-structure disagreement at the first pin and stop play, inference from the chain profile spec section 5.4).

**`B` must be a first block of a round under both lengths** (rule V4): a multiple of `L0` so the last old round is complete, and of `L1` so the first new round is complete. For 152 and 380 that is a multiple of 760; for 152 and 76 a multiple of 152 (calculated, least common multiples). A `B` that is not a multiple of `L1` would put the node in the middle of a new round whose commit phase has passed.

#### 4.2 The round schedule

`pkg/config` gets a `Schedule` built from the redistribution list: epochs `{FromBlock, L}`. Its functions replace every `block / l` and `round × l` listed in the Problem:

- `At(block) (epoch, round)`: the epoch whose `FromBlock` is the largest at or below `block`, and `block / L` of that epoch.
- `FirstBlock(epoch, round) = round × L`, and the phase boundaries `round × L + L/4` and `round × L + L/2` with that epoch's `L` (`phaseOffsets`, `roundtiming.go` 22-24).
- `Next(epoch, round)`: the next round in time, which at an epoch end is `(epoch + 1, B / L1)`, not `round + 1`.
- `ForRound` of #945 keeps its meaning inside one epoch. Across epochs a round number alone is ambiguous when numbers fall, so the agent, the revealer and the round reader carry `(epoch, round)`; the version of a round is chosen from the epoch and the round.

With one epoch, `At(block) = (0, block / L)` and `Next = round + 1`: today's arithmetic. Test `TestScheduleOneEpochIsToday` checks every function against today's formulas for `L` = 152 and 76.

#### 4.3 Stored round data across a fall in round numbers

The per-round data in `redistribution_state` is a map keyed by round number (`redistributionstate.go`, `RoundData`), and several functions compare round numbers: `OwedRound` takes the largest round with a key and no reveal (688-704), the purge deletes rounds more than 10 below the current one (780-805), the step-back logic ignores rounds above the head's round. After a switch from 152 to 380, the stored old rounds (about 329,985) are numerically above every new round (about 131,994), so with today's code `OwedRound` would return an old round for a long time, and the purge would never delete old rounds (code: numeric comparisons at 699 and 798-803). An old round read with the new length would also get wrong phase blocks (329,984 × 380 is a block far in the future), so it would look owed (inference).

The design orders and places rounds by their **first block**, not by their number:

- `RoundData` gains `RoundLength uint64 json:",omitempty"`, written with the commit key's and the sample's synced writes, **only for rounds of an epoch other than 0**. Before any length change the stored bytes are those `main` writes (rollback safety). A round without it has epoch 0's length (the persisted length or 152, today's startup rule, chain profile spec section 5.3).
- `OwedRound`, the purge, `stillOwed`, the lane rounds (`JoinEarlyLiveRounds`, 300-326) and the step-back filter compare `round × RoundLength` (first blocks), and compute each round's phase blocks with its own length.
- A write for a round whose key exists with another `RoundLength` is a collision across epochs. It can happen only after the new numbering has climbed back to a stored old round (about 198,000 rounds, years, in the example) while that old round was kept, which only an owed round is. The node then does not play that round and logs an error, rather than overwrite a commit key (Test `TestRoundKeyCollisionAcrossEpochs`).

The persisted chain state (`redistribution_chain`, `chainstate.go` 29-34) needs no new field: its `roundLength` is written before each commit with the committed round's length (`recordChain`), so the early reveal after a restart uses the length of the owed round's epoch, as today.

#### 4.4 Round tracker, pins and timing

- **One tracker state per epoch.** The tracker (`roundtracker.go`) keeps its length, source and confirmation per epoch. The start check (486-533) checks `currentRound()` at the head against the head's epoch, on that epoch's Redistribution and PriceOracle. A pin (566-581) at the first block of the first round of an epoch has no previous pin in the epoch and is treated as a first pin; the check "second pin minus first pin equals `L`" runs only within an epoch.
- **Confirming the next epoch before it starts.** The new Redistribution and PriceOracle are deployed before `B` (their addresses are in the list), and their `currentRound()` already answers `block / L1` (code formula). So from 4 rounds before `B` the tracker reads `currentRound()` of the next epoch's contracts at a real head, read only, once per round, and compares it with `head / L1`. A disagreement is logged at error level and counted, and does not stop play before `B`; if it is confirmed (read twice, chain profile spec section 5.4), the node does not play from `B` on. Cost: 2 `eth_call` reads per round for 4 rounds (calculated).
- **Phase offsets, the phase-check interval and the fixed block counts** use the epoch's `L` (V5 checks every epoch at load).
- **The #933 anchor check** reads the anchor at `FirstBlock(epoch, round)` with deadline `L/8` of that epoch (`agent.go` 690-700), instead of `round × l` with the tracker's single length.
- **Batch-balance and stamp-time cut-offs** (`agent.go` 1331, 1356-1357) take the round after next and the previous round from `Schedule.Next` and its inverse, so they are correct across `B`.

#### 4.5 Sample timing at a length change

The sample and play check for the first new round `R1 = B / L1` run in the claim phase of the previous round (`agent.go` 1109-1160, `ForRound(round + 1)` at 1073 and 1293). They go to the new contract, which answers `currentRoundAnchor()` with the next seed only in **its own** claim phase (`Redistribution.sol` 774-791), the blocks `[B - L1/2, B)`, and reverts `isParticipatingInUpcomingRound` with `WrongPhase()` in its reveal phase (code, 834-836). The old contract's claim phase is `[B - L0/2, B)`. So:

- If `L1 >= L0`, the old claim phase lies inside the new contract's claim phase, and the sample runs in the old claim phase as today (calculated).
- If `L1 < L0`, the first part of the old claim phase is the new contract's commit or reveal phase, where the anchor is the current seed or the call reverts. The sample for `R1` therefore runs only in the last `L1/2` blocks before `B`.

Rule: the sample and play check for the first round of an epoch start at `B - min(L0, L1)/2`. Calculated cost: from 152 to 76 the window is 38 blocks, 190 s at 5-second blocks and 76 s at 2-second blocks, against today's 76 blocks. A node whose sample takes longer misses `R1` only. The existing sample-budget warning (`storage-incentives.sample-budget-warning`) is checked against the shorter window from 4 rounds before `B`, so an operator sees it in advance. Test `TestFirstEpochRoundSampleWindow`.

**`MustStake2Rounds()` uses the new length.** A stake that is eligible under `2 × L0` may not be under `2 × L1` when `L1 > L0`: a stake updated less than `2 × L1` blocks before a commit in the new epoch is refused (code). Operator rule: no stake change within `2 × max(L0, L1)` blocks before `B`. No reveal is owed across `B`, because the last old round's reveal phase ends before its claim phase (as in #945).

### 5. How the three interact

- **A staking switch with a length change** is one redistribution entry with `from-block` and `round-length`, and a staking entry with the same `from-block`. Section 2.2's arithmetic then uses `L1`: the deposit must be mined by the middle of round `R1 - 3` of the new epoch, which is a block before `B` computed with `L1` (the new contract counts its own rounds); the API's deposit target uses `Schedule.Next` four times.
- **A postage switch** comes with a new PriceOracle and Redistribution (section 3.5, item 5). If the round length also changes, the new PriceOracle is needed anyway.
- **Everything at once** (a new contract set with another length) is the case a chain move such as Gnosis Chain's 2-second blocks could bring, if Swarm redeploys (Assumption: the CTO note of 2026-12-01 proposes avoiding a redeploy by changing the price and minimum validity on the existing contracts). It is the sum of the three: one switch point, all links checked, one new epoch, a deposit window computed with `L1`, and a postage view per round.
- **Stake recovery and postage** do not interact.

## Protocol impact

**Wire:** none. No protocol name, version, handshake field, message format or chunk geometry changes. `.github/protocol-freeze.lock` fingerprints the `ChainID:`, `NetworkID:` and `mustHash(` lines of `pkg/config/chain.go` and the ABI module line of `go.mod` (code: `scripts/protocol-freeze.sh` 60-77, lock lines 1-8); this spec adds no compiled-in entry, changes no such line and keeps the ABI module at v0.9.5. So the lock does not change and no `protocol-change` label is needed. Contract addresses are not on the wire (as the #945 spec states).

**Consensus with other nodes:** yes, on the chain. Every Swarm node, stock Bee or wasp, must use the same staking contract, the same postage batch view and the same round schedule for a round, or it plays a game the others do not (staking, round length) or computes a sample the others disagree with (postage, section 3.1). This spec makes a wasp node follow the switch points in its configuration; it cannot make them right. A profile that declares a switch the network does not make costs that node's rewards and, for postage, its stake (cost table in Configuration). Presets carry no new entry, so no wasp node changes behaviour until an operator writes a profile entry or a later release adds a compiled-in entry with Swarm's values.

## Tests, written first

Each test is written before the code and marked with what it does on `main`. "Fails on main: behaviour" means it compiles and fails; "fails on main: API" means it does not compile because the function is new, which counts as failing only together with a behaviour assertion that cannot pass on main; "guard" means it passes on main and protects today's behaviour.

| Test | Package | Asserts | On main |
|---|---|---|---|
| `TestPresetsUnchanged` | `pkg/chainprofile` | every preset's redistribution, staking and postage lists equal a literal copy of today's | guard |
| `TestScheduleOneEpochIsToday` | `pkg/config` | `At`, `FirstBlock`, phase blocks, `Next` equal `block / L` arithmetic for L = 152 and 76 over rounds 0 to 1000 | fails: API |
| `TestScheduleFallingRounds` | `pkg/config` | 152 to 380 at B = 50,157,720: `At(B-1) = (0, 329984)`, `At(B) = (1, 131994)`, `Next(0, 329984) = (1, 131994)` | fails: API |
| `TestProfileListExtendsCompiled` | `pkg/chainprofile` | on chain 100 a list equal to the compiled-in one plus a third entry loads; one that drops the 329983 entry is refused naming it | fails: behaviour (length rule refuses) |
| `TestStakingTwoEntriesAccepted` | `pkg/chainprofile` | a two-entry staking list at a redistribution switch point loads; at another point it is refused (V2) | fails: behaviour (`ErrStakingVersions`) |
| `TestFromBlockMustFitBothLengths` | `pkg/chainprofile` | V4 refuses 50,157,416 for 152 to 380 and names 50,157,720 | fails: behaviour (`from-block` unknown key) |
| `TestContractSetLinksChecked` | `pkg/chaincheck` | a later version whose `Stakes()` differs from the configured staking warns and does not refuse; on the active version it refuses | fails: behaviour |
| `TestFreezeReadUsesRoundStaking` | `pkg/storageincentives` | at the last block of S-1 the freeze read goes to the old staking, from the first block of S to the new | fails: behaviour |
| `TestDepositTargetRule` | `pkg/api` | without `version`, a deposit at round S-5 goes to version 0, at S-4 to version 1; with `version` it goes where asked; a paused target is refused | fails: behaviour |
| `TestMigrateRefusedWhileRevealOwed` | `pkg/api` | `DELETE /stake` and the legacy migrate are refused while a reveal is owed on a Redistribution linked to that staking contract, and allowed after its reveal phase | fails: behaviour |
| `TestNoAutomaticStakeMove` | `pkg/node` | across a simulated staking switch with a recording transaction mock, no `manageStake` with a positive amount, no `migrateStake` and no `withdrawFromStake` is sent | guard |
| `TestProfileStakingVersionsInLegacyDiscovery` | `pkg/storageincentives/staking` | an earlier listed staking version appears in `GET /stake/legacy` as `profile-staking-v0`, and its migrate redeposits into the deposit target | fails: behaviour |
| `TestPostageViewPerRound` | `pkg/storageincentives` | the sample for S, taken in S-1's claim phase, excludes a chunk whose batch is only in version 0, and its minimum batch balance comes from version 1's chain state | fails: behaviour |
| `TestCurrentViewSwitchesOnSyncedBlock` | `pkg/postage` | stamp validation uses version 0 until both stores are synced past B - 1 and B, then version 1 | fails: API |
| `TestVersionStoresKeepVersionZeroKeys` | `pkg/postage/batchstore` | with one version the keys and bytes written equal today's | guard |
| `TestPausedEarlierVersionKeepsListening` | `pkg/postage/listener` | a `Paused` event on version 0 while version 1 is listed is logged and the listener continues; on the last version it stops as today | fails: behaviour (stops on any pause) |
| `TestCopiedBatchKeepsIssuerCounts` | `pkg/postage` | a `BatchCreated` for an existing own batch ID keeps the issuer's bucket counts | guard |
| `TestOwedRoundOrdersByFirstBlock` | `pkg/storageincentives` | after a switch from 152 to 380, an owed new round is found and an old round with a key is not, and the purge deletes old rounds by first block | fails: behaviour |
| `TestRoundKeyCollisionAcrossEpochs` | `pkg/storageincentives` | a write for a round number held by an owed round of another epoch does not overwrite it | fails: behaviour |
| `TestAnchorReadAtEpochFirstBlock` | `pkg/storageincentives` | the #933 anchor read for the first new round is at `B`, not at `round × L0` | fails: behaviour |
| `TestFirstEpochRoundSampleWindow` | `pkg/storageincentives` | for 152 to 76 the sample for `R1` does not start before `B - 38`; for 152 to 380 it starts at `B - 76` | fails: behaviour |
| `TestNextEpochPreconfirmation` | `pkg/storageincentives` | a next-epoch contract whose `currentRound()` disagrees with `head / L1` logs before B and stops play from B once confirmed | fails: behaviour |

**Mutation table.** Every mutation must compile and be shown applied (experiment-lifecycle step 4).

| Mutation | Caught by |
|---|---|
| staking selected by the head's round instead of the round played | `TestFreezeReadUsesRoundStaking` |
| deposit target = current round's version | `TestDepositTargetRule` |
| drop the owed-reveal refusal on migrate | `TestMigrateRefusedWhileRevealOwed` |
| a start-up update sends `manageStake` with the configured stake amount on the new version | `TestNoAutomaticStakeMove` |
| V2 removed | `TestStakingTwoEntriesAccepted` (other-point case) |
| V3 back to the length rule | `TestProfileListExtendsCompiled` |
| sample view by synced block instead of by round | `TestPostageViewPerRound` |
| current view switches at the head instead of the synced block | `TestCurrentViewSwitchesOnSyncedBlock` |
| version 0 written under `batchstore_v0_` | `TestVersionStoresKeepVersionZeroKeys` |
| any pause stops the node | `TestPausedEarlierVersionKeepsListening` |
| `OwedRound` back to numeric comparison | `TestOwedRoundOrdersByFirstBlock` |
| `RoundLength` written for epoch 0 rounds | `TestVersionStoresKeepVersionZeroKeys`-style golden test on `redistribution_state` (`TestRoundDataEpochZeroBytes`, guard) |
| anchor read at `round × tracker length` | `TestAnchorReadAtEpochFirstBlock` |
| sample window `B - L0/2` always | `TestFirstEpochRoundSampleWindow` |
| `Next` = `round + 1` across an epoch end | `TestScheduleFallingRounds` |

## Stake and consensus risks

| # | Path | What happens | Covered by |
|---|---|---|---|
| K1 | node commits in S on the new Redistribution with no eligible stake | the commit cannot be sent: the play check reverts first; no freeze (code) | `NotStaked` handling today; warning from S-4 |
| K2 | node migrates the old stake while a reveal is owed | that round's reward is lost; no freeze possible on a deleted entry (inference) | migrate refusal |
| K3 | a profile declares a staking switch the network does not make | the node reads and deposits on a contract the game does not use; rewards lost; a deposit there is stuck until Swarm pauses it | V2, link check (the running Redistribution's `Stakes()` disagrees, so the node does not play on that set); cost table |
| K4 | node and network differ on the postage switch point | different samples; freeze of the minority (inference) | link check (`PostageContract()`), consensus section; release notes require Swarm's announced point |
| K5 | the version `k` view is not synced when the sample for S runs | sample over an incomplete view; disagreement; freeze (inference) | the sample for S is not taken unless version `k` is synced to the sample block; the round is skipped instead (`TestPostageViewPerRound` second case) |
| K6 | round numbers fall and an old round is taken as owed or never purged | reveal attempts that revert, or state that grows; with a collision, an overwritten commit key and a freeze (inference) | section 4.3 tests |
| K7 | a sample for `R1` taken in the new contract's commit or reveal phase | wrong anchor or `WrongPhase()`; the #933 check drops a wrong-anchor sample (one round lost) | sample window rule; `TestFirstEpochRoundSampleWindow` |
| K8 | rollback to a build without this work after a switch | the old build plays the old set; a reveal owed on the new set is missed; freeze (inference) | rollback table |

## Measurement

Unit tests show the choices; they cannot show a node crossing a switch on a chain. #914's measurement runs on the local test chain (`docs/agent-playbooks/local-test-chain.md`), at least three runs per condition (rule 7), with pass rules written into `measurement.md` before the first run. No run is made by this spec.

**Harness additions needed** (`scripts/localchain`), each with a self-test in `test_localchain.py`:

1. `LC_SECOND_STAKING=1`: deploy a second StakeRegistry from the same source (network ID 4242), and a Redistribution (the v0.9.5 build that `LC_SECOND_REDISTRIBUTION` already makes) constructed with that staking, the first postage stamp and the first oracle; grant it `REDISTRIBUTOR_ROLE` on the new staking and on the postage stamp and `PRICE_UPDATER_ROLE` on the oracle; record it as `staking_2` and `redistribution_staking2` in `deployed.json`. `chainctl pause staking_1` pauses the old staking through the admin account (impersonation, as the harness does for `setSampleMaxValue`).
2. `LC_SECOND_POSTAGE=1`: deploy a second PostageStamp, a PriceOracle linked to it, and a Redistribution linked to (staking, new postage, new oracle); grant the roles; fund the new postage stamp with test BZZ equal to the copied batches' value (because `copyBatch` moves none). `chainctl copy-batches [--except <index>]` copies the existing batches with `copyBatchBulk`, leaving out the chosen ones; `chainctl pause postage_1`.
3. `LC_SECOND_ROUND_LENGTH=L1`: build Redistribution and PriceOracle with `ROUND_LENGTH = L1` (the existing edit of `deploy-inner.sh` step 1) as a second set; `switch-block B` writes each node's profile with the `from-block` and `round-length` entry, as `switch-round` does today.
4. `report` and `txscan` read every listed Redistribution, not only the first (they read only the first today, playbook section "A contract switch run").

**Conditions** (two nodes in one neighbourhood, so their reveals can be compared):

| # | Condition | Pass |
|---|---|---|
| M1 | staking switch at S, both nodes deposit on the new staking by S-4 through the API | both commit in S to the new Redistribution; no missed reveal in S-1 or S; no lottery transaction to the wrong contract |
| M2 | staking switch at S, no deposit | from S, no commit, no revert of a sent transaction, one warning per round; the old stake is recovered after `pause staking_1` through `POST /stake/legacy/profile-staking-v0/migrate`, and lands in the new staking |
| M3 | postage switch, all batches copied | the two nodes' reveal hashes agree in S-1, S, S+1, S+2; claims in S succeed |
| M4 | postage switch, one batch left out | the left-out batch's chunks are not in the sample for S on either node; the reveal hashes agree; the chunks are evicted after S-1's claim |
| M5 | length 76 to 152 at a multiple of 152 (round numbers fall) | first commit at `R1`; no reveal sent for an old round after B; the purge removes the old rounds |
| M6 | length 152 to 76 (round numbers rise) | as M5, and the sample for `R1` starts within the last 38 blocks before B |

**Negative result:** any lottery transaction to a contract not of its round's set; any missed reveal; any freeze on either node; two nodes' reveal hashes differing in a round after a postage switch; any automatic transfer of BZZ; a sample for `R1` started outside its window. Any of these blocks the merge of the code it tests. Three runs that all pass are needed per condition; one failing run is a negative result, recorded in `results.md`.

## Rollout and rollback

Nothing changes until a profile file (or a later release) lists a second staking or postage version or a second epoch. A node with today's configuration sends what `main` sends, and writes the same bytes (the guard tests). The operator turns the switch on by adding the entries Swarm announces to the node's profile file, as #948 allows for redistribution, and restarting before round `S - 4` (staking: so the warning and the deposit target apply in time) or before the postage version's `deploy-block` is far behind (pre-sync time).

| When | Roll back to a build without this work | Why |
|---|---|---|
| before the switch, profile without new entries | safe, under #945's rules (unknown keys removed first) | same bytes written (guards) |
| before the switch, profile with new entries | safe after removing the new keys; the version `k` stores are left unused | version 0 keys and bytes unchanged; the old build does not read `batchstore_v<k>_` keys |
| from 4 rounds before a staking switch | safe for the game, but the old build deposits to the old contract | the deposit-target rule is gone |
| from the claim phase of S-1 on | unsafe for staked nodes | the old build plays the old set (K8), and for postage uses the old view |

`docs/operators/chain-switch.md` changes: Part 1, "If Swarm deploys new contracts at the switch", replaces "wasp cannot switch to a new contract set at a declared block yet" with the profile entries, the deposit window, the API calls and the rollback table above; Part 2 (another chain) is unchanged, except a sentence that a move to another chain ID is not a declared switch and still needs a restart. `docs/DIFFERENCES.md` gets a row per implementation merge (rule 13): staking versions selected by round with a deposit target and an owed-reveal guard on migrate (Bee: by current block, no deposit ahead); postage versions (Bee: none); round schedule with several lengths (Bee: 152 only).

## Upstream portability

Bee v2.8.5 has `StakingVersions` and a staking switch by current block (Problem). wasp's staking part is a superset: selection by round (identical on 152-block chains, because Bee's `FromBlock` is `FromRound × 152`), a deposit target ahead of the switch, and the owed-reveal guard on migrate. Through the node, Bee can deposit on a new staking contract only once it is active, so a Bee node loses at least 3 rounds after a staking switch even when its operator has spare BZZ (calculated from section 2.2 and `Switch.Active`); that is a design limit, not a defect shown by a test, so no `affects-upstream` label (rule 11), and nothing is sent upstream (rule 1). The postage versions and the round schedule have no Bee counterpart; porting them needs Bee's `listener`, `batchstore`, `batchservice` and `storageincentives` to take a version or an epoch, the same changes as here. Keeping Bee's names (`ContractVersion`, `StakingVersions`, `ValidateContractVersions`) keeps a later merge of Bee's staking code mechanical.

## Configuration

No new tuning constant and no new node option (rule 8). New profile keys, all optional, all facts from Swarm's announcement rather than tuning values:

- `contracts.redistribution.versions[].from-block` and `.round-length` (an epoch);
- `contracts.staking.versions` with more than one entry;
- `contracts.postage-stamp.versions[]` with `address`, `deploy-block`, `from-round` or `from-block`, optional `abi` and `buy-until-block`.

New API parameter: `version` on the stake endpoints (section 2.3). Nothing is write-once: lists are read at start and change with a restart. The `batchstore_v<k>_` keys are created only when a version `k` is listed.

Table: cost of a wrong entry (rule 8 asks what each costs this node and other nodes)

| Entry | Too early or wrong | Too late or missing | Cost to other nodes |
|---|---|---|---|
| staking switch point | the node expects stake on a contract the game does not read: rewards lost; the link check stops play when it sees the running Redistribution's `Stakes()` | the node keeps the old staking for its reads while the network plays the new; deposits go to the old contract | none |
| postage switch point | the node samples and validates with a view the network does not use: disagreement, freeze (inference); it refuses chunks others accept | the same, the other way | its peers' chunks are refused by it, and its own chunks by them, in between (inference) |
| `round-length` or `from-block` | refused at load (V4, V5) or a round-structure disagreement stops play | the node stops playing at B (disagreement) | none |
| `buy-until-block` too late | a user buys a batch that is not copied and loses its chunks at B | purchases refused earlier than needed | none |

## Work split

Proposed issues, to be filed under #914 after this spec merges (no issue is filed by this spec):

| Item | Implements | Depends on |
|---|---|---|
| 914-A staking versions | section 1 (V1 to V3, contract set, link check), section 2, staking tests | this spec |
| 914-B round schedule | section 4 (V4, V5, V7), schedule tests | this spec; can run in parallel with 914-A |
| 914-C postage versions | section 3 (V6), postage tests | 914-A (contract set and link check) |
| 914-D harness | Measurement, harness additions 1 to 4 | none for 1 and 4; 914-B for 3; 914-C for 2 |
| 914-E measurement | M1 to M6, `measurement.md`, `results.md` | the matching implementation and 914-D |
| 914-F runbook and release notes | Rollout, `chain-switch.md`, `DIFFERENCES.md` | 914-E |

## Open questions

1. **Deposit target window.** Section 2.3 uses `c + 4`. A smaller value deposits to the old contract later; a larger one moves top-ups to the new contract earlier, when they earn nothing on it yet. Four is the smallest value that never strands a deposit made in the second half of a round; the operator may prefer an explicit `version` only, with no automatic target.
2. **Should the node warn earlier than S-4** when a staking switch is listed and the node has no stake in the new contract? A warning from the moment the entry is read is cheap.
3. **Deleting a finished version's batch store.** Kept here; a later decision may delete it after some rounds, which changes the rollback table.
4. **Stock Bee's moment for a postage switch** (section 3.5, item 7) decides whether a declared block is usable at all on a mixed network. Until Swarm says, 914-C should not be enabled on Gnosis Chain or Sepolia.
5. **A contract that numbers rounds from its switch block** (not from block 0) would need a `first-round` key. Not specified, because no such contract exists.

## Corrections to earlier documents

- **The chain profile spec, section 15**, says the round tracker keeps its state per contract set and a `cutover: {block, contracts}` key would name a second set. The #945 spec replaced the key with version lists; this spec keeps that and puts the tracker's state per epoch (one length), not per contract set: a set change with the same length keeps one tracker state.
- **`docs/operators/chain-switch.md` Part 1** says the new addresses can only be set with a restart after the switch. With this work they are set before the switch in the profile file; the restart moves before the switch.
- **The `ErrStakingVersions` message** ("not supported by this build (#914)") becomes false when 914-A merges; its test is replaced, not kept.

Generated with help of AI.
