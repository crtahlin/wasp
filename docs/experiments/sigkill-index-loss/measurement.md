# A node killed with SIGKILL loses its last index writes: measurements

Issue: [#1046](https://github.com/crtahlin/wasp/issues/1046). Found by
[#1029](https://github.com/crtahlin/wasp/issues/1029)
(`docs/experiments/contract-set-switch/measurement.md`, section D4).

Status: measured on 2026-12-24 on the local test chain, 12 runs with 24
stopped-node results (18 of them killed nodes). The cause is established:
index writes that the Pebble index store accepted without a sync are still
in the node's own memory when it is killed, and are lost. Two changes that
hand each write to the operating system before it returns both stopped the
loss. A fix is proposed in [spec.md](spec.md).

The first fix (every commit waits for its log write) failed its bench gate
on 2026-12-28 (PR #1057; the record is on branch `fix/1046-pebble-wal-write`
at `b1bd826ef`). The designs considered after it were evaluated on the
development machine the same day, see "Local evaluation after the bench
gate"; the spec's "Design after the bench gate" chooses one of them.

**How claims are labelled.** **Measured**: read from a run on 2026-12-24
(node API answers, node logs, a read-only walk of the index store copied
right after the stop, the shard files, a scratch benchmark). **Code**: read
in source at `5f15ce2ed` (wasp), `upstream/v2.8.5` (Bee, commit
`e7eff185`), Pebble v1.1.5, goleveldb
`v1.0.1-0.20210819022825-2ae1ddf74ef7` (the versions in `go.mod`), and
storage-incentives v0.9.4 `src/Redistribution.sol` (read from the
`ethersphere/bee-localchain:0.9.4` image the harness deploys).
**Calculated**: arithmetic on measured or code values. **Inference**:
reasoned from code and measurements, not observed directly.

Terms used below:

- **Harness**: the local test chain scripts in `scripts/localchain/`
  (`docs/agent-playbooks/local-test-chain.md`). They start a private chain
  with the storage-incentive contracts, create and stake the nodes, buy a
  postage batch and upload data until every node's reserve is half full.
- **Index store**: the key-value database in `localstore/indexstore` that
  says which chunks the node holds and where. Its engine is Pebble for a data
  directory created by wasp v0.1.4 or later, goleveldb before that and in
  Bee.
- **Shard files** (sharky): `localstore/sharky/shard_NNN`, which hold the
  chunk data itself, in fixed slots of 4201 bytes. The index store's
  retrieval entry for a chunk names its shard and slot.
- **Write-ahead log** (WAL): the file each index store engine appends every
  write to before it is applied, and replays at the next start. Pebble's WAL
  is written in blocks of 32 KiB (32768 bytes).
- **Reserve put**: one chunk added to the reserve. It is one index store
  batch with six entries (stamp index, chunk stamp, batch-radius entry,
  chunk-bin entry, the bin's counter, retrieval entry) plus the chunk data
  written to a shard file (code: `put` in `pkg/storer/internal/reserve/reserve.go`).
- **Synced write**: a write that returns only after the engine has asked the
  operating system to put it on the disk (`fsync`).

## Method

Every run starts from a fresh local chain (a copy of `scripts/localchain`
outside the repository, 1 s blocks, 152-block rounds, v0.9.4 contracts) with
three nodes. The harness buys one batch on `n1` and uploads 10 MB of random
data through `n1`, which fills every node's reserve to 2786 chunks (all three
nodes are in one neighbourhood at depth 0, so they hold the same chunks).
Then, per run:

1. Wait 90 s with no further upload.
2. On each node read `GET /status` (`reserveSize`) and `GET
   /rchash/0/<anchor1>/<anchor2>` with the same two anchors on every node
   and in every run (64 `a` and 64 `b` hex digits); the sampler logs
   `TotalIterated` in "reserve sampler finished". The anchors are the same
   in every run, but the chunks are not: each run uploads new random data
   under a new batch.
3. Stop `n1` and `n2` at the same second, each with the signal of the
   condition.
4. Copy each stopped node's index store and shard files, and walk the copy
   read-only (a scratch tool that opens the store read-only, which replays
   the WAL the same way a start does, and counts every key by namespace).
5. Start `n1` and `n2` again. 60 s and 240 s after the start, repeat step 2
   on all three nodes.
6. Stop all three nodes with SIGTERM and walk all three stores again. `n3`
   was never stopped before this step and is the reference.
7. For every chunk that is in `n3`'s retrieval entries and not in the
   stopped node's, read its bytes from `n3`'s shard file and search the
   stopped node's shard files (the copy from step 4) for the same bytes.

Conditions, three runs each:

| Condition | `n1` | `n2` | `n3` |
|---|---|---|---|
| A | wasp, SIGKILL | wasp, SIGTERM | wasp, not stopped |
| C | wasp, SIGTERM | wasp, SIGKILL | wasp, not stopped |
| B | wasp with synced index writes, SIGKILL | Bee v2.8.5, SIGKILL | wasp, not stopped |
| D | wasp with WAL writes handed to the operating system, SIGKILL | wasp, SIGKILL | wasp, not stopped |

`n1` is the node that uploads, so A and C swap the roles: the killed node is
the uploader in A and a node that received the chunks by push and pull sync
in C. State is matched within each run (the same chunks on all three nodes,
the same moment of the stop) and across runs (2786 chunks on every node in
step 2 of every run). D also kills a stock node in the same second as the
changed one, so each changed build has a stock control in the same run.

Builds (`make binary REACHABILITY_OVERRIDE_PUBLIC=true`):

- **wasp**: `origin/main` at `5f15ce2ed`, unchanged.
- **wasp with synced index writes**: the same tree with one change, outside
  the repository and not committed: `pebble.NoSync` replaced by `pebble.Sync`
  in `pkg/storage/pebblestore` (`Batch.Commit`, `Store.Put`,
  `Store.Delete`).
- **wasp with WAL writes handed to the operating system** ("WAL-write" from
  here on): the synced build plus a file system wrapper in `pebblestore`
  that turns `Sync`, `SyncData` and `SyncTo` into no-ops for the WAL files
  (names ending in `.log`) only. A `pebble.Sync` commit then makes Pebble
  write the record to the file with a `write` call and wait for that, but
  no `fsync` follows. This is goleveldb's level of protection: it survives
  a killed process, not a power loss. Outside the repository, not
  committed.
- **Bee v2.8.5**: `git archive upstream/v2.8.5`, with one change needed by
  the harness: `DefaultReserveCapacity` in `pkg/storer/storer.go` set to
  4096 instead of `1 << 22`. Bee has no `reserve-capacity` setting (it
  refuses the key at start, measured in a first attempt, not counted), and
  the harness needs each node half full before it continues. The index
  store and its write path are untouched. Its `bee.yaml` is the harness's
  without the `reserve-capacity` line.

## Results

### Before the stop

Measured in all 12 runs: every node had `reserveSize` 2786 and
`TotalIterated` 2786, and the three nodes' sample hashes were equal.

### After the stop

| Run | Node and stop | Entries after the stop (walk) | Lost | Lost chunks whose data is still in the shard files | Reserve after restart (60 s, 240 s) |
|---|---|---|---|---|---|
| A1 | `n1` wasp, SIGKILL | 2764 | 22 | 22 of 22 | 2764, 2764 |
| A2 | `n1` wasp, SIGKILL | 2763 | 23 | 23 of 23 | 2763, 2763 |
| A3 | `n1` wasp, SIGKILL | 2762 | 24 | 24 of 24 | 2762, 2762 |
| C1 | `n2` wasp, SIGKILL | 2762 | 24 | 24 of 24 | 2762, 2762 |
| C2 | `n2` wasp, SIGKILL | 2761 | 25 | 25 of 25 | 2761, 2761 |
| C3 | `n2` wasp, SIGKILL | 2761 | 25 | 25 of 25 | 2761, 2761 |
| D1 | `n2` wasp, SIGKILL | 2762 | 24 | 24 of 24 | 2762, 2762 |
| D2 | `n2` wasp, SIGKILL | 2761 | 25 | 25 of 25 | 2761, 2761 |
| D3 | `n2` wasp, SIGKILL | 2762 | 24 | 24 of 24 | 2762, 2762 |
| A1, A2, A3 | `n2` wasp, SIGTERM | 2786 each | 0 | | 2786, 2786 |
| C1, C2, C3 | `n1` wasp, SIGTERM | 2786 each | 0 | | 2786, 2786 |
| B1, B2, B3 | `n1` wasp synced, SIGKILL | 2786 each | 0 | | 2786, 2786 |
| B1, B2, B3 | `n2` Bee v2.8.5, SIGKILL | 2786 each | 0 | | 2786, 2786 |
| D1, D2, D3 | `n1` wasp WAL-write, SIGKILL | 2786 each | 0 | | 2786, 2786 |

"Entries" is the count of retrieval entries; in every walk the batch-radius
and chunk-bin entries had the same count (measured). The reserve size after
the restart is `reserveSize` from `/status`, which the node counts from its
batch-radius entries at start (code: `reserve.New`), and `TotalIterated`
was the same number in every sample.

What the measurements show:

1. **Every SIGKILL of stock wasp lost 22 to 25 reserve entries; no SIGTERM
   lost any** (measured, 9 of 9 and 0 of 6). This repeats D4 of #1029, which
   lost 21 to 25 in 4 of 4 kills.
2. **All index entries of a lost chunk go together.** In the walks the
   retrieval, batch-radius, chunk-bin, chunk-stamp and stamp-index counts
   all fell by the same number, and every bin's counter equals the highest
   surviving bin ID in that bin, in all walks of a killed node (for example
   A1: bin 0 counter 1378 and highest bin ID 1378). So whole reserve-put
   batches are lost, never part of one (measured; code: one reserve put is
   one batch, and a batch is one WAL record, which replay applies whole or
   not at all).
3. **The chunk data stays.** For every lost chunk the same bytes were found
   in the killed node's shard files (measured, 216 of 216). The data was
   written to the shard file during the transaction, before the batch was
   committed (code: `pkg/storer/internal/transaction`, the chunk store's put
   writes to sharky, and `Commit` commits the index batch afterwards). Shard
   writes are ordinary file writes, which the operating system keeps when a
   process dies.
4. **The startup recovery does not notice, and could not.** The killed node
   logged "localstore sharky .DIRTY file exists: starting recovery due to
   previous dirty exit" and no removed entry (measured). The recovery walks
   the retrieval entries and checks that each one's slot holds the right
   chunk (code: `validateAndAddLocations` in `pkg/storer/recover.go`).
   Data in a slot with no entry is invisible to it, and the slot is marked
   free, so the orphaned data is later overwritten.
5. **The loss is not repaired by syncing from peers.** The killed node's
   reserve stayed short at 60 s and at 240 s after the restart in every run
   (measured), and in #1029 to the end of each run. Inference from code: the
   pull-sync intervals, which record what the node has already synced from
   each peer, live in the state store (`pkg/puller`, `statestore`), a
   separate goleveldb store that survives the kill, so the node does not ask
   for those chunks again.
6. **Synced index writes, WAL-write and Bee v2.8.5 lost nothing** (measured,
   3 of 3 each). In D the stock node killed in the same second lost 24, 25
   and 24.

### Where the lost writes were

The last WAL replay line of each stopped node at its restart (measured,
from the node's log; Bee's goleveldb store does not log one):

| Node | Runs | Replay stopped at offset | Keys replayed | Batches replayed |
|---|---|---|---|---|
| stock wasp, killed | A1, A2, A3, C2, C3, D1, D2, D3 | 983831 | 6564 | 1094 |
| stock wasp, killed | C1 | 984730 | 6570 | 1095 |
| stock wasp, SIGTERM | A1, A3, C2 | 1005407 | 6708 | 1118 |
| stock wasp, SIGTERM | A2 | 1006306 | 6714 | 1119 |
| stock wasp, SIGTERM | C1, C3 | 1004508 | 6702 | 1117 |
| synced, killed | B1, B3 | 1004508 | 6702 | 1117 |
| synced, killed | B2 | 1006306 | 6714 | 1119 |
| WAL-write, killed | D1, D2 | 1004508 | 6702 | 1117 |
| WAL-write, killed | D3 | 1005407 | 6708 | 1118 |

Reading it (calculated from the table): WAL block 31 starts at offset
983040 (30 x 32768). Every killed stock node's replay ended 791 or 1690
bytes into block 31, while every node that was stopped with SIGTERM or ran
a changed build wrote 21468 to 23266 bytes into it. So the killed nodes'
log files ended a few hundred bytes after a block boundary, and everything
those nodes wrote later in block 31 was missing. Nodes that were not killed
replayed 23 to 25 more batches (138 to 150 more keys, six per reserve put)
than the killed ones. The figures cannot be matched per run, because the
killed node and the node it is compared with are different nodes with
different write histories (A1's killed `n1` lost 22 entries, its SIGTERM
`n2` replayed 24 more batches); they agree to within two batches. The kill
came 90 s after the last upload, and the killed nodes' replay ended at the
same place in all eight runs with that offset, so the missing writes had not
reached the file in 90 s (measured).

## Why: Pebble keeps the current WAL block in process memory

Code, Pebble v1.1.5 `record/log_writer.go`:

- A write with `pebble.NoSync` appends its record to the current 32 KiB
  block in memory (`SyncRecord` with no wait group, `emitFragment`).
- The goroutine that writes blocks to the file (`flushLoop`) is woken only
  when a block is full (`queueBlock` signals it) or when some write asks for
  a sync (`SyncRecord` with a wait group). When woken it writes the full
  blocks and also the part of the current block filled so far.
- So after the last wake-up, the rest of the current block (up to 32 KiB of
  accepted writes) exists only in the process's memory, for as long as no
  block fills and no write asks for a sync. A SIGKILL, an out-of-memory kill
  or any crash loses it. The offsets above fit this: the killed nodes' files
  end just after the last block boundary, where the loop last woke.

wasp's Pebble index store makes every write that way: `Batch.Commit`,
`Store.Put` and `Store.Delete` in `pkg/storage/pebblestore` pass
`pebble.NoSync` (code). No caller of the index store asks for a sync
(code: the only `PutSync` callers in wasp are on the state store, and the
storer transaction's `PutSync` puts into the same unsynced batch).

goleveldb is different (code, `leveldb/db_write.go`, `writeJournal`): every
write, synced or not, ends with `journal.Flush()`, which hands the record to
the operating system with a `write` call before the write returns. A process
that dies after that loses nothing, because the operating system still
writes the file out. Only a power loss or an operating system crash can lose
an unsynced goleveldb write.

The hypothesis of #1046, that index writes made with `pebble.NoSync` are
lost on a kill, is therefore **established**: by the code above, by the
replay offsets, by the size of the loss (always within one block), and by
both changed builds losing nothing in three runs each with the same
procedure, while a stock node killed in the same second lost entries. The
WAL-write result also shows that the `fsync` is not what protects against
a kill: handing the record to the operating system is enough.

## Write cost of each option

Measured on 2026-12-24 with a scratch benchmark: batches shaped like a
reserve put (six entries, 842 bytes of keys and values) committed to a fresh
Pebble store, by 1 writer (2000 commits) and by 8 concurrent writers (4000
commits), three runs per row in each of two sessions, on the development
machine (macOS, internal SSD; Go's `fsync` on macOS is the full flush,
which is slow, so the synced rows are a worst case, not a server figure):

| Option | Writers | Commits per second | p50 per commit | p99 per commit |
|---|---|---|---|---|
| unsynced (today) | 1 | 75,925 to 105,201 | 1.3 to 2.5 us | 2.8 to 5.6 us |
| unsynced (today) | 8 | 77,911 to 89,168 | 4.5 to 5.8 us | 68 to 93 us |
| WAL-write | 1 | 74,071 to 85,649 | 4.9 to 5.9 us | 13 to 29 us |
| WAL-write | 8 | 84,679 to 88,193 | 18.5 to 20.5 us | 103 to 168 us |
| synced | 1 | 302 to 329 | 3.0 ms | 4.0 to 5.7 ms |
| synced | 8 | 1,042 to 1,285 | 6.0 to 7.9 ms | 8.1 to 10.1 ms |

The 1-writer rows matter most for the reserve: `reserve.put` holds a lock
on the chunk's postage batch and on its bin across the whole transaction,
commit included (code: `reserve.go`, `put`), so puts of one batch commit one
at a time and cannot share an `fsync`. A reserve filled mostly from a few
large batches is then capped near one put per `fsync` with synced writes
(about 330 a second here). WAL-write adds a few microseconds per commit.

## Bee v2.8.5

**Not affected by this defect** (measured and code), so the issue is not
labelled `affects-upstream`. What was checked:

- `git ls-tree upstream/v2.8.5 pkg/storage/` has no `pebblestore`, its
  `go.mod` has no Pebble dependency, and `git grep pebble upstream/v2.8.5 --
  '*.go'` finds nothing. Bee's index store is goleveldb only.
- `upstream/v2.8.5:pkg/storage/leveldbstore/batch.go` commits with
  `db.Write(batch, nil)` and `store.go` puts and deletes with `nil` write
  options, the same as wasp's goleveldb store. With goleveldb that means
  each write reaches the operating system before it returns (above).
- Measured: the Bee v2.8.5 node, killed with SIGKILL at the same second as
  the synced wasp node, lost no entry in B1 to B3.

Not checked, and so not claimed either way: whether Bee or wasp on goleveldb
lose index writes on a power loss. Neither syncs its index writes, so both
can, in principle; it would need a test that drops unsynced file data, which
this harness cannot do.

## Effect on a real node

Calculated and inferred, not measured on a real node.

**How much a kill loses.** At most the index writes since the WAL writer
last woke: under 32 KiB, which is at most about 36 reserve puts at about 900
bytes each (calculated). On a busy node that block also holds cache writes,
upload writes and eviction deletes, so the reserve share is smaller; an idle
node keeps the same block in memory until the next writes fill it, so the
age of the writes does not protect them (measured: 90 s here). Each further
kill can lose up to the same amount again.

**When it changes the reserve sample.** The sample is the 16 chunks of the
neighbourhood with the lowest transformed address (code: `SampleSize = 16`
in `pkg/storer/sample.go`). A lost chunk changes the sample when it would
have been one of those 16. With `k` lost chunks out of `N`, the chance that
a sample changes is `1 - C(N-k, 16) / C(N, 16)` (calculated, assuming the
lost chunks are a random choice with respect to the transformed address):

| `N` | `k` | Chance a sample changes |
|---|---|---|
| 2786 (local chain) | 23 | 12.5 % |
| 2786 | 36 | 18.8 % |
| 4,194,304 (a full reserve) | 25 | 0.0095 % |
| 4,194,304 | 36 | 0.014 % |

On the local chain, every sample after a kill agreed with the peers
(measured: 9 stock kills, two samples each). The two samples of one run used
the same anchors over the same, unchanged reserve, so they are not
independent; the 9 runs give at most 9 independent samples, and at 12.5 %
each all agreeing has a chance of about 30 % (0.875^9, calculated). #1029
had one changed sample in four kills. The loss stays until the chunks leave
the reserve (inference, point 5 above), so the chance applies again in every
round in which the node's neighbourhood is selected.

**Whose stake it costs** (code, v0.9.4 `Redistribution.sol`). The truth is
drawn among the revealers with probability proportional to each one's stake
density, its stake times 2 to the power of its reported depth
(`getCurrentTruth`; `stakeDensity` set in `reveal`). Then every revealer
whose hash or depth differs from the truth is frozen when
`block.prevrandao % 100 < penaltyRandomFactor` (`winnerSelection`), and
`penaltyRandomFactor` defaults to 100, so with the default every such
revealer is frozen. With `M` healthy neighbours of the same stake density,
the killed node's hash is the truth with chance `1 / (M + 1)`, and then all
`M` healthy neighbours are frozen, as in #1029 M8b; otherwise the killed
node is frozen. The penalty factor of the contract on mainnet now was not
checked. On a real node the chance per selected round is small, but it is
not zero, it adds up over rounds and kills, and nodes that are killed by an
out-of-memory killer can be killed repeatedly.

**Bin IDs are reused after a kill** (verified from the walks and the code).
The bin counters roll back with the lost entries (measured), so the node
gives the next chunks in each bin the bin IDs it had already given the lost
ones. A peer pulls from this node by bin ID and keeps, per peer and bin, the
intervals it has already synced; it forgets them only when this node's
reserve epoch changes (code: `pkg/puller/puller.go`, the epoch check in
peer recalculation). The epoch is written once, when the reserve is first
created, and only read after that (code: `reserve.New`,
`pkg/storer/internal/reserve/reserve.go`), so a kill does not change it.
A peer that pulled the old bin IDs before the kill therefore skips the new
chunks stored under them, until this node's counter passes its old high
point.

**An upload accepted just before a kill can be lost** (inference, not
reproduced). The upload store writes its entries through the same index
store, so an upload answered as stored can lose them before it is pushed.

## Local evaluation after the bench gate

Measured on 2026-12-28 on the development machine (Apple M5 Pro, 15 cores,
macOS, internal SSD), **not on a server**. Every figure in this section is
a macOS figure. It evaluates the designs considered after the first design
(WAL-write, PR #1057) failed its bench gate (measurement.md on branch
`fix/1046-pebble-wal-write` at `b1bd826ef`, "Bench cost run"). No bench host
was used.

### Builds

One scratch tree, not committed and not pushed: `origin/main` at
`9628aa62b` with the Pebble store, WAL wrapper and tests of PR #1057
(`892986b13`) copied in, plus a `CommitNoSync` path as in the spec
("Design after the bench gate") and a switch, read from an environment
variable, that selects one of five write modes in the same binary:

| Mode | Commits |
|---|---|
| stock | every commit unsynced, no WAL wrapper (as on `main`) |
| WAL-write | every commit synced, WAL wrapper (the first design, PR #1057) |
| selective | synced, except `Cache.Getter` and `Cache.Putter`, which are unsynced |
| selective + uploads | selective, and the chunk puts of an upload session unsynced, its `Done` synced (the design chosen in the spec) |
| timer | every commit unsynced, WAL wrapper, and every 100 ms, if anything was written since the last tick, `DB.LogData(nil, pebble.Sync)`, which makes Pebble write its WAL buffer to the file |

"Synced" here means `pebble.Sync` with the WAL wrapper: a `write` call, no
`fsync`.

### Kill tests

Each run is one process killed with SIGKILL and its store opened again
(test binary compiled once, run as a child process, as in
`TestReserveSurvivesSIGKILL`). Three runs per mode and test.

**`TestReserveSurvivesSIGKILL`** (200 reserve puts of one batch, killed
right after the last one; from PR #1057):

| Mode | Reserve entries lost per run |
|---|---|
| stock | 18, 18, 18 |
| WAL-write | 0, 0, 0 |
| selective | 0, 0, 0 |
| selective + uploads | 0, 0, 0 |
| timer | 18, 18, 18 |

**Mixed** (scratch test): 100 cache puts; then 200 rounds of one reserve put
and one cached read; then a tail of 10 cached reads and 5 cache puts; killed
right after the tail. Checked after the restart: reserve size and readable
reserve chunks, readable cache chunks, and the cache size the node counts at
start (which must equal the readable cache chunks).

| Mode | Reserve entries lost | First 100 cache chunks readable | Tail cache puts surviving | Cache size equals readable cache chunks |
|---|---|---|---|---|
| stock | 16, 15, 15 | 100 each | 0 of 5 each | yes, 3 of 3 |
| WAL-write | 0, 0, 0 | 100 each | 5 of 5 each | yes, 3 of 3 |
| selective | 0, 0, 0 | 100 each | 0 of 5 each | yes, 3 of 3 |
| selective + uploads | 0, 0, 0 | 100 each | 0 of 5 each | yes, 3 of 3 |
| timer, killed at once | 16, 15, 16 | 100 each | 0 of 5 each | yes, 3 of 3 |
| timer, killed 250 ms later | 0, 0, 0 | 100 each | 5 of 5 each | yes, 3 of 3 |

Reading it: in the selective modes the reserve puts survived although
unsynced cached reads followed every one of them and an unsynced tail
followed the last, so a later unsynced commit did not hold back an earlier
synced one. The tail was lost, as designed, and the cache index stayed
consistent with the chunks. In the timer mode the loss depends only on how
long before the kill the last write was. In an earlier pair of runs with a
longer tail (50 cached reads, 20 cache puts, 20 upload puts), stock lost no
reserve entry, because the tail filled the WAL block and so wrote the
reserve puts out; that is why the tail is short.

**Upload only** (scratch test): one upload session of 20 chunks and its
`Done`, nothing after it, killed at once.

| Mode | Upload chunks readable after the kill |
|---|---|
| stock | 0 of 20, 3 of 3 runs |
| selective | 20 of 20, 3 of 3 runs |
| selective + uploads | 20 of 20, 3 of 3 runs |
| selective + uploads, with `Done` made unsynced (mutation) | 0 of 20, 3 of 3 runs |
| timer | 0 of 20, 3 of 3 runs |

In "selective + uploads" all 20 chunk puts were unsynced, so the only thing
that wrote them out was the synced `Done` (the mutation row confirms it).

### Local chain, condition D

Condition D of the method above, three runs, with the harness copied out of
the repository and run from the copy (`LC_NODES=3`). `n1` ran the scratch
build in its default mode, selective (cache commits unsynced, upload puts
synced); `n2` and `n3` ran stock `origin/main` at `9628aa62b`. Both built
with `make binary REACHABILITY_OVERRIDE_PUBLIC=true` (SHA-256 starting
`c9d5ab9b8711` and `af886408cae1`). 90 s after the harness's upload, `n1`
and `n2` got SIGKILL in the same second and were started again with
`localchain.sh node start`. The loss is read from `reserveSize` in
`/status`, not from a walk of a copied store as in the runs above;
`reserveSize` equalled the walk in every earlier run.

| Run | `n1` selective, before / 60 s / 240 s after the restart | `n2` stock, before / 60 s / 240 s | `n3` stock, never stopped |
|---|---|---|---|
| D1 | 2786 / 2786 / 2786 (0 lost) | 2786 / 2763 / 2763 (23 lost) | 2786 throughout |
| D2 | 2786 / 2786 / 2786 (0 lost) | 2786 / 2764 / 2764 (22 lost) | 2786 throughout |
| D3 | 2786 / 2786 / 2786 (0 lost) | 2786 / 2761 / 2761 (25 lost) | 2786 throughout |

Both restarted nodes logged the dirty-exit line in every run. In this
condition the nodes make no cached reads, and `n1`'s reserve puts commit
synced as in WAL-write, so it checks that the reserve path survives a kill
in this build, not the cache path; the cache path is covered by the mixed
kill test above. Sample hashes were not compared in these runs.

### Commit cost per transaction type

A scratch test opens a disk storer on Pebble and runs, in this order:

- **fill**: 16,000 reserve puts of one batch, one writer;
- **cache put**: 16,000 cache puts, one writer (as after a network fetch);
- **cached read**: three passes, each reading all 16,000 cached chunks once
  with 64 concurrent readers through `DB.Lookup()` (one commit per read);
- **mixed**: 16,000 more reserve puts by one writer while 64 readers keep
  reading cached chunks (run in a separate series, below);
- **upload**: three upload sessions of 8,000 chunks, put by 4 goroutines,
  then `Done`.

Every batch commit is timed inside the Pebble store (the time of
`pebble.Batch.Commit` alone), and every operation from the caller. Chunks
are generated before each phase. Two series of three runs per mode: the
first in the order stock, WAL-write, selective, selective + uploads, timer,
the second in the reverse order without the timer. The figures are ranges
over all runs of a mode (6 runs, timer 3; the cached-read and upload rows
count each pass or session, so 18 and 9). "Wall" is the duration of the
whole phase; the percentage is the mode's mean over stock's mean.

| Phase | Mode | Synced / unsynced commits | Commit p50 (us) | Commit p99 (us) | Operation p50 (us) | Wall (ms) | Wall, % of stock |
|---|---|---|---|---|---|---|---|
| fill | stock | 0 / 16000 | 2.0 to 2.1 | 4.5 to 5.9 | 45.7 to 46.6 | 798 to 824 | 100 |
| fill | WAL-write | 16000 / 0 | 5.0 to 5.2 | 13.5 to 15.7 | 48.7 to 49.5 | 843 to 873 | 106 |
| fill | selective | 16000 / 0 | 5.0 to 5.2 | 13.5 to 15.2 | 48.5 to 49.5 | 843 to 865 | 106 |
| fill | selective + uploads | 16000 / 0 | 5.0 to 5.4 | 14.0 to 18.5 | 48.8 to 51.6 | 846 to 954 | 108 |
| fill | timer | 0 / 16000 | 2.1 | 4.8 to 6.4 | 46.0 to 46.7 | 800 to 852 | 102 |
| cache put | stock | 0 / 16000 | 0.8 to 0.9 | 2.5 to 3.7 | 9.3 to 9.8 | 162 to 174 | 100 |
| cache put | WAL-write | 16000 / 0 | 3.8 to 4.0 | 9.0 to 9.8 | 13.2 to 13.6 | 223 to 231 | 136 |
| cache put | selective | 0 / 16000 | 0.8 to 0.9 | 2.3 to 3.3 | 9.3 to 10.2 | 162 to 180 | 101 |
| cache put | selective + uploads | 0 / 16000 | 0.8 to 0.9 | 2.5 to 2.8 | 9.3 to 9.8 | 163 to 170 | 99 |
| cache put | timer | 0 / 16000 | 0.8 to 0.9 | 2.2 to 2.8 | 9.3 to 9.4 | 160 to 162 | 97 |
| cached read | stock | 0 / 16000 | 2.0 to 2.2 | 28.0 to 38.5 | 238 to 309 | 77.6 to 97.9 | 100 |
| cached read | WAL-write | 16000 / 0 | 12.8 to 18.9 | 58.8 to 3478 | 219 to 384 | 89.0 to 141.2 | 131 |
| cached read | selective | 0 / 16000 | 2.0 to 2.5 | 27.8 to 39.7 | 251 to 359 | 76.0 to 104.6 | 105 |
| cached read | selective + uploads | 0 / 16000 | 2.0 to 2.2 | 28.9 to 36.7 | 183 to 310 | 77.4 to 91.2 | 100 |
| cached read | timer | 0 / 16000 | 1.9 to 2.1 | 27.8 to 39.1 | 272 to 316 | 80.3 to 94.5 | 102 |
| upload | stock | 0 / 8001 | 1.4 to 1.7 | 3.8 to 6.2 | 11.8 to 13.1 | 100.8 to 112.4 | 100 |
| upload | WAL-write | 8001 / 0 | 4.1 to 4.8 | 11.5 to 13.2 | 13.1 to 14.2 | 117.7 to 128.6 | 114 |
| upload | selective | 8001 / 0 | 4.1 to 5.0 | 11.5 to 19.2 | 13.1 to 14.2 | 116.7 to 130.8 | 115 |
| upload | selective + uploads | 1 / 8000 | 1.4 to 1.7 | 3.8 to 6.8 | 11.7 to 13.2 | 99.8 to 112.1 | 100 |
| upload | timer | 0 / 8001 | 1.4 to 1.8 | 3.9 to 12.7 | 11.8 to 13.8 | 101.4 to 120.6 | 101 |

The commit counts are per pass or session, and equal in every run.

Reading it (calculated from the table):

- **Cached reads**: with the cache commits unsynced, the commit p50 and
  p99 are those of stock. WAL-write made them 6 to 9 times slower at p50
  and up to 3.5 ms at p99, and the read phase 31 % longer. The selective
  mode's 105 % is not a cost of the design: up to this phase it runs the
  same code as "selective + uploads" (100 %), and in the second series,
  run in the reverse order, it was 101 %. The phase lasts under 0.15 s, so
  its wall time moves by about 10 % between runs of the same code.
- **Uploads**: per-chunk synced commits (WAL-write and selective) made the
  upload phase 14 to 15 % longer; with the chunk puts unsynced and only
  `Done` synced, it took as long as stock. This test had no pusher and no
  network, so it covers the session's chunk puts only. On a node the
  pusher sends each chunk after `Done` and records it with `DB.Report`, a
  synced commit made under the same `uploadsLock` that each chunk put takes,
  and chunks in the node's own neighbourhood add synced reserve puts; that
  cost is not in these figures (spec, "The design").
- **Fill**: every mode with synced reserve puts paid about 3 us per commit
  and about 6 % on the phase, as WAL-write did on the bench host, where the
  fill limits passed. That cost is the protection itself.
- **Timer**: costs nothing measurable here, but loses reserve entries as
  stock does when the kill comes within the interval (kill tests above).

**Mixed phase** (third series, 3 runs per mode, order stock, WAL-write,
selective, selective + uploads in each round): 16,000 reserve puts by one
writer while 64 readers read cached chunks for as long as the puts run. The
commits of the two kinds are timed separately.

| Mode | Synced commit p50 / p99 (us) | Unsynced commit p50 / p99 (us) | Reserve put p50 (us) | Fill wall (ms) | Cached reads per second |
|---|---|---|---|---|---|
| stock | none | 2.5 to 3.5 / 44.6 to 45.2 | 105 to 122 | 1985 to 2297 | 134,217 to 165,932 |
| WAL-write | 17.3 to 17.8 / 471 to 559 | none | 126 to 129 | 2365 to 2434 | 135,773 to 140,511 |
| selective | 15.8 to 16.5 / 62.5 to 70.4 | 2.5 / 43.2 to 45.4 | 116 to 119 | 2202 to 2233 | 161,821 to 163,854 |
| selective + uploads | 14.9 to 16.2 / 62.4 to 66.2 | 2.5 / 43.6 to 44.0 | 113 to 118 | 2153 to 2230 | 163,221 to 165,633 |

Reading it: with the cache commits unsynced, the readers ran as fast as on
stock (stock's lowest run, 134,217, came with its slowest fill), and their
commits cost what stock's do. The synced fill commits took about three
times longer than with no readers (5.0 to 5.4 us, table above) but far less
at p99 than in WAL-write, where every reader's commit also waited for the WAL
writer. By the means of the fill wall time, the fill took 5 % (selective +
uploads, 2198 ms) and 6 % (selective, 2219 ms) longer than stock's 2096 ms,
and 14 % (WAL-write, 2396 ms) longer (calculated). Stock's own runs spread
by 16 %. How much of the
rise in the synced commits comes from the readers' unsynced appends, and how
much from the readers competing for CPU and locks, was not separated.

Not reproduced here: the size of the bench host's cached-read slowdown
(about 90 times at p50 there, 6 to 9 times here). Why the two differ was
not examined; the bench host is a Linux virtual machine with a shared disk.

## What was not done

- No bench node was used; local chain only, as asked.
- wasp on goleveldb (`storage-engine: leveldb`) was not killed. Its write
  path is the same as Bee's (code), and Bee lost nothing.
- A power loss was not simulated.
- The write cost was measured on the development machine only; see the
  spec's measurement plan for a server disk.
- The upload in the B and D runs took as long as in A and C (3 min 39 s to
  3 min 46 s from start to full reserves in every run), but that time is
  mostly waiting for the chain and says nothing about write cost.
- The local evaluation after the bench gate used no bench host and no
  credentials. Its cost figures are from one macOS machine; the bench gate
  is still to be run for the chosen design. The pin store's puts in a pinned
  upload, the cache eviction under load, the pusher's synced `Report`
  commits during uploads, and a profile of the cached-read phase were not
  measured.

Generated with help of AI.
