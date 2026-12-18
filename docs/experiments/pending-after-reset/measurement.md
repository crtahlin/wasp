# Pending transactions after a history replacement: measurement

Issue: [#985](https://github.com/crtahlin/wasp/issues/985). Spec: [spec.md](spec.md). Change: branch `fix/985-pending-after-reset`, measured with the binary built at `35da8e8e1` (the commits after it change only documents).

Terms are those of the spec. In short: `a` is `n1`'s account nonce on the chain right after the step back; `c` is the nonce of `n1`'s commit of round 5 in the replaced history, so its reveal is `c + 1` and its claim `c + 2`; the judged round is the first round after the restart in which `n1` sends a commit.

## Result

**Measured on the local test chain, 2026-12-18.**

- **The change, four valid runs (1, 2, 4 and 5).** At the restart with `--resync` and `transaction-reset-nonce-floor`, the node removed exactly one pending entry, the round 5 claim at `c + 2`, with `first_free_nonce` equal to `a`, marked every stored record from `a` up (3 records in runs 1 and 2; 4 in runs 4 and 5, where `n1` had also won round 4 and its round 4 claim was above `a`), and sent one zero-value transfer at `c + 2`. In the judged round, round 6 in every run, the commit was signed at the endpoint's pending nonce (`next nonce` line: `nonce` equal to `pending_nonce`, `kept_pending=0`) and mined at commit phase block 1 to 3, and the reveal was signed with the next nonce and mined at reveal phase blocks 38 to 41 (the reveal phase starts at 38). `n1` was never frozen. Every later commit, reveal and claim up to the end of round 8 was mined.
- **`main`, three valid runs (4, 5 and 6).** In every run the commit of round 6 was signed at `c + 3`, above the gap (`next nonce` line: `pending_nonce` equal to `a`, `kept_pending=1`), sent 6 or 7 times, and never mined; so were the commits of rounds 7 and 8. `n1`'s account nonce on the chain stayed at `a` from the restart to the end of the run. The old claim's bytes were sent again by the watchdog 118 or 119 times and anvil answered `transaction already imported` each time. This is the defect of #985, reproduced three times.
- **The replacement transfer replaced the old claim in anvil's pool and was mined** at nonce `c + 2` in every valid run of the change, in round 6's reveal phase, right after the reveal at `c + 1`; it did nothing. Its fee cap and tip were 1.68 gwei against the old claim's 1.50 gwei (runs 2, 4 and 5; run 1 did not record the fee).
- **Section 1a was not exercised.** No new transaction was ever priced at the transfer's nonce: anvil held the transfer, so the endpoint's pending nonce moved past `c + 2` once `c` and `c + 1` were mined.
- **One reading needs stating plainly.** In runs 4 and 5 of the change, `n1` had won round 4. After the restart the replayed round 4 again had `n1` as its winner, and the node signed a new claim of round 4 at the first free nonce `a`. It had the same nonce, data and fee as the claim of the replaced history, and signing is deterministic, so it had the same hash: the bytes of a marked record were sent once more. The log shows it was a new signing (`next nonce` at `a`, `prepared transaction` with `description="claim win transaction"`, then `sending transaction`), not a resend or a replacement of the marked record; it was mined in round 4's claim phase. The spec's negative-result list names "a send of a marked transaction's bytes". Read literally, runs 4 and 5 meet it; read as the spec's intent (the node never sends an old transaction again), they do not. Runs 1 and 2, where `n1` had not won round 4, have no such send. See "Departures" and "Still open".
- **None of the other negative-result conditions holds** in a valid run of the change: no transaction was signed above the first free nonce, nothing below it was removed or marked, the judged round's commit and reveal were mined, nothing other than the start's transfer was sent at `c + 2`, and the node was never frozen.

## Setup

| Item | Value |
|---|---|
| Host | workstation (macOS); between 9,625 MB and 12,177 MB of memory available at each start (the driver refused to start below 6,144 MB); no other local chain ran at the same time |
| Chain | `scripts/localchain/` of `origin/main` at `04ee0c577` (with #984), run from a copy outside the repository, its own `LC_ROOT` and port range; anvil 1.5.1, contracts from `ethersphere/bee-localchain:0.9.4` (digest `0558799ca992`, already on the host), bytecode equal to the image's in every run, 2 s blocks, 152-block rounds, 2 nodes, one endpoint per node through the harness proxy |
| Builds | `main`: `origin/main` at `04ee0c577` (binary hash prefix `a14b4525a87cd140`); the change: `35da8e8e1` (hash prefix `497f198b0c0f68cb`). Both `make binary REACHABILITY_OVERRIDE_PUBLIC=true`. Each run used one build for both nodes |
| Logging | `node/transaction` raised to `all` on `n1` through `/loggers` after each start |
| Driver | a script outside the repository that ran the spec's steps with `localchain.sh` (`fault save`, `lottery n2 off`, `node stop`, `fault stepback`, `node start --resync --reset-nonce-floor`, `anchor`) and three JSON-RPC calls to anvil (`evm_setIntervalMining 0`, `eth_getRawTransactionByHash`, `eth_sendRawTransaction`), read the chain directly from anvil, and ended every run with `down` |
| Run order | change 1, main 1, change 2, main 2, change 3, main 3, main 4, change 4, main 5, main 6, change 5, change 6 |

Every run started a new chain. In every run both nodes committed and revealed in rounds 3 and 4, so round 5 of the spec is contract round 5.

`eth_getRawTransactionByHash` on anvil 1.5.1 answered with the pooled claim's signed bytes in every run (the spec's assumption, now checked), so no harness addition was needed.

## Results

**Table: the change, one row per valid run**

| Run | `a` | `c` | Won round 4 | Removed at start (nonce, `first_free_nonce`) | Records marked | Transfer at `c + 2`: fee cap and tip, mined in block | Round 6 commit: nonce, `pending_nonce` in its `next nonce` line, mined at commit phase block | Round 6 reveal: nonce, mined at phase block | Sends at `c + 2` other than the transfer | Frozen polls / polls after the restart | Account nonce at the end (latest, pending) |
|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 9 | 9 | no | 11, 9 | 3 | not recorded, 950 | 9, 9, 3 | 10, 38 | none | 0 / 1,393 | 19, 20 |
| 2 | 8 | 8 | no | 10, 8 | 3 | 1.68 gwei each, 953 | 8, 8, 1 | 9, 41 | none | 0 / 1,394 | 19, 19 |
| 4 | 9 | 10 | yes | 12, 9 | 4 | 1.68 gwei each, 950 | 10, 10, 3 | 11, 38 | none | 0 / 1,400 | 20, 21 |
| 5 | 8 | 9 | yes | 11, 8 | 4 | 1.68 gwei each, 952 | 9, 9, 1 | 10, 40 | none | 0 / 1,349 | 19, 20 |

Spread over the four runs: the commit of round 6 was mined at commit phase blocks 1 to 3 (mean 2.0), the reveal at reveal phase blocks 38 to 41 (0 to 3 blocks into the phase, mean 1.25). The old claim's fee was 1.50 gwei in every run (fee cap 1,500,000,028 wei, tip 1,500,000,000 wei), so the transfer was 12 % above it, as `CancellationFees` sets.

The start logged, in every run of the change, one `transaction-reset-nonce-floor: removed a pending transaction ...` line with `description="claim win transaction"`, `chain_nonce` and `pending_nonce` equal to `a`, the Info line with `removed=1`, and the Warning that the setting is still set. In rounds 7 and 8, every `next nonce` line of a commit and a reveal had `nonce` equal to `pending_nonce` and `kept_pending=0`.

**Table: `main`, one row per valid run**

| Run | `a` | `c` | Round 6 commit: nonce, `pending_nonce`, `kept_pending` in its first `next nonce` line | Commit sends (round 6 / 7 / 8) | Commits mined after the restart | Watchdog sends of the old claim (answer) | Account nonce at the start and at the end | Frozen polls |
|---|---|---|---|---|---|---|---|---|
| 4 | 8 | 8 | 11, 8, 1 | 7 / 6 / 7 | none | 119 (`transaction already imported`) | 8 and 8 | 0 of 1,392 |
| 5 | 9 | 9 | 12, 9, 1 | 7 / 6 / 7 | none | 119 (the same) | 9 and 9 | 0 of 1,397 |
| 6 | 8 | 8 | 11, 8, 1 | 6 / 7 / 6 | none | 118 (the same) | 8 and 8 | 0 of 1,380 |

On `main` the node also sent zero-value transfers at the nonces of its unmined commits once their phase was over (the late cancellation of #845), each above the same gap and never mined, and logged no `skipping round ... blocked` line, as in #933's runs.

How the columns were taken:

- **Nonces, blocks, status:** every transaction from `n1` read from anvil directly, from the saved block on, after the run.
- **`a`:** `eth_getTransactionCount` of `n1`, `latest` and `pending`, right after the step back (equal in every run).
- **`c` and the claim at `c + 2`:** from the proxy's `sent` lines of the replaced history.
- **`next nonce`:** `n1`'s debug line before the `prepared transaction` line of each commit and reveal.
- **Frozen:** `isFrozen` in the harness's `/redistributionstate` polls of `n1` after the restart.

## Runs not counted

- **main 1, 2 and 3, change 3 (driver defect).** In these runs `n1` had won round 4 and its round 4 claim was sent after the save. The driver took that claim, the first claim it saw after the save, for the round 5 claim; it paused mining in round 5's reveal phase, and its anchor read then failed (`currentRoundAnchor()` reverts outside the claim phase), which stopped the run before the step back. The driver was changed to take the first claim above the round 5 commit's nonce, and to record a failed anchor read rather than stop. None of these runs reached the step back.
- **change 6 (invalid by the spec's rule).** The claim of round 5 was mined in block 838, before the driver paused mining, so step 4 did not catch it unmined. The run is recorded: the start removed the claim at `c + 2` with `first_free_nonce` equal to `a`, the commit and the reveal of round 6 were mined at commit phase block 3 and reveal phase block 43, and `n1` was never frozen; like runs 4 and 5, `n1` had won round 4 and re-signed the same round 4 claim at `a`.

## Round 5 after the step back (recorded, not judged)

On both builds, in every valid run, `n1` sent no commit and no reveal in the new history's round 5: the stored commit key of round 5 was kept (on the change, the debug line `the round anchor matches the stored commit key's` for round 5; the two histories share the anchor, as in #984's runs), and the listed commit of the replaced history was never seen mined. Its claim phase logged `IsWinner ... NoReveals()`. The spec's expectation for `main`, that round 5's old reveal is rebroadcast or replaced at `c + 1`, did not occur in any `main` run: no send at `c + 1` after the restart. On the change no send of a marked record took place for round 5.

## Departures

- **Test 12's fixture.** The spec builds test 12 on test 1's store, with the floor at 14. With that floor, the first free nonce counted from `max(P, floor)` is 14, the claim at 13 is below it, and the section 3 warning cannot appear; the floor warning of #934 applies to that state instead. The test uses test 1's store with the floor at the chain nonce, 8, which is the state `main` leaves after `transaction-reset-nonce-floor`, the state in which the spec says the warning is the sign `main` lacks. In all valid `main` runs of this measurement the warning would apply after the restart (the floor was seeded at `a`); the `main` build has no such line.
- **The test commit carries the declarations.** So that the tests could be compiled and run against `main`'s behaviour before the change, the first commit adds the names the tests use (`DroppedAtReset`, `ErrDroppedAtReset`, `CancelReasonReset`, the state-store key name) with no code that reads or sets them.
- **Same-hash re-sign** (runs 4 and 5 of the change, and the invalid run 6), described under "Result". The spec's design does not cover a new transaction that is identical to a marked one; storing it overwrites the marked record, which then carries no mark, and that is correct for a transaction of the new history.
- **Run order** did not alternate after run 3 (see "Run order" and "Runs not counted").

## Unchanged behaviour on the bench-1 testnet node

**Measured 2026-12-18, Sepolia, no chain profile, started without `transaction-reset-nonce-floor`.** Each build made three chequebook deposits through the API, one after another, each waited for until mined, with `node/transaction` at `all`.

| Build | Send | Endpoint pending nonce | Floor | Kept pending | Chosen nonce | Mined |
|---|---|---|---|---|---|---|
| `origin/main` (`6d9c8c36d`) | 1 | 690 | 653 | 0 | 690 | yes |
| `origin/main` | 2 | 691 | 691 | 0 | 691 | yes |
| `origin/main` | 3 | 692 | 692 | 0 | 692 | yes |
| this branch (`4c609ddde`) | 1 | 693 | 693 | 0 | 693 | yes |
| this branch | 2 | 694 | 694 | 0 | 694 | yes |
| this branch | 3 | 695 | 695 | 0 | 695 | yes |

- On both builds the chosen nonce equalled the endpoint's pending nonce on every send, and the warning of section 3 (a kept entry above a gap) did not appear.
- The public endpoints answered some sends with transport failures and another endpoint took them, the same on both builds.
- **Cost of the run:** the node was selected for round 81345 while the builds were being swapped in round 81344's claim phase. The `origin/main` build, started a few seconds before, logged `skipping round because node is not fully synced`, so the node made no sample and sends no commit in round 81345. No commit means nothing can be frozen; one round's chance of reward was lost because of the restarts, not because of either build.

## Still open

- **Section 1a on a chain** (a new transaction at a transfer's nonce when the endpoint does not hold the transfer). Anvil has one pool, and in every run it held the transfer. Covered only by test 17.
- **A lagging endpoint at the reset, the removed owed reveal, pools the transfer does not reach** (spec, "Not covered on this setup"): not run.
- **Decision on the same-hash re-sign** (runs 4 and 5): counted as passes. The negative-result rule is there so that no operation of the replaced history runs again. In these runs the node won round 4 of the new history and signed a new claim for it at the first free nonce; because signing is deterministic and the data and fee were the same, its bytes equalled a marked record of the replaced history. The operation that ran is the one the new history asked for, and it was mined. The rule is read as "no marked transaction is sent again by a resend, rebroadcast, replace or cancel", which held in every run. A node change to avoid the coincidence was not made: it would have to sign a different but equivalent transaction for no gain.

Generated with help of AI.
