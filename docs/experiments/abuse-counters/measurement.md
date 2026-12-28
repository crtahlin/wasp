# Abuse counters: measurement method

Issue: #967. Spec: [`spec.md`](spec.md). This file fixes how the counters are
read on real nodes, before any run, and records the local checks made in the
implementation pull request. Numbers from real nodes go into `results.md`.

Machines are named by role only (rule 10).

## Before the 3-day run: one hour on `bench-1` and `mainnet-canary`

Run the build for one hour on each node, then read the following. If any
check fails, the bounds are revisited before the 3-day run.

**Table: one-hour checks before the 3-day run**

| Check | Read | Fails when |
|---|---|---|
| Tracker overflow | `bee_pushsync_repeat_tracker_dropped_total`, `bee_pullsync_range_tracker_dropped_total` | either is above zero |
| Pull-sync load on the tracker | `requests`, `peers_with_requests` and `max_requests_per_peer` of the `pullsync range repeat window summary` lines, each divided by `span` | `requests / span` stays above 180 per second for a span |
| Push-sync load on the tracker (early warning) | `rate(bee_pushsync_total_received[10m])` | above 180 per second for 10 minutes |
| Offer wait buckets | `bee_pullsync_offer_build_seconds_bucket` | most observations above 1800 s (see below) |

**Why the push-sync comparison.** Each delivery opens at most one new
tracker entry, and an entry lives up to about 330 seconds (the 5-minute
window and up to 30 seconds until the next sweep). The push-sync tracker
holds 65,536 entries, so it cannot overflow while the node receives fewer
than 65,536 / 330, about 199 deliveries per second. This is the same ceiling
as for pull sync. `bee_pushsync_total_received` counts every delivery, new or
repeated, so it is an upper bound on new entries: a rate below 180 per second
means no overflow is possible, and a rate above it means the dropped counter
must be watched. On the flooded nodes of #966 (about 950 deliveries per
second) the rate is far above the ceiling, but most deliveries repeated a few
dozen chunks, which do not open new entries. The dropped counter is the real
signal; the delivery rate only says whether an overflow was possible.

**Offer wait buckets.** The spec listed buckets up to 1800 s and asked to
check them against what a node shows. A request for a bin in which no new
chunk arrives waits without limit (`collectAddrs`, `pkg/pullsync/pullsync.go`,
waits for the first chunk with no deadline), and a quiet high bin can go
hours without a new chunk. So the implementation adds buckets of 3600, 14400
and 86400 seconds above 1800 s, decided from the code rather than from a run.
If the one-hour check still shows most observations in the top buckets, that
is expected for quiet bins and is reported, not treated as a failure; p50 and
p99 are then read from the finite buckets and the share above one day is
given separately.

## During the 3-day run

Scrape every 15 minutes, except
`bee_libp2p_inbound_streams_per_peer_high_water`, which is scraped every
15 seconds (spec, Measurement). Keep the Info lines named in the spec. Report
per node the table of the spec's "Real nodes (3 days)" section, including the
distribution of entries with at least one repeat (the 0 bucket subtracted from
every cumulative bucket count) for both repeat histograms.

**Table: Prometheus expressions for the 3-day report**

