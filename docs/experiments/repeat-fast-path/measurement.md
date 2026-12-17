# Repeat fast path: measurement

Issue: #969. Spec: [`spec.md`](spec.md). This file records the local checks
made in the implementation pull request and fixes how the bench run is read.
Numbers from bench nodes go into `results.md`. Machines are named by role
only (rule 10).

## Local micro-benchmarks

Measured on a development machine (Apple M5 Pro), not on a bench node.

**Method.** `BenchmarkHandlerRepeatFastPath` (`pkg/pushsync/fastpath_bench_test.go`)
drives the real pushsync handler through `streamtest` with a repeat of a
chunk already in a real in-memory `storer.DB`, real stamp validation
(`postage.ValidStamp` against a mock batch store) and a real signer, as
`BenchmarkHandlerRepeat` of #967 does. The repeat tracker of #967 is on in
both arms. In the "on" arm one repeat is delivered before timing, so the
signature cache is filled as on a node after the first delivery. One test
binary per branch; every arm and chunk kind ran in its own process, the arms
interleaved (off, on, off, on), ten runs per arm, 3 s per run, compared with
`benchstat`. The parallel arms use `b.RunParallel` on 15 threads; their time
per operation is wall time divided by all operations.

**Table: pushsync handler on the repeat path, setting off and on, development machine (Apple M5 Pro), local, ten interleaved runs per arm, median time per delivery**

| Arm | Off | On | Change | p |
|---|---|---|---|---|
| Content-addressed, sequential | 98.35 us ± 1 % | 38.85 us ± 1 % | -60.5 % | < 0.001 |
| Single-owner, sequential | 115.06 us ± 1 % | 58.37 us ± 1 % | -49.3 % | < 0.001 |
| Content-addressed, 15 threads | 13.88 us ± 3 % | 9.44 us ± 8 % | -32.0 % | < 0.001 |
| Single-owner, 15 threads | 15.32 us ± 9 % | 10.86 us ± 8 % | -29.1 % | < 0.001 |
| **All four (geometric mean)** | 39.38 us | 21.96 us | **-44.3 %** | |

**Table: allocations per repeat delivery, same runs (identical in every run)**

| Arm | Off: allocations, bytes | On: allocations, bytes | Change |
|---|---|---|---|
| Content-addressed | 357, 42.5 KiB | 297, 39.4 KiB | -60 allocations, -7.4 % bytes |
| Single-owner | 383, 48.5 KiB | 323, 45.3 KiB | -60 allocations, -6.5 % bytes |

**Reading (inference from the figures above):**

- Sequentially the fast path removes about 59 us from a content-addressed
  repeat and 57 us from a single-owner one: the stamp recovery, the no-op
  put and the receipt signature. The single-owner chunk keeps its SOC
  signature recovery in `soc.FromChunkValidate`, which runs before the store
  path and is not touched, so its remaining time is higher.
- The 15-thread figures are wall time per delivery over 15 threads, so CPU
  time per delivery is roughly 15 times larger: the saving of 4.4 us of wall
  time per delivery is about 66 us of CPU, in line with the sequential
  saving. The relative saving is smaller because other per-delivery costs
  (stream, protobuf, chunk hashing) share the threads.
- 60 fewer allocations per repeat, about 17 %, reduce garbage collection
  work in the same proportion as their share of the allocations; the bench
  run reads GC time directly.
- The spec's negative-result threshold (less than 30 % saved on the
  sequential content-addressed repeat) is not met: the saving is 60.5 %.

## Setting off against the base branch

The setting off must cost nothing. `BenchmarkHandlerRepeat/{cac,soc}/tracker_on`
of #967, with the same method: one binary from the base branch
(`feat/967-abuse-counters` plus the spec) and one from this branch, setting
off, interleaved, ten runs each.

**Table: pushsync handler on the repeat path, base branch against this branch with the setting off, development machine (Apple M5 Pro), local, ten interleaved runs per arm**

| Arm | Base | This branch, off | Change | p |
|---|---|---|---|---|
| Content-addressed, sequential | 98.01 us ± 1 % | 98.05 us ± 1 % | not significant | 0.35 |
| Single-owner, sequential | 114.7 us ± 1 % | 115.4 us ± 1 % | not significant | 0.063 |

Allocations and bytes per delivery are identical (357 and 383 allocations).

## Signature cache memory

`TestReceiptCacheMemory` (`pkg/pushsync/fastpath_internal_test.go`) fills
the cache with twice its bound and reads the heap after two collections:
16,384 entries keep 4.22 MB, 257 bytes per entry, against the spec's gate of
6 MB. Development machine, one run; the figure depends only on the data
structures, not on the machine.

## Tests and mutation checks

The tests listed in the spec are in `pkg/pushsync/fastpath_test.go`,
`fastpath_internal_test.go`, `handler_fastpath_fuzz_test.go`,
`pkg/postage/stamp_bucketindex_test.go` and
`cmd/bee/cmd/repeat_fast_path_test.go`. The fuzz target
`FuzzHandlerDeliveryFastPath` delivers each input twice with the setting on;
it ran for 60 s (about 1.3 million executions) without a finding.

