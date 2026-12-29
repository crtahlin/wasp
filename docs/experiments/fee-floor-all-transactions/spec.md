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
moment (points 2 and 3 of the design), or an absolute minimum fee cap (open
decision A). The watchdog replaces an entry 12 to 18 blocks after it was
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
watchdog prices its replacement as today (Part 2).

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
- it stores `tipFromHistory` and `minBaseFeeMultiple` from the stored record,
  so a replacement of a replacement keeps them.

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

There is no absolute upper bound in this design. Whether one is wanted is
open decision B.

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

### Not in this change

- Replacing an overdue transaction whose fee cap is still above the base fee
  ("unmined for N blocks" in the issue's comment). Such a transaction is
  waiting for a block, not priced out; the history tip of Part 1 addresses
  the tip.
- Copying `CancelReason` in `replaceWithin` (#864). Part 2 makes a watchdog
  replacement of a cancellation more likely: a reveal-protecting cancellation
  that an endpoint holds while the base fee rises above it is now replaced,
  where today it is not, and the replacement loses `CancelReasonReveal`. See
  open decision C.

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

Recorded per run, from the node log, the proxy log and the chain:

- blocks from the first send to the transaction being mined;
- for R3, blocks until the second transaction is mined;
- watchdog replacements per transaction, with old and new caps (Part 4 log);
- the fee paid (receipt `effectiveGasPrice` x gas used) against base fee
  plus tip at the inclusion block;
- for R4, that no commit, reveal or claim was replaced by the watchdog
  (`Replacements` unchanged across the lottery transactions, and the proxy
  log shows only the agent's own replacements).

Expected on the branch: R1 mined within about 12 to 18 blocks of the send (one
replacement); R2 likewise, possibly with a second replacement if the base fee
passes the first replacement's cap; R3's second transaction mined right after
the first. Expected on `origin/main`: each waits the full 60 blocks.

A negative result is any branch run that waits the full rise, any lottery
transaction replaced by the watchdog, more than one replacement per check for
one nonce, or a fee paid above base fee plus the signed tip.

Not covered by this measurement: Gnosis mainnet pool behaviour (other
endpoints, real competing transactions) and the history tip's level on
mainnet. After release, the fleet's logs give a second, weaker check: overdue
lines for non-lottery transactions with `gas_fee_cap` below `base_fee`
should be followed by a replacement line within one check.

## Rollout and rollback

On by default, no setting (see Configuration). An operator who wants
today's pricing for an API transaction can send a `Gas-Price` header, which
turns off the floor and the history tip for that transaction (Part 1).
Internally sent transactions (cashout, stake, postage from the node's own
logic) have no such switch.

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

The issue does not carry `affects-upstream`, and this spec does not add it:
a fee cap of twice the base fee is a pricing choice, not a defect in the
sense of rule 11. That a stuck transaction holds every later nonce is how
nonces work, not an upstream bug.

## Configuration

No new setting in this design (rule 8: measure first, expose second). The
constants involved:

| Constant | Value | Raising it costs | Lowering it costs |
|---|---|---|---|
| `DefaultBaseFeeMultiple` (new) | 4, the lottery's value | a higher balance needed for the endpoint to accept the transaction (gas limit x cap); no change in fee paid | the transaction is priced out by a smaller rise and waits for the watchdog |
| `maxFeeRaise` (existing) | 4 x the original's cap, now only for `fee_too_low` raises | more of the node's funds at risk in a run of refused replacements | a transaction blocked sooner in such a run |
| `overdueBlocks`, `checkBlocks` (existing) | 12 and 6 blocks | a priced-out transaction waits longer | more broadcasts and replacements |

Other nodes pay nothing: the node prices its own transactions. RPC providers
receive one more replacement per priced-out transaction.

### Open decisions

**A. An absolute minimum fee cap.** The issue's comment proposes one, for
example 0.1 gwei on Gnosis.

| Option | Effect on the observed cases (derived) | Cost |
|---|---|---|
| A1: none | the floor covers one of three; the other two wait 12 to 18 blocks for the watchdog | nothing |
| A2: a compiled constant, 0.1 gwei (10^8 wei) | covers all three on the first send: 10^8 wei is about 6,000 times the highest base fee reported (16,734 wei) | no change in fee paid; the balance needed rises by gas limit x 10^8 wei, 3 x 10^13 wei (0.00003 xDAI) for a 300,000 gas withdrawal and 10^15 wei (0.001 xDAI) at the 10,000,000 gas maximum. A withdrawal of the whole balance, which already fails today, fails by that much more. On a chain whose base fee is above 0.1 gwei it has no effect, as the floor is higher. Which chains it suits is a guess, which is why a compiled value is risky |
| A3: a setting, for example `transaction-min-fee-cap` in wei, default 0 (today) or 10^8, or a field of the chain profile next to `Fees.MinimumTip` | as A2 when set | a permanent setting that must be documented and kept across syncs; rule 8 asks for a measurement first |

The existing `minimum-gas-tip-cap` setting is a minimum tip, not a minimum
fee cap; a high minimum tip would raise the fee paid on every transaction,
which a minimum fee cap does not.

**B. An absolute upper bound on the watchdog's replacement.** Part 3 lets a
`below_base_fee` replacement follow the base fee without limit.

| Option | Cost |
|---|---|
| B1: none (this design) | the fee paid is base fee plus tip, as any transaction in that block pays; on Gnosis the highest reported base fee, 16,734 wei, is 0.005 gwei. On a chain with expensive gas the node follows whatever the base fee does |
| B2: a setting with an absolute value, for example `transaction-max-fee-cap` in wei, default unset | as the issue suggests; one more setting, and a value that blocks the transaction (and every later one) when the base fee passes it, which is the outcome this issue is about |

**C. The cancel reason in a watchdog replacement (#864).** Part 2 makes a
watchdog replacement of a reveal-protecting cancellation reachable in a new
case (accepted, but below the base fee), and such a replacement drops
`CancelReasonReveal`, so a mined replacement is reported as a plain
cancellation.

| Option | Cost |
|---|---|
| C1: copy `CancelReason` in `replaceWithin` in this change, with #864's test | slightly wider than the issue's four points; settles #864's main point |
| C2: leave it to #864, and land #864 first or together | #864 has no merged spec yet (`needs-spec`), so this change waits, or ships with the wider exposure until #864 lands |

Generated with help of AI.
