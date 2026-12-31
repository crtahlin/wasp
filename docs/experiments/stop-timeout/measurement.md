# Stop timeout: measurement, local part

Issue: [#1082](https://github.com/crtahlin/wasp/issues/1082). Spec:
[spec.md](spec.md), section "Measurement". Build: `origin/main` at
`e6f08b666` (contains the stop progress line of #1055 and the #1046 fix of
#1073). Measured on 2026-12-31.

**This is the local part only.** Measurement 1 of the spec, the stop
duration of a full node with a large Pebble reserve (idle, during a
pull-sync fill, during an eviction, 20 s after a start), needs the bench
host and is still to do. Nothing here measures how long the storer's close
takes on a large store, so the 600 s timeout is not confirmed until that
part is done.

Every figure is labelled **measured** (on this local chain), **calculated**
(from the code and the chain settings) or **hypothesis**.

## Result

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
  600 s) still gives 600 s with the local figure of 0.25 s (calculated).
  Whether it still does on a large reserve depends on the bench part.
- **Progress line, measured:** it appeared every 30 s in all 6 stops that
  waited, at info level at 30 s and at warning level from 60 s, named
  `[reveal-wait]` and gave `store_closed=true` each time, which was
  correct: the store had closed 0.21 to 0.25 s after SIGTERM. The
  localstore sub-phase could not be checked, because the store closed long
  before the first line.
- **No start after any of the 9 stops ran a recovery** (measured: no
  `.DIRTY` line in the first 20 s after each restart).

## Setup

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

## Calculated limits

The reveal wait's time limit is `(deadline - last block seen + 1) x block
time + 30 s`, where the deadline is the first claim block (code,
`pkg/storageincentives/revealer.go`, `WaitBudget` and `Wait`). At 152-block
rounds and 5 s blocks, for a stop at the round's first block, that is
(76 + 1) x 5 s + 30 s = **415 s** (calculated). The node logs the limit it
uses in "stop waits for the storage-lottery reveal": `at_most` was 6m35s
(395 s, last block seen at phase block 4), 6m40s (400 s, phase block 3)
or 6m45s (405 s, phase block 2) in these runs, which matches the formula.

## Results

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

## The progress line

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

## Things not expected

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

## What remains

- **The bench part of the spec's measurement 1**: stop durations on a full
  node with a large Pebble reserve, three runs each idle, during a
  pull-sync fill, during an expired-batch eviction and 20 s after a start,
  with the same debug logging. That gives the time of the storer's close
  and of the other steps without a timer, which is the term the 600 s
  value still rests on.
- **The localstore sub-phase in the progress line,** which can only be
  seen when the store's close takes more than 30 s.

## How to repeat

Scratch scripts, not committed: a copy of `scripts/localchain/` with the
`nosend-error` proxy mode, and a driver that waits for the commit's
receipt, switches the proxy mode for 1b, sends SIGTERM, polls the process
every 0.1 s, saves the log part and restarts the node with
`localchain.sh node start`. Chain settings: `LC_BLOCK_TIME=5`,
`LC_ROUND_LENGTH=152`, 2 nodes, a port range of its own.

Generated with help of AI.
