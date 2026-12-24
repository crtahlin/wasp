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
  before applying it, and replays at the next start. Pebble writes it in
  blocks of 32 KiB.
- **Handed to the operating system**: the engine has written the record to
  the WAL file with a `write` call. The record then survives the death of
  the process, because the operating system still writes its file cache out,
  but not a power loss.
- **Synced write**: a write that returns only after the engine has also
  asked the operating system to put the record on the disk (`fsync`). It
  survives a power loss.
- **Kill**: the process ends without running its shutdown code: SIGKILL, the
  out-of-memory killer, a panic in a goroutine that is not recovered. The
  operating system keeps running.

## Problem

Measured on the local chain (measurement.md: 12 runs, 9 kills of a stock
node): every SIGKILL of a stock wasp node lost 22 to 25 reserve entries
(9 of 9), every SIGTERM lost none (6 of 6). All index entries of each lost
chunk are gone, while its data stays in the shard files; the startup
recovery does not notice; the node does not fetch the chunks again; its bin
counters roll back, so peers skip the next chunks it stores under the reused
bin IDs; and its reserve sample can then differ from its neighbours'. In
#1029 M8b this froze the healthy neighbour.

Cause (code, Pebble v1.1.5 `record/log_writer.go`, confirmed by the
measurements): `pkg/storage/pebblestore` commits every batch, put and delete
with `pebble.NoSync`. Pebble then keeps the record in the current 32 KiB WAL
block in the process's memory, and writes that block to the file only when
a block fills or when some write asks for a sync. Nothing in wasp asks for
a sync on the index store, so up to one block of accepted writes (about 36
reserve puts) lives only in memory, for as long as the node is idle (90 s
and more, measured), and a kill loses it. goleveldb hands every write to the
operating system before returning, so a goleveldb store, wasp's or Bee's,
loses nothing on a kill (code; Bee v2.8.5 measured, 3 of 3 runs).

Two changed builds lost nothing in 3 of 3 runs each, with a stock node
killed in the same second losing entries: one with synced writes, and one
whose writes are handed to the operating system without an `fsync`
(measurement.md, conditions B and D).

## Hypothesis

If every write to the Pebble index store is handed to the operating system
before it returns, a kill can no longer lose a write that has returned. The
reserve index then stays in step with the shard files across a kill, and a
crash restart no longer changes the node's reserve sample. An `fsync` is
not needed for that (measured: condition D), and costs about a thousand
times more per commit (measured: below).

## Design

`pkg/storage/pebblestore`:

1. `Batch.Commit`, `Store.Put` and `Store.Delete` write with `pebble.Sync`
   instead of `pebble.NoSync`. With `pebble.Sync` the commit waits until
   Pebble's WAL writer has written the record (and everything before it) to
   the file and then asked for a sync.
2. `New` wraps the store's file system (`opts.FS`, `vfs.Default` when unset)
   in a wrapper that makes `Sync`, `SyncData` and `SyncTo` no-ops for WAL
   files (names ending in `.log`) and passes every other call and every
   other file through unchanged. Pebble's own syncs of its table files, its
   MANIFEST and its directories are untouched. The in-memory store (empty
   path) is not wrapped. Closing a WAL file still syncs it: Pebble closes
   the previous WAL when it starts a new one (once per memtable) and
   relies on that file being synced, so that after a power loss only the
   newest WAL can end in a torn record; otherwise the store can refuse to
   open (Pebble v1.1.5 `rotateWAL` in `db.go`, and the strict WAL tail
   check in `open.go`). That is one `fsync` per WAL file, as before.
   (Amended during implementation, after review.)
3. `Store.PutSync` keeps its meaning, a write that survives a power loss.
   It must still `fsync` the WAL. The wrapper keeps a count of `PutSync`
   calls in progress, and while it is above zero the WAL file's syncs reach
   the disk, so the sync that Pebble's WAL writer makes for that write is a
   real one, made by the only goroutine that touches the file. (The first
   implementation kept a handle to the current WAL file and synced it from
   `PutSync`; review found that this panics in Pebble's disk-health
   checker under concurrent writes and can sync a file Pebble has closed.)
   No index store caller uses `PutSync` today (code: its callers are on the
   state store, which is goleveldb), so this is about not breaking the
   interface, not about a current path.

So each commit costs one `write` call, shared by concurrent commits, and
no `fsync`. This is the protection goleveldb gives, and so what Bee gives:
safe against a kill, not against a power loss.

Nothing else changes. Every storer transaction ends in one `Batch.Commit`
(`pkg/storer/internal/transaction`), so this covers reserve puts,
evictions, the upload store, the cache and pins alike.

Not changed, and why:

