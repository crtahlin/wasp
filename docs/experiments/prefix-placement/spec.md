# Place chunks on disk grouped by address prefix

Issue: [#885](https://github.com/crtahlin/wasp/issues/885). Related:
[#11](https://github.com/crtahlin/wasp/issues/11) (`sampler-sort-window`,
[spec](../sampler-read-ordering/spec.md)),
[#9](https://github.com/crtahlin/wasp/issues/9) (`sampler-read-concurrency`,
[spec](../sampler-io-split/spec.md)),
[#568](https://github.com/crtahlin/wasp/issues/568) (bin range,
[results](../sampler-bin-range/results.md)),
[#273](https://github.com/crtahlin/wasp/issues/273) (windowed proof,
[results](../reserve-proof-mode/results.md)),
[observed-block-time](../observed-block-time/spec.md) (2 s blocks),
[#16](https://github.com/crtahlin/wasp/issues/16) (address-derived placement,
[analysis](../address-derived-placement/analysis.md), decided not to proceed).

**Read this first.** No mechanical drive, SMR drive or IOPS-capped cloud volume
has been measured in this project. Every number below for those devices is an
estimate or a calculation from an estimate, and is labelled as such. The SSD
anchors are measured on the bench nodes and are labelled with their source.

Labels used for numbers:

- **measured**: recorded on a bench node in this repository; the source is
  named.
- **calculated**: arithmetic on code constants or on measured numbers; the
  inputs are named.
- **estimate**: a device figure or an assumption about the network; the basis is
  named. Estimates are what the measurement plan below exists to replace.

## Summary

- The recommended design is **prefix extents**: shard files are divided into
  fixed runs of 4,096 slots (about 17.2 MB, calculated), and each run holds
  chunks of one address prefix group only. The group is the top 14 bits of the
  chunk address. On a mechanical drive the sampler reads a neighbourhood as
  about 940 large sequential reads, one per run (calculated), instead of about
  3.86 million scattered 4 KB reads.
- The gain is large only where three things hold at once: the device is
  seek-bound or IOPS-capped (mechanical drive, IOPS-capped cloud volume), the
  sampled data is not in the page cache, and the store holds more than one
  neighbourhood (`reserve-capacity-doubling` of 1 or more; above 1 this needs
  `--max-reserve-capacity-doubling` raised from its floor of 1,
  `pkg/node/node.go:295` onward). **Headline, with the index on an SSD:** at
  doubling 3 on a 7200 rpm drive the cold sample falls from about 5 to 11 hours
  unsorted, or about 10 to 17 minutes with a whole-neighbourhood sort, to about
  80 to 130 s (all estimates). **An SSD for the index is a hard requirement of
  prefix mode on mechanical drives**, not an optimisation: besides the sample,
  pull-sync membership checks, retrieval lookups and index compaction would
  otherwise compete with the chunk data for the drive. SSD size (calculated from
  measured index sizes, see "Sizing the SSD and RAM"): about 112 to 114 GB per
  TB of drive for one wasp node, whose reserve is capped by its doubling, and
  at most about 200 GB per TB of chunk storage used, the conservative bound for
  a drive filled by several nodes or by a shared store; the sharky directory is
  linked onto the mechanical drive, see "Separating the index and chunk
  stores". On NVMe the gain is about nothing (estimate).
- **The price is paid on the write side.** A fill in prefix mode writes to every
  open group at once: on a mechanical drive it is slower than today once a store
  holds many groups, and on an SMR drive it is expected to be worse still (both
  estimates, measured in Phase 1). Disk slack is about 1 to 3.4% in steady state
  and more after a radius increase (calculated).
- **For a single-neighbourhood store**, a whole-neighbourhood sort of the reads
  (proposed; today's `sampler-sort-window` is capped at 1,048,576 items,
  `pkg/storer/sample.go:116`) gets nearly the same result for far less code
  (estimate). It is a sampler-only change if the index is on an SSD, because it
  keeps today's locked read with one index lookup per chunk. With the index on
  the mechanical drive those lookups are random and cost hours; avoiding them
  needs a lock-free read, which needs a sharky change (release tracking per
  shard region), not only a sampler change.
- **A store of hundreds of neighbourhoods** (the operator report behind the
  issue) is a hypothesis case: such a store is not a supported Bee or wasp setup
  except through doubling 8 with `--max-reserve-capacity-doubling` raised from
  its floor of 1 (`pkg/node/node.go:295-327`). The model says only prefix
  extents bring its sample inside the round there. The same operator, running a
  Rust node with a 12-bit prefix split on 7200 rpm drives, reports lottery
  samples of 2 to 3 minutes (operator report, conditions unknown; see "An
  operator report"), the same order as our 80 to 130 s estimate.
- **Prefix placement is opt-in only** (`sharky-placement`, default `arrival`),
  chosen when a store is created; switching an existing node costs a resync. It
  is meant for mechanical drives or IOPS-capped volumes and more than one
  neighbourhood, and on mechanical drives it requires the index on an SSD (see
  Configuration).
- The work is split. **Phase -1** runs on the SSD bench nodes and a laptop: a
  layout analyzer and a drive service-time model on real bench indexes (doubling
  3 extrapolated), a trace-driven check, IOPS-capped emulation, and later an
  aging simulation of the allocator; it decides whether to rent a mechanical
  drive. **Phase 0** needs no placement code: it measures, on a rented
  mechanical-drive server, the read pattern of a whole-neighbourhood sort on
  today's layout against whole-run reads on an address-ordered layout built with
  export, an address sort and import, using a small read-pattern tool on both.
  **Phase 1**, the extent allocator, is built only if Phase 0 shows a gain that
  a whole-neighbourhood sort does not already give.
- Placement is node-local. No wire format, chunk format, sample result,
  pull-sync order or contract interaction changes. The setting defaults to
  today's behaviour. Its only cost to other nodes is the one-off resync offers
  that any migration of a store causes (see Configuration).

## Problem

### Where a chunk lands today

The chunk data store is `pkg/sharky`. The storer opens it with 32 shard files
and a slot size of `swarm.SocMaxChunkSize`:

- `sharkyNoOfShards = 32` (`pkg/storer/storer.go:223`), passed to `sharky.New`
  (`pkg/storer/storer.go:637-641`).
- `SocMaxChunkSize = SocMinChunkSize + ChunkSize` (`pkg/swarm/swarm.go:32-33`),
  which is 32 + 65 + 8 + 4,096 = 4,201 bytes (calculated). Every slot is 4,201
  bytes, and slot `n` of a shard starts at byte `n * 4201`
  (`pkg/sharky/shard.go:171-173`).
- A chunk's position is a `Location{Shard uint8, Slot uint32, Length uint16}`
  (`pkg/sharky/shard.go:18-22`), 7 bytes when stored (`pkg/sharky/shard.go:15`).

A write picks its position in two steps, neither of which looks at the address:

1. **The shard is whichever shard goroutine takes the write first.** All shards
   read one shared, unbuffered `writes` channel (`pkg/sharky/store.go:34`,
   `:50`, `:160`). A shard only listens on it after it has popped a free slot
   (`pkg/sharky/shard.go:138-148`), so the write goes to whichever ready shard
   the Go runtime selects.
2. **The slot is the lowest free slot of that shard at pop time.** The slots
   goroutine pops the head of a free-slot bit vector ahead of the write and
   holds it until a write takes it (`pkg/sharky/slots.go:101-107`); `pop`
   advances the head to the next set bit (`pkg/sharky/slots.go:87-95`,
   `:69-76`). A slot released after that pop is not used until the next pop.
   When no slot is free the vector grows by 8 slots
   (`pkg/sharky/slots.go:61-66`, `:89-91`), and the shard file grows when the
   write lands past its end.

`Store.Write` takes only the data, not the address (`pkg/sharky/store.go:150`).
Two interfaces declare it: `storage.Sharky` (`pkg/storage/storage.go:237-241`)
and the chunk store's own `Sharky`
(`pkg/storer/internal/chunkstore/chunkstore.go:36-43`). `chunkstore.Put` calls
it on the first store of an address (`chunkstore.go:94-117`, the write at
`:104`) and records the result in the `retrievalIdx` item, keyed by address
(`chunkstore.go:254-265`). `Release` only sets the slot's bit again
(`pkg/sharky/store.go:192-208`, `pkg/sharky/shard.go:198-205`,
`pkg/sharky/slots.go:79-84`); it does no disk I/O, and the transaction releases
slots only after its index batch commits
(`pkg/storer/internal/transaction/transaction.go:216-224`).

### Why a neighbourhood scatters

- **On a fresh fill**, consecutive arrivals go to random shards and each shard
  appends, so each shard file holds chunks in arrival order. For the drive this
  is 32 appending streams, which suits a mechanical drive well. Arrival order
  has no relation to the address, because pull-sync delivers chunks by bin and
  bin ID, not by address.
- **After eviction**, the freed slots are scattered, and the lowest-free-slot
  rule refills them with whatever arrives next. A slot freed by a chunk of one
  neighbourhood is refilled by a chunk of any other.
- **The cache shares the same shards.** The cache store writes through the same
  `ChunkStore().Put` (`pkg/storer/internal/cache/cache.go:111`). Its default
  capacity is 1,000,000 chunks (`cmd/bee/cmd/cmd.go:389`), about 4.2 GB of slots
  (calculated), interleaved with reserve chunks.

So the chunks of any one neighbourhood are spread uniformly over all 32 shard
files and over the whole length of each.

### What the sample reads

The classic redistribution sample (`pkg/storer/sample.go:221` onward) walks the
`chunkBin` index for the bins that can hold the anchor's neighbourhood
(`sample.go:288`, `sampleBins` at `:760-768`), keeps the chunks with
`Proximity(address, anchor) >= committedDepth`, which is exactly the chunks
whose first `committedDepth` bits equal the anchor's, and loads and hashes every
one of them (`sample.go:414-447`, the read at `:425`). That is about 3.8 to 3.9
million chunks at today's network depth (measured: 3,777,884 on bench-1 and
about 3,774,000 on bench-2 in [#273 results](../reserve-proof-mode/results.md),
3,855,246 to 3,862,596 in [#568 results](../sampler-bin-range/results.md)).

In a real round the node samples only if the contract says it is playing
(`pkg/storageincentives/agent.go:632`), which by the redistribution design means
its overlay is within the committed depth of the round anchor (inferred from the
design; the contract source was not read). Then `sampleBins` returns the bins
from the committed depth up, which hold only the node's own neighbourhood. The
wide walks over several neighbourhoods that #568 measured occur for `/rchash`
anchors far from the overlay.

`chunkBin` order is bin, then bin ID, which is arrival order within a bin, so
the reads come in an order unrelated to their position. With
`sampler-sort-window` (`sample.go:372-380`, stage at `:138-219`) up to 1,048,576
items (`maxSamplerSortWindow`, `sample.go:116`) are sorted by `(shard, slot)`
before reading. That turns the reads into forward sweeps, but each sweep still
covers the whole store, and the wanted chunks are a fraction of what the sweep
passes over:

- **Doubling 0, one neighbourhood:** the sample is about 74% of the slots in use
  (3.86 million of about 4.19 million reserve plus 1 million cache, calculated
  with a full cache). A sorted sweep is nearly sequential.
- **Doubling d:** the node holds 2^d neighbourhoods ([doubling
  results](../reserve-capacity-doubling/results.md)) and the sample is about
  1/2^d of the reserve. At doubling 3 a sorted sweep passes over about 9 slots
  for each one it reads (calculated: 34.55 million slots / 3.86 million).
- **A store holding hundreds of neighbourhoods** (the operator report: one
  reserve shared by hundreds of identities on two 8 TB mechanical drives; the
  setup is not in this repository and was not verified) reads one slot in
  several hundred. Sorting then changes nothing useful on a mechanical drive:
  the gap between consecutive wanted slots is megabytes, so each read still
  costs a seek and a partial rotation.

### Evidence that I/O matters on the measured SSDs

- Cold samples ran about 2.5x slower than warm ones on both engines (115 s and
  141 s against 52 s and 44 s; measured,
  [storage-engine-eval](../storage-engine-eval/results.md), section "Why the
  reserve sample is cache-sensitive"). That host measured 113 MiB/s for random 4
  KB reads against 538 MiB/s sequential (measured, same section).
- One sample requested 15.06 GB from sharky in 3.86 million reads, and the disk
  read 33.7 GB in total at doubling 0 (measured, bpftrace, [#568
  results](../sampler-bin-range/results.md)). Part of the excess is certain: a
  4,201-byte slot is not page aligned, so each random read brings in two pages.
- Fast samples were CPU-bound at 3.4 to 4.2 cores, about half of it hashing;
  slow ones waited on disk at about 1.1 cores (measured, same source).

So on the bench SSDs, I/O is part of the cost only when the data is not cached.
On a mechanical drive it is expected to be nearly all of it.

### The time available

The sample phase starts on entering the claim phase and may run until the end of
the next commit phase (`pkg/storageincentives/agent.go:151`, phase layout at
`:242-248`): blocks 76 to 151 of one round and 0 to 37 of the next, 114 blocks
(calculated from `DefaultBlocksPerRound = 152` and `DefaultBlocksPerPhase = 38`,
`agent.go:39-40`).

- At 5 s blocks, today: **570 s** upper bound (calculated).
- At 2 s blocks, the planned change documented in
  [observed-block-time](../observed-block-time/spec.md): **228 s** upper bound
  (calculated).
- The usable time is shorter. The agent notices a phase change only at its next
  check, every 5 block times (same spec), and the commit transaction must be
  mined inside the commit phase. Taking about 5 blocks for the late start and
  about 5 for mining the commit (estimate), roughly **520 s** at 5 s blocks and
  **about 210 s** at 2 s blocks remain. Other wasp documents budget the sample
  against 190 s (staking-node spec, gate 1, cited in the observed-block-time
  spec); that stricter figure is close to the 2 s case.

Both budgets are shown in the tables below.

### An operator report (not measured by us)

An operator ran a node rewritten in Rust that hosted many identities over one
shared reserve. As they describe it:

- Hardware: 2 x 8 TB 7200 rpm drives (HGST HUH721008ALE600), an i9-9900K and 64
  GB of RAM.
- Store: redb, "split into 4096 partitions", that is, a 12-bit address-prefix
  split, with chunk data and index together in one B-tree per partition.
- Earlier they kept part of the chunk index in RAM, so that pull-sync "do we
  have it" lookups did not hit the drives.
- Result: the lottery sample took **2 to 3 minutes** (operator report).
- Their own view: "very good locality, but maybe it would degrade over time with
  disk being fragmented".

This is an operator report, not a measurement of ours, and its conditions are
unknown. It is the only mechanical-drive figure available, and it points the
same way as our estimate:

- **Grouping.** 12 bits means that a neighbourhood at depth 9 spans 8
  partitions, at depth 10 four (calculated: 2^(12-9), 2^(12-10)). Our design
  uses 14-bit groups, 32 and 16 per neighbourhood, to keep slack per group small
  (see "Disk space"); for reading, both give a neighbourhood a few large
  regions.
- **Time.** 2 to 3 minutes is 120 to 180 s, against our estimate of 80 to 130 s
  for prefix extents with the index on an SSD. A B-tree that stores data in its
  pages, with the index on the same drives, would be expected to be somewhat
  slower than sequential extents (estimate). The two are of the same order; the
  report fits the hypothesis and does not prove it.

To be usable as data, the report needs:

1. How full the store was and how many neighbourhoods it held.
2. How old the store was when the sample was timed.
3. Whether the sample time grew as the store aged.
4. Whether the index (or the part that the sample walks) was in RAM at the time.
5. How the store was laid out over the 2 x 8 TB drives (RAID 0, RAID 1, or
   separate files per drive), because two heads reading in parallel change the
   comparison with our single-drive 80 to 130 s estimate.
6. Whether the time was measured from a cold or a warm page cache, and how the
   lottery sample was timed.

## Hypothesis

If chunks are stored grouped by an address prefix at least as long as the
committed depth, every neighbourhood occupies a set of long contiguous runs on
disk. A sample then reads those runs in order with large reads, which costs one
seek per run plus sequential transfer, instead of one seek per chunk.

On a mechanical drive or an IOPS-capped volume, with the sampled data not in the
page cache and the index on an SSD, this turns a doubled store's sample that
cannot finish in the round into one that finishes in about 80 to 130 s, whatever
the number of neighbourhoods held (estimate, see the cost and benefit section).
With the index on the mechanical drive the index part adds an estimated 5 to 60
s, unmeasured.

The operator report above (2 to 3 minutes on 7200 rpm drives with a 12-bit
prefix split) is consistent with this, under unknown conditions.

The hypothesis is wrong, or not worth acting on, if any of these hold:

- A whole-neighbourhood sort on today's layout already reaches nearly the same
  time on the stores operators run. Then the cheaper change wins.
- The sample on a large store is bound by something other than sharky reads,
  most likely the index. Then placement fixes the smaller half.
- The write path or the disk space overhead costs more than the sample gains.

## Design options

Terms used below:

- **Group**: the set of chunks whose address starts with the same `L` bits. The
  group of a chunk is its top `L` address bits.
- **Neighbourhood at depth d**: the chunks sharing the first `d` bits with an
  anchor. If `L >= d`, a neighbourhood is a union of `2^(L-d)` whole groups.
- **Extent**: a fixed run of consecutive slots inside one shard file.
- **Slack**: disk space allocated to a group but not holding data.

### (a) Shard chosen by address prefix

Map prefix bits to a shard index, so each shard file holds one group.

- **Which bits.** A node's in-radius chunks all share the top `r` bits with its
  overlay, where `r` is the storage radius. Using the absolute top 5 bits as the
  shard index would put a whole radius-9 reserve in one shard. The index would
  have to come from bits `r` to `r+4`, which depend on the radius.
- **Radius changes re-key everything.** When the radius moves by one, every
  stored chunk's shard index changes. Keeping the layout means rewriting the
  whole in-radius store: about 16 GB per neighbourhood held, plus one
  `retrievalIdx` write per chunk (calculated from 3.86 million x 4,201 bytes).
- **Too few shards.** `Location.Shard` is a `uint8` (`pkg/sharky/shard.go:19`),
  so at most 256 shards, fewer than the hundreds of neighbourhoods of a large
  store. Once a shard holds several neighbourhoods, its order is arrival order
  again and the sample reads a fraction of it.
- **Hot and uneven shards.** All writes of one group go through one shard
  goroutine, with no balancing between shards.

Not recommended: it only works for a single neighbourhood at fixed radius, which
is the case where a sort already helps.

### (b) Extents owned by a prefix group (recommended)

Keep 32 shard files and the `Location` format. Divide each shard file into
extents of a fixed number of slots. Each extent is owned by one group, or by a
shared group for chunks that are not reserve data, or is free.

- **Groups are absolute prefixes**, so a radius change never re-keys anything. A
  radius increase starts emptying groups; a radius decrease adds new groups.
- **No relocation in steady state.** A chunk is written once into its group's
  extent and never moved, exactly as today.
- **Sequential runs without global order.** The extents of one group need not be
  next to each other. A sample reads each extent with one large read and seeks
  between extents: about 940 seeks for a neighbourhood (calculated: 3.86 million
  / 4,096), about 8 to 11 s on a mechanical drive (estimate: 8 to 12 ms per
  seek, a long random seek, see the device inputs), against about 65 to 108 s of
  sequential transfer (estimate, below).

Detailed under "Design" below.

### (c) Periodic compaction into prefix order

Rewrite the store so that chunks sit in address order. The pieces exist offline:
`bee db compact` (`cmd/bee/cmd/db.go:118`) already moves chunks with
`Recovery.Move` and rewrites their `retrievalIdx` items in a batch
(`pkg/storer/compact.go:22-148`, move at `:109`, index write at `:116-119`).

- **Offline**, it needs the node stopped for a full pass: about 16 GB read and
  written per neighbourhood held (calculated), during which the node earns
  nothing.
- **Online**, each move must hold the per-address lock across read, write and
  index update, for the reason the #11 spec gives: an unlocked move races with
  eviction and slot reuse, and the sampler would hash another chunk's bytes. It
  also competes with sampling and syncing for the same disk.
- **The order decays** at the arrival rate: every new chunk fills whichever hole
  is free. Keeping the store ordered means relocating every arrival once: about
  0.36 to 3.6 GB written and as much read per day, plus 86,000 to 864,000
  `retrievalIdx` writes (calculated from an assumed settled arrival rate of 1 to
  10 chunks per second; that rate is not measured in this repository, and
  [eviction-rate-default](../eviction-rate-default/spec.md) only says arrivals
  on a settled node are far slower than any useful eviction rate).
- **SMR drives** handle bulk rewrites badly (see the write path below).

Not recommended as the permanent mechanism. An address-sorted rewrite is used
offline, through export and import, as the Phase 0 measurement vehicle.

### (d) Write-time grouping keyed to the radius, with relocation on radius change

Group by bits relative to the storage radius, so that the number of groups stays
constant, and relocate when the radius changes. This is (a) with more groups. It
inherits the full-store rewrite on every radius change (calculated above: about
16 GB and 3.86 million index writes per neighbourhood held, per change). Radius
changes are not rare: a node steps its radius during every fill and after every
change of network depth ([doubling
results](../reserve-capacity-doubling/results.md)).

Not recommended: absolute groups, option (b), give the same read pattern with no
relocation at all.

### Comparison

**Table: placement options for prefix-grouped storage, judged for a store of one
to several hundred neighbourhoods**

| | (a) shard by prefix | (b) prefix extents | (c) compaction | (d) relocate on radius change |
|---|---|---|---|---|
| Sample reads sequential, one neighbourhood | yes | yes | yes, until the order decays | yes |
| Sample reads sequential, hundreds of neighbourhoods | no, 256-shard limit | yes | yes, until the order decays | no, same limit as (a) |
| Data rewritten in steady state | none | none | every arrival, once | none |
| Data rewritten per radius change | whole store | none | none | whole store |
| Extra index writes | per relocation | none | one per moved chunk | one per moved chunk |
| Disk slack | none | half an extent per group on average, more after radius increases (see below) | none | none |
| `Location` format | unchanged | unchanged | unchanged | unchanged |
| Readable by stock Bee after rollback | yes, if the free vectors cover the whole files and files are grown, not hidden-preallocated | same condition (see Rollout) | yes, same condition | yes, same condition |
| Code size (estimate) | medium | large | small offline, large online | large |

## Design (recommended: prefix extents)

### Layout parameters

- **Extent size: 4,096 slots**, 17,207,296 bytes, about 17.2 MB (calculated:
  4,096 x 4,201). Large enough that a seek per extent costs about 10% of the
  transfer time on a mechanical drive (estimate: 10 ms seek against about 70 to
  115 ms to read 17.2 MB at 150 to 250 MB/s); small enough that the open extent
  of each group wastes little.
- **Group prefix: L = 14 bits**, 16,384 possible groups. A neighbourhood at
  committed depth `d` is `2^(14-d)` groups: 32 at depth 9, 16 at depth 10. The
  network depth today is 9 on the bench nodes (measured, the radius-9 reserves
  in the results cited above). `L` must stay at or above the committed depth for
  a neighbourhood to be whole groups; if the depth ever exceeds 14, a group
  holds several neighbourhoods and the sample reads a fraction of each group,
  which degrades gradually (one wanted slot in 2 at depth 15, one in 4 at depth
  16; calculated). A depth of 15 needs about 64 times today's network data
  (calculated: 2^(15-9)).
- Both are **written once when the store is created** and recorded in a new
  `sharky/layout` file with the mode and a version. A store counts as created
  when it has no mode record, no `retrievalIdx` entry and no shard file with a
  nonzero size, whether or not the sharky directory already existed (a link, a
  mount point, or a directory left by a nuke). A split record is ignored here: a
  `bee db` tool run on a fresh linked data directory before the first node start
  writes one, and counting it would make that first start in prefix mode
  silently stay arrival. Ignoring it loses no protection, because refusal rules
  1 and 2 already refuse before creation when the drive is missing. The mode is
  also recorded in the index directory, as the mode record
  `indexstore/.storage-mode` (see "Separating the index and chunk stores"), so
  that a missing chunk-store drive makes the node refuse to start rather than
  treat a prefix store as fresh. They are constants in the first version, not
  settings (rule 8: measure first, expose second).

### Which chunks get a group

Not every chunk should get its own group. Cache chunks, uploads and pinned
chunks can have any address. With 16,384 possible groups, giving each of a
million uniformly spread cache chunks its group's extent would allocate up to
16,384 extents, about 282 GB (calculated: 16,384 x 17.2 MB), for 4.2 GB of data.

So sharky gets an in-radius callback from the storer (overlay and current
storage radius):

- A chunk whose address is within the storage radius, that is, reserve data,
  goes to its group.
- Any other chunk goes to one shared group, `misc`, placed in arrival order
  inside `misc` extents, as today.

The callback is a hint. If it is wrong, for example because the radius changed
between the decision and the write, the chunk is stored correctly in a different
extent and is read through its `Location` as always. Only the layout quality
suffers.

A chunk that is first stored as cache data outside the radius and later enters
the reserve keeps its `misc` slot; `chunkstore.Put` does not write the data a
second time (`chunkstore.go:99-113`). The sample reads it with one extra seek.
For a store shared by many identities, the callback must be true for all the
neighbourhoods the reserve serves; how such a store decides responsibility is
not in this repository, so this is the one point that would need adapting.

### Allocation

For a write to group `g`:

1. If one of `g`'s extents has a free slot, use the lowest such slot. Holes left
   by eviction are refilled by the same group, so a group stays inside its own
   extents.
2. Otherwise take a free extent, one whose chunks have all been released, and
   give it to `g`.
3. Otherwise append a new extent to the shard with the fewest extents: extend
   the free-slot bit vector to cover it and grow the file with `fallocate` in
   its default mode, which changes the file size, so that stock Bee's recovery,
   which sizes the free vector from the file size
   (`pkg/sharky/recovery.go:41-51`), sees the whole extent.
   `FALLOC_FL_KEEP_SIZE` is not used for that reason. Whether ext4 places each
   extent as one contiguous run is checked in the measurement (`filefrag`).

On release, the slot's bit is set as today, and the extent's used count drops by
one. At zero the extent becomes free for any group.

**Radius increases do not reliably free whole extents.** The evicted bin is a
prefix one bit longer than the old radius, but `unreserve` evicts batch by batch
and returns as soon as its target is reached (`pkg/storer/reserve.go:635-692`,
the early return at `:673-676`), so the old bin can stay partly evicted until a
later unreserve round. New chunks with that prefix are then out of radius and go
to `misc`, so the abandoned group's holes would never be refilled. Pinned chunks
and cache or upload references also keep slots alive. To bound this, an extent
whose group is outside the current radius is handed to `misc`, and its holes are
refilled by `misc` writes. Its layout no longer matters, because no sample reads
that group.

Batch expiry evicts chunks spread over all groups, and the holes are refilled by
each group's own arrivals, which arrive in proportion to its share because
addresses are uniform.

### Concurrency

- **Arrival mode** keeps the shared `writes` channel exactly as it is.
- **Prefix mode** needs the write to reach a particular shard. An allocator (one
  goroutine, or a mutex-guarded structure) chooses `(shard, slot)`, and the
  write is executed by that shard's goroutine through a per-shard write channel.
  Reads and writes of one shard stay serialised through the shard goroutine, as
  today (`pkg/sharky/shard.go:116-153`).

### Interface change

`Write` gains the chunk address in both interfaces that declare it,
`storage.Sharky` (`pkg/storage/storage.go:239`) and `chunkstore.Sharky`
(`chunkstore.go:39-43`). `chunkstore.Put` and `chunkstore.Replace`
(`chunkstore.go:104`, `:131`) pass `ch.Address()`; `sharkyTrx.Write`
(`pkg/storer/internal/transaction/transaction.go:459-468`) passes it through.
The address cannot be derived from the data (a single-owner chunk's address is
not a hash of its bytes), so it must be passed; the in-radius decision is made
inside sharky through the callback, so `Write` does not also need a hint
argument. Arrival mode ignores the address. `Read`, `Release` and `Location` do
not change. Sharky gains a run read: read `n` consecutive slots of one shard
into one buffer with a single `ReadAt`, executed by the shard goroutine.

A run read of a whole extent keeps that shard's goroutine busy for about 70 to
115 ms on a mechanical drive (estimate: 17.2 MB at 150 to 250 MB/s). Writes and
retrieval reads that land on the same shard wait that long, so retrieval latency
rises during a sample on a mechanical drive. On such a drive a retrieval read
during a sample already waits behind the sampler's reads for the head, so the
added wait is of the same order as today's (estimate); Phase 1 records retrieval
latency during samples.

### Persistence and crash recovery

- `free_NNN` keeps its format, a bit vector saved on clean close
  (`pkg/sharky/slots.go:49-57`, `pkg/sharky/shard.go:158-167`). The vector
  always covers the whole shard file, including grown, still empty extents.
- A new `extents_NNN` file per shard stores each extent's owner, 2 bytes per
  extent (14 bits of group, plus values for `misc` and free), saved on clean
  close next to `free_NNN`, together with a hash of the `free_NNN` content it
  was saved with. The used count per extent is not stored; it is derived from
  `free_NNN` on load.
- **Owners are advisory.** No read consults them. A wrong owner can only place
  later writes badly; it cannot return wrong data. That is the main safety
  argument of this design.
- **On a dirty start** (the `.DIRTY` marker, `pkg/storer/recover.go:25-63`)
  recovery already iterates every `retrievalIdx` item, reads and hash-verifies
  every chunk (`recover.go:87-89`) and re-registers its location (`:95`). That
  is a full read of the store in address order; in arrival mode on a mechanical
  drive it is one random read per chunk, about 7.2 to 14.4 hours at doubling 0
  with a full cache (calculated: 5.19 million at 100 to 200 per second). Owners
  are rebuilt in the same pass at no extra I/O: an extent whose referenced
  chunks all share one group gets that group, mixed gets `misc`, none is free.
  **Side benefit:** in prefix mode address order is group order, so recovery can
  read one group at a time, sorted by location, which makes the reserve part
  mostly sequential: about 90 to 150 s of reads at doubling 0 plus hashing
  (estimate). The `misc` part is not grouped: up to about 1 million cache chunks
  in arrival order, so read in address order it stays about 1 million random
  reads, about 1.4 to 2.8 hours (calculated at 100 to 200 reads per second).
  Sorting the `misc` items by location first (about 45 MB of memory for 1
  million items, calculated at about 45 bytes each) turns that into one sweep of
  about 4.2 GB, about 20 to 30 s (estimate). The same location sort would also
  shorten arrival-mode recovery for stores whose item list fits in memory; that
  is independent of placement and would be its own issue. All of this is
  optional for Phase 1 and measured if built.
- **On a clean start** the owner map is loaded. If the saved hash does not match
  the current `free_NNN`, something else has changed the free slots since (for
  example a stock binary after a rollback), and the map is rebuilt from the
  index. The check does not catch every such case: a stock binary can release
  and refill slots and leave `free_NNN` byte-identical. That is safe, because
  owners are advisory and any reserve chunk outside a watched extent is read
  through the locked path (Rule 0); only placement quality suffers until the
  next rebuild. The rebuild reads the index without reading chunk data: a full
  `retrievalIdx` scan, about 0.26 GB at doubling 0 (calculated: 5.19 million x
  51 bytes) and about 50 GB at 1 billion chunks (calculated at about 51 bytes
  per item plus key), so seconds on an SSD and about 3 to 6 minutes on a
  mechanical drive at that size (estimate, 150 to 250 MB/s).

### Sampling in prefix mode

The layout only pays if the sampler reads in disk order with large reads. Two
facts of the current sampler shape the design:

- Each shard serves one read at a time through its goroutine
  (`pkg/sharky/store.go:117-146`, `pkg/sharky/shard.go:118-136`; #8, which would
  lift that, is not merged), and each read is one slot of up to 4,201 bytes.
- The reader repeats the `retrievalIdx` lookup under the per-address lock
  (`sample.go:352-370`), relying on the second lookup being served from cache
  because it follows the first by moments.

Both break for a whole-neighbourhood read on a mechanical drive:

- **Interleaving 32 shards** with 4 KB reads gives 32 streams on one head. Each
  stream advances only by its readahead window before the head moves to another:
  at the Linux default of 128 KB that is about 124,000 seeks for 16.2 GB, about
  10 to 17 minutes (calculated: 16.2 GB / 128 KB; at 5 to 8 ms each), over
  budget. One stream at a time avoids that but, with 4 KB reads through one
  shard goroutine, depends entirely on readahead.
- **The repeated lookup** would come minutes after the first, for 3.86 million
  keys in disk order, which is random key order. On a store whose index does not
  fit in memory (about 598 to 608 GB of index at 256 neighbourhoods, see "Sizing
  the SSD and RAM") that is hours of random index reads again.

So prefix mode replaces the read stage, in four steps, all with no per-chunk
random lookup:

1. **Collect.** Phase 1 (`chunkBin` walk, batch and type filters,
   `sample.go:322-335`) is unchanged. Its kept items are held compactly: 32-byte
   address, a type byte and a 4-byte index into a table of batches, about 40
   bytes per chunk, about 155 MB for 3.86 million chunks (calculated).
2. **Locate by range scan.** `retrievalIdx` is keyed by address
   (`chunkstore.go:263-265`), so a neighbourhood is one contiguous key range.
   The items are sorted by address and joined with one walk of that range, a
   scan of about 3.86 million x 51 bytes, about 200 MB (calculated from
   `RetrievalIndexItemSize`, `chunkstore.go:32`). Locations add 7 bytes per item
   (about 180 to 195 MB in total, calculated). Before the iterator for this scan
   is created, the stage registers its release watch (step 4).
3. **Read runs, one device read at a time.** Items are sorted by `(shard, slot)`
   and grouped into runs within an extent. A run continues across a gap of
   unwanted slots (holes, or chunks that the batch and type filters of phase 1
   dropped) as long as the gap is smaller than `maxRunGap`; the gap is read and
   discarded. Each run is read with one run read (see "Interface change"), up to
   a whole extent, 17.2 MB, so where gaps are small an extent is one read.
   `maxRunGap` is a constant whose default of 1 MiB is an assumption. Reading
   through a gap costs its transfer time; starting a new request after it costs
   up to one rotation, 8.33 ms at 7,200 rpm, the time to transfer about 1.25 to
   2.08 MB at 150 to 250 MB/s, or on average half a rotation, 4.2 ms, about 0.63
   to 1.04 MB (both calculated). A forward skip on the same track can cost only
   the time the gap takes to pass under the head, so the break-even is not one
   number. 1 MiB is just above the half-rotation range and below the
   full-rotation range. The gap-size distribution from Phase -1 step A and the
   Phase 0 whole-runs condition set the final value. A gap above `maxRunGap`
   ends the run; the next run is an extra request that costs up to one rotation
   and does not transfer the gap. The constant becomes a setting only if a
   measurement shows a different value matters (rule 8). Exactly one run read is
   outstanding on the device at a time, on every kind of device; a second buffer
   lets the hashers work on the previous run while the next one is read, which
   is double buffering for hashing, not a second device read. Two concurrent
   large reads would be split by the kernel into requests of about 0.5 to 1.25
   MB that the I/O scheduler interleaves, which on a mechanical drive adds about
   16,000 seeks, about 130 s (estimate). On an SSD one large read at a time is
   expected to reach most of the device's sequential rate, about 400 to 550 MB/s
   on SATA (estimate), so 16.2 GB takes about 29 to 41 s, close to the hashing
   floor; on NVMe it is far faster than hashing (estimate). That is acceptable
   on SSD even if it leaves some bandwidth unused: the result, about 36 to 51 s
   with the index steps (estimate), is below today's cold 43 to 77 s on a SATA
   SSD (estimate) and the measured cold 115 to 141 s on the bench disk, and
   prefix mode is opt-in and not recommended for SSDs in any case. One rule for
   all devices avoids depending on the kernel's `rotational` flag, which is
   unreliable here: resolving the directory to a device fails on overlayfs,
   btrfs, ZFS and bind mounts of anonymous devices, partitions need their
   parent's queue, hardware RAID and many virtual disks report 1 whatever the
   medium, and HDD-backed cloud volumes exposed as NVMe report 0, where
   interleaving 32 large reads would add about 130 to 260 s (estimate). The flag
   is still logged at start (as "unknown" when the directory cannot be resolved
   to a device), exposed as a metric and recorded on every measured device, but
   nothing depends on it; the read-pattern tool measures one against two reads
   in flight and interleaving on SSD, and the rule changes only if that
   measurement says so. Buffers: two extents, about 35 MB (calculated).
4. **Validate without a lookup.** The sampler's hashing never checks a chunk's
   address: `transformedAddressCAC` and `transformedAddressSOC`
   (`sample.go:659-701`) hash whatever bytes they are given. A chunk read from a
   slot that was meanwhile reused would put a wrong item into the commitment and
   get the node frozen. So validity is proven, not assumed, with a per-slot
   record of releases kept by sharky while a sample runs:
   - **The watch.** When the stage starts, sharky registers a watch on a fixed
     set of extents: those owned at that moment by the groups of the sampled
     neighbourhood. One bit per slot, 512 bytes per extent, about 0.5 MB per
     neighbourhood (calculated: about 940 extents x 512 bytes), allocated only
     for the duration of the sample.
   - **Rule 0, uncovered slots are never read lock-free.** The set is fixed at
     registration. Any item whose `(shard, slot)` lies outside it takes today's
     locked `GetInto` path, whatever the reason: a reserve chunk sitting in a
     `misc` extent (first stored as cache or upload data, or written there
     because the in-radius hint was wrong), or an extent handed to one of the
     neighbourhood's groups after the watch was registered. Those items cost one
     random index lookup and one random read each, and Phase 1 counts them. The
     alternative, a watch over every slot of every shard (1 bit per slot: about
     4.3 MB at doubling 3 and about 134 MB for a 4.5 TB store, per concurrent
     sample, calculated), would cover them too; it is kept in reserve in case
     Phase 1 shows many uncovered items.
   - **Rule 1, a live slot can only become allocatable through a recorded
     release.** The allocator hands out slots from its free set, which is filled
     from several sources: `free_NNN` on load (`pkg/sharky/slots.go:33-41`),
     growth of the vector (`slots.go:61-66`), the pre-popped head
     (`slots.go:101-107`), newly grown extents and, after a dirty start, the
     recovery's rebuilt vector. None of those can contain a slot named by a live
     `retrievalIdx` row: the files and the recovery vector are built from the
     index, and grown slots are new. The only way such a slot enters the free
     set is `Store.Release`. In prefix mode `Release` sets the slot's bit in
     every active watch with an atomic operation, in the calling goroutine,
     before the slot is added to the free set (today `Release` only sends on the
     shard's `slots.in` channel, `pkg/sharky/shard.go:198-205`; a mutex-guarded
     allocator would add it directly, and the order is the same).
   - **Rule 2, register the watch before the scan.** The watch is complete
     before the `retrievalIdx` iterator of step 2 is created. This depends on no
     code path calling `sharky.Store.Release` for a slot before the deletion of
     its index row has committed. That holds today: the only callers are in
     `transaction.go`, at `:219` after a successful commit, and at `:125` and
     `:209` for slots written by a transaction whose index rows never committed;
     the chunk store's own `Release` calls (`chunkstore.go:126`, `:164`) go to
     the transaction's wrapper, which only records the location
     (`transaction.go:470-473`). So a slot released before registration had its
     row deleted before that, and an iterator created later does not see it; a
     slot released after registration has its bit set. The argument also assumes
     that a failed batch commit applied nothing, so the slots released on that
     path (`transaction.go:206-213`) were never named by a visible index row;
     the index stores apply a batch atomically. A test keeps this true: it fails
     if any package other than the transaction calls `sharky.Store.Release`.
   - **Rule 3, check after the read.** After a run read returns, the stage
     checks the watch bits of the run's slots (the order of a sequence lock:
     read the data, then check). A covered slot whose bit is clear held the
     chunk the index named for the whole read, because reuse needs a release
     first and a release sets the bit before it. Those chunks are hashed from
     the run buffer. A slot whose bit is set falls back to the locked `GetInto`
     path for that one chunk; the rest of the run is still used. A release after
     the check does not matter, because the bytes were read before it. Watch
     bits are only ever set, never cleared, during a watch's life, so a release
     cannot be hidden by a later reuse.
   - **Concurrent samples.** `ReserveSample` holds no lock
     (`sample.go:602-610`), so a lottery sample, an `/rchash` run and a windowed
     sample can overlap. Sharky keeps the active watches in a published list (an
     atomic pointer to an immutable slice, replaced on change), and `Release`
     sets the bit in every watch on it. Each watch has its own lifetime: added
     before its own iterator is created, removed after its own last check.
     Memory is per concurrent sample.
   - **Tests.** A release and reuse of a slot between the run read and the
     check; a release and reuse between the watch registration and the read; a
     reserve chunk stored in a `misc` extent; an extent handed to a sampled
     group after registration; two overlapping samples with a release in
     between. In each, the sample must equal the sample of an undisturbed store.
   - **Optional verify mode, for tests and debugging only:** recompute each
     chunk's address from the bytes read (a plain BMT hash for content-addressed
     chunks, the owner and identifier hash for single-owner chunks) and compare.
     It costs about 50 to 100% more hashing CPU (estimate: one more BMT hash per
     content-addressed chunk beside the transformed one), which moves the 4-core
     floor from about 60 to 90 s to about 120 to 180 s. Off by default.

   How many chunks fall back is not known. While a lottery sample runs, reserve
   eviction waits, but at most 15 minutes (`pkg/storer/evictionsample.go:46-48`,
   `pkg/storer/pausebudget.go:116-126`); samples that are not lottery samples,
   which includes every `/rchash` run in Phase 0, make eviction wait only within
   a shared budget (`pausebudget.go:127-144`). Several release paths are not
   paused at all: cache eviction (`pkg/storer/cachestore.go:25-56`), pushsync
   reserve puts including single-owner chunk replacement
   (`pkg/storer/internal/reserve/reserve.go:300`, `:360`), unpinning and
   uploads. Only the puller checks `IsSampling` (`pkg/puller/puller.go:457`).
   Phase 1 counts the fallbacks per sample; until then no claim about their
   number is made.

The stage keeps the rule of the existing ordering stage: an item whose location
cannot be found is passed to the locked path, not dropped, so the set of chunks
sampled never changes.

**Arrival mode cannot reuse steps 3 and 4.** It has no extents and no watch, so
a whole-neighbourhood sort in arrival mode has to read through today's locked
`GetInto`, with one `retrievalIdx` lookup per chunk in disk order, which is
random key order. With the index on an SSD that costs about 5 to 20 s for 3.86
million lookups (estimate), included in the "Sort, whole" column below. With the
index on a mechanical drive it costs hours. A lock-free whole sort in arrival
mode would need a sharky change too: release tracking per shard region instead
of per extent.

### `bee db compact`

`Compact` moves the last used slot of a shard into its first free slot
(`pkg/storer/compact.go:88-123`), which would mix groups inside extents. In
prefix mode the command refuses with a message until a group-aware version
exists.

### Migration

The layout is chosen when the sharky directory is created. There is no online
conversion.

- **Fresh store, the path for large stores.** Set the mode before the first
  start, or after `bee db nuke` (on a split node, see "`bee db nuke` on a split
  node") and a resync. Doubling already requires a fresh
  reserve ([doubling results](../reserve-capacity-doubling/results.md)), so
  operators who raise doubling pay this once anyway. A resync costs network
  time: at up to 1,000 chunks per second
  ([eviction-rate-default](../eviction-rate-default/spec.md)) a doubling-3
  reserve takes about 9 hours (calculated: pull-sync refills only the reserve, 8
  x 4,194,304 = 33.55 million chunks, / 1,000 per second = 9.3 h) and 1 billion
  chunks about 11.5 days (calculated; real fill rates vary).
- **Export and import keeps the data but is slow on mechanical drives.** `bee db
  export reserve` walks `IterateChunks(0)` in `chunkBin` order and loads each
  chunk through the chunk store (`pkg/storer/reserve.go:710-711`,
  `pkg/storer/internal/reserve/reserve.go:790-815`,
  `cmd/bee/cmd/db.go:432-452`): one random read per chunk on a mechanical drive.
  That is about 46 to 93 hours at doubling 3 and about 57 to 115 days at 256
  neighbourhoods (calculated: 33.55 million and about 990 million chunks at 100
  to 200 per second). It is usable only for small stores or for stores on fast
  storage. The import side also needs a change first: `bee db import reserve`
  opens the store without the node's overlay (`cmd/bee/cmd/db.go:600-607`), so
  the imported reserve indexes are binned for the zero address (see Phase 0,
  step 5), filed as [#887](https://github.com/crtahlin/wasp/issues/887). An
  option that passes the overlay is part of Phase 1.
- **A faster export** would iterate `retrievalIdx`, sort the reserve's
  locations, read the shard files sequentially, and write the archive sorted by
  address, so the import fills one group at a time. That is a separate tool,
  filed only if Phase 0 shows that keeping data matters to operators.
- **Imports into a prefix store should be address-sorted.** An unsorted import
  writes into all open extents at once (see the write path); a sorted one fills
  one group at a time. `bee db import reserve` opens the store through
  `storer.New` with `--data-dir` passed directly (`cmd/bee/cmd/db.go:601`),
  unlike `repair-reserve`, which appends `localstore` (`:281`), so for import
  the directory given is the localstore directory itself. On an empty one it
  would create an arrival store. The import command therefore accepts the
  placement setting and creates the store in that mode, writing `sharky/layout`
  and then the mode record with the same steps and order as the node (part of
  Phase 1, with the overlay fix of #887).
- **New writes only** (switch the mode on an existing store and let arrivals be
  grouped while old chunks stay where they are) is not offered: the store would
  converge only at the turnover rate, which is not measured here.

### Packages touched

`pkg/sharky` (allocator, extent map, release watch, run read, layout file,
recovery), `pkg/storage` and `pkg/storer/internal/chunkstore` (the two `Sharky`
interfaces), `pkg/storer/internal/transaction` (pass the address), `pkg/storer`
(in-radius callback, sampler read stage, recovery wiring, compact refusal, the
record files `indexstore/.storage-mode` and `.storage-split` and the shared
start-up check inside `initDiskRepository` and the validate and compact paths),
`pkg/node` (passing the placement mode to the storer in its `Options`,
wrapping the storer's refusal in `ErrConfig` where the storer is opened,
`pkg/node/node.go:1247`, and the start log line with both stores' devices),
`cmd/bee/cmd` (the setting; `bee db import reserve` accepting the placement
setting and the node's overlay so it can create a prefix store; and `bee db
nuke` keeping a sharky link or mount point and emptying its target, see "`bee
db nuke` on a split node"). The mode
record is written only when a store is created in prefix mode. The
implementation is large; Phase 0 exists so it is built only if it pays.

## Cost and benefit

### Device assumptions

**Table: device figures used in the estimates, with their basis**

| Device | Sequential read | Random 4 KB reads | Basis |
|---|---|---|---|
| 7200 rpm mechanical, CMR | 150-250 MB/s | 100-200 per second | estimate, typical current drives |
| Mechanical, drive-managed SMR | as CMR | as CMR | estimate; reads behave like CMR, writes do not |
| SATA SSD | 500-550 MB/s | 50,000-90,000 per second at queue depth 8-32 | estimate, typical vendor figures |
| NVMe SSD | 2-7 GB/s | 200,000-800,000 per second | estimate, typical vendor figures |
| Cloud volume, IOPS-capped | 125 MB/s | 3,000 per second | estimate, a general-purpose volume at its baseline (for example AWS gp3) |
| Bench host disk (cloud VM storage, not NVMe-class) | 538 MiB/s | 113 MiB/s, about 29,000 per second | **measured**, [storage-engine-eval](../storage-engine-eval/results.md) |

Other inputs:

- Sample size: 3.86 million chunks, 15.06 GB requested (measured, [#568
  results](../sampler-bin-range/results.md)). The slots they occupy span about
  16.2 GB (calculated: 3.86 million x 4,201).
- Hashing floor: the fastest warm full samples took 31 to 34 s on the 8-vCPU
  pebble bench node and were CPU-bound (measured, [#273
  results](../reserve-proof-mode/results.md), [#568
  results](../sampler-bin-range/results.md)). A 4-core host hashes about half as
  fast (estimate).
- Mechanical-drive cost of a forward skip: shorter than about a track (on the
  order of 1 to 2 MB, estimate), it costs about the time to rotate past it, so a
  dense sorted sweep runs at about media speed; longer, it costs a seek plus on
  average half a rotation, 4.2 ms at 7200 rpm (calculated: 60 / 7200 / 2), so 5
  to 8 ms in total for a skip of a few megabytes (estimate). A jump to an
  unrelated extent anywhere on the drive is a long random seek, 8 to 12 ms with
  the rotation (estimate, typical average seek of 4 to 8 ms plus 4.2 ms); the
  extent seeks use that figure because a neighbourhood's extents are spread over
  the whole drive.
- Stores, in slots of 4,201 bytes, with a full 1 million chunk cache (calculated
  from `DefaultReserveCapacity` = 4,194,304, `pkg/storer/storer.go:308`):
  - doubling 0: 5.19 million slots, 21.8 GB;
  - doubling 1: 9.39 million, 39.4 GB;
  - doubling 3: 34.55 million, 145.2 GB (141 GB without the cache);
  - 256 neighbourhoods (hypothesis case, doubling 8): about 1.075 billion, about
    4.5 TB, which fits the operator's 16 TB.
- "Cold" means the sampled data is not in the page cache. A single-neighbourhood
  store of about 22 GB can be largely cached on a host with 32 GB of RAM, and
  then none of this matters. A multi-terabyte store cannot be cached.
- Index on SSD unless stated. With the index on the mechanical drive, add the
  index time from "The index is the next limit".

### Sample duration, cold

"Sort, capped" is `sampler-sort-window` at its 1,048,576 cap, so 4 sweeps for
3.86 million chunks. "Sort, whole" is the proposed whole-neighbourhood sort, one
sweep, with today's 4 KB reads in a single stream through the locked `GetInto`,
so it includes about 5 to 20 s of random lookups on the SSD-resident index
(estimate, see "Arrival mode cannot reuse steps 3 and 4"). "Prefix extents" is
the read stage above. Locate, sort and read run one after another, so their
times add.

**Table: estimated cold classic-sample time on a 7200 rpm CMR drive, index on an
SSD, 3.86 million sampled chunks (fits: Y within about 520 s at 5 s blocks, and
Y2 also within about 210 s at 2 s blocks)**

| Store | Today, unsorted | Sort, capped | Sort, whole | Prefix extents |
|---|---|---|---|---|
| Doubling 0 (21.8 GB) | 5.4-10.7 h | 350-580 s (Y at the fast end) | 95-165 s (Y2) | 80-130 s (Y2) |
| Doubling 1 (39.4 GB) | 5.4-10.7 h | 630-1,050 s | 165-285 s (Y; Y2 only at the fast end) | 80-130 s (Y2) |
| Doubling 3 (145.2 GB) | 5.4-10.7 h | 39-65 min | 585-990 s | 80-130 s (Y2) |
| 256 neighbourhoods, hypothesis (4.5 TB) | 5.4-10.7 h | 5.4-8.6 h | 5.0-8.3 h | 80-130 s (Y2) |

How the rows are calculated (all estimates from the device table):

- Unsorted: 3.86 million reads at 100 to 200 per second.
- Sorted: each sweep passes over the whole store at 150 to 250 MB/s while the
  gaps are shorter than a track (doubling 3: 145.2 GB / 250 to 150 MB/s is 581
  to 968 s per sweep), plus the lookups for the whole sort. At 256
  neighbourhoods the capped sort's gaps are about 4.5 MB (calculated: 1.075
  billion / 1 million slots per window, x 4,201 bytes), so each read costs 5 to
  8 ms (5.4 to 8.6 h). The whole sort's gaps are about 1.17 MB (calculated:
  1.075 billion / 3.86 million x 4,201 bytes), shorter than a track, so it costs
  one full sweep of the 4.5 TB store at 150 to 250 MB/s, about 5.0 to 8.3 h.
- Prefix extents: 16.2 GB at 150 to 250 MB/s (65 to 108 s) plus about 940 extent
  seeks at 8 to 12 ms (8 to 11 s), plus about 5 to 10 s for the `chunkBin` walk,
  the `retrievalIdx` range scan and two sorts on an SSD-resident index
  (estimate; the walk alone measured about 1.5 s on the bench SSD, [#273
  results](../reserve-proof-mode/results.md)). The same at every store size,
  because only the neighbourhood's own extents are read. Hashing overlaps the
  reads; on a 4-core host it may set the floor at about 60 to 90 s (estimate).

Reading of the table:

- **Doubling 0:** prefix extents take about 16 to 21% less time than a whole
  sort (1.19 to 1.27 times faster, calculated from the row), which does not
  justify them. Both fit even the 2 s budget.
- **Doubling 1:** a whole sort fits at 5 s blocks, and at 2 s blocks only at the
  fast end; prefix extents fit both and are about 1.3 to 3.6 times faster
  (calculated from the row).
- **Doubling 3:** only prefix extents fit either budget, about 4.5 to 12 times
  faster than a whole sort (calculated from the row).
- **256 neighbourhoods:** only prefix extents fit, about 150 to 480 times faster
  than today (calculated from the estimates in the row). This row is a
  hypothesis case, see the Summary.

**Table: estimated cold classic-sample time on other devices, index on an SSD,
3.86 million sampled chunks**

| Device | Store | Today, unsorted | Sort, whole | Prefix extents |
|---|---|---|---|---|
| SMR mechanical | any | as CMR | as CMR | as CMR (reads) |
| SATA SSD | doubling 0 | 43-77 s (Y2) | 45-64 s (Y2) | 36-51 s (Y2) |
| SATA SSD | doubling 3 | 43-77 s (Y2) | 48-97 s, more with large readahead (Y2) | 36-51 s (Y2) |
| NVMe SSD | any size | 31-44 s, hashing floor (Y2) | same | 36-44 s (Y2) |
| Cloud volume, 3,000 IOPS | doubling 0 | about 1,290 s | about 180-195 s (Y2) | about 135-140 s (Y2) |
| Cloud volume, 3,000 IOPS | doubling 3 or more | about 1,290 s | 1,165 s or more | about 135-140 s (Y2) |
| Bench host disk | doubling 0 | 115-141 s **measured** (Y2) | 44-59 s (Y2) | 36-44 s (Y2) |

How the rows are calculated:

- SATA SSD: 3.86 million random reads at 50,000 to 90,000 per second is 43 to 77
  s; with the measured 2.2x read amplification, 33.7 GB at 530 MB/s is about 64
  s. Prefix mode: 16.2 GB with one large read at a time at 400 to 550 MB/s is 29
  to 41 s; hashing overlaps the reads and its floor of 31 to 34 s (measured, 8
  vCPU) sets the low end, so reading and hashing take 31 to 41 s; then the index
  steps (walk, range scan, sorts), 5 to 10 s on an SSD index, the same figure as
  in the mechanical-drive table: 36 to 51 s (estimate). Whole sort at doubling
  0: the sample is about 74% of the slots, so readahead sweeps the whole 21.8 GB
  at 500 to 550 MB/s, 40 to 44 s, plus 5 to 20 s of lookups: 45 to 64 s
  (estimate). At doubling 3 the wanted slots are about 1 in 9, so the reads are
  about as costly as random ones, 43 to 77 s, plus the lookups; with a large
  readahead setting the drive may read the whole 145 GB instead, which would be
  far slower (estimate). Prefix extents are therefore about 1.25 times faster
  than a whole sort at doubling 0 and up to about 2 times at doubling 3 on a
  SATA SSD (calculated from these estimates).
- NVMe: 3.86 million reads at 200,000 per second or more is under 20 s, below
  the hashing floor whatever the layout. Prefix mode is the hashing floor, 31 to
  34 s, plus the 5 to 10 s index steps, 36 to 44 s, and gains nothing
  (estimate).
- Cloud volume: 3.86 million / 3,000 is 1,287 s. Sequentially, 16.2 GB at 125
  MB/s is 130 s, plus the 5 to 10 s index steps, 135 to 140 s. A whole sort
  reads the whole store once plus 5 to 20 s of walk and lookups: 21.8 GB at
  doubling 0 (about 180 to 195 s), 145.2 GB at doubling 3 (about 1,165 s or
  more).
- Bench host: 3.86 million random reads at the measured 29,000 per second is 133
  s (calculated), which matches the measured cold 115 to 141 s and supports the
  model. Sequentially, 16.2 GB at 538 MiB/s is about 29 s (calculated), so a
  cold sample there could fall to the hashing floor plus the index steps, 36 to
  44 s, about 3 times faster (estimate). A whole sort there sweeps 21.8 GB at
  538 MiB/s, about 39 s, plus 5 to 20 s of lookups, 44 to 59 s (estimate). Warm
  samples would not change.

### The windowed sample (#273)

The windowed sample reads about 950 chunks (measured: 910 and 949, [#273
results](../reserve-proof-mode/results.md)) whose addresses share `d + 12` bits
(`pkg/storer/windowedsample.go:45-50`, `:83-85`). With L = 14 they all sit in
one group, about 0.5 GB at depth 9 (calculated: 16.2 GB / 32).

- Mechanical drive, today: 950 reads at 100 to 200 per second, 4.8 to 9.5 s
  (calculated from the device table).
- Prefix extents: the reads stay inside one 0.5 GB region, so each seek is
  short, about 1 to 2 ms (estimate, typical short-seek times for nearby tracks),
  plus on average half a rotation, 4.2 ms (calculated). That is about 5 to 6.5
  ms per read, 4.8 to 6.2 s for 950 (calculated from those estimates). A few
  seconds either way, inside even the 2 s budget.
- SSD and NVMe: no change. The measured windowed time, about 1.5 s, is the index
  walk, not the reads ([#273 results](../reserve-proof-mode/results.md)).

Prefix placement is not worth doing for the windowed sample.

### Write path

A write is one buffered `pwrite` in both modes (`pkg/sharky/shard.go:185-195`);
sharky does not `fsync` data. What reaches the drive depends on how many places
are written at once and how much writeback can merge.

- **Steady state, both modes.** Arrivals refill holes spread over the store, so
  the drive sees scattered small writes in both modes. At 1 to 10 chunks per
  second (assumption, see option (c)) any drive keeps up.
- **Fill, arrival mode.** 32 appending streams, one per shard, which writeback
  merges into large writes. Mechanical drives handle this well.
- **Fill, prefix mode.** Pull-sync delivers chunks in bin and bin ID order, not
  by address, so a fill writes to every open extent at once: about 32 per
  neighbourhood at depth 9, about 256 at doubling 3, about 8,192 at 256
  neighbourhoods (calculated). At up to 1,000 chunks per second, an extent
  receives about 31, 3.9 or 0.12 chunks per second respectively. With dirty
  pages written back after about 5 to 30 s (Linux defaults, estimate), each
  write-back of an extent carries about 150 to 900, 20 to 120, or 1 to 4 chunks.
  At doubling 3 that is about 10 to 50 separate writes per second (calculated),
  within a mechanical drive's 100 to 200 operations per second but taking part
  of them. At 256 neighbourhoods, 1,000 chunks per second spread over 8,192 open
  extents touch about 3,700 distinct extents in a 5 s writeback interval
  (calculated: 8,192 x (1 - e^(-5,000/8,192))) and about 8,000 in 30 s, so
  writeback issues about 270 to 750 separate writes per second of 1 to 4 chunks
  each, 4 to 16 KB (calculated), at or beyond the drive's limit, so a fill there
  is capped by write seeks and competes with reads (estimate). On a CMR drive
  the prefix-mode fill is therefore slower than arrival mode once a store holds
  many groups; how much is measured.
- **Import into prefix mode.** An address-sorted import writes one group at a
  time, one appending stream, so it does not have this problem; an unsorted
  import does.
- **SMR drives.** Drive-managed SMR absorbs scattered writes in a cache region
  and rewrites whole zones later; sustained scattered writes can fall to a small
  fraction of the drive's sequential rate once that cache is full (estimate,
  general SMR behaviour, not measured here). Prefix mode with many open extents
  produces exactly that pattern during a fill, so it is expected to be worse
  than arrival mode on SMR (estimate). Steady state is a few kilobytes per
  second and is not expected to matter. `fallocate` does not write data
  (estimate).
- **Eviction.** Releasing a slot is an in-memory bit flip
  (`pkg/sharky/slots.go:79-84`); in prefix mode it also bumps two counters.
  Eviction cost is index work and does not change.

### Retrieval

Serving a retrieval request is one `retrievalIdx` lookup and one read at the
chunk's location, in both modes. The requested chunks are random, so each read
is a seek in both modes. Unchanged (estimate).

### Disk space

**Table: disk slack from partly filled extents, per neighbourhood of about 16.2
GB of slots (calculated: 3.86 million x 4,201 bytes), 17.2 MB extents, in steady
state**

| Group bits L | Depth d | Groups per neighbourhood | Average slack (half an extent per group) | One extent per group |
|---|---|---|---|---|
| 14 | 9 | 32 | 0.28 GB, 1.7% | 0.55 GB, 3.4% |
| 14 | 10 | 16 | 0.14 GB, 0.9% | 0.28 GB, 1.7% |
| 16 | 9 | 128 | 1.10 GB, 6.8% | 2.20 GB, 13.6% |
| 16 | 10 | 64 | 0.55 GB, 3.4% | 1.10 GB, 6.8% |

The percentages are the same for any number of neighbourhoods held, because each
neighbourhood brings its own groups. That is why L = 14 is chosen over 16.

The table is not a bound. Other contributions:

- **After a radius increase**, the abandoned groups' extents stay partly
  occupied until the rest of the old bin is evicted, and pinned chunks or cache
  and upload references can keep single slots alive indefinitely. In the worst
  case that is up to the whole old bin, half of the in-radius slots, held in
  partly used extents (calculated bound). Handing those extents to `misc` lets
  their holes be reused, so the space is not lost, but it is not released
  either. The Phase 1 radius test measures it.
- The `misc` group: one open extent, 17.2 MB (calculated).
- Holes from batch expiry: present in both modes; in prefix mode each group
  refills only its own holes. Their steady-state share is expected to be similar
  (estimate) and is measured.
- Today a store never shrinks without `bee db compact` either; prefix mode does
  not change that.

### Memory

- Extent map: 2 bytes per extent on disk (`extents_NNN`, the owner); in memory
  also a used count derived from `free_NNN` on load, about 4 bytes per extent.
  About 940 extents per neighbourhood, so about 4 KB per neighbourhood and about
  1 MB for 256 neighbourhoods (calculated). Per-group lists of extents with free
  slots are of the same order.
- Free-slot bit vectors: unchanged. They are already held fully in memory
  (`pkg/sharky/slots.go:33-41`): about 134 MB for a 4.5 TB store (calculated:
  1.075 billion slots / 8), today and in prefix mode alike.
- Sampler read stage, for the duration of a sample: about 180 to 195 MB of
  items, about 35 MB of run buffers and about 0.5 MB of release watch
  (calculated above), per concurrent sample. This is the largest new cost. If
  Phase 1 shows that many items fall outside the watched extents, the watch can
  cover every slot of every shard instead: 1 bit per slot, about 4.3 MB at
  doubling 3 and about 134 MB for a 4.5 TB store, per concurrent sample
  (calculated: 34.55 million and 1.075 billion slots / 8).

### CPU

- Placement: taking the top 14 bits of an address and scanning a 512-byte extent
  bit vector (4,096 bits) per write. Negligible against the write (estimate).
- Sampler: sorting 3.86 million items twice (by address, then by location),
  about 1 to 2 s on one core (estimate). The fallback path costs as today, per
  chunk that takes it.

### Write amplification and index writes

- Recommended design: none in steady state. A `Location` is written once, as
  today. The extent map is written on clean close only, about 2 KB per
  neighbourhood (calculated).
- Migration by export and import: one full rewrite of the data and of the
  reserve indexes, once (about six index writes per chunk at a reserve put, from
  [#30](https://github.com/crtahlin/wasp/issues/30)). Migration by resync: the
  same writes, plus the network transfer.
- For comparison, option (c) online: 0.36 to 3.6 GB data written per day plus as
  much read and 86,000 to 864,000 index writes (calculated from the assumed 1 to
  10 chunks per second); options (a) and (d): about 16 GB and 3.86 million index
  writes per neighbourhood held, per radius change (calculated).

### The index is the next limit

Placement fixes the sharky reads. It does nothing for the index:

- The index takes about 449 to 566 bytes per chunk (calculated from index sizes
  measured on two bench nodes on 2026-12-10, see "Sizing the SSD and RAM"). A
  256-neighbourhood store is almost all reserve, so it would carry about 598 to
  608 GB of index (calculated: 1.075 billion x 556 to 566 bytes per reserve
  chunk), far beyond memory.
- **In a real round** the `chunkBin` walk covers only the node's own
  neighbourhood (see "What the sample reads"): about 3.86 million entries of
  about 106 bytes ([#568 spec](../sampler-bin-range/spec.md)), about 410 MB
  (calculated). The `retrievalIdx` range scan adds about 200 MB (calculated). On
  a mechanical drive both are range scans, about 3 to 4 s at media speed
  (calculated), but a log-structured index spreads a key range over several
  files and levels, so 5 to 60 s is the honest range (estimate, unmeasured).
- **For `/rchash` with a far anchor** on a doubled store, the walk can cover
  many neighbourhoods (`sample.go:279-285`): at doubling 8 up to half the
  store's `chunkBin` entries, tens of GB, several minutes on a mechanical drive
  (estimate). That affects measurement runs, not rounds.
- Per-chunk random index lookups would be hours on a mechanical drive; the read
  stage above has none on its normal path.

So for prefix mode on mechanical drives the index must sit on an SSD (by linking
the sharky directory onto the mechanical drive and leaving the index on the SSD;
there is no wasp setting for it, see "Separating the index and chunk stores").
The sample alone would not require it, but normal operation does; see "Index on
the mechanical drive" in "Sizing the SSD and RAM". The measurement records the
index share separately.

### Summary per device

**Table: cost and gain of prefix extents per device type, cold sample, index on
an SSD, 3.86 million sampled chunks (all estimates unless marked)**

| Device | Single neighbourhood (doubling 0) | Several neighbourhoods (doubling 1-3) | Hundreds of neighbourhoods (hypothesis) | Write path | Worth it? |
|---|---|---|---|---|---|
| 7200 rpm CMR | 16-21% less time than a whole sort (1.19-1.27x) | about 1.3-3.6x over a whole sort at doubling 1, about 4.5-12x at doubling 3, the only option inside the round there | about 150-480x over today; the only option that fits | fill slower with many groups, to be measured | yes, from doubling 1 to 3; for shared stores if the fill cost is acceptable |
| SMR | as CMR for reads | as CMR | as CMR | fill expected worse than arrival mode | only if the fill measurement is acceptable |
| SATA SSD | up to about 2x over today, about 1.3x over a whole sort | up to about 2x over a whole sort at doubling 3 | same | unchanged | no; the gain does not justify the change |
| NVMe SSD | none, a few seconds of extra work | same | same | unchanged | no |
| Cloud volume, IOPS cap | about 9x over today, about 1.3-1.4x over a whole sort | about 8x over a whole sort at doubling 3 | about 9x over today | fill slower with many groups, to be measured | yes, from doubling 1 |
| Bench host disk | about 3x over today cold (**measured** baseline), about 1.3x over a whole sort | similar | not tested | unchanged | no |

It costs about 1 to 3.4% disk in steady state (more after radius increases),
about 220 MB of memory during a sample, a slower fill on mechanical drives once
many groups are open, and a fresh store (resync) or, for small stores, an export
and import.

**Bottom line.** Prefix extents are worth building for operators who run
mechanical drives or IOPS-capped cloud volumes **and** hold more than one
neighbourhood in a store that does not fit in memory, with the index on an SSD.
At doubling 3, which wasp supports with `--max-reserve-capacity-doubling` raised
from its floor of 1 (`pkg/node/node.go:295` onward), nothing else brings a cold
mechanical-drive sample inside the round (estimate); the shared store of the
operator report is the same case at a larger scale, but is not a supported
setup. For everyone else, including every single-neighbourhood store and every
SSD or NVMe node, a whole-neighbourhood sort, a much smaller change to the
sampler alone, gets the same or nearly the same result. If Phase 0 shows that
the index, not the data reads, dominates on a mechanical-drive store, the order
of work reverses: fix the index side first.

## Sizing the SSD and RAM

Prefix mode on mechanical drives needs the index on an SSD (see "Index on the
mechanical drive" below). This section sizes that SSD and the RAM from our own
measurements, so it does not depend on the operator report.

### Measured on two bench nodes

Measured on 2026-12-10 with `du -sb`, read-only, on the running nodes. Both
index stores are pebble (marker file `.storage-engine` reads `pebble`; 207 and
221 `.sst` files, no `.ldb` files; checked the same day), so the range below is
for pebble on both. Chunk counts, including the pinned counts, come from the
node's `/debugstore` endpoint in the same probe run.

**Table: index and chunk store sizes on two bench nodes, 2026-12-10 (measured)**

| Node | indexstore (B) | sharky (B) | Reserve chunks | Cache chunks | Pinned chunks | Total chunks |
|---|---|---|---|---|---|---|
| bench-2, mainnet, pebble | 2,256,350,260 | 19,747,080,056 | 4,057,479 | 514,172 | about 3,102 | about 4.575 million |
| bench-1, testnet, pebble | 2,160,488,340 | 21,775,931,789 | 3,814,624 | 996,039 | about 927 | about 4.81 million |
| Total | 4,416,838,600 | 41,523,011,845 | 7,872,103 | 1,510,211 | about 4,029 | about 9.39 million |

Derived (calculated from the measured sizes and counts in the table):

- **Index bytes per stored chunk:** about 493 B (bench-2) and about 449 B
  (bench-1).
- **Index bytes per reserve chunk** (index divided by the reserve count only):
  about 556 B and about 566 B. Reserve chunks carry more index entries than
  cache chunks (`chunkBin`, batch radius, stamp entries besides `retrievalIdx`),
  so a store that is mostly reserve is closer to these.
- **Sharky bytes per chunk, slots plus free slots:** about 4,316 B and about
  4,526 B, counting pinned chunks (above the 4,201-byte slot because of free
  slots).
- **Index as a share of sharky:** about 11.4% and 9.9%. For a store that is
  almost all reserve, about 12.5 to 12.9% (calculated: 556 / 4,316 and 566 /
  4,526). That figure mixes denominators: it attributes the whole index to the
  reserve chunks, while the sharky bytes per chunk include the cache and its
  free-slot overhead. It is therefore a likely upper estimate.

These replace the earlier figure of about 470 B per chunk, which came from an
older 1.8 GB index on another bench store
([storage-engine-eval](../storage-engine-eval/results.md)). The earlier figure
was lower; the figures in this spec now use 449 to 566 B per chunk, the upper
end for reserve-heavy stores.

### SSD for the index, per mechanical-drive size

- **Index size.** About 12.5 to 12.9% of the chunk store for a store that is
  mostly reserve (calculated above, an upper estimate), and down to about 9.9%
  for a store with as much cache as bench-1. A 4 TB chunk store that is full is
  mostly reserve, so its index is about 500 to 516 GB (calculated). One wasp
  node cannot fill a 4 TB drive: its limit there is doubling 7, about 2.26 TB of
  reserve (second table below).
- **Headroom for compaction.** Pebble, like other log-structured stores, writes
  the output of a compaction before it deletes the inputs, and keeps obsolete
  versions of keys until a compaction removes them, so it needs free space
  beyond the live data (general behaviour of log-structured stores, described in
  Pebble's and RocksDB's documentation; the amount was not measured here). The
  assumption is that a third of the SSD stays free: SSD size = index x 1.5.
- **Per TB of chunk storage used:** about 125 to 129 GB of index and about 188
  to 194 GB of SSD with headroom for a mostly-reserve store (calculated). About
  **200 GB of SSD per TB of chunk storage used** is the conservative bound.
- **For one wasp node:** about 112 to 114 GB of SSD per TB of drive
  (calculated from the second table), because its reserve is capped at the
  largest doubling that fits: 512 GB of SSD for a 4 TB drive, 1 TB for 8 TB.

Two tables, for two setups. The first is per TB of chunk storage actually used,
not per drive size: it fits a drive filled by several nodes sharing it, or by a
shared multi-identity store like the operator's, and is the conservative bound.
The second is for one wasp node: a reserve grows in powers of two, at doubling
`d` it is 2^d x 4,194,304 chunks x 4,201 B, about 2^d x 17.6 GB (calculated),
so a drive holds at most the largest doubling that fits, and the rest of the
drive is not used by the reserve.

**Table: SSD needed for the index per TB of chunk storage used, mostly-reserve
store (calculated; index 12.5 to 12.9% of the chunk store, a likely upper
estimate, x 1.5 headroom, rounded up to a common SSD size)**

| Chunk storage (HDD) | Chunks held (about) | Index | With headroom | SSD to buy |
|---|---|---|---|---|
| 1 TB | 0.22 to 0.23 billion | 125-129 GB | 188-194 GB | 256 GB |
| 4 TB | 0.88 to 0.93 billion | 500-516 GB | 750-774 GB | 1 TB |
| 8 TB | 1.77 to 1.85 billion | 1,000-1,032 GB | 1,500-1,548 GB | 2 TB |
| 16 TB | 3.5 to 3.7 billion | 2,000-2,064 GB | 3,000-3,096 GB | 4 TB |

Chunks held are calculated at 4,316 to 4,526 B per chunk. The 256 GB SSD for 1
TB, here and in the second table, is a deliberate round-up for margin.

**Table: largest doubling each drive size holds, and the index at that doubling
(calculated; reserve 2^d x 4,194,304 chunks x 4,201 B, index 556 to 566 B per
reserve chunk, x 1.5 headroom; doubling above 1 needs
`--max-reserve-capacity-doubling` raised)**

| Drive | Largest doubling | Reserve at that doubling | Index | With headroom | SSD to buy |
|---|---|---|---|---|---|
| 1 TB | 5 | 0.56 TB | 75-76 GB | 112-114 GB | 256 GB |
| 4 TB | 7 | 2.26 TB | 299-304 GB | 448-456 GB | 512 GB |
| 8 TB | 8 | 4.51 TB | 597-608 GB | 896-912 GB | 1 TB |
| 16 TB | 9 | 9.02 TB | 1,194-1,215 GB | 1,791-1,823 GB | 2 TB |

Doubling 9 on a 16 TB drive is theoretical at today's network depth of about 9
(measured: storage radius 9 on the bench nodes):
it would mean a storage radius of 0, the whole network's data.

### RAM: what fits and what does not

- **The whole index does not fit** for multi-terabyte stores: about 500 to 516
  GB for 4 TB and about 2.0 to 2.1 TB for 16 TB of chunk storage used
  (calculated above, assuming a filled drive).
- **One neighbourhood's index slice fits:** about 4.2 million reserve chunks x
  556 to 566 B, about 2.3 to 2.4 GB (calculated). A sample touches less of it:
  the `chunkBin` walk, about 410 MB, and the `retrievalIdx` range, about 200 MB
  (calculated, see "The index is the next limit").
- **Bloom filters.** The pebble store in this repository sets a bloom filter of
  10 bits per key on every level (`pkg/storage/pebblestore/store.go:91-96`),
  about 1.25 B per key. With about 5 to 6 index keys per reserve chunk
  (estimate, from the about six index writes per reserve put in
  [#30](https://github.com/crtahlin/wasp/issues/30)), that is about 6 to 8 B per
  chunk: about 5.5 to 7.0 GB of filters at 4 TB and about 22 to 28 GB at 16 TB
  (calculated). The two membership checks that run all the time use one key
  each: pull-sync's `ReserveHas` looks up a batch-radius item
  (`pkg/pullsync/pullsync.go:397`,
  `pkg/storer/internal/reserve/reserve.go:395-397`) and a chunk-store `Has`
  looks up `retrievalIdx`; their filters are about 1.1 to 1.2 GB each at 4 TB
  (calculated).
- **Block cache.** The default `db-block-cache-capacity` is 32 MB, raised to 64
  MB usable with Pebble (`cmd/bee/cmd/cmd.go:394`, `pkg/storer/storer.go:287`,
  substituted at `:505-506`). Pebble keeps filter blocks in that cache rather
  than holding all of them in memory (estimate from Pebble's design; not checked
  in the vendored code), so at the default almost none of a multi-terabyte
  store's filters stay cached.
- **SST index blocks and the table cache.** Each SST file also has an index
  block that a lookup reads, and Pebble keeps open only a limited number of
  files: a running node uses 200 (`db-open-files-limit`,
  `cmd/bee/cmd/cmd.go:393`, passed through `cmd/bee/cmd/start.go:378` and
  `pkg/node/node.go:1205`, applied at `pkg/storer/storer.go:481-482`); 256 is
  only the storer's fallback default (`pkg/storer/storer.go:280`, `:743`), used
  by the offline `bee db` tools. A 500 GB to 2 TB index has thousands of SSTs
  (estimate, at Pebble's usual file sizes of tens of MB), so a cold membership
  check can cost a table open, an index-block read and a filter-block read, all
  on the SSD. One SSD read per check is therefore a lower bound. The 10-bit
  filter itself is set on reasoning: `pkg/storage/pebblestore/store.go:77-90`
  records that it measured no gain in its benchmark and is expected to pay only
  for data below level 0. On an SSD that is acceptable; raising the block cache
  to hold the filters is an option for large hosts, and its effect would need
  measuring before it becomes a recommendation (rule 8).
- **Free-slot bit vectors** (today's code, unchanged): about 119 MB at 4 TB and
  about 476 MB at 16 TB (calculated: 1 bit per slot, 4e12 / 4,201 slots / 8).
- **The prefix-mode sampler stage:** about 220 MB per concurrent sample (see
  "Memory").

**What this means for a 64 GB host** (estimates, adding the items above; the 4
TB and 16 TB figures assume a filled drive, so they are the upper case for one
node):

- **4 TB of chunk storage:** filters 5.5 to 7.0 GB if all were cached, bit
  vectors about 0.1 GB, sampler about 0.2 GB, plus the node's own working
  memory. That leaves tens of GB for the page cache, enough to hold a sampled
  neighbourhood's index slice (2.3 to 2.4 GB) and a larger block cache if one is
  set. Comfortable.
- **16 TB of chunk storage:** filters 22 to 28 GB if all were cached, bit
  vectors about 0.48 GB, sampler about 0.2 GB. It fits, but caching all filters
  would take up to almost half the RAM; at the default block cache they are not
  cached and are read from the SSD as needed. Workable with an SSD index; not
  with the index on the mechanical drive.

### Index on the mechanical drive

Putting the index on the mechanical drive is not only a cost to the sample (the
5 to 60 s in "The index is the next limit"). In normal operation three other
loads hit the index all the time, and with the index on the same drive as the
chunk data they compete with it for the head:

- **Pull-sync membership checks:** one `ReserveHas` per offered chunk, from one
  goroutine per syncing peer (`pkg/storer/reserve.go:517-525`). At up to 1,000
  chunks per second during a fill, with filters not cached at the default block
  cache, many of these become random reads (estimate).
- **Retrieval lookups:** one `retrievalIdx` lookup per served chunk, random.
- **Compaction writes:** an LSM store rewrites each byte of index several times
  as it moves down the levels (write amplification, about six index writes per
  reserve put before compaction,
  [#30](https://github.com/crtahlin/wasp/issues/30)), as large sequential writes
  that move the head away from the data.

This matches the operator report: they kept part of the chunk index in RAM to
stop pull-sync "do we have it" lookups from hitting the drives.

**Conclusion: an SSD index is a hard requirement for prefix mode on mechanical
drives, not an optimisation.** Prefix mode moves the sample's data reads onto
long sequential runs; leaving the index on the same drive puts the random index
I/O of pull-sync, retrieval and compaction between those runs. How to place the
two stores on different devices is in "Separating the index and chunk stores".

## Separating the index and chunk stores

Prefix mode on mechanical drives needs the index on an SSD and the chunk data on
the mechanical drive (see "Sizing the SSD and RAM"). This section says how to
put them there with the code as it is, and what the node must check so that a
missing drive cannot destroy data.

### What the code fixes

- The node opens its store at `<data-dir>/localstore` (`pkg/node/node.go:1198`,
  `DataPathLocalstore = "localstore"` in `pkg/util/ioutil/ioutil.go:15`).
- Under it the two store directories have fixed names: `indexPath =
  "indexstore"` and `sharkyPath = "sharky"` (`pkg/storer/storer.go:310-311`).
- `initStore` stats `indexstore` and creates it with `os.MkdirAll` if it does
  not exist (`pkg/storer/storer.go:328-335`). The sharky setup stats `sharky`
  and creates it with `os.Mkdir` (`pkg/storer/storer.go:624-628`), then runs the
  dirty-start recovery, which writes `.DIRTY` into it
  (`pkg/storer/storer.go:631`, `pkg/storer/recover.go:33-39`), then opens the
  shard files through `dirFS`, which creates any missing file (`O_CREATE`,
  `pkg/storer/storer.go:218-220`).
- The offline paths use the same names under the same base path: `bee db
  compact` (`pkg/storer/compact.go:35`), the dirty-start recovery
  (`pkg/storer/recover.go:33`), and the validate functions behind `bee db
  validate` and `bee db validate-pin` (`pkg/storer/validate.go:73`, `:194`;
  `ValidateReserve`, `pkg/storer/validate.go:28`, with its `sharky.New` at
  `:41`, is not called from the command line). Whatever
  placement the running node sees, these see too.
- There is no setting to place either store elsewhere. Placement is done by the
  file system.

### Recommended: a symbolic link into a subdirectory of the mounted drive

Keep the data directory, and with it `indexstore`, on the SSD. Mount the
mechanical drive at a path of its own, for example `/mnt/hdd1`, create a
subdirectory on it, for example `/mnt/hdd1/bee-sharky`, owned by the node's user
(`bee` in the packaged unit), and make `<data-dir>/localstore/sharky` a symbolic
link to that subdirectory.

The reason is what happens when the drive is missing. The link then points at
nothing: `os.Stat` reports that the path does not exist, and the `os.Mkdir` that
follows fails, because the link itself is there. The node fails to start and
writes nothing under the sharky path; `initStore` and the core migration
(`pkg/storer/storer.go:532-540`) may still have opened and written to the index
before that. Until the start-up check below is built, this failure exits with
status 1, and the packaged unit (`Restart=always`, `RestartSec=5s`,
`packaging/bee.service:12-13`) restarts the node every 5 s until the drive is
back. Link to a subdirectory of the mounted drive, never to the mount root. A
link that points at the mount root itself (`/mnt/hdd1`) does not have this
property, because the empty mount point is an ordinary directory when the
drive is missing; it has the same risk as the direct mount below, and it
weakens the planned nuke check (see "`bee db nuke` on a split node").

Backup and copy tools may copy the link instead of the data behind it unless
told otherwise; check the tool's settings for symbolic links.

For the packaged default data directory `/var/lib/bee`
(`packaging/bee.yaml:175`), an `/etc/fstab` line for an XFS drive looks like:

```
UUID=<uuid-of-the-drive>  /mnt/hdd1  xfs  defaults,noatime,nofail,x-systemd.device-timeout=30s  0  0
```

and for ext4 the same with `ext4` and a last field of `2` (XFS is not checked at
boot by `fsck`, ext4 is). Use the file system's UUID, not a device name, which
can change between boots. `nofail` with a device timeout keeps a headless server
booting, with its SSH server, when the drive is missing; without it the server
would stop in emergency mode. The node is kept from starting without the drive
by the systemd drop-in below and by the start-up checks, not by the boot.

### Alternative: mount the drive directly at the sharky directory

Mount the drive at `<data-dir>/localstore/sharky` itself. The node sees an
ordinary directory. The hazard: when the drive is missing, the mount point is an
empty directory on the SSD, and today's code fills it (next subsection). Use it
only together with the drop-in and, once built, the start-up checks.

### Hazard: starting without the drive

With today's code, if the sharky directory is an empty directory or does not
exist, the storer creates it if needed, writes `.DIRTY` into it, and opens new,
empty shard files there without an error, while the index still names chunks in
the shard files on the missing drive. Reads of those chunks fail, and new chunks
are written to the SSD.

The worse case needs three steps: a start without the drive, then an unclean
exit, which leaves `.DIRTY` and the empty shard files in the directory on the
SSD, then another start without the drive. That start runs recovery; the shard
files exist, so recovery opens them (`pkg/sharky/recovery.go:34-37` fails only
when a shard file is missing), reads every indexed chunk, finds them unreadable,
and deletes their index entries (`pkg/storer/recover.go:75-119`). The node then
forgets the data that is still on the drive.

A second case: a drive mounted late, over the sharky directory of a node that is
already running, hides the files on the SSD that the node still has open; the
node keeps writing to those hidden files.

### Mitigations

- **(a) Operator side, now, for every split node in any mode:** make the service
  depend on the mount with a systemd drop-in, for example
  `/etc/systemd/system/bee.service.d/mount.conf`:

  ```
  [Unit]
  RequiresMountsFor=/mnt/hdd1/bee-sharky
  ```

  `RequiresMountsFor=` adds `Requires=` and `After=` on the mount unit, so the
  node does not start before the drive is mounted. It stops the node only when
  the mount unit is stopped explicitly, not when the mount disappears;
  `BindsTo=` on the mount unit covers that case, as an option. Neither catches a
  failing drive that stays mounted and returns I/O errors. A unit whose
  dependency failed at boot stays failed and does not start by itself when the
  drive appears later; the operator starts it.
- **(b) Implementation requirement: two record files in the index directory.**
  A record on the chunk-store drive (`sharky/layout`) cannot protect against
  that drive being missing, so the node keeps two small files next to the
  existing engine marker (`.storage-engine`, `pkg/storer/storer.go:379`
  onward) in the index directory:
  - **`indexstore/.storage-mode`, the mode record:** the placement mode. Written
    only when a store is created in prefix mode (created as defined in "Layout
    parameters": no mode record, no `retrievalIdx` entry, no shard file with a
    nonzero size; a split record does not count), after `sharky.New` has
    succeeded, whatever the devices. It is written by the node start, or by `bee
    db import reserve` when it creates a prefix store, with the same steps and
    order. On such a fresh store `sharky/layout` is written first, with the same
    steps as the records (below), and the mode record only once the layout is
    durable. If the mode record cannot be written at creation, the node logs at
    error level and refuses, and an import fails. It wins over `sharky/layout`:
    - if both exist and disagree, the node refuses;
    - if the mode record says prefix and `sharky/layout` is missing while all
      32 shard files are present (a drive restored without its layout file),
      the node refuses with a message to restore the layout file, unless the
      store has no `retrievalIdx` entry and all 32 shard files are of size 0.
      Because the layout is written first, a crash between the two writes
      leaves the layout present and the mode record missing, which the next
      rule handles; this exemption covers only an empty store that lost its
      layout, and the node then rewrites the layout instead of refusing. It is
      evaluated only after refusal rules 1 and 2 have passed, so it never writes
      a layout onto a bare mount point. A store whose first write grew a shard
      file and crashed before the index commit, and later lost its layout, is
      refused although it holds no indexed data; that case is narrow and
      accepted;
    - if the mode record is missing and `sharky/layout` is present and says
      prefix, the node rewrites the mode record from it. This is a migration
      aid, not a protection: when the drive is missing there is no layout to
      read, nothing is rewritten, and protection then depends on a split
      record or a mode record that already exists.
  - **`indexstore/.storage-split`, the split record:** the device numbers of
    `indexstore` and of `sharky` at the time they were first seen on different
    devices. Written in any mode by every path that runs the shared check (the
    node start and the `bee db` tools alike), the first time it sees the two
    stores on different devices, after the chunk store has opened; that is as
    good evidence from a tool as from the node, and it closes the window
    before the first node start. The stored values are kept for diagnostics
    and the start log; the check below compares the current device numbers.
    The tools never write the mode record, except `bee db import reserve` when
    it creates a prefix store (above). If the split record cannot be
    written, a `bee db` tool logs a warning and continues without it; the node
    start logs at error level and refuses, because an index directory it cannot
    write to cannot run a node anyway.
  - **Device numbers.** Taken with `stat(2)` following symbolic links
    (`os.Stat`) on the `indexstore` and `sharky` directories, never `Lstat`:
    with `Lstat`, a link-method node would see the link, which lives on the
    SSD, and would never get a split record. `st_dev` identifies a mounted file
    system, not a physical disk: two Btrfs subvolumes or two LVM volumes on one
    disk get different values, so they get a split record, while a bind mount
    shares its source's value. Consolidating such a layout is refused until
    the split record is cleared.
  - **Format.** A few `key=value` lines, starting with a version line, for
    example `version=1`, `mode=prefix`, or `version=1`, `index_dev=...`,
    `sharky_dev=...`. A zero-length or unparsable record refuses with a
    message naming the file (exit status 78 for the node; see "How it exits").
    To recover: delete `.storage-split`, and the next start with both stores
    present writes it again; delete `.storage-mode` only when `sharky/layout`
    is present, and it is rewritten from the layout. Without the layout, a
    store whose mode record is deleted opens as arrival.
  - **How they are written.** Unlike `.storage-engine`, which is a plain
    `os.WriteFile` (`pkg/storer/storer.go:413`): write a named temporary file,
    `fsync` it, rename it into place, then `fsync` the directory. Both records
    are written after `initStore` and `resolveEngine`. `indexDirHasData`
    (`pkg/storer/storer.go:420-430`) ignores both names, as it ignores
    `.storage-engine`, so a record does not make an empty index look like a
    goleveldb store with data. A leftover temporary file, of a record in the
    index directory or of `sharky/layout` in the sharky directory, is deleted
    by the next node start or import; other tools leave it, which is harmless:
    `indexDirHasData` is consulted only when `.storage-engine` is absent
    (`pkg/storer/storer.go:390-404`), every store that writes these records
    already has its engine marker, and nothing reads a temporary file.
  - **How the check gets its inputs.** The node passes the placement mode to the
    storer in an `Options` field, like the other storer settings; `bee db
    import reserve` passes it the same way when it creates a store, and is the
    one tool that creates a store in a chosen mode. The check itself reads the
    two record files, `sharky/layout` and the two directories' device numbers,
    so the other `bee db` tools, which do not set the mode, run the same
    check.
  - **The refusal rule.** The node, and every tool that opens sharky, refuses
    when:
    1. a split record exists and `sharky` is now on the same device as
       `indexstore` (comparing the two current device numbers, so a device
       renumbered between boots does not cause a false refusal); or
    2. any record exists, mode or split, and the sharky directory is missing
       or does not hold all 32 `shard_NNN` files (`sharkyNoOfShards`,
       `pkg/storer/storer.go:223`; `sharky.NewRecovery` already fails on one
       missing shard, `pkg/sharky/recovery.go:34-37`); or
    3. the mode record and `sharky/layout` disagree, or the layout is missing
       on a prefix store, as above.

    Case 2 with a mode record covers a prefix node on one device that loses its
    sharky directory. Prefix mode is opt-in, so refusing there is consistent
    with rule 8. A node with neither record, that is, any arrival-mode node
    that was never split, is never refused, which keeps today's behaviour.
  - **A stale chunk store without records.** At start, when there is no
    record, the index is empty and the sharky directory holds shard files with
    content (for example after a nuke that did not empty a link target), the
    node logs a warning naming the risk: an old layout is kept and the old
    slots are never released. "Index empty" means no entry in `retrievalIdx`,
    one iterator seek; the index directory is never literally empty by then,
    because `.storage-engine` and the migration version keys are always written
    first (`pkg/storer/storer.go:413`, `:532-540`). "Shard files with content"
    means any of the 32 shard files with a size above 0, 32 stats. In arrival
    mode it does not refuse (rule 8: no behaviour change for default nodes).
    When prefix mode is set, or `sharky/layout` is present, it refuses. The
    warning also fires on an arrival node whose whole reserve and cache have
    expired, leaving the shard files allocated but no index entry; that is
    cosmetic.
  - **The refusal messages.** Each names the file or condition that caused it
    and a remedy. For a split record, for example: "refusing to open the chunk
    store: the index records that it was on a separate device (split record in
    indexstore/.storage-split), but <path> is missing, incomplete or on the
    index device; mount the chunk-store drive, or if the stores were moved onto
    one device on purpose see 'Clearing the split record' in the operator
    documentation; if the drive is gone for good, follow 'If the drive is gone
    for good' under 'bee db nuke on a split node' (tidy the link or fstab line,
    delete indexstore/.storage-split, then nuke and resync)". For a mode record
    on a one-device prefix store, for example: "refusing to open the chunk
    store: the index records a prefix store (mode record in
    indexstore/.storage-mode), but <path> is missing or incomplete; restore the
    sharky directory from a backup, or nuke and resync the node". For case 3:
    "refusing to open the chunk store: the mode record in
    indexstore/.storage-mode and <path>/layout disagree, or the layout file is
    missing; restore the layout file, or if it is lost, nuke and resync". For a
    stale chunk store: "refusing to open the chunk store: the index is empty but
    <target> holds shard files from an earlier store; empty it completely (find
    <target> -mindepth 1 -delete) and start again", where `<target>` is the
    sharky path resolved through any symbolic link (`filepath.EvalSymlinks`).
    `find` does not follow a symbolic link given as its starting point, so the
    command on the link itself would delete nothing.
  - **Where the check runs.** In one shared function. It is called inside
    `initDiskRepository` (`pkg/storer/storer.go:527` onward), before the
    `os.Stat` and `os.Mkdir` of the sharky directory (`:624-628`), before the
    recovery that writes `.DIRTY` (`:631`) and before `sharky.New` opens the
    shard files with `O_CREATE` (`:218-220`). That covers every caller of
    `storer.New`: the node start, and `bee db info`, `repair-reserve`,
    `export` and `import` (`cmd/bee/cmd/db.go:82`, `:281`, `:408`, `:491`,
    `:601`, `:685`). It is also called in the validate functions that open
    sharky themselves: `ValidateRetrievalIndex`, behind `bee db validate`
    (`cmd/bee/cmd/db.go:345`, `pkg/storer/validate.go:60`, `sharky.New` at
    `:73`); `ValidatePinCollectionChunks`, behind `bee db validate-pin`
    (`cmd/bee/cmd/db.go:219`, `pkg/storer/validate.go:181`, `dirFS` with
    `O_CREATE` at `:194`); and `ValidateReserve` (`pkg/storer/validate.go:28`,
    with its `sharky.New` at `:41`, not called from the command line today).
    `bee db compact` (`pkg/storer/compact.go:35`) already fails safely, because
    `sharky.NewRecovery` errors on a missing shard file, but it gets the same
    check for a clear message. A refused start must leave no file under the
    sharky path; otherwise the next start would find shard files and pass. The
    index store is already open at that point (`initStore` and the core
    migration, `pkg/storer/storer.go:532-540`, run first), so on refusal it is
    closed as the recovery error path does (`:633-634`, wasp #634).
  - **How it exits.** The storer cannot import the node package, so it returns
    its own sentinel error, which the node wraps in `ErrConfig`; the constant
    for status 78 is at `cmd/bee/main.go:24` and the mapping from `ErrConfig` at
    `:40-41`, and the packaged unit does not restart on 78
    (`RestartPreventExitStatus=78`, `packaging/bee.service:23`). Status 78
    applies to the node only; the `bee db` tools do not wrap the storer's error
    in `ErrConfig`, so they exit with status 1 on the same refusal
    (`cmd/bee/main.go:36-46`). Stopping is right here, unlike the usual rule
    that a node degrades rather than stops, because running in this state
    destroys data.
  - **Logging.** In every mode, the node logs at start the device of both
    stores: `st_dev`, and the resolved block device or "unknown". It does not
    judge whether the index device is an SSD.
  - **Cost (rule 8).** For an arrival node that was never split: no behaviour
    change, one log line. For a split node or a prefix node: one or two small
    files in the index directory, a refused start where today it would start and
    lose data, and a refused start after a deliberate move of both stores onto
    one device until the split record is cleared (below).
  - **Residual risk, and a precondition for upgrading.** A node that was split
    before this build has no split record until the new build's node start or
    one of its `bee db` tools first runs with both stores present, and is not
    protected until then. For such
    nodes the `RequiresMountsFor=` drop-in in (a) is a precondition for
    upgrading, not a recommendation.

### Clearing the split record

To move a split node back onto one device on purpose. These steps are not
tested here. Wherever a directory is emptied below, it is emptied completely,
hidden entries such as `.DIRTY` included, with
`find <directory> -mindepth 1 -delete`, where `<directory>` is the real
directory, never a symbolic link to it: `find` does not follow a link given as
its starting point, so on the link it would delete nothing. For a link, use the
target it resolves to (`readlink -f <link>`). A leftover `.DIRTY`
(`pkg/storer/recover.go:33-38`) in an otherwise empty chunk store makes the
next start run recovery, which fails on the missing `shard_000`
(`pkg/sharky/recovery.go:34-37`), and the node restarts in a loop. That loop
happens only when no record exists, as after a nuke; with a record, the
start-up check refuses first, with status 78.

With the recommended link:

1. Stop the node.
2. Remove the link `<data-dir>/localstore/sharky`, create a new, empty
   directory `<data-dir>/localstore/sharky` on the SSD, owned by the node's
   user, and copy the contents of the link's target into it (`rsync -aHAX` or
   `cp -a`, with checksums compared).
3. Delete `indexstore/.storage-split` only. The mode record, if any, stays.
4. Remove the drop-in, and the fstab line if the drive is no longer used.
5. Start the node. Keep the copy on the drive until the node has run a sample.

With a direct mount:

1. Stop the node.
2. Unmount the drive from `<data-dir>/localstore/sharky` and mount it
   somewhere else. Check the now uncovered mount point for files written while
   the drive was unmounted, and empty it (`find ... -mindepth 1 -delete`).
   Then copy the drive's contents into it, with checksums compared. A drive
   mounted at its root also has ext4's `lost+found`; copying or deleting it is
   harmless.
3. Remove the fstab line and the drop-in.
4. Delete `indexstore/.storage-split` only.
5. Start the node. Keep the drive's copy until the node has run a sample.

A `bee db` subcommand that clears the record is a possible follow-up only.

### `bee db nuke` on a split node

What `bee db nuke` does (`cmd/bee/cmd/db.go`): it runs `os.RemoveAll` on each
entry of the localstore directory and of the kademlia directory
(`:816-820`, `:896`); with `--forget-overlay` it then empties the statestore and
the stamper store and returns (`:829-839`); otherwise it opens the statestore
and calls `Nuke()` (`:856-860`), which deletes every key except those with the
prefixes `non-mineable-overlay`, `overlayV2_nonce`, `pseudosettle`,
`accounting` and `swap` (`pkg/statestore/storeadapter/storeadapter.go:187-204`),
and with `--forget-stamps` also empties the stamper store (`:862-867`). The keys
it deletes include the puller's `sync_interval_*` keys
(`pkg/puller/puller.go:75`, `:722-724`), the record of which intervals were
already synced.

On a split node that goes wrong:

- **With the recommended link**, it removes the link, not the files behind it,
  so the shard files stay orphaned on the drive, and the index directory, with
  its records, is deleted. The next start creates a new sharky directory on the
  SSD and silently runs unsplit.
- **With a direct mount**, `removeContent` deletes the drive's contents, then
  `os.RemoveAll` fails on the mount point with `EBUSY`, and nuke returns at
  once (`:817-820`). Kademlia and the statestore are then not nuked. Whether
  `indexstore` was deleted first depends on the unsorted order of
  `Readdirnames`. To recover from that partial state: unmount the drive, then
  run nuke again as below.

**Implementation item:** whenever the sharky path is a symbolic link (seen with
`Lstat`) or a mount point (its device differs from the localstore directory's),
nuke keeps it and empties its target, hidden entries included, instead of
removing it. That does not depend on a split record. A Btrfs subvolume at the
sharky path has its own device number, so it is treated as a mount point, kept
and emptied, which is intended. With no split record, a sharky path that is a
dangling link (an old split node whose drive is missing) has no target to
empty: nuke keeps the link, logs a warning-level line naming the target it
skipped and the remedy for when the drive returns (`find <target> -mindepth 1
-delete`), carries on with the rest, and exits with status 0. For a dangling
link, `filepath.EvalSymlinks` fails, so the target is taken from `os.Readlink`
(followed link by link, a relative link resolved against the directory that
holds it). A failure to resolve the target is never fatal here: the line then
names the link itself.

**Order.** Nuke removes `indexstore`, and with it both record files, before it
empties the sharky target. Today the entries of the localstore directory are
removed in the unsorted order that `Readdirnames` returns
(`cmd/bee/cmd/db.go:890`, removal loop at `:895-900`), so this order is part of
the change. An interrupted or failed nuke then leaves no record behind, and a
rerun with the drive present empties the kept link or mount point as usual.

**Refusal.** The split record gates only the refusal: device numbers alone
cannot tell an unmounted mount point from a default node's plain sharky
directory, so nuke reads `indexstore/.storage-split` before it removes
anything, and only tests that the file exists, whether or not it parses. The
whole decision (the record, `os.Stat`, the device test and the shard test) is
made before the first removal (`cmd/bee/cmd/db.go:816-822`) and before the
10-second countdown (`:809-813`), so a refusal does not wait. After the
countdown, nuke repeats the `os.Stat` and device tests before the first
removal, because the drive can be unmounted while it waits. When the record
exists, nuke refuses unless `os.Stat` of the sharky path succeeds (not a
dangling link), the resolved target is not on the device of `indexstore`
(`os.Stat` of `indexstore`, which is still present because the decision comes
before any removal; this is the same comparison as start-up rule 1), and the
target holds all 32 `shard_NNN` files. The shard test also catches a link to a
mount root whose drive is missing: `os.Stat` then reports the parent file
system's device, which need not be the device of `indexstore`, but a bare
mount root holds no shard files, because a refused start writes nothing under
the sharky path. The six cases: a link to a subdirectory of the drive passes
when the drive is present and refuses when it is missing; a link to the mount
root passes when present and refuses when missing; a direct mount passes when
present and refuses when missing. The link to the mount root is not
recommended, because the shard test is not a full guard there: a start without
the drive on a build before the start-up check, or on stock Bee after a
rollback, writes `.DIRTY` and 32 empty shard files into the bare mount root.
If the parent file system is not the device of `indexstore`, a later nuke
with the drive missing then passes and empties that bare mount point. The
drive itself is not touched, so no data is lost, but the protection is gone;
this is a residual risk, and no further test is added for it. When the drive
returns it still holds the old shard files with no index; empty it completely
(`find <mount root> -mindepth 1 -delete`) before the next start. Apart from
that case, nuke never empties a bare mount point in place of the drive.
Without a split record the refusal never applies, and a plain sharky
directory is removed as today (rule 8).

**Nuke's refusal message,** for example: "refusing to nuke:
indexstore/.storage-split records that the chunk store is on a separate device,
but <sharky path> (resolved to <target>) <is a dangling link | is on the
device of indexstore | does not hold all 32 shard files>; mount the chunk-store
drive and run nuke again, or if the drive is gone for good, follow 'If the drive
is gone for good' (tidy the link or fstab line, delete
indexstore/.storage-split, then nuke)". It names the record file, the sharky
target and the test that failed.

**If the drive is gone for good,** the refusal stays as long as the split
record does. First tidy up: for a link, remove the link by hand or point it at
an empty directory on a replacement drive; for a direct mount, remove the
fstab line and the empty mount point directory. Then delete
`indexstore/.storage-split` and run nuke again; with no split record the
refusal does not apply.

**Until that is built**, nuke a split node as follows. Deleting the files by
hand is not enough: it would skip the statestore `Nuke()` and keep the
`sync_interval_*` keys, and the node would then not pull the history again
(assumption, inferred from the code, not tested). These steps are not tested
either.

- **With the recommended link:** stop the node; empty the link's target
  directory on the drive completely (`find <target> -mindepth 1 -delete`, with
  `<target>` the resolved directory, not the link); run
  `bee db nuke` with the flags the operator would use anyway
  (`--forget-overlay` or `--forget-stamps` as wanted), which removes the link,
  `indexstore`, the kademlia data and the statestore keys; recreate the link
  to the (now empty) target; start the node.
- **With a direct mount:** stop the node; unmount the drive; run `bee db nuke`
  with the wanted flags (the empty mount point is then an ordinary directory
  and is removed normally); recreate the mount point directory; mount the
  drive; empty it completely (`find <mount point> -mindepth 1 -delete`); start
  the node.

A mode switch is a nuke and a fresh store: the chunk store target is emptied
completely, hidden files included, before the new mode is set, so that the new
store does not start on top of the old layout.

Every other mention of nuke in this spec refers here.

### Possible follow-up: a setting for the sharky path

A wasp setting for the sharky directory's path, with today's path as its
default, would make the separation explicit. It is not needed first, because a
link or a mount does the job with no code. Listed as a possible follow-up only.

### Moving an existing node's chunk store to a new drive

These steps are not tested here.

1. Stop the node.
2. Create the mount point (for example `/mnt/hdd1`) as an empty directory, mount
   the new drive there, create the subdirectory (`/mnt/hdd1/bee-sharky`) and
   give it to the node's user (`chown bee:bee`).
3. Copy the contents of `<data-dir>/localstore/sharky` into the subdirectory,
   keeping permissions and ownership (`rsync -aHAX` or `cp -a`), and compare
   checksums of the files (for example `sha256sum` on both sides). If a
   temporary mount was used for the copy, unmount it and mount the drive at its
   permanent place.
4. Move the old directory aside, create the link `<data-dir>/localstore/sharky
   -> /mnt/hdd1/bee-sharky`, add the fstab line and the systemd drop-in.
5. Start the node, and check that the logged devices are the intended ones.
6. Keep the old copy until the node has run a sample (`/rchash`) and returned a
   result.

The reverse, moving a split node back onto one device, is in "Clearing the split
record". Phase 0 uses the recommended method (see its step 2).

## Degradation over time and remedies

The operator report above raises the right concern: a layout that starts with
good locality may lose it as the store ages. This section says why our design
should age better than a copy-on-write B-tree, what can still degrade, and what
to do about it.

### Why a copy-on-write B-tree fragments

redb, the store in the operator report, is a copy-on-write B-tree (as its
documentation describes it; not checked against their code). A commit never
overwrites a page in place: it writes the changed pages, and the parents up to
the root, into free space wherever the file has it, and frees the old pages.
Chunk data stored in the tree's pages moves too, whenever its page is rewritten.
Over months of inserts and deletes, pages that are next to each other in key
order end up scattered across the file, so a range scan of one partition turns
into reads all over the file. How fast that happens depends on the write rate
and on how the free space is allocated; the operator's own remark suggests they
expected it, and did not measure it.

### Why prefix extents are designed against it

- **Chunk data never moves.** A chunk is written once into a slot and stays
  there until it is evicted, as today (`chunkstore.go:94-117`).
- **Slots are reused only inside the group's own extents** (see "Allocation"). A
  hole left by an eviction in group `g` is filled by a later chunk of `g`, so
  the group does not spread into other regions of the disk.
- **Extents are fixed runs.** The unit of locality, 4,096 slots (about 17.2 MB,
  calculated), is allocated once and does not drift.

What can still degrade is how full the extents are, how many there are per
group, and how the file system places them.

### What can still degrade

**Table: degradation mechanisms of prefix extents, with an estimate of the
effect on a cold doubling-3 sample on a 7200 rpm drive (base case 80 to 130 s,
estimate)**

| Mechanism | How it happens | Estimated effect |
|---|---|---|
| Holes inside a group's extents | Batch expiry evicts chunks spread over all groups; the group refills them only as its own chunks arrive. A run read reads through holes smaller than `maxRunGap` (step 3 of the read stage), so the transfer grows with the hole fraction; a hole above it costs one extra request, up to one rotation (8.33 ms, calculated), instead. | At 10% holes (assumption): 18 GB instead of 16.2 GB per sample, about 7 to 12 s more (calculated at 150 to 250 MB/s). |
| A group spilling into many partly used extents | A burst of arrivals opens new extents, and later evictions leave holes spread over all of them; radius decreases followed by increases do the same. | At an average fill of 50%: about 1,880 extents instead of 940, 32.4 GB swept, about 150 to 250 s in total (calculated from the device figures). Misses about 210 s at the slow end. |
| File-system fragmentation | Shard files grow extent by extent over months. On a nearly full or aged file system, one 17.2 MB extent can be placed in several pieces. | Each extra piece is one more seek: at 2 pieces per extent about 8 to 11 s more, at 4 pieces about 23 to 34 s more (calculated: 940 extents x pieces-1 x 8 to 12 ms). |
| `misc` growth and reserve chunks in `misc` | `misc` holds cache, upload and pinned chunks in arrival order; its size is bounded by the cache capacity plus local data. Reserve chunks that were first stored as cache data stay in `misc` and are read through the locked path (Rule 0), one random read and one random lookup each. | If 0.1% of the sample sits in `misc`: about 3,860 random reads, about 19 to 31 s more; at 1%, about 190 to 310 s more (calculated at 5 to 8 ms each; the fraction itself is unknown). |
| Abandoned groups after a radius increase | Handed to `misc` (see "Allocation"); not read by any later sample. | No effect on the sample; a space cost, see "Disk space". |

The `misc` row is the one with the largest possible effect and the least known
input. Phase 1 measures the fraction of each sample read from `misc`.

### Remedies, cheapest first

**Preventive (in Phase 1):**

- **Grow shard files in large preallocated runs**, with `fallocate` in its
  size-changing mode (see "Allocation"), several extents at a time, for example
  8 extents, about 138 MB per growth (calculated), so the file system can place
  them as one contiguous piece. Unused preallocated extents are free extents
  that any group can take, so the cost is disk space ahead of need, at most
  about 4.4 GB (calculated: 32 shards x 138 MB).
- **File system recommendation:** a dedicated XFS or ext4 file system for the
  data directory, kept below about 85% full (estimate: both allocate large
  contiguous runs while free space is plentiful and fragment as it runs out).
  XFS is preferred for multi-terabyte stores because it keeps large
  preallocations contiguous across its allocation groups and supports extent
  size hints (estimate, not measured here). This goes in the operator
  documentation, not in code.
- **Reuse holes within a group before taking a new extent**, and **return an
  empty extent to the free pool at once** (both already in "Allocation").

**Monitoring (in Phase 1):**

- Metrics: extents per group (histogram), fill ratio per extent (histogram),
  holes per group, the fraction of the last sample read from `misc` and through
  the locked path, and file-system pieces per extent, measured with the same
  `FIEMAP` ioctl that `filefrag` uses on a sample of extents once an hour.
- A derived figure: the predicted sweep of a sample, the total size of the
  extents a neighbourhood's sample reads, as a multiple of the data it holds.
- Alert thresholds (estimates, to be confirmed by the aging simulation in Phase
  -1 step D): predicted sweep above 1.25 times the data; average fill of a group
  below 80%; more than 2 file-system pieces per extent on average; more than
  0.1% of a sample read from `misc`.

**Repair: background per-group repack (deferred, see below):**

- For a group whose fill ratio is below 80%, move chunks from its sparsest
  extents into holes in its fullest extents or into a fresh extent, until the
  sparse extents are empty and return to the free pool. Stop when the group's
  fill is above 95%. The same pass moves reserve chunks found in `misc` into
  their group.
- Each move uses the existing transaction order: write the chunk to its new
  slot, commit the `retrievalIdx` change under the per-address lock, then
  release the old slot after the commit
  (`pkg/storer/internal/transaction/transaction.go:216-224`). A running sample
  is protected by the release watch: the old slot's release sets its bit (Rule
  1), so a sample that saw the old location falls back to the locked path (Rule
  3), and the new slot is either in a watched extent or not (Rule 0).
- **A sample starting in the middle of a move** is still safe. The old slot is
  released only after the index commit, through the transaction
  (`pkg/storer/internal/transaction/transaction.go:216-224`), so the Rule 2
  argument and its test hold for repack as for any other writer. A new slot in a
  fresh extent is outside the sample's watch and is read through the locked path
  (Rule 0); a new slot in a watched extent is written before the index commit,
  so a scan that sees the new location also sees the written bytes.
- It checks `IsSampling` before every move or small batch of moves and pauses
  while any sample runs, as the puller does (`pkg/puller/puller.go:457`).
  `IsSampling` counts every sample, lottery and `/rchash` alike
  (`samplingActive`, `pkg/storer/evictionsample.go:53-65`). The pause is not
  needed for correctness; it is there because repack I/O during a sample would
  cost seeks on a mechanical drive. It is rate-limited; the rate becomes a
  setting only if measured to matter (rule 8).
- **Test (`TestRepackDuringSample`):** a sample started in the middle of a move,
  at each of the three points (after the new-slot write, after the index commit,
  after the old-slot release), returns the same sample as a sample of the same
  store with no repack, run under `-race`.
- **Write cost** (estimates): assume a settled turnover of 1 to 10 chunks per
  second per neighbourhood (the assumption used in option (c)), 86,000 to
  864,000 chunks a day, and that 10% of that turnover ends up as spill that
  needs moving (assumption). That is 8,600 to 86,000 moves a day, about 36 to
  360 MB written (calculated at 4,201 bytes per move) and as much read per
  neighbourhood, plus one `retrievalIdx` write per move. For 256 neighbourhoods,
  about 9 to 93 GB a day. A one-off repair after a radius change or a large
  batch expiry can rewrite up to a whole neighbourhood, about 16 GB
  (calculated).

**Offline repack (deferred):** a store can be rebuilt with the Location-ordered
export and an address-sorted import (see "Migration"; needs the import overlay
fix, [#887](https://github.com/crtahlin/wasp/issues/887)), or with a `bee db
repack` subcommand that does per group what `bee db compact` does per shard.
Until then `bee db compact` refuses in prefix mode.

**What is in Phase 1 and what triggers repair.** Phase 1 contains the preventive
measures and the monitoring. The background repack is built only if the aging
simulation (Phase -1 step D, run on the Phase 1 allocator) or Phase 1's own
measurements show a group's fill falling below 80%, or the predicted sweep
rising above 1.25 times the data, within about six simulated months (assumption)
at the assumed churn; then it is a separate issue with its own measurement. The
offline repack is deferred until an operator needs it.

## Protocol impact

None on the wire. The frozen surface (`.github/protocol-freeze.lock`) is not
touched. This was checked against the code, not assumed:

- **Who reads a `Location`.** Outside `pkg/sharky` the type appears only in
  `pkg/storage` (the `Sharky` interface, `storage.go:237-241`) and in
  `pkg/storer`: `chunkstore` (the `retrievalIdx` item and its own `Sharky`
  interface), `transaction` (written and released locations), `sample.go` (sort
  key only), `recover.go`, `compact.go` and `validate.go`.
  `pkg/shed/index.go:43` has a `Location` byte field in the legacy item type,
  unrelated to this path. The only other mention, `pkg/api/dirs.go:139`, is a
  comment. Nothing in `pkg/p2p`, `pkg/pushsync`, `pkg/pullsync`, `pkg/retrieval`
  or `pkg/storageincentives` refers to sharky or to a location. A location never
  leaves the node.
- **Chunk format.** Sharky stores the chunk bytes unchanged; only their position
  differs.
- **Pull-sync order.** Peers sync by bin and bin ID. Bin IDs are assigned on
  reserve put (`pkg/storer/internal/reserve/reserve.go:270`, `:325`, defined at
  `:997`), independent of where the data is written.
- **The sample result.** The sample is the 16 smallest transformed addresses
  over the same set of chunks. The #11 spec shows the result does not depend on
  read order (one corner case: two chunks with an equal transformed address,
  which needs a keyed BMT collision). The new read stage never drops an item,
  and its lock-free reads are used only where the release watch proves the
  location still holds the chunk the index named. The sample hash and the
  inclusion proofs are therefore identical, which a test asserts on a fixture
  store in both modes, including a test that releases and reuses a slot during a
  sample.
- **Contract.** No change in what is committed, revealed or claimed.

## Configuration

**Table: the new setting**

| Setting | Values | Default |
|---|---|---|
| `sharky-placement` | `arrival`, `prefix` | `arrival` |

- **The default is today's behaviour.** `arrival` uses the shared write channel
  and the lowest free slot at pop time, byte for byte as now.
- **Opt-in only, chosen at store creation.** Prefix placement is never on unless
  the operator sets `sharky-placement: prefix`, and it applies only to a store
  created with it.
- **Who should turn it on:** an operator whose chunk data sits on mechanical
  drives or on an IOPS-capped cloud volume, whose store holds more than one
  neighbourhood (`reserve-capacity-doubling` of 1 or more, which above 1 needs
  `--max-reserve-capacity-doubling` raised), and whose index is on an SSD. On
  mechanical drives the SSD index is a requirement, not a preference: an
  operator without one should not turn prefix placement on (see "Sizing the SSD
  and RAM" for the size, about 112 to 114 GB per TB of drive for one node and at
  most about 200 GB per TB of chunk storage used, and
  "Separating the index and chunk stores" for how to place it).
- **Who should not:** nodes whose index would share the mechanical drive with
  the chunk data; nodes on SSD or NVMe; single-neighbourhood stores (a
  whole-neighbourhood sort gives nearly the same); stores small enough to stay
  in the page cache; nodes on SMR drives until the Phase 1 fill measurement says
  otherwise.
- **A recommendation, never an automatic switch.** At start, if the node can
  resolve the data directory to a device whose `rotational` flag is 1, the store
  is in arrival mode and the doubling is 1 or more, it logs one
  information-level line recommending prefix placement for the next fresh store,
  with a link to the operator documentation. The line names both conditions it
  cannot check: "if this volume is a mechanical drive and the index is on an
  SSD". The `rotational` flag is also 1 on hardware RAID and many virtual disks
  (see the read stage), and the node logs the devices of both stores but does
  not judge whether the index device is an SSD, so this is advice only, and the
  node never changes the layout of a store by itself.
- **Switching an existing node costs a resync.** The layout of a store is fixed
  when it is created; switching means `bee db nuke` (on a split node, see "`bee
  db nuke` on a split node"), with the chunk store emptied completely, hidden
  files included, before the new mode is set, and filling the reserve again
  from peers, about 9 hours for a doubling-3 reserve at 1,000 chunks per
  second (calculated), or for small stores an export and import once the import
  passes the node's overlay
  ([#887](https://github.com/crtahlin/wasp/issues/887)).
- **Write-once, decided at initialisation** (rule 8: on-disk layout). The value
  is read when the store is created (no mode record, no `retrievalIdx` entry,
  no shard file with a nonzero size; a split record does not count; see "Layout
  parameters") and recorded in `sharky/layout` and in
  `indexstore/.storage-mode`. For an existing store the recorded mode
  wins; if the sharky directory is missing or incomplete, either record in the
  index directory makes the node refuse to start rather than treat the store as
  fresh (see "Separating the index and chunk stores"). If the setting differs
  from it, the node logs a warning at every start and keeps running in the
  recorded mode, rather than refusing to start, and reports the active mode in
  its metrics. Changing it means a migration (see Design).
- **Turning it on costs** (estimates, see the cost section): on mechanical
  drives, an SSD for the index, about 112 to 114 GB per TB of drive for one node
  and at most about 200 GB per TB of chunk storage used, the conservative bound
  (calculated, see "Sizing the SSD and RAM"); about 1 to 3.4% more disk in
  steady state and more after radius increases, about 220 MB more memory while a
  sample runs, a slower fill on mechanical and especially SMR drives once many
  groups are open, a fresh store or (small stores only) an export and import,
  and no `bee db compact` in this mode. On SSD and NVMe it buys nothing.
- **Leaving it off costs** a mechanical-drive or IOPS-capped node with more than
  one neighbourhood its ability to sample within the round (estimate), which is
  the status quo.
- **Cost to other nodes: none in operation, small and one-off at migration.** In
  operation nothing a peer sees changes: same protocols, same chunk bytes, same
  pull-sync order, same sample result, no more requests to peers. A migration
  (nuke and resync, or export and import into a fresh store) creates a new
  reserve epoch (`pkg/storer/internal/reserve/reserve.go:102-106`), so peers
  pulling from this node reset their cursors and re-run pull-sync offers against
  it (`pkg/puller/puller.go:369-383`), and a resync pulls the whole reserve from
  peers again. That is the same cost any `bee db nuke` or doubling change causes
  today.
- The extent size (4,096 slots) and group bits (14) are constants recorded in
  the layout file, not settings. The sampler reads one run at a time on every
  device; a different read pattern becomes a setting only if the Phase 0 and
  Phase 1 measurements show that one rule does not fit some hardware.

## Measurement

Rule 7 applies throughout: **every condition below is run three times**,
reported with the spread, with matched node state (storage radius, settled sync,
level-0 file count at 0, as in the [#273
results](../reserve-proof-mode/results.md) settle gate), normalised per chunk
iterated.

### Hardware

- **Required: a rented dedicated server with 7200 rpm CMR mechanical drives**,
  with at least 8 cores and RAM smaller than the store under test, so the cold
  case is real. Space needed (calculated from the store sizes above and the
  index figures measured in "Sizing the SSD and RAM"):
  - mechanical drive (calculated): the arrival doubling-3 shard files, about
    145 GB (34.55 million slots including the cache); the ordered doubling-3
    store, about 141 GB of shard files (33.55 million reserve chunks, no cache)
    plus its index written by the import, about 19 GB (33.55 million reserve
    chunks x 556 to 566 bytes); a copy of the arrival store's index for
    condition 7, about 19 GB; the arrival doubling-0 shard files, about 21.8 GB;
    and the ordered doubling-0 store, about 17.6 GB plus its index, about 2.3
    GB. About 365 GB in total. The arrival stores' own indexes stay on the SSD
    (Phase 0 step 2);
  - SSD: the filled doubling-3 store with its index (about 164 to 165 GB), the
    export archive and, while it is split, the 256 bucket files. A tar entry is
    about 5,120 bytes (a payload of 4 bytes of length, up to 4,104 bytes of data
    and the stamp, `cmd/bee/cmd/db.go:904-920`, padded to 4,608 bytes, plus a
    512-byte header), so the archive is about 172 GB for about 33.55 million
    entries (calculated), more if a chunk with several stamps is exported once
    per stamp. The arrival store's own index, about 19 GB, also stays on the SSD
    (step 2). Peak use is during the split (all calculated):
    - the doubling-3 source store with its index, about 164 to 165 GB;
    - the arrival doubling-3 index, about 19 GB;
    - the export archive, about 172 GB;
    - the 256 bucket files, about 172 GB;
    - together about 526 to 528 GB. The index figures count reserve chunks
      only, so the cache's index entries are neglected.

    If the doubling-0 stores exist at the same time, they add:
    - the doubling-0 source store, about 20 to 26 GB (4,194,304 reserve
      chunks, plus up to 1 million cache chunks, x 4,316 to 4,526 B, about 18.1
      to 23.5 GB of shard files, plus 2.3 to 2.4 GB of index);
    - the arrival doubling-0 index, about 2.3 to 2.4 GB;
    - so the peak is about 549 to 556 GB.

    A 1 TB SSD is specified.
  - The mechanical drive is mounted once, at `/mnt/hdd`, and each store gets a
    subdirectory: `arrival-d3/sharky` and `arrival-d0/sharky`, linked from the
    arrival data directories' sharky paths (the recommended method in
    "Separating the index and chunk stores"); `ordered-d3/localstore` and
    `ordered-d0/localstore`, written by the import and read only by the tool;
    and `index-copy-d3` for condition 7. Condition 7 is a stopped-node tool run
    that reads the index copy directly, so no link is needed; on a build with
    the split record, linking `indexstore` onto the drive would put both stores
    on one device and trigger the refusal.
  - Linux, ext4, as the bench specification requires
    (`docs/agent-playbooks/bench-vm-spec.md`). The drive model and whether it is
    CMR or SMR are recorded, since vendors do not always label SMR.
- **If possible: one drive-managed SMR drive**, attached to any Linux machine,
  for the write-path questions.
- **Also: a cloud volume with an IOPS cap** at its baseline, and a SATA SSD or
  the bench disk for the one-read-at-a-time check.
- **bench-1 as a cost control, warm runs only.** Its disk is not NVMe-class (538
  MiB/s sequential, measured), and its cold case is expected to gain about 3x
  (estimate), so it is not a "no gain" control for cold runs. Warm runs bound
  the CPU and memory cost of the new stage.

### Phase -1: model and emulate before renting a mechanical drive

No mechanical drive is available now. Phase -1 runs on the existing SSD bench
nodes and on a laptop, and decides whether Phase 0, the rented drive, is worth
doing. Every condition is three runs where it is a run, as everywhere else.

**Step A, layout analyzer.** A tool reads the real `retrievalIdx`, `chunkBin`
and shard-file mapping of a bench node. The index is read from a copy taken
while the node is stopped, never from the live store: about 2.2 to 2.3 GB at
doubling 0 (measured on 2026-12-10), and about 4.2 to 8.6 GB for a doubling 1 or
2 store (calculated: 7.55 and 15.26 million reserve chunks, from the [doubling
results](../reserve-capacity-doubling/results.md), x 556 to 566 B). No
doubling-3 store exists on a bench node, and whether a doubling 1 or 2 store is
still on disk was not checked; if none is, one is filled first. The shard-file
mapping (`FIEMAP`) is captured on the bench node against the live shard files,
at the same time as the index copy, because a copied file has a different
physical layout. For one neighbourhood it computes the sequence of byte offsets
that each read strategy would issue:

- today, unsorted (`chunkBin` order);
- the capped sort (`sampler-sort-window` at 1,048,576);
- the whole-neighbourhood sort;
- a simulated prefix layout: the node's chunks assigned to 14-bit groups and
  4,096-slot extents in bin-ID order, as the allocator would place them on a
  fill, read run by run.

Each sequence goes through a mechanical-drive service-time model:

- seek time as a function of distance, square-root shaped for short distances
  and linear for long ones (the usual model from the disk-modelling literature),
  fitted to the track-to-track, average and full-stroke seek times of the
  HUH721008ALE600 datasheet;
- rotation at 7,200 rpm, 8.33 ms per turn and 4.17 ms on average (calculated); a
  request that starts within the current track, ahead of the head, waits only
  for the rotation to it;
- transfer at the datasheet's sustained rate, falling from the outer to the
  inner tracks;
- a queue-depth-1 variant and a simple command-queueing variant (the drive
  serves the nearest of the queued requests first), reported side by side.

Offsets inside shard files are mapped to device positions with the node's real
file layout (`FIEMAP`) and, as a second case, with contiguous files, since a
fresh drive would have them contiguous.

The output is a predicted sample I/O time per strategy and per store size, and
the distribution of gap sizes between wanted slots (which sets how often a run
read crosses `maxRunGap`). Doubling 0 and 1 or 2 come from real bench indexes;
doubling 3 and larger stores come from scaling the offsets and are marked as
extrapolated. The same offset sequences are replayed with `fio` (its replay of
an I/O log) on the bench SSD. That checks the tool chain and the SSD prediction
against a real device, and it cannot check seek costs, because an SSD has none;
that limit is stated with the results.

**Step B, trace-driven check.** Record the real block-level offsets of `/rchash`
samples on a bench node with `blktrace` (or `bpftrace` on the block layer),
three runs, at sort window 0 and at its cap, and replay them through the same
model. This replaces the analyzer's idea of what the sampler issues with what it
actually issued, including readahead, request merging and index reads. Its
limit: a trace from an SSD run records the order, concurrency and merging that
the sampler produced at SSD speed. Replaying it through a mechanical-drive model
assumes the sampler would issue the same sequence on a slow device, where fewer
requests are in flight and the kernel may merge differently.

**Step C, IOPS-capped emulation.** Limit the bench SSD with cgroup v2 `io.max`
for the node's process: `riops=3000` and `rbps` at about 125 MB/s to emulate a
3,000-IOPS cloud volume, and `riops=150` with `rbps` at about 200 MB/s for a
rough mechanical-drive cap; run `/rchash` at sort window 0 and at its cap, three
runs each. A cap reproduces the limit on operations and bandwidth. It does not
reproduce seek times that grow with distance, so it is valid for the
cloud-volume case and only indicative for mechanical drives. Whether `io.max`
counts requests before or after the block layer merges them is checked in a
trial run, because that changes what the cap means for large sequential reads.

**Step D, aging simulation of the allocator.** Once the Phase 1 allocator
exists, a unit-level or benchmark-level driver runs it against a synthetic churn
trace for simulated months: puts at an assumed 1 to 10 chunks per second per
neighbourhood, batch expiries of assumed sizes, a radius increase and a decrease
every few simulated weeks, and cache churn through `misc`, with three different
random seeds. It reports extents per group, holes, the `misc` fraction, and the
predicted sweep length of a sample (fed through the model of step A), with and
without the repack. This answers the operator's degradation concern for our
design, and it sets the repack thresholds of "Degradation over time and
remedies". It belongs to Phase 1 in time, but needs no mechanical drive, so it
is listed here.

**Step E, cheap real-drive options.**

- A 7200 rpm drive attached by USB or SATA to any machine. Directional only: a
  USB bridge adds latency and may not pass command queueing through. Good enough
  to check the shape of the seek model, not the absolute times.
- A rented dedicated server with mechanical drives billed by the hour, the
  cheapest route to Phase 0 numbers.

**The bench-free path.** Step A needs only a copy of a bench node's index and
its shard-file layout, and runs on a laptop; step D needs only the allocator
code. Neither uses bench node time beyond taking the copy. Steps B and C need a
bench node for a few hours. Copies of indexes and traces stay off the repository
(rule 10).

**Go and no-go for Phase 0** (decided at doubling 3, across the range of the
datasheet parameters, with both queueing variants):

- **Go:** the model predicts that the whole-neighbourhood sort misses about 520
  s (or 210 s for 2 s blocks) and the prefix layout fits it, and step B agrees
  with the analyzer's request counts and sizes within about 20%. Phase 0 then
  measures it on a real drive.
- **Go, uncertain:** the predicted whole-sort time straddles a budget across the
  parameter range. Only a real drive can settle it, so Phase 0 goes ahead.
- **Model and trace disagree:** if step B differs from the analyzer's request
  counts or sizes by more than about 20%, the model is rebuilt on the traced
  sequence and the decision is taken on that. Until then the result counts as
  "Go, uncertain".
- **No-go:** the whole sort is predicted to fit both budgets even at the slow
  end of the parameters; the whole-neighbourhood sort is filed and this
  experiment stops. Or the prefix layout is predicted to miss the budget that
  the whole sort misses; then the index side or the design is revisited first.
- **Cloud-volume case (from step C):** if the whole sort under the 3,000-IOPS
  cap fits the budget at doubling 0 to 3, the cloud-volume claim is dropped from
  this spec.

### Phase 0: is the ordered layout worth building? (no placement code)

Phase 0 runs only if Phase -1 says go.

**Building the stores.** Export from a mechanical drive is one random read per
chunk, 46 to 93 hours at doubling 3 (calculated, see Migration), so stores are
filled and exported on the SSD and only then placed on the mechanical drive:

1. Fill a doubling-3 node on the SSD (`--max-reserve-capacity-doubling 3`).
2. Stop it. Copy the whole data directory as the **arrival layout** store (the
   copy keeps each shard file's internal order), with only the chunk store on
   the mechanical drive: `localstore/sharky` goes to the mechanical drive and
   `localstore/indexstore` stays on the SSD. The end-to-end sampler runs
   (condition 3) use this split, with `localstore/sharky` a symbolic link to
   `/mnt/hdd/arrival-d3/sharky` (the recommended method in "Separating the index
   and chunk stores", on ext4 to match the hardware above); condition 7 is a
   stopped-node tool run that reads a copy of the index on the mechanical
   drive directly, with no link.
3. `bee db export reserve` from the SSD copy, and `bee db export pinning` if
   anything is pinned. The cache is not exported and is lost.
4. Sort the archive by entry name (the hex address). No tool exists for a 172 GB
   tar; a small one is written for this experiment: one pass that splits the
   entries into 256 bucket files by first byte, then sorts each bucket in memory
   (about 130,000 entries, about 670 MB per bucket at doubling 3, calculated)
   and appends it to the sorted archive. Order of deletions: the export archive
   is deleted once the split has finished, and each bucket file once it has been
   appended, so the sorted archive grows as the buckets shrink and the peak
   stays at the split.
5. Import into a fresh localstore on the mechanical drive as the **ordered
   layout** store. The import command opens the store with a no-op batch store,
   the default capacity and **no overlay address** (`cmd/bee/cmd/db.go:600-607`
   passes no `Address`), so the reserve is created with a zero base address
   (`pkg/storer/storer.go:1059-1063`) and every chunk is binned by its proximity
   to the zero address (`pkg/storer/internal/reserve/reserve.go:209`). The
   ordered store's `chunkBin` and batch-radius entries are therefore in the
   wrong bins, and `/rchash` on it would sample the wrong chunks. Its
   `retrievalIdx`, keyed by address, and its shard files are correct.
6. **Decision: the ordered layout is used only by the read-pattern tool**
   (option 3 of the review). The neighbourhood's addresses come from the arrival
   store's `chunkBin`, which has the correct overlay; their locations in the
   ordered layout come from the ordered store's `retrievalIdx`. The `chunkBin`
   walk is timed on the arrival store's index, which holds the same chunks. This
   needs no code change. The import defect is filed as
   [#887](https://github.com/crtahlin/wasp/issues/887). An import that passes
   the node's overlay (an option on `bee db import reserve`, the fix #887 asks
   for), and that accepts the placement setting so it can create a prefix
   store, is needed for Phase 1 and for migration by import.
7. Check before any timing: the import preserved address order (sample a few
   thousand locations), `filefrag -v` on the shard files, and, for a sample of a
   few thousand chunks, that the bytes at their ordered-layout locations hash to
   their addresses.

The import writes one chunk at a time through `ReservePutter`, so each of the 32
shard files appends in address order and a neighbourhood becomes one contiguous
run in each shard file. Its duration on the mechanical drive is recorded as a
write-path result.

**Known biases of the two layouts, recorded with the results:**

- The ordered store's reserve indexes are binned for the zero address (step 5),
  so no sampler run uses it; end-to-end sampler numbers on an ordered layout
  come only from Phase 1.

- The ordered layout is better than the design: each neighbourhood is about 32
  contiguous runs of about 0.5 GB (calculated: 16.2 GB / 32 shard files), where
  the extent design gives about 940 scattered extents. The design pays about 8
  to 11 s of extent seeks more (estimate, see the duration table), which is
  added to the ordered-layout results before the gate is applied.
- The arrival layout is better than a real one: copying the store to a fresh
  drive writes each shard file contiguously, where a long-running store's files
  are fragmented by the filesystem. `filefrag -v` is recorded on both layouts
  and on the source store, so the difference can be judged.

**Read-pattern tool.** The decision needs the I/O pattern of each candidate on
each layout, which the current sampler cannot produce. A small tool in
`beebench` takes the locations of one neighbourhood from an index dump and reads
the real shard files, with nothing else running:

- **Arrival layout, whole-sorted:** all the neighbourhood's locations sorted by
  `(shard, slot)`, read as one stream, each read of the location's `Length`
  bytes at byte `slot x 4,201`, unaligned, as sharky reads
  (`pkg/sharky/shard.go:171-182`), so the two-page effect of unaligned slots is
  reproduced. This is the I/O pattern of the proposed whole-neighbourhood sort.
- **Ordered layout, whole-sorted:** the same order and reads.
- **Ordered layout, whole runs:** runs as in step 3 of the read stage, reading
  through gaps below `maxRunGap` (1 MiB), one large read each (up to 17.2 MB),
  with one read in flight and, separately, with two. The tool reports the
  distribution of gap sizes between wanted slots.
- **Ordered layout, interleaved:** the 32 shards interleaved, slot-sized reads
  as above, to confirm the seek problem described in the read stage.
- **Index share:** a cold timing of the `chunkBin` walk for the neighbourhood
  and of the `retrievalIdx` range scan over its key range, on a stopped node's
  index, with the index on the SSD and on the mechanical drive. The sampler's
  own figures cannot give this: `LocateDuration` is non-zero only when the sort
  window is above 0 (`sample.go:196`, field at `:734`); with window 0 the lookup
  is inside `ChunkLoadDuration`, which is summed across readers, and
  `IterationDuration` overlaps the reads. Where possible, bpftrace on the index
  device during the sampler runs cross-checks the tool's figure.

It records time, bytes read, and average request size and queue depth from
`iostat`. The same tool also runs on the SATA SSD or bench disk with one read in
flight, two, and interleaved, to check the one-read-at-a-time rule there.

**Offline runs.** A networked node keeps receiving pushsync chunks and evicting,
which changes the layouts between runs. A node with no peers still follows the
chain, so batch expiry can still evict chunks between runs. All Phase 0 timing
is therefore done offline, and the arrival store is restored from a fixed
snapshot copy before every sampler run: about 145 GB of sharky from the SSD to
the mechanical drive, about 9.7 to 16 minutes at 150 to 250 MB/s, and about 19
GB of index from SSD to SSD (calculated). Offline means: the node runs with no
bootnodes and its peer port closed by the firewall, so it has no peers, and the
read tool runs with the node stopped. Before the timed runs, a trial confirms
that a node without peers keeps its storage radius (the radius only decreases
once sync has settled, [doubling
results](../reserve-capacity-doubling/results.md), which has not been checked
for a node with no peers) and that `/rchash` answers. Storage radius, reserve
size, chunks arrived and chunks evicted are recorded before and after every run
as evidence of matched state (rule 7).

**Conditions**, each cold (page cache dropped, and for sampler runs the node
restarted and settled), each three runs:

1. Doubling 3, read-pattern tool: all orders above on both layouts.
2. Doubling 3, index share, with the index on the SSD: the index of the SSD
   source store, which holds the same content as the arrival store's, with the
   node stopped: a cold `chunkBin` walk of the neighbourhood; a cold
   `retrievalIdx` range scan over its key range; and the lookup share, the tool
   issuing one `retrievalIdx` Get per chunk in `(shard, slot)` order of the
   arrival layout, cold, which is what a whole sort through the locked path
   does.
3. Doubling 3, end to end on the arrival layout only: `/rchash` at a fixed
   anchor inside a stored neighbourhood near the overlay (as a real round
   would), sort window 0 and at its cap.
4. Doubling 0 (a separate fill, built the same way): conditions 1 to 3.
5. Warm repeats of condition 3.
6. The windowed sample's roughly 950 locations, read by the tool on both
   doubling-3 layouts.
7. Condition 2 with the index on the mechanical drive: the same stopped-node
   tool run, reading the index copy in `/mnt/hdd/index-copy-d3` directly; no
   link.

The decision uses conditions 1 and 2 against the time budget; see "What a
negative result looks like". The sampler runs give today's end-to-end numbers
only; they are not compared with tool runs.

Recorded per sampler run: sample duration, `TotalIterated`, `ChunkLoadDuration`
per chunk, `IterationDuration` and `LocateDuration`, bytes read, average request
size and queue depth from `iostat`. Recorded per device: model, CMR or SMR, and
the kernel's `rotational` flag for the device and, for a partition, its parent.

### Phase 1: the allocator (only if Phase 0 justifies it)

Each item three runs, each mode:

1. Fill from empty on the mechanical drive at doubling 0 and 3, and an
   address-sorted and an unsorted import at doubling 3, the imports through the
   import options that pass the overlay and the placement setting (step 6 of
   Phase 0, and "Migration"): throughput
   (`bee_puller_pullsync_rate`, import duration), write operations per second
   and average write size. The same fill on the SMR drive. A store with many
   groups (a larger `reserve-capacity` or doubling) as far as the hardware
   allows.
2. After the fill: disk used against chunks held x 4,201 bytes (slack), memory
   (resident and Go heap), and `filefrag` extent counts on the shard files.
3. Sample duration, as in Phase 0, plus the count of read-stage fallbacks per
   sample, split into watch hits and uncovered items (Rule 0), on a networked
   node (pushsync, cache eviction and uploads running) as well as offline, and
   retrieval latency during samples.
4. A forced radius increase (lower `reserve-capacity`) and a batch expiry:
   eviction duration, extents freed, extents handed to `misc`, and slack after
   the increase and after the following unreserve rounds.
5. A dirty restart in prefix mode: recovery time and an identical sample hash
   before and after.
6. Rollback: open a prefix store with a stock binary, clean and after a dirty
   stop (stock recovery), confirm the same sample hash, then reopen in prefix
   mode and confirm the owner map is rebuilt.
7. bench-1, warm, both modes, to bound the CPU and memory cost.

### What a negative result looks like

- **Phase 0 decision**, at doubling 3 on the mechanical drive, cold, index on
  the SSD. Both totals are built from measured parts:
  - W (whole sort): the arrival whole-sorted tool time, plus the `chunkBin`
    walk, plus the `retrievalIdx` range scan that locates the items for the sort
    (steps 1 and 2 of the read stage, which a whole sort also needs), plus the
    lookup share of the locked reads (all condition 2). Today's
    `orderSampleReads` locates with one point lookup per chunk in `chunkBin`
    order instead (`sample.go:192-196`), which is slower on a cold index; using
    the range scan makes W a little faster than a whole sort built on today's
    stage, a conservative bias against prefix extents that is recorded.
  - P (prefix extents): the ordered whole-run tool time, plus the 8 to 11 s
    extent-seek correction, plus the `chunkBin` walk and the range scan
    (condition 2).
  - **Which run counts.** W_fast is the sum of each part's fastest run, and
    P_slow the sum of each part's slowest run, with the whole-run part taken
    from the chosen in-flight mode (see the read rule). The decision is positive
    for a budget only if W_fast misses it and P_slow fits it. If either W's or
    P's range of runs straddles a budget, three more runs of every part are made
    and the extremes of the six runs decide. If it still straddles, the result
    for that budget is inconclusive, and for the follow-up action it counts as
    "W fits": the whole-neighbourhood sort is filed and the allocator is not
    built.
  - **Positive at 5 s blocks:** W misses about 520 s and P fits it. Phase 1 is
    built, and the whole-neighbourhood sort is still filed separately for
    single-neighbourhood stores.
  - **Positive at 2 s blocks only:** W fits about 520 s but misses about 210 s,
    and P fits 210 s. This is recorded as positive conditional on the move to 2
    s blocks ([observed-block-time](../observed-block-time/spec.md)); Phase 1 is
    built only once that move is scheduled for the network, and the
    whole-neighbourhood sort is filed meanwhile.
  - **Negative:** W fits both budgets, or P misses the budget that W misses.
    Then the allocator is not built; if W fits, the whole-neighbourhood sort is
    filed; if P misses because of the index share, an index-side fix comes
    first.
  - **Secondary check:** P is expected to be at least about 3 times faster than
    W; a smaller ratio is reported and questions the model even if the budget
    test passes.
  - **Read rule:** the in-flight mode (one or two reads) is chosen on the median
    of its runs, and the slowest run of the chosen mode is then used in P_slow.
    If two in flight wins on the mechanical drive, the read rule of the design
    changes to two, and the spec is amended before Phase 1. Either result is
    recorded.
- **Phase 1 negative**: the gain of Phase 0 is not reproduced by the allocator;
  or fill throughput falls by more than 20% on CMR at doubling 3; or
  steady-state slack exceeds 5%; or the sample hash differs in any run (that is
  a defect, not a trade-off).
- **Cost bound**: on warm bench-1 runs, a loss larger than the locate and sort
  steps' few seconds is a defect.

## Rollout and rollback

- **Rollout**: an operator sets `sharky-placement: prefix` before creating a
  store, or nukes (on a split node, see "`bee db nuke` on a split node") and
  resyncs (or, for a small store, exports, recreates and imports). Nothing
  changes for any node that does not set it. A node whose stores are already
  split before it is upgraded to a build with the start-up check must have the
  `RequiresMountsFor=` drop-in in place before the upgrade, because its first
  start on the new build has no split record yet (see "Mitigations").
- **Rollback to arrival mode or to stock Bee**: the shard files, the `free_NNN`
  files and every `Location` keep their current format. A prefix-mode store is a
  valid arrival-mode store, on two conditions the design keeps: the free-slot
  vectors cover the whole files, and extents are grown with `fallocate` in its
  size-changing mode, so stock recovery, which sizes its vector from the file
  size (`pkg/sharky/recovery.go:41-51`), sees them. A binary that ignores
  `layout` and `extents_NNN` reads every chunk and places new writes in the
  lowest free slot as today. Layout quality then decays, but no data is lost and
  no migration is needed. Going back to prefix mode later rebuilds the owner map
  from the index (the hash check above). Phase 1 tests this, including a dirty
  stop under the stock binary. A rollback leaves the record files in the index
  directory; an older binary ignores them. If the stores are consolidated onto
  one device under the older binary and the node is then upgraded again, the
  new build refuses with a pointer to "Clearing the split record". That is
  intended.
- `bee db compact` refuses in prefix mode; after a rollback to arrival mode it
  works as today.

## Upstream portability

The change is local to the chunk store and the sampler. Upstream could adopt it
without any protocol coordination: the setting defaults to the current
behaviour, the `Location` format is unchanged, and a store written in prefix
mode remains readable by a binary that does not know the mode. What upstream
would need to accept is a larger `pkg/sharky` (an allocator beside the shared
channel, a release watch and a run read), the address added to both
`Sharky.Write` declarations, and a sampler read stage that holds a full
neighbourhood. This is an optimisation for a class of hardware, not a defect, so
it gets no `affects-upstream` label.

Generated with help of AI.

