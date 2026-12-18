# Playing the early-live lottery contract alongside the current one

Status: spec, 2026-12-18; implemented on `fix/1001-join-early-contract` (pull request #1005). This is a hotfix: top priority, released as v0.1.6-rc.2.

Issue: [#1001](https://github.com/crtahlin/wasp/issues/1001). This spec builds on `main` at `04ee0c577`, which includes #984 ("check the round anchor before every commit", merge `369037cd2`), and stands alone. It does not depend on [#946](https://github.com/crtahlin/wasp/issues/946), [#947](https://github.com/crtahlin/wasp/issues/947), [#948](https://github.com/crtahlin/wasp/issues/948) or [#949](https://github.com/crtahlin/wasp/issues/949). The full versioned-contract design for the switch round is the #945 spec in pull request [#998](https://github.com/crtahlin/wasp/pull/998). Section 12 states how this hotfix folds into that design later.

**How claims are labelled.**
- **Code** means checked in source, with the file, the line and the version.
- **Measured** means read from a live chain or a run, with the date.
- **Calculated** means arithmetic on code or measured values.
- **Inference** means reasoned, not checked.

wasp line numbers are at `origin/main` `04ee0c577`. Figures that the issue reports are cited as measured by the operator on 2026-12-18.

**The contract source.** Behaviour of the Redistribution, Staking and PriceOracle contracts is checked in the `ethersphere/storage-incentives` sources at tag v0.9.5 (commit `86242daa`) and tag v0.9.4, fetched read-only. It is cited as, for example, "Redistribution.sol v0.9.5 406". The Staking and PriceOracle sources are identical at the two tags (code: `diff`). This spec does not check that the deployed bytecode was built from that tag. The deployed contract's ABI is the ABI module v0.9.5's (code, the #945 spec). So "code" on contract behaviour means "code at the tag".

**Terms used in this spec**
- **Old contract**: the mainnet Redistribution contract wasp plays today, 0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d (ABI v0.9.4). `main` compiles it in from `abi.MainnetRedistributionAddress` of ABI module v0.9.4 (`pkg/config/chain.go` 87).
- **New contract**: 0xf33A7b949C077b5c88534180B84876E07F8A4d06 (ABI v0.9.5). Upstream Bee v2.8.4 makes it the contract of every round from round **S** = 329983 on (the #945 spec, section "The switch").
- **Early player**: an overlay that commits on the new contract before S. The term describes only what the overlay does on chain. It says nothing about who runs it or why: it can be one operator's node, several operators' nodes, or honest operators who moved early with nodes at the proper depth.
- **Block-in-round**: `block mod L`. With L = 152, the commit phase is blocks 0 to 37, the reveal phase 38 to 75 and the claim phase 76 to 151 (chain profile spec, section 5.1).
- **Main play**: the node's play on the old contract, exactly as `main` plays it today.
- **Lane**: the part of the node that plays the new contract under this rule. It has its own state key, sample, commit, reveal and claim.
- **Join**: the lane commits on the new contract in a round before S.
- **Stake density**: `stake * 2^(depth - height)`, the weight a reveal carries in the contract's truth and winner selection (code, Redistribution.sol v0.9.5 406 and 917-952).
- **Truth**: the reserve commitment hash and depth that the contract selects among a round's reveals. A reveal "disagrees" when its hash or depth differs from the truth.
- **Freeze**: `Staking.freezeDeposit(owner, time)` sets the owner's `lastUpdatedBlockNumber` to `block + time` (code, Staking.sol v0.9.5 211-218). While `lastUpdatedBlockNumber >= block - 2 * 152`, both `commit()` and `isParticipatingInUpcomingRound()` revert with `MustStake2Rounds()` (code, Redistribution.sol v0.9.5 302-304 and 837-839). So a frozen owner can play again `time + 304` blocks after the freeze.
- **Precedence**: the new contract comes first for this node's sample in a round (section 4).
- **rc.1, rc.2**: wasp v0.1.6-rc.1, the current pre-release, and v0.1.6-rc.2, the release this hotfix ships in.

## Summary

Since 2026-12-17, other overlays commit and claim on the new contract before the switch round. Both contracts call one PriceOracle, and that oracle allows one price adjustment per round. So in each round, the first claim mined on either contract takes the round, and a claim on the other contract reverts with `PriceAlreadyAdjusted()`. wasp plays only the old contract. In those rounds its wins cannot be claimed.

This hotfix adds an opt-in lane. Before S, the lane plays the new contract in a round R when both of these hold:
- the node is selected on the new contract for R;
- another overlay commits on the new contract in R by a watch block.

The lane reveals and claims with the same honesty checks as the main play. Its purpose is honest play where the round's value is. **It never aims to freeze anyone.** A freeze follows only from the contract's own rule against a reveal that disagrees with the truth. An early player whose sample agrees is never frozen by a join.

The new contract's address and its v0.9.5 ABI are compiled in as wasp-owned constants of the lane. `go.mod` is not changed, so the ABI module trap of #945 cannot occur and the protocol-freeze lock does not change. With the setting off and no lane round owed or claimable, the main play stays byte-for-byte unchanged, with one exception: the revert table gains `PriceAlreadyAdjusted()`, so the main play also stops retrying a claim that cannot succeed (section 7). With the setting on, two more things change in the main play, both bounded: the sample order under precedence (section 4) and the claim order when both plays won (section 7). The lane exists only when its setting is on, or when its own state key holds a lane round that is still owed or claimable. The lane turns off at round S, because from S on the switch is the work of #945.

## Problem

### Measured situation

**Table: play on the two mainnet contracts in the 24 hours to 2026-12-18 06:45 UTC (measured by the operator on 2026-12-18, from the issue)**

| Contract | Reveals | Rounds claimed | xBZZ paid from the postage pot |
|---|---|---|---|
| v0.9.4 (old) | 550 | 45 | 905.12 |
| v0.9.5 (new), one overlay | 75 | 68 | 1,370.61 |

These figures were measured by the operator on 2026-12-18:
- Of the rounds with reveals on the old contract, 82 of 84 were claimed in rounds 327721 to 327804. In rounds 327889 to 327944, only 9 of 56 were.
- In rounds 327911 to 327934, the new contract's claim was mined first in 22 of 24 rounds.
- On the operator's wasp nodes (rc.1), five won rounds were not claimed after 2026-12-17 10:06 UTC: 327853, 327861, 327866, 327910 and 327937. Each claim loop ended after 68 attempts with "claim not sent in the claim phase ... gas estimate reverted: execution reverted".
- A dry-run `claim` at block-in-round 80 of rounds 327910 and 327937 returns `PriceAlreadyAdjusted()`.
- The new contract holds `PRICE_UPDATER_ROLE` on the PriceOracle and `REDISTRIBUTOR_ROLE` on the PostageStamp and Staking contracts. The #945 spec measured the same on 2026-12-17.

**Measured for this spec** on 2026-12-18, with read-only `eth_getLogs` on a public Gnosis endpoint. The read took every `Committed` event of the new contract, from its deploy block 49735535 to block 49848947 (round 327953):
- The first commit is in round 327830.
- From round 327830 to round 327953, 84 of 124 rounds have a commit, all from one overlay.
- Consecutive rounds with a commit form runs of 1, 4, 17, 3, 1, 54 and 4 rounds. The gaps between the runs are 21, 1, 1, 12, 3 and 2 rounds.
- The block-in-round of the 84 commits: 2 for 73 of them, 3 for 5, 1 for 4, 7 for 1 and 36 for 1.

This spec does not describe how that overlay is selected so often, and it does not name the overlay.

### Why the old contract's wins are lost

**Code** (Redistribution.sol v0.9.5 492-574, PriceOracle.sol v0.9.5 102-151):

1. `claim()` first runs `winnerSelection()`.
2. `winnerSelection()` applies the round's freezes and then calls `OracleContract.adjustPrice(...)`.
3. `adjustPrice` reverts with `PriceAlreadyAdjusted()` when `currentRound() <= lastAdjustedRound`. Otherwise it sets `lastAdjustedRound`.
4. The revert propagates, so the whole claim transaction reverts. The winner is not paid, and **no freeze of that round is applied on that contract**.

Both contracts name the same oracle (measured for #945 on 2026-12-17). So the first claim mined in a round, on either contract, uses that round's only adjustment. The selector of `PriceAlreadyAdjusted()` is 0x08a5cb4c (code: the keccak of the signature, and the PriceOracle ABI in ABI module v0.9.5).

wasp classifies reverts with a table of Redistribution errors (`pkg/storageincentives/redistribution/estimaterevert.go` 60-101). The PriceOracle error is not in that table. So the claim loop logs a bare "execution reverted" and asks again at every block until the phase ends (`phasetx.go` 341-372). That hid the cause for a day.

### Facts from the contract source that the design rests on

**Table: contract behaviour this spec relies on (code at storage-incentives v0.9.5 unless stated)**

| Fact | Where |
|---|---|
| `isParticipatingInUpcomingRound(address _owner, uint8 _depth)` answers whether the owner's overlay is in proximity of `currentRoundAnchor()` at `depth - height`. It reverts with `WrongPhase()` in the reveal phase, and with `NotStaked()` or `MustStake2Rounds()` | Redistribution.sol 825-844 |
| Each contract has its own `seed`, updated at the first reveal of a round from `block.prevrandao` | 669-670, called at 380 |
| `commit()` does not check proximity. The proximity check is in `reveal()` (`OutOfDepthReveal`) | 291-354, 388-391 |
| Event `Committed(uint256 roundNumber, bytes32 overlay, uint8 height)`, with no indexed field | 353; ABI module v0.9.5 |
| A reveal's stake density is `stake * 2^(depth - height)` | 406 |
| The truth is chosen among the round's reveals, each with probability proportional to its stake density. So a hash wins with the share of stake density that revealed it | 917-952 |
| The winner is chosen among the reveals that match the truth, by stake density | 507-543 |
| A disagreeing reveal is frozen for `penaltyMultiplierDisagreement * 152 * 2^truthDepth` blocks when `block.prevrandao % 100 < penaltyRandomFactor`. A commit without a reveal is frozen for `penaltyMultiplierNonRevealed * 152 * 2^truthDepth` blocks. The source defaults are 1, 2 and 100 (always). The values are private and settable with `setFreezingParams`, so they are not exposed by the ABI; they were read from storage (`eth_getStorageAt`, slot 8): 1 and 2 on both contracts (measured, 2026-12-18) | 145-147, 545-565, 640-652 |
| No stake is slashed: the `slashDeposit` call is commented out | 559-560 |
| `claim()` pays `winner.owner` through `PostageStamp.withdraw`, whoever sends the claim | 481-487 |
| A second claim of a round on the same contract reverts with `AlreadyClaimed()` | 503-505 |
| A frozen owner cannot change its stake or overlay (`manageStake` reverts with `Frozen()`). A new owner must stake at least `MIN_STAKE * 2^height`, with `MIN_STAKE` = 1e17 base units. It can commit only once `lastUpdatedBlockNumber < block - 304` | Staking.sol 45, 121-160; Redistribution.sol 302-304 |
| Committed stake cannot be withdrawn, except a surplus, unless the contract is paused (`migrateStake`) | Staking.sol 182-206 |

The issue labels four claims as inference. This is what the source shows:
- **Truth weighted by stake density.** Code, as in the table above.
- **The freeze length.** The formula and the defaults are code. The deployed multipliers are not exposed by the ABI; read from storage (`eth_getStorageAt`, slot 8, 2026-12-18), they are 1 and 2 on both contracts (measured). The operator measured 152 x 2^10 blocks on the fleet in October, which fits multiplier 1 at truth depth 10.
- **`claim()` pays the winner whoever sends it.** Code. wasp already relies on this (`agent.go` 930-935, #851).
- **`isParticipatingInUpcomingRound(owner, depth)`.** Code.

## Hypothesis

Before S, whichever claim is mined first in a round, on either contract, decides that round. A wasp node that plays honestly only on the old contract therefore loses every round in which another overlay's new-contract claim comes first.

Suppose the node also plays the new contract in rounds where it is selected there and someone else already plays it. It then competes for those rounds on the same terms as every other player. It reveals its true sample, and the contract's own rules pick the truth and the winner by stake density.

The node does not create such rounds. It never commits on the new contract unless another overlay already did in that round. If it did, it would itself become an early player and cost the old contract's winner the round.

Two findings from the contract source limit what joining achieves:

1. **A freeze happens only inside a claim that is mined successfully.** `winnerSelection()` applies the round's freezes and then calls `adjustPrice`. A claim that reverts, for example with `PriceAlreadyAdjusted()`, applies none of them (code). So a disagreeing reveal on the new contract is frozen only when a new-contract claim is the first claim mined in that round. That claim races every old-contract claim. Whether the freeze happens is decided by chance and block timing, not with certainty (inference from the code). This spec does not aim at freezing anyone. The finding matters because joining cannot be relied on to stop early play.
2. **In a joined round, the early player's own claim can revert. The round's single price adjustment then reopens to a race.** When this node joins and the truth is its hash, the winner is chosen among the reveals that match that hash. A claim that carries another sample's proofs then fails the inclusion proof against `winner.hash` with `InclusionProofFailed` (code: Redistribution.sol v0.9.5 578-633). That the early player's proofs do not match is inference: it holds when the early player's hash disagrees with the truth. The round's adjustment then goes to whichever claim is mined first, this node's new-contract claim or the old contract's winner's claim. So in a joined round the old contract's claim is not worthless, and skipping the old contract in such a round (section 4) has a cost above zero.

## Design

### 1. The rule

When `redistribution-join-early-contract` is true, the node keeps the main play exactly as today. It also starts the lane on mainnet (chain ID 100), for commit rounds R < 329983. The lane plays the new contract in round R when both of these hold:

1. **Selected on the new contract.** `isParticipatingInUpcomingRound(owner, committedDepth)` on the new contract, read in R-1's claim phase, is true. It is the same play check as the main play's (`agent.go` 1016), sent to the lane's contract. The new contract has its own seed, so this selection does not depend on selection on the old contract (inference from the code: separate seeds, updated in different blocks).
2. **Another overlay plays it in R.** The new contract has a `Committed` event that meets all of these:
   - its `roundNumber` is R;
   - its `overlay` is not this node's overlay;
   - it was mined in a block of round R whose block-in-round is at most `redistribution-join-early-watch-blocks`, by default the largest valid value for the round length in use, L/4 - 5 (33 at L = 152), computed from the round length and not fixed; unset and an explicit 0 both mean that computed value, and an explicit 0 is accepted;
   - it is at least 2 blocks deep: the head is at least 2 blocks past the block it was mined in.

   The depth rule guards against a short reorganisation of the chain that removes the commit after the lane has seen it. It delays a join by 2 blocks: a commit mined at block-in-round 2 counts from block-in-round 4. The depth is a fixed constant, not a setting. A pinned re-read of the block by hash before signing was the alternative; the depth rule is simpler and needs no extra read. The residual risk is in section 9 (J5).

   The condition matches **any** overlay other than the node's own. It never matches a remembered overlay or owner.

When both hold, the lane commits on the new contract in R with its own sample, and owes the reveal there as for any commit. The main play in R is not affected, except by the sample order of section 4 and the claim order of section 7.

**The lane never commits on the new contract in a round where condition 2 did not hold.** That includes rounds with precedence (section 4), and rounds where the lane holds a sample. A commit there would make the node itself an early player. In a round no other overlay plays on the new contract, its claim could be the first one mined, and the old contract's honest winner would then lose the round to `PriceAlreadyAdjusted()`. Other wasp nodes would also count its commit as condition 2. The lane's sample for that round is dropped and counted as a skip with reason `no_other_commit`.

**No self-trigger.** A wasp node commits on the new contract only after another overlay did. So two wasp nodes can never start new-contract play between themselves, even two nodes of one operator in one neighbourhood: each waits for a commit that neither sends first.

**Reads.** All reads go to the chain backend the lottery already uses.

- **The round log read.** Each round, in its reveal phase, the lane reads the new contract's `Committed` events with `eth_getLogs`:
  - `address` is the new contract;
  - `topics[0]` is the `Committed` topic, 0xaadc88121471799d39ee2bbe1dd30a4ab57510e2a33bd6e537de5fafd2daa886 (code: the keccak of `Committed(uint256,bytes32,uint8)`);
  - the range is the round's commit phase, `[r*L, r*L + L/4 - 1]`.

  The fields are not indexed, so the lane decodes `roundNumber` and `overlay` from the log data. It keeps, in memory only, the set of other overlays per round for the last 64 rounds.
- **The backfill at start.** At start the lane does the same read once over the last `max(N, 1)` rounds.
- **The watch read.** This read runs only in a round R where the lane holds a sample for R. The lane reads `[R*L, head]` at each new head from block-in-round 0. It stops when condition 2 holds, or when the head passes the watch block by 2 blocks, the depth a commit at the watch block needs. A commit seen at the watch block W counts at W + 2, and the lane's own commit can be mined at W + 3 at the earliest; the contract accepts commits up to block-in-round L/4 - 2 (36 at L = 152). So the valid range of the watch block is 1 to L/4 - 5, which is 33 at L = 152. A matching log mined after the watch block does not satisfy condition 2. Such a round is a skip with reason `watch_window_over`.

**Failed reads.** A failed read never blocks or delays the main play. The lane runs in its own goroutine, and the main play never waits for it, with two bounded exceptions: the sample order under precedence (section 4), and the claim wait of section 7.
- A failed watch read is tried again at the next head.
- If no watch read succeeded before the head passed the watch block, the round is a skip with reason `rpc_error`.
- A failed round log read leaves that round without evidence. For precedence, it counts as no commit seen, which gives the safe default: the old contract comes first.
- A failed backfill is logged once and counted.

**Phase limits.** The contract accepts a commit up to block-in-round L/4 - 2 (36 at L = 152) and refuses one in the last commit block, `PhaseLastBlock()` at L/4 - 1 (code, Redistribution.sol v0.9.5 318-320). The lane commit's first send comes no later than block-in-round L/4 - 3 (35), judged from the node's estimated block; after that the round is a skip with reason `sample_late`. The lane passes `sendInPhase` the deadline `revealStart(R) - 2`, which is block R*L + L/4 - 2, so it does not replace its commit after the last block a commit is accepted in (`agent.go` 1333 is the main commit's call, with `revealStart(R)`). Before its first send, the lane also waits for the main commit of R on the shared nonce sequence (section 9, J11). A lane commit that is still pending when the commit phase has ended can never succeed; the reveal guard may then cancel it like any other blocker of the owed main reveal, although it is a lottery transaction (section 9, J11). Within those limits the lane commit goes out as soon as both its sample and condition 2 are ready.

**The blind spot at the end of the commit phase.** An early player can hold its commit back to the end of the commit phase. Waiting costs this node nothing: its lane sample is ready before the commit phase (section 4), and the main play never waits for the watch. So the default watch block is the largest that can still be answered. The rest cannot be answered: a commit mined at block-in-round L/4 - 4 to L/4 - 2 (34 to 36 at L = 152) counts only 2 blocks later, and the lane's own commit then needs one more block, past the last block the contract accepts. Measured on 2026-12-18: 1 of the 84 commits came at block-in-round 36. In such a round the lane does not join (skip reason `watch_window_over`), and the early player's claim most likely takes the round, so the old contract's claim most likely reverts that round (section 9, J17).

**Where the lane runs.**
- The lane runs only on chain ID 100, with the compiled-in constants of section 5. On a test chain it runs only when both test overrides of the Configuration section are set.
- On Sepolia (chain ID 11155111) it does not apply. Sepolia's switch (round 81023) is past, so its new contract is already the contract of the round, and joining it "early" has no meaning. Playing the Sepolia contract that `main` still plays is #945's work. The test overrides are therefore refused on Sepolia as on chain 100 (section 5, "Start refusals").
- When the main play's contract address equals the lane's address, for example through a profile override, the lane stays off with one warning. Otherwise the node would play one contract twice.
- In every case where the lane is off, the node logs one info line at start, and the lane reads nothing.
- **An owed lane round overrides every one of these cases, on the same chain.** When `redistribution_join_early_state` holds a round that is still owed, the node builds the lane Revealer and sends that reveal, whatever the setting, the overrides, an equal main address, or a round at or past 329983. It then also claims that round if it won. No reads, samples or commits run in that case. The contract of the reveal comes from the owed-reveal routing of section 5, not from the settings. The same holds for a revealed lane round whose claim phase is still open: the lane is built for its claim only. "Owed" uses the deadline the main play uses (`Revealer.OwedAtStart` and `stillOwed`): a round with a commit key, no reveal, and a reveal phase that has not ended, judged from the last block seen at the start. A round past that deadline is no longer owed and does not build the lane.
- **The chain must match.** The lane stores the chain ID next to `Contract`, in the same synced write as the commit key (section 5). An owed lane reveal is sent only when the endpoint's chain equals the stored chain. On a mismatch the node does not start the lane's early reveal and adds a pending refusal worded as the main play's (`node.go` 2548): "a reveal is owed on chain C for round R and must be mined by block B, but the blockchain rpc endpoint is on chain E; point the node at chain C before then". This mirrors the main play, which refuses on a chain mismatch (`node.go` 2546-2551, `planLottery`). Test `TestLaneRevealAfterRestart` covers each case, including a round stored on chain 100 with the endpoint on chain 11155111: nothing is sent and the start is refused. A revealed lane round in its claim phase that was committed on another chain is not claimed: it is left out with one warning, and it does not refuse the start.

### 2. Several overlays on the new contract, and replacement overlays

The rule must not assume that one frozen overlay ends early play. A frozen owner cannot change its overlay (code: `manageStake` reverts with `Frozen()`). But another owner, of the same operator or another one, can stake a new overlay at any time. And overlays at the proper depth can play the new contract honestly. Therefore:

- **Any overlay counts.** Condition 2 and the precedence evidence count every overlay other than the node's own, never a particular one. Test `TestJoinAnyOverlayAfterFreeze`.
- **Several overlays in one round.** Condition 2 holds as soon as one other overlay qualifies, and the lane commits once (one commit per overlay). The truth is then chosen among all reveals by stake density, and the winner among the reveals that match it. Several overlays that reveal the same disagreeing hash raise the chance that their hash becomes the truth, to their combined stake density over the total (code formula). With k such overlays of equal density, that chance is about k times one overlay's (calculated). This raises this node's risk of disagreeing with the truth (section 9, J2).
- **A replacement after a freeze.** Suppose a new owner stakes in the claim phase of the frozen round R, at block-in-round 76 or later. It can commit only once `lastUpdatedBlockNumber < block - 304`. That is from block-in-round 77 of R+2 on, so its first commit falls in the commit phase of R+3, and rounds R+1 and R+2 have no commit from it (calculated from the code). With N = 4, precedence for R+3 looks at rounds R-1 to R+2 and finds the commit of R, so the default bridges that gap. An owner staked in advance can commit in R+1, with no gap.
- **Rotation faster than N, or overlays in several neighbourhoods.** Precedence counts commits network-wide, not per neighbourhood. Overlays that take turns, or that play in different neighbourhoods, keep the evidence present in every round where any of them commits. Condition 2 is per round. Because `commit()` does not check proximity (code), any overlay that commits on the new contract in R makes condition 2 true for every wasp node selected on the new contract for R, whatever neighbourhood that overlay is in. Section 9 lists the consequence as J13.
- **Visibility.** The gauge `bee_storageincentives_early_contract_overlays_seen` is the number of distinct other overlays in the round log reads of the last 64 rounds. It shows an operator when new overlays appear. It counts overlays and says nothing about who runs them or why. Overlays are logged only at debug level.

**Cost to an early player of replacing a frozen overlay.** The figures below describe what the contract requires, not anyone's intent.
- A new overlay needs a new owner with at least `MIN_STAKE * 2^height` of stake (code). At the lowest height that is 10 xBZZ, assuming BZZ's 16 decimals (inference: the decimals are not checked here).
- The new owner waits at least two rounds before it can commit (code).
- The stake stays committed. Apart from a surplus, it can be withdrawn only while the Staking contract is paused (code).
- A freeze blocks play for the freeze time. It does not slash (code).
- A claimed round paid 1,370.61 / 68 = 20.2 xBZZ on average on the new contract in the measured day (calculated from the operator's figures). That is about twice the minimum stake of a new overlay.

So replacing an overlay is cheap compared with what a round pays (calculated, at the measured payouts). The rule is designed to stay useful against any number of overlays until S. It is not designed to end early play.

### 3. Many honest nodes playing early

Suppose many operators move to the new contract before S, at the proper depth. Precedence (section 4) then holds in almost every round, and condition 2 holds in most rounds where this node is selected on the new contract. In effect, this node then plays the new contract first, before S, alongside them. That is intended, and it is safe:
- the node reveals only its own true sample, so it can be frozen only when that sample disagrees with the truth (section 9);
- it never starts new-contract play in a round no one else plays (section 1);
- it keeps playing the old contract wherever it is selected there and the old sample fits (section 4).

On the old contract, fewer players then remain. Its claims revert with `PriceAlreadyAdjusted()` in every round where a new-contract claim is mined first (code). It still pays in rounds where its claim is mined first. Nothing changes in how wasp plays it.

### 4. Precedence: which sample comes first

The sample for R is taken in R-1's claim phase, before condition 2 can be seen. So the order of the two samples comes from recent evidence.

**The new contract has precedence for R** when the round log reads found a commit by another overlay on the new contract in any of the rounds R-N to R-1. N is `redistribution-join-early-precedence-rounds` (default 4). R-1's commit phase closes before R-1's claim phase, so R-1 is the latest round the evidence can cover. N = 0 means the new contract never has precedence.

**Table: sample order in R-1's claim phase (design)**

| Selected for R on | Precedence | Samples, in this order |
|---|---|---|
| old only | either | old (as today) |
| new only | either | new |
| both | no | old, then new if it fits |
| both | yes | new, then old if it fits |
| neither | either | none |

**The main sample's wait under precedence is bounded.** With precedence, the main sample waits for the lane's play check and sample. The lane's play check gets two block times. When it does not answer in that time, the order falls back to the old contract first, as without precedence, and the lane's sample comes second if it fits. When the lane is not selected, the main sample starts at once. When it is selected, the main sample waits for the lane's sample and then starts only if it fits (below). Test `TestSampleOrderPrecedence` includes a play check that does not answer: the main sample comes first.

**The lane's sample is ready before the commit phase.** The lane's sample for R is taken in R-1's claim phase, the sampling window, not in R's commit phase. In every round where the node is selected on the new contract and the sample fits (below), the lane's sample is therefore stored before R's commit phase starts, and the node is ready to answer a commit by another overlay up to the watch block, however late in the window that commit comes. A sample that is not ready by the end of R's commit phase is a skip with reason `sample_late`.

**When a second sample fits.** The second sample starts only if the time from now to block-in-round `L/4 - 4` of R (34 at L = 152), at the measured block time, is at least 1.5 times the duration of the first sample of this round. The factor 1.5 and the 4-block margin are fixed constants, not settings. Rule 8 asks for a measurement before a setting, and the sample timing run of the Measurement section supplies it.
- A new sample that does not fit is skipped and counted with reason `sample_did_not_fit`.
- An old sample skipped under precedence is counted in `bee_storageincentives_early_contract_old_skipped_total`.

**How the two samples run.**
- The two samples run one after the other, never at the same time.
- Each sample has its own anchor, so each gets its own singleflight key (`sampleFlightKey`, `agent.go` 1179), and the two never merge.
- Each sample pauses eviction for its own duration, as every lottery sample has done since #649.
- Every check that guards the main sample also guards the lane sample (section 6).

**Commit only with a matching sample.**
- The main commit uses `SampleData(R-1)` from `redistribution_state`, as today.
- The lane commit uses `SampleData(R-1)` from its own key (section 5).
- Neither play ever commits the other's sample.
- A play with no sample for R sends no commit for R.

**Precedence without condition 2.** The lane holds a sample, sees no qualifying commit by the watch block, and does not commit (section 1). If the node was selected on both contracts and the old sample did not fit, it plays neither contract in R. That costs the main play of R. It happens only on a node whose two samples do not fit in one window, in a round where it is selected on both contracts and has precedence, and where no one then plays the new contract. The alternative is to commit anyway, and that would make the node an early player (section 1).

**Why N = 4.** Calculated from the measured runs:

**Table: precedence coverage by N over rounds 327830 to 327953 (calculated from the commits measured on 2026-12-18)**

| N | Commit rounds that had precedence | Rounds with precedence but no commit |
|---|---|---|
| 1 | 77 of 84 | 6 |
| 2 | 79 of 84 | 10 |
| 3 | 80 of 84 | 13 |
| 4 | 81 of 84 | 15 |
| 8 | 81 of 84 | 23 |
| 24 | 83 of 84 | 40 |

Both kinds of error matter only on a node that is selected on both contracts and whose second sample does not fit.
- A missed precedence costs a join. In that round the old claim most likely reverts, and the chance on the new contract is lost.
- A wrong precedence costs an old play, which is one neighbour's share of a round the old contract may win.

A missed precedence therefore costs more per event (inference). N = 4 is where coverage stops rising, and it bridges gaps of up to three rounds, including the two-round restake gap of section 2.

Being selected on both contracts in one round is rare. At the issue's figure of about 1 in 512 rounds per contract, it is about 1 in 262,000 rounds per node (calculated, assuming the anchors are independent).

**Decay.** Precedence needs a commit by another overlay in the last N rounds. The old contract comes first again from the round after N rounds with no other commit on the new contract. That happens when early players stop, are frozen (a frozen owner cannot commit, code), or are replaced only after a longer gap. If new overlays keep appearing (section 2), precedence stays. That is intended: those rounds are then decided on the new contract.

### 5. The lane: compiled-in contract, state, revealer and owed reveal

**The second contract, without the ABI module trap.** `go.mod` keeps `go-storage-incentives-abi` at v0.9.4. Bumping it to v0.9.5 would change `abi.MainnetRedistributionAddress` to the new contract. Every lottery transaction of the main play would then go to the new contract (the #945 spec, "The ABI module trap"). The bump would also change the protocol-freeze lock (lines 1 and 2) and pull in #946.

Instead, a new package `pkg/storageincentives/joinearly` holds wasp-owned constants, with the Wasp Authors header:

- `MainnetAddress = 0xf33A7b949C077b5c88534180B84876E07F8A4d06`;
- `MainnetUntilRound = 329983`, the first round the lane does not play;
- `RedistributionABIv095`, a copy of `RedistributionABIv0_9_5` from ABI module v0.9.5 (`abi_main/abi_v0.9.5.go` 2768). Its sha256 is `89456e5b5276592a1fe12742cf3cb9c6f869dc133f85b0e7513a78202d98abcb`, it is 31,447 bytes, and it is identical to the testnet `RedistributionABIv0_9_5_rc1` (code: computed on the module source);
- `CommittedTopic`, the event topic given in section 1.

Two tests pin the copied ABI:
- `TestCopiedABIHash` compares the ABI's sha256 with the literal above. Mutation: edit one byte of the ABI.
- `TestCopiedABIEncodesLikeMain` checks that `commit`, `reveal`, `claim`, `isWinner`, `isParticipatingInUpcomingRound`, `currentRoundAnchor` and `currentRound` have the same selectors and argument types as in the v0.9.4 ABI `main` uses. The #945 spec found the two ABIs differ only in `currentMinimumDepth()` and `OutOfDepth()`, and wasp calls neither. Mutation: drop `currentRound` from the copy.

The lane's contract is one `redistribution.New(...)` (`redistribution.go` 72-90). It uses the same overlay, owner, logger, transaction service and gas limit as the main contract, with the lane's address and the parsed copied ABI. Nothing in `pkg/config` changes.

**Watchdog and cancellation.** `SetLotteryContract` stays a single address on `main`, and is not given the second address. `IsLotteryTransaction` (`pkg/transaction/cancelreveal.go` 33-50) also returns true for a transaction marked `SelfReplacing`, and for one whose description is "commit transaction", "reveal transaction" or "claim win transaction" (`cancelreveal.go` 20). Every commit, reveal and claim through `redistribution.New` sets these (`redistribution.go` 167, 191, 215 and 236). The lane sends only through that contract, and only builds with this hotfix send lane transactions, so every lane transaction is recognised. The address check matters only for transactions stored by builds older than v0.1.4 (the #945 spec, section 3). Adding the address would change the main play's code for no case that can occur. Test `TestRevealGuardSparesLaneTransactions`: neither revealer's guard cancels the other's commit, reveal or claim. Mutation: `IsLotteryTransaction` ignores descriptions.

**What drives the lane.** The lane is the type `storageincentives.JoinEarly`, built by `node.go` and handed to the Agent with the option `WithJoinEarly`. It has no phase loop of its own:
- it gets phase transitions from the Agent's phase events, the same ones the main play uses. The Agent registers three more handlers, for the commit, reveal and claim phases, next to the main play's. The main `phaseCheck` polls on an interval (`phaseCheckInterval`) and does not see every head, so a handler can start a few blocks into its phase;
- the lane's commit handler has its own head loop: it reads the head once per block time and does the watch read at each new head (section 1). The lane Revealer's reveal and the lane's claim use the same per-block step loops as the main play's (`phaseSteps`, `sendInPhase`);
- the sample is run from the Agent's sample handler, in the order of section 4.

The lane reuses these Agent methods with a contract parameter: `isPlayingOn`, `isWinnerOn`, `waitForCommitRoundOn` and `makeSampleOn` (the main play calls them with its own contract, so its behaviour is unchanged). It reuses without a parameter `wrapCommit`, `skipBehindBlockedNonce`, `overlayMayPlay`, the round tracker and block order checks, and the batch expiry. It keeps its own state (`JoinEarly.state`) instead of taking one as a parameter. In the reveal-and-claim-only mode, the same Agent handlers run the lane's reveal and claim, and the lane Revealer's early reveal sends an owed reveal at start; the lane purge runs when the lane is built and then in every reveal phase, so a missed or leftover round does not rebuild the lane at every start.

**A separate state key.** The lane keeps its per-round data under a new state-store key, `redistribution_join_early_state`. It uses the same `Status` JSON shape as `redistribution_state`, of which the lane uses only `RoundData` and `SampleDuration`. `RoundData` gains two fields:

```go
// Contract is the contract a lane commit of the round went to, written in
// the same synced write as the commit key. Never set in redistribution_state.
Contract *common.Address `json:"Contract,omitempty"`
// ChainID is the chain of that commit, written in the same synced write.
ChainID *int64 `json:"ChainID,omitempty"`
```

Both are pointers with `omitempty`, so `redistribution_state` stays byte-identical to today's while the field is unset, and the main play never sets it. Test `TestMainStateBytesUnchanged` compares a stored main status with a golden value of today's format. Mutation: a non-pointer `common.Address`, which writes `"Contract":"0x000..."`.

The separate key is what makes a rollback safe. rc.1 and `main` read and write only `redistribution_state`, `redistribution_chain` and `redistribution_highest_head` (code; the #945 spec, section 4). No build without this hotfix reads or writes `redistribution_join_early_state`. An older build that re-saves the status drops any field it does not know. That is why the lane has its own key and adds no fields to the main status (`chainstate.go` 16-19 gives the same reason for `redistribution_chain`).

The lane state has its own constructor, `NewJoinEarlyState(main, contract, chainID)`; `NewRedistributionState` is unchanged and keeps `redistribution_state`. The key is a field of `RedistributionState`. The lane state reads the current block, round and phase from the main state instead of storing its own, so `Pending`, `WaitBudget` and the purge see the same head. The lane's `purgeStaleRoundData` uses the main state's round and the lane revealer's `stillOwed`. Test `TestLanePurgeKeepsOwed`. Mutation: the lane purge uses its own round, which is never set.

**A second Revealer.** The lane has its own `Revealer` on the lane state and the lane's contract. It shares these with the main Revealer:
- the transaction service, so one nonce sequence;
- the round tracker;
- the block order;
- the startup round length;
- the step block time;
- `cancel-at-remaining-blocks`.

Every per-round structure is per instance: `inProgress`, the singleflight, `commitGoneAt`, `startupRounds`, and the late, last-chance and revert logs. So a main commit and a lane commit in the same round never collide.

**The shared block order.** The lane Revealer has `order` set to the main Revealer's block order (`NewSibling`), because `stillOwed` and the step-back reveal read it. It does not call `UseBlockOrder`, so it does not register itself twice; `NewJoinEarly` registers, through #984's appending setters (`blockorder.go` 172-184), the lane Revealer's `startStepBackReveal` and the lane state's `markUnchecked` for a step back, and the lane state's `markUnchecked` for a forward jump. So a step back starts both step-back reveals. Heads reach the shared block order from the Agent's phase check and from both Revealers' head reads (`realHead`, `stepRealHead`), which all call `Observe` on it. Test `TestLaneStepBackStartsBothReveals`: a step back with an owed main reveal and an owed lane reveal starts both step-back reveals and makes the lane's sample and key unchecked. Mutation: the lane not registered on the block order.

The lane Revealer never calls `SetChain`, so its `recordChain` does nothing (`revealer.go` 450-453), and it never writes `redistribution_chain`. The main record keeps the old contract's address and the round length, as today. For a restart, the lane uses the main plan's startup round length (`node.go` 893). On chain ID 100 that length is 152 (`main`'s compiled-in length). Test `TestLaneDoesNotWriteChainRecord`. Mutation: call `SetChain` on the lane Revealer.

**The lane's owed reveal.** A lane reveal of round r goes:
1. to the `To` of the stored transaction `CommitTx(r)` in the lane state, when that transaction is in the transaction store;
2. otherwise to `RoundData(r).Contract`.

The target is one of these two. When the target equals the lane's contract, the reveal is sent through it. Otherwise it goes through a contract built for that address with the copied ABI. The lane Revealer resolves this per-round contract once per reveal step and uses it for every contract call of that step. Today the only such call is `Reveal` (`revealer.go` 895). Its revert is decoded by that same contract (`revertName`, `redistribution.go` 380), and the revert's class, including `AlreadyRevealed()`, comes from the selector table, which does not depend on the ABI (`revealEstimateReverted`, `revealer.go` 922; `estimaterevert.go` 109-119). `Contract` is written in the same synced write as the commit key, so a lane round with a key always has a target. A lane reveal never goes to the old contract. Test `TestLaneOwedRevealTarget`. Mutations: reveal through the main contract; skip step 1; skip step 2.

**When the lane is built.** The lane is built when the setting is on and the chain qualifies (section 1). It is also built, whatever the setting, the chain, the overrides or the round, in two cases (section 1, "An owed lane round overrides"):
- `redistribution_join_early_state` holds a round that is still owed, by the deadline of section 1, on the endpoint's chain;
- it holds a revealed round whose claim phase has not ended, by the last block seen, so a won lane round is still claimed after a restart in its claim phase with the setting off.

In both cases only the lane Revealer and its claim run: no reads, no samples and no commits. Its contract for a reveal comes from the owed-reveal routing; its contract for a claim is the stored `Contract` of the round. When the setting is off and no lane round is owed, nothing of the lane exists, and the node runs exactly the `main` code paths. A round already committed on the lane is revealed and, when won, claimed even after the setting is turned off, as `SetEnabled` does for the main play (`agent.go` 1421-1436). Test `TestLaneRevealAfterRestart`: the key holds an owed lane round on the endpoint's chain, and in turn the setting is off, an override is refused, the main address equals the lane's, and the round is past 329983; in each case the early reveal sends that reveal to the round's stored contract. A round stored on chain 100 with the endpoint on chain 11155111 sends nothing and refuses the start. A round past its reveal deadline does not build the lane. A second case restarts in the claim phase of a revealed, won lane round with the setting off, and the claim is sent. Mutations: build the lane only when the setting is on; build it only on a qualifying chain.

**Start refusals.** A start refusal must never come before the early reveal. Today wasp raises every start refusal after the early reveal has started: the chain profile's refusals are carried into `NewBee` as `ChainProfileRefusal` and `ChainProfileLotteryRefusal` (`cmd/bee/cmd/chainprofile.go` 87-88) and raised after `startRevealer` (`node.go` 907, 932-937 and 1036-1049). The join-early settings follow the same rule:
- every refusal from a join-early setting is collected as a pending refusal, like `ChainProfileLotteryRefusal`. The refusals are: `redistribution-join-early-precedence-rounds` above 64; only one of the two test overrides set; a test override on chain 100 or on chain 11155111;
- `cmd/bee` parses the five keys without checking them, so it never exits before `NewBee`;
- the refusal is raised only after both revealers' early reveals have started and the paired guard is registered in `b.revealGuard`;
- the pair forwards `SetMinWaitBlockTime` to both revealers, because `node.go` 934 and 1048 set it on the main Revealer only;
- with a refusal, the lane is built only for an owed lane round (section 1), never for play;
- the join-early refusals join `pending` after `planLottery` (on the hotfix branch: `startRevealer` at `node.go` 911 and the `startJoinEarly` call at 915), so the main Revealer's contract address (`revealerContractAddress`) and its refused-start handling are decided exactly as without the hotfix.

**The precondition `runsLottery`.** The lane exists only on a node that runs the lottery: `runsLottery := o.FullNodeMode && !o.BootnodeMode && o.EnableStorageIncentives` (`node.go` 866 on the hotfix branch, 862 on main). With storage incentives disabled, no lane is built, and an owed lane reveal is missed, exactly as an owed main reveal is today.

Test `TestJoinEarlyRefusalAfterLaneReveal` (`pkg/node`): precedence-rounds 65 and an owed lane round in the state; the start is refused, and the owed lane reveal is sent before the refusal returns. Mutation: raise the refusal before the lane Revealer starts.

**Early reveal, stop wait and API.**
- `node.go` starts the lane Revealer's early reveal next to the main one (`startRevealer`, `node.go` 2145-2150).
- When the lane exists, `Bee.revealGuard` (`node.go` 141-150) becomes a pair over both revealers. `Pending` reports the later deadline, `WaitBudget` the larger budget, and `Wait` waits for both concurrently. `BeginShutdown`, `SetMinWaitBlockTime` and `Close` reach both.
- When the lane does not exist, the guard is the main Revealer, as today.
- `GET /redistributionstate` (`pkg/api/redistribution.go` 74; `agent.go` 1397) reports `revealPending` true when either revealer is pending, with the later `safeToRestartAfterBlock`.

Test `TestStopWaitsForBothReveals`. Mutation: the guard holds only the main Revealer.

**The lane's anchor check is #984's.** Since #984 (merge `369037cd2`), the main play reads the round's anchor before every commit and compares it with the sample's (`readRoundAnchor`, `agent.go` 655): the read is `currentRoundAnchor()` pinned at block R*L, made again on another endpoint when the endpoint in use fails, once per block time until phase block L/8. A sample taken against another anchor is dropped and not committed; a sample that is **unchecked** and whose anchor cannot be read is not committed either. A stored commit key that is unchecked and whose stored anchor (`CommitAnchor`) differs is settled by `settleStaleKey` (605) through `Revealer.checkStaleKey` (`revealer.go` 532), which asks the contract with `EstimateCommit`.

The lane runs exactly that check, with its own contract and Revealer as parameters, before every lane commit: `readRoundAnchorOn(ctx, laneContract, R)` and `settleStaleKeyOn(ctx, laneRevealer, R, ...)`. The hotfix adds these two forms, and the main play calls them with its own contract and Revealer, so its behaviour is unchanged. So:
- the lane state keeps its own unchecked sets (`uncheckedSamples`, `uncheckedKeys`), filled at start for every lane round it loads, as #984 does for the main state;
- `markUnchecked` of the lane state is registered on the shared block order for a step back and for a forward jump (`BlockOrder.setOnStepBack` and `setOnJump`, `blockorder.go` 172-184, which append);
- a lane commit key is stored with its `CommitAnchor`, in the same synced write (`setCommitKey`, `redistributionstate.go` 435);
- `checkStaleKey` goes through the lane Revealer, so `EstimateCommit` reaches the new contract.

"Unchecked" is #984's term, used here for the lane as for the main play: a lane sample or key is unchecked when it was loaded at start or held across a step back or a forward jump, and is trusted once this run wrote it or the anchor matched.

The premise is code: on one contract, the anchor read in R-1's claim phase equals the one read in R's commit phase. In the claim phase `currentRoundAnchor()` answers `nextSeed()`, and in the commit phase it answers `currentSeed()`. With the current round one higher, both compute the same value from `seed` and `currentRevealRound`, which change only in `reveal()`, and no reveal phase lies between the two reads (Redistribution.sol v0.9.5 669-670, 705-731, 769-785). The local-chain run confirms it (P3).

Test `TestLaneAnchorCheck`:
- another anchor: the lane sample is dropped and no commit is sent;
- the same anchor: the lane commits;
- the read fails for a sample this run took: the lane commits, as the main play does;
- the read fails for an unchecked sample: no commit;
- the read fails after a forward jump of the shared block order: no commit;
- the step-back case is `TestLaneStepBackStartsBothReveals` (below).

Mutations: skip the comparison; commit an unchecked sample whose anchor was not read; read the anchor on the main contract; do not register the lane state on the block order.

### 6. The lane plays with the same checks as the main play

The lane's only stake risks to this node are its own reveal disagreeing with the truth, and a missed lane reveal. So the lane runs every check the main play runs before a sample and before a commit. The lane reads the same node state, and every contract call goes to the new contract.

**Table: checks before a lane sample and a lane commit (code: the main play's checks in `agent.go`)**

| Check | Main play | Lane |
|---|---|---|
| frozen (shared Staking contract) | `handleSample` 1055 | the same read; one freeze stops both plays |
| redistribution disabled | 1065, 441 | the same |
| round structure stopped or disagrees | 1071, 554 | the same tracker, and once more right before the lane commit |
| chain too young, block order | 1079-1090 | the same |
| staked overlay is the node's own | 1094, 563 | the same |
| play check | `isPlaying` 1016 (called at 1099), old contract | `isPlaying` on the new contract, same retry rules |
| evicting, not fully synced, unhealthy | 1116-1130 | the same |
| funds | `HasEnoughFundsToPlay` | before the lane sample, the same check; before the lane commit, the check for two plays when the main play committed in R (below) |
| depth | `committedDepth` read once before the sample | read again before the lane sample, with the same radius-increase check after it (`agent.go` 1160) |
| anchor | #984: `readRoundAnchor` before every commit (`agent.go` 655), and `settleStaleKey` for an unchecked stored key (605) | the same functions with the lane's contract and Revealer as parameters (section 5) |
| contract round | `waitForCommitRound` 780, through `mayCommit` 547 | the same, reading the new contract's `currentRound()` |
| blocked nonce | `skipBehindBlockedNonce` 735 | the same, for the lane commit and claim |

**Funds for two plays.** `HasEnoughFundsToPlay` (`agent.go` 1469) takes no parameter and checks the balance against `minTxCountToCover` lottery transactions at the current price. It gets an internal form, `hasEnoughFundsFor(ctx, plays)`, which multiplies that minimum by `plays`; `HasEnoughFundsToPlay` calls it with 1, so the main play is unchanged. Right before the lane commit, the lane asks for 2 plays when the main play has a commit key for R, and for 1 otherwise. Too little balance is a skip with reason `check_failed`.

Test `TestLaneRunsEveryCheck` is table-driven, with one case per row. Each case makes its check fail, and asserts that the lane takes no sample or sends no commit. Mutation: remove any one row's call from the lane.

### 7. Claims and the PriceAlreadyAdjusted() revert

**Claim where the play revealed and won.** In R's claim phase, each play that revealed in R asks its own contract `isWinner`, and claims there if it won. It uses its own sample's proofs and its own contract's anchor 2.

**A won lane round is claimed as any play's.** When the lane committed and revealed in R and is the winner, it claims, as a normal play would, also when no other overlay revealed on the new contract in R. That case is J13: its claim can then take the round's single price adjustment from the old contract's winner. The operator accepted that on 2026-12-18, for two reasons: the node earned the round, and an unclaimed round adjusts the price upward too far.

**The order in a joined round.** At most one claim per round can succeed across both contracts (code). The node orders its own two claims only when **both** plays won in R:
- the lane's claim is sent first;
- the main claim is sent only after the lane's claim has ended without a successful mined claim;
- the main claim waits for that outcome at most until block-in-round `L/2 + L/4` (114 at L = 152), then goes ahead.

The main claim reads the lane's winner answer without blocking. When the lane's `isWinner` has not answered by the time the main claim is ready to send, the main claim proceeds as today. It waits only when the lane has already answered that it won.

Every other round keeps today's claim timing, including every round where only one play won.

Why this order: both claims would pay the same pot, because `withdraw` empties the one PostageStamp pot (code). On the new contract this node's reveal helped decide the truth. On the old contract its win is one neighbour's share. When only the main play won, the main claim goes out as today, because the old-contract play stays unchanged.

**The revert class, in this hotfix.** `PriceAlreadyAdjusted()` is added to the existing revert table (`estimaterevert.go` 60-101), in a small separate map of PriceOracle errors that `revertSelectors` (109-119) merges in. It gets a new class, `RevertPriceAdjusted`.

The PriceOracle's revert data reaches the gas estimate of `claim()` unchanged, and the table matches selectors that it computes from signatures, not from a bound ABI. So the table decodes it.

The coverage test `TestEstimateRevert` (`estimaterevert_test.go` 36-71) iterates over the Redistribution ABI's errors only, so it stays as it is.

`revertSelectors` is keyed by selector, so every transaction whose estimate answers 0x08a5cb4c gets the class `RevertPriceAdjusted`. Only the claim path acts on it: in `phaseTx.estimateReverted` (`phasetx.go` 341-372) the case is gated on `p.name == claim`. A commit answered with it is asked again at the next block, as any other revert, and the reveal loop never ends on a revert (`revealEstimateReverted`, `revealer.go` 922). Tests: `TestEstimateRevertAskedAgain` (a commit answered with it keeps retrying) and `TestRevealPriceAlreadyAdjustedRetried`.

A claim estimate that reverts with `RevertPriceAdjusted` at two different heads, unless the PriceOracle is paused within the round, does three things:
- it ends that contract's claim loop for the round, like `errClaimedByOther`, without an error-level line;
- it logs one info line, "round's price already adjusted by a claim on another contract; not claiming here";
- it counts `bee_storageincentives_claim_price_adjusted_total{contract="current|early"}`.

The first such answer is logged at debug level and asked again at the next head. Requiring two heads costs one estimate call and covers a short reorganisation that removes the other contract's claim.

**A paused oracle.** `adjustPrice` reverts with `PriceAlreadyAdjusted()` only while the oracle is not paused (code: PriceOracle.sol v0.9.5 102-114). So before a claim ends on it, the claim reads `OracleContract()` on its redistribution contract and `isPaused()` on that oracle. While the oracle reports paused, or the read fails, the revert is not final and the claim is asked again at the next block. Test `TestPriceAlreadyAdjustedWhileOraclePaused`. Mutation: ignore the pause.

A commit or reveal cannot get this revert in practice, because only `winnerSelection` calls the oracle (code). If one does, it keeps retrying (above), and the reveal loop never ends on a revert (`estimaterevert.go` 64-66).

**Effect on the main play, with the setting off or on.** This is the one change to the main play. Today, a won old-contract round lost to a new-contract claim retries its gas estimate at every block until the claim phase ends. That was 68 attempts in the lost rounds (measured by the operator), then "claim not sent ... execution reverted" at error level. Estimates send no transaction, so no gas is lost today (code: the claim is not broadcast while its estimate reverts). The change has these effects:
- the loop stops at the second estimate, on a later head;
- about 66 `eth_estimateGas` calls fewer per such round, calculated from the 68 attempts;
- an info line that names the cause;
- a counter that shows how often it happens.

Whether a claim is sent is unchanged. Nothing changes in rounds without this revert. The revert holds for the rest of the round (code: `currentRoundNumber <= lastAdjustedRound`), so stopping cannot miss a claim that would succeed later.

Test `TestPriceAlreadyAdjustedEndsClaim`: estimates reverting with data 0x08a5cb4c at two heads end the claim loop with the info line and the counter, and send no transaction; a single such answer followed by a passing estimate sends the claim. Mutations: class `RevertRetry`; end on the first answer.

Test `TestClaimOrderBothWon`:
- both plays won: the lane claim is sent first;
- the lane claim is mined: the main claim is not sent;
- the lane claim's estimate reverts with `PriceAlreadyAdjusted()`: the main claim is sent;
- only the main play won: its claim is sent at the claim phase start, as today;
- the lane's winner check has not answered: the main claim is sent at once.

Mutations: main claim first; main claim sent after a mined lane claim; the main claim waits when only it won.

### 8. The switch round

The lane plays only commit rounds R < `MainnetUntilRound` (329983). Its last possible commit is in round 329982. That commit's reveal falls in that round's reveal phase, so no lane reveal is owed at the switch.

**Table: lane activity around the switch (design)**

| Round | Main play (this hotfix, without #947) | Lane |
|---|---|---|
| 329981, claim phase | samples for 329982 with the old anchor | may sample for 329982 (condition 1) |
| 329982 | plays the old contract, as `main` does | may commit, reveal and claim for 329982; takes no sample for 329983 |
| 329983 and later | plays the old contract, as `main` does | none: no reads, no samples, no commits |

The hotfix does not perform the switch. From round 329983 on, the main play of a build without #947 still sends to the old contract. That is the #945 problem, and only the #947 release solves it (#951 plans that release for before the switch).

The lane deliberately stops at 329983 instead of standing in for the switch. After S, condition 2 would hold in nearly every round. The lane would then be the node's real play, without #945's owed-reveal rule and anchor check across the switch, and with the main play still committing on the old contract.

With the setting still on from round 329983, the node logs one info line: "join-early has nothing to do after round 329983".

### 9. Stake risks

These are the paths by which the lane could freeze this node's stake, lose a reward, or change the main play. Freeze lengths use the source defaults.

**Table: stake risks of the join rule**

| # | Path | What happens | Covered by |
|---|---|---|---|
| J1 | this node's lane reveal disagrees with the truth: a wrong anchor, an incomplete reserve, a depth mismatch | disagreement freeze, `152 * 2^truthDepth` blocks (code). The main self-protection risk; the same risk the main play carries | section 6, every main check; the lane's anchor check; the radius-increase check; `TestLaneRunsEveryCheck`, `TestLaneAnchorCheck`; local-chain P3 and P5 |
| J2 | another overlay's disagreeing reveal becomes the truth | this node's reveal counts as disagreeing and is frozen for `penaltyMultiplierDisagreement * 152 * 2^d` blocks, with d the depth the truth reports. The truth is chosen by stake density, `stake * 2^(depth - height)`, so an early player with a large stake, or one that reports a high depth, can be the truth with a chance near 1 in a joined round where it disagrees with this node (calculated from the code formula). **The freeze is per owner on the shared Staking contract, so it also stops the main play on the old contract for the whole freeze.** Measured on 2026-12-18 (read-only, rounds 327800 to 327961): every reveal on the new contract reported a depth far below this node's, at minimum stake; `penaltyMultiplierDisagreement` is 1 and `penaltyMultiplierNonRevealed` is 2 on both contracts (measured by storage read, `eth_getStorageAt`, slot 8, 2026-12-18). Calculated from the formula: a reveal at this node's depth outweighs such a reveal at equal stake by a factor of about 2^(depth difference), so this node is very likely the truth; if it loses, its freeze is short, because the freeze is set by the truth's low reported depth; if it wins, the other overlay is frozen for about 9 days at depth 10. Worst case, a hypothetical: an early player at a real depth, with a large stake and a different hash, becomes the truth and freezes this node for `152 * 2^d` blocks, which is about 9 days at d = 10, during which neither play can commit | accepted; the pre-fleet measurement of the rollout (step 5a) re-checks the reported depths and densities before the fleet step; the canary reports any freeze |
| J3 | a lane commit without its reveal: a bug, a kill without the stop wait, or a rollback | non-reveal freeze, `2 * 152 * 2^truthDepth` blocks (code) | section 5 (owed-reveal target, early reveal, stop wait over both revealers, purge); `TestLaneOwedRevealTarget`, `TestLaneRevealAfterRestart`, `TestStopWaitsForBothReveals`, `TestLanePurgeKeepsOwed`; local-chain P3; the rollback rule |
| J4 | a lane reveal sent to the old contract | it reverts there; the lane reveal is missed; J3 | `TestLaneOwedRevealTarget` |
| J5 | a lane commit without condition 2, including a commit that met condition 2 and was then removed by a reorganisation | the node itself becomes an early player; the old contract's winner can lose the round; other wasp nodes count the commit. The 2-block depth rule covers reorganisations up to 2 blocks; a deeper one before the lane's commit is mined is the residual risk, which needs a reorganisation deeper than Gnosis Chain normally sees (inference) | `TestJoinNeedsOtherCommit`, `TestJoinWatchBlock` (including the depth rule); local-chain P2 |
| J6 | lane data written into `redistribution_state` | an older build drops or misreads it | separate key; `TestMainStateBytesUnchanged` |
| J7 | the lane writes `redistribution_chain` | the main play's early reveal after a restart could use the new address | `TestLaneDoesNotWriteChainRecord` |
| J8 | a reveal guard cancels the other play's transaction | a lost commit or claim; a blocked reveal can be missed | `TestRevealGuardSparesLaneTransactions` |
| J9 | the lane sample delays the main commit | the main commit is missed | without precedence the main sample keeps its place; with precedence the old sample goes second only when it fits; `TestSampleOrderPrecedence`, `TestSecondSampleFit` |
| J10 | the old sample is skipped under precedence, and then no new-contract claim comes first (no other commit, the other overlay is frozen, or it is slow) | the node loses its old play of that round; in a joined round the old claim could have taken the round (finding 2) | accepted, rare (section 4); `old_skipped_total`; cost in the Configuration section |
| J11 | two plays on one nonce sequence | a pending lane commit is a lottery transaction, which the reveal guard normally never cancels (`revealguard.go` 117-121 on main, `notCancellingLottery`). A lane commit never mined (base fee above its cap, or dropped) would stay pending through the reveal phase and hold back the owed main reveal of R; the result would be a non-reveal freeze on the shared owner, which stops both plays. A lane commit signed before the main commit of R would also hold back the main commit, which under precedence, with the main sample taken second, is the likely order | (1) **the guard cancels a stale commit**: a commit transaction (main or lane) of a round whose commit phase has ended can never succeed, so the guard treats it like any other blocker and cancels it when cancel-at-remaining-blocks is reached, then sends the reveal again; other lottery transactions keep their protection. This is not restricted to lane commits: a main commit still pending after its phase owes no reveal (#845), and a lane reveal of R could be owed behind it. Test `TestGuardCancelsStaleLaneCommit` (mutation: keep the lottery exemption for stale commits). (2) The lane commit is signed only after the main commit of R is listed or confirmed, the main commit handler has ended, or the main play has no sample for R and is not taking one; its first send is no later than L/4 - 3, and it is not replaced after L/4 - 2. Tests: `TestLaneCommitWaitsForMainCommit`, `TestLaneCommitWaitsForMainSample`, `TestLaneCommitAfterMainSkips`, `TestLaneSendWindow`. (3) A lane claim still pending after its claim phase makes the next round's main commit skip behind the blocked nonce (`skipBehindBlockedNonce`); that skip is also counted with reason `claim_blocking`, so a canary shows it (`TestClaimBlockingCounted`) |
| J12 | the main claim waits for the lane claim | the main claim is sent later in the claim phase | only when both plays won; bounded at block-in-round 114 |
| J13 | another overlay commits on the new contract in R and does not reveal: it is outside R's selected neighbourhood (`commit()` does not check proximity, code), it is frozen, it goes offline, or it chose not to reveal | condition 2 holds, this node joins and reveals, and may be the only revealer on the new contract. If it wins, it claims, and its claim can take the round's price adjustment from the old contract's winner; the committing overlay gets a non-reveal freeze (code) | **accepted by the operator** (2026-12-18): the node earned the round, and an unclaimed round adjusts the price upward too far. The claim order of section 7 and its bounded waits apply |
| J14 | a rollback to a build without this hotfix while a lane reveal is owed | the older build never reads the lane key; the reveal is missed; J3 | the rollback rule (Rollout) |
| J15 | the `PriceAlreadyAdjusted()` row ends a main claim loop wrongly | a won claim is not sent | the revert holds for the whole round unless the PriceOracle is paused within the round (code); it must be answered at two different heads, which covers a short reorganisation, and the claim is asked again while the oracle reports paused or its pause cannot be read; `TestPriceAlreadyAdjustedEndsClaim`, `TestPriceAlreadyAdjustedWhileOraclePaused`; local-chain P9 |
| J16 | an owed lane reveal sent on another chain than its commit's | a reveal there can at best revert; the real reveal is missed; J3 | the stored chain ID and the chain-mismatch refusal (section 1); `TestLaneRevealAfterRestart` |
| J17 | another overlay commits on the new contract at block-in-round L/4 - 4 to L/4 - 2 (34 to 36 at L = 152) | the commit is past the largest watch block, and the lane cannot answer it in time; the lane does not join, and the other overlay's claim most likely takes the round, so the old contract's claim most likely reverts that round. Measured: 1 of 84 commits came at block-in-round 36 | accepted: no build can answer it, because the contract stops accepting commits at L/4 - 2; counted as `watch_window_over` |

### 10. Logging and metrics

- One info line per joined round, with these fields:
  - `round`;
  - `contract`, the lane's address;
  - `other_commit_block_in_round`;
  - `also_selected_on_current`;
  - `precedence`.
- One info line per lane skip after a lane sample, with its reason.
- Overlays appear only at debug level.
- `bee_storageincentives_early_contract_joins_total`.
- `bee_storageincentives_early_contract_skips_total{reason}`. The reasons:
  - `not_selected`;
  - `no_other_commit`;
  - `watch_window_over`;
  - `rpc_error`;
  - `sample_did_not_fit`;
  - `sample_late`;
  - `check_failed`, for any row of section 6;
  - `anchor_mismatch`;
  - `anchor_unverified`, an unchecked lane sample whose anchor could not be read;
  - `claim_blocking`, a commit or claim skipped behind a lane claim still pending after its claim phase (J11);
  - `blocked_nonce`, a lane commit or claim not signed behind a blocked nonce, logged and counted apart from the main play's skip in the same round.
- `bee_storageincentives_early_contract_precedence_total{result="given|not_given"}`, in rounds where the node is selected on the new contract.
- `bee_storageincentives_early_contract_old_skipped_total`.
- `bee_storageincentives_early_contract_overlays_seen`, a gauge: distinct other overlays in the round log reads of the last 64 rounds. It reports counts only, never intent.
- `bee_storageincentives_early_contract_read_errors_total{read="round|watch|backfill"}`.
- `bee_storageincentives_claim_price_adjusted_total{contract="current|early"}`, which exists with the setting off too (section 7).

### 11. Not changed

- `go.mod`, `pkg/config`, the chain profile, `.github/protocol-freeze.lock`, `SetLotteryContract`.
- The main play's state key, its format, its contract, its fee logic, the reveal guard's timing, the claim retries and the learned round length. The one exception is the revert class of section 7.
- With the setting off and no owed lane round: no lane, no reads, no samples, no commits. Test `TestSettingOffNoLane`: a recording backend and transaction mock see exactly the calls and transactions `main` makes, apart from fewer claim estimates after a `PriceAlreadyAdjusted()` revert. Mutation: build the lane whatever the setting.

### 12. How this merges with the #945 design later

When #946 and #947 land, they absorb the lane as follows:

- **Constants.** `joinearly.MainnetAddress` and the copied ABI are replaced by version 1 of the mainnet redistribution list, and the ABI by the module's `RedistributionABIv0_9_5` once `go.mod` moves to v0.9.5 (#946). `MainnetUntilRound` becomes version 1's `FromRound`. The lane's condition "R < until round" becomes "`ForRound(R)` is version 0 and a later version exists". `TestCopiedABIHash` is deleted together with the copy.
- **Contracts.** The lane's contract becomes `Contracts.ForAddress(version 1's address)`. The lane's owed-reveal target keeps its two steps, now resolved through `ForAddress`.
- **Second revealer and key.** These stay until S, because only they let one round hold a commit on each contract. #945's single-commit-per-round state, and the owed-reveal rule for the main play, are unchanged by the lane.
- **Anchor check.** The lane already runs #984's check with its contract as a parameter; #947 passes it `Contracts.ForAddress(version 1)` instead of the compiled-in contract.
- **Watchdog.** `SetLotteryContracts` (#947) lists both addresses. Nothing in the lane depends on that.
- **The revert row.** The `PriceAlreadyAdjusted()` row of this hotfix stays. #949 keeps it in the union table it builds and lists it beside the Redistribution errors.
- **After S.** The rule is off by definition. Its removal follows "Removing the hotfix after round 329983" below: the same condition (a release with #947 on every node), the five keys, and deleting the lane state key once at start.

### Removing the hotfix after round 329983

The hotfix is kept isolated so that it can be removed in one change once round 329983 is past and a release with #947 runs on every node. The line counts are those of the hotfix branch on `04ee0c577`.

**Files to delete** (the lane lives in them):
- `pkg/storageincentives/joinearly/` (the package: address, until round, copied ABI, event decodes, and their tests);
- `pkg/storageincentives/joinearly_lane.go`, `agent_joinearly.go`, `joinearly_lane_test.go`, `joinearly_state_test.go`;
- `pkg/node/joinearly.go`, `pkg/node/joinearly_test.go`;
- `pkg/storageincentives/redistribution/oraclepaused.go` only if the pause check is not kept (below).
- Test files that use the lane's `...On` forms or `NewJoinEarlyState`, all deleted with the lane: `joinearly_lane_test.go`, `joinearly_state_test.go` (both in `pkg/storageincentives`) and `pkg/node/joinearly_test.go`. No test of the main play uses them.
- The `docs/experiments/INDEX.md` row of #1001 is updated to say the lane was removed, with the removal's merge commit; the row itself stays (the ledger keeps every experiment).

**Hooks in shared files to revert:**

**Table: changes of the hotfix in shared files, from `git diff --numstat` of the pushed head `3293f5dbd` against `04ee0c577` (lines added and removed; re-read from the pushed head when the removal is done)**

| File | What changes | Lines | At removal |
|---|---|---|---|
| `pkg/storageincentives/agent.go` | the `lane` field and the `opts ...AgentOption` of `New`; the sample handler's lane branch; the call that registers the lane handlers; the claim gate before the main claim; the lane in `RevealPending`; the `...On` forms of `isPlaying`, `isWinner`, `waitForCommitRound`, `makeSample`, `readRoundAnchor` and `settleStaleKey`; `hasEnoughFundsFor`; the `PriceAlreadyAdjusted()` case of `handleClaim` and the oracle-pause option of the claim | +82, -10 | revert all but the `PriceAlreadyAdjusted()` case and the oracle-pause option (about 8 lines kept) |
| `pkg/storageincentives/redistributionstate.go` | the `key`, `clock`, `commitContract` and `commitChain` fields; `RoundData.Contract` and `RoundData.ChainID`; `NewJoinEarlyState`, `JoinEarlyLiveRounds`, `HasJoinEarlyOwed`, `LastBlock`, `roundContract`; the clock delegation in `lastBlock`, `currentRoundAndPhase`, `currentBlock` and the purge | +174, -3 | revert; `RoundData` loses the two lane fields, which `redistribution_state` never holds |
| `pkg/storageincentives/revealer.go` | the `revealTarget` field, `NewSibling`, `SetRevealTarget`, `revealContract` | +36, -1 | revert |
| `pkg/storageincentives/metrics.go` | `ClaimPriceAdjusted` (kept), and the lane's collectors in `Agent.Metrics` (3 lines) | +13 | revert the 3 lines |
| `pkg/storageincentives/phasetx.go` | the `PriceAlreadyAdjusted()` case, its two-head rule and the oracle-pause option | +57, -2 | keep |
| `pkg/storageincentives/redistribution/estimaterevert.go`, `oraclepaused.go` | the oracle revert table and class; the pause read | +23 -5, +73 | keep |
| `pkg/node/node.go` | the `JoinEarly` option; the `joinEarlyLane` variable; the `startJoinEarly` call after `startRevealer`; the two `setMinWaitBlockTime` calls; the agent option | +29, -3 | revert |
| `pkg/node/chainprofile_test.go`, `startchecks_test.go` | the source-text pins of the hooks above | +7, -3 | revert |
| `cmd/bee/cmd/cmd.go`, `cmd/bee/cmd/start.go` | the five flags and `nodeOptions.JoinEarly` | +10, +8 | the flags stay as no-ops for one release (below), then go |
| `scripts/localchain/deploy.sh`, `deploy-inner.sh`, `deploy-helpers.js`, `localchain.sh` | `LC_SECOND_REDISTRIBUTION`, `deploy-second`, `compare-bin`, the dry build, `LC_JOIN_EARLY_N<i>` | +60 -1, +49 -1, +60 -1, +24 | revert, unless #950 Part 2 keeps the second contract |
| `scripts/localchain/rpcproxy.py`, `test_localchain.py` | the `nologs-error` mode and its test | +6, +6 | may stay |
| `docs/DIFFERENCES.md`, `docs/config-reference.yaml`, `docs/agent-playbooks/local-test-chain.md` | the settings row and the `PriceAlreadyAdjusted()` row; the five keys; the harness rows | +2, +41, +3 | remove the settings row, the keys and the harness rows; keep the `PriceAlreadyAdjusted()` row |

The new files hold the lane: `pkg/storageincentives/joinearly/` (1,920 lines with the copied ABI and the tests), `joinearly_lane.go` (491), `agent_joinearly.go` (682), `pkg/node/joinearly.go` (194), and their tests.

**Keys and flags to retire.** The five keys, `redistribution-join-early-contract`, `-watch-blocks`, `-precedence-rounds`, `-contract-address` and `-until-round`, stay accepted for one release after the removal, as no-ops with one warning each at start, so that a `bee.yaml` that names them still starts on a build that refuses unknown keys. The release after that drops them; its release notes say to remove them from `bee.yaml`.

**The state key to purge.** `redistribution_join_early_state`: the removal release deletes it once at start, with one info line. Before that, a node must have no lane round owed or claimable; by then every lane round is older than round 329983, so none is (calculated: the lane's last commit round is 329982).

**Tests kept with the price revert:** `pkg/storageincentives/priceadjusted_test.go`, the `PriceAlreadyAdjusted` case of `TestEstimateRevertAskedAgain` in `pkg/storageincentives/estimaterevert_test.go`, and `TestEstimateRevertPriceAlreadyAdjusted` in `pkg/storageincentives/redistribution/estimaterevert_test.go`.

**What is kept:**
- the `PriceAlreadyAdjusted()` row and class, with the two-head rule and the pause check, because they are also useful if the contracts are ever upgraded again in this way;
- `oraclepaused.go`, with them;
- the `readRoundAnchorOn` and `settleStaleKeyOn` forms, if #947 uses them for its versioned contracts; otherwise they fold back into #984's functions.

The #945 spec (pull request #998) does not need to change for this hotfix. Its statement that "#928 owns" the `PriceAlreadyAdjusted()` decode (section 8) is superseded by section 7 here.

## Protocol impact

None.
- `go.mod` is not changed, so the protocol-freeze surface and its lock are not changed (`scripts/protocol-freeze.sh` 70-76 fingerprints the ABI module line, which stays v0.9.4).
- No peer message, protocol ID, handshake field or overlay derivation changes.
- The new reads and transactions go to the chain backend, not to peers.
- Contract addresses are not part of the wire surface (inference, as in the #945 spec).

## Measurement

The pass rules below are fixed before the first run (rule 7). Results go to `docs/experiments/join-early-contract/measurement.md` and `results.md`.

**Unit tests** come with the code. Each has a mutation that it must catch. The lifecycle's mutation checks apply: a mutation must compile, and it must be shown to be applied.

**Table: unit tests**

| Test | Asserts | Mutation it catches |
|---|---|---|
| `TestJoinNeedsOtherCommit` | no lane commit without a qualifying commit, also with precedence and a lane sample | drop condition 2 |
| `TestJoinIgnoresOwnOverlay` | the node's own commit never satisfies condition 2 or precedence | count the own overlay |
| `TestJoinWatchBlock` | a commit at the watch block joins once 2 blocks deep; at the watch block + 1 it does not; a commit not yet 2 blocks deep does not join yet; at the largest valid watch block (L/4 - 5) the lane's commit is still sent before the last commit block | `<` for `<=`; ignore the log's block; drop the depth rule; a cap of L/4 - 3 |
| `TestJoinWatchBlockDefaultIsMax` | an unset watch block is the largest valid value for the round length (L/4 - 5, computed: 33 at 152, 14 at 76, 7 at 48); a commit there is answered by the last commit block, and a commit one block later is not | a fixed default below the maximum; a hard-coded 33 |
| `TestLaneCommitWaitsForMainCommit`, `TestLaneCommitWaitsForMainSample`, `TestLaneCommitAfterMainSkips` | J11: the lane commit waits for the main commit, for a main sample still being taken, and goes ahead once the main handler ends without a commit; with a main commit that never settles, no lane commit after the send bound | no wait for the main commit; not tracking the main sample; the main handler not recording that it ended |
| `TestJoinRPCErrorSkips` | a failing `eth_getLogs` gives no lane commit and an `rpc_error` count, and the main commit goes out at the same block as with the setting off | treat an error as a commit seen; main commit waits for the lane |
| `TestJoinAnyOverlayAfterFreeze` | overlay A commits in rounds 1 to 3, none in 4 and 5, a new overlay B from round 6: precedence through round 7, and a join in round 6 | key the evidence to the first overlay seen |
| `TestJoinSeveralOverlays` | two other overlays in R give one lane commit, and the overlays-seen gauge is 2 | commit once per overlay seen |
| `TestPrecedenceWindow` | with N = 4, a commit in R-4 gives precedence for R and one in R-5 does not; N = 0 never gives it | N off by one |
| `TestSampleOrderPrecedence` | selected on both: new first with precedence, old first without; with precedence and a lane play check that does not answer in two block times, old first | swap the orders; wait for the lane's play check without a bound |
| `TestSecondSampleFit` | a second sample that does not fit is skipped and counted | always take the second sample |
| `TestCommitOnlyWithMatchingSample` | each play commits only its own key's sample | the lane reads `redistribution_state` |
| `TestLaneRunsEveryCheck` | one case per row of section 6 | remove any one check from the lane |
| `TestLaneAnchorCheck` | section 5: another anchor, the same anchor, a failed read for a sample of this run and for an unchecked one, a failed read after a forward jump | skip the comparison; commit an unchecked sample whose anchor was not read; read the anchor on the main contract; do not register the lane state on the block order |
| `TestLaneStepBackStartsBothReveals` | a step back with an owed main reveal and an owed lane reveal starts both step-back reveals and makes the lane's sample and key unchecked | the lane not registered on the block order |
| `TestLaneSendWindow` | no lane commit is first sent after L/4 - 3 | no send bound |
| `TestGuardCancelsStaleLaneCommit` | J11: a commit pending past its commit phase, ahead of an owed reveal, is cancelled within cancel-at-remaining-blocks and the reveal sent again; a commit of a later round and a claim are not | keep the lottery exemption for stale commits; treat every commit as stale |
| `TestClaimBlockingCounted` | J11: a skip behind a stuck lane claim is counted as `claim_blocking` | no count |
| `TestRevealPriceAlreadyAdjustedRetried`, `TestEstimateRevertAskedAgain` (commit case) | a reveal and a commit answered with 0x08a5cb4c keep retrying | end every phase on the class |
| `TestPriceAlreadyAdjustedWhileOraclePaused` | section 7 | ignore the pause |
| `TestMainStateBytesUnchanged` | golden bytes of `redistribution_state` | non-pointer `Contract` |
| `TestLaneOwedRevealTarget` | the stored `CommitTx` target first, then `Contract`, never the old contract | the three mutations of section 5 |
| `TestLaneRevealAfterRestart` | an owed lane round on the endpoint's chain is revealed with the setting off, with a refused override, with an equal main address and past round 329983; a round stored on chain 100 with the endpoint on chain 11155111 sends nothing and refuses; a round past its deadline does not build the lane; a won revealed lane round is claimed after a restart in its claim phase | build the lane only when the setting is on; ignore the stored chain; count a round past its deadline as owed |
| `TestStopWaitsForBothReveals` | the stop waits for an owed lane reveal | the guard holds only the main Revealer |
| `TestLanePurgeKeepsOwed` | the lane purge keeps an owed lane round and its sample | the lane purge uses its own round |
| `TestLaneDoesNotWriteChainRecord` | `redistribution_chain` is unchanged by a lane commit | call `SetChain` on the lane Revealer |
| `TestRevealGuardSparesLaneTransactions` | neither guard cancels the other's lottery transaction | ignore descriptions |
| `TestCopiedABIHash`, `TestCopiedABIEncodesLikeMain` | section 5 | edit the ABI; drop a function |
| `TestPriceAlreadyAdjustedEndsClaim` | section 7 | class `RevertRetry`; end on the first answer |
| `TestClaimOrderBothWon` | section 7 | the three mutations of section 7; wait for the lane's winner check |
| `TestLaneStopsAtSwitch` | lane active for round 329982, no reads or samples for 329983 | `<=` for `<` |
| `TestLaneOnlyOnMainnetOrOverride` | chain 100 enables the lane; chain 11155111 without overrides does not; an override on chain 100 or 11155111 is refused; both overrides on a test chain enable it | ignore the chain ID |
| `TestJoinEarlyRefusalAfterLaneReveal` | section 5, "Start refusals" | raise the refusal before the lane Revealer starts |
| `TestSettingOffNoLane` (`pkg/storageincentives` and `pkg/node`) | section 11: with the setting off and nothing owed, no lane is built, no log is read, the stop guard stays the main Revealer, and the agent plays full rounds in main's order with no join-early metric | build the lane whatever the setting; register the lane's metrics without a lane |

**One local-chain run**, with `scripts/localchain` (`docs/agent-playbooks/local-test-chain.md`). Today the harness builds storage-incentives commit `169795d6` inside the `ethersphere/bee-localchain:0.9.4` image, checks its bytecode against the image's artifacts, and deploys it with the image's scripts (`deploy-inner.sh`). The hotfix adds a second Redistribution contract at v0.9.5, commit `86242daa`, in these steps. This is the deploy change that #950 Part 2 also needs, and here the hotfix makes it.
Only one file differs between the image's v0.9.4 sources (commit `169795d6`) and v0.9.5 (`86242daa`) in `src/`: `Redistribution.sol`. v0.9.5 also adds `src/echidna/` and hardhat changes, which the second build does not use. The compiler is 0.8.19 with 1,000 optimizer runs in both trees' configurations (code: `diff -r` of the two `src/` trees and their `hardhat.config.ts`, 2026-12-18).
1. `deploy.sh`, with `LC_SECOND_REDISTRIBUTION=v0.9.5`, fetches `src/Redistribution.sol` at commit `86242daa` on the host, checks its sha256 against the value pinned in the script (`421ec471…41f2`, measured on 2026-12-18), and mounts that one file into the container.
2. Inside the container, before the first build edits anything, `deploy-inner.sh` copies the clean `/app` tree with its `node_modules`. After the first deploy it replaces only `src/Redistribution.sol` in that copy with the v0.9.5 file, applies the same `ROUND_LENGTH` edit, and compiles there with the image's v0.9.4 hardhat configuration.
3. **Bytecode check:** at L = 152, the compiled creation bytecode of `Redistribution` must have the same sha256 as `RedistributionBinv0_9_5` of ABI module v0.9.5 (`abi_main/abi_v0.9.5.go` 2766). Both sides hash the bytecode as the 0x-prefixed lowercase hex string (`80c1d9ba…2ea0`), not as raw bytes, or the deploy stops, as the first contract's check does. At another L the comparison is recorded in `build.txt` and does not stop the run.
4. A new `deploy-helpers.js` command, `deploy-second`, deploys it with the deployer key and the constructor arguments `(staking, postageStamp, priceOracle)` read from the first deploy's `deployed.json` (code: Redistribution.sol v0.9.5 270-275).
5. The same command grants it, as the contracts' admin: `PRICE_UPDATER_ROLE` on the PriceOracle, and `REDISTRIBUTOR_ROLE` on the Staking and PostageStamp contracts. It also sets `setSampleMaxValue(2^256-1)` on it, as the harness does for the first contract (deviation table of the playbook). Each grant is read back with `hasRole` and the run stops on a missing role.
6. `deployed.json` gains `redistribution_v095`, and `run.json` records the second source commit, the file's hash and the bytecode check.

**A dry build before the run.** `deploy.sh L dry OUT` with `LC_SECOND_REDISTRIBUTION=v0.9.5` compiles both builds and runs both bytecode checks without a chain and without network access from the container. The local-chain run starts only after a dry build at L = 152 has passed both checks.

**A getLogs fault mode in the RPC proxy.** `scripts/localchain/rpcproxy.py` has the modes `lag`, `nocall-error` and `nocall-silent`, which fault `eth_call` (mode dispatch in `handle_one`, lines 249-266 on main). The hotfix adds `nologs-error`, which answers every `eth_getLogs` with a JSON-RPC error and forwards everything else, for P8.

The nodes use the two test overrides, `redistribution-join-early-contract-address` (the second contract) and `redistribution-join-early-until-round` (far ahead of the run). Sepolia cannot test this rule, because its switch is past.

The participants:
- **W**: a wasp node with the setting on.
- **C**: a control wasp node with the setting off, in the same neighbourhood.
- **D**: a scripted early player. It commits on the second contract at block-in-round 2 with a hash that differs from the neighbourhood's sample, reveals it, and claims at the first claim block. In some rounds it commits after the watch block, and in some not at all.
- **D'**: a new overlay that the script stakes after D is frozen.
- **H**: a second node with a reserve that matches W's. It plays only the second contract (an honest early player).

**Table: local-chain conditions and pass rules (fixed in advance; stake-critical conditions run three times)**

| # | Condition | Pass rule | Runs |
|---|---|---|---|
| P1 | D commits by the watch block in rounds where W is selected on the second contract | W joins in every such round | 1 |
| P2 | D commits after the watch block, or not at all | W sends no commit to the second contract in any such round | 3 |
| P3 | a lane commit followed by: a stop in the commit phase; a `kill -9` with a restart inside the reveal phase; the setting turned off across that restart | every lane reveal is mined in its reveal phase (0 missed); the anchor equality of section 5 is confirmed on the second contract in every round read; W reveals only its own sample (0 disagreeing reveals by W) | 3 |
| P4 | W's old-contract play against C's over the same rounds | the same rounds committed and revealed on the old contract, apart from rounds counted in `old_skipped_total`, each one explained by a logged precedence | 3 |
| P5 | D disagrees in a joined round | in a round where W's lane claim is the first claim mined, `StakeFrozen` is logged for D's owner and not for W's; where an old-contract claim is mined first, no freeze is applied on the second contract (finding 1) | 1 |
| P6 | D' appears after D is frozen | W joins D' in the first round where W is selected on the second contract and D' commits by the watch block; the overlays-seen gauge rises by one | 1 |
| P7 | H plays the second contract early with a matching reserve | no `StakeFrozen` for W or H in those rounds; exactly one successful claim per round across both contracts; W never reveals a hash that disagrees with H's | 3 |
| P8 | `eth_getLogs` fails through the harness's RPC proxy in its `nologs-error` mode | no lane commit; `rpc_error` counted; W's old-contract commits at the same blocks as C's | 1 |
| P9 | the main play's claim after a second-contract claim mined first | W's and C's old-contract claim loops end at the second estimate, on a later head, with the info line and the counter; no transaction is sent | 1 |

A negative result is any of these:
- a lane commit without condition 2;
- a missed lane reveal;
- a disagreeing reveal by W;
- a difference in old-contract play from C that no precedence explains;
- a freeze of W or H in P7.

Any of them blocks the release.

**Sample timing.** On `bench-1`, run two lottery samples back to back through `/rchash` with two anchors, three times, outside an eviction. The window is the fit rule's: from the claim phase start of R-1 (block-in-round 76) to block-in-round `L/4 - 4` of R (34), which is 110 blocks, about 560 s at the measured 5.089 s per block (calculated). The pass rule: two samples take at most 50% of it, 280 s. If they take more, the fit rule (section 4) is tightened before the canary.

Earlier measurements put one sample at:
- 44 to 52 s (storage-engine-eval results);
- about 54 s at doubling 1 and 102 s at doubling 3 on `bench-1` (sampler-bin-range spec);
- 1 min 37 s to 2 min 59 s on a dense host (eviction-progress-pause-bound spec).

Samples during an eviction are already skipped (#649).

## Rollout and rollback

**Release.** The release follows `docs/agent-playbooks/release-process.md`:

1. Merge this spec. Then merge the code pull request, which carries the unit tests, the local-chain harness change, the `docs/config-reference.yaml` entries and a `docs/DIFFERENCES.md` row (rule 13).
2. Run the local-chain run. All pass rules must hold.
3. Run the sample timing.
4. Tag v0.1.6-rc.2 from `main`. The release notes state:
   - that the setting exists and is off by default;
   - its cost table;
   - the rollback rule below;
   - that the setting is kept on until round 329983 once enabled;
   - that the main play now logs a claim lost to `PriceAlreadyAdjusted()` as such, at info level, and stops retrying it;
   - that rc.2 does not perform the switch at round 329983, which the #947 release must reach every node before.
5. **Canary.** One mainnet canary node runs rc.2 with the setting on for 48 hours.

   A join on one node is rare. Selection on the new contract happens in about 1 in 512 rounds at the issue's figure, and another overlay played in about 68% of measured rounds. Over 48 hours, about 223 rounds at 5.089 s per block, that gives about 1 - (1 - 0.68/512)^223 = 26% for at least one join (calculated). So the canary mainly checks that nothing else changed:
   - no read errors beyond a few per day;
   - old-contract play unchanged against the canary's own previous 48 hours, apart from counted skips;
   - the `PriceAlreadyAdjusted()` decode seen on any lost claim;
   - no freeze of the canary.

   Its join behaviour is proven by the local chain, and is watched on the canary whenever a join happens.
5a. **Pre-fleet measurement.** Done once on 2026-12-18 (read-only, rounds 327800 to 327961; results in J2), and repeated before the fleet step in case the early players' behaviour changes. A read-only scan of the new contract's `Revealed` events over at least the last 100 rounds: each reveal's reported depth and height, its `stakeDensity`, and whether its hash matched the old contract's truth for the same round and neighbourhood. No overlay is named in any report. Pass rule: no reveal with a stake density above that of the canary node, and no reveal whose hash differs from the old contract's truth at a reported depth within 2 of the canary node's committed depth. A failed pass rule holds the fleet step for a new J2 assessment.
6. **Fleet.** The other staked nodes follow in groups of about ten, at least one round's watch apart, with the setting on. After each group:
   - joins, skips by reason, claims per contract and `PriceAlreadyAdjusted()` per contract;
   - freezes, the overlays-seen gauge and read errors.

   Any freeze of a fleet node caused by a lane reveal or a missed lane reveal stops the rollout until it is explained. A J2 freeze is reported and investigated.

**Keep it on until S.** Once enabled, the setting stays on until round 329983. Turning it off brings back the lost rounds whenever an early player plays. It also does not end an owed lane reveal, which the lane sends anyway (section 5). From round 329983 the lane does nothing (section 8). The three keys are then removed from `bee.yaml` at a restart outside a reveal phase, or are left in place until the release that drops them (section 12).

**Turning it off.** Set it to false and restart outside a reveal phase. New lane samples and commits stop from that start. An owed lane reveal is still sent, and a won lane round is still claimed, as long as the node still runs the lottery (`runsLottery`, section 5): turning storage incentives off as well would miss an owed lane reveal, as it would miss an owed main reveal.

**Rollback to rc.1 or any build without this hotfix.** Keep storage incentives on until step 2 below, for the reason under "Turning it off".
1. Turn the setting off and restart. Then run the node for at least one full round, until `GET /redistributionstate` reports `revealPending: false`. On this build that covers both plays.
2. Stop the node with the normal stop, which waits for every pending reveal of both plays. Never kill it.
3. Before starting the older build, remove the five new `bee.yaml` keys (the three settings and the two test overrides) and any other key the target does not know. rc.1 refuses unknown keys (the #945 spec, section 9, lists the others).
4. Start the older build outside a reveal phase.

**A node killed while a lane reveal is owed, and then rolled back, misses that reveal and is frozen for `2 * 152 * 2^truthDepth` blocks** (J3, J14). The runbook states this in bold.

Rolling forward again is safe: the hotfix finds its key as it left it, and the purge removes rounds older than ten.

## Upstream portability

Bee has no such rule. After S Bee has no use for one, because the new contract is then the contract of the round. The rule is a wasp-only measure for the weeks before S. Two parts would also help upstream:
- the `PriceAlreadyAdjusted()` decode, which ends a claim loop that cannot succeed;
- the observation that a reverted claim applies none of the round's freezes.

Whether stock Bee nodes lose claims in the same way before S is not checked here. That needs a Bee node's claim logs. No `affects-upstream` label is set until it is checked (rule 11).

## Configuration

Every setting defaults to off: with `redistribution-join-early-contract` false, the others have no effect.

**Table: cost of `redistribution-join-early-contract` (default false)**

| Value | What it costs this node | What it costs other nodes |
|---|---|---|
| true | One extra sample in rounds where the node is selected on the new contract: about 1 in 512 rounds per node at the issue's figure, at 44 s to 3 min of disk and CPU at the measured sample times. One extra commit, reveal and claim in joined rounds, each with gas. One `eth_getLogs` per round over 38 blocks, one at start, and at most watch-blocks + 1 watch reads in rounds with a lane sample. Stake risks J1 to J3 and J10 (section 9); J2 is the only one that does not come from this node's own error, and a freeze from it stops the main play too, because the freeze is per owner on the shared Staking contract (measured early players report a depth far below this node's, so that freeze is short; worst case about 9 days at d = 10) | An early player whose reveal disagrees with the truth can be frozen by the contract's own rule, but only when a new-contract claim is the first claim mined in that round (finding 1); the rule never aims at that. An early player whose reveal agrees is never frozen by a join: it competes on equal terms, and the reward goes to the winner. In a joined round, the old contract's winner is no worse off than without the join: without it, the early player's claim at block-in-round 76 decided the round in 22 of 24 measured rounds; with it, that claim can revert, and the old claim then races the new one (finding 2; inference). The reads cost the RPC endpoint about one small request per round |
| false | The node loses every won round in which another overlay's new-contract claim is mined first. The operator measured that in 22 of 24 rounds of 327911 to 327934, and five lost wins in about a day | nothing |

**Table: cost of `redistribution-join-early-watch-blocks` (default unset: the largest valid value for the round length in use, L/4 - 5, which is 33 at L = 152, computed and not fixed; unset and an explicit 0 both mean that value; otherwise 1 to L/4 - 5, and a larger value is used as L/4 - 5, with one warning)**

| Change | What it costs this node | What it costs other nodes |
|---|---|---|
| raising it | The default is already the largest valid value; a larger value is capped there. Waiting costs nothing: the lane's sample is ready before the commit phase (section 4), the main play never waits for the watch, and the lane's commit goes out as soon as condition 2 holds. Near the top of the range, the lane's commit has only the blocks from W + 3 to L/4 - 2 to be mined in, so a busy block can make it miss the phase. Commits after L/4 - 5 can never be answered (J17; measured: 1 of 84 at block-in-round 36) | slightly more read load on the endpoint, in rounds with a lane sample only |
| lowering it | It misses overlays that commit later, which an early player can do on purpose. Measured: 73 of 84 commits came at block-in-round 2, 82 by block 3, 83 by block 7. Below 3, it misses 7 of the 84 measured commits, about one in twelve | nothing |

**Table: cost of `redistribution-join-early-precedence-rounds` (N, default 4; 0 means never precedence; at most 64)**

| Change | What it costs this node | What it costs other nodes |
|---|---|---|
| raising it | more rounds where the new sample comes first and no commit follows (measured: 15 of 124 rounds at 4, 23 at 8, 40 at 24); on a node whose two samples do not fit, each such round selected on both contracts can lose the old play (J10) | nothing |
| lowering it | precedence is missed after short gaps (measured: 81 of 84 commit rounds covered at 4, 77 at 1); on a node selected on both whose second sample does not fit, a missed precedence loses the join, and the old claim most likely reverts in that round; below 3, it no longer bridges the two-round restake gap (section 2) | nothing |

**Table: the two test overrides (default unset)**

| Setting | Use | Cost |
|---|---|---|
| `redistribution-join-early-contract-address` | the lane's contract on a chain other than 100, for the local test chain | none while unset. Setting it on chain 100 or on chain 11155111 is a start refusal (section 5), so the compiled-in mainnet address cannot be replaced by mistake and the Sepolia case stays not applicable. On another chain, a wrong address makes the lane play a contract no one else plays; condition 2 then never holds, so it commits nothing there |
| `redistribution-join-early-until-round` | the first round the lane does not play, on a chain other than 100 | none while unset; refused on chains 100 and 11155111. A wrong value on another chain only moves the lane's end round |

None of the settings is write-once. Each is read at start.

**Table: cost of `redistribution-use-new-contract` (default false)**

| Value | What it costs this node | What it costs other nodes |
|---|---|---|
| true | The main play plays the new contract from this start (the compiled-in address on chain 100, the join-early test override on a test chain), driven with the pinned v0.9.5 ABI; the lane does not play. Before round 329983 the node then plays only against overlays already on the new contract, and stops playing the old one. The first round after the switch can be lost to #984's anchor check (a sample taken against the old contract's anchor), with no freeze. A reveal owed from before the start goes to the contract its commit went to, and that round's claim is skipped, so a win owed from the old contract is not claimed. Refused, after the early reveals, on any chain other than 100 and a test chain with the overrides | none beyond an ordinary player on the new contract |
| false | as today | nothing |

The setting is read at start only, so the switch happens by a restart. The main Revealer routes a round committed before the start to the contract its commit went to: the stored commit transaction's target, else the contract the persisted chain record (`redistribution_chain`) named at start, which still names the old contract until the first commit after the start rewrites it. The chain-mismatch refusal compares chain IDs only, so the address change never refuses a start or skips an owed reveal. Turning the setting off again uses the same routing in reverse. A rollback to a build without the setting while a reveal is owed to the new contract sends that reveal to the old contract, so roll back only after that round's reveal phase. The setting is removed when the per-round switch (#947) lands.

## Work split

This is one issue, one spec and one code pull request, with no dependency on #946 to #949. That pull request implements:

**Table: what the #1001 code pull request implements**

| Part | Section |
|---|---|
| the settings, their validation, `docs/config-reference.yaml` entries | Configuration |
| `pkg/storageincentives/joinearly`: address, until round, copied ABI, topic, `Committed` decode | 5, 1 |
| round log, backfill and watch reads; precedence; sample order and fit | 1, 2, 4 |
| `RedistributionState` with a key parameter; `RoundData.Contract`; the lane state; the lane Revealer; the owed-reveal target; early reveal; the paired stop guard; the API | 5 |
| the lane's checks and anchor check | 5, 6 |
| claims and their order; the `PriceAlreadyAdjusted()` row and class | 7 |
| the switch boundary | 8 |
| logs and metrics | 10 |
| unit tests | Measurement |
| local-chain harness: the six steps for a second contract at v0.9.5, and the `nologs-error` mode of `rpcproxy.py` | Measurement |
| `hasEnoughFundsFor(ctx, plays)` | 6 |
| `docs/DIFFERENCES.md` row | Rollout |

The `PriceAlreadyAdjusted()` row lands here, because #949 is paused. If #949 resumes later, it keeps the row (section 12).

## Corrections to the issue

These are carried with the findings:

- **"The defence turns itself off."** A freeze removes one overlay for a time, and only when a new-contract claim is the first claim mined in the round (finding 1). New overlays can appear at any time (section 2). The lane turns off at round 329983, not when one overlay is frozen. The rule's purpose is honest play, not freezing anyone (Summary).
- **"The first shared round therefore freezes the early player's stake."** That happens only if a new-contract claim of that round is mined first. A reverted claim applies no freeze (code).
- **The freeze length.** It is `penaltyMultiplierDisagreement * 152 * 2^truthDepth` blocks, with truthDepth the truth's reported depth. So it depends on the truth, not on the frozen node's depth. At the source default multiplier 1, it is about 9.2 days at truth depth 10 and 18.3 days at depth 11, at 5.089 s per block (calculated). A missed reveal is frozen twice as long. The deployed multipliers are not exposed by the ABI; read from storage (`eth_getStorageAt`, slot 8, 2026-12-18) they are the defaults, 1 and 2 (measured).
- **"Reward goes to the winner."** Confirmed in code. But in a joined round, the early player's own claim reverts when its hash disagrees with the truth (finding 2). So the old contract's claim is not worthless in that round.
- **"One `eth_getLogs` per round over the commit phase."** That holds for the round log read. Watch reads come on top, one per head up to the watch block, and only in rounds with a lane sample.
- **Dependencies.** The issue lists #946, #947 and #949 as dependencies. The hotfix has none. The second contract is compiled in as wasp-owned constants, and the revert row is added here (sections 5, 7 and 12).
- **Watchdog.** The issue's table says both addresses are lottery addresses through #947. On `main` the lane's transactions are already protected by their descriptions and `SelfReplacing` flag, so `SetLotteryContract` is not changed (section 5).
- **The #945 spec, R1,** keeps "the outcome on the real winner's claim" as inference. The operator's dry-run claims of 2026-12-18 measured it: `PriceAlreadyAdjusted()` before any proof check.

Generated with help of AI.
