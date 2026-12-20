# Local test chain: acceptance results

Issue [#913](https://github.com/crtahlin/wasp/issues/913). The harness is
`scripts/localchain/`, documented in
`docs/agent-playbooks/local-test-chain.md`. The acceptance items are the four
at the end of section 14 of `spec.md` in this folder.

Runs made on 2026-12-11 and 2026-12-12 on a workstation (macOS, Apple
silicon, 48 GB), one run at a time, with nothing else heavy running. The spec names a bench
host; the operator chose the workstation for these runs.

**Table: what every run used**

| Item | Value |
|---|---|
| anvil | 1.5.1-stable |
| Contract image | `ethersphere/bee-localchain:0.9.4`, digest `sha256:0558799ca992...` |
| Contract source | storage-incentives commit `169795d6ac31034d439efde58b4d169b5f8ea089` |
| Nodes | 2, each with its own fresh keys, staked 100 BZZ each in round 0 |
| `main` build | `69e4cb4ea` (`origin/main` at the start), SHA-256 prefix `f3d2cd61afcd745c` |
| Build without #855 | `a8c1963a4`, the first parent of the merge of #855's fix (`95587677b`), so it differs from that merge only by #855; SHA-256 prefix `e0d75e4258fafca6` |
| Both builds | `make binary REACHABILITY_OVERRIDE_PUBLIC=true`, darwin/arm64 |

## Checking the harness itself

`python3 -m unittest scripts/localchain/test_localchain.py`: 56 tests
pass (counted at the last commit of the branch). 46 deliberate breakages
of the code they cover were run (phase arithmetic, error names, log
parsing, round attribution with the node one block ahead of the chain,
counting a winner check once, the chain scan, the first boundary, the
boundary and phase-split check, the step-back marker of the header
recorder, when the background loops stop, sample durations,
consecutive-round count, every proxy mode including the fee-history
limit). 45 made at least one test fail. The one that did not stops
counting the "winner check failed after retries" line and counts the
"phase failed" line that always follows it instead (`agent.go`), which
gives the same count, so no test can tell the two apart.

**Reports regenerated.** After review, the report was changed to attribute
log lines through the node's own phase changes instead of the chain head at
the time of the line (see the playbook). The reports of the runs from
2026-12-11 were regenerated from their raw logs and chain scans. Two things
changed: in the 76-block runs (d1 to d3) the play-check revert moved from
contract round 1 to contract round 2, the round in which the node's next
commit phase started, so their round-2 reason is now that revert instead of
empty; and the sample durations moved to the round each sample was taken
for. No number in the tables below changed.

`LC_BLOCK_TIME=0.25 scripts/localchain/localchain.sh selftest`, all checks
passed:

| Check | 76 | 152 | 380 |
|---|---|---|---|
| Bytecode of Redistribution and PriceOracle equal to the image's | differs, as expected | **equal** | differs, as expected |
| `currentRound()` on both contracts changes at exactly `kL`, phase split at `L/4` and `L/2`, two boundaries | pass | pass | pass |
| Same check asked with a length the contracts were not built with | mismatch, as required | mismatch, as required | mismatch, as required |
| Seconds per block at a setting of 0.25 | 0.250 | 0.250 | 0.250 |
| Header timestamp steps seen | 0 and 1 s | 0 and 1 s | 0 and 1 s |

The fault checks ran once, on the 76 chain: a reorganisation of depth 3
replaced all three blocks at the same height; a step back restarted anvil at
the saved block; the lagging proxy answered the real head minus 10 and
returned no header above it; the proxy without `eth_call` refused it while
the direct endpoint answered.

**Sub-second blocks work in anvil**: at 0.25 s it produced four blocks per
second, and header timestamps advance in whole seconds, so four blocks in a
row share a timestamp. Geth in development mode was not needed.

## Acceptance

**Table: acceptance results**

| Item | Condition | Build | Runs | Result |
|---|---|---|---|---|
| (a) | 1 s, 152 | without #855, and `main` as the control | 3 + 1 control | **reproduced in the longest run**: 3 `NotClaimPhase()` reverts in 36 claim-phase entries over 3 runs (0, 0, 3); one round lost its claim. The `main` control retried twice and lost none |
| (b) | from block 0, 152 | `main` (4 runs), without #855 (3 runs) | 7 | **as expected** in every run: no commit in rounds 0 to 2, first commit of each node in round 3 |
| (c) | 2 s, 152 | `main` | 3 | **pass in all three runs**: rounds 3, 4 and 5 each had both commits and both reveals mined and one claim mined; no reverted lottery transaction; no spread (3, 3 and 3 consecutive rounds) |
| (d) | 2 s, 76 | `main` | 3 | **refused** in every run: no commit sent; at its own commit phase each node found the contract's round different and did not commit |

### (a) The one-block-early winner check

Measured on the bench-1 chain on 2026-11-27 (`claim-iswinner-retry/spec.md`):
of 106 claim-phase entries at the first claim block, 53 reverted with
`NotClaimPhase()`; of 383 entries at later blocks, none did.

Here, two nodes per run. Runs a1 and a2 stopped after four played rounds;
a3 and the control ran ten.

| Run | Build | Played rounds | Claim-phase entries | At the first claim block | NotClaimPhase reverts | Winner-check retries | Claims mined |
|---|---|---|---|---|---|---|---|
| a1 | a8c1963a4 | 3 to 6 | 8 | 2 | 0 | 0 | 4 |
| a2 | a8c1963a4 | 3 to 6 | 8 | 0 | 0 | 0 | 4 |
| a3 | a8c1963a4 | 3 to 12 | 20 | 5 | 3 | 0 | 9 |
| actl | 69e4cb4ea | 3 to 12 | 20 | 2 | 0 | 2 | 10 |

**Reproduced.** In a3 the winner check failed with `NotClaimPhase()`
(selector `0x6f118d82`) three times, each time when the node entered the
claim phase at its first block (phase block 76). In round 3 both nodes hit
it, the claim handler did not run again, and **no claim was sent for that
round**, although both nodes had revealed (chain scan: claims in rounds 4
to 12, none in round 3). That is the loss #855 describes.
In round 6 one node hit it while the other node won and claimed.

The `main` control, with #855's retry, hit the same condition twice (both
nodes in round 10, at phase block 76), logged "winner check failed, asking
again after one block" each time, and the claim was mined one block later;
it claimed in all ten rounds.

