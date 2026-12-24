# A node killed with SIGKILL loses its last index writes: measurements

Issue: [#1046](https://github.com/crtahlin/wasp/issues/1046). Found by
[#1029](https://github.com/crtahlin/wasp/issues/1029)
(`docs/experiments/contract-set-switch/measurement.md`, section D4).

Status: measured on 2026-12-24 on the local test chain, 12 runs. The cause
is established: index writes that the Pebble index store accepted without a
sync are still in the node's own memory when it is killed, and are lost. A
fix is proposed in [spec.md](spec.md).

**How claims are labelled.** **Measured**: read from a run on 2026-12-24
(node API answers, node logs, a read-only walk of the index store copied
right after the stop, the shard files). **Code**: read in source at
`5f15ce2ed` (wasp), `upstream/v2.8.5` (Bee, commit `e7eff185`), Pebble
v1.1.5 and goleveldb `v1.0.1-0.20210819022825-2ae1ddf74ef7` (the versions in
`go.mod`). **Calculated**: arithmetic on measured or code values.
**Inference**: reasoned from code and measurements, not observed directly.

Terms used below:

- **Index store**: the key-value database in `localstore/indexstore` that
  says which chunks the node holds and where. Its engine is Pebble for a data
  directory created by wasp v0.1.4 or later, goleveldb before that and in
  Bee.
- **Shard files** (sharky): `localstore/sharky/shard_NNN`, which hold the
  chunk data itself, in fixed slots of 4201 bytes. The index store's
  retrieval entry for a chunk names its shard and slot.
- **Write-ahead log** (WAL): the file each index store engine appends every
  write to before it is applied, and replays at the next start.
- **Reserve put**: one chunk added to the reserve. It is one index store
  batch with six entries (stamp index, chunk stamp, batch-radius entry,
  chunk-bin entry, the bin's counter, retrieval entry) plus the chunk data
  written to a shard file (code: `put` in `pkg/storer/internal/reserve/reserve.go`).

## Method

Every run starts from a fresh local chain (`scripts/localchain`, copied
outside the repository, 1 s blocks, 152-block rounds, v0.9.4 contracts) with
three nodes. The harness buys one batch on `n1` and uploads 10 MB through
`n1`, which fills every node's reserve to 2786 chunks (all three nodes are in
one neighbourhood at depth 0, so they hold the same chunks). Then, per run:

1. Wait 90 s with no further upload.
2. On each node read `GET /status` (`reserveSize`) and `GET
   /rchash/0/<anchor1>/<anchor2>` with the same two anchors on every node;
   the sampler logs `TotalIterated` in "reserve sampler finished".
3. Stop `n1` and `n2` at the same second, each with the signal of the
   condition.
4. Copy each stopped node's index store and shard files, and walk the copy
   read-only (a scratch tool that opens the store read-only, which replays
   the WAL the same way a start does, and counts every key by namespace).
   The node's own restart log has the same WAL replay line as the walk
   ("stopped reading at offset ...").
5. Start `n1` and `n2` again. 60 s and 240 s after the start, repeat step 2
   on all three nodes.
6. Stop all three nodes with SIGTERM and walk all three stores again. `n3`
   was never stopped before this step and is the reference.
7. For every chunk that is in `n3`'s retrieval entries and not in the killed
   node's, read its bytes from `n3`'s shard file and search the killed
   node's shard files (the copy from step 4) for the same bytes.

Conditions, three runs each:

| Condition | `n1` | `n2` | `n3` |
|---|---|---|---|
| A | wasp, SIGKILL | wasp, SIGTERM | wasp, not stopped |
| C | wasp, SIGTERM | wasp, SIGKILL | wasp, not stopped |
| B | wasp with synced index writes, SIGKILL | Bee v2.8.5, SIGKILL | wasp, not stopped |

`n1` is the node that uploads, so A and C swap the roles: the killed node is
the uploader in A and a node that received the chunks by push and pull sync
in C. State is matched within each run (the same chunks on all three nodes,
the same moment of the stop) and across runs (2786 chunks on every node in
step 2 of every run).

Builds (`make binary REACHABILITY_OVERRIDE_PUBLIC=true`):

- **wasp**: `origin/main` at `5f15ce2ed`, unchanged.
- **wasp with synced index writes**: the same tree with one change, outside
  the repository and not committed: `pebble.NoSync` replaced by `pebble.Sync`
  in `pkg/storage/pebblestore` (`Batch.Commit`, `Store.Put`,
  `Store.Delete`).
- **Bee v2.8.5**: `git archive upstream/v2.8.5`, with one change needed by
  the harness: `DefaultReserveCapacity` in `pkg/storer/storer.go` set to
  4096 instead of `1 << 22`. Bee has no `reserve-capacity` setting (it
  refuses the key at start, measured in a first attempt), and the harness
  needs each node half full before it continues. The index store and its
  write path are untouched. Its `bee.yaml` is the harness's without the
  `reserve-capacity` line.

## Results

### Before the stop

Measured in all 9 runs: every node had `reserveSize` 2786 and
`TotalIterated` 2786, and the three nodes' sample hashes were equal.

### After the stop

| Run | Killed node | Entries after the stop (walk) | Lost | Lost chunks whose data is still in the shard files | Reserve after restart (60 s, 240 s) | Same node, stopped with SIGTERM in the same run |
|---|---|---|---|---|---|---|
| A1 | `n1` wasp | 2764 | 22 | 22 of 22 | 2764, 2764 | `n2`: 2786, nothing lost |
| A2 | `n1` wasp | 2763 | 23 | 23 of 23 | 2763, 2763 | `n2`: 2786, nothing lost |
| A3 | `n1` wasp | 2762 | 24 | 24 of 24 | 2762, 2762 | `n2`: 2786, nothing lost |
| C1 | `n2` wasp | 2762 | 24 | 24 of 24 | 2762, 2762 | `n1`: 2786, nothing lost |
| C2 | `n2` wasp | 2761 | 25 | 25 of 25 | 2761, 2761 | `n1`: 2786, nothing lost |
| C3 | `n2` wasp | 2761 | 25 | 25 of 25 | 2761, 2761 | `n1`: 2786, nothing lost |
| B1 | `n1` wasp, synced | 2786 | 0 | | 2786, 2786 | |
| B2 | `n1` wasp, synced | 2786 | 0 | | 2786, 2786 | |
| B3 | `n1` wasp, synced | 2786 | 0 | | 2786, 2786 | |
| B1 | `n2` Bee v2.8.5 | 2786 | 0 | | 2786, 2786 | |
| B2 | `n2` Bee v2.8.5 | 2786 | 0 | | 2786, 2786 | |
| B3 | `n2` Bee v2.8.5 | 2786 | 0 | | 2786, 2786 | |

"Entries" is the count of retrieval entries; in every walk the batch-radius
and chunk-bin entries had the same count (measured). The reserve size after
the restart is `reserveSize` from `/status`, which the node counts from its
batch-radius entries at start (code: `reserve.New`), and `TotalIterated`
was the same number in every sample.

What the measurements show:

1. **Every SIGKILL of stock wasp lost 22 to 25 reserve entries; no SIGTERM
   lost any** (measured, 6 of 6 and 0 of 6). This repeats D4 of #1029, which
   lost 21 to 25 in 4 of 4 kills.
2. **All index entries of a lost chunk go together.** In the walks the
   retrieval, batch-radius, chunk-bin, chunk-stamp and stamp-index counts
   all fell by the same number, and every bin's counter equals the highest
   surviving bin ID in that bin, in all six walks of a killed node (for
   example A1: bin 0 counter 1378 and highest bin ID 1378). So whole reserve-put batches are lost, never part of one
   (measured; code: one reserve put is one batch, and a batch is one WAL
   record, which replay applies whole or not at all).
3. **The chunk data stays.** For every lost chunk the same bytes were found
   in the killed node's shard files (measured, 143 of 143). The data was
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
6. **Synced index writes and Bee v2.8.5 lost nothing** (measured, B1 to B3).

### Where the lost writes were

The last line of each node's WAL replay at restart (measured, from the
node's log):

| Run | Node | Replay stopped at offset | Keys replayed | Batches replayed |
|---|---|---|---|---|
| A1, A2, A3 | `n1` killed | 983831 | 6564 | 1094 |
| A1 | `n2` SIGTERM | 1005407 | 6708 | 1118 |
| A2 | `n2` SIGTERM | 1006306 | 6714 | 1119 |
| A3 | `n2` SIGTERM | 1005407 | 6708 | 1118 |
| C1 | `n2` killed | 984730 | 6570 | 1095 |
| C1 | `n1` SIGTERM | 1004508 | 6702 | 1117 |
| B1 | `n1` synced, killed | 1004508 | 6702 | 1117 |

In A1 the SIGTERM node's log ran 21576 bytes and 24 batches past the killed
node's: 899 bytes per batch (calculated), which matches one reserve put
(842 bytes of keys and values per chunk in the walk, plus the bin counter
and the batch and record headers). 21576 bytes is less than one 32 KiB WAL
block. The killed node's replay ended at the same offset in all three A runs
although the kill came 90 s after the last upload, so the missing writes had
not reached the file in 90 s (measured).

## Why: Pebble keeps the last WAL block in process memory

Code, Pebble v1.1.5 `record/log_writer.go`:

- A write with `pebble.NoSync` appends its record to the current 32 KiB
  block in memory (`SyncRecord` with no wait group, `emitFragment`).
- The goroutine that writes blocks to the file (`flushLoop`) is woken only
  when a block is full (`queueBlock` signals it) or when some write asks for
  a sync (`SyncRecord` with a wait group). When woken it also writes the part
  of the current block filled so far.
- So after the last wake-up, up to one block of accepted writes exists only
  in the process's memory, for as long as no block fills and no write asks
  for a sync. A SIGKILL, an out-of-memory kill or any crash loses it.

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
replay offsets, by the size of the loss (always less than one block), and by
the synced build losing nothing in three runs with the same procedure.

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

**How much a kill loses.** At most the index writes since the last WAL block
was written out: under 32 KiB, which is at most about 36 reserve puts at 899
bytes each (calculated). On a busy node that block also holds cache writes,
upload writes and eviction deletes, so the reserve share is smaller; an idle
node keeps the same block in memory until the next writes fill it, so the
age of the writes does not protect them (measured: 90 s here). Each further
kill can lose up to the same amount again.

**When it changes the reserve sample.** The sample is the 16 chunks of the
neighbourhood with the lowest transformed address (code: `SampleSize = 16`
in `pkg/storer/sample.go`). A lost chunk changes the sample when it would
have been one of those 16. With `k` lost chunks out of `N`, the chance that
a sample changes is `1 - C(N-k, 16) / C(N, 16)` (calculated, assuming the lost
chunks are a random choice with respect to the transformed address):

| `N` | `k` | Chance a sample changes |
|---|---|---|
| 2786 (local chain) | 23 | 12.5 % |
| 2786 | 36 | 18.8 % |
| 4,194,304 (a full reserve) | 25 | 0.0095 % |
| 4,194,304 | 36 | 0.014 % |

On the local chain, 12 samples after a kill (two per run, six runs) all
agreed with the peers (measured), which at 12.5 % per sample has a chance of
about 20 % (calculated), and #1029 had one changed sample in four kills.
The loss stays until the chunks leave the reserve (inference, point 5
above), so the chance applies again in every round in which the node's
neighbourhood is selected.

**Whose stake it costs.** When the killed node's sample differs from its
neighbours', the contract selects one revealed hash as the truth, weighted
by stake, and freezes every node that revealed another (inference from the
contract's behaviour in #1029 M8b; the contract source was not read for
this). With `M` healthy neighbours of equal stake the killed node's hash
is the truth with chance about `1 / (M + 1)`, and then all `M` healthy
neighbours are frozen, as in #1029 M8b; otherwise the killed node is
frozen. On a real node the chance per selected round is small, but it is
not zero, it adds up over rounds and kills, and nodes that are killed by an
out-of-memory killer can be killed repeatedly.

Other effects, inferred from code and not measured:

- The bin counters roll back with the lost entries (measured), so the node
  gives the next chunks in each bin the bin IDs it had already given the
  lost ones. A peer that pulled those bin IDs from it before the kill has
  recorded them as synced and would not ask for the new chunks under them.
- An upload accepted just before a kill can lose its index entries in the
  upload store in the same way, so an upload that was answered as stored
  may not be pushed.

## What was not done

- No bench node was used; local chain only, as asked.
- wasp on goleveldb (`storage-engine: leveldb`) was not killed. Its write
  path is the same as Bee's (code), and Bee lost nothing.
- A power loss was not simulated.
- The cost of synced writes was not measured on a real disk here; see the
  spec's measurement plan. The upload in the B runs took as long as in A and
  C (3 min 39 s to 3 min 46 s from start to full reserves in every run), but
  that time is mostly waiting for the chain and says nothing about write
  cost.

Generated with help of AI.
