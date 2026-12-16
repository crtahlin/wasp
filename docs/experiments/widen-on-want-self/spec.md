# Forward past an unhealthy closer peer instead of storing as "want self"

Issue: [#979](https://github.com/crtahlin/wasp/issues/979). Part of the
hardening epic [#966](https://github.com/crtahlin/wasp/issues/966). Related:
the Bee v2.8.4 sync epic [#964](https://github.com/crtahlin/wasp/issues/964),
the overdraft wait of [#958](https://github.com/crtahlin/wasp/issues/958), and
the committed-depth store gate of
[#62](https://github.com/crtahlin/wasp/issues/62).

Every claim below is labelled: **code** (read in the source at the stated
commit or tag), **measured** (from a measurement, with its source), or
**inference** (reasoned, not measured). Line numbers are at wasp
`origin/main` `b5e7b896a` unless stated otherwise.

## Problem

A full node that forwards a pushed chunk looks for the next peer in
`closestPeer` (`pkg/pushsync/pushsync.go` 563-575; the issue cites 603-616
at `0035efe1a`). **Code:**

1. It asks Kademlia for the closest peer that is reachable and healthy, with
   the node itself included (`includeSelf = ps.fullNode && !origin`).
2. Only when that call returns `topology.ErrNotFound` does it widen the
   search: reachable peers only, then any connected peer.
3. With the node itself included, Kademlia returns `ErrNotFound` only when
   the node has no connected peers at all (`kademlia.go` 1510-1511). With at
   least one connected peer, a publicly reachable node starts the search
   from its own address (`kademlia.go` 1516) and returns
   `topology.ErrWantSelf` when no peer that passes the filter is closer
   (`kademlia.go` 1555). So for a publicly reachable full-node forwarder
   with peers, the search is never widened.

The pushsync handler then takes the `ErrWantSelf` branch, stores the chunk
with the reason "want self" (`pushsync.go` 348-351), and sends a receipt
with its own storage radius. This happens although a closer peer exists,
when that peer is only marked unhealthy.

**Code:** "unhealthy" is the salud verdict (`pkg/salud/salud.go` 234-249).
Among other checks, a peer is unhealthy when its status response took longer
than the 40th percentile of all peers (`DefaultDurPercentile = 0.4`). By that
rule alone, most peers are unhealthy at any time, by design.

**Code:** "reachable" means that this node's reacher reached the peer: a
successful ping records the peer as public, a failed one as private
(`pkg/p2p/libp2p/internal/reacher/reacher.go` 158-163). The filter keeps only
peers recorded as public (`pkg/topology/kademlia/internal/metrics/metrics.go`,
`Reachability`), so a peer whose reachability is still unknown counts as
unreachable.

**Code:** Bee v2.8.4 (`pkg/pushsync/pushsync.go` 597-618 at tag `v2.8.4`)
widens on both `ErrNotFound` and `ErrWantSelf`, down to an unfiltered search,
with the comment: "A closer peer that is merely unhealthy or unreachable is
still a better destination than this node, so the search is widened in that
case as well." Its test is `TestForwardToUnhealthyCloserPeer`.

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
the origin's radius or the radius in the receipt (`checkReceipt`,
`po < r || uint32(po) < receipt.StorageRadius`, 2.8.4 lines 666-691). It then
tries other first hops, up to `maxPushErrors` (32) errors per push.

## Hypothesis

**Inference, not yet measured:** wasp forwarders store these chunks as "want
self" below their committed depth, because most of their closer peers are
marked unhealthy. Such a receipt is shallow for an origin whose radius is the
network radius:

- **Without reserve capacity doubling**, the committed depth equals the
  storage radius, and a want-self store happens only below it on a reachable
  node, so the receipt fails `po < StorageRadius` as well.
- **With doubling `d`**, the storage radius is lowered to `r_net - d` and the
  committed depth is `r_net`. A chunk between the two passes the receipt's
  own radius but fails `po < r` at an origin whose radius is `r_net`.

So a 2.8.4 origin rejects the receipt and retries through another first hop.
The other first hops route to the same wasp node, which stores the same chunk
again and returns the same shallow receipt. That loop is the flood.

If the hypothesis is right, a wasp forwarder that widens sends the chunk to
the closer peer, which stores it within its radius and returns a receipt the
origin accepts. The loop ends after one push.

**An alternative explanation: overdraft.** **Code:** when the forwarder
cannot reserve credit with a closer peer, it skips that peer for 600 ms
(`pushsync.go` 515-519). The next search then returns `ErrWantSelf`, and with
no push in flight the forwarder stores the chunk itself (`pushsync.go`
497-499). Bee 2.8.4 waits for the overdraft to clear in that case; wasp does
not. If the want-self stores come from overdraft rather than from unhealthy
peers, widening does not help. A separate counter below tells the two apart.
Bee's overdraft wait is not part of this change; it stays with #958 and #964.

## Design

### The setting

A new setting `pushsync-widen-on-want-self`, a bool, **default `false`**,
which keeps today's behaviour (rule 8). It reaches pushsync the way other
start settings reach their package: a flag in `cmd/bee/cmd/cmd.go`, a field
in `node.Options`, and a setter on `*PushSync` called by `pkg/node` before
the protocol is added. A setter rather than another positional argument of
`pushsync.New` adds no further divergence from upstream's constructor.

### The change in `closestPeer`

- The existing `ErrNotFound` path stays exactly as it is, including its last,
  unfiltered step.
- When the setting is on and the healthy search returns `ErrWantSelf`,
  `closestPeer` searches once more with `Select{Reachable: true}`. If that
  finds a peer, the chunk goes there. If it returns `ErrWantSelf`, the node
  stores the chunk itself, as today. If peers disconnected between the two
  searches and it returns `ErrNotFound`, the original `ErrWantSelf` is kept.
- It **never** widens to an unfiltered search on `ErrWantSelf`.
- When the setting is off, the function is unchanged.

**This deviates from Bee v2.8.4 on purpose.** Bee widens on `ErrWantSelf` to
the unfiltered search as well. The reason for stopping at reachable peers is
a forwarding cycle:

1. **Code:** a node includes itself in its own search only when its own
   reachability is public (`kademlia.go` 1516). With itself included, the
   search returns only a peer closer to the chunk than the node, or
   `ErrWantSelf` (`kademlia.go` 1528-1556).
2. **Code:** a node that is not publicly reachable never stores a pushed
   chunk directly, even within its radius (`pushsync.go` 343 checks
   `IsReachable`). It forwards, and its search, without itself, returns the
   closest connected peer, which can be farther from the chunk than the node
   itself.
3. **Inference:** a peer chosen only because it is unreachable from here is
   likely not public in its own view either. If its closest connected peer is
   the forwarder that sent the chunk, it sends the chunk back. That gives
   A to B to A, and each hop opens a new handler with its own 30-second
   timeout. **Code:** the forwarder's per-chunk skip lists do not stop it,
   because each delivery starts a new `pushToClosest` with an empty local
   skip list (`pushsync.go` 449), and the shared error list only takes a
   peer after a push to it failed (`pushsync.go` 545, 554). The cycle is
   bounded only by credit: each hop reserves credit with the next
   (`pushsync.go` 515), and the overdraft skip ends it.
4. **Inference:** a reachable peer was reached by this node's reacher, so it
   is very likely public in its own view too, includes itself, and by point 1
   only forwards to a peer strictly closer to the chunk than itself. Each hop
   then moves strictly closer, and the chunk cannot come back to A, which is
   farther.

The guarantee in point 4 is not complete. **Code:** a node's own
reachability comes from libp2p's address check (`libp2p.go` 676,
`UpdateReachability`), while its peers' view comes from their reachers. The
two can disagree: a peer that A reaches can still consider itself private or
unknown, leave itself out, and send the chunk back. **Inference:** that
exposure is not new. The healthy search already uses only reachable peers,
so today's forwarding has the same residual case; this change does not add a
new kind of next hop. **Inference:** Bee 2.8.4, by widening to unreachable
peers, has the larger exposure described in point 3.

**Where the chunk goes.** **Code:** with itself included, the widened search
only returns a peer closer to the chunk than this node, so the first hop
never moves the chunk away from its neighbourhood. **Inference:** the next
hop keeps that property only if that peer is public in its own view
(point 4); otherwise it can forward to a farther peer, as any forwarder can
today.

The canary watches for this residual case through the overdraft and
received counters (see Measurement).

**No forward-back test.** The pushsync tests use the topology mock, which
does not model a node including itself; a test where the widened peer sends
the chunk back would only check what the mock was told to answer. The
argument above, with its code references, stands in for it. The tests do
check that an unreachable closer peer is never used on want self.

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
| Forwarder on a publicly reachable full node, chunk below the committed depth | true | Yes | Tries a closer reachable peer that is not healthy before storing |

A chunk at or beyond the committed depth of a reachable node never reaches
`closestPeer`: the handler stores it directly (`pushsync.go` 342-346). That
path is unchanged.

### Can widening send a chunk to a closer peer that never answers?

Yes; a reachable peer can still be slow or overloaded, which is often why it
is unhealthy. **Code:** what bounds it:

- Each push runs under its own 30-second timeout (`defaultTTL`, `push`), and
  the handler's own context has the same 30 seconds.
- A forwarder has a budget of one failed push per delivery
  (`sentErrorsLeft = 1`), raised by `maxMultiplexForwards` (2) only when the
  chosen peer is within the radius. So one delivery costs at most three
  pushes.
- A peer that failed is put on the node-wide error skip list for that chunk
  for 5 minutes (`ps.errSkip`, `skiplistDur`). A repeated delivery of the same
  chunk in that time skips it: to the next closer reachable peer, or to
  `ErrWantSelf` and a local store as today.
- The origin's 32-error budget (`maxPushErrors`) applies to the origin only
  and does not change.

What it costs (**inference**): a delivery that today ends at once with a
local store can now take up to 30 seconds and end with an error to the
previous hop, which then tries another first hop. During that time the node
holds a stream, a goroutine and a credit reservation for the push.

**Accounting** (**code**, `pkg/pricer/pricer.go` 34-40, `pushsync.go` 278, 355 and 515): a
forwarder is paid the price for its own proximity by the previous hop and
pays the closer peer the lower price for that peer's proximity. For a chunk
it now forwards instead of storing, it earns that price difference instead of
the full price.

### Interaction with other wasp paths

- **Origin (`includeSelf` false):** unchanged, see the table.
- **Reserve capacity doubling:** the direct-store gate uses
  `committedDepth = radius + doubling` (#62). A chunk between the lowered
  radius and the committed depth goes through `closestPeer`. Today a doubling
  node can store such a chunk as "want self" and return a receipt that an
  origin at the network radius finds shallow. With the setting on, it goes to
  a closer reachable peer when one is connected, which is what #62 intended
  (**inference**).
- **Held chunks (`ErrChunkHeld`, #583):** the hold happens inside `store`,
  after the "want self" decision. The setting only makes that path less
  frequent; a chunk that is still stored as "want self" is held or refused
  exactly as today, and a held chunk is not counted as stored.
- **The "want self" store below the committed depth:** when no closer
  reachable peer is connected, the node still stores the chunk and returns a
  shallow receipt. Bee 2.8.4 refuses that store when the chunk is outside its
  radius (`ErrOutOfDepthStoring` in its handler). That refusal is a separate
  change, not taken here: it belongs to the v2.8.4 sync (#964) or its own
  issue.

### New counters

Three counters, so the bench and the canary can test the hypothesis and its
alternative directly:

- `bee_pushsync_want_self_stored_total{depth="inside|outside"}`: the handler
  stored a chunk on the "want self" path and the store succeeded (the receipt
  was sent and the debit applied). Counted after `store` returns without
  error, so a held chunk or a failed store is not counted. `outside` means
  the chunk's proximity to this node is below the committed depth
  (`radius + reserve-capacity-doubling`), the direct-store gate, so the
  receipt is shallow for an origin whose radius is the network radius. On a
  reachable node `inside` appears only when the two views of reachability
  disagree (**code:** the handler stores within the committed depth
  directly when `IsReachable` is true, `pushsync.go` 343, while Kademlia
  includes the node in its own search only when its reachability is public,
  `kademlia.go` 1516).
- `bee_pushsync_want_self_widened_total`: with the setting on, the healthy
  search returned `ErrWantSelf` and the reachable search found a closer peer.
  It counts searches, including retries (up to 3 per delivery), not
  deliveries.
- `bee_pushsync_want_self_overdraft_total`: a forwarded push ended in
  `ErrWantSelf` while closer peers were skipped for overdraft (the local skip
  list held entries that expire within the 600 ms overdraft refresh). Counted
  with either setting. The check prunes those entries from the local skip
  list, which is dropped on return anyway. `PruneExpiresAfter` also counts
  an overdraft entry that has already expired but was not yet pruned, which
  can happen after a wait for a push in flight; the counter can then
  overcount slightly. Behaviour is not affected, and counting only live
  entries would need a change to the upstream `skippeers` package.

### Not changed

- `closestPeer` with the setting off, and its `ErrNotFound` path with either
  setting.
- The origin's retry logic, the shallow-receipt tolerance, and the store
  path.
- The other Bee 2.8.4 pushsync changes (the origin's first-hop tracking, the
  overdraft wait on `ErrWantSelf`, the out-of-depth refusal). They belong to
  the v2.8.4 sync.

## Protocol impact

None. **Code:** no message, protocol name or version changes, and nothing
under `pkg/p2p/`, `pkg/swarm/` or `pkg/config/` is touched. The
protocol-freeze lock is unchanged. Only the local choice of the next peer
changes, and it is a choice stock Bee 2.8.4 also makes.

## Configuration

`pushsync-widen-on-want-self`, bool, default `false` (today's behaviour,
rule 8).

- **Turning it on costs this node:** deliveries that today end in an
  immediate local store can wait up to 30 seconds on a closer peer that does
  not answer, holding a stream, a goroutine and a credit reservation, and it
  earns the price difference instead of the full price for a forwarded chunk.
  It saves the disk writes, CPU and receipts of those stores, and, if the
  hypothesis is right, the repeated deliveries.
- **Turning it on costs other nodes:** the closer peers receive the chunks
  that belong to them, as from a Bee 2.8.4 forwarder. Origins and earlier
  hops may wait longer for a delivery that fails and must be retried, but get
  fewer shallow receipts.
- **Leaving it off costs:** the behaviour described under Problem.

It is a runtime setting; nothing on disk depends on it.

When wasp syncs Bee v2.8.4 (#964), Bee's code widens on every
`ErrWantSelf`, down to unreachable peers. That sync decides, from the
measurement below and the cycle argument above, whether to keep wasp's
reachable-only widening as a deliberate difference and whether to make it the
default.

## Rollout and rollback

An operator sets `pushsync-widen-on-want-self: true` (or
`BEE_PUSHSYNC_WIDEN_ON_WANT_SELF=true`, or the flag) and restarts. Rollback:
unset it, or set `false`, and restart; the node then behaves exactly as today.

## Stake risk

The issue carries the `stake-risk` label because the flood already cost one
staked node a round (**measured**, above).

**Inference:** the setting does not change the reserve at or beyond the
committed depth, which is what the storage lottery samples, because chunks
there never reach `closestPeer` on a reachable node. It changes only which
shallower chunks the node stores. The risk with it on is load: more waiting
pushes. The risk with it off is the flood. The canary below runs in two
stages, each only with the operator's approval: first on one staked node,
then on every flooded node of one host, with a fixed stop rule, fixed round
caps, and restarts only at safe moments.

## Tests

In `pkg/pushsync`, with the topology mock. The mock gains
`WithClosestPeerFunc`, the same option Bee 2.8.4 added to
`pkg/topology/mock`, so a test can answer by filter:

1. **Forwarder, closer peer reachable but unhealthy.** Setting off: the
   forwarder stores the chunk itself, `want_self_stored{depth="outside"}`
   is 1. Setting on: only the storer has it, `want_self_widened` is 1, and
   the widened reachable search still includes the forwarder itself.
2. **Closer peer unreachable.** Only the unfiltered search would find it.
   Setting on: the forwarder stores the chunk itself and asks exactly the
   healthy and the reachable search, never the unfiltered one.
3. **No closer peer.** With either setting, the forwarder stores the chunk
   itself.
4. **Origin push.** `includeSelf` is false; the result and the filters asked
   are the same with either setting, and nothing is counted as widened.
5. **Depth label.** A want-self store within the committed depth on a node
   that is not reachable counts as `inside`, also at a proximity exactly
   equal to the committed depth; a chunk within the lowered radius but below
   the committed depth of a doubling node counts as `outside`.
6. **Overdraft.** With credit to the closer peer refused, the forwarder
   stores the chunk itself and `want_self_overdraft` is 1, with either
   setting. A search that then fails with another error is not counted.
7. **Failed store.** A want-self store that fails before its receipt is sent
   is not counted.
8. **Peers gone between the two searches.** The reachable search returns
   `ErrNotFound`: the original `ErrWantSelf` is kept, the forwarder stores
   the chunk and `want_self_stored` grows.
9. **Mutation checks**, each failing a test with a message: widening only on
   `ErrNotFound`; widening regardless of the setting; widening to the
   unfiltered search on want self; the widened search without the node
   itself (`includeSelf` false); returning the reachable search's
   `ErrNotFound` instead of the original `ErrWantSelf`; the depth label
   taken against the radius instead of the committed depth; `<` replaced by
   `<=` in the depth label; counting before the store result; no overdraft
   count; counting overdraft for an error other than `ErrWantSelf`.

The wiring of the setting in `pkg/node` (`SetWidenOnWantSelf` after
`pushsync.New`) has no test of its own; a `NewBee` test is out of scope and
is left to a follow-up issue.

In `cmd/bee/cmd`: the setting is off by default and is read from the config
file, the environment and the flag, through the same helper `start.go` uses
to fill `node.Options`. With only `stop-wait-for-reveal` set to true, the
helper returns false, which catches a mapping that reads the wrong option.

## Measurement

By operator decision (16 December 2026), the change goes straight to a
canary on one flooded node. The bench is optional and comes after the
canary.

The measurement uses only metrics that exist today, the three counters of
this change, and the `/rchash` endpoint:

- `bee_pushsync_total_received`, deliveries received by the handler;
- `bee_pushsync_want_self_stored_total{depth}`;
- `bee_pushsync_want_self_widened_total`;
- `bee_pushsync_want_self_overdraft_total`;
- `bee_process_cpu_seconds_total`, `bee_process_resident_memory_bytes` and
  `go_goroutines`;
- the reserve sample throughput, measured with
  `GET /rchash/{depth}/{anchor1}/{anchor2}` instead of waiting for the node
  to be selected in the storage lottery.

**What rchash measures** (**code**): the handler calls the agent's
`SampleWithProofs` (`pkg/api/rchash.go` 125), which builds the reserve sample
and its inclusion proofs. It does so without `WithLotterySample`, so unlike
the lottery's own sample (`pkg/storageincentives/agent.go` 1034) it shares
the bounded eviction-pause budget of `pkg/storer/pausebudget.go` and takes
the non-lottery branch of `minBatchBalance`, and it also builds proofs. Its
time is therefore not the time of a real sample. It is a relative measure,
taken the same way on both nodes.

**Why throughput, not completion time.** **Measured** (by the operator, on a
flooded mainnet node, 16 December 2026, 18:43 UTC, host load about 125): an
rchash at the committed depth had iterated 351,180 chunks after 404.9 s,
about 870 chunks per second, when it was cancelled. A real lottery sample on
the same host that morning, at a load of 25 to 40, iterated 3,700 chunks per
second. A full sample on that node is about 2.32 million chunks. A 300 s
rchash therefore cannot finish on a flooded node, so the canary measures how
many chunks a run iterates per second, not how long a full run takes.

The pass rules below are fixed now, before any run.

### 1. Canary

By operator decision, the canary runs in two stages. All nodes on a host
share its CPU, so a canary on one node can only prove the mechanism; whether
the host recovers is shown only when every flooded node on it has the
setting on. Both stages need the operator's approval.

#### Builds and rollback

- **Canary build:** branch `canary/979-on-rc1` at `0b88e8e5b`, which is
  v0.1.6-rc.1 (`ae3046f5`) plus the four code commits of this change. The
  production code behaves the same as the code pull request #981. The two
  later commits of #981 are not on the canary branch: one adds pushsync
  tests, the other moves the reading of the setting in `cmd/bee/cmd` into a
  tested helper with the same behaviour. The branch also carries one
  stray `docs/DIFFERENCES.md` row left from resolving a conflict, which has
  no effect on the binary.
- **Rollback binary:** the released v0.1.6-rc.1.
- **Rollback** means returning a node to v0.1.6-rc.1 under the restart rule,
  not only setting the option to false. It is applied after a stage ends
  Negative or Inconclusive, after a stop, and at the end of the canary unless
  the operator decides otherwise.
- Nodes run at the default log verbosity, at which the Info-level
  `reserve sampler finished` lines that rchash throughput is read from are
  printed.

#### Rates

- A **rate** is the counter's increase over the window divided by the
  window's length. A restart resets the node's counters; the value before the
  restart is added back.
- Push rates are compared as ratios (canary / comparison node in stage 1,
  host / comparison host in stage 2), because the external flood changes
  over time.

#### Restart rule

Every restart of a staked node (a build change, a switch-on, a switch-off, or
a stop) happens only when the node's `/redistributionstate` shows all of:

- `revealPending` false;
- `lastSelectedRound` below the current `round`. If `lastSelectedRound`
  equals `round`, wait until the claim phase of that round is over;
- `phase` is `commit` or `reveal`, never `claim`, and the restart does not
  start in the last 5 blocks of the reveal phase, because the `phase` field
  is updated by the agent's block poll and can lag the chain by a few blocks: the claim phase is when a
  winner sends its claim and when a node whose neighbourhood is chosen for
  the next round starts sampling, before `lastSelectedRound` is raised
  (checked in code, `agent.go`, `handleSample`);
- the current `block` at or after `safeToRestartAfterBlock`, where the field
  exists.

"Turn the setting off" under the stop rule means: at the next moment this
rule allows.

#### Readable signals

The stop rule and the rchash start check read only these signals:

- `bee_storageincentives_commit_phase_errors`,
  `bee_storageincentives_reveal_phase_errors` and
  `bee_storageincentives_claim_phase_errors`;
- `bee_storageincentives_late_lottery_cancellations{phase}` and
  `bee_storageincentives_neighborhood_selected`;
- the log line `phase failed` with `phase=sample`
  (`pkg/storageincentives/agent.go` 260);
- `/redistributionstate` (`pkg/api/redistribution.go`): `round`,
  `lastSelectedRound`, `hasCommittedThisRound`, `hasRevealedThisRound`,
  `revealPending`, `lastSampleDurationSeconds`, `isFrozen` and
  `lastFrozenRound`.

A **failure** is any of:

- an increase of any of the three phase-error counters or of
  `late_lottery_cancellations`;
- a `phase failed` line with `phase=sample`;
- a node with `lastSelectedRound == round` whose `hasCommittedThisRound` is
  still false when the commit phase ends;
- a round in which `hasCommittedThisRound` is true but `hasRevealedThisRound`
  is still false when the reveal phase ends.

A **freeze** is `isFrozen` true or a rise of `lastFrozenRound`. It is the
most serious failure.

`bee_storageincentives_reveal_not_owed` is not a failure: it counts reveals
the node correctly did not send.

#### Stop rule

Checked at every 1-minute sample, on every staked node of the host.

- A failure on **any** node of the host stops further rchash runs at once.
  They resume in the next round if no further failure happened in the round
  of the failure, unless the failure was on the canary.
- A failure on the **canary** in stage 1 also rolls it back at the next
  safe moment, and the stage ends. Stage 2 has its own failure rules (see
  Stage 2).
- A failure on the **comparison node** is recorded and stops rchash for that
  round, but turns nothing off.
- **Background rate:** the flood already causes failures. In stage 1, the
  host's failures per round in the 3 rounds before the stage 1 before window
  are recorded and reported with the result. In stage 2, the background rate
  is the failures per round of the same set of nodes that will be switched
  on, in the 3 rounds before the stage 2 before window; stage 2's rules
  compare against that rate. The stage 1 canary is left out of that count,
  because its setting is already on. Per-node failure counters are scraped
  for every node on the host from stage 1 onwards, so the rate can be
  computed after the set is fixed.
- **Canary resources:** turn the setting off at the next safe moment if the
  canary's `go_goroutines` exceeds twice its before-window mean, or its
  resident memory (`bee_process_resident_memory_bytes`) stays above 90 % of
  its `GOMEMLIMIT` for 5 minutes. `GOMEMLIMIT` is read from the node's
  process environment (its systemd unit), not from a metric.
- **Hard memory ceiling:** if the canary's resident memory comes within 10 %
  of its systemd `MemoryMax`, where one is set, stop the node at once with a
  graceful stop, which waits for a pending reveal (`stop-wait-for-reveal`).

#### rchash runs

- **Depth:** the node's committed depth (storage radius plus
  `reserve-capacity-doubling`).
- **Anchors:** each node uses its own overlay address as both anchors, the
  same for every run on that node. **Code:** `sampleBins`
  (`pkg/storer/sample.go` 760-767) reads only bin `p`, the proximity of
  overlay and anchor, when `p` is below the committed depth, and finds no
  bins at all (`ok` false) when that bin is below the storage radius; the
  anchor-proximity filter (`sample.go` 305) also comes before the count
  `TotalIterated++` (`sample.go` 320). An arbitrary anchor therefore makes a
  run iterate a different, often empty, part of the reserve. The node's own
  overlay makes every run iterate the node's whole neighbourhood.
- **Duration:** each run lasts a fixed 300 s and is then cancelled: the HTTP
  client timeout is 300 s, and **code:** the handler passes the request's
  context to `SampleWithProofs` (`pkg/api/rchash.go` 125), so the sample
  stops with the request.
- **Throughput of a run** (**code**, `pkg/storer/sample.go` 588 and 705): on
  cancel the node logs `reserve sampler finished with error` with the run's
  `duration` and its stats, including `TotalIterated`. Throughput is
  `TotalIterated / duration`, in chunks per second, with the **logged**
  duration, not the wall-clock time of the request (see side effects).
- **When a run may start** (**code**: the lottery's sample starts when the
  claim phase begins and may run until the end of the next commit phase,
  `pkg/storageincentives/agent.go` 237 and 280-291): only at the start of a
  commit phase, at block 0 to 5 of the round, so that it ends before the
  claim phase, when the next lottery sample may start. Never on two nodes of
  the host at the same time.
- **Block time:** the time from the start of the round to the claim phase is
  (round length in blocks / 2) x block time. It must be at least 330 s: a
  run may start up to 25 s into the round and lasts 300 s. With 152-block
  rounds at 5-second blocks it is 380 s. The chain's block time is checked
  before the first run. After a switch to 2-second blocks it is 152 s, there
  is no window, and the sample part is reported as not measured.
- **Start check:** before each run, at block 0 to 5, no staked node on the
  host may have `lastSelectedRound == round` (at that point this is what
  "computing a sample" means), `revealPending` true, or a failure in the
  current round. Otherwise skip that round.
- **Reason for the start rules:** an rchash run reads the reserve and
  competes with a real sample for the same CPU and disk (**inference**), on
  this node and on the other nodes of the host.

**Side effects of a run** (**code**): rchash marks the node as sampling
(`samplingActive`, `pkg/storer/evictionsample.go` 65), which pauses the
puller's sync workers for the length of the run (`waitWhileSampling`,
`pkg/puller/puller.go` 456). Before it starts, it waits for an eviction that
is already in progress, without checking its context
(`evictionsample.go` 67-68), so the wall-clock time can include that wait.
Throughput uses the logged duration for that reason.

#### Stage 1: mechanism

- **Canary node:** one flooded staked mainnet node, on the canary build, with
  the setting on after the switch.
- **Comparison node:** another flooded node on the same host, on the same
  build with the setting off throughout, with the same `GOMEMLIMIT` and a
  push rate within plus or minus 25 % of the canary's at the time the two
  are chosen. Its overlay must not share a prefix with the canary's at or
  beyond the canary's storage radius
  (`proximity(comparison, canary) < canary radius`), so that the two nodes
  are not in the same neighbourhood. This does not keep the canary's widened
  forwards away from the comparison node: a widened target shares exactly
  the chunk's proximity to the canary, which is below the committed depth,
  so the comparison node can be one of those targets. To keep that from
  biasing stage 1 towards Positive, the comparison node's own received rate
  must not rise by more than 10 % from the before window to the after window
  relative to the host's flooded nodes other than the canary and the comparison node; if it does, stage 1 is
  Inconclusive. The canary's `want_self_widened` increase is reported next to
  the comparison node's received increase.

Sequence:

1. Optional extra baseline: both nodes on the current release.
2. Restart both nodes onto the canary build with the setting off. From here
   on the counters of this change exist on both nodes.
3. **Before window:** 4 rounds.
4. **Mechanism precondition,** checked at the end of the before window: on
   the canary, the `want_self_stored{depth="outside"}` rate is at least 1 per
   second and at least 50 % of its `bee_pushsync_total_received` rate. If it
   is not, stop: the hypothesis is rejected for this node, and the setting is
   not switched on. (A lower share could produce a misleading Negative,
   because the change cannot remove pushes that are not want-self stores.)
5. Restart the canary with the setting on. This round is round 0.
6. **After window:** rounds 1 and 2 after the switch. A round lost to a
   failure or to a restart that the restart rule delayed extends the window
   by one round, at most 2 extension rounds.

Table: stage 1 pass rules

| Result | Rule |
|---|---|
| Positive | The canary's `want_self_stored{depth="outside"}` rate falls by at least 90 % from the before window to the after window, **and** the ratio of the canary's `bee_pushsync_total_received` rate to the comparison node's falls by at least 50 %, **and** no stop rule fired: no failure and no resource stop on the canary |
| Negative | The received-rate ratio falls by less than 20 % |
| Inconclusive | Anything else |

There is no throughput rule in stage 1. rchash runs are optional there and
reported as context only. If stage 1 is not Positive, the canary is rolled
back to v0.1.6-rc.1 under the restart rule, and stage 2 does not start.

#### Stage 2: host

Only after stage 1 is Positive.

- **Nodes switched on:** every flooded node of the stage 1 host, where
  flooded means a `bee_pushsync_total_received` rate above 50 per second at
  the time of the decision, measured over 60 s. They are restarted onto the
  canary build with the setting on one at a time, each under the restart
  rule.
- **Comparison host:** another host with the same CPU type, left unchanged.
  It needs at least 1 flooded node above 50 per second, and a summed
  `bee_pushsync_total_received` rate within plus or minus 50 % of the canary
  host's at the time of the decision. The baseline differences between the
  two hosts, including different memory limits, cancel in the before/after
  ratio.
- **Before window:** the 4 rounds before the first stage-2 restart.
- **After window:** rounds 1 to 4 after the last restart.
- **Extension:** each window may be extended by up to 2 rounds, until it
  holds 3 rchash runs on each host; otherwise the rchash part is not
  measured.

Measures, for both hosts:

- host load, the 1-minute load average, as the mean per round;
- the sum of `bee_pushsync_total_received` rates across the host's nodes;
- rchash throughput on **one node per host**: the stage 1 canary on the
  canary host, and one flooded node on the comparison host, each with its own
  overlay as anchor, at least 3 runs per window (rule 7: report the spread
  and the host load during each run). Runs on different hosts may overlap,
  because they do not share a CPU; on one host there is never more than one
  run at a time;
- real lottery outcomes on the host: rounds selected (`neighborhood_selected`),
  commits made, sample durations (`lastSampleDurationSeconds`), and failures.

**Failures in stage 2.**

- **A freeze** on any switched-on node: roll back all switched-on nodes at
  once, each with a graceful restart under the restart rule, and end the
  canary.
- **Otherwise**, failures are counted per round across the switched-on
  nodes. If, over at least 4 rounds of the after window, that rate exceeds
  the stage 2 background rate per round by more than 0.25 failures per round,
  roll back all switched-on nodes at safe moments.

Table: stage 2 pass rules

| Result | Rule |
|---|---|
| Positive | Host load relative to the comparison host falls by at least 30 % from the before window to the after window, **and** the ratio of median rchash throughputs, canary host against comparison host, after against before, is at least 1.5, **and** the switched-on nodes' failure rate per round is no higher than the stage 2 background rate per round |
| Negative | Host load relative to the comparison host falls by less than 10 % |
| Inconclusive | Anything else; also when the rchash part is not measured |

**Sample time against the issue.** The issue accepts the change when the
sample time returns to the pre-flood range. Since nodes on one host share its
CPU, that is tested at host level, as the stage 2 throughput rule above.

**The operator's goal, not a pass condition:** every node of the host that
is selected completes its sample inside the window. **Inference:** a full
sample of about 2.32 million chunks within the sampling budget of 112 blocks
(`samplingBudgetBlocks`, `pkg/storageincentives/agent.go` 151), 560 s at
5-second blocks, needs about 4,140 chunks per second.

**Rollback:** every stage-2 node back to v0.1.6-rc.1, one at a time, each at
a moment the restart rule allows; after a freeze, as described above.

The overdraft counter is read alongside: if the canary's want-self stores
continue at a high rate and most of them are matched by
`want_self_overdraft`, the alternative explanation holds and the change is
not the fix.

**Watching for the residual cycle.** The canary observation also watches for
the residual case described under Design: a peer that is reachable in this
node's view but not public in its own, and sends the chunk back. Such a cycle
shows as a rise of `want_self_overdraft` together with a rise of the
received rate on the canary relative to the comparison node. That case
already exists on today's healthy path; the observation checks that the
setting does not make it frequent.

### 2. Bench (optional, after the canary)

Bench machines only. Three runs per arm (setting off, setting on), reported
with the spread.

- A wasp forwarder (`bench-1`) whose closer peers for a chosen address range
  are reachable but marked unhealthy. The simplest way is to delay the
  storer's status responses (network delay on the storer), so salud's
  duration check marks it.
- A strict-receipt origin (stock Bee v2.8.4) that pushes a fixed set of
  chunks in that range through the forwarder.
- **Precondition:** the origin's radius is greater than 0, and the chunks'
  proximity to the forwarder is below the forwarder's committed depth.
  Otherwise the origin accepts the forwarder's receipt, or the forwarder
  stores directly, and the loop cannot appear.
- `measurement.md` states, before the first run: the network radius, the
  chunks' proximity to the forwarder and to the storer, how the origin is
  limited to the forwarder as its only first hop, and the salud state of the
  storer as the forwarder sees it.

Definitions: **deliveries per chunk** is the increase of
`bee_pushsync_total_received` at the forwarder during the run, divided by the
number of chunks pushed. **Repeated deliveries** is that increase minus the
number of chunks pushed. **Receipts from the closer peer** is the share of
pushed chunks whose accepted receipt was signed by the storer, from the
origin's debug log.

Table: bench pass rules

| Result | Rule |
|---|---|
| Mechanism check | With the setting off, repeated deliveries are above 0, and the increase of `want_self_stored{depth="outside"}` is at least 50 % of them, in each run. If there are no repeated deliveries, the bench did not reproduce the loop and the method is changed. If the share is below 50 %, the hypothesis is rejected, whatever the setting does |
| Positive | In all 3 runs, deliveries per chunk with the setting on are at most half those with the setting off, **and** at least 90 % of receipts come from the closer peer |
| Negative | In no run do deliveries per chunk fall by at least half |
| Inconclusive | Anything else |

## Upstream portability

Nothing to port for the widening itself: Bee v2.8.4 already widens on
`ErrWantSelf`, further than this change. The forwarding-cycle exposure of
widening to unreachable peers, described under Design, is an inference about
Bee 2.8.4 and is not measured; the issue is not labelled `affects-upstream`.

## Docs

- `docs/DIFFERENCES.md`: a row under *Settings wasp adds*, noting that Bee
  v2.8.4 always widens, that wasp takes the fix early behind the setting and
  stops at reachable peers, and a row for the three counters.
- `docs/config-reference.yaml`, `packaging/bee.yaml` and its scoop and
  homebrew copies, `packaging/docker/env` and
  `packaging/docker/docker-compose.yml`: the setting, its default and its
  costs.
