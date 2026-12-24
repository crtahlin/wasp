# Spec: index writes on the Pebble index store must survive a killed process

Issue: [#1046](https://github.com/crtahlin/wasp/issues/1046). Type: fix.
Area: storage. Evidence: [measurement.md](measurement.md). Found by
[#1029](https://github.com/crtahlin/wasp/issues/1029) (D4).
Affects upstream: no (Bee has no Pebble index store; see "Upstream
portability").

## Terms

- **Index store**: the key-value database in `localstore/indexstore`. Its
  engine is Pebble for a data directory created by wasp v0.1.4 or later,
  goleveldb otherwise.
- **WAL** (write-ahead log): the file the engine appends every write to
  before applying it, and replays at the next start.
- **Synced write**: a write that returns only after the engine has asked the
  operating system to put its WAL record on the disk (`fsync`). An unsynced
  write returns as soon as the engine has accepted it.
- **Kill**: the process ends without running its shutdown code: SIGKILL, the
  out-of-memory killer, a panic in a goroutine that is not recovered. The
  operating system and its file cache keep running. A **power loss** also
  loses the file cache.

## Problem

Measured on the local chain (measurement.md, 12 runs): every SIGKILL of a
stock wasp node lost 22 to 25 reserve entries (6 of 6 runs), every SIGTERM
lost none (6 of 6). All index entries of each lost chunk are gone, while its
data stays in the shard files; the startup recovery does not notice; the
node does not fetch the chunks again; and its reserve sample can then differ
from its neighbours'. In #1029 M8b this froze the healthy neighbour.

Cause (code, Pebble v1.1.5 `record/log_writer.go`, confirmed by the
measurements): `pkg/storage/pebblestore` commits every batch, put and delete
with `pebble.NoSync`. Pebble then keeps the record in the current 32 KiB WAL
block in the process's memory, and writes that block to the file only when
the block fills or when some write asks for a sync. Nothing in wasp asks for
a sync on the index store, so up to one block of accepted writes (about 36
reserve puts) lives only in memory, for as long as the node is idle (90 s and
more, measured), and a kill loses it. goleveldb hands every write to the
operating system before returning, so a goleveldb store, wasp's or Bee's,
loses nothing on a kill (code; Bee v2.8.5 measured, 3 of 3 runs).

The same build with the three writes synced lost nothing in 3 of 3 runs.

## Hypothesis

If every write to the Pebble index store is synced, a kill can no longer
lose a write that has returned, because the record is on disk before the
caller sees success. The reserve index then stays in step with the shard
files across a kill, and a crash restart no longer changes the node's
reserve sample.

## Design

`pkg/storage/pebblestore`:

1. `Batch.Commit` commits with `pebble.Sync` instead of `pebble.NoSync`.
2. `Store.Put` and `Store.Delete` write with `pebble.Sync`. (`PutSync`
   already does.)

Nothing else changes. Every storer transaction ends in one `Batch.Commit`
(`pkg/storer/internal/transaction`), so this covers reserve puts,
evictions, the upload store, the cache and pins alike.

Pebble groups concurrent synced commits: commits that arrive while one
`fsync` runs wait for the next one and share it (code: the commit pipeline
and `syncQ` in `record/log_writer.go`). The cost therefore falls with
concurrency, as the numbers under "Cost" show.

Not changed, and why:

- **The goleveldb store** (`pkg/storage/leveldbstore`) stays unsynced, as
  in Bee. It survives a kill already. Its exposure to a power loss is shared
  with Bee and out of scope here.
- **The shard files** are not synced. After a power loss an index entry can
  point at a slot whose data never reached the disk; the startup recovery
  reads every slot and removes such entries (code: `validateAndAddLocations`,
  `pkg/storer/recover.go`). That loses the chunk but leaves the index
  consistent. Power loss is not claimed fixed by this spec.
- **No setting.** See "Configuration".

### Alternatives considered

- **Sync on a timer** (a goroutine that asks for one sync every 100 ms when
  there were writes). Costs at most 10 syncs a second and adds no latency to
  commits, but a kill still loses up to 100 ms of writes. Any lost reserve
  chunk can change the sample, so this lowers the risk without removing it.
  Kept as the fallback if the measurement below shows the per-commit cost is
  too high.
- **Sync only reserve transactions.** The upload store has the same problem:
  an upload that was answered as stored can lose its entries before it is
  pushed (inference). Picking transactions by kind is more code for less
  safety.
- **goleveldb again as the engine for new data directories.** Survives a
  kill by design, but every existing Pebble directory stays Pebble, so it
  does not help the nodes already running. The Pebble choice was made for
  reserve sample speed (`docs/experiments/storage-engine-eval/`).
- **Re-fetch after a dirty start** (reset pull-sync intervals when the
  sharky dirty marker is found). Repairs the reserve after the fact, but the
  node's sample is wrong until the re-fetch completes, and a full re-fetch
  of a large reserve takes hours and loads the neighbours.

## Tests, written first

Both tests are added before the change and must fail on current `main`, then
pass with it. Each is mutation-checked: reverting any one of the three
`pebble.Sync` back to `pebble.NoSync` must make at least one test fail, and
the mutation must be confirmed applied before the tests run.

1. **`pkg/storage/pebblestore`: committed writes survive a reset to the
   synced state.** Open a store on `vfs.NewStrictMem()` (Pebble's in-memory
   file system that can drop everything not synced). Do a `Put`, a batch of
   several puts and a `Commit`, and a `Delete` of an item written and synced
   earlier. Then `SetIgnoreSyncs(true)` (so the abandoned store cannot sync
   later), `ResetToSyncedState()`, and open a new store on the same file
   system. Every put must be there and the deleted item gone. One subtest per
   write kind, so the failure names the path. On `main` all three fail.
   Note that a strict reset drops more than a kill does (it also drops what
   reached the operating system), so this test checks "a returned write is
   synced", which is the property of the fix.
2. **`pkg/storer`: a reserve survives SIGKILL.** Unix only (build tag). The
   test re-runs its own test binary as a child process (selected by an
   environment variable) that opens a disk storer with the Pebble engine in a
   temporary directory, puts 200 chunks of one batch into the reserve,
   prints a line and waits. The parent waits for the line, sends SIGKILL,
   waits for the child to end, opens the storer again and checks that
   `ReserveSize()` is 200 and that every chunk can be read. On `main` this
   loses up to about 36 chunks; the test must be run 15 times on `main` and
   on the branch with a compiled test binary, and must lose a chunk in every
   run on `main`. It loses nothing only if the last put happens to fill a
   WAL block exactly; if any run on `main` loses nothing, the test needs a
   different chunk count, not a retry.

## Protocol impact

None. The change is inside the local index store: no message, protocol ID,
constant in `.github/protocol-freeze.lock`, or contract call changes, and
nothing a peer can observe except that the node's reserve, and so its
sample, stays correct after a crash. `make protocol-freeze` must pass
unchanged.

## Cost

Each commit waits for one `fsync` (shared with concurrent commits). Measured
on 2026-12-24 with a scratch benchmark: 2000 to 4000 batches shaped like a
reserve put (six entries, 842 bytes of keys and values) on a fresh Pebble
store, three runs each, on the development machine (macOS, internal SSD,
where Go's `fsync` is the full-flush call, which is slow):

| Writers | Unsynced, commits/s | Synced, commits/s | Synced, p50 / p99 per commit |
|---|---|---|---|
| 1 | 75,925 to 105,116 | 326 to 329 | 3.0 ms / 4.0 ms |
| 8 | 77,911 to 81,488 | 1,244 to 1,285 | 6.0 ms / 8.1 to 10.0 ms |

This is the worst case this spec knows of, not a server figure: Linux
`fdatasync` on a server SSD is commonly well under a millisecond, and on a
network or throttled cloud disk it can be several milliseconds. What it
means for a node is the open question the measurement must answer:

- **Writes** (reserve fill during pull sync, uploads, evictions): each
  commit now waits for the disk. If commits are mostly concurrent, Pebble's
  grouping keeps the rate up; if a path commits one chunk at a time on one
  goroutine, its rate is capped at one commit per `fsync`.
- **Reads** (reserve sample, retrieval): unchanged; nothing on the read path
  is synced.
- **Disk**: one extra device flush per group of commits. On a throttled
  disk (burst credits) the flushes count against the same budget as other
  writes.
- **Other nodes**: none directly. A node that fills its reserve more slowly
  serves fewer chunks to its neighbours during that time.

## Measurement

1. **Local chain, the fix works.** Repeat conditions A and C of
   measurement.md with the fixed build: three runs each, SIGKILL against
   SIGTERM in the same run. Pass: no lost entry in any walk, every killed
   node's reserve size and `TotalIterated` equal to its neighbours' after the
   restart. Negative result: any lost entry.
2. **bench-1, the cost.** Stock build against fixed build, three runs each,
   one bench at a time (never together with bench-2), with the reserve
   filling from empty under pull sync, so the write path is the one that
   matters. Recorded per run: chunks stored per second over the first hour,
   normalised per chunk; p50 and p99 of the transaction package's
   `method_duration` for `batch_commit`; device flushes and write time per
   second from the disk statistics; and the reserve sample duration once
   the reserve is full. Pass: the fill rate of the fixed build is within the
   spread of the stock runs or no more than 10 % lower, and the sample
   duration is unchanged. If the fill rate falls further, this spec is not
   implemented as written: the timer-based sync of "Alternatives considered"
   is measured the same way instead, with the risk it leaves stated.
3. **A busy node.** One mainnet-canary run, stock and fixed, measured as in
   2 but with a full reserve, for the eviction and steady-state write rate.

## Rollout and rollback

Rollout is an upgrade of the binary; there is no setting and no on-disk
change, so the store format and the data directory stay as they are.
Rollback is the previous binary, which brings back the loss on a kill and
nothing else. A node restarted after a kill on an old binary keeps whatever
it lost; this spec does not repair entries already lost. (`--resync` is not
a remedy: it re-reads postage contract data, not chunks. Whether any
existing operation makes a node fetch such chunks again was not checked.)

## Upstream portability

Bee v2.8.5 has no Pebble index store (checked: no `pkg/storage/pebblestore`
at `upstream/v2.8.5`, no Pebble in its `go.mod`), and its goleveldb store
survives a kill (code and measured), so there is nothing for Bee to adopt
today. If Bee ever moves to Pebble with unsynced writes it gets this defect,
and the same two changes and tests apply unchanged.

## Configuration

No new setting. This is not a tuning constant but a correctness property:
an option to turn synced writes off would be an option to let a crash
change the reserve sample, which can freeze other operators' stake. If
measurement 2 shows a cost that matters on some disks, the answer is the
timer-based alternative, with its own spec and its own measurement, not a
switch back to unsynced writes. `storage-engine: leveldb` remains for an
operator who prefers goleveldb for a new data directory.

Generated with help of AI.
