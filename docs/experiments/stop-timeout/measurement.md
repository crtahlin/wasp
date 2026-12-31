# Stop timeout: measurement

Issue: [#1082](https://github.com/crtahlin/wasp/issues/1082). Spec:
[spec.md](spec.md), section "Measurement". Measured on 2026-12-31 in two
parts:

- **Local part** (measurement 2 of the spec, the reveal wait at its
  limit): a local test chain at 5 s blocks, build `origin/main` at
  `e6f08b666`.
- **Bench part** (measurement 1 of the spec, the other steps of a stop on
  a large reserve): the bench-1 mainnet node, about 16.8 million chunks in
  its Pebble reserve, build `origin/main` at `7bf283e06`. See
  [Bench part](#bench-part).

Both builds contain the stop progress line of #1055 and the #1046 fix
of #1073. Every figure is labelled **measured** (with where), **calculated**
(from the code, the chain settings or other figures) or **hypothesis**.

## Result

**600 s holds** for every condition measured (measured and calculated
below). The spec's rule gives 600 s.

### Bench part, large reserve

- **Every stop on a large reserve took 0.32 to 2.07 s** from SIGTERM to
  process exit (measured, 12 runs, 3 per condition): idle 0.37 to 0.58 s;
  with a reserve sample running 0.43 to 0.48 s; during an expired-batch
  eviction 0.42 to 2.07 s; 20 s after a start 0.32 to 0.37 s.
- **The storer's close was the largest step in every run** (measured):
  0.18 to 0.25 s, and 1.84 and 1.86 s in two of the three eviction runs,
  where it waited for the eviction worker to stop. Pebble never had
  compaction work pending at a stop (compaction debt 0).
- **The spec's rule gives 600 s** (calculated): 415 s + 2 x 2.07 s =
  419.1 s, rounded up to 420 s, below the 600 s floor. The pass criterion
  is met: twice the largest non-reveal time (4.1 s) fits the 185 s margin
  over 415 s.
- **No start after any of the 16 stops of the bench session was dirty**
  (measured: no `.DIRTY` and no recovery line in the journal). Readiness
  came 10.7 to 31.0 s after the start command.
- **The progress line was never written on the bench**, because no stop
  lasted 30 s (measured). That matches its specification, but the
  localstore sub-phase and `store_closed=false` are still not seen on a
  real node.
- **The pull-sync fill condition could not be run:** the node's reserve
  was full and its pull-sync rate near 0, and a fill cannot be caused
  safely on a mainnet node. A running reserve sample, which reads the
  whole reserve, took its place.

### Local part, reveal wait

- **Reveal mined normally (condition 1a), measured, 3 runs:** a stop sent
  right after an early commit took 170.2 s, 180.2 s and 180.2 s from
  SIGTERM to process exit (range 170.2 to 180.2 s, spread 10.0 s). Each
  stop ended as soon as the node saw its reveal mined.
- **Reveal impossible to mine (condition 1b), measured, 3 runs:** the
  stop took 355.9 s, 366.0 s and 360.9 s (range 355.9 to 366.0 s, spread
  10.1 s). Each stop ended when the claim phase started, 39 s below the
  reveal wait's own limit (395 to 405 s for these runs, logged by the
  node).
- **Nothing to wait for (baseline), measured, 3 runs:** 0.31 s each.
- **Every step other than the reveal wait, measured:** done at most 0.25 s
  after SIGTERM in every run; the storer's close took 0.11 to 0.15 s of
  that. This store holds about 2,000 to 4,000 chunks, so these figures say
  nothing about a large reserve.
- **600 s covers every stop measured here,** with at least 234 s to spare
  (the largest stop measured was 366.0 s). The spec's rule (415 s plus
  twice the largest time of the other steps, rounded up, never below
  600 s) still gives 600 s with the local figure of 0.25 s (calculated),
  and with the bench figure of 2.07 s (see the bench part).
- **Progress line, measured:** it appeared every 30 s in all 6 stops that
  waited, at info level at 30 s and at warning level from 60 s, named
  `[reveal-wait]` and gave `store_closed=true` each time, which was
  correct: the store had closed 0.21 to 0.25 s after SIGTERM. The
  localstore sub-phase could not be checked, because the store closed long
  before the first line.
