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
| Share of offers with nothing wanted | from the 0 bucket of `bee_pullsync_wanted_per_request_bucket` against `bee_pullsync_offered_per_request_count` |
| Range repeats per peer and range, p99 | `histogram_quantile(0.99, increase(bee_pullsync_range_repeats_per_peer_range_bucket[1d]))` |
| Lookup cost (mean) | `increase(bee_localstore_method_calls_duration_sum{method="ReserveContains"}[1d]) / increase(bee_localstore_method_calls_duration_count{method="ReserveContains"}[1d])` |
| Inbound stream high water | `max_over_time(bee_libp2p_inbound_streams_per_peer_high_water[1d])` |

The quantiles over entries with at least one repeat are computed offline from
the scraped bucket counts, since PromQL cannot drop the 0 bucket from a
cumulative histogram.

## Local checks in the implementation pull request

Measured on a development machine (Apple M5 Pro), not on a bench node. Each
benchmark arm ran in its own process, three runs per arm. The spread is the
lowest and highest of the three. A bench node is slower; the gates leave a
wide margin, so the conclusions hold unless the bench is more than about
four times slower.

**Table: benchmark results, development machine (Apple M5 Pro), local, one process per arm, three runs, ns per operation**

| Benchmark | Run 1 | Run 2 | Run 3 | Spread |
|---|---|---|---|---|
| Handler repeat path, CAC, tracker on | 101,071 | 99,376 | 102,467 | 99,376 to 102,467 |
| Handler repeat path, CAC, tracker off | 99,051 | 99,091 | 101,725 | 99,051 to 101,725 |
| Handler repeat path, CAC, tracker on, parallel | 17,501 | 17,342 | 17,305 | 17,305 to 17,501 |
| Handler repeat path, CAC, tracker off, parallel | 17,274 | 17,566 | 17,377 | 17,274 to 17,566 |
| Handler repeat path, SOC, tracker on | 124,951 | 120,879 | 118,729 | 118,729 to 124,951 |
| Handler repeat path, SOC, tracker off | 119,650 | 121,099 | 118,517 | 118,517 to 121,099 |
| Handler repeat path, SOC, tracker on, parallel | 18,863 | 19,016 | 19,533 | 18,863 to 19,533 |
| Handler repeat path, SOC, tracker off, parallel | 18,687 | 18,544 | 19,036 | 18,544 to 19,036 |
| Tracker update, CAC | 288.8 | 285.2 | 290.8 | 285 to 291 |
| Tracker update, CAC, parallel | 552.6 | 564.6 | 553.0 | 553 to 565 |
| Tracker update, SOC | 523.9 | 524.4 | 525.4 | 524 to 525 |
| Tracker update, SOC, parallel | 678.6 | 678.3 | 684.1 | 678 to 684 |
| `ReserveContains` with stamp hash, in-memory store | 591.6 | 589.8 | 590.5 | 590 to 592 |
| Duplicate `ReservePutVerified`, in-memory store | 659.0 | 656.8 | 656.3 | 656 to 659 |
| `ReserveContains` with stamp hash, disk store | 638.1 | 633.8 | 635.5 | 634 to 638 |
| Duplicate `ReservePutVerified`, disk store | 735.6 | 711.0 | 728.3 | 711 to 736 |
| Sweep of 65,536 entries, all expired | 1,120,303 | 1,212,169 | 1,151,908 | 1.12 to 1.21 ms |
| Sweep of 65,536 entries, none expired | 353,925 | 367,252 | 366,688 | 0.35 to 0.37 ms |

The handler benchmarks drive the real handler through `streamtest` with a
repeat of a chunk already in a real in-memory `storer.DB`, real stamp
validation and a real signer (`BenchmarkHandlerRepeat`). "Tracker update" is
exactly the work the tracker adds to one delivery: the stamp hash, the
identity address, the tracker update and the second lock for the "already in
the reserve" count (`BenchmarkTrackerUpdate`). The parallel arms use
`b.RunParallel` on 15 threads; their time per operation is wall time divided
by all operations.

**Table: gates of the spec against the local results**

| Gate (spec) | Measured | Result |
|---|---|---|
| `ReserveContains` at most 10 % of the handler's repeat path | 0.59 us against 99 to 102 us (CAC): 0.6 %; against 119 to 125 us (SOC): 0.5 % | pass |
| Tracker at most 2 us per delivery | 0.29 us (CAC), 0.52 us (SOC); 0.55 and 0.68 us with 15 threads contending | pass |
| Tracker at most 1 % of the handler time | from the direct measurement: 0.29 / 99 = 0.3 % (CAC), 0.52 / 119 = 0.4 % (SOC). The handler A/B difference (CAC +1.0 us, SOC +1.8 us sequential; CAC 0.0 us, SOC +0.4 us parallel) is smaller than the spread of the three runs of either arm, so the A/B comparison cannot resolve 1 % and neither confirms nor refutes it | pass, on the direct measurement |
| Sweep at most 5 ms | 1.12 to 1.21 ms all expired, 0.35 to 0.37 ms none expired | pass |
| Memory at most 16 MB in total | one full tracker keeps 7.35 MB, the same after each of ten fill-sweep-refill cycles; one full per-peer map keeps 132 KB; two of each: 14.96 MB | pass |

The memory figures come from `TestMemoryFillAndChurn` and
`TestMemoryPeerMap` (`pkg/repeatwatch/memory_test.go`), which fail above the
gate.