Spread over the three runs of the build without #855: 0, 0 and 3 reverts;
7 of the 36 entries were at the first claim block, and 3 of those 7
reverted (bench-1: 53 of 106). Calculated with the bench-1 rates, 36
entries should give about 3.9 reverts (36 times 106/489 times 53/106);
3 were seen. a1 and a2 alone (16 entries, about 1.7 expected, 0 seen) were
not enough to show it, as the first version of this document said.

### (b) Rounds 0 to 2

On every 152-block run, both nodes logged the play check for rounds 1 and 2
reverting with an arithmetic underflow (Solidity `Panic(0x11)`), sent no
commit in rounds 0 to 2, and committed successfully in round 3. This is
section 7 of the spec: `isParticipatingInUpcomingRound` computes
`block.number - 2 * ROUND_LENGTH` and reverts for every block of round 1, so
the play check for round 2 fails before the node checks whether it is
synced.

In the 1 s runs, the data upload finished at block 290 to 297, after the
play check for round 2 (block 228). Round 2's reason is still the contract's
revert, not the sync, because the play check runs first. In the 2 s runs the
upload finished at block 157 to 163. The spread is zero: all 14 nodes of the
7 runs first committed in round 3.

| Run | Condition | First commit n1 | First commit n2 | Commits in rounds 0 to 2 | Round 2 reason (both nodes) |
|---|---|---|---|---|---|
| a1 | 1 s, 152, a8c1963a4 | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| a2 | 1 s, 152, a8c1963a4 | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| a3 | 1 s, 152, a8c1963a4 | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| actl | 1 s, 152, 69e4cb4ea | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| c1 | 2 s, 152, 69e4cb4ea | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| c2 | 2 s, 152, 69e4cb4ea | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| c3 | 2 s, 152, 69e4cb4ea | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |

Runs e1 to e3 below are the build with #912 (`135e782d6`); see the section
on #912 at the end.

| Run | Condition | First commit n1 | First commit n2 | Commits in rounds 0 to 2 | Round 2 reason (both nodes) |
|---|---|---|---|---|---|
| e1 | 2 s, 152, 135e782d6 | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| e2 | 2 s, 152, 135e782d6 | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |
| e3 | 2 s, 152, 135e782d6 | 3 | 3 | 0 | play check reverted: arithmetic underflow (Panic 0x11) |

### (c) Three rounds in a row at 2 s