Each mutation below was applied, checked to be applied and to compile, and
run against the tests; every one fails at least one test.

**Table: mutation checks on the fast-path guards**

| Mutation | Caught by |
|---|---|
| Batch lookup ignored (a missing batch accepted) | `TestRepeatFastPathFallsBack/batch_gone`, `/batch_lookup_error`, `TestRepeatFastPathNilBatch` |
| Bucket and index check dropped | `TestRepeatFastPathFallsBack/index_no_longer_fits_the_batch`, `/bucket_no_longer_fits_the_batch` |
| Reserve condition dropped (fast path without `ReserveContains`) | `TestRepeatFastPathForwardedRepeat`, `RadiusChange`, `SOC`, `FallsBack` |
| No cache fill on the full path | `TestRepeatFastPathRepeatIsCheap`, `RadiusChange`, `SOC` |
| Cache never read | the same three |
| Fast-path counter not incremented | six tests including the fuzz seeds |
| Reserve lookup error treated as a hit | `TestRepeatFastPathFallsBack/reserve_lookup_error` |
| Fast path skips the debit | `TestRepeatFastPathRepeatIsCheap`, `SameBytesAsFullPath` |
| Fast path sends the radius of the first answer | `TestRepeatFastPathRadiusChange`, `SameBytesAsFullPath` |
| Turning the setting off does not clear it | `TestRepeatFastPathOff` |
| `CheckBucketIndex` without the index check | `TestCheckBucketIndexMatchesValid`, `TestStamperStamping/invalid_index`, `FallsBack/index_...` |
| `CheckBucketIndex` without the bucket check | `TestCheckBucketIndexMatchesValid`, `TestStamperStamping/bucket_mismatch`, `FallsBack/bucket_...` |

**The stamp-hash match in the real reserve.** The fast path skips the
signature check only because `storer.DB.ReserveContains` matches the stamp
hash, so a stamp that differs from the stored one in any byte, including only
its signature, is not found. The review of the first round showed that this
was tested only against the test double: a mutation that made
`ReserveContains` match on address and batch alone (through
`chunkstamp.LoadWithBatchID`) left `pkg/storer` and `pkg/pushsync` passing.
Two tests now cover it:

- `TestReserveContains` (`pkg/storer/reserve_contains_test.go`) asks for the
  stored chunk's address and batch with a stamp that has the same index and
  timestamp and another signature, and expects false.
- `TestRepeatFastPathRealReserve` (`pkg/pushsync/fastpath_test.go`) runs the
  handler against a real in-memory `storer.DB` with real stamp validation, as
  the benchmark does, for a content-addressed and a single-owner chunk: a
  repeat with the stored stamp is a fast-path answer; the same chunk with a
  stamp that differs only in its signature takes the full path and is refused
  with "invalid stamp", and the fast-path and reserve-match counters do not
  move.

With the mutation applied again, both fail: `TestReserveContains` reports
"stamp with another signature: has true", and both subtests of
`TestRepeatFastPathRealReserve` report "stamp with another signature got a
receipt". The test double's `FallsBack/same_address,_another_stamp` and
`/same_address_and_batch,_same_index_and_timestamp,_another_signature` cases
stay; they check the handler, not the reserve.

**Table: mutations added after the first review**

| Mutation | Caught by |
|---|---|
| `storer.DB.ReserveContains` matches on address and batch only (`chunkstamp.LoadWithBatchID`) | `TestReserveContains`, `TestRepeatFastPathRealReserve/cac`, `/soc` |
| The node turns the fast path on whatever the setting (`repeatFastPathBatches` ignores `on`) | `TestRepeatFastPathBatches` (`pkg/node/repeatfastpath_test.go`) |

The benchmark also checks its own arms: in the "on" arm every timed delivery
must be counted in `bee_pushsync_repeat_fast_path_total`, in the "off" arm
none (`checkFastPathArm`), so a run cannot silently measure the wrong path.

## Bench run (not yet done)

Needs the abuse client of #968. Method as in the spec: `bench-1`, the client
re-pushing chunks already in the reserve with their stamps at a fixed rate,
setting off and on, three runs each, reported with the spread. Per run:

**Table: Prometheus expressions for the bench report**

| Signal | Expression |
|---|---|
| CPU seconds per 1,000 repeats | `1000 * increase(process_cpu_seconds_total[10m]) / increase(bee_pushsync_repeat_held_total[10m])` |
| Fast-path answers per second | `rate(bee_pushsync_repeat_fast_path_total[10m])` |
| Repeats that fell back to the full path | `increase(bee_pushsync_repeat_held_total[10m]) - increase(bee_pushsync_repeat_fast_path_total[10m])` |
| Signatures per second | `rate(bee_pushsync_receipts_signed_total[10m])` |
| GC time | `rate(go_gc_duration_seconds_sum[10m])` |

The honest baseline of #968 is run with the setting on as well; it must stay
within the spread of its runs with the setting off.
