# Gas estimation for the swap transactions: measurement

Issues: [#541](https://github.com/crtahlin/wasp/issues/541) (the fix) and
[#911](https://github.com/crtahlin/wasp/issues/911) (the cashout and postage
batch part of its measurement). Spec: [spec.md](spec.md).

Terms:
- **Fixed limit**: the gas limit v0.1.5 (and Bee v2.8.2) sends without
  estimating: chequebook deployment 175,000, token transfer 90,000, chequebook
  withdrawal 95,000, cheque cashout 300,000.
- **Floor**: on `main` the same four values are the lowest limit sent after
  estimating. The limit sent is the estimate plus 33 %, at least the floor, at
  most 10,000,000.
- **Fallback**: the limit `main` sends when estimation itself fails.
  For the four swap transactions it is `gas-limit-fallback` (900,000 by
  default), never less than the floor. For the postage transactions (approve,
  `createBatch`, top-up, dilute), which have no floor, it is
  `gas-limit-fallback` too. The spec says 500,000. That was the default when
  it was written; Bee v2.8.3, taken in by the upstream sync, raised it to
  900,000 (`6e14f9ef8`), and `7b689bd90` made the four swap transactions use it
  when estimation fails.
- **Debug mode** (`TrxDebugMode`): the postage transactions are sent with a
  fixed 1,000,000 (`transaction.DefaultGasLimit`) and are not estimated.
- **The fork**: Glamsterdam on Sepolia, 2026-10-06 13:53:36 UTC, block
  11,856,337.

Each figure is labelled:
- **measured**: read from a mined transaction's receipt;
- **calculated**: simulated with `eth_simulateV1` on Sepolia's own state, or
  derived arithmetically from measured figures;
- **hypothesis**: not checked.

## Result

**Table: gas used after the fork on Sepolia, against the limits in the code**

| Transaction | Before the fork (median) | After the fork | Fixed limit (v0.1.5) | Exceeded after the fork? | `main`: floor, fallback |
|---|---|---|---|---|---|
| Chequebook deployment | 141,905, measured | 623,827, measured (29 receipts, 3 windows) | 175,000 | **yes**, 3.6 times; v0.1.5 reverts (measured, 3 of 3 runs on #541) | 175,000; 900,000 covers it |
| First deposit (transfer into a new chequebook) | 53,623 to 53,635, measured | 131,227 to 142,867, measured (7 receipts) | 90,000 | **yes**, by 46 % to 59 % | 90,000; 900,000 covers it |
| Later deposit | 36,535 to 36,547, measured | 44,923 to 44,959, measured | 90,000 | no | |
| Chequebook withdrawal, owner holds no sBZZ | 67,182, measured | 157,402, measured (3 receipts, the #541 runs); 157,354 calculated | 95,000 | **yes**, by 66 % | 95,000; 900,000 covers it |
| Chequebook withdrawal, owner holds sBZZ | 45,306 to 50,106, measured | 59,434, calculated | 95,000 | no | |
| First cashout, chequebook never cashed, recipient holds no sBZZ | 124,842 to 124,859, calculated | 391,107 to 391,119, calculated | 300,000 | **yes**, by 30 %; reverts at 300,000 (calculated, 3 of 3) | 300,000; estimate plus 33 % is above 500,000; 900,000 covers it |
| First cashout, chequebook never cashed, recipient holds sBZZ (the usual case: the recipient is the node's own chequebook) | 107,814, measured | 293,182 to 293,199, calculated | 300,000 | no, but within 2.3 %; succeeds at 300,000 (calculated, 3 of 3) | 300,000 |
| First cashout for a new beneficiary, chequebook cashed before | 90,714, measured | 195,250 to 195,279 (recipient holds sBZZ), 293,170 to 293,199 (holds none), calculated | 300,000 | no | 300,000 |
| Later cashout, same beneficiary | 73,614, measured | 97,342 to 97,359, calculated | 300,000 | no | 300,000 |
| Postage approve (allowance was 0) | 46,265, measured | 128,185, measured | none (estimated) | | no floor; 900,000 covers it |
| Postage `createBatch` | 421,758 to 441,746, measured | **1,503,087 to 1,513,773**, measured (351 receipts, 3 windows) | none (estimated) | 350 of 351 above 900,000 and above 1,000,000 | no floor; **900,000 does not cover it**; debug mode's 1,000,000 does not either |
| Postage dilute (`increaseDepth`) | 398,240 to 477,274, measured (5 receipts) | 1,223,883 to 1,792,665, measured (9 receipts, one window) | none (estimated) | 9 of 9 above 900,000 | no floor; 900,000 does not cover it |
| Postage top-up (direct call) | 291,358 to 423,343, measured | 679,402 to 1,275,814, calculated (3 cases) | none (estimated) | 1 of 3 above 900,000 | no floor; 900,000 does not always cover it |

What this means for the code, in short:
- **The fix of #541 holds for every swap transaction** (deployment, deposit,
  withdrawal: measured, 3 of 3 runs; cashout: calculated). With estimation
  working, the limit sent follows the estimate. When estimation fails, 900,000
  covers every swap transaction above.
- **v0.1.5's fixed 300,000 cashout limit fails after the fork** for a first
  cashout into a recipient that holds no sBZZ (calculated). For the usual
  first cashout into the node's own chequebook it succeeds with 2.3 % to spare
  (calculated). Before the fork the same cashout used about 108,000.
- **The postage batch is the open risk on `main`, not the swap.** A
  `createBatch` on Sepolia now uses about 1.5 million gas (measured, median of
  three windows), so whenever estimation fails, the 900,000 fallback is too
  low and the transaction runs out of gas. The same holds for debug mode's fixed
  1,000,000, and for dilute. With estimation working, the limit sent is about
  2 million, well under the 10,000,000 cap (calculated).

## Part A: the #541 runs on Sepolia

Source: the comments on [#541](https://github.com/crtahlin/wasp/issues/541) of
2026-09-28, 2026-10-06 and 2026-10-07. Throwaway testnet light nodes on
bench-1, each with a fresh key funded with a little sETH and exactly the
initial deposit in sBZZ, so the withdrawal goes to an owner holding no sBZZ.
All figures are **measured**.

**Table: before the fork, 2026-09-28, gas limit sent and gas used**

| Transaction | v0.1.5: limit | v0.1.5: used | `main` at `870dbd54`: limit | `main`: used | Outcome |
|---|---|---|---|---|---|
| Chequebook deployment | 175,000 (fixed) | 141,905 | 190,241 (estimate plus 33 %) | 141,893 | both succeed |
| First deposit | 90,000 (fixed) | 48,823 | 90,000 (floor) | 48,835 | both succeed |
| Withdrawal to an owner holding no sBZZ | 95,000 (fixed) | 67,182 | 95,000 (floor) | 67,182 | both succeed |

**Table: after the fork, 2026-10-06 and 2026-10-07, `main` at `eae4ae1a`**

| Run | Deployment: limit / used | First deposit: limit / used | Withdrawal: limit / used | Outcome |
|---|---|---|---|---|
| 1 | 837,826 / 623,827 | 190,725 / 131,239 | 215,773 / 157,402 | succeeded |
| 2 | 837,826 / 623,827 | 190,725 / 131,239 | 215,773 / 157,402 | succeeded |
| 3 | 837,826 / 623,827 | 190,710 / 131,227 | 215,773 / 157,402 | succeeded |

v0.1.5 reverted its chequebook deployment at the fixed 175,000 in 3 of 3 runs
after the fork, and the node then did not start. The first attempt at run 2 of
`main` timed out because the test script left the previous node holding the API
port, and the first attempt at run 3 stopped when the funding wallet ran out;
both runs were repeated on 2026-10-07. Both faults were in the test setup, as
recorded on #541. The cashout and the postage batch were not part of these runs.

## Part B: Sepolia receipts before and after the fork

### Method

A script read the logs of three contracts from block 9,955,208 (2026-01-01) to
block 12,395,105 (2026-12-23), all from the `config.Testnet` preset: the postage
stamp contract (`BatchCreated`, `BatchTopUp`, `BatchDepthIncrease`), the
chequebook factory (`SimpleSwapDeployed`) and the sBZZ token (`Transfer`,
`Approval`), and also every `ChequeCashed` log on the chain. For each
transaction it then read the transaction (gas limit, target, function
selector) and the receipt (gas used, status), and, with `eth_call` at the block
before, the state that decides whether a storage slot is new: the token balance
of the recipient, the chequebook's `totalPaidOut`, and the allowance.

Classification:
- **createBatch, top-up, dilute**: a transaction to the postage contract whose
  selector is that function. Transactions through another contract (a
  multisig or a batch helper) are counted separately and left out of the
  tables below.
- **Deployment**: a `deploySimpleSwap` call to the factory.
- **Deposit**: a `transfer` call on the token whose recipient is a chequebook
  of the factory; **first** when the chequebook held no sBZZ before.
- **Withdrawal**: a `withdraw` call on a chequebook.
- **Cashout**: a `cashChequeBeneficiary` call; **first on the chequebook**
  when its `totalPaidOut` was 0 before, **first for the beneficiary** when the
  event's cumulative payout equals its payout, otherwise **later**.

Windows: three per side of the fork. Before: 2026-01-01 to 2026-04-01
(Q1), 2026-04-01 to 2026-07-01 (Q2), 2026-07-01 to the fork. After: the fork to
2026-11-01, November, 2026-12-01 to 2026-12-23. Where a window held more than
150 transactions of one kind, 150 were drawn at random (seed 911); the
counts below are the transactions read. All public endpoints used are
recorded in the scratch files only. Only mined transactions emit these
events, so reverted transactions are not in these figures.

**The chequebook transactions after the fork include the #541 runs of Part
A.** The deployments, first deposits and withdrawals after the fork are not
independent of Part A: 3 of the 29 deployments, 3 of the 7 first deposits and
all 3 withdrawals are those runs. The postage figures are not affected; the
postage transactions came from 41 different senders after the fork.

### Postage

**Table: `createBatch`, gas used, Sepolia (measured)**

| Window | Transactions with the event | Read | Median | Minimum | Maximum | Median limit sent |
|---|---|---|---|---|---|---|
| Q1 | 461 | 150 | 421,758 | 268,610 | 552,135 | 689,152 |
| Q2 | 644 | 146 | 427,480 | 261,585 | 625,874 | 611,820 |
| 2026-07-01 to the fork | 311 | 149 | 441,746 | 343,578 | 563,445 | 638,513 |
| the fork to 2026-11-01 | 107 | 99 | 1,510,970 | 1,186,151 | 1,906,387 | 2,104,780 |
| November | 171 | 142 | 1,513,773 | 787,582 | 1,912,740 | 2,101,578 |
| 2026-12-01 to 2026-12-23 | 110 | 110 | 1,503,087 | 1,107,577 | 1,922,423 | 2,072,316 |

"Transactions with the event" includes calls through other contracts, which is
why it is larger than "Read" where every direct call was read.

- After the fork, 350 of the 351 direct `createBatch` calls read used more than
  900,000 and more than 1,000,000; the one exception used 787,582.
- Before the fork, 36 of 445 used more than 500,000, the fallback the spec
  names; none used more than 900,000.
- The median grew 3.4 times across the fork (1,503,087 to 1,513,773 against
  421,758 to 441,746).

The gas of a `createBatch` varies with the contract's state: the minimum and
maximum differ by a factor of about 2 within every window. That is not
analysed here.

**Table: other postage calls, Sepolia (measured)**

| Call | Window | Read | Median | Range |
|---|---|---|---|---|
| approve, allowance was 0 | Q1, Q2, to the fork | 102, 120, 143 | 46,265 in each | 26,377 to 81,993 |
| | the fork to 11-01, November, December | 99, 146, 111 | 128,185 in each | 128,149 to 128,197 |
| dilute (`increaseDepth`) | Q1, Q2, to the fork | 2, 2, 1 | 398,240, 403,039, 477,274 | 383,564 to 477,274 |
| | December (no dilute in the other two windows) | 9 | 1,464,659 | 1,223,883 to 1,792,665 |
| top-up, direct call | Q1, Q2, to the fork | 24, 13, 5 | 291,358, 300,942, 423,343 | 265,387 to 493,352 |
| | after the fork | 0 of 450 top-ups read | | |

After the fork almost all top-ups on Sepolia go through another contract
(about 40,000 transactions; 450 read, median 1,104,267 to 1,271,677, up to
3,311,841). Those figures include the other contract's own work, so they are
not used for the comparison. The direct top-up after the fork is in Part C.

### Chequebook

**Table: chequebook transactions, Sepolia (measured)**

| Transaction | Window | Read | Median | Range | Median limit sent |
|---|---|---|---|---|---|
| Deployment | Q1, Q2, to the fork | 101, 147, 19 | 141,905 in each | 141,881 to 141,905 | 175,000 |
| | the fork to 11-01, November, December | 9, 19, 1 | 623,827 in each | 623,803 to 623,827 | 837,826 |
| First deposit | Q1, Q2, to the fork | 22, 38, 8 | 53,623, 53,635, 53,629 | 36,511 to 53,647 | 90,000 |
| | the fork to 11-01, November, December | 4, 2, 1 | 131,239, 142,849, 142,867 | 131,227 to 142,867 | 190,717 |
| Later deposit | Q1, Q2, to the fork | 128, 112, 116 | 36,535, 36,535, 36,547 | 36,523 to 36,571 | 90,000 |
| | the fork to 11-01, November, December | 17, 5, 149 | 44,959, 44,923, 44,935 | 44,923 to 44,971 | 60,284 |
| Withdrawal, owner held no sBZZ | to the fork | 3 | 67,182 | 62,394 to 67,182 | 95,000 |
| | the fork to 11-01 | 3 | 157,402 | 157,402 | 215,773 |
| Withdrawal, owner held sBZZ | Q2, to the fork | 41, 23 | 45,306, 50,106 | 45,282 to 50,118 | 95,000 |
| | after the fork | 0 | | | |

The two levels of a first deposit after the fork: 131,227 to 131,239 when the
sender's balance became zero (the #541 runs, whose sender held exactly the
deposit), and 142,843 to 142,867 when the sender kept a balance (4 receipts).
The first case clears a storage slot, which the second does not.

**Cashouts.** Sepolia has **no successful cashout after the fork**. The last
`ChequeCashed` event in the scanned range is at block 11,765,194, 2026-09-23.
Cashouts before the fork came in bursts (from 2026-04-06; 1,151 in total, on
74 chequebooks). A reverted cashout emits no event, so whether nodes tried and
failed after the fork cannot be seen from these logs; that was not checked.

**Table: cashouts before the fork, Sepolia (measured)**

| Case | Window | Read | Median | Range | Limit sent |
|---|---|---|---|---|---|
| First on a chequebook that never cashed, recipient held sBZZ | Q2, to the fork | 9, 8 | 107,814 | 90,719 to 107,831 | 300,000 |
| First for a new beneficiary, recipient held sBZZ | Q2, to the fork | 133, 142 | 90,714 | 90,683 to 90,731 | 300,000 |
| First for a new beneficiary, recipient held none | Q2 | 3 | 107,802 | 90,731 to 107,802 | 300,000 |
| Later, same beneficiary | Q2 | 5 | 73,614 | 73,607 to 73,631 | 300,000 |

Every cashout before the fork was sent with exactly 300,000: the fixed limit.

## Part C: calculated with a simulation on Sepolia's state

The cashout after the fork has no receipt (Part B), and neither have the
direct top-up after the fork or the withdrawal to an owner holding sBZZ. These
were calculated with `eth_simulateV1`, which runs calls on top of the state of a
chosen block with the chain's own rules, and returns gas used and status
without sending anything. The simulations ran on top of block 11,850,000
(2026-10-05, before the fork) and the latest block (2026-12-23).

**Check of the method.** Twelve real transactions were simulated on top of their
parent block and compared with their receipts: three cashouts before the fork,
and three each of deployment, `createBatch` and first deposit after the fork.
**The simulated gas used equalled the receipt in 12 of 12**, to the unit
(for example 623,827, 1,598,192 and 131,239). Also, the simulated cashouts
before the fork (below) are within 85 gas of the measured medians of the same
case in Part B; the small difference is the calldata of a different signature
and amount.

**How a cashout was simulated.** A cheque needs the issuer's signature. The
script created a key locally, and a state override set the issuer slot (slot
6, found by matching `issuer()`) of an existing chequebook to that key's
address, inside the simulation only. It then signed a cheque for 1 PLUR to a
fresh beneficiary and simulated `cashChequeBeneficiary` from that beneficiary,
which is the call Bee makes. Three chequebooks that had never cashed, and three
that had, each holding sBZZ at both blocks. Recipient either another chequebook
holding sBZZ (as a node's own chequebook does) or a fresh address holding none.
A later cashout is a second cheque by the same beneficiary, simulated as a
second transaction in the same block.

**Table: cashout, gas used, calculated (three chequebooks per case)**

| Case | Before the fork | After the fork | At a limit of 300,000 after the fork |
|---|---|---|---|
| First on a chequebook that never cashed, recipient holds sBZZ | 107,742 to 107,759 | 293,182 to 293,199 | succeeds, 3 of 3 |
| First on a chequebook that never cashed, recipient holds none | 124,842 to 124,859 | 391,107 to 391,119 | **reverts**, 3 of 3 (status 0; the simulation reports 99,344 gas used) |
| First for a new beneficiary, chequebook cashed before, recipient holds sBZZ | 90,630 to 90,659 | 195,250 to 195,279 | succeeds, 3 of 3 |
| First for a new beneficiary, chequebook cashed before, recipient holds none | 107,730 to 107,759 | 293,170 to 293,199 | succeeds, 3 of 3 |
| Later, same beneficiary, recipient holds sBZZ | 73,530 to 73,559 | 97,342 to 97,359 | succeeds, 3 of 3 |

Each new storage slot adds 97,920 after the fork, against about 17,100
before. A first cashout on a chequebook that never cashed writes two new
slots (the beneficiary's paid-out amount and the chequebook's total), and a
third when the recipient held no sBZZ (calculated from the differences in the
table: 293,199 - 195,279 = 97,920, and 391,119 - 293,199 = 97,920; before
the fork 124,859 - 107,759 = 17,100).

The `eth_estimateGas` result for the first case after the fork, with a state
override on another endpoint, was 300,160 to 300,189. An estimate is a gas
limit, not gas used, and an endpoint may return up to about 1.5 % above the
lowest limit that succeeds; the simulation at exactly 300,000 settles it as a
success.

On `main` the cashout limit is the estimate plus 33 %, at least 300,000:
about 400,000 × 1.33 = 532,000 for the worst case above (calculated). When
estimation fails it is 900,000. Both cover every case.

**Table: withdrawal and direct top-up, calculated**

| Call | Before the fork | After the fork | Count |
|---|---|---|---|
| Withdrawal, owner holds sBZZ | 50,034 | 59,434 | 3 chequebooks |
| Withdrawal, owner holds none | 67,134 | 157,354 | 3 chequebooks |
| Top-up (`topUp`, direct, 10^6 PLUR per chunk) of a live batch | 293,363 to 413,208 | 679,402 to 1,275,814 | 3 batches each |

The withdrawal was simulated with a fresh local address made the issuer by
override, and, for "holds sBZZ", given a balance by override of the token's
balance slot (slot 2). The top-up sender was given a balance and an allowance
the same way (allowance slot 3). The withdrawal after the fork to an owner
holding none, 157,354, is 48 gas below the 157,402 measured in Part A.

## Part D: Gnosis, for comparison

The same script on Gnosis Chain, from the `config.Mainnet` preset's
contracts, three windows of a week: 2026-12-01 to 12-08, 12-08 to 12-15, 12-15 to
12-22, at most 100 transactions read per kind and window (22 of 1,583 reads
failed with rate limiting and are left out). Gnosis has not adopted the
Glamsterdam gas costs, so this is the schedule the fixed limits were made for.
All **measured**.

**Table: gas used on Gnosis, medians of the three windows**

| Transaction | Read | Medians | Range |
|---|---|---|---|
| Chequebook deployment | 98, 96, 100 | 141,905 in each | 141,881 to 161,841 |
| First deposit | 1, 2, 0 | 59,735, 59,741 | 59,735 to 59,747 |
| Later deposit | 38, 9, 19 | 42,635, 42,635, 42,647 | 42,635 to 42,659 |
| Withdrawal, owner holds xBZZ | 0, 0, 2 | 56,996 | 56,996 |
| Cashout, first on the chequebook | 0, 1, 0 | 114,692 | 114,692 |
| Cashout, first for a new beneficiary | 8, 27, 32 | 97,594, 97,592, 97,592 | 97,556 to 97,621 |
| Cashout, later | 90, 71, 67 | 80,504 in each | 80,456 to 80,533 |
| Postage approve, allowance was 0 | 98, 94, 95 | 51,444 in each | 31,532 to 51,456 |
| `createBatch` | 97, 97, 99 | 461,550, 463,116, 459,217 | 294,330 to 746,037 |
| Top-up, direct | 8, 10, 7 | 431,999, 584,464, 518,020 | 358,581 to 694,590 |
| Dilute | 0, 4, 7 | 473,007, 524,596 | 370,260 to 573,991 |

No cashout on Gnosis in the windows went to a recipient holding no xBZZ, and
no withdrawal went to an owner holding none. On Gnosis, 60 of 293
`createBatch` calls read used more than 500,000 and none more than 900,000.

The Gnosis figures are 8 % to 17 % above Sepolia's before the fork for the
token transfers and cashouts (for example a later cashout 80,504 against
73,614, a later deposit 42,635 against 36,535). A likely reason is that the
token contracts differ; that is a hypothesis, not checked. **Hypothesis**, not calculated
per call: if Gnosis adopts the same state-gas costs, each call there grows by
about the same absolute amount as on Sepolia, since the increase comes from
new storage slots and created accounts, not from the token's own code.

## What could not be measured

- **A first cashout after the fork, from a receipt.** There is none on
  Sepolia: no successful cashout since 2026-09-23. The figures after the fork
  are calculated (Part C), with the method checked against 12 receipts. A
  measured figure needs a cashout to be sent, which this issue does not do.
- **Whether cashouts were attempted and reverted after the fork.** A reverted
  transaction emits no event, so it is not in the logs read here.
- **A direct top-up after the fork, from a receipt.** None in 450 top-ups
  read; calculated in Part C, three batches only.
- **Dilute after the fork** has 9 receipts in one window only, not three.
- **Withdrawal after the fork, from receipts**, has only the 3 #541 runs, all to
  an owner holding no sBZZ; the other case is calculated.
- **v0.1.5's `createBatch`** is estimated in v0.1.5 too, so the postage figures
  do not compare builds; they compare the gas used with the fallback.
- **The cause of the spread in `createBatch` gas** within a window.

## What this changes for the spec of #541

- The spec says the postage batch is measured "against the 500,000 fallback".
  On `main` the fallback is 900,000 (from the Bee v2.8.3 sync, `6e14f9ef8`).
  The measurement was made against 900,000.
- **The fallback is too low for postage on Sepolia.** The spec lists the
  postage fallback under "Not changed" and says whether it is enough "is
  measured below, not assumed". It is not enough: `createBatch` uses about
  1.5 million (measured, 350 of 351 above 900,000), dilute 1.2 to 1.8 million
  (measured), top-up up to about 1.3 million (calculated). This matters only
  when estimation fails, for example an endpoint error; then the transaction
  runs out of gas (calculated from the figures above), the batch is not
  created, and the gas of the approve sent before it is spent for nothing.
  Debug mode does not estimate and sends a fixed 1,000,000, which is below the
  gas used of 350 of the 351 `createBatch` calls read after the fork
  (calculated from the measured figures). Issue #911 asks for a follow-up issue
  that proposes a floor or a separate fallback for postage. The same values
  are in unmodified Bee v2.8.3: `FallbackGasLimit = 900_000` in
  `pkg/transaction/transaction.go`, and the postage calls send no floor
  (`pkg/postage/postagecontract/contract.go`), checked at `upstream/v2.8.3`.
- The cashout's floor of 300,000 holds as a floor on `main`. As a fixed limit
  (v0.1.5, or a `Gas-Limit` header of 300,000) it fails for a first cashout to a
  recipient holding no sBZZ, and leaves 2.3 % for the usual first cashout
  (calculated).

Generated with help of AI.
