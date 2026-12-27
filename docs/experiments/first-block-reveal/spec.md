# Land the reveal in the first block of the reveal phase

Issue: [#1060](https://github.com/crtahlin/wasp/issues/1060)

## Problem

Since 22 December 2026, one operator with about 1,000 nodes wins far more
redistribution rounds on Gnosis mainnet than its stake gives it. It does this
by choosing the block in which the first reveal of a round lands. Our nodes
win correspondingly less.

### How the seed is set

The current Redistribution contract (`src/Redistribution.sol` in
storage-incentives) works like this:

1. The first `reveal()` of a round calls `updateRandomness()`, which sets
   `seed = keccak256(abi.encode(seed, block.prevrandao))`.
2. The truth (the reserve commitment the round accepts) is drawn from the
   seed with the anchor `abi.encodePacked(seed, "0")`, weighted by stake
   density over the commits. The winner is drawn with the anchor
   `abi.encodePacked(seed, "1")`, a reservoir pick over the reveals that match
   the truth.
3. `claim()` pays the computed winner, whoever sends it, so the time of the
   claim does not matter.

On Gnosis, a block's `prevrandao` is the beacon chain RANDAO mix (the beacon
chain's running random value) after the previous slot. That value is public
about one slot, 5 seconds, before the block is produced. So anyone can work
out, before block N, which node wins if the first reveal lands in block N.

The operator sends its first reveal only when the next block makes one of its
nodes win, and otherwise waits a block. Each block of the reveal phase in
which nobody reveals gives it one more draw.

All reveals in one block share that block's `prevrandao`. So if any honest
reveal lands in the first block of the reveal phase, the seed is fixed by
that block, and the operator gets one draw like everyone else.

### Evidence

Measured by the fleet monitoring session on Gnosis mainnet, on rounds after
the second Redistribution contract was paused on 18 December 2026.

| Claim | Measurement | Re-checked for this spec |
|---|---|---|
| The new seed is `keccak256(old seed, mixHash of the first-reveal block)` | `currentSeed()` read at the block before and at the first-reveal block | no |
| A block's `prevrandao` equals the RANDAO mix after the previous slot | 5 consecutive slots, beacon API against the execution payload | no |
| A replay of truth and winner selection matches the chain | 12 of 12 rounds whose first reveal was alone in the first reveal block | **yes**, 12 of 12, re-run on 27 December 2026 |
| In those rounds the early revealer's own block made it win | 12 of 12 | **yes** |
| Any of the next 6 blocks would have made it win in only | 29 of 72 cases (40 %, about its normal share) | **yes**, 29 of 72 |
| Reveal gas use is far below the 800,000 limit | 10 reveal receipts: 109,611 to 207,335 gas used, all sent with a limit of 800,000 | **yes**, 27 December 2026 |

The 12 replayed rounds were chosen as rounds with an early reveal by that
operator, so they show the mechanism works, not how often it is used. The
win counts below show how often.

Win counts since 22 December 2026, measured by the fleet session:

| Group | Won | Expected from stake |
|---|---|---|
| the operator | 261 | 154.9 |
| all other nodes | 123 | 229.1 |
| our nodes, rounds without an early reveal from the operator | 28 | 26.2 |
| our nodes, rounds with one | 53 | 86.3 |

About 73 % of our rounds have such an early reveal.

Where reveals land, by block offset in the 152-block round. The reveal phase
starts at offset 38:

| Group | 38 | 39 | 40 | 41 | 42 | 43 |
|---|---|---|---|---|---|---|
| our nodes | 0 % | 13 % | 20 % | 20 % | 19 % | 17 % |
| all other nodes | 1 % | 16 % | 20 % | | | |
| the operator | 23 % | 24 % | 23 % | | | |

Two or three extra draws at about 40 % each is consistent with the
operator's win rate of about 78 %. That is arithmetic on the figures above,
not a separate measurement.

### Why our reveals land late

The agent checks for a phase change on a timer
(`phaseCheckInterval` in `pkg/storageincentives/roundtiming.go`, every
`storage-incentives-phase-check-blocks` blocks, default 5). Only after it
sees the reveal phase does it estimate gas, sign and send. The estimate
cannot run earlier, because before the reveal phase it reverts with
`NotRevealPhase`.

## Hypothesis

If our reveal is broadcast as soon as the header of the last commit-phase
block is seen, it lands in the first reveal block in most rounds where one of
our nodes commits. In those rounds the operator loses its choice of block,
and our win share in rounds with an early reveal rises from about 0.61 of
expected towards 1.0.

This is honest play. The node predicts nothing and reads no seed
information. It only sends a transaction it already sends, a few blocks
earlier.

## Design

### Overview

A new step, the first-block send, runs once per round in which the node has a
commit mined:

1. From 3 blocks before the reveal phase, poll the head every 250 ms.
2. When the head is the last block of the commit phase, call the existing
   reveal step at once, with a fixed gas limit and a tip floor.
3. If the head is already in the reveal phase when the poll starts, do
   nothing. The existing reveal loop handles the round as it does today.

Everything after the send is the existing reveal loop, unchanged except for
one case (a revert before the reveal phase, below).

### Why not sign in advance

The issue proposed signing the reveal during the commit phase and holding it.
This spec does not do that in the first version.

Signing takes milliseconds. The slow part of today's path is the gas
estimate, and a fixed gas limit removes it. What remains at send time is the
nonce read, the fee read and the broadcast, a few round trips to the
endpoint. That fits inside the 5-second slot.

A held, signed transaction needs its nonce reserved from signing until
broadcast. Otherwise a chequebook cashout or a stake call sent in between
takes the nonce, and the signed reveal becomes useless at the moment it is
needed. It also needs restart handling for a transaction that is stored but
deliberately not sent. Both are real work in `pkg/transaction`, the most
safety-critical package for stake.

If the measurement shows reveals that miss the first block because the send
was too slow, pre-signing is the next step, with its own spec.

### Where it runs

`Agent.start` gets a goroutine per round, started from the commit-phase
handler once `handleCommit` returns with the commit mined
(`Revealer.hasCommit(round)` true). It:

- waits, with the agent's block-time estimate, until about 3 blocks before
  `Revealer.revealStart(round)`;
- polls the latest header (`HeaderByNumber(nil)`) every
  `firstBlockPollInterval` (250 ms). Not `BlockNumber`: the node's backend
  extrapolates the block number from the last header and the block time,
  so it can run ahead of the chain. A reveal sent on such an estimate,
  before the last commit-phase block is sealed, could land in that block
  and revert (correction made during implementation);
- when the head equals `revealStart(round) - 1`, calls
  `Revealer.FirstBlockReveal(ctx, round)`;
- stops when it has called it, when the head passes `revealStart(round) - 1`
  without it seeing that block, or when the agent stops.

The trigger block always comes from `revealStart(round)`, so a round length
learned at run time and the epoch changes of #1026 are covered. Nothing uses
a fixed offset 38.

The goroutine ends with the agent's context, as every goroutine in the agent
does.

### The send

`Revealer.FirstBlockReveal` calls the existing `Reveal(ctx, round)` with a
context that carries:

- `sctx.SetGasLimit(ctx, revealGasLimit)` with `revealGasLimit = 800_000`.
  `prepareTransaction` skips the estimate when a gas limit is set. 800,000
  is already the floor the reveal uses (`MinEstimatedGasLimit`), and every
  reveal in the receipts checked above used it.
- a tip floor of `firstBlockTipFloor` (0.1 gwei). The tip is still taken from
  history as today, then raised to the floor if it is below. At the current
  base fee and about 200,000 gas used, 0.1 gwei costs about 0.00002 xDAI per
  reveal in tip.

`Reveal` is single-flight per round (`r.flight`). When the phase loop later
calls `Reveal` for the same round, it joins the running call or, once the
send returned, finds the transaction in the round's list (`AddRevealTx`,
written before broadcast by the `beforeBroadcast` hook). The existing rules
then apply: wait while pending, replace on the same nonce when aged or when
the fee is at risk. A second reveal on a new nonce is sent only in the cases
it is sent today.

