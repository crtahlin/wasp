# Stopping a wasp node

This page is for operators of full nodes, above all nodes that take part in
the storage lottery. It says how long a stop can take, what it costs when a
stop is cut short, and how to stop or restart a node safely. It describes
`main` at the merge of
[#1053](https://github.com/crtahlin/wasp/issues/1053); the design is in
[docs/experiments/stop-timeout/spec.md](../experiments/stop-timeout/spec.md).

## Terms

- **Stop:** the node receives SIGTERM and runs its own shutdown to the end.
  `systemctl stop`, `docker stop` and deleting a Kubernetes pod all start one.
- **Kill:** the process ends without running its shutdown: SIGKILL
  (`kill -9`, `docker kill`), the kernel's out-of-memory killer, or a service
  manager whose stop timeout ran out.
- **Stop timeout:** how long the service manager waits after SIGTERM before it
  kills the node: `TimeoutStopSec` (systemd), `stop_grace_period` (Docker
  Compose), `terminationGracePeriodSeconds` (Kubernetes).
- **Reveal wait:** with `stop-wait-for-reveal: true` (the default), a stop
  keeps the node running until a pending storage-lottery reveal is mined
  ([#725](https://github.com/crtahlin/wasp/issues/725)).
- **Full recovery:** at a start after the store was not closed, the node
  checks every chunk before it serves anything.

Each statement that is not an instruction says where it comes from: **code**
(read in the source), **measured** (with where) or **calculated**.

## How long a stop takes

- A normal stop takes seconds.
- With a reveal pending, a stop waits for the reveal: about 200 s at
  5-second blocks when the reveal is mined early in its phase, and at most
  about 7 minutes (415 s) for a stop right after a commit at the start of a
  round (calculated from the code). At 12-second blocks (Sepolia) the limit
  is about 16 minutes (954 s); at 2-second blocks (after Gnosis Chain's move
  to 2-second blocks) about 3 minutes (184 s).
- The other steps of a stop are bounded by timers totalling about 35 s, plus
  steps without a timer (code). No stop of a large full node has been
  measured yet; that measurement is in the spec.

## The packaged stop timeouts

| Where | Value | Change it to |
|---|---|---|
| systemd unit `bee.service` | `TimeoutStopSec=600` | 1200 on 12-second block networks |
| `packaging/docker/docker-compose.yml` | `stop_grace_period: 10m` | `20m` on 12-second block networks |
| Kubernetes (not packaged) | default 30 s | `terminationGracePeriodSeconds: 600`, or 1200 on 12-second block networks |

Keep the packaged values or raise them. On a 12-second block network, set
the longer systemd value in a drop-in (a file that overrides the packaged
unit and survives package upgrades):

```ini
# /etc/systemd/system/bee.service.d/stop-timeout.conf
[Service]
TimeoutStopSec=1200
```

then run `systemctl daemon-reload`.

What a longer timeout costs: `systemctl stop` or `restart` can block for up
to that time when the node really waits, and a stop that hangs takes that
long to clear. A host reboot can show "A stop job is running for Bee". A deb
upgrade stops the service before it installs the new files, so `apt` and
unattended upgrades wait for the whole stop. The node serves nothing during a
stop either way. It costs other nodes nothing.

What a shorter timeout costs: see the next section.

## What a kill costs

- **A kill before the store has closed costs a full recovery at the next
  start.** On bench-1, with about 142 GB of reserve, a full recovery took
  2 h 17 min (measured); the node serves nothing and misses every lottery
  round meanwhile. This holds on every index store engine.
- **On builds before the fix for
  [#1046](https://github.com/crtahlin/wasp/issues/1046), a kill on the Pebble
  index store also loses index entries.** Pebble is the default for data
  directories created by v0.1.4 or later. A lost entry can change the reserve
  sample and freeze an honest neighbour's stake (measured in #1046: 22 to 25
  entries lost in each of 6 SIGKILL runs, none in 6 SIGTERM runs). The full
  recovery does not detect a lost entry. The fix is on `main` from `e85f55408`
  (#1073) and is not yet in a release; a build that contains it loses no
  reserve, upload or pin entry on a kill (measured locally in #1073). Entries
  an earlier build already lost are not repaired. A kill still costs a full
  recovery at the next start, and power loss is not covered.
- **A kill during the reveal wait loses the reveal,** which freezes the
  node's own stake for about 9 days at depth 9 (code, #725).

## Before a planned restart

1. Read `revealPending` in `GET /redistributionstate`. When it is `true`, the
   node has committed in this round and its reveal is not mined yet.
2. If it is `true`, wait until the chain is past `safeToRestartAfterBlock`,
   the last block of that reveal phase, then restart.
3. Stop with `systemctl stop bee`, `docker compose stop` or by deleting the
   pod. Do not use `kill -9`, `docker kill` or a shorter timeout.

## During a long stop

From 30 s into a stop, the node writes a line every 30 s, at info level for
the first 60 s and at warning level after (time stamp left out):

```
"level"="warning" "logger"="node" "msg"="stop in progress" "elapsed"="1m30s" "waiting_on"="[reveal-wait, localstore:engine-close]" "store_closed"="false"
```

- `waiting_on` lists the steps that have started and not finished. The
  `localstore` entry carries the part of the store's close that is running:
  `drain` (waiting for background workers, at most 5 s), `store-work` (waiting
  for store work already admitted to finish, no timer) or `engine-close`
  (closing the index store and the chunk files, no timer). `reveal-wait` is
  the reveal wait.
- `store_closed` is `false` until the store's close returns, then `true`, or
  `closed_with_error` if the close returned an error. That error can be a
  drain that ran out of time even though the store then closed and the dirty
  marker was removed, so `closed_with_error` does not by itself mean the
  next start runs a recovery. **A kill while it is
  `false` costs a full recovery at the next start**, and until #1046's fix,
  index entries on Pebble.
- To end only the reveal wait, send a second SIGTERM:
  `systemctl kill --signal=SIGTERM bee`. The node then closes the rest and
  exits within 30 s, or at once on a third signal, whether or not the store
  has closed (code). Check `store_closed=true` before you send it, or accept
  the cost above.
- `stop-wait-for-reveal: false` removes the reveal wait altogether, at the
  cost of the reveal.

## Seeing that a start followed a kill

- At the next start the node logs "localstore sharky .DIRTY file exists:
  starting recovery due to previous dirty exit". It means the previous run
  did not close the store: a kill, an out-of-memory kill, a crash, or a stop
  cut short by a second signal. Until #1046's fix, on Pebble it also means
  index entries may be missing.
- `journalctl -u bee` shows "State 'stop-sigterm' timed out. Killing." when
  systemd killed the node at the timeout, and "A process of this unit has
  been killed by the OOM killer" after an out-of-memory kill.
- `systemctl show -p NRestarts bee` counts the restarts of the unit.

## Memory

An out-of-memory kill is a kill, with the costs above, and the unit's
`Restart=always` starts the node again. Give the node enough memory. The
unit sets no memory limit, because no single value fits both a dedicated and
a shared host. If you set one:

- `MemoryMax`, or a Docker or Kubernetes memory limit: the kernel kills the
  node inside the limit, which is still a kill.
- `MemoryHigh`: the kernel slows the node down above it rather than killing
  it; a slow node can miss a lottery phase.
- `GOMEMLIMIT` (the Go runtime's soft memory limit): the Go collector works
  harder near it, using more CPU. Set it in `/etc/default/bee` or the
  container's environment, about 10 % below `MemoryHigh`.
- `OOMScoreAdjust`: a negative value makes the kernel kill another process
  first, on a shared host perhaps a database or `sshd`; a positive value
  makes it kill the node first.

## Host reboots

Not checked in the source of these tools (hypotheses); check them on your
host:

- At a reboot, Docker's own limits can apply instead of the grace period:
  the daemon's `shutdown-timeout` and the stop timeout of `docker.service`
  (`systemctl show -p TimeoutStopUSec docker`).
- On Kubernetes, a node reboot honours the pod's grace period only if the
  kubelet's `shutdownGracePeriod` is at least as long.
- A reboot from a hosting provider's panel may power the machine off after
  the provider's own limit.
- On Windows, stop the service before shutting Windows down: at shutdown
  Windows gives a service only a few seconds
  ([#750](https://github.com/crtahlin/wasp/issues/750)).

## Upgrading to the release with these timeouts

The stop during the upgrade itself runs under the timeout of the **old**
unit, which systemd has loaded. What that means depends on the version you
upgrade from.

**From v0.1.5 or earlier.** That unit sets no timeout, so systemd's default
of 90 s applies. These versions have no reveal wait and no `revealPending`
field (code, read at v0.1.5): a stop does not wait for a reveal, so a stop
between the node's commit and its reveal loses the reveal however long the
timeout is. Do not upgrade in that window. In `GET /redistributionstate`,
when `phase` is `commit` or `reveal` and `lastPlayedRound` equals `round`,
the node has committed in this round (v0.1.5 sets `lastPlayedRound` after
its commit); wait until `phase` is `claim`. The node log line `entered new
phase` shows the same. Here the 90 s limit matters only if the store's close
is slow.

**From a v0.1.6 release candidate.** That unit kills the node after 300 s. If
`revealPending` is `true`, wait until the chain is past
`safeToRestartAfterBlock` before you upgrade, as described above.

**For both:**

- On deb and rpm, the upgrade holds `apt`, `dnf` or unattended upgrades for
  as long as the stop takes, up to the timeout.
- The deb package runs `systemctl daemon-reload` after the upgrade, so the
  next stop uses 600 s. The rpm package does not. On an rpm upgrade the new
  package's install script runs before the old package's removal script
  stops the service, so the new unit file is already on disk at that stop,
  but without a reload systemd keeps the old timeout it has loaded, for that
  stop and every later one. Run `systemctl daemon-reload` after upgrading.
  This is reasoned from rpm's documented script order, not tested.
- A drop-in you already have still wins over the packaged value.
