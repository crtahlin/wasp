# Measure the block time over five minutes, so the stamp TTL stops jumping

Status: spec, 2026-12-15. Nothing here is implemented.

Issue: [#556](https://github.com/crtahlin/wasp/issues/556) (the observed block time jumps about 11% between refreshes, and the stamp TTL jumps with it). Found while validating [#540](https://github.com/crtahlin/wasp/issues/540) (use the observed block time instead of a fixed 5 s), `docs/experiments/observed-block-time/results.md`. Item 8 of the order of work in epic [#900](https://github.com/crtahlin/wasp/issues/900) (run the storage incentives on any EVM chain). Related: `docs/experiments/chain-profile/spec.md`, section 4 (block time), which leaves this smoothing to #556.

References are to `origin/main` at `0035efe1a`. Each claim says how it is known: **measured** (on a node or chain, with the date), **calculated** (arithmetic or a simulation stated here), **read from code** (with file and line), or **assumption**.

Terms used below:
- A **refresh** is the moment the wrapped backend (`pkg/transaction/wrapped`, the layer that sits between the node and one RPC endpoint) fetches the latest header to re-anchor its block-number estimate. It happens when the estimate says `block-sync-interval` blocks (default 10) have passed since the last refresh (`wrapped.go:115-118`).
- The **anchor** is what a refresh leaves behind: the header's block number and timestamp, and the block time measured at that refresh (`blockNumberAnchor`, `wrapped.go:45-49`). Between refreshes the backend estimates the block number by counting forward from the anchor at that block time (`wrapped.go:166-178`).
- The **window value** is the block time measured between two consecutive refreshes: the difference of the two header timestamps divided by the difference of the two block numbers. This is what the node measures today (`computeAverageBlockTime`, `wrapped.go:187-212`).
- The **span value** is the new measurement this spec adds: the same division, but from a header at least five minutes older than the newest one.
- The **block time in use** is the value every consumer of the block time reads: an explicit `block-time` when the operator set one (`pkg/node/blocktime.go:36-39`), otherwise the backend's measured value, otherwise the configured fallback until the first measurement (`pkg/transaction/backend.go:124-135`).
- A **missed slot** is a slot in which the chain produced no block. On Gnosis Chain a slot is 5 s, so a window of 10 slots (50 s) that contains one missed slot holds 9 blocks.
- **TTL**: time to live; for a postage batch, how long it stays valid. The API reports it as `batchTTL`.
- The **TTL-implied block time** is the batch TTL divided by the batch's remaining blocks (from `/batches` and `/chainstate`). It is the block time the API used, read back from outside, as in `docs/experiments/observed-block-time/results.md`.
- **EEZ**: Gnosis Chain's planned move to 2-second blocks (GIP-153), expected early 2027 (stated by Gnosis, see `docs/experiments/chain-profile/spec.md`).

## Problem

**Measured on 2026-09-28** on `bench-1` (Gnosis Chain, `block-time` unset): the TTL-implied block time was 5.0 s, 5.556 s and 5.0 s in three samples a minute apart (`docs/experiments/observed-block-time/results.md`). 5.556 s is a real measurement: a window that contained a missed slot, 9 blocks in 50 s. The stamp TTL the API reports moved by 11.1% (calculated: 5.556 / 5.0) from one minute to the next with no change to the batch.

**Why, from the code.** Every refresh stores the window value as the backend's measured block time (`wrapped.go:136-141`, `b.observed.Store`), and `AverageBlockTime()` returns it (`wrapped.go:240-242`). Nothing averages it over more than one window. Since #540 that value is the block time in use for every consumer listed below, so each of them moves with each window.

**How often, calculated.** On Gnosis Chain the mean block time was 5.09 s (measured on 2026-12-11, `docs/experiments/chain-profile/spec.md`, section 4). Under the **assumption** that slots are missed independently at the rate this implies (1 - 5 / 5.09 = 1.77%), a window of 10 blocks contains at least one missed slot in about 16% of refreshes (calculated: 1 - 0.9823^10). A simulation of that model (200 hours of 5 s slots, refreshes every 10 estimated blocks, samples every 60 s, the code of `wrapped.go` reproduced in Python) gives:

**Table: the block time in use on Gnosis Chain today, simulated under the independent-miss assumption**

| Quantity | Today (window value) |
|---|---|
| standard deviation of the value, as a share of the mean | 5.1% |
| share of three consecutive samples a minute apart whose largest and smallest differ by more than 5% | 46% |
| largest value seen | 7.14 s (three missed slots in one window) |
| mean of the samples | 5.118 s, against a true mean of 5.09 s |

The mean is high because a window with a missed slot also sets the time to the next refresh: the estimate waits 10 × 5.556 s instead of 10 × 5 s, so the high value is held longer than a normal one (read from code, `wrapped.go:115-118` and `:166-178`; size calculated by the simulation).

On a chain with 2 s blocks, as Gnosis Chain after the EEZ switch, a window of 10 blocks spans 20 s, and a missed slot in it reads 2.2 s, again +10% (calculated). The problem does not shrink with shorter blocks.

### Every consumer of the measured block time

The search covered `AverageBlockTime`, `BlockTimer`, `ObservedBlockTime`, `blockTimeFunc`, `BlockTimeFunc`, `blockTime()` and `average_block_time` in `pkg/` and `cmd/` (non-test files). The list is read from code.

**Table: where the measured block time is produced and read**

| # | Where | What it does with it | Reads |
|---|---|---|---|
| P1 | `pkg/transaction/wrapped/wrapped.go:136-141` | computes the window value at each refresh and stores it as the measured value | (producer) |
| P2 | `wrapped.go:115-118`, `:166-178` | the block-number estimate between refreshes, and the decision when to refresh, use the window value kept in the anchor (`anchor.averageBlockTime`) | window value |
| P3 | `wrapped.go:138`, metric `bee_eth_backend_average_block_time_seconds` | set at every refresh, including the configured fallback and the 30 s cap | window value |
| P4 | `wrapped.go:240-242` `AverageBlockTime()`; passed through by the failover backend, `pkg/transaction/failover/failover.go:416-422` (the active endpoint's value) | the measured value every consumer below reads | window value |
| P5 | `pkg/transaction/backend.go:124-135` `ObservedBlockTime` | the measured value, or a fallback while there is none | P4 |
| P6 | `pkg/node/blocktime.go:36-41` `blockTimeFunc`, created once at `pkg/node/node.go:827` | an explicit `block-time` wins, otherwise P5 | P5 |
| C1 | `pkg/api/postage.go:512` (`estimateBatchTTL`), wired at `pkg/api/api.go:414-418` from `node.go:1942` | stamp TTL = remaining blocks × block time | P6 |
| C2 | `pkg/storageincentives/agent.go:416` and `roundtracker.go:241-244`, through `phaseCheckInterval` (`roundtiming.go:56-61`) | interval between phase checks: `phase-check-blocks` (5) × block time | P6 (`node.go:1885`, `:882`) |
| C3 | `agent.go:337` | timeout of one phase check: block time × round length | P6 |
| C4 | `agent.go:590`, `:789`, `:827` | the wait of "one block" between commit-round reads, winner-check attempts and play-check attempts | P6 |
| C5 | `agent.go:166-167`, `:178` (`overSampleBudget`, `warnSampleBudget`, #907 check "sample budget warning") | the sampling budget in seconds: budget blocks × block time; warns when a sample uses more than 80% of it | P6 |
| C6 | `roundtracker.go:230-238`, `:247-249`, `:544-547`, `:571`, `:614` | learning interval, `nextHead` wait and timeout, pin and phase-split timeouts | P6 |
| C7 | `pkg/storageincentives/blockorder.go:153-160`, `:201`, `:353` | expected blocks since the last head (jump threshold), and the estimated block after a step back | P6 (`node.go:887`) |
| C8 | `pkg/storageincentives/revealer.go:555` (`WaitBudget`), `:1212`, `:1232` (`estimatedPending`) | the stop wait's budget, the early reveal's retry wait, the estimate of whether a reveal can still be pending | P6 (`node.go:878`) |
| C9 | `pkg/storageincentives/phasetx.go:97`, `:131` (`phaseSteps`, given the revealer's block time at `revealer.go:659` for the reveal and at `phasetx.go:478` for the other lottery transactions) | deadline of one reveal or claim step (`revealStepBlocks` blocks), and the wait between steps | P6 |
| C10 | `node.go:903` | timeout of the round check at start: 30 s + 4 block times | P6 |
| C11 | `pkg/postage/listener/listener.go:551` (wired at `node.go:1259`; the snapshot's listener at `node.go:1393`, `pkg/postage/snapshot/factory.go:45`) | how long the postage listener sleeps until the next batch of blocks | P6 |
| C12 | `pkg/node/blocktime.go:104` (`watchBlockTime`) | warns once when the measured value differs from the configured one by more than 20% for 10 minutes | P4 directly |
| C13 | `pkg/transaction/watchdog.go:115-122`, `:278`; `transaction.go:378-383`, `:419` (`WithBlockTime`, wired at `pkg/node/chain.go:253`) | the watchdog's check interval (6 blocks) and the age at which a pending transaction is overdue (12 blocks), and the age in blocks it logs | P5 (ignores an explicit `block-time`) |

Not consumers of the measured value (read from code):
- The transaction monitor polls at the configured value fixed at start (`chain.go:251`).
- Start check 12 (`pkg/chaincheck/start.go:221-253`) makes its own measurement over 100 blocks from two headers.
- The reveal wait's floor at a refused start (`node.go:920`, `:1034`) uses the configured value or check 12's measurement.

## Hypothesis

If the measured value every consumer reads is the mean block time over the last five minutes of headers instead of over the last window, one missed slot changes it by about 1.7% on Gnosis Chain instead of 11%, and the stamp TTL stops jumping. If the block-number estimate keeps using the window value, the estimate, the refresh cadence and the number of RPC calls stay exactly as they are. If the steps of a lottery transaction (the moments at which a pending reveal or claim can be replaced with a higher fee) also keep the window value, fee raising is unchanged too. The cost is that a real change of the block time, such as the EEZ switch from 5 s to 2 s, is followed by the other consumers in at most about 5.6 minutes instead of about 1 minute.

## Design

### 1. What changes

**In `pkg/transaction/wrapped`.** What `AverageBlockTime()` returns changes from the window value to the span value. `transaction.BlockTimer`, `ObservedBlockTime`, `blockTimeFunc` and every consumer except C9 stay as they are. At each refresh the backend computes two values from the same header it already fetches today:

1. **The window value**, exactly as today (`computeAverageBlockTime`, unchanged, including the sub-2-second rule of #902, which keeps its own list of headers, section 2). It stays in the anchor for the block-number estimate (P2) and in the metric (P3), and is also returned by a new method, `WindowBlockTime()` (0 before the first measurement), for C9.
2. **The span value**, new. It is stored as the measured value that `AverageBlockTime()` returns (P4).

No RPC call is added: the span value uses headers the backend already fetched at earlier refreshes.

**For C9 only** (section 5 gives the reason):
- `pkg/transaction`: a second optional interface, `WindowBlockTimer` with `WindowBlockTime() time.Duration`, and a helper `WindowBlockTime(backend, fallback)` shaped like `ObservedBlockTime` (`backend.go:124-135`).
- `pkg/transaction/failover`: passes `WindowBlockTime()` through from the active endpoint, as it does `AverageBlockTime()` (`failover.go:416-422`).
- `pkg/node`: a second function next to `blockTimeFunc`, with the same precedence (an explicit `block-time` wins, otherwise the window value, otherwise the configured value), handed to the revealer.
- `pkg/storageincentives`: the revealer gets `SetStepBlockTime(func() time.Duration)` and gives that function, instead of its block time, to `phaseSteps` at `revealer.go:659` and `phasetx.go:478`. Without it, `phaseSteps` uses the revealer's block time as today. Every other use of the revealer's block time (C8) is unchanged.

The window value is what C9 reads today, so C9's behaviour stays exactly as it is.

### 2. The span value: formula and parameters

**Two lists of headers.** Today the backend keeps the number and timestamp of the last 32 headers it fetched at refreshes (`marks`, `wrapped.go:62-65`, `addMark` at `:214-222`). Only the sub-2-second rule of the window value reads it (`spanBase`, `:226-236`). That list stays exactly as it is: same cap, same additions, never cleared. The span value gets its own list, the **span marks**, so nothing this spec adds can change the window value.

**Order at a refresh**, with the new header at number `n` and timestamp `t`:

1. The window value is computed as today (`computeAverageBlockTime`), then the header is added to today's list (`addMark`), as today (`wrapped.go:136-137`).
2. The span value is computed from the span marks as they are **before** the new header is added (steps a to e below).
3. If the window computation reported a stall or a step back, the span marks are cleared (section 3).
4. The new header is added to the span marks, unless the newest span mark has the same number (section 3, "During a stall").
5. The span marks are pruned (below, "Keeping span marks").

**The span value, steps a to e**, only when today's code reports the window value as measured (`measured == true` at `wrapped.go:139`):

- a. **Base.** The base is the newest span mark `m` with `m.number < n` and `t - m.timestamp >= S`. If no span mark is that old, the base is the oldest span mark with `m.number < n`. If there is none, there is no span value.
- b. **Too short.** If `t - base.timestamp < minMeasureSpan` (2 s, `wrapped.go:31`), there is no span value.
- c. **Value.** `span = (t - base.timestamp) / (n - base.number)`.
- d. **Stall cap.** If `span > maxAverageBlockTime` (30 s, `wrapped.go:23`), it is not used. This is a defensive check only: a window above 30 s already clears the span marks (section 3), and a span made of windows that are each at most 30 s is itself at most 30 s, because it is their total time over their total blocks. It could only trip in an odd case, such as a replaced header at the same number with a later timestamp. It is kept as a guard, without a test or a mutation row of its own.
- e. Otherwise the measured value becomes `span`. With no span value, the measured value stays as it was.

The span value is the total time divided by the total blocks over every window inside the span, so it equals the mean of the window values weighted by their block counts. It is the same quantity as the 5.09 s measured over many blocks on 2026-12-11.

**Parameters, both constants in code:**

**Table: constants of the span value**

| Constant | Value | Why this value |
|---|---|---|
| `S` (`measureSpan`) | 300 s | section 4: about one third of today's spread on Gnosis Chain, and an EEZ switch followed within about 5.6 minutes (both calculated) |
| `maxSpanMarks` | 1024 | enough to cover 300 s at one refresh per second (300 span marks); a mark is 32 bytes (a `uint64` and a `time.Time`, 24 bytes on 64-bit), so the list holds at most about 32 KB per endpoint (calculated) |

**Keeping span marks.** After a new span mark is added, the oldest is dropped while the second-oldest is itself at least `S` older than the newest, so exactly one span mark at or beyond `S` stays as the base. The oldest is also dropped while there are more than `maxSpanMarks`; then the span is shorter than `S`. Since a span mark is added only when the block number has advanced (step 4), that needs more than 1024 refreshes with a new head in 300 s, more than one every 0.29 s (calculated), which only `block-sync-interval` 1 on a sub-second chain can reach.

**Span lengths at today's defaults, calculated** (refresh every 10 blocks; the base is the newest mark at least 300 s older, so the span is between 300 s and 300 s plus one window):

**Table: span length per chain**

| Chain | Window | Span | Blocks in the span |
|---|---|---|---|
| Gnosis today, 5 s | 50 s | 300 s | 60 |
| Gnosis EEZ, 2 s | 20 s | 300 s | 150 |
| Sepolia, 12 s | 120 s | 360 s | 30 |

### 3. When the span restarts

The span must not reach back across an event that makes the old span marks wrong. The span marks, and only they, are cleared, before the new header is added to them, in two cases (both decided by today's window computation):

- **A stall.** The window value is above `maxAverageBlockTime`, so today's code returns it as not measured (`wrapped.go:204-208`). Without a restart, a 300 s stall followed by normal blocks would give a span value of 19 s on a 5 s chain for several minutes (calculated: at 100 s after the stall the base is still before it; 400 s over 21 blocks). With the restart, the span grows again from the first header after the stall.
- **A step back.** The new block number is below the previous anchor's (`newNumber < prev.number`), for example an endpoint that serves an older head. Span marks above the new head cannot be a base anyway (step a requires `m.number < n`); clearing them stops a later header from measuring against a head from another branch or another chain.

Today's list of 32 headers, which the window value's sub-2-second rule reads, is never cleared, exactly as today. So on a sub-second chain the first windows after a stall or a step back are measured exactly as on `origin/main`, and the anchor's block time does not change.

A new header with the same number or the same timestamp as the previous one does not clear the span marks: on a sub-second chain that is normal (`docs/agent-playbooks/local-test-chain.md`, "Checking the harness").

**During a stall** every `BlockNumber` call refreshes, because the estimate counts forward from the anchor and says the sync interval has passed, while the endpoint keeps returning the same head (read from code, `wrapped.go:115-118`, `:166-178`). Today each such refresh adds the same head to today's list again; that stays as it is. A header with the same number as the newest span mark is not added to the span marks, so a stall cannot fill them.

A short stall that today's code still accepts as a measurement (for example 60 s without blocks on a 5 s chain, a window of 110 s over 10 blocks, 11 s) stays inside the span: today it reads 11 s for one window, about 50 s; with the span it reads at most 6.25 s (calculated: 300 s over 48 blocks) for up to 300 s. Smaller and longer. How often Gnosis Chain stalls like that has not been measured.

### 4. Choosing `S`, and how fast a real change is followed

**Spread at a constant block time.** Simulated as in "Problem" (same independent-miss **assumption**, 1.77%):

**Table: spread of the block time in use, simulated, by span length**

| Span `S` | Gnosis 5 s: standard deviation | Gnosis 5 s: three samples a minute apart differ by more than 5% | Gnosis 2 s: standard deviation | Sepolia 12 s: standard deviation |
|---|---|---|---|---|
| none (today) | 5.1% | 46% of groups | 5.0% | 5.1% |
| 60 s | 3.0% | 41% | | |
| 120 s | 2.6% | 11% | | |
| **300 s** | **1.8%** | **0.7%** | **1.1%** | **2.5%** |
| 600 s | 1.3% | 0% | | |

One missed slot inside a 300 s span moves the value by 1.7% on Gnosis (300 / 59 = 5.085 s), 0.7% at 2 s (300 / 149 = 2.013 s) and 3.4% on Sepolia (360 / 29 = 12.41 s), against about 10% to 11% today (calculated). The Sepolia miss rate is not known; the 1.77% for it is the same **assumption**.

**Following a switch from 5 s to 2 s blocks.** At a refresh `τ` seconds after the switch, let `D` be the actual length of the span: the time from the base to the new header. The base is the newest span mark at least `S` old, and span marks are one window apart, so `S <= D < S + one window`; while the base is still before the switch, windows are 50 s, so `300 <= D < 350`. The span then holds `(D - τ) / 5` blocks of 5 s and `τ / 2` blocks of 2 s, so:

`span(τ) = D / ((D - τ) / 5 + τ / 2)` while the base is before the switch, and 2 s once it is after.

The value is within 10% of 2 s once `τ >= 0.848 D`, and within 2% once `τ >= 0.967 D` (calculated: `D / 5 + 0.3 τ >= D / 2.2` and `>= D / 2.04`). With `D` from 300 s to 350 s, that is 255 s to 297 s for 10%, and 290 s to 339 s for 2%.

**Table: block time in use after a switch from 5 s to 2 s, calculated from the span marks, `S` = 300 s, switch right after a refresh**

| Seconds after the switch | 60 | 120 | 180 | 240 | 300 | 360 |
|---|---|---|---|---|---|---|
| block time in use | 4.00 s | 3.26 s | 2.78 s | 2.44 s | 2.19 s | 2.00 s |
| TTL overstated by | 2.0× | 1.63× | 1.39× | 1.22× | 1.10× | 1.0× |

Each value is the one in use at that second, set at the last refresh before it, with the `D` the span marks give at that refresh (simulated). For example the first refresh after the switch comes at `τ` = 50 s (the anchor still counts 10 blocks of 5 s); the base is then the mark 300 s back, `D` = 300 s, and the span holds 50 blocks of 5 s and 25 of 2 s: 300 / 75 = 4.00 s.

A simulation over 100 switch moments spread across one refresh window (callers reading the block number at least once a second) gives the time until the value stays within 2% of 2 s:

**Table: time to follow a switch from 5 s to 2 s blocks, simulated, worst case over the switch moment**

| Span `S` | Time to follow |
|---|---|
| none (today) | 65 s |
| 60 s | 105 s |
| 120 s | 165 s |
| **300 s** | **337 s** |
| 600 s | 631 s |

**Decision: `S` = 300 s.** It removes most of the spread (5% groups from 46% to 0.7%), and section 5 finds the 337 s acceptable for every consumer except the lottery steps (C9), which therefore keep the window value. 600 s halves the spread again but takes over 10 minutes to follow the EEZ switch. 120 s still leaves one group in nine above 5%.

### 5. Which consumer gets which value, and why

**Table: decision per consumer**

| Consumer | Gets | Argument |
|---|---|---|
| P2 block-number estimate and refresh decision | **window value, unchanged** | The estimate is re-anchored at every refresh, so it only needs the speed over the next window, and the newest window is the best guide to that. During the EEZ switch the window value follows in one window; the span value would leave the estimate up to 15 blocks behind the chain just before each refresh for about 5 minutes (calculated: 10 estimated blocks of 5 s in 50 s, while the chain makes 25 blocks of 2 s). A missed slot makes the estimate fall behind by at most about one block in ten for one window, the safe direction: an estimate ahead of the chain is what makes a commit revert with `CommitRoundNotStarted()` (`docs/DIFFERENCES.md`, "Committing at the start of a round"). Keeping it also keeps the refresh cadence, and so the number of header calls, exactly as today. |
| P3 metric `average_block_time_seconds` | **window value, unchanged** | Its help text says "updated on each block number cache refresh", and no existing metric changes meaning. It shows what the estimate uses. With more than one RPC endpoint it is not exposed today anyway: the failover backend registers only its own metrics (`pkg/transaction/failover/metrics.go:54-56`, read from code). |
| C1 stamp TTL | **span value** | The point of the change. |
| C5 sample budget warning | **span value** | A budget that moves by 11% between rounds makes the 80% threshold move with it. During the switch the budget is overstated for up to 337 s, so one warning can come a round late. |
| C12 drift warning | **span value** | It compares a measured value with the configured one over 10 minutes; a steadier value warns on fewer missed slots. |
| C2 phase-check interval | **span value** | Jitter of 11% in a 25 s interval does not matter (the issue says so too). During the switch, with no profile (`phase-check-blocks` 5) the interval stays near 25 s, 12.5 blocks of 2 s, for up to 337 s instead of up to 65 s today. That is inside the bound of 31 blocks for 152-block rounds (`docs/experiments/chain-profile/spec.md`, section 5.5: the reveal phase must be noticed with room left for one reveal step and the last-chance reveal). With the `gnosis-eez` preset (1 block) it is at most 5 s, 2.5 blocks. Both calculated. In the first window after the switch both builds also trail the chain by up to 15 blocks through the estimate (P2), which this spec does not change; section "Measurement" A compares the two builds in the same rounds for that reason. |
| C4 waits of one block | **span value** | During the switch each wait is up to 2.5 blocks of 2 s. 5 commit-round waits then take up to 12.5 blocks; 6 winner checks take up to 15 blocks of the 76-block claim phase; 6 play checks up to 15, below the bound of 38 (calculated, bounds from `docs/experiments/chain-profile/spec.md`, section 5.1). Today the same holds for up to 65 s. **Combined with C2:** a commit phase noticed up to 12.5 blocks late, followed by 5 commit-round waits of up to 2.5 blocks each, ends by block 25 of the round, before block 36, the last block in which a commit succeeds (`L / 4 - 2`) (calculated). The commit-round waits only happen when the contract still reports the previous round, that is when the node's estimate runs ahead of the chain, so they do not add to a delay caused by an estimate that trails the chain. |
| C9 reveal and claim step deadlines | **window value, as today** | Each step ends after `revealStepBlocks` (3) block times, and each step is a chance to look at a pending transaction again and replace it with a higher fee: when it is 6 blocks old (`revealReplaceAfterBlocks`, `phasetx.go:272`) or when its fee cap no longer covers 3 more full blocks of rising base fee (`revealFeeHeadroomBlocks`, `feeAtRisk`). With the span value, during the switch a step would last up to 7.5 blocks of 2 s for up to 337 s. On `gnosis-eez` the reveal phase is 38 blocks, 76 s, so the node would look about 5 times instead of about 12, and between two looks the base fee could rise for 7.5 full blocks, (9/8)^7.5 = 2.4 times, against the 3-block headroom the fee cap is checked for, (9/8)^3 = 1.42 times (calculated). A reveal that is not mined freezes the stake. The switch is one event, but any 337 s overlaps at least one reveal phase (a 152-block round is 304 s at 2 s, and the gap between two reveal phases is 228 s; calculated), so every node that committed in that round would carry the risk. That is not accepted. C9 keeps the window value, which is what it reads today, so its timing, including the jitter of one missed slot, stays exactly as on `origin/main`. |
| C3, C6, C10 timeouts | **span value** | Each is a bound of several block times. A longer bound during the switch delays only a failure path. |
| C7 block order | **span value** | During the switch the expected block count is too small by up to 2.5 times. The jump threshold is the larger of `2 × L` (304 blocks) and 4 × expected (read from code, `blockorder.go:195-207`). Over a gap of `e` seconds the chain makes `e / 2` blocks of 2 s, while 4 × expected is at least `4e / 5`, so a real advance is never taken for a jump (calculated). The estimate after a step back (`:340-353`) is used only while stepped back. |
| C8 revealer estimates | **span value** | A longer block time gives a longer stop-wait budget and a longer "a reveal may still be pending" estimate: the safe direction for an owed reveal. The early reveal reads one real header before it gives up (`docs/DIFFERENCES.md`, "A storage-lottery reveal when the estimated block number is past the reveal phase"). |
| C11 postage listener sleep | **span value** | The sleep covers the blocks to the next batch of 5 (`batchFactorOverridePublic = "5"`, `listener.go:76`, parsed at `:455`); during the switch it can be up to 2.5 times too long, so events are applied up to a few blocks later for up to 337 s (calculated). |
| C13 transaction watchdog | **span value** | During the switch a pending transaction is reported overdue after up to 60 s instead of 24 s, for up to 337 s. |

Every consumer except C9 reads the span value through the existing accessor, so only C9 needs the second function of section 1.

### 6. What does not change

- **An explicit `block-time` wins**, exactly as today (`blocktime.go:37-39`). The transaction watchdog, which reads the measured value even then (`transaction.go:378-383`), reads the span value.
- **Before the first measurement** the configured fallback is used, as today. The first measurement comes at the second refresh, as today: with fewer than 300 s of span marks the base is the oldest span mark, so the first span value equals the first window value, and the span then grows to 300 s.
- **After an RPC failover** the new endpoint's own backend answers (`failover.go:416-422`). Each endpoint keeps its own span marks (each has its own wrapped backend, `chain.go:375`). An endpoint that has not been used has measured nothing and the fallback is used briefly, as today.
- **Block-number estimate, refresh cadence, header calls, the metric, the lottery steps (C9), the sub-2-second window rule and its list of 32 headers**: unchanged (sections 2, 3 and 5).
- **No new RPC call, no new setting, no new metric, no new API field.**
- **On a chain whose block time never changes and never misses a slot** (the local test chain at a constant interval), the span value equals the window value (calculated: every window then has the same value, and so does their weighted mean).

### 7. Alternatives considered

- **An exponential moving average over refreshes**, `v ← v + α (window - v)`. With `α` = 0.2 a missed slot moves it by 2.2% on Gnosis and the switch is followed within 2% after 20 refreshes, about 430 s (calculated: `3 × 0.8^k <= 0.04` gives `k >= 19.4`; the first refresh after the switch comes after up to 50 s, the next 19 every 20 s at 2 s blocks). It weights every window the same whatever its length, so a long window after a gap counts as much as a 10-block one; it never fully forgets a stall; and it needs a value of `α` with no unit an operator can reason about. The span value is the plain mean over a stated time and reuses the marks the backend already keeps.
- **The smaller of the window value and the span value.** Follows a speed-up in one window and keeps the span's steadiness, but it reads low on average: a window without a missed slot reads 5.0 s, under the true mean of 5.09 s, so the TTL would be understated by about 1.6% on Gnosis (calculated from the simulation's sample mean). Not chosen: it trades the one-time switch for a lasting error.
- **The window value for every wait and poll**, not only for C9. Section 5 finds a problem with the 337 s transition only for C9, which gets the window value. If the measurement on the local test chain shows a problem for another consumer (a phase change noticed later than on `origin/main` beyond the 12.5 blocks of section 5, or a lottery transaction that differs from `origin/main`), the second function of section 1 is handed to that consumer as well.
- **Restart the span when two consecutive windows both differ from it by more than 25%.** A switch from 5 s to 2 s would then be followed in about 2 to 3 windows. Not chosen for now: one more rule and one more constant for a single event, and section 5 does not show a need.

## Configuration

**No new setting.** `S` and `maxSpanMarks` are constants in code. Rule 8 in `AGENTS.md` says a constant becomes a setting only after a measurement shows that its value matters for some nodes and not others; nothing measured yet shows that. The block time a chain has is not a property of the operator's machine, so a single value serves every node on the same chain.

What changing `S` in code would cost, for a later decision (from the tables of section 4, calculated):
- **Raising it** makes the value steadier, and makes a real change of the block time followed more slowly: at 600 s the EEZ switch takes about 10.5 minutes, during which the TTL is overstated and the polls of section 5 run up to 2.5 times slower than the chain.
- **Lowering it** follows a change faster and lets more of the jitter through: at 120 s, one group of three samples in nine still differs by more than 5%. At 0 it is today's behaviour.
- Other nodes: none. The value only changes how this node turns blocks into time.

## Protocol impact

None. The change is in how the node turns blocks into time locally: `pkg/transaction/wrapped`, `pkg/transaction`, `pkg/transaction/failover`, `pkg/node` and the revealer's step timing in `pkg/storageincentives`. It touches no message format, protocol name or version, handshake field, overlay derivation, chain ID, network ID or contract ABI. `.github/protocol-freeze.lock` fingerprints protocol names and versions, handshake fields, chain and network IDs, the storage-incentive ABI version and the chequebook bytecode hashes; none of them is in the files this spec changes. The block-number estimate and the lottery steps keep the window value (section 5). The phase checks and the one-block waits (C2, C4) read the span value, so on Gnosis a phase change can be noticed at a slightly different moment than on `origin/main`, within one phase-check interval; that changes local timing, not what is sent or how. `make protocol-freeze` must stay green.

## Tests

Written first. The tests of `pkg/transaction/wrapped` are in package `wrapped` and read its fields directly (`b.marks`, the new span marks), with `testing/synctest` and a header function, as the existing tests do (`subsecond_test.go`, `blocktime_test.go`). The window value at a refresh is read from the metric gauge `b.metrics.AverageBlockTimeSeconds`, which is set to it at every refresh (`wrapped.go:138`), or from the new `WindowBlockTime()`. "Fails on `main`" means the test fails against `origin/main` at `0035efe1a`; each such failure must be shown before the code is written. A test marked "new code" exercises a function `main` does not have, so on `main` it does not compile; its worth is shown by the mutations below.

1. **A missed slot moves the value by less than 2%.** 5 s blocks, a refresh every 10 blocks, 400 s of normal windows, then one window of 9 blocks in 50 s. `AverageBlockTime()` after it equals `(t - t_base) / (n - n_base)` for the base of section 2, and is within 2% of 5 s. **Fails on `main`** (5.556 s).
2. **The window value is kept for the estimate.** In the same sequence, the window value after the missed-slot window is 5.556 s, and `BlockNumber` 50 s later returns the anchor's number plus 9. Passes on `main`; guards section 5.
3. **Header calls unchanged.** A fixed sequence of `BlockNumber` calls over 30 minutes, with missed slots and one stall, makes exactly the number of `HeaderByNumber` calls that `origin/main` makes for it (the number is taken from `main` and written into the test). Passes on `main`; guards section 6.
4. **A switch from 5 s to 2 s is followed as section 4 calculates.** 5 s blocks with a refresh every 50 s for 600 s, then the switch right after a refresh. At the first refresh after the switch (`τ` = 50 s), `AverageBlockTime()` is exactly 4.00 s (300 s over 75 blocks, the base 300 s back). At every later refresh it equals `(t - t_base) / (n - n_base)` for the base of section 2, computed by the test from its own list of headers, and from `τ` = 350 s on it is exactly 2 s. **Fails on `main`** at `τ` = 50 s (2.00 s).
5. **The first measurement is the first window.** Two refreshes 50 s apart: `AverageBlockTime()` equals the window value; it is not 0 and not the fallback. Passes on `main`; guards the "fewer than 300 s of span marks" rule.
6. **A stall restarts the span.** A real measurement, a 300 s stall with one block, then normal 5 s windows: the value stays at the last real measurement through the stall refresh (as `TestAverageBlockTimeIgnoresStall` asserts today), after the next window equals that window's value, and is never above 6 s. Passes on `main`; guards section 3.
7. **A step back restarts the span.** After a header whose number is below the previous anchor's, no later value is measured against a span mark above it. Passes on `main`; guards section 3.
8. **Span marks cover the span.** 1 s blocks at `block-sync-interval` 1, one missed slot 200 s before the read: after 400 s `AverageBlockTime()` is 300 s over 299 blocks, the base exactly 300 s back. **Fails on `main`** (1 s, the last window). Then 0.25 s blocks with a new head at each of 1,100 refreshes: exactly `maxSpanMarks` span marks are kept.
9. **The sub-second window value is unchanged by a restart of the span.** 0.25 s blocks, whole-second timestamps, `block-sync-interval` 1, then a stall above 30 s and a step back, each followed by refreshes 1 s apart: the window value at every refresh is the one `origin/main` gives for the same sequence (the values are taken from `main` and written into the test). Passes on `main`; guards that today's list of 32 headers is never cleared.
10. **A stall does not fill the span marks.** During a 600 s stall, 2,000 `BlockNumber` calls add no span mark; today's list behaves as on `main` (`TestMeasureSpanAtLeastTwoSeconds`, unchanged). New code.
11. **The TTL across a missed slot.** In `pkg/api/postage_blocktime_test.go` (package `api_test`, next to `TestBatchTTLFollowsBlockTime`): the API test server's `BlockTimeFunc` is `transaction.ObservedBlockTime` over `wrapped.NewBackend` with the mock backend (`pkg/transaction/backendmock`) fed the sequence of test 1. The TTL of a fixed batch changes by less than 2% between the refresh before and the refresh after the missed-slot window. **Fails on `main`** (11%).
12. **The lottery steps read the window value.** In `pkg/node`: with a backend whose span value is 4 s and whose window value is 2 s, the step function handed to the revealer returns 2 s and `blockTimeFunc` returns 4 s; with an explicit `block-time`, both return it. In `pkg/storageincentives`: a reveal step's context deadline is `revealStepBlocks` times the step function's value, not the revealer's block time. New code.
13. **Failover passes the window value through** from the active endpoint, next to `TestAverageBlockTimeFromActiveEndpoint` (`pkg/transaction/failover/blocktime_test.go:29`). New code.
14. **Unchanged tests pass unchanged:** `TestBlockTimeFuncPrecedence`, `TestMeasureSpanAtLeastTwoSeconds` with all its subtests (including "only the newest headers are kept", `subsecond_test.go:96-103`, which still holds because today's list keeps its cap of 32), `TestSubSecondMeasurementThroughBlockNumber`, `TestAverageBlockTimeExposed` and `TestAverageBlockTimeIgnoresStall`.

**Existing tests that change, and why.** `TestGnosisMeasurementUnchanged` and `TestFiveSecondBlocksEveryBlockMatchesMain` (`subsecond_test.go:110`, `:191`) assert that `AverageBlockTime()` equals the window value at every refresh. That is the behaviour this spec changes. They are changed to assert the same values on `WindowBlockTime()` and the metric gauge, which still hold; test 1 covers the new `AverageBlockTime()`.

**Mutation checks.** Each must make at least one test fail; each is applied, compiled and confirmed applied before the run (`docs/agent-playbooks/experiment-lifecycle.md`, "Mutation checks that actually prove something").

**Table: mutations and the tests that must catch them**

| Mutation | Caught by |
|---|---|
| store the window value as the measured value again | 1, 4, 11 |
| put the span value into the anchor for the estimate | 2, 3 |
| take the base as the oldest span mark always (no `S`), with the order of section 2 unchanged (span computed, then the new header added, then pruning) | 4: at `τ` = 50 s the oldest span mark is the one 350 s back (pruning after the previous refresh kept it, since the next one was only 250 s older than that refresh), so the value is 350 s over 85 blocks, 4.12 s, not 4.00 s (calculated) |
| require a full 300 s before the first value | 5 |
| do not clear the span marks on a stall | 6 |
| do not clear the span marks on a step back | 7 |
| drop the `m.number < n` condition in the base | 7 |
| cap the span marks at 32 | 8 |
| clear today's list of 32 headers together with the span marks | 9 |
| add a span mark for a header with the same number | 10 |
| hand the span value to the lottery steps | 12 |
| failover returns 0 for the window value | 13 |

## Measurement

Three questions. Each compares `origin/main` with the change, with at least three runs per condition and the spread reported (rule 7). Bench rules apply: one bench measurement at a time on the shared host, and `com.wasp.rchash` paused during it (`docs/agent-playbooks/test-bench.md`).

### A. How fast a switch from 5 s to 2 s is followed: local test chain

**Setup.** `scripts/localchain/` (`docs/agent-playbooks/local-test-chain.md`) with `LC_BLOCK_TIME=5`, `LC_ROUND_LENGTH=152`, 2 nodes: **`n1` runs `origin/main` and `n2` runs the change, in the same run**, so both builds see the same switch at the same block and their phase-notice lags can be compared round by round.

Three things the harness does not do today, to be added in the implementation pull request (test tooling, not node code):

1. **`block-time` must be absent from the nodes' `bee.yaml`.** `write_config` writes `block-time` explicitly (`scripts/localchain/localchain.sh:238`), and an explicit value wins (`blocktime.go:37-39`), so the measured value would never be used. An option such as `LC_NODE_BLOCK_TIME=unset` leaves the line out. On network ID 4242 the 5 s flag default then applies until the first measurement (`docs/experiments/chain-profile/spec.md`, section 4).
2. **A binary per node**, for example `LC_BIN_N2`, falling back to `LC_BIN`. `run.json` records both versions and commits.
3. **A command that changes anvil's block interval while the chain runs**, for example `fault blocktime N`, logged in `faults.log`. anvil accepts `evm_setIntervalMining` and its alias `anvil_setIntervalMining`: both names are present in the installed anvil 1.5.1 binary (read from the binary's strings on 2026-12-15, not called). That the argument is a whole number of seconds and takes effect from the next block is an **assumption** from Foundry's documentation; the selftest gets a check that the seconds per block after the command are within 10% of `N`, as it already checks for the starting interval.

**Collect.** The poll (`collect.py`, every half block) records `batchTTL` per node today; it also needs `/chainstate` (`currentPrice`, `totalAmount`) and the batch's value from `/batches` in the same record, so the TTL-implied block time can be computed per sample. Header timestamps come from `headers.tsv`. The switch moment is the timestamp of the first block after the command whose distance to the next block is 2 s.

**Run.** `start`, then wait until a claim has been mined (the batch TTL is -1 while the price is 0, before the first claim; `local-test-chain.md`, `batch_ttl`), then `fault blocktime 2` in the commit phase of a round, wait two more rounds, `report`, `down`. Three runs.

**Report per run and per node:**
- the seconds from the switch until the TTL-implied block time is within 2% of 2 s and stays there for 2 minutes, and the number of distinct values in between;
- for every phase change in the rounds that overlap the 400 s after the switch, the notice lag: the block the node logged "entered new phase" at against the phase boundary, split into the part the estimate trails the chain (the `head=` the header recorder had seen against the logged block, `rounds.tsv`) and the rest, which is the wait for the next phase check;
- every lottery transaction and its status.

**Expected, calculated:** `n1` (`origin/main`) follows in 50 s to 65 s, `n2` (the change) in 290 s to 339 s (section 4). Before the switch both report the same TTL-implied value (anvil misses no slots). In the first window after the switch both nodes' estimates trail the chain by up to 15 blocks (P2, unchanged), so both can notice a phase up to about 27 blocks late there; from the second window on, the part of the lag that is the wait for the next phase check is at most 12.5 blocks on `n2` and at most 5 blocks on `n1` (section 5, C2). The wait for one phase change depends on where the check loop happens to be, so single events are compared with these bounds, and the two nodes' distributions are reported side by side. Both nodes' lottery transactions have the same outcomes.

### B. The TTL spread on a real chain: `bench-1` testnet node (Sepolia)

**Setup.** The `bench-1` testnet node on Sepolia, no chain profile, `block-time` unset, `origin/main` against the change, as for the other chain-profile pull requests. A batch on the node; buy one if there is none. Runs alternate between the builds: main, change, main, change, main, change, so three runs per build. Each run starts at least 15 minutes after the restart, so the span is full and the node is settled.

**Collect per run:** 30 samples a minute apart. A sample only differs from the one before when a missed slot enters or leaves the window or the span, and the Sepolia miss rate is not known, so a run needs many samples to contain any. Each sample: the TTL-implied block time of the longest-lived batch, computed as in `docs/experiments/observed-block-time/results.md`. Also, from the headers of the run's time range, the number of missed slots (consecutive headers more than 12 s apart) and the mean block time; and `bee_eth_backend_calls_block_header_as_block_number` at the start and end of the run, if the node has one endpoint and so exposes it.

**Report per run and per build (min and max over the three runs):** mean; smallest and largest value; largest change between two consecutive samples, as a share of the mean; the number of missed slots in the run; header calls per hour.

**Expected, calculated** (section 4, with the independent-miss **assumption**): on `origin/main`, consecutive samples about 10% apart at each window that contains a missed slot; on the change, at most about 3.4% per missed slot, and a mean within 1% of the header-derived mean over the same range. Header calls per hour equal on both builds within 2%.

### C. The spread on Gnosis Chain, from its headers

The figures for Gnosis Chain in sections 4 and "Problem" come from a model with an assumed miss rate. This replaces the model with the chain's own headers, read-only, with no node.

**Collect.** From a public Gnosis Chain RPC endpoint (not named in the results, rule 10), the number and timestamp of every block in three separate 2-hour ranges on different days, 1,440 blocks each.

**Replay.** A script, committed with the results in this folder, replays the refresh logic of `wrapped.go` over the recorded timestamps: a refresh at the first second at which the estimate from the last anchor reaches 10 blocks, the window value at each refresh as `origin/main` computes it, and the span value as section 2 computes it. It samples the value in use every 60 s, as the API would show it. The replay itself is checked by feeding it the sequence of test 1 and comparing with the values the test asserts.

**Report per range:** the number of missed slots (consecutive headers more than 5 s apart) and the mean block time; for both values, the standard deviation as a share of the mean, the largest change between consecutive samples, and the share of three consecutive samples whose largest and smallest differ by more than 5%.

**Expected, calculated** (section 4, independent-miss **assumption**): window value about 5% standard deviation and about 46% of groups above 5%; span value about 1.8% and below 1%. Until this is run, every Gnosis figure in this spec stays calculated.

### Negative result

The change is a negative result, recorded as such, if any of these holds:

- On Sepolia or in the Gnosis replay, over ranges with at least one missed slot, the largest change between consecutive samples with the span value is not smaller than with the window value; or the span value's mean differs from the header-derived mean by more than 1%.
- On the local test chain, `n2` takes longer than 400 s to follow the switch (the calculated 339 s plus margin), or `n1` does not follow within 100 s (which would mean this spec's model of today's code is wrong).
- Header calls per hour differ by more than 2% between the builds on Sepolia, or a lottery transaction on the local test chain has a different outcome on `n1` and `n2`. Either means the estimate path or the lottery steps were changed, which section 5 says must not happen.
- From the second window after the switch, a phase change whose wait for the next phase check is more than 13 blocks on `n2` (the calculated 12.5 plus rounding to whole blocks), or more than 5 blocks on `n1`. On `n2` that means section 5 is wrong about C2; then the second function of section 1 is handed to the phase check as well (section 7).

## Rollout and rollback

Nothing to turn on. The node uses the span value after the upgrade, and the first value comes at the second refresh, as today. Rollback is running an earlier build; no state is written, so nothing needs to be undone. An operator who wants a fixed value sets `block-time`, as today.

## Upstream portability

**Upstream Bee does not have the jumping TTL** (read from code with `git show upstream/v2.8.3:<file>`):
- `pkg/api/postage.go:510` computes the TTL with the configured block time in whole seconds, `s.blockTime/time.Second`, not a measured one.
- The agent's phase check (`pkg/storageincentives/agent.go:191`, `:254`) and the postage listener's sleep (`pkg/postage/listener/listener.go:285`) use the configured `time.Duration`.
- `pkg/transaction/wrapped/wrapped.go:108-114` computes the same window value, but uses it only for the block-number estimate and the metric `average_block_time_seconds`.

So the jump is a consequence of wasp's #540, not a defect in Bee, and this issue is **not** tagged `affects-upstream` (rule 11). For Ethersphere to adopt it, Bee would first need #540's use of the measured block time; the span value is then self-contained in `wrapped.go` (the span marks, the base rule and the two restarts). Bee's lottery steps would also need the window value kept for them, as section 1 does for C9, if Bee's steps are bounded in block times as wasp's are.

## DIFFERENCES.md impact

Updated in the implementation pull request (rule 13), with `main` in the *In wasp* column:

- **"Block time used to turn blocks into time"** (today line 117): say that the value used is the mean block time over the last five minutes of headers, so one missed slot moves the stamp TTL by about 2% on Gnosis Chain instead of 11%; that a change of the chain's block time is followed within about 6 minutes (calculated), for example the switch to 2 s blocks; that the block-number estimate still uses the time between the last two header reads; and the steps in which a pending reveal or claim can be replaced with a higher fee; and that a stall or a step back in block numbers starts the five minutes again.
- **"Block time measured on a chain with blocks shorter than 2 s"** (today line 147): the measurement it describes is unchanged, including its last 32 headers, but it is now the measurement between two header reads, used for the block-number estimate and the lottery steps, not the value the TTL uses; "every measurement is the same as before" becomes "the measurement between two header reads is the same as before".

Generated with help of AI.
