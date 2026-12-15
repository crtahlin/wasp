# Block time measured over five minutes: measurement

Issue: [#556](https://github.com/crtahlin/wasp/issues/556). Spec: [spec.md](spec.md). Change: branch `fix/556-block-time-smoothing`. The node code measured is that of commit `723cbde09`. The measured binary was built from `06bfd0cc0`, a commit from before the branch history was rewritten; its non-test code is identical to `723cbde09` (checked on 2026-12-15 with `git diff 06bfd0cc0 723cbde09 -- ':!*_test.go'`, which printed nothing; the only difference between the two commits is a test in `pkg/api`). Later commits on the branch change only tests, the local test chain scripts and documents.

Terms are those of the spec. In short: the **window value** is the block time measured between the two last header reads (what `origin/main` uses everywhere); the **span value** is the block time measured from the newest header at least 300 s older (what the change uses everywhere except the block-number estimate, the metric and the lottery steps).

## Result

- **Gnosis Chain headers, replayed (measurement C), measured 2026-12-15 over three 2-hour ranges.** With the span value, the largest change between two samples a minute apart was 3.3% to 3.6% of the mean, against 10.9% to 24.4% with the window value. The span value's mean was within 0.16% of the mean block time of the headers in every range. Groups of three samples a minute apart whose largest and smallest differ by more than 5%: 0% to 1.9% with the span value, 40.7% to 59.3% with the window value.
- **Local test chain, switch from 5 s to 2 s blocks (measurement A), measured 2026-12-15, three runs.** `n1` (`origin/main`) followed the switch in 49.6 s to 60.2 s, `n2` (the change) in 325.5 s to 351.1 s. Every lottery transaction of both nodes in the rounds from the switch on was mined successfully. From the second window after the switch, the wait for the next phase check was at most 4 blocks on `n1` and at most 6 blocks on `n2`.
- **None of the spec's negative-result conditions holds** for measurements A and C. Two of the three `n2` follow times (346.3 s and 351.1 s) are above the spec's calculated range of 290 s to 339 s, though below its 400 s limit; see "Departures and open points".
- **`bench-1` testnet node on Sepolia (measurement B), measured 2026-12-15, three runs per build, alternating.** The largest change between two samples a minute apart was 3.5%, 3.5% and 11.7% of the mean with the change, against 27.3%, 24.2% and 12.2% on `origin/main`. The change's mean was within 0.2% to 0.5% of the mean block time of the headers over each run. The 11.7% step followed three missed slots in five minutes, when the chain itself averaged 13.7 s per block; see section B. None of the spec's negative-result conditions holds for measurement B, except that the header calls per hour could not be read (section B).

## C. Gnosis Chain headers, replayed

**Setup.** `fetch_headers.py` read the number and timestamp of every block in three 2-hour ranges on different days from a public Gnosis Chain RPC endpoint (not named here, rule 10), on 2026-12-15. The recorded headers are in this folder (`gnosis-2026-12-12.tsv`, `gnosis-2026-12-13.tsv`, `gnosis-2026-12-14.tsv`). `replay.py report` replays the refresh logic of `wrapped.go` over them: a caller reads the block number at every whole second, a refresh happens when the estimate from the last anchor reaches 10 blocks, and both values are computed at each refresh in whole nanoseconds, as Go divides them. The value in use is sampled every 60 s; samples from the first 10 minutes of each range are left out so that the span is full in every sample of both series.

**Check of the replay.** `replay.py check` replays the sequences of tests 1 and 4 of `pkg/transaction/wrapped/span_test.go`. It gives exactly the values the tests assert: window 5.555555555 s and span 5.084745762 s at the refresh after the missed slot (test 1); span 4.000000000 s at the first refresh after the switch and 2.000000000 s from 350 s after it (test 4).

**Table: block time in use on Gnosis Chain, replayed from recorded headers, measured 2026-12-15; 110 samples a minute apart per range and value**

| Range (UTC) | Blocks | Missed slots | Mean block time of the headers | Value | Mean of the samples | Smallest to largest | Mean against the headers | Standard deviation / mean | Largest change between consecutive samples / mean | Groups of 3 over 5% |
|---|---|---|---|---|---|---|---|---|---|---|
| 2026-12-12 10:00 to 12:00 | 1407 | 33 | 5.1174 s | window (`origin/main`) | 5.1545 s | 5.000 to 6.250 s | +0.73% | 5.90% | 24.25% | 59.3% |
| | | | | span (change) | 5.1208 s | 5.000 to 5.345 s | +0.07% | 1.58% | 3.48% | 0.0% |
| 2026-12-13 16:00 to 18:00 | 1413 | 27 | 5.0956 s | window | 5.1240 s | 5.000 to 6.250 s | +0.56% | 5.56% | 24.40% | 45.4% |
| | | | | span | 5.0961 s | 5.000 to 5.517 s | +0.01% | 2.00% | 3.55% | 1.9% |
| 2026-12-14 22:00 to 24:00 | 1416 | 24 | 5.0848 s | window | 5.1076 s | 5.000 to 5.556 s | +0.45% | 4.22% | 10.88% | 40.7% |
| | | | | span | 5.0929 s | 5.000 to 5.339 s | +0.16% | 1.70% | 3.27% | 0.0% |

Spread over the three ranges (smallest to largest):

| Quantity | Window value (`origin/main`) | Span value (change) | Spec, calculated under the independent-miss assumption |
|---|---|---|---|
| standard deviation / mean | 4.22% to 5.90% | 1.58% to 2.00% | 5.1% and 1.8% |
| groups of 3 over 5% | 40.7% to 59.3% | 0.0% to 1.9% | 46% and 0.7% |
| largest change between consecutive samples / mean | 10.88% to 24.40% | 3.27% to 3.55% | about 10% to 11% per missed slot, and about 1.7% per missed slot |
| mean against the header mean | +0.45% to +0.73% | +0.01% to +0.16% | window high by about 0.6% (5.118 against 5.09) |

How the columns were computed: a missed slot is a step between consecutive headers of more than 5 s, counted as (step / 5 - 1) slots. A group is three consecutive samples, taken as a sliding window, and counts as over 5% when (largest - smallest) / smallest > 0.05. The standard deviation is the population standard deviation of the samples.

What the replay shows:

- The span value removed most of the spread, as the spec calculated. The measured spread of the window value (4.2% to 5.9%) is close to the spec's 5.1%, and that of the span value (1.6% to 2.0%) close to its 1.8%.
- **The largest change between consecutive samples is larger than one missed slot would explain.** With the window value it reached 24.4%: 6.25 s against 5 s, a window of 8 blocks in 50 s, so two missed slots in one window. With the span value the largest step was 3.3% to 3.6%, about twice the spec's 1.7% for one missed slot, and the span value reached 5.52 s (8% above the header mean) in the range of 2026-12-13. Read together, these show that missed slots on Gnosis Chain come close together more often than the spec's independent-miss assumption allows. That is read from these three ranges only; how missed slots are spread on Gnosis Chain in general was not measured.
- The window value's mean was 0.45% to 0.73% above the headers' mean, as the spec explained: a window with a missed slot also delays the next refresh, so the high value is held longer. The span value's mean was within 0.16%.

**Negative-result check (spec, "Negative result").** In every range, the largest change between consecutive samples was smaller with the span value than with the window value, and the span value's mean was within 1% of the header-derived mean. Not a negative result.

## A. Following a switch from 5 s to 2 s blocks, local test chain

**Setup.**

| Item | Value |
|---|---|
| Host | workstation (macOS); 16,615 MB, 14,892 MB and 15,066 MB of memory available at the three starts; another local chain on other ports ran at the same time |
| Chain | `scripts/localchain/` as committed on this branch (commit "feat(localchain): ..."), run from a copy outside the repository, with its own root and port range; anvil 1.5.1, contracts from `ethersphere/bee-localchain:0.9.4`, 5 s blocks, 152-block rounds, 2 nodes, one endpoint per node through the harness proxy |
| Builds | `n1`: `origin/main` at `e2a4bc418` (binary hash prefix `2e5de5840a1b8a85`); `n2`: the change, built from `06bfd0cc0`, whose non-test code is that of `723cbde09` (see the top of this document) (hash prefix `5c49c7556f72df70`). Both `make binary REACHABILITY_OVERRIDE_PUBLIC=true` |
| Node configuration | `LC_NODE_BLOCK_TIME=unset`: no `block-time` in either `bee.yaml`, so both nodes use the block time they measure; network ID 4242, where the 5 s flag default applies until the first measurement |

**Run.** Each run started a new chain. A driver script waited until the price was above 0, that is until the first claim had been mined (block 539 in run 1, block 545 in runs 2 and 3), then until phase block 5 to 20 of the next commit phase. At block 613 (round 4, phase block 5) in every run it ran `fault blocktime 2`, waited until round 7 started, ran `report` and `down`. After every run no process of the run was left.

**How the columns were taken** (`analyse_a.py`, committed in this folder):

- **Switch moment:** the header timestamp of the first block after the command whose next block is 2 s later. In every run that was block 614.
- **TTL-implied block time:** `batchTTL * currentPrice / (value - totalAmount)` of each poll sample (every 2.5 s per node), read in one record from `/batches` and `/chainstate`.
- **Follow time:** seconds from the switch moment (the wall time the header recorder saw that block) until the TTL-implied block time is within 2% of 2 s and stays there for 120 s. **Distinct values:** the TTL-implied values between the switch and that moment, rounded to 1 ms.
- **Notice lag of a phase change:** `head - boundary`, with `boundary` the first block of the phase and `head` the real head the header recorder had seen at the wall time of the node's "entered new phase" line. **Trail:** `head - logged`, the part by which the node's estimate trailed the chain (negative: the estimate was ahead of what the recorder had seen, which can trail the chain by a fraction of a block). **Wait:** `logged - boundary`, the wait for the next phase check.

**Table: following the switch, measured 2026-12-15**

| Run | Node | Build | TTL-implied value before the switch | Follow time | Distinct values until followed |
|---|---|---|---|---|---|
| 1 | n1 | `origin/main` | 5.000 s | 57.5 s | 3 |
| 1 | n2 | change | 5.000 s | 351.1 s | 18 |
| 2 | n1 | `origin/main` | 5.000 s | 49.6 s | 3 |
| 2 | n2 | change | 5.000 s | 325.5 s | 17 |
| 3 | n1 | `origin/main` | 5.000 s | 60.2 s | 3 |
| 3 | n2 | change | 5.000 s | 346.3 s | 18 |

Spread over the three runs: `n1` 49.6 s to 60.2 s (spec, calculated: 50 s to 65 s); `n2` 325.5 s to 351.1 s (spec, calculated: 290 s to 339 s).

**Table: phase changes after the switch, in blocks; each cell is lag / trail / wait; measured 2026-12-15**

| Phase boundary (seconds after the switch) | Run 1 n1 | Run 1 n2 | Run 2 n1 | Run 2 n2 | Run 3 n1 | Run 3 n2 |
|---|---|---|---|---|---|---|
| reveal 646 (64 s) | 0 / -1 / 1 | 0 / -1 / 1 | 0 / 0 / 0 | 8 / 0 / 8 | 3 / -1 / 4 | 7 / 0 / 7 |
| claim 684 (140 s) | 2 / -1 / 3 | 6 / 0 / 6 | 2 / 0 / 2 | 4 / 0 / 4 | 0 / -1 / 1 | 3 / 0 / 3 |
| commit 760 (292 to 293 s) | 2 / 0 / 2 | 0 / 0 / 0 | 1 / 0 / 1 | 4 / 0 / 4 | -1 / -1 / 0 | 4 / 0 / 4 |
| reveal 798 (368 to 369 s) | 4 / 0 / 4 | 3 / 0 / 3 | 3 / 0 / 3 | 2 / 0 / 2 | 1 / -1 / 2 | 2 / 0 / 2 |
| claim 836 (444 to 445 s) | 1 / 0 / 1 | 0 / -1 / 1 | 0 / 0 / 0 | 4 / 0 / 4 | 3 / -1 / 4 | 4 / 0 / 4 |
| commit 912 (596 to 597 s) | 0 / 0 / 0 | 0 / 0 / 0 | 4 / 0 / 4 | 3 / 0 / 3 | 2 / -1 / 3 | 3 / 0 / 3 |

Spread of the wait, for the phases from 140 s after the switch on (the second window and later; see "Departures and open points" for that cut): `n1` 0 to 4 blocks, `n2` 0 to 6 blocks, over 15 phase changes each. At the reveal 64 s after the switch: `n1` 0 to 4, `n2` 1 to 8.

**Lottery transactions, rounds 4 to 7 (from the round of the switch on), from the chain, measured 2026-12-15**

| Run | n1 | n2 |
|---|---|---|
| 1 | 4 commits, 3 reveals, 3 claims, all mined successfully | 4 commits, 3 reveals, all mined successfully |
| 2 | 4 commits, 3 reveals, 2 claims, all mined successfully | 4 commits, 3 reveals, 1 claim, all mined successfully |
| 3 | 4 commits, 3 reveals, 2 claims, all mined successfully | 4 commits, 3 reveals, 1 claim, all mined successfully |

Both nodes committed and revealed in every round; only the round's winner claims, so the claims differ between the nodes by design. No lottery transaction of either node reverted in any run (`summary.md`: "reverted lottery transactions: 0").

What the runs show:

- **The two builds follow the switch as the spec calculated for each.** `origin/main` follows in about one window; the change takes about 5.5 to 6 minutes, through 17 or 18 intermediate values of the stamp TTL.
- **The estimate did not trail the chain in these runs.** The trail column is 0 or -1 everywhere. The spec allowed up to 15 blocks in the first window after the switch, with the switch right after a refresh; here no phase boundary fell in that first window (the first came 64 s after the switch), so that case was not exercised.
- **The phase-check wait on the change stayed small.** At most 6 blocks from 140 s on, against the spec's bound of 12.5 blocks; at most 8 blocks at 64 s after the switch.
- Before the switch both nodes reported the same TTL-implied value, 5.000 s, as expected on a chain that misses no slot.

**Negative-result check (spec, "Negative result").** `n2` followed within 400 s in every run (at most 351.1 s); `n1` within 100 s (at most 60.2 s); no lottery transaction had a different outcome on `n1` and `n2`; from the second window after the switch, no wait for the next phase check was above 13 blocks on `n2` (at most 6) or above 5 blocks on `n1` (at most 4). Not a negative result.

## B. TTL spread on the `bench-1` testnet node, Sepolia

**Setup.** The `bench-1` testnet node, Sepolia, no chain profile, `block-time` unset, several RPC endpoints. Builds: `origin/main` at `2b3788ff8` and the change at `744930c70` (later commits change only tests and documents). Runs alternated main, change, main, change, main, change from 2026-12-15 05:12 to 09:44 CET. Each run started 15 minutes after the restart and took 30 samples a minute apart. Each sample is the block time the TTL implies for the longest-lived batch on the network, `batchTTL / ((value - totalAmount) / currentPrice)`, from `/batches` and `/chainstate`, followed for the whole run. The headers of the same 5 hours (blocks 12340364 to 12341740) were read afterwards from a public Sepolia endpoint, not named here.

**Table: TTL-implied block time per run, bench-1 testnet node, measured 2026-12-15**

| Run | Build | Mean (s) | Smallest to largest (s) | Largest change between samples, share of mean | Standard deviation, share of mean | Header mean over the run (s) | Missed slots in the run (gap above 12 s) |
|---|---|---|---|---|---|---|---|
| 1 | `origin/main` | 12.560 | 12.000 to 15.429 | 27.3% | 7.9% | 12.442 | 6 |
| 2 | change | 12.427 | 12.000 to 12.828 | 3.5% | 2.5% | 12.361 | 5 |
| 3 | `origin/main` | 12.409 | 12.000 to 15.000 | 24.2% | 6.7% | 12.289 | 4 |
| 4 | change | 12.537 | 12.000 to 13.200 | 3.5% | 2.6% | 12.515 | 7 |
| 5 | `origin/main` | 12.269 | 12.000 to 13.500 | 12.2% | 4.4% | 12.214 | 3 |
| 6 | change | 12.717 | 12.000 to 14.286 | 11.7% | 3.9% | 12.671 | 9 |

Per build, over the three runs: the largest change between samples was 12.2% to 27.3% on `origin/main` and 3.5% to 11.7% with the change; the mean differed from the header mean by 0.4% to 1.0% on `origin/main` and by 0.2% to 0.5% with the change.

- **The 11.7% step in run 6.** At 09:29:34 the value moved from 12.8 s to 14.286 s (300 s over 21 blocks). The headers of the 300 s before that sample hold three missed slots and a mean of 13.714 s per block (measured). The value follows the chain's own five-minute block time about one refresh late: over all 90 samples of the change, the value differed from the mean of the headers of the preceding 300 s by 2.2% at the median and 8.7% at most; for `origin/main` by 0.0% at the median and 14.6% at most (measured). So the step is the chain's block time over five minutes changing, not a fault of the measurement. Sepolia misses slots close together more often than the spec's independent-miss assumption, as the Gnosis replay also suggested.
- **The runs are not simultaneous.** The builds ran one after the other on one node, so each run saw different missed slots (3 to 9). A comparison of the two builds on the same headers is measurement C.
- **Header calls per hour were not read.** The node has several RPC endpoints, and then the per-endpoint metrics are not exposed (`failover/metrics.go:54-56`), as the spec foresaw. That claim still rests on test 3.
- The node was selected in round 81192. It produced its sample at 08:07 on the change build; the restart for run 5 came at 08:13, after the sample and before the commit, because the runs waited only for no pending reveal. The `origin/main` build took the sample again at 08:14, and the node claimed a win at 08:36 (measured from its log). It was not frozen, and it was put back on its usual build at 09:44.

## Tests and mutation checks

Run on 2026-12-15. Each mutation was applied by a script that checked the pattern matched exactly once, built `./pkg/...`, ran the tests of `pkg/transaction/wrapped`, the TTL tests of `pkg/api`, the block-time tests of `pkg/node` and `pkg/transaction/failover` and `TestStepsUseStepBlockTime` of `pkg/storageincentives`, and restored the file.

**Tests that fail on `origin/main` (`e2a4bc418`, the code of `0035efe1a` plus the spec), shown before the code was written:**

| Test | Output on `origin/main` |
|---|---|
| 1 `TestSpanMissedSlotMovesLittle` | after the missed slot: 5.555555555s, want 5.084745762s (the span value) |
| 4 `TestSpanFollowsSwitch` | at the first refresh after the switch: 2s, want 4 s (300 s over 75 blocks) |
| 8 `TestSpanCoversFiveMinutes` | got 1s, want 1.003344481s (300 s over 299 blocks) |
| 11 `TestBatchTTLAcrossMissedSlot` | TTL 250000 before the missed-slot window and 277777 after it: 11.1 %, want less than 2 % |

**Table: mutations**

| Mutation | Caught by | Spec says |
|---|---|---|
| store the window value as the measured value again (`AverageBlockTime` returns the window value) | 1, 4, 8, 11 | 1, 4, 11 |
| put the span value into the anchor for the estimate | 3, 8, 9 | 2, 3 |
| take the base as the oldest span mark always | 1, 4, 8 | 4 |
| require a full 300 s before the first value | 5, 6, and three existing tests | 5 |
| do not clear the span marks on a stall | 6 | 6 |
| do not clear the span marks on a step back | 7 | 7 |
| drop the `m.number < n` condition in the base | 7 (only its direct check of the base rule, `TestSpanBaseBelowNewNumber`) | 7 |
| cap the span marks at 32 | 8 | 8 |
| clear today's list of 32 headers together with the span marks | 9 | 9 |
| add a span mark for a header with the same number | 10 | 10 |
| hand the span value to the lottery steps, in `pkg/node` | 12 (`TestStepBlockTimeFunc`) | 12 |
| hand the span value to the lottery steps, in the revealer (both sites) | 12 (`TestStepsUseStepBlockTime`, reveal and commit) | 12 |
| the same, the reveal site only | 12 (reveal) | |
| the same, the commit and claim site only | 12 (commit) | |
| failover returns 0 for the window value | 13 | 13 |

No mutation in the spec's table survived.

**Table: further mutations, from the review of the pull request**

| Mutation | Result |
|---|---|
| clear the span marks after appending the new header instead of before | caught by 6 and 7, since they use 4 s blocks after the stall or step back and 5 s before it (with 5 s on both sides they did not catch it) |
| `WindowBlockTime` of the failover backend reads the first endpoint instead of the one in use | caught by 13, since it fails over to the second endpoint |
| the same for `AverageBlockTime` | caught by 13 |
| delete `revealer.SetStepBlockTime(...)` in `pkg/node/node.go` | **survives**: `go test ./pkg/node/` passes without the line (checked 2026-12-15). That wiring is covered only by review, a known gap; the steps' use of the function and the function itself are tested (12) |
| prune with `>` instead of `>=` against 300 s | survives, equivalent: a mark exactly 300 s older is then kept one refresh longer as the oldest, but the base is the newest mark at least 300 s older either way, so the value does not change |
| compute the span value after adding the new header and pruning | survives, equivalent: the new header is never a base (its number is not below its own), and pruning always keeps the newest mark at least 300 s older than the new header, which is the base, and every mark newer than it |
| cap check with `over >= 0` instead of `over > 0` | survives, equivalent: with `over` 0 it adds 0 to the marks dropped |

These were run on 2026-12-15 by the same kind of script, except the deletion in `pkg/node`, which was applied and reverted by hand.

## Departures and open points

- **Test 8, second part, uses 0.1 s blocks, not 0.25 s.** With 0.25 s blocks and whole-second header timestamps the backend refreshed at only 827 of 1,100 blocks in 275 s (measured in the test, 2026-12-15): the window value is then sometimes above 0.25 s, so a read 0.25 s later does not refresh. 1,100 refreshes then take more than 300 s, and the 300 s rule drops span marks before the cap of 1,024 is reached. With 0.1 s blocks the test reaches 1,100 refreshes, each with a new head, in under 300 s and checks the cap. The test says this in its comment.
- **"Drop the `m.number < n` condition" is caught only by a direct test of the base rule.** Through `BlockNumber` this mutation changes nothing: a measured refresh has a number above the previous header's, and the span marks are cleared at every step back, so every span mark is at or below the previous header's number (reasoned from the code; the mutation run confirms that no test driving `BlockNumber` failed). The condition stays as the spec specifies it, as a guard; test 7 has a subtest that calls the base rule directly with a span mark above the new number.
- **"Put the span value into the anchor" is not caught by test 2.** In test 2 the estimate 50 s after the missed-slot window is 9 blocks with either value (50 / 5.556 = 9.0 and 50 / 5.085 = 9.8). Tests 3, 8 and 9 catch it.
- **Two of the three `n2` follow times are above the spec's calculated 339 s** (346.3 s and 351.1 s; 325.5 s in the third run), and below the 400 s limit of the negative result. Not explained here. Possible contributions, none checked: the TTL is reported in whole seconds; the samples are 2.5 s apart; and the follow time is counted from the wall time the header recorder saw the switch block.
- **"From the second window after the switch"** was taken as the phase boundaries 140 s or more after the switch. The first refresh after the switch comes up to 50 s after it and the second window is 20 s, so 70 s would also do; no phase boundary fell between 64 s and 140 s.
- **The poll reads the batch from `/batches`, not `/stamps`.** `/stamps` lists only the node's own batches, and only `n1` owns one; `/batches` gives the same batch on both nodes. `rounds.tsv` still reads `batchTTL` from the same record.
- **The selftest of the harness** was run at 1 s blocks with 152-block rounds only (`LC_SELFTEST_LENGTHS=152`), on 2026-12-15; all checks passed, including the new `fault blocktime 2` check (2.000 s per block over 15 blocks). The new check fails when the fault command does nothing (checked on 2026-12-15 with a stand-in script against a separate anvil: 1.000 s per block, exit 1).

## Still open

- **Header calls per hour on a node with one RPC endpoint** (spec, measurement B): not read, because the `bench-1` testnet node has several endpoints. The claim that they are unchanged rests on test 3 (the same 105 header calls and the same block numbers as `origin/main` for a fixed 30-minute sequence).
- The case in which a phase boundary falls inside the first window after the switch, where the spec allows the estimate of both builds to trail the chain by up to 15 blocks, did not occur in these runs.

Generated with help of AI.
