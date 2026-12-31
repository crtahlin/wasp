# A base-fee floor for every transaction, and a watchdog that follows the base fee

Issue: [#936](https://github.com/crtahlin/wasp/issues/936) (p1, `stake-risk`).
Builds on: [#793](https://github.com/crtahlin/wasp/issues/793) (the fee cap of
four times the base fee, `docs/experiments/reveal-fee-raise-within-phase/spec.md`),
[#796](https://github.com/crtahlin/wasp/issues/796) /
[#846](https://github.com/crtahlin/wasp/issues/846) (the history tip,
`docs/experiments/lottery-fee-pricing/spec.md`),
[#854](https://github.com/crtahlin/wasp/issues/854) (the stored multiple,
`docs/experiments/replacement-fee-cap/spec.md`),
[#819](https://github.com/crtahlin/wasp/issues/819) /
[#825](https://github.com/crtahlin/wasp/pull/825) (the pending-transaction
watchdog, `docs/experiments/send-everywhere/spec.md` part 6),
[#1060](https://github.com/crtahlin/wasp/issues/1060) (`MinTipCap`), and
[#864](https://github.com/crtahlin/wasp/issues/864) (the watchdog's
replacement drops `CancelReason`).

Terms used below:

- The **fee cap** (`GasFeeCap`, `maxFeePerGas`) is the highest price per gas
  the sender accepts. The **tip** (`GasTipCap`) is the part above the base
  fee that goes to the block producer. A transaction pays the base fee plus
  the tip, never more than the fee cap. A block cannot include a transaction
  whose fee cap is below that block's base fee.
- The **multiple** is `MinBaseFeeMultiple`: the fee cap is raised to at least
  multiple x latest base fee + tip (`raiseFeeCap`).
- The **history tip** is the tip read from what recent blocks included
  (`TipFromHistory`, `pkg/transaction/historytip.go`).
- A **lottery transaction** is a commit, reveal or claim. These are priced by
  `lotteryPricing` and are `SelfReplacing`: the storage incentives agent
  replaces them itself.
- The **floor** is multiple x base fee + tip at a given base fee.
- The **minimum fee cap** and the **maximum fee cap** are the two new
  settings of Part 5, `transaction-min-fee-cap` and
  `transaction-max-fee-cap`, in wei. Each is 0, meaning off, by default.

## Problem

### What was observed (reported in the issue, not rerun for this spec)

Four transactions on Gnosis mainnet waited unmined while the base fee rose
above their fee cap:

| Transaction | Fee cap | Tip | Base fee while it waited | Time until mined |
|---|---|---|---|---|
| stake deposit | 63 wei | 1 wei | up to 278 wei | about 20 minutes |
| stake deposit | 383 wei | 1 wei | up to 16,734 wei | about 12 minutes |
| native token withdrawal (0.1.6-rc.3) | 717 wei | 1 wei | up to 1,220 wei | about 15 minutes |
| token transfer signed outside the node | 161 wei | not stated | 208 wei | until replaced by hand |

Each was mined only after the base fee fell below its fee cap, or, for the
last one, after a manual replacement. For the stake deposits the node log
showed only `pending transaction not mined; sending it to every endpoint
again`, and no replacement. While a transaction waits, no later transaction
of the node can be mined, because a later nonce cannot be mined before an
earlier one. That includes lottery commits: a node selected in such a window
misses its round.

The last row was not signed by wasp, so it shows only how often such rises
happen, not wasp's behaviour.

### Premises checked against the code

All statements here were verified by reading the code at `origin/main`
fff4c8e5b (upstream base Bee v2.8.5), unless marked otherwise. The issue cites
acefa4151; the Bee v2.8.5 sync and `MinTipCap` (#1060) landed since.

1. **Only lottery transactions get the multiple and the history tip. Holds.**
   `lotteryPricing` sets `TipFromHistory`, `MinBaseFeeMultiple =
   RevealBaseFeeMultiple` (4), `SelfReplacing` and `MinTipCap`
   (`pkg/storageincentives/redistribution/redistribution.go:233-239`,
   constant at `:30`). No other caller in `pkg/` or `cmd/` sets any of them
   (searched for the four field names outside `pkg/transaction`).
2. **Every other transaction is priced at about twice the base fee plus the
   endpoint's tip. Holds, with one addition.** `prepareTransaction` calls
   `SuggestedFeeAndTip` when neither `FeePriority` nor `TipFromHistory` is
   set (`pkg/transaction/transaction.go:958`), which returns 2 x base fee +
   suggested tip (`pkg/transaction/wrapped/fee.go:18`, `:80-82`). The
   addition, from the Bee v2.8.4 and v2.8.5 sync: a caller can now send a
   `Fee-Priority` header, and then `SuggestFeeHistory` prices the tip from
   `eth_feeHistory`, but the fee cap is still twice the base fee plus that tip
   (`pkg/transaction/transaction.go:950-952`, `pkg/transaction/wrapped/fee.go:119-120`).
   Without the header, which is the default, the old path applies. A cap of
   2 x the base fee is passed after ln 2 / ln 1.125, about 5.9, full blocks
   (derived from the 12.5 % per block limit, not measured).
3. **The affected callers. Holds.** Each builds its own `TxRequest` without
   the multiple or the history tip: stake deposit and its approval
   (`pkg/storageincentives/staking/contract.go:324`, `:351`), chequebook
   deployment (`pkg/settlement/swap/chequebook/factory.go:72`; it sets no
   `FeePriority` either), cheque cashout
   (`pkg/settlement/swap/chequebook/cashout.go:141`), chequebook withdrawal
   (`pkg/settlement/swap/chequebook/chequebook.go:502`), token transfer
   (`pkg/settlement/swap/erc20/erc20.go:86`), native token withdrawal
   (`pkg/api/wallet.go:140`), postage approval and batch transactions
   (`pkg/postage/postagecontract/contract.go:169`, `:201`).
4. **The watchdog returns on "accepted" before it looks at the fee. Holds.**
   In `resendOverdue`, `case accepted, nonceUsed: return` comes before
   `case feeTooLow || belowBaseFee`
   (`pkg/transaction/watchdog.go:288-301`); `belowBaseFee` is computed at
   `:280`. An endpoint that holds the transaction in its pool answers
   "already known", which counts as accepted (`AnswerAccepted`), so a
   transaction priced out by the base fee is sent again and never replaced.
5. **The raise limit is four times the original's fee cap. Holds.**
   `raiseFee` sets `limit = maxFeeRaise x original fee cap`
   (`pkg/transaction/watchdog.go:327`, `maxFeeRaise = 4` at `:30`), and
   `replaceWithin` returns `errFeeRaiseLimit` above it (`:362-365`), after
   which the entry is marked blocked (`:330-332`).
6. **The watchdog's replacement ignores the multiple and the history tip.
   Holds; the issue does not name this.** `replaceWithin` prices from
   `SuggestedFeeAndTip` and the stored values plus 12 %
   (`pkg/transaction/watchdog.go:354-361`), and stores only `boost`,
   `description`, `replaces` and `selfReplacing` (`:380-385`). So even a
   stored `MinBaseFeeMultiple` or `TipFromHistory` would be dropped by a
   watchdog replacement. `ReplaceTransaction` does apply both
   (`pkg/transaction/transaction.go:1151-1165`). The replacement-fee-cap spec
   left the watchdog out deliberately, with its reasons ("Not covered: the
   watchdog", `docs/experiments/replacement-fee-cap/spec.md:227`); the
   design below answers both of them.

### What the proposed floor alone would have done (derived, not measured)

Assume each node-signed fee cap above was 2 x base fee + tip at signing
(premise 2), so the base fee at signing was about (cap - tip) / 2. With a
multiple of 4:

| Transaction | Base fee at signing | Floor (4 x base + tip) | Highest base fee seen | Includable throughout? |
|---|---|---|---|---|
| stake deposit 1 | about 31 wei | about 125 wei | 278 wei | no |
| stake deposit 2 | about 191 wei | about 765 wei | 16,734 wei | no |
| withdrawal | about 358 wei | about 1,433 wei | 1,220 wei | yes |

So the floor on the first send covers one of the three node-signed cases. The
other two need the watchdog to replace the transaction at the base fee of the
moment (Parts 2 and 3 of the design), or an absolute minimum fee cap
(`transaction-min-fee-cap`, Part 5). The watchdog replaces an entry 12 to 18 blocks after it was
signed (`overdueBlocks` 12, `checkBlocks` 6), 60 to 90 seconds on Gnosis.

## Hypothesis

A node-signed transaction is held up by the base fee only because its fee cap
is close to the base fee at signing and nothing raises it later. If every
transaction gets the floor and the history tip at signing, and the watchdog
replaces an overdue transaction whose fee cap is below the current base fee
at the floor for that base fee, whatever an endpoint answered and however far
the base fee rose, then a non-lottery transaction waits at most about one
watchdog interval after it becomes overdue, and the transactions behind it
are no longer held for the length of a base-fee rise.

What the higher fee cap costs: nothing in fee paid, which stays base fee plus
tip. The history tip raises the tip from the endpoint's 1 wei to what recent
blocks included; on Gnosis the lottery-fee-pricing spec reports included tips
of millions of wei, about 0.001 gwei, so a 300,000 gas transaction pays about
3 x 10^11 wei more (arithmetic, not measured). The node must also hold a
balance of gas limit x fee cap + value for the endpoint to accept the
transaction, so a higher cap raises that requirement.

A negative result would be any of: a non-lottery transaction on the branch
still waits through a base-fee rise for longer than the watchdog's interval
after it is overdue; the watchdog replaces a lottery transaction; the
watchdog replaces one transaction more often than once per check while the
base fee is above its cap; or the fee paid rises by more than the tip
difference.

## Design

All changes are in `pkg/transaction`. No caller outside it changes.

### Part 1: the floor and the history tip on every send

A new constant in `pkg/transaction/transaction.go`:

```go
// DefaultBaseFeeMultiple is the multiple every transaction gets when its
// request sets none and gives no gas price (#936). It equals the
// lottery's RevealBaseFeeMultiple (#793).
const DefaultBaseFeeMultiple = 4
```

`SendWithHook` works on a copy of the request (callers reuse theirs, for
example across retries) and, before `prepareTransaction`:

- when `GasPrice` is nil and `MinBaseFeeMultiple` is 0, sets
  `MinBaseFeeMultiple = DefaultBaseFeeMultiple`;
- when `GasPrice` is nil and `FeePriority` is 0, sets `TipFromHistory = true`.

The values are stored with the transaction as they are today
(`storeMeta.minBaseFeeMultiple`, `storeMeta.tipFromHistory`), so a
`ReplaceTransaction` of such a transaction keeps them (#854).

How each kind of request is priced afterwards:

| Request | Tip | Fee cap |
|---|---|---|
| lottery (`lotteryPricing`) | unchanged: history tip, `MinTipCap` | unchanged: 4 x base + tip |
| default (no `Gas-Price`, no `Fee-Priority`) | history tip, at least the suggestion | at least 4 x base + tip |
| `Fee-Priority` header | the fee priority's tip, unchanged | at least 4 x base + tip |
| `Gas-Price` header, or any caller-given `GasPrice` | unchanged | unchanged: the given price |

A caller-given gas price is honoured as today: `prepareTransaction` applies
neither the multiple nor the history tip when `GasPrice` is set
(`pkg/transaction/transaction.go:955`, `:963`, `:967`), and Part 1 leaves both
at their request values in that case, so the stored multiple is 0 and the
watchdog prices its replacement as today (Part 2). The minimum and maximum fee
caps of Part 5 do not apply to it either.

A fee priority keeps its own tip: the operator chose a tier, and the history
tip would override that choice. The floor still applies to the fee cap,
because it does not change what is paid.

When the base fee cannot be read, `raiseFeeCap` keeps the suggested cap
(`pkg/transaction/transaction.go:1000-1005`); when the fee history cannot be
read, `raiseTipFromHistory` keeps the suggested tip
(`pkg/transaction/historytip.go:130-133`). Both reads already exist for
lottery transactions. The history read is cached per block and bounded by
`historyTipTimeout` (5 s), so an endpoint that does not answer
`eth_feeHistory` can delay one send per block by up to 5 s.

Cancellations (`CancelTransaction`, `CancelForReveal`, `CancelLateLottery`)
and the reset transfer of `transaction-reset-nonce-floor` do not go through
`SendWithHook` and keep their own pricing. They are covered by their own specs
and by #864.

### Part 2: the watchdog replaces a transaction priced out by the base fee, even when accepted

`resendOverdue` acts on the answers in this order (today's order in
parentheses):

1. any `NonceUsed`: nothing (2nd);
2. fee cap below the current base fee, and not `SelfReplacing`: replace,
   reason `below_base_fee` (was 3rd, and never reached when an endpoint
   answered accepted);
3. any `Accepted`: nothing more, with the log line of Part 4 (1st);
4. any `FeeTooLow`, and not `SelfReplacing`: replace, reason `fee_too_low`
   (3rd);
5. any `Definite` and none accepted: blocked (4th);
6. anything else: try again at the next check.

A `SelfReplacing` transaction is still never replaced by the watchdog, in any
branch, so commits, reveals and claims keep their own replacement in the
storage incentives agent. Their bytes are still sent again, as today.

`NonceUsed` moves before the fee check because a transaction whose nonce is
used cannot be replaced usefully; today it shares the first branch with
`Accepted`.

`replaceWithin` prices the replacement as `ReplaceTransaction` does, from the
stored record:

- the tip is the larger of the suggestion and the stored tip plus 12 %; with
  `stored.TipFromHistory`, raised further by the history tip and the recent
  tip (`raiseTipFromHistory(..., true)`);
- the fee cap is the larger of the suggestion, raised by the same amount as
  the tip, and the stored cap plus 12 %; with `stored.MinBaseFeeMultiple`
  above 0, raised to at least the floor at the current base fee with the
  signed tip (`raiseFeeCap`);
- it stores `tipFromHistory`, `minBaseFeeMultiple` and `cancelReason` from
  the stored record, so a replacement of a replacement keeps them.

Copying `cancelReason` is #864's main point. Part 2 makes a watchdog
replacement of a reveal-protecting cancellation reachable in a new case (an
endpoint holds it while the base fee rises above its cap), and without the
copy a mined replacement would be reported as a plain cancellation
(`ErrTransactionCancelled`) instead of `ErrCancelledForReveal`, because the
outcome is read from the mined transaction's `CancelReason`
(`pkg/transaction/pending.go`). So this change copies it, with #864's test.
This would settle the `CancelReason` and `TipFromHistory` parts of #864.

The pricing is moved into one helper used by both functions, so the two
cannot drift apart again. `ReplaceTransaction` also reads the context's gas
price (`sctx.GetGasPrice`); the watchdog has none and passes nil, as today.

A transaction stored without a multiple (signed by an older build, a
cancellation, or one with a caller-given gas price) is priced by the watchdog
exactly as today. A missing field is not inferred, as in the
replacement-fee-cap spec.

### Part 3: the raise limit follows the current base fee

Today: `limit = maxFeeRaise x original fee cap`.

New: `limit = max(maxFeeRaise x original fee cap, P)`, where `P` is the fee
cap the replacement would have from the current base fee alone, before the
12 % bump of the stored values: the suggestion (2 x base + tip), raised to the
floor when the stored multiple is above 0.

What this keeps and what it changes:

- **A `below_base_fee` replacement is never blocked by the limit.** It is
  made only when the stored cap is below the base fee B, so the stored cap
  plus 12 % is below 1.12 B, which is below P (at least 2 B + tip). The
  replacement's cap is then P, which is within the limit. This answers the
  first objection in "Not covered: the watchdog" of the replacement-fee-cap
  spec: the floor is no longer clamped to four times the original's cap.
- **The limit still stops a run of `fee_too_low` raises** at a base fee that
  does not rise: there the 12 % bump is what grows, P stays, and the limit
  binds at four times the original's cap as today. This keeps the safeguard
  against an endpoint that refuses every price, for example because another
  transaction at the same nonce outbids each replacement.
- The second objection of that spec still applies to `fee_too_low` raises: a
  transaction stored with a multiple has a higher cap, so its 12 % steps reach
  four times the original's cap in fewer raises when the base fee is far below
  the cap. That costs at most a blocked entry sooner, in a case where the
  endpoint refuses a cap that is already several times the base fee; it is
  recorded here as accepted, and the measurement watches for it.
- A cancellation, which stores no multiple, also stops being blocked by a
  large rise: its P is 2 x base + tip, so the limit follows the base fee for
  it too, without raising its cap above today's pricing.

This rule applies when no maximum fee cap is set (the default). With a
maximum set, Part 5 replaces the "blocked" outcome for a transaction priced
out by the base fee with waiting.

### Part 4: logging

- The existing overdue line (`pkg/transaction/watchdog.go:283`) gains
  `gas_fee_cap`, `gas_tip_cap` and `base_fee`, so a transaction priced out
  is visible in the log whatever the endpoints answered. That covers the case
  the issue names: an overdue entry left as it is because an endpoint
  accepted it.
- The replacement line (`:338`) gains `old_fee_cap`, `new_fee_cap`,
  `new_tip_cap` and `base_fee` next to the existing `tx`, `replacement`,
  `nonce` and `reason`.
- No new metric. The issue's comment asks for a metric per replacement and a
  signal for a transaction pending longer than N blocks. Both exist:
  `Replacements{reason}` counts every watchdog replacement by reason
  (`pkg/transaction/metrics.go:18-19`), `OldestPendingAge` gives the age of
  the oldest pending transaction (`:13-15`), and `GET /transactions` reports
  state `overdue` for an entry older than `overdueBlocks`
  (`pkg/transaction/watchdog.go:442-443`).

### Part 5: an absolute minimum and an absolute maximum fee cap

Two settings, in wei, as `uint64`, like the existing fee setting
`minimum-gas-tip-cap` (`cmd/bee/cmd/cmd.go:153`, `:564`). Each defaults to 0,
which means off and is today's behaviour (rule 8: the current value is the
default). They reach `pkg/transaction` as one `transaction.Option`
(`WithFeeCapBounds(min, max)`), in the way `WithBlockTime` does.

| Setting | Default | Operator's Gnosis nodes |
|---|---|---|
| `transaction-min-fee-cap` | 0 (off) | 100,000,000 wei (0.1 gwei) |
| `transaction-max-fee-cap` | 0 (no absolute bound) | 2,000,000,000 wei (2 gwei) |

The node refuses to start when both are above 0 and the minimum is above the
maximum, with an error naming both settings.

#### The minimum fee cap

Applied at every signing that applies the floor: in `prepareTransaction` when
`GasPrice` is nil, and in the shared replacement-pricing helper of Part 2
(used by `ReplaceTransaction` and the watchdog). The fee cap becomes at least
the minimum. It applies to lottery transactions too: it is a ceiling, so it
changes what a lottery transaction may pay, not what it pays. It does not
change the tip, and it does not apply to a caller-given gas price.

Why it helps, from the operator's analysis of 30 days of Gnosis fee history,
blocks 48,962,330 to 49,492,390 (reported by the operator, not rerun for
this spec): over 530,061 blocks the base fee had a median of 15 wei, a 99th
percentile of 34,392,206 wei, a 99.9th percentile of 100,288,652 wei, a
99.99th percentile of 499,613,144 wei and a maximum of 1,033,052,311 wei
(1.03 gwei). 533 blocks had a base fee above 0.1 gwei, so a fee cap of
0.1 gwei could be included at once in about 99.9 % of blocks. All three
node-signed cases of the issue (highest base fee 16,734 wei) are far below
it.

#### The maximum fee cap

The operator's rule: when the price a transaction needs is above the
maximum, the watchdog waits for the base fee to fall below the cap instead of
giving up.

It applies to:

- **the floors at signing** of transactions that are not `SelfReplacing`:
  the multiple's floor and the minimum fee cap raise a fee cap to at most the
  maximum. It never lowers a cap below the
  endpoint's own suggestion (2 x base fee + tip), so a send is never priced
  lower than today;
- **watchdog replacements** of transactions that are not `SelfReplacing`.

It does not apply to:

- a caller-given gas price, which is used as given;
- lottery transactions (`SelfReplacing`) and `ReplaceTransaction`, which the
  storage incentives agent uses for them. A lottery transaction must be mined
  within its phase, and a missed reveal freezes the stake for days, which
  costs far more than any fee. The lottery keeps its own pricing, unchanged.

The watchdog with a maximum set, for an overdue entry that is not
`SelfReplacing`:

1. It computes the replacement's fee cap as in Parts 2 and 3. Call it N.
2. **N at or below the maximum**: replace as usual.
3. **N above the maximum, and the reason is `below_base_fee`**:
   - if the maximum is at least the stored cap plus 12 % (and the tip can be
     raised by 12 % within it), it replaces once with a fee cap equal to the
     maximum and the priced tip (the history tip or the suggestion, at least
     the stored tip plus 12 %), lowered to the maximum when it is above it
     (corrected after review, see "Changes after review");
   - otherwise it signs nothing;
   - in both cases the entry is **not** marked blocked. It stays pending, and
     the watchdog keeps sending its newest bytes to every endpoint at each
     check;
   - it logs once per episode, at warning level:
     `pending transaction priced out above transaction-max-fee-cap; waiting for the base fee to fall below its fee cap`,
     with `tx`, `nonce`, `gas_fee_cap`, `max_fee_cap` and `base_fee`. An
     episode starts at the first check that finds N above the maximum for
     that nonce, and ends when the nonce is used or a check finds the base
     fee at or below the entry's cap. The episode is kept per nonce in the
     watchdog's state, since the hash changes with a replacement. When it
     ends without the nonce being used, one info line says the base fee
     fell below the cap;
   - when the base fee falls below the entry's cap, the transaction can be
     included at that cap, and the next check finds it either mined or no
     longer below the base fee.
4. **N above the maximum, and the reason is `fee_too_low`**: the limit of
   Part 3 is clamped at the maximum, and an entry whose next raise passes it
   is marked blocked with `fee raise limit reached`, as today. This keeps the
   safeguard against an endpoint that refuses every price at a base fee that
   does not rise.

Without a maximum (0), the watchdog follows Part 3: `limit =
max(maxFeeRaise x original fee cap, P)`, and a `below_base_fee` replacement
is never limited.

What the maximum costs, at the operator's 2 gwei (arithmetic): the most a
transaction can pay is gas used x 2 gwei, about 0.0016 xDAI for 800,000 gas
and 0.000042 xDAI for 21,000 gas. 2 gwei is about twice the highest base fee
in the 30 days above, so no base fee seen in that period would have made a
transaction wait.

### Not in this change

- Replacing an overdue transaction whose fee cap is still above the base fee
  ("unmined for N blocks" in the issue's comment). Such a transaction is
  waiting for a block, not priced out; the history tip of Part 1 addresses
  the tip.
- A chain profile key for the two new settings. They are set in `bee.yaml`
  or on the command line only.
- The maximum fee cap for lottery transactions and for `ReplaceTransaction`
  (Part 5 says why).

### Tests (written before the change)

In `pkg/transaction`, using the existing harnesses
(`basefee_multiple_test.go` with `backendmock`, and `sendeverywhere_test.go`
with `backendsimulation`):

1. A default request signed at base fee B has a fee cap of at least
   4 x B + tip, and the stored record has `MinBaseFeeMultiple` 4 and
   `TipFromHistory` true.
2. A default request with a fee history whose tip is above the suggestion is
   signed with the history tip.
3. A request with `GasPrice` set is signed with exactly that price, and its
   stored record has multiple 0 and `TipFromHistory` false.
4. A request with `FeePriority` set keeps the fee priority's tip, has a fee
   cap of at least 4 x B + tip, and stores `TipFromHistory` false.
5. A request that sets its own multiple (the lottery's 4, or a test value of
   6) keeps it; the caller's `TxRequest` is not modified.
6. Watchdog: an overdue transaction whose fee cap is below the current base
   fee, which an endpoint answers as accepted ("already known"), is replaced
   with a fee cap of at least 4 x the new base fee + tip; the
   `below_base_fee` counter rises by 1.
7. Watchdog: a base fee of 60 times the original's fee cap leads to a
   replacement at the floor, not to `blocked`.
8. Watchdog: a run of `fee_too_low` refusals at a constant base fee still
   ends in `blocked` with `fee raise limit reached` once the 12 % steps pass
   four times the original's cap.
9. Watchdog: a `SelfReplacing` transaction below the base fee, answered
   accepted or refused as underpriced, is sent again and never replaced.
10. Watchdog: a replacement keeps `TipFromHistory` and `MinBaseFeeMultiple`,
    and a second replacement still applies the floor.
11. Watchdog: an entry stored with multiple 0 is replaced with today's
    pricing (suggestion and 12 % bump, no floor).
12. The overdue log line carries the fee cap and the base fee (log capture in
    the existing test logger).
13. #864's test: a reveal-protecting cancellation (`CancelReasonReveal`)
    that the watchdog replaces, with the replacement mined, gives
    `ErrCancelledForReveal`, and the replacement's stored record has the
    cancel reason.
14. Minimum fee cap: with `transaction-min-fee-cap` M above 4 x B + tip, a
    default send and a lottery send are signed with a fee cap of M and an
    unchanged tip; a `GasPrice` send is not changed; with 0 nothing changes.
15. Maximum fee cap at signing: with the floor above the maximum X but the
    suggestion below it, a default send has a fee cap of X; with the
    suggestion above X, the suggestion is kept; a lottery send is not
    limited.
16. Maximum fee cap, watchdog, priced out: base fee above X, entry below the
    base fee, stored cap plus 12 % below X: one replacement with fee cap X,
    no second replacement at the next checks, entry never blocked
    (`PendingState` not `blocked`, `BlockedNonces` 0), resent at every
    check, one waiting log line across several checks.
17. Maximum fee cap, watchdog, already at the maximum: stored cap plus 12 %
    above X: no replacement, not blocked, resent, one waiting log line.
18. Maximum fee cap, base fee falls: after test 16, the base fee drops below
    the entry's cap: the episode ends (one info line), the transaction is
    mined at its cap; a later rise above X starts a new episode with a new
    log line.
19. Maximum fee cap with `fee_too_low` at a constant base fee: the raises
    stop at X and the entry is marked blocked with `fee raise limit reached`.
20. Maximum fee cap never applies to a `SelfReplacing` entry (still never
    replaced by the watchdog) and is not applied by `ReplaceTransaction`.
21. Start-up: minimum above maximum, both above 0, refuses to start with an
    error naming both settings; either at 0 is accepted.

`TestReplacementBelowTheBaseFeeAndTheRaiseLimit`
(`pkg/transaction/sendeverywhere_test.go:712`) asserts the behaviour Part 3
removes: a second `below_base_fee` raise that ends in `blocked`. It is
changed, not deleted: its first half stays, its second half becomes test 7,
and the blocked path moves to test 8. Each new test is mutation-checked
(remove the behaviour, confirm the test fails, restore).

## Protocol impact

None. The change sets the fee fields of the node's own chain transactions.
It does not touch `pkg/p2p/`, `pkg/swarm/` or `pkg/config/`, and nothing in
`.github/protocol-freeze.lock` refers to `pkg/transaction`. Contract calls,
their data and their gas limits are unchanged; stock Bee peers see no
difference. `make protocol-freeze` is part of the gate.

## Measurement

On the local test chain (`docs/agent-playbooks/local-test-chain.md`), one
staked node, 5 s blocks, comparing `origin/main` with the branch.

The base-fee rise is made with anvil's `anvil_setNextBlockBaseFeePerGas`,
called once per block so the base fee stays at the chosen level for the chosen
number of blocks and then falls back. The local chain tooling has no such
fault today; adding one (`fault basefee VALUE BLOCKS`) is part of the
measurement work and goes with it.

Conditions, each at least three runs on each build, reported with the spread
(rule 7):

| Condition | Send | Base fee after the send |
|---|---|---|
| R1 | stake deposit (`POST /stake`) at base fee B | 4.5 x B for 60 blocks (the shape of stake deposit 1) |
| R2 | stake deposit at base fee B | 60 x B for 60 blocks (stake deposit 2) |
| R3 | native token withdrawal at base fee B, then a second withdrawal | 4.5 x B for 60 blocks |
| R4 | a lottery round with the node selected, under R2's rise | 60 x B through the commit phase |
| R5 | stake deposit at base fee B, with `transaction-max-fee-cap` X set to 10 x B, then a second withdrawal | 20 x B (above X) for 60 blocks, then back to B |
| R6 | R1 with `transaction-min-fee-cap` set to 10 x B | 4.5 x B for 60 blocks |

Recorded per run, from the node log, the proxy log and the chain:

- blocks from the first send to the transaction being mined;
- for R3, blocks until the second transaction is mined;
- watchdog replacements per transaction, with old and new caps (Part 4 log);
- the fee paid (receipt `effectiveGasPrice` x gas used) against base fee
  plus tip at the inclusion block;
- for R4, that no commit, reveal or claim was replaced by the watchdog
  (`Replacements` unchanged across the lottery transactions, and the proxy
  log shows only the agent's own replacements);
- for R5, the entry's state in `GET /transactions` at every check, the number
  of waiting log lines, and the block at which it is mined against the block
  at which the base fee fell below its cap.

Expected on the branch: R1 mined within about 12 to 18 blocks of the send (one
replacement); R2 likewise, possibly with a second replacement if the base fee
passes the first replacement's cap; R3's second transaction mined right after
the first. R5: at most one replacement, with a fee cap of exactly X; the entry
stays `overdue`, never `blocked`, for the whole rise; one waiting log line;
mined within a few blocks after the base fee falls below its cap, and the
second withdrawal mined right after it. R6: mined in the block after the send,
no replacement. Expected on `origin/main`: R1 to R3 and R6 wait the full 60
blocks; R5 waits the full rise too (main has no maximum and replaces up to 4
times the original cap, then marks the entry blocked).

A negative result is any branch run of R1 to R4 or R6 that waits the full
rise, any lottery transaction replaced by the watchdog, more than one
replacement per check for one nonce, a fee paid above base fee plus the
signed tip, or in R5 a fee cap above X, a `blocked` state, a waiting line per
check instead of per episode, or no inclusion after the base fee falls.

Not covered by this measurement: Gnosis mainnet pool behaviour (other
endpoints, real competing transactions) and the history tip's level on
mainnet. After release, the fleet's logs give a second, weaker check: overdue
lines for non-lottery transactions with `gas_fee_cap` below `base_fee`
should be followed by a replacement line within one check.

## Rollout and rollback

Parts 1 to 4 are on by default, with no setting. An operator who wants
today's pricing for an API transaction can send a `Gas-Price` header, which
turns off the floor and the history tip for that transaction (Part 1).
Internally sent transactions (cashout, stake, postage from the node's own
logic) have no such switch.

Part 5 is off by default. An operator turns it on with
`transaction-min-fee-cap` and `transaction-max-fee-cap` in `bee.yaml` (the
operator's Gnosis nodes: 100000000 and 2000000000) and turns it off by
setting them back to 0 or removing them; a restart applies the change.

**Correction made during implementation.** An earlier version of this
section said that an older build was expected to ignore the two keys in
`bee.yaml`. That is wrong. The start command checks every configuration
key against its flags (`CheckUnknownParams`, `cmd/bee/cmd/cmd.go:728`), so
an older build refuses to start with `unknown parameters` when
`transaction-min-fee-cap` or `transaction-max-fee-cap` is in `bee.yaml`,
and as command-line flags they fail to parse. Before rolling back to a
release without them, an operator must remove both keys from `bee.yaml`,
or unset the flags. An older build does not read
`BEE_TRANSACTION_MIN_FEE_CAP` or `BEE_TRANSACTION_MAX_FEE_CAP`; whether it
refuses them was not checked, so remove those too.

Rollback is the previous release. The state store keeps `StoredTransaction`
as JSON; `MinBaseFeeMultiple` and `TipFromHistory` already exist in the
stored record since #854 and #796, so a downgrade within the 0.1.x line
reads entries stored by this change without trouble, and the older
watchdog prices them as it does today.

## Upstream portability

- **The fee cap.** Upstream prices every transaction at 2 x base fee + tip
  (`baseFeeMultiplier = 2`, `pkg/transaction/wrapped/fee.go:18`, the same at
  `upstream/v2.8.5`, checked with `git show`). Adopting the floor upstream
  is that one constant, or a multiple applied in `prepareTransaction`.
- **The history tip** needs wasp's `historytip.go` (#796, #846). Upstream's
  own `Fee-Priority` (#5695) prices from `eth_feeHistory` but only when the
  caller asks for it.
- **The watchdog** is wasp-only (#819, #825); Parts 2 to 4 do not apply to
  upstream, which has no watchdog and does not replace pending transactions
  on its own.
- **The minimum fee cap** ports alone: a clamp after upstream's
  `SuggestedFeeAndTip`, next to its `minimum-gas-tip-cap`. The maximum's
  waiting behaviour needs the watchdog and does not port; its limit on the
  first send's floor would port with the floor.

The issue does not carry `affects-upstream`, and this spec does not add it:
a fee cap of twice the base fee is a pricing choice, not a defect in the
sense of rule 11. That a stuck transaction holds every later nonce is how
nonces work, not an upstream bug.

## Configuration

Two new settings (Part 5), both off by default, and constants deliberately
not exposed (rule 8: measure first, expose second).

### `transaction-min-fee-cap`

Wei, `uint64`, default 0 (off, today's behaviour). The operator's Gnosis
nodes set 100000000 (0.1 gwei), justified by the 30 days of Gnosis fee
history in Part 5 and by the issue's three cases.

- **Raising it costs** no extra fee: the fee paid stays base fee plus tip.
  It raises the balance an endpoint requires before it accepts the
  transaction, gas limit x fee cap + value: at 0.1 gwei, 0.00008 xDAI for
  800,000 gas and 0.0000021 xDAI for 21,000 gas. A transfer of nearly the
  whole native balance (`POST /wallet/withdraw`) fails sooner. Set far above
  the base fee, it also lets a transaction pay a much higher price if the
  base fee rises that far before it is mined, up to the cap.
- **Lowering it costs** the protection: at 0 a transaction is includable
  only while the base fee stays below the floor (4 x base fee at signing +
  tip), and waits for the watchdog, 12 to 18 blocks, when the base fee rises
  further, holding every later transaction of the node, lottery commits
  included.
- **Other nodes** pay nothing.

### `transaction-max-fee-cap`

Wei, `uint64`, default 0 (no absolute bound, which is Part 3's rule). The
operator's Gnosis nodes set 2000000000 (2 gwei), about twice the highest base
fee in those 30 days. It limits the floors at signing and the watchdog's
replacements of transactions that are not `SelfReplacing`; it never limits
lottery transactions or a caller-given gas price.

- **Raising it costs** more paid during a base-fee rise: at most gas used x
  the maximum per transaction, at 2 gwei about 0.0016 xDAI for 800,000 gas
  and 0.000042 xDAI for 21,000 gas.
- **Lowering it costs** waiting: when the base fee rises above it, the
  transaction waits until the base fee falls below its cap, and every later
  transaction of the node, lottery commits included, waits with it. Below the
  base fees that actually occur, the node waits more often and longer.
- **Other nodes** pay nothing. RPC providers receive the waiting
  transaction's bytes once per check, as for any overdue transaction.

Setting the minimum above the maximum is refused at start.

### Constants

| Constant | Value | Raising it costs | Lowering it costs |
|---|---|---|---|
| `DefaultBaseFeeMultiple` (new) | 4, the lottery's value | a higher balance needed for the endpoint to accept the transaction (gas limit x cap); no change in fee paid | the transaction is priced out by a smaller rise and waits for the watchdog |
| `maxFeeRaise` (existing) | 4 x the original's cap, now only for `fee_too_low` raises (and clamped at `transaction-max-fee-cap` when set) | more of the node's funds at risk in a run of refused replacements | a transaction blocked sooner in such a run |
| `overdueBlocks`, `checkBlocks` (existing) | 12 and 6 blocks | a priced-out transaction waits longer | more broadcasts and replacements |

Other nodes pay nothing: the node prices its own transactions. RPC providers
receive one more replacement per priced-out transaction.

## Documentation to update with the code

- `docs/DIFFERENCES.md`, with `main` in the *In wasp* column:
  - every transaction without a caller-given gas price gets a fee cap of at
    least 4 x base fee + tip, and the history tip unless `Fee-Priority` is
    set (Bee: 2 x base fee + the endpoint's tip, or the fee priority's tip);
  - the watchdog replaces a transaction whose fee cap is below the base fee
    even when an endpoint holds it, keeps the multiple, history tip and
    cancel reason in its replacements, and is not blocked by a base-fee rise
    (Bee has no watchdog; this amends the existing watchdog entry);
  - the two new settings, `transaction-min-fee-cap` and
    `transaction-max-fee-cap`, off by default (not in Bee);
  - the new and extended log lines of Parts 4 and 5.
- `docs/config-reference.yaml` and `packaging/bee.yaml` (and the other
  packaging copies of it): both settings with their default 0, unit wei, and
  the costs above, next to `minimum-gas-tip-cap`.
- The flag help text in `cmd/bee/cmd/cmd.go` states the same costs.

## Changes after review

Made during implementation, after review round 1 of
[#1091](https://github.com/crtahlin/wasp/pull/1091). Points 2 and 3 are
deviations from the merged design above.

1. **The raise limit includes the minimum fee cap.** Part 3's price at the
   latest base fee is raised to `transaction-min-fee-cap` too. Without
   this, a transaction sent before the minimum was set, and priced out by
   the base fee, was marked blocked instead of replaced at the minimum (a
   bug, not a change of design).
2. **Cancellations that protect a reveal are not limited by
   `transaction-max-fee-cap`.** Part 5 exempted only lottery transactions.
   A cancellation with `CancelReasonReveal` frees the nonce a reveal waits
   behind, so limiting it can make the reveal miss its phase, and a missed
   reveal freezes the stake for days: the same reason the lottery is
   exempt. The cancellation of a lottery transaction whose phase is over
   (`CancelReasonLate`) is still limited, because no reveal waits on it.
3. **The lottery exemption uses the rule of `IsLotteryTransaction`**: sent
   to a listed lottery contract, marked `SelfReplacing`, or described as a
   commit, reveal or claim. Part 5 named only `SelfReplacing`. A lottery
   transaction stored by an older build carries no such mark and can be
   pending across the upgrade; with the mark alone it would have been
   limited.
4. **The tip of a replacement at the maximum** (Part 5, step 3) is the
   priced tip, the history tip or the suggestion, at least the stored tip
   plus 12 %, lowered to the maximum when it is above it. The text said
   "the tip raised by 12 % but never above the maximum", which describes
   only the lowest value the priced tip can take. Wording only; the code
   did this from the start.

Generated with help of AI.
