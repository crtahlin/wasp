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

The implemented fix was checked on the local chain on the same day (3 runs
of condition D with the implemented build, no lost entry; see
"Implementation check"). The cost measurement on a bench host (spec,
measurement 2) ran on 2026-12-27 and 2026-12-28, with three runs of each
build. Its result is negative: commits during reads of cached chunks were
about 90 times slower at the median, and several smaller limits were also
missed (see "Bench cost run").

The first fix (every commit waits for its log write) failed its bench gate
on 2026-12-28 (PR #1057; the record is on branch `fix/1046-pebble-wal-write`
at `b1bd826ef`). The designs considered after it were evaluated on the
development machine the same day, see "Local evaluation after the bench
gate"; the spec's "Design after the bench gate" chooses one of them.

The chosen design (selective sync, PR #1073) was run through the bench
gate again on 2026-12-29 and 2026-12-30, four runs of each build. Its
result is also negative under the reading decided in the spec, but
narrower: every commit latency limit is met, including the cached-read
commits that failed before, and the limits missed are the upload
durations (3 of 4 implemented runs, mean +3.9 %) and the cached-read
download durations (2 of 4 runs). See "Bench gate of the selective
design".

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

## Implementation check

Measured on 2026-12-24, after the fix was implemented on branch
`fix/1046-pebble-wal-write` (spec, measurement 1). The spec asks for A, C
and D again; only D was repeated, because D is the condition that compares
the implemented build with a stock node killed in the same second. A and C
use stock builds only and were not changed by the fix.

Method: as above, condition D, three runs, the same harness copy, the same
anchors and the same walk tool. Builds (`make binary
REACHABILITY_OVERRIDE_PUBLIC=true`):

- **implemented**: the branch (SHA-256 of the binary starts `cf800abc12614089`);
- **stock**: `origin/main` at `ff128787b`, the branch's base (`a406bc3d7570b0b3`).

`n1` is the implemented build, `n2` and `n3` are stock. `n1` and `n2` were
killed with SIGKILL in the same second, 90 s after the last upload.

| Run | Node | Entries after the stop (walk) | Lost | Reserve after restart (60 s, 240 s) | Final walk after SIGTERM |
|---|---|---|---|---|---|
| D1 | `n1` implemented | 2786 | 0 | 2786, 2786 | 2786 |
| D2 | `n1` implemented | 2786 | 0 | 2786, 2786 | 2786 |
| D3 | `n1` implemented | 2786 | 0 | 2786, 2786 | 2786 |
| D1 | `n2` stock | 2762 | 24 | 2762, 2762 | 2762 |
| D2 | `n2` stock | 2763 | 23 | 2763, 2763 | 2763 |
| D3 | `n2` stock | 2765 | 21 | 2765, 2765 | 2765 |

Measured in every run: before the stop all three nodes had `reserveSize`
and `TotalIterated` 2786 and equal sample hashes; after the restart the
implemented node's `reserveSize` and `TotalIterated` equalled `n3`'s (2786)
at 60 s and at 240 s, and its sample hash equalled `n3`'s both times; `n3`
had 2786 entries in its final walk. Every restarted node logged the dirty
exit line ("localstore sharky .DIRTY file exists").

The stock node's sample hash at 240 s differed from `n3`'s in D2 and D3,
and equalled it in D1 (measured). At 60 s it equalled `n3`'s in all three
runs. Why the hashes of all nodes changed between 60 s and 240 s for the
same anchors was not examined.

The spec's pass condition holds: no lost entry in any walk of the
implemented build, its reserve size and `TotalIterated` equal to `n3`'s
after the restart, and the stock node in the same run losing 21 to 24
entries. The implemented build behaved as the scratch WAL-write build did
in D1 to D3 above (0 lost against 24, 25 and 24).

These runs used the first implementation (commit `1f6a3bc6f`). Review then
changed two things, both outside the commit path that a kill tests (see
"Changes after review" below): how `PutSync` gets its real sync, and a sync
when a WAL file is closed. The local-chain runs were not repeated for them.

### Changes after review

Review of the first implementation found two defects, both reproduced by a
test before the fix:

- **`PutSync` panicked under concurrent writes.** It kept the WAL file
  Pebble created last and synced it from its own goroutine. Pebble's
  default options wrap the file system in a disk-health checker that allows
  one operation at a time per file, so a `PutSync` running beside Pebble's
  WAL writer ended in `panic: concurrent write operations detected on
  file`, and a `PutSync` during a WAL change could sync a file Pebble had
  closed. `TestConcurrentPutSyncAndPut` (8 goroutines, `PutSync` and `Put`
  mixed, 64 KiB memtable) panicked in 3 of 3 runs on the first
  implementation. Now `PutSync` raises a counter in the wrapper for as long
  as its write runs, and while it is above zero the WAL file's syncs reach
  the disk, so Pebble's own WAL writer makes the real sync.
- **A power loss could lose writes from WAL files Pebble had closed, and
  can leave a store that does not open.** Pebble syncs the previous WAL
  file when it closes it on starting a new one (`rotateWAL`), and that sync
  went to the wrapper, which dropped it. Pebble needs it: only the newest WAL
  may end in a torn record, or `Open` reports the older one as corrupt.
  `TestPowerLossKeepsClosedWALFiles` (strict in-memory file system, plain
  writes past several WAL changes, then a reset to the synced state) lost
  writes from closed WAL files in 3 of 3 runs on the first implementation
  (for example item 91 of the 98 written before the newest WAL file). The
  refusal to open was not reproduced; it was found by reading the code. A
  WAL file is now synced when it is closed: one `fsync` per WAL file, once
  per memtable, as Pebble does without the wrapper.

### Tests and mutation checks

Measured on the development machine with the test binaries:

- `TestReturnedWriteIsInTheFile` (`pkg/storage/pebblestore`, a put, a batch
  commit and a delete, each in its own directory, read from a copy of the
  open store's directory) failed on `main` in 10 of 10 runs, every subtest,
  and passes on the branch.
- `TestReserveSurvivesSIGKILL` (`pkg/storer`, a child process with a disk
  storer puts 200 reserve chunks and is killed with SIGKILL) lost 18 chunks
  in 15 of 15 runs on `main` (reserve size 182) and passed 15 of 15 on the
  branch (first implementation; it passes with the reviewed one too).
- `TestPutSyncSurvivesResetToSyncedState` and
  `TestPutSyncSurvivesNewWALFiles` (Pebble's strict in-memory file system,
  which drops everything not synced) pass on `main` as well, as expected:
  on `main` `PutSync` is a plain synced write. They guard `PutSync` against
  the WAL wrapper.
- `TestConcurrentPutSyncAndPut` and `TestPowerLossKeepsClosedWALFiles`:
  see "Changes after review".
- `TestNoWALSyncPerWrite` counts the syncs that reach each WAL file during
  2000 plain writes (puts, batch commits, deletes) with a 64 KiB memtable,
  so that Pebble also reuses recycled log files: an open WAL file must have
  had none, a closed one at most the one at close. A `PutSync` must then
  sync the open file.
- `TestWALWriteFSMethods` calls the wrapper's methods directly, including
  `Sync`, `SyncTo` and `OpenReadWrite`, which Pebble v1.1.5 does not use on
  a WAL file.
- `TestNewLeavesOptionsUnchanged`: `New` must not change the caller's
  options.

Each mutation was applied by a script, which checked that the file changed
before running the tests and restored it after. Results for the reviewed
implementation:

| Mutation | Result |
|---|---|
| `Batch.Commit` with `pebble.NoSync` | caught: the batch commit subtest and the SIGKILL test (18 lost) |
| `Store.Put` with `pebble.NoSync` | caught: the put subtest |
| `Store.Delete` with `pebble.NoSync` | caught: the delete subtest |
| WAL `SyncData` always real | caught: `TestWALWriteFSMethods` |
| WAL `Sync` always real | caught: `TestWALWriteFSMethods` |
| WAL `SyncTo` always real | caught: `TestWALWriteFSMethods` |
| sync no-ops on every file, not only `.log` | caught: `TestPutSyncSurvivesResetToSyncedState` and `TestPowerLossKeepsClosedWALFiles` (the store does not open after the reset: malformed MANIFEST) |
| `PutSync` does not ask for a real sync | caught: both `PutSync` tests and `TestNoWALSyncPerWrite` |
| WAL file closed without a sync | caught: `TestPowerLossKeepsClosedWALFiles` and `TestWALWriteFSMethods` |
| recycled WAL file (`ReuseForWrite`) not wrapped | caught: `TestNoWALSyncPerWrite` |
| `OpenReadWrite` not wrapped | caught: `TestWALWriteFSMethods` |
| `New` changes the caller's options | caught: `TestNewLeavesOptionsUnchanged` |
| no WAL wrapper at all | caught: `TestNoWALSyncPerWrite` (11 or 12 syncs per WAL file); the kill tests still pass, as the spec predicts, and the cost check below shows the `fsync` again |

The SIGKILL test does not catch the `Put` and `Delete` mutations, because a
reserve put goes through `Batch.Commit` only.

### Cost check

A scratch test (not committed) committed 2000 batches of six entries,
about 1,000 bytes of keys and values, to a fresh store, one writer, three
runs per build, on the development machine. Other builds and tests may have
run at the same time:

| Build | Commits per second | p50 per commit | p99 per commit |
|---|---|---|---|
| `NoSync` commits (as on `main`) | 111,936 to 146,524 | 0.6 to 1.6 us | 3.4 to 7.2 us |
| implemented | 58,824 to 65,892 | 6.9 to 8.3 us | 27 to 33 us |
| implemented without the WAL wrapper | 286 to 291 | 3.0 to 3.1 ms | 5.2 to 6.1 ms |

The implemented build is slower per commit than the scratch WAL-write
build measured earlier (4.9 to 5.9 us p50 at 74,071 to 85,649 commits a
second). The batches differ in shape between the two benchmarks, and the
machine was not known to be idle, so the two sets are not directly
comparable; whether the gap is real was not checked. The bench run below is
the measurement that decides the cost.

These numbers are for the first implementation. The reviewed one adds one
`fsync` per WAL file, when Pebble closes it (once per memtable); that was
not measured separately.

## Bench cost run

The spec's measurement 2, written out as steps. The results and the
deviations from these steps follow them.

1. On the bench-1 host, check that no other measurement runs, and pause
   `com.wasp.rchash` for the whole run (`test-bench.md`).
2. Prepare a separate, unstaked wasp instance: its own empty data directory
   (a new directory gets Pebble), its own keys, API and p2p ports and
   configuration, mainnet, with the same `reserve-capacity` as the bench
   node. Check `/health`, `/readiness`, `/status`, `/peers` and the log, not
   only the HTTP status (`test-bench.md`, "Validating a build").
3. Builds: stock (`origin/main` at the fix's merge base) and implemented
   (the merge of #1046), both `make binary`. Record the SHA-256 of each.
4. Six runs, alternating stock and implemented, each from an empty data
   directory:
   - **Fill**: one hour of reserve fill under pull sync from empty. Record
     the chunks stored per second, from `reserveSize` at the start and end.
   - **Uploads**: buy one batch for the run, then three uploads of 200 MB of
     random data through `POST /bytes`. Record each duration.
   - **Cached reads**: download a 200 MB reference this node does not hold,
     then download it three more times. Record the duration of the second to
     fourth downloads.
   - **Commits**: from `/metrics`, the transaction package's
     `method_duration` histogram for the `batch_commit` label, p50 and p99
     per phase; and the disk's write calls, write bytes and flushes per
     second over each phase.
   - **Sample**: one `/rchash` with fixed anchors at the end of the run
     (anchor1 inside the node's neighbourhood); record the duration and
     `TotalIterated`.
5. Stop the instance, remove its data directory, resume `com.wasp.rchash`.

Pass (each limit per phase, implemented against the stock runs):
`batch_commit` p50 at most 0.1 ms and p99 at most 1 ms above the stock mean;
fill rate at least 95 % of the stock mean and not below the lowest stock
run; upload and cached-read durations at most 105 % of the stock mean;
sample duration within the stock spread; device flushes per second within
the stock spread. Any limit missed is a negative result, and then the timer
alternative is measured the same way instead (spec, "Measurement").

### Results, 2026-12-27 and 2026-12-28

**Result: negative.** The implemented build missed several limits. The
clearest miss is commit latency while cached chunks are read: `batch_commit`
p50 rose from about 3.6 us to 307 to 355 us, against a limit of +0.1 ms.
Under the spec, the change is therefore not accepted as designed, and the
timer alternative is the next thing to measure. That was not done here.

How claims in this section are labelled: **measured** means read from
these runs (node API, `/metrics`, `/proc/diskstats`, `/proc/<pid>/io`, the
node log). **Calculated** means arithmetic on measured values.
**Hypothesis** means not checked.

#### What ran

- **Where**: the bench-1 host, which also runs the bench-1 mainnet node and
  the bench-1 testnet node. A separate, unstaked wasp instance ran as the
  login user. It had its own data directory, keys, configuration, API port
  and p2p port. It ran on mainnet as a full node with swap off,
  `reserve-capacity-doubling: 2` (as on the bench-1 mainnet node) and a
  Pebble index store. The host's p2p port for the instance was not
  forwarded, so all of its connections were outbound.
- **Builds**: stock is `ff128787b`, the fix's merge base with `main`.
  Implemented is `892986b13`, the head of the fix branch. Both were built
  with `make binary` for linux/amd64, with go1.26.4 and
  `GOEXPERIMENT=nogreenteagc`. Both carry the same one-line measurement
  patch (see the deviations below). sha256: stock `1c230f5d...`,
  implemented `b798d22e...`. The implemented binary contains the WAL
  wrapper types, and the stock binary does not (checked in the binaries).
- **Order and time**: stock, implemented, stock, implemented, stock,
  implemented, back to back, from 2026-12-27 23:51 to 2026-12-28 08:03 CET.
- **Each run**:
  1. Stop the instance, delete everything in its data directory except
     `keys/`, start the build.
  2. Wait until the version matches, `/readiness` answers 200, warm-up is
     over, the batch is usable and the node has at least 50 peers. This
     took 732 to 841 s after the start (measured). Each run's version
     string named its build's commit.
  3. **Fill**: 3600 s of pull sync. The fill rate is the growth of
     `reserveSize` divided by 3600 s.
  4. **Cached reads**: one download of a 200 MB file that the fresh node
     did not hold, from the network, with its checksum checked. Then three
     more downloads of the same file. The phase figures cover only those
     three.
  5. **Uploads**: three `POST /bytes` of 200 MB of new random data each,
     with `Swarm-Deferred-Upload: true`.
  6. Wait until every upload chunk was pushed (210 to 241 s).
  7. **Sample**: one `/rchash` at the node's `committedDepth`, which was 12
     in every run. anchor1 is the node's overlay, which was the same in
     every run, and anchor2 is a fixed random value.
- **Snapshots**: `/metrics`, the disk's `/proc/diskstats` line and the
  process's `/proc/<pid>/io` were read at each phase boundary. Percentiles
  are interpolated within histogram buckets that are 25 % apart, so a
  quoted p50 or p99 is good to about a quarter of its value.
- **Matched state** (measured): every run had 50 to 53 peers at the start
  of the fill and 80 to 84 at its end, storage radius 10 and committed
  depth 12 at its end, and the same overlay. Every run's sample covered
  635,354 to 635,688 chunks. Every download's checksum matched.
- **Other load on the host**: `com.wasp.rchash` was paused for the whole
  series. bench-2 made no sample in that time (its log). The bench-1
  testnet node made one sample, from 04:10:15 to 04:12:37, in the first
  four minutes of run 4's fill. Nothing else was measured on the host.
  Its other nodes' disk traffic counts in the disk's figures.

#### Deviations from the plan, and why

- **Finer histogram buckets in both builds.** The transaction package's
  `method_duration` histogram uses Prometheus' default buckets, whose
  smallest is 5 ms. Every commit in the scratch benchmark took
  microseconds, so a p50 or p99 read from the stock histogram would only
  say "under 5 ms", and the 0.1 ms limit could not be checked. Both builds
  set `Buckets: prometheus.ExponentialBuckets(1e-6, 1.25, 72)` on that
  histogram and change nothing else. The histograms of the other packages
  are unchanged.
- **Storage incentives on.** The planned instance had them off. With them
  off, `/rchash` dereferences a nil redistribution agent (code:
  `pkg/api/rchash.go` has no guard, and `pkg/node/node.go` creates the
  agent only when incentives are on). The instance is unstaked, so it
  never plays (test-bench.md).
- **A fixed `target-neighborhood`.** Without it, each fresh data directory
  asks the suggester for a neighbourhood and can get a different one.
  Overlay mining starts at nonce 0 (code: `pkg/util/nbhdutil/miner.go`), so
  a fixed target gives the same overlay in every run.
- **One batch for all runs**, not one per run. The funding was 0.1 xBZZ.
  At the price on 2026-12-27, the 24 h minimum lifetime made one depth-18
  batch cost about 0.08 xBZZ. The batch is mutable. Every run started
  with an empty stamp issuer, so stamping work was the same in each run.
- **The cached-read file is the previous run's third upload.** Run 1 read
  a file uploaded before the series. Reusing the batch makes each run
  restamp the indexes of earlier uploads, so a file is read before the
  run's own uploads are pushed. Each file is 200 MB of random data.

#### Per run

Table: wasp #1046 bench cost run on the bench-1 host, mainnet, a fresh
unstaked full node (swap off, doubling 2, Pebble). `batch_commit` p50 and
p99 are in us, per phase. Measured, except the rate, which is calculated.

| Run | Build | Fill rate (chunks/s) | Fill p50 / p99 | Cached-read p50 / p99 | Upload p50 / p99 | Uploads (s) | Cached reads (s) | Sample (s) |
|---|---|---|---|---|---|---|---|---|
| 1 | stock | 699.8 | 5.9 / 19.2 | 3.3 / 590 | 6.1 / 20.3 | 12.92, 15.27, 15.07 | 0.532, 0.611, 0.574 | 9.82 |
| 2 | impl | 696.2 | 11.6 / 82.4 | 307 / 2367 | 14.2 / 130 | 13.55, 15.49, 16.22 | 0.578, 0.599, 0.685 | 10.42 |
| 3 | stock | 678.7 | 5.9 / 19.2 | 3.7 / 904 | 5.9 / 20.3 | 12.63, 14.86, 15.17 | 0.645, 0.632, 0.600 | 11.90 |
| 4 | impl | 665.0 | 12.2 / 198 | 313 / 2543 | 14.7 / 41.2 | 13.47, 16.45, 16.66 | 0.628, 0.645, 0.691 | 24.26 |
| 5 | stock | 674.3 | 5.9 / 19.6 | 3.7 / 896 | 6.7 / 21.7 | 13.19, 15.85, 15.76 | 0.602, 0.656, 0.681 | 12.20 |
| 6 | impl | 684.2 | 12.0 / 86.5 | 355 / 3331 | 15.9 / 184 | 13.71, 17.91, 18.93 | 0.692, 0.716, 0.780 | 12.33 |

Each fill stored 2.39 to 2.52 million chunks. The first, uncached download
took 196 to 221 s in every run (measured). Each phase made about 179,000
commits in its three cached reads (calculated: 3 x about 53,000 chunks plus
the tree), and 0.20 to 0.23 million commits in its uploads.

#### Against the limits

Table: the spec's pass limits, implemented runs (3) against stock runs (3),
same conditions as above. Calculated from the table above.

| Limit | Stock (range, mean) | Implemented (range) | Pass |
|---|---|---|---|
| Fill: p50 at most +0.1 ms | 5.9 to 5.9 us, mean 5.9 us | 11.6 to 12.2 us (+6.3 us at most) | pass |
| Fill: p99 at most +1 ms | 19.2 to 19.6 us, mean 19.3 us | 82 to 198 us (+0.18 ms at most) | pass |
| Cached reads: p50 at most +0.1 ms | 3.3 to 3.7 us, mean 3.6 us | 307 to 355 us (+0.35 ms at most) | **fail** |
| Cached reads: p99 at most +1 ms | 590 to 904 us, mean 796 us | 2367 to 3331 us (+2.5 ms at most) | **fail** |
| Uploads: p50 at most +0.1 ms | 5.9 to 6.7 us, mean 6.2 us | 14.2 to 15.9 us (+9.7 us at most) | pass |
| Uploads: p99 at most +1 ms | 20.3 to 21.7 us, mean 20.8 us | 41 to 184 us (+0.16 ms at most) | pass |
| Fill rate at least 95 % of the stock mean and not below the lowest stock run | 674.3 to 699.8, mean 684.2 (95 %: 650.0) | 665.0 to 696.2 | **fail** (run 4: 665.0, below 674.3) |
| Upload durations at most 105 % of the stock mean | per upload position: means 12.92, 15.33, 15.33 s (105 %: 13.56, 16.09, 16.10 s) | 13.47 to 13.71, 15.49 to 17.91, 16.22 to 18.93 s | **fail** (5 of 9 above) |
| Cached-read durations at most 105 % of the stock mean | per download position: means 0.593, 0.633, 0.618 s (105 %: 0.623, 0.664, 0.649 s) | 0.578 to 0.692, 0.599 to 0.716, 0.685 to 0.780 s | **fail** (5 of 9 above) |
| Sample duration within the stock spread | 9.82 to 12.20 s | 10.42 to 24.26 s | **fail** (run 4) |
| Device flushes per second within the stock spread: fill | 2.10 to 2.19 | 2.12 to 2.33 | **fail** (run 4: 2.33) |
| Device flushes per second within the stock spread: cached reads | 18.7 to 36.4 | 31.8 to 36.2 | pass |
| Device flushes per second within the stock spread: uploads | 9.52 to 11.02 | 9.55 to 10.31 | pass |

How the misses differ (calculated):

- **Cached-read commits are a large, consistent change.** The p50 is about
  90 times the stock value in each of the three implemented runs, and the
  ranges of the two builds are far apart. The process also made 48,000 to
  55,000 write calls per second in that phase, against 18,000 to 23,000 for
  stock (measured, `/proc/<pid>/io`). The downloads themselves slowed much
  less: the mean of the nine cached reads was 0.668 s against 0.615 s, 9 %
  slower.
- **Uploads**: the mean of the nine implemented uploads was 15.82 s against
  14.53 s for stock (+9 %). Run 6 was the slowest.
- **The fill rate, the sample duration and the fill flushes each miss
  because of run 4 alone.** The other two implemented runs are inside the
  stock range on all three. Run 4's sample took 24.26 s for the same number
  of chunks, twice the stock spread. The testnet node's sample overlapped
  the start of run 4's fill but not its sample. Run 4's numbers are not
  explained. Whether they come from the change or from the host cannot be
  told from three runs.
- **Fill and upload commits pass by a wide margin.** p50 roughly doubles
  (about 6 us to about 12 to 16 us), and p99 grows by 0.06 to 0.18 ms.

Hypothesis, not checked: during a download many reads of cached chunks
commit at the same time. With `pebble.Sync`, each commit waits until
Pebble's single WAL writer has written its record, so concurrent commits
queue behind one another. With `pebble.NoSync` they return as soon as the
record is in the memory buffer. During the fill, commits are fewer and
mostly come one at a time (the batch lock in `reserve.put`), which would
fit the much smaller difference there. A goroutine or mutex profile of the
cached-read phase would test this.

What the spec says follows from a negative result: the change is not
implemented as designed, and the timer alternative is measured the same
way, with the window it leaves stated (spec, "Measurement").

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

## Implementation of the selective design

Measured on 2026-12-28 on the development machine (macOS), not on a
server, after the spec's "Design after the bench gate" was implemented on
branch `fix/1046-selective-sync`. No bench host was used; the bench gate
of that section is still to be run.

### Tests on `main` and on the branch

Run with the test files of the branch copied onto `origin/main` at
`945b6d535`, then on the branch. "Fails on `main`" means it failed there
in every run made (one run, and three for the kill tests).

| Test (spec number) | On `main` | On the branch |
|---|---|---|
| `TestReturnedWriteIsInTheFile` and the WAL wrapper tests (1) | as recorded in "Tests and mutation checks" | pass |
| `TestCommitNoSyncIsWrittenOutByALaterCommit` (2) | fails: the batch has no `CommitNoSync` | passes, 50 of 50 with `-count=50` |
| `TestCommitNoSync` (3) | does not compile: no `Transaction.CommitNoSync` | passes |
| `TestCommitNoSyncCallers` (3, the optional list of callers) | does not compile (same package) | passes |
| `TestReserveSurvivesSIGKILL` (4) | 18 lost, 3 of 3 runs | 0 lost, 3 of 3 |
| `TestMixedCommitsSurviveSIGKILL` (5) | 15, 16, 15 reserve entries lost; cache index consistent; tail 0 of 5 | 0 lost, 3 of 3; cache index consistent; tail 0 of 5 |
| `TestUploadSessionSurvivesSIGKILL` (5) | 20 of 20 chunks lost and 0 pending, 3 of 3 | 20 of 20 readable and pending, 3 of 3 |
| `TestUnsyncedCommitsAreNotWaitedFor` (6) | passes (on `main` every commit is unsynced; it guards the cost) | passes, 50 of 50 with `-count=50` |

The new tests were also run once with the WAL-write build (the merge of
PR #1057 before the selective change): the reserve and upload kill tests
passed, the mixed test passed with the tail surviving (5 of 5), and test
6 failed in all three subtests, as it must when every commit is synced.

### Mutation checks

Each mutation applied by a script that checks the file changed, runs the
tests and restores the file. Every row of the spec's mutation table, and
the WAL wrapper mutations of PR #1057, were caught:

| Mutation | Caught by |
|---|---|
| `Batch.Commit` with `pebble.NoSync` | test 1 (batch commit), test 2, tests 4 and 5 (all three) |
| `Batch.CommitNoSync` with `pebble.Sync` | test 2, test 6 (all subtests) |
| `transaction.CommitNoSync` calls `Commit` | test 3, test 6 (all subtests) |
| `transaction.Commit` asks for the batch's `CommitNoSync` | test 3, tests 4 and 5 (all three) |
| slot-release fallback removed | test 3 |
| `PutSync` fallback removed | test 3 |
| `Cache.Getter` back to `Commit` | test 6, cache |
| `Cache.Putter` back to `Commit` | test 6, cache |
| upload session chunk puts synced | test 6, both upload subtests |
| only the pin store's puts of a pinned upload synced | test 6, the pinned upload subtest |
| upload session `Done` unsynced | test 5, upload |
| reserve put (`reserve.put`'s transaction) unsynced | test 4, test 5 mixed |
| `Store.Put`, `Store.Delete` with `pebble.NoSync` | test 1, put and delete |
| WAL `Sync`, `SyncData`, `SyncTo` always real | `TestWALWriteFSMethods` (`SyncData` also `TestNoWALSyncPerWrite`) |
| sync no-ops on every file | `TestPutSyncSurvivesResetToSyncedState`, `TestPowerLossKeepsClosedWALFiles` |
| `PutSync` does not ask for a real sync | both `PutSync` tests, `TestNoWALSyncPerWrite` |
| WAL file closed without a sync | `TestWALWriteFSMethods`, `TestPowerLossKeepsClosedWALFiles` |
| recycled WAL file not wrapped | `TestNoWALSyncPerWrite` |
| `OpenReadWrite` not wrapped | `TestWALWriteFSMethods` |
| `New` changes the caller's options | `TestNewLeavesOptionsUnchanged` |
| no WAL wrapper | `TestNoWALSyncPerWrite` |

### Changes after review

The review of the pull request found three things, fixed on the branch:

- The unsynced commits had a label value of their own,
  `batch_commit_nosync`, on the transaction `method_duration` histogram,
  which a node sends to peers that ask for its status. They now count as
  `batch_commit`, as on stock Bee, and are also timed in
  `bee_transaction_commit_nosync_duration`, which is not sent.
  `TestCommitNoSyncStatusMetricsUnchanged` checks that the status metrics
  after an unsynced commit have exactly the label sets of a synced one.
- The tests that copy an open store failed on Windows, because the open
  store's lock makes its `LOCK` file unreadable there. The copies now leave
  `LOCK` out. That this is enough on Windows is checked by the Windows CI
  run only; it was not tried here.
- The list of allowed unsynced callers counted only `CommitNoSync`, so a
  new call of the storer's `runNoSync` helper passed unseen. Making the
  pin collection's close in `Done`, a push report, `DeleteSession` or the
  upload session's opening transaction unsynced passed every test. The list
  now counts `runNoSync` calls too, `TestPinnedUploadSurvivesSIGKILL`
  checks that a pinned upload keeps its pin collection after a kill once
  `Done` returned, and `TestReportStaysSynced` checks that a report of a
  sent chunk is in a copy of the open store.

All kill tests, the new one included, passed 3 of 3 runs on the branch.
The two new storer tests were not run on `main`. The code mutations of
the table above were run again, together with these:

| Mutation | Caught by |
|---|---|
| unsynced commits get the `batch_commit_nosync` label again | `TestCommitNoSyncStatusMetricsUnchanged` |
| the new histogram added to `StatusMetrics()` | `TestCommitNoSyncStatusMetricsUnchanged` |
| the new histogram not observed | `TestCommitNoSyncStatusMetricsUnchanged` |
| the pin collection's close in `Done` unsynced | `TestCommitNoSyncCallers`, `TestPinnedUploadSurvivesSIGKILL` |
| push report unsynced | `TestCommitNoSyncCallers`, `TestReportStaysSynced` |
| `DeleteSession` unsynced | `TestCommitNoSyncCallers` |
| the upload session's opening transaction unsynced | `TestCommitNoSyncCallers` |

Every mutation of the first table was caught again.

Not measured here: the cost of the implemented build. The local cost
figures above are from the scratch build of the same design; the bench
gate decides.

## Bench gate of the selective design

The spec's "Bench gate, to run again" (section "Design after the bench
gate"), run on 2026-12-29 and 2026-12-30 on the bench-1 host with the same
plan, phases, harness and limits as "Bench cost run" above. Measurement 1
(the local chain) was not repeated here; it is recorded in "Local
evaluation after the bench gate" and "Implementation of the selective
design". Labels as above: **measured**, **calculated**, **hypothesis**.

**Result: negative under the reading decided in the spec, over three runs
and over four.** All six commit latency limits are met over four runs,
including the cached-read commits that failed by a factor of about 90 in
the first design. Two limits are missed: the upload durations (3 of 4
implemented runs above the limit, a miss by two or more of the first
three runs) and the cached-read download durations (2 of 4). By the
spec's planned readings, the next step for the upload limit is to check
whether the synced `Report` commits under `uploadsLock` account for the
difference, which this run could not settle (see "Upload phase"), and for
the cached-read limit a goroutine and mutex profile of that phase.

### What ran

- **Where**: the bench-1 host, as before. A separate, unstaked wasp
  instance on API port 1933 and p2p port 1934, run as the login user, with
  its own data directory, emptied except `keys/` before every run (the
  keys of the first run, so the same Ethereum address and, with the fixed
  `target-neighborhood`, the same overlay in every run). Mainnet, full node,
  swap off, `reserve-capacity-doubling: 2`, storage incentives on so that
  `/rchash` works, never staked, Pebble index store. The p2p port was not
  forwarded, so all connections were outbound.
- **Builds**: stock is `945b6d535`, the PR's merge base with `main`
  (already on Bee v2.8.5; current `origin/main` at `cae1eca74` differs from
  it in `pkg` only by #1077, which changes how status labels are chosen).
  Implemented is `adc6988e3`, the head of `fix/1046-selective-sync`. Both
  built with `make binary` for linux/amd64 with go1.27.4 and
  `GOEXPERIMENT=nogreenteagc` (checked with `go version -m`). Both carry
  the bucket patch of the first run,
  `Buckets: prometheus.ExponentialBuckets(1e-6, 1.25, 72)`, on the
  transaction `method_duration` histogram, and the implemented build also
  on `bee_transaction_commit_nosync_duration`. Nothing else changed.
  sha256: stock `75b7c88d07c4...`, implemented `75efd2ac15d4...`. The
  implemented binary contains the name `commit_nosync_duration` and the
  stock binary does not (checked in the binaries); each run's `/health`
  version named its build's commit.
- **Funding**: the first run's batch had expired. The instance was funded
  from the bench-1 mainnet node's wallet as before (about 0.01 xDAI and
  0.1 xBZZ) and bought one mutable depth-18 batch for all runs (amount
  3.6e9, a lifetime of about 29.5 h at the price that day).
- **Order and time**: stock, implemented, alternating, eight runs back to
  back from 2026-12-29 19:56 to 2026-12-30 07:03 CET. Runs 7 and 8 are the
  fourth run of each build (see "How the result is read").
- **Each run**: as in "What ran" of the first run: start, wait for the
  version, readiness, warm-up, a usable batch and 50 peers (750 to 920 s
  after the start, measured); 3600 s of fill; one uncached download of the
  previous run's third upload (checksum checked) and three cached
  downloads of it; three `POST /bytes` of 200 MB of new random data with
  `Swarm-Deferred-Upload: true`; wait until pushed; one `/rchash` at the
  committed depth with anchor1 the node's overlay and the same fixed
  anchor2 as in the first run. Run 1 read a file uploaded just before the
  series.
- **Matched state** (measured): 50 to 52 peers at the start of every fill
  and 75 to 86 at its end; storage radius 10 and committed depth 12 at the
  end of every fill; the same overlay; every sample at depth 12 covered
  637,111 to 637,939 chunks; every download's checksum matched; every
  upload answered 201.
- **Other load on the host** (measured from the logs):
  `com.wasp.rchash` was paused for the whole series. bench-2 made no
  sample between 2026-12-29 19:50 and 2026-12-30 07:10. The bench-1
  testnet node finished a sample in runs 1, 2, 4, 5, 6 and 8, each during
  that run's fill or, in run 2, about half a minute after it, during the
  uncached download; none during the cached reads, the uploads or the
  sample. Its other nodes' disk traffic counts in the disk figures, as in
  the first run.
- **New figures in this run**: the unsynced commits from
  `bee_transaction_commit_nosync_duration`; the synced commits as the
  difference of the two histograms' buckets; `Report` calls as the sum of
  the pusher's `total_synced` and `total_could_not_sync` (each such count
  follows exactly one `DB.Report`, code: `pkg/pusher/pusher.go`); reserve
  puts from the storer's `method_calls` for the reserve's `Put`. All per
  phase, from the same `/metrics` snapshots as the other figures. The
  `Report` calls cannot be separated from the other commits in
  `batch_commit`, so their share is given as their count over all commits
  of the phase (calculated).

### Per run

Table: wasp #1046 selective design, bench gate on the bench-1 host,
mainnet, a fresh unstaked full node (swap off, doubling 2, Pebble).
`batch_commit` p50 and p99 in us over all commits of the phase, synced and
unsynced. Measured, except the fill rate, which is calculated.

| Run | Build | Fill rate (chunks/s) | Fill p50 / p99 | Cached-read p50 / p99 | Upload p50 / p99 | Uploads (s) | Cached reads (s) | Sample (s) |
|---|---|---|---|---|---|---|---|---|
| 1 | stock | 633.8 | 5.9 / 19 | 3.5 / 901 | 6.4 / 21 | 12.50, 15.09, 15.37 | 0.629, 0.637, 0.628 | 10.52 |
| 2 | impl | 677.0 | 12.3 / 104 | 4.3 / 2250 | 7.3 / 126 | 12.83, 16.18, 14.64 | 0.865, 0.781, 0.697 | 13.13 |
| 3 | stock | 666.9 | 6.0 / 19 | 3.7 / 765 | 6.5 / 21 | 12.93, 14.71, 15.03 | 0.541, 0.677, 0.582 | 11.80 |
| 4 | impl | 642.7 | 12.9 / 149 | 3.6 / 1021 | 7.9 / 176 | 12.81, 17.34, 16.28 | 0.645, 0.641, 0.602 | 11.01 |
| 5 | stock | 635.0 | 6.2 / 20 | 3.4 / 767 | 6.8 / 23 | 12.82, 16.11, 15.27 | 0.581, 0.641, 0.680 | 13.51 |
| 6 | impl | 632.5 | 13.4 / 167 | 3.4 / 842 | 8.4 / 121 | 13.08, 15.93, 16.46 | 0.561, 0.639, 0.657 | 14.39 |
| 7 | stock | 651.7 | 6.2 / 21 | 3.3 / 920 | 6.9 / 23 | 12.88, 15.36, 15.41 | 0.529, 0.617, 0.655 | 10.10 |
| 8 | impl | 639.4 | 13.0 / 174 | 3.2 / 576 | 8.1 / 39 | 12.87, 15.80, 15.94 | 0.530, 0.624, 0.652 | 12.65 |

Device flushes per second (measured, `/proc/diskstats`): fill 2.01 to
2.11 (stock) and 2.03 to 2.12 (implemented); cached reads 37.9 to 57.4
and 36.2 to 59.4; uploads 9.5 to 12.1 and 9.3 to 10.8.

In the cached-read phase of the implemented runs, all but at most two of
the 177,187 to 178,953 commits were unsynced (measured), with
`commit_nosync_duration` p50 3.5 to 4.7 us and p99 576 to 2252 us, the
same as the `batch_commit` figures above. The cache commits therefore no
longer wait for the WAL write, as designed. The fill commits, all synced,
cost what they cost in the first design (p50 about 6 us to 12 to 13 us,
p99 +0.08 to +0.15 ms), within their limits.

### How the result is read

As decided in the spec: each implemented run must meet each limit,
checked against the stock mean (the fill rate also against the lowest
stock run). The upload and cached-read durations are checked per
position (first, second, third upload or cached download of a run), as in
the first run, and a run meets the limit when all three of its values do.

**Over the first three runs of each build** (runs 1 to 6), calculated:

| Limit | Stock (range, mean) | Implemented (range) | Runs meeting it | Reading |
|---|---|---|---|---|
| Fill: p50 at most +0.1 ms | 5.9 to 6.2 us, mean 6.0 us | 12.3 to 13.4 us | 3 of 3 | pass |
| Fill: p99 at most +1 ms | 19.1 to 19.8 us, mean 19.3 us | 104 to 167 us | 3 of 3 | pass |
| Cached reads: p50 at most +0.1 ms | 3.4 to 3.7 us, mean 3.5 us | 3.4 to 4.3 us | 3 of 3 | pass |
| Cached reads: p99 at most +1 ms | 765 to 901 us, mean 811 us | 842 to 2250 us | 2 of 3 (run 2 missed) | one miss |
| Uploads: p50 at most +0.1 ms | 6.4 to 6.8 us, mean 6.6 us | 7.3 to 8.4 us | 3 of 3 | pass |
| Uploads: p99 at most +1 ms | 20.9 to 22.6 us, mean 21.4 us | 121 to 176 us | 3 of 3 | pass |
| Fill rate at least 95 % of the stock mean and not below the lowest stock run | 633.8 to 666.9, mean 645.2 | 632.5 to 677.0 | 2 of 3 (run 6: 632.5, below 633.8) | one miss |
| Upload durations at most 105 % of the stock mean | means 12.75, 15.30, 15.22 s (105 %: 13.39, 16.07, 15.98 s) | 12.81 to 13.08, 15.93 to 17.34, 14.64 to 16.46 s | 0 of 3 | **fail** |
| Cached-read durations at most 105 % of the stock mean | means 0.584, 0.652, 0.630 s (105 %: 0.613, 0.684, 0.661 s) | 0.561 to 0.865, 0.639 to 0.781, 0.602 to 0.697 s | 1 of 3 (runs 2 and 4 missed) | **fail** |
| Sample duration within the stock spread | 10.52 to 13.51 s | 11.01 to 14.39 s | 2 of 3 (run 6) | one miss |
| Device flushes per second within the stock spread: fill | 2.01 to 2.11 | 2.06 to 2.12 | 2 of 3 (run 2) | one miss |
| Device flushes per second within the stock spread: cached reads | 37.9 to 48.7 | 36.2 to 52.4 | 2 of 3 (run 6) | one miss |
| Device flushes per second within the stock spread: uploads | 9.51 to 12.10 | 9.31 to 10.78 | 3 of 3 | pass |

Two limits were missed by two or more of the first three runs, which the
spec reads as a negative result without a fourth run. Five other limits
were missed by exactly one run each, which the spec answers with a fourth
run of each build. The fourth runs (7 and 8) were made so that the
reading over four runs, which the spec also asks for, says which limits
the design misses and which only one run missed.

**Over four runs of each build** (runs 1 to 8; stock mean and lowest run
over four; three of four implemented runs must meet each limit),
calculated:

| Limit | Stock (range, mean) | Implemented (range) | Runs meeting it | Reading |
|---|---|---|---|---|
| Fill: p50 at most +0.1 ms | 5.9 to 6.2 us, mean 6.1 us | 12.3 to 13.4 us | 4 of 4 | pass |
| Fill: p99 at most +1 ms | 19.1 to 20.5 us, mean 19.6 us | 104 to 174 us | 4 of 4 | pass |
| Cached reads: p50 at most +0.1 ms | 3.3 to 3.7 us, mean 3.5 us | 3.2 to 4.3 us | 4 of 4 | pass |
| Cached reads: p99 at most +1 ms | 765 to 920 us, mean 838 us | 576 to 2250 us | 3 of 4 (run 2) | pass |
| Uploads: p50 at most +0.1 ms | 6.4 to 6.9 us, mean 6.7 us | 7.3 to 8.4 us | 4 of 4 | pass |
| Uploads: p99 at most +1 ms | 20.9 to 22.6 us, mean 21.7 us | 39 to 176 us | 4 of 4 | pass |
| Fill rate at least 95 % of the stock mean and not below the lowest stock run | 633.8 to 666.9, mean 646.8 | 632.5 to 677.0 | 3 of 4 (run 6) | pass |
| Upload durations at most 105 % of the stock mean | means 12.78, 15.32, 15.27 s (105 %: 13.42, 16.08, 16.03 s) | 12.81 to 13.08, 15.80 to 17.34, 14.64 to 16.46 s | 1 of 4 (runs 2, 4 and 6 missed) | **fail** |
| Cached-read durations at most 105 % of the stock mean | means 0.570, 0.643, 0.636 s (105 %: 0.598, 0.675, 0.668 s) | 0.530 to 0.865, 0.624 to 0.781, 0.602 to 0.697 s | 2 of 4 (runs 2 and 4) | **fail** |
| Sample duration within the stock spread | 10.10 to 13.51 s | 11.01 to 14.39 s | 3 of 4 (run 6) | pass |
| Device flushes per second within the stock spread: fill | 2.01 to 2.11 | 2.03 to 2.12 | 3 of 4 (run 2) | pass |
| Device flushes per second within the stock spread: cached reads | 37.9 to 57.4 | 36.2 to 59.4 | 3 of 4 (run 8) | pass |
| Device flushes per second within the stock spread: uploads | 9.51 to 12.10 | 9.31 to 10.78 | 4 of 4 | pass |

How large the two misses are (calculated): the mean of the implemented
uploads was 15.01 s against 14.46 s for stock over four runs (+3.9 %;
+4.4 % over three), against +9 % in the first design. The first upload of
each run met the limit in every run; the misses are in the second and
third position (run 2: second; run 4: second and third; run 6: third).
The mean cached-read download was 0.658 s against 0.616 s (+6.7 %; +8.8 %
over three). Run 2 alone is slower in all three positions (0.865, 0.781,
0.697 s) and also has the highest cached-read commit p99 (2250 us); run 4
misses only in its first position (0.645 s against 0.598 s); runs 6 and 8
meet the limit.

How tight the two duration limits are on this bench (calculated): 5 % of
a cached download is about 30 ms, and the stock runs themselves spread
over 0.529 to 0.629 s in the first position. Stock run 1 (0.629 s) is
above the four-run limit of 0.598 s for that position, and stock run 5's
second upload (16.11 s) is above the four-run limit of 16.08 s. So a stock
build checked against its own mean would miss both limits in one run of
four. This does not change the reading, which was decided before the run;
it is reported so that the size of the misses can be weighed.

### Upload phase: `Report` commits and reserve puts

Table: the upload phase (three uploads, deferred) and the push phase that
follows it (until every upload chunk was pushed), per run. Counts and
latencies measured; the commit time total is calculated as count times
the histogram mean, and it is a sum over concurrent commits, not a wall
time.

| Run | Build | Uploads together (s) | Commits | `Report` calls | Reserve puts | Unsynced commits, p50 / p99 (us) | Synced commits, p50 / p99 (us), mean | Commit time total (s) | Push phase: `Report` calls | Push phase: synced p50 / p99 (us) |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | stock | 42.95 | 230,773 | 32,265 | 48 | 0 | 230,773, 6.4 / 21, mean 7.3 | 1.68 | 126,675 | 5.6 / 22 |
| 2 | impl | 43.65 | 213,273 | 24,535 | 80 | 158,940, 6.8 / 21.2 | 54,333, 18.2 / 186, mean 30.2 | 2.93 | 134,405 | 18.0 / 48 |
| 3 | stock | 42.67 | 202,147 | 19,584 | 66 | 0 | 202,147, 6.5 / 21, mean 7.5 | 1.52 | 139,356 | 5.8 / 24 |
| 4 | impl | 46.42 | 228,086 | 31,080 | 66 | 158,940, 7.1 / 21.9 | 69,146, 19.3 / 297, mean 48.4 | 4.67 | 127,860 | 20.0 / 50 |
| 5 | stock | 44.20 | 220,247 | 27,780 | 70 | 0 | 220,247, 6.8 / 23, mean 7.9 | 1.75 | 131,160 | 5.8 / 22 |
| 6 | impl | 45.47 | 220,883 | 28,032 | 53 | 158,940, 7.5 / 23.5 | 61,943, 20.0 / 207, mean 31.1 | 3.32 | 130,908 | 20.4 / 236 |
| 7 | stock | 43.64 | 215,526 | 25,672 | 79 | 0 | 215,526, 6.9 / 23, mean 8.2 | 1.76 | 133,268 | 5.8 / 25 |
| 8 | impl | 44.61 | 233,392 | 33,895 | 55 | 158,940, 7.1 / 22.4 | 74,452, 18.2 / 49, mean 18.7 | 2.75 | 125,045 | 19.6 / 48 |

What this shows (measured unless marked):

- The unsynced commits of the upload phase are exactly the session's
  chunk puts: 158,940 in every implemented run, three times the 52,980
  chunks of a 200 MB upload. Their p50 (6.8 to 7.5 us) and p99 (21 to
  24 us) are close to the stock commits of the same phase (p50 6.4 to
  6.9 us, p99 21 to 23 us). So the chunk puts cost about what they cost
  on stock, as the local test found.
- The `Report` calls during the uploads are about as many in both builds
  (stock 19,584 to 32,265, implemented 24,535 to 33,895; 10 to 15 % of the
  phase's commits in both), and so are the reserve puts (48 to 80). The
  difference is in what each synced commit costs: the synced commits of
  the implemented upload phase (the `Report` commits, the session's
  `Done`, and other synced commits not identified here) took p50 18 to
  20 us against 6.4 to 6.9 us for stock commits. In the push phase,
  where `Report` calls are 46 to 47 % of the commits and every commit of
  the implemented build is synced, the commits took p50 18 to 20 us
  against 5.6 to 5.8 us.
- Calculated: the commit time summed over the upload phase was 2.75 to
  4.67 s in the implemented runs against 1.52 to 1.76 s for stock, 1.0 to
  2.9 s more. The implemented runs' three uploads together took 43.65 to
  46.42 s against a stock mean of 43.37 s, 0.3 to 3.1 s more. Run 4 has
  the largest value of both.
- Hypothesis, not checked: the uploads are slower because the session's
  chunk puts wait for `uploadsLock` while the pusher's synced `Report`
  commits hold it. The two sums above are of the same size, which fits,
  but a sum of concurrent commit times is not a lock wait, and no profile
  was taken. The spec's planned reading asks whether the synced `Report`
  commits under `uploadsLock` account for the difference; a mutex profile
  of the upload phase would answer it. Until then this run does not show
  it.

### Correction to the first bench run

"Against the limits" of the first run says that the sample duration
missed because of run 4 alone. Run 6 of that series took 12.33 s, also
above the stock spread of 9.82 to 12.20 s, so two implemented runs of
three missed that limit (calculated from its per-run table). This does
not change that run's result, which was negative on other limits.

## What was not done

- The kill measurements used no bench node, only the local chain, as asked.
- wasp on goleveldb (`storage-engine: leveldb`) was not killed. Its write
  path is the same as Bee's (code), and Bee lost nothing.
- A power loss was not simulated.
- The bench cost run measured one bench host only, a virtual machine with
  a shared disk. The busy-node run (spec, measurement 3) and the timer
  alternative were not run.
- No profile was taken during the cached-read phase, so the cause of the
  slower commits there is a hypothesis.
- The upload in the B and D runs took as long as in A and C (3 min 39 s to
  3 min 46 s from start to full reserves in every run), but that time is
  mostly waiting for the chain and says nothing about write cost.
- The local evaluation after the bench gate used no bench host and no
  credentials. Its cost figures are from one macOS machine; the bench gate
  is still to be run for the chosen design. The pin store's puts in a pinned
  upload, the cache eviction under load, the pusher's synced `Report`
  commits during uploads, and a profile of the cached-read phase were not
  measured.
- The bench gate of the selective design measured the pusher's `Report`
  commits and their cost, but took no goroutine or mutex profile, so
  whether they slow the uploads through `uploadsLock`, and why the cached
  downloads of runs 2 and 4 were slower, are not known. The busy-node run
  (spec, measurement 3) was not run; it needs the operator's agreement to
  run the build on mainnet-canary.

Generated with help of AI.