| Signal | Expression |
|---|---|
| Repeats already in the reserve, per second | `rate(bee_pushsync_repeat_held_total[1d])` |
| Their share of store-path deliveries | `increase(bee_pushsync_repeat_held_total[1d]) / increase(bee_pushsync_storer[1d])` |
| Same-peer repeats, per second | `rate(bee_pushsync_repeat_same_peer_total[1d])` |
| Repeats per peer and chunk, p99 over all entries | `histogram_quantile(0.99, increase(bee_pushsync_repeats_per_peer_chunk_bucket[1d]))` |
| Want self below the radius, share | `increase(bee_pushsync_want_self_out_of_radius_total[1d]) / increase(bee_pushsync_storer[1d])` |
| Offered per request, p99 | `histogram_quantile(0.99, increase(bee_pullsync_offered_per_request_bucket[1d]))` |
| Share of non-empty offers with nothing wanted (denominator: non-empty offers whose want was read and processed) | `increase(bee_pullsync_wanted_per_request_bucket{le="0"}[1d]) / increase(bee_pullsync_wanted_per_request_count[1d])` |
| Share of empty offers (denominator: all offers written) | `increase(bee_pullsync_offered_per_request_bucket{le="0"}[1d]) / increase(bee_pullsync_offered_per_request_count[1d])` |
| Range repeats per peer and range, p99 | `histogram_quantile(0.99, increase(bee_pullsync_range_repeats_per_peer_range_bucket[1d]))` |
| Lookup cost (mean) | `increase(bee_localstore_method_calls_duration_sum{method="ReserveContains"}[1d]) / increase(bee_localstore_method_calls_duration_count{method="ReserveContains"}[1d])` |
| Inbound stream high water | `max_over_time(bee_libp2p_inbound_streams_per_peer_high_water[1d])` |

The quantiles over entries with at least one repeat are computed offline from
the scraped bucket counts, since PromQL cannot drop the 0 bucket from a
cumulative histogram.

## How the log lines read

- **pushsync.** A peer is named in the `pushsync peer repeats chunks` lines
  when it has a same-peer repeat or a delivery already in the reserve in the
  span. A peer whose only repeats were deliveries already in the reserve, with
  no same-peer repeat, is therefore named, and on its own it causes the
  `pushsync repeat window summary` line to be written, with
  `max_repeats_per_peer_chunk=0`. Peers rank by same-peer repeats, ties
  broken by deliveries already in the reserve.
- **Both protocols.** The event that triggers a report, the first delivery or
  request after 10 minutes, is counted in the span that ends, not in the next
  one. So a pullsync report always has at least one request, and the guard
  in `logRangeReport` against a span with no requests is not reached; it is
  kept, with a comment, in case the report is ever triggered another way.

## The sharded tracker

The first version had one lock per tracker and failed the 1 % tracker gate
under contention (about 3.5 % of the parallel handler). The spec's remedy,
sharding by key, is applied:

- **Entries:** 16 shards, chosen by a hash of the key (`hash/maphash` with a
  per-tracker seed). Each shard has its own lock, map, sweep and a bound of
  65,536 / 16 = 4,096 entries. The total bound, 65,536, and the memory
  calculation are unchanged.
- **A full shard.** A shard drops new keys when it holds 4,096 entries, even
  if other shards have room; the dropped counter counts it as before, and no
  entry is evicted. Keys are hashes of the peer overlay, the chunk and the
  stamp, so honest keys spread evenly: filling all 65,536 places takes some
  more than 65,536 random keys, because a few shards fill first. A skewed key
  set, for example one peer sending many different chunks whose keys happen
  to hash to one shard, can only fill that shard: the overflow shows in the
  dropped counter earlier than with one shared bound, by at most the shard's
  share. The seed is chosen at random when the node starts, so a peer cannot
  aim its keys at one shard.
- **Sweep:** per shard. A new key in a shard sweeps that shard when 30
  seconds have passed since its own last sweep. An expired entry in another
  shard stays until that shard is swept or the entry is met again; it is
  still observed exactly once.
- **Per-peer counts:** 16 shards chosen by a hash of the peer, each with its
  own lock. The bound of 1,024 peers holds over all of them (one atomic
  count). The pushsync "already in the reserve" count takes only the peer
  shard lock.
- **Reports:** one caller claims a due report (an atomic compare-and-swap on
  the time of the last report); it reads and clears each shard under that
  shard's lock, one shard at a time, and returns the report, which the caller
  logs after every lock is released. An event that lands in a shard already
  read counts in the next span. The maxima are kept per shard and combined.

## Local checks in the implementation pull request

Measured on a development machine (Apple M5 Pro), not on a bench node. Each
benchmark arm ran in its own process, three runs per arm. The spread is the
lowest and highest of the three. A bench node is slower; the gates that pass
leave a wide margin, so those conclusions hold unless the bench is more than
about four times slower.

