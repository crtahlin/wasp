# Results: prefix placement, Phase -1 steps A to C

Issues: [#889](https://github.com/crtahlin/wasp/issues/889) (step A) and
[#890](https://github.com/crtahlin/wasp/issues/890) (steps B and C), epic
[#888](https://github.com/crtahlin/wasp/issues/888). Spec: [spec.md](spec.md).
Method: [measurement.md](measurement.md).

## Outcome

**Step A part of the Phase 0 decision: Go.** At doubling 3 (extrapolated), the
model predicts that the whole-neighbourhood sort misses both sample budgets
(520 s and 210 s) at every drive parameter, and that the prefix layout fits
both at every parameter. The spec's full Go also needs step B
([#890](https://github.com/crtahlin/wasp/issues/890)) to agree with these
request counts and sizes within about 20%.

**With steps B and C: Go, uncertain.** The block trace does not agree with the
model: the kernel's readahead turns the sampler's 4 KiB reads into 89% to 98%
fewer requests that are 22 to 130 times larger (measured on bench-2's SSD). By
the spec's rule the result counts as "Go, uncertain" until the model is
rebuilt on the traced sequence; see "What steps B and C mean for the Phase 0
decision". The cloud-volume claim stays in the spec (step C).

**Gain by device class (step C extension, fio, doubling 0).** Reading the
emulated prefix pattern instead of the sorted patterns was 1.7x to 2.3x faster
on bench-2's SSD with buffered reads, about 10x under the cloud-volume cap and
about 123x under the rough mechanical-drive cap (measured); see "Where prefix
placement helps, by device class". NVMe was not measured.

All times in the step A sections below are estimates from the drive model, not
measurements on a mechanical drive; steps B and C label each number. The main
tables use the datasheet values of the drive the spec names (see "Drive
parameters"); the run with the analyzer's default parameter range gave the same
decision and is kept at the end.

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

## Step B: block trace

Issue [#890](https://github.com/crtahlin/wasp/issues/890). Method:
[measurement.md](measurement.md), "Steps B and C".

**Setup (measured, 2026-12-11, bench-2).** wasp v0.1.6-rc.1 (`ae3046f5`),
pebble index, storage radius 10, committed depth 10, doubling 0, 2,348,603 to
2,348,691 chunks in the neighbourhood during the runs, 8 cores, 15 GiB RAM,
one virtio block volume (the bench's SSD) with `read_ahead_kb` 8192 and
`max_sectors_kb` 4096, 8 sampler readers. `/rchash` on the node's own
neighbourhood at depth 10, cold page cache before every run. All 18 `/rchash`
runs of steps B and C gave the same sample hash. `blktrace` was installed on
bench-2 for this step.

**Table: traced reads of one `/rchash` sample, bench-2, SSD, no cap
(measured)**

| Window | Run | Wall time | Requests to sharky | Bytes from sharky | Mean request | Median, p90, p99 request | Bios to sharky | Requests to other files | Reads in flight while busy |
|---|---|---|---|---|---|---|---|---|---|
| 0 | 1 | 45.8 s | 237,992 | 24.80 GiB | 109.3 KiB | 8, 80, 4,096 KiB | 242,866 | 29,685 | 15.6 |
| 0 | 2 | 43.7 s | 223,593 | 24.74 GiB | 116.0 KiB | 8, 88, 4,096 KiB | 229,412 | 15,400 | 17.1 |
| 0 | 3 | 42.9 s | 211,721 | 24.77 GiB | 122.7 KiB | 8, 96, 4,096 KiB | 217,204 | 8,026 | 18.9 |
| 0 | spread | 2.9 s (6.6%) | 26,271 (11.7%) | 0.06 GiB (0.2%) | 13.4 KiB (11.6%) | | | | |
| 1,048,576 | 1 | 67.4 s | 48,892 | 32.35 GiB | 693.8 KiB | 8, 4,096, 4,096 KiB | 96,885 | 40,112 | 2.5 |
| 1,048,576 | 2 | 63.4 s | 51,125 | 33.26 GiB | 682.1 KiB | 8, 4,096, 4,096 KiB | 113,013 | 12,051 | 2.3 |
| 1,048,576 | 3 | 64.2 s | 52,900 | 33.03 GiB | 654.8 KiB | 8, 4,096, 4,096 KiB | 113,884 | 7,969 | 2.3 |
| 1,048,576 | spread | 3.9 s (6.1%) | 4,008 (7.9%) | 0.91 GiB (2.8%) | 39.0 KiB (5.8%) | | | | |

"Requests" are the requests issued to the device (blktrace D events, after
merging); "bios" are the reads submitted to the block layer (Q events, before
merging). "Other files" are reads outside the shard files' extents, mostly the
index; they were 272 to 429 MiB per run. The spread is the largest minus the
smallest of the three runs, and that difference as a share of the mean.

**Table: analyzer prediction for the same neighbourhood (calculated from an
index copy taken at 10:24 CET, between the window-0 and the capped runs, FIEMAP
mapping)**

| Strategy | Device requests | Device bytes | Mean request | Median, p90, max request |
|---|---|---|---|---|
| Unsorted (window 0) | 2,087,540 | 10.61 GiB | 5.3 KiB | 4, 8, 12 KiB |
| Capped sort (window 1,048,576) | 2,136,965 | 10.61 GiB | 5.2 KiB | 4, 8, 12 KiB |

**Table: trace against the analyzer, mean of three runs (calculated)**

| Window | Requests, traced / predicted | Mean request, traced / predicted | Bytes, traced / predicted |
|---|---|---|---|
| 0 | 224,435 / 2,087,540 (-89%) | 116.0 / 5.3 KiB (22x) | 24.77 / 10.61 GiB (2.3x) |
| 1,048,576 | 50,972 / 2,136,965 (-98%) | 676.9 / 5.2 KiB (130x) | 32.88 / 10.61 GiB (3.1x) |

**Verdict: the trace and the model disagree, far outside the spec's 20%.** The
kernel does not issue one small read per chunk. Its readahead turns the
sampler's 4 KiB reads into fewer, larger requests that read about 2.3 (window
0) to 3.1 (capped) times the wanted bytes. Almost all requests (more than
99.9%) carry the readahead flag, and the largest are 4 MiB, the device's
`max_sectors_kb`.

**Replay through the drive model.** The traced sharky requests, in their issue
order, through the same HUH721008ALE600 model as step A (`layoutanalyzer
-trace`, datasheet parameters):

**Table: modelled I/O time of the traced requests, HUH721008ALE600 datasheet
parameters (estimate)**

| Window | Run | 1 outstanding, fast to slow | Queue 8, fast to slow | Analyzer's prediction for the same strategy (FIEMAP) |
|---|---|---|---|---|
| 0 | 1 | 16.9 to 17.3 min | 15.8 to 16.0 min | 2.6 h to 2.7 h |
| 0 | 2 | 16.3 to 16.6 min | 15.3 to 15.5 min | |
| 0 | 3 | 15.5 to 15.8 min | 14.5 to 14.7 min | |
| 1,048,576 | 1 | 228 s to 229 s | 229 s to 230 s | 251 s to 255 s |
| 1,048,576 | 2 | 232 s to 233 s | 234 s | |
| 1,048,576 | 3 | 232 s to 233 s | 234 s to 235 s | |

What this shows:

- For the capped sort, the modelled time of the traced requests is within
  about 10% of the analyzer's time (calculated), although the counts differ by
  98%. Both end up as a forward sweep over the shard files, and the time is
  then the transfer of the span, whatever the request sizes.
- For window 0, the model overstates the time about tenfold, because it
  charges a seek for every chunk that readahead already brought into memory.
- The capped sort read about 33 GiB, more than the 18.4 GiB of shard files.
  Hypothesis: each of the three sorted windows sweeps the shard files once,
  and readahead pages of one sweep are evicted (15 GiB RAM) before the next
  sweep needs them. The fio replay below is consistent with it (buffered, the
  capped pattern read 34.5 to 35.0 GB from the device, the whole sort 19.9
  GB), but it was not checked directly.
- On this SSD the capped sort took 63 s to 67 s and window 0 took 43 s to 46 s
  (measured): sorting read more bytes with about 2.3 reads in flight, against
  16 to 19 for window 0.

**What the model would need.** To predict requests and not only the sweep
time, the analyzer would have to model the kernel's readahead (sequential
detection on the shard file that all readers share, the window growing up to
`read_ahead_kb`, requests split at `max_sectors_kb`), a page cache of the
host's size with eviction, and the sampler's real concurrency. These depend on
the host: an operator's mechanical-drive host may run the kernel default
`read_ahead_kb` of 128 KiB and more or less RAM than the store.

**Limit.** This is an SSD trace: on a slow device fewer reads are in flight,
and the readahead pattern can differ (step C below traces the capped runs and
shows the same request sizes under the caps).

## Step C: capped reads

**Trial: what `io.max` counts (measured).** `fio` in a separate transient
scope capped at 100 reads per second, 15 s per pattern, reading one shard file
read-only:

**Table: `io.max` trial, `riops` 100 (measured)**

| Pattern | fio reads per second | fio throughput | Device requests per second, after merging | Merges per second |
|---|---|---|---|---|
| 4 KiB direct, queue depth 32 | 100 | 402 KiB/s | 36 | 158 |
| 1 MiB direct, queue depth 1 | 50 | 51,578 KiB/s | 126 | 61 |
| 4 KiB buffered (readahead) | 7,565 | 30,260 KiB/s | 47 | 162 |

The cap counts bios as they are submitted, before the block layer merges them:
the 4 KiB direct reads were held at 100 per second although the device saw
only 36 merged requests per second. A 1 MiB direct read counted as two, and a
large readahead bio counts as one. In the bee runs below, the bios per second
under the 150 cap were 135 to 149 (calculated from the traces), so the
mechanical-drive cap bound on bios, and the cloud cap bound on bandwidth.

**Table: `/rchash` wall time under `io.max` caps, bench-2 (measured)**

| Cap | Window | Run 1 | Run 2 | Run 3 | Spread | Bound by (calculated from the traces) |
|---|---|---|---|---|---|---|
| none (step B) | 0 | 45.8 s | 43.7 s | 42.9 s | 2.9 s (6.6%) | |
| none (step B) | 1,048,576 | 67.4 s | 63.4 s | 64.2 s | 3.9 s (6.1%) | |
| 3,000 IOPS, 125 MB/s | 0 | 264.3 s | 266.9 s | 251.7 s | 15.2 s (5.8%) | bandwidth, 108 to 112 MB/s, 27 to 30 GB read |
| 3,000 IOPS, 125 MB/s | 1,048,576 | 303.3 s | 304.6 s | 301.2 s | 3.4 s (1.1%) | bandwidth, 117 to 119 MB/s, 36 GB read |
| 150 IOPS, 200 MB/s | 0 | 1,807.2 s | 1,968.1 s | 1,858.7 s | 160.8 s (8.6%) | bios, 148 to 149 per second |
| 150 IOPS, 200 MB/s | 1,048,576 | 830.8 s | 899.2 s | 909.1 s | 78.3 s (8.9%) | bios, 135 to 142 per second |

All runs returned HTTP 200. The first window-0 run under the 150 cap overlapped
with a `/rchash` call that was not part of this work (depth 9, 12:03 to 12:10
CET, 636,072 chunks), which shared the node's cap; that run was still the
fastest of the three. The traces under the caps show the same request sizes as
step B (window 0: median 8 KiB, mean 115 to 140 KiB; capped: p90 4 MiB). The
window-0 runs under the 150 cap took slightly over 30 minutes each; all three
were run.

**Cloud-volume case.** The spec drops the cloud-volume claim if the whole sort
fits the budget under the 3,000-IOPS cap at doublings 0 to 3. The node has no
whole sort, so it was not measured. At doubling 0 both measured orders fit 520
s and miss 210 s, and both are bound by the 125 MB/s, because readahead reads
2.4 to 3.1 times the wanted bytes (calculated). At doubling 3 a sweep over a
store eight times larger, if readahead again reads the span, is about 158 GB at
125 MB/s, about 1,260 s (estimate); without readahead the 2.33 million requests
take at least 778 s at 3,000 per second (calculated). **The cloud-volume claim
is not dropped**: at doubling 0 the 210 s budget is already missed (measured),
and at doubling 3 the whole sort is estimated to miss 520 s; no doubling-3
store was measured.

**Mechanical-drive cap (indicative only).** A cap has no seek time. Under it
the capped sort took 13.8 to 15.2 min and window 0 30.1 to 32.8 min (measured),
both far over 520 s at doubling 0.

## Step C extension: read patterns replayed with fio

Method: [measurement.md](measurement.md), "Step C extension". The patterns come
from the same index copy as step B. The sorted patterns read the real offsets;
**the prefix pattern is an emulation for SSDs only**: the analyzer's 576 run
reads (7.4 to 16.4 MiB, 9.80 GB in total) placed at their simulated offsets in
the existing shard files, one read outstanding. It says nothing about a
mechanical drive, where the position of the runs decides the time.

Direct reads of the sorted patterns are 2,348,652 reads widened to whole 4 KiB
pages, 18.83 GB; buffered reads are the unaligned chunk reads, 9.21 GB
(calculated from the I/O logs). The node kept running without a cap; its reads
during each run were at most 3.7 MB without a cap and at most 0.53 GB under
the caps (measured, `/proc/<pid>/io`), except in the runs marked below.

**Table: fio replay wall time, bench-2 SSD, no cap (measured)**

| Pattern | I/O | Run 1 | Run 2 | Run 3 | Mean | Spread |
|---|---|---|---|---|---|---|
| Whole sort, depth 8 | direct | 213.6 s | 213.6 s | 223.8 s | 217.0 s | 10.2 s (4.7%) |
| Capped sort, depth 8 | direct | 150.1 s | 150.8 s | 167.2 s | 156.0 s | 17.1 s (11.0%) |
| Prefix emulation, depth 1 | direct | 9.9 s | 8.6 s | 19.7 s | 12.8 s | 11.1 s (87%) |
| Whole sort, depth 8 | buffered | 16.2 s | 35.7 s | 15.3 s | 22.4 s | 20.4 s (91%) |
| Capped sort, depth 8 | buffered | 29.8 s | 28.8 s | 28.4 s | 29.0 s | 1.5 s (5.1%) |
| Prefix emulation, depth 1 | buffered | 12.7 s | 12.6 s | 13.2 s | 12.8 s | 0.7 s (5.1%) |

The two large spreads come from one slow run each, with the node reading less
than 1 MB during them, so the shared volume, not the node, is the likely cause
(hypothesis). Buffered, the device read 19.9 GB for the whole sort and 34.5 to
35.0 GB for the capped sort (measured, `/proc/diskstats`), the same pattern
as the sampler's traces in step B: readahead reads the shard files once for
the whole sort and about three times for the three capped windows.

**Table: fio replay wall time under the cloud-volume cap, 3,000 IOPS and 125
MB/s, direct reads (measured)**

| Pattern | Run 1 | Run 2 | Run 3 | Mean | Spread | Bound by |
|---|---|---|---|---|---|---|
| Whole sort, depth 8 | 802.9 s | 802.2 s | 821.0 s | 808.7 s | 18.8 s (2.3%) | 3,000 reads per second |
| Capped sort, depth 8 | 784.8 s | 801.2 s | 838.3 s | 808.1 s | 53.5 s (6.6%) | 3,000 reads per second |
| Prefix emulation, depth 1 | 78.9 s | 78.9 s | 78.9 s | 78.9 s | 0.0 s (0.0%) | 125 MB/s |

The whole-sort runs in the table are the second to fourth. The first, 1,022.2
s, is left out: during it a `/rchash` call that was not part of this work ran
on the node (at depth 9, 15:10 to 15:11 CET) and read 28.4 GB.

**Table: fio replay wall time under the mechanical-drive cap, 150 IOPS and 200
MB/s, direct reads (measured)**

| Pattern | Run 1 | Run 2 | Run 3 | Mean | Spread | Bound by |
|---|---|---|---|---|---|---|
| Whole sort, depth 8 | 15,669.3 s (4.35 h) | not run | not run | | | 150 reads per second |
| Capped sort, depth 8 | stopped at 1,800 s | not run | not run | | | 150 reads per second |
| Prefix emulation, depth 1 | 127.4 s | 127.4 s | 127.4 s | 127.4 s | 0.0 s (0.0%) | 150 bios per second |

One run took more than 30 minutes, so the whole sort was run once. The capped
sort was stopped by fio's `--runtime` after 1,800 s, having read 269,895 of its
2,348,652 reads at 149.9 per second (measured); at that rate the whole pattern
takes about 15,664 s, 4.35 h (calculated). Under this cap the order of the
reads does not matter, so both sorts take the read count divided by 150. A 16
MiB direct read reaches the block layer as about 32 bios (18,500 to 20,000
device requests per prefix run, measured), so the prefix pattern is bound by
the same 150 per second. During the whole-sort run two `/rchash` calls that
were not part of this work ran on the node (depth 9, at 18:12 and 21:14 CET)
and read 47.0 GB in total, uncapped; the run took 0.1% longer than 2,348,652 /
150 (calculated).

**Table: speedup of the prefix emulation, ratio of mean wall times
(calculated)**

| Condition | I/O | Against the whole sort | Against the capped sort (today's default at the window cap) |
|---|---|---|---|
| No cap | direct | 17.0x | 12.2x |
| No cap | buffered | 1.7x | 2.3x |
| Cloud-volume cap | direct | 10.3x | 10.2x |
| Mechanical-drive cap | direct | 123x | 123x (capped sort extrapolated) |

With the slow outlier runs left out, the uncapped ratios are 21.5x and 15.2x
(direct) and 1.3x and 2.3x (buffered), from the medians (calculated).

**Table: does the whole sort's read time fit the sample budgets? (measured
read time only; the sampler adds the index walk and hashing)**

| Condition | I/O | Whole sort | Fits 210 s | Fits 520 s |
|---|---|---|---|---|
| No cap | direct | 213.6 s to 223.8 s | no | yes |
| No cap | buffered | 15.3 s to 35.7 s | yes | yes |
| Cloud-volume cap | direct | 802.2 s to 821.0 s | no | no |
| Mechanical-drive cap | direct | 15,669.3 s, one run | no | no |

## Where prefix placement helps, by device class

All of this is for one neighbourhood at doubling 0 on bench-2 (2.35 million
chunks, 9.8 GB wanted).

- **SSD, no cap (bench-2's volume, measured).** With buffered reads, as the
  sampler does them, the prefix pattern is 1.7x faster than the whole sort and
  2.3x faster than the capped sort (fio). Every pattern fits both budgets; the
  measured `/rchash` took 43 s to 67 s. Prefix placement brings little here.
  With direct reads, where readahead cannot help, it is 17x and 12x faster.
- **Cloud volume, 3,000 IOPS and 125 MB/s (measured with a cap).** One read
  per chunk is bound by the IOPS: about 800 s for either sort, missing both
  budgets, against 79 s for the prefix pattern, about 10x. The sampler's own
  buffered reads did better than direct reads because readahead merges them
  (`/rchash` 252 s to 305 s, step C), but still missed 210 s. Of the SSD-class
  conditions, this is where prefix placement helps most.
- **Mechanical-drive cap, 150 IOPS and 200 MB/s (measured with a cap,
  indicative only).** One read per chunk at 150 per second takes 4.35 h for
  either sort, against 127 s for the prefix pattern, about 123x. A cap has no
  seek, so this shows the cost of the request count alone; the step A drive
  model and the mechanical-drive bullet below cover position.
- **NVMe.** Not measured here.
- **Mechanical drive, from the step A model (estimate, HUH721008ALE600
  datasheet).** At doubling 0 the whole sort takes 103 s to 120 s and the
  prefix layout 50 s to 55 s (about 2x); at doubling 3 the whole sort takes
  11.5 to 11.8 min and the prefix layout 51 s to 56 s (12x to 14x), and only
  the prefix layout fits the budgets. Step B shows that the model's request
  counts are not what the kernel issues (see "Step B"); the sweep times agree
  within about 10%.

## What steps B and C mean for the Phase 0 decision

- Step A's call was Go. The spec's full Go also needs step B to agree within
  about 20%, and it does not: requests differ by 89% to 98% and sizes by 22 to
  130 times.
- By the spec's rule ("Model and trace disagree"), the result counts as **Go,
  uncertain** until the model is rebuilt on the traced sequence, and Phase 0
  goes ahead on that basis.
- Hypothesis, to be checked by that rebuild: the decision itself does not
  change. Readahead makes the sorted sample a sweep over the shard files, and
  the traced capped sweep costs what step A predicted within about 10%. At
  doubling 3 a whole-sort sweep over 147 GiB at the datasheet's 112 to 225
  MB/s is about 700 s to 1,400 s (estimate), still over both budgets, and the
  prefix layout's 576 runs of 16 MiB do not depend on readahead.
- The cloud-volume claim stays in the spec (see above).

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
- **Step B disagrees.** The request counts and sizes above are the model's,
  without readahead; see "Step B".

## Next

Rebuild the request model on the traced sequences (readahead, page cache of
the host's size, real concurrency), as the spec requires when model and trace
disagree, and take the Phase 0 decision on that.