- **The goleveldb store** (`pkg/storage/leveldbstore`) stays as it is. It
  survives a kill already. Its exposure to a power loss is shared with Bee
  and out of scope here.
- **The shard files** are not synced. After a power loss an index entry can
  point at a slot whose data never reached the disk; the startup recovery
  reads every slot and removes such entries (code: `validateAndAddLocations`,
  `pkg/storer/recover.go`). That loses the chunk but leaves the index
  consistent. Power loss is not claimed fixed by this spec, for either
  engine.

### Alternatives considered

Measured costs are from measurement.md, "Write cost of each option"
(development machine, macOS SSD, so absolute `fsync` times are a worst
case; the ratios are what matters).

| Option | Kill: entries lost (measured, 3 runs) | Power loss | Commit cost, 1 writer | Commit cost, 8 writers |
|---|---|---|---|---|
| today (`NoSync`) | 22 to 25 | can lose | 1.3 to 2.5 us p50 | 4.5 to 5.8 us p50 |
| **WAL-write (this design)** | 0 | can lose, as goleveldb and Bee | 4.9 to 5.9 us p50 | 18.5 to 20.5 us p50 |
| full `fsync` per commit | 0 | survives (index only) | 3.0 ms p50, 302 to 329 commits/s | 6.0 to 7.9 ms p50 |
| `fsync` on a timer (every 100 ms when there were writes) | not measured; up to 100 ms of writes by design | up to 100 ms of writes | as today | as today |

- **Full `fsync` per commit.** Also gives zero loss on a kill, and the index
  survives a power loss. But it puts an `fsync` on paths that do not need
  durability and on paths that cannot share one:
  - `reserve.put` holds a lock on the chunk's postage batch and on its bin
    across the whole transaction, commit included (code: `reserve.go`,
    `put`), so puts of one batch commit one at a time and Pebble cannot
    group their syncs. A reserve filled mostly from a few large batches is
    capped near one put per `fsync` (about 330 a second on the development
    machine).
  - Every local read of a cached chunk commits a batch, under a lock on the
    chunk's address, to move it in the cache's access order (code:
    `Cache.Getter`, `pkg/storer/internal/cache/cache.go`). That is the path
    of downloads (`netstore.go`, `db.Lookup()`) and of chunks served to
    peers (`pkg/retrieval/retrieval.go`, `s.storer.Lookup().Get`). Each such
    read would wait for an `fsync`. So does the cache put after a network
    fetch (`netstore.go`). The cache's access order does not need to survive
    a crash at all.
  Rejected for now, because WAL-write gives the same result for a kill at
  about a thousandth of the cost. Power-loss durability for the index is a
  separate question (it would also need the shard files synced) and would
  get its own issue.
- **Full `fsync` only for some transactions** (reserve, upload store) and
  none for the cache. Avoids the read-path cost, but not the per-batch lock
  cap, and needs a way to mark transactions. WAL-write makes it unnecessary,
  since its per-commit cost is small enough for every path.
- **`fsync` on a timer.** At most 10 `fsync` calls a second and no latency
  on commits, but a kill still loses the writes since the last tick, and any
  lost reserve chunk can change the sample. It lowers the risk without
  removing it. A timer that only wakes Pebble's WAL writer (without an
  `fsync`) has the same window. Kept only as a fallback if the measurement
  below shows WAL-write costs more on a server than here.
- **goleveldb again as the engine for new data directories.** Survives a
  kill by design, but every existing Pebble directory stays Pebble, so it
  does not help the nodes already running. The Pebble choice was made for
  reserve sample speed (`docs/experiments/storage-engine-eval/`).
- **Re-fetch after a dirty start** (reset pull-sync intervals when the
  sharky dirty marker is found). Repairs the reserve after the fact, but the
  node's sample is wrong until the re-fetch completes, and a full re-fetch
  of a large reserve takes hours and loads the neighbours. Worth its own
  issue as a repair for nodes that already lost entries.

## Tests, written first

Both tests are added before the change and must fail on current `main`, then
pass with it. Each is mutation-checked: reverting any one of the three
`pebble.Sync` back to `pebble.NoSync` must make at least one test fail, and
the mutation must be confirmed applied before the tests run. A third
mutation, removing the WAL wrapper, must leave the kill tests passing and
make the cost check in the measurement show `fsync` times again; that shows
the wrapper is what removes the `fsync` and not something else.

1. **`pkg/storage/pebblestore`: a returned write is in the file.** One
   subtest per write kind (`Put`, `Commit` of a batch of several puts,
   `Delete` of an item written before), each in its own fresh temporary
   directory with its own store. After the write returns, and with the
   store still open and never closed (as after a kill), copy the store's
   directory to a second fresh directory, open the copy read-only and check
   the write is there (or the deleted item gone). On `main` each subtest
   fails, as long as the writes do not fill a WAL block; the test writes
   well under 32 KiB.