| Run | Rounds with both commits and reveals mined and one claim mined | Longest run of consecutive rounds | Reverted lottery transactions |
|---|---|---|---|
| c1 | 3, 4, 5 | 3 | 0 |
| c2 | 3, 4, 5 | 3 | 0 |
| c3 | 3, 4, 5 | 3 | 0 |

### (d) 76-block rounds with 152 compiled in

`main` computes its rounds and phases from 152. On a chain whose contracts
use 76:

- The node's commit phase starts at its own round boundary, every 152
  blocks, which is every other contract round. It noticed its reveal phase
  in the contract's claim phase (phase block 38 to 42) and its claim phase
  in the contract's commit phase (phase block 0 to 4).
- The play check passed once the chain was past block 152, and the node
  produced a sample.
- At its commit phase (contract rounds 4 and 6), the existing check before a
  commit (`waitForCommitRound` and `roundsDiffer`, `agent.go:346-356`) read
  the contract's round, found it twice the node's, logged "the node's round disagrees with the
  redistribution contract's; not committing in this round" and sent nothing.

So on `main` the existing round check prevents a commit in the wrong phase,
and the node never plays. That is the baseline #903 is measured against: a node
that learns or is told 76 should commit, reveal and claim in every round.

| Run | Contract rounds observed | Commits sent | Samples produced | 'round disagrees' lines (node round -> contract round) | Reverted transactions |
|---|---|---|---|---|---|
| d1 | 0 to 6 | 0 | 4 | n1 2->4, n1 3->6, n2 2->4, n2 3->6 | 0 |
| d2 | 0 to 6 | 0 | 4 | n1 2->4, n1 3->6, n2 2->4, n2 3->6 | 0 |
| d3 | 0 to 6 | 0 | 4 | n1 2->4, n1 3->6, n2 2->4, n2 3->6 | 0 |

## What these runs do not cover

- **5 s and 12 s blocks were never run, not even chain-only.** Nothing in
  this document shows that the harness works at those block times. (They
  were run on 2026-12-20, after #922; see the section on #922 below.)
- 0.25 s blocks with nodes; only the chain itself was checked at 0.25 s.
- The 380-block length with nodes; only the contract boundaries were
  checked.
- Faults while nodes run; each fault was checked against the chain only.

## Round 0 and a break in block numbers (#912)

Runs made on 2026-12-14 on the same workstation, one run at a time, with at
least 14 GB of memory free at each start. Build `135e782d6` (branch
`fix/912-round-zero-block-break`), SHA-256 prefix `d80a182b651c0330`, made
with `make binary REACHABILITY_OVERRIDE_PUBLIC=true`; a frozen copy of
`scripts/localchain/` at `acefa4151`; 2 s blocks, 152-block rounds, 2 nodes,
anvil 1.5.1-stable. Run directories are under
`~/.cache/wasp-localchain/runs/` with the names given below. Times in node
logs are local time (UTC+1). Log lines are quoted as that build wrote
them; later commits on the branch reworded the listener's line (it names
the backend's block number) and the line logged when a step back ends (one
wording per case), without changing what the node does.

### Rounds 0 and 1 not played (runs 912-c1a-2s, 912-c1b-2s, 912-c1c-2s)

The setup finished at block 158 to 163 each time; the nodes' APIs answered
from block 36 to 38, in round 0. In all three runs, on both nodes, in this
order:

1. at the start of round 0's claim phase (block 76 to 78), one line `the
   chain is too young to play: no commit can succeed before round 2`
   (round 1), and no play check: the builds of section (b) logged a play
   check reverting at that point, for round 1;
2. at the start of round 1's claim phase, the play check for round 2
   reverting with `Panic(0x11)` (the contract, as on `main`);
3. samples for rounds 3, 4 and 5 and commits mined in round 3 (blocks 457
   to 459) and round 4.

No node logged a step back, a postage cut-off error or a forward jump.

**`getPreviousRoundTime` in round 0.** `GET /rchash/0/<anchor>/<anchor>` on
n1 at block 36 to 38 answered 500 with `make proofs: reserve sample items
should have 16 elements` in all three runs. The reserve was still empty;
that error comes from building the proofs, which runs after the stamp time
cut-off and the batch-balance cut-off (`reserveSampleAndHash`), so both
cut-offs returned without an error in round 0. This shows that the header
read did not fail; that it read block 0 is shown by the unit test
`TestPreviousRoundTimeInRoundZero`, not by this run.

### A forward jump (run 912-c1c-2s, after round 5)

`cast rpc anvil_mine 0x200` on the run's anvil at block 760 (the harness has
no fault for this). Head 760 to 1272 at once. Each node logged one warning,
`the chain head jumped forward by more than expected` (from 686, the last
head it had read, to 1273, 587 blocks), at the first real head it read
after the jump (the pin of the round). `bee_storageincentives_block_forward_jumps_total`
was 1 and `bee_storageincentives_block_order_errors_total` 0 on both. The
pin of round 9 agreed and the nodes kept playing.

### A lagging endpoint with an owed reveal (run 912-c2-2s)

**First attempt: not detected, and the reveal was lost.** `fault lag n1 160`
at block 628, round 4, after n1's commit (block 612) was mined and the node
had confirmed it. No step-back line was logged: the node's estimated block
number stayed right, because the wrapped backend extrapolates from the
lagging header's timestamp, and the highest head the check had confirmed
(the record) trailed the real head by about one phase, so the lagging heads
read at the phase checks were less than 64 blocks below it. The reveal's gas
estimate reverted at every block (`NoMatchingCommit`, read at the lagging
block); the last-chance reveal at 4 blocks before the claim phase was
refused with `nonce too low`: the lagging endpoint's pending nonce did not
count the commit, and the commit was no longer kept as pending. n1 was
frozen in round 6 and its play check reverted with `MustStake2Rounds`
until round 9's claim phase. Neither the nonce nor the estimate is #912's code; the
same happens on `main` with one lagging endpoint (reasoned from the code,
not run on `main`).

**Second attempt: detected, and the reveal was mined.** `fault lag n1 300`
at block 1673, round 11, 0.1 s after n1's commit was mined (block 1673) and
before the node read its receipt. In order:

1. 1712, round 11 reveal phase: the phase-split read fetched a real head:
   `the chain head is more than 64 blocks below the highest head seen`
   (head 1412, record 1597), then `block numbers stepped back;
   revealing the owed round on the block estimated from the highest head
   seen` (round 11, up to block 1748), and the agent's own reveal phase
   left it to that path;
2. the next real head confirmed the step back (head 1417);
3. at 4 blocks before the claim phase, by the estimate, the reveal was sent
   with the fallback gas limit; it was mined at block 1745, in round 11's
   reveal phase (chain scan);
4. 1752: `skipping sample: block numbers are out of order` (round 11);
   no claim and no commit in round 12;
5. `fault pass n1` at 1829; at 1832, `the chain head is back within 64
   blocks of the highest head seen; playing again from the next round`;
   round 12 not played, round 13 committed, revealed and claimed.

### A renumbering and --resync (run 912-c2-2s)

`fault save s1` at block 1069 (round 7), `fault stepback s1` at block 1520
(round 10): the chain continued from 1069. Each node logged, in order: one
`the chain head is more than 64 blocks below the highest head seen` error
(record 1406), `step back confirmed by the next head`, one listener error
`the chain head is more than 64 blocks below the block the batch store has
synced to` (stored block 1515 and 1520), and from then on `not committing`,
`not claiming` and `skipping sample: block numbers are out of order`.
`bee_storageincentives_block_order_errors_total` and
`bee_postage_listener_block_order_errors_total` were 1 on n2 at the end.

n1 was then restarted without `--resync`: refused at start with the new
message naming a renumbering. Restarted with `--resync`: the batch store was
rebuilt, no step-back line was logged, and the play check ran again from
round 7's claim phase (it reverted with `MustStake2Rounds` in rounds 7 and
8, from the freeze of the first lag attempt); in round 9 it passed, n1
sampled for round 10 and
committed in rounds 10, 11 and 13. After the run, n1's state store held a
new record (2052) and still held round 4's commit key and transactions,
stored before the restart.

n2 was not restarted. Its heads reached its record of 1406 at block 1410:
`playing again from the next round`; round 9 was not played, and its sample
for round 10 was skipped because the node was not yet fully synced after the
step back. Its stored rounds 7 to 10 from before the step back were all
still there at the end.

### Pins on a lagging endpoint

In the second lag attempt, n1's phase-split reads for round 11 found no head
at or past their boundary while the endpoint lagged and counted as failed
reads (`round check could not be read; playing on the node's own length`);
no round-structure disagreement was logged, and play resumed after the heads
came back. The unit test `TestPinsOnALaggingEndpoint` shows the same for
pins: a pin of a stepped-back round agrees, one above the lagging head fails.