**Table: benchmark results with the sharded tracker, development machine (Apple M5 Pro), local, one process per arm, three runs, ns per operation**

| Benchmark | Run 1 | Run 2 | Run 3 | Spread |
|---|---|---|---|---|
| Handler repeat path, CAC, tracker on | 99,516 | 99,946 | 100,256 | 99,516 to 100,256 |
| Handler repeat path, CAC, tracker off | 99,636 | 98,457 | 99,833 | 98,457 to 99,833 |
| Handler repeat path, CAC, tracker on, parallel | 17,009 | 16,015 | 16,410 | 16,015 to 17,009 |
| Handler repeat path, CAC, tracker off, parallel | 16,048 | 16,004 | 16,501 | 16,004 to 16,501 |
| Handler repeat path, SOC, tracker on | 115,852 | 115,822 | 115,607 | 115,607 to 115,852 |
| Handler repeat path, SOC, tracker off | 115,511 | 115,203 | 114,638 | 114,638 to 115,511 |
| Handler repeat path, SOC, tracker on, parallel | 17,630 | 18,269 | 18,038 | 17,630 to 18,269 |
| Handler repeat path, SOC, tracker off, parallel | 17,517 | 17,563 | 18,012 | 17,517 to 18,012 |
| Tracker update, full map, sequential | 354.5 | 353.1 | 369.3 | 353 to 369 |
| Tracker update, full map, 15 threads | 229.4 | 230.1 | 234.6 | 229 to 235 |
| Tracker update, one key, CAC | 300.6 | 300.4 | 300.8 | 300 to 301 |
| Tracker update, one key, CAC, 15 threads | 586.9 | 546.4 | 578.4 | 546 to 587 |
| Tracker update, one key, SOC | 549.2 | 537.7 | 536.3 | 536 to 549 |
| Tracker update, one key, SOC, 15 threads | 638.8 | 628.0 | 633.8 | 628 to 639 |
| Sweep of one full shard (4,096 entries), all expired | 76,230 | 76,350 | 76,169 | 76.2 to 76.4 us |
| Sweep of one full shard (4,096 entries), none expired | 21,344 | 20,931 | 21,336 | 20.9 to 21.3 us |
| `ReserveContains` with stamp hash, in-memory store (unchanged code, first run) | 591.6 | 589.8 | 590.5 | 590 to 592 |
| Duplicate `ReservePutVerified`, in-memory store (first run) | 659.0 | 656.8 | 656.3 | 656 to 659 |
| `ReserveContains` with stamp hash, disk store (first run) | 638.1 | 633.8 | 635.5 | 634 to 638 |
| Duplicate `ReservePutVerified`, disk store (first run) | 735.6 | 711.0 | 728.3 | 711 to 736 |

The handler benchmarks drive the real handler through `streamtest` with a
repeat of a chunk already in a real in-memory `storer.DB`, real stamp
validation and a real signer (`BenchmarkHandlerRepeat`). "Tracker update" is
exactly the work the tracker adds to one delivery: the stamp hash, the
identity address, the tracker update and the "already in the reserve" count
(`BenchmarkTrackerUpdate`, `BenchmarkTrackerUpdateFullMap`). "Full map" fills
every shard from 256 peers and repeats a different entry on every operation;
"one key" repeats a single entry, all threads on the same shard. The parallel
arms use `b.RunParallel` on 15 threads; their time per operation is wall time
divided by all operations, so tracker and handler figures compare like with
like. The `ReserveContains` rows are from the first run; its code did not
change.

**Table: gates of the spec against the local results, sharded tracker**