The signed transaction goes through the same `SendTransaction` path as every
other transaction, so the failover layer copies it to every configured
endpoint (`pkg/transaction/failover/everywhere.go`). Part of the measurement
is whether those background copies are fast enough.

### A revert before the reveal phase

Block `revealStart - 1` is sealed when its header is seen, so the reveal
cannot land in it. The one exception is a reorganisation that replaces that
block: the reveal could then land in the replacement block and revert with
`NotRevealPhase`.

Today a reverted listed reveal ends the round (`errRevealReverted`, done),
and a missed reveal freezes the stake. So: when the newest listed reveal
reverted in a block before `revealStart(round)`, the reveal step treats it as
a used nonce and sends a new reveal, as it does for `TxCancelled`. A revert
at or after `revealStart` is handled as today.

Two cases follow from that, both found in review:

- A reverted reveal whose receipt cannot be read is not taken as final.
  The step returns "not done" and reads it again at the next step; the
  claim phase still ends the steps. This applies to every reverted reveal,
  not only first-block ones: an unreadable receipt can no longer end a
  round that might still be revealed.
- After a revert before the reveal phase, the round's list holds reveals
  on two nonces. Where the reveal step looks at all listed reveals to
  decide whether a new one is needed (a reveal whose nonce another
  transaction used), the one that reverted before the phase is skipped,
  so the old revert does not end the round.

### What the node reports

