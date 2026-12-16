# Forward past an unhealthy closer peer instead of storing as "want self"

Issue: [#979](https://github.com/crtahlin/wasp/issues/979). Part of the
hardening epic [#966](https://github.com/crtahlin/wasp/issues/966). Related:
the repeat counters of [#967](https://github.com/crtahlin/wasp/issues/967),
the Bee v2.8.4 sync epic [#964](https://github.com/crtahlin/wasp/issues/964),
and the committed-depth store gate of
[#62](https://github.com/crtahlin/wasp/issues/62).

Every claim below is labelled: **code** (read in the source at the stated
commit or tag), **measured** (from a measurement, with its source), or
**inference** (reasoned, not measured).

## Problem

A full node that forwards a pushed chunk looks for the next peer in
`closestPeer` (`pkg/pushsync/pushsync.go`, lines 563-575 at wasp `origin/main`
`b5e7b896a`; the issue cites 603-616 at `0035efe1a`). **Code:**

1. It asks Kademlia for the closest peer that is reachable and healthy, with
   the node itself included (`includeSelf = ps.fullNode && !origin`).
2. Only when that call returns `topology.ErrNotFound` does it widen the
   search: reachable peers only, then any connected peer.
3. With the node itself included, Kademlia never returns `ErrNotFound` while
   the node is publicly reachable. It starts from the node's own address
   (`kademlia.go` 1516) and returns `topology.ErrWantSelf` when no peer that
   passes the filter is closer (`kademlia.go` 1555). So for a publicly
   reachable full-node forwarder the search is never widened.

The pushsync handler then takes the `ErrWantSelf` branch and stores the chunk
with the reason "want self" (`pushsync.go` 348-351), and sends a receipt with
its own storage radius. This happens although a closer peer exists, when
that peer is only marked unhealthy or unreachable.

**Code:** "unhealthy" here is the salud verdict (`pkg/salud/salud.go`
234-249). Among other checks, a peer is unhealthy when its status response
took longer than the 40th percentile of all peers
(`DefaultDurPercentile = 0.4`). By that rule alone, most peers are unhealthy
at any time, by design.

**Code:** Bee v2.8.4 (`pkg/pushsync/pushsync.go` 597-618 at tag `v2.8.4`)
widens on both `ErrNotFound` and `ErrWantSelf`, with the comment: "A closer
peer that is merely unhealthy or unreachable is still a better destination
than this node, so the search is widened in that case as well." Its test is
`TestForwardToUnhealthyCloserPeer` in `pushsync_test.go`.

### Why it matters now

**Measured** (by the operator, on 220 staked mainnet wasp nodes running
0.1.6-rc.1 and a development build, 2026-12-16 about 15:30 UTC, as recorded in
the issue; not re-measured for this spec):

- 55 of 220 nodes received more than 50 pushsync deliveries per second. The
  busiest received 800 to 1,560 per second.
- Reserve puts succeeded for 70 to 90 % of deliveries while Pebble flushed
  0 bytes: the pushed chunks were already held.
- One staked node missed a round: its reserve sample took longer than the
  window, on a host with a load of 107 on 8 threads.
- Earlier the same day, a debug log of the flood showed most of the repeated
  bytes coming from peers running Bee 2.8.4, with a few dozen chunks each
  repeated up to about 1,300 times in 2 minutes.

**Code:** a Bee 2.8.4 origin rejects a receipt whose storer is shallower than
the origin's radius or the radius in the receipt
(`checkReceipt`, `po < r || uint32(po) < receipt.StorageRadius`, 2.8.4
lines 666-691). It then tries other first hops, up to `maxPushErrors` (32)
errors per push.

## Hypothesis

**Inference, not yet measured:** wasp forwarders store these chunks as "want
self" outside their storage radius, because most of their closer peers are
marked unhealthy. Each such receipt is shallow by construction
(`po < StorageRadius`), so a 2.8.4 origin rejects it and retries through
another first hop. The other first hops route to the same wasp node, which
stores the same chunk again and returns the same shallow receipt. That loop
is the flood.

If the hypothesis is right, a wasp forwarder that widens as Bee 2.8.4 does
sends the chunk to the closer peer, which stores it within its radius and
returns a receipt the origin accepts. The loop ends after one push.

The [#967](https://github.com/crtahlin/wasp/issues/967) counters and the new
counters below are what tell the hypothesis apart from the alternatives (for
example, a loop caused by something other than a shallow receipt).

## Design

### The setting

A new setting `pushsync-widen-on-want-self`, a bool, **default `false`**,
which keeps today's behaviour (rule 8). It reaches pushsync the way other
start settings reach their package: a flag in `cmd/bee/cmd/cmd.go`, a field
in `node.Options`, and a setter on `*PushSync` called by `pkg/node` before the
protocol is added. A setter rather than another positional argument of
`pushsync.New` keeps the constructor identical to upstream's, so the v2.8.4
sync does not conflict on it.

### The change in `closestPeer`

When the setting is on, `closestPeer` treats `ErrWantSelf` like
`ErrNotFound` at each step, in Bee 2.8.4's order:

1. reachable and healthy;
2. reachable only;
3. any connected peer.

The last step's result is returned as it is, so if no connected peer at all
is closer than this node, the result is still `ErrWantSelf` and the node still
stores the chunk. **Code:** Kademlia only ever returns a peer that is closer
to the chunk than the node itself when the node is included, so widening never
sends a chunk away from the chunk's neighbourhood.

When the setting is off, the function is unchanged.

### Callers

**Code:** `closestPeer` has one caller, `pushToClosest`, which has two
callers: the handler (`origin = false`) and `PushChunkToClosest`
(`origin = true`).

Table: what the setting changes for each caller of `closestPeer`

| Caller | `includeSelf` | Can Kademlia return `ErrWantSelf`? | Change with the setting on |
|---|---|---|---|
| Origin push, full or light node (`PushChunkToClosest`) | false | No: the node's own address is never a candidate | None |
| Forwarder on a light node | false (`fullNode` is false) | No | None |
| Forwarder on a bootnode | false (`node.go` passes `FullNodeMode && !BootnodeMode`) | No | None |
| Forwarder on a full node that is not publicly reachable | true | No: Kademlia includes the node only when its reachability is public (`kademlia.go` 1516) | None |
| Forwarder on a publicly reachable full node, chunk outside the committed depth | true | Yes | Widens to a closer unhealthy, then unreachable, peer before storing |

A chunk within the committed depth of a reachable node never reaches
`closestPeer`: the handler stores it directly (`pushsync.go` 342-346). That
path is unchanged.

### Can widening send a chunk to a closer peer that never answers?

Yes, and Bee 2.8.4 does the same. **Code:** what bounds it in wasp today:

- Each push runs under its own 30-second timeout (`defaultTTL`, `push`), and
  the handler's own context has the same 30 seconds.
- A forwarder has a budget of one failed push per delivery
  (`sentErrorsLeft = 1`), raised by `maxMultiplexForwards` (2) only when the
  chosen peer is within the radius. So one delivery costs at most three
  pushes.
- A peer that failed is put on the node-wide error skip list for that chunk
  for 5 minutes (`ps.errSkip`, `skiplistDur`). A repeated delivery of the same
  chunk in that time widens past it: to the next closer peer, or to
  `ErrWantSelf` and a local store as today.
- The origin's 32-error budget (`maxPushErrors`) applies to the origin only
  and does not change.

What it costs (**inference**): a delivery that today ends at once with a
local store can now take up to 30 seconds and end with an error to the
previous hop, which then tries another first hop. During that time the node
holds a stream, a goroutine and a credit reservation for the push. The closer
peer receives chunks it did not receive from this node before. It is the
peer the protocol meant to receive them; Bee 2.8.4 nodes already send them.

### Interaction with other wasp paths

- **Origin (`includeSelf` false):** unchanged, see the table.
- **Reserve capacity doubling:** the direct-store gate uses
  `committedDepth = radius + doubling` (#62). A chunk between the lowered
  radius and the committed depth goes through `closestPeer`. Today a doubling
  node can store such a chunk as "want self" and return a receipt that a stock
  origin finds shallow. With the setting on, it goes to a closer peer when one
  is connected, which is what #62 intended (**inference**).
- **Held chunks (`ErrChunkHeld`, #583):** the hold happens inside `store`,
  after the "want self" decision. The setting only makes that path less
  frequent; a chunk that is still stored as "want self" is held or refused
  exactly as today.
- **The out-of-radius "want self" store:** when no closer peer is connected
  at all, the node still stores outside its radius and returns a shallow
  receipt. Bee 2.8.4 also refuses that store (`ErrOutOfDepthStoring` in its
  handler). That refusal is a separate change, not taken here: it belongs to
  the v2.8.4 sync (#964) or its own issue.

### New counters

Two counters, so the canary can test the hypothesis directly:

- `bee_pushsync_want_self_stored_total{depth="inside|outside"}`: the handler
  stored a chunk on the "want self" path. `outside` means its proximity to
  this node is below the storage radius, so every Bee 2.8.4 origin rejects
  the receipt as shallow.
- `bee_pushsync_want_self_widened_total{filter="reachable|any"}`: with the
  setting on, the healthy search returned `ErrWantSelf` and a wider search
  found a closer peer. The label names the filter that found it.

### Not changed

- `closestPeer` with the setting off.
- The origin's retry logic, the shallow-receipt tolerance, and the store
  path.
- The other Bee 2.8.4 pushsync changes (the origin's first-hop tracking, the
  overdraft wait on `ErrWantSelf`, the out-of-depth refusal). They belong to
  the v2.8.4 sync.

## Protocol impact

None. **Code:** no message, protocol name or version changes, and nothing
under `pkg/p2p/`, `pkg/swarm/` or `pkg/config/` is touched. The
protocol-freeze lock is unchanged. Only the local choice of the next peer
changes, and that choice is the one stock Bee 2.8.4 already makes.

## Configuration

`pushsync-widen-on-want-self`, bool, default `false` (today's behaviour,
rule 8).

- **Turning it on costs this node:** deliveries that today end in an
  immediate local store can wait up to 30 seconds on a closer peer that does
  not answer, holding a stream, a goroutine and a credit reservation. It saves
  the disk writes, CPU and receipts of out-of-radius stores, and, if the
  hypothesis is right, the repeated deliveries.
- **Turning it on costs other nodes:** the closer peers receive the chunks
  that belong to them, as from a Bee 2.8.4 forwarder. Origins and earlier
  hops may wait longer for a delivery that fails and must be retried, but get
  fewer shallow receipts.
- **Leaving it off costs:** the behaviour described under Problem.

It is a runtime setting; nothing on disk depends on it.

When wasp syncs Bee v2.8.4 (#964), Bee's behaviour is the same as this
setting on. That sync decides, from the measurement below, whether to keep the
setting with default `true`, or to drop it and take Bee's code.

## Rollout and rollback

An operator sets `pushsync-widen-on-want-self: true` (or
`BEE_PUSHSYNC_WIDEN_ON_WANT_SELF=true`, or the flag) and restarts. Rollback:
unset it, or set `false`, and restart; the node then behaves exactly as today.

## Stake risk

The issue carries the `stake-risk` label because the flood already cost one
staked node a round (**measured**, above).

**Inference:** the setting does not change the reserve within the committed
depth, which is what the storage lottery samples, because chunks there never
reach `closestPeer` on a reachable node. It changes only which out-of-depth
chunks the node stores. The risk with it on is load: more waiting pushes.
The risk with it off is the flood. The canary below is run on one staked node
only, with the operator's approval, and is stopped if its sample duration
grows.

## Tests

In `pkg/pushsync`, with the topology mock. The mock gains
`WithClosestPeerFunc`, the same option Bee 2.8.4 added to
`pkg/topology/mock`, so a test can answer by filter:

1. **Forwarder, closer peer unhealthy.** The healthy search returns
   `ErrWantSelf`, the reachable search returns the storer. Setting off: the
   forwarder stores the chunk itself. Setting on: the storer stores it and
   the forwarder does not.
2. **Closer peer unreachable.** Only the unfiltered search returns the
   storer. Setting on: the storer is used, and the filters were asked in
   Bee's order (healthy and reachable, reachable, any).
3. **No closer peer.** Every search returns `ErrWantSelf`. With either
   setting, the forwarder stores the chunk itself.
4. **Origin push.** `includeSelf` is false and the result is the same with
   either setting.
5. **Mutation check:** with `closestPeer` reverted to widening only on
   `ErrNotFound`, tests 1 and 2 fail with a message. The result is reported in
   the pull request.

In `cmd/bee/cmd`: the setting is off by default and is read from the config
file, the environment and the flag.

## Measurement

`measurement.md` is written when the bench method is fixed. Its pass rules
are fixed here, before any run.

**1. Bench** (bench machines only). Three runs per condition, reported with
the spread.

- A wasp forwarder (`bench-1`) whose closer peers for a chosen address range
  are all marked unhealthy. The simplest way is to delay the storer's status
  responses (network delay on the storer), so salud's duration check marks it;
  `measurement.md` fixes the method and records `bee_salud` state before each
  run.
- A strict-receipt origin (stock Bee v2.8.4) that pushes a fixed set of
  chunks in that range through the forwarder only.
- Count at the forwarder: deliveries per chunk (the #967 repeat counters),
  `bee_pushsync_want_self_stored_total{depth="outside"}`, and
  `bee_pushsync_want_self_widened_total`. Count at the origin: shallow
  receipts.

Table: bench pass rules

| Result | Rule |
|---|---|
| Positive | With the setting on, in each of three runs, the median deliveries per chunk at the forwarder is at most half that with the setting off, and at least 90 % of the chunks end with a receipt from the closer peer |
| Negative | With the setting on, the deliveries per chunk do not fall by at least half in all three runs. That would mean the loop is not caused by "want self" stores, and the hypothesis is wrong |
| Inconclusive | The setting-off runs show no repeats at all: the bench did not reproduce the loop, and the method is changed before any conclusion |

**2. Canary** (only with the operator's approval): one flooded staked
mainnet node with the setting on, compared with flooded nodes with it off,
over at least 3 rounds. Compare pushsync deliveries per second, the #967
repeat counters, the two new counters, CPU, and the reserve sample duration.

The issue is accepted if, on the canary, repeats drop and the reserve sample
duration returns to the range recorded for that node before the flood began.
If no such record exists, the comparison is the median of non-flooded nodes
with the same reserve size on the same kind of host, fixed before the canary
starts.

## Upstream portability

Nothing to port: Bee v2.8.4 already widens on `ErrWantSelf` unconditionally.
This change takes that fix early and behind a setting. The issue is not
labelled `affects-upstream`, because the behaviour is fixed in the latest Bee
release.

## Docs

- `docs/DIFFERENCES.md`: a row under *Settings wasp adds*, noting that Bee
  v2.8.4 does this always and that wasp takes it early behind the setting.
- `docs/config-reference.yaml`, `packaging/bee.yaml` and its scoop and
  homebrew copies, `packaging/docker/env` and
  `packaging/docker/docker-compose.yml`: the setting, its default and its
  costs.
