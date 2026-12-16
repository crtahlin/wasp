# Do not commit stale round data after a renumbering of the chain

Issue: [#933](https://github.com/crtahlin/wasp/issues/933). Follows on from [#912](https://github.com/crtahlin/wasp/issues/912) ([#935](https://github.com/crtahlin/wasp/pull/935)), which implemented section 7 of `docs/experiments/chain-profile/spec.md` and left this risk open by decision (operator, 2026-12-14). Related: [#934](https://github.com/crtahlin/wasp/issues/934) (the nonce floor, `docs/experiments/nonce-floor/spec.md`), [#915](https://github.com/crtahlin/wasp/issues/915) (the operator runbook `docs/operators/chain-switch.md`).

Terms used below:
- **Round data** is what the storage lottery stores per round number in the state store: the `RoundData` entry of the redistribution status (`pkg/storageincentives/redistributionstate.go:70-93`), holding the commit key, the sample taken in that round, the commit and reveal transaction hashes and whether the reveal was mined.
- A **renumbering** is a change of the chain under the same chain ID after which block numbers no longer continue: they restart, step back or jump. Two kinds matter here. In a **history replacement** the blocks after some point are replaced by other blocks (a testnet restarted, a restored saved state on the local test chain). In a **state-preserving renumbering** the contract state is kept and only the numbers change (the case the runbook describes for Gnosis, "with the contract state kept, as Gnosis states").
- **Stale** round data is round data written under an earlier numbering or history and read under a later one.
- The **round anchor** of round `r` is the value the redistribution contract's `currentRoundAnchor()` returns for round `r`: the anchor the node samples its reserve against (`makeSample`, `agent.go:1026-1045`, stored as `SampleData.Anchor1`).
- **Loaded from the store** means present in the status the node read at start (`NewRedistributionState`, `redistributionstate.go:110-131`), as opposed to written by the running process.
- A node **owes a reveal** when its commit of the round is mined and the reveal is not (`docs/experiments/reveal-owed/spec.md`).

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

**`--resync` and the highest-head record (read from code).** `clearHighestHeadOnResync` (`pkg/node/node.go:2467-2474`, called at `:851`) deletes only the key `redistribution_highest_head` (`blockorder.go:38`, `:56-61`). Otherwise `--resync` rebuilds the postage batch store (`node.go:1393`, `:1402`). It does not touch the redistribution status (`redistribution_state`, `redistributionstate.go:27`) or the persisted chain state (`redistribution_chain`, `chainstate.go:20`). This confirms the issue.

**Why the data stays reachable (read from code).** After a step back, the old rounds are above the new current round, so the purge never deletes them until the new numbering has passed them by 10 rounds. While a step back is unresolved, the agent does not play (`blockorder.go:293-303`, `agent.go:463-471`, `:882-885`), and once the heads return to the record, the round in which that happens is not played either (`blockorder.go:244-250`). So a running node never plays across a step back with data from before it. `--resync` clears the record, so after a restart with it the step-back check starts from the new numbering, the agent plays at once, and the stored rounds are reached as the new numbering climbs.

### Which paths lead where

**Path 1: a stale sample is committed. Confirmed, and wider than the issue says.** `handleCommit(r)` commits whenever `CommitKey(r)` is absent and `SampleData(r-1)` is present (`agent.go:439-455`), after the round, block order and overlay checks and the contract round wait (`:463-506`). **It does not check that the node was selected.** Selection is asked only in `handleSample` (`agent.go:894-902`), and in normal operation a sample exists only for a round the node was selected in. A stale sample breaks that link. The contract's `commit()` does not check the neighbourhood either (read from the contract, `Redistribution.sol:292-354`: stake, two-round stake age, round, phase, last block, `AlreadyCommitted`; no proximity check). So, reasoned from the code and the contract, not run:

- **The node is not selected in the new numbering** (the usual case: on bench-1's testnet node the play check passes in about 5.7 % of rounds, measured, see the auto-memory note on bench-1) and therefore takes no fresh sample. It commits the stale sample. Its reveal then reverts with `OutOfDepthReveal` (`Redistribution.sol:394`) or `OutOfDepth` (`:376`); the reveal loop never ends on a revert (`revealer.go:845-867`) and sends a last-chance reveal, which reverts too. The commit stays unrevealed, and the round's `claim()` freezes the stake for `penaltyMultiplierNonRevealed` (2) x L x 2^depth blocks, with no random factor (`Redistribution.sol:563-569`). **This is the more likely and the worse case**, and the issue's text ("if the node is selected but its fresh sample is skipped") does not include it.
- **The node is selected but its fresh sample is not written** (frozen, `rounds.Stopped`, block order, overlay, evicting, not fully synced, unhealthy, funds, a sample error, a radius increase: `agent.go:850-958`; or the node was not running in the claim phase of `r-1`). It commits and reveals the stale hash. If that differs from the truth, `claim()` freezes it for `penaltyMultiplierDisagreement` (1) x L x 2^depth blocks with probability `penaltyRandomFactor` / 100, which is 100 in this source (`Redistribution.sol:145-147`, `:550-559`; the deployed value on Gnosis was not read).

A stale sample needs no stale commit key for round `r`. Which stale rounds hold a sample without the next round's key (read from code): the round in progress at the moment of the renumbering (sample taken, commit not yet sent), and rounds whose old commit was removed (`endCommit`, `notOwed`). So in most cases at most one or two rounds per node.

**Path 2: a stale commit key makes the node skip a round. Confirmed; no freeze.** `handleCommit(r)` returns at once when `CommitKey(r)` exists (`agent.go:439-442`). The stale key has no commit on the new chain, and the contract freezes only commits that are on chain (`Redistribution.sol:528-569` iterates `currentCommits`), so a stale key cannot freeze the stake. What it costs (read from code, not run):
- the round's reward, if the node was selected;
- reveal attempts in the reveal phase: `commitOnChain` (`revealer.go:1009-1087`) answers "possibly committed" when `CommitConfirmed` is set, or when the node's nonce at the last commit block is above the stale commit's nonce (`:1104-1120`), which holds after a state-preserving renumbering, where account nonces continue. The reveal's estimate reverts (`NoCommitsReceived` or `NoMatchingCommit`), and the last-chance reveal is sent with the fallback gas limit and mined as reverted, costing its fee;
- after a history replacement the nonce check can instead find the stale commit "not mined", and `notOwed` sends a late cancellation of the stale commit at its old nonce (`revealer.go:928-958`): a self-transfer that may be mined and costs its fee;
- with a listed reveal pending, the reveal guard may cancel the node's own pending non-lottery transactions in front of it in the last blocks of the phase (`revealguard.go:118-130`);
- a stop in that round waits for the stale reveal, up to the end of its reveal phase (`revealer.go:570-618`).

**Path 3: a stale `HasRevealed`.** `handleClaim(r)` proceeds to the winner check (`agent.go:643-676`), which answers "not a winner" or reverts, because the node made no reveal in the new round. No claim is sent. A stale `HasRevealed(r)` comes with a stale key in the same entry (a reveal needs the key), so the round was already skipped by path 2. Read from code; no change needed.

**Path 4: the claim's sample.** `handleClaim` reads `SampleData(r-1)` only after the node's own reveal of round `r` in the new numbering (`agent.go:643-647`, `:700`), and that reveal used the same entry its commit used. Not stale. Read from code; no change needed. Option B in the issue also changes `handleClaim`; this spec does not.

**A side effect for state-preserving renumberings (read from the contract, not in scope).** `commit()` reverts with `MustStake2Rounds` while `lastUpdatedBlockNumberOfAddress >= block.number - 2L` (`Redistribution.sol:303-305`). After a renumbering that steps back with the contract state kept, a node whose stake was last updated at a block number above the new head minus 2L cannot commit at all, stale sample or not, until the new numbering passes that number. That limits path 1 for such nodes by accident and is not a protection to rely on: a node that staked long ago is not covered.

### Corrections to the issue

- "If the node is selected but its fresh sample for that round is skipped": **corrected**. The node commits a stale sample whether or not it is selected; the unselected case is the more likely and ends in a certain non-reveal freeze when the round is claimed (above).
- "a stale `CommitKey(r)` makes it treat the round as already committed and skip it": **confirmed**, and it can also cost reveal fees, a late cancellation and a stop wait (path 2), but never a freeze.
- "`--resync` clears only the highest-head record": **confirmed** for the lottery's state (`node.go:851`, `:2467-2474`).
- "Stored data without the field is accepted as today" (option B): see the comparison below; the chosen design needs no new field for samples.

## Hypothesis

A sample answers one question: which chunks of the reserve are closest to the round anchor. The contract fixes round `r`'s anchor before the claim phase of `r - 1` and does not change it before the commit phase of `r` ends (read from the contract: `currentRoundAnchor()` returns `nextSeed()` in the claim phase and `currentSeed()` in the commit phase, `Redistribution.sol:774-792`; both compute from `seed` and `currentRevealRound` for round `r`, `:711-738`; those two change only in `reveal()`, `:379-386` and `:674-676`, which reverts outside the reveal phase). So on one chain history, a sample taken for round `r` always carries round `r`'s anchor at the round's commit phase. Data from another history carries another history's anchor, which differs as soon as any first reveal of a round differed between the two histories (calculated: `seed` is hashed with `block.prevrandao` at each round's first reveal; distinct inputs give distinct keccak outputs except with negligible probability).

If the node, before it commits a sample it did not take itself in this run, reads the contract's anchor for round `r` and refuses a sample whose `Anchor1` differs, no stale sample is committed. If the node stores the anchor its commit was made with next to the commit key, the same comparison shows that a commit key it loaded at start belongs to another history, and the round need not be skipped. A key whose anchor matches is kept, so an owed reveal of the current history is never dropped.

## Design

### Options compared

**Table: options for recognising stale round data**

| | B: sample age (`TakenAt`, refuse older than 2 x L x block time) | A: mark at the first confirmed head after `--resync` | C: block hash of a reference block stored with the round data | I: commit only samples taken in this run | **D: the contract's round anchor (chosen)** |
|---|---|---|---|---|---|
| Stale sample, node not selected | caught only if older than 2 rounds of wall time (below) | caught for rounds above the head's round; **missed** at the head's round and the one before (below) | caught | caught | caught |
| Stale sample, node selected, fresh sample skipped | as above | as above | caught | caught | caught |
| Stale commit key (round skipped) | **not addressed** | caught above the head's round | caught, with a reference block deep enough | **not addressed** | caught for keys stored by this build (`CommitAnchor`) |
| Depends on the wall clock | yes: a clock step or a different block time after the switch moves the limit | no | no | no | no |
| Depends on `--resync` | no | yes | no | no | no |
| False refusal on Gnosis | a restart of more than about 1.5 rounds between sample and commit (the sample is then older than 2 rounds); with the issue's change to `handleClaim`, a claim after a long stop | a plain `--resync` (no renumbering) between sample and commit drops a valid sample | a reorganisation of the reference block | **every** restart between the sample and the commit loses that round (a changed send) | none: the anchor of the same history always matches (read from the contract) |
| Risk to an owed reveal | none if applied to samples only | high if "treat as absent" reaches `beginCommit`: a new key overwrites the one whose commit is on chain, the commit estimate answers `AlreadyCommitted`, the reveal with the new key reverts, the stake is frozen | high if used on the reveal path: a reorganised or forked reference block would drop a valid key | none | none: never used on the reveal path; a key is dropped only on a positive mismatch in its own round's commit phase |
| Upgrade mid-round | data without `TakenAt` accepted as today | n/a | data without the hash accepted as today | n/a | samples: no new field (`Anchor1` is stored since upstream); keys without `CommitAnchor`: today's behaviour |
| New state and writes | 8 bytes per sample, no new write | a persisted marker of rounds, one new write after the resync | about 40 bytes per round, plus a header read at write unless an existing read is reused | none | 32 bytes (`CommitAnchor`) in the commit key's existing synced write; an in-memory record of what was loaded at start |
| Extra calls on Gnosis | none | one header read after a resync | a header read at each use | none | none without a restart; one `eth_call` before a commit only for data loaded at start |

**Option B misses short step backs (calculated).** A sample taken in the old numbering at phase block 76 of round `r - 1` is used at the start of the new numbering's round `r`. With a step back of `S` blocks, a restart that took `T` of wall time and block time `bt`, its age then is `(L - 76 + S) x bt + T`. B refuses it when that exceeds `2 x L x bt`, that is when `S + T / bt > L + 76`: 228 blocks at L = 152. A step back of 100 blocks with a 5-minute restart at 5 s blocks (60 blocks) gives 160, and the stale sample is committed. #935's live check stepped back 451 blocks and would have been caught. B also changes nothing about stale commit keys.

**Option A is ambiguous exactly where it matters (read from code).** After a step back to a head in round `R`, the old numbering's stored rounds cover up to 10 rounds below its last round, which is above `R`. They therefore include round `R - 1`, whose sample `handleCommit(R)` reads, and round `R`, whose key it checks. Data at `R - 1` and `R` can also belong to the current numbering (a `--resync` with no renumbering, after a restart between the sample and the commit), so a rule based on round numbers cannot tell them apart. A needs chain evidence for those rounds anyway, which is what C and D provide.

**Why D over C.** Both detect a history replacement. D asks the question the contract itself asks (is this the anchor of the round), needs no reference block deep enough to be safe from a reorganisation, needs no new field for samples (old samples carry `Anchor1`, so they are checked too), and cannot be fooled by an endpoint serving a minority fork with a different block hash at the reference height. C's one advantage is a replay in which every round's first reveal used the same `prevrandao`, so the seeds, and therefore the anchors, are identical in both histories. That needs deterministic randomness (possible on a local development chain, assumption: anvil's `prevrandao` was not checked) and does not occur on Gnosis, where `prevrandao` is the beacon chain's randomness (assumption, from the chain's design). The measurement below records both anchors in every run so that this case is seen if it occurs.

**Why not I.** I is the cheapest and catches every stale sample, but it changes a send on Gnosis: a node restarted between its sample and its commit would skip a round it commits today. D keeps that commit and adds one read.

### 1. The anchor check before a commit

In `handleCommit(r)` (`agent.go:428-523`), after the round, block order and overlay checks and `waitForCommitRound` (`:463-506`), and before `skipBehindBlockedNonce` and `commit` (`:508-512`):

- If `SampleData(r-1)` was **written by this run**, nothing changes: no read, commit as today. Within a run, no sample from before a step back can be used (see "Why the data stays reachable").
- If it was **loaded from the store**, the node reads `currentRoundAnchor()` at block `r x L` (the first block of round `r`, with the round length the node plays with) through `CallAt` (`pkg/transaction/transaction.go:262-264`), in the commit phase's context, which tries every endpoint until the phase ends (#783, `pkg/transaction/failover/failover.go:223`).
  - **Equal** to `Anchor1`: commit as today.
  - **Different**: no commit. The `SampleData` field of round `r - 1` is cleared (only that field: the entry can hold a commit key and reveal of round `r - 1` from the current history). One error line, `not committing: the stored sample was taken against a different round anchor than the contract's; round data from before a renumbering of the chain causes this`, with `round`, `stored_anchor`, `contract_anchor`; `bee_storageincentives_stale_round_data_total{kind="sample"}` increases.
  - **No answer** (every endpoint failed, or the phase ended): no commit, one warning `not committing: the round anchor of a sample stored before this start could not be read`, `kind="sample_unverified"`. The sample is kept.

The read is pinned to block `r x L` rather than `latest`, so an endpoint that lags into the reveal phase of round `r - 1`, where the function returns another value or reverts with `FirstRevealDone` (`Redistribution.sol:787-790`), gives an error instead of a false mismatch. At `r x L` the function is in its commit branch (`:777`). The read runs after `waitForCommitRound`, which waits until the contract reports round `r`, so the block exists at the endpoint.

`redistribution.Contract` gains `RoundAnchorAt(ctx, block uint64) ([]byte, error)`, the existing `ReserveSalt` call (`redistribution/redistribution.go:228-246`) made with `CallAt`.

### 2. The anchor of a commit key

`RoundData` gains `CommitAnchor []byte`: the `Anchor1` of the sample the commit was made with. `beginCommit` (`revealer.go:475-496`) stores it in the same synced write as the key, before the commit is sent. `RemoveCommitKey` clears it.

In `handleCommit(r)`, when `CommitKey(r)` exists:
- written by this run, or loaded without `CommitAnchor` (stored by an earlier build): return as today, no read;
- loaded with `CommitAnchor`: run the checks and the round wait as for a commit, then read the anchor at `r x L` as in section 1.
  - **Equal**, or **no answer**: return as today; the key is kept and its reveal is sent as today.
  - **Different**: the key was made against another history's round `r`. The whole entry of round `r` is deleted with a synced write: key, commit and reveal hashes, `CommitConfirmed`, `HasRevealed`, and its `SampleData` (a sample of round `r` is taken in round `r`'s claim phase, which has not started, so it is stale too). One warning, `removed a stored commit key made against a different round anchor than the contract's for this round; round data from before a renumbering of the chain causes this`, `kind="commit_key"`. `handleCommit` then continues to the sample, with section 1's check.

**Why this never drops an owed reveal of the current history (read from the contract and the code).** The key of round `r` in the current history was made with a sample carrying round `r`'s anchor (section 1, or a sample written in this run); that anchor is fixed from the claim phase of `r - 1` to the end of `r`'s commit phase; the read is pinned inside that span. A mismatch therefore means the key was not made in this history's round `r`. A read that fails keeps the key. The check runs only in round `r`'s own commit phase. Nothing on the reveal path changes: `handleReveal`, `revealStep`, `commitOnChain`, the reveal guard, `Pending`, the early reveal, `owedAcrossStep`, `OwedRound`, `roundsOwing`, `stillOwed` and the purge read round data exactly as today.

**Residual (assumption).** A commit signed under the old numbering would be on the new chain only if it were mined there in the commit phase of the same round number, which needs the old signed transaction to be broadcast again at that moment (the watchdog resends stored transactions that are still pending). The key would then be valid but its anchor would not match, and the node would replace it. Not handled; judged rarer than the case it fixes.

### 3. What is loaded from the store

`RedistributionState` keeps two in-memory sets, filled in `NewRedistributionState` from the loaded status: the rounds with a sample and the rounds with a commit key. `SetSampleData` removes the round from the first; `SetCommitKey` and `RemoveCommitKey` from the second. Nothing about them is persisted.

### 4. What does not change

- On Gnosis with block numbers that only grow and no restart between a sample and its commit, the node makes no new call and sends exactly what it sends today; the only difference is 32 more bytes in the commit key's synced write.
- After a restart between a sample and its commit, or in the commit phase of a round the node committed in, it makes one more `eth_call` before deciding; on the same history the anchor always matches (read from the contract), so the commit, or the skip, is today's. The one changed outcome on Gnosis: if no endpoint answers that call within the commit phase, a sample loaded at start is not committed. The commit's own gas estimate needs an endpoint as well.
- The reveal path, the claim, the purge and `--resync` are unchanged.
- Rounds 0 to 2: no change (`agent.go:444-448`, `:874-879`).

### 5. What remains after this change

- Commit keys stored by a build without this change carry no `CommitAnchor` and keep today's behaviour. They are purged 10 rounds after their round, so an operator who upgrades at least 11 rounds before a planned switch (calculated: about 2.3 hours at 152 blocks of 5 s) has none left.
- A node that starts after the commit phase of a round with a stale key does not reach the check in that round and sends failing reveal attempts for it (path 2: fees, a possible late cancellation and stop wait; no freeze).
- Equal anchors in two histories (C's advantage above): only with identical first-reveal randomness in every round between the two.

## Tests (written first; each must fail on `main` where marked)

Package `storageincentives`, with the existing fake contract and backend (`agent_test.go`, `export_test.go`). The fake contract gains `RoundAnchorAt`, answering per block and counting calls.

1. **Stale sample, node not selected.** Status loaded with `SampleData(r-1).Anchor1 = X`, no key for `r`; the play check answers "not playing" in the claim phase of `r - 1`; the contract's anchor at `r x L` is `Y`. In `r`'s commit phase: no `Commit` call; `SampleData(r-1)` absent afterwards; counter `kind="sample"` is 1. **Fails on `main`** (it commits).
2. **Stale sample, selected but the fresh sample skipped** (evicting, `EvictingFor` above the minimum age): same outcome. **Fails on `main`.**
3. **Loaded sample, anchor equal.** The commit is sent with the same depth and sample hash as on `main`.
4. **Sample written in this run.** No `RoundAnchorAt` call; commit as on `main`.
5. **Loaded sample, no endpoint answers** until the commit phase ends: no commit; counter `kind="sample_unverified"` is 1; the sample is kept. **Fails on `main`.**
6. **Stale key.** Loaded `CommitKey(r)` with `CommitAnchor = X`, `HasRevealed` and two reveal hashes; a sample for `r - 1` written in this run with anchor `Y`; contract anchor `Y`. The entry of round `r` is deleted, then a commit is sent with a new key whose `CommitAnchor` is `Y`. **Fails on `main`** (it skips).
7. **Loaded key, anchor equal**: no commit, the key and its entry unchanged, and the reveal phase reveals it as on `main`.
8. **Loaded key without `CommitAnchor`** (JSON from the current format): no read, skip as on `main`.
9. **Loaded key, no answer**: the key kept, skip.
10. **The reveal path is not checked.** A loaded key with a mismatching `CommitAnchor`, the node started in `r`'s reveal phase: the reveal is sent exactly as on `main` (same calls to the fake contract), and no `RoundAnchorAt` call is made.
11. **Restart with `--resync` in the commit phase after a commit.** The commit is mined; the node restarts (state reopened, highest-head record cleared) still in the commit phase; the anchor matches; the key is kept and the reveal is mined in the reveal phase.
12. **Format.** `beginCommit` stores `CommitAnchor` in the same synced write as the key, before the send (a recording store); the status round-trips through JSON; a stored status without the field loads with `CommitAnchor` nil; `RemoveCommitKey` clears it.
13. **Pinned read.** The fake answers `Y` at `r x L` and `Z` at `latest`; a loaded sample with anchor `Y` is committed.
14. **Only the sample field is cleared.** Round `r - 1` holds a key and a mined reveal of the current history next to the stale sample: after the refusal, its key, reveal hashes and `HasRevealed` are unchanged.
15. **Loaded sets.** `SetSampleData`, `SetCommitKey` and `RemoveCommitKey` remove the round from the loaded sets; a sample written after start is not read against the contract.
16. **No read before the checks.** During an unresolved step back (`order().MayPlay` false) a loaded sample or key causes no `RoundAnchorAt` call.
17. **Logging.** One line per round and kind, whatever the number of `handleCommit` calls in the round (the commit is published again from the sample phase, `agent.go:297-302`).

**Table: mutations and the tests that catch them**

| Mutation | Caught by |
|---|---|
| remove the sample check | 1, 2, 5 |
| compare `Anchor1` with itself, or with the key's anchor | 1, 13 |
| treat no answer as equal | 5 |
| read for every sample, not only loaded ones | 4, 15 |
| never read (treat every sample as written this run) | 1, 2 |
| read at `latest` instead of `r x L` | 13 |
| clear the whole entry of `r - 1` instead of its sample field | 14 |
| remove the key check | 6 |
| drop the key when the read fails | 9, 11 |
| drop the key when the anchors are equal | 7, 11 |
| apply the check on the reveal path | 10 |
| do not store `CommitAnchor` in `beginCommit` | 6, 12 |
| read before the round and block order checks | 16 |
| log at every call | 17 |

## Protocol impact

None. The change reads one contract view function (`currentRoundAnchor`, already called by `ReserveSalt`) at an explicit block and adds one field to locally stored data. No message format, protocol ID, handshake field, overlay derivation or contract ABI changes. `.github/protocol-freeze.lock` fingerprints protocol names and versions, the handshake protobuf, `/swarm/` and six lines of `pkg/config/chain.go`, and the `go-storage-incentives-abi` version; none of them is in a file this change touches (`pkg/storageincentives/`, `pkg/storageincentives/redistribution/`). What a peer receives is unchanged. What the contract receives changes only in that a stale commit is not sent.

## Measurement

### The defect and the fix, on the local test chain

`scripts/localchain/` (`docs/agent-playbooks/local-test-chain.md`), 2 s blocks, L = 152, two nodes. Two arms, `origin/main` and the change, each run end to end with its own build for every node (the stale data of the change arm must be written by the change, so that its keys carry `CommitAnchor`). Three runs per arm (rule 7).

Steps (round numbers relative to a round `k` at least 2 rounds after the first commit):

1. Start; wait until both nodes commit and reveal in consecutive rounds.
2. In round `k - 1`'s reveal phase, after the round's reveals are mined: `fault save s1`. Record the head.
3. Let rounds `k` and `k + 1` play. In round `k + 1`'s claim phase, after `n1` logs `produced sample` for round `k + 1`, read the anchor (harness addition 3) and record `n1`'s sample hash. Switch `n2`'s lottery off (`PATCH /redistributionstate`, harness addition 4) so that it stays connected (keeping `n1` healthy) but plays no more. Then, before round `k + 2` starts: `fault stepback s1`.
   `n1`'s store now holds stale samples for `k - 1`, `k` and `k + 1`, stale keys for `k` and `k + 1`, and no key for `k + 2`.
4. Stop `n1` and start it with `--resync` (harness addition 1).
5. Replayed round `k`: the anchor of round `k` was fixed before `S`, so the stale key `k` matches it. Expected on both arms: skipped (on the change, the key is kept because the anchors are equal).
6. Replayed round `k + 1`: nobody revealed in the replayed round `k`, so the anchor differs from the old one. Expected: `main` skips (stale key); the change removes the key and commits with its fresh sample.
7. Replayed round `k + 1`'s claim phase: `fault nocall n1` from the claim phase's first block for 40 blocks (harness addition 2), so `n1` takes no fresh sample; `fault pass n1` at least 5 blocks before round `k + 2`. Expected: `main` commits and reveals the sample hash recorded in step 3; the change does not commit, logs the stale-sample line, and its counter is 1.
8. Read the anchor at `(k + 2) x L` and stop.

**Recorded per run:** the anchors of rounds `k`, `k + 1` and `k + 2` in both histories; `n1`'s commits, reveals and their revealed hash (harness addition 5) for `k` to `k + 2`; `produced sample` lines with their times relative to the step back; the new counter and lines.

**A run is valid** only if `n1` held a stale sample for `k + 1` and no key for `k + 2` at its restart (read from its log of step 3), produced no fresh sample for `k + 1` after the restart, and the old and new anchors of round `k + 2` differ. A run whose anchors are equal is recorded, not counted, and repeated; if it happens twice, the anchors are made to differ by switching `n2` off one round earlier in the old history, so that the two histories' first reveals of round `k` differ.

**A pass:** in every valid run, `main` reveals in round `k + 2` the hash produced before the step back, and the change sends no commit in `k + 2`; in round `k + 1` the change commits and `main` does not; in round `k` both skip.

**A negative result:**
- the change commits a sample produced before the step back, or skips round `k + 1` while its anchor differs, or drops a key whose anchor matched: the change fails;
- `main` does not commit the stale sample in a valid run: the defect as reasoned above does not occur as described. Work stops until the cause is found; the claims of the Problem section are corrected in the issue before any merge;
- the change logs `sample_unverified` in a run where the endpoint answered: the read is wrong.

Not covered on this setup: the freeze itself (with `n2` switched off, `n1`'s reveal is the round's only reveal and becomes the truth, so `main` is not frozen; the freeze is reasoned from the contract) and the unselected case (with two nodes at depth 0, both are always selected; unit test 1 covers it).

**Harness additions**, each with a unit test in `scripts/localchain/test_localchain.py` that fails when the addition is broken:
1. `node stop NODE` and `node start NODE [--resync]`. #935's live check restarted `n1` by hand.
2. `wait-block B`: returns once the head is at least `B`, so faults can be switched at phase boundaries.
3. `anchor [BLOCK]`: prints `currentRoundAnchor()` at a block (default the head) and writes it to `faults.log`.
4. `lottery NODE off|on`: `PATCH /redistributionstate` on that node.
5. `collect.py`: the revealed hash and depth of each reveal (from the `Revealed` event), `produced sample` hashes per round marked before or after the last step back in `faults.log`, and the new line and counter, in `rounds.tsv`.

### Unchanged behaviour, on the bench-1 testnet node

No profile, `origin/main` against the change, as the operator decided for the #912 pull requests, following `docs/agent-playbooks/test-bench.md` (one bench at a time; `com.wasp.rchash` paused). The node's play check passes in about 5.7 % of rounds (measured, auto-memory note on bench-1), so each build runs until it has played at least three rounds; plan on one to four days per build from the weekly count, not from the last selected round.

Compared per played round: the `produced sample` line, the commit sent and mined in the commit phase, the reveal mined in the reveal phase, the revealed hash equal to the round's `TruthSelected`, the winner check and claim, and the fee of each transaction (within the spread of the other build). On the change, no `stale round data` line, the counter at 0, and no anchor read logged (debug level) except after a restart.

One deliberate restart per build between `produced sample` and the next commit phase, at the first played round where it can be timed: `main` commits; the change makes one anchor read, finds it equal, and commits. If no played round allows it within the run, that is recorded as not covered.

A negative result: any difference in what is sent, any stale-data line or counter above 0, or an anchor read without a restart.

## Rollout and rollback

Nothing to turn on.

**Stored data.** One new field, `CommitAnchor`, in each round's entry of `redistribution_state`, written only with a new commit key. Status stored by an earlier build is read as today: its samples are checked (they carry `Anchor1`), its keys are not (no `CommitAnchor`). No migration.

**Downgrade.** An earlier release decodes the status without the field (JSON, `pkg/statestore/leveldb/leveldb.go:99-103`) and drops it on its next save; nothing else differs. After a later upgrade, keys stored meanwhile have no anchor and keep today's behaviour until purged.

## Upstream portability

Bee `v2.8.3` has the same commit path: `handleCommit` returns on an existing key and commits any `SampleData(round - 1)`, with no selection check (`git show upstream/v2.8.3:pkg/storageincentives/agent.go`, lines 270-300), and its purge deletes only rounds more than 10 below the current one (`redistributionstate.go:327-345` there). Bee has no step-back check, so a running Bee node whose block numbers step back keeps playing with rounds computed from the lower head and reaches stored rounds without any restart (reasoned from reading the `v2.8.3` tree, not run). For Bee, the stale data can therefore come from within one run as well, and a port would check every commit, not only data loaded at start: one `eth_call` per commit. The port is `RoundAnchorAt`, the check in `handleCommit` and `CommitAnchor`; it depends on no other wasp change.

Not tagged `affects-upstream` (rule 11). A renumbering under one chain ID is an edge case, and the claim is reasoned, not reproduced. The evidence that would justify the tag: a stock Bee `v2.8.3` node on the local test chain, through steps 1 to 7 above (with and without a restart), committing and revealing a sample hash it produced before the step back.

## Configuration

No new setting. The check has no threshold to tune: the anchor matches or it does not. A switch to turn it off would only re-enable committing a sample that cannot be revealed correctly (rule 8: measure first; there is nothing to measure).

## Documentation the implementation updates

**`docs/DIFFERENCES.md`** (rule 13):
- the #912 row: the "Remaining risk" sentence becomes what remains after this change (section 5 of the Design: keys from earlier builds, failing reveal attempts when the node starts after a stale round's commit phase, equal anchors), with a link to this spec;
- a new row: Bee commits any stored sample of the previous round and skips a round with any stored key; wasp, for data stored before the node started, first compares the sample's anchor, or the anchor stored with the key, with the contract's anchor for the round at the round's first block, does not commit a sample whose anchor differs, removes a key whose anchor differs, and stores the anchor with each new commit key. Adds `bee_storageincentives_stale_round_data_total{kind}` and the two lines; `main`; #933.

**`docs/operators/chain-switch.md`**, "If block numbers did not continue": the recovery steps stay. The "Remaining risk" paragraph is replaced by:
- what the node now does with round data from before the renumbering, and that it is reasoned from the contract and the code and checked on the local test chain (with the run's results);
- what the operator sees: the stale-sample error and the removed-key warning, once per affected round, and the counter; nothing to do;
- upgrade at least 11 rounds before a planned switch, so that every stored commit key carries its anchor;
- after the restart, a stale key in a round whose commit phase the node missed can still cost failing reveal attempts and their fees in that round, never a freeze.

Generated with help of AI.
