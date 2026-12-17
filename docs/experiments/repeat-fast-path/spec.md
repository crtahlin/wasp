# Answer a repeat of a chunk already in the reserve without repeating the work

Issue: [#969](https://github.com/crtahlin/wasp/issues/969). Part of the
hardening epic [#966](https://github.com/crtahlin/wasp/issues/966). It builds
on the abuse counters of [#967](https://github.com/crtahlin/wasp/issues/967)
(`storer.DB.ReserveContains` and the repeat counters in the pushsync
handler) and reuses both.

Every claim below is labelled: **code** (read in the source of this branch,
created from `feat/967-abuse-counters` at `ded0384e1`, or in the module
named next to it), **measured** (a number with its source), or **inference**
(reasoned, not measured; each one says how it is checked). Line numbers are
at `ded0384e1`.

## Terms

- **Delivery:** one inbound pushsync stream, carrying one chunk and its
  stamp (`pb.Delivery`).
- **Store path:** the `store` closure of the pushsync `handler`
  (`pkg/pushsync/pushsync.go` 317-368). It runs when the chunk is within the
  committed depth, or when no peer is closer ("want self", 384-391).
- **Chunk in the reserve:** a delivery whose chunk address, batch ID and
  stamp hash are all in this node's reserve, which is what
  `ReserveContains` answers (`pkg/storer/reserve.go` 557-573). Not the
  "held" chunks of #583, which live in a separate index and never in the
  reserve (`pkg/storer/held.go` 25-31, 226-232).
- **Repeat:** a store-path delivery of a chunk already in the reserve.
- **Full path:** what the store path does today: stamp validation, the
  reserve put, the receipt signature, then accounting and the receipt write.
- **Fast path:** the new answer to a repeat, described under Design.

## Problem

**Measured (operator, mainnet, 16 December 2026, during the push flood;
the raw profiles are not in the repository):** on the flooded nodes most CPU
went to secp256k1, for stamp signature recovery and receipt signing, and to
Go garbage collection. About 95 % of the pushes to a flooded node were
chunks the node already held with the same stamp.

**Code:** a repeat costs as much as a new chunk. On the store path, for
every delivery:

1. `ps.validStamp(chunk)` (322) is `postage.ValidStamp(batchStore)`
   (`pkg/node/node.go` 1610, `pkg/postage/stamp.go` 192-212): a batch-store
   lookup, then `Stamp.Valid`, which recovers the batch owner's public key
   from the stamp signature (`RecoverBatchOwner`, an ECDSA recovery),
   checks the bucket and the index, and compares the owner.
2. `ps.store.ReservePutVerified` (341). For a repeat the reserve finds the
   same address, batch and stamp hash and returns at once
   (`pkg/storer/internal/reserve/reserve.go`, `put`, the `r.Has` check),
   but the storer's wrapper still triggers the bin event that wakes
   pull-sync subscribers of that bin, checks the capacity and sets the size
   gauge (`pkg/storer/reserve.go` 591-613).
3. `ps.signer.Sign(address)` (346): a new ECDSA signature for the receipt.

**Measured (development machine, #967 `measurement.md`):** the whole
handler on such a repeat takes 98 to 100 us for a content-addressed chunk
and 115 to 116 us for a single-owner chunk, sequentially.

A peer can therefore make a node do two ECDSA operations per delivery, as
fast as it can send them, with chunks and stamps it can learn from pull
sync. Capping repeats from one peer (#970) bounds one peer; it does not make
the remaining repeats cheaper.

## Hypothesis

When the chunk, its batch and the exact stamp are already in the reserve,
the outcome of steps 1 to 3 is already known:

- the stamp was valid when the chunk was stored, and the parts of that check
  that could change since (the batch still exists, its depth) are cheap to
  check again without a signature recovery;
- the put does nothing;
- the receipt signature depends only on the chunk address and the node's
  key, so a signature made earlier for the same address is the same bytes.

Answering such a repeat from a lookup and a cached signature removes both
ECDSA operations and most allocations from it, and an honest peer cannot
tell the answer from today's, because the receipt bytes are identical.

**Expected effect (inference):** most of the 98 to 116 us per repeat
disappears; what remains is the stream, the protobuf, the chunk-type check
(BMT hash or SOC recovery, which runs before the store path and is not
touched), the `ReserveContains` lookup (about 0.6 us, #967), the batch
lookup, accounting and the receipt write. For a single-owner chunk one ECDSA
recovery remains, in `soc.FromChunkValidate`, so its saving is smaller.
The micro-benchmark below measures it; the bench run measures CPU per 1,000
repeats.

## Design

### The setting

`pushsync-repeat-fast-path`, a boolean, default `false`. Off, the handler
does exactly what it does today (rule 8): no batch lookup, no cache.

### Where the fast path sits

Inside the `store` closure, after `countRepeatHeld` and before
`validStamp`. **Not** earlier in the handler: the decision whether to store
or forward (the committed-depth gate at 378 and the want-self branch at
384) stays exactly as it is. A repeat of a chunk this node would forward is
still forwarded; the fast path only replaces work on the store path.

Everything before the store path also stays: reading the delivery, the stamp
unmarshal, `cac.Valid` or `soc.FromChunkValidate`, the unwrap goroutine for
PSS (`ps.unwrap`) and the GSOC handler (`ps.gsocHandler`), the #967
tracker, pricing and the radius lookup (277-315).

### When the fast path applies

All of these must hold, checked in this order; if any fails, the delivery
takes the full path, unchanged:

1. **The setting is on** and the delivery's stamp hashed (`stampHash` not
   nil).
2. **The chunk is in the reserve:** `ReserveContains(address, batchID,
   stampHash)` returns true with no error. This is the lookup #967 already
   makes on every store-path delivery (`countRepeatHeld`, `repeats.go`
   68-80). `countRepeatHeld` is changed to return its answer, so the fast
   path adds no second lookup.
3. **The batch still exists:** `batchStore.Get(batchID)` succeeds. This is
   the same lookup `ValidStamp` starts with, with no signature recovery.
4. **The bucket and index still fit the batch:** the two checks of
   `Stamp.Valid` that need no recovery (`stamp.go` 220-226), against the
   batch as it is now: the bucket in the stamp index equals the chunk
   address's bucket at the batch's bucket depth, and the index within the
   bucket is below `2^(depth - bucketDepth)`.

Then the node answers with a receipt whose signature comes from the cache
(or is made once and cached), with the current storage radius and the
node's nonce, and runs the same accounting as the full path.

### Why this cannot accept a stamp the full path would refuse

`ValidStamp` refuses a stamp for four reasons (code, `stamp.go` 192-230).
For each, what the fast path relies on:

**Table: the checks of `ValidStamp` on the fast path**

| Check in `ValidStamp` | On the fast path | Why that is enough |
|---|---|---|
| Batch in the batch store (`batchStore.Get`) | Done again (condition 3). | An expired batch is removed from the batch store; a batch not yet known is not there. Either way the full path runs, which refuses or holds the chunk (#583) as today. |
| Signature recovers to a public key (`RecoverBatchOwner`) | Not done. | The stamp bytes are identical to the stored stamp: the reserve key includes the Keccak-256 hash of the whole 113-byte stamp (batch ID, index, timestamp, signature; `Stamp.Hash`, `stamp.go` 94-105). A different stamp, or the same address with any other stamp, has a different hash and takes the full path. The stored stamp's signature recovered when it was stored (see the invariant below), and recovery is a pure function of the signature and the signed digest, which covers the chunk address, batch ID, index and timestamp (`ToSignDigest`). |
| Recovered owner equals the batch owner | Not done. | Same argument: the same bytes recover to the same owner, which matched the owner when stored. A batch's owner never changes: the batch ID is fixed at creation and the batch store never rewrites the owner of an ID. **Inference** from the postage contract and the listener code; the test "different stamp takes the full path" checks the property the fast path does rely on, the stamp-hash match. |
| Bucket and index fit the batch depth | Done again (condition 4). | Cheap, and it covers the one stored-stamp source that skips these checks (below). A dilution raises the depth, so a stored index stays valid, exactly as on the full path. |

**The invariant: every reserve entry's stamp had its signature and owner
checked when it was stored.** Code, the paths into the reserve
(`grep ReservePutter\|ReservePutVerified`):

**Table: paths into the reserve and the stamp check each makes**

| Path | Check before the put | Source |
|---|---|---|
| pushsync store path | `ValidStamp`: signature, owner, bucket, index | `pushsync.go` 322 |
| pullsync | `ValidStamp` | `pkg/pullsync/pullsync.go` 475 |
| Held-chunk promotion (#583) | `ValidStamp` | `pkg/storer/held.go` 440 |
| pusher, local upload stored as want self, presigned stamp | `RecoverBatchOwner` and the owner compared; **no bucket or index check** | `pkg/api/api.go` 934, `pkg/postage/stamper.go` 98-111, `pkg/pusher/pusher.go` 279, 339 |
| pusher, local upload stored as want self, node's own stamp | Signed by this node's key for its own batch | `pkg/postage/stamper.go` 42-83 (inference: issuers exist only for batches this node bought) |
| `bee db import` | None | `cmd/bee/cmd/db.go` 645 |

The presigned row is why condition 4 is kept. `bee db import` is an
operator command that loads chunks the operator supplies; a reserve filled
that way may hold stamps nobody checked, and the fast path would receipt a
repeat of such a chunk where the full path would refuse it. The chunk is in
the reserve and served either way. This is accepted and documented with the
setting; an operator who imports untrusted data should leave the setting off.

### What is skipped

On the fast path, compared with the full path:

- stamp validation (`ps.validStamp`), so the ECDSA recovery and
  `bee_pushsync_stamp_validation_seconds` and
  `bee_pushsync_invalid_stamps` are not touched;
- the reserve put, so neither the put's own metrics, the bin event, the
  capacity check nor the size gauge;
- the receipt signature, on a cache hit.

Skipping the bin event is a small improvement in its own right (inference):
today every repeat wakes the pull-sync subscribers of that bin, which then
find nothing new.

### The receipt signature cache

**What is cached:** the 65-byte signature, keyed by the 32-byte chunk
address. Not the whole receipt.

**Code:** the receipt signature is `ps.signer.Sign(address)`
(`pushsync.go` 346). `defaultSigner.Sign` hashes the address with the
Ethereum prefix and calls `btcecdsa.SignCompact` (`pkg/crypto/signer.go`
76-83, 131-144), which in `github.com/decred/dcrd/dcrec/secp256k1/v4`
v4.4.1 (`ecdsa/signature.go` 775-778) signs with `signRFC6979`, a
deterministic nonce. So the same key and address always give the same
signature bytes. The node's key does not change while it runs.

The other receipt fields are not in the signature: `Nonce` is the node's
overlay nonce, fixed for the process (`ps.nonce`), and `StorageRadius` is
read from `ps.radius()` on every delivery (311). The fast path builds the
receipt from the cached signature, the current nonce and the current
radius, so a cached entry can never carry a stale radius. The cache is
therefore keyed by the address alone; adding the radius and nonce to the
key, as the issue first suggested, would only split entries that are
identical. The test "a changed storage radius" checks that the receipt
after a radius change carries the new radius and the same signature.

Determinism matters for one claim only: that the bytes are identical to
what the full path would send. Correctness does not depend on it; a cached
signature is a valid signature of the same address by the same key either
way.

**When it is filled:** when the setting is on, every signature the store
path makes, on the full path or on a fast-path miss, is added. So the first
delivery of a chunk signs and caches; the first repeat already hits.

**Bound and memory:** `github.com/hashicorp/golang-lru/v2` (already a
dependency, `go.mod` line 26), 16,384 entries, least recently used evicted.
Each entry is a `[32]byte` key and a `[65]byte` value in the list element,
plus the map slot. **Inference:** about 250 bytes per entry, about 4 MB when
full. Stage 2 measures it and fails a test above 6 MB.

**Why 16,384:** the flood of #966 repeated 12 to 54 distinct chunks per node
in 2 minutes (measured, epic #966), and honest repeats are an uploader's
retries of recent chunks. 16,384 covers both with a wide margin. A peer that
cycles through more than 16,384 distinct chunks in the reserve to defeat the
cache still saves the stamp recovery and the put on every repeat, and pays
one signature, the same as today. The bound is a constant, not a setting:
there is no measurement yet that a different size matters (rule 8).

### What stays exactly the same

- **Accounting and pricing:** the same `PrepareDebit` with the same price
  before the receipt write, `Apply` after it, `Cleanup` deferred, in the same
  order as the full path (353-366).
- **The receipt:** `Address` (the delivered chunk address, which on the full
  path is `chunkToPut.Address()`, the same address), `Signature`, `Nonce`,
  `StorageRadius`. Same message type, same field values.
- **PSS and GSOC:** `ps.unwrap` and `ps.gsocHandler` run before the store
  path, unchanged.
- **Held chunks (#583):** never in the reserve, so never on the fast path. A
  chunk of a batch the node does not know yet fails condition 3 and goes to
  the full path, which holds it as today.
- **Errors:** every refusal comes from the full path, with today's message.
- **The tracing span** and the `stored` and `reason` attributes.

**Single-owner chunks are included.** The reserve key is the SOC address,
batch and stamp hash. A GSOC message with a different payload under the same
SOC address and the same stamp is, today, validated, then not stored (the
put finds the key and returns) and receipted. The fast path does the same
minus the work: the GSOC handler has already run, nothing is stored, a
receipt is sent. The stamp signs the address, not the payload (code,
`ToSignDigest`), so nothing about the payload changes the decision on
either path.

### New metric

`bee_pushsync_repeat_fast_path_total`: store-path deliveries answered by the
fast path. `bee_pushsync_receipts_signed_total` (#967) keeps counting real
signatures, so with the setting on, `repeat_fast_path_total` minus the
growth of signatures shows the cache hits, and `repeat_held_total` minus
`repeat_fast_path_total` shows repeats that fell back to the full path
(batch gone, bucket or index mismatch, lookup error).

### Interfaces

- `pushsync.PushSync.SetRepeatFastPath(batches BatchGetter)`, where
  `BatchGetter` is `Get(id []byte) (*postage.Batch, error)`, satisfied by the
  batch store. Nil leaves the fast path off. Called once in `NewBee`, before
  the protocol is added, like `SetChunkHolder`.
- `postage.CheckBucketIndex(stamp, address, depth, bucketDepth) error`: the
  two checks of `Stamp.Valid` that need no recovery. `Stamp.Valid` calls it,
  so there is one definition; its error order and values do not change.
- `node.Options.PushsyncRepeatFastPath`, the flag, a cmd helper
  `pushsyncRepeatFastPath(config)` with a test of default, config file,
  environment and flag, as for the other settings.

The pushsync `Storer` interface does not change: `ReserveContains` is
already on it (#967).

### Interaction with the #967 counters

The fast path consumes the `ReserveContains` answer of `countRepeatHeld`
(now returning it) and changes nothing about counting:
`repeat_held_total`, the repeat tracker, the same-peer counter and the
histogram count exactly as before. Off, the calls are the same as today:
one `ReserveContains`, then the full path.

### Interaction with #979 and #986

Both change `pushToClosest`, which decides whether a delivery reaches the
store path as want self; the fast path changes only what the store path
does once there. With #979 on, fewer deliveries end as want self below the
committed depth, so fewer of them reach the fast path; with #986 on, a
delivery may wait before becoming want self, and the fast path then makes
the store that follows cheaper. Neither changes the fast path's conditions.
The branches touch different parts of the handler; merging them conflicts
only in the struct fields, `metrics.go`, `node.Options`, the flags and the
documentation tables (inference from the diffs of #979 and #986).

### Interaction with #970

#970 caps repeats of one chunk from one peer at the start of the handler.
It sits in front of the fast path (epic order); the fast path makes the
repeats below the cap cheap.

## Protocol impact

None. No message, field, protocol name or version changes, and none of the
files in `.github/protocol-freeze.lock` is touched; `scripts/protocol-freeze.sh
--check` must pass. The receipt a peer gets is byte-identical to today's:
same fields, same values, and the signature is the one the full path would
make (deterministic, see above).

**How a test shows it:** two nodes with the same key and radius, one with
the setting off and one on, each receive the same chunk twice; the four
receipts, marshalled to protobuf bytes, are compared and must be equal. A
second test changes the radius between deliveries and checks that the
setting-on receipt equals the setting-off receipt at the new radius.

## Stake risk

None identified. The fast path does not add, remove or change anything in
the reserve, the batch store or the lottery sample; it only answers a
delivery for a chunk already in the reserve. A receipt promises that the
node stores the chunk. Two differences from the full path remain: a stamp
loaded with `bee db import` (above), and a short window with eviction,
described next.

**The eviction window (code).** The full path's put takes the batch lock
(`reserve.put`, `pkg/storer/internal/reserve/reserve.go` 182) and checks
`Has` under it. Eviction of a batch's entries below a bin, when the radius
rises, runs in rounds that read and delete under the same batch lock
(`evictRound`, 544). So on the full path, if an eviction round removed the
chunk before the put, the put finds it gone and stores it again; if the
round comes after the put, the chunk is evicted after the receipt, on both
paths alike. The fast path's `ReserveContains` takes no batch lock. If an
eviction round for the chunk's batch commits after that lookup and before
the receipt is written, the fast path sends a receipt for a chunk that has
just left the reserve, where the full path would have stored it again (and
the next eviction pass would remove it again, since it is below the
radius). The window is the time between the lookup and the receipt write:
a batch-store read, the bucket and index check, a cache lookup and
`PrepareDebit`, a few microseconds (inference from the handler benchmark,
where the whole fast-path delivery takes 39 us including stream and
protobuf work). For an expired batch the window is the same or smaller:
the batch store's `cleanup` (`pkg/postage/batchstore/store.go` 297-340),
under the store's write lock, records the batch for the reserve's eviction
worker (`evictFn`, which is `DB.EvictBatch`, `pkg/storer/reserve.go` 485-500)
and deletes the batch key in the same pass. `Get` takes the store's read
lock, so a repeat whose batch read comes after that pass fails condition 3
and takes the full path; only a delivery whose batch read came just before
the pass, and whose receipt is written after the worker removed the chunk,
falls into the window. The receipt in that window
carries the node's current radius, so an uploader that checks receipt depth
sees the same depth either way.

## Configuration

| Setting | Default | Raising it (on) costs | Lowering it (off) costs |
|---|---|---|---|
| `pushsync-repeat-fast-path` | `false` | Up to about 4 MB for the signature cache and a batch lookup per repeat. A chunk imported with `bee db import` whose stamp was never checked can be receipted on a repeat. Other nodes: nothing; they get the same receipts. | Every repeat costs a stamp recovery, a no-op reserve put and a signature, as today. |

## Tests (stage 2)

- The same chunk pushed twice with the setting on: identical receipt bytes,
  one `validStamp` call and one `Sign` call; the fast-path counter is 1.
- A batch that is gone between the two deliveries: the second takes the full
  path (`validStamp` called).
- The same address with a different stamp (another timestamp): full path.
- A bucket or index that no longer fits the batch: full path.
- A storage radius changed between deliveries: the receipt has the new
  radius and the same signature, no stale cached value.
- The setting off: two deliveries, two `validStamp` calls, two puts, two
  signatures, as today, and identical receipts.
- Off against on, same key: byte-identical receipts (protocol impact).
- A single-owner chunk repeated: fast path, GSOC handler called on both.
- `ReserveContains` returning an error: full path.
- The cache bound: memory at 16,384 entries below 6 MB, and least recently
  used eviction.
- `postage.CheckBucketIndex` against `Stamp.Valid`: the same errors for the
  same inputs.
- The handler fuzz test, run with the setting on, delivering each input
  twice so the second can reach the fast path.
- The cmd helper: default, config file, environment and flag.

Mutation checks on the guards: drop the batch lookup, drop the bucket and
index check, drop the stamp-hash condition (use address and batch only),
ignore the setting, cache the whole receipt including the radius, and skip
the cache fill on the full path. Each must fail a test.

## Measurement

### 1. Micro-benchmarks (stage 2, development machine)

`BenchmarkHandlerRepeatFastPath` drives the real handler through
`streamtest` with a repeat of a chunk already in a real in-memory
`storer.DB`, real stamp validation against a mock batch store and a real
signer, as `BenchmarkHandlerRepeat` of #967 does. Arms: content-addressed
and single-owner, sequential and 15 threads, setting off and on.

Method as in #967 `measurement.md`: one process per arm, arms interleaved
(off, on, off, on), ten runs per arm, compared with `benchstat`, reporting
time and allocations per delivery. Results go into `measurement.md`,
labelled as measured on a development machine.

A negative result: the fast path saves less than 30 % of the sequential
content-addressed repeat, in which case the hypothesis about where the time
goes is wrong and the setting is not worth its surface.

### 2. Bench, with the abuse client of #968

When the abuse client exists: one node on `bench-1`, the client re-pushing
chunks already in its reserve with their stamps at a fixed rate, setting off
and on, three runs each (rule 7). Report CPU seconds per 1,000 repeats
(process CPU from `process_cpu_seconds_total` divided by the growth of
`bee_pushsync_repeat_held_total`), `bee_pushsync_repeat_fast_path_total`,
and GC CPU (`go_gc_duration_seconds`). The honest baseline of #968 is run
with the setting on as well; it must stay within the spread of its runs with
the setting off.

## Rollout and rollback

Set `pushsync-repeat-fast-path: true` and restart. Unset it, or set it to
`false`, and restart to return to today's behaviour. Nothing is stored
differently, so there is nothing to migrate or clean up.

## Upstream portability

Self-contained in the pushsync handler plus one helper in `postage`. Bee
would need `ReserveContains` (or `ReserveHas` without pull sync's bound),
the batch store passed to pushsync, and the cache. The argument that a
repeat with the identical stamp needs no new recovery holds for Bee as is,
with the same `bee db import` caveat.

## Docs

`docs/DIFFERENCES.md` (setting and metric rows), `docs/config-reference.yaml`,
and the packaging configs (`packaging/bee.yaml`, `packaging/docker/env`,
`packaging/docker/docker-compose.yml`, the Homebrew and Scoop configs), in the
implementation pull request.