### What these runs do not cover

- One run each for the forward jump, the two lag attempts and the
  renumbering; three runs only for rounds 0 and 1.
- The check is fed only by the real heads the node reads at its round checks
  and in the revealer, and the record trails the real head by up to one
  phase; a lag shorter than about 64 blocks plus that is not detected, as
  the first attempt shows.
- With one endpoint that lags behind a mined commit the node has already
  confirmed, the reveal fails on its nonce whatever this check does.
- Round 2 of a renumbered chain at block 0.

## Mining per transaction during the setup, 5 s and 12 s blocks (#922)

Runs made on 2026-12-20 on the same workstation, one chain at a time, with
at least 10 GB of memory available at each start (the scripts were set to
refuse below 6 GB). A frozen copy of `scripts/localchain/` at `02028155f`
(branch `chore/922-923-localchain`), anvil 1.5.1-stable, the same contract
image. The node run used build `3781fa8c7`, made with `make binary
REACHABILITY_OVERRIDE_PUBLIC=true`, SHA-256 prefix `951b5191210643f8`.

From this branch anvil mines one block per transaction until the deploy (and,
with `start`, the stakes) is done, then one block every `LC_BLOCK_TIME`
seconds; `run.json` records the last block mined per transaction as
`paused_until_block` (see the playbook, "Mining during the setup").

**Table: selftests**

| Block time | `L` | Last block per transaction | Boundary check, two boundaries | Wrong-length check | Seconds per block from the first timed block (recorder; header timestamps) | Faults |
|---|---|---|---|---|---|---|
| 0.25 s | 76 | 13 | pass | mismatch, as required | 0.250; 0.251 over 215 blocks | all pass |
| 5 s | 76 | 13 | pass | mismatch, as required | 5.000; 5.000 over 215 blocks | all pass |
| 5 s | 152 | 13 | pass | mismatch, as required | 5.000; 5.000 over 367 blocks | |
| 5 s | 380 | 13 | pass | mismatch, as required | 5.000; 5.000 over 937 blocks | |
| 12 s | 76 | 13 | pass | mismatch, as required | 12.000; 12.000 over 215 blocks | all pass |
| 12 s | 152 | 13 | pass | mismatch, as required | 12.000; 12.000 over 367 blocks | |

In every chain the 152 build reproduced the image's bytecode, no header
timestamp was below the one before it, and the timed header timestamps
stepped by exactly the block time (0 or 1 s at 0.25 s). The 0.25 s chain
switched by starting anvil again from its saved state, the others through
`evm_setIntervalMining`. The fault checks ran on the first chain of each
selftest; at 12 s the step back, the lagging proxy and `fault blocktime 2`
(blocks 230 to 245 at 2.000 s) all passed. 12 s was run for `L` = 76 and
152 only: 380 needs about 950 blocks, over three hours at 12 s.

**Node run, 12 s blocks, 152-block rounds, 2 nodes, one run.** The deploy
ended at block 13, `setSampleMaxValue` was mined in block 14, n1 was staked
in block 17 and n2 in block 20, and timed mining started at block 21. Every
node held half its reserve at block 55. In order, on both nodes:

1. no commit in rounds 0 to 2; the play check for round 2 reverted with
   `Panic(0x11)`, as section 7 of the spec expects;
2. commits mined in block 461 (round 3, phase block 5), reveals in block
   496 (phase block 40). The run stopped at block 500, before round 3's
   claim phase.

The seconds per block from block 21 to 500 were 12.000 (summary, from the
time the header recorder saw each block). Over blocks 0 to 500 they were
11.537, because blocks 14 to 20 share a header timestamp and were seen
within 2 ms of each other; that is why `summary.md` and the selftest now
measure from the first timed block. The first timed block came 12.1 s
after the last block mined per transaction.

Against the measurement #922 names: the boundary checks pass at 5 s and
12 s; the node run staked in round 0 and committed first in round 3; the
seconds per block after the switch were within 0.1 % of the setting. **One
run per condition**, because #922 asks whether the harness works at these
block times, not for a measured performance claim; the node run's round
results are the contract's arithmetic (section 7), which the 1 s and 2 s
runs above showed with no spread in ten runs.

### What these runs do not cover

- `L` = 380 at 12 s.
- A node run at 5 s, or at 0.25 s with nodes.
- Claims at 12 s: the node run stopped in round 3's reveal phase.
