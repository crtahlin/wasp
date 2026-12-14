# Nonce floor: measurement

Issue: [#934](https://github.com/crtahlin/wasp/issues/934). Spec: [spec.md](spec.md). Change: branch `fix/934-nonce-floor`, measured at `653e5a182`.

## Result

**Measured on the local test chain, 10 runs, 2026-12-14.** With the change, an owed reveal sent while the node's only endpoint answered 160 blocks behind was signed with the next free nonce (N+1) and mined in its reveal phase, in all 6 runs: 3 runs of the lag case and 3 of the restart case. In none of them was the node frozen, and it committed again two rounds later. Without the change (`d8d9b7674`), the reveal was signed with the commit's nonce N in all 4 runs. The chain refused it with `nonce too low`, no reveal of the round was mined, and the node was frozen. That makes 3 of 3 runs for the lag case and 1 of 1 for the restart control.

This is the stricter harness described in the spec: during the lag, the proxy also maps the `pending` block tag to the lagged head, so the endpoint's pending nonce ignores the pool. Here the lagging endpoint is a proxy in front of the real chain, so it passes the reveal on. A real client that is behind may not (spec, Hypothesis). These runs do not measure that case.

## Setup

| Item | Value |
|---|---|
| Host | workstation (macOS), at least 12.6 GB of memory available at every counted start; another local chain on other ports ran at the same time |
| Chain | `scripts/localchain/` (unchanged between `d8d9b7674` and `653e5a182`), run from a copy outside the repository, with its own run directory and port range; anvil 1.5.1, 2 s blocks, 152-block rounds, 2 nodes, one endpoint per node through the harness proxy |
| Builds | `653e5a182` (the change) and `d8d9b7674` (`main` without it), both `make binary REACHABILITY_OVERRIDE_PUBLIC=true` |
| Node under test | `n1`; `n2` played normally |
| Logging | `node/transaction` raised to `all` on `n1` through `/loggers`, so the floor's `next nonce` debug line is written |

Every run started a new chain, so the node state was the same at each start: `n1` had nonces 0 to 3 from the harness's funding and staking, and its first commit, in round 3, had nonce 4.

**Lag case.** As soon as `n1`'s commit of round R was mined (phase blocks 1 to 3), the run waited until phase block 20 and then ran `fault lag n1 160`. The lag lasted until the first block of round R+1. The run ended at phase block 50 of round R+2.

**Restart case.** When `n1`'s commit was seen in anvil's pool, a driver script stopped interval mining (`evm_setIntervalMining 0`). It then stopped `n1` with two SIGTERM signals 3 s apart: `stop-wait-for-reveal` holds the first signal while a commit may be pending, and a second signal ends that wait, as it would for an operator. Mining was then resumed, the commit was mined while `n1` was stopped, and `n1` was started again on the same data directory. At phase block 20 the run applied the same lag as above. So the commit's pending entry still existed at start, and the start removed it (source 2 of the spec). In all four restart runs the node logged no receipt for the commit, before the stop or after the start. So source 1 did not supply the floor.

## Results

**Table: one row per run; R is the contract round of the commit; nonces are the node's account nonces**

| Run | Build | Round R | Commit nonce N (block) | Reveal of R signed with nonce | Reveal of R mined in its reveal phase | Reveal refused with `nonce too low` | Frozen (`isFrozen` after the lag) | Commit mined in R+2 | Floor warnings / `bee_transaction_nonce_below_floor_total` | Step-back reveal line | Last-chance send |
|---|---|---|---|---|---|---|---|---|---|---|---|
| lag 1 | change | 3 | 4 (458) | 5 | yes, phase block 73 | no | no | yes | 1 / 32 | no | yes |
| lag 2 | change | 3 | 4 (459) | 5 | yes, phase block 72 | no | no | yes | 1 / 30 | no | yes |
| lag 3 | change | 3 | 4 (459) | 5 | yes, phase block 72 | no | no | yes | 1 / 30 | no | yes |
| lag 1 | without | 3 | 4 (457) | 4 | no | yes | yes, from block 611 | no | not in this build | no | yes |
| lag 2 | without | 3 | 4 (457) | 4 | no | yes | yes, from block 611 | no | not in this build | no | yes |
| lag 3 | without | 3 | 4 (459) | 4 | no | yes | yes, from block 608 | no | not in this build | no | yes |
| restart 1 | change | 3 | 4 (458) | 5 | yes, phase block 73 | no | no | yes | 1 / 36 | yes | yes |
| restart 2 | change | 3 | 4 (459) | 5 | yes, phase block 73 | no | no | yes | 1 / 36 | yes | yes |
| restart 3 | change | 3 | 4 (459) | 5 | yes, phase block 73 | no | no | yes | 1 / 40 | yes | yes |
| restart control | without | 3 | 4 (459) | 4 | no | yes | yes, from block 609 | no | not in this build | yes | yes |

How each column was taken:

- **Commit and mined reveal:** read from the chain. A script read every block from anvil directly, not through the lagging proxy, and recorded each transaction from `n1` with its nonce and receipt status.
- **Signed nonce:** read from `n1`'s log. With the change, from the `next nonce` debug line. In both builds, from the watchdog's `pending transaction not mined; sending it to every endpoint again` line for the `reveal transaction`, which carries the nonce.
- **Refusal:** the error `reveal failed, retrying at the next block ... nonce too low`.
- **Frozen:** `isFrozen` from `n1`'s `/redistributionstate`, polled every second by the harness, from the first block after the lag ended. Before that, the node read its state through the lagging endpoint.
- **Commit in R+2:** read from the chain.
- **Counter:** read from `/metrics` at the end of the run.
- **Step-back reveal line:** the warning `block numbers stepped back; revealing the owed round on the block estimated from the highest head seen`.
- **Last-chance send:** the warning `reveal estimate keeps reverting; sending it once with the fallback gas limit`.

## What the runs show

- **The defect, without the change.** In 4 of 4 runs the reveal reused the commit's nonce, the chain refused it, and the node was frozen. This reproduces the run in the spec, now 4 times.
- **The change.** In 6 of 6 runs the reveal was signed with N+1, mined in its reveal phase, and the node stayed unfrozen and played two rounds later. In every run the `next nonce` line during the lag reads `pending_nonce=4 floor=5 nonce=5`. After the lag, it reads `pending_nonce=6 floor=6 nonce=6` and then `pending_nonce=7 floor=7 nonce=7`: with an endpoint that is current again, the chosen nonce equals the endpoint's pending nonce.
- **The restart path (source 2).** No receipt reached the node. The commit itself was chosen with `pending_nonce=4 floor=4 nonce=4`, so the floor before the stop was the one seeded at the first start. The first `next nonce` line after the start reads `pending_nonce=4 floor=5 kept_pending=0`: the entry was gone and the floor was 5. So the start removed the settled entry and raised the floor first.
- **The warning** was logged once per run, when the gap started. The run ended within 10 minutes, so no repeat was expected.
- **The counter** counted 30 to 40 nonce choices per run, not one. While the reveal's gas estimate reverted at the lagged head, the revealer tried again at every block. Each try chose a nonce before the estimate failed, and each choice below the floor counts. This matches the spec's wording, "every send in that state", where a send is a nonce choice. It also means the counter measures attempts, not transactions.
- **How the reveal went out.** In every run, on both builds, it went out through the last-chance send, at phase blocks 72 to 73 of the 76-block window, because its estimate kept reverting at the lagged head. The step-back reveal line appeared only in the restart runs. In the lag runs, the running node entered the reveal phase from its own block estimate (`entered new phase ... reveal`, block 496 or 497) without that line. So the spec's statement that the lag case reaches the reveal phase "through #912's step-back estimate" holds for the restart case only. The pass did depend on the last-chance send.
- **What the node believed.** In the lag runs with the change, `n1` logged `phase failed ... reveal of round 3 not mined`, because the lagging endpoint did not show the receipt. The chain had the reveal mined. In both builds the watchdog's resend of the reveal got the answer `nonce_used (nonce too low)` once. With the change, that is the node's own mined reveal using the nonce. Without it, it is the refused reveal.

## Runs that were stopped and not counted

Two first attempts at restart 1 were stopped by the driver script and are not in the table:

1. The script used a wrong API port, so the log level was not raised. That attempt was stopped before any commit.
2. The script sent only one SIGTERM. With mining paused, `stop-wait-for-reveal` held the stop, and the script gave up after 90 s. The script was changed to send the second signal, and the run was repeated.

Neither attempt reached the lag.

## Unchanged behaviour on the bench-1 testnet node

**Measured 2026-12-14 and 2026-12-15, Sepolia, no chain profile.** Each build made three chequebook deposits through the API, one after another, each waited for until mined. The `node/transaction` loggers were raised to `all` through `/loggers`.

| Build | Send | Endpoint pending nonce (debug line) | Floor | Chosen nonce | Mined |
|---|---|---|---|---|---|
| `origin/main` (`3035fd9ac`) | 1 | no such line | none | 644 | yes |
| `origin/main` | 2 | no such line | none | 645 | yes |
| `origin/main` | 3 | no such line | none | 646 | yes |
| this branch (`c0e3aef62`, merged with `main`) | 1 | 647 | 647 | 647 | yes |
| this branch | 2 | 648 | 648 | 648 | yes |
| this branch | 3 | 649 | 649 | 649 | yes |

- With the change, the chosen nonce equalled the endpoint's pending nonce on every send, as the spec requires. The floor had been seeded at the first start from the chain nonce, so it equalled the pending nonce throughout.
- No `nonce below floor` warning; `bee_transaction_nonce_below_floor_total` read 0 after the sends.
- On both builds the public endpoints answered some sends with HTTP 429 (rate limit) and another endpoint accepted them; this is the same on both builds and not part of the change.
- The node was not selected for the storage lottery during either run, so no lottery transaction was sent.

## Still open

- A lagging endpoint that is a real client behind the chain, which may hold a transaction ahead of its view and not pass it on. That case is outside this change (spec, Hypothesis) and is not measured here.

Generated with help of AI.