- **No start after any of the 9 stops ran a recovery** (measured: no
  `.DIRTY` line in the first 20 s after each restart).

## Local part

### Setup

| Item | Value |
|---|---|
| Host | workstation, macOS 26.7.1, 15 cores, 48 GB memory; when each chain run started no other local chain was running (checked: no anvil process, no listener on the ports) |
| Chain | `scripts/localchain/` from `e6f08b666`, run from a copy outside the repository with its own run directory and port range; anvil 1.5.1, 5 s blocks (measured 5.000 s per block from the first timed block, in both runs), 152-block rounds, v0.9.4 contracts, 2 nodes |
| Build | `make binary REACHABILITY_OVERRIDE_PUBLIC=true` at `e6f08b666`, `wasp build 0.1.6-rc.4-e6f08b666 of bee v2.8.5` |
| Store | Pebble index store (the data directory has Pebble's `OPTIONS` file), `reserve-capacity: 4096`, at least half full |
| Logging | the `node` logger raised to debug through `/loggers` (expression `^node\[0\]`, which matches only that logger), for each component's `finished shutdown ... elapsed` line; `node/storageincentives` at debug as the harness sets it |
| Stop | a driver script sent one SIGTERM to the node process and polled every 0.1 s until the process was gone, so each duration is accurate to about 0.1 s. It never sent a second signal or a kill |
| Restart | the harness's `node start`, then the `node` logger raised again; `.DIRTY` looked for in the log of the first 20 s |

**Two chain runs.** Run A held condition 1a (3 stops on `n1`) and then the
baseline (3 stops on `n1`). Run B held condition 1b. Each chain run ended
with `down`, and nothing was left running.

**When the stop was sent.** The driver watched the node's endpoint proxy
for the node's commit transaction, polled anvil for its receipt and sent
SIGTERM as soon as the receipt showed it mined with status 1. Commits were
mined at phase block 3 to 5 of the round. The node enters the commit phase
at phase block 0, so a stop at phase block 0 itself was not measured; its
limit is calculated below.

**How the reveal was made impossible to mine (1b).** The harness proxy has
no mode that refuses transactions, so the copy used here had a mode added
(`nosend-error`, four lines in `rpcproxy.py`, not committed) that answers
every `eth_sendRawTransaction` with a JSON-RPC error and passes every
other call. The driver switched the node's proxy to that mode after the
commit was mined and before SIGTERM, and back to `pass` after the node had
exited. The node's log shows every reveal attempt refused with
`localchain proxy: eth_sendRawTransaction refused`, one attempt per block
from the first reveal block on, with a fee raise every sixth block.

A missed reveal freezes the node, and after the freeze the contract
refused `n1`'s play check for two more rounds (`MustStake2Rounds`, in
`n1`'s log for rounds 6 and 7). So the three 1b stops were on `n1`
(round 3), `n2` (round 4) and `n2` (round 8).

**Baseline.** In the claim phase, at phase block 120, with
`revealPending` false in `/redistributionstate`, once per round, so every
baseline stop came at least 5 minutes after the node's previous start.

### Calculated limits

The reveal wait's time limit is `(deadline - last block seen + 1) x block
time + 30 s`, where the deadline is the first claim block (code,
`pkg/storageincentives/revealer.go`, `WaitBudget` and `Wait`). At 152-block
rounds and 5 s blocks, for a stop at the round's first block, that is
(76 + 1) x 5 s + 30 s = **415 s** (calculated). The node logs the limit it
uses in "stop waits for the storage-lottery reveal": `at_most` was 6m35s
(395 s, last block seen at phase block 4), 6m40s (400 s, phase block 3)
or 6m45s (405 s, phase block 2) in these runs, which matches the formula.

### Results

**Table 1: every stop, one row per run (measured).** "Stop" is SIGTERM to
process exit. "Other steps" is SIGTERM to the end of the storer's close,
which was the last step to end apart from the reveal wait in every run.
Phase blocks are `block % 152` read from anvil.

| Run | Node | Round | Commit mined at phase block | Reveal | Stop (s) | Exit at phase block | Limit logged (s) | Other steps done after (s) | Storer close (s) | Progress lines | Dirty next start |
|---|---|---|---|---|---|---|---|---|---|---|---|
| 1a-1 | n1 | 3 | 5 | mined at phase block 39 | 170.2 | 39 | 395 | 0.23 | 0.12 | 5 | no |
| 1a-2 | n1 | 4 | 3 | mined at phase block 39 | 180.2 | 39 | 405 | 0.22 | 0.12 | 6 | no |
| 1a-3 | n1 | 5 | 3 | mined at phase block 39 | 180.2 | 39 | 405 | 0.21 | 0.11 | 6 | no |
| 1b-1 | n1 | 3 | 5 | refused, missed | 355.9 | 76 | 395 | 0.25 | 0.15 | 11 | no |
| 1b-2 | n2 | 4 | 3 | refused, missed | 366.0 | 76 | 405 | 0.24 | 0.14 | 12 | no |
| 1b-3 | n2 | 8 | 4 | refused, missed | 360.9 | 76 | 400 | 0.21 | 0.11 | 12 | no |
| base-1 | n1 | 5 | none pending | none | 0.31 | 120 | none | 0.22 | 0.12 | 0 | no |
| base-2 | n1 | 6 | none pending | none | 0.31 | 120 | none | 0.21 | 0.11 | 0 | no |
| base-3 | n1 | 7 | none pending | none | 0.31 | 120 | none | 0.21 | 0.11 | 0 | no |

**The steps of a stop (measured, all 9 runs).** API, API service and the
services of step 3 each finished in microseconds, except pull sync, which
took 100 to 102 ms in every run. The p2p server took about 1 ms. The
reveal wait started 0.10 s after SIGTERM, together with the storage
incentives agent and the storer's close. After the reveal wait ended,
the revealer, transaction monitor, listener, postage service, the
remaining services and the state stores closed within 10 ms, and the node
logged "node shutdown". So in conditions 1a and 1b the stop duration was
the reveal wait plus about 0.1 s before it and 0.01 s after it.

**Summary (measured, 3 runs per condition):**

| Condition | Stop duration, each run (s) | Range (s) | Within 600 s |
|---|---|---|---|
| 1a, reveal mined | 170.2, 180.2, 180.2 | 170.2 to 180.2 | yes, 419 s to spare at the longest |
| 1b, reveal impossible | 355.9, 366.0, 360.9 | 355.9 to 366.0 | yes, 234 s to spare at the longest |
| baseline | 0.31, 0.31, 0.31 | 0.31 | yes |

**Within the computed limit (measured against calculated).** In 1a the
stop ended when the reveal was mined, about 225 s before the logged limit
in each run. In 1b it ended at the first claim block, where the revealer
stops trying (`revealUntil` ends at the claim phase), 39 s before the
logged limit in each run: the 30 s margin plus about two blocks. The
reveal wait never reached its time limit; the warning "the
storage-lottery reveal wait reached its time limit" did not appear. For a
stop at phase block 0 the 1b wait would end at the first claim block after
about 76 x 5 s = 380 s (calculated), within the 415 s limit.

### The progress line

Checked against the spec (section C) and
[stopping-a-node.md](../../operators/stopping-a-node.md), in the 6 stops
that waited (measured):

| Check | Result |
|---|---|
| A line every 30 s while the stop waits | yes; first line 30.001 to 30.003 s after SIGTERM, then one every 30 s (within 3 ms), 5 to 12 lines per stop |
| Nothing for a stop shorter than 30 s | yes; the three baseline stops wrote no line |
| Names the right step | yes; `waiting_on="[reveal-wait]"` in every line, which was the only step not finished |
| Localstore sub-phase (`drain`, `store-work`, `engine-close`) | **not checked**: the storer's close ended 0.11 to 0.15 s after it began, before the first line could be written. This needs a store whose close takes longer than 30 s, which is the bench part |
| Info for the first 60 s, warning after | yes; the line at 30 s was info, the line at 60 s and every later one warning |
| `store_closed` values | `true` in every line, which was correct: the debug line "finished shutdown component=localstore" came 0.21 to 0.25 s after SIGTERM, before the first progress line. `false` and `closed_with_error` were never shown, because no store was still open at 30 s and no close returned an error |

### Things not expected (local part)

- **During a stop, the reveal is mined one block later than without a
  stop (measured; the cause is a hypothesis).** In all 3 runs of 1a the
  reveal was sent right after phase block 38, the first reveal block, was
  mined, and it was mined at phase block 39; the node logged
  `first_reveal_block=false`. Without a stop, the reveals of the same
  chain run in rounds 6 and 7 were mined at phase block 38 (chain scan).
  Hypothesis, read from the code and not tested: the agent, which sends
  the reveal at the last commit block (#1062), is closed early in a stop,
  and the reveal wait sends through `revealUntil`, which starts at the
  reveal phase. It costs one block (5 s) of stop time and did not lose a
  reveal.
- **After a 1b stop, the node sent its refused reveal again after the
  restart (measured, 2 of 3 runs).** In the claim phase, after the
  restart, `n1` (round 3) and `n2` (round 4) each sent the reveal once
  more; both were mined and reverted with `NotRevealPhase` at phase block
  89, which costs gas and nothing else. For `n1` the send came about 60 s
  after the restart; for the third run the chain run ended about 25 s
  after the restart, so it could not be seen. Hypothesis, not checked in the code: the pending transaction
  watchdog resends it at start without checking the phase.
- **A missed reveal cost `n1` four rounds at depth 0 (measured once).**
  The node skipped rounds 4 and 5 as frozen, and the contract then refused
  its play check in rounds 6 and 7 with `MustStake2Rounds`. The spec's
  freeze figure (about 9 days at depth 9) counts only the freeze.

## Bench part

### Bench setup

| Item | Value |
|---|---|
| Node | the bench-1 mainnet node: full node, unstaked, Pebble index store, `reserve-capacity-doubling: 2` (capacity 16,777,216 chunks), storage radius 8, committed depth 10. Before every stop that came 10 minutes or more after a start, the reserve held 16,764,924 to 16,776,864 chunks, 10,223,166 to 10,235,104 of them within the radius, with 147 to 155 peers (read from `/status`) |
| Host | 8 cores, 16 GB memory, one 492 GB virtual disk at 78 % use. The same physical host carries bench-2 and the bench-1 Sepolia node; neither was touched. Nothing else was measuring: no bench job ran from the workstation, the workstation's sampling job was paused for the whole session, and load on the host was 0.01 to 0.26 before the session |
| Build | `make binary` (linux/amd64, `GOEXPERIMENT=nogreenteagc`, checked in the build info) at `origin/main` `7bf283e06`, reporting `2.8.5-7bf283e06`. It contains the stop progress line of #1055 and the #1046 fix of #1073. It ran through an extra systemd drop-in that also set `TimeoutStopSec=1800`, so a long stop would have been measured rather than killed. The node's own build and drop-in were restored at the end, see "Host state" |
| Logging | just before each SIGTERM, the `node` logger raised to debug through `/loggers` (expression `^node\[0\]`), for each component's `finished shutdown ... elapsed` line. This also raises every child logger whose verbosity was not set on its own, see "Things not expected" |
| Stop | a script on the host recorded the time, ran `systemctl stop` once (one SIGTERM) and polled `/proc` every 0.05 s until the process was gone. "Stop" below is SIGTERM to process exit, accurate to about 0.05 s. No second signal and no kill was ever sent |
| Start | `systemctl start` right after, then `/readiness` polled every 0.5 s. "Ready" is the start command to the first answer 200, accurate to about 0.5 s |
| Spacing | each run at least 10 minutes after the previous start, one run at a time |

The four conditions of the spec, three runs each:

- **(a) idle:** no extra load, 10 minutes after the previous start.
- **(b) heavy reserve activity:** a reserve sample through
  `GET /rchash/{committed depth}/{own overlay}/{random}`, which reads the
  whole reserve, started 45 s before the stop and still running at the
  stop (load average 3.95 to 8.14 at the stop). It replaces the spec's
  pull-sync fill, which could not be caused on this node: its reserve was
  full and its pull-sync rate was 0 to 0.20 chunks per second before every
  stop. A fill would need a radius change or new data in its
  neighbourhood, and neither can be caused safely on a mainnet node.
  Each sample was started only while the Sepolia node on the same host was
  outside its claim phase, so as not to slow a sample of that node.
- **(c) during an eviction:** a script followed the journal and sent the
  stop as soon as the node logged "evict expired batches start", 0.55 to
  0.68 s later. Expired batches on mainnet gave one such eviction after
  196 s, 2,751 s and 68 s of waiting; nothing was done to cause one.
- **(d) 20 s after a start:** a stop 10 minutes after the previous start,
  then a start, then a stop exactly 20.00 s after the start command.

### Bench results

**Table 2: every stop on the bench-1 mainnet node, build `7bf283e06`, one
row per run (measured).** "Other steps" is SIGTERM to the "node shutdown"
log line, after the last close; the process exits about 0.06 to 0.1 s
later. "Storer close" is the localstore component's own `elapsed`.

| Run | Condition | Stop (s) | Other steps (s) | Storer close (s) | Pull sync (s) | Ready after next start (s) | Dirty next start |
|---|---|---|---|---|---|---|---|
| idle-1 | a | 0.58 | 0.52 | 0.196 | 0.100 | 25.45 | no |
| idle-2 | a | 0.37 | 0.31 | 0.182 | 0.101 | 22.91 | no |
| idle-3 | a | 0.42 | 0.35 | 0.211 | 0.100 | 24.94 | no |
| rchash-1 | b | 0.48 | 0.41 | 0.254 | 0.101 | 24.11 | no |
| rchash-2 | b | 0.43 | 0.32 | 0.181 | 0.101 | 24.44 | no |
| rchash-3 | b | 0.43 | 0.32 | 0.184 | 0.100 | 14.27 | no |
| evict-1 | c | 2.07 | 1.98 | 1.842 | 0.101 | 25.45 | no |
| evict-2 | c | 2.07 | 1.99 | 1.856 | 0.100 | 22.41 | no |
| evict-3 | c | 0.42 | 0.32 | 0.185 | 0.100 | 31.04 | no |
| startup-1 | d | 0.37 | 0.28 | 0.192 | 0.000 | 11.22 | no |
| startup-2 | d | 0.32 | 0.23 | 0.186 | 0.000 | 10.71 | no |
| startup-3 | d | 0.32 | 0.24 | 0.185 | 0.000 | 10.71 | no |

Extra stops, not part of the three-run conditions (measured):

- The stops 10 minutes after a start that came first in each condition (d)
  run, idle like (a): 0.48, 0.42 and 0.42 s.
- The stop of the node's own build (`0.1.5-f74c558a`, up for about 5 h,
  logger at info) before the switch: 0.43 s.
- The last stop of the measurement build, idle after 61.5 minutes of
  uptime, before the restore: 0.42 s, storer close 0.198 s, ready after
  24.45 s on the node's own build.

**Summary (measured, 3 runs per condition):**

| Condition | Stop, each run (s) | Range (s) | Storer close range (s) |
|---|---|---|---|
| a, idle | 0.58, 0.37, 0.42 | 0.37 to 0.58 | 0.182 to 0.211 |
| b, reserve sample running | 0.48, 0.43, 0.43 | 0.43 to 0.48 | 0.181 to 0.254 |
| c, eviction running | 2.07, 2.07, 0.42 | 0.42 to 2.07 | 0.185 to 1.856 |
| d, 20 s after a start | 0.37, 0.32, 0.32 | 0.32 to 0.37 | 0.185 to 0.192 |

**The steps of a stop (measured, all 12 runs).** The API closers, the API
server and the services of step 3 finished within 10 ms of SIGTERM, except
pull sync, which took 100.0 to 101.1 ms in every run after the node had
finished its build, and the providers service, 9 to 50 ms. The puller took
288 ms once (idle-1) and 3 to 5 ms otherwise. The p2p server took 1 to
4 ms. The storer's close then ran alone and was the largest step in every
run: 0.18 to 0.25 s, except 1.84 and 1.86 s in two of the three eviction
runs. After it, the revealer, the transaction monitor, the listener, the
postage service, the remaining services and the state stores closed within
45 ms (the topology driver took 18 to 42 ms of that). The reveal wait never
started: the node is unstaked and never commits.

**During an eviction (measured; the cause of the 1.8 s is a hypothesis).**
In all three runs the eviction worker ended with "context canceled" during
the stop (warning "reserve worker evict expired batches"), 1.77 s after
SIGTERM in evict-1 and evict-2 and 0.08 s after it in evict-3. In evict-1
and evict-2 the storer's close took 1.84 and 1.86 s; in evict-3 0.19 s, as
when idle. After each of the three restarts the node began an expired-batch
eviction again 21 to 37 s after the start (the start line does not name
the batch, so that it was the same batch is not shown). The store
logged no "db shutting down with running goroutines" and no "db shutdown
waiting for store work in progress", so the eviction worker ended within
the storer's 5 s drain, before the store stopped admitting work.
Hypothesis, not checked: the close waited for the eviction round in
progress to reach its next check of the stop signal. An eviction runs at
`reserve-eviction-rate` 500 chunks per second, and the one eviction of
the session logged at debug level removed 1,019 chunks in 2.4 s, so a
round can take about 2 s.

**During start-up (measured).** In all three (d) runs the node logged
"stopped during startup; waiting for the node build to close the store",
so the stop came while the node build was still running: in startup-1 and
startup-3 1.3 and 1.2 s after "node warmup check initiated", in startup-2
9.5 s after "chain checks passed", before the warmup check. The node had 0
to 2 peers at that moment. The build then
closed every component in 0.23 to 0.28 s. Pull sync and the puller closed
at once (they had not started syncing), and the storer's close took the
same 0.19 s as when idle. No migration and no recovery ran at any start
(this data directory had already been migrated by earlier builds).

**Pebble.** `bee_pebble_compaction_debt_bytes` was 0 before every stop of
the measurement build (30 MB before the stop of the node's own build), so
no stop here had compaction work pending, and the storer's close never
waited on a compaction. A stop that comes during a long compaction was not
measured.

**Start-up cost (measured).** No start after any of the 16 stops of this
session found the dirty marker or ran a recovery (no `.DIRTY` and no
"starting recovery" line in the journal of the session), and the journal
shows no "Killing" or "timed out" line from systemd. Readiness came 14.3
to 31.0 s after the start command when the node had run for 10 minutes or
more before the stop, and 10.7 to 11.2 s after the three stops that came
20 s after a start. Hypothesis for the difference, not checked: the
postage and chain catch-up that a start does had just been done 20 s
earlier.

### The progress line on the bench

No stop on the bench lasted 30 s, so the "stop in progress" line was
never written: the journal of the session has no such line, which matches
the specification (nothing for a stop shorter than 30 s). The localstore
sub-phase (`drain`, `store-work`, `engine-close`) and the values
`store_closed=false` and `closed_with_error` are therefore still not seen
on a real node. A stop whose storer close takes more than 30 s did not
occur in any condition measured here.

### Applying the spec's rule

The spec's rule: 415 s plus twice the largest measured time of the other
steps, rounded up to the minute, never below 600 s at 5 s blocks without
the operator's decision.

- The largest time of the other steps, measured: 1.99 s from SIGTERM to
  "node shutdown" (evict-2), or 2.07 s to process exit (evict-1 and
  evict-2). Taking the larger, 415 s + 2 x 2.07 s = 419.1 s, rounded up to
  the minute 420 s (calculated). The rule's floor then gives **600 s**.
- The spec's pass criterion, every stop within the timeout and twice the
  largest non-reveal time within the margin over 415 s: met. Every stop
  took at most 2.07 s; 2 x 2.07 s = 4.1 s against a margin of 185 s
  (calculated).
- Together with the local part, the longest stop measured anywhere is the
  1b reveal wait of 366.0 s, plus at most 2.07 s of other steps on a large
  reserve if both happened in one stop. They run at the same time
  (`runShutdown`), so the sum is a bound, not a measurement: 368.1 s
  (calculated), within 600 s with 232 s to spare.

**600 s holds** for the conditions measured. What this does not cover:
a staked node on a large reserve with a reveal pending (the reveal wait
and the storer's close run in parallel, so the reveal wait is expected to
dominate, hypothesis); a stop during a long Pebble compaction or flush;
a stop during a storage migration of a new release (which cannot be
cancelled, spec); and a stop after more than about one hour of uptime.

### Host state, before and after

Before (checked on the host): unit `bee-provider` running `wasp-evict-old`
(`0.1.5-f74c558a`) through `evict-baseline.conf` only, `TimeoutStopSec`
default (90 s), config file identical to its backup from before the rc.4
soak. After (checked the same way): the extra drop-in and the measurement
binary removed, the unit back on `wasp-evict-old` (`0.1.5-f74c558a`)
through `evict-baseline.conf` only, `TimeoutStopSec` back to 90 s, the
config file byte-identical to the copy taken before this session (and to
the backup from before the rc.4 soak), readiness 200 with 157 peers and no
restart counted by systemd. The node's stop timeout of 90 s is that host's
own setting, not the packaged 600 s; every stop measured here is far below
both.

### Things not expected (bench part)

- **Raising the `node` logger raises most other loggers too (measured).**
  After `PUT /loggers/<^node\[0\]>/debug`, 32 loggers such as
  `node/storer`, `node/puller` and `node/kademlia` reported verbosity
  `all` and wrote debug lines. Read in the code (`pkg/log`): a child
  logger shares its parent's verbosity value unless it was given its own,
  so the expression matches one logger and changes the level of its
  children. The local part's setup row says the expression "matches only
  that logger"; it matches only that logger, but the change reaches its
  children. On the bench this gave about 78 journal lines per second,
  below journald's rate limit (no line was suppressed in the session).
  To keep the extra logging out of the measurement, the logger was raised
  only just before each SIGTERM.
- **A stop came 20 s after a start while the build was still running, in
  all three runs (measured).** The node logs "stopped during startup;
  waiting for the node build to close the store" and then closes
  everything as fast as a normal stop. On this node the build ends about
  20 s after the start command, so a stop at 20 s lands near its end; an
  earlier stop, for example during a migration of a new release, was not
  measured.

## What remains

- **The localstore sub-phase and `store_closed=false` in the progress
  line,** which can only be seen when the store's close takes more than
  30 s. No condition measured here comes near that.
- **A staked node on a large reserve with a reveal pending.** The reveal
  wait and the storer's close run at the same time, so the bound above
  (368.1 s, calculated) is expected to hold; it was not measured in one
  stop.

## How to repeat

**Local part.** Scratch scripts, not committed: a copy of
`scripts/localchain/` with the `nosend-error` proxy mode, and a driver
that waits for the commit's receipt, switches the proxy mode for 1b, sends
SIGTERM, polls the process every 0.1 s, saves the log part and restarts
the node with `localchain.sh node start`. Chain settings:
`LC_BLOCK_TIME=5`, `LC_ROUND_LENGTH=152`, 2 nodes, a port range of its
own.

**Bench part.** Scripts outside the repository: a host-side script that,
per run, reads `/status`, the Pebble metrics and the Sepolia node's phase,
raises the `node` logger, sends one `systemctl stop`, polls `/proc` every
0.05 s, starts the node, polls `/readiness` every 0.5 s and prints the
shutdown lines of the journal; and a local driver that runs the twelve
runs one at a time, at least 10 minutes apart. Build:
`GOOS=linux GOARCH=amd64 make binary` at the commit under test, installed
through an extra drop-in that sets `ExecStart` and `TimeoutStopSec=1800`.

Generated with help of AI.
