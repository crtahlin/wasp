# Prefix placement: measurement method, Phase -1 step A

Issue: [#889](https://github.com/crtahlin/wasp/issues/889), part of the epic
[#888](https://github.com/crtahlin/wasp/issues/888). Spec:
[spec.md](spec.md), section "Measurement", "Phase -1", step A.

This document fixes the method of step A. It holds no results: no index copy
has been analysed yet. The results and the Go or No-go call go into
`results.md` once real bench indexes have been run through the tool.

Labels for numbers, as in the spec: **measured** (recorded on a bench node),
**calculated** (arithmetic on code constants or measured numbers),
**estimate** (a device figure or an assumption), and **assumption** (a model
parameter chosen for this method, to be replaced by a datasheet or a
measurement).

## What step A answers

Step A predicts, without a mechanical drive, how long the classic reserve
sample's reads would take on one, for four ways of ordering the reads. It
uses the real positions of a bench node's chunks, taken from a copy of its
index, and a service-time model of a 7,200 rpm drive. The prediction is an
estimate. Step B (block traces) checks the request counts and sizes against
what the sampler really issues, and only both together give the spec's Go or
No-go call for Phase 0.

## The tools

Two programs, both under `docs/experiments/prefix-placement/`, both outside
the node binary:

| Tool | Runs on | Does |
|---|---|---|
| `fiemapdump` | the bench node, Linux only | Records where each shard file sits on the block device, with the FIEMAP ioctl. Read-only. |
| `layoutanalyzer` | any machine, for example a laptop | Reads a copy of the index, builds the read sequences, models the drive, prints the report. Opens the copy read-only. |

The analyzer reads the index through `pkg/storer/layoutscan`, a small
read-only package that uses the storer's own item types for `chunkBin` and
`retrievalIdx`, so the key and value formats are the node's. The node does not
import it.

Build both from the repository root:

```bash
go build -o layoutanalyzer ./docs/experiments/prefix-placement/layoutanalyzer
GOOS=linux GOARCH=amd64 go build -o fiemapdump ./docs/experiments/prefix-placement/fiemapdump
```

## Taking the inputs on a bench node

The index copy and the shard-file map must describe the same moment. A copy
of a shard file has a different physical layout from the original, so the map
is always taken from the live shard files, never from a copy.

1. Record the node's state for the run notes: overlay address, storage radius,
   committed depth, `reserve-capacity-doubling`, reserve size, and the bee
   version. These go into `results.md` in a form that passes rule 10 (no
   overlay or other address in the repository; name the node by its role, for
   example `bench-1`).
2. Stop the node and wait until the process has exited.
3. Copy the index directory: `<datadir>/localstore/indexstore`, including its
   `.storage-engine` marker. About 2.2 to 2.3 GB at doubling 0 (measured on
   2026-12-10, see the spec), about 4.2 to 8.6 GB at doubling 1 or 2
   (calculated in the spec).
4. Without starting the node, run
   `fiemapdump <datadir>/localstore/sharky > shards.fiemap`. If
   `localstore/sharky` is a symbolic link, pass the link; the files it opens
   are the real ones. The tool asks the filesystem to write out each file's
   pending data first (`FIEMAP_FLAG_SYNC`), so that data still waiting in the
   page cache after the node stopped has its final position on the device.
5. Start the node again.
6. Move the copy and `shards.fiemap` to the analysis machine. **Neither goes
   into the repository** (rule 10): they contain chunk addresses and the
   node's layout. Keep them in a scratch directory outside the checkout.

The map's physical offsets are relative to the block device that holds the
filesystem, usually a partition. `-fiemap-base` adds the partition's start if
the drive position matters; on an SSD bench node it does not, and it is left
at 0.

## Running the analyzer

```bash
./layoutanalyzer \
  -index <copy>/indexstore \
  -prefix <anchor or overlay, hex> -depth <committed depth> \
  -min-bin <storage radius> \
  -overlay <overlay, hex> -radius <storage radius> \
  -doubling <the store's reserve-capacity-doubling> -extrapolate 3 \
  -fiemap shards.fiemap
```

**Choosing the neighbourhood.** The sample of a real round covers the anchor's
neighbourhood, which for a playing node is its own. Use the overlay address as
`-prefix` and the committed depth as `-depth`, which selects the chunks whose
first `depth` bits equal the overlay's. `-min-bin` set to the storage radius
skips `chunkBin` entries below it, as the sampler does (`sampleBins` in
`pkg/storer/sample.go`). On a doubled store, the other neighbourhoods can be
analysed the same way by giving their prefix.

**What the analyzer reads.** It walks `chunkBin` from `-min-bin` in key
order (bin, then bin ID), keeps the entries in the neighbourhood, and drops
those whose chunk type is neither content-addressed nor single-owner, as the
sampler does. It then walks `retrievalIdx` once in address order and joins
each kept entry with its sharky location (shard, slot, length). The same walk
gives the length of each shard file, the store's size and, for the prefix
simulation, the arrival time of every stored chunk.

Not applied: the sampler's filter on batches below the minimum balance. It
needs the batch store, which lives in the state store and is not copied. It
can only remove reads, so the analyzer's counts are an upper bound on the
sampler's. The report says so.

**The four read sequences.** All offsets are byte offsets in a shard file,
slot `n` at `n x 4,201` (calculated from `swarm.SocMaxChunkSize`):

| Strategy | Order | Read size |
|---|---|---|
| unsorted | `chunkBin` order, today with `sampler-sort-window: 0` | the chunk's stored length |
| capped sort | windows of 1,048,576 entries in `chunkBin` order, each sorted by (shard, slot), as `orderSampleReads` does at the cap | the chunk's stored length |
| whole sort | the whole neighbourhood sorted by (shard, slot) | the chunk's stored length |
| prefix layout | runs of the simulated layout, sorted by (shard, slot) | one read per run, from its first to its last wanted slot |

**The simulated prefix layout.** Every chunk in `retrievalIdx` is placed in
arrival order, as the allocator of the spec would place it on a fill: a chunk
within the storage radius of the overlay goes to its group (the top 14 bits of
its address), any other chunk to the shared `misc` group. Each group fills its
open extent of 4,096 slots slot by slot; when the extent is full, a new one is
appended to the shard with the fewest extents. A fill frees nothing, so no
extent is reused. The wanted slots are then grouped into runs: a run continues
to the next wanted slot of the same extent while the unwanted slots in between
total at most `maxRunGap`, 1 MiB (assumption, the spec's default); a larger gap
or an extent boundary ends the run. Without `-overlay`, every chunk is treated
as within the radius.

**From file offsets to device requests.** Each read is widened to whole 4 KiB
pages, as the page cache reads a file. Because a 4,201-byte slot is not page
aligned, two reads of adjacent slots share a page; the analyzer assumes the
page brought in by the previous read is still cached and asks the device only
for the rest. Requests are then mapped to device positions in two ways:

- **FIEMAP**, with the node's real file layout, for the measured store and the
  three strategies that read the real files;
- **contiguous**, with the shard files laid end to end on the drive in shard
  order, from `-store-base` (0, the outer edge, by default). A freshly written
  drive would look like this. The prefix layout is simulated, so it is always
  mapped this way.

A read that falls into a hole of a file (no extent) is counted as unmapped
bytes and costs no device time, as the kernel serves holes as zeros.

## The drive model

The model is the one the spec names, with these formulas (positions and
distances in bytes, times in seconds):

- **Rotation:** one turn takes `60 / rpm`: 8.33 ms at 7,200 rpm, 4.17 ms on
  average (calculated).
- **Transfer rate** at position `x` on a drive of capacity `C` falls linearly
  from the outer rate to the inner rate:
  `rate(x) = outer - (outer - inner) x / C`.
- **One track** at position `x` is what passes under the head in one turn:
  `rate(x) x 60 / rpm`, about 2.08 MB at 250 MB/s and 1.25 MB at 150 MB/s
  (calculated).
- **Seek time** for a distance `d`, as a fraction `f = d / C` of the stroke:
  square-root shaped up to one third of the stroke, `a + b sqrt(f)`, fitted
  through the track-to-track time at a one-track distance and the average seek
  time at one third; linear beyond, from the average seek time at one third to
  the full-stroke time at the whole stroke. A move of less than one track costs
  the track-to-track time.
- **Positioning** before a request at `x` with the head at `h` (the end of the
  previous transfer): if `x` is ahead of the head by at most one track, the
  drive waits for the gap to rotate past, `(x - h) / rate(h)`, with no seek.
  Otherwise it seeks and waits on average half a turn,
  `seek(|x - h|) + 60 / rpm / 2`.
- **Service time** of a request of `n` bytes: positioning plus `n / rate(x)`.

Two queueing variants, reported side by side:

- **1 outstanding:** requests are served in issue order.
- **queue N** (`-queue-depth`, default 8, the sampler's reader count on an
  8-core bench node): up to N requests are queued in issue order, and the drive
  serves the queued request with the shortest positioning time first. The
  prefix layout issues one run read at a time by design (spec, "Sampling in
  prefix mode", step 3), so for it both columns are the same.

**Parameter range.** Each prediction is made at a fast and a slow end of the
range. The defaults are below; each has a flag, and the values of the drive the
results are meant for (the spec names the HUH721008ALE600) replace them once
read from its datasheet. `results.md` states which values were used.

**Table: drive model parameters, defaults of the analyzer**

| Parameter | Flag | Fast end | Slow end | Basis |
|---|---|---|---|---|
| Spindle speed | `-rpm` | 7,200 rpm | 7,200 rpm | spec |
| Track-to-track seek | `-seek-track` | 0.5 ms | 1.0 ms | assumption, typical 3.5 inch drive |
| Average seek | `-seek-avg` | 4 ms | 8 ms | estimate, spec ("typical average seek of 4 to 8 ms") |
| Full-stroke seek | `-seek-full` | 8 ms | 16 ms | assumption, twice the average |
| Outer-edge transfer rate | `-rate-outer` | 250 MB/s | 150 MB/s | estimate, spec device table |
| Inner-edge transfer rate | `-rate-inner` | 125 MB/s | 75 MB/s | assumption, half the outer rate |
| Capacity | `-capacity` | 8 TB | 8 TB | the drive size of the operator report |

**Index-step allowance.** The model covers the reads of chunk data only. The
budget check adds the spec's estimates for the index work on an SSD-resident
index: 5 to 20 s for the capped and the whole sort (one `retrievalIdx` lookup
per chunk), 5 to 10 s for the prefix layout (the `chunkBin` walk, the
`retrievalIdx` range scan and two sorts), nothing for the unsorted strategy,
whose lookups overlap its random reads. All are estimates from the spec, and
each has a flag (`-allow-*`). Hashing is not modelled; it overlaps the reads.

**Budgets.** The defaults are the spec's usable sample times: about 520 s at
5 s blocks and about 210 s at 2 s blocks (calculated in the spec,
"The time available"). Each row says whether the total range fits, misses or
straddles each budget, and the report closes with the step A part of the
spec's Go and No-go rules, applied to the whole sort and the prefix layout.

## Extrapolation to higher doublings

No doubling-3 store exists on a bench node. The analyzer extrapolates from the
measured store to each doubling in `-extrapolate` above `-doubling`, by the
factor `k = 2^(target - doubling)`:

- for the three strategies on the real layout, slot `n` becomes slot `n x k`
  and each shard file becomes `k` times longer: the same chunks in the same
  relative order, spread over a store `k` times larger;
- for the prefix layout, extent `e` becomes extent `e x k`, and positions
  inside an extent are kept.

The number of wanted chunks stays the same, as it does on a real doubled
store. What it does not capture: the real interleaving of a doubled store's
other neighbourhoods, filesystem fragmentation of a larger store, and the
cache, which does not grow with the doubling. Every extrapolated section of the
report is headed **EXTRAPOLATED**, and `results.md` must keep that label. A
store that does not fit on the modelled drive gets a warning, and its times are
not meaningful.

## Replay with fio

`-fio-dir <dir>` writes each measured sequence as a fio version 2 I/O log
(`unsorted.iolog`, `capped-sort.iolog`, `whole-sort.iolog`,
`prefix-layout.iolog`), naming the shard files under `-fio-shard-dir`. The spec
replays them with fio's `read_iolog` on the bench SSD to check the tool chain
and the SSD prediction. That checks nothing about seek costs, because an SSD
has none. The prefix log reads the real shard files at the simulated offsets:
valid as an I/O pattern only, and reads past a file's end are short.

## What the output contains

For each store size and mapping:

- a table per strategy: requests, total bytes, device requests, consecutive
  reads in different shards, reads that start behind the previous one, and
  unmapped bytes;
- request sizes and forward gaps between consecutive reads of one shard, as
  minimum, median, 90th and 99th percentile, maximum and mean;
- a gap histogram with bounds at 4 KiB, 64 KiB, 1 MiB (`maxRunGap`), 2 MiB
  (about one track) and 16 MiB (about one extent). For the whole sort this is
  the distribution of gaps between wanted slots, which the spec uses to set
  `maxRunGap`;
- for the prefix layout: groups used, extents, runs, extents touched, and bytes
  read through gaps;
- the modelled time for each drive end and queueing variant, the range, the
  index allowance, the total range, and the budget columns.

## Limits

- **A model, not a drive.** Every time it prints is an estimate. The seek curve
  is the usual two-part shape, not this drive's measured curve; the rotational
  wait is an average, not the real angle; zoned recording is a straight line.
- **Only the previous read's last page is treated as cached.** Readahead,
  request merging in the block layer, and the page cache in general are not
  modelled. Step B, the block trace, records what the kernel really sends.
- **The sampler's concurrency is only approximated** by the queue variant. The
  real sampler runs one reader per core with no fixed issue order between
  them.
- **The batch-balance filter is not applied** (see above).
- **Arrival order for the simulation** comes from the `retrievalIdx`
  timestamp, which has a resolution of one second; chunks of the same second
  keep address order, which is as good as random because addresses are hashes.
  Bin IDs order chunks within one bin only, so they cannot order a fill across
  bins.
- **Extrapolated stores** keep the measured store's relative order and scale
  its offsets; see above.
- **The prefix simulation is a fresh fill.** Aging (eviction, radius changes,
  batch expiry) is step D, after the allocator exists.
