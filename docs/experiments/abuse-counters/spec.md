# Abuse counters in pushsync and pullsync

Issue: #967, the first work item of the hardening epic #966. This spec covers
**measurement only**: counters, histograms and rate-limited Info log lines. It
changes no response, no stored data, no accounting and nothing on the wire.

Every claim below carries one of three labels:

- **(code)**: checked in the code of this branch, created from `origin/main`
  at `b5e7b896a`, or in the upstream tag named next to it.
- **(measured)**: a number from a real node, with its source.
- **(inference)**: reasoned from the code or from other numbers, not measured.
  Each one says how stage 2 or the measurement checks it.

## Terms

- **Delivery:** one inbound pushsync stream, which carries one chunk and its
  stamp (`pb.Delivery`).
- **Store path:** the part of the pushsync `handler` that stores the chunk and
  signs a receipt (the `store` closure). It runs when the chunk is within the
  committed depth (the code's reason string "is within AOR", where AOR is the
  area of responsibility, the address range this node stores) or when no peer
  is closer ("want self").
- **Held chunk:** in this spec, a chunk whose address, batch ID and stamp hash
  are already in this node's reserve. This is not the "held" of #583
  (`bee_pushsync_chunks_held`), which is a chunk kept without a receipt while
  the batch store is stale. Where the two could be confused, this spec says
  "already in the reserve".
- **Identity address:** the key `storage.IdentityAddress` gives a chunk
  (`pkg/storage/storage.go:324-353`): the chunk address for a
  content-addressed chunk, and a Keccak-256 hash of the SOC (single-owner
  chunk) address and the wrapped chunk's address for a single-owner chunk. A
  SOC address alone does not identify the content: GSOC (single-owner chunk
  messaging) sends many different messages under one SOC address.
- **Repeat:** a delivery, or a pull-sync request, that this node has already
  handled in the same form.
- **Window:** the time during which a second occurrence counts as a repeat of
  the first. Five minutes for both protocols.
  - pushsync: 5 minutes is `skiplistDur`, the time a stock sender skips this
    node for a chunk after a failed push to it (code, see the premises table).
    The sender's skip list is keyed on the chunk's identity address
    (`storage.IdentityAddress`, `pushsync.go:425`, used at `:545` and `:554`),
    and the tracker in this spec uses the same key, so the window applies to
    exactly the unit a stock sender skips. This holds for an origin that
    pushed straight to this node; a forwarder does not skip this node after a
    shallow receipt (see the premises table).
  - pullsync: the code gives no single interval at which an honest client asks
    again for the same bin and start, so here 5 minutes is a measurement
    choice. What the code does say (code): stock Bee v2.8.4's puller asks again
    for the same start straight after a failed `Sync`, with no wait
    (`upstream/v2.8.4` `pkg/puller/puller.go:410-444`: on an error `start` is
    not advanced and the loop repeats); wasp's puller waits 1 s after the first
    failure, doubling up to 1 minute (`pkg/puller/puller.go:212-240`); and both
    recalculate their sync peers every 5 minutes (`recalcPeersDur`,
    `upstream/v2.8.4` `puller.go:77`). A 5-minute window therefore covers
    wasp's whole backoff and one recalculation period, and it matches pushsync
    so that the two distributions can be compared. It also means an honest
    stock peer whose `Sync` keeps failing can produce many same-range repeats
    within the window (inference); the measurement must show how many before
    #971 sets a threshold.

## Problem

