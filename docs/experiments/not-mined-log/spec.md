# Log a commit or claim not mined in its phase as what it is

Issue: [#847](https://github.com/crtahlin/wasp/issues/847). Related:
[#849](https://github.com/crtahlin/wasp/pull/849) (lottery pricing, commit
and claim replaced within their phase, merged),
[#866](https://github.com/crtahlin/wasp/pull/866) (the reveal-owed spec,
open), [#857](https://github.com/crtahlin/wasp/pull/857) (winner check
retry, open), [#796](https://github.com/crtahlin/wasp/issues/796),
[#845](https://github.com/crtahlin/wasp/issues/845),
[#783](https://github.com/crtahlin/wasp/issues/783) (an endpoint that
hangs), [#825](https://github.com/crtahlin/wasp/issues/825) (endpoint
public names), [#836](https://github.com/crtahlin/wasp/issues/836).

## Problem

When a commit or claim was broadcast but not mined before its phase ended,
production nodes logged, before #849:

```
phase failed ... error="commit: obfusHash 0x...: context canceled: Post \"<endpoint>\": context canceled"
phase failed ... error="claiming win: claim: context canceled: Post \"<endpoint>\": context canceled"
```

In the three cases the issue checked, the transaction had reached the
network and its price was the cause (#796). The line reads like an endpoint
that hangs (#783), and it was first diagnosed that way. It sends an operator
to the wrong fix.

### What the issue says, against today's code (`origin/main`, 2d5a451dc)

The issue was written before #849 merged. Checked against the current code:

1. **"The endpoint named is only the one the receipt wait happened to be
   asking."** Not so. `WaitForReceipt` (`pkg/transaction/transaction.go`)
   waits on the transaction monitor's channels and returns the plain
   `ctx.Err()`; it makes no call with that context. The `Post "<endpoint>"`
   part is added by `UnwrapABIError` (same file), which
   `contract.sendAndWait`
   (`pkg/storageincentives/redistribution/redistribution.go`) runs in a
   `defer` on every error. It makes an `eth_call` with the context that has
   just ended, which can only fail, and appends that failure:
   `fmt.Errorf("%w: %s", err, cErr)`. The failover backend
   (`pkg/transaction/failover/failover.go`, `call`) returns a cancelled
   call's error as it is, because `isTransportFailure` does not count
   `context.Canceled`. So the endpoint named is whichever endpoint was active
   for that doomed `eth_call`. Verified: the code path by reading it; the
   text by a scratch test of go-ethereum's HTTP client with a cancelled
   context, which printed `commit: obfusHash 0x00: context canceled: Post
   "http://127.0.0.1:57428": context canceled`, the issue's shape exactly.
   Not reproduced on a node.
2. **The receipt wait lasts until the phase is cancelled.** Resolved by
   #849. The commit and the claim now run in `sendInPhase`
   (`pkg/storageincentives/phasetx.go`). Only the first send waits for a
   receipt, and `phaseSteps.run` bounds that wait to `revealStepBlocks` (3)
   blocks. A wait that ends at that bound is logged at debug level, without
   the error (`commit not mined within the step; checking it again`).
3. **The outcome line names an endpoint.** Resolved in the common case.
   When the loop sees the phase's end block itself, `phaseTx.result`
   returns `commit: not mined in its phase` (`errNotMinedInPhase`), and the
   Agent logs `phase failed phase=commit round=N error="commit: not mined in
   its phase"`. The claim gives `claiming win: claim: not mined in its
   phase`. Neither names an endpoint. Neither carries the tip, the fee cap
   or the base fee either.
4. **Still present: the endpoint text in a step line.** When the first
   send's receipt wait is cut by the phase, `phaseSteps.run` logs it at
   error level as `commit failed, retrying at the next block` with the full
   error, `Post "<endpoint>"` included. Two ways get there: the reveal event
   cancels the commit's context (`phaseEvents.Cancel(commit, sample)` in
   `Agent.start`) while the first wait runs, or the first send was made in
   the phase's last 3 blocks, so its step ends at the phase end and is not
   `bounded`. A claim is the same, cancelled by the next commit event.
5. **Still present: `context canceled` as the outcome.** When the phase
   context was cancelled before the loop read the end block, `result`
   returns `commit: context canceled`, which says nothing. The Agent polls
   the phase every 5 block times (`phaseCheckInterval`), and the loop reads
   the block number every block time, so the loop usually sees the end
   first. That is reasoned from the code, not measured.
6. **Still present: a commit never broadcast reads as "not mined".** When
   every send attempt failed before its broadcast, `result` returns
   `commit: transaction not broadcast: not mined in its phase`, and each
   attempt was logged at error level on the way.
7. **For the claim, the same.** `Agent.claim` uses `sendInPhase`, and
   `handleClaim` wraps the error as `claiming win: ...`.

### Which lines exist once #866 merges

#866 adds, in the reveal step, after the commit phase and after
`commitSettleBlocks`, when no reveal is owed:

```
commit not mined in the commit phase; not revealing  round tx nonce fee_cap tip base_fee   (warning)
cancelled the late commit  round tx cancellation   (info)
```

It also adds, in the commit and claim loops, `<name> not sent: the contract
answers <error> for the whole round` (error, ends the loop with
`errRoundLongRevert`, and the Agent logs no `phase failed` for it), `<name>
not sent: the gas estimate reverts; asking again at the next block` (error
the first time in a phase, debug for repeats), and the info line `round
already claimed; ...` (`errClaimedByOther`). #866 does not change what is
logged when a sent commit or claim is not mined by its phase end. #857
changes only the winner check before the claim; it does not touch these
lines.

## Hypothesis

One line at the end of the phase, which says that the transaction was sent
and not mined and gives its price against the chain's, is enough for an
operator to tell a pricing problem from an endpoint problem without reading
the code. The endpoint is worth naming only when an endpoint is known to be
part of the failure: the newest broadcast returned an error, or a status
read failed at every endpoint.

The endpoint text in today's lines comes from an `eth_call` made with an
ended context. Skipping that call removes the text everywhere without
losing a revert reason, because such a call can only fail.

## Design

Packages: `pkg/storageincentives` (with `redistribution`) and
`pkg/transaction`. No change to what the node sends, to the failover
backend or to the API. The implementation starts from `main` after #866 has
merged; the exclusions that name #866's errors drop out if it has not.

### Part 1: no `eth_call` on an ended context

`UnwrapABIError` returns `err` unchanged when `ctx.Err() != nil`. With an
ended context the call can only fail, and its failure is what puts
`Post "<endpoint>"` into the error. This applies to every caller (lottery,
staking, postage); for all of them the call could only fail.

### Part 2: a step cut by the phase is not a step failure

In `phaseSteps.run`, a step error is logged at debug level, not error
level, when the phase is the reason the step ended:

- `ctx.Err() != nil` (the phase context was cancelled), or
- the step was the last one (`until == p.end`) and the error wraps
  `context.DeadlineExceeded`.

The debug line is `<name> step ended with the phase`, with `round` and
`error`. Other step errors stay at error level, as today. This is shared
with the reveal, whose outcome line (`phase failed ... reveal of round N
not mined`) is not changed.

### Part 3: one outcome line per phase

`sendInPhase` decides the outcome after `phaseSteps.run` returns, and logs
it once. The reads it makes use `octx`, a context detached from the phase
(`context.WithoutCancel`), not persistent (`WithPersistentCalls(.., 0)`)
and bounded by `outcomeReadTimeout` (5 s, compiled in). The phase context
may already be cancelled, and a read with it would fail.

1. **The last scan.** When nothing was mined and something was listed, the
   scan of all listed hashes (`scanSent` after #866) runs with `octx`. Today
   it is skipped when `ctx.Err() != nil`, so a commit mined in the last
   block counts as not mined when the cancel came first. A mined one ends
   the transaction as mined, as the scan does today.
2. **Did the phase end?** Yes when the loop returned because it read a
   block at or above `end`, or when a block number read with `octx` is at
   or above `end`. Otherwise the node is stopping within the phase, or the
   read failed: no outcome line, and `result` returns what it returns today.
3. **The outcome**, when the phase ended and nothing was mined:

| Case | Message | Level | Fields |
|---|---|---|---|
| commit listed, none mined | `commit sent but not mined by the end of the commit phase` | warning | the not-mined fields below |
| claim listed, none mined | `claim sent but not mined by the end of the claim phase` | error | the same |
| commit never listed | `commit not sent in the commit phase` | error | `round`, `attempts`, and the last send error as the line's error |
| claim never listed | `claim not sent in the claim phase` | error | the same |
| #866: `errRoundLongRevert`, `errClaimedByOther`, `AlreadyCommitted()` | no line here | | #866 logs them |
| a definite outcome (`finish`: reverted, cancelled, not broadcast after listing) | no line here | | unchanged: the Agent's `phase failed` line |

A commit not mined is at warning level: the round is lost, but the stake is
not at risk, since #866 sends no reveal for it. A claim not mined loses the
round's reward, so it is at error level. A transaction never sent points at
the node's own setup or its endpoints, at error level.

**The not-mined fields.** Each is read once, when the line is logged. A
value that could not be read is logged as `unknown`.

| Field | Value | Source |
|---|---|---|
| `round` | the round | `sendInPhase` |
| `tx` | the newest listed hash | `phaseTx.txs` |
| `nonce` | its nonce | `StoredTransaction(tx)` |
| `tip` | its tip cap, in wei | `StoredTransaction(tx).GasTipCap` |
| `fee_cap` | its fee cap, in wei | `StoredTransaction(tx).GasFeeCap` |
| `base_fee` | the base fee of the phase's last block (`end - 1`), in wei | `HeaderByNumber(end - 1)` |
| `included_tip_p10` | the median over the latest 20 blocks of each block's 10th-percentile included tip, in wei, without #849's 10 % margin | `IncludedTip` (part 5) |
| `sent_at_phase_block` | the first broadcast's block mod the round length (152 blocks), so 0 to 37 for a commit and 76 to 151 for a claim | `phaseTx`, kept at `listSent` |
| `last_sent_at_phase_block` | the same for the newest | `phaseTx.sentBlock` |
| `replacements` | listed hashes minus one | `phaseTx.txs` |
| `status` | the newest's status: `pending`, `not_found`, `cancelled` or `unknown` | `TransactionStatus(tx)` with `octx` |
| `send_error` | only when the newest broadcast returned an error: that error | part 6 |
| `read_error` | only when the status read failed: that error | `TransactionStatus` |

`send_error` and `read_error` are the only fields that can name an
endpoint. They appear only when an endpoint is part of the failure: no
endpoint took the newest transaction, every endpoint rejected it, or no
endpoint answered the status read (#783). A commit that every endpoint took
and none mined shows no endpoint, and its `tip`, `fee_cap`, `base_fee` and
`included_tip_p10` show whether its price was the cause.

`attempts`, for a transaction never sent, counts the first-send attempts
of the phase. The line's error is the last attempt's error, which names the
endpoint when the failure was a send or a read.

`result` keeps its errors and adds a sentinel for the outcomes that this
part logged: a not-mined outcome wraps `errNotMinedInPhase` also when the
context was cancelled (today it wraps only `context.Canceled` then), and a
never-sent outcome wraps a new `errNotSentInPhase` together with
`transaction.ErrNotBroadcast`, so `endCommit` removes the key as today.

### Part 4: no second line in the Agent

The Agent's `phase failed` line is not logged for an outcome that part 3
logged, in the same way #866 treats `errRoundLongRevert`:

- `Agent.commit`: for an error wrapping `errNotMinedInPhase` or
  `errNotSentInPhase`, `ErrCommit` is counted and `errSkipCommit` returned.
  `handleCommit` then returns nil and does not record the round as played,
  as today for an error.
- `handleClaim`: for the same errors, `ErrClaim` is counted and nil
  returned, with no `claimed win`.

Counters are unchanged: `bee_storageincentives_commit_phase_errors` and
`bee_storageincentives_claim_phase_errors` count these outcomes as before.
No new metric.

### Part 5: `transaction.Service.IncludedTip`

```go
// IncludedTip returns the median over the latest historyTipBlocks blocks
// of each block's historyTipPercentile included tip, without the margin
// a send adds. It shares the per-block fee history read of the sends.
IncludedTip(ctx context.Context) (*big.Int, error)
```

It reads `t.history.get` and the median of `historyTips` without
`historyTipMarginPercent`. In a block where a send or a replacement has
read the fee history, it makes no RPC call; otherwise one
`eth_feeHistory` call, bounded by `historyTipTimeout`. It is called once
per not-mined outcome. The mock in `pkg/transaction/mock` gains it.

### Part 6: which broadcast returned an error

`phaseTx` keeps `sendErr`, the error of the newest broadcast, or nil:

- a replacement: `ReplaceTransaction` returned a hash and an error, so the
  replacement is listed and its send failed: `sendErr` is that error; a
  replacement that returned no error clears it;
- a rebroadcast of a lost transaction: the same with
  `RebroadcastTransaction`;
- the first send: `sendAndWait` joins the send error with the wait error
  (`errors.Join`). In its ambiguous path, for lottery requests only, it
  wraps the send error in a new `redistribution.SendError` with an `Err`
  field. `phaseTx` finds it with `errors.As` and stores `Err`, so the line
  shows the send error and not the joined text.

**Not changed:** what is sent and when; the reveal's outcome line; #866's
lines; the per-attempt error lines of a send that fails before its
broadcast (one per attempt, each a separate event); the failover backend's
own warnings. Endpoint names in error text are what the failover backend
returns today (part of the error, see open question 2).

### Tests (written before the change)

Each test marked **fails on main** must fail on `origin/main` (with #866
when it has merged) with a message, not a timeout. Each is mutation-checked:
undo the part it covers and the test must fail with a message. Tests
marked **guard** pin behaviour that must not change. The log is captured
with `log.WithSink` at full verbosity, so a debug line counts too.

The lottery harness of `phasetx_test.go` (real `redistribution` contract,
real transaction service, a monitor that never delivers a receipt) gets a
`CallContract` that returns `Post "http://endpoint.test": <ctx error>` when
its context has ended, and `no contract` otherwise, as a failover endpoint
does.

1. **Receipt wait cancelled with the phase after a successful send.**
   Commit sent at commit phase block 0 and accepted, never mined; the phase
   context cancelled one block after the reveal phase starts, as the Agent
   does. Subtest a: the cancel comes while the first send's receipt wait
   runs (the first step lasts to the phase end). Subtest b: the cancel comes
   after the loop read the end block. In both: exactly one line
   `commit sent but not mined by the end of the commit phase` at warning
   level, with `tip`, `fee_cap`, `base_fee` (the header of `end - 1`),
   `included_tip_p10`, `nonce`, `sent_at_phase_block`, `replacements` and
   `status` set; no `send_error`, no `read_error`; no line at any level
   contains `endpoint.test` or `Post`; no error-level line. **Fails on
   main.** Mutations: undo part 1 (a fails: the step line and the error
   carry `Post`); undo part 2 (a fails: an error-level step line); remove
   the line (both fail); always add `send_error` (both fail).
2. **The first send in the phase's last 2 blocks**, accepted, never mined,
   no cancel: its step ends at the phase end. One not-mined line, no
   error-level step line, no `Post`. **Fails on main.** Mutation: drop the
   `until == p.end` rule of part 2.
3. **Phase ended, cancel first.** The phase context cancelled at the end
   block, before the loop read it; the block number read with `octx` is at
   the end. One not-mined line, and the error wraps `errNotMinedInPhase`.
   **Fails on main** (`commit: context canceled`). Mutation: decide "phase
   ended" from the loop alone.
4. **Stopping within the phase.** Context cancelled at commit phase block
   10, head below the end: no outcome line; the error wraps
   `context.Canceled` as today. **Guard.** Mutation: log whenever
   `ctx.Err() != nil` (fails).
5. **Mined in the last block, cancel first.** One listed commit mined at
   the phase's last block, the phase context cancelled before the last
   scan: `commit` returns nil, no not-mined line. **Fails on main** (the
   scan is skipped and the commit counts as not mined). Mutation: keep the
   `ctx.Err() == nil` guard on the last scan.
6. **The send failed at every endpoint.** Every `SendTransaction` (first
   and replacements) returns `failover: all 2 endpoints failed, last was
   #2 http://endpoint.test: connection refused`; the transaction is stored
   and listed. One not-mined line with `send_error` naming
   `#2 http://endpoint.test`. **Fails on main.** Mutations: drop
   `send_error` (fails); store the joined error instead of
   `SendError.Err` (fails on the exact text).
7. **A later replacement accepted clears `send_error`.** The first send
   fails as in 6, the replacement is accepted: no `send_error`. **Fails on
   main.** Mutation: never clear `sendErr`.
8. **No endpoint answers the status read.** As 1b, with
   `TransactionStatus` failing at the outcome with an endpoint error:
   `status=unknown` and `read_error` naming the endpoint. **Fails on main.**
   Mutation: drop `read_error`.
9. **Never sent.** Every first send fails before its broadcast with an
   endpoint error: one error-level line `commit not sent in the commit
   phase` with `attempts` equal to the number of attempts and the last
   error, which names the endpoint; no `phase failed` line from
   `handleCommit`'s caller (the test calls `handleCommit` and checks it
   returns nil); the key removed; `ErrCommit` 1. **Fails on main.**
   Mutation: return the error from `commit` (fails: `handleCommit` returns
   it, so `phase failed` would follow).
10. **The claim.** Tests 1a and 9 for the claim: `claim sent but not mined
    by the end of the claim phase` at error level, and `claim not sent in
    the claim phase`; `handleClaim` returns nil, `ErrClaim` 1, no `claimed
    win`. **Fails on main.** Mutation: the claim case of part 4 removed.
11. **#866's outcomes are not logged twice.** A round-long revert at the
    commit's estimate, `AlreadyCommitted()` and `AlreadyClaimed()`: #866's
    line only, no line from part 3. **Guard** (passes once #866 has merged).
    Mutation: log "not sent" for any `ErrNotBroadcast` (fails).
12. **Definite outcomes unchanged.** A reverted commit and a cancelled
    commit: no line from part 3, the error as today. A commit mined in the
    phase: no line. **Guard.**
13. **`UnwrapABIError`.** With an ended context: no `CallContract` call,
    the error returned unchanged. With a live context and a revert answer:
    the revert reason added, as today. **Fails on main** for the first
    half. Mutation: remove the check.
14. **`phaseSteps.run` levels.** A step error with the context cancelled:
    debug. A step error in a step that is not the last, context live: error
    level, as today (**guard**). The reveal's last step cut by its phase
    end: debug. **Fails on main** for the first and third. Mutation: undo
    part 2.
15. **`IncludedTip`.** Fee history of 20 blocks with known 10th-percentile
    values: the median without the margin. In the same block as a send, no
    second `eth_feeHistory` call. A history error: an error, and the field
    logs `unknown`. **Fails on main** (the method does not exist).
    Mutations: add the margin (fails); bypass the cache (the call count
    fails).

## Protocol impact

None. The change is in what the node logs and in one read-only status,
header and fee-history read after a phase is lost. Nothing the node sends
to the chain or to other Swarm nodes changes, and nothing under
`pkg/p2p/`, `pkg/swarm/` or `pkg/config/` is touched, so
`.github/protocol-freeze.lock` is unaffected.

## Measurement

- **Unit:** tests 1 to 15, mutation-checked.
- **No bench run.** The change sends nothing new. Its behaviour is which
  lines are logged, a few reads after a lost phase, and the last scan on a
  detached context. All are deterministic and covered by the tests with a
  mocked chain. A private-chain run would need a held commit, which the
  reveal-owed spec's C1 scenario already runs; its log can be read for
  these lines when #866's bench run is repeated, at no extra cost, but
  this change does not depend on it.
- **Production, after the merge:** count lottery error lines that contain
  `Post "` against the rounds before, and check that each not-mined line
  has its price fields set. A not-mined line whose `send_error` and
  `read_error` are empty and whose `tip` is far below `included_tip_p10`
  is a pricing case; one with `send_error` is an endpoint case.

## Rollout and rollback

On by default; there is nothing to turn on. Rollback is the previous build.
Nothing stored changes. Log text changes: an alert that matches `phase
failed` with `phase=commit` or `phase=claim` must also match the four new
messages, and the debug step line replaces an error line, so an alert on
the error count of `commit failed, retrying at the next block` sees fewer.

## Upstream portability

Verified with `git show upstream/v2.8.3:<path>`:

- `pkg/transaction/transaction.go`: `UnwrapABIError` makes the same
  `eth_call` with the caller's context and appends its error the same way.
  `WaitForReceipt` returns `ctx.Err()` as wasp's does.
- `pkg/storageincentives/redistribution/redistribution.go`: `sendAndWait`
  defers `UnwrapABIError` and waits for the receipt with the phase context,
  so a stock node whose commit is not mined before the phase ends gets
  `commit: obfusHash ...: context canceled: Post "<endpoint>": context
  canceled`. That is reasoned from the code and matches the text wasp
  logged before #849; it was not reproduced on a stock node. Part 1 is a
  candidate for `affects-upstream`; the evidence that would justify the
  label is that line in a stock node's log for a commit that was later
  found pending or mined late. It is not labelled by this spec.

Parts 2 to 6 build on wasp's `phaseTx` and `phaseSteps` (#849), which
upstream does not have. Upstream would need its own outcome line in
`handleCommit` and `handleClaim`.

## Configuration

None. `outcomeReadTimeout` (5 s) is a compiled-in constant: raising it
lets the outcome reads wait longer for a slow endpoint and delays the line
by as much; lowering it below one endpoint's normal answer time logs
`unknown` more often. It bounds four reads once per lost phase, so it is
not worth a setting (rule 8).

## Open questions

1. #866's reveal-step line and this commit-phase line are two events (the
   phase ended; the reveal was found not owed), and both carry `tip`,
   `fee_cap` and `base_fee`. Keep both as they are, or drop the price
   fields from #866's line once this one exists? This spec keeps both,
   because after a restart within the commit phase only #866's line is
   logged.
2. The endpoint text in errors is the configured URL, which can carry an
   API key; #825 redacted it only in the API. This spec adds no new place
   that prints a URL, but `send_error` and `read_error` print the errors as
   the failover backend returns them. Redacting the failover backend's
   returned errors is a separate issue if wanted.

Generated with help of AI.
