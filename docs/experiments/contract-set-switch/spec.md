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
- **Confirmation depth**: how many blocks the postage listener stays behind the head before it applies events (`postage-confirmation-depth`), so that a short reorganisation of the chain does not change the batch view.
- **Pre-sync**: syncing a postage version's events from its deploy block while an earlier version is still the one in use, so that its batch view is complete before the first round that needs it.
- **Step back**: a real head more than 64 blocks below the highest head the node has seen (chain profile spec section 7, #912); the node then skips play for the rounds in question.
- **The #933 anchor check**: before a commit, the node reads the round's anchor from the contract at the round's first block and commits only a sample taken against that anchor (`agent.go` 457-540, #933).
- **Lane rounds**: the rounds of a join-early lane, a separate commit path whose rounds are read by `JoinEarlyLiveRounds` (`redistributionstate.go` 300-326, #1001, #1008).

## Summary

Every contract link that ties a contract set together is fixed when the contract is deployed: Redistribution's `Stakes`, `PostageContract` and `OracleContract`, PriceOracle's `postageStamp`, and Staking's `OracleContract` are set in the constructor, and neither the contract source nor the v0.9.5 ABIs have a function to change them (code). So a new staking contract, a new postage contract or a new round length can only take effect together with a new Redistribution contract. This spec therefore ties all three to the switch points of the existing redistribution version list:

- **Staking.** The staking version list may have more than one entry, each starting at a redistribution switch point. Every read and every lottery step for round `r` use the staking contract of `r`'s redistribution version. **No BZZ moves without an operator action**: the node never deposits, withdraws or migrates stake by itself. A stake in the new contract can first play 2.5 to 3.5 rounds after its deposit is mined (calculated from `MustStake2Rounds()`), so an operator who wants no lost round deposits on the new contract at least 4 rounds before the switch, with extra BZZ; the API gains a way to do that, and sends a deposit without an explicit version only to a contract that is compiled in and whose link was checked. The old contract's stake is recovered through the existing stake-recovery path once Swarm pauses it, preferably to the wallet, because a redeposit restarts the wait.
- **Postage.** A postage version list with one batch view per version, kept in its own state-store keys. The view used for a round's sample and claim is the one of that round's postage version; the view used for incoming chunks and the stamps API switches at the switch block. All nodes must switch at the same block, because the batch view decides which chunks are in the reserve sample. How Swarm would move batches to a new contract is not announced; the contract has a `copyBatch` function for it (code), and the design follows it, with each Swarm decision it depends on listed as missing.
- **Round length.** A redistribution entry may start a new epoch with its own `L`, keyed by `from-block`. The contract numbers rounds as `block / L` from block 0 (code), so round numbers jump at the switch, forward when `L` falls and **backward when `L` rises**. Every place that maps rounds to blocks becomes piecewise, the round tracker keeps one state per epoch, and stored round data is ordered by first block instead of by round number.

Presets do not change: no new entry on Gnosis Chain or Sepolia, so every node without a profile file sends exactly what `main` sends. No change on the p2p wire and no line of `.github/protocol-freeze.lock` changes. The work is split into three implementation issues (staking, round schedule, postage) and a harness issue; the postage issue can be built and tested now on a local chain; a postage list with more than one entry is refused on Gnosis Chain and Sepolia (rule V9) until a release carries Swarm's announced values.

## Problem

### What #914 still lacks after rc.3

Read from code at `e88036997`:

1. **Staking cannot switch.** A profile file with more than one staking entry is refused with `ErrStakingVersions`, "contracts.staking: more than one version is not supported by this build (#914)" (`pkg/chainprofile/load.go` 241-259). The node builds one staking client from version 0 (`pkg/node/contractversions.go` 29-34, `pkg/node/node.go` 1799-1821), and the agent's freeze read, the overlay check, the start-up overlay and height updates, the stake API and the stake-recovery service all use it.
2. **Postage cannot switch.** The node has one postage address and start block (`node.go` 1296-1315), one listener filtering that address (`pkg/postage/listener/listener.go` 330-336), one batch store with fixed keys (`batchstore_batch_`, `batchstore_value_`, `batchstore_chainstate`, `pkg/postage/batchstore/store.go` 26-29) and one embedded snapshot for the mainnet contract (`node.go` 1447-1455). A `Paused` event on the postage contract stops the node (`listener.go` 406-408), and a paused contract refuses the start (`node.go` 1470-1479).
3. **The round length cannot change.** The node maps rounds to blocks with one `L` everywhere: the phase of a block (`pkg/storageincentives/roundtiming.go` 22-46), the revealer's phase blocks (`revealer.go` 466-511), the round tracker's start check, pins and phase-split reads (`roundtracker.go` 486-533, 566-581, 593-608), the #933 anchor read at `round × l` (`agent.go` 695), the batch-balance and stamp-time cut-offs (`agent.go` 1331, 1356-1357), the block-order skip (`blockorder.go` 258), the lane rounds (`redistributionstate.go` 314-319) and the join-early drain, which computes the last reveal block of leftover rc.2 lane rounds with one length (`joinearly_drain.go` 51-62 and 250-279, `LastRevealBlock(r.Round, in.RoundLength)`), the round reader (`node.go` 915-921), the start checks' active version (`startchecks.go` 203-211), the step-back skip and the jump threshold (`blockorder.go` 316, a round number compared with `skipThrough`, and 214, `2 × l`), the revealer's startup length, `roundAt` and its startup rounds keyed by round number (`revealer.go` 467-492), `owedAt` (1414), `forgetRoundsBefore` (1034), the reveal guard's owed-log cleanup (`revealguard.go` 219), the agent's main loop phase computation and its phase timeout (`agent.go` 358-391) and the sampling budget (`samplingBudgetBlocks(l)`, `agent.go` 183-198). The #945 spec kept one round tracker for all versions because `L` was shared (its section 2, "One round tracker across versions") and left a version with another length to #914.

### Contract facts this spec relies on

Code, from the contract source (v0.9.4) unless stated:

- **Links are constructor-set.** `Redistribution` constructor sets `Stakes`, `PostageContract` and `OracleContract` (`Redistribution.sol` 271-275); `PriceOracle` sets `postageStamp` (`PriceOracle.sol` 60-63); `StakeRegistry` sets `OracleContract` (`Staking.sol` 103-108). No setter exists in the source. The v0.9.5 ABIs in the ABI module list no setter either: Redistribution's only `set*` functions are `setFreezingParams` and `setSampleMaxValue`, Staking has none, PriceOracle has `setPrice` only (code, ABI module v0.9.5 `abi_main/abi_v0.9.5.go`, parsed). The v0.9.5 Redistribution source that the local test chain harness pins (storage-incentives commit `86242daa`, `scripts/localchain/deploy.sh` 52-56; its sha256 checked against the pinned value on 2026-12-21) sets the three links in its constructor at lines 270-273 and assigns them nowhere else (code). Staking's only admin setter is `changeNetworkId` (`Staking.sol` 239-242), which changes how the contract derives an overlay from a nonce; the overlay check (`chaincheck.NewOverlayCheck`) reads the overlay the contract stores and so notices a changed network ID.
- **The round length is a constant.** `ROUND_LENGTH = 152` in Redistribution (156) and PriceOracle (42); `currentRound()` is `block.number / ROUND_LENGTH` in both (811-812; `PriceOracle.sol` 188-192). A new length needs a new Redistribution and a new PriceOracle. PriceOracle's constant is a `uint8`, so a length above 255 (for example 380) also needs a type change; the harness already makes it (`scripts/localchain/deploy-inner.sh` 38-42).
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
| V3 | on a chain `config.GetByChainID` knows, a `versions` list **longer** than the compiled-in list must start with the compiled-in list (same addresses and switch points); a list of the compiled-in length loads as today (#947, #948: any addresses, zero addresses filled from the compiled-in entry), and the single-address override still replaces version 0. An entry beyond the compiled-in length with a zero address is refused, not filled, since there is nothing to fill it from | the first entry that differs, or the zero entry |
| V4 | an entry with `from-block` gives `round-length`; `from-block` is a multiple of the previous epoch's `L` and of the new `L` (section 4) | both lengths and the nearest valid block |
| V5 | every epoch's `L` passes `ValidateRoundCounts` (`roundtiming.go` 75) with the profile's `phase-check-blocks` and `cancel-at-remaining-blocks` | the epoch and the count |
| V6 | a postage entry other than version 0 gives `deploy-block`, at or below its switch point | the entry |
| V7 | `blocks-per-round: auto` applies to epoch 0 only; a later epoch always states its length. Corrected after implementation (#1034): `auto` together with any `from-block` entry is refused at load, see "Corrections after implementation" | the epoch |
| V8 | after the first entry with `from-block` (in any list), every later entry in every list uses `from-block`: a round number is ambiguous once two epochs can hold the same number (section 4.1) | the entry |
| V9 | on chain 100 or 11155111, a postage list with more than one entry is refused with `ErrPostageVersions`, "contracts.postage-stamp: more than one version is not supported on this chain until a release carries Swarm's values (#914)" | the chain |

V3 replaces the list-length refusal of #948 (`load.go` 261-266) for longer lists only, and replaces the staking refusal `ErrStakingVersions` (`load.go` 241-259), which this spec removes. The length rule existed so that a file on mainnet could not silently drop the compiled-in round-329983 switch; a shorter list is still refused, and a longer one must keep the compiled-in entries unchanged, so that protection stays. **No profile that loads today is refused** (the epic's rule that existing configurations keep working): on a known chain a profile loads today only with lists of the compiled-in length (`load.go` 261-266) and one staking entry (241-259), and V3 does not touch either; V2, V4, V6, V7 and V8 apply only to keys this spec adds (`from-block`, `round-length`, postage `versions`) or to staking lists of more than one entry, which are refused today; V9 applies only to the new postage `versions` key. Test `TestProfilesLoadingTodayStillLoad` loads every profile file under `docs/`, `testdata/` and the existing test fixtures, plus a same-length list with other addresses and a single-address override, and expects the result `main` gives. Test `TestProfileListExtendsCompiled` (section "Tests").

**V9 keeps the postage part off on Gnosis Chain and Sepolia** until a wasp release carries Swarm's announced values as compiled-in entries (section 3.5). Without it, a profile could make one node refuse chunks its peers accept. On a local or custom chain the postage list is accepted, so 914-C can be built and measured. Test `TestPostageVersionsRefusedOnKnownChains`.

**Presets do not change.** `gnosis`, `gnosis-eez` and `sepolia` keep the lists they carry today (two redistribution entries, one staking entry, no postage list, one length). `custom` and `ethereum` keep empty lists. A node with no profile file, or with a file that adds no entry, has one epoch, one staking version and one postage version, and every code path below reduces to today's: the schedule is `block / L`, the staking client is version 0, the batch view is today's store with today's keys. Test `TestPresetsUnchanged` compares every preset's lists with a literal copy of today's values.

### 2. Staking switch

#### 2.1 What the node does at the switch, automatically

The node may do, without any operator action, exactly what it does today for one staking contract, applied per round:

- **Reads**: the freeze read before each phase (`agent.go` 428, `IsOverlayFrozen(block+1)`) goes to the staking contract of the round of `block+1`; the overlay check (`chaincheck.NewOverlayCheck`, `node.go` 1809) runs against the staking contract of the round being played; `GET /stake` reports the stake of the staking contract of the current round and, new, of every listed staking version (read only).
- **The lottery** follows section 1: the play check, commit, reveal and claim for round `r` go to `ForRound(r)` as today; the stake the contract reads is the one in `ForRound(r).Stakes()`, which the link check guarantees is the configured staking version of `r`.
- **Start-up updates** (`node.go` 1831-1866): `ChangeStakeOverlay` and `UpdateHeight` send `manageStake` with amount 0. No BZZ moves, but `lastUpdatedBlockNumber` is reset (code), which costs 2.5 to 3.5 rounds of play on that contract, as it does today for an overlay change; `manageStake` reverts with `Frozen()` on a frozen entry (`Staking.sol` 131); and an error here aborts the start today (`node.go` 1840-1858). So:
  - they run, as today, on the **staking version of the current round**, with today's error handling, except when that version comes from a profile entry beyond the compiled-in list (section 2.3): then they are logged as a warning and left to the operator;
  - on the **deposit-target version**, when it differs, they run only while that version's switch point is more than 4 rounds away and the node has stake there; closer to the switch they would delay the first play on the new contract past `S`, so the node logs a warning naming the update and leaves it to the operator. Corrected after implementation (#1033): the deposit-target version is never more than 4 rounds from its switch, so this rule applies to the next listed version, see "Corrections after implementation";
  - **no other version is updated** (after the switch, an update of the old contract spends gas for nothing);
  - on any version other than the current round's, an error, a frozen entry or a paused contract is logged at warning level and **never refuses the start**. Test `TestStartupUpdatesOnlyCurrentAndTarget`.

**What the node never does by itself: move BZZ.** No deposit, no withdraw, no `migrateStake`, at the switch or after it. Argument: each of these is a transfer of the operator's funds with a cost that depends on facts the node cannot know, such as whether the operator has spare BZZ for a second deposit, whether Swarm will pause the old contract and when, and whether the operator wants the stake on the new contract at all. A wrong automatic move cannot be undone by the node: a deposit cannot be withdrawn except as surplus or after Swarm pauses the contract (Problem). The existing opt-in `stake-recovery-on-startup` (`off` by default, stake-recovery spec) stays the only path on which the node moves stake without a per-call request, and it is an operator decision.

**What happens with no operator action.** From the switch round `S` the node has no stake in the new staking contract, so the play check reverts with `NotStaked()` and the node does not commit (code: `Redistribution.sol` 838-840 and the existing handling of a failed play check). No commit means nothing to reveal and nothing to freeze on the new contract (inference). The reveal owed for round `S-1` goes to the old Redistribution, which freezes through the old staking contract only (code: links). The old stake stays in the old contract until the operator recovers it. The node logs one warning per round, from round `S-4` on (earlier when the round length rises at the switch, see "Corrections after implementation") while it has no stake in the version of round `S`, naming the switch round and the earliest round a deposit made now could play (section 2.2), and `GET /stake` shows the per-version stakes.

#### 2.2 When a stake on the new contract can play

Calculated from `MustStake2Rounds()`: a deposit mined at block `D` in round `c` (`c = D / L`) is eligible at a block `b` when `D < b - 2L`. A node plays round `r` only if both its play check (in round `r-1`'s claim phase, `b >= (r-1)·L + L/2`) and its commit (`b >= r·L`) pass. So the first playable round is `c + 3` when the deposit is mined in the first half of round `c` (`D mod L < L/2`), and `c + 4` otherwise. With `D = c·L + x`, the wait from the deposit to the first commit is `3L - x` or `4L - x` blocks, that is 2.5 to 3.5 rounds. To play round `S` on the new contract, the deposit must be mined before the middle of round `S - 3`; a deposit sent in round `S - 4` leaves one round for inclusion.

Table: how many rounds an operator loses at a staking switch (calculated, rounds of the same length; "extra BZZ" means a second stake for a while)

| Operator | When the old stake can leave | Rounds lost |
|---|---|---|
| deposits on the new contract by round `S-4`, with extra BZZ | after Swarm pauses the old contract, any time after `S`, with `withdraw` to the wallet | 0; a `migrate` recovery instead redeposits and loses 2.5 to 3.5 rounds on the new contract |
| one stake only; Swarm pauses the old contract before `S-3` | migrates and deposits on the new contract in the first half of round `S-3` | the 3 rounds `S-3` to `S-1` (no stake on the old contract) |
| one stake only; Swarm pauses the old contract at or after `S` | migrates after the pause, then deposits | from `S` until 3 or 4 rounds after the deposit |
| no action | never, until paused and recovered | every round from `S` |

Whether Swarm pauses the old staking contract, and when, is not known (Assumption; "What is missing from Swarm"). Earlier staking switches ended with the old contracts paused (code: catalog check, Problem).

#### 2.3 What the operator does, and what the API offers

- **Deposit target.** `POST /stake/{amount}` today goes to the one staking contract (`pkg/api/staking.go` 51-62). It gets an optional query parameter `version` (the index in the staking list). Without it, the target is the staking version of round `c + 4`, `c` the current round: the first version in which a deposit made now is sure to count (section 2.2), when the round length does not rise at the switch (see "Corrections after implementation"). Far from a switch this is today's contract; within four rounds of a switch it is the new one. The response names the version and its address, and the node logs one info line with both. A deposit to a version whose contract is paused is refused before sending (it would revert, `whenNotPaused`, `Staking.sol` 121). Test `TestDepositTargetRule`.
  - **An automatic target must be trusted.** No bytecode check exists for the storage-incentive contracts (`contracts.bytecode-hashes` pins chequebooks only, `chain.go` 110-115), and V3 lets a profile add entries on Gnosis Chain, so a mistyped or hostile profile entry could otherwise redirect deposits. A deposit **without** `version` therefore goes to a version other than the current round's only when (a) that version's address equals a compiled-in staking entry for this chain, and (b) its link check has passed in this run: the Redistribution of its switch point answered `Stakes()` with that address. Otherwise the request is refused with a message that names the version and asks for an explicit `version`. A deposit **with** `version` is refused too while that version's link check has not passed, because no listed Redistribution reads that contract. On a chain with no compiled-in staking entries (a local or custom chain), every later version needs an explicit `version`. Test `TestDepositTargetNeedsTrust`.
  - **The current round's version is held to the same condition when it comes from a profile entry beyond the compiled-in list.** Example: on Gnosis Chain a same-length redistribution list loads with any addresses (V3), and the staking list may grow by one entry at the compiled-in point 329983, which is already past, so that entry becomes the current version at once. A deposit without `version` to such a version is refused and asks for an explicit `version`, and start-up updates on it are not automatic (section 2.1). The link check does not make it trusted: it is self-consistency only, because the `Stakes()` it reads is answered by a Redistribution the same profile names. Entries beyond the compiled-in list are new keys, so no profile that loads today is affected. Test `TestCurrentVersionFromProfileNeedsExplicitVersion`.
  - **On Gnosis Chain and Sepolia the automatic target can never pick a later staking version until a wasp release compiles one in**, because today's compiled-in staking lists have one entry. For a contract Swarm has announced but no release carries yet, the path is an explicit `version` with a passed link check.
  - **Residual risk, stated plainly.** No bytecode check exists for the storage-incentive contracts; the link check only shows that the profile's Redistribution and staking entries agree with each other; and a single `staking-address` override (flag or `contracts.staking.address`) is trusted as today, because it replaces version 0, which is what the node uses today.
- **Reads and surplus.** `GET /stake`, `GET /stake/withdrawable` and `DELETE /stake/withdrawable` take the same optional `version`; without it, the version of the current round.
- **Migrate.** `DELETE /stake` (`staking.go` 384) takes `version`; without it, the version of the current round, as today. It is refused while a reveal is owed on a Redistribution version linked to that staking contract: `migrateStake` deletes the entry, the owed reveal then reads an overlay of zero and cannot match its commit, so the round's reward is lost (inference from `Redistribution.sol` 363-380 and `Staking.sol` 198-204). The refusal message names the owed round and the block after which the migrate is allowed.
- **Stake recovery.** Every listed staking version other than the deposit target is added to the legacy discovery of the stake-recovery service (`staking.NewLegacyStakeService`, `node.go` 1821; catalog `config.LegacyStakingDeployments`), with the ID `profile-staking-v<index>` and `RecoverByMigrate`, built from the profile's address and ABI. `GET /stake/legacy` then lists a stake left in the old version; `POST /stake/legacy/{id}/migrate` recovers it once Swarm has paused that contract and redeposits it into the deposit target, through the existing two-step state (`withdrawn`, `done`). Its redeposit target follows the deposit-target rule, including its trust conditions, instead of "the one current contract". A recovery from the deposit target itself is refused. The same owed-reveal refusal as for `DELETE /stake` applies. `stake-recovery-on-startup: migrate` then also covers a switched staking contract; it stays `off` by default.
  - **A migrate's redeposit restarts the wait on the new contract.** The redeposit is a `DepositStake` (`legacy.go` 297-304), a `manageStake` with a positive amount, which sets `lastUpdatedBlockNumber` to the current block (`Staking.sol` 152-158). A node already playing on the new contract therefore loses 2.5 to 3.5 rounds after a `migrate` recovery (calculated, section 2.2), and the redeposit reverts with `Frozen()` while the node is frozen on the new contract (`Staking.sol` 131). The service reads the freeze before sending and then leaves the state at `withdrawn` with a message, so a later call resumes. For profile versions the documentation recommends `POST /stake/legacy/{id}/withdraw` (`RecoverModeWithdraw`, `legacy.go` 34-35): the stake returns to the wallet, nothing is reset, and the operator decides when to top up. Migrating out of an old contract on which the node is frozen loses no BZZ (`migrateStake` has no frozen check). Test `TestLegacyMigrateRedepositFrozen`.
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
- `pkg/node/node.go` 1799-1866: build one `staking.Contract` per version (as Bee does, Bee `node.go` 1332-1341), a round-selecting `staking.Contracts` (like `redistribution.Contracts`), and the overlay check per version; start-up updates on the current round's version and, under the rule of section 2.1, on the deposit-target version. `contractversions.go` 29-34 `stakingVersion0` is removed.
- `pkg/storageincentives/agent.go` 428: the freeze read through the round-selecting form.
- `pkg/api/staking.go`: the `version` parameter, the deposit-target rule and the migrate refusal.
- `pkg/storageincentives/staking/legacy.go` and `pkg/config/legacy_staking.go`: profile versions as legacy entries; the redeposit target.
- `pkg/chainprofile/load.go` 241-266: remove `ErrStakingVersions` and the length rule; add V2 and V3. `TestStakingTwoEntriesRefused` (`fileversions_test.go` 197) is replaced.

### 3. Postage switch

#### 3.1 Why all nodes must switch at the same block

The reserve sample a node commits is computed over the chunks in its reserve whose stamps are valid in its batch view, with a minimum batch balance taken from the same view (`agent.go` 1325-1346). Nodes of one neighbourhood whose batch views differ can compute different samples; the contract then treats the minority as disagreeing and freezes it (code: `Redistribution.sol` 556-559; that different views give different samples is inference). A claim also proves stamps against the round's `PostageContract` (code, Problem), so a sample that includes a chunk whose batch the linked contract does not have makes the claim revert with `BatchDoesNotExist`. Incoming chunks are accepted or refused by the batch view (stamp validation in push sync and pull sync), so nodes that switched at different blocks refuse each other's chunks in between (inference). The switch is therefore a network-wide event at one declared point, and the view each step uses must be a function of the round or block, never of when a node happened to process an event.

#### 3.2 Configuration

`contracts.postage-stamp` (`pkg/chainprofile/file.go` 71-74, 254-266) accepts, next to today's `address` and `deploy-block`, a `versions` list. Each entry has `address`, `deploy-block` and a switch point (`from-round` or `from-block`, rule V2); version 0's `deploy-block` is today's start block and its switch point is 0. Optional per entry: `abi` (today one PostageStamp ABI, `chain.go` 102; the ABI module's PostageStamp ABI is the same in v0.9.4 and v0.9.5, code per the #945 spec), and `buy-until-block`, described below. The single-address rule of #945 applies: a single `address` replaces version 0 only. A list with more than one entry is refused on chains 100 and 11155111 (V9, section 1).

#### 3.3 One batch view per version

- **Keys.** Version 0 keeps today's keys, so before a switch the bytes written are those `main` writes (rollback safety). Version `k >= 1` uses `batchstore_v<k>_batch_`, `batchstore_v<k>_value_`, `batchstore_v<k>_chainstate`, `batchservice_v<k>_checksum` and `batchservice_v<k>_dirty_db`. A copied batch has the same ID in both contracts but a different normalised balance (Problem), so the two views cannot share keys.
- **Listeners.** One listener per version that is still needed, each with its own address, ABI and start block (`listener.New`, `node.go` 1315). Version `k` is synced from its `deploy-block` as soon as the node starts, before its switch point, so its view is complete when the first round that uses it samples (pre-sync). Version `k-1` is followed until its view is no longer needed: up to its switch block plus the confirmation depth, after which its listener stops. Its keys are kept; deleting them is not part of this spec.
- **Cost of the second listener** (calculated, not measured). Pre-sync asks `eth_getLogs` for the range from `deploy-block` to the head in pages of `postage-sync-block-range` blocks (default 5000, `listener.go` 40): a contract deployed 30 days before the switch at 5-second blocks is 518,400 blocks behind, about 104 requests, once; after that, one request per sync interval, as for today's listener. Disk: one batch entry and one value entry per batch of version `k`, about the size of today's batch store if Swarm copies every batch. The start waits only for the current version's sync, as today (`node.go` 1464-1470); version `k` syncs in the background. A sample that needs version `k` before it is synced to the sample block is not taken (K5).
- **Snapshot.** The embedded mainnet snapshot is for version 0's contract only (`useEmbeddedSnapshot`, `node.go` 2424-2427); a version `k >= 1` always syncs from its `deploy-block`.
- **A pause of an earlier version** does not stop the node: `ErrPostagePaused` (`listener.go` 406-408, `node.go` 1475-1478) applies only to the latest listed version that has started. For an earlier version, the `Paused` event is logged at warning level once, and its listener continues to its stop block. Reason: a likely migration pauses the old contract to stop new batches on it (Assumption), and batches stay readable and the old game playable while it is paused (code: `batches()`, `withdraw` and `expireLimited` have no pause check). Test `TestPausedEarlierVersionKeepsListening`.
- **Only the current version expires and evicts.** Each batch store's cleanup calls the stamp-expiry handler for every expired batch, which removes the stamp issuer and its stamp items (`batchstore/store.go` 296-323, `pkg/postage/service.go` 297-330), and evicts the batch's chunks through the store's `evictFn` (`batchstore/store.go` 59, wired at `node.go` 778-784 and 1419). Two stores doing that independently would let the old version's store expire a copied batch that is still valid in the new version, losing its issuer and bucket counts and evicting its chunks. So only the store of the **current version** (the version of the postage synced block, section 3.4) has an expiry handler and an eviction function; every other store keeps its batch values up to date but expires and evicts nothing. That alone is not enough: before B the current version is `k-1`, and its store would still expire a batch that version `k` holds as valid (a different remaining balance or price), removing the issuer and evicting chunks while the sample for S filters by `k`; with paced eviction, neighbours would then sample over different chunk sets. So **from the moment version `k` is listed, `k-1`'s expiry handler and `evictFn` skip every batch ID that version `k`'s store holds as valid** at the time of the check; a skipped batch is logged once at debug level. Before version `k` is synced to the block in question, `k-1` expires as today, because `k`'s view is not yet known (inference: any wrong expiry then is the one today's node also makes).
- **The switch pass.** It is triggered by the change of the current version from `k-1` to `k` (section 3.4: `k-1` synced to `B - 1` and `k` synced to `B`), not by a claim, which an unselected node never sends. It evicts, and calls the expiry handler for, exactly the batches that are in version `k-1` and not valid in version `k`. It is idempotent: a persisted marker `batchstore_switch_v<k>` is written with a synced write after the pass completes, the pass runs again at start when the current version is `k` and the marker is missing, and a batch already evicted is skipped. The chunks the pass evicts are not in the sample for S (taken with `k`'s view) but may be in the proofs of S-1's claim, which is sent before B in blocks; the pass runs only once the synced block is at `B`, after S-1's claim phase ended at `B - 1`. Tests `TestOnlyCurrentStoreExpires`: once version 1 is listed and synced, a batch that expires in version 0's view but is valid in version 1's keeps its issuer, stamp items and chunks; `TestSwitchPassRestartAcrossB`: a stop during the pass and a start after B finish the pass once, and a second start does nothing. Mutations: give both stores the expiry handler; drop the skip of batches valid in `k`; trigger the pass on the claim; drop the marker. M4 and M10 cover it on the chain.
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

**Storage radius and committed depth for round S.** The sample for S is taken in S-1's claim phase, before B, while the current version is still `k-1`. The storage radius and the depth the node commits for S therefore come from version `k-1`'s view, as they do for every sample today: the reserve still holds those chunks until B, and every wasp node applies the same rule, so nodes of one neighbourhood agree (inference). Only the chunk filter of the sample uses version `k`. Consequence: when many batches are left out of the copy, the sample for S covers fewer chunks than the depth implies, and the claim's size estimate may revert (K12); that costs the reward of round S only. M4 measures it. What stock Bee would commit in round S depends on how it switches (section 3.5, item 7).

The reserve keeps the chunks of batches that exist only in version `k-1` until the claim of S-1 is over (they may be in S-1's proofs), then evicts them through the paced eviction that exists today. The sample for S already leaves them out, so the eviction speed does not affect the game (inference). Chunks of batches created on version `k` before B are refused until B, because the current view is still `k-1`; the stamps API therefore does not buy on version `k` before B.

**Buying on the old contract near the switch.** A batch bought on version `k-1` after Swarm made its copy is not in version `k` and loses its chunks at B (inference from `copyBatch`). The cut-off is Swarm's decision and unknown. When an entry gives `buy-until-block`, `POST /stamps`, top-up and dilute on version `k-1` are refused after that block with a message naming B; without it they log a warning from 4 rounds before B. The key is a fact from Swarm's announcement, not a tuning constant.

#### 3.5 What is missing from Swarm for postage

The mechanism above can be built and tested on a local chain now. Its use on Gnosis Chain or Sepolia depends on facts only Swarm can give; each is an Assumption until announced:

1. whether batches move by `copyBatchBulk`, with which `remainingBalance` (the old remaining balance, or another value), and which batches are left out. As deployed in v0.9.4, `copyBatchBulk` fails every batch with `CopyBatchFailed` unless the PostageStamp holds its own admin role, because it calls `this.copyBatch`, whose admin check then sees the contract itself as the caller (code, `PostageStamp.sol` in the `bee-localchain` image; measured on the local chain in #1041). Swarm would have to grant that role, or copy with `copyBatch` one batch at a time;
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
- `OwedRound`, the purge, `stillOwed`, the lane rounds (`JoinEarlyLiveRounds`, 300-326), the join-early drain (`joinearly_drain.go` 51-62 and 250-279, which takes each lane round's length from its `RoundLength` field or epoch 0's length) and the step-back filter compare `round × RoundLength` (first blocks), and compute each round's phase blocks with its own length.
- A write for a round whose key exists with another `RoundLength` is a collision across epochs. It can happen only after the new numbering has climbed back to a stored old round (about 198,000 rounds, years, in the example) while that old round was kept, which only an owed round is. The node then does not play that round and logs an error, rather than overwrite a commit key (Test `TestRoundKeyCollisionAcrossEpochs`).

The persisted chain state (`redistribution_chain`, `chainstate.go` 29-34) needs no new field: its `roundLength` is written before each commit with the committed round's length (`recordChain`), so the early reveal after a restart uses the length of the owed round's epoch, as today.

#### 4.4 Round tracker, pins and timing

- **One tracker state per epoch.** The tracker (`roundtracker.go`) keeps its length, source and confirmation per epoch. The start check (486-533) checks `currentRound()` at the head against the head's epoch, on that epoch's Redistribution and PriceOracle. A pin (566-581) at the first block of the first round of an epoch has no previous pin in the epoch and is treated as a first pin; the check "second pin minus first pin equals `L`" runs only within an epoch.
- **Confirming the next epoch before it starts.** The new Redistribution and PriceOracle are deployed before `B` (their addresses are in the list), and their `currentRound()` already answers `block / L1` (code formula). So from 4 rounds before `B` the tracker reads `currentRound()` of the next epoch's contracts at a real head, read only, once per round, and compares it with `head / L1`. A disagreement is logged at error level and counted, and does not stop play before `B`; if it is confirmed (read twice, chain profile spec section 5.4), the node does not play from `B` on. Cost: 2 `eth_call` reads per round for 4 rounds (calculated).
- **Phase offsets, the phase-check interval and the fixed block counts** use the epoch's `L` (V5 checks every epoch at load).
- **The #933 anchor check** reads the anchor at `FirstBlock(epoch, round)` with deadline `L/8` of that epoch (`agent.go` 690-700), instead of `round × l` with the tracker's single length.
- **Batch-balance and stamp-time cut-offs** (`agent.go` 1331, 1356-1357) take the round after next and the previous round from `Schedule.Next` and its inverse, so they are correct across `B`.
- **Every other round comparison** listed in the Problem compares first blocks, not round numbers. The step-back skip stores the first block after the skipped rounds instead of a round number (`blockorder.go` 316); with a round number, a skip set before B under the old numbering would block every new round for about 198,000 rounds after a fall from 152 to 380 (calculated). The jump threshold uses the larger of the two lengths around `B` (214). The revealer keys its startup rounds by first block and computes `roundAt` and `owedAt` with the schedule (467-492, 1414). `forgetRoundsBefore` (1034) and the reveal guard's cleanup (`revealguard.go` 219) drop entries whose first block is earlier. The agent's main loop takes the phase from `Schedule.At` and its timeout from the epoch's `L` (358-391), and the sampling budget uses the epoch's `L`, and for the first round of an epoch the shorter window of section 4.5 (183-198). Test `TestStepBackSkipAcrossFall`: a skip set at round 329,984 under `L` = 152 does not block round 131,994 under `L` = 380 once the step back is resolved. Mutation: compare round numbers.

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
| `TestScheduleOneEpochIsToday` | `pkg/config` | `At`, `FirstBlock`, phase blocks, `Next` equal `block / L` arithmetic for L = 152 and 76 over rounds 0 to 1000 | guard (it needs the new API to compile, and asserts only today's arithmetic) |
| `TestScheduleFallingRounds` | `pkg/config` | 152 to 380 at B = 50,157,720: `At(B-1) = (0, 329984)`, `At(B) = (1, 131994)`, `Next(0, 329984) = (1, 131994)` | fails: API |
| `TestProfileListExtendsCompiled` | `pkg/chainprofile` | on chain 100 a list equal to the compiled-in one plus a third entry loads; one that drops the 329983 entry is refused naming it | fails: behaviour (length rule refuses) |
| `TestStakingTwoEntriesAccepted` | `pkg/chainprofile` | a two-entry staking list at a redistribution switch point loads; at another point it is refused (V2) | fails: behaviour (`ErrStakingVersions`) |
| `TestFromBlockMustFitBothLengths` | `pkg/chainprofile` | V4 refuses 50,157,416 for 152 to 380 and names 50,157,720 | fails: behaviour (`from-block` unknown key) |
| `TestContractSetLinksChecked` | `pkg/chaincheck` | a later version whose `Stakes()` differs from the configured staking warns and does not refuse; on the active version it refuses | fails: behaviour |
| `TestFreezeReadUsesRoundStaking` | `pkg/storageincentives` | at the last block of S-1 the freeze read goes to the old staking, from the first block of S to the new | fails: behaviour |
| `TestDepositTargetRule` | `pkg/api` | on a test chain configuration whose compiled-in staking list has a second entry (so the trust condition holds), without `version` a deposit at round S-5 goes to version 0 and at S-4 to version 1; with `version` it goes where asked; a paused target is refused | fails: behaviour |
| `TestCurrentVersionFromProfileNeedsExplicitVersion` | `pkg/api`, `pkg/node` | on chain 100 with a profile staking entry at 329983, a deposit without `version` is refused, no start-up update is sent to that entry, and a deposit with `version` and a passed link check is sent | fails: behaviour (two staking entries are refused today) |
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
| `TestProfilesLoadingTodayStillLoad` | `pkg/chainprofile` | every profile file under `docs/`, `testdata/` and the test fixtures, a same-length list with other addresses and a single-address override load with the result `main` gives | guard |
| `TestPostageVersionsRefusedOnKnownChains` | `pkg/chainprofile` | a two-entry postage list on chains 100 and 11155111 is refused with `ErrPostageVersions`; on chain 4242 it loads | fails: behaviour (`versions` unknown under `postage-stamp`) |
| `TestFromRoundAfterFromBlockRefused` | `pkg/chainprofile` | an entry with `from-round` after one with `from-block` is refused (V8) | fails: behaviour |
| `TestDepositTargetNeedsTrust` | `pkg/api` | without `version`, a target not compiled in, or compiled in but with no passed link check, is refused; with `version`, a target whose link check has not passed is refused | fails: behaviour |
| `TestStartupUpdatesOnlyCurrentAndTarget` | `pkg/node` | at start, updates go to the current round's version and, more than 4 rounds before its switch, the deposit-target version; an error or a frozen entry on the old version is logged and the start continues | fails: behaviour |
| `TestLegacyMigrateRedepositFrozen` | `pkg/storageincentives/staking` | a migrate whose redeposit target is frozen sends no deposit and stays `withdrawn`; `withdraw` mode sends no deposit | fails: behaviour |
| `TestOnlyCurrentStoreExpires` | `pkg/postage/batchstore` | before B, with version 1 listed and synced, a batch expired in version 0's view and valid in version 1's keeps its issuer, stamp items and chunks; after the switch pass, a batch only in version 0 is evicted and its issuer removed | fails: behaviour |
| `TestSwitchPassRestartAcrossB` | `pkg/postage` | the switch pass runs on the change of the current version; a stop during it and a start after B complete it once; the marker stops a second run | fails: behaviour |
| `TestSampleSkippedWhenNextViewNotSynced` | `pkg/storageincentives` | the sample for S is not taken, and one warning names the version and its synced block, while version 1 is synced below the sample block (K5) | fails: behaviour |
| `TestBuyUntilBlockRefusal` | `pkg/api` | with `buy-until-block` set, `POST /stamps`, top-up and dilute on version 0 after that block are refused naming B; without it they succeed and log one warning from 4 rounds before B | fails: behaviour |
| `TestRoundDataEpochZeroBytes` | `pkg/storageincentives` | `redistribution_state` written for epoch 0 rounds is byte-identical to a golden value from `main` (no `RoundLength` field) | guard |
| `TestStepBackSkipAcrossFall` | `pkg/storageincentives` | a step-back skip set at round 329,984 under L = 152 does not block round 131,994 under L = 380 once resolved | fails: behaviour |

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
| `RoundLength` written for epoch 0 rounds | `TestRoundDataEpochZeroBytes` |
| automatic deposit target without the compiled-in or link-check condition | `TestDepositTargetNeedsTrust` |
| start-up update errors on another version refuse the start | `TestStartupUpdatesOnlyCurrentAndTarget` |
| redeposit sent without the freeze read | `TestLegacyMigrateRedepositFrozen` |
| both batch stores get the expiry handler and `evictFn` | `TestOnlyCurrentStoreExpires` |
| `k-1` does not skip batches valid in `k` | `TestOnlyCurrentStoreExpires` |
| switch pass triggered by the claim, or without its marker | `TestSwitchPassRestartAcrossB` |
| V9 removed | `TestPostageVersionsRefusedOnKnownChains` |
| V8 removed | `TestFromRoundAfterFromBlockRefused` |
| V3 applied to lists of the compiled-in length | `TestProfilesLoadingTodayStillLoad` |
| the sample taken with a partly synced view | `TestSampleSkippedWhenNextViewNotSynced` |
| `buy-until-block` read but not enforced | `TestBuyUntilBlockRefusal` |
| step-back skip compared by round number | `TestStepBackSkipAcrossFall` |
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
| K5 | the version `k` view is not synced when the sample for S runs | sample over an incomplete view; disagreement; freeze (inference) | the sample for S is not taken unless version `k` is synced to the sample block; the round is skipped instead (`TestSampleSkippedWhenNextViewNotSynced`, M9) |
| K6 | round numbers fall and an old round is taken as owed or never purged | reveal attempts that revert, or state that grows; with a collision, an overwritten commit key and a freeze (inference) | section 4.3 tests |
| K7 | a sample for `R1` taken in the new contract's commit or reveal phase | wrong anchor or `WrongPhase()`; the #933 check drops a wrong-anchor sample (one round lost) | sample window rule; `TestFirstEpochRoundSampleWindow` |
| K8 | rollback to a build without this work after a switch | the old build plays the old set; a reveal owed on the new set is missed; freeze (inference) | rollback table |
| K9 | a mistyped or hostile profile entry receives deposits | BZZ sent to a contract no game reads, recoverable only if that contract lets it go | reduced, not removed: no automatic deposit or start-up update reaches an entry beyond the compiled-in list (section 2.3); an explicit `version` is the operator's decision, and the link check is self-consistency only; `TestDepositTargetNeedsTrust`, `TestCurrentVersionFromProfileNeedsExplicitVersion` |
| K10 | the old version's batch store expires a batch that the new version still holds | the stamp issuer and its bucket counts are removed and the chunks evicted; later stamps can reuse indexes (inference) | only the current store expires and evicts (section 3.3), `TestOnlyCurrentStoreExpires` |
| K11 | a start-up update on a frozen or paused old staking version | today the start would abort; the node would stop playing anywhere | updates only on the current and deposit-target versions, other errors logged (section 2.1), `TestStartupUpdatesOnlyCurrentAndTarget` |
| K12 | the claim of round S reverts in `estimateSize` because the sample for S covers fewer chunks than its depth implies (batches left out of the copy) | the reward of S is lost; no freeze: `estimateSize` runs inside `claim()`, after `winnerSelection()`, so its revert rolls back the whole claim, and commit and reveal of S are unaffected (code: v0.9.4 `claim` at 430, `winnerSelection()` at 435, `estimateSize` at 483 and its definition at 1142; the pinned v0.9.5 source, read on 2026-12-21: `claim` 425, `winnerSelection()` 430, `estimateSize` 478, which reverts `ReserveCheckFailed(bytes32)` at 1120-1123). wasp estimates the claim's gas before sending it, and `ReserveCheckFailed(bytes32)` is classified as a revert that holds for the rest of the round (`estimaterevert.go` 106, #845), so the reverting claim is not sent and costs no gas (code) | V9 keeps postage switches off on Gnosis Chain and Sepolia; M4 |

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
| M7 | staking switch together with a length change, 76 to 152, at one `from-block` | as M1, with the deposit made by round `R1 - 4` counted in the new epoch's rounds; first commit at `R1` on the new set |
| M8 | a node stopped after its commit in S-1 and started inside S-1's reveal phase, for a staking switch and for a length change | the owed reveal of S-1 is mined on the old Redistribution in that phase; the node commits in S (or `R1`) on the new set |
| M9 | one node whose RPC for postage logs lags by at least the confirmation depth plus 10 blocks (`rpcproxy` delay) across a postage switch | that node switches its current view later, from synced data; its sample for S still uses version `k`; the two nodes' reveal hashes agree; or, if version `k` is not synced at its sample block, it skips S with the K5 warning and no freeze |
| M10 | postage switch with one batch copied with a different remaining balance, so that it expires in version `k-1`'s view before B but stays valid in version `k`'s | the batch's issuer and its chunks stay on both nodes before and after B; the two nodes' reveal hashes agree in S-1, S and S+1 |

Harness addition for M7: the staking and round-length additions combined in one deployment. For M9: a per-node delay on `eth_getLogs` in `rpcproxy.py`, which forwards each node's RPC today. For M10: a `copy-batches` option that sets one batch's copied remaining balance.

**Negative result:** any lottery transaction to a contract not of its round's set; any missed reveal; any freeze on either node; two nodes' reveal hashes differing in a round after a postage switch; any automatic transfer of BZZ; a sample for `R1` started outside its window. Any of these blocks the merge of the code it tests. Three runs that all pass are needed per condition; one failing run is a negative result, recorded in `results.md`.

## Rollout and rollback

Nothing changes until a profile file (or a later release) lists a second staking or postage version or a second epoch. A node with today's configuration sends what `main` sends, and writes the same bytes (the guard tests). The operator turns the switch on by adding the entries Swarm announces to the node's profile file, as #948 allows for redistribution, and restarting before round `S - 4` (staking: so the warning and the deposit target apply in time) or before the postage version's `deploy-block` is far behind (pre-sync time). On Gnosis Chain and Sepolia a postage list is refused (V9) until a release carries it.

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
- `contracts.postage-stamp.versions[]` with `address`, `deploy-block`, `from-round` or `from-block`, optional `abi` and `buy-until-block`; refused with more than one entry on chains 100 and 11155111 (V9).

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
| 914-D harness | Measurement, harness additions 1 to 4, the combined staking and round-length deployment (M7), the per-node `eth_getLogs` delay in `rpcproxy.py` (M9), the `copy-batches` balance option (M10) | none for 1 and 4; 914-B for 3; 914-C for 2 |
| 914-E measurement | M1 to M10, `measurement.md`, `results.md` | the matching implementation and 914-D |
| 914-F runbook and release notes | Rollout, `chain-switch.md`, `DIFFERENCES.md` | 914-E |

## Open questions

1. **Deposit target window.** Section 2.3 uses `c + 4`. A smaller value deposits to the old contract later; a larger one moves top-ups to the new contract earlier, when they earn nothing on it yet. Four is the smallest value that never strands a deposit made in the second half of a round; the operator may prefer an explicit `version` only, with no automatic target.
2. **Should the node warn earlier than S-4** when a staking switch is listed and the node has no stake in the new contract? A warning from the moment the entry is read is cheap.
3. **Deleting a finished version's batch store.** Kept here; a later decision may delete it after some rounds, which changes the rollback table.
4. **Stock Bee's moment for a postage switch** (section 3.5, item 7) decides whether a declared block is usable at all on a mixed network. Until Swarm says, V9 keeps 914-C refused on Gnosis Chain and Sepolia.
5. **A contract that numbers rounds from its switch block** (not from block 0) would need a `first-round` key. Not specified, because no such contract exists.

## Corrections after implementation

Found while building and reviewing 914-A (#1033), 914-B (#1034) and 914-D (#1041). The code follows these corrections; the sections above are left as written, with a pointer at each place.

- **Start-up updates (section 2.1).** The automatic deposit target (section 2.3) is the version of round `c + 4`, so it is never more than 4 rounds from its switch, and the rule "the deposit-target version while its switch is more than 4 rounds away" can never apply. Implemented instead: start-up updates also run on the **next listed version** when the node has stake there, that version's switch is far enough away (next item), it is compiled in and its link check passed in this run, it is not paused, and the node is not frozen there. This is stricter than the spec and still sends only `manageStake` with amount 0.
- **Four rounds are too few when the round length rises at a staking switch (sections 2.1 to 2.3).** Section 2.2 counts rounds of the same length. The new contract's wait, `D < b - 2·L1`, is counted in its own, longer rounds. From 152 to 380 blocks at block 50,157,720, an update or deposit mined in round `S-5` first plays round `S+1`, not `S` (calculated, and checked by a test in #1033). The node therefore decides "too close to the switch" from the first round a deposit mined in the next block could play, with the spec's four rounds as the minimum. For that example the switch warning starts seven rounds before the switch; with one round length it stays at four. The automatic deposit target is unchanged, the version of round `c + 4`. So in the extra rounds before `S-4` (`S-7` to `S-5` in the example) a deposit without `version` still goes to the old contract, although a deposit to the new one made then would still reach `S`. An operator who wants that gives `version` explicitly; the switch warning, which starts in those rounds, names the earliest round such a deposit could play.
- **Earliest playable round at a switch (section 2.1 warning).** The earliest round reported is never before the switch round: a deposit to the new contract made at `S-4` reports `S`, not `S-1`, because `S-1` is played on the old contract.
- **`blocks-per-round: auto` with a `from-block` entry (rule V7).** The spec allowed `auto` for epoch 0 next to a later epoch with a stated length. A node started after the switch block cannot learn epoch 0's length there, and would never commit. This combination is now refused at load (`ErrAutoWithEpochs`), from the profile and from the flag. `auto` with only `from-round` entries still loads.
- **Staking entries given by block (rule V2).** A staking `from-block` entry is accepted only at a redistribution `from-block` point with the same `round-length`. In a later epoch the staking version of a round is the last staking `from-block` entry at or before the round's first block, else the last `from-round` entry.
- **The staking contract's oracle (#1042).** The start check refuses a contract set whose `Staking.OracleContract()` differs from its `Redistribution.OracleContract()`. A staking contract's oracle is fixed at deployment, and a new round length or a new postage stamp always brings a new PriceOracle. So this check makes a round-length switch alone (M5, M6) and a postage switch alone unplayable unless the staking contract is new too (measured on the local chain in #1041). The chain does not need it. StakeRegistry v0.9.4 uses its oracle only for `currentPrice()`, in `manageStake` and `calculateEffectiveStake`; freeze, slash, migrate and pause never read it, and the minimum stake is in plain BZZ. Redistribution v0.9.5 uses the effective stake only as a weight, and `claim` adjusts its own oracle (code, contract sources in the `bee-localchain` image). A set whose oracles differ therefore works on chain (inference from that code). The one effect is that stake weights keep the staking oracle's price, which nothing adjusts after the switch; every node is priced the same, so the weights still compare correctly. **Rule from now on:** a difference between the staking oracle and the Redistribution oracle is a warning at start naming both addresses, not a refusal; `Redistribution.Stakes()` and `PostageContract()` stay refusals, because they decide where stake is read from and where batches are paid. M5 and M6 run as written once #1042 is merged. Cost: a wrong oracle address in a profile is logged, not stopped; it cannot move stake.
- **Harness names (914-D, #1041).** The harness deploys one generic second set per run, named `redistribution_2`, `staking_2`, `postageStamp_2` and `priceOracle_2`, not `redistribution_staking2`. A run combines `LC_SECOND_STAKING`, `LC_SECOND_POSTAGE` and `LC_SECOND_ROUND_LENGTH` as the condition needs. A new PostageStamp starts with price 0, so the harness sets the new oracle's price from the first oracle before the switch; otherwise copied batches would not lose balance before B and M10 would pass for the wrong reason.

## Corrections to earlier documents

- **The chain profile spec, section 15**, says the round tracker keeps its state per contract set and a `cutover: {block, contracts}` key would name a second set. The #945 spec replaced the key with version lists; this spec keeps that and puts the tracker's state per epoch (one length), not per contract set: a set change with the same length keeps one tracker state.
- **`docs/operators/chain-switch.md` Part 1** says the new addresses can only be set with a restart after the switch. With this work they are set before the switch in the profile file; the restart moves before the switch.
- **The `ErrStakingVersions` message** ("not supported by this build (#914)") becomes false when 914-A merges; its test is replaced, not kept.

Generated with help of AI.
