# Stale round data after a renumbering: measurement

Issue: [#933](https://github.com/crtahlin/wasp/issues/933). Spec: [spec.md](spec.md). Change: branch `fix/933-stale-round-data`. The measured binary of the change was built at `2e9f1e166`; the commits after it on the branch change only scripts and documents, not node code.

Terms are those of the spec. In short: `k` is the round after which the chain's history is replaced in scenario R; `R` is the round in whose claim phase the step back happens in scenario W; `n1` is the node under test, `n2` the second node.

## Result

**Measured on the local test chain, 2026-12-16 and 2026-12-17.**

- **Scenario R (restart with `--resync`), three valid runs per arm.** `main` sent a commit of the sample it had produced before the step back in round `k + 2` in all seven of its runs. In the three valid runs (1, 2 and 7) that commit was mined and revealed with exactly that sample's hash. In the other four (3 to 6) it was sent but never mined, because the node signed it above the account's real nonce on the new history; those runs are recorded and not counted (see below). The change sent no commit in round `k + 2` in any of its three runs. It removed the stale commit key of round `k + 1`, committed round `k + 1` with a fresh sample, and its commit was mined, in all three runs; `main` skipped round `k + 1` in all seven. Both arms skipped round `k` in every run: the save was made after round `k - 1`'s reveals, so both histories share round `k`'s anchor, and the change's check found the stored key's anchor equal and kept the key (on the change, the debug line `the round anchor matches the stored commit key's` for round 5 in all three runs). That is the spec's remaining case of equal anchors in two histories (section 5): a skipped round, no freeze.
- **Scenario W (step back within one run, no restart), three runs per arm.** `main` sent commits for round `R + 1` (6, 7 and 6 sends: the first send and its fee replacements) in all three runs, with no `produced sample` line for round `R` after the step back. The change sent none, logged the stale-sample error once and counted `sample=1`, in all three runs.
- **Scenario U (no step back), three runs of `main`, four of the change.** No difference in what was sent: in every run of both arms the commit after a restart between sample and commit was sent and mined and its reveal equalled the round's `TruthSelected` hash, and a restart in the commit phase after a commit sent no second commit and the reveal was mined. Over the normal rounds the commit was mined at phase block 2.54 on average on `main` (24 commits, per-run means 2.12 to 2.88) and 2.62 on the change (32 commits, per-run means 2.12 to 3.38), a difference of 0.08 blocks. No stale round data line other than the debug lines that found the anchor equal, and the counter stayed at 0.
- **Anchor probes on live chains, three runs per chain (2026-12-16 to 2026-12-20).** Gnosis Chain, 342 rounds, and Sepolia, 144 rounds: in every round at least one endpoint answered the read at the round's first block by the deadline, and the value always matched the claim-phase value of the round before. One Sepolia endpoint refused every read at the probe's request rate; see "Anchor probes on live chains, three runs per chain".
- **None of the spec's negative-result conditions holds.** The spec's expectation for scenario R step 7 on the change (a stale-sample error and `sample=1` in round `k + 2`) did not occur, for a reason the spec's own design gives; see "Departures".

## Setup

| Item | Value |
|---|---|
| Host | workstation (macOS); between 10,625 MB and 14,329 MB of memory available at each counted start (the driver refused to start below 6,144 MB); no other chain ran at the same time |
| Chain | `scripts/localchain/` as committed on this branch, run from a copy outside the repository (`LC_ROOT` under a temporary directory, `LC_PORT=59545`); anvil 1.5.1, contracts from `ethersphere/bee-localchain:0.9.4`, 2 s blocks, 152-block rounds, 2 nodes, one endpoint per node through the harness proxy |
| Builds | `main`: `origin/main` at `b5e7b896a` (binary hash prefix `651ef80e63b4f9b1`); the change: `2e9f1e166` (hash prefix `629978303d8c1b67`). Both `make binary REACHABILITY_OVERRIDE_PUBLIC=true`. Each run used one build for both nodes |
| Driver | a script outside the repository that ran the spec's steps with `localchain.sh` (`fault save`, `fault stepback`, `node stop`, `node start --resync --reset-nonce-floor`, `fault nocall`, `fault pass`, `lottery n2 off`, `anchor`, `wait-block`), read the chain directly from anvil, and ended every run with `down` |
| Run order | R main 1, R change 1, W main 1, W change 1, U main 1, U change 1, then R, W and U again in the same alternation, then U change 4 and R main 4 to 7 (repeated until a third valid run) |

Every run started a new chain, so the node state was the same at each start. In every run both nodes first committed in round 3 and committed and revealed in rounds 3 and 4, so `k = 5` in R and `R = 6` in W.

## Scenario R: restart with `--resync`

Steps as in the spec: `fault save` in round 4's reveal phase after both reveals were mined; rounds 5 and 6 played; in round 6's claim phase, after `n1` logged `produced sample` for round 6, the anchors at blocks 912 (`(k + 1) x L`) and at the head were read, `n2`'s lottery was switched off and `fault stepback` returned the chain to the saved block (about 650). `n1` was then stopped and started once with `--resync` and `transaction-reset-nonce-floor`. In the replayed round 6, `fault nocall n1` was set from phase block 74 (two blocks before the claim phase) for 42 blocks.

**Table: scenario R, one row per run; rounds are contract rounds, k = 5**

| Run | Build | Floor deleted at restart | Commits sent / mined in k | in k + 1 | in k + 2 | Reveal in k + 2 equals the sample produced before the step back | Stale round data lines (round) | Counter | `skipping round ... blocked` | Fresh sample for k + 1 after the step back | Anchors of k + 1 differ | Anchors of k + 2 differ | Counted |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | main | 13 | 0 / 0 | 0 / 0 | 1 / 1 | yes | none (not in this build) | n/a | none | none | yes | yes | yes |
| 2 | main | 13 | 0 / 0 | 0 / 0 | 1 / 1 | yes | none | n/a | none | none | yes | yes | yes |
| 3 | main | 12 | 0 / 0 | 0 / 0 | 7 / 0 | not revealed (commit not mined) | none | n/a | none | none | yes | yes | no, see below |
| 4 | main | 13 | 0 / 0 | 0 / 0 | 7 / 0 | not revealed (commit not mined) | none | n/a | none | none | yes | yes | no |
| 5 | main | 13 | 0 / 0 | 0 / 0 | 7 / 0 | not revealed (commit not mined) | none | n/a | none | none | yes | yes | no |
| 6 | main | 14 | 0 / 0 | 0 / 0 | 7 / 0 | not revealed (commit not mined) | none | n/a | none | none | yes | yes | no |
| 7 | main | 15 | 0 / 0 | 0 / 0 | 1 / 1 | yes | none | n/a | none | none | yes | yes | yes |
| 1 | change | 14 | 0 / 0 | 1 / 1 | 0 / 0 | no commit | anchor matches key (5), `commit_key` removed (6), anchor matches sample (6) | `commit_key=1` | none | none | yes | yes | yes |
| 2 | change | 12 | 0 / 0 | 1 / 1 | 0 / 0 | no commit | the same | `commit_key=1` | none | none | yes | yes | yes |
| 3 | change | 13 | 0 / 0 | 1 / 1 | 0 / 0 | no commit | the same | `commit_key=1` | none | none | yes | yes | yes |

How the columns were taken:

- **Sent:** the `sent` lines of `n1`'s endpoint proxy for a commit with that round argument, from the step back on. **Mined:** read from anvil directly.
- **Reveal equals the sample:** the hash of `n1`'s `Revealed` event in round 7 against the `hash` of `n1`'s `produced sample` line for round 6 in the replaced history; equal in runs 1 and 2 of `main` (for example `a4c40d79...f30119` in run 1).
- **Anchors:** `currentRoundAnchor()` read with `anchor` at blocks 912 and in the claim phase of round 6 before the step back, and at blocks 912 and 1064 after it. They differed in every run.
- **Counter:** `bee_storageincentives_stale_round_data_total` as last polled.

**R main runs 3 to 6, recorded and not counted.** In each, `n1` sent the stale commit for round 7 (the first send and six fee replacements, seven sends) and the node later logged `commit not mined in the commit phase; not revealing`. So the pass condition for `main` ("reveals in round `k + 2` the hash produced before the step back") could not be observed, although the stale commit was sent. What held it back, measured: in runs 5 and 6 the driver read `n1`'s account nonce from anvil at the end of the run, `eth_getTransactionCount` gave 8 (run 5) and 9 (run 6) for both `latest` and `pending`, while the stale commit was signed with nonce 14 (run 5) and 15 (run 6). A transaction above the account's nonce with a gap below it is never mined. In runs 3 to 6 the proxy shows a claim from the replaced history (nonce 12, 13, 13 and 14) that the node still had stored as pending after the restart; the watchdog sent it again every few blocks and anvil answered `transaction already imported`. The nonce floor was deleted and seeded again at the restart (`transaction-reset-nonce-floor`), but the stored pending entries still counted for the next nonce, which is the spec's case of leftovers from the replaced history (section "A run of R or W is valid"), here without the `skipping round ... blocked` line the spec's rule names, because none of these entries was marked blocked.

When it happens, observed: in every run in which `n1` won round 6 in the replaced history (runs 4, 5 and 6; in run 3 the winner's claim had not been mined when the driver read the chain before the step back), the commit was not mined; in every run in which `n2` won round 6 (runs 1, 2 and 7), it was. The step back happens in round 6's claim phase, right after `n1`'s sample, which is also when a winning `n1` sends its claim; that claim is then pending at the restart. This is a reading of seven runs, not a tested cause. It concerns the harness's timing and the nonce floor work (#934), not this change; the change's own commit in round `k + 1` was mined in all three of its runs.

## Scenario W: within one run, no restart

Steps as in the spec: the same save; rounds 5 and 6 played; in round 6's claim phase, right after `n1`'s `produced sample` for round 6, the anchor was read, `n2`'s lottery switched off and `fault stepback` returned the chain to round 4's reveal phase. No node was restarted.

**Table: scenario W, one row per run; R = 6**

| Run | Build | Step back logged at head / back at the record at head | Commits sent / mined for R + 1 | Stale round data lines | Counter | `skipping round ... blocked` | Fresh sample for R after the step back | Commit key for R + 1 before the step back | Anchors of R + 1 differ |
|---|---|---|---|---|---|---|---|---|---|
| 1 | main | 655 / 956 | 6 / 0 | none (not in this build) | n/a | none | none | none | yes |
| 2 | main | 660 / 955 | 7 / 0 | none | n/a | none | none | none | yes |
| 3 | main | 655 / 956 | 6 / 0 | none | n/a | none | none | none | yes |
| 1 | change | 653 / 953 | 0 / 0 | `not committing: the stored sample was taken against a different round anchor ...` (round 7), once | `sample=1` | none | none | none | yes |
| 2 | change | 654 / 955 | 0 / 0 | the same | `sample=1` | none | none | none | yes |
| 3 | change | 653 / 954 | 0 / 0 | the same | `sample=1` | none | none | none | yes |

On `main` the commits were signed above the account's real nonce (no floor reset in W, as the spec says) and none was mined; the proxy records them as sent. Each `main` run sent one commit and then its fee replacements within the commit phase (#796).

## Scenario U: unchanged behaviour, no step back

Steps: after rounds 3 and 4 played, `n1` was stopped after its `produced sample` line for round 4 and started again before round 5 (restart a); in round 6, `n1` was stopped as soon as its commit was mined and started again in the same commit phase (restart b); rounds 7 and 8 played normally.

**Table: scenario U, one row per run**

| Run | Build | Restart a: commit in round 5 sent and mined | Its reveal equals round 5's `TruthSelected` | Restart b: commits sent for round 6 | Reveal of round 6 mined | Anchor reads / commit simulations by `n1` around restart b (proxy) | Commit phase block of each commit in rounds 3, 4, 7, 8 (`n1`; `n2`) | Stale round data lines |
|---|---|---|---|---|---|---|---|---|
| 1 | main | yes | yes | 1 | yes | not recorded (proxy without the record) | 1, 4, 2, 5; 1, 4, 3, 1 | none (not in this build) |
| 2 | main | yes | yes | 1 | yes | 0 / 0 | 2, 5, 2, 1; 2, 5, 4, 2 | none |
| 3 | main | yes | yes | 1 | yes | 0 / 0 | 1, 4, 2, 1; 1, 4, 3, 1 | none |
| 1 | change | yes | yes | 1 | yes | not recorded (proxy without the record) | 2, 5, 2, 5; 2, 5, 4, 2 | debug `the round anchor matches the sample's` for rounds 3 to 8 |
| 2 | change | yes | yes | 1 | yes | 1 / 0 | 1, 4, 2, 1; 1, 4, 3, 1 | the same |
| 3 | change | yes | yes | 1 | yes | 1 / 0 | 4, 2, 2, 1; 4, 2, 1, 4 | the same |
| 4 | change | yes | yes | 1 | yes | 1 / 0 | 4, 2, 2, 1; 4, 2, 1, 4 | the same |

**Table: commit timing over the normal rounds (rounds 3, 4, 7 and 8, both nodes), commit phase block at which the commit was mined**

| Build | Commits | Mean | Per-run means | Smallest to largest |
|---|---|---|---|---|
| main | 24 | 2.54 | 2.62, 2.88, 2.12 | 1 to 5 |
| change | 32 | 2.62 | 3.38, 2.12, 2.50, 2.50 | 1 to 5 |

The change committed 0.08 blocks later than `main` on average, less than the spec's limit of one block; the per-run means of the two arms overlap. Runs 3 and 4 of the change gave the same commit blocks; they are separate runs on separate chains (each started from block 0), and anvil's interval mining makes such repeats possible.

**Why a fourth run of the change.** In U change 1 the restarted node's anchor read could not be seen: it happens at once at the start, before the harness raises the `node/storageincentives` log level to debug again, so the debug line `the round anchor matches the stored commit key's` was not written. The proxy record of `currentRoundAnchor()` and `commit(...)` calls was added after that run (commit "feat(localchain): record round anchor reads and commit simulations"), and U change was run a fourth time so that three runs carry it. In those three runs the restarted node made exactly one anchor read and no commit simulation around restart b, as the spec expects; U change 1 shows the same sends and reveals.

## Departures

- **Scenario R, step 7, on the change.** The spec expects the change to log the stale-sample error in round `k + 2` with the counter at `sample=1`. In all three runs it logged nothing for round 7 and the counter stayed at `commit_key=1`. The reason is in the spec's own design (section 2): when the stale key of round `k + 1` is removed, the whole entry of round `k + 1` is deleted, including its `SampleData`, which is the stale sample `main` later commits in `k + 2`. With `nocall` preventing a fresh sample, round 7 then has no sample at all, and the commit handler returns before any check. The pass condition for the change in R ("sends no commit in `k + 2`") holds; only the expected log line and counter value do not. The stale-sample path itself is shown by scenario W and by unit tests 1 to 4.
- **`nocall` two blocks early.** `fault nocall n1` was set at phase block 74 of the replayed round 6, not at the claim phase's first block (76), because a node's block estimate can run a block ahead of the chain and enter the claim phase early. It covered 42 blocks instead of 40 and ended 34 blocks before round 7.
- **The commit simulation is an `eth_call`, not `eth_estimateGas`.** The spec asks for a gas estimate of `commit(0x00..00, r)`. `transaction.Service` has no estimate-only call, so `EstimateCommit` simulates `commit()` with `eth_call` from the node's address at the latest block. Both run the same code and should return the same revert data, which `EstimateRevert` classifies; that is reasoned from the JSON-RPC methods, not measured on the clients Gnosis endpoints run. A client that answered the simulation differently fails safe: any answer other than a pass keeps the key, and the round is skipped as on `main`; unit test `TestEstimateCommit` checks an `AlreadyCommitted()` answer. Run R change 2 and 3 show exactly one such call, in round `k + 1`.
- **One run did not start.** The first attempt at U change 1 (2026-12-16 14:39) failed within two seconds: the docker image `ethersphere/bee-localchain:0.9.4` was no longer on the host (the deploy answered `No such image`). Something outside these runs removed it; this work never runs `docker rmi`. It was pulled again (same digest, `0558799ca992`) and the run repeated.
- **Run order.** U change 4 and R main 4 to 7 ran after the others, not in alternation.
- **The driver's end-of-run nonce read** (`eth_getTransactionCount` of `n1`) was added after R main 4; runs 5 to 7 have it.

## Anchor probes on live chains, three runs per chain

**Measured 2026-12-16 to 2026-12-18** with `scripts/anchor-probe.py` from this branch (the Sepolia run with the version that also makes the first read when the loop starts at or past the deadline; the Gnosis run with the earlier version, which differs only in that case and can only over-count unanswered rounds, of which there were none). Contracts: the Redistribution addresses wasp uses (`go-storage-incentives-abi` v0.9.4). Endpoints are public ones, named here by position only (rule 10).

**Table: anchor reads at a round's first block, three runs per chain**

| Chain | Rounds | Endpoints | Rounds in which no endpoint answered by phase block L/8 | Rounds in which the value at `r x L` differed from the claim-phase value of `r - 1` | Failures by endpoint |
|---|---|---|---|---|---|
| Gnosis Chain (5 s blocks), run 1 | 114 (about 24.5 h) | 3 | 0 | 0 | none: every read of every endpoint answered with a value |
| Sepolia (12 s blocks), run 1 | 48 (about 25 h) | 3 | 0 | 0 | endpoint-3 answered `Forbidden` to every read (1,188 reads), so it was unusable for the whole run although it answered a single test read before the start; endpoint-2 answered `block not found` once, at phase block 1 of one round, and its retry a block time later answered; endpoint-1 answered every read |
| Gnosis Chain, run 2 (2026-12-17 to 12-18) | 114 | 3 | 0 | 0 | endpoint-1: one read timed out (at phase block 19 of one round, after the node-like read had answered); every other read answered |
| Gnosis Chain, run 3 (2026-12-18 to 12-19) | 114 | 3 | 0 | 0 | endpoint-2: one read failed at the connection level (at phase block 19 of one round, after the node-like read had answered); every other read answered |
| Sepolia, run 2 (2026-12-18 to 12-19) | 48 | 3 | 0 | 0 | endpoint-3 answered `Forbidden` to every read, as in run 1; endpoint-1 and endpoint-2 answered every read |
| Sepolia, run 3 (2026-12-19 to 12-20) | 48 | 3 | 0 | 0 | endpoint-3 answered `Forbidden` to every read; endpoint-1 and endpoint-2 answered every read |

- On both chains the anchor read at a round's first block always matched the value read in the claim phase of the round before, so the check refused no valid sample (measured on a live chain, as the spec asked).
- The single `block not found` on Sepolia is the case the spec's retry is for: a backend behind the endpoint that has not reached block `r x L` yet. It cost nothing.
- Sepolia's run had in effect two working endpoints, not three. An endpoint that blocks repeated calls looks fine in a one-off test; the next runs check each endpoint over several minutes first.
- **Over the three runs per chain** (342 rounds on Gnosis Chain, 144 on Sepolia): no round in which no endpoint answered by the deadline, and no round in which the anchor at `r x L` differed from the claim-phase value. Across all reads on Gnosis Chain, two failed (one timeout, one connection failure), both at phase block 19 after that round had already been answered.
- Sepolia ran with two usable endpoints in every run; endpoint-3 refuses this request rate. It passed a slower check of six reads over two minutes before runs 2 and 3, so the refusal depends on the rate.

## Still open

- **The freeze itself** is not reproduced here (spec, "Not covered on this setup"): with `n2` switched off, `n1`'s reveal is the round's only reveal and becomes the truth.
- **Leftover pending transactions after a history replacement.** In R main runs 3 to 6 a claim of the replaced history, still stored as pending at the restart, kept the node's next nonce above its account nonce even after `transaction-reset-nonce-floor`, so no new transaction could be mined. That a winning claim sent just before the step back is the leftover is read from seven runs, not tested. Whether an operator's node after a real history replacement can end up the same way, and what clears it, is outside #933 and not measured here.

Generated with help of AI.
