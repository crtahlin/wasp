# Measure the block time over five minutes, so the stamp TTL stops jumping

Status: spec, 2026-12-15. Nothing here is implemented.

Issue: [#556](https://github.com/crtahlin/wasp/issues/556) (the observed block time jumps about 11% between refreshes, and the stamp TTL jumps with it). Found while validating [#540](https://github.com/crtahlin/wasp/issues/540) (use the observed block time instead of a fixed 5 s), `docs/experiments/observed-block-time/results.md`. Item 8 of the order of work in epic [#900](https://github.com/crtahlin/wasp/issues/900) (run the storage incentives on any EVM chain). Related: `docs/experiments/chain-profile/spec.md`, section 4 (block time), which leaves this smoothing to #556.

References are to `origin/main` at `0035efe1a`. Each claim says how it is known: **measured** (on a node or chain, with the date), **calculated** (arithmetic or a simulation stated here), **read from code** (with file and line), or **assumption**.

Terms used below:
- A **refresh** is the moment the wrapped backend (`pkg/transaction/wrapped`, the layer that sits between the node and one RPC endpoint) fetches the latest header to re-anchor its block-number estimate. It happens when the estimate says `block-sync-interval` blocks (default 10) have passed since the last refresh (`wrapped.go:115-118`).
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
| C9 | `pkg/storageincentives/phasetx.go:97`, `:131` (via `revealer.go:659` and `phasetx.go:478`) | deadline of one reveal or claim step (`revealStepBlocks` blocks), and the wait between steps | P6 |
| C10 | `node.go:903` | timeout of the round check at start: 30 s + 4 block times | P6 |
| C11 | `pkg/postage/listener/listener.go:551` (wired at `node.go:1259`; the snapshot's listener at `node.go:1393`, `pkg/postage/snapshot/factory.go:45`) | how long the postage listener sleeps until the next batch of blocks | P6 |
| C12 | `pkg/node/blocktime.go:104` (`watchBlockTime`) | warns once when the measured value differs from the configured one by more than 20% for 10 minutes | P4 directly |
| C13 | `pkg/transaction/watchdog.go:115-122`, `:278`; `transaction.go:378-383`, `:419` (`WithBlockTime`, wired at `pkg/node/chain.go:253`) | the watchdog's check interval (6 blocks) and the age at which a pending transaction is overdue (12 blocks), and the age in blocks it logs | P5 (ignores an explicit `block-time`) |

Not consumers of the measured value (read from code):
- The transaction monitor polls at the configured value fixed at start (`chain.go:251`).
- Start check 12 (`pkg/chaincheck/start.go:221-253`) makes its own measurement over 100 blocks from two headers.
- The reveal wait's floor at a refused start (`node.go:920`, `:1034`) uses the configured value or check 12's measurement.

## Hypothesis

If the measured value every consumer reads is the mean block time over the last five minutes of headers instead of over the last window, one missed slot changes it by about 1.7% on Gnosis Chain instead of 11%, and the stamp TTL stops jumping. If the block-number estimate keeps using the window value, the estimate, the refresh cadence and the number of RPC calls stay exactly as they are. The cost is that a real change of the block time, such as the EEZ switch from 5 s to 2 s, is followed in at most about 5.6 minutes instead of about 1 minute.

## Design

### 1. What changes

One package changes: `pkg/transaction/wrapped`. No interface changes: `transaction.BlockTimer`, `ObservedBlockTime`, `blockTimeFunc` and every consumer stay as they are. What `AverageBlockTime()` returns changes from the window value to the span value.

At each refresh the backend computes two values from the same header it already fetches today:

1. **The window value**, exactly as today (`computeAverageBlockTime`, unchanged, including the sub-2-second rule of #902). It stays in the anchor for the block-number estimate (P2) and in the metric (P3).
2. **The span value**, new. It is stored as the measured value that `AverageBlockTime()` returns (P4).

No RPC call is added: the span value uses headers the backend already fetched at earlier refreshes (read from code: `addMark`, `wrapped.go:214-222`, already keeps them).

### 2. The span value: formula and parameters

The backend keeps a list of **marks**: the number and timestamp of each header it fetched at a refresh, oldest first (`marks`, `wrapped.go:62-65`, today at most 32).

At a refresh with the new header at number `n` and timestamp `t`, **only when today's code reports the window value as measured** (`measured == true` at `wrapped.go:139`):

1. **Base.** The base is the newest mark `m` with `m.number < n` and `t - m.timestamp >= S`. If no mark is that old, the base is the oldest mark with `m.number < n`.
2. **Too short.** If `t - base.timestamp < minMeasureSpan` (2 s, `wrapped.go:31`), there is no span value, and the measured value stays as it was.
3. **Value.** `span = (t - base.timestamp) / (n - base.number)`.
4. **Stall cap.** If `span > maxAverageBlockTime` (30 s, `wrapped.go:23`), it is not used, and the measured value stays as it was, as today for the window value.
5. Otherwise the measured value becomes `span`.

The span value is the total time divided by the total blocks over every window inside the span, so it equals the mean of the window values weighted by their block counts. It is the same quantity as the 5.09 s measured over many blocks on 2026-12-11.

**Parameters, both constants in code:**

**Table: constants of the span value**

| Constant | Value | Why this value |
|---|---|---|
| `S` (`measureSpan`) | 300 s | section 4: about one third of today's spread on Gnosis Chain, and an EEZ switch followed within about 5.6 minutes (both calculated) |
| `maxMarks` | 1024 | enough to cover 300 s at one refresh per second (300 marks); a mark is 32 bytes (a `uint64` and a `time.Time`, 24 bytes on 64-bit), so the list holds at most about 32 KB per endpoint (calculated) |

**Keeping marks.** After a new mark is added, the oldest mark is dropped while the second-oldest is itself at least `S` older than the newest, so exactly one mark at or beyond `S` stays as the base. The oldest is also dropped while there are more than `maxMarks`; then the span is shorter than `S`, which only happens with more than 1024 refreshes in 300 s, below one refresh every 0.29 s (calculated), that is `block-sync-interval` 1 on a sub-second chain. The sub-2-second rule (`spanBase`, `wrapped.go:226-236`) keeps finding the newest mark at least 2 s older, as today, because every mark of the last 300 s is kept.

**Span lengths at today's defaults, calculated** (refresh every 10 blocks; the base is the newest mark at least 300 s older, so the span is between 300 s and 300 s plus one window):

**Table: span length per chain**

| Chain | Window | Span | Blocks in the span |
|---|---|---|---|
| Gnosis today, 5 s | 50 s | 300 s | 60 |
| Gnosis EEZ, 2 s | 20 s | 300 s | 150 |
| Sepolia, 12 s | 120 s | 360 s | 30 |

### 3. When the span restarts

The span must not reach back across an event that makes the old marks wrong. The marks are cleared, before the new mark is added, in two cases (both decided by today's window computation):

- **A stall.** The window value is above `maxAverageBlockTime`, so today's code returns it as not measured (`wrapped.go:204-208`). Without a restart, a 300 s stall followed by normal blocks would give a span value of 19 s on a 5 s chain for several minutes (calculated: at 100 s after the stall the base is still before it; 400 s over 21 blocks). With the restart, the span grows again from the first header after the stall.
- **A step back.** The new block number is below the previous anchor's (`newNumber < prev.number`), for example an endpoint that serves an older head. Marks above the new head cannot be a base anyway (step 1 requires `m.number < n`); clearing them stops a later header from measuring against a head from another branch or another chain.

A new header with the same number or the same timestamp as the previous one does not clear the marks: on a sub-second chain that is normal (`docs/agent-playbooks/local-test-chain.md`, "Checking the harness").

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

**Following a switch from 5 s to 2 s blocks.** With the switch `τ` seconds ago and a span of `S` seconds, the span holds `(S - τ) / 5` blocks of 5 s and `τ / 2` blocks of 2 s, so:

`span(τ) = S / ((S - τ) / 5 + τ / 2)` for `τ <= S`, and 2 s once the base is past the switch.

**Table: block time in use after a switch from 5 s to 2 s, calculated, `S` = 300 s, switch right after a refresh**

| Seconds after the switch | 60 | 120 | 180 | 240 | 300 | 360 |
|---|---|---|---|---|---|---|
| block time in use | 4.00 s | 3.26 s | 2.78 s | 2.44 s | 2.19 s | 2.00 s |
| TTL overstated by | 2.0× | 1.63× | 1.39× | 1.22× | 1.10× | 1.0× |

From the formula, the value is within 10% of 2 s from `τ` = 255 s and within 2% from `τ` = 290 s (calculated: `60 + 0.3 τ >= 136.4` and `>= 147.1`). Adding the refresh timing, a simulation over 100 switch moments spread across one refresh window (callers reading the block number at least once a second) gives the time until the value stays within 2% of 2 s:

**Table: time to follow a switch from 5 s to 2 s blocks, simulated, worst case over the switch moment**

| Span `S` | Time to follow |
|---|---|
| none (today) | 65 s |
| 60 s | 105 s |
| 120 s | 165 s |
| **300 s** | **337 s** |
| 600 s | 631 s |

**Decision: `S` = 300 s.** It removes most of the spread (5% groups from 46% to 0.7%), and 337 s is short against anything that depends on it (section 5). 600 s halves the spread again but takes over 10 minutes to follow the EEZ switch. 120 s still leaves one group in nine above 5%.

### 5. Which consumer gets which value, and why

**Table: decision per consumer**

| Consumer | Gets | Argument |
|---|---|---|
| P2 block-number estimate and refresh decision | **window value, unchanged** | The estimate is re-anchored at every refresh, so it only needs the speed over the next window, and the newest window is the best guide to that. During the EEZ switch the window value follows in one window; the span value would leave the estimate up to 15 blocks behind the chain just before each refresh for about 5 minutes (calculated: 10 estimated blocks of 5 s in 50 s, while the chain makes 25 blocks of 2 s). A missed slot makes the estimate fall behind by at most about one block in ten for one window, the safe direction: an estimate ahead of the chain is what makes a commit revert with `CommitRoundNotStarted()` (`docs/DIFFERENCES.md`, "Committing at the start of a round"). Keeping it also keeps the refresh cadence, and so the number of header calls, exactly as today. |
| P3 metric `average_block_time_seconds` | **window value, unchanged** | Its help text says "updated on each block number cache refresh", and no existing metric changes meaning. It shows what the estimate uses. With more than one RPC endpoint it is not exposed today anyway: the failover backend registers only its own metrics (`pkg/transaction/failover/metrics.go:54-56`, read from code). |
| C1 stamp TTL | **span value** | The point of the change. |
| C5 sample budget warning | **span value** | A budget that moves by 11% between rounds makes the 80% threshold move with it. During the switch the budget is overstated for up to 337 s, so one warning can come a round late. |
| C12 drift warning | **span value** | It compares a measured value with the configured one over 10 minutes; a steadier value warns on fewer missed slots. |
| C2 phase-check interval | **span value** | Jitter of 11% in a 25 s interval does not matter (the issue says so too). During the switch, with no profile (`phase-check-blocks` 5) the interval stays near 25 s, 12.5 blocks of 2 s, for up to 337 s instead of up to 65 s today. That is inside the bound of 31 blocks for 152-block rounds (`docs/experiments/chain-profile/spec.md`, section 5.5). With the `gnosis-eez` preset (1 block) it is at most 5 s, 2.5 blocks. Both calculated. |
| C4 waits of one block | **span value** | During the switch each wait is up to 2.5 blocks of 2 s. 5 commit-round waits then take up to 12.5 blocks, below the 36 blocks before the last block a commit succeeds in; 6 winner checks take up to 15 blocks of the 76-block claim phase; 6 play checks up to 15 of 38 (calculated, bounds from `docs/experiments/chain-profile/spec.md`, section 5.1). Today the same holds for up to 65 s. |
| C9 reveal and claim step deadlines | **span value** | During the switch a step of 3 blocks can last up to 7.5 blocks. The deadline only matters while a step waits for a receipt. A step whose gas estimate reverts returns at once, and the loop waits one block time (up to 2.5 blocks), which cannot pass over the 4-block window of the last-chance reveal (`revealer.go:850-854`; reasoned from the code, not run). |
| C3, C6, C10 timeouts | **span value** | Each is a bound of several block times. A longer bound during the switch delays only a failure path. |
| C7 block order | **span value** | During the switch the expected block count is too small by up to 2.5 times. The jump threshold is the larger of `2 × L` (304 blocks) and 4 × expected (read from code, `blockorder.go:195-207`). Over a gap of `e` seconds the chain makes `e / 2` blocks of 2 s, while 4 × expected is at least `4e / 5`, so a real advance is never taken for a jump (calculated). The estimate after a step back (`:340-353`) is used only while stepped back. |
| C8 revealer estimates | **span value** | A longer block time gives a longer stop-wait budget and a longer "a reveal may still be pending" estimate: the safe direction for an owed reveal. The early reveal reads one real header before it gives up (`docs/DIFFERENCES.md`, "A storage-lottery reveal when the estimated block number is past the reveal phase"). |
| C11 postage listener sleep | **span value** | The sleep covers the blocks to the next batch of 5 (`listener.go:458`, `batchFactorOverridePublic`); during the switch it can be up to 2.5 times too long, so events are applied up to a few blocks later for up to 337 s (calculated). |
| C13 transaction watchdog | **span value** | During the switch a pending transaction is reported overdue after up to 60 s instead of 24 s, for up to 337 s. |

One value for every consumer, rather than the window value for some, keeps a single accessor and a single test surface. The alternative is in section 7.

### 6. What does not change

- **An explicit `block-time` wins**, exactly as today (`blocktime.go:37-39`). The transaction watchdog, which reads the measured value even then (`transaction.go:378-383`), reads the span value.
- **Before the first measurement** the configured fallback is used, as today. The first measurement comes at the second refresh, as today: with fewer than 300 s of marks the base is the oldest mark, so the first span value equals the first window value, and the span then grows to 300 s.
- **After an RPC failover** the new endpoint's own backend answers (`failover.go:416-422`). Each endpoint keeps its own marks (each has its own wrapped backend, `chain.go:375`). An endpoint that has not been used has measured nothing and the fallback is used briefly, as today.
- **Block-number estimate, refresh cadence, header calls, the metric**: unchanged (section 5).
- **No new RPC call, no new setting, no new metric, no new API field.**
- **On a chain whose block time never changes and never misses a slot** (the local test chain at a constant interval), the span value equals the window value (calculated: every window then has the same value, and so does their weighted mean).

### 7. Alternatives considered

- **An exponential moving average over refreshes**, `v ← v + α (window - v)`. With `α` = 0.2 a missed slot moves it by 2.2% on Gnosis and the switch is followed within 2% after about 23 refreshes, about 450 s at 2 s blocks (calculated: `3 × 0.8^k <= 0.04`). It weights every window the same whatever its length, so a long window after a gap counts as much as a 10-block one; it never fully forgets a stall; and it needs a value of `α` with no unit an operator can reason about. The span value is the plain mean over a stated time and reuses the marks the backend already keeps.
- **The smaller of the window value and the span value.** Follows a speed-up in one window and keeps the span's steadiness, but it reads low on average: a window without a missed slot reads 5.0 s, under the true mean of 5.09 s, so the TTL would be understated by about 1.6% on Gnosis (calculated from the simulation's sample mean). Not chosen: it trades the one-time switch for a lasting error.
- **Two accessors**, the window value for the waits and polls and the span value for the TTL and warnings. Every consumer that reads `blockTimeFunc` today would need a decision and a second function wired through `node.go`. Section 5 finds no consumer for which the 337 s transition is a problem, so this is not needed. If the measurement on the local test chain shows otherwise (a phase change noticed more than 12.5 blocks late, or a lottery transaction that differs from `origin/main`), this is the change to make.
- **Restart the span when two consecutive windows both differ from it by more than 25%.** A switch from 5 s to 2 s would then be followed in about 2 to 3 windows. Not chosen for now: one more rule and one more constant for a single event, and section 5 does not show a need.

## Configuration

**No new setting.** `S` and `maxMarks` are constants in code. Rule 8 in `AGENTS.md` says a constant becomes a setting only after a measurement shows that its value matters for some nodes and not others; nothing measured yet shows that. The block time a chain has is not a property of the operator's machine, so a single value serves every node on the same chain.

What changing `S` in code would cost, for a later decision (from the tables of section 4, calculated):
- **Raising it** makes the value steadier, and makes a real change of the block time followed more slowly: at 600 s the EEZ switch takes about 10.5 minutes, during which the TTL is overstated and the polls of section 5 run up to 2.5 times slower than the chain.
- **Lowering it** follows a change faster and lets more of the jitter through: at 120 s, one group of three samples in nine still differs by more than 5%. At 0 it is today's behaviour.
- Other nodes: none. The value only changes how this node turns blocks into time.

## Protocol impact

None. The change is inside `pkg/transaction/wrapped`, between the node and its own RPC endpoint. It touches no message format, protocol name or version, handshake field, overlay derivation, chain ID, network ID or contract ABI; nothing in `.github/protocol-freeze.lock` (protocol names and versions, handshake fields, chain and network IDs, the storage-incentive ABI version and the chequebook bytecode hashes) is in `pkg/transaction/wrapped`. No transaction the node sends changes: the block-number estimate that decides when the node acts on the chain keeps the window value (section 5). `make protocol-freeze` must stay green.

## Tests

Written first, in `pkg/transaction/wrapped` with `testing/synctest` and a header function, as the existing tests do (`subsecond_test.go`, `blocktime_test.go`). "Fails on `main`" means the test fails against `origin/main` at `0035efe1a`; each such failure must be shown before the code is written.

1. **A missed slot moves the value by less than 2%.** 5 s blocks, a refresh every 10 blocks, 400 s of normal windows, then one window of 9 blocks in 50 s. `AverageBlockTime()` after it is the span value, `(t - base) / blocks` over the last 300 s or more, within 2% of 5 s. **Fails on `main`** (5.556 s).
2. **The window value is kept for the estimate.** In the same sequence, the anchor's block time after the missed-slot window is 5.556 s, and `BlockNumber` 50 s later returns the anchor's number plus 9. Passes on `main`; guards section 5.
3. **Header calls unchanged.** A fixed sequence of `BlockNumber` calls over 30 minutes, with missed slots, makes exactly the number of `HeaderByNumber` calls that `origin/main` makes for it (the number is taken from `main` and written into the test). Passes on `main`; guards section 6.
4. **A switch from 5 s to 2 s is followed as calculated.** At 60 s, 180 s and 300 s after the switch, `AverageBlockTime()` equals `span(τ)` of section 4 for the base the marks give, and from 360 s on it is 2 s. **Fails on `main`** at 60 s (2.0 s or 5.0 s, not 4.0 s). It also asserts the value is 2 s no later than `S` plus two windows after the switch.
5. **The first measurement is the first window.** Two refreshes 50 s apart: `AverageBlockTime()` equals the window value; it is not 0 and not the fallback. Passes on `main`; guards the "fewer than 300 s of marks" rule.
6. **A stall restarts the span.** A real measurement, a 300 s stall with one block, then normal 5 s windows: the value stays at the last real measurement through the stall refresh (as `TestAverageBlockTimeIgnoresStall` asserts today) and after the next window equals that window's value, never above 6 s. Passes on `main`; guards section 3.
7. **A step back restarts the span.** After a header whose number is below the previous anchor's, no later value is measured against a mark above it. Passes on `main`; guards section 3.
8. **Marks cover the span.** At `block-sync-interval` 1 and 1 s blocks, after 400 s the base is at least 300 s old and fewer than `maxMarks` marks are kept; after 1,100 refreshes at 0.25 s, exactly `maxMarks` are kept. **Fails on `main`** (32 marks cover 32 s).
9. **The TTL across a missed slot.** In `pkg/node`, `blockTimeFunc` over a wrapped backend fed the sequence of test 1, read by `estimateBatchTTL` through the API test server: the TTL of a fixed batch changes by less than 2% between the refresh before and the refresh after the missed-slot window. **Fails on `main`** (11%).
10. **An explicit block time still wins** (`TestBlockTimeFuncPrecedence`, unchanged) and the existing sub-second tests (`TestMeasureSpanAtLeastTwoSeconds`, `TestSubSecondMeasurementThroughBlockNumber`) pass unchanged.

**Existing tests that change, and why.** `TestGnosisMeasurementUnchanged` and `TestFiveSecondBlocksEveryBlockMatchesMain` (`subsecond_test.go:110`, `:191`) assert that `AverageBlockTime()` equals the window value at every refresh. That is the behaviour this spec changes. They are changed to assert the same values on the anchor's window value (through `export_test.go`), which still holds, and test 1 covers the new `AverageBlockTime()`. `TestAverageBlockTimeExposed` and `TestAverageBlockTimeIgnoresStall` keep their assertions.

**Mutation checks.** Each must make at least one test fail; each is applied, compiled and confirmed applied before the run (`docs/agent-playbooks/experiment-lifecycle.md`, "Mutation checks that actually prove something").

**Table: mutations and the tests that must catch them**

| Mutation | Caught by |
|---|---|
| store the window value as the measured value again | 1, 4, 9 |
| put the span value into the anchor for the estimate | 2, 3 |
| take the base as the oldest mark always (no `S`) | 4 (after 360 s the value is not 2 s) |
| require a full 300 s before the first value | 5 |
| do not clear the marks on a stall | 6 |
| do not clear the marks on a step back | 7 |
| keep the cap at 32 marks | 8 |
| drop the `m.number < n` condition in the base | 7 |
| drop the stall cap on the span value | 6 |

## Measurement

Two questions, each measured on `origin/main` and on the change, with at least three runs per condition and the spread reported (rule 7). Bench rules apply: one bench measurement at a time on the shared host, and `com.wasp.rchash` paused during it (`docs/agent-playbooks/test-bench.md`).

### A. How fast a switch from 5 s to 2 s is followed: local test chain

**Setup.** `scripts/localchain/` (`docs/agent-playbooks/local-test-chain.md`) with `LC_BLOCK_TIME=5`, `LC_ROUND_LENGTH=152`, 2 nodes.

Two things the harness does not do today, to be added in the implementation pull request (test tooling, not node code):

1. **`block-time` must be absent from the nodes' `bee.yaml`.** `write_config` writes `block-time` explicitly (`scripts/localchain/localchain.sh:238`), and an explicit value wins (`blocktime.go:37-39`), so the measured value would never be used. An option such as `LC_NODE_BLOCK_TIME=unset` leaves the line out. On network ID 4242 the 5 s flag default then applies until the first measurement (`docs/experiments/chain-profile/spec.md`, section 4).
2. **A command that changes anvil's block interval while the chain runs**, for example `fault blocktime N`, logged in `faults.log`. anvil accepts `evm_setIntervalMining` and its alias `anvil_setIntervalMining`: both names are present in the installed anvil 1.5.1 binary (read from the binary's strings on 2026-12-15, not called). That the argument is a whole number of seconds and takes effect from the next block is an **assumption** from Foundry's documentation; the selftest gets a check that the seconds per block after the command are within 10% of `N`, as it already checks for the starting interval.

**Collect.** The poll (`collect.py`, every half block) records `batchTTL` today; it also needs `/chainstate` (`currentPrice`, `totalAmount`) and the batch's value from `/batches` in the same record, so the TTL-implied block time can be computed per sample. Header timestamps come from `headers.tsv`. The switch moment is the timestamp of the first block after the command whose distance to the next block is 2 s.

**Run.** `start`, then wait until a claim has been mined (the batch TTL is -1 while the price is 0, before the first claim; `local-test-chain.md`, `batch_ttl`), then `fault blocktime 2` in the commit phase of a round, wait two more rounds, `report`, `down`.

**Report per run:** the seconds from the switch until the TTL-implied block time is within 2% of 2 s and stays there for 2 minutes; the number of distinct values in between; for the transition rounds, the phase-notice lag from `rounds.tsv` (`noticed_*` against the phase boundary); every lottery transaction and its status.

**Expected, calculated:** `origin/main` 50 s to 65 s; the change 290 s to 337 s; at a constant interval before the switch, the same TTL-implied value on both builds (no missed slots on anvil). The phase-notice lag stays at or below 13 blocks in every run on both builds.

### B. The TTL spread on a real chain: `bench-1` testnet node (Sepolia)

**Setup.** The `bench-1` testnet node on Sepolia, no chain profile, `block-time` unset, `origin/main` against the change, as for the other chain-profile pull requests. A batch on the node; buy one if there is none. Runs alternate between the builds: main, change, main, change, main, change. Each run starts at least 15 minutes after the restart, so the span is full and the node is settled.

**Collect per run:** 30 samples a minute apart (at least three are required; 30, because a sample only differs when a missed slot falls in the span, and the Sepolia miss rate is not known). Each sample: the TTL-implied block time of the longest-lived batch, computed as in `docs/experiments/observed-block-time/results.md`. Also, from the headers of the run's time range, the number of missed slots (consecutive headers more than 12 s apart) and the mean block time; and `bee_eth_backend_calls_block_header_as_block_number` at the start and end of the run, if the node has one endpoint and so exposes it.

**Report per run and per build (min and max over the three runs):** mean; smallest and largest value; largest change between two consecutive samples, as a share of the mean; the number of missed slots in the run; header calls per hour.

**Expected, calculated** (section 4, with the independent-miss **assumption**): on `origin/main`, consecutive samples about 10% apart at each window that contains a missed slot; on the change, at most about 3.4% per missed slot, and a mean within 1% of the header-derived mean over the same range. Header calls per hour equal on both builds within 2%.

### Negative result

The change is a negative result, recorded as such, if any of these holds:

- On Sepolia, in runs with at least one missed slot, the largest change between consecutive samples on the change build is not smaller than on `origin/main`; or the change build's mean differs from the header-derived mean by more than 1%.
- On the local test chain, the change takes longer than 400 s to follow the switch (the calculated 337 s plus margin), or `origin/main` does not follow within 100 s (which would mean this spec's model of today's code is wrong).
- Header calls per hour differ by more than 2% between the builds on Sepolia, or any lottery transaction on the local test chain differs in outcome between the builds. Either means the estimate path was changed, which section 5 says must not happen.
- A phase change noticed more than 13 blocks late in the transition on the local test chain. Then the "two accessors" alternative of section 7 is needed.

## Rollout and rollback

Nothing to turn on. The node uses the span value after the upgrade, and the first value comes at the second refresh, as today. Rollback is running an earlier build; no state is written, so nothing needs to be undone. An operator who wants a fixed value sets `block-time`, as today.

## Upstream portability

**Upstream Bee does not have the jumping TTL** (read from code with `git show upstream/v2.8.3:<file>`):
- `pkg/api/postage.go:510` computes the TTL with the configured block time in whole seconds, `s.blockTime/time.Second`, not a measured one.
- The agent's phase check (`pkg/storageincentives/agent.go:191`, `:254`) and the postage listener's sleep (`pkg/postage/listener/listener.go:285`) use the configured `time.Duration`.
- `pkg/transaction/wrapped/wrapped.go:108-114` computes the same window value, but uses it only for the block-number estimate and the metric `average_block_time_seconds`.

So the jump is a consequence of wasp's #540, not a defect in Bee, and this issue is **not** tagged `affects-upstream` (rule 11). For Ethersphere to adopt it, Bee would first need #540's use of the measured block time; the span value is then self-contained in `wrapped.go` (the marks list, the base rule and the two restarts), with no interface change.

## DIFFERENCES.md impact

Updated in the implementation pull request (rule 13), with `main` in the *In wasp* column:

- **"Block time used to turn blocks into time"** (today line 117): say that the value used is the mean block time over the last five minutes of headers, so one missed slot moves the stamp TTL by about 2% on Gnosis Chain instead of 11%; that a change of the chain's block time is followed within about 6 minutes (calculated), for example the switch to 2 s blocks; that the block-number estimate still uses the time between the last two header reads; and that a stall or a step back in block numbers starts the five minutes again.
- **"Block time measured on a chain with blocks shorter than 2 s"** (today line 147): the kept headers are now those of the last five minutes, at most 1024, instead of the last 32; and "every measurement is the same as before" becomes "the measurement between two header reads, used for the block-number estimate, is the same as before".

Generated with help of AI.