- `storageincentives_reveal_mined_offset`: a histogram of the block offset in
  the round at which our reveal was mined.
- `storageincentives_first_block_reveal`, by result: `sent`, `head_missed`
  (the poll never saw the trigger block), `not_owed` (no mined commit, or a
  reveal already listed), `error`, `stopped` (the node stopped).
- An info log line when the reveal is mined, with the block, the offset,
  and whether it is the first block of the reveal phase.

Whether our reveal was the first reveal of the round is **not** measured by
the node. That needs a log query the revealer's backend does not have, and
the fleet monitoring already derives it from the on-chain `Revealed`
events. (Changed during implementation; the first version of this spec
listed a node metric for it.)

The offset is read from the reveal's receipt once, when the reveal is
known to be mined, without waiting. A backend that cannot read a receipt
by hash records no offset.

### Packages touched

- `pkg/storageincentives`: the poll goroutine (`agent.go`), `FirstBlockReveal`
  and the revert case (`revealer.go`), metrics.
- `pkg/storageincentives/redistribution`: none expected; the gas limit and
  tip floor pass through the context the reveal already reads.
- `pkg/transaction`: `TxRequest.MinTipCap`, a tip floor for one send. It is
  not stored; a replacement raises the tip from the stored transaction.
- `cmd/bee/cmd`: the on and off setting.

## Protocol impact

None. The frozen surface (`.github/protocol-freeze.lock`) covers the wire
protocol between nodes. This change only alters when the node sends an
on-chain transaction it already sends. The call data, the contract and the
gas limit stay the same as today's reveal. `make protocol-freeze` must stay
green.

## Measurement

### What counts as success

1. **Share of our reveals mined at the first reveal block.** Baseline: 0 % of
   our nodes' reveals since 22 December 2026 (table above). Target: most of
   them.
2. **Our wins against expected**, split into rounds with and without an
   early reveal from that operator. Baseline: 0.61 of expected in rounds
   with one. Target: close to 1.0.

Rule 7 applies: at least three windows per condition, reported with the
spread, and the comparison made between groups of nodes in the same windows.

### Steps

1. **Unit tests**, mutation-checked: the trigger fires at
   `revealStart - 1` for several round lengths, including one learned at run
   time and one across an epoch change; it does nothing when the head is
   already in the reveal phase; the gas limit and tip floor reach the
   request; a revert before `revealStart` sends a new reveal; a revert after
   it ends the round as today; a second call joins the first and sends no
   second transaction.
2. **Bench (bench-1, Sepolia), about a day.** Functional check only: the
   send happens at the trigger block, the round completes, the metrics
   report. Sepolia proposers are not Gnosis proposers, so inclusion rates on
   the bench say nothing about mainnet.
3. **Mainnet canary**, one node, with the operator's agreement. Record the
   offset of every reveal.
4. **Mainnet in stages.** Compare the offset share and the win ratio of
   upgraded nodes with not-yet-upgraded nodes over the same windows, three
   windows at least.

### What a negative result looks like

- Reveals sent at the trigger block land at offset 39 or later in most
  rounds. Then either the endpoints are too slow to reach the proposer in
  time, or the tip is too low. The log line separates the two: the send time
  against the block time, and the tip. The next steps are pre-signing and
  sending directly to more endpoints, or a higher tip floor.
- Reveals land at offset 38 but the win ratio in rounds with an early reveal
  does not rise. Then the hypothesis about the operator's method is wrong,
  and this spec records that.

## Rollout and rollback

The setting `storage-incentives-first-block-reveal`, default `true`. With
`false`, the node reveals exactly as today. Rollback is that setting or the
previous binary; the change stores nothing new on disk.

The order is: bench, one mainnet canary node with the operator's agreement,
the remaining nodes in stages.

## Upstream portability

Stock Bee nodes have the same timing: 1 % of other nodes' reveals land in the
first reveal block. Bee would need the poll and the send, about the same code
in its `storageincentives` agent, and the revert case. It does not need
wasp's reveal list or failover layer to get most of the effect.

The weakness itself is in the contract's randomness, not in Bee code. A real
fix belongs in the contract, for example a seed that no single revealer can
pick the block for. That is outside this repository.

## Configuration

| Setting | Default | Raising or enabling costs | Lowering or disabling costs |
|---|---|---|---|
| `storage-incentives-first-block-reveal` | `true` | Four `BlockNumber` calls per second for about 15 seconds, so about 60 calls per round in which the node commits, on the node's own endpoint. A higher tip than most nodes pay, about 0.00002 xDAI per reveal. Nothing for other nodes. | The node reveals as today and leaves the block choice open to the operator described above. |

The poll interval (250 ms), the poll start (3 blocks before) and the tip
floor (0.1 gwei) are constants in code. Under rule 8 they become settings
only if the measurement shows they matter.
