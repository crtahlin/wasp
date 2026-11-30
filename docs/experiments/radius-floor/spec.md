# Storer: a doubled node does not lower its radius below its neighbourhood's depth, or into a lower radius that is already full

Issue: [#822](https://github.com/crtahlin/wasp/issues/822). Type: fix. Areas: storage, incentives. Stake risk: yes.
Builds on #696 (`docs/experiments/radius-decrease-after-sync/spec.md`, the settle window) and #583 (the stall gate). Related: #658 and #663 (`docs/experiments/lottery-gate-expiry-and-depth/spec.md`, when a selected node sits out a round).
Amended by [#877](https://github.com/crtahlin/wasp/issues/877) on 2026-11-30: when the network depth M is not robust, the floor is capped by the last robust M (`M_last`) instead of being taken from N alone. The amendment changes part 1 of the Design, the Trade-offs, the Tests, the Measurement and the Operator decisions. It lands before the implementation pull request #824, which implements it.

## Terms

- **Doubling d:** `reserve-capacity-doubling`. The reserve capacity is the base capacity times 2^d, and the **committed depth** is radius + d (`CommittedDepth`, `pkg/storer/reserve.go:708-714`). It is the depth the node samples and reveals at.
- **Reserve worker check:** the `thresholdTicker` case of `reserveWorker` (`pkg/storer/reserve.go:326-364`), every `reserve-wakeup-duration`, 15 minutes by default.
- **Decrease condition:** `count < threshold(capacity) && SyncRate() == 0 && radius > minimumRadius` (`reserve.go:347`), with `threshold(capacity) = capacity * 5 / 10` (`reserve.go:81`) and `count` the reserve chunks at or above the radius.
- **Unreserve loop:** `unreserve` (`reserve.go:568-671`). When the reserve is over capacity it evicts, batch by batch, chunks in bins below the radius, up to the eviction target (size minus capacity); if that does not reach the target it raises the radius by one and repeats.
- **Neighbours:** connected full-node peers within the node's storage radius that answered the status request in the last salud pass (`peer.neighbor`, `pkg/salud/salud.go:170`).
- **Neighbourhood depth N:** the most common committed depth among the neighbours, as salud computes it (`committedDepth`, `salud.go:316-334`, the second return value, today exported only as the gauge `bee_salud_neighborhood_radius`).
- **Network depth M:** the most common committed depth among all peers that answered, from the same salud pass (the first return value; salud already publishes it to `SubscribeNetworkStorageRadius`).
- **Robust:** a depth from a salud reading that is at most 15 minutes old, that at least 3 peers answered for, and that more than half of them report (Design, part 1).
- **Last robust network depth M_last:** the value of M at the most recent reserve worker check whose reading had a robust M. It is unset from the start of the process until the first such check (Design, part 1, #877).
- **Floor F:** `max(minimumRadius, min(N, M_last) - d)`, defined only when N is robust and M_last is set (Design, part 1). When M is robust at the check, M_last equals M, so this is `max(minimumRadius, min(N, M) - d)`.
- **Held at r - 1:** the number of reserve chunks the node already stores in bins at or above r - 1, that is `count` plus the chunks it holds in bin r - 1.

## Problem

Measured on production nodes on 2026-10-19, build 7158c0ed9, mainnet network depth 10. These are the operator's measurements; this spec did not repeat them.

- A doubling-1 node (capacity 2^23 = 8,388,608 chunks) holds about 4.06 M chunks within radius 9, under the threshold of 4,194,304.
- Every 30 minutes it logs `reserve radius decrease radius=8`; about a minute later an unreserve at radius 8 evicts a few chunks and logs `reserve radius increase radius=9`.
- At radius 8 it commits at depth 9 while its neighbourhood plays at depth 10.
- In one cycle it settled at radius 8 with 8.37 M chunks, just under capacity, and stays there until new data fills it.
- The median node in the same fleet holds 4.59 M within radius 9; another holds 4.29 M, 2.4 % over the threshold. Any neighbourhood that holds less than half of a doubled node's capacity triggers the decrease, so this is general for doubling nodes.

### What the code says (read, not measured)

The measured sequence matches the code, step by step:

1. **The decrease.** At radius 9 the decrease condition holds (4.06 M < 4,194,304, rate 0 once the puller is idle). After the #696 settle window the check lowers the radius to 8.
2. **The refill overflows.** The reserve is full at radius 9 before the decrease, because the unreserve loop evicts only down to capacity: the bin 8 chunks from the previous cycle are still there, outside the radius. After the decrease the puller fetches the missing bin 8 chunks, the reserve goes over capacity, and the unreserve loop at radius 8 finds only a few chunks below bin 8 to evict ("evicts a few chunks"), so it raises the radius to 9 and evicts in bin 8 down to capacity. The next cycle starts from the same state.
3. **The 30-minute period.** After the increase the puller acts on radius 9 within one recalculation, so `ActedOnRadius` reports radius 9 with a fresh `since`. The next check (15 minutes after the decrease) finds the settle window still running and defers (`puller_settling`); the check after that decreases again. Without #696, as on upstream, the period would be 15 minutes (hypothesis, from the code).
4. **The depth.** At radius 8 the committed depth is 9. salud marks the node unhealthy when its neighbourhood depth equals the network depth and its own committed depth differs (`salud.go:247-250`), and the storage incentives agent then skips a round (`pkg/storageincentives/agent.go:540`). So for most of the time at radius 8 the node cannot win. The freeze risk is in a narrower window: salud passes are up to 5 minutes apart, and the agent reads the health flag once per phase (`agent.go:250`), so a sample taken between the decrease and the next salud pass is made, committed and revealed at depth 9, against a neighbourhood revealing at depth 10.

Point 4 qualifies the issue's "risks a freeze": the risk is real but limited to that window; the larger cost is skipped rounds. This is reasoned from the code, not measured.

### Why the decrease rule is wrong for a doubled node

The rule says: under half capacity, one step down roughly doubles the content (the sibling neighbourhood is about as large as the node's own), so it still fits. Two things go wrong for a node with d > 0:

- **The depth.** A doubled node stores 2^d neighbourhoods at depth N so that it can commit at depth N, the same depth as its neighbours. Below N - d its committed depth differs from theirs. A stock node's decrease is how a neighbourhood's depth falls; a doubled node that decreases on its own no longer commits at the same depth as its neighbourhood.
- **The fit.** "About twice" is an estimate. A node just under half capacity is, at the lower radius, at or just over capacity, and its own reserve already says so: it holds most of bin r - 1 from earlier. The rule does not look.

The same is on upstream v2.8.3: the decrease condition at `pkg/storer/reserve.go:176`, the unreserve loop's `radius++` at line 398, and salud's self-health check at `pkg/salud/salud.go:247`, checked with `git show upstream/v2.8.3:<path>`.

## Signals for the depth

| Signal | What it gives | Used? |
|---|---|---|
| Neighbours' committed depth over the status protocol (salud) | N: the depth the node's own neighbourhood commits at, already computed every salud pass, already used for the node's self-health. Reported by each peer about itself. | **Yes, primary.** |
| All peers' committed depth over the status protocol (salud) | M: the depth most of the network commits at, over far more peers than N. | **Yes, as the lead when the network shrinks, and as the cap on the floor** (part 1). |
| Reveals on chain (`Revealed` event with `depth`, `TruthSelected`, `winner().depth`, `currentMinimumDepth()`, all in the mainnet redistribution ABI, `go-storage-incentives-abi` v0.9.4) | The depth staked nodes actually revealed at, weighted by stake, but for the neighbourhood the round selected, a different one each round. | **No.** Wasp binds none of these today (the agent only checks its own reveal, `revealer.go`); adding them is a chain call or a log filter per round. Kept as an open question: a cross-check against peers that misreport. |
| Peers' storage radius via pullsync | Nothing: the pullsync messages carry cursors and chunks, not radii. | No. |
| Kademlia neighbourhood depth (`recalcDepth`, `pkg/topology/kademlia/kademlia.go:1073`) | The connectivity depth, from how many peers are connected per bin, and it follows the node's own storage radius (`SetStorageRadius`). It says nothing about the reserve depth of others, and using it would be circular. | No. |

## Hypothesis

1. A doubled node whose radius never goes below `min(N, M_last) - d` commits at its neighbourhood's depth, so it neither skips rounds nor risks a freeze from this cause, and the flap cannot start from a decrease below that floor.
2. A decrease that goes ahead only when the chunks held at r - 1 are clearly under capacity no longer starts the flap for any node, doubled or not, and costs nothing: when they are not under capacity, the decrease cannot give the node room, so it would only refill bin r - 1 and step back.

## Design

All in `pkg/storer` except the salud export and the wiring. Order in the reserve worker check:

```
case <-thresholdTicker.C:
    radius := db.reserve.Radius()
    count := reserveWakeupScan(...)            // unchanged
    lift to the floor (part 2)                 // new, before the stall gate: it is an increase
    stall gate (#583)                          // unchanged
    if decrease condition {                    // unchanged
        floor (part 1)                         // new: reason below_neighbourhood_depth
        fit check (part 3)                     // new: reason lower_radius_full
        #696 deferral                          // unchanged
        radius--                               // unchanged
    }
```

A deferral is counted once per check, under the first reason that applies.

### 1. The floor (doubled nodes only)

**salud exports the reading.** `committedDepth` also returns, for the neighbourhood and for the network, how many peers answered and how many of them report the most common depth. salud keeps the last reading with its time and implements a new interface defined in `pkg/storer` (salud imports `storer`, so the interface lives there):

```go
// DepthReporter is implemented by salud. It reports the committed depths the
// neighbours and the network play at, as the last salud pass computed them (#822).
type DepthReporter interface {
	CommittedDepths() (DepthReading, bool) // false before the first pass
}

type DepthReading struct {
	Neighbourhood, Network     uint8     // most common committed depth
	Neighbours, NeighboursAgreeing int       // neighbours that answered; of them, at Neighbourhood
	Peers, PeersAgreeing           int       // all peers that answered; of them, at Network
	At                             time.Time // when the pass finished
}
```

`node.go` calls `localStore.SetDepthReporter(saludService)` next to `SetPostageSyncHealth`, before `StartReserveWorker`, on every full node; the storer ignores it when d = 0. Without a reporter (the existing tests, a light node) nothing changes.

**When the reading is robust.** Each depth is used only when at least 3 peers answered for it and more than half of them report the most common value (so a tie, or a spread such as 2 at 10 and 2 at 9, is not robust), and the reading is at most 15 minutes old (three salud passes at its maximum interval of 5 minutes). N and M come from the same salud pass and share its age.

**The last robust network depth M_last (#877).** At every check the worker first updates M_last: if the reading's M is robust, M_last becomes that M. This happens whether or not N is robust, and only from a reading that passes the 15-minute age rule. Then:

- both robust: `F = max(minimumRadius, min(N, M) - d)`, and M_last equals M;
- only N robust, M_last set: `F = max(minimumRadius, min(N, M_last) - d)`;
- only N robust, M_last not set (no robust M since the process started): no floor; the fit check (part 3) still applies;
- N not robust: no floor; the fit check (part 3) still applies.

The first two cases are one rule, `F = max(minimumRadius, min(N, M_last) - d)`, because M_last was just set to M in the first. The rule this replaces used `N - d` in the second case, with no cap from M.

The open cases are decided as follows.

- **No robust M yet: no floor.** The alternative, `N - d`, is the uncapped rule this amendment removes: for as long as M stays not robust, a majority of 3 or more neighbours reporting a false depth could set the floor, and through the lift (part 2) raise the radius, with no upper bound. With no floor the node behaves as it does without this spec, plus the fit check, which on its own already defers the decrease in the measured flap (Problem, point 2). The gap is short in the expected case: salud's first pass runs as soon as the start-up stabilizer reports ready (`worker`, `pkg/salud/salud.go`), and a floor needs two checks (30 minutes) to settle after it in any case, so a freshly started node has no settled floor for its first half hour under either rule. The choice only matters on a node whose M is not robust from the start, and that node then loses the floor rather than taking an unbounded one. How often M is not robust on mainnet is not measured; the Measurement records it.
- **Memory only, not persisted.** M_last lives in the reserve worker's floor state next to the settled floor, which is also kept only in memory. A restart clears it. Persisting it would not give a restarted node a floor sooner, since the floor still needs two checks to settle, and the stored value would be of unknown age after the node had been stopped for hours or days. It would also add on-disk state that the previous build, the rollback target, would have to ignore.
- **No expiry.** M_last is replaced at every check with a robust M and is otherwise kept until the process ends. The 15-minute rule decides whether a reading describes the present; M_last is by definition a past value, and giving it the same limit would leave the same choice as before any robust M, no floor or the uncapped `N - d`, after 15 minutes. A kept M_last is the more useful of the three, because its effect is bounded both ways: through `min` the floor is never above `N - d`, the depth the current robust neighbourhood reports, and never above `M_last - d`, a depth a strict majority of all answering peers did report. What a stale M_last can still do is in the Trade-offs. M_last itself does not settle over two checks: a robust M already needs a strict majority of all peers that answered, and the floor computed from it still settles over two checks as below. Whether M stays not robust for long periods on mainnet is a question for the Measurement; if it does, an expiry is a follow-up for the operator to decide, not part of this spec.

M_last is taken only from the reading the check reads. A robust M seen in a salud pass between two checks, and replaced by a pass that was not robust before the next check, is not used. This keeps all floor state in the reserve worker, which is the only goroutine that touches it.

**A floor value is acted on only after two consecutive checks computed it.** Until then the previous settled floor stays, and before any settled floor there is none. "No floor" (N not robust at a check) is itself a value and settles the same way: one check without a robust reading keeps the settled floor, two consecutive ones clear it. So a single missed salud pass does not release the floor, and a floor does not outlive a signal that has gone for good. A salud reading that alternates between two depths does not move the radius every 15 minutes.

**The floor check.** When the decrease condition holds, d > 0, a settled floor exists and `radius - 1 < F`, the decrease is deferred, reason `below_neighbourhood_depth`.

**Why `min(N, M_last)`, and what happens when the depth changes:**

- **The network shrinks**, for example when a large postage batch expires. Chunks of a batch are spread evenly over the address space, so an expiry lowers the content of every neighbourhood alike. Stock nodes everywhere decrease first, M falls, the floor follows within two checks, and the doubled node's decrease goes ahead under the normal rule (decrease condition, fit check, #696 settle). Using M as well as N is what lets a neighbourhood made only of doubled wasp nodes decrease: none of them would lead, but M falls with the rest of the network.
- **The network or the neighbourhood grows** (N rises): the floor rises above the radius, and part 2 lifts the radius.
- **A neighbourhood deeper than the network** (N > M): the floor follows M, so a doubled node there may still decrease below N - d. Its decrease condition rarely holds in a dense neighbourhood. Recorded as a known limit, and the flap metric (part 4) would show it.
- **The network depth is not robust for a while**, for example while most peers are split between two depths during a change: the floor uses M_last, the M from before the change. See the Trade-offs for what that can do.
- **No neighbours, or too few answering** (a sparse neighbourhood, a restart before salud's first pass), **or no robust M since the start**: no floor, behaviour as today plus the fit check.

### 2. Lift to the floor (doubled nodes only)

At the check, when d > 0, a settled floor exists, `radius < F` and no reserve sample is running (`IsSampling`), the radius is raised by one step with `SetRadius(radius + 1)`. **Nothing is evicted.** The chunks in the bin below become out-of-radius chunks, which the unreserve loop evicts first when the reserve next goes over capacity, as it does for chunks below the radius today. The puller cancels that bin at its next recalculation. One step per check.

This covers a node that already sits below the floor: the node in the Problem that settled at radius 8 with 8.37 M chunks, a node restarted with a persisted radius from an older build, and a neighbourhood whose depth rose.

The lift is an increase, so it counts in `RadiusState` and the agent skips a round whose sample overlapped it (#658), as for any increase. It waits while a sample runs, so it never lands inside one. It is placed before the stall gate because the stall gate blocks only decreases.

### 3. The fit check (all nodes)

When the decrease condition holds and the floor allows it, the worker counts the chunks it holds in bin r - 1 (`IterateBin(radius - 1, 0, ...)`, one bin, only on this path), adds `count`, and defers the decrease, reason `lower_radius_full`, when

```
held at r - 1 >= capacity - capacity/16
```

So a decrease goes ahead only when at least one sixteenth of the capacity is still free at the lower radius before the puller adds anything. For the node in the Problem, held at radius 8 is about the capacity (point 2 above), so it is deferred. After a large batch expiry the held count falls in every bin, and the decrease goes ahead.

This applies to d = 0 nodes as well, because the flap does not depend on doubling: a stock-configured node just under half capacity whose lower radius is already full flaps the same way. For such a node the check only stops decreases that could not have given it room.

This is a difference from Bee for every node, not only doubled ones, so the implementation pull request adds it to `docs/DIFFERENCES.md` (rule 13), together with the floor and the lift.

The margin of 1/16 is a compiled constant. By rule 8 it becomes a setting only if the measurement shows that its value matters.

### 4. Flap detection (all nodes)

The unreserve loop's increase records whether the radius it raises to equals a radius the reserve worker decreased from within the last hour. If so: counter `bee_localstore_radius_flap_total` and a warning, `reserve radius increased again within an hour of a decrease from it` with `radius` and `since_decrease`. It changes no decision. It is the measurement's main signal, and it shows any flap the floor and the fit check miss.

### Metrics

| Metric | Type | Meaning |
|---|---|---|
| `bee_localstore_radius_decrease_deferred_total{reason}` | counter, existing (#696) | two new labels, `below_neighbourhood_depth` and `lower_radius_full`, created at start; the help text is widened from "because the puller had not yet synced" to "and why" |
| `bee_localstore_radius_floor` | gauge | the settled floor; 0 when there is none (radius 0 is never a meaningful floor on mainnet) |
| `bee_localstore_radius_floor_network_depth` | gauge | M_last; 0 while it is not set (#877) |
| `bee_localstore_radius_floor_network_depth_stale_total` | counter | checks where N was robust, M was not, and the floor used M_last (#877) |
| `bee_localstore_radius_lift_total` | counter | lifts to the floor (part 2) |
| `bee_localstore_reserve_size_at_lower_radius` | gauge | held at r - 1, set whenever the fit check computes it |
| `bee_localstore_radius_flap_total` | counter | part 4 |
| `bee_salud_neighborhood_depth_peers` and `bee_salud_neighborhood_depth_agreeing` | gauges | the two neighbour counts behind N |

### Log lines

- Debug, on a deferral, extending the existing #696 line: `reserve radius decrease deferred` with `radius`, `reason`, and per reason `floor`, `neighbourhood_depth`, `network_depth` or `held_lower`, `capacity`.
- Info, on a lift: `reserve radius raised to the neighbourhood depth floor` with `radius`, `floor`, `neighbourhood_depth`, `network_depth`.
- Info, when the settled floor changes: `reserve radius floor changed` with `old`, `new`, `neighbourhood_depth`, `network_depth`, `neighbours`.
- In the deferral, lift and floor-changed lines, `network_depth` is the value the floor used, which is M_last (#877), and `network_depth_current` says whether it came from the current reading (`true`) or from an earlier check (`false`).
- Warning, part 4.

The existing `reserve radius decrease` and `reserve radius increase` lines stay as they are, so the operator's current log searches keep working.

### Not changed

The threshold, the increase path, the unreserve loop's eviction order, the #696 settle window, the #583 stall gate, salud's own health check, and how the start radius is chosen (`waitNetworkRFunc`, `pkg/node/node.go:1540-1555`). A fresh doubled node still starts at the network's committed depth and walks down; with the floor it stops at N - d, which is where the #696 spec already says it should end.

## Trade-offs

- **Genuine decreases when the network shrinks** still happen: through M (part 1) and because a large expiry lowers the held count (part 3). The cost is up to two extra checks (30 minutes) for the floor to settle, on top of the #696 cost.
- **A node kept too high.** The floor holds a doubled node at `min(N, M_last) - d`, which is where it holds the same area as its neighbours, scaled by 2^d; that is the point of doubling. The fit check holds a node at r only when r - 1 is already within 1/16 of capacity, so the content it gives up is at most that sixteenth.
- **Trust in peers' reports.** Committed depths come from peers' own status answers. A majority of a node's neighbours (at least 3) reporting a false depth can raise N, and so the floor. salud's self-health check already trusts the same reports. Under the rule in part 1 the floor is never above `max(minimumRadius, M_last - d)`, because every floor value contains `min(N, M_last)` and there is no floor while M_last is not set. One precision: a floor value is acted on only after it has settled, that is, after two consecutive checks computed it. The settled floor is therefore at most `max(minimumRadius, M_last - d)` for the M_last of the check at which it settled. When M_last falls, the settled floor can stay above the new `M_last - d` until a new value has been computed at two consecutive checks; that delay comes from a falling M, not from what neighbours report. Neighbours that misreport can hold the node, by the floor or by the lift, no higher than `max(minimumRadius, M_last - d)` for the M_last of the check at which the floor settled. To raise M_last itself they would have to be a strict majority of all peers that answered the salud pass, not only of the neighbours. On a node connected to few full nodes, the same few peers can be a majority of both, and then the bound does not protect it; the minimum of 3 peers applies to M as well as to N. An on-chain cross-check is an open question.
- **A stale M_last.** While M is not robust the floor uses the M of an earlier check, for as long as M stays not robust (no expiry, part 1). Two effects remain possible:
  - **The network depth has risen since M_last** (the network grew while most peers were split between two depths): the floor is lower than `min(N, M) - d` would be with the true M, so a doubled node may decrease below its neighbourhood's depth and skip rounds, as it does without this spec, still limited by the fit check. This ends at the first check with a robust M.
  - **The network depth has fallen since M_last:** the floor can be higher than with the true M, but never above `N - d`. A doubled node whose own neighbourhood has not fallen is held at its neighbourhood's depth, which is the intended floor. A neighbourhood made only of doubled wasp nodes, which follows the network down only through M (part 1), waits until M is robust again. This also ends at the first check with a robust M.

  How long M stays not robust on mainnet is not known; the Measurement records it.
- **Wrong-depth windows that remain:** a doubled node over capacity at its floor still raises its radius above it (it cannot store more), a node with no robust N behaves as today apart from the fit check, and so does a node that has not seen a robust M since it started.

## Protocol impact

None. No message, field or encoding changes; the status protocol already carries each peer's committed depth, and salud already reads it. `.github/protocol-freeze.lock` is untouched. On chain, the node reveals at a depth chosen by a different local rule, through the same call with the same encoding; the intended effect is that the depth matches its neighbours' more often.

## Tests

1. **Reproduction of the flap, `TestRadiusDoesNotFlapIntoAFullLowerRadius`, portable to upstream.** A storer with a small capacity C (for example 1,024 chunks), a short `ReserveWakeUpDuration`, started with `StartReserveWorker` and a test syncer whose `SyncRate` is 0 (and, for wasp, whose `ActedOnRadius` reports the current radius with an old `since`, so #696 does not defer). The reserve holds chunks at radius r = 3: fewer than C/2 in bins at or above 3, and enough in bin 2 that the reserve is at capacity. A test goroutine plays the puller: when the radius drops to 2 it puts a few more bin 2 chunks, which takes the reserve over capacity. Over at least six checks the test records the radius timeline. **On today's code, and on unmodified upstream v2.8.3, the radius goes 3, 2, 3, 2, ... and the test fails** (it requires no decrease); with the change it stays at 3, and `lower_radius_full` is counted.
2. **Reproduction at the floor, `TestDoubledNodeDoesNotDecreaseBelowNeighbourhoodDepth`.** As test 1 with d = 1 and only a few chunks in bin r - 1 (so the fit check passes), and a stub `DepthReporter` with a robust reading N = M = r + 1. No decrease over six checks; `below_neighbourhood_depth` counted. Without the reporter the radius drops.
3. **Genuine decrease:** as test 2, then the stub lowers N and M by one; after two checks the radius drops one step, and not two.
4. **M leads:** N stays, M drops by one: the floor follows `min(N, M)` and the decrease goes ahead.
5. **Robustness:** 2 neighbours answering: no floor. 3 at r + 1 and 3 at r: no floor (no majority). A reading 16 minutes old: no floor. In each case the decrease goes ahead when the fit check allows.
6. **Settling the floor:** a reading that alternates between two depths at each check never moves the settled floor; a value seen at two consecutive checks does. One check without a robust reading keeps the settled floor; two consecutive ones clear it.
7. **Lift:** d = 1, radius r, settled floor r + 1, no sample running: at the next check the radius is r + 1, the reserve size is unchanged (nothing evicted), `radius_lift_total` is 1. With `IsSampling` true the lift waits for a later check. With floor r + 2 it takes two checks.
8. **d = 0:** with a reporter and a high floor, no lift and no floor deferral; the fit check still applies.
9. **Fit check boundary:** held at r - 1 equal to `C - C/16`: deferred; one less: decrease. The bin count comes from bin r - 1 only, and only on the decrease path (a counting stub shows no bin scan on a check where the decrease condition does not hold).
10. **Order:** the stall gate still blocks decreases first and counts no deferral; the lift happens while the stall gate is closed; a check where both the floor and the fit check apply counts only `below_neighbourhood_depth`; the #696 deferral still applies after both pass.
11. **Flap metric:** a decrease from r, then an unreserve increase to r 10 minutes later: counter 1 and the warning. The same 61 minutes later: counter 0.
12. **salud:** with a mock status service, `CommittedDepths` reports the neighbour and peer counts and the agreeing counts, the `At` time of the pass, and false before the first pass.

Tests 13 to 17 cover the cap by M_last (#877). Each uses d = 1, a radius r, a fill under half capacity with only a few chunks in bin r - 1 (so the fit check passes, as in test 2), and a stub `DepthReporter` whose reading changes by check. "M not robust" means a fresh reading with at least 3 neighbours agreeing on N and 2 peers answering for M, as in the existing "network not robust" case of test 5.

13. **M not robust uses M_last, `TestFloorUsesLastRobustNetworkDepth`.** Checks 1 to 3: N = M = r + 1, both robust; the floor settles at r. From check 4: N = r + 1 robust, M = r - 1 from 2 peers (not robust). Over six more checks the radius stays at r, `below_neighbourhood_depth` keeps counting, `radius_floor` stays r, `radius_floor_network_depth` stays r + 1, and `radius_floor_network_depth_stale_total` rises by one per check. A second case starts with robust M = r (floor r - 1) and then lets M become not robust with value r + 1: the floor stays r - 1, so the non-robust higher M does not raise it. **Mutations that must fail it:** M used whether robust or not (second case: floor rises to r, or the first case: floor falls); M_last ignored, the branch reverting to `N - d` (second case: floor rises to r); the stale counter not incremented, or incremented when M is robust.
14. **M_last follows each robust reading, `TestLastNetworkDepthUpdatesOnEachRobustReading`.** The test asserts the settled floor (`radius_floor`) and `radius_floor_network_depth` after each check. Phase 1, checks 1 to 3: N = r + 2 and M = r + 1, both robust; the floor settles at r from check 2, and M_last is r + 1. Phase 2, check 4: N robust, M not robust; check 5: N not robust (2 neighbours), robust M = r. M_last is r from check 5, although N was not robust there. Phase 3, checks 6 to 8: N = r + 2 robust, M not robust; the floor is r - 1 from check 7 (computed at checks 6 and 7 from M_last = r). Phase 4, check 9: robust M = r + 1; check 10: M not robust; the floor computed at both is r and settles at check 10. **Mutations that must fail it:** M_last set once and never replaced (floor stays r in phase 3); M_last replaced only when N is also robust (M_last stays r + 1 at check 5, floor stays r in phase 3); M_last cleared by a check without a robust M (no floor in phase 3).
15. **No robust M since the start, `TestNoFloorBeforeARobustNetworkDepth`.** From the first check: N = r + 1 robust, M not robust. The radius drops below r when the #696 settle window allows it; `below_neighbourhood_depth` is not counted; `radius_floor` and `radius_floor_network_depth` stay 0. A second case starts the node at radius r - 1 with the same readings: no lift. Then the stub turns M robust at r + 1: the floor settles at r after two checks, and the lift raises the radius to r. A third case first returns readings older than 15 minutes with a robust M, then fresh readings with M not robust: no floor. **Mutations that must fail it:** `N - d` used while M_last is not set (the radius stays at r in the first case, and the second case lifts before M is robust); M_last treated as set from the start, for example initialised to N (same failures); M_last taken from a reading older than 15 minutes (third case: a floor settles).
16. **A restart clears M_last, `TestLastNetworkDepthNotPersisted`.** A node that has a settled floor from a robust M is closed and opened again on the same data directory with a reporter whose M is not robust and whose N is robust. Over four checks after the restart there is no floor: `below_neighbourhood_depth` is not counted and `radius_floor_network_depth` is 0. **Mutation that must fail it:** M_last written to and read back from the store.
17. **Misreporting neighbours cannot lift above M_last - d, `TestMisreportingNeighboursCappedByLastNetworkDepth`.** Checks 1 to 3: N = M = r + 1, both robust; the floor settles at r. From check 4: 4 of 5 neighbours report r + 4, so N = r + 4 is robust; 20 peers answered in total and no depth has a strict majority among them, so M is not robust. The node starts at radius r - 1. Over eight checks the lift raises the radius to r and no further, `radius_lift_total` is 1, and the settled floor never exceeds r. A variant in which the same 4 neighbours are a strict majority of all peers that answered (5 peers in total) gives a robust M = r + 4, and the radius is lifted to r + 3. The variant documents the limit stated in the Trade-offs: the cap does not hold when the misreporting peers are a majority of all answering peers. **Mutation that must fail it:** `min(N, M_last)` replaced by N in the branch where M is not robust (the first case lifts the radius to r + 3).

The existing "network not robust" case of test 5, which today expects the radius to stay at `N - d` with M from 2 peers and no earlier robust M, changes its expectation under this amendment: there is no floor, and the decrease goes ahead when the fit check allows it. Test 15 replaces it.

**Mutation checks** (each must make a named test fail, and each is checked as applied before it is run, per the playbook):
floor check removed (2); `<=` instead of `<` in `radius - 1 < F` (2, 3); `min(N, M)` replaced by N (4); peer minimum ignored (5); majority ignored (5); age ignored (5); floor applied without settling (6); settled floor cleared by a single unrobust check, or never cleared (6); lift removed (7); lift evicts (7, reserve size); lift ignores `IsSampling` (7); floor or lift applied when d = 0 (8); fit check removed (1, 9); margin `>` instead of `>=` (9); held count starting at r instead of r - 1 (9, 1); bin scan on every check (9); lift after the stall gate (10); deferral counted twice (10); flap window ignored (11); and the mutations listed under tests 13 to 17.

Race detector on `pkg/storer` and `pkg/salud`; check the exit status directly.

**Upstream check, part of the implementation:** run test 1 on an unmodified `upstream/v2.8.3` worktree (without the `ActedOnRadius` method, which upstream ignores anyway). If the radius alternates, the `affects-upstream` label on #822 stands, with what was run; if not, the label is removed and the reason recorded.

## Measurement

Only on bench-1 and bench-2, never on production fleet hosts. Capacity measured by the operator on 2026-10-19: both have 8 cores and 15 GB of RAM; bench-1 has 60 GB of free disk, enough for one doubling-1 mainnet node (about 35 GB), and bench-2 has 8.5 GB, enough for no node data. bench-2's disk will not be grown, so bench-2 runs code-level tests only, and every mainnet measurement is on bench-1.

### (a) Code-level tests, on bench-2 or locally

The unit and integration tests above, including the flap-loop reproduction (test 1) and its run on an unmodified `upstream/v2.8.3` worktree. They need no reserve on disk beyond what the tests create. The no-flap check for a node without doubling stays a unit test only (tests 1 and 8); it is not measured on mainnet.

### (b) One doubling-1 mainnet node on bench-1, before and after

**Set-up.** One full node with `reserve-capacity-doubling` 1, a fresh data directory and fresh keys, unstaked (the radius logic does not depend on the lottery). Its overlay is mined with `target-neighborhood` into a neighbourhood known to hold fewer chunks within radius than half of the doubled capacity. The operator supplies the target bits privately; they are not written in this spec, in `measurement.md` or in the results, which give only the neighbourhood's within-radius count as a fraction of the threshold.

**Order, on the same data directory:**

1. **Initial fill on `main`.** The arms are timed from the end of the fill: the first time the within-radius count stops rising for an hour.
2. **Arm 1, 24 hours on `main`, extended to at most 48 hours.** Arm 1 must reproduce the problem. "Reproduced" holds if **either** condition is met:
   - **(a)** at least 2 decrease and increase cycles, counted from the `reserve radius decrease` and `reserve radius increase` log lines (the flap counter does not exist on `main`), with their times recorded; or
   - **(b)** the node's committed depth is below the network depth for at least half of the arm, not counting the first 45 minutes after the start. Sitting at the wrong depth is the harm, whether or not the radius flaps. A fresh node that fills at the lower radius and just fits under capacity stays there without flapping, as one production node did.

   If neither holds after 24 hours, arm 1 is extended to at most 48 hours. **If neither holds then either, the result is "not reproduced" and arm 2 does not run.** The results say which condition held, and when.
3. **Arm 2, 24 hours on the change.** The binary is swapped and the data directory kept, so the change starts from the state arm 1 left, which also exercises the lift if the node is below the floor at the swap.

**Pass, for arm 2:**

- no decrease below the floor;
- if the node was below the floor at the swap, it lifts to the floor (`radius_lift_total` at least 1, and the lift log line);
- `radius_flap_total` stays 0;
- the committed depth equals the network depth throughout, apart from the first 45 minutes after the swap (salud's first passes after the restart plus the two checks a floor needs to settle);
- no other regression compared with arm 1: reserve size and within-radius count, pull sync rate and puller errors, and the count of warning and error log lines.

**Recorded in both arms:** the radius and committed depth timeline from `/status`; salud's neighbourhood and network depth with their peer counts; the self-health warning count; reserve size, within-radius count and the threshold; the decrease and increase log lines. In arm 2 also `radius_flap_total`, `radius_lift_total`, `radius_decrease_deferred_total` by reason, `radius_floor`, `reserve_size_at_lower_radius`, `radius_floor_network_depth` and `radius_floor_network_depth_stale_total` (#877).

**How often M is not robust (#877).** Salud's network depth and peer counts are recorded in both arms, so the results can report, for each arm, the share of salud passes in which M was not robust and the longest run of consecutive passes without a robust M. Arm 2 also gives the share of checks that used M_last (`radius_floor_network_depth_stale_total` against the number of checks). These numbers decide whether M_last needs an expiry (part 1). This one node and one neighbourhood can show that M is not robust for long periods; they cannot show that it never is.

**Cost to other nodes.** One fill only, about 34 GB of pull sync from the node's mainnet neighbours, who pay for it in upload bandwidth and disk reads. Arm 2 reuses the data directory, so it adds no second fill.

**Order on bench-1.** bench-1's disk is shared with the separate cgo soak (#810, #817), which needs at least 45 GB free. The soak runs first, for 24 hours, starting 2026-10-19. This run starts only after the soak has ended and its data directories have been removed. This node's data directory is removed when this run ends.

### Limits of this design

It is one neighbourhood, measured before and after rather than as two nodes side by side, with no repetition. Rule 7 asks for three runs per condition; the operator chose this design for the disk available, and the results must say so. It cannot rule out:

- **a change in the neighbourhood between the arms.** New data could arrive during arm 2 and lift the within-radius count above the threshold. The decrease condition would then not hold, and "no flap" would show nothing about the change;
- **a change in the network depth** during either arm, which moves the floor and the conditions together;
- **effects of the restart at the swap**, for example peers that do not reconnect, which arm 1 does not have;
- **variation between neighbourhoods:** a neighbourhood further below, or closer to, the threshold could behave differently.

**How the analysis guards against the first two.** The within-radius count is plotted against the threshold over time in both arms, with the network and neighbourhood depth beside it. Arm 2 counts as a pass only if the decrease condition held for a substantial part of it: the count below the threshold, and `radius_decrease_deferred_total` with reason `below_neighbourhood_depth` or `lower_radius_full` rising in at least a quarter of the checks after the first 45 minutes (the #696 reasons do not count, since they also occur on `main`). A deferral is counted only when the decrease condition held, so this shows that the change, not the data, prevented the decrease. If the count stays above the threshold for most of arm 2, or the network depth changes, the result is "inconclusive", not a pass. The deferral reasons also show which part blocked each decrease. With the floor checked first, the fit check is expected to show no deferrals on this node; tests 1 and 9 cover it.

**Genuine decreases** are covered by tests 3 and 4, and the use of M_last by tests 13 to 17. If the network depth falls during arm 2, the results report whether the node followed within two checks; if it does not fall, the results say this was not observed.

**Negative result:** in arm 2 the node flaps, decreases below the floor, stays below the floor, or commits at a depth other than the network depth after the first 45 minutes while the decrease condition holds; or the floor is missing for more than 10 % of the checks, which would mean the status-protocol signal is not robust enough on mainnet. A floor missing because no robust M has been seen since the start counts as missing.

## Rollout and rollback

A code change with no setting. The issue carries `stake-risk`, so by rule 4 the implementation pull request merges only on the operator's decision, after its review. It ships in the next build. Order: bench-1 (the measurement above, after the cgo soak has ended), then a single production node on the operator's decision, then the rest. Rollback is the previous build; the persisted radius is valid for it, and it resumes today's behaviour (including the flap). M_last is kept only in memory (part 1), so the amendment adds nothing on disk that a rollback has to handle.

The #877 amendment is merged before #824, and #824 implements it before it merges. #824 is not merged, so the uncapped `N - d` rule has not reached `main`.

## Upstream portability

The defect is present, unmodified, in upstream v2.8.3 (paths and lines under Problem). Upstream would need:

- the fit check (part 3): self-contained in `pkg/storer/reserve.go`, about twenty lines and one bin scan; test 1 runs on upstream as written;
- the floor and the lift (parts 1 and 2): salud already computes N and M, so it needs only to export the counts behind them, the `DepthReporter` interface in `pkg/storer`, one call in `node.go`, and M_last in the reserve worker's memory (#877);
- nothing from #696 or #583: the parts are independent of the settle window and the stall gate, though without the settle window upstream would flap every 15 minutes rather than 30.

A row for #822 is added to `docs/UPSTREAM.md` with this spec.

## Configuration

None. The constants (fit margin 1/16, at least 3 peers and a strict majority for a robust reading, at most 15 minutes old, two checks to settle a floor, one hour for the flap window) are compiled in. The #877 amendment adds no constant: M_last has no expiry. Each becomes a setting only if the measurement shows its value matters (rule 8).

## Operator decisions (2026-10-19)

1. The floor and the lift apply to doubled nodes only. Nodes without doubling get the fit check only.
2. No on-chain cross-check for now. It may be added later if peers are seen misreporting their depth.
3. Measurement only on bench-1 and bench-2, as in the Measurement section. bench-2 does code-level tests only; its disk will not be grown. On bench-1 the cgo soak runs first, and this run starts after it has ended and its data directories are removed.
5. Arm 1 counts as reproduced if the node flaps at least twice or commits below the network depth for at least half of the arm; it runs 24 hours, extended to at most 48.
4. The implementation pull request merges only on the operator's decision, as written in Rollout.

## Operator decisions (2026-11-30, #877)

1. The floor is capped at the last robust `M - d`. When M is not robust at a check, the floor is `max(minimumRadius, min(N, M_last) - d)`, where M_last is the M of the most recent check with a robust M. When both are robust the rule is unchanged, `min(N, M) - d`, and M_last is updated at every check with a robust M.
2. The amendment is implemented in #824 before that pull request merges.

The operator also confirmed, on 2026-11-30, the three cases the decision left open: no floor before the first robust M since the start; M_last kept in memory only, so a restart clears it; and no expiry for M_last, with the Measurement deciding whether one is needed (Design, part 1).

Generated with help of AI.
