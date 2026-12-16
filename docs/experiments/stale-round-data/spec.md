# Do not commit stale round data after a renumbering of the chain

Issue: [#933](https://github.com/crtahlin/wasp/issues/933). Follows on from [#912](https://github.com/crtahlin/wasp/issues/912) ([#935](https://github.com/crtahlin/wasp/pull/935)), which implemented section 7 of `docs/experiments/chain-profile/spec.md` and left this risk open by decision (operator, 2026-12-14). Related: [#934](https://github.com/crtahlin/wasp/issues/934) (the nonce floor, `docs/experiments/nonce-floor/spec.md`), [#915](https://github.com/crtahlin/wasp/issues/915) (the operator runbook `docs/operators/chain-switch.md`).

Terms used below:
- **Round data** is what the storage lottery stores per round number in the state store: the `RoundData` entry of the redistribution status (`pkg/storageincentives/redistributionstate.go:70-93`), holding the commit key, the sample taken in that round, the commit and reveal transaction hashes and whether the reveal was mined.
- A **renumbering** is a change of the chain under the same chain ID after which block numbers no longer continue: they restart, step back or jump. Two kinds matter here. In a **history replacement** the blocks after some point are replaced by other blocks (a testnet restarted, a restored saved state on the local test chain). In a **state-preserving renumbering** the contract state is kept and only the numbers change (the case the runbook describes for Gnosis, "with the contract state kept, as Gnosis states").
- **Stale** round data is round data written under an earlier numbering or history and read under a later one.
- The **round anchor** of round `r` is the value the redistribution contract's `currentRoundAnchor()` returns for round `r`: the anchor the node samples its reserve against (`makeSample`, `agent.go:1026-1045`, stored as `SampleData.Anchor1`).
- **Loaded from the store** means present in the status the node read at start (`NewRedistributionState`, `redistributionstate.go:110-131`), as opposed to written by the running process.
- A node **owes a reveal** when its commit of the round is mined and the reveal is not (`docs/experiments/reveal-owed/spec.md`).
- **L** is the round length in blocks (`ROUND_LENGTH` in the contracts; 152 on Gnosis). Round `r` starts at block `r x L`; its commit phase is the first quarter, its reveal phase the second quarter and its claim phase the second half.
- The **play check** is the node's call to the contract's `isParticipatingInUpcomingRound`, in the claim phase of the round before, which says whether the node's neighbourhood is selected for the next round (`isPlaying`, `agent.go:811-841`).
- The **last-chance reveal** is the one reveal the node sends with a fixed fallback gas limit, at most `revealLastChanceBlocks` (4) blocks before the claim phase, when every earlier gas estimate of the reveal reverted (`revealer.go:869-880`, #851).
- A **phase block** is a block's position inside its round, `block % L`.
- `TruthSelected(hash, depth)` is the event the contract emits in `claim()` with the round's truth, the reveal the winner is drawn from (`Redistribution.sol:525`).
- The local test chain's fault commands (`docs/agent-playbooks/local-test-chain.md`, "Faults"): `fault save NAME` writes anvil's state to a file; `fault stepback NAME` restarts anvil from that file, so block numbers step back to the saved block and the chain continues from there with new blocks; `fault nocall NODE` makes that node's endpoint proxy answer every `eth_call` with an error; `fault pass NODE` returns the proxy to normal.
- A **step back** is a real head more than 64 blocks below the highest head the node has confirmed (`blockorder.go`, #912); a **forward jump** is a head that rose by more than the larger of 2 rounds and 4 times the blocks expected from the elapsed time.

Every claim below is labelled: **read from code** (with file and line, `origin/main` at `142e18b8b`), **read from the contract** (`Redistribution.sol` from the `ethersphere/bee-localchain:0.9.4` image, the source the ABI module v0.9.4 matches, read on 2026-12-16), **calculated**, **measured**, or **assumption**.

## Problem

### What the issue says

After a real renumbering and a restart with `--resync`, round data from the old numbering stays in the state store. When the new numbering reaches those round numbers, `handleCommit(r)` can find a stale `SampleData(r-1)`, and a stale `CommitKey(r)` makes the node skip round `r`. A node that commits a stale sample can have its stake frozen. Reasoned from the code, not run; present on `main`.

### Where round data is written, read and deleted

**Table: every place round data is written (read from code)**

| Site | What | Write |
|---|---|---|
| `agent.go:966` (`handleSample`) | `SetSampleData(round, ...)`: the sample taken in the claim phase of `round`, for the commit of `round + 1` | plain `Put` (`redistributionstate.go:297-307`) |
| `revealer.go:491` (`beginCommit`, called from `agent.go:1115`) | `SetCommitKey(round, key)`; clears `CommitTx`, `CommitTxs`, `CommitConfirmed`; does not touch `HasRevealed`, `RevealTxs` or `SampleData` | synced (`redistributionstate.go:323-330`, `:411-429`) |
| `agent.go:1133` | `SetCommitTx`: each commit hash, before its broadcast | synced (`:334-339`) |
| `agent.go:1136` | `SetCommitConfirmed`: the contract answered `AlreadyCommitted()` | synced (`:343-347`) |
| `revealer.go:739` | `AddRevealTx`: each reveal hash, before its send | synced (`:370-375`) |
| `revealer.go:974` (`revealed`) | `SetHasRevealed` | plain (`:500-509`) |
| `replay_export.go:59, 62` | `SetCommitKey`, `SetSampleData` for the fee replay (build tag `replay` only) | as above |

**Table: every place round data is deleted (read from code)**

| Site | What |
|---|---|
| `revealer.go:506` (`endCommit`) | `RemoveCommitKey`: the commit was not broadcast, or its receipt reverted |
| `revealer.go:911` (`notOwed`) | `RemoveCommitKey`: the commit was not mined in its commit phase (`commitOnChain`, `:1009-1087`); also a late cancellation of the stored commit (`:928-930`) |
| `redistributionstate.go:531-569` (`purgeStaleRoundData`, called at each phase change, `agent.go:394-396`) | deletes every round more than 10 rounds **below** the current round, except a round that still owes a reveal and the round before it while `stillOwed` (`revealer.go:1353-1357`) says so. Rounds **above** the current round are never deleted |

Nothing else deletes round data. In particular `--resync` does not (below).

**Table: every place round data is read (read from code)**

| Site | Reads | Effect of stale data |
|---|---|---|
| `agent.go:439-442` (`handleCommit`) | `CommitKey(r)` | a stale key: the round is skipped |
| `agent.go:451-455` (`handleCommit`) | `SampleData(r-1)` | a stale sample: committed (see below) |
| `agent.go:621-635` (`handleReveal`) | `CommitKey(r)` | a stale key: reveal steps start |
| `revealer.go:482` (`beginCommit`) | `CommitKey(r)` | refuses a second commit key |
| `revealer.go:708-843` (`revealStep`) | `HasRevealed`, `CommitKey`, `SampleData(r-1)`, `RevealTxs`; `commitOnChain` reads `CommitConfirmed`, `CommitTxs` (`:1009-1087`) | a stale key: reveal attempts that revert (see below) |
| `revealguard.go:56-130` (`guardOwedReveal`) | `HasRevealed`, `RevealTxs` | for a stale key with a listed reveal: may cancel the node's own pending non-lottery transactions in front of it, as a last resort (`:118-130`) |
| `revealer.go:244-250` (`NewRevealer`), `:366-383` (`OwedAtStart`) | rounds with a key and no reveal at start (`startupRounds`) | stale owed rounds are counted as owed at start |
| `revealer.go:521-546` (`Pending`), `:548-567` (`WaitBudget`), `:570-618` (`Wait`) | the current round's key | a stop waits for a stale round's reveal, up to its reveal phase |
| `revealer.go:1202-1272` (`earlyReveal`, `estimatedPending`, `owedAt`) | the key of the round at the head | an early reveal of a stale key after a start |
| `revealer.go:1334-1347` (`owedAcrossStep`), `redistributionstate.go:445-477` (`OwedRound`, `roundsOwing`) | every round with a key and no reveal | used across a step back and in `planLottery` (`pkg/node/node.go:859-868`) |
| `agent.go:643` and `:700` (`handleClaim`) | `HasRevealed(r)`, then `SampleData(r-1)` | a stale `HasRevealed` leads to a winner check that answers "not a winner"; no claim (below) |
| `pkg/api/redistribution.go:76` | `RoundData[status.Round]` | `hasRevealedThisRound` in the API can show a stale value |


**`--resync` and the highest-head record (read from code).** `clearHighestHeadOnResync` (`pkg/node/node.go:2467-2474`, called at `:851`) deletes only the key `redistribution_highest_head` (`blockorder.go:38`, `:56-61`). Otherwise `--resync` rebuilds the postage batch store (`node.go:1393`, `:1402`). It does not touch the redistribution status (`redistribution_state`, `redistributionstate.go:27`), the persisted chain state (`redistribution_chain`, `chainstate.go:20`) or the transaction nonce floor (#934, `docs/experiments/nonce-floor/spec.md`, section 4). This confirms the issue.

**How stale data is reached (read from code).** After a step back, the old rounds are above the new current round, so the purge never deletes them until the new numbering has passed them by 10 rounds. Three ways lead to them:

1. **A restart with `--resync`.** It clears the record, so the step-back check starts from the new numbering, the agent plays at once, and the stored rounds are reached as the new numbering climbs. This is the case the issue describes.
2. **A step back of 64 blocks or fewer, in one run.** It is never detected: a head is a step back only when `head + stepBackBlocks < record` (`blockorder.go:212`), with `stepBackBlocks = readWindow = 64` (`:43`). The node keeps playing. If the blocks after the step-back point are replaced by others, a sample written before the step back stays and can be committed in the next round when the replayed claim phase writes no fresh one.
3. **A detected step back, in one run.** Play resumes at the round after `skipThrough = head / L` (`blockorder.go:244-250`), and nothing deletes round data. Example: the step back lands in round `R` and the head regains the record during `R`'s claim phase. `handleSample(R)` ran while the step back was unresolved and was refused (`agent.go:882-885`, `MayPlay(R + 1)` false), so the old history's `SampleData(R)` stays. `handleCommit(R + 1)` then passes `MayPlay` (`R + 1 > skipThrough`) and commits the old sample.

So data written earlier in the same run can be stale too. (The first version of this spec said a running node never plays across a step back; that was wrong for cases 2 and 3, found in review.)

### Which paths lead where

**Path 1: a stale sample is committed. Confirmed, and wider than the issue says.** `handleCommit(r)` commits whenever `CommitKey(r)` is absent and `SampleData(r-1)` is present (`agent.go:439-455`), after the round, block order and overlay checks and the contract round wait (`:463-506`). **It does not check that the node was selected.** Selection is asked only in the play check in `handleSample` (`agent.go:894-902`), and in normal operation a sample exists only for a round the node was selected in. A stale sample breaks that link. The contract's `commit()` does not check the neighbourhood either (read from the contract, `Redistribution.sol:292-354`: stake, two-round stake age, round, phase, last block, `AlreadyCommitted`; no proximity check). So, reasoned from the code and the contract, not run:

- **The node is not selected in the new numbering** and therefore takes no fresh sample. On Gnosis a node is selected in a minority of rounds (assumption; the selection rate was observed on bench-1's testnet node, not recorded in this repository), so this is the usual case. The node commits the stale sample. Its reveal then reverts with `OutOfDepthReveal` (`Redistribution.sol:395`) or `OutOfDepth` (`:376`); the reveal loop never ends on a revert (`revealer.go:845-867`) and sends a last-chance reveal, which reverts too. The commit stays unrevealed, and the round's `claim()` freezes the stake for `penaltyMultiplierNonRevealed` (2) x L x 2^depth blocks, with no random factor (`Redistribution.sol:563-569`). **This is the more likely and the worse case**, and the issue's text ("if the node is selected but its fresh sample is skipped") does not include it.
- **The node is selected but its fresh sample is not written** (frozen, `rounds.Stopped`, block order, overlay, evicting, not fully synced, unhealthy, funds, a sample error, a radius increase: `agent.go:850-958`; or the node was not running in the claim phase of `r-1`). It commits and reveals the stale hash. If that differs from the truth, `claim()` freezes it for `penaltyMultiplierDisagreement` (1) x L x 2^depth blocks with probability `penaltyRandomFactor` / 100, which is 100 in this source (`Redistribution.sol:145-147`, `:550-559`; the deployed value on Gnosis was not read).

A stale sample needs no stale commit key for round `r`. Which stale rounds hold a sample without the next round's key (read from code): the round in progress at the moment of the renumbering or step back (sample taken, commit not yet sent), and rounds whose old commit was removed (`endCommit`, `notOwed`). So in most cases at most one or two rounds per node.

**Path 2: a stale commit key makes the node skip a round. Confirmed; no freeze.** `handleCommit(r)` returns at once when `CommitKey(r)` exists (`agent.go:439-442`). The stale key has no commit on the new chain, and the contract freezes only commits that are on chain (`Redistribution.sol:528-569` iterates `currentCommits`), so a stale key cannot freeze the stake. What it costs (read from code, not run):
- the round's reward, if the node was selected;
- reveal attempts in the reveal phase: `commitOnChain` (`revealer.go:1009-1087`) answers "possibly committed" when `CommitConfirmed` is set, or when the node's nonce at the last commit block is above the stale commit's nonce (`:1104-1120`), which holds after a state-preserving renumbering, where account nonces continue. The reveal's estimate reverts (`NoCommitsReceived` or `NoMatchingCommit`), and the last-chance reveal is sent with the fallback gas limit and mined as reverted, costing its fee;
- after a history replacement the nonce check can instead find the stale commit "not mined", and `notOwed` sends a late cancellation of the stale commit (`revealer.go:928-958`). The cancellation reuses the stored commit's nonce (`cancelAtNonce`, `pkg/transaction/cancelreveal.go:116`, `:134`), not a new one, so the nonce floor does not hold it back; it may be mined if that nonce is free on the new chain, and costs its fee. Every new transaction, in contrast, is signed at or above the floor, which after a history replacement is above the account's real nonce: those wait behind the gap until the operator starts once with `transaction-reset-nonce-floor` (nonce-floor spec, sections 2 and 4);
- with a listed reveal pending, the reveal guard may cancel the node's own pending non-lottery transactions in front of it in the last blocks of the phase (`revealguard.go:118-130`);
- a stop in that round waits for the stale reveal, up to the end of its reveal phase (`revealer.go:570-618`).

**Path 3: a stale `HasRevealed`.** `handleClaim(r)` proceeds to the winner check (`agent.go:643-676`), which answers "not a winner" or reverts, because the node made no reveal in the new round. No claim is sent. A stale `HasRevealed(r)` comes with a stale key in the same entry (a reveal needs the key), so the round was already skipped by path 2. Read from code; no change needed.

**Path 4: the claim's sample.** `handleClaim` reads `SampleData(r-1)` only after the node's own reveal of round `r` in the new numbering (`agent.go:643-647`, `:700`), and that reveal used the same entry its commit used. Not stale. Read from code; no change needed. Option B in the issue also changes `handleClaim`; this spec does not.

**Path 5: a sample taken against the previous round's anchor, without any renumbering. Needs two reads answered from different blocks.** `handleSample` runs the play check first (`agent.go:894`), and `isParticipatingInUpcomingRound` reverts with `WrongPhase` in the reveal phase (`Redistribution.sol:834-836`); that revert is retried a block later (`redistribution/estimaterevert.go:72`, `agent.go:811-841`). So `makeSample` runs only after the play check was answered from a claim-phase block. `makeSample` then reads the anchor at `latest` (`agent.go:1027`, `redistribution/redistribution.go:228-246`). If that second read is answered from an **earlier** block than the play check, still in the reveal phase of `r - 1` (a load-balanced provider whose backends differ by a block, or a failover switch to a lagging endpoint between the two calls), `currentRoundAnchor()` returns round `r - 1`'s own anchor when nobody revealed in `r - 1` (`Redistribution.sol:777-779`), and reverts with `FirstRevealDone` otherwise (`:788-790`). So, only in a round without reveals and only with the two reads answered from different blocks, a sample can carry the wrong anchor, and today it is committed. Its reveal then carries a hash computed against the wrong anchor, which disagrees with the neighbourhood's truth and is frozen for disagreement (`Redistribution.sol:550-559`) unless it is chosen as the truth itself. Reasoned from the code and the contract, not run; rare on Gnosis, where almost every round has a reveal (calculated from `docs/experiments/reveal-before-stop/spec.md`: reveals in 3,393 rounds of about 3,410 in 30 days, assuming that count is of rounds with at least one reveal). The chosen design refuses such a sample too (below), for that reason.

**A side effect for state-preserving renumberings (read from the contract, not in scope).** `commit()` reverts with `MustStake2Rounds` while `lastUpdatedBlockNumberOfAddress >= block.number - 2L` (`Redistribution.sol:303-305`). After a renumbering that steps back with the contract state kept, a node whose stake was last updated at a block number above the new head minus 2L cannot commit at all, stale sample or not, until the new numbering passes that number. That limits path 1 for such nodes by accident and is not a protection to rely on: a node that staked long ago is not covered.

### Corrections to the issue

- "If the node is selected but its fresh sample for that round is skipped": **corrected**. The node commits a stale sample whether or not it is selected; the unselected case is the more likely and ends in a certain non-reveal freeze when the round is claimed (above).
- "After a renumbering and a restart with `--resync`": **corrected**, the restart is not needed. Stale data is also reached within one run, after a step back of 64 blocks or fewer, or after a detected one (cases 2 and 3 above).
- "a stale `CommitKey(r)` makes it treat the round as already committed and skip it": **confirmed**, and it can also cost reveal fees, a late cancellation and a stop wait (path 2), but never a freeze.
- "`--resync` clears only the highest-head record": **confirmed** for the lottery's state (`node.go:851`, `:2467-2474`).
- "Stored data without the field is accepted as today" (option B): see the comparison below; the chosen design needs no new field for samples.

## Hypothesis

A sample answers one question: which chunks of the reserve are closest to the round anchor. The contract fixes round `r`'s anchor before the claim phase of `r - 1` and does not change it before the commit phase of `r` ends (read from the contract: `currentRoundAnchor()` returns `nextSeed()` in the claim phase and `currentSeed()` in the commit phase, `Redistribution.sol:774-792`; both compute from `seed` and `currentRevealRound` for round `r`, `:711-738`; those two change only in `reveal()`, `:379-386` and `:674-676`, which reverts outside the reveal phase). So on one chain history, a sample correctly taken for round `r` always carries round `r`'s anchor at the round's commit phase. Data from another history carries another history's anchor, which differs as soon as any first reveal of a round differed between the two histories (calculated: `seed` is hashed with `block.prevrandao` at each round's first reveal; distinct inputs give distinct keccak outputs except with negligible probability).

If the node reads the contract's anchor for round `r` before **every** commit and refuses a sample whose `Anchor1` differs, no stale sample is committed, whether it came from before a restart or from earlier in the same run. If the node stores the anchor its commit was made with next to the commit key, the same comparison shows that a stored key belongs to another history, and the contract can then be asked whether the node's overlay has committed in the round before the key is given up. A key whose anchor matches, or whose commit the contract reports, is kept, so an owed reveal of the current history is never dropped.

## Design

Terms used in this section:
- A sample or commit key is **trusted** when this run wrote it and the block order check has reported no step back (unconfirmed or confirmed) and no forward jump since. Everything else is **unchecked**: data loaded from the store at start, and data written before such a report in this run. Trust matters only when the anchor cannot be read (section 1) and for which keys are checked (section 2).

### Options compared

**Table: options for recognising stale round data**

| | B: sample age (`TakenAt`, refuse older than 2 x L x block time) | A: mark at the first confirmed head after `--resync` | C: block hash of a reference block stored with the round data | I: commit only samples taken in this run | **D: the contract's round anchor, at every commit (chosen)** |
|---|---|---|---|---|---|
| Stale sample, after a restart | caught only if older than 2 rounds of wall time (below) | caught above the head's round; **missed** at the head's round and the one before (below) | caught | caught | caught |
| Stale sample, within one run (cases 2 and 3) | caught only if old enough | **missed** (needs `--resync`) | caught, if checked at every commit | **missed** | caught |
| Stale commit key (round skipped) | **not addressed** | caught above the head's round | caught, with a reference block deep enough | **not addressed** | caught for keys stored by this build (`CommitAnchor`) |
| Depends on the wall clock | yes: a clock step or a different block time after the switch moves the limit | no | no | no | no |
| Depends on `--resync` | no | yes | no | no | no |
| False refusal on Gnosis | a restart of more than about 1.5 rounds between sample and commit; with the issue's change to `handleClaim`, a claim after a long stop | a plain `--resync` (no renumbering) between sample and commit drops a valid sample | a reorganisation of the reference block | **every** restart between the sample and the commit loses that round (a changed send) | none on the same history (read from the contract); a sample with the wrong anchor (path 5) is refused, which is intended |
| Risk to an owed reveal | none if applied to samples only | high if "treat as absent" reaches `beginCommit`: a new key overwrites the one whose commit is on chain, the commit estimate answers `AlreadyCommitted`, the reveal with the new key reverts, the stake is frozen | high if used on the reveal path: a reorganised or forked reference block would drop a valid key | none | none: never used on the reveal path; a key is given up only on a mismatch in its own round's commit phase **and** a contract answer that the overlay has not committed in the round |
| Upgrade mid-round | data without `TakenAt` accepted as today | n/a | data without the hash accepted as today | n/a | samples: no new field (`Anchor1` is stored since upstream); keys without `CommitAnchor`: today's behaviour |
| New state and writes | 8 bytes per sample, no new write | a persisted marker of rounds, one new write after the resync | about 40 bytes per round, plus a header read at write unless an existing read is reused | none | 32 bytes (`CommitAnchor`) in the commit key's existing synced write; an in-memory record of what is unchecked |
| Extra calls on Gnosis | none | one header read after a resync | a header read at each use | none | **one `eth_call` before every commit** (a commit happens only in a round the node was selected for); one more read for an unchecked key, and a commit gas estimate only on a key mismatch |

**Option B misses short step backs (calculated).** A sample taken in the old numbering at phase block 76 of round `r - 1` is used at the start of the new numbering's round `r`. With a step back of `S` blocks, a restart that took `T` of wall time and block time `bt`, its age then is `(L - 76 + S) x bt + T`. B refuses it when that exceeds `2 x L x bt`, that is when `S + T / bt > L + 76`: 228 blocks at L = 152. A step back of 100 blocks with a 5-minute restart at 5 s blocks (60 blocks) gives 160, and the stale sample is committed. Within one run (cases 2 and 3) the sample is younger still. #935's live check stepped back 451 blocks and would have been caught. B also changes nothing about stale commit keys.

**Option A is ambiguous exactly where it matters (read from code).** After a step back to a head in round `R`, the old numbering's stored rounds cover up to 10 rounds below its last round, which is above `R`. They therefore include round `R - 1`, whose sample `handleCommit(R)` reads, and round `R`, whose key it checks. Data at `R - 1` and `R` can also belong to the current numbering (a `--resync` with no renumbering, after a restart between the sample and the commit), so a rule based on round numbers cannot tell them apart. A also misses cases 2 and 3, which involve no `--resync`.

**Why D over C.** Both detect a history replacement. D asks the question the contract itself asks (is this the anchor of the round), needs no reference block deep enough to be safe from a reorganisation, needs no new field for samples (old samples carry `Anchor1`, so they are checked too), and cannot be fooled by an endpoint serving a minority fork with a different block hash at the reference height. C's one advantage is a replay in which every round's first reveal used the same `prevrandao`, so the seeds, and therefore the anchors, are identical in both histories. On Gnosis `prevrandao` is the beacon chain's randomness (assumption, from the chain's design). On the local test chain, anvil 1.5.1 (the installed version, commit `b0a9dd9`) sets each block's `prevrandao` to `keccak256(parent hash, block number)` (read from anvil's source, `crates/anvil/src/eth/backend/mem/mod.rs:1349-1355` at that commit, not run). It is deterministic, but a replayed block has another timestamp and therefore another hash, so from the second replayed block on `prevrandao` differs from the old history. Anchors are therefore equal in a replay only if no round's first reveal falls after the first replayed block, or nobody revealed in either history. The measurement records both anchors in every run.

**Why every commit and not only data loaded at start.** Cases 2 and 3 produce stale samples within one run, so a check limited to loaded data misses them. The alternative, checking only samples written before a step back or forward jump reported in this run, still misses case 2, which is never reported. Checking every commit catches all three and also path 5, for one `eth_call` per commit; a commit happens only in a round the node was selected for and took a sample, so on Gnosis that is a minority of rounds (assumption, above).

**Why not I.** I catches only stale samples from before a restart, and it changes a send on Gnosis: a node restarted between its sample and its commit would skip a round it commits today.

### 1. The anchor check before every commit

In `handleCommit(r)` (`agent.go:428-523`), after the round, block order and overlay checks and `waitForCommitRound` (`:463-506`), and before `skipBehindBlockedNonce` and `commit` (`:508-512`), the node reads `currentRoundAnchor()` at block `r x L` (the first block of round `r`, with the round length the node plays with) through `CallAt` (`pkg/transaction/transaction.go:262-264`).

**Reading.** Within one read, the failover backend moves to the next endpoint only on a transport failure, and returns a JSON-RPC error answer at once (`pkg/transaction/failover/classify.go:36-42`, `failover.go:213-214`). An endpoint without block `r x L` answers with such an error (for example "header not found"), and `waitForCommitRound` can return before the endpoint reaches round `r` (it sends when its own read fails or its attempts run out, `agent.go:577-586`). So the node **retries every failed read, whatever the error, once per block time**, until the read deadline: the node's estimated block reaching the middle of the commit phase (phase block 19 at L = 152, `L / 8` in general), or the handler's context ending (the commit phase's context is cancelled when the reveal phase starts, `agent.go:273-275`), whichever comes first. Because an error answer never moves the failover backend to another endpoint, each failed read on the endpoint in use is followed at once by the same read through `CallAtElsewhere` (`pkg/transaction/transaction.go:265-268`; read-only, the endpoint in use stays in use); `ErrNoOtherEndpoint` counts as a failed read. That leaves the second half of the phase to the commit and its replacements (#796). A revert answer is retried too; at block `r x L` the function is in its commit branch (`Redistribution.sol:777`) and does not revert on a contract at that address, so a revert means a wrong or missing contract and is not a mismatch.

The read is pinned to block `r x L` rather than `latest`, so an endpoint that lags into the reveal phase of round `r - 1`, where the function returns another value or reverts (`Redistribution.sol:777-790`), gives an error instead of a false mismatch.

**Outcomes:**
- **Equal** to `Anchor1`: commit as today.
- **Different**: no commit. The `SampleData` field of round `r - 1` is cleared (only that field: the entry can hold a commit key and reveal of round `r - 1` from the current history). One error line, `not committing: the stored sample was taken against a different round anchor than the contract's; round data from before a renumbering or step back of the chain causes this`, with `round`, `stored_anchor`, `contract_anchor`; `bee_storageincentives_stale_round_data_total{kind="sample"}` increases.
- **No answer by the read deadline.** A trusted sample is committed as today, with one warning `committing without checking the sample's round anchor: the read failed`. An unchecked sample is not committed, with one warning `not committing: the round anchor of a sample from before a restart or step back could not be read`, counted as `kind="sample_unverified"`; the sample is kept.

  Why the split: an unchecked sample is exactly the data that can be stale, and committing a stale sample risks a 2 x L x 2^depth freeze, while not committing costs one round's reward. A trusted sample can be stale only through case 2 (an undetected step back of 64 blocks or fewer that also replaced the round's first reveal) at the same time as half a commit phase without an answer from any endpoint; refusing it would cost rounds on Gnosis whenever an endpoint cannot answer, for a combination this spec judges rarer than the endpoint failures (assumption; the probe below measures how often the read fails).

`redistribution.Contract` gains `RoundAnchorAt(ctx, block uint64) ([]byte, error)`: the existing `ReserveSalt` call (`redistribution/redistribution.go:228-246`) made with `CallAt`.

### 2. The anchor of a commit key

`RoundData` gains `CommitAnchor []byte`: the `Anchor1` of the sample the commit was made with. `beginCommit` (`revealer.go:475-496`) stores it in the same synced write as the key, before the commit is sent. `RemoveCommitKey` clears it. Since every commit is checked (section 1), a new key's `CommitAnchor` is the round's anchor.

In `handleCommit(r)`, when `CommitKey(r)` exists:
- trusted, or unchecked without `CommitAnchor` (stored by an earlier build): return as today, no read;
- unchecked with `CommitAnchor`: run the round, block order and overlay checks and the round wait as for a commit, then read the anchor at `r x L` as in section 1.
  - **Equal**: the key becomes trusted (it leaves the unchecked set), and the handler returns as today. A commit published again from the sample phase (`agent.go:297-302`) then makes no second read.
  - **No answer by the read deadline**: return as today; the key stays unchecked.
  - **Different**: first, each of the round's stored commit hashes (`CommitTxs`, `redistributionstate.go:387-398`) is looked up with `TransactionStatus` (`pkg/transaction/transaction.go:258`). If any is pending or mined, or a lookup fails, the key is kept and the handler returns as today, one warning `a stored commit key differs from the round's anchor, but one of its commit transactions is pending or mined; keeping the key`, `kind="commit_key_kept"`. This covers a commit still in a pool, which the estimate below cannot see: an old commit left pending by a history replacement, or a node that crashed right after broadcasting its commit and restarted in the same commit phase. Only when every listed commit is answered as not found, reverted or cancelled does the node ask the contract whether its overlay has committed in round `r`: a gas estimate of `commit(0x00..00, r)` from the node's address at `latest`, classified with the existing `redistribution.EstimateRevert` (`docs/experiments/reveal-owed/spec.md`). No transaction is sent.
    - `AlreadyCommitted()`: the overlay has a commit in this round, so the key may be the one that made it (an old signed commit mined again, a sample taken against the wrong anchor in path 5 before this change, or another node with the same overlay). The key is kept and becomes trusted, one warning `a stored commit key differs from the round's anchor, but the contract reports a commit by this overlay in the round; keeping the key`, `kind="commit_key_kept"`. The reveal path then runs as today.
    - The estimate passes: no commit of this overlay is on chain in round `r`, so the key cannot be owed. The whole entry of round `r` is deleted with a synced write, through the Revealer under `commitGate` (`revealer.go:140`), as `endCommit` and `notOwed` change keys (`:501-511`, `:910-931`), so no commit of the round can be in progress at that moment: key, commit and reveal hashes, `CommitConfirmed`, `HasRevealed`, and its `SampleData` (a sample of round `r` is taken in round `r`'s claim phase, which has not started, so it is stale too). One warning, `removed a stored commit key made against a different round anchor than the contract's for this round; round data from before a renumbering or step back of the chain causes this`, `kind="commit_key"`. `handleCommit` then continues to the sample, with section 1's check.
    - Any other revert or error: the key is kept, the handler returns as today.

**Why this never drops an owed reveal (read from the contract and the code).** A key is deleted only when the contract, asked in the round's own commit phase, reports no commit by this overlay in the round: then no reveal can be owed for it. Every other outcome keeps the key. Nothing on the reveal path changes: `handleReveal`, `revealStep`, `commitOnChain`, the reveal guard, `Pending`, the early reveal, `owedAcrossStep`, `OwedRound`, `roundsOwing`, `stillOwed` and the purge read round data exactly as today.

**Remaining window (assumption).** The transaction lookups and the estimate see only what the node's endpoints know when they answer. A commit of this overlay for round `r` that reaches the chain after both, and that the node did not list (it is not in `CommitTxs`, so the deleted entry does not track it), would sit next to the new commit; the new commit's own estimate would then answer `AlreadyCommitted` and mark the new key as confirmed, and its reveal would fail. The only such commit is an old signed commit of this node for the same round number, broadcast again by someone in the few blocks between the node's own calls and still listed nowhere in its state. Not handled.

### 3. What is unchecked

`RedistributionState` keeps two in-memory sets, filled in `NewRedistributionState` from the loaded status: the rounds with a sample and the rounds with a commit key. `SetSampleData` removes the round from the first; `SetCommitKey` and `RemoveCommitKey`, and a matching read or an `AlreadyCommitted` answer (section 2), from the second. When the block order check reports a step back (unconfirmed or confirmed) or a forward jump, every round then holding a sample or a key is added to the sets. The hooks are the step-back callback, `BlockOrder.setOnStepBack` (`blockorder.go:171-175`, today used by the Revealer at `revealer.go:332-335`; the callback becomes a list or a second callback), and the forward-jump branch, `logJump` (`blockorder.go:281-288`), which gains a callback of the same kind. A confirmed step back always follows an unconfirmed one, which already fired the callback. Nothing about them is persisted.

### 4. Behaviour changes, and what does not change

On Gnosis with block numbers that only grow:
1. **One `eth_call` before every commit.** The commit is sent one read later. The anchor always matches on the same history (read from the contract), so the commit itself is today's. The local test chain measures the delay (below).
2. **A sample with the wrong anchor (path 5) is not committed.** Today it is committed and would be revealed with a hash computed against the wrong anchor (reasoned, not run).
3. **A restart in the commit phase of a round the node committed in** adds one read before the handler returns as today.
4. **An unchecked sample whose anchor cannot be read by the middle of the commit phase is not committed** (today it is). This happens only after a restart between the sample and the commit together with endpoints that cannot answer the read for half a phase; the probe below measures how often the read fails.
5. **A trusted sample whose read keeps failing is committed at the read deadline** (phase block 19 at L = 152) instead of at once, which halves the time the commit has for its replacements within the phase (#796).
6. 32 more bytes in the commit key's synced write.

The reveal path, the claim, the purge and `--resync` are unchanged. Rounds 0 to 2: no change (`agent.go:444-448`, `:874-879`).

### 5. What remains after this change

- **Keys from earlier builds.** Commit keys stored by a build without this change carry no `CommitAnchor` and keep today's behaviour. The purge deletes a round 10 rounds after it, **except** a round whose key has no mined reveal, which it keeps, with the round before it, while `stillOwed` reports it (`redistributionstate.go:544-553`, `revealer.go:1353-1357`): until a confirmed head is at or past that round's claim start. After a step back with `--resync`, the record is cleared and the new heads are below the old rounds, so such keys stay until the new numbering passes them (read from code). Upgrading at least 11 rounds before a planned switch (calculated: about 2.3 hours at 152 blocks of 5 s) therefore leaves no anchor-less key with a mined reveal, but can leave anchor-less keys of rounds whose reveal was missed or not yet recorded. Those can still cost the skip and fees of path 2, not a freeze.
- **A node that starts after the commit phase of a round with a stale key** does not reach the check in that round and sends failing reveal attempts for it (path 2: fees, a possible late cancellation and stop wait; no freeze).
- **A trusted sample that is stale** (case 2) **with no anchor answer** for half a commit phase is committed (section 1).
- **Equal anchors in two histories** (the C comparison above).
- **A key check against a lagging endpoint.** The commit estimate of section 2 runs at `latest`. An endpoint whose `latest` is still in round `r - 1` answers `CommitRoundNotStarted()` (`Redistribution.sol:311-313`), which is "any other revert": the key is kept and the round is skipped, as today (read from the contract and section 2).

## Tests (written first; each must fail on `main` where marked)

Package `storageincentives`, with the existing fake contract and backend (`agent_test.go`, `export_test.go`). The fake contract gains `RoundAnchorAt`, answering per block and per call (a value, a JSON-RPC error answer, or a transport failure) and counting calls, and a commit gas estimate answering `AlreadyCommitted()`, success or an error.

1. **Stale sample after a restart, node not selected.** Status loaded with `SampleData(r-1).Anchor1 = X`, no key for `r`; the play check answers "not playing" in the claim phase of `r - 1`; the contract's anchor at `r x L` is `Y`. In `r`'s commit phase: no `Commit` call; `SampleData(r-1)` absent afterwards; counter `kind="sample"` is 1. **Fails on `main`** (it commits).
2. **Stale sample after a restart, selected but the fresh sample skipped** (evicting): same outcome. **Fails on `main`.**
3. **Stale sample within one run, detected step back (case 3).** No restart. The node samples in round `R`'s claim phase (anchor `X`); the heads step back more than 64 blocks into round `R - 1` and are confirmed; they regain the record in `R`'s claim phase, after `handleSample(R)` was refused; the contract's anchor at `(R + 1) x L` is `Y`. No commit in `R + 1`. **Fails on `main`.**
4. **Stale sample within one run, undetected step back (case 2, 64 blocks or fewer).** No step-back report; the sample written this run has anchor `X`, the contract's is `Y`: no commit. **Fails on `main`.**
5. **Anchor equal**, for a loaded sample and for one written this run: the commit is sent with the same depth and sample hash as on `main`.
6. **Pinned read.** The fake answers `Y` at `r x L` and `Z` at `latest`; a sample with anchor `Y` is committed.
7. **JSON-RPC error answer, then an answer.** The first two reads answer "header not found" (an `rpc.Error`, not a transport failure); the third, one block time later each, answers `Y`; the sample (anchor `Y`, loaded) is committed. The reads are one block time apart (fake clock).
8. **No answer by the read deadline, unchecked sample**: every read answers "missing trie node" until phase block 19: no commit; `kind="sample_unverified"` is 1; the sample kept; no read after the deadline. **Fails on `main`.**
9. **No answer by the read deadline, trusted sample**: committed, one warning.
9a. **A JSON-RPC error answer on the endpoint in use, a value elsewhere.** `CallAt` answers "header not found"; `CallAtElsewhere` answers `Y`: the sample (anchor `Y`) is committed at once, no wait of a block time. With `ErrNoOtherEndpoint` from `CallAtElsewhere`, the read is retried a block time later.
9b. **The read loop ends with its context.** Every read fails; the handler's context is cancelled (the reveal phase starts) before the read deadline: the loop returns at once, no further read, no commit.
10. **A step-back report makes trusted data unchecked**: a sample written this run, then an unconfirmed step back reported and resolved; reads fail until the deadline: no commit.
11. **Stale key, no commit on chain.** Loaded `CommitKey(r)` with `CommitAnchor = X`, `HasRevealed` and two reveal hashes; a trusted sample for `r - 1` with anchor `Y`; contract anchor `Y`; the commit estimate passes. The entry of round `r` is deleted, then a commit is sent with a new key whose `CommitAnchor` is `Y`. **Fails on `main`** (it skips).
11a. **Stale-looking key, commit still in the pool.** As 11, but `TransactionStatus` of the stored commit hash answers pending (and, separately, a lookup error): the key kept, no commit estimate, no new key, skip. **Mutation:** skip the lookup; the test fails.
12. **Stale-looking key, commit on chain.** As 11, but the commit estimate answers `AlreadyCommitted()`: no new key, no `Commit` send, the old key kept and trusted, and the reveal phase reveals with the old key as on `main`.
13. **Stale-looking key, estimate error**: the key kept, skip.
14. **Unchecked key, anchor equal**: no commit, the key and its entry unchanged, the reveal as on `main`; the commit published again from the sample phase in the same round makes no second read.
15. **Unchecked key without `CommitAnchor`** (JSON from the current format): no read, skip as on `main`.
16. **Unchecked key, no answer by the deadline**: the key kept, skip; still unchecked afterwards.
17. **The reveal path is not checked.** An unchecked key with a mismatching `CommitAnchor`, the node started in `r`'s reveal phase: the reveal is sent exactly as on `main` (same calls to the fake contract), and no `RoundAnchorAt` call or commit estimate is made.
18. **Restart with `--resync` in the commit phase after a commit.** The commit is mined; the node restarts (state reopened, highest-head record cleared) still in the commit phase; the anchor matches; the key is kept and the reveal is mined in the reveal phase.
19. **Format.** `beginCommit` stores `CommitAnchor` in the same synced write as the key, before the send (a recording store); the status round-trips through JSON; a stored status without the field loads with `CommitAnchor` nil; `RemoveCommitKey` clears it.
20. **Only the sample field is cleared.** Round `r - 1` holds a key and a mined reveal of the current history next to the stale sample: after the refusal, its key, reveal hashes and `HasRevealed` are unchanged.
21. **No read before the checks.** During an unresolved step back (`order().MayPlay` false) no `RoundAnchorAt` call is made.
22. **Logging.** One line per round and kind, whatever the number of `handleCommit` calls in the round.

**Table: mutations and the tests that catch them**

| Mutation | Caught by |
|---|---|
| remove the sample check | 1, 2, 3, 4 |
| check only samples loaded at start | 3, 4 |
| compare `Anchor1` with itself, or with the key's anchor | 1, 6 |
| treat no answer as equal for an unchecked sample | 8, 10 |
| refuse a trusted sample with no answer | 9 |
| stop retrying on a JSON-RPC error answer | 7 |
| retry past the read deadline | 8 |
| retry without waiting a block time | 7 |
| read at `latest` instead of `r x L` | 6 |
| do not add rounds to the unchecked sets on a step-back report | 10 |
| clear the whole entry of `r - 1` instead of its sample field | 20 |
| remove the key check | 11 |
| delete the key without the commit estimate | 12 |
| delete the key without looking up its commit hashes | 11a |
| no read through `CallAtElsewhere` after an error answer | 9a |
| keep reading after the context ends | 9b |
| delete the key on an estimate error | 13 |
| drop the key when the read fails | 16, 18 |
| drop the key when the anchors are equal | 14, 18 |
| keep the key unchecked after a matching read | 14 |
| apply the check on the reveal path | 17 |
| do not store `CommitAnchor` in `beginCommit` | 11, 19 |
| read before the round and block order checks | 21 |
| log at every call | 22 |

## Protocol impact

None. The change reads one contract view function (`currentRoundAnchor`, already called by `ReserveSalt`) at an explicit block, makes one commit gas estimate in the rare key-mismatch case (an estimate, never a sent transaction), and adds one field to locally stored data. No message format, protocol ID, handshake field, overlay derivation or contract ABI changes. `.github/protocol-freeze.lock` fingerprints protocol names and versions, the handshake protobuf, `/swarm/`, six lines of `pkg/config/chain.go` and the `go-storage-incentives-abi` version; none of them is in a file this change touches (`pkg/storageincentives/`, `pkg/storageincentives/redistribution/`). What a peer receives is unchanged. What the contract receives changes only in that a stale commit is not sent.

## Measurement

### The defect and the fix, on the local test chain

`scripts/localchain/` (`docs/agent-playbooks/local-test-chain.md`), 2 s blocks, L = 152, two nodes (both always selected, at depth 0). Two arms, `origin/main` and the change, each run end to end with its own build for every node (the stale data of the change arm must be written by the change, so that its keys carry `CommitAnchor`). Three runs per arm and per scenario (rule 7).

**The nonce floor.** After `fault stepback` replaces history, each node's nonce floor (#934, on the base since `cbe879991`) is above its real account nonce, and every new transaction waits behind the gap (`docs/experiments/nonce-floor/spec.md`, sections 2 and 4); `--resync` leaves the floor. Without care, `main` would sign its stale commit and never get it mined, and the run would read as "no defect". Two measures: the restart scenario starts `n1` once with `transaction-reset-nonce-floor: true` in both arms and records the value its start line reports as deleted; and in both scenarios a commit counts as **sent** when the node's endpoint proxy records it (harness addition 6), whether or not it is mined. Read from code: `SetSampleData` follows the `produced sample` line (`agent.go:964-966`) and `handleCommit` sends a commit only with a sample present, so a commit sent for round `R + 1` with no `produced sample` line for round `R` after the step back proves that the stale sample was committed.

**Scenario R: restart with `--resync`.** Round numbers relative to a round `k` at least 2 rounds after the first commit:

1. Start; wait until both nodes commit and reveal in consecutive rounds.
2. In round `k - 1`'s reveal phase, after the round's reveals are mined: `fault save s1`. Record the head.
3. Let rounds `k` and `k + 1` play. In round `k + 1`'s claim phase, after `n1` logs `produced sample` for round `k + 1`, read the anchor (harness addition 3) and record `n1`'s sample hash. Switch `n2`'s lottery off (`PATCH /redistributionstate`, harness addition 4) so that it stays connected (keeping `n1` healthy) but plays no more. Then, before round `k + 2` starts: `fault stepback s1`.
   `n1`'s store now holds stale samples for `k - 1`, `k` and `k + 1`, stale keys for `k` and `k + 1`, and no key for `k + 2`.
4. Stop `n1` and start it with `--resync` and `transaction-reset-nonce-floor: true` (harness addition 1); record the floor value it reports; remove the setting for later starts.
5. Replayed round `k`: the anchor of round `k` was fixed before the save, so the stale key `k` matches it. Expected on both arms: skipped (on the change, the key is kept because the anchors are equal).
6. Replayed round `k + 1`: nobody revealed in the replayed round `k`, so the anchor differs from the old one. Expected: `main` skips (stale key); the change asks the contract, which reports no commit, removes the key and commits with its fresh sample.
7. Replayed round `k + 1`'s claim phase: `fault nocall n1` from the claim phase's first block for 40 blocks (harness addition 2), so `n1` takes no fresh sample; `fault pass n1` at least 5 blocks before round `k + 2`. Expected: `main` commits and reveals the sample hash recorded in step 3; the change does not commit, logs the stale-sample line, and its counter is 1.
8. Read the anchor at `(k + 2) x L` and stop.

**Scenario W: within one run, no restart (case 3).**

1. As R, steps 1 and 2, with the save in round `k - 1`'s reveal phase.
2. Let rounds `k` to `R` play, with `R` at least `k + 1`, so the step back below is more than 64 blocks. In `R`'s claim phase, right after `n1` logs `produced sample` for round `R`, read the anchor, switch `n2`'s lottery off, and `fault stepback s1`. Neither node is restarted.
3. Both nodes log the step back and stop playing. In the replayed claim phase of `R`, `handleSample(R)` is refused (still stepped back) and the heads regain the record later in the same claim phase (the record was set in that claim phase). Expected: `main` sends a commit for `R + 1` (recorded by the proxy; it is signed above the real nonce and not mined, see above), with no `produced sample` line for `R` after the step back; the change sends none, logs the stale-sample line, and its counter is 1.

**Scenario U: unchanged behaviour, no step back.** Three runs per arm, each with the following, and with every normal round in them also compared:
- **Restart between sample and commit:** stop `n1` after its `produced sample` line and start it again before the next commit phase. Expected on both arms: a commit sent and mined, a reveal equal to the round's `TruthSelected` hash; on the change, one anchor read logged (debug level) and found equal.
- **Restart in the commit phase after a commit:** stop `n1` after its commit is mined and start it again in the same commit phase. Expected on both arms: no second commit, the reveal mined; on the change, one read, equal, and no commit estimate.
- **Every normal round:** the block at which the commit is mined, counted from the commit phase's first block, on the change against `main`. The extra read must not move the commit by more than one block on average; the spread of both arms is reported. No stale-data line, counter at 0.

**Recorded per run:** the anchors of the rounds concerned in both histories; `n1`'s commits as sent (proxy) and as mined, its reveals and their revealed hash (harness addition 5); `produced sample` lines with their times relative to the step back; the floor value deleted at restart; the new counter and lines.

**A run of R or W is valid** only if `main`'s node did not log `skipping round ... nonce ... blocked` for the round in question (`agent.go:525-553`): leftover transactions from the replaced history can be marked blocked by the transaction watchdog (`pkg/transaction/watchdog.go:390-399`), and `skipBehindBlockedNonce` then skips the commit before it is signed (`agent.go:508`). Such a run is recorded and repeated, not counted as a negative result. `collect.py` collects that line (harness addition 5). A run is also valid only if `n1` held a stale sample for the round in question and no key for the next round, produced no fresh sample for it after the step back, and the old and new anchors of the next round differ. A run whose anchors are equal is recorded, not counted, and repeated; if it happens twice, the anchors are made to differ by switching `n2` off one round earlier in the old history, so that the two histories' first reveals differ.

**A pass:** in every valid run of R, `main` reveals in round `k + 2` the hash produced before the step back, the change sends no commit in `k + 2`, the change commits in `k + 1` and `main` does not, and both skip `k`. In every valid run of W, `main` sends a commit for `R + 1` and the change does not. In U, no difference in what is sent and the commit timing as stated.

**A negative result:**
- the change sends a commit with a sample produced before a step back, or skips round `k + 1` in R while the contract reports no commit, or drops a key whose anchor matched: the change fails;
- `main` does not send the stale commit in a valid run of R or W: the defect as reasoned above does not occur as described. Work stops until the cause is found; the claims of the Problem section are corrected in the issue before any merge;
- in U, the change commits later than `main` by more than one block on average, or logs `sample_unverified` while the endpoint answered.

Not covered on this setup: the freeze itself (with `n2` switched off, `n1`'s reveal is the round's only reveal and becomes the truth, so `main` is not frozen; the freeze is reasoned from the contract), the unselected case (both nodes are always selected; unit test 1 covers it), and case 2 (an undetected step back that also replaces a round's first reveal; unit test 4 covers it).

**Harness additions**, each with a unit test in `scripts/localchain/test_localchain.py` that fails when the addition is broken:
1. `node stop NODE` and `node start NODE [--resync] [--reset-nonce-floor]`. #935's live check restarted `n1` by hand.
2. `wait-block B`: returns once the head is at least `B`, so faults can be switched at phase boundaries.
3. `anchor [BLOCK]`: prints `currentRoundAnchor()` at a block (default the head) and writes it to `faults.log`.
4. `lottery NODE off|on`: `PATCH /redistributionstate` on that node.
5. `collect.py`: the revealed hash and depth of each reveal (from the `Revealed` event), `produced sample` hashes per round marked before or after the last step back in `faults.log`, the `skipping round ... nonce ... blocked` line per round, and the new lines and counter, in `rounds.tsv`.
6. `rpcproxy.py` records every `eth_sendRawTransaction` it passes on: the transaction hash, its target, the method selector and, for a commit, the round argument; `collect.py` adds a `commit_sent` column.

### How often the anchor read fails on real endpoints

The Gnosis risk of behaviour change 4, and the cost of the retries, depend on how often `currentRoundAnchor()` at block `r x L` fails on the endpoints operators use. A probe script, `scripts/anchor-probe.py`, reads it every round shortly after `r x L` (at phase blocks 1, 2, 5 and 19, retrying once per block time as section 1 does), and once at `latest` in the claim phase of `r - 1`. It records per read: the outcome (value, JSON-RPC error answer with its message, transport failure, timeout), the latency, and whether the value at `r x L` equals the one read in the claim phase of `r - 1` (the invariant this spec relies on, measured on a live chain). Endpoint URLs come from the environment and appear in the results only as `endpoint-1` and so on (rule 10). Three runs of 24 hours on different days, on Gnosis and on Sepolia, with the endpoints the bench nodes use. Reported: the share of rounds in which no endpoint answered by phase block 19, and any round in which the invariant did not hold.

A negative result: any round in which the two values differ on Gnosis or Sepolia (the design's premise is then wrong and work stops), or a share of unanswered rounds high enough that behaviour change 4 would cost a node more than one round a month (calculated from the rate and an assumed one restart between sample and commit per month).

The bench-1 testnet node is not used: it is selected in too few rounds to exercise the changed path more than once per build in days of running, and scenario U runs the same paths on demand, three times per arm.

## Rollout and rollback

Nothing to turn on.

**Stored data.** One new field, `CommitAnchor`, in each round's entry of `redistribution_state`, written only with a new commit key. Status stored by an earlier build is read as today: its samples are checked (they carry `Anchor1`), its keys are not (no `CommitAnchor`). No migration.

**Downgrade.** An earlier release decodes the status without the field (JSON, `pkg/statestore/leveldb/leveldb.go:99-103`) and drops it on its next save; nothing else differs. After a later upgrade, keys stored meanwhile have no anchor and keep today's behaviour until purged (section 5 for owed rounds).

## Upstream portability

Bee `v2.8.3` has the same commit path: `handleCommit` returns on an existing key and commits any `SampleData(round - 1)`, with no selection check (`git show upstream/v2.8.3:pkg/storageincentives/agent.go`, lines 270-300), and its purge deletes only rounds more than 10 below the current one (`redistributionstate.go:327-345` there). Bee has no step-back check, so a running Bee node whose block numbers step back keeps playing with rounds computed from the lower head and reaches stored rounds without any restart (reasoned from reading the `v2.8.3` tree, not run). The port is the same as here: `RoundAnchorAt`, the check at every commit with its retries, `CommitAnchor` and the commit estimate before a key is given up. Bee has no block order check, so it would treat every key and sample written before a restart as unchecked and everything else as trusted. It depends on no other wasp change.

Not tagged `affects-upstream` (rule 11). A renumbering under one chain ID is an edge case, and the claim is reasoned, not reproduced. The evidence that would justify the tag: a stock Bee `v2.8.3` node on the local test chain, through scenario R (with a restart) or W (without), sending a commit and revealing a sample hash it produced before the step back.

## Configuration

No new setting. The anchor matches or it does not. The read deadline (the middle of the commit phase) and the retry pacing (one block time) are derived from the round length and the block time in use, not tuned values; a switch to turn the check off would only re-enable committing a sample that cannot be revealed correctly (rule 8: measure first; the probe measures the read's failure rate, and a deadline setting is filed only if that rate shows a need).

## Documentation the implementation updates

**`docs/DIFFERENCES.md`** (rule 13):
- the #912 row: the "Remaining risk" sentence becomes what remains after this change (section 5 of the Design), with a link to this spec;
- a new row: Bee commits any stored sample of the previous round and skips a round with any stored key; wasp reads the contract's anchor for the round at the round's first block before every commit, does not commit a sample whose anchor differs, and for a key stored before a restart or step back compares the anchor stored with it and, if it differs and the contract reports no commit by the overlay in the round, removes it. Adds `bee_storageincentives_stale_round_data_total{kind}` and the lines; `main`; #933.

**`docs/operators/chain-switch.md`**, "If block numbers did not continue": the recovery steps stay. The "Remaining risk" paragraph is replaced by:
- what the node now does with round data from before the renumbering, and that it is reasoned from the contract and the code and checked on the local test chain (with the runs' results);
- what the operator sees: the stale-sample error and the key warnings, once per affected round, and the counter; nothing to do;
- upgrade at least 11 rounds before a planned switch, so that every stored commit key with a mined reveal carries its anchor; keys of rounds whose reveal was missed can still be without one;
- after the restart, a stale key in a round whose commit phase the node missed can still cost failing reveal attempts and their fees in that round, never a freeze;
- after a history replacement, start once with `transaction-reset-nonce-floor` as step 4 already says: without it, every new transaction, commits included, waits behind the gap.

Generated with help of AI.