2. **`pkg/storage/pebblestore`: `PutSync` survives a reset to the synced
   state.** A store on a fresh `vfs.NewStrictMem()` (Pebble's in-memory file
   system that can drop everything not synced), wrapped as in the design.
   `PutSync`, then `SetIgnoreSyncs(true)` (so the abandoned store cannot
   sync later), `ResetToSyncedState()`, open a new store on the same file
   system: the item must be there. A plain `Put` before the reset is not
   required to survive it, and the test says so in a comment.
3. **`pkg/storer`: a reserve survives SIGKILL.** Unix only (build tag). The
   test re-runs its own test binary as a child process (selected by an
   environment variable) that opens a disk storer with the Pebble engine in a
   temporary directory, puts 200 chunks of one batch into the reserve,
   prints a line and waits. The parent waits for the line, sends SIGKILL,
   waits for the child to end, opens the storer again and checks that
   `ReserveSize()` is 200 and that every chunk can be read. On `main` this
   loses the puts written after the WAL writer last woke. The writer wakes
   when a block fills and then also writes what is already in the next
   block, so a run on `main` loses nothing only if no put follows that last
   wake-up. The test must be run 15 times on `main` and on the branch with a
   compiled test binary and must lose chunks in every run on `main`; if any
   run on `main` loses nothing, the test needs a different chunk count, not
   a retry.

## Protocol impact

None. The change is inside the local index store: no message, protocol ID,
constant in `.github/protocol-freeze.lock`, or contract call changes, and
nothing a peer can observe except that the node's reserve, and so its
sample, stays correct after a crash. `make protocol-freeze` must pass
unchanged.

## Cost

Measured on the development machine (measurement.md): WAL-write adds about
3 to 4 microseconds per commit with one writer (p50 4.9 to 5.9 us against
1.3 to 2.5 us today, p99 13 to 29 us against 2.8 to 5.6 us) and about 14
microseconds with eight (p50 18.5 to 20.5 us against 4.5 to 5.8 us), with
commit rates within the spread of today's (74,071 to 88,193 against 75,925
to 105,201 commits a second). It adds no `fsync`.

On a node that cost lands on every commit:

- **Reserve fill and eviction**: one `write` call per commit; puts of one
  postage batch still commit one at a time (the batch lock), each a few
  microseconds longer.
- **Downloads and retrieval served to peers**: a local read of a cached
  chunk commits a batch, so it also pays the `write` call, under the
  chunk's address lock. Reads of reserve chunks that are not in the cache do
  not commit.
- **Uploads**: each upload-store commit pays the same.
- **Disk**: the WAL bytes were written anyway; the difference is that they
  are written per commit instead of per 32 KiB block, so more, smaller
  `write` calls. No extra flushes to the device.
- **Other nodes**: none directly. A node that fills its reserve more slowly
  serves fewer chunks to its neighbours during that time.

That a server disk shows the same small cost is a hypothesis: the `write`
call goes to the operating system's file cache, not to the device, so the
disk type should not matter much, but this was measured on one macOS
machine only. (The claim in the first version of this spec, that a Linux
`fdatasync` on a server SSD commonly takes well under a millisecond, is a
hypothesis too and is not needed by this design.)

## Measurement

1. **Local chain, the fix works.** Repeat conditions A, C and D of
   measurement.md with the implemented build in place of the stock and
   scratch builds: three runs each, SIGKILL against SIGTERM in the same run,
   and in D the implemented build killed in the same second as a stock node.
   Pass: no lost entry in any walk of the implemented build, its reserve size
   and `TotalIterated` equal to its neighbours' after the restart, and the
   stock node in D still losing entries (or the run does not count).
