# Latency-aware peer selection for retrieval

Status: proposal, 2026-11-18. Nothing here is implemented. Issues: [#841](https://github.com/crtahlin/wasp/issues/841) (selection, W1) and [#842](https://github.com/crtahlin/wasp/issues/842) (pruning, W2). The usual order follows: merged spec, code with tests, review, merge. Measurement setup, metrics and success criteria are for the implementer and the spec; section W3 only records why the European benches cannot show the effect. The wire surface is not touched (rule 6): every change is in how this node chooses among peers it is already connected to, and which peers it keeps.

## Why

Swarm's storers (the full nodes that store the chunks of their address neighbourhood) sit in Europe: on 2026-11-16, 97.5% of the 4,347 reachable full nodes were in Germany, Finland, the Netherlands and France (source: the swarmscan dump of 2026-11-16, as recorded in #841; the total of 4,347 is not recorded in #841 or #842). A node in another region fetches almost every chunk across an intercontinental link. Running more full nodes in that region does not change this for the other nodes there, because a Bee node chooses the peer it asks by address distance, after a filter for health and reachability (see the next two sections). Latency enters only through that health filter. This proposal makes a node prefer a lower-latency peer when that costs no routing progress, so that full nodes in a region start serving each other from their caches. No gateway, no pinning, no new protocol.

Terms used below:

- **Proximity order (PO)** between two 32-byte addresses is the number of leading bits they share. Higher is closer.
- A **bin** holds this node's connected peers with one proximity order to this node. Bin 0 holds the peers that differ in the first bit, so half the network is eligible for bin 0.
- A **shallow bin** is a bin below the node's depth (kademlia's depth is, roughly, the proximity order from which the node keeps a connection to every peer it knows; the bins at and above it form its neighbourhood). The node keeps only some of the eligible peers there: it stops dialling at `defaultSaturationPeers = 8` and prunes above `defaultOverSaturationPeers = 18` (`pkg/topology/kademlia/kademlia.go:65-66`).
- The **XOR distance** between two addresses is their bitwise exclusive or, read as a number; smaller is closer.
- The **closest peer** for a chunk is what stock `Kad.ClosestPeer` returns (`kademlia.go:1509-1560`). It is not the closest connected peer overall. It walks the bins from bin 0 upward (`EachConnectedPeerRev`, `kademlia.go:1574-1582`; `PSlice.EachBinRev`, `pkg/topology/pslice/pslice.go:106-126`), keeps the peer with the smallest XOR distance to the chunk (`peer.Closer`, `kademlia.go:1537`), and, once it has any candidate, stops at the first peer in a bin deeper than this node's own proximity order to the chunk (`if bin > prox && !closest.IsZero()`, `kademlia.go:1520` and `1528`). So it searches bins 0 up to that proximity order only. Peers in that one bin are closer to the chunk than this node; peers in shallower bins are farther. When that bin is empty, stock returns a shallower peer, farther from the chunk than this node, and on a forwarder the request then returns not found (see W1). Checked with a scratch test, not committed: with this node's address starting 0x00, peers starting 0x80, 0x40, 0x10 and 0x04, and a chunk starting 0x24 (rest of each address zero), stock returned 0x40, proximity order 1 to the chunk and not closer than this node, while 0x04, proximity order 2, is closer than this node by XOR distance.
- A **forwarder** is a peer that does not hold a chunk and asks the next closer peer on the requester's behalf. With `cache-retrieval` on (the default), a forwarder stores every chunk it forwards in its cache (`pkg/retrieval/retrieval.go:802`, "cache the request last").
- **Latency EWMA** (exponentially weighted moving average) is the smoothed response time of a peer that kademlia's metrics collector already records (`im.PeerLatency`, `kademlia.go:1610-1611`) and shows in the topology API as `latencyEWMA`. Today nothing reads it to make a decision. Its only input is the duration of `salud`'s status-snapshot request to the peer (`pkg/salud/salud.go:152-157` and `238`). That duration includes the time the peer takes to build the snapshot, not only the network round trip, and a failed request is recorded with its duration, up to the 10 s request timeout (`salud.go:29`). It is updated once per `salud` cycle, so about every 5 minutes plus the time the cycle itself takes, once the cycle has backed off (`salud.go:31`, `104-115`). W1 and W2 below would therefore use the same input as `salud`'s health filter, so the two decisions are correlated; see the health risk under W4.
- An **unrecorded peer** is one without a latency record. `PeerLatency` treats a stored value of 0 as no record (`pkg/topology/kademlia/internal/metrics/metrics.go:113-115`), and the value is not persisted: only the fields at `metrics.go:154-159` are. So a newly connected peer, regional peers included, and every peer after a restart, has no record until the next `salud` cycle.
- A peer is **healthy** when the `salud` service decides so. Every cycle `salud` requests a status snapshot from every connected peer, measures how long the reply takes, and discards replies from peers of a different mode (`salud.go:143-163`); a peer's mode is full, light or ultra-light, as it reports in its snapshot. A peer is unhealthy when any of these holds (`pkg/salud/salud.go:226-238`): its committed depth (the storage depth the peer reports in its snapshot) is more than 2 below the network radius (the most common committed depth among the peers that replied, `salud.go:316-333`); its reply took longer than the 40th percentile of all replies (`DefaultDurPercentile = 0.4`, so roughly the slowest 60% of peers are unhealthy by this rule alone; see the next section for the exact cut); it reports fewer connected peers than the 80th-percentile threshold; or its batch commitment (the total capacity of all postage batches the peer knows of, as it reports it; `pkg/postage/batchstore/store.go:231`) differs from the most common value (`salud.go:336`). A failed status request also marks the peer unhealthy.
- A peer is **reachable** when libp2p's reachability check says it can be dialled from the public internet (`ReachabilityStatusPublic`). A peer behind NAT or a firewall is "private": it can only connect outward. It still serves and forwards chunks on the connection it opened to us.