The epic records what a busy full node saw on mainnet with wasp 0.1.6-rc.1
(measured, epic #966): about 950 pushsync deliveries per second, 99 % on the
store path, while the reserve grew by 2 chunks in a minute and Pebble flushed
0 bytes. A 2-minute debug log on three nodes showed 12 to 54 distinct chunks,
the most repeated one 722 to 1,348 times. One node had offered 23.4 million
chunks over pull sync since its start, of which 3,431 were wanted.

Those numbers came from a debug log and a manual count. Today no counter
separates a repeat from new data (code: `pkg/pushsync/metrics.go` and
`pkg/pullsync/metrics.go` have no such series). Every later item of the epic
(#969 to #973) needs a threshold, and the epic requires each threshold to come
from a measurement of what honest peers do. This item provides the counters for
that measurement.

## Premises checked against the code

The issue was read at `0035efe1a`. Every file and line it names was checked
again on this branch.

**Table: premises of #967 and #966 against the code at `b5e7b896a`**

| Premise | What the code says | Label |
|---|---|---|
| `handler` in `pkg/pushsync/pushsync.go` at lines 194-374 | Still 194-374. It never asks whether the chunk is already in the reserve. | code |
| `ReserveHas` at `pkg/storer/reserve.go:517` takes address, batch and stamp hash | Yes: `ReserveHas(addr swarm.Address, batchID []byte, stampHash []byte)`. **Deviation:** it is not a bare index lookup. It first waits for a slot of the optional `reserve-has-concurrency` bound (lines 526-536), documented as "reserve lookups pullsync may have in flight", and it records `bee_localstore_method_calls{method="ReserveHas"}`. Calling it from pushsync would make pushsync wait for pullsync's slots when the bound is set, and would mix pushsync lookups into a series operators read as pullsync's. See Design, part 3. | code |
| One index lookup | `Reserve.Has` (`pkg/storer/internal/reserve/reserve.go:395-398`) computes the bin with `swarm.Proximity` and makes one `IndexStore().Has`. The caller must also compute the stamp hash: `Stamp.Hash` is a Keccak-256 over the 113-byte stamp (`pkg/postage/stamp.go:94-105`). So the extra work is one hash of 113 bytes plus one index lookup. | code |
| `Reserve.put` notices the duplicate at `reserve.go` 182-197 and returns nil | The function now starts at line 180; the stamp hash and the `Has` check are at 185-197. It returns nil for a duplicate. The extra lookup in this spec repeats exactly this check, earlier and outside the batch lock. | code |
| The stamp is the same before and after `validStamp` | `postage.ValidStamp` returns `chunk.WithStamp(stamp)` with the same stamp (`pkg/postage/stamp.go:206`), so the stamp hash computed before validation is the one `Reserve.put` uses. | code |
| The 5-minute skip window | `skiplistDur = 5 * time.Minute` (`pushsync.go:50`). **Deviation from the hypothesis in #967**, set out in the subsection "The skip window, origins and forwarders" below. | code; the consequence for honest traffic is inference, checked by the measurement |
| The "want self" path | `pushsync.go:349-351`: `pushToClosest` returns `topology.ErrWantSelf` and the handler stores. `pushToClosest` returns it in two ways. It returns it itself when no peer is left and nothing is in flight (`pushsync.go:466-476`). It also passes it through from `closestPeer`, by the `if inflight == 0 { return nil, err }` branch (`pushsync.go:497-499`). `closestPeer` asks the topology with this node included (`includeSelf`), and the topology can answer `ErrWantSelf`. `held_test.go:63` reaches the store path that way with `mock.WithClosestPeerErr(topology.ErrWantSelf)`. Both routes happen only on a full node: the first checks `ps.fullNode`, and `includeSelf` is `ps.fullNode && !origin` (`pushsync.go:564`). The storage radius in the handler is `ps.radius()` (`pkg/node/node.go:1653-1667`). It returns the local storage radius, which reserve capacity doubling lowers. When the local radius is at or below the minimum storage radius, it returns the larger of the network radius and the minimum storage radius (`node.go:1662-1666`). | code |
| Building an offer is never rate limited; an empty offer costs nothing; an offer of which nothing is wanted costs one limiter token | `pkg/pullsync/pullsync.go:247` (`makeOffer`), `:285-287` (return on an empty offer before the limiter), `:302` (`s.limiter.Wait(..., max(1, len(chs)))`). Confirmed. | code |
| An offer build time | `makeOffer` (`pullsync.go:576-589`) calls `collectAddrs`, which waits without limit for the first chunk and then up to 250 ms (`pageTimeout`) between chunks (`:600-656`). **Deviation:** the wall time of `makeOffer` is mostly waiting, not work. `offer_build_seconds` is kept, but documented as the time a request is held, which bounds the work from above. See Design, part 2. | code |
| Inbound stream high water | Already exported by #638: `bee_libp2p_inbound_streams_per_peer_high_water` (DIFFERENCES.md, "Metrics and log lines"). Nothing new is needed for the measurement plan's "inbound stream high water". | code |
| The rate-limited log pattern in `streamwatch.go` | `pkg/p2p/libp2p/streamwatch.go`: a 30 s scan names peers at Info level, at most once per peer per `streamLogInterval` (1 hour) and once per `streamAttributionInterval` (10 minutes) in the attribution line, with overlay and other fields. This spec uses the 10-minute interval and one line per named peer, as that file does. | code |
| A pull-sync request for the same bin and start | wasp already counts a request that replaces a still-waiting request of the same peer for the same bin and start (`bee_pullsync_requests_replaced_total{reason="same_start"}`, `waiting.go:66`, #640). That counts only overlapping requests. The new counter also counts a repeat that arrives after the first request has finished. The two overlap by design and are documented together. | code |

### The skip window, origins and forwarders

All of this is checked in code unless it says otherwise.

- **The skip list.** A sender adds a peer to `errSkip` for a chunk for
  5 minutes after a failed push to it (`pushsync.go:554`). At the origin, a
  shallow receipt also counts as a failure (`:545`). Upstream v2.8.3 and
  v2.8.4 do the same.
- **What #967 assumed.** The issue says honest peers repeat a chunk to the
  same node "only after a shallow receipt or an error, a few times within the
  5-minute skip window".
- **A direct origin does the opposite.** For an origin whose first hop is this
  node, an error or a shallow receipt from this node makes the origin skip this
  node for that chunk for 5 minutes. An honest repeat from such a peer within
  5 minutes therefore follows a valid receipt from this node, or a restart of
  the sender, which empties its in-memory skip list.
- **Upstream's first-hop memory.** Upstream v2.8.4 adds a first-hop memory at
  the origin (`pkg/pushsync/firsthop.go`). A shallow receipt starts a pause of
  that first hop, which makes direct-origin repeats rarer still.
- **Exception: a dropped result.** `push()` hands its result to the
  `pushToClosest` loop in a `select` that gives up when the parent context ends
  (`pushsync.go:601-604`). That context ends when `pushToClosest` returns, for
  example after another peer's valid receipt or at the request timeout. A
  result dropped that way never reaches the loop. This node is then not
  skipped, and an honest origin can push the same chunk here again within
  5 minutes.
- **A forwarder does not check receipts** (`pushsync.go:537-538`,
  `if !origin { return result.receipt, nil }`; upstream v2.8.4 `:554-555`).
  A shallow receipt from this node passes back through it as a success. The
  forwarder skips this node only when the push itself fails (`:554`).
- **The origin skips its first hop, not this node.** At the origin, `errSkip`
  is keyed on `result.peer`, the origin's first hop. A looping origin
  therefore skips its first hop and tries another. Every route into this
  neighbourhood can end at the same last forwarder, which relays each attempt
  here again (inference from the code). Honest looping origins thus appear
  here as same-peer repeats from a forwarder. That is the pattern the epic
  measured.
- **The window.** It matches `skiplistDur`: a stock origin that saw a failure
  here directly cannot cause a same-peer repeat inside it.
- **Limit of these counters.** A push-sync delivery does not say whether the
  sender is the origin or a forwarder. The metrics and the Info lines cannot
  tell the two apart; both count per direct peer.
- **What #970 must do about it.** A cap per (peer, chunk) will hit honest
  forwarders that relay a looping origin. #970 must take its threshold from
  the forwarder case measured here. It must refuse an over-cap repeat with an
  error receipt, because an error is the only answer that makes a stock
  forwarder skip this node for 5 minutes (`:554`); a valid or cached receipt
  keeps it relaying. It must not treat the count alone as proof of abuse for
  the blocklist of #973.

## Hypothesis

The epic's hypothesis, corrected by the skip-window finding above: an honest
origin that pushes straight to this node repeats a chunk here rarely, and only
after this node answered it with a valid receipt, after the sender restarted,
or after its result was dropped when its push ended early; an honest forwarder
relaying a looping origin can repeat a chunk here often, because it does not
check receipts; abusive peers repeat the same chunk many times. Repeats of a
chunk already in the reserve are
the bulk of the store-path work on a flooded node. The two distributions, for
pushsync per peer and chunk and for pull-sync per peer and range, are separable
with counters alone. The counters in this spec measure both, so that #969 to
#973 can take their thresholds from data.

A negative result is described under Measurement.

## Design

### 1. pushsync

All new series use the existing `newMetrics` pattern in
`pkg/pushsync/metrics.go`. No series has a peer label.

**Table: new pushsync metrics**

| Metric | Type | Counted where |
|---|---|---|
| `bee_pushsync_repeat_held_total` | counter | In `store`, before `ps.validStamp`: the delivery's address, batch ID and stamp hash are already in the reserve. Store path only, because only the store path validates stamps and stores. |
| `bee_pushsync_repeat_same_peer_total` | counter | In `handler`, right after the chunk type is established (`cac.Valid` or `soc.FromChunkValidate`, about line 265-276), on every path: the same peer delivered a chunk with the same identity address and the same stamp within the window. |
| `bee_pushsync_repeats_per_peer_chunk` | histogram | When a (peer, chunk) entry leaves the tracker, or is reset in place after its window, its number of repeats, zero included. Buckets 0, 1, 2, 3, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000: the epic measured 722 to 1,348 repeats of one chunk in 2 minutes, so a 5-minute window can pass 2000. |
| `bee_pushsync_repeat_tracker_dropped_total` | counter | A delivery that could not be tracked because the tracker was full. |
| `bee_pushsync_want_self_out_of_radius_total` | counter | In the `topology.ErrWantSelf` case, before `store`: `swarm.Proximity(ps.address.Bytes(), chunkAddress.Bytes()) < rad`, the same proximity expression as at `pushsync.go:343`, with `rad` from `ps.radius()` as the handler already reads it. Line 343 compares the proximity with `committedDepth` (`rad + ps.capacityDoubling`); this counter compares it with `rad`, the storage radius, and must not use `committedDepth`. It is counted before `store`, so it counts attempts: it includes stores whose stamp then fails. The help text says "attempts". |
| `bee_pushsync_receipts_signed_total` | counter | In `store`, after `ps.signer.Sign` returns without error. It counts signatures, not receipts written: the write can still fail. |

The histogram and the dropped counter are additions to the list in #967. The
measurement plan asks for the p50, p99 and maximum of repeats per peer and
chunk, which a counter cannot give; the dropped counter shows when the
histogram undercounts.

**Order of the new code in `handler`, and why it changes nothing.** The repeat
tracker is updated after the chunk type is established, because only then is
the identity address known. For a content-addressed chunk it is the chunk
address, at no cost. For a single-owner chunk it is computed from the `sch`
that `soc.FromChunkValidate` already returned: one Keccak-256 over 64 bytes,
`chunkAddress` (which `FromChunkValidate` has just checked to be the SOC
address) followed by `sch.WrappedChunk().Address()`, the same value
`storage.IdentityAddress` gives. The handler does not call
`storage.IdentityAddress` itself, because that repeats `cac.Valid`, a BMT hash
of up to 4 KB. `sch` is moved out of the `else if` scope so that it can be
used after the type check. If computing the identity address fails, the
delivery is not tracked and the handler continues as today; no new error is
returned. The hoisted `sch`, the identity address and the stamp hash each use
their own local error variable (for example `socErr`, `idErr`, `hashErr`), so
that nothing new writes into the handler's named return value `err`
(`pushsync.go:194`), which the deferred functions read to decide the answer.
Keying on the SOC address alone would count
different GSOC messages under one SOC address as repeats and inflate the
threshold #970 takes from this histogram. A delivery that ends before that
point is not tracked: a read error, a stamp that does not unmarshal (line 258)
and a chunk that is neither valid content-addressed nor valid single-owner
(`swarm.ErrInvalidChunk`, line 275). Those are counted today only by
`bee_pushsync_total_handler_errors`, and they do not reach the store path, so
they cannot cause the work #969 and #970 are about.

**Why the key includes the stamp.** `Reserve.put` treats a chunk as already
stored only when address, batch ID and stamp hash all match
(`reserve.go:185-197`). The same content under another batch, or under the
same batch with another index or timestamp, is new data for the reserve. An
honest retry resends the same stamped chunk, so its stamp hash is the same.
The tracker therefore keys on the stamp hash, not on the batch ID: the batch
ID alone would count a re-stamp in the same batch as a repeat, which the
reserve does not. The stamp is already unmarshalled at line 258, before the
type check, so `stamp.Hash()` (one Keccak-256 over 113 bytes) can be computed
at the tracker update. It is computed once there and passed to the reserve
check in `store`, so each delivery computes it at most once. If it fails, the
delivery is not tracked and the reserve check is skipped; the handler
continues as today. That fallback is never reached in practice:
`UnmarshalBinary` at line 258 accepts only exactly 113 bytes and fills every
field (`pkg/postage/stamp.go:127-136`), so the `MarshalBinary` inside
`Stamp.Hash` (`stamp.go:94-105`) cannot fail on that stamp. It is kept so that
a future change to the stamp code cannot turn into a new error here.

**A warning for #970.** "A different stamp is new data" holds only for valid
stamps. The key is built before `validStamp`, so a sender that varies the
bytes of an invalid stamp is never counted as a repeat, yet each delivery
still costs a batch-store read and, when the batch exists, an ECDSA recovery.
These counters do not measure that case. The existing signals for it are
`bee_pushsync_total_handler_errors` and `bee_pushsync_invalid_stamps` (the
invalid-stamp error, counted by `validStampWrapper`, `pushsync.go:735`).

The reserve check in `store` uses that stamp hash and calls the storer. Its
result and its error only decide whether a counter goes up: an error is
ignored and counts nothing. Neither is used for any decision, so the
receipt, the error text written back, the stored data, the accounting calls and
the order of `validStamp`, `ReservePutVerified`, `Sign` and `PrepareDebit` stay
exactly as they are (code, to be proved by the tests in Measurement).

**Per-peer log line.** A second small map counts, per peer overlay, the
same-peer repeats and the repeats already in the reserve in the current
10-minute window. On the first delivery after 10 minutes have passed since the
last report, the node logs at Info level one line per peer for the five peers
with the most same-peer repeats (ties broken by repeats already in the reserve),
only peers with a count above zero, and then clears the map:

```
pushsync peer repeats chunks   rank=1 peer_address=<overlay> repeats_same_peer=<n> repeats_in_reserve=<n> span=<duration>
```

Before those lines, the same report writes one summary line:

```
pushsync repeat window summary   max_repeats_per_peer_chunk=<n> peers_with_repeats=<n> span=<duration>
```

`span` is the time since the previous report, not a fixed 10 minutes: the
report is written on the first event after 10 minutes, so after a quiet
period it covers more. Counts per peer are divided by `span` when rates are
compared. `max_repeats_per_peer_chunk` is the highest `repeats` value any
single (peer, chunk) entry reached during the report's span, over all peers,
not only the five named. It is the entry's whole count since its first
occurrence, which may lie in the previous span, not only the repeats made
within this span; the entry's own window is never longer than 5 minutes.
The pullsync `max_repeats_per_peer_range` is defined the same way. It is the
exact maximum the measurement needs; the
histogram gives only a bucket bound. The summary is written only when the
window had at least one repeat.

So at most six lines every 10 minutes. The check runs on a delivery, not on a
timer, so no goroutine is added; when no deliveries arrive there is nothing to
report. Under the tracker mutex the report only copies out the summary values
and the top five entries and clears the map. It logs after the mutex is
released, so log output never blocks a handler. The pullsync report works
the same way. The overlay is a public identifier that every peer sends in its
handshake, the same one `streamwatch.go` logs.

### 2. pullsync

All new series use `newMetrics` in `pkg/pullsync/metrics.go`. All are server
side, in `handler`. No series has a peer label.

**Table: new pullsync metrics**

| Metric | Type | Counted where |
|---|---|---|
| `bee_pullsync_offered_per_request` | histogram | After `makeOffer` returns without error and the offer is written: `len(offer.Chunks)`, zero included. Buckets 0, 1, 2, 5, 10, 25, 50, 100, 150, 200, 250. |
| `bee_pullsync_wanted_per_request` | histogram | After `processWant` returns without error: the number of chunks the want named, which is `len(chs)` including chunks no longer found. Not observed for an empty offer, which has no want. Same buckets. |
| `bee_pullsync_offer_build_seconds` | histogram | The wall time of `makeOffer` when it returns without error. Buckets 0.001, 0.01, 0.1, 0.25, 0.5, 1, 5, 30, 60, 300, 1800 seconds. |
| `bee_pullsync_requests_same_range_total` | counter | After the bin check at line 206 and before `waiting.register`: the same peer asked for the same bin and start within the window. |
| `bee_pullsync_range_repeats_per_peer_range` | histogram | When a (peer, bin, start) entry leaves the tracker, or is reset in place after its window, its number of repeats, zero included. Same buckets as the pushsync histogram. |
| `bee_pullsync_range_tracker_dropped_total` | counter | A request that could not be tracked because the tracker was full. |

**What `offer_build_seconds` means.** `makeOffer` waits without limit for the
first chunk of the range and then up to 250 ms for each next chunk, and two
requests for the same bin and start share one collection through singleflight
(code, `pullsync.go:600-656`). Its wall time is therefore the time a request is
held before its offer, not CPU time. The metric's help text says so. It still
answers what #971 needs: how long an offer takes from a request whose chunks
already exist (short) against one that waits for new chunks (long). A CPU cost
per offer is not measured here; if #971 needs it, it is a profile on the bench
(inference).

**The histograms do not have the same number of observations.**
`offer_build_seconds` is observed whenever `makeOffer` returns nil. After that
the handler can still end without writing the offer: when the requester went
away or the connection ended (`errRequesterGone`, `pullsync.go:254-271`), or
when the write fails (`:279`). `offered_per_request` is observed only after
the offer is written, and `wanted_per_request` only after a want is read and
processed. So, per request: offer built, then offer written, then want
processed, and each count is at most the one before it.

**Per-peer log line.** As in pushsync, with its own map: per peer overlay, the
number of same-range repeats and of requests in the current 10-minute window.
At most six lines every 10 minutes, on the first request after the interval:
one summary line, then one line for each of the five peers with the most
same-range repeats (only peers with a repeat are named). Unlike pushsync, the
pullsync summary is written whenever the span had at least one request, with
or without repeats, because the one-hour check before the 3-day run reads its
request rate on honest traffic (Measurement):

```
pullsync range repeat window summary   max_repeats_per_peer_range=<n> peers_with_repeats=<n> max_requests_per_peer=<n> requests=<n> peers_with_requests=<n> span=<duration>
pullsync peer repeats range requests   rank=1 peer_address=<overlay> range_repeats=<n> requests=<n> span=<duration>
```

`max_repeats_per_peer_range` is, like its pushsync counterpart, the highest
`repeats` value any single (peer, bin, start) entry reached in the window.
`max_requests_per_peer` is the highest number of requests any one peer in the
report map made during the span; divided by `span` it is the busiest peer's
request rate. `requests` is the total number of requests from all peers in
the span and `peers_with_requests` the number of peers that made them. A peer
that did not fit in the full report map (1,024 peers) is not included in
`max_requests_per_peer` or `peers_with_requests`; it is included in
`requests`.

### 3. A reserve lookup for pushsync that does not share pullsync's bound

A new method on `*storer.DB`, next to `ReserveHas`:

```go
// ReserveContains reports whether the reserve holds this address, batch
// and stamp hash. It is ReserveHas without the reserve-has-concurrency
// bound, for callers other than pullsync (wasp #967).
func (db *DB) ReserveContains(addr swarm.Address, batchID, stampHash []byte) (bool, error)
```

It returns `false, nil` when the node has no reserve (`db.reserve == nil`, a
light node), calls `db.reserve.Has` directly, and records
`bee_localstore_method_calls{component="reserve", method="ReserveContains"}`
and its duration like the other methods. `ReserveHas` and its series are
unchanged, so the `reserve-has-concurrency` bound and the existing
`method="ReserveHas"` series keep counting pullsync only.

The pushsync `Storer` interface gains this method. `*storer.DB` already
satisfies the rest; the two test doubles in `pkg/pushsync`
(`testStorer`, `testIntegrationStorer`) get an implementation.

### 4. The repeat tracker, and its memory bound

One small fork package, `pkg/repeatwatch`, used by both protocols, so that the
bound and the pruning are written and tested once. It holds a map from a fixed
size key to `{first int64 (Unix nanoseconds), repeats uint32}`, one mutex, an
injected clock, and the per-peer report map of part 1 and part 2.

**Keys.** Peer overlays and chunk addresses are 32-byte hashes. The tracker
keys on prefixes of them, which halves the memory. Two different keys collide
only if every prefix matches. A collision can only make two entries count as
one, never change a response. Finding a collision on purpose with a given
peer or chunk takes about 2^64 hash evaluations for an 8-byte prefix, more
for a 16-byte one (inference).

- pushsync key: 8 bytes of peer overlay, 16 bytes of the chunk's identity
  address and 8 bytes of the stamp hash: 32 bytes. Adding the stamp keeps the
  key at 32 bytes by shortening the peer prefix, so the memory figures below
  do not change. A node has at most a few thousand peers, so an accidental
  8-byte collision between two of them is negligible (inference).
- pullsync key: 16 bytes of peer overlay, the start (8 bytes) and the bin
  (1 byte): 25 bytes, padded to 32.

**Rule per event.** Look up the key.

- Present and `now - first` below the window: add one to `repeats` and count
  a repeat.
- Present but older than the window (the sweep has not removed it yet):
  first observe its old `repeats` in the histogram, then reset it in place to
  `first = now` and `repeats = 0`. Without the observation, a peer that keeps
  repeating the same chunk would reset its own entry before any sweep could
  remove it, and the heaviest repeaters, which #970 and #971 need, would
  never reach the histogram.
- Absent: start a new entry with `first = now` and `repeats = 0`.

The window is fixed from the first occurrence, not sliding, so a peer cannot
keep one entry alive for ever. Every entry is observed exactly once: when the
sweep deletes it or when it is reset in place. Entries still in a tracker when
the node stops are never observed, and the current 10-minute report window is
not logged; at most one window of data is lost per restart.

**Bound and pruning.**

**Table: tracker bounds**

| Tracker | Entry bound | Window | Sweep at most every |
|---|---|---|---|
| pushsync (peer, chunk) | 65,536 | 5 minutes | 30 seconds |
| pullsync (peer, bin, start) | 65,536 | 5 minutes | 30 seconds |
| per-peer report maps (each) | 1,024 peers | 10 minutes, then cleared | not swept |

- **Sweep.** When an event needs a new entry and 30 seconds or more have passed
  since the last sweep, the tracker first deletes every entry older than the
  window, observing each deleted entry's `repeats` in the histogram. No
  goroutine is needed. The sweep is a full pass over at most 65,536 entries,
  at most once every 30 seconds, and it runs under the tracker mutex, so
  every pushsync (or pullsync) handler that reaches the tracker waits for it.
  Stage 2 benchmarks a full pass in its two extreme cases, all 65,536 entries
  expired (delete and observe each) and none expired (scan only), three runs
  each with the spread. Gate: a pass must take at most 5 ms, which is a
  handler delay of at most 5 ms once every 30 seconds. If it takes longer,
  the sweep is split into slices of 4,096 entries, one slice per event, before
  the code is merged (inference: a few milliseconds per full pass).
- **Full.** When a new entry is needed and the map holds the bound, the event is
  not tracked and the dropped counter goes up. Existing entries are never
  evicted early, so an attacker cannot push its own repeats out by filling the
  map with new chunks; it can only stop new pairs from being tracked, which the
  dropped counter shows.
- **Per-peer maps.** A peer that is not yet in a full report map is not named
  in this window; its events still count in the global counters.

**Memory cost (inference, checked in stage 2).** Go maps do not shrink
when entries are deleted, so once a tracker has reached its bound the memory
stays allocated for the life of the process, even after the sweep empties it.
The figures below are memory kept, not transient memory. Go 1.26 maps
(go.mod) store entries in groups of 8 slots with one 8-byte control word per
group, and grow
at a load of 7/8. A pushsync slot is a 32-byte key plus a 16-byte value
(8 + 4, padded), 48 bytes, so a group costs 8 + 8 x 48 = 392 bytes, 49 bytes
per slot. At the bound that is 65,536 x 49 / (7/8), about 3.7 MB; just after a
table grows the load is about half, so up to about 7.3 MB. The pullsync slot is
also 48 bytes, and its bound is also 65,536: about 3.7 to 7.3 MB. Each per-peer
map holds
at most 1,024 entries of a 32-byte overlay and its counts, 48 bytes per slot
with padding: about 57 KB at a load of 7/8 and about 115 KB at half load just
after growth, so about 230 KB for the two maps. Total worst case: about
14.8 MB per node (7.3 + 7.3 + 0.23), kept until the node restarts. Stage 2
adds a test that fills each tracker to its bound and reports the heap growth
from `runtime.ReadMemStats`, then runs ten cycles of sweep (all entries
expired), refill with new keys to the bound, and sweep again, and reports the
heap after each cycle, so that growth from churn in the Swiss tables (deleted
slots that are reused or that force a rehash) is covered as well as the first
fill. If the total after any cycle exceeds 16 MB, or the heap keeps growing
from cycle to cycle, the spec is revisited before the pull request.

**Sizing the pullsync bound (65,536).** An earlier version of this spec
sized it at 16,384 on the assumption that a caught-up peer asks less often.
The code says otherwise. `collectAddrs` waits for the first new chunk in the
bin, then returns 250 ms (`pageTimeout`) after the last chunk of a burst, or
at 250 chunks (`pullsync.go:600-656`), and a puller that made progress asks
again at `top + 1` at once (wasp `pkg/puller/puller.go:515-568`; upstream
v2.8.4 `puller.go:410-444`). So a caught-up peer starts one new (bin, start)
for every arrival burst in every bin it syncs from this node, and every such
key needs at least one new chunk. Per peer, new keys per second are at most
the number of arrival bursts per second in this node's reserve, which is at
most its new chunks per second; one bin gives at most about four bursts per
second (one per 250 ms gap plus a round trip). These bounds are code; the
arrival rate of a real reserve is not known here.

The per-peer limiter (250 tokens per second, `DefaultMaxChunksPerSecond`,
`pullsync.go:64`) is not a cap on a peer's request rate. Only a request that
reaches `pullsync.go:302` takes a token. These take none: an empty offer
(`:285-287`), a want that is never sent or fails to read (`:292-293`), a
`processWant` error (`:297-298`), and a request whose requester went away
(`:254-271`). A peer can also hold up to 128 sync streams at once
(`maxPeerSyncStreams`, `streamlimit.go:18`). #971 must not read the limiter
as a bound on how often a peer can ask. The memory bound does not depend on
it: the tracker never holds more than 65,536 entries, whatever the rate.

An entry lives for the 5-minute window plus up to 30 seconds until the next
sweep, so up to about 330 seconds. The tracker therefore holds up to peers x
new keys per second x 330 seconds. With 30 sync peers (an inference: the
neighbours within the storage radius, typically tens), a bound of 16,384
would overflow on honest traffic above about 1.65 new keys per second per
peer, so at a reserve that takes in more than about two separate chunk
bursts per second; that is plausible on a busy neighbourhood (inference). At
65,536 honest traffic overflows above about 6.6 new keys per second per peer
at 30 peers, or about 199 per second in total. The bound is raised for that
reason, at the memory cost given above. A peer that starts 250 new keys per
second opens about 82,500 in 330 seconds; it fills the tracker, the dropped
counter shows it, and the entries already there, its own repeats included,
are kept.

Because the arrival rate is not known, the 3-day run starts with a one-hour
check on `bench-1` and `mainnet-canary` (see Measurement).

**Is 65,536 enough?** On the flooded nodes, 950 deliveries per second carried
12 to 54 distinct chunks in 2 minutes (measured, epic #966), so the map stays
small. A node that receives many new chunks fills it: at 950 new chunks per
second, 330 seconds hold about 313,500 pairs. Then the dropped counter rises and
later pairs are not tracked until the next sweep frees room. This is a
measurement limit, not a behaviour change, and the counter makes it visible.

### 5. Cost on the hot path

Per pushsync delivery, the new work is:

1. one tracker update: one Keccak-256 over the 113-byte stamp (reused by the
   reserve check on the store path), for a single-owner chunk one Keccak-256
   over 64 bytes for the identity address, then a 32-byte key copy, one map
   lookup or insert under one mutex, and on a delivery after a 10-minute
   interval the top-5 selection of at most 1,024 entries;
2. on the store path only: one reserve index lookup (`IndexStore().Has`),
   and, when it finds the chunk, a second, short acquisition of the tracker
   mutex to add one to that peer's "already in the reserve" count in the
   per-peer report map. It is not merged into the first critical section,
   because the reserve result is known only later, in `store`. The tracker
   benchmark below runs the store path, so it includes this second
   acquisition.

The handler already does, per store-path delivery (code): a BMT (binary
Merkle tree) hash of up to 4 KB (`cac.Valid`) or, for a SOC (single-owner
chunk), an ECDSA (elliptic curve digital signature algorithm) signature
recovery (`soc.FromChunkValidate`), a batch store read and an ECDSA signature
recovery for the stamp (`postage.ValidStamp`),
`Reserve.put`, which computes the same stamp hash and makes the same `Has`
lookup again under the batch lock before any write, a receipt signature, and
two accounting calls. The new lookup repeats one of those steps, without
taking a lock. For a chunk already in the reserve the index entry was just
read by the previous repeat, so it is likely in the block cache; for a new
chunk the store's bloom filter answers most misses without a disk read
(inference).

Why this is acceptable for "no behaviour change": behaviour here means what
the node answers, stores and pays, and none of that changes. The added latency
is one lookup out of the several the handler already makes. Stage 2 measures
it, rather than asserting it, against the work it adds to: the whole pushsync
handler on the repeat path. A new benchmark drives `handler` through
`streamtest` with a repeat of a chunk already in a real in-memory
`storer.DB`, with real stamp validation (a mock batch store) and a real
signer, so it includes both ECDSA operations and the duplicate put. A second
benchmark measures `ReserveContains`, including the stamp hash. Each runs in
its own process on the same machine, three runs, with the spread (test-bench
playbook). A writing put is not the reference: a repeat never writes. Gate: if
`ReserveContains` costs more than 10 % of the handler's repeat path, the spec
is revisited before the code is merged. The report also gives a duplicate
`ReservePutVerified` (the same check under the batch lock) for context.

**The tracker update is gated as well**, because it runs on every delivery,
including deliveries that are forwarded and never reach the reserve check. A
third benchmark drives the same handler repeat path with the tracker enabled
and disabled (a test hook), once sequentially and once with
`b.RunParallel`, so that waiting for the tracker mutex is included. The
parallel arms repeat one chunk, which is the pattern of the flood in epic
#966 (one peer repeating one chunk). Gate, both parts:

- **The whole handler.** With the tracker enabled and disabled, in
  interleaved runs (ten per arm, each arm in its own process), the time per
  delivery does not rise by more than 1 %, for both chunk types, sequential
  and parallel. An arm fails only if `benchstat` reports the rise as
  significant (p < 0.05) and the median rise is above 1 %. A rise that
  `benchstat` marks as not significant counts as no rise, because the
  parallel arms spread by about 4 to 6 % from run to run, more than the
  limit itself.
- **Absolute cost.** The tracker update alone, measured on its own, costs at
  most 2 microseconds per delivery, with and without contention.

The reasons: 2 microseconds at the measured 950 deliveries per second (epic
#966) is under 0.2 % of one CPU core, which cannot be what makes a flooded
node slow. A ratio of the tracker's own cost to the parallel handler's time
is not used as the gate: it divides a part measured alone by a whole whose
other work runs on other threads, and the first version of this spec, which
used that ratio, was missed under contention by a tracker whose effect on
the whole parallel handler could not be told apart from the spread of the
runs. The 1 % limit is therefore applied to the whole handler, measured with
the tracker on and off. The tracker is already sharded by key (16 maps,
each with its own mutex). If the gate still fails, the code is not merged
until the cost is brought under the gate, for example with more shards.

The whole-handler comparison turns off only the tracker. The stamp hash is
computed in both arms, because the repeat-held counter also uses it; its
cost is covered by the `ReserveContains` benchmark, which includes the hash.

Per pullsync request: one tracker update, three histogram observations and one
clock read around `makeOffer`. A request already makes at least one stream
round trip and a reserve subscription, so this is negligible (inference).

### 6. Documentation

`docs/DIFFERENCES.md`, section "Metrics and log lines": one row listing every
new series, the Info lines (summary and per peer, for each protocol), and
`ReserveContains` in
`bee_localstore_method_calls`. The help text of `bee_pushsync_repeat_held_total`
says that it is unrelated to `bee_pushsync_chunks_held` (#583).

## Protocol impact

None. No message, field, protocol ID, stream or reset changes, and no response
changes: the counters observe values the handlers already have, plus one local
lookup whose result is never used for a decision. Nothing under `pkg/p2p/`,
`pkg/swarm/` or `pkg/config/` changes. `make protocol-freeze` must report the
wire surface unchanged.

## Configuration

No setting is added. Rule 8 covers constants that tune behaviour; the window,
the bounds, the sweep interval and the report interval tune only how much this
node remembers for its own counters, and no value of them changes what the
node answers, stores or pays. They are compiled in for this measurement step.
If the measurement shows that a bound is too small (the dropped counters grow
on ordinary nodes), the follow-up is a larger constant or, if nodes differ
widely, a setting with its own issue, measured first as rule 8 requires.

The memory these counters use (up to about 14.8 MB, part 4) is always on and,
because Go maps do not shrink, stays allocated once reached until the node
restarts. It costs other nodes nothing.

## Measurement

### Tests (stage 2)

1. **A repeat already in the reserve.** Deliver the same chunk with the same
   stamp twice to a storer node. `repeat_held_total` goes from 0 to 1 on the
   second delivery and on no other; both receipts are byte-identical (address,
   signature, nonce, storage radius); the storer sees two
   `ReservePutVerified` calls and the accounting mock two debits, as today.
   The second delivery comes from the same peer, so `repeat_same_peer_total`
   also reaches 1; every other new counter stays where it was. For this test
   `testStorer.ReserveContains` must answer like the real
   reserve: keyed on address, batch ID and stamp hash, recorded from the chunk
   and stamp that `ReservePutVerified` stored, not on the address alone, so
   that the same chunk with a different stamp is not a repeat.
2. **Same peer, same chunk.** Two deliveries from one peer within the window:
   `repeat_same_peer_total` is 1. From two peers: 0. From one peer with the
   injected clock moved past the window: 0. Two single-owner chunks with the
   same SOC address and different wrapped payloads, from one peer: 0 repeats;
   the same single-owner chunk twice: 1. The same chunk with a different stamp
   from one peer: 0; with the same stamp: 1.
3. **Want self below the radius.** A topology that makes `pushToClosest`
   return `ErrWantSelf`: a chunk below the radius counts once; one at or
   above the radius does not. With `capacityDoubling` 1, a chunk whose
   proximity lies between `rad` and `committedDepth`, reached through
   `ErrWantSelf`, counts 0. With `IsReachable` false, a chunk inside the area
   of responsibility skips the direct store, reaches want self without being
   below the radius, and counts 0.
4. **Receipts signed.** A stored delivery counts one; a delivery with an
   invalid stamp counts none.
5. **Tracker bound and pruning** (`pkg/repeatwatch`): the map never exceeds its
   bound and a refused insert counts as dropped; an entry older than the window
   is removed by the next sweep and observed in the histogram; a second sweep
   within 30 seconds does not run; an expired entry that is still present
   counts as new, not as a repeat, and its old `repeats` value is observed in
   the histogram before the reset (a peer that repeats one chunk across two
   windows without a sweep in between gives one observation with the first
   window's count); existing entries are never evicted to make room.
6. **Per-peer log lines:** seven peers with different counts give one
   summary line and five peer lines, in rank order, and no line within the
   next 10 minutes; peers with zero are not named. The summary's
   `max_repeats_per_peer_chunk` (and `max_repeats_per_peer_range` in pullsync)
   equals the largest single-entry count, including one held by a peer that
   is not among the five named. In pushsync a span with no repeats writes no
   summary. In pullsync a span with requests but no repeats writes the
   summary and no peer line, and its `max_requests_per_peer` equals the
   request count of the busiest peer, including a peer with no repeats; a
   span with no requests writes nothing.
7. **Pullsync histograms:** an offer of N chunks of which M are wanted records
   N in `offered_per_request` and M in `wanted_per_request`; an empty offer
   records 0 offered and no wanted; a completed request gives exactly one
   observation in `offer_build_seconds` and one in `offered_per_request`; a
   request whose requester goes away after `makeOffer` returned nil gives one
   observation in `offer_build_seconds` and none in `offered_per_request`.
8. **Same range:** two requests from one peer for the same bin and start count
   one; a different start counts none.
9. **`ReserveContains`:** true for a stored chunk, false otherwise, false and no
   error without a reserve, and it returns while every `reserve-has-concurrency`
   slot is held (so it does not share pullsync's bound).
10. **Memory and cost:** the fill test and the sweep benchmark of part 4, and
    the handler and `ReserveContains` benchmarks of part 5, each with its
    gate.

Each new test is mutation-checked: remove the increment, the window check, the
bound check or the sweep, and the test must fail with a message, not a
timeout.

### Real nodes (3 days)

**What is not available per peer.** Range repeats come in two forms only: per
(peer, range), as the histogram and the exact maximum of the summary line,
and per peer for the five peers with the most repeats in each report. There
is no distribution of range repeats per peer over all peers, because a peer
cannot be a metric label and logging every peer would not be rate limited.
That is enough for #971: it limits repeated identical requests, which is the
(peer, range) unit the histogram measures exactly, and the top five show
whether the repeats come from a few peers or from many.

**One-hour check before the run.** The pullsync bound depends on the reserve's
arrival rate, which is not known (Design, part 4). Before the 3-day run, run
the build for one hour on `bench-1` and on `mainnet-canary`, where overflow
is most likely because mainnet traffic is larger, and read on each, from the
pullsync summary
lines, `requests`, `peers_with_requests` and `max_requests_per_peer`, each
divided by `span`, and the two dropped counters. The dropped counters are the
real overflow signal: if either is above zero, the bounds are revisited
before the 3-day run, so that the run is not wasted. The request totals say
how close the tracker came. Each request opens at most one new key, so the
tracker cannot overflow while all peers together start fewer than
65,536 / 330, about 199 requests per second (an entry lives up to
330 seconds, Design, part 4). The bounds are also revisited if the total
stays above 180 per second for a span, which leaves a margin of about 10 %
below that ceiling. The rule is a total across
peers and does not assume a number of sync peers; `peers_with_requests` and
`max_requests_per_peer` show how the total is spread.

Run the build for three days on `bench-1` and on `mainnet-canary`, both with
the same configuration as before the deploy. The counters do not change what
the node does, so the staking caution of the test-bench playbook is not
triggered. The playbook says canary and bench nodes "should be unstaked, or
staked only with an amount that is acceptable to lose"; `mainnet-canary` is
run on those terms, as for any other build.

For GSOC traffic the held counter and the same-peer counter are not directly
comparable. `repeat_held_total` keys on (SOC address, batch ID, stamp hash),
as `Reserve.put` does, while the tracker keys on the identity address, which
also covers the wrapped chunk. Two GSOC messages under one SOC address with
the same stamp would be one key for the held counter and two for the
tracker. The report therefore does not read one counter as a share of the
other for single-owner chunks.

Both repeat histograms include entries with zero repeats, so on a node that
receives new data their p50 and p99 will mostly be 0. `measurement.md` must
therefore also give the distribution of entries with at least one repeat,
computed from the same buckets with the 0 bucket removed (the count in the
bucket at 0 subtracted from every cumulative bucket count), so that #970 and
#971 do not read a threshold of 0 or 1 from the full distribution.

**Table: what the 3-day report gives per node**

| Signal | Source | Reported as |
|---|---|---|
| Repeats already in the reserve | `bee_pushsync_repeat_held_total` | rate per second, and as a share of `bee_pushsync_storer` |
| Same-peer repeats | `bee_pushsync_repeat_same_peer_total` | rate per second |
| Repeats per peer and chunk | `bee_pushsync_repeats_per_peer_chunk`; the exact maximum from `max_repeats_per_peer_chunk` in the pushsync summary line | the share of entries with zero repeats; p50 and p99 over all entries and over entries with at least one repeat, per day, from the histogram; maximum per day from the summary lines |
| Want self below the radius | `bee_pushsync_want_self_out_of_radius_total` | rate, and share of `bee_pushsync_storer` |
| Receipts signed | `bee_pushsync_receipts_signed_total` | rate |
| Offered and wanted per request | the two pullsync histograms | p50, p99, maximum, and the share of requests with nothing wanted |
| Offer wait | `bee_pullsync_offer_build_seconds` | p50, p99 |
| Lookup cost on a disk-backed reserve | `bee_localstore_method_calls_duration{component="reserve", method="ReserveContains"}` | the mean per day from `_sum / _count`, next to the same figure for `method="ReserveHas"`. Not p50 or p99: the series uses the Prometheus default buckets (`pkg/storer/metrics.go:77-85`), whose lowest bound is 5 ms, so `histogram_quantile` would report about 2.5 ms and 5 ms for a lookup of a few microseconds. The benchmarks in Design, part 5 remain the gate |
| Range repeats | `bee_pullsync_requests_same_range_total` and `bee_pullsync_range_repeats_per_peer_range`; the exact maximum from `max_repeats_per_peer_range` in the pullsync summary line | rate; the share of entries with zero repeats; p50 and p99 per peer and range over all entries and over entries with at least one repeat, from the histogram; maximum from the summary lines |
| Range repeats per peer | the pullsync Info line | the five highest per report, normalised by `span`, maximum over the 3 days |
| Inbound stream high water | `bee_libp2p_inbound_streams_per_peer_high_water` (#638), scraped every 15 s | `max_over_time` per day and over the 3 days |
| Tracker overflow | the two dropped counters | total; any value above zero is reported with the time it happened |
| Memory | process resident memory before and after the deploy | difference, against the 14.8 MB estimate; context only, because resident memory moves with the reserve, caches and the garbage collector. The fill-and-churn test (Design, part 4) is the gate |

Counters and histograms are sampled every 15 minutes, which loses nothing
while the node runs because they only grow; rates are given per day with the
spread over the three days. A restart resets them: the increments between the
last sample and the restart are lost, and `rate()` treats the drop to zero as
a counter reset rather than a negative rate. The inbound stream high water is
different: it is a gauge that
`streamHighWater.take()` resets on every 30 s scan
(`pkg/p2p/libp2p/streamlimits.go:576-587`, called from `streamwatch.go:100`),
so a 15-minute sample would miss most peaks. It is scraped every 15 s, half
the scan interval, so that no scan's value falls between two scrapes, and the
report gives `max_over_time` of that series. The #638 Info line `peer passed
an inbound stream threshold or limit` is not used for the maximum, because it
names only peers above 256 streams or at a limit. The report goes into
`measurement.md` (method) and `results.md` (numbers) next to this spec. Node
names stay as role names
(rule 10); peers named in the Info lines are summarised as counts, not listed.

**A negative result** is any of:

- the honest distributions on `bench-1` (with the honest-traffic baseline of
  #968) and the flood distributions overlap, so that no count per peer and
  chunk, or per peer and range, separates them; then #970 and #971 need a
  different signal and say so;
- a counter stays at zero on a node whose debug log shows the pattern it should
  count; then the counting point is wrong and is fixed before any threshold is
  taken from it;
- the dropped counters grow on an ordinary node, which makes the histograms an
  undercount; then the bound is revisited first.

## Rollout and rollback

The counters ship in the next build and are always on; there is nothing to turn
on. Rollback is the previous build: the new series and the Info lines
disappear, and nothing else changes, because nothing else changed.

## Upstream portability

All of it ports to upstream Bee v2.8.4. The pushsync and pullsync handlers have
the same structure there (code: `upstream/v2.8.4` `pkg/pushsync/pushsync.go`
has the same `ErrWantSelf` case and `skiplistDur`); upstream would need the
`ReserveContains` method (upstream's `ReserveHas` has no concurrency bound, so
it could call `ReserveHas` directly), the small tracker package and the metric
definitions. Three anchor points in this spec are wasp changes that upstream
does not have: the bin check (#643) and `waiting.register` (#640) in the
pullsync handler, between which the same-range counter sits, and
`ReservePutVerified` (#810), which the order argument in Design, part 1
names. A port places the same-range counter right after the request is read
and before `makeOffer` (`upstream/v2.8.4` `pullsync.go:183`), keeps the
reserve check right before `validStamp`, and reads the order argument with
upstream's `ReservePutter().Put` (`pushsync.go:268`) in place of
`ReservePutVerified`. Nothing else depends on other wasp changes.

## To check during implementation

- That the histogram buckets cover what the bench shows in the first hour; if
  most observations fall in the last bucket, the buckets are widened before the
  3-day run, and the change is recorded in `measurement.md`.
- That no existing test reads the `method="ReserveHas"` series in a way that
  pushsync tests now change (they should not, since pushsync calls
  `ReserveContains`).
- The exact field names of the Info lines, kept in `lower_snake_case` as
  `CODING.md` requires.