2. **A Pebble node on a bench host, the cost.** bench-1's mainnet node is on
   goleveldb (`docs/experiments/storage-engine-eval/results.md`,
   `docs/experiments/probe-sample-cost/results.md`), so the change does
   nothing there. bench-1's testnet node and bench-2 are Pebble
   (`docs/experiments/prefix-placement/spec.md`), but both are staked and in
   use by other work. So the measurement runs **a separate, unstaked wasp
   instance on the bench-1 host, with its own empty data directory** (a new
   data directory gets Pebble by default since v0.1.4), its own keys, ports
   and configuration, on mainnet, and the same reserve capacity as the bench
   node. Bench rules apply: one bench measurement at a time on the shared
   host, and `com.wasp.rchash` paused during it. Stock and
   implemented builds alternate, three runs each, every run from an empty
   data directory. Each run:
   - **Fill**: one hour of reserve fill from empty under pull sync.
     Recorded: chunks stored per second, normalised per chunk.
   - **Uploads**: three uploads of 200 MB of random data through
     `POST /bytes` with a batch bought for the run. Recorded: duration of
     each upload.
   - **Cached reads**: download a 200 MB file that this node does not hold
     (so its chunks come from the network and go into the cache), then
     download it again three times. Recorded: duration of the second to
     fourth downloads, which read every chunk from the cache and so commit
     once per chunk.
   - **Commits**: p50 and p99 of the transaction package's
     `method_duration` histogram for the `batch_commit` label over each
     phase, and the disk's write calls, write bytes and flushes per second.
   - **Sample**: reserve sample duration (`/rchash` with fixed anchors) at
     the end of the run.

   Pass, implemented build against the stock runs (each limit checked per
   phase):
   - `batch_commit` p50 no more than 0.1 ms above the stock mean, and p99
     no more than 1 ms above the stock mean;
   - fill rate at least 95 % of the stock mean and not below the lowest
     stock run;
   - upload durations and cached-read download durations at most 105 % of
     the stock mean;
   - sample duration within the spread of the stock runs;
   - no extra device flushes per second beyond the stock spread.

   A negative result is any limit missed. Then the change is not
   implemented as designed; the timer alternative is measured the same way
   instead, with the window it leaves stated.
3. **A busy node.** One mainnet-canary run, stock and implemented, measured
   as in 2 but with a full reserve, for eviction and steady-state writes,
   if the operator agrees to run the implemented build there.

## Rollout and rollback

Rollout is an upgrade of the binary; there is no on-disk change, so the
store format and the data directory stay as they are. Rollback is the
previous binary, which brings back the loss on a kill and nothing else. A
node restarted after a kill on an old binary keeps whatever it lost; this
spec does not repair entries already lost. (`--resync` is not a remedy: it
re-reads postage contract data, not chunks. Whether any existing operation
makes a node fetch such chunks again was not checked.)

## Operator guidance until the fix ships

These hold today for every wasp node on Pebble (any data directory created
by v0.1.4 or later):

- **Avoid SIGKILL.** Stop the node with SIGTERM and let it finish. A kill,
  for any reason, can lose up to about 36 reserve entries, and each kill can
  lose more.
- **Do not shorten the stop timeout.** The packaged unit sets
  `TimeoutStopSec=300` (`packaging/bee.service`) and the compose file
  `stop_grace_period: 5m` (`packaging/docker/docker-compose.yml`), because
  a stop can wait for a storage-lottery reveal (about 180 s at 5 s blocks,
  plus the reveal's receipt and up to 15 s of API shutdown). Even these can
  end in SIGKILL: start-up steps that do not stop on cancellation (the
  reserve and cache counts, migrations; `docs/experiments/clean-stop/spec.md`)
  and the stop hang of #757 can run longer. A stop that hits the timeout is
  a kill.
- **Out-of-memory kills repeat.** With `Restart=always`, a node that the
  out-of-memory killer ends is started again and can be killed again; each
  time can lose entries. Give the node enough memory, or find what fills
  it, before relying on automatic restarts.
- **Know the sign.** The log line `localstore sharky .DIRTY file exists:
  starting recovery due to previous dirty exit` at start means the previous
  run did not stop cleanly, so the node may have lost index entries. The
  recovery that follows does not detect or repair them.
- **Nothing repairs lost entries yet.** A node that has lost entries keeps
  a short reserve until those chunks leave it. Its samples can differ from
  its neighbours' in rounds where a lost chunk would have been sampled.

## Upstream portability

Bee v2.8.5 has no Pebble index store (checked: no `pkg/storage/pebblestore`
at `upstream/v2.8.5`, no Pebble in its `go.mod`), and its goleveldb store
survives a kill (code and measured), so there is nothing for Bee to adopt
today. If Bee ever moves to Pebble with unsynced writes it gets this defect,
and the same change and tests apply unchanged.

## Configuration

No setting is proposed before the measurement. AGENTS.md rule 8: measure
first, expose second. WAL-write has no tuning constant; the open question
is whether some operators want more (a full `fsync` for power-loss
durability) or, on some disk, less. If measurement 2 or later bench runs
show that the choice matters on some hardware, a setting choosing between
the options gets its own issue, gated on that measurement, with what each
choice costs: a weaker one lets a crash change the reserve sample, which
can freeze other operators' stake, and a stronger one costs an `fsync` per
commit on the paths listed under "Alternatives considered".

`storage-engine: leveldb` is not an answer for running nodes: it applies
only to a new data directory, and an existing Pebble directory stays Pebble.

Generated with help of AI.
