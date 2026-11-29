# Keep the base-fee multiple of a transaction in its replacements

Issue: [#854](https://github.com/crtahlin/wasp/issues/854) (a lottery
transaction's replacement drops the fee cap to twice the base fee). Follow-up
from [#849](https://github.com/crtahlin/wasp/issues/849). Related:
[#793](https://github.com/crtahlin/wasp/issues/793) (the reveal's fee cap of
four times the base fee),
[#796](https://github.com/crtahlin/wasp/issues/796) /
[#846](https://github.com/crtahlin/wasp/issues/846) (the lottery fee-pricing
spec, `docs/experiments/lottery-fee-pricing/spec.md`),
[#819](https://github.com/crtahlin/wasp/issues/819) (the pending-transaction
watchdog), [#845](https://github.com/crtahlin/wasp/issues/845) /
[#866](https://github.com/crtahlin/wasp/pull/866) (the late cancellation,
`CancelLateLottery`), and
[#864](https://github.com/crtahlin/wasp/issues/864) (the watchdog's
replacement does not copy `CancelReason` or `TipFromHistory`).

## Problem

All statements in this section were verified by reading the code at
`origin/main` 2d5a451dc, unless marked otherwise.

A transaction can ask for a fee cap of at least a multiple of the latest
base fee plus the tip. The fee cap is the highest price per gas the sender
accepts; the price actually paid is the base fee plus the tip. A higher cap
only keeps the transaction includable while the base fee rises.

- `TxRequest.MinBaseFeeMultiple` (`pkg/transaction/transaction.go`) holds
  the multiple. `prepareTransaction` applies it through `raiseFeeCap` when
  `GasPrice` is nil: the fee cap becomes at least `multiple x base fee +
  tip`, read from the latest header.
- `lotteryPricing` (`pkg/storageincentives/redistribution/redistribution.go`)
  sets `MinBaseFeeMultiple = RevealBaseFeeMultiple` (4) on the commit, the
  reveal and the claim, together with `TipFromHistory` and `SelfReplacing`.
- `StoredTransaction` keeps `SelfReplacing` and `TipFromHistory`, but not
  the multiple. `storeMeta` has no field for it either.

There are two code paths that sign a replacement at the same nonce, and
neither applies the multiple:

1. **`ReplaceTransaction`** (`pkg/transaction/transaction.go`). The
   revealer (`pkg/storageincentives/revealer.go`) and the commit and claim
   loop (`phaseTx.step` in `pkg/storageincentives/phasetx.go`) call it when
   the newest transaction is 6 blocks old (`revealReplaceAfterBlocks`) or
   when `feeAtRisk` reports that its fee cap is below the base fee that 3
   full blocks can reach (`revealFeeHeadroomBlocks`, a factor of
   (9/8)^3 = 729/512). It takes the fee cap from the backend's
   `SuggestedFeeAndTip`, which is `2 x base fee + tip`
   (`baseFeeMultiplier = 2` in `pkg/transaction/wrapped/fee.go`). With
   `TipFromHistory`, `addToFeeCap` raises that cap by the amount the
   history raised the tip, so it is still twice the base fee plus the tip.
   The cap is then raised to at least the stored cap plus
   `ReplacementBumpPercent` (12 %, `bumped`).
2. **`replaceWithin`** (`pkg/transaction/watchdog.go`), called by the
   watchdog's `raiseFee` for an overdue transaction that an endpoint
   refused as underpriced, or whose fee cap is below the base fee. It prices
   the same way (suggestion, then the bumped stored values) and refuses a
   cap above `maxFeeRaise` (4) times the original's cap
   (`errFeeRaiseLimit`, after which the entry is blocked). `resendOverdue`
   never calls it for a `SelfReplacing` transaction, so today it never
   replaces a commit, reveal or claim. It does replace cancellations, which
   are not `SelfReplacing`.

So a lottery replacement has a fee cap of `max(2 x new base fee + tip,
1.12 x stored cap)`, not `4 x new base fee + tip`.

**Verified by running.** A scratch test (not committed) sent a request with
`MinBaseFeeMultiple: 4` through `transaction.NewService` with a mock backend:
at a base fee of 1,000 wei and a tip of 3 wei the first send had a fee cap
of 4,003 wei. With the base fee raised to 2,000 wei, `ReplaceTransaction`
signed a fee cap of 4,484 wei (the stored cap plus 12 %) and a tip of 4 wei.
Four times the new base fee plus the tip would be 8,004 wei.

**What it costs, by arithmetic from the constants (not measured).** The
base fee rises by at most 12.5 % per full block. A cap of 2 x the base fee
falls below the `feeAtRisk` threshold of 729/512 x the base fee after a rise
of 2 / (729/512), about 1.40 x, which is about 3 full blocks. A cap of 4 x
the base fee reaches it after a rise of about 2.81 x, about 9 full blocks.
So in a run of full blocks, a replacement priced at twice the base fee is
itself replaced again sooner, and each replacement raises the tip by at
least 12 %.

**Measured in #854 (reported there, not rerun for this spec).** In the
code-level replay of #849 (`docs/experiments/lottery-fee-pricing/replay`,
Gnosis blocks 48962330 to 49492390, full-block threshold p10), the reveal
of the replay's `main` build needs 0.038 replacements per reveal and paid a
highest tip of 11 wei. With the replacement's fee cap raised to four times
the base fee in a scratch build, the same replay gave 0.034 and 6 wei. No
miss count changed in either build: the branch build misses no commit,
reveal or claim either way, and the `main` build misses 5 reveals either
way.

So the measured cost is extra replacements and a slightly higher tip, not a
missed transaction.

### Where the issue needs a correction or an addition

- The issue names only `ReplaceTransaction`. The watchdog's `replaceWithin`
  builds replacements too and has the same gap. Today it does not matter for
  lottery transactions, because the watchdog never replaces a
  `SelfReplacing` one. It matters for the late cancellation of
  [#866](https://github.com/crtahlin/wasp/pull/866): `CancelLateLottery`
  signs a cancellation with a fee cap of at least 4 x the base fee plus the
  tip (`lateCancelBaseFeeMultiple`), and it is not `SelfReplacing`, so the
  watchdog raises its fee, and that raise drops to twice the base fee.
  (Read from the diff of the open pull request #866, not from `main`.)
- The replay's `main` build is not `main`'s code. It is the branch code with
  the history tip, and the commit and claim loop, switched off
  (`asMain` in the replay). Its reveal keeps `MinBaseFeeMultiple`, so once
  this change lands, that build's reveal replacements use four times the
  base fee too. The 0.038 figure is then only reproducible from a commit
  before this change.
- The rest of the issue matches the code: the first send's cap, the
  suggestion of twice the base fee, the 12 % bump, the missing stored field,
  and the quoted sentence of the lottery fee-pricing spec's Design part 1.

## Hypothesis

A replacement should keep the headroom its original asked for. If the
stored transaction keeps the multiple and every replacement path applies it
to the latest base fee, a lottery transaction in a run of full blocks needs
fewer fee-at-risk replacements, and pays a lower highest tip, with no
change in which transactions are mined in their phase.

The issue's scratch build supports this for the reveal (0.038 to 0.034
replacements per reveal, highest tip 11 to 6 wei, same misses). That build
was not committed, so the replay of the real change below is the evidence.

A negative result would be a replay in which any miss count rises, or in
which replacements per transaction rise for any transaction type.

Whether this prevents a missed transaction on a production node is not
known. The replay found none that it prevents, so this spec does not claim
one.

## Design

### Part 1: store the multiple with the transaction

Add `MinBaseFeeMultiple uint64` to `StoredTransaction`, next to
`TipFromHistory`, with the comment "TxRequest.MinBaseFeeMultiple, kept by
its replacements, so a replacement keeps the original's headroom". Add
`minBaseFeeMultiple uint64` to `storeMeta`, and write it in
`storeTransaction`.

`SendWithHook` stores `request.MinBaseFeeMultiple` as requested, also when
`GasPrice` is set. Whether the multiple applies is decided at each signing
by the same rule as `prepareTransaction` uses (part 2), so storing the
request's value keeps the two consistent.

The state store encodes `StoredTransaction` as JSON (`json.Marshal` and
`json.Unmarshal` in `pkg/statestore/leveldb/leveldb.go`, read for this
spec). A transaction stored by an older build has no such key and decodes
with the multiple 0, which is today's behaviour. An older build reading a
transaction stored by this one ignores the unknown key. This is the same
pattern `SelfReplacing` (#819) and `TipFromHistory` (#796) used.

A missing field is not inferred from the description or the recipient.
`IsLotteryTransaction` does that for another purpose, but guessing the
multiple would make an old build's transaction priced by a rule it was not
sent with. The cost of not inferring is bounded: a lottery transaction in
flight across an upgrade keeps today's replacement pricing for the rest of
its phase.

### Part 2: `ReplaceTransaction` applies it

After the tip and the bumped stored values are settled, and before the
final `bigMax(gasFeeCap, gasTipCap)`:

```go
if gasPrice == nil && stored.MinBaseFeeMultiple > 0 {
	gasFeeCap = t.raiseFeeCap(ctx, gasFeeCap, gasTipCap, stored.MinBaseFeeMultiple)
}
```

and pass `minBaseFeeMultiple: stored.MinBaseFeeMultiple` in its `storeMeta`,
so a replacement of a replacement keeps it.

- `raiseFeeCap` adds the **final** tip, the one that is signed, so the cap
  stays the multiple of the base fee plus the tip actually offered.
- `raiseFeeCap` only raises (`bigMax`). The 12 % bump of both the cap and
  the tip, which go-ethereum's pool requires of a replacement (at least
  10 %), is unchanged.
- `raiseFeeCap` reads the latest header. When that fails, it returns the
  cap unchanged, so the replacement is priced as today and still sent.
- `gasPrice` is the context's fixed gas price (`sctx.GetGasPrice`). With a
  fixed price the multiple is not applied, as in `prepareTransaction`.

This adds one `HeaderByNumber` call per replacement of a transaction with a
multiple; `SuggestedFeeAndTip` already reads the header once.
`prepareTransaction` pays the same second read on the first send today.

### Part 3: the watchdog's `replaceWithin` applies it, within its limit

The watchdog path is covered by this spec, because it is the same defect in
the second place that builds replacements. In `replaceWithin`, after the
existing check against `limit`:

```go
if stored.MinBaseFeeMultiple > 0 {
	gasFeeCap = bigMin(t.raiseFeeCap(ctx, gasFeeCap, gasTipCap, stored.MinBaseFeeMultiple), limit)
}
```

and pass `minBaseFeeMultiple: stored.MinBaseFeeMultiple` in its `storeMeta`.
`bigMin` is a new helper next to `bigMax`.

The limit check stays where it is, on the cap without the multiple: the
entry is blocked with `fee raise limit reached` exactly when it is blocked
today. The multiple then raises the cap, but never above `limit`. Without
that clamp, applying the multiple would block an entry earlier than today:
the floor of 4 x the new base fee passes 4 x the original cap once the base
fee has risen about 4 x, while today's 2 x passes it only after about 8 x.
The multiple adds headroom; it must not move the point at which the
watchdog gives up.

`replaceWithin` asks for no fixed gas price (it passes nil to
`SuggestedFeeAndTip`), so there is no gas-price condition here.

Coordination with [#864](https://github.com/crtahlin/wasp/issues/864): that
issue copies `CancelReason` and `TipFromHistory` into the same `storeMeta`
literal in `replaceWithin`. This spec adds only `minBaseFeeMultiple` there,
and does not copy `CancelReason` or `TipFromHistory`, nor price the
watchdog's replacement from the history. The two changes touch adjacent
lines of one struct literal; whichever merges second resolves that. Neither
test list depends on the other.

### Part 4: cancellations

- `CancelForReveal` and `CancelTransaction` (the API's cancellation) store
  no multiple, as today. They are not lottery transactions and no request
  asks for headroom on them.
- `CancelLateLottery` ([#866](https://github.com/crtahlin/wasp/pull/866))
  signs with `lateCancelBaseFeeMultiple` through `cancelAtNonce`. Its
  `storeMeta` must carry `minBaseFeeMultiple: baseFeeMultiple`, so that the
  watchdog's fee raise keeps it (part 3). Whichever of #866 and this change
  merges second adds that line and test 13.

### Part 5: the replay

Update the comment of `docs/experiments/lottery-fee-pricing/replay/main.go`
that describes the `main` build: from this change on, that build's
replacements keep the stored multiple, so its reveal replacements are
priced at four times the base fee, unlike `main` before this change. The
harness code does not change.

### What stays the same

- The fee paid: still the base fee plus the tip.
- The tip, in both paths, and the history tip.
- When the revealer, the commit and claim loop and the watchdog decide to
  replace, and `maxFeeRaise`.
- The watchdog never replaces a `SelfReplacing` transaction
  (`resendOverdue`).
- Every transaction without a multiple: postage, staking, chequebook, swap,
  and the cancellations above.

### Tests (written before the change)

Tests 1 to 9 are in `pkg/transaction`, in the style of
`TestSendMinBaseFeeMultiple` (`basefee_multiple_test.go`): a
`backendmock` whose suggestion is `2 x base fee + tip` and whose header
returns a base fee the test changes, and a signer mock that records the
signed transaction. Tests 10 to 12 use the watchdog harness of
`sendeverywhere_test.go` (`newRefusing`, `h.chain.SetBaseFee`,
`h.clock.advanceBlocks`, `h.check`).

**Fails on main** means it fails on `origin/main` with a message (or does
not compile, where it reads the new field). **Guard** means it passes on
`main` and pins behaviour that must not change. Each test names the mutation
that must make it fail.

1. **Base fee rose between send and replacement.** Multiple 4, base fee
   1,000 wei, tip 3 wei: the first send's cap is 4,003. Base fee 2,000:
   `ReplaceTransaction` signs a cap of 8,004 (4 x 2,000 plus the bumped tip
   of 4) and a tip of 4. **Fails on main** (4,484, as the scratch test
   showed). Mutation: remove the `raiseFeeCap` call in
   `ReplaceTransaction`.
2. **The floor uses the signed tip.** As 1, with `TipFromHistory` and a fee
   history that raises the replacement's tip to 1,000 wei: the cap is at
   least 4 x 2,000 plus 1,000. **Fails on main.** Mutation: pass the
   suggested tip instead of the final tip to `raiseFeeCap`.
3. **Base fee unchanged or fallen.** As 1, with the base fee at 1,000 and
   then at 500 at the replacement: the cap is the stored cap plus 12 %
   (4,484), and the cap and the tip are each at least 10 % above the
   stored ones. **Guard.** Mutation: set the cap to the floor instead of
   raising it to the floor (the cap would be 4,004 and 2,004).
4. **A replacement of a replacement keeps the multiple.** As 1, then the
   base fee 4,000 and a second `ReplaceTransaction` of the first
   replacement: the cap is at least 16,005, and both stored replacements
   have `MinBaseFeeMultiple` 4. **Fails on main.** Mutation: leave
   `minBaseFeeMultiple` out of `ReplaceTransaction`'s `storeMeta`.
5. **A stored transaction from an older build.** Write a stored
   transaction and its pending entry directly to the state store as JSON
   without a `MinBaseFeeMultiple` key, at a base fee of 1,000 with a cap of
   4,003 and the description `reveal transaction`; raise the base fee to
   2,000: `ReplaceTransaction` signs a cap of 4,484, as today. **Guard.**
   Mutations: default a missing multiple to `RevealBaseFeeMultiple`; infer
   it from the description or from `IsLotteryTransaction`.
6. **No multiple.** A request without `MinBaseFeeMultiple`, base fee
   doubled: the replacement's cap is `max(2 x base fee + tip, stored cap
   plus 12 %)`, as today. **Guard.** Mutation: apply
   `RevealBaseFeeMultiple` to every replacement.
7. **Fixed gas price.** As 1, with `sctx.SetGasPrice` on the replacement's
   context: the multiple is not applied. **Guard.** Mutation: drop the
   `gasPrice == nil` condition.
8. **Base fee unreadable at the replacement.** As 1, with the header read
   failing once the replacement starts: the replacement is signed with
   today's cap and sent, and no error is returned. **Guard.** Mutation:
   return an error from the replacement when the header read fails.
9. **The multiple is stored at the first send.** `SendWithHook` with
   multiple 4: `StoredTransaction` returns `MinBaseFeeMultiple` 4; without
   one, 0. **Fails on main** (does not compile). Mutation: leave it out of
   `SendWithHook`'s `storeMeta`.
10. **Watchdog, base fee rose.** A request with multiple 4 and not
    `SelfReplacing`, sent at base fee B; the base fee then set above its
    cap, and the entry overdue: the watchdog's replacement has a cap of at
    least `4 x new base fee + tip`, and at most `maxFeeRaise` times the
    original cap. **Fails on main.** Mutation: remove the `raiseFeeCap`
    call in `replaceWithin`.
11. **Watchdog, the multiple never brings the limit closer.** As 10, with
    the new base fee chosen so that `4 x base fee + tip` is above the limit
    while the cap without the multiple is below it: the replacement is sent
    with a cap equal to the limit, and the entry is not blocked. A second
    case, where the cap without the multiple is already above the limit:
    blocked with `fee raise limit reached`, as today. **Fails on main**
    (the first case's cap is below the limit). Mutation: drop the `bigMin`
    clamp (the first case is then blocked).
12. **Watchdog keeps the multiple.** As 10: the replacement's stored
    `MinBaseFeeMultiple` is 4. **Fails on main** (does not compile).
    Mutation: leave it out of `replaceWithin`'s `storeMeta`.
13. **Late cancellation keeps its multiple (with #866).** A late
    cancellation of a pending commit, overdue, with the base fee above its
    cap: the watchdog's replacement has a cap of at least `4 x new base fee
    + tip` (within the limit), and `MinBaseFeeMultiple` 4 stored on both.
    Added by whichever of #866 and this change merges second. Mutation:
    `cancelAtNonce` stores multiple 0.

Existing guards that must stay green: `TestSendMinBaseFeeMultiple` (the
first send), `TestNoFeeRaiseWithoutAFeeReason` (the watchdog never raises
the fee of a reveal), `TestReplacementBelowTheBaseFeeAndTheRaiseLimit` (the
raise limit), `TestTipFromHistoryAtReplacement` and
`TestRecentTipAtReplacement` (the replacement's tip).

## Protocol impact

None. The change sets the fee cap of the node's own replacement
transactions. Nothing it sends to other nodes changes, and nothing under
`pkg/p2p/`, `pkg/swarm/` or `pkg/config/` is touched, so
`.github/protocol-freeze.lock` is unaffected. The contract sees the same
calls.

## Measurement

- **Unit:** tests 1 to 12 (and 13 with #866), each mutation-checked: apply
  the named mutation and confirm the test fails with a message, not a hang.
- **Code-level replay, before the merge.** Run
  `docs/experiments/lottery-fee-pricing/replay` with the same fee history
  as #854 (Gnosis blocks 48962330 to 49492390) and the same flags, once at
  the commit this change branches from and once at the change, both builds
  (`branch` and `main`) each time. Record both "fee, highest tip and
  replacements per lottery transaction" tables in the pull request.

  Pass, all of:

  1. No miss count rises in any row of either build (today: 0 for the
     branch build, 5 reveals for the `main` build).
  2. Replacements per transaction do not rise in any row.
  3. The `main` build's reveal row at the change shows about 0.034
     replacements per reveal and a highest tip of about 6 wei, as #854's
     scratch build did. A difference is explained before the merge, since
     the scratch build was not committed and may not be identical to this
     design.
  4. "Code and chain disagree" stays 0.

  Expected, not a pass condition: fewer replacements in the branch build's
  commit, reveal and claim rows, since they replace on `feeAtRisk` too.
- **No bench run.** The change only raises the fee cap of a replacement.
  Whether a cap keeps a transaction includable depends on the cap and the
  base fee, which the replay's inclusion model computes from recorded
  blocks through the node's own transaction service and phase loop. A
  private-chain run would measure the same comparison with fewer rounds.
  The pool's replacement rule (a 10 % raise of both cap and tip) is not
  touched, since the cap only rises and the tip is unchanged; tests 3 and
  11 pin that. If the replay shows an unexplained difference, that is the
  reason to run the private chain of the lottery fee-pricing spec.
- **Production, after the merge.** The Info lines `reveal: replacing a
  pending reveal with raised fees` and `commit: replacing a pending
  transaction with raised fees` (and claim) per selected round, against
  the rounds before. This is a rate of rare events; it is reported, not
  used as a pass condition.

## Rollout and rollback

On by default; there is nothing to turn on. Rollback is the previous build.
The stored transaction gets one new JSON field, which an older build ignores
and this build reads as 0 when missing (today's behaviour), so a node can
move between builds at any time. A transaction in flight across an upgrade
keeps today's replacement pricing; one in flight across a downgrade loses
the multiple at its next replacement, which is also today's behaviour.

A higher fee cap needs a higher balance at the pool: gas times the cap. This
is the same requirement as the first send at four times the base fee, at a
base fee that has since risen. By arithmetic, at the highest base fee the
lottery fee-pricing spec lists (26.6 M wei) and 800,000 gas, a cap of four
times the base fee needs about 0.000085 xDAI of balance, against about
0.000043 xDAI at twice. A node that cannot hold that much would have the
replacement refused for insufficient funds, where today's lower cap would
have been accepted. No such case is expected in practice; this is reasoned,
not measured.

`docs/DIFFERENCES.md`: the row "How storage-lottery commits, reveals and
claims are priced" says "All three are signed with a fee cap of at least
four times the latest base fee plus the tip". The implementing pull request
adds that their replacements are too.

## Upstream portability

Verified with `git show upstream/v2.8.3:pkg/transaction/transaction.go`
and `git grep` at `upstream/v2.8.3`: there is no `MinBaseFeeMultiple`, no
`ReplaceTransaction` and no watchdog. `ResendTransaction` re-signs the
stored transaction from a fresh suggestion and refuses to send it unless the
hash is unchanged, and `CancelTransaction` is a self-transfer; both are
reached only from the HTTP API (`pkg/api/transaction.go`). Upstream's
`Commit`, `Reveal` and `Claim` send once and wait for the receipt. So
upstream has no lottery replacement at all, and this defect is wasp's, not
upstream's. It is not labelled `affects-upstream`.

If upstream adopted the replacement loop and the fee-cap multiple, it would
need this change with them: one stored field and the same floor in its
replacement path.

## Configuration

None. The multiple is the one the original request asked for
(`RevealBaseFeeMultiple`, 4, for lottery transactions;
`lateCancelBaseFeeMultiple`, 4, for the late cancellation of #866), and
`maxFeeRaise` is unchanged. No new constant and no new setting (rule 8).

What it costs other nodes: nothing. The fee paid is unchanged, and a
replacement priced this way is sent no more often than today.

## Open questions

- Should `CancelForReveal` also ask for a multiple? It protects a reveal,
  so its headroom may matter as much as the late cancellation's. It is not
  part of #854 and would need its own issue with evidence.
- Should the watchdog's replacement also price from the fee history when
  `TipFromHistory` is stored? #864 copies the flag but does not ask for
  that. Today it would affect no lottery transaction, since the watchdog
  does not replace them.

Generated with help of AI.
