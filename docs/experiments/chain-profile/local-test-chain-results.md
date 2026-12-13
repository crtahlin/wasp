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

The column for a build with #912 is empty until #912 exists.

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
  this document shows that the harness works at those block times.
- 0.25 s blocks with nodes; only the chain itself was checked at 0.25 s.
- The 380-block length with nodes; only the contract boundaries were
  checked.
- Faults while nodes run; each fault was checked against the chain only.