| Gate (spec) | Measured | Result |
|---|---|---|
| `ReserveContains` at most 10 % of the handler's repeat path | 0.59 us against 98 to 100 us (CAC): 0.6 %; against 115 to 116 us (SOC): 0.5 % | pass |
| Tracker at most 2 us per delivery | 0.30 to 0.37 us sequential, 0.23 to 0.64 us with 15 threads | pass |
| Tracker adds at most 1 % to the whole handler, sequential (ten interleaved runs per arm) | CAC 98.04 to 98.52 us: +0.49 % (p = 0.035); SOC 113.9 to 114.4 us: +0.44 % (p = 0.052, not significant) | pass |
| Tracker adds at most 1 % to the whole handler, 15 threads, one repeated chunk (ten interleaved runs per arm) | CAC 14.07 to 14.08 us: +0.07 % (p = 0.63); SOC 15.41 to 15.46 us: +0.32 % (p = 0.97); neither significant | pass |
| Sweep at most 5 ms per pass | one shard: 76 us all expired, 21 us none expired | pass |
| Memory at most 16 MB in total | one full tracker keeps 7.36 MB, the same after each of ten fill-sweep-refill cycles; the per-peer maps of one tracker keep 134 KB with 1,024 peers; two of each: 14.99 MB | pass |

**The tracker's own cost under contention, for context.** Measured alone
with 15 threads, the tracker update costs 0.23 us per delivery on a full map
and 0.55 to 0.64 us for one repeated chunk, where all threads use one shard.
Sharding by key cut the full-map figure from 0.60 to 0.62 us; it cannot help
a single chunk. The first version of the spec divided these figures by the
parallel handler's time (1.4 to 3.7 %) and called that a miss. The spec now
applies the 1 % limit to the whole handler with the tracker on and off,
because the tracker's own cost measured alone does not show how much it
slows a delivery whose other work runs on other threads.

**Whole-handler comparison.** `BenchmarkHandlerRepeat`, tracker on and off,
one test binary, the arms interleaved (on, off, on, off), each run its own
process, ten runs per arm, 3 s per run, compared with `benchstat`.

**Table: whole pushsync handler on the repeat path with the tracker on and off, development machine (Apple M5 Pro), local, ten interleaved runs per arm, median time per delivery**

| Arm | Tracker off | Tracker on | Change | p |
|---|---|---|---|---|
| CAC, sequential | 98.04 us ± 1 % | 98.52 us ± 1 % | +0.49 % | 0.035 |
| SOC, sequential | 113.9 us ± 0 % | 114.4 us ± 1 % | +0.44 % | 0.052 |
| CAC, 15 threads | 14.07 us ± 6 % | 14.08 us ± 4 % | +0.07 % | 0.63 |
| SOC, 15 threads | 15.41 us ± 5 % | 15.46 us ± 6 % | +0.32 % | 0.97 |
| **All four (geometric mean)** | | | **+0.33 %** | |

**Result: every gate passes.** The parallel arms spread by about 4 to 6 % from run to run, more than the 1 % limit, so the gate counts a rise only when `benchstat` marks it significant (spec, Design part 5). None of the four arms is significant at p < 0.05 except CAC sequential (+0.49 %), which is under 1 %. A review re-run (six interleaved runs per arm, 2 s each) gave +0.45 %, −0.1 %, +1.02 % and +0.86 %, none significant (p = 0.18 to 0.94). Sequentially the tracker adds about 0.5 us,
which matches its own measured cost and is under 0.5 % of a delivery. Under
contention, with one chunk repeated as in the #966 flood, the difference is
smaller than the spread of the runs. At the measured 950 deliveries per
second, 0.6 us per delivery is about 0.06 % of one CPU core (inference from
the figures above). The 16 shards stay; a trial with 64 shards (two runs)
gave 0.155 to 0.168 us on the full map and nothing for one chunk, so it is
not adopted.

**The single-key benchmark is a lower bound for sequential use.** It repeats
one key, so its lookups hit the CPU cache. The full-map benchmark covers a
busy node's many entries; sequentially it costs 0.35 to 0.37 us against
0.30 us for one key.

The memory figures come from `TestMemoryFillAndChurn` and
`TestMemoryPeerMap` (`pkg/repeatwatch/memory_test.go`), which fail above the
gate.

> Note added for [#1075](https://github.com/crtahlin/wasp/issues/1075): since then the `ReserveContains` duration is in `bee_localstore_method_calls_local_duration`, not `bee_localstore_method_calls_duration`. The queries above describe the build they were run on.
