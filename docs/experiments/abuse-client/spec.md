# Bench abuse client and honest-traffic baseline

Issue: [#968](https://github.com/crtahlin/wasp/issues/968). Part of the hardening epic [#966](https://github.com/crtahlin/wasp/issues/966).
Type: experiment (bench tooling).
Used by: [#969](https://github.com/crtahlin/wasp/issues/969) (cheap answer to a repeat of a held chunk), [#970](https://github.com/crtahlin/wasp/issues/970) (per-peer repeat cap), [#979](https://github.com/crtahlin/wasp/issues/979) (widen the next-peer search on want-self), [#986](https://github.com/crtahlin/wasp/issues/986) (wait for the overdraft refresh), and later [#971](https://github.com/crtahlin/wasp/issues/971) and [#972](https://github.com/crtahlin/wasp/issues/972).
Runs next to: [#967](https://github.com/crtahlin/wasp/issues/967) (abuse counters in pushsync and pullsync), which supplies the node-side counters this tool's runs are read against.

## Terms

- **Target:** the one bench node the tool connects to and sends traffic to.
- **Identity:** one peer as the target sees it: its own secp256k1 key, overlay address and libp2p connection. The tool can run several identities at once.
- **Repeat:** a push-sync delivery of a chunk, with the same stamp, that the target has received before.
- **Shallow receipt:** a push-sync receipt whose signer is outside the chunk's neighbourhood. Bee v2.8.4's origin check is `po < r || po < receipt.StorageRadius`, where `po` is the proximity of the signer's overlay to the chunk and `r` is the origin's own storage radius (`checkReceipt`, `pkg/pushsync/pushsync.go` lines 666 to 690 at `v2.8.4`).
- **Strict-receipt origin:** an uploading node that treats a shallow receipt as a failure and pushes the chunk again. Bee v2.8.4 is one.
- **Want-self:** the push-sync forwarding path on which a node finds no closer peer and stores the chunk itself, whatever its storage radius.
- **AOR:** area of responsibility, the chunks at or above the node's storage radius in proximity to its overlay.
- Rules 2, 6, 7, 8, 9, 10 and 13 are those of `AGENTS.md`.

## Problem

A push flood reached mainnet on 16 December 2026. Bee v2.8.4 origins retried strict-receipt pushes, and a debug log of one flooded wasp node showed a few dozen chunks each delivered up to about 1,300 times in 2 minutes. On 220 staked wasp nodes, 55 received more than 50 push-sync deliveries per second and the busiest 800 to 1,560 per second; reserve puts succeeded for 70 to 90 % of deliveries while Pebble flushed 0 bytes, so the pushed chunks were already held (#979). One staked node missed a round because its reserve sample overran. The flood ended once Bee v2.8.5 was released.

The hardening items #969, #970, #979 and #986 are each accepted on a bench measurement (rule 7). None of them can be measured today, for two reasons:

1. **There is no way to produce the abusive patterns on the bench at a set rate.** The mainnet flood has ended, and waiting for another one is not a method. The patterns depend on how strict-receipt origins and forwarders behave, which an ordinary upload through the API does not reproduce: a wasp node uploading through its own API does not retry shallow receipts the way Bee v2.8.4 does.
2. **There is no honest-traffic baseline.** Each hardening item must show that honest traffic is unchanged. Without a baseline measured with the same method, "unchanged" has nothing to be compared with.

### How Bee v2.8.4 produces repeats (read in code, `v2.8.4`)

- `pusher` calls `PushChunkToClosest` for each chunk. On `ErrShallowReceipt` or `ErrOutOfDepthStoring` it retries the chunk up to `DefaultRetryCount = 6` times (`pkg/pusher/pusher.go` lines 68, 297 and 358).
- Each `PushChunkToClosest` is an origin `pushToClosest` with a budget of `maxPushErrors = 32` failed attempts (`pushsync.go` lines 57 and 393). A shallow receipt counts as a failed attempt: the first hop goes on the error skip list for 5 minutes and the next first hop is tried (`pushsync.go` lines 556 to 587). Up to two extra parallel pushes are added when the first hop is inside the chunk's neighbourhood (`maxMultiplexForwards`, line 519).
- Each first hop is a forwarder. A forwarder does not check receipts (line 554) and forwards to its own closest peer. When the target is the closest node any forwarder can reach, every one of those attempts arrives at the target.
- So one chunk from one v2.8.4 origin can reach the target up to 6 x 32 = 192 times, plus the parallel pushes, and every origin re-uploading the same content adds its own budget. When the target stores the chunk as want-self outside its AOR, every receipt it signs is shallow, and the budget is always spent in full.

## Hypothesis

A test-only client that connects to a bench node as one or more ordinary peers and speaks the existing protocols can produce, at a set rate and for a set time, the delivery patterns the target saw on mainnet. With it, each hardening item can be measured against two things: the same pattern with the item's setting off, and an honest-traffic baseline that the item must not move outside its spread.

## Design

### Where it lives, and why it cannot be part of the node binary

`docs/experiments/abuse-client/abuseclient/`, a `package main` of its own, built with `go build ./docs/experiments/abuse-client/abuseclient`. This follows the repository's existing pattern for test-only tools (`docs/experiments/storage-engine-eval/writebench`, `docs/experiments/lottery-fee-pricing/replay`). It is part of the main module, so it uses the node's own packages at the same commit, and `go build ./...`, `go test ./...` and `make lint` cover it.

It cannot reach the node binary: Go does not allow importing a `main` package, `cmd/bee` does not import anything under `docs/`, and every goreleaser build and package is built from `./cmd/bee` only. Nothing under `pkg/` changes.

### How it authenticates as a peer

Each identity is a real libp2p service built with `pkg/p2p/libp2p.New`, the constructor the node itself uses, with a fresh secp256k1 key, a random nonce, the overlay derived from them (`crypto.NewOverlayAddress`), and `FullNode: false`. It connects with `Service.Connect`, so the handshake, the signed bzz address, the stream headers and the protocol negotiation are the node's own code, not a copy. To the target, each identity is an ultra-light peer: a light peer with no chequebook.

Light identities are deliberate:
- a light peer is not added to the target's Kademlia table, so the target never forwards chunks to the tool, never pull-syncs from it and never gossips its address to other nodes. A full-node identity would do all three and would change what the target does with honest traffic;
- a light peer is admitted into a light slot without the bin saturation check that can refuse a full peer.

The cost is accounting. The target charges the origin for every receipt (`PrepareDebit` in the push-sync handler), at `(MaxPO - po + 1) x 10,000` units, where `po` is the proximity of the target's overlay to the chunk (`pkg/pricer`). A light peer's payment threshold is a tenth of a full peer's (1,350,000 units by default) and its time-based refresh is 450,000 units per second. A peer that passes the disconnect threshold is blocklisted, which would end a run. Each identity therefore:
- implements the receiving side of the **pricing** protocol, because the target's `ConnectIn` sends a payment threshold announcement and disconnects the peer if it cannot (`pkg/pricing/pricing.go` `init`), and records the announced threshold;
- pays its debt with the **pseudosettle** protocol once every 1.1 seconds (the target refuses two payments within the same second): it sends a `Payment` for its estimated debt plus a quarter of the threshold and subtracts the amount in the `PaymentAck` from the estimate. The target accepts at most the time allowance and at most the real debt (`peerAllowance`), so asking for more never over-pays, and the extra pays down a debit the estimate missed, such as one for a receipt lost to a stream error;
- keeps a **budget**: a push is sent only if the estimated debt, plus the price of the pushes in flight, plus this push's price, stays below the announced threshold. A push held back by the budget is counted as `skipped_budget`, not sent late.

The sustained rate per identity is therefore about 450,000 / price pushes per second, for example about 1.9 per second for chunks at proximity 8 to the target. The tool prints the estimate at start. Higher rates use more identities; the target's `light-node-limit` (default 100) and `ultra-light-node-limit` bound how many it admits. The tool never gives up a stream before its receipt or error arrives (30 seconds, the target's own time to live), because a debit the target prepares but cannot apply adds to the peer's ghost balance, which also leads to a blocklist.

### Stamps

The chunks carry valid stamps from a bench batch, issued by a bench node that owns the batch, through its existing API endpoint `POST /envelope/{address}` with the `Swarm-Postage-Batch-Id` header. The endpoint signs one stamp per chunk address with the node's batch key and returns the index, timestamp and signature, so the tool never holds the batch owner's key. All stamps are issued before the timed part of a run, so the stamping node's API is not part of what is measured.

Before it asks for any stamp, the tool checks the stamping node's chain. The node API has no endpoint that returns the network id, so the check uses the chain id from `GET /wallet` (`chainID`):
- a stamping node on the mainnet chain (`config.Mainnet.ChainID`) is refused;
- when `-network-id` is one whose chain the node fixes (`chainprofile.NetworkChainID`: network 10 and the staging network map to the testnet chain), a stamping node on any other chain is refused;
- for a private bench network, whose chain comes from its endpoint, any chain other than mainnet's is accepted.

A batch from the wrong chain would only produce stamps the target rejects, but a stamping node on mainnet would use up a mainnet batch's slots, which the check rules out. The batch identifier and the API address are passed on the command line and never written to the repository (rule 10).

### Chunks

Random content-addressed chunks, generated until their address has a chosen proximity to a chosen overlay: `-anchor` (default: the target's overlay) and `-po-min` to `-po-max`. Each candidate costs one BMT hash, so finding one at proximity `p` takes about `2^p` candidates; the tool refuses a range that would need more than 2^24 candidates per chunk.

### Patterns

All patterns share one scheduler: operation `i` of a run is due at `start + i / rate`, for `-duration`. A due operation goes to a free worker (up to `-concurrency`); if none is free, it is counted as `skipped_busy` and not queued, so the configured rate is an upper bound that is never exceeded, and the achieved rate is reported next to it. The scheduler counts operations, not pushes: a started operation can end without a push, when the budget holds it back (`skipped_budget`) or, in (b), when no chunk is ready (`skipped_no_chunk_ready`). The pushes actually sent are the `sent` count. Operations are spread over the identities in turn.

**(a) Repeats of held chunks.** Setup: generate `-chunks` chunks inside the target's AOR (`-po-min` at or above the target's storage radius), stamp them and push each once, recording the first receipt. The setup checks that each first receipt is signed by the target and is not shallow by the target's own radius; a chunk that fails is reported and dropped. The setup is bounded by `-duration`, so a target that never receipts cannot hold the run. Timed part: push the chunks again in turn, with the same stamps, at `-rate`. Per push, record the result (receipt, error receipt with its text, or stream error), the time to the receipt, and whether the receipt is byte-identical to the first one for that chunk (#969 claims identical receipts).

**(b) Strict-receipt origin, an upper-bound model.** Generate `-chunks` chunks for the chosen anchor and proximity range, stamp them, and push each through the target. On every receipt, apply Bee v2.8.4's `checkReceipt` rule, with `-origin-radius` as the origin's own radius `r`. A chunk whose receipt is not shallow is done. A chunk with a shallow receipt, an error receipt or a stream error is pushed again, up to `-retries` pushes in total (default 192, the Bee v2.8.4 budget computed above), all at the shared `-rate`. Chunks are worked in parallel, so repeats of different chunks interleave as they do from many origins. Per chunk, record the pushes it took, the receipt signers and their proximity, and how it ended (deep receipt, budget spent).

(b) is an **upper-bound model** of Bee v2.8.4's retry behaviour, not a replica of it. It spends the whole 32 x 6 budget on the target as fast as `-rate` allows. It leaves out four things that shape the real traffic (read in code, `v2.8.4`):
- the error skip list: after a failed attempt, an origin skips that first hop for the chunk for 5 minutes (`skiplistDur`), and the list is shared across the pusher's retries of the same chunk, so one origin does not send the same chunk through the same first hop again within those 5 minutes;
- the preemptive retry: an origin starts a further attempt every 5 seconds (`preemptiveInterval`) while earlier ones are still in flight;
- the multiplexed parallel pushes: up to two extra pushes when the first hop is inside the chunk's neighbourhood (`maxMultiplexForwards`);
- the pusher's retries on `ErrNoPush`: they have no count limit, because the attempts budget applies only to shallow receipts and `ErrOutOfDepthStoring` (`pkg/pusher/pusher.go`, the default case of `pushDeferred`).

So comparisons of the same run with a setting off and on stay valid: both runs send the same model traffic, and a change in shallow receipts, pushes per chunk or target CPU is the setting's effect. Absolute repeat rates from (b) are not comparable with the mainnet figures (up to about 1,300 deliveries of one chunk in 2 minutes): those depend on how many origins and first hops took part, which the model does not reproduce.

From the target's side, (b) with one identity looks like one forwarder that keeps sending the same chunk; with several identities, like several forwarders, which is what the mainnet flood looked like. The tool connects only to the target, so the target is always its closest reachable node. What the target does with the chunk is set by the anchor and the proximity range:

| Item | Configuration of (b) | What the target does |
|---|---|---|
| #979, want-self outside the AOR | anchor = target, proximity just below the target's radius, with the target's closer peers marked unhealthy on the bench | stores as want-self, signs a shallow receipt |
| #979, with the setting on | the same | forwards to the unhealthy closer peer, which signs a deep receipt |
| #986, overdraft | anchor = a second bench node, proximity at or above that node's radius, at a rate above the target's own allowance with that node | forwards until its credit with that node runs out, then stores as want-self |

The bench arrangements (marking peers unhealthy, choosing the second node) are fixed in each item's own `measurement.md`, not here.

**(c) Repeated identical pull-sync range requests that want nothing.** A follow-up, not in the first change. Design: open `/swarm/pullsync/1.4.0/pullsync` to the target, send `Get{Bin, Start}`, read the `Offer`, answer with a `Want` whose bit vector is all zeros, and repeat the same bin and start at the set rate. The handler does not check whether the requesting peer is a full node, but honest requests of this shape come only from full neighbours, so a measurement that is to resemble the real case needs a full-node identity whose overlay is mined into the target's neighbourhood and which answers or refuses the target's own pull-sync and push-sync streams cleanly. That roughly doubles the size of the first change, so it follows when #971 is started.

**(d) Many inbound streams.** A follow-up, not in the first change. Design: per identity, open streams to the target on one protocol at the set rate and hold them open without writing, up to a set number, then close them all. Needed for #972 and for the bench steps of the `inbound-stream-limits` spec. Deferred because neither is next in the epic's order.

### Safety

The tool must never touch mainnet, and must never be run by accident.

1. **An explicit target is required.** `-target` must be a full multiaddress that ends in `/p2p/<peer id>`. There is no default, no discovery and no bootnode list. Without it the tool exits before creating any key or connection.
2. **An explicit network id is required, and mainnet is refused.** `-network-id` has no default. The value 1, Swarm mainnet, is refused before anything else happens. Any other value is a testnet (10) or a private bench network.
3. **The handshake confirms the target's network.** The handshake initiator compares the network id in the target's `SynAck` with its own and stops with `incompatible network ID` before it sends its own `Ack` (`pkg/p2p/libp2p/internal/handshake/handshake.go`, `Handshake`). So a target on mainnet, or on any network other than the one given, never completes a handshake with the tool, and no push-sync stream is ever opened to it. The tool exits on that error. This is the node's own check, not a copy, and a unit test runs it against a test target on another network id.
4. **Bounded runs.** `-duration` is required and capped at one hour per run; `-rate` is required.
5. **The stamping node is checked too.** It must not be on the mainnet chain, and must be on the chain `-network-id` implies where the network fixes one (see Stamps).
6. **No secrets in output.** The tool never prints the batch identifier or the API address; identities are created fresh for each run and never written to disk.

### Output

One JSON object on standard output at the end of the run, and a one-line progress summary on standard error every 10 seconds. The JSON holds the configuration (without the batch identifier or the API address), the start and end times, and per pattern: operations due, sent, `skipped_busy`, `skipped_budget`, receipts, shallow receipts, error receipts by text, stream errors, identical and differing repeat receipts, receipt time at the 50th, 90th and 99th percentile, the achieved rate (pushes sent per second, over the wall-clock run and over the scheduled `-duration`), and for (b) the pushes per chunk at the same percentiles and the count of chunks that spent their budget. The raw output stays outside the repository; `measurement.md` and `results.md` of each item quote the numbers.

## Honest-traffic baseline

What every hardening item must leave unchanged. Measured on the target with the abuse client **not** running, with every hardening setting off, and then again, unchanged in method, with each pattern running. Rule 7: three runs per condition, each reported with its spread (minimum, median, maximum), with node state matched: the same build, a comparable peer count, the same storage radius, and the same time after a restart.

Per run, on the target:

| Quantity | How | Unit |
|---|---|---|
| Upload throughput | from a second bench node, upload a fresh random 50 MB object through `POST /bytes` with a bench batch, deferred off, so the call returns when every chunk has a receipt | MB/s |
| Retrieval latency | from a fresh ultra-light requester (as in `test-bench.md`), download 20 fresh random 100,000-byte objects that the target stores, `Swarm-Cache: false` | p50 and p90, seconds |
| Pull-sync throughput | rate of `bee_pullsync_chunks_delivered` on the target over the run (needs pull-sync activity: either a refill or a fresh neighbour syncing from it) | chunks/s |
| Reserve sample duration | `GET /rchash/{radius}/{overlay}/{random}` as in `test-bench.md`, read from the `reserve sampler finished` log line | seconds |
| CPU | change of `process_cpu_seconds_total` over the run, divided by the run time | cores |

A run is 10 minutes, the reserve sample runs once in the middle of it. With a pattern running, the same five quantities are recorded, plus the tool's output and the push-sync counters of #967 on the target. Each pattern runs at two rates, a low and a high one, chosen in the first measurement so that the low rate is well within what the target handles and the high rate costs it measurable CPU. The planned starting points are 10 and 50 repeat pushes per second for (a), and 10 and 50 pushes per second for (b). The rates actually used are recorded with the results.

The baseline numbers go into `docs/experiments/abuse-client/measurement.md` when the method is run the first time, and are reused by every item that runs on the same bench build and state; an item that runs on a different build or state measures its own baseline.

## What each hardening item measures with it

| Item | Pattern and runs | Pass shape (each item's spec decides the numbers) |
|---|---|---|
| #969 cheap repeat answer | (a), two rates, setting off and on, three runs each | CPU per 1,000 repeats falls with the setting on; every repeat receipt is byte-identical to the first; honest baseline within its spread |
| #970 per-peer repeat cap | (a) with one identity and with many, two rates | with the cap on, error receipts for one identity beyond the cap, none for an identity under it; CPU falls; honest baseline within its spread |
| #979 widen on want-self | (b), anchor = target, closer peers marked unhealthy, setting off and on | with the setting on, shallow receipts and pushes per chunk fall to near one; the repeat counters of #967 on the target fall |
| #986 wait on overdraft | (b), anchor = a second bench node, rate above the target's allowance with it, setting off and on | with the setting on, want-self stores outside the AOR fall, and so do pushes per chunk |
| #971 and #972 | (c) and (d), once implemented | per their specs |

A negative result, for example a setting that does not change the tool's counts, is recorded as such in the item's `results.md`.

## Protocol impact

None for the node. Nothing under `pkg/` changes, the frozen surface (`.github/protocol-freeze.lock`) is unchanged, and `scripts/protocol-freeze.sh --check` passes. The tool speaks the existing protocols (handshake, pricing, pseudosettle, push-sync) at their existing versions, with messages a stock peer could send. Rate and repetition are the only unusual things about it, and they are the point.

## Measurement

Of the tool itself, before any item uses it:

1. **Unit tests.** The safety checks: no target, a target without a peer id, no network id, network id 1, no duration, a duration over one hour, and no rate are each refused before any connection. The handshake check: a test target on another network id is refused with `incompatible network ID`. The scheduler: with a fake clock, the operations started never exceed `rate x duration` (plus the one due at the start), a busy worker turns due operations into `skipped_busy` and does not delay later ones, and a cancelled context stops the run. The receipt rule matches Bee v2.8.4's on both of its conditions. The budget holds a push back when the threshold would be passed and lets it through after a payment. Chunk generation hits the requested proximity range. A stamping node on the mainnet chain, or on a chain other than the one `-network-id` implies, is refused before any stamp is requested. The tool's push-sync, pricing and pseudosettle protocol names and versions equal those the node's packages register. A push and receipt round trip against an in-process test target, which also exercises the pricing handler.
2. **On the bench**, one run per pattern at the low rate against bench-1, checking that the target's `bee_pushsync_total_received` grows by the number of pushes the tool reports as sent, within the receipts in flight at the end, and that the tool is never blocklisted (no `ErrDisconnectThresholdExceeded` in the target's log). If the target's count and the tool's count disagree, the tool is wrong and is fixed before any item uses it.

What a negative result looks like: the tool cannot reach a rate that costs the target measurable CPU within the light slots the target admits. Then the full-node identity of (c) is brought forward, since a full peer's refresh allowance is ten times a light peer's.

## Rollout and rollback

Nothing to roll out on a node. The tool is built and run by hand on a bench machine against a bench node and is never installed. Rollback is to stop it; a run ends on its own after `-duration`.

## Upstream portability

The tool works against stock Bee as well as wasp, because it uses only the existing protocols, and Ethersphere could use it the same way. Nothing in Bee would need to change.

## Configuration

No node settings. The tool's flags:

| Flag | Default | Meaning |
|---|---|---|
| `-target` | none, required | the target's full multiaddress, ending in `/p2p/<peer id>` |
| `-network-id` | none, required | the bench network id; 1 is refused |
| `-pattern` | none, required | `repeat-held` (a) or `strict-origin` (b) |
| `-rate` | none, required | pushes per second, across all identities |
| `-duration` | none, required | length of the timed part, at most 1 h |
| `-identities` | 1 | number of peer identities |
| `-concurrency` | 16 | pushes in flight at once, across all identities |
| `-chunks` | 32 | chunks in the set |
| `-anchor` | the target's overlay | overlay the chunk proximity is measured to |
| `-po-min`, `-po-max` | 0, 31 | proximity range of the chunks to the anchor |
| `-origin-radius` | 0 | (b) only: the origin radius `r` in the receipt check |
| `-retries` | 192 | (b) only: pushes per chunk at most |
| `-stamper-api` | none, required | API address of the bench node that issues stamps |
| `-batch-id` | none, required | the bench batch for the stamps |
| `-listen` | `127.0.0.1:0` | local listen address of the identities |

## Docs

- `docs/agent-playbooks/test-bench.md`: a section on running the tool, its safety rules, and the accounting limit per identity.
- The tool's package comment repeats the safety rules and the usage.
- `docs/DIFFERENCES.md` does not change: the tool does not change what a node does (rule 13).
