# Spec: index writes on the Pebble index store must survive a killed process

Issue: [#1046](https://github.com/crtahlin/wasp/issues/1046). Type: fix.
Area: storage. Evidence: [measurement.md](measurement.md). Found by
[#1029](https://github.com/crtahlin/wasp/issues/1029) (D4).
Affects upstream: no (Bee has no Pebble index store; see "Upstream
portability").

**Amended 2026-12-28.** The design below ("WAL-write": every commit waits
for its log write) was implemented in PR #1057 and failed its bench gate.
The design that replaces it is in "Design after the bench gate" at the end
of this file; where the two differ, that section wins. The sections in
between are kept as the record of the first design.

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

## Design after the bench gate

Amended 2026-12-28. This section replaces "Design", "Tests, written first",
"Cost" and "Measurement" above where they differ. Evidence:
measurement.md, "Local evaluation after the bench gate" (this branch), and
the bench cost run of the first design in measurement.md on branch
`fix/1046-pebble-wal-write` at `b1bd826ef` (PR #1057).

Terms added here:

- **Synced commit**: a commit made with `pebble.Sync`. With the WAL wrapper
  of the first design it waits until Pebble has written the record to the
  WAL file with a `write` call, and makes no `fsync`. (Above, "synced
  write" meant a write with an `fsync`; in this section it does not.)
- **Unsynced commit**: a commit made with `pebble.NoSync`, as every commit
  is on `main` today. It returns once the record is in Pebble's in-memory
  WAL block.
- **Prefix rule**: Pebble's WAL is one sequential stream, and a synced
  commit returns only after its record and every record before it, synced
  or not, are in the file. So after a kill the store always holds a prefix
  of the commit history: everything up to some point, nothing after it.

### What the gate showed

The first design (every commit synced) failed its bench gate. Measured on
the bench-1 host, 3 runs per build: `batch_commit` p50 while cached chunks
were read rose from 3.3 to 3.7 us (stock) to 307 to 355 us, about 90 times,
and p99 from 0.6 to 0.9 ms to 2.4 to 3.3 ms; the cached-read downloads took
9 % longer on average and the uploads 9 % longer, both above the 105 %
limit in 5 of 9 cases. Fill and upload commits stayed within their limits.
The fill rate, the sample duration and the fill flushes missed only in one
run (run 4), which is not explained.

Why the cached reads (code, plus a hypothesis): every local read of a
cached chunk commits a batch to move the chunk in the cache's access order
(`Cache.Getter`, `pkg/storer/internal/cache/cache.go`), and a download makes
many such reads at once. With every commit synced, each of those commits
waits for Pebble's single WAL writer goroutine. That concurrent commits
queue there is a hypothesis (no profile was taken on the bench). On this
development machine (macOS) the same change made cached-read commits 6 to
9 times slower at p50 (2.0 to 2.2 us against 12.8 to 18.9 us) and up to
3.5 ms at p99 (measured, 6 runs each), which fits the hypothesis but is far
smaller than on the bench host.

### The design

Commits stay synced by default. Three kinds of transaction commit unsynced,
because losing them on a kill is harmless or is already covered by a later
synced commit:

1. **`Cache.Getter`**: the access-order update of a cached chunk on every
   local read (delete the old order entry, put a new one, put the cache
   entry).
2. **`Cache.Putter`**: adding a chunk to the cache. This is not an
   access-order update: it writes the chunk's data to a new slot and adds
   its cache and chunk store entries. Its callers (code) are the netstore
   after a network fetch (`pkg/storer/netstore.go`), retrieval when it
   forwards a chunk for a peer (`pkg/retrieval/retrieval.go`, around line
   823) and GSOC caching (`pkg/api/gsoc.go`, around line 274).
3. **The chunk puts of an upload session** (`DB.Upload`, the session's
   `Put`: the upload store's entries and, for a pinned upload, the pin
   store's). The session's `Done`, which closes the upload and pin
   collections, stays synced. By the prefix rule, `Done` returning means
   every chunk put of the session before it is in the file. The API answers
   an upload only after `Done` (code: `/bytes`, `/bzz`, `/chunks`, `/soc`,
   `/feeds`, the access control endpoints in `pkg/api/accesscontrol.go` and
   the `/tags` handler that closes a session; the chunk stream uses
   `DirectUpload`, which does not write the upload store), so no upload that
   the client was told is stored can be lost to a kill. The scratch build made only the upload store's puts
   unsynced; the pin store's puts of a pinned upload were not measured and
   follow the same reasoning.

Everything else stays synced, as in the first design: reserve puts and
evictions, the stamp index and chunk stamps (written inside those
transactions), pins outside upload sessions, the cache eviction
(`Cache.RemoveOldest`), the cache copy of evicted reserve chunks
(`ShallowCopy`), push reports (`DB.Report`), upload session creation and
deletion, migrations, and direct `Store.Put` and `Store.Delete`. The fork's
own write paths stay synced too: local ingest (`pkg/storer/localingest.go`,
the transactions from line 272 to 426) and held chunks
(`pkg/storer/held.go`, lines 229 and 506).

**A synced commit stays on the upload path.** An upload through the API
uses the upload store by default (`defaultUploadMethod`, `pkg/api/api.go`
around line 1187, used around line 1082). After `Done`, the pusher sends
each chunk and then calls `DB.Report` (`pkg/pusher/pusher.go`, lines 290
and 308), which commits synced (`pkg/storer/uploadstore.go`, line 28) while
it holds `uploadsLock` (line 25). Every chunk put of an upload session takes
the same lock (line 71). `Report` cannot be made unsynced: it deletes the
chunk from the upload store and can release its slot
(`pkg/storer/internal/upload/uploadstore.go`, lines 587 to 592). So an
upload that follows another one can wait behind the earlier upload's synced
`Report` commits, and chunks that fall in the node's own neighbourhood add
synced reserve puts as well. The local cost test had no pusher and no
network, so it did not measure this (measurement.md, "Commit cost per
transaction type"). In the first design's bench run the stock upload means
were 12.92, 15.33 and 15.33 s for the first, second and third upload of a
run, and the implemented build's misses were mostly in the second and
third position (counted from its per-run table: one in the first, two in
the second, three in the third); that this comes from waiting behind the pusher's `Report`
commits is a hypothesis, not checked.

How a transaction chooses (code, and a scratch build that does this,
measured below):

- `transaction.Transaction` gets a second commit method, `CommitNoSync()`.
  It does what `Commit` does, except that it asks the index store's batch
  for an unsynced commit, through an optional interface
  (`interface{ CommitNoSync() error }`) that only the Pebble batch
  implements. A batch without it (goleveldb, the in-memory store) gets
  `Commit`, which for goleveldb already hands the record to the operating
  system. `storage.Batch` itself does not change.
- `pebblestore.Batch.Commit` commits with `pebble.Sync`, the new
  `Batch.CommitNoSync` with `pebble.NoSync`. Both share one body.
- `CommitNoSync` falls back to a synced commit when the transaction has
  released a sharky slot (a chunk's data slot in the shard files) or has
  called `PutSync`. A release takes effect after the commit returns, and a
  slot released by a commit that a kill later loses could already hold
  another chunk's data. Inside a transaction `PutSync` only adds to the
  batch (`pkg/storer/internal/transaction/transaction.go`, line 444), so
  under `CommitNoSync` it would silently become unsynced. None of the three
  kinds above releases a slot or calls `PutSync` today (code: they only
  write new slots or raise a chunk's reference count); the fallback keeps
  that true if one of them changes.
- Every implementation of `Transaction` gets the method:
  `closedTransaction` (`gate.go`, returns `ErrClosed` like its `Commit`),
  `inmemTrx` (`pkg/storer/internal/internal.go`, returns nil like its
  `Commit`), and the two test fakes in the cache and reserve tests.
- `Cache.Getter` and `Cache.Putter` call `CommitNoSync` instead of
  `Commit`. The upload session's `Put` uses a transaction ended with
  `CommitNoSync` instead of `db.storage.Run`.
- Unsynced commits are timed in a histogram of their own,
  `bee_transaction_commit_nosync_duration`, so that the bench gate can read
  their latency. Both kinds of commit still count as `batch_commit` in the
  transaction package's `method_duration` and `method_calls`, exactly as
  on stock Bee. That histogram is one of the metrics a node sends to a
  peer that asks for its status (the status protocol: `StatusMetrics` in
  the storer, `encodeMetrics` in `pkg/status`), and a label value of its
  own would let peers tell a wasp node from a stock one, which the operator
  decided must not happen. The new histogram is collected by `Metrics()`
  and not by `StatusMetrics()`. It is a metric an operator can see, so it
  goes into `docs/DIFFERENCES.md`. (Amended during implementation, after
  review. The first version of this section added a label value
  `batch_commit_nosync` to `method_duration`.)

Considered and not chosen for selecting the write option:

- A marker in the transaction's context, read by the Pebble batch (the
  batch already holds the context). Fewer lines, but invisible in the types:
  a marked context passed further down would silently turn other commits
  unsynced, which is exactly the failure this issue is about.
- Deciding by the key namespaces in the batch. A cache put also writes
  chunk store entries, so the rule would need exceptions, and nothing at the
  call site would show it.

The WAL wrapper stays as amended on the PR branch: WAL syncs are no-ops,
except that closing a WAL file syncs it (Pebble relies on that after a power
loss) and `PutSync` gets a real sync through the counter in the wrapper.
`Store.Put` and `Store.Delete` stay synced.

### Ordering: what an unsynced commit can and cannot do to a synced one

Confirmed by the code of Pebble v1.1.5 (`commit.go`,
`record/log_writer.go`) and supported by the measurements below; the
measurements alone could not prove it:

- **A later synced commit writes out every earlier unsynced one.** Each
  commit appends its record to the WAL under the commit pipeline's lock, in
  sequence-number order (`commitPipeline.prepare`). The WAL writer, when
  woken for a sync, writes everything appended so far, and its comment
  states the guarantee: "when a sync is requested, any previously queued
  flush work will be synced" (`flushLoop`). So a synced commit cannot leave
  an earlier record, synced or not, in the buffer. Measured: in the scratch
  build, reserve puts interleaved with unsynced cached reads lost no reserve
  entry in 3 of 3 kills, and an upload's chunk puts survived because its
  `Done` was synced, and were all lost (20 of 20, 3 of 3 runs) when `Done`
  was made unsynced as a mutation.
- **An unsynced commit after a synced one does not delay it.** The
  unsynced commit adds no sync waiter. It takes the commit pipeline's lock
  for its append, and if its record is appended before the WAL writer reads
  the buffer, that write carries a few hundred more bytes. Publishing (making
  a batch visible to reads) does not wait for a WAL write: a synced batch
  marks itself applied before it waits for its sync, so later batches are
  published without waiting for it (`commitPipeline.publish`). Measured on
  macOS (the mixed phase in measurement.md, 3 runs each): with 64 readers
  reading cached chunks during a reserve fill, the synced fill commits took
  14.9 to 16.5 us at p50 and 62 to 70 us at p99, against 5.0 to 5.4 us and
  14 to 19 us for the same commits with no readers, and against 17.3 to
  17.8 us and 471 to 559 us when the readers' commits were synced too (the
  first design). How much of the rise from 5 us comes from the unsynced
  appends and how much from the readers competing for CPU and locks was not
  separated; that a reader's unsynced commit never waits for a fill commit's
  WAL write is from the code.
- **What a kill can lose**: only unsynced commits made after the last
  synced commit, usually at most one 32 KiB WAL block. Full blocks that are
  queued for the WAL writer but not yet written are lost with it
  (`record/log_writer.go`, lines 573 to 588), so a burst of unsynced
  commits after the last synced one can lose more than one block. By the prefix rule the store
  after the restart is a state the node really had: every batch is applied
  whole or not at all (measurement.md, point 2 of the results), so no
  cache entry is separated from its order entry and no chunk store entry
  from its cache entry.

### What it protects, and what it does not

Protected against a kill (no loss once the commit has returned):

- the reserve: puts, evictions, the batch-radius and chunk-bin entries, bin
  counters, chunk stamps and the stamp index, so the reserve sample after a
  restart is the one the node had (the sample reads reserve entries only:
  `reserve.ChunkBinItem` in `pkg/storer/sample.go`);
- uploads, from the moment the session's `Done` returns; pins;
- push reports, the cache eviction and everything else not listed below.

Measured for the reserve with a scratch build of this design (selective
mode, upload puts still synced) on the local chain, condition D, 3 runs:
the scratch node lost no reserve entry (2786 before and after, at 60 s and
240 s), while the stock node killed in the same second lost 23, 22 and 25.

Not protected against a kill:

- **The cache access order.** A lost access-order update leaves the chunk
  with the access time of its previous read. The order only decides which
  cached chunk is evicted first when the cache is full, so the chunk may be
  evicted a little earlier than it would have been. No chunk data, reserve
  entry or sample input depends on it, and every update is one whole batch,
  so the cache index stays consistent. This is harmless.
- **A chunk added to the cache just before the kill.** Its index entries are
  lost, its data slot is marked free by the recovery at the next start
  (code: the recovery rebuilds the free slots from the retrieval entries),
  and the node fetches the chunk from the network again when it is next
  asked for it. The cache is a best-effort store for bandwidth income, not
  part of the reserve. Harmless for the stake; it can cost one extra fetch
  per lost chunk.
- **The chunk puts of an upload whose `Done` has not returned.** The client
  has had no answer and must send the upload again, as it would if the node
  had been killed while receiving it.
- **Anything on a power loss.** Unchanged from the first design: WAL-write
  protects against a killed process, as goleveldb and Bee do, not against a
  power loss.

### Alternatives measured locally

Both measured on macOS with scratch builds (measurement.md), 3 runs per
condition at least.

- **Every commit unsynced, plus a timer that writes the WAL buffer out
  every 100 ms when there were writes** (`DB.LogData(nil, pebble.Sync)`
  with the WAL wrapper, so no `fsync`). Costs the same as today on every
  path measured (commit p50 within 0.1 us of stock in every phase) and at
  most ten extra `write` calls a second. But it keeps a loss window for
  every kind of write, reserve puts included: killed right after its last
  put, the scratch build lost 18 of 200 reserve entries in 3 of 3 runs,
  exactly as stock does; killed 250 ms later it lost none (3 of 3). Any lost
  reserve entry can change the sample, so this lowers the risk without
  removing it. Not chosen.
- **The same selection without the upload change** (uploads synced per
  chunk). Upload put commits measured 4.1 to 5.0 us p50 against 1.4 to 1.7
  us stock, and the upload phase took 14 to 15 % longer (means, 18 sessions
  each). The upload duration limit is one the first design already missed
  at +9 % on the bench, so this was not chosen either. With the upload
  change, the chunk puts took the same time as stock (100 % of the stock
  mean) in a test without a pusher or network; the synced `Report` commits
  of a real upload (see "The design") were not part of it.

Not measured, considered:

- **The cache access order kept in memory and written in batches or at
  close.** Takes the commit off the read path entirely, which would make
  cached reads cheaper than today, but changes how the cache behaves across
  restarts and costs memory per cached chunk. With the cache commits
  unsynced, the read path already costs what it costs on `main`, so this is
  not needed for #1046. It could be its own issue as a cache read
  optimization.
- **`WALMinSyncInterval`** (a Pebble option that delays syncs so that more
  commits share one): adds waiting to every synced commit instead of
  removing it. Not useful here.

### Tests, written first

Added before the change; each must fail on `main` (or with the mutation
named) and pass with the change.

1. `pkg/storage/pebblestore`, kept from PR #1057: a returned `Put`, batch
   `Commit` and `Delete` are in the file (`TestReturnedWriteIsInTheFile`),
   the `PutSync`, power-loss and WAL wrapper tests.
2. `pkg/storage/pebblestore`, new: **an unsynced commit is not waited for,
   a later synced one writes it out.** In a fresh store: `CommitNoSync` of a
   small batch, copy the open store's directory, open the copy: the batch
   is not there (so `CommitNoSync` really is unsynced). Then a `Commit` of a
   second batch, copy again: both are there (the prefix rule). Each step
   writes well under 32 KiB. The "not there" half assumes that nothing
   writes the WAL buffer out in between. Pebble's WAL writer goroutine
   writes out every appended byte whenever it is awake
   (`record/log_writer.go`, lines 420 to 426 and 458), so no other writer
   may use the store during the test, and the test is run with `-count=50`
   to check that it does not fail at random.
3. `pkg/storer/internal/transaction`, new: `CommitNoSync` calls the
   batch's `CommitNoSync` when no slot was released and `PutSync` was not
   called, calls `Commit` when a slot was released, calls `Commit` when
   `PutSync` was called, and calls `Commit` for a batch without the method;
   `Commit` never calls `CommitNoSync`. With a recording fake batch store.
   Optionally, a test that lists the callers of `CommitNoSync` in the
   repository and fails on one not in the list, so that a new unsynced path
   needs a deliberate change to the test.
4. `pkg/storer`, kept: `TestReserveSurvivesSIGKILL`.
5. `pkg/storer`, new, Unix only, child process and SIGKILL as in 4:
   - **mixed**: 100 cache puts, then 200 rounds of one reserve put and one
     cached read, then a tail of 10 cached reads and 5 cache puts after the
     last synced commit. After the kill: reserve size 200 and every reserve
     chunk readable; the cache size the node counts at start equals the
     number of cache chunks that can be read (the cache index is
     consistent). The test must not require the tail to survive, and says
     so. Measured with the scratch version: stock lost 15 or 16 reserve
     entries in 3 of 3 runs, the design lost none in 3 of 3.
   - **upload**: one upload session of 20 chunks and `Done`, nothing after
     it. After the kill every chunk is readable and the 20 are pending
     upload. Measured with the scratch version: stock lost all 20 in 3 of 3
     runs, the design none in 3 of 3. No pusher runs in this test, so it
     checks the durability of the session, not the cost of a real upload.
6. `pkg/storer`, new: **cache commits do not wait for the log.** A disk
   storer, a few cache puts, then a cached read of a chunk added before
   the last cache put, and nothing synced after them; copy the open data
   directory and open the copy: the last cache put and the access-order
   update of that last read are not there. The read must come after the
   last cache put: otherwise a synced `Cache.Getter` commit would write
   nothing that the test looks at, and reverting `Cache.Getter` to `Commit`
   would not be caught. As in test 2, no other writer may run (the reserve
   worker and the cache eviction are not started, or are idle), and the
   test is run with `-count=50`. This guards the cost, not the safety: it
   fails when a cache commit is made synced again. Not written in the scratch build; the
   scratch kill test of 5 shows the same effect, since it has such a tail:
   with every commit synced the 5 tail cache puts survived the kill (5 of
   5, 3 of 3 runs), with the design none did (0 of 5, 3 of 3).

### Mutation plan

Each mutation applied by a script that checks the file changed before the
tests run and restores it after, as on PR #1057:

| Mutation | Must be caught by |
|---|---|
| `pebblestore.Batch.Commit` with `pebble.NoSync` | test 1 (batch subtest), tests 4 and 5 |
| `pebblestore.Batch.CommitNoSync` with `pebble.Sync` | test 2 (first copy), test 6 |
| `transaction.CommitNoSync` calls `Commit` | test 3, test 6 |
| `transaction.Commit` calls the batch's `CommitNoSync` | test 3, tests 4 and 5 |
| slot-release fallback removed | test 3 |
| `PutSync` fallback removed | test 3 |
| `Cache.Getter` back to `Commit` | test 6 (the read after the last cache put) |
| `Cache.Putter` back to `Commit` | test 6 (the last cache put) |
| upload session `Put` back to a synced commit | a test 6 subtest with an upload session and no `Done` |
| upload session `Done` unsynced | test 5, upload (measured on the scratch build: 20 of 20 lost in 3 of 3 runs) |
| reserve put (`reserve.put`'s transaction) unsynced | tests 4 and 5 |
| WAL wrapper mutations of PR #1057 | as recorded there |

### Bench gate, to run again

Spec measurement 1 (local chain, conditions A, C and D with the implemented
build) and measurement 2 (the bench cost run) are repeated with the
implemented build, with the same plan, the same phases and the same pass
limits as in "Measurement" above. Two changes to how it is read:

- Read the commit limits (p50 at most +0.1 ms, p99 at most +1 ms over
  the stock mean) from `batch_commit` as before. It counts every commit of
  the phase, synced and unsynced, as on a stock build. Report the
  unsynced commits on their own from
  `bee_transaction_commit_nosync_duration`; the synced ones are the
  difference of the two histograms' buckets.
- Record the `Report` commits per phase (`DB.Report` calls and their
  `batch_commit` share; with a stock build the count of `Report` calls from
  the pusher's metrics), and the reserve puts during the upload phase, so
  that an upload-limit failure can be read.
- The limits that failed last time, and that this design is meant to pass,
  are the cached-read ones (commit p50 and p99, cached-read download
  durations) and the upload durations.
- **How the limits are read, decided now.** Every limit is checked as in
  "Measurement" above: against the stock mean, and for the fill rate also
  against the lowest stock run; each implemented run must meet each limit
  (the limits apply per run, not to the implemented mean). Three runs of
  each build are made. If exactly one implemented run misses a limit that
  the other two meet, as run 4 did last time, a fourth run of each build is
  made. The result is then read over all four runs of each build: the stock
  mean and lowest run are taken over four, and three of the four
  implemented runs must meet each limit. Both readings, over three and over
  four runs, are reported. A miss by two or more of the first three runs is
  a negative result without a fourth run.
- **Measurement 3** (the busy-node run with a full reserve) is kept, under
  the same condition as before (the operator agrees to run the build on
  mainnet-canary). It is the only run with reserve eviction under load, and
  eviction commits stay synced. It is not part of the pass or fail reading
  above; its result is reported next to it.

A negative result is again any limit missed, read as above. Planned
readings of a failure:

- **Cached-read limits.** With the cache commits unsynced, reasoning (not
  measured) says the sync of the cache commits is no longer the cause, but
  the synced fill and reserve commits running at the same time can still
  slow the reads (the mixed phase in measurement.md shows them slower with
  readers present). The next step is a goroutine and mutex profile of that
  phase, not another design.
- **Upload limits.** If the upload durations miss while the upload chunk
  puts' unsynced commits match stock, compare the `Report` commits and the
  reserve puts in the upload phase between the builds. If the synced
  `Report` commits under `uploadsLock` account for the difference, the
  upload limit cannot be met by this design without changing how `Report`
  and the session puts share that lock, and the result goes back to the
  operator with that finding, rather than to a further change of the write
  options.

What was measured locally, not on a server: the costs above are from one
macOS machine, whose `write` call goes to the operating system's file cache.
That the bench host will show cached-read and upload costs equal to stock
is a hypothesis until the gate is run; for uploads it is a weaker one,
because the local test did not include the pusher's synced `Report`
commits.

Generated with help of AI.
