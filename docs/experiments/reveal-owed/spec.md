# Reveal only a mined commit, cancel a late commit

Issues: [#845](https://github.com/crtahlin/wasp/issues/845) and
[#851](https://github.com/crtahlin/wasp/issues/851) (a commit or claim whose
gas estimate reverts), both covered by this change. Related:
[#796](https://github.com/crtahlin/wasp/issues/796) and
[#846](https://github.com/crtahlin/wasp/issues/846) (lottery pricing, done in
[#849](https://github.com/crtahlin/wasp/pull/849)),
[#847](https://github.com/crtahlin/wasp/issues/847) (how a lottery
transaction not mined in its phase is logged),
[#770](https://github.com/crtahlin/wasp/issues/770) (the gas fallback),
[#819](https://github.com/crtahlin/wasp/issues/819) (blocked nonces),
[#725](https://github.com/crtahlin/wasp/issues/725) (the commit key stored
before the send), [#773](https://github.com/crtahlin/wasp/issues/773),
[#838](https://github.com/crtahlin/wasp/issues/838) and
[#855](https://github.com/crtahlin/wasp/issues/855) (reverts at a phase
boundary).

## Problem

When a node's commit is not mined in the commit phase, the node still sends
its reveal, replaces it with raised fees, and in one case sends a second
reveal on a new nonce. None of these can succeed: the contract accepts a
reveal only for a commit mined in the commit phase. The unmined commit holds
the lower nonce, so the reveals wait behind it until the commit is mined
late, reverts and costs gas; while it is pending it can also hold back the
next round's commit.

Measured on two staked production nodes in November 2026 (from #845; phase
block = block % 152; commit 0 to 37, reveal 38 to 75, claim 76 to 151):

| Case | Commit mined | Reveals sent | Reveals mined | Result |
|---|---|---|---|---|
| A | phase block 125, status 0 | 1, replaced 5 times | 1, phase block 125, status 0 | round lost, 2 reverted transactions |
| B | phase block 70, status 0 | 1, replaced 4 times, 1 more on a new nonce | 2, phase blocks 70 and 71, status 0 | round lost, 3 reverted transactions |

Both commits had a 1 wei tip in full blocks (#796). Since #849 the commit is
priced from recent blocks and replaced within its phase; in the 30-day
replay of the lottery fee-pricing spec no commit was left unmined. A commit
or claim not mined in its phase is therefore rarer now, but still possible
(an endpoint that keeps it from the network, a sudden rise of the base
fee above the replacement's cap), and what the node does next is unchanged.

### What the issue says, against today's code (`origin/main`, 87f56d233)

The issue was written before #849 merged. Checked against the current code:

1. "Nothing later checks whether the commit was mined in the commit phase."
   Not quite. `Revealer.commitOnChain` (`pkg/storageincentives/revealer.go`)
   runs before the first reveal and removes the key when the commit reverted,
   or when it reads as not found or cancelled at two settled heads and the
   node's nonce at the last commit-phase block shows the commit's nonce
   unused. **The gap is a commit that reads as pending**: `TxPending` returns
   `commitPossible`, and the node reveals. Cases A and B are this path.
2. The commit key is stored before the send and kept when the send or the
   wait fails: still true (`beginCommit`, `endCommit`). Since #849 the commit
   is sent by `sendInPhase` (`pkg/storageincentives/phasetx.go`), and
   `SetCommitTx` records the newest replacement before each broadcast.
3. "The revealer sends with the fallback limit after `execution reverted`."
   Still true, for every lottery transaction. `prepareTransaction`
   (`pkg/transaction/transaction.go`) treats any `EstimateGas` error alike;
   a lottery request falls back to its `MinEstimatedGasLimit` (800,000), not
   to `gas-limit-fallback` (900,000 by default) or 500,000 as #770 says.
4. #851 says a commit or claim that reverts at gas estimation is retried
   every block. Today it is not: the estimate error never reaches
   `phaseTx`, because the transaction is sent with 800,000 gas. #851 becomes
   true only once part 3 below stops that send, so part 3 settles #851 in
   the same change.
5. "The revealer does not recognise a mined replacement of its own reveal."
   More precisely: the replacement mined in case B had **status 0**.
   `listedRevealMined` looks only for status 1, the newest reveal then reads
   `TxCancelled` (its nonce is used), and the `TxCancelled` branch of
   `revealStep` sends a fresh reveal. `phaseTx` (since #849) handles the same
   situation for commit and claim with `scan`; the revealer does not.
6. Whether `abdb82a5c` (#819) covers case B: **it does not**. It stores
   `Replaces` and uses it in `WaitForReceipt` (`receiptOutcome`), which only
   the first send's receipt wait reaches. Later reveal steps use
   `TransactionStatus`, which does not look at `Replaces`.
7. The blocked-nonce guard (`a43e727fa`, `guardOwedReveal` in
   `revealguard.go`) never cancels a lottery transaction, as the issue says.
   It also runs only after a reveal is listed and only for entries the
   watchdog marked blocked, so a pending commit of the same round is outside
   it twice over.
8. `handleReveal` counts `ErrReveal` (`reveal_phase_errors`) whenever the
   round is not revealed, also when the key was removed because no reveal
   was owed.
9. After the commit phase the commit is still a `SelfReplacing` pending
   entry, so the watchdog keeps sending its bytes again (#819) although it
   can only revert.

## Hypothesis

A reveal is owed only when the round's commit was mined with status 1. The
contract reverts a commit outside its round's commit phase, so a status-1
receipt can only come from that phase, and a commit whose nonce is still
unused at the last block in which the contract accepts a commit (phase
block 36) was not mined in it. Both facts are already read by
`commitOnChain`; applying the pinned nonce check to a pending commit as
well closes the gap in cases A and B.

Once the commit's phase is over, the pending commit can only revert. A
zero-value transfer to the node's own address at its nonce frees the nonce
for 21,000 gas, instead of a reverted commit (about 52,000 gas in #838) and
a nonce held for as long as the commit stays pending. A claim still pending
when its phase ends is the same problem and blocks the next commit directly;
it moves to a follow-up issue (see part 2).

An `execution reverted` answer to a gas estimate is the contract's answer
for the state the estimate ran on. Sending anyway spends gas on a
transaction expected to revert. Some reverts pass a block later (a phase
boundary, #838, #855), so they are asked again; others hold for the whole
round, and asking again only repeats the answer. For the reveal, a wrong
answer from an endpoint must never cause a freeze, so the reveal is sent
once with the fallback gas close to the end of its phase.

## Design

Packages: `pkg/storageincentives` (with `redistribution`) and
`pkg/transaction`. No change to the failover backend or the API.

### Part 1: decide whether a reveal is owed

Three changes, all in `pkg/storageincentives`:

1. **Every commit hash of the round is kept.** `RoundData` gains
   `CommitTxs`, to which `SetCommitTx` appends each hash before its
   broadcast (the first send and every replacement), as `RevealTxs` does
   for the reveal. `CommitTx` stays the newest, so older code paths read
   what they read today.
2. **The listed commits are scanned first.** `commitOnChain` looks up every
   listed commit with the shared `scanSent` (part 4). Any one mined with
   status 1: owed, reveal at once. This also covers an older replacement
   mined instead of the newest, without reading a nonce.
3. **`TxPending` joins `TxNotFound` and `TxCancelled`** in the branch that
   reads the pinned nonce, and the nonce is pinned to the last block in
   which the contract accepts a commit. `Redistribution.commit` reverts
   with `PhaseLastBlock()` when `block.number % 152 == 37`, so a commit can
   succeed only in phase blocks 0 to 36; `commitNonceUsed` reads the nonce
   at phase block 36 instead of 37 (today's "last block of the commit
   phase"). A commit mined at block 37 has status 0 in any case.

The full decision, for a round whose commit key exists:

| Listed commits | Newest commit status | Head at least reveal start + `commitSettleBlocks` | Nonce at phase block 36 | Result |
|---|---|---|---|---|
| one mined with status 1 | any | any | not read | owed: reveal at once |
| contract confirmed the commit (`AlreadyCommitted()`, part 3) | any | any | not read | owed: reveal at once |
| none mined | reverted | any | not read | not owed (as today) |
| none mined | pending, not found, cancelled | no | not read | check at the next block (pending: new; it revealed at once) |
| none mined | pending, not found, cancelled | yes | used | owed: reveal (as today) |
| none mined | pending, not found, cancelled | yes | unused, at two different heads | **not owed** (pending: new) |
| none mined | pending, not found, cancelled | yes | read fails | owed: reveal (as today) |
| none listed, or a lookup error, unknown hash, unsynced backend | any | any | not read | owed: reveal (as today) |

A status-1 commit needs no block check. `commit()` reverts unless the
contract's round equals the commit's round (`CommitRoundOver`,
`CommitRoundNotStarted`), the block is in the commit phase
(`NotCommitPhase`) and it is not phase block 37 (`PhaseLastBlock`), so a
status-1 receipt comes from phase blocks 0 to 36 of the round. The
contract's commit list is not read: `currentCommits(i)` has no length
getter, so reading it costs one `eth_call` per index until one reverts; the
listed-commit scan and the pinned nonce read answer the question with the
node's own transactions.

A commit mined late but before the reveal step runs is mined in phase
block 37 or later, so it has status 0 and reads as reverted: not owed, as
today. A commit mined at phase block 36 whose receipt the backend does not
have yet reads as pending or not found, and the pinned nonce read shows its
nonce used: owed.

When the answer is "not owed", `revealStep`:

- removes the commit key (`RemoveCommitKey`), as for `commitGone` today;
- logs once, at warning level: `commit not mined in the commit phase; not
  revealing` with `round`, `tx`, `nonce`, `fee_cap`, `tip` and `base_fee`;
- counts `bee_storageincentives_reveal_not_owed`, a new counter in
  `revealerMetrics`;
- cancels the commit when it is still pending or lost (part 2);
- sends no reveal and returns done. `revealUntil` then stops, because
  `hasCommit` is false, and the stop wait reports "no storage-lottery commit
  to reveal" and counts no missed reveal, as it does today for a reverted
  commit.

`handleReveal` counts `ErrReveal` only when the round is not revealed and
its commit key still exists, so a reveal that was never owed is not counted
as a reveal-phase error.

The decision is taken only when no commit of the round is in progress
(`inProgress`); otherwise it is checked again at the next block.

**Not changed:** the reveal for a mined commit; the early reveal after a
restart and the stop wait, which run the same `revealStep`; the commit
loop's end. It still sends and replaces the commit until the reveal phase
starts (block 38), although a commit mined at phase block 37 reverts with
`PhaseLastBlock()`; stopping new sends one block earlier is left to a
follow-up issue, filed with the claim follow-up; a failed pinned
nonce read still reveals, so a lagging endpoint cannot hold back an owed
reveal.

### Part 2: cancel a commit left pending after its phase

**`pkg/transaction`.** `CancelForReveal` (`cancelreveal.go`) already signs a
zero-value transfer to the node's own address at a stored transaction's
nonce, stores it with `Replaces` before the broadcast, and sends it to every
endpoint. Its body moves into an unexported helper, and a second method uses
it:

```go
// CancelLateLottery replaces a lottery transaction that can no longer
// succeed, because its phase is over, with a zero-value transfer to the
// node's own address at the same nonce.
CancelLateLottery(ctx context.Context, txHash common.Hash,
	round uint64, phase string) (common.Hash, error)
```

- Fees: `CancellationFees` (the larger of the suggestion and the stored
  value plus 12 %, for the tip and the fee cap), then the fee cap raised to
  at least `lateCancelBaseFeeMultiple` (4) times the latest base fee plus
  the tip (`raiseFeeCap`). The stored transaction is the newest replacement,
  whose tip was priced from recent blocks since #849, so the cancellation
  outbids it by the 10 % go-ethereum requires.
- Stored with `CancelReason` `late`, a new value, and the description
  `cancellation of the <phase> of round <round>, not mined in its phase`.
  `receiptOutcome` treats it as any other cancellation
  (`ErrTransactionCancelled`); `ErrCancelledForReveal` stays limited to
  `CancelReasonReveal`.
- Not `SelfReplacing`, and not a lottery transaction for
  `IsLotteryTransaction`, so the watchdog sends it again and raises its fee
  as for any other pending transaction (#819). Nothing else replaces it.
- `CancelForReveal` behaves as today; its tests do not change.

The method takes a phase name so that the claim follow-up can use it
unchanged.

**`pkg/storageincentives`.** In the "not owed" case of part 1, `revealStep`
calls `CancelLateLottery` on the round's newest commit when its status was
pending or not found. A cancelled or reverted commit needs nothing, and a
round the contract confirmed (`AlreadyCommitted()`, part 3) or with a
mined listed commit is owed, never cancelled. The
settle and two-head checks of part 1 have already run, so nothing waits. One
attempt per round; a failure is logged at error level and not retried (the
commit then reverts late, as today). It counts
`bee_storageincentives_late_lottery_cancellations`, labelled with the phase.

**Carve-out from #819's rule.** The send-everywhere spec, part 6, says a
lottery transaction is never cancelled automatically. That rule protects a
commit, reveal or claim that can still succeed. This part cancels only a
commit whose phase is over and whose nonce was still unused at phase
block 36, the last block the contract accepts a commit in, so it can only
revert. `guardOwedReveal` keeps the rule
unchanged.

**Moved to a follow-up issue: the claim.** A claim still pending when the
claim phase ends blocks the next round's commit. Cancelling it needs a wait
after the phase that the claim handler cannot do (its context ends with the
phase), so it needs a background task in the Revealer with its own
shutdown, its own tests and its own bench scenario. That is filed as a
separate issue when this spec merges; this change only makes
`CancelLateLottery` usable for it.

**Not changed:** a commit mined in its phase; a commit that the node lost
track of after a restart within the commit phase (part 1 now persists
every commit hash; the newest, the one cancelled, is the only one still
able to be pending); a claim left pending after its phase; the watchdog's other
rules.

### Part 3: a reverted gas estimate is the contract's answer

This part settles #851.

**`pkg/transaction`.** A new request field, set only by `lotteryPricing`:

```go
// NoSendOnEstimateRevert: when the gas estimate answers that the call
// reverts, the transaction is not sent; the error wraps
// ErrEstimateReverted and ErrNotBroadcast, and the estimate's own error,
// so its revert data stays readable with errors.As.
NoSendOnEstimateRevert bool
```

`prepareTransaction` checks it after `EstimateGas` fails. A revert is a
JSON-RPC error (`rpc.Error`) with code 3 or with a message containing
`execution reverted`, found with `errors.As` through the backend wrappers;
the failover backend already classifies it as an answer and does not try
another endpoint with it. A transport error, a timeout or any other error
keeps today's fallback (800,000 for lottery calls). Requests without the
flag (chequebook, postage, staking, swap, withdrawals) keep today's
behaviour, including `FallbackOnEstimateError`. The field is not stored: a
replacement reuses the stored gas limit and does not estimate. A request
with a fixed gas limit (`GasLimit` or the operator's gas limit setting)
does not estimate either and is unaffected.

**`redistribution`: what a revert at estimation means.** A new function
`EstimateRevert(err) (kind RevertKind, name string)` reads the revert
selector as `PlayCheckRetryable` does (`rpc.DataError`, first 4 bytes) and
returns one of: `RevertRetry`, `RevertRoundLong`, `RevertCommitted`
(`AlreadyCommitted()`), `RevertClaimed` (`AlreadyClaimed()`) or
`RevertRevealed` (`AlreadyRevealed()`), with the error's name for the log.
A revert without data, with a selector not in the table, or with a revert
string (the contract's `whenNotPaused` answers `Pausable: paused`, and a
pause can be lifted within the phase) is `RevertRetry`.

The classification below was checked against the contract source of the
version the binding uses (`Redistribution.sol` in the
`ethersphere/bee-localchain:0.9.4` image, which matches the ABI module
v0.9.4). Every condition cited is the `if` before the `revert`.

**Table: Redistribution errors as the lottery loops treat a revert at gas
estimation (source: Redistribution.sol, bee-localchain 0.9.4)**

| Error | Raised by, when | Can it pass later in the same phase? | Treatment |
|---|---|---|---|
| `CommitRoundNotStarted` | `commit`: `currentRound() < _roundNumber` | yes: the next block can be the node's round (measured, #838) | ask again |
| `NotClaimPhase` | `claim` (`winnerSelection`): `!currentPhaseClaim()` | yes: at the claim boundary (measured, #855); after the claim phase the loop ends anyway | ask again |
| `CommitRoundOver` | `commit`: `currentRound() > _roundNumber` | no: the contract is in a later round | end the loop |
| `NotCommitPhase` | `commit`: round equal, `!currentPhaseCommit()` | no: the round's commit phase is over (blocks 38 to 151) and does not come back | end the loop |
| `PhaseLastBlock` | `commit`: `block.number % 152 == 37` | no: the next block is phase block 38, in the reveal phase | end the loop |
| `NotStaked` | `commit`: `lastUpdatedBlockNumberOfAddress == 0` | no: a stake added now still answers `MustStake2Rounds` | end the loop |
| `MustStake2Rounds` | `commit`: `lastUpdate >= block.number - 304` | in principle yes, the condition slides with the block number; in practice no: the play check ran the same test in the previous claim phase, so a node that reached the commit has a stake updated after the play check, and the test passes only 304 blocks after that update, later than the 38-block commit phase | end the loop |
| `AlreadyCommitted` | `commit`: an entry of this round's `currentCommits` has the node's overlay | no, and it means the node's commit is on chain | committed (see below) |
| `NoReveals` | `claim`: `currentRound() != currentRevealRound` | no: nobody revealed in the round, and the reveal phase is over | end the loop |
| `AlreadyClaimed` | `claim`: `currentRound() <= currentClaimRound` | no, and it means the round was claimed | claimed (see below) |
| `OutOfDepthClaim(n)` | `claim`: a proof segment not in proximity of `currentRevealRoundAnchor` at the winner's depth | no: the anchor is set at the round's first reveal, the winner is selected from the round's fixed reveals and seed, and the proofs are built once | end the loop |
| `InclusionProofFailed(n, addr)` | `claim` (`inclusionFunction`): the proof does not match `winner.hash`, the seed or the anchor | no: all fixed in the claim phase, proofs fixed | end the loop |
| `BatchDoesNotExist(id)` | `claim` (`stampFunction`): `PostageContract.batches(id)` has no owner (expired and removed) | it can only go from existing to removed within the phase, never back | end the loop |
| `IndexOutsideSet(id)` | `claim` (`stampFunction`): stamp index at or above `2^(batchDepth - bucketDepth)` | only if the batch owner raises the batch depth (dilute) during the phase; a stamp the node holds was issued under a depth at most the current one | end the loop |
| `BucketDiffers(id)` | `claim` (`stampFunction`): stamp bucket differs from the chunk's bucket at the batch's bucket depth | no: the bucket depth is fixed at batch creation | end the loop |
| `SigRecoveryFailed(id)` | `claim` (`stampFunction`): the stamp signature does not recover the batch owner | no: the batch owner does not change | end the loop |
| `InvalidSignatureLength` | `claim`, through the `Signatures` library: a signature not 65 bytes | no: proof data | end the loop |
| `SocVerificationFailed(addr)`, `SocCalcNotMatching(addr)` | `claim` (`socFunction`, pure): the single-owner chunk's signature or address | no: proof data | end the loop |
| `RandomElementCheckFailed`, `LastElementCheckFailed` | `claim` (`checkOrder`, pure): the order of the proved segments | no: proof data | end the loop |
| `ReserveCheckFailed(trALast)` | `claim` (`estimateSize`): last segment at or above `sampleMaxValue` | only by an admin transaction (`setSampleMaxValue`) | end the loop |
| `NotRevealPhase`, `NoCommitsReceived`, `OutOfDepth`, `OutOfDepthReveal`, `NoMatchingCommit` | `reveal` only | not used for commit or claim; the reveal loop never ends on a revert (below) | (reveal: ask again) |
| `AlreadyRevealed` | `reveal`: the node's matching commit entry has `revealed` set | no, and it means the node's reveal is on chain | (reveal: revealed, below) |
| `WrongPhase` | `isParticipatingInUpcomingRound` only, a view | not raised by commit, reveal or claim | not listed |
| `FirstRevealDone` | `currentRoundAnchor()`, in the reveal phase after the round's first reveal | not raised by commit, reveal or claim: `reveal` calls `currentRoundAnchor()` only before the round's first reveal, and the node reads the anchor only in the claim phase | not listed |
| `NotMatchingOwner` | declared, never raised in this version | | not listed |
| `NotAdmin`, `OnlyPauser` | admin functions only | not raised by commit, reveal or claim | not listed |

A selector that is not listed falls under "ask again", so an error from a
contract the claim calls (for example the staking contract's role check in
`freezeDeposit`) keeps today's #849 behaviour.

**What the callers do with it** (`UnwrapABIError` still adds the decoded
revert reason to the error):

- **Commit and claim, round-long revert.** `phaseTx.step`, when nothing was
  broadcast yet, ends the loop at once. `phaseTx` finishes with the error,
  which wraps `ErrNotBroadcast`, so `endCommit` removes the commit key as
  today. One line at error level names it, for example `commit not sent:
  the contract answers NotStaked() for the whole round`, with `round` and
  the error. This is how the play check treats its non-retryable selectors
  (#773).
- **Commit, `AlreadyCommitted()`.** The node's overlay already has a commit in
  this round. Removing the key now would make the node skip a reveal it owes,
  and a commit without a reveal freezes the stake. So the loop ends **as
  committed**: `phaseTx` finishes without an error and with the newest listed
  hash (zero when none was broadcast), `endCommit` keeps the key, `ErrCommit`
  is not counted, and the agent records the round as played; no fee is added
  for a zero hash. The Revealer marks the round as confirmed by the contract
  (`RoundData.CommitConfirmed`, stored with a synced write before the loop
  returns). In the reveal phase, part 1 then reveals at once: from the
  listed-commit scan when one of the node's listed commits is the mined one,
  and from the mark when it is not listed (for example a commit sent before a
  restart that lost its hash). Part 2 never cancels a confirmed commit. The
  reveal uses the round's stored key; it matches the commit on chain because a
  round has one key: `beginCommit` refuses a second commit while the key
  exists, and part 1 removes the key only when no commit of the node can be on
  chain.
- **Claim, `AlreadyClaimed()`.** `claim()` can be sent by anyone, and it
  pays `winner.owner` whoever sends it, so the round's reward has gone to
  the winner. The loop ends without an error. If one of the loop's listed
  claims is mined with status 1 (the scan), it counts as the node's claim,
  as today. Otherwise one line at info level says `round already claimed
  by another transaction; the reward goes to the winner whoever sent it`,
  and `ErrClaim` is not counted.
- **Commit and claim, any other revert.** Asked again at the next block,
  as #849 does today. The first failure of the phase is logged at error
  level and repeats of the same error text in the same phase at debug
  level, so a boundary revert costs one error line, not one per block.
  When the phase ends with nothing broadcast, the commit key is removed, as
  today.

  After a broadcast, replacements do not estimate, so none of this applies
  to them.
- **Reveal, `AlreadyRevealed()`.** The contract sets `revealed` on the
  commit entry that matches the node's overlay and obfuscated hash, which
  only a reveal with the node's own key can produce. The round is marked
  revealed (`SetHasRevealed`), with the listed reveal that the scan finds
  mined when there is one, and one line at info level; no further reveal
  and no last-chance send.
- **Reveal, any other revert.** `revealStep` returns the error with done
  false, as for any other failure before the broadcast, and the reveal is
  tried again at the next block. At that next step no reveal is listed, so
  `commitOnChain` (part 1) runs again first: this is the recheck the issue
  asks for. The reveal loop never ends on a revert, because a missed
  reveal freezes the stake; `NoCommitsReceived` and `NoMatchingCommit`
  included, since an endpoint that answers them wrongly would otherwise
  cause the freeze the last chance below exists to prevent.
- **Reveal, last chance.** The Revealer remembers, per round, that the last
  reveal attempt ended in `ErrEstimateReverted`. At the first step with at
  most `revealLastChanceBlocks` (4) blocks left before the claim phase, with
  the reveal owed (part 1), no reveal listed and that mark set, it sends the
  reveal once with the fallback gas (800,000), as today's code does at every
  attempt. The send goes through `contract.Reveal` with a context marker
  (`redistribution.WithEstimateRevertFallback`) that leaves
  `NoSendOnEstimateRevert` unset for that one request, so the `Contract`
  interface does not change. It is listed like any reveal, and the normal
  steps (status, replacement) follow it. It is logged at warning level
  (`reveal estimate keeps reverting; sending it once with the fallback gas
  limit`) and counted in `bee_storageincentives_reveal_last_chance_sends`.
  At most one such send per round. If the endpoint's answer was right, the
  cost is one reverted reveal; if it was wrong, the reveal is mined and the
  stake is not frozen.

**Not changed:** the fallback on estimate errors that are not reverts
(#770); `UnwrapABIError`; reverts of mined transactions, which end the
commit and claim loops as today.

### Part 4: no second reveal for a reverted replacement

In `revealStep`, the `TxCancelled` branch for the newest reveal looks up
every listed reveal of the round before it sends a new one, as
`phaseTx.step` does for commit and claim. `phaseTx.scan` becomes a function
over a list of hashes (`scanSent(ctx, txService, hashes)`), used by both.

- one listed reveal is mined: revealed, done (`listedRevealMined` already
  covers this at the start of the step; the scan repeats it because a
  status can change between the reads);
- a lookup failed: check again at the next block, send nothing;
- one listed reveal reverted: it used the nonce; done with
  `errRevealReverted`, exactly as when the newest reveal reverts today;
- none of them used the nonce: another transaction did (an operator
  cancellation, a foreign signer), and a fresh reveal is sent, as today.

`abdb82a5c` is not reused here: its `Replaces` chain is read only inside
`WaitForReceipt`, and every listed reveal is already known to the revealer,
because each one is listed before its broadcast.

**Not changed:** a reverted reveal still ends the round without a new
reveal, as it does today when the newest reveal reverts; whether to send a
new reveal after an out-of-gas revert is #770's question.

### Tests (written before the change)

Each test marked **fails on main** must fail on `origin/main` with a
message, not a timeout. Each is mutation-checked: undo the part it covers
and the test must fail with a message. Tests marked **guard** pin
behaviour that must not change and pass on `main`.

Part 1:

1. Commit pending at the reveal phase start, nonce unused at phase block
   36, synced head at reveal start + 2 and then + 3: no reveal sent, key
   removed, `reveal_not_owed` 1, `ErrReveal` 0, one log line. **Fails on
   main** (it reveals). The `pending` row of
   `TestRevealSkipOnlyWhenDefinite` changes to this expectation.
2. As 1, with the nonce used at that block (a view without the receipt):
   reveal sent. **Guard.**
3. As 1, with the nonce read failing: reveal sent. **Guard.**
4. As 1, with the head at reveal start + 1: no decision, no reveal in that
   step. **Fails on main.**
5. Commit mined (status 1) at the reveal start: reveal at once, no nonce
   read. **Guard.**
6. Three listed commits, the oldest mined with status 1, the newest read as
   pending, nonce unused at phase block 36 on a lagging view: reveal at
   once, key kept. **Fails on main** (it lists one hash only, and the
   newest is pending).
7. The nonce is read at phase block 36, not 37. **Fails on main.**
8. Stop wait with a pending commit whose nonce stays unused: "no
   storage-lottery commit to reveal", no missed reveal counted, no reveal
   sent. **Fails on main.**
9. `handleReveal` for a round whose key part 1 removed: `ErrReveal` not
   counted. **Fails on main.**

Mutations: drop `TxPending` from the branch (1, 8 fail); skip the settle
check for it (4 fails); scan only the newest commit (6 fails); pin at block
37 (7 fails); count `ErrReveal` unconditionally (9 fails).

Part 2:

10. Test 1's round: one cancellation at the commit's nonce, to the node's
    own address, value 0, gas 21,000, tip and fee cap each at least 12 %
    above the commit's, fee cap at least 4 x base fee plus tip, stored with
    `Replaces` = the commit and `CancelReason` `late` before it is sent.
    **Fails on main.**
11. Commit not found (lost) and not owed: cancelled. Commit reverted or
    cancelled, or confirmed by `AlreadyCommitted()`: no cancellation.
    **Fails on main** for the first case.
12. `pkg/transaction`: `receiptOutcome` of a late cancellation is
    `ErrTransactionCancelled`; `IsLotteryTransaction` is false for it; the
    watchdog raises its fee when it is overdue. **Fails on main.**

Mutations: no fee cap raise (10 fails); cancel without the nonce check (a
case where the nonce is used must not cancel: 11 fails); cancel a
confirmed commit (11 fails).

Part 3:

13. A lottery request whose estimate answers an `rpc.Error` with code 3 and
    revert data, and one with code -32000 and `execution reverted`: nothing
    signed or stored, the error wraps `ErrEstimateReverted`,
    `ErrNotBroadcast` and the estimate's error. **Fails on main** (sent
    with 800,000).
14. The same answers for requests without the flag (the chequebook's, a
    plain contract call): sent with today's fallback. A transport error for
    a lottery request: sent with 800,000. **Guard** (extends
    `TestEstimateErrorGasLimit`).
15. `EstimateRevert` over a table with every selector of the table above:
    the kind and name of each row; an unknown selector, short data, no
    data and a `Pausable: paused` string are `RevertRetry`. **Fails on
    main** (the function does not exist).
16. Commit: the estimate reverts with `NotStaked()`: no commit sent, the
    loop ends at once (one estimate, not one per block), one error line
    naming `NotStaked()`, the commit key removed. The same for
    `NotCommitPhase()` and `PhaseLastBlock()`. **Fails on main** (sent
    with 800,000).
17. **The freeze case.** Commit: the estimate reverts with
    `AlreadyCommitted()`: no commit sent, the loop ends, the commit key is
    **kept**, `CommitConfirmed` is stored, `ErrCommit` is 0; in the reveal
    phase the node reveals with that key although no listed commit is
    mined and the nonce at phase block 36 reads unused. **Fails on main**
    (sent with 800,000, the commit reverts, and `endCommit` removes the
    key).
18. Claim: the estimate reverts with `AlreadyClaimed()`: no claim sent, the
    loop ends, one info line, `ErrClaim` 0. With a listed claim mined with
    status 1 (the scan), it counts as claimed. **Fails on main.**
19. Claim: the estimate reverts with `BatchDoesNotExist(id)`: no claim
    sent, the loop ends, one error line naming it. **Fails on main.**
20. Commit: the estimate reverts with `CommitRoundNotStarted()` for two
    blocks, then succeeds: one commit sent within the phase; the first
    failure logged at error level, the second at debug. The same for a
    claim with `NotClaimPhase()`, and for a `Pausable: paused` string.
    **Fails on main** (sent at once with 800,000).
21. Reveal: the estimate reverts at the first step and succeeds at the
    next; no reveal at the first step, one reveal at the second, part 1
    asked again in between, no last-chance send. **Fails on main.**
22. Reveal: the estimate reverts with `AlreadyRevealed()`: no reveal sent,
    the round marked revealed, no last-chance send. **Fails on main.**
23. Reveal: the estimate reverts with `NoMatchingCommit()` at every step:
    no reveal until the step at claim start - `revealLastChanceBlocks`,
    then exactly one reveal with 800,000 gas, listed, and no second
    last-chance send in the round even when that reveal reverts. **Fails
    on main** (it sends at the first step).
24. Reveal: the estimate fails with a transport error at every step: sent
    at the first step with 800,000, as today, and the last-chance mark is
    never set. **Guard.**

Mutations: match any estimate error (14 fails); drop the flag from
`lotteryPricing` (13, 16 to 23 fail); treat `AlreadyCommitted()` as
round-long, which removes the key (17 fails: no reveal, the freeze);
classify `CommitRoundNotStarted` as round-long (20 fails); end the loop on
any revert (20 fails); count `AlreadyClaimed()` as an error (18 fails);
remove the last-chance send (23 fails: no reveal); allow it more than once
(23 fails: two sends); send it without the revert mark (21 fails); end the
reveal loop on `AlreadyRevealed()` without marking the round (22 fails).

Part 4:

25. Two listed reveals, the older reverted, the newest cancelled: no new
    reveal, done with `errRevealReverted`. **Fails on main.**
26. As 25 with the older one's lookup failing: no reveal in that step.
    **Fails on main.**
27. `TestRevealCancelledSendsNew` (one listed reveal, its nonce used by
    another transaction): a new reveal, unchanged. **Guard.**

Mutation: skip the scan (25, 26 fail).

## Protocol impact

None. The change decides whether the node sends its own reveal, cancels its
own late commit with a plain transfer, and skips sending a transaction
whose estimate reverts. Nothing the node sends to other Swarm nodes changes,
and nothing under `pkg/p2p/`, `pkg/swarm/` or `pkg/config/` is touched, so
`.github/protocol-freeze.lock` is unaffected. The contract sees fewer
transactions, never different ones.

## Measurement

- **Unit:** tests 1 to 27, mutation-checked.
- **bench-1 private chain, before the merge.** The private-chain harness of
  the lottery fee-pricing spec: a local chain with 1 s blocks and the real
  Redistribution contract, three staked nodes that play every round, two on
  this build and one on `main`. Its RPC proxy can hold a node's
  transactions that match a call-data selector, answer lookups as pending,
  and forward them on a release. Never a run that waits for a selection on
  a real network.
  - **C1, commit held through its phase.** Hold every commit of one node
    (the first send and each replacement) until reveal phase block 10, then
    release. Pass on this build: no reveal sent in that round; one
    cancellation at the commit's nonce, mined in the reveal phase; the
    released commit never mined (rejected as nonce too low); no reverted
    transaction from the node in that round; the node's next commit mined
    in the next commit phase; `reveal_not_owed` 1, `ErrReveal` unchanged.
    On `main`, in the same scenario, the node reveals and the late commit
    and the reveals revert, as in case B; if it does not, the scenario does
    not reproduce the problem, and it is fixed before any result is used.
  - **C2, commit held into the next round.** As C1, released at the next
    round's commit phase block 5. Pass on this build: as C1, and the next
    round's commit mined in its phase. On `main` the next commit waits
    behind the late one.
  - **C3, calm rounds.** At least 60 rounds without a hold. Pass:
    `reveal_not_owed` 0, no late cancellation, no last-chance reveal, no
    round-long revert line, and the same number of mined commits, reveals
    and claims per node as `main`.

  C1 and C2 each run at least three times (rule 7), each on a different
  node of this build. A negative result is a reveal sent for a held commit,
  a cancellation that is not mined before the next round's commit phase, or
  a late cancellation or last-chance reveal in a calm round.
- **Production, after the merge:** count `reveal_not_owed`,
  `late_lottery_cancellations`, `reveal_last_chance_sends`, round-long
  revert lines and reverted lottery transactions over the fleet, against
  the rounds before.

Not measured on the private chain: the round-long reverts, the
`Already...` outcomes and the last-chance send, which would need an
unstaked node, a second sender or an endpoint that answers falsely, and
part 4, which needs a reverted reveal replacement; all of these rest on the
unit tests.

## Rollout and rollback

On by default; there is nothing to turn on. Rollback is the previous build.
Stored changes: the new `CancelReason` value `late` on a cancellation,
which an older build reads as an ordinary stored transaction and whose
receipt it treats as a cancellation, which is what it is; and two new
`RoundData` fields, `CommitTxs` and `CommitConfirmed`, which an older build
ignores (it keeps reading `CommitTx`, still the newest hash). The last-chance
mark is kept in memory only; after a restart within the reveal phase the
reveal steps start without it, and the first reverted estimate sets it
again. A node can move between builds between rounds.

## Upstream portability

Verified with `git show upstream/v2.8.3:<path>`:

- `pkg/storageincentives/agent.go`: `commit` stores the key only after
  `Commit` returned a status-1 receipt, and `handleReveal` reveals whenever
  the key exists. So upstream does not reveal for an unmined commit; part 1
  is needed because wasp stores the key before the send (#725). Upstream
  has no revealer, so part 4 and the last-chance send do not apply.
- `pkg/storageincentives/redistribution/redistribution.go`: `sendAndWait`
  sends once and waits for the receipt until the phase context ends;
  nothing cancels a commit left pending. Its late mining, revert and held
  nonce follow from the same code (reasoned from the code, not measured on
  a stock node). `CancelTransaction` exists, but only behind the API.
- `pkg/transaction/transaction.go`: `prepareTransaction` logs `gas
  estimation failed, using fallback` and sends a lottery call with its
  800,000 minimum for any estimate error, as wasp does. A stock node
  therefore sends a commit, reveal or claim that its endpoint said would
  revert. This is a candidate for `affects-upstream`; the evidence that
  would justify the label is a reverted lottery transaction from a stock
  node whose estimate had reverted. It is not labelled by this spec.

What upstream would need: part 3 for commit and claim (one request field,
one check and the selector table; upstream sends each once, so it has no
loop to end), and for the reveal the estimate check together with a
last-chance send, or not at all, since without the last chance a wrong
estimate could cause a freeze; part 2 with its own cancellation, since it
has neither the stored-before-sent cancellation nor the watchdog.

## Configuration

Compiled-in constants. None is exposed as a setting until a measurement
shows it matters (rule 8).

| Constant | Value | Raising it costs | Lowering it costs |
|---|---|---|---|
| `lateCancelBaseFeeMultiple` (new) | 4 x base fee | a larger worst-case fee for a 21,000-gas transfer; the fee paid is still base fee plus tip | a cancellation overtaken by a rising base fee, left to the watchdog's raise |
| `revealLastChanceBlocks` (new) | 4 blocks | the forced send comes earlier, so a revert that would still have passed (an endpoint lagging for a few blocks) is more often paid as one reverted reveal (at most one per round) | less time for the forced reveal and its replacements to be mined before the claim phase; below about 2 blocks the forced reveal may not be mined before the claim phase, and a wrong estimate then freezes the stake |
| `commitSettleBlocks` (existing) | 2 blocks | now also delays the "not owed" decision for a pending commit, and the reveal phase has 38 blocks | a decision on a head that may not hold the last commit-phase blocks yet |

The selector table is not a tuning value; it follows the contract source
and is checked again with every new contract version.

The cancellation and the skipped sends cost other nodes nothing: the
cancellation is one plain transfer of the node's own, in place of a
reverting contract call, and part 3 sends fewer transactions. The
last-chance send is at most one reverted reveal per round, paid by the node
itself.

Generated with help of AI.