## What salud already does with latency

The `salud` service already filters peers by response time, so latency is not new to the client. The first cycle runs when the node's warm-up stabilisation completes; after each cycle `salud` waits 10 s, doubling up to 5 minutes (`salud.go:91-115`). Each cycle it requests a status snapshot from every connected peer, discards replies from peers of a different mode (`salud.go:143-163`), and marks roughly the slowest 60% unhealthy by the duration rule alone. The exact cut: the threshold is the duration at index `int(n * 0.4)` of the n replies sorted fastest first, and a peer is healthy by this rule when its duration is not above it, so about 40% of peers plus one stay healthy (`salud.go:228`, `293-301`). The depth, connection-count and batch-commitment rules listed under the terms above apply as well. Retrieval prefers healthy peers, so a remote node already sends most first attempts to roughly the faster 40% of its peers. The final choice within that set is still by address distance, with the bin cutoff described under "closest peer" above. A likely explanation for Table 1's last row below, derived from the code and not measured or recorded anywhere: the European storer and the Mumbai neighbour are both healthy, and the European one is the one stock selection returns. The spec must state how the new rule and the salud rule interact, for example whether a healthy set that is all regional turns the preference into "regional only".

## What the stock client does

1. **Choosing whom to ask.** `retrieval.closestPeer` (`pkg/retrieval/retrieval.go:677-707`) asks kademlia for the closest peer that is reachable and healthy; if none, reachable; if none, any. Within each filter the choice follows the stock rule under "closest peer" above: smallest XOR distance among the bins up to this node's own proximity order to the chunk. Latency is not consulted. In wasp, an origin retrieval (one this node starts for its own API, not one it forwards) first tries preferred peers, such as content providers, when that feature is on, and only then falls back to `closestPeer` (`retrieval.go:194-204`, `232`). All line numbers in this document are wasp's current ones.
2. **Retrying.** The requesting node starts a second request to the next closest peer after 1 s if the first has not answered (`preemptiveInterval`, `retrieval.go:158` and `273-280`), and a forwarder does not retry preemptively. When the selected peer's proximity order to the chunk is at or above this node's storage radius (the proximity order within which a full node stores chunks), both an origin and a forwarder start up to 2 extra parallel requests to the next peers (`maxMultiplexForwards = 2`, `retrieval.go:180`, `273`, `476-484`). Every peer tried goes on the request's skip list, the peers excluded from later choices for this chunk (`retrieval.go:445-446`, `493`).
3. **Keeping connections.** Shallow bins fill with whichever eligible peers the node happened to learn about and dial. When a bin is over-saturated, `pruneOversaturatedBins` (`kademlia.go:830-906`, random pick at `890`) works slot by slot. A balanced slot is a part of the bin's address range, given by the next few address bits after the bin's own prefix (`commonBinPrefixes`, `balancedSlotPeers`, `kademlia.go:852`, `908`). In each slot it drops, in order: the first peer that the metrics collector has a record for and that is unhealthy; otherwise the last peer that has a record and whose reachability is not Public, Unknown included; otherwise a random peer from the slot (`kademlia.go:874-893`). Peers without a collector record are skipped by the first two steps. Latency is not consulted. Static peers are never pruned (wasp #291).

Measured consequences (a test host in India running six stock Bee 2.8.3 full nodes, 17 and 18 Nov 2026, curl on the same host against each node's local API and against the public gateway; each first-byte figure is the median of four runs, as recorded in #841; scripts in the swarm-regional-nodes project):

**Table 1. First byte for 5 to 200 KB objects, client on the same machine as the node, median of four runs**

| Path | Median first byte |
|---|---|
| Node in Mumbai, content not held (cold) | 1.4 to 2.2 s |
| Node in Mumbai, content in its cache (warm) | 0.017 to 0.043 s |
| Public gateway in Europe, from Mumbai | 1.0 s |
| Node B in Mumbai, right after connected node A in Mumbai cached the same content | 2.2 s (same as cold) |

**Table 2. Ranged download of one file (8 MB and 32 MB), same setup; the number of runs is not recorded in #841**

| Path | Throughput |
|---|---|
| Node in Mumbai, cold | 0.32 to 0.38 MB/s |
| Node in Mumbai, warm | 17 to 23 MB/s |
| Public gateway in Europe, from Mumbai | 1.7 to 2.6 MB/s |

The last row of Table 1 is the point: two full nodes in the same data centre, directly connected, do not help each other, even though node A holds every chunk about 0.2 ms away (an estimate for two nodes on one host; the measurement behind this figure is not recorded in #841 or #842). A likely reason, derived from the code and not measured: node B asks the peer that stock selection returns, which is in Europe.

A regional node is asked by a regional neighbour only when it is that neighbour's closest connected peer for the chunk. With 8 to 18 peers kept per shallow bin, out of about 2,000 eligible in bin 0 and about half as many in each deeper bin, a Mumbai node with 50 Mumbai peers available would still hold about two of them by chance, and would send an estimated 1 to 2% of its requests their way (estimate, not measured).

## Hypothesis

If a node prefers the lowest-latency peer among the peers that are equally close to a chunk, and keeps lower-latency peers when it prunes a full bin, then after a warm-up period a regional node will route a large share of its requests through regional peers, and those peers' caches will serve repeat requests at local speed. Cold requests cost the same as today, because the regional forwarder still has to reach Europe; the added hop is intra-region.

Two things make this cheap to try: the latency EWMA already exists per peer, and forwarders already cache what they forward.

## Proposed change

### W1. Selection: lowest latency among equally close peers

In `Kad.ClosestPeer`, or in a new method used only by retrieval, change the stock rule described under "closest peer" above to:

1. Compute the candidate set. Stock selection searches only bins 0 up to this node's own proximity order to the chunk (see "closest peer" above). A candidate set taken over all connected peers would also search the deeper bins that stock never searches, and would change routing for both origin and forwarder requests. The spec must choose one of two rules and state its routing effect:
   - **Keep the stock cutoff** (`bin > prox`, `kademlia.go:1528`). The candidates are the peers that pass the caller's filter in the bins stock searches and that share the highest proximity order to the chunk among them. Routing reaches the same bins as today; only the choice among equally close peers changes. When this node's own bin for the chunk is empty, the candidates are farther from the chunk than this node, and a forwarder returns not found, as stock does.
   - **Search the deeper bins too.** The candidates are the peers with the highest proximity order to the chunk among all connected peers that pass the filter. When this node's own bin for the chunk is empty, these are peers from deeper bins with the same proximity order to the chunk as this node; by XOR distance some are closer to the chunk than this node and some are farther. The "closer than self" check that stops forwarding loops compares full XOR distance, not proximity order (`closest.Closer(addr, s.addr)` at `pkg/retrieval/retrieval.go:699`; `Closer` at `pkg/swarm/swarm.go:141-144`; `DistanceCmp` at `pkg/swarm/distance.go:46-64`). So a forwarder (`allowUpstream` false) must restrict its candidates to peers closer to the chunk than this node by XOR distance, or the check returns not found (`retrieval.go:695-705`). With that restriction, a forwarder whose own bin is empty forwards where stock returns not found. An origin request (`allowUpstream` true, which skips the check) may keep the full set, and then asks peers in its neighbourhood that stock does not ask.

   Both routing effects are derived from reading the code and from the scratch test above, not measured.
2. Among the candidates, choose the peer with the lowest latency EWMA. How an unrecorded peer (see the terms above) ranks is an open question for the spec.
3. Preemptive retries, the extra parallel requests near the storage radius, and the skip list work as before: each next attempt, including the up to 2 parallel ones, goes to the best remaining candidate by the same rule.

Only retrieval uses the new rule. Push-sync keeps strict address distance, because an upload must reach the chunk's neighbourhood, and the saving on the last hop is not worth a change in where chunks land.

Setting: `retrieval-prefer-low-latency`, boolean, **default true** (operator decision, 2026-11-18, recorded in #841). With `false` the node runs the stock rule, and the mutation check for the whole change (the test that shows the change is what causes the effect) is that `false` reproduces the stock measurements. Rule 8 (measure first, expose second) still applies: the default of true is the operator's starting position, made before any measurement, and the spec must confirm or reverse it from the measurement before the change ships.

Possible later extension, not part of W1: allow a candidate one proximity order farther when its latency is lower by a margin. Measure W1 first; a slack setting is permanent surface and may not be needed.

### W2. Pruning: drop the slowest, not a random peer

In `pruneOversaturatedBins`, after the existing unhealthy-first and not-Public-second steps, replace the random pick with the peer with the highest latency EWMA in the balanced slot. The balanced slot structure stays, so address-space coverage inside the bin is unchanged; only which peer in the slot goes. Static peers stay excluded (wasp #291). How an unrecorded peer (see the terms above) ranks is an open question for the spec. Pruning it first would work against this part's goal, because newly connected regional peers are unrecorded until the next `salud` cycle; the stock pick is `rand.Intn` (`kademlia.go:890`).

This is the part that lets regional peers accumulate: today a Mumbai peer that happens to be connected is as likely to be pruned as any other.

Same setting as W1, or a second one if measurement shows the two parts should be switched separately. Rule 8 says measure first; if the two parts get separate settings, W3 suggests measuring the four combinations of the two.

### W3. Measurement: left to the implementer

How to measure, on what setup, and what counts as success are for the implementer and the spec (rule 8: measure first, expose second). One constraint is known now: bench-1 and bench-2 share one European host, so they cannot show the effect; the measurement needs a requester with peers at two latency levels, for example a wasp node in a region with stock full nodes of the same region among its peers. The case to look at is the one that is 2.2 s today: content fetched through a regional node different from the one that cached it. The option set to `false` must reproduce the stock figures. If W1 and W2 get separate settings, a suggested starting point is the four combinations of the two settings: both off, W1 only, W2 only, both on.

### W4. Risks to check in the spec

- **Clustering.** If every node in a region prefers regional peers, shallow bins could become regional, and a region that loses its link to Europe would also lose routing diversity. The balanced-slot rule bounds this: pruning changes which peer fills a slot, not how many slots exist per address range. The spec should state how many of the 8 to 18 peers per bin can end up regional and whether a floor of non-regional peers is needed.
- **Health interaction.** `salud` already marks roughly the slowest 60% of peers unhealthy by status-reply duration, so from a remote region the healthy set is biased toward faster peers already. W1 changes the choice within the healthy set; the spec should confirm that the two rules do not fight (for example, every regional peer being healthy and every European one not, which would turn W1 into "regional only"). The risk is larger because the latency EWMA and the `salud` duration rule share one input, the status-snapshot request duration, so a peer that is fast for one is fast for the other.
- **Latency signal.** The spec must define what the latency signal is and how fresh it must be. Today it is the status-snapshot duration, updated once per `salud` cycle and including the peer's time to build the snapshot (see the terms above). A status request that fails quickly is still recorded with its short duration (`salud.go:152-158`), so a failing peer can look fast. `salud` marks that peer unhealthy, but the "reachable" and "any" filter tiers of `closestPeer` admit unhealthy peers (`retrieval.go:683-688`), so a W1 choice in those tiers can pick it. The EWMA smoothing factor is 0.1 (`metrics.go:22`, `117`), so with cycles about 5 minutes apart the value follows changes slowly. The spec should also decide whether retrieval response times should feed it.
- **Load on regional peers (rule 8).** W1 moves forwarding load onto regional peers: upload bandwidth, cache churn (chunks evicted from their caches to make room) and accounting debt toward them. The spec must state this cost to the other nodes, not only the benefit to the requester.
- **Cache size.** The benefit is bounded by the regional peers' `cache-capacity` (default 1,000,000 chunks, about 4 GB). The swarm-regional-nodes project raises it on its nodes; no change here.
- **Accounting.** A forwarder pays the next hop and charges the requester as today; no change to prices or settlement.

## Relation to other wasp work

- [content-providers/passive-sharing.md](../content-providers/passive-sharing.md): relies on forwarders caching what they forward. This proposal increases how often a regional forwarder is used, so the two are complementary.
- [static-peer-pruning](../static-peer-pruning/spec.md) (#291): W2 keeps the static-peer exclusion.
- [kademlia-saturation-scaling](../kademlia-saturation-scaling/analysis.md) (#32): that finding argues against raising saturation limits; this proposal does not raise them. It changes which peers fill the existing slots.
- Upstream: the change is local to the node and compatible with stock peers. If W3 shows the effect, offer it upstream as an enhancement; it is not a defect.
