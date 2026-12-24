# Spec: a stop must finish before the service manager kills the node

Issue: [#1053](https://github.com/crtahlin/wasp/issues/1053). Type: fix.
Area: packaging, shutdown. Related: [#1046](https://github.com/crtahlin/wasp/issues/1046)
(its spec is in review), [#725](https://github.com/crtahlin/wasp/issues/725),
[#748](https://github.com/crtahlin/wasp/issues/748),
[#750](https://github.com/crtahlin/wasp/issues/750),
[#757](https://github.com/crtahlin/wasp/issues/757),
[clean-stop](../clean-stop/spec.md).
Affects upstream: no (see "Upstream portability").

**#1046's fix is the real cure for lost index entries.** Once every index
write reaches the operating system before it returns, a kill no longer loses
them. This spec is the defence until then, and for what that fix does not
cover: the full recovery after any kill, a lost storage-lottery reveal, and
a stop that never ends.

## Terms

- **Kill**: the process ends without running its shutdown code (SIGKILL,
  the kernel's out-of-memory killer, SIGABRT). A **stop** is SIGTERM
  followed by the node's own shutdown.
- **Stop timeout**: how long the service manager waits after SIGTERM before
  it kills the process: `TimeoutStopSec` (systemd), `stop_grace_period`
  (Docker Compose), `terminationGracePeriodSeconds` (Kubernetes).
- **Drop-in**: a file in `/etc/systemd/system/bee.service.d/` that
  overrides settings of the packaged unit and survives package upgrades.
- **Index store**, **WAL** (write-ahead log): as in #1046's spec. On the
  Pebble engine, accepted writes stay in a 32 KiB buffer in process memory
  until a sync, and a kill loses them.
- **Dirty marker**: sharky's `.DIRTY` file. It is created when the store
  opens and removed only after the index store's `Close` has returned
  (code: `closer(store, sharky, recoveryCloser)`, `pkg/storer/storer.go:651`
  and `:233-240`; `recover.go:34-38`). A start that finds it logs
  "localstore sharky .DIRTY file exists: starting recovery due to previous
  dirty exit" and validates every chunk before it serves anything: a **full
  recovery**.
- **Reveal wait**: with `stop-wait-for-reveal` (on by default), a stop keeps
  the node running until a pending storage-lottery reveal is mined (#725).
- **Freeze**: the redistribution contract bars a node from the lottery for
  a number of blocks. A commit without a reveal costs twice the
  disagreement penalty, about 9 days at depth 9 (#725).
- **GIP-153**: the Gnosis Chain proposal to move from 5 s to 2 s blocks.

Durations are labelled **code** (read at `origin/main` `773735021`, Pebble
v1.1.5), **measured** (with where), **calculated** or **hypothesis**.

## Problem

- **Every kill before the store has closed costs a full recovery at the
  next start**, on any engine and independent of #1046: the marker stays.
  Measured at 2 h 17 min on bench-1 (about 142 GB, clean-stop spec), during
  which the node serves nothing and misses every lottery round.
- On Pebble, the same kill also loses up to one WAL buffer of index
  entries (measured in #1046: 22 to 25 entries in 6 of 6 SIGKILL runs, none
  in 6 SIGTERM runs). A lost entry can change the reserve sample and freeze
  an honest neighbour (#1029 M8b).
- Packaging today: `TimeoutStopSec=300`, `stop_grace_period: 5m`, 300 s
  suggested for Kubernetes. The reveal wait's code limit is longer than 300 s
  at 5 s blocks (table below).
- `Restart=always` restarts the node after an out-of-memory kill; each kill
  costs another recovery.
- During a long stop nothing tells the operator what the node waits on, or
  that a kill at that moment costs a full recovery.

## The steps of a stop on a full node, and their worst case

Order from `runShutdown` (`pkg/node/node.go:2239-2257`); 5a and 5b run at
the same time.

| # | Step | Worst case | Source |
|---|---|---|---|
| 0 | SIGTERM cancels the node context | immediate | code, `cmd/bee/cmd/start.go:69-78` |
| 1 | Refuse new commits | immediate | code |
| 2 | API closers, then HTTP server shutdown | server 15 s; closers no timer | code, `node.go:2341` |
| 3 | Services closed in parallel | pusher 10 s, puller 10 s, pull sync 5 s, each then returns while its workers may still run; salud no timer; the others not checked | code, `pusher.go:381`, `puller.go:598`, `pullsync.go:800`, `salud.go:127` |
| 4 | p2p and price oracle | no timer | code |
| 5a | Agent, then the storer's `Close` | agent 5 s; drain 5 s; then each admitted transaction or read to its end (no timer, warning after 3 s); then Pebble `Close` waits for a running compaction or flush (no timer) and syncs the WAL last; then the dirty marker is removed | code, `agent.go:1581-1596`, `storer.go:278`, `storer.go:1187-1263`, Pebble `db.go:1588`, `:1604` |
| 5b | Reveal wait | `(L/2 + 1) x block time + 30 s` for a stop right after a commit at the round's first block, where L is the round length (152 today, set per epoch: `pkg/config/chain.go:33-65`, `revealer.go:522`). L = 152: **415 s** at 5 s blocks, 954 s at 12 s (Sepolia), 184 s at 2 s (after GIP-153). A refused start can raise the block time used, to at least the network's default (`node.go:1003`, `:1143`, `revealer.go:786`). Typical, the reveal mined early in its phase: about **200 s** at 5 s | code, `revealer.go:776-806`; calculated |
| 6 | `Revealer.Close`, transaction monitor, listener, postage, chain client | `Revealer.Close` no timer (#748), not seen to hang | code |
| 7 | Remaining services, state store | no timer | code |
| 8 | Async log sinks | bounded inside | code, `start.go:112-119` |

During the node build, two steps can exceed the timeout: the core and
regular migrations, which cannot be cancelled (code, `storer.go:537`, `:988`;
duration on a large reserve unknown, hypothesis minutes), and a running
full recovery, which returns on cancel but leaves the marker (code,
`recover.go:28-60`). The counts and the startup postage sync return on
cancel (code; #757 measured 6 s stops on three mainnet nodes).

Derived bounds (calculated, before measurement):

- **Time until the marker is removed**: steps 2 to 4 (about 25 s of timers
  plus untimed closers) plus 5a (10 s of timers plus admitted work plus any
  compaction). Expected tens of seconds; the untimed terms are the open part.
- **Time to exit with a reveal pending**: about 25 s plus step 4 plus the
  larger of 5a and 5b plus steps 6 and 7: at least 440 s at 5 s blocks.
  300 s does not cover it.
- A kill during a long reveal wait costs the reveal; it costs a recovery and
  index entries only if 5a has not finished either.
- A second signal ends the reveal wait; the stop then exits 30 s later, or
  at once on a third signal, whether or not 5a has finished
  (`lifecycle.go:143-163`). An unfinished 5a then costs what a kill costs.
  systemd sends one SIGTERM, so this needs the operator.

No measured stop duration of a running full node was found in the
repository; the clean-stop and #736 bench measurements are pending.

## Hypothesis

1. With a stop timeout at or above the reveal wait's code limit plus the
   measured time of the other steps, a normal stop is never killed, so it
   never leaves the dirty marker.
2. A progress line naming the running step and whether the store has
   closed lets an operator who must kill a node see what the kill costs.

## Design

### A. Timeouts (packaging and docs)

| Where | Today | Proposed |
|---|---|---|
| `packaging/bee.service` `TimeoutStopSec` | 300 | **600** |
| `packaging/docker/docker-compose.yml` `stop_grace_period` | 5m | **10m** |
| Kubernetes guidance | 300 | **600** |
| 12 s block networks (Sepolia), a drop-in | none | **1200** (954 s plus about 185 s for the other steps, rounded up) |

Rule, applied after measurement 1: 415 s plus twice the largest measured
time of the other steps, rounded up to the minute, never below 600 s at
5 s blocks without the operator's decision.

The compose file runs `ethersphere/bee:stable`, not wasp's image
(`ghcr.io/crtahlin/wasp`, `.goreleaser.yml:320`), so its grace period
protects nothing today. The implementation changes the image to
`ghcr.io/crtahlin/wasp` with a version tag (there is no `stable` tag,
`docs/DIFFERENCES.md`).

Costs, per rule 8:

- **Raising it**: an operator's `systemctl stop` or `restart` can block for
  up to 10 minutes, only when the node really waits; a normal stop takes
  seconds. A real hang takes 10 minutes to clear, and a reboot can show "A
  stop job is running for Bee (x / 10min)". The node serves nothing meanwhile
  either way (API and p2p closed in steps 2 and 4). A deb upgrade stops the
  service in `prerm` with no `|| true`, so dpkg, apt and unattended upgrades
  wait for the whole stop. No cost to other nodes.
- **Lowering it**: a kill before step 5a finishes costs **a full recovery
  at the next start** (2 h 17 min on bench-1, offline, missing rounds), on
  every engine and also after #1046's fix. Until #1046's fix, on Pebble it
  also loses index entries, which can freeze another operator's node. A kill
  during a reveal wait that would have succeeded freezes the node's own
  stake for about 9 days.
- **The operator keeps every option**: any value in a drop-in, including
  `SendSIGKILL=no`; a second SIGTERM (`systemctl kill --signal=SIGTERM bee`)
  ends the reveal wait; `stop-wait-for-reveal: false` removes it.

Not packaged: `TimeoutStopFailureMode=abort` (SIGABRT is still a kill, and
journald's rate limit drops most of a goroutine dump; documented as a
diagnostic option) and timeout extension from the node via `sd_notify`
(systemd only, more wiring than the small cost of a long timeout justifies).

To check in implementation (hypotheses, not read in their code here): at a
host reboot with Docker, the real limit may be dockerd's `shutdown-timeout`
or the stop timeout of `docker.service` itself (probably 90 s), not the grace
period; a Kubernetes node reboot honours the grace period only if the
kubelet's `shutdownGracePeriod` is as long; a reboot from a provider's panel
may force a power-off after its own limit. Windows: see #750.

### B. Index WAL syncs during a stop: not done

Decided not to implement: #1046's fix makes them redundant under every
option evaluated there.

### C. Progress line during a stop (code)

While `runShutdown` runs, every 30 s:

`stop in progress elapsed=90s waiting_on=[localstore:engine-close reveal-wait] store_closed=false`

- `waiting_on` names the steps started and not finished, the components in
  steps 3 and 6, and the storer's sub-phase (`drain`, `store-work`,
  `engine-close`).
- `store_closed` is `false` until the storer's `Close` returns, then `true`,
  or `closed_with_error` if it returned an error. The documented meaning: a
  kill while it is `false` costs a full recovery at the next start (and,
  until #1046's fix, index entries on Pebble).
- Info level for the first 60 s, warning level after, so an operator at
  warning verbosity still sees a stop that runs long. Nothing for a stop
  shorter than 30 s. The existing reveal wait warning stays.
- The interval is not a setting: it changes how often a line is written,
  not what the node does.

### D. Seeing that a start followed a kill

- The dirty-marker log line at the next start. It means the previous run
  did not close the store: a kill, an out-of-memory kill, a panic, or a stop
  cut short after a second signal. Until #1046's fix, on Pebble it also
  means index entries may be missing; the recovery does not detect that
  (it walks index entries, so a missing one looks like a free slot).
- systemd: `journalctl -u bee` shows "State 'stop-sigterm' timed out.
  Killing." or "A process of this unit has been killed by the OOM killer";
  `systemctl show -p NRestarts bee` counts restarts.
- No new metric (operator decision).

### E. Out of memory

Packaged unit: no memory setting and no `OOMScoreAdjust`. None prevents a
kill, and no value fits both a dedicated and a shared host.

- `OOMScoreAdjust` negative: the kernel kills another process first (on a
  shared host the database, `sshd` or another node); positive: the node
  first.
- `MemoryMax`, and a Docker or Kubernetes memory limit, which behave the
  same: the kernel kills the node inside the limit, still a kill.
- `MemoryHigh`: reclaim and slowdown above it, no kill; samples and sync
  can slow past a lottery phase.
- `GOMEMLIMIT`: the Go collector works harder near it (more CPU; constant
  collection if the live heap is above it). wasp neither sets nor reads it;
  set it in `/etc/default/bee` (read through `EnvironmentFile=`) or the
  container environment, about 10 % below `MemoryHigh`.

`Restart=always` stays: a node that stays down misses every round.

### F. Operator guidance

New page `docs/operators/stopping-a-node.md`, linked from `README.md` and
`packaging/docker/README.md` (which also gets the new values):

- A stop can take minutes: with a reveal pending, about 3 minutes at 5 s
  blocks, at most about 7. Keep the packaged timeouts (600 s, 10m), set
  `terminationGracePeriodSeconds: 600` on Kubernetes, 1200 s on 12 s block
  networks.
- A kill before the store closes costs a full recovery at the next start
  (hours on a large reserve). Until #1046 is fixed, on Pebble (the default
  for data directories from v0.1.4) it also loses index entries, which can
  freeze a neighbour. The Pebble sentence is removed when #1046's fix ships.
- Before a planned restart, check `revealPending` in
  `GET /redistributionstate`, and wait for `safeToRestartAfterBlock`.
- Do not use `kill -9`, `docker kill` or a shorter timeout. For a long
  stop, read the "stop in progress" line; to end only the reveal wait, send
  a second SIGTERM.
- Give the node enough memory or set `GOMEMLIMIT`: an out-of-memory kill is
  a kill.
- On Windows, stop the service before shutting Windows down (#750).

## Tests, written first

Each fails on current `main` and passes with the change, and is
mutation-checked (the mutation confirmed applied before the run).

1. **Packaging values**: about 15 lines added to
   `packaging/check-package-relationships.py` (already run by
   `packaging.yml:55`): parse `bee.service` and the compose file, assert
   `TimeoutStopSec` at least 600 s (accepting `600`, `10min`), and
   `stop_grace_period` equal to it and the image `ghcr.io/crtahlin/wasp`.
   Prose is not checked. Mutation: 300 in either file.
2. **Progress line** (`pkg/node`): `runShutdown` with an injected interval
   of 10 ms and a step that blocks until released: a line names the step
   and `store_closed=false`; after the localstore step returns, `true`; a
   Close error gives `closed_with_error`; after the warning threshold the
   level is warning; a stop shorter than the interval writes nothing.
   Mutations: remove the ticker; report `true` before `Close` returns; never
   raise the level.

## Measurement

Nothing is run before the spec merges; no bench node is used now.

1. **Stop duration on a large reserve.** Node class: a full node with the
   Pebble index store and a reserve of tens of millions of chunks (bench-1
   class), run alone (never with bench-2), the node logger at debug level
   through `/loggers` for each component's "finished shutdown ... elapsed".
   Three runs each: idle with a full reserve; during pull-sync fill; during
   an expired-batch eviction; 20 s after a start. Recorded: SIGTERM to
   localstore closed, SIGTERM to exit, per-component times, whether a
   compaction ran at the stop, whether the next start is dirty. Reported as
   the range. Pass: every stop exits within the timeout, and twice the
   largest non-reveal time fits the margin over 415 s. Negative result: a
   step above that, which raises the timeout per Design A or gets its own
   issue.
2. **Reveal wait at its limit.** Local test chain at 5 s blocks
   (`docs/agent-playbooks/local-test-chain.md`), one staked node stopped
   right after an early commit: three runs with the reveal mined, three
   with it made unminable (the endpoint refusing the send). Pass: exit within
   415 s plus measurement 1's time, reveal mined in the first case, no dirty
   start.

## Protocol impact

None: packaging values, a compose image name and a log line. No message,
protocol ID, constant in `.github/protocol-freeze.lock` or contract call
changes; `make protocol-freeze` passes unchanged.

## Rollout and rollback

A package upgrade installs the new unit and compose file. The stop during
that upgrade runs under the **old** unit (deb `prerm` and rpm `preun` stop
the service before the new file is in place), so the first upgrade to this
release is still limited to 300 s; the release notes say so. The deb
`postinst` runs `systemctl daemon-reload`; the rpm scripts do not, and
distribution file triggers were not checked (goreleaser installs the unit
to `/lib/systemd/system`, which a `/usr/lib` trigger likely does not
match), so on rpm the release notes ask for `systemctl daemon-reload`. A
drop-in an operator already has still wins. Rollback: revert the merge
commit (300 s, 5m, Bee's image, no progress line). No setting, no on-disk
change.

## Upstream portability

Bee packages no stop timeout (checked: `upstream/v2.8.5`
`packaging/bee.service` has none, so 90 s; its compose file has no grace
period, so 10 s) and has no reveal wait. A kill there also leaves the dirty
marker and costs a full recovery, so a longer timeout and the progress line
would help Bee too, but only through its own packaging; no defect is
claimed here.

## Configuration

No new node setting. The stop timeouts are service manager settings that
an operator already overrides with a drop-in; their costs are under Design
A. The progress interval is not a tuning constant.

Generated with help of AI.
