# Results: prefix placement, Phase -1 step A

Issue: [#889](https://github.com/crtahlin/wasp/issues/889), epic
[#888](https://github.com/crtahlin/wasp/issues/888). Spec: [spec.md](spec.md).
Method: [measurement.md](measurement.md).

## Outcome

**Step A part of the Phase 0 decision: Go.** At doubling 3 (extrapolated), the
model predicts that the whole-neighbourhood sort misses both sample budgets
(520 s and 210 s) at every drive parameter, and that the prefix layout fits
both at every parameter. The spec's full Go also needs step B
([#890](https://github.com/crtahlin/wasp/issues/890)) to agree with these
request counts and sizes within about 20%; step B has not run yet.

All times below are estimates from the drive model, not measurements on a
mechanical drive. The main tables use the datasheet values of the drive the
spec names (see "Drive parameters"); the run with the analyzer's default
parameter range gave the same decision and is kept at the end.

## Input

One index copy and one shard-file map, taken on 2026-12-11 from bench-2 with
the node stopped for 3 seconds (10:03:38 to 10:03:41 CET):

- build: wasp v0.1.6-rc.1 (`ae3046f5`), pebble index;
- reserve-capacity-doubling 0, storage radius 10, committed depth 10;
- reserve size 4,057,030 chunks; chunks within the radius 2,348,354
  (measured, `/status` before the stop);
- index copy 2.2 GB, shard-file map 2,544 lines (measured).

The neighbourhood analysed is the node's own, at depth 10. The report was
produced with `-hide-prefix`; no address is recorded here (rule 10). The index
copy and the map stay outside the repository.

The analysis read 2,348,458 chunkBin entries in the neighbourhood, for
2,332,442 distinct chunks in 247 batches (calculated from the copy). The
batch-balance filter is not applied, so the counts are an upper bound.

## Drive parameters

From the OEM specification of the Ultrastar DC HC510 (formerly He10),
model HUH721008ALE600, 8 TB. The specification gives no full-stroke seek and no
inner-edge rate; those two stay assumptions.

**Table: drive model parameters used for the main tables**

| Parameter | Fast end | Slow end | Basis |
|---|---|---|---|
| Spindle speed | 7,200 rpm | 7,200 rpm | datasheet |
| Track-to-track seek, read | 0.22 ms | 0.25 ms | datasheet, typical and max |
| Average seek, read | 8.0 ms | 10.0 ms | datasheet, typical and max |
| Full-stroke seek | 16 ms | 20 ms | assumption, twice the average |
| Outer-edge transfer rate | 225 MB/s | 225 MB/s | datasheet, typical sustained rate of the 8 TB model |
| Inner-edge transfer rate | 112 MB/s | 112 MB/s | assumption, half the outer rate |

The datasheet's command overhead (0.2 ms per read) is not modelled.

## Modelled sample time

Each range runs from the fast parameter set to the slow one, with the index
allowance from the spec added. Doubling 0 is the measured store with its real
FIEMAP mapping; doublings 1 to 3 scale the measured offsets (extrapolated, as
the spec describes).

**Table: modelled sample time per read strategy and doubling, bench-2
neighbourhood, HUH721008ALE600 datasheet parameters (estimate)**

| Doubling | Unsorted | Capped sort | Whole sort | Prefix layout |
|---|---|---|---|---|
| 0, measured, FIEMAP mapping | 2.6 h to 2.7 h | 256 s to 275 s | 103 s to 120 s | 50 s to 55 s |
| 1, extrapolated | 3.0 h to 3.3 h | 454 s to 473 s | 179 s to 195 s | 51 s to 56 s |
| 2, extrapolated | 3.0 h to 3.5 h | 13.8 min to 14.1 min | 352 s to 368 s | 51 s to 56 s |
| 3, extrapolated | 3.1 h to 3.7 h | 24.1 min to 24.5 min | 11.5 min to 11.8 min | 51 s to 56 s |

**Table: the same, with the analyzer's default parameter range (average seek 4
to 8 ms, outer rate 250 to 150 MB/s, other values assumed) (estimate)**

| Doubling | Unsorted | Capped sort | Whole sort | Prefix layout |
|---|---|---|---|---|
| 0, measured, FIEMAP mapping | 2.7 h to 3.1 h | 237 s to 383 s | 95 s to 165 s | 45 s to 77 s |
| 1, extrapolated | 3.1 h to 3.7 h | 417 s to 11.2 min | 162 s to 282 s | 47 s to 78 s |
| 2, extrapolated | 3.1 h to 3.8 h | 12.7 min to 20.0 min | 318 s to 539 s | 47 s to 78 s |
| 3, extrapolated | 3.1 h to 4.0 h | 22.5 min to 34.9 min | 10.4 min to 17.6 min | 47 s to 79 s |

**Table: fit against the two sample budgets at doubling 3 (estimate)**

| Strategy | Fits 520 s | Fits 210 s |
|---|---|---|
| Whole sort | no, at every parameter | no, at every parameter |
| Prefix layout | yes, at every parameter | yes, at every parameter |

What the numbers say:

- On this single node at doubling 0, the whole-neighbourhood sort already fits
  both budgets (103 s to 120 s). Prefix placement roughly halves that, but it
  is not needed at doubling 0.
- The whole sort's cost grows with the store, because the wanted chunks spread
  over more of the drive: it still fits both budgets at doubling 1, misses
  210 s at doubling 2, and misses both at doubling 3.
- The prefix layout stays at about 51 s to 56 s at every doubling, because it
  reads 576 runs of about 16 MiB whatever the size of the store
  (calculated).
- The capped sort (today's `sampler-sort-window` at its cap) misses 210 s from
  doubling 0 and 520 s from doubling 2.
- The datasheet values narrow the ranges but do not change the decision.

## Read sequences

**Table: read sequence at doubling 0, measured FIEMAP mapping (calculated from
the index copy)**

| Strategy | Requests | Cached reads | Device requests | Shard switches |
|---|---|---|---|---|
| Unsorted | 2,348,458 | 261,333 | 2,087,445 | 2,344,435 |
| Capped sort | 2,348,458 | 211,919 | 2,136,837 | 95 |
| Whole sort | 2,348,458 | 96,506 | 2,252,210 | 31 |
| Prefix layout | 576 | 0 | 576 | 31 |

At doublings 1 to 3 every strategy except the prefix layout has 2,332,442
device requests: only the 16,016 repeat reads of chunks with several stamps
stay cached once the offsets are scaled apart (calculated).

The simulated prefix layout used 17 prefix groups and 1,120 extents, and read
through 168.2 KiB of gaps in total (calculated).

## Limits

- **Model, not measurement.** No mechanical drive was used. The full-stroke
  seek and the inner-edge transfer rate are assumptions; the other drive
  values come from the HUH721008ALE600 specification. Command overhead is not
  modelled.
- **One node, one neighbourhood.** The doublings above 0 are extrapolated from
  this one store by scaling offsets; no doubling 1, 2 or 3 store was measured.
- **Prefix column is optimistic.** Reserve chunks first stored as cache keep
  their misc slot in the real design and are read through the locked path
  (spec, Rule 0); the simulation places every chunk within the radius in its
  group.
- **Unsorted column is optimistic.** The cache model assumes every page read
  earlier in the sample stays cached. The unsorted column does not feed the
  decision.
- **Step B pending.** The decision above is the step A part only.

## Next

Step B and C ([#890](https://github.com/crtahlin/wasp/issues/890)): trace real
`/rchash` samples on a bench node and compare the request counts and sizes with
this analysis; cap the bench SSD with `io.max` for the cloud-volume case.
