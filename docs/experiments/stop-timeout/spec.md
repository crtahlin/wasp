# Spec: a stop must finish before the service manager kills the node

Issue: [#1053](https://github.com/crtahlin/wasp/issues/1053). Type: fix.
Area: packaging, shutdown. Related: [#1046](https://github.com/crtahlin/wasp/issues/1046)
(spec and measurements in review on branch `docs/1046-sigkill-index-loss`),
[#725](https://github.com/crtahlin/wasp/issues/725),
[#748](https://github.com/crtahlin/wasp/issues/748),
[#750](https://github.com/crtahlin/wasp/issues/750),
[#757](https://github.com/crtahlin/wasp/issues/757),
[clean-stop](../clean-stop/spec.md).
Affects upstream: no (see "Upstream portability").

**#1046's fix is the real cure.** Once every index write reaches the
operating system before it returns, a kill no longer loses index entries.
This spec is the defence until that fix lands, and for what it does not
cover: a lost storage-lottery reveal, and a stop that never ends.

## Terms

- **Kill**: the process ends without running its shutdown code (SIGKILL,
  the kernel's out-of-memory killer, SIGABRT). A **stop** is SIGTERM
  followed by the node's own shutdown.
- **Stop timeout**: how long the service manager waits after SIGTERM before
  it kills the process: `TimeoutStopSec` in systemd, `stop_grace_period` in
  Docker Compose, `terminationGracePeriodSeconds` in Kubernetes.
- **Index store**, **WAL** (write-ahead log): as in #1046's spec. On the
  Pebble engine, accepted writes stay in a 32 KiB buffer in process memory
  until a sync, and a kill loses them.
- **Reveal wait**: with `stop-wait-for-reveal` (on by default), a stop keeps
  the node running until a pending storage-lottery reveal is mined (#725).
- **Dirty start**: a start that finds the sharky `.DIRTY` marker, left by
  any stop that did not close the store, and logs "localstore sharky .DIRTY
  file exists: starting recovery due to previous dirty exit".
- **Drop-in**: a file in `/etc/systemd/system/bee.service.d/` whose
  settings override the packaged unit and survive package upgrades.
- **Round blocks**: a round is 152 blocks; the reveal phase starts at block
  38 and the claim phase at block 76 (code: `pkg/config/schedule.go:40-41`,
  `l/4` and `l/2`).

Every duration below is labelled **code** (read in source at
`origin/main` `773735021`, Pebble v1.1.5), **measured** (with where),
**calculated**, or **hypothesis**.

## Problem

- Measured in #1046 (local chain, 6 of 6 runs): a SIGKILL of a Pebble node
  lost 22 to 25 reserve entries; a SIGTERM lost none. A lost entry can
  change the reserve sample and freeze an honest neighbour (#1029 M8b).
- Packaging today: `TimeoutStopSec=300` (`packaging/bee.service`),
  `stop_grace_period: 5m` (compose), and 300 s suggested for Kubernetes
  (`packaging/docker/README.md`, `docs/DIFFERENCES.md`). A stop still
  running after that ends in SIGKILL.
- The code bound of the reveal wait alone is longer than 300 s at 5 s blocks
  (calculated in the table below), so 300 s was set for the typical reveal
  (about 200 s), not for the bound.
- `Restart=always` restarts a node after an out-of-memory kill; every kill
  can lose another WAL buffer of entries.
- Nothing tells the operator, during a long stop, what the node waits on or
  whether a kill at that moment would lose index entries.

## The steps of a stop on a full node, and their worst case

Order from `runShutdown` (`pkg/node/node.go:2239-2257`). Steps 5a, 5b and
5c run at the same time.

| # | Step | Worst case | Source |
|---|---|---|---|
| 0 | SIGTERM cancels the node context | immediate | code, `cmd/bee/cmd/start.go:69-78` |
| 1 | Refuse new commits | immediate | code |
| 2 | API closers, then HTTP server shutdown | server: 15 s; the closers: no timer | code, `node.go:2341` |
| 3 | Services closed in parallel | pusher 10 s, puller 10 s, pull sync 5 s, each then returns while its workers may still run; salud waits with no timer; the others not checked | code, `pusher.go:381`, `puller.go:598`, `pullsync.go:800`, `salud.go:127` |
| 4 | p2p and price oracle | no timer | code |
| 5a | Storage-incentives agent, then the storer's `Close` | agent 5 s; drain 5 s; then each admitted transaction or read to its end (no timer, warning after 3 s); then Pebble `Close` waits for a running compaction or flush (no timer) | code, `agent.go:1581-1596`, `storer.go:278`, `storer.go:1187-1263`, Pebble `db.go:1588` |
| 5b | (inside 5a) The index WAL reaches the disk | only at the end of Pebble `Close`, after the compaction wait | code, Pebble `db.go:1604-1605`, `record/log_writer.go:595-619` |
| 5c | Reveal wait | `WaitBudget + 30 s`, where `WaitBudget = (76 - block of the stop in the round + 1) x block time`. Stop right after a commit at block 0: 77 x 5 s + 30 s = **415 s** (Gnosis), 77 x 12 s + 30 s = **954 s** (Sepolia), 77 x 2 s + 30 s = 184 s (Gnosis after GIP-153). A reveal mined in the first blocks of its phase: about 38 to 41 blocks, **190 to 205 s** at 5 s | code, `revealer.go:776-806`; calculated |
| 6 | `Revealer.Close`, transaction monitor, listener, postage, chain client | `Revealer.Close` has no timer (#748); in practice every call in a step honours its cancelled context, not seen to hang | code; #748 |
| 7 | Remaining services, state store (goleveldb) | no timer | code |
| 8 | Async log sinks | bounded inside | code, `start.go:112-119` |

A stop that arrives while the node is still being built:

| Start-up step | On a stop | Source |
|---|---|---|
| Pebble open and WAL replay | runs to its end | code |
| Core and regular migrations | not cancellable; duration on a large reserve unknown, likely minutes for a migration that rewrites the reserve | code, `storer.go:537`, `storer.go:988`; duration hypothesis |
| Sharky recovery after a dirty start | returns on cancel, leaves the marker | code, `recover.go:28-60`; full recovery measured 2 h 17 min on about 31 M chunks (clean-stop) |
| Reserve, cache and held-chunk counts | check the context every 4,096 keys | code, per the clean-stop ledger row |
| Startup postage sync and snapshot | return on cancel | code (#757, #759); measured: three mainnet nodes stopped in 6 s each (#757) |

Derived bounds (calculated, before measurement):

- **Time to the index WAL on disk** (what #1046 cares about): steps 2 to 4
  (about 25 s of timers plus untimed closers) plus 5a (10 s of timers plus
  admitted work plus any compaction). Expected tens of seconds; the
  untimed terms are the open part. 300 s covers this unless something hangs.
- **Time to exit with a reveal pending**: about 25 s plus step 4 plus the
  larger of 5a and 5c plus steps 6 and 7. At 5 s blocks: at least 440 s in
  the code bound. **300 s does not cover it**; 600 s leaves about 160 s for
  the untimed steps.
- **The reveal wait does not delay the index close** (5a runs beside 5c).
  So a kill during a long reveal wait loses the reveal, and loses index
  entries only if 5a has not finished either.
- After a second signal, the stop exits 30 s later whether or not 5a has
  finished (code, `lifecycle.go:152-163`); an unfinished 5a then loses the
  WAL buffer exactly as a kill does. systemd sends only one SIGTERM, so this
  path needs an operator's second signal.

No measurement of the stop duration of a running full node was found in
the repository's measurement and results documents; the clean-stop and
#736 bench measurements are still pending.

## Hypothesis

1. The node stays protected against SIGKILL during a stop if the index WAL
   is synced once when the stop begins and once when the store stops
   admitting work, before Pebble's compaction wait. A kill after the second
   sync loses no index entry, however long the rest of the stop takes.
2. With a stop timeout at or above the code bound of the reveal wait plus
   the measured time of the other steps, a normal stop is never killed.
3. A progress line naming the running step lets an operator who must kill a
   node see whether that kill would lose index entries.

## Design

### A. Timeouts (packaging and docs)

| Where | Today | Proposed |
|---|---|---|
| `packaging/bee.service` `TimeoutStopSec` | 300 | **600** |
| `packaging/docker/docker-compose.yml` `stop_grace_period` | 5m | **10m** |
| Kubernetes guidance (`packaging/docker/README.md`, `docs/DIFFERENCES.md`, new operator page) | 300 | **600** |
| Sepolia (12 s blocks) guidance | none | a drop-in with `TimeoutStopSec=1020` (954 s plus about 60 s, rounded up to the minute) |

The values are provisional, from the code bound. Measurement 1 below fixes
them: the timeout is the reveal wait's code bound at 5 s blocks (415 s)
plus twice the largest measured time of the other steps, rounded up to the
minute, and never lower than 600 s without the operator's decision.

Costs, per rule 8:

- **Raising it**: an operator's `systemctl stop` or `restart` can block for
  up to 10 minutes, but only when the node is really waiting (a reveal, or a
  slow step); a normal stop takes seconds. A stop that truly hangs takes 10
  minutes to clear instead of 5, and a host reboot can take that long. The
  node serves nothing during that time either way (the API and p2p are
  closed in steps 2 and 4). No cost to other nodes.
- **Lowering it**: a kill during a reveal wait that would have succeeded
  (the stake is frozen for twice the disagreement penalty, about 9 days at
  depth 9, #725), and, until #1046 lands, a kill before step 5b loses up to
  one WAL buffer of index entries, which can freeze an honest neighbour.
  That cost falls on another operator.
- **The operator keeps every option**: a drop-in can set any value,
  including `SendSIGKILL=no` (never kill, so a hang never clears);
  `systemctl kill --signal=SIGTERM bee` sends the second signal that ends
  the reveal wait; `stop-wait-for-reveal: false` removes the wait.

Not packaged, and why:

- **`TimeoutStopFailureMode=abort`** (systemd 246 or later): on the timeout,
  send SIGABRT, so the Go runtime prints every goroutine's stack before it
  exits (expected from the runtime's documented signal handling; to check
  in implementation). It names the exact hang, but SIGABRT is a kill (the
  same index loss), and a node has thousands of goroutines: journald's
  default rate limit (10,000 lines per 30 s on current systemd) drops most
  of the dump unless `LogRateLimitIntervalSec=0` is set too. The progress
  line in C names the step without these costs. Documented as an operator
  option for diagnosing a hang (with `TimeoutAbortSec=30s`), not packaged.
- **Extending the timeout from the node** (`sd_notify` `EXTEND_TIMEOUT_USEC`):
  would allow a short timeout that the node lengthens while it makes
  progress, but it is systemd only, needs the notify socket wired through
  the unit and the node, and the problem it solves is a long timeout, whose
  cost is small. Not proposed.

Docker and Kubernetes caveats, to state in the docs and **check in
implementation** (hypotheses, not read in their code here): whether a
Docker daemon stopping at a host reboot honours each container's grace
period or its own `shutdown-timeout` (15 s by default); and a Kubernetes
node reboot honours the pod's grace period only if the kubelet's graceful
node shutdown (`shutdownGracePeriod`) is configured at least as long.

Windows: as a service the node reports "stop pending" once with no wait
hint (code: kardianos/service v1.2.2 `service_windows.go:197-203`), and at
system shutdown Windows allows about 5 s (`docs/DIFFERENCES.md`, not checked
on a Windows build). That is #750; this spec only adds to the guidance:
stop the service before shutting Windows down.

### B. Index WAL syncs during a stop (code, Pebble only)

- `pkg/storage/pebblestore`: `Store.SyncWAL()` commits an empty `LogData`
  record with `pebble.Sync`, which writes and syncs every record before it.
  The goleveldb store gets a no-op (it already survives a kill).
- `pkg/storer`: `DB.SyncIndex()` calls it when the store supports it.
- Called at two points: as the first step of `runShutdown` (new step
  `syncIndex`, before the API closes), which covers every write accepted
  before SIGTERM; and in `DB.Close` after `StopAdmitting` returns and before
  `dbCloser.Close()`, which covers every write of the stop itself and makes
  Pebble's compaction wait harmless.
- A failed sync is logged at warning level and the stop continues.
- Cost: two `fsync` calls per stop (#1046 measured about 3 ms each on a
  slow laptop disk). No cost while running.
- **If #1046's fix merges first**, every write is already synced and these
  calls do nothing useful; B is then dropped from the implementation (open
  question 1).

### C. Progress line during a stop (code)

While `runShutdown` runs, every 30 s, at info level:

`stop in progress elapsed=90s waiting_on=[localstore reveal-wait] index_store_closed=false`

- `waiting_on` lists the steps (and, in steps 3 and 6, the components)
  started and not finished; `index_store_closed` is true once the storer's
  `Close` has returned. An operator who must kill the node can see whether
  the kill would lose index entries.
- Nothing is logged for a stop shorter than 30 s. The existing reveal wait
  warning, which says how long it waits at most, stays.
- The 30 s interval is not a setting: it changes only how often a line is
  written, not what the node does.

### D. Seeing that a start followed a kill

- **Log**: the dirty start line above. It means the previous run did not
  close the store: a kill, an out-of-memory kill, a panic, or a stop cut
  short after a second signal. Until #1046 lands, on Pebble it also means
  index entries may have been lost; the recovery does not detect that loss
  (it walks index entries, so a missing entry looks like a free slot).
- **systemd**: `journalctl -u bee` shows "State 'stop-sigterm' timed out.
  Killing." for a timeout, and "A process of this unit has been killed by
  the OOM killer" with result `oom-kill` for an out-of-memory kill.
  `systemctl show -p NRestarts bee` counts restarts.
- **Metric**: gauge `bee_localstore_dirty_start`, 1 when this run started
  with the dirty marker present, else 0. It earns its place because the
  existing `bee_localstore_recovery_pruned_chunk_count` stays 0 for exactly
  this loss (the entries are missing, not stale), a restart shows in
  `process_start_time_seconds` without saying whether it was clean, and an
  operator of many nodes alerts on metrics, not on one log line that rotates
  away. Cost: one gauge, set once at start.

### E. Out of memory

Packaged unit: **no memory setting and no `OOMScoreAdjust`**. No value fits
both a dedicated host and a shared one, and none prevents a kill:

| Option | Effect | Cost |
|---|---|---|
| `OOMScoreAdjust=-500` (or lower) | the kernel picks another process first | on a shared host it kills the database, `sshd` or another node instead; it does not reduce the node's memory |
| `OOMScoreAdjust=` positive | the node is killed first | more index loss, not less |
| `MemoryMax=` | a hard limit for the unit | the kernel kills the node **inside** the limit: still a kill, just earlier; protects other services only |
| `MemoryHigh=` | the kernel reclaims and slows the node above it, no kill | page cache and allocations stall; reserve samples and syncing slow down, possibly past a lottery phase |
| `GOMEMLIMIT` (environment) | the Go garbage collector works harder near the limit | more CPU near the limit; if the live heap is above it, the collector runs constantly (Go caps it at about half the CPU) |

Guidance for a shared host: `GOMEMLIMIT` about 10 % below `MemoryHigh`, and
`MemoryMax` well above both if used at all. `Restart=always` stays: a node
that stays down misses every round, which costs more than a restart.

### F. Operator guidance (new page `docs/operators/stopping-a-node.md`,
linked from `README.md` and `packaging/docker/README.md`)

> **Stopping a node without losing data**
>
> A stop can take minutes. With `stop-wait-for-reveal` on (the default), a
> node that has committed in a storage-lottery round waits until its reveal
> is mined: about 3 minutes at 5-second blocks, at most about 7. Killing it
> earlier loses the reveal and freezes the stake for days.
>
> Until wasp issue #1046 is fixed, a node whose index store is Pebble (the
> default for data directories created by v0.1.4 or later) also loses its
> last index writes when it is killed. That can make its reserve sample
> differ from its neighbours' and freeze one of them.
>
> - Keep the packaged stop timeouts: `TimeoutStopSec=600` (systemd),
>   `stop_grace_period: 10m` (Docker Compose), and set
>   `terminationGracePeriodSeconds: 600` on Kubernetes. On a 12-second-block
>   test network use 1020 s.
> - Before a planned restart, check `revealPending` in
>   `GET /redistributionstate`; if it is true, wait until
>   `safeToRestartAfterBlock`.
> - Do not use `kill -9`, `docker kill`, or a shorter timeout. If a stop
>   seems stuck, read the "stop in progress" line: while
>   `index_store_closed=false`, a kill loses index entries. To end only the
>   reveal wait, send a second SIGTERM (`systemctl kill --signal=SIGTERM bee`).
> - Give the node enough memory, or set `GOMEMLIMIT`: an out-of-memory kill
>   is a kill.
> - After a start that logs "starting recovery due to previous dirty exit",
>   or with `bee_localstore_dirty_start` at 1, treat the node as possibly
>   missing reserve entries.
> - On Windows, stop the service before shutting Windows down.

What changes once #1046's fix lands:

- The guidance drops the Pebble paragraph and the `index_store_closed`
  sentence; a dirty start then means only that the store was not closed
  (power loss excepted, see #1046's spec).
- Design B is removed or left as harmless no-op calls (decided in #1046's
  implementation).
- The timeouts, the progress line and the gauge stay: the timeouts are
  driven by the reveal wait (#725), and a hung or killed stop still
  matters for it.

## Tests, written first

Each test fails on current `main` (or does not compile, for new API) and
passes with the change, and is mutation-checked: the named mutation must
make it fail, with the mutation confirmed applied before the run.

1. **Packaging values** (no such test exists; the packaging job checks only
   `.goreleaser.yml`). `packaging/check-stop-timeouts.py`, run in
   `.github/workflows/packaging.yml`: parses `bee.service` and the compose
   file, and asserts `TimeoutStopSec` at least 600 s (accepting `600`,
   `10min`, `10m`), `stop_grace_period` equal to it, and that the
   Kubernetes value in `packaging/docker/README.md` and the operator page
   equal it. Mutation: 300 in any one file.
2. **WAL sync** (`pkg/storage/pebblestore`): on `vfs.NewStrictMem()`, a
   `Put` (unsynced), then `SyncWAL`, then `ResetToSyncedState` and a reopen:
   the item is there. Without `SyncWAL` it is gone (control case in the same
   test). Mutation: `SyncWAL` a no-op.
3. **Sync order** (`pkg/node/shutdown_test.go`, `TestShutdownOrder`):
   `syncIndex` is the first step. In `pkg/storer`, a fake store records that
   `SyncWAL` runs after `StopAdmitting` and before `Close`. Mutation: move
   the call after `dbCloser.Close()`.
4. **Progress line** (`pkg/node`): `runShutdown` with an injected interval
   of 10 ms and a step that blocks until released: a line names that step
   and `index_store_closed=false`; after the localstore step returns, a
   line says `true`; a stop that ends before the interval writes none.
   Mutation: remove the ticker; report the flag before `Close` returns.
5. **Dirty-start gauge** (`pkg/storer`): a disk storer opened with the
   marker present sets 1, without it 0. Mutation: set the gauge before the
   marker check.

## Measurement

None of this is run now; no bench node is to be used before the spec merges.

1. **Stop duration on a large reserve.** Node class: a full node with the
   Pebble index store and a reserve of tens of millions of chunks (the
   bench-1 class, about 31 M chunks), staked or not, run alone (never with
   bench-2 at the same time), with the node logger at debug level through
   `/loggers` so each component's "finished shutdown ... elapsed" line is
   written. Conditions, **three runs each**: idle with a full reserve;
   during pull-sync fill; during an eviction (expired batch); 20 s after a
   start (during the start-up counts). Recorded per run: SIGTERM to
   `localstore` closed, SIGTERM to exit, each component's elapsed time,
   whether a compaction was running at the stop (Pebble metrics), and
   whether the next start is dirty. Reported as the range over runs.
   Pass: every stop exits within the timeout, and twice the largest
   non-reveal time fits the timeout's margin over 415 s. Negative result:
   any step above that, which raises the timeout per Design A or becomes
   its own issue.
2. **Reveal wait at the code bound.** Local test chain with 5 s blocks
   (`docs/agent-playbooks/local-test-chain.md`), one staked node: stop right
   after its commit early in the commit phase, three runs with the reveal
   mined normally and three with the reveal made unminable (the chain
   endpoint refusing the send). Pass: exit within 415 s plus the time of
   measurement 1, with the reveal mined in the first case.
3. **Design B under a kill during the stop.** Local chain, #1046's
   condition A, with SIGTERM followed by SIGKILL 2 s later (inside step 2
   or 3) and, separately, SIGKILL once the progress line shows the
   localstore step: stock build against this branch, three runs each.
   Pass: no lost entry on this branch, loss on stock (as #1046 measured).

## Protocol impact

None. Packaging values, two local syncs, a log line and a metric. No
message, protocol ID, constant in `.github/protocol-freeze.lock` or contract
call changes; `make protocol-freeze` must pass unchanged.

## Rollout and rollback

Rollout: a package upgrade installs the new unit and compose file. The deb
`postinst` runs `systemctl daemon-reload` (code); the rpm `post` script does
not (code), so on rpm the new timeout applies only after a daemon reload or
a reboot, which the release notes must say. A drop-in an operator already
has still wins. Rollback:
revert the merge commit; the unit and compose file return to 300 s and 5m,
the node to no progress line, no stop syncs and no gauge. No setting, no
on-disk change.

## Upstream portability

Bee packages no stop timeout (checked: `upstream/v2.8.5`
`packaging/bee.service` has none, so 90 s; its compose file has no grace
period, so 10 s), has no reveal wait, and uses goleveldb, which survives a
kill (#1046). So neither the timeouts nor Design B fix a defect in Bee. The
progress line and the dirty-start gauge would port unchanged.

## Configuration

No new node setting. The stop timeouts are service manager settings that
an operator already overrides with a drop-in; their costs are under Design
A. The progress interval is not a tuning constant (see C).

## Open questions for the operator

1. Design B: implement it now, or wait for #1046's fix (which makes it
   redundant)?
2. 600 s covers the reveal wait's code bound at 5 s blocks. Keep 300 s
   instead (covers the typical reveal and the index close, not the bound)?
3. The dirty-start gauge: wanted, or is the log line enough?

Generated with help of AI.
