# GET /chain on the local test chain: measurement

Issue: [#916](https://github.com/crtahlin/wasp/issues/916). Spec: [spec.md](spec.md), section "Measurement".

All results below are **measured** on 2026-12-21 on the local test chain
(`docs/agent-playbooks/local-test-chain.md`), unless a line says
**code** (read from the source) or **calculated**. The spec asks for one run
per condition: the change exposes values and claims no effect whose size varies
between runs. No performance claim is made.

## Setup

- Binary: `wasp 0.1.6-rc.3-3c17ce042`, built with
  `make binary REACHABILITY_OVERRIDE_PUBLIC=true` from the branch of #916.
- Host: the maintainer's workstation, not a bench host. anvil 1.5.1, 2 nodes,
  network ID 4242, chain ID 12345, `skip-postage-snapshot: true`, one chain at a
  time on its own port range. At least 20 GB of memory was available at each
  start. Another agent ran a separate local chain on another port during chain B.
- The harness scripts ran from a copy, with their run and cache directories
  outside the repository.
- A poller read `GET /chain`, `/metrics` and `/redistributionstate` of each node
  once a second (every 0.5 s on node `n1` of chain B, every 0.25 s for R9). The
  three reads of one poll are separate requests, so a header read can fall
  between them.

Two chains were used:

| Chain | Settings | Runs |
|---|---|---|
| A | `LC_BLOCK_TIME=2`, `LC_ROUND_LENGTH=152`, harness default `block-time: 2` in `bee.yaml` (explicit) | R1, R3, R6, R7, R8, R9 |
| B | as A, with `LC_NODE_BLOCK_TIME=unset`, `LC_SECOND_REDISTRIBUTION=v0.9.5` and a chain profile file per node (switch round first 100000, then 7) | R2, R4, R5, R10 |

## Results

**Table: runs, what each had to show, and what was measured**

| # | Must show | Measured | Agrees |
|---|---|---|---|
| R1 | `chainID` 12345, `networkID` 4242, `profile.source` `network-id`, `explicit` with 2 s, contracts as `deployed.json`, `checks.atStart` as the `chain checks passed` line, `checks.failures` as the metric | `chainID` 12345, `networkID` 4242, profile `custom`, `network-id`, `accepted`, as the `using chain profile` line (the name is `custom` because no preset describes network 4242). `blockTime.source` `explicit`, `inUseSeconds` 2 and `lotteryStepSeconds` 2 in all 6,011 polls of both nodes. `spanSeconds` and `windowSeconds` `null` for the first 20 s, then 2. Every contract address equals `deployed.json`; `storagePriceOracle` equals the deployed PriceOracle with source `read-at-start`. `checks.atStart` has `passed` for exactly the seven checks the line names (chain-id, contracts, contract-links, round-length, block-number, overlay, fee-model) and `not-run` for the other five. `checks.failures` equals `bee_chain_check_failures_total` for every check in every poll of both chains | Yes |
| R2 | `fallback` with the configured value until the second header read, then `measured`; `windowSeconds` equals the metric at each read; `spanSeconds` equals the mean over the span | The first answer (0.4 s after the node logged `starting debug & api server`) was `fallback` with 2 s, then `measured` from 19 s later. The configured value is the profile file's `fallback: 2s`, equal to the chain's block time, so the change shows in `source` only. The node does not log its header reads, so "the second header read" is not checked. `windowSeconds` equals `bee_eth_backend_average_block_time_seconds` in every poll of chain B where it is not `null` and the metric exists (4,272 polls on `n1`, 1,775 on `n2`); while it is `null` (67 and 37 polls) the metric shows the configured 2 s. On chain A the same holds on `n1` (2,921 equal, 32 `null`); on `n2` see "Observed, not asked by the spec". Each of the 12 distinct `spanSeconds` values equals `(t_n - t_b) / (n - b)` for a pair of headers in `headers.tsv`, for example 2.0277... = 73 s / 36 blocks (blocks 30 to 66). That is consistent with the span formula; which pair the node used is not recorded | Yes, with the limit named |
| R3 | `round.source` `unconfirmed` then `stated`; `confirmedAtBlock` rising once per round; `lottery.round` equal to `/redistributionstate`'s `round`; offsets 38 and 76 | `stated` from the first answer: the round check at start confirmed the length (log, 09:16:20.781) before the API server started (09:16:20.806). `confirmedAtBlock` rose at every agreeing round check, several times per round (20, 40, 80, 155, 190, 235, 305, 345, 385, 465, ...), not once per round. `lottery.round` equal to `/redistributionstate`'s `round` in every poll that has both on chain A (2,952 on `n1`, 3,043 on `n2`) and on chain B (4,338 and 2,175), except one poll on chain B `n1` at a round boundary (10:41:33), where `/chain` was read before the agent entered round 8 and `/redistributionstate` after it: the two are separate requests. Offsets 38 and 76, sampling budget 112 blocks and 224 s at 2 s. Both nodes committed, revealed and claimed through the run (`rounds.tsv`) | Partly: see "Departures", 2 and 3 |
| R4 | `profile.source` `file`, name `localchain`; two versions; in round S - 1 active 0 and next S; from round S active 1 and `null`; the commit of round S goes to version 1's address | With S = 7, set at round 4 and both nodes restarted then: profile `localchain`, `file`; `contracts.redistribution` two versions from rounds 0 and 7. Rounds 4, 5 and 6: active 0, next 7. Round 7 (from 10:36:21): active 1, next `null`, on both nodes. `committingWith.redistribution` moved to the v0.9.5 address 0.5 to 2 s later, after the commit. The commits of round 7 of both nodes went to the `redistribution_v095` address of `deployed.json` and were mined with status 1; those of rounds 5 and 6 went to the first contract. Right after the restart `lottery.round` was `null` for 4 s, until the agent was built | Yes |
| R5 | `windowSeconds` near 1 within a header-read window; `spanSeconds` to 1 over about five minutes (within 337 s) with `inUseSeconds` equal to it; `lotteryStepSeconds` equal to `windowSeconds`; back to 2 | `fault blocktime 1` at 10:12:50: `windowSeconds` 1 at 10:13:15 (25 s), `spanSeconds` 1 at 10:18:05 (315 s). `fault blocktime 2` at 10:19:03: `windowSeconds` 2 at 10:19:20 (17 s), `spanSeconds` 2 at 10:24:09 (306 s). In every `measured` poll `inUseSeconds` equals `spanSeconds` and `lotteryStepSeconds` equals `windowSeconds` | Yes |
| R6 | with `block-time: 2`, `inUseSeconds` and `lotteryStepSeconds` stay 2 and `source` `explicit` while span and window move to 1 | `fault blocktime 1` at 09:22:49: `windowSeconds` 1 at 09:23:10, `spanSeconds` 1 at 09:27:54 (305 s). `fault blocktime 2` at 09:29:37: window 2 at 09:29:51, span 2 at 09:34:57. `explicit`, 2 and 2 in every poll | Yes |
| R7 | `blockOrder.stepBack` `unconfirmed`, then `confirmed`, `none` once heads pass the record; `highestHead` as the log; `checks.failures.block-continuity` as the metric | `fault save` at block 622, `fault stepback` at block 806 (to 622). Both nodes: `highestHead` 763 before and during the step back, equal to `highest_seen` 763 in the log; `confirmed` from the first poll after the step back (09:35:51), `none` from 09:40:31 when the log says `the chain head is back at the highest head seen` (head 763). `unconfirmed` was not seen: the log shows the step back confirmed by the next head within 4 ms. `checks.failures.block-continuity` 2, equal to the metric; `bee_storageincentives_block_order_errors_total` 1 | Yes, except that `unconfirmed` was too short to poll |
| R8 | no difference in `bee_eth_backend_total_rpc_calls` between 60 s with 10 requests a second and 60 s without | `n1`, one RPC endpoint: 600 requests, all 200. 228 RPC calls in the minute with requests, 224 in the minute after; 30 blocks in each. The five other minutes before the faults: 245, 226, 220, 218 and 224 calls | Yes (observation; the tests are the proof) |
| R9 | a refused start with an owed reveal: outcomes filling in while the checks run; whether the API answers during the reveal wait; the reveal still mined | `n1` committed in round 10 (mined in block 1525), was killed with SIGKILL, and was started at block 1558 (reveal phase) with a PostageStamp address that has no code. Log: `revealing early after a restart` 11:07:00.524 (node time), `starting debug & api server` .551, refusal `chain check contracts: there is no contract code at ...` and the shutdown .562, `stop: storage-lottery reveal mined` 11:07:02.582. The reveal was mined in block 1559 with status 1. The API was up for about 11 ms; no poll every 0.25 s got an answer, before or after the refusal, so the endpoint was not reachable during the 2 s reveal wait, as the code predicts. Outcomes filling in during the checks could not be seen at this speed; `TestStartChecksRecordRefusal` covers that a refusal is in the report when `runStartChecks` returns | Yes for the reveal and the API; outcomes not observable here |
| R10 | `rpc.endpoints` 2; `rpc.active` 1, 2 after a transport failure, 1 after recovery; span and window those of the active endpoint, `null` with `fallback` right after a move; no `bee_eth_backend_average_block_time_seconds` | `n2` restarted with its proxy first and anvil second: `endpoints` 2, `active` 1. Proxy stopped at 10:39:46: log `blockchain rpc endpoint failed, moving to the next` at 10:39:46.8, `active` 2 from the next poll, with `fallback` and `null` span and window for 19 s, then `measured`. Proxy started again at 10:41:46: log `recovered, moving back` at 10:42:15, `active` 1, span and window 2 at once (the first endpoint kept its measurements). With one endpoint the metric was in every poll; with two it was in none | Yes |

## Departures from the spec

1. **Results file.** The spec says `results.md`; this file is `measurement.md`, as
   the rule on measurements in `AGENTS.md` names it.
2. **R3, `unconfirmed`.** For a stated length the round check at start runs
   before the API server starts (code: `node.go`, `roundTracker.CheckAtStart`
   is in the block before `apiService` is built; measured: the log times above),
   so `GET /chain` cannot show `unconfirmed` unless that check fails to read.
3. **R3, `confirmedAtBlock`.** The spec expected it to rise once per round. It
   rises at every agreeing round check: the pin at the round boundary and the
   phase-split reads before the reveal and the claim (code:
   `RoundTracker.agreed` raises `confirmedAt` on each). The OpenAPI description
   says "the block of the last read that confirmed the length", which is what
   it shows.
4. **R7, `unconfirmed`.** On this chain the next head confirms a step back
   within milliseconds, so a one-second poll does not see `unconfirmed`.
   `TestBlockOrderStepBackState` covers it.
5. **R7 to R9.** After the step back of R7 both nodes' transactions were not
   mined: their nonces were above the chain's after the state went back. Both
   nodes were restarted with `--transaction-reset-nonce-floor` (`node start
   --reset-nonce-floor`), as the runbook says after a chain reset. That is the
   behaviour of #934, not of this change.
6. **R9.** The PostageStamp address without code was set with
   `postage-stamp-address` in `bee.yaml` instead of a chain profile file; check 2
   reads that address either way (code: `runStartChecks`). The node was stopped
   with SIGKILL after its commit was mined, because a normal stop waits for the
   reveal and would have sent it.
7. **R10.** The first endpoint failed by stopping its proxy process. The
   assumption that `fault nocall NODE silent` also moves the active endpoint was
   not tested.
8. **Host.** The runs were on the maintainer's workstation, not on a bench host
   as the spec says; no other measurement ran on the chains' ports.

## Observed, not asked by the spec

- **The window metric differs from `windowSeconds` during a stall.** On `n2` of
  chain A, after the step back, `bee_eth_backend_average_block_time_seconds`
  read 30 for about five minutes (298 polls) while `windowSeconds` read 2. The
  metric is set at every header read, also to the capped 30 s of a stall,
  while the window value keeps the last real measurement (code:
  `pkg/transaction/wrapped/wrapped.go`, `BlockNumber`, the metric set before
  `if measured`). So `windowSeconds` is the value the lottery steps use, and
  the metric is not, in that state. The spec's statement that the two are
  equal holds only while the node measures.
- The log line `blockchain rpc failover enabled` names the active endpoint by
  its full configured URL (existing behaviour, not changed here).

## Still open

- The read on the `bench-1` testnet node after the merge (spec, section
  "Measurement"), compared with its `/redistributionstate`, `/metrics` and log,
  with the Sepolia version list (switch at round 81023).
- `postage.snapshotUsedAtStart` `true` is shown only by `TestChainViewSnapshot`:
  no local run uses the embedded snapshot.
- The outcomes filling in while the start checks run were not observed on a
  node; on this chain the checks take about 10 ms. A slow RPC endpoint (for
  example `fault lag`) during a start would show them.

Generated with help of AI.
