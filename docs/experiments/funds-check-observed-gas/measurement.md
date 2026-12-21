# A funds check from the gas the node used: measurement

Issue: [#910](https://github.com/crtahlin/wasp/issues/910). Spec: [spec.md](spec.md). Change: branch `fix/910-funds-check`; the local-chain runs used the binary built at `655eaa21b` (the commits after it change only documents).

Terms are those of the spec. In short: the **floor** is today's required balance, 3,750,000 gas at the price P; a **record** is the gas used of one of the node's own commits, reveals or claims, read from its receipt; the **requirement with the key on** is the larger of the floor and 5 × (highest commit + highest reveal + highest claim of the last five, 250,000 for a kind with no record) × P.

## Result

- **Part A, Gnosis (measured 2026-12-21 from public chain data, three windows of 100 rounds on 2026-12-12, 2026-12-16 and 2026-12-20).** Median gas used: commit 157,849 to 157,861, reveal 199,877 in every window, claim 462,286 to 477,115. The commit and reveal medians agree with the replay's 160,000 and 200,000. The claim median is 3 % to 6 % above the replay's 450,000, outside the spread of the three windows, so the measured figures replace the replay's. What the key costs on Gnosis, two ways: **replayed from the measured receipts**, the formula over each node's own commits, reveals and claims gave a requirement above the floor in 1.2 % to 1.7 % of the node-rounds, by 12 % to 13 % (median) and at most 18 %; that share is a lower bound (see "Still open"). **Calculated from the medians**, one round of commit, reveal and claim is 820,012 to 834,853 gas, 9.3 % to 11.3 % above the floor's 750,000 per round; this is lower than the replay because the formula takes the highest of the last five records, not the median. The spec's 8 % came from the earlier replay's 810,000 and is corrected in its section 4.
- **Part B, Sepolia after Glamsterdam (measured 2026-12-21, three windows of 100 rounds between 2026-12-11 and 2026-12-20).** Median gas used: commit 509,271 to 511,546, reveal 731,162 to 733,648, claim 487,080 to 515,537. One round is 1,727,513 to 1,760,731 gas, 2.3 times the 750,000 that the fixed figure assumes per round. Against Gnosis, commit is 3.2 times, reveal 3.7 times and claim 1.1 times (medians). With the key on, the requirement would have been above the floor in 92 % to 96 % of the node-rounds, by a factor of 2.31 to 2.43 (median). This is not a negative result: the per-round sum exceeds 750,000.
- **Part B, the fork's own share (measured, one window on each side, not three).** On the earlier Sepolia contract, the same contract before and after 2026-10-06, the commit median went from 162,592 to 511,546 gas and the reveal median from 204,752 to 733,814, while the claim stayed at 508,420 and 511,413. So the increase on Sepolia comes from the Glamsterdam fork and not from the contract change to v0.9.5-rc1.
- **Part C, local test chain, contract edited so that a reveal uses about 3.5 million gas (measured 2026-12-21, three runs per condition).** (i) With the key on and the balance 2 % above the floor, the node logged `insufficient funds to play in next round` and did not commit, in 3 of 3 runs. (ii) With the key on and the balance 2 % above the new requirement, it committed and revealed, in 3 of 3 runs. (iii) The `main` build with the balance 2 % above the floor committed, its reveal was refused by the endpoint with `Insufficient funds for gas * price + value`, and its stake was frozen, in 3 of 3 valid runs. (iv) The change with the key off did the same as `main`, in 3 of 3 runs, and showed the records with `active: false`. None of the negative-result conditions of the spec holds.
- **A restart** between rounds left `fundsCheckGas` unchanged (one run, as the spec asks).

## Part A: Gnosis

Setup: the script reads the logs `Committed`, `Revealed` and `TruthSelected` of the Gnosis redistribution contract `0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d` (v0.9.4, the one in use; the v0.9.5 contract takes over at round 329,983), then the receipt of every transaction that emitted one, through two public endpoints that each answered every call of a two-minute test run of the same calls (a third failed every call and was dropped). The endpoint addresses were passed on the command line and are not recorded here. Kind: the event the transaction emitted (a claim emits `TruthSelected`). Round: block / 152. Only mined transactions with status 1 emit these events, so reverted transactions are not in the figures, as the node does not record them either.

**Table: gas used per kind, Gnosis**

| Window (rounds, UTC) | Kind | Count | Median | 90th percentile | Maximum |
|---|---|---|---|---|---|
| 327,250 to 327,349, 2026-12-12 00:19 to 21:47 | commit | 460 | 157,861 | 162,587 | 191,704 |
| | reveal | 460 | 199,877 | 207,335 | 212,307 |
| | claim | 93 | 471,343 | 499,012 | 556,716 |
| 327,700 to 327,799, 2026-12-16 01:02 to 22:29 | commit | 423 | 157,849 | 162,575 | 171,605 |
| | reveal | 423 | 199,877 | 204,849 | 209,821 |
| | claim | 94 | 462,286 | 489,759 | 522,770 |
| 328,150 to 328,249, 2026-12-20 01:46 to 23:23 | commit | 475 | 157,861 | 162,687 | 191,620 |
| | reveal | 475 | 199,877 | 207,323 | 212,295 |
| | claim | 97 | 477,115 | 503,339 | 541,076 |

Spread over the three windows: commit median 157,849 to 157,861; reveal median 199,877; claim median 462,286 to 477,115. Sum of the three medians: 829,081, 820,012 and 834,853.

**Table: the formula replayed over each node's own receipts, Gnosis**

| Window | Nodes that committed | Node-rounds judged | Above the floor | Share | Requirement / floor, median of those above | Maximum |
|---|---|---|---|---|---|---|
| 327,250 to 327,349 | 424 | 460 | 8 (7 nodes) | 1.74 % | 1.129 | 1.182 |
| 327,700 to 327,799 | 386 | 423 | 5 (5 nodes) | 1.18 % | 1.118 | 1.140 |
| 328,150 to 328,249 | 447 | 475 | 6 (6 nodes) | 1.26 % | 1.127 | 1.160 |

How the replay works: each address that sent commits is taken as one node; its records are its own commits, reveals and claims in the window, one per round per kind, the last five per kind; before each round in which it committed, the requirement is computed from the records of earlier rounds. A node-round is above the floor only when the node had a claim among its records and its highest commit, reveal and claim of the last five added up to more than 750,000.

**Pass criterion of the spec.** The commit and reveal medians agree with the replay's (160,000 and 200,000). The claim median does not: it is 462,286 to 477,115 against 450,000. The spec says the measured figures then replace the replay's in section 4; that correction is made in this change, as a note next to the 8 %. With the medians the per-round sum is 820,012 to 834,853 gas instead of 810,000, and the requirement for a node whose records are at the medians is 4,100,060 to 4,174,265 gas × P instead of 4,050,000 × P, 9.3 % to 11.3 % above today's (calculated). The replay above, which uses the highest of each node's last five records as the code does, gives 12 % to 13 % (median) and at most 18 % for the node-rounds where the requirement rises (measured). The default stays off, as the spec decides.

The spec's assumption that a call's gas depends on the round's contract state and not on its sender was not checked separately. Within one round the commits differed by a median of 13,564 to 26,560 gas (largest minus smallest), and the reveals by 38,940 to 50,589; this measurement does not separate the position of the call in the round from its sender.

## Part B: Sepolia after Glamsterdam

Setup: the same script against the Swarm testnet's redistribution contract `0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea` (v0.9.5-rc1, in use from round 81,023), through two public endpoints that each passed a two-minute test of the same calls (three others failed it and were dropped).

**Table: gas used per kind, Sepolia**

| Window (rounds, UTC) | Kind | Count | Median | 90th percentile | Maximum |
|---|---|---|---|---|---|
| 81,030 to 81,129, 2026-12-11 15:49 to 2026-12-13 21:59 | commit | 289 | 509,271 | 513,909 | 518,635 |
| | reveal | 288 | 731,162 | 738,608 | 743,592 |
| | claim | 89 | 487,080 | 513,523 | 567,899 |
| 81,180 to 81,279, 2026-12-15 00:30 to 2026-12-17 06:58 | commit | 355 | 509,283 | 516,272 | 523,461 |
| | reveal | 352 | 733,648 | 741,106 | 748,564 |
| | claim | 88 | 490,606 | 572,467 | 627,604 |
| 81,330 to 81,429, 2026-12-18 10:16 to 2026-12-20 16:33 | commit | 482 | 511,546 | 518,735 | 523,461 |
| | reveal | 479 | 733,648 | 743,592 | 748,564 |
| | claim | 95 | 515,537 | 611,025 | 624,119 |

Spread: commit median 509,271 to 511,546; reveal median 731,162 to 733,648; claim median 487,080 to 515,537. Sum of the medians: 1,727,513, 1,733,537 and 1,760,731, each above 750,000.

**Table: Sepolia against Gnosis, medians over all three windows**

| Kind | Gnosis | Sepolia | Ratio |
|---|---|---|---|
| commit | 157,861 | 509,283 | 3.23 |
| reveal | 199,877 | 733,648 | 3.67 |
| claim | 470,839 | 507,362 | 1.08 |

**Table: the formula replayed, Sepolia**

| Window | Nodes that committed | Node-rounds judged | Above the floor | Share | Requirement / floor, median | Maximum |
|---|---|---|---|---|---|---|
| 81,030 to 81,129 | 20 | 289 | 267 | 92.4 % | 2.314 | 2.393 |
| 81,180 to 81,279 | 20 | 355 | 334 | 94.1 % | 2.335 | 2.526 |
| 81,330 to 81,429 | 21 | 482 | 461 | 95.6 % | 2.425 | 2.527 |

The rounds not above the floor are mostly each node's first round in the window, before it has any record (with only one kind recorded, 5 × (509,000 + 250,000 + 250,000) = 5,045,000 is already above the floor, calculated).

**Whether today's floor still covers a commit and its reveal on Sepolia (calculated, not measured).** With the medians, a commit pays about 509,000 × (base fee + tip), and the reveal's admission needs its gas limit, 1.33 × 734,000 = 976,000 gas, times its fee cap of at least 4 × base fee + tip. A balance just above the floor, 3,750,000 × (2 × base fee + tip), minus the commit, leaves about 6,990,000 × base fee + 3,240,000 × tip, above the reveal's 3,904,000 × base fee + 976,000 × tip. So on Sepolia today the fixed figure still covers commit plus reveal; what the key changes there is that a node keeps five rounds of the real gas instead of about two. The spec's gate for turning the key on in the `sepolia` preset is this Part B; that change is a separate pull request and is not made here.

**Table: the same Sepolia contract before and after the fork (one window each)**

The windows above are all on v0.9.5-rc1, which started after the fork. To see whether the increase comes from the fork or from the contract, the earlier contract `0x5b718E36F5Ce2F2F7e25A397040436Ce6af3e89e` was read in one window before 2026-10-06 and one after.

| Window (rounds, UTC) | Commit median | Reveal median | Claim median | Commits | Reveals |
|---|---|---|---|---|---|
| 77,500 to 77,599, 2026-09-25 15:05 to 2026-09-27 18:43 | 162,592 | 204,752 | 508,420 | 592 | 592 |
| 78,000 to 78,099, 2026-10-06 12:46 to 2026-10-08 15:56 | 511,546 | 733,814 | 511,413 | 400 | 327 |

Commit and reveal grew by 3.1 and 3.6 times on the same contract across the fork; the claim did not change. One window per side is one run, so this is reported as an observation, not as a measured ratio.

## Part C: the local test chain

### Setup

| Item | Value |
|---|---|
| Host | workstation (macOS); 19,820 MB to 22,035 MB available at each start (the driver refused to start below 6,144 MB, the harness's own check was set to the same); one chain at a time on this port range; another agent ran a chain on another port at the same time |
| Chain | `scripts/localchain/` of `655eaa21b`, run from a copy outside the repository, `LC_ROOT` under `/private/tmp`, `LC_PORT` 7545, 1 s blocks, 152-block rounds, 2 nodes, anvil 1.5.1, contracts from `ethersphere/bee-localchain:0.9.4` (digest `0558799ca992`) |
| Contract edit | `LC_GAS_BURN_REVEAL=150`, `LC_GAS_BURN_CLAIM=20` (added in this branch, with unit tests): `reveal()` writes 150 storage slots that were zero, `claim()` 20. PriceOracle's bytecode still equalled the image's in every run |
| Builds | the change: `655eaa21b` (binary hash prefix `b866081a34ed17d6`); `main`: `origin/main` at `a3bff5e38` (hash prefix `eab114786e99c897`); both with `REACHABILITY_OVERRIDE_PUBLIC=true`. Both nodes ran the same build in a run |
| Key on | `n1` was stopped after the setup and started again with a chain profile file that has every required key and `fees.funds-check.gas-from-receipts: true`; the node logged `using chain profile` with `source=file` |
| Driver | a script outside the repository: it waits until `n1` has a mined reveal, stops `n1`'s lottery (`lottery n1 off`) before the play check for the next round so that `n1` sends nothing in round k-1, sets `n1`'s balance with `anvil_setBalance` in round k-1's reveal phase and turns the lottery on again before round k-1's claim phase, where the play check for round k runs; then reads every `n1` transaction to the redistribution contract from anvil, `n1`'s `/redistributionstate`, and its log. `n2` keeps its 10 ETH. Every run ended with `down` |
| Run order | (i)+(ii) 1, (iii) 1 (not counted), (iv) 1, (i)+(ii) 2, (iii) 2, (iv) 2, (i)+(ii) 3, (iii) 3, (iv) 3, (iii) 4; a trial run with 120 slots before them sized the edit |

**Why the reveal uses 3.5 million gas and not 1.5 million.** On anvil the price was 1,500,000,014 wei: the boosted tip of 1.5 gwei dominates and the base fee is 7 wei (fee cap 1,500,000,028 wei on every lottery transaction). The spec's threshold of about 1,400,000 gas was calculated with the base fee only. With the tip dominating, a balance 2 % above the floor, 5,737,500,053,550,000 wei, less a commit of about 83,000 to 155,000 gas, covers a reveal whose gas limit × fee cap stays below it, that is a gas limit below about 3.7 million (calculated). A trial run with 120 slots gave a reveal of 2,977,146 gas and a gas limit of 3,959,604, too close to that limit; 150 slots gave 3,490,019 to 3,652,120 gas used and a gas limit of 4,656,187 to 4,689,574, whose admission need, about 7,000,000,000,000,000 wei, is above the balance left after the commit.

### Results

In every run the price P read from `minimumGasFunds` was 1,500,000,014 wei and the floor 5,625,000,052,500,000 wei; the balance set for (i), (iii) and (iv) was 5,737,500,053,550,000 wei, 2 % above the floor.

**Table: (i) and (ii), the change with the key on, one row per run**

| Run | First round with a mined reveal | `fundsCheckGas` then (commit, reveal, claim, perRound) | Requirement before (i), and against the floor | (i): round judged, committed, `insufficient funds to play` lines | (ii): balance set | (ii): round, commit and reveal mined (gas used) |
|---|---|---|---|---|---|---|
| 1 | 7 | 83,229, 3,490,019, 797,923, 4,371,171 | 33,331,447,811,093,510 wei, 5.93 × | 9, no, 2 | 33,998,076,767,315,380 | 11, yes (155,462 and 3,492,493; it also claimed, 798,656) |
| 2 | 7 | 83,229, 3,490,019, none, 3,823,248 | 28,674,360,267,627,360 wei, 5.10 × | 9, no, 2 | 29,247,847,472,979,907 | 11, yes (155,474 and 3,492,505) |
| 3 | 8 | 155,474, 3,492,481, 798,608, 4,446,563 | 33,349,222,811,259,410 wei, 5.93 × | 10, no, 2 | 34,016,207,267,484,598 | 12, yes (83,217 and 3,588,884; it also claimed, 797,118) |

The requirement before (i) is 5 × `perRound` × P to the wei in every run (for run 1 with the records of round 8: 5 × 4,444,193 × 1,500,000,014). The two `insufficient funds to play` lines of each run are the play checks for the judged round and the next one; in neither round did `n1` send a transaction. `fundsCheckGas` showed `active: true`.

**Table: (iii) `main` and (iv) the change with the key off, one row per run**

| Run | Build | First round with a mined reveal | Round judged: commit mined (gas used) | Balance after the commit | Reveal refused with `Insufficient funds for gas * price + value` (log lines) | Reveal mined | `isFrozen` one round later | `fundsCheckGas` |
|---|---|---|---|---|---|---|---|---|
| (iii) 2 | `main` | 3 | 5: yes (83,229) | 5,612,656,552,967,397 | yes (37) | no | true | not in `main`'s API |
| (iii) 3 | `main` | 3 | 5: yes (83,229) | 5,612,656,552,967,397 | yes (37) | no | true | not in `main`'s API |
| (iii) 4 | `main` | 3 | 5: yes (83,217) | 5,612,674,552,967,481 | yes (36) | no | true | not in `main`'s API |
| (iv) 1 | change, no profile | 3 | 5: yes (83,229) | 5,612,656,552,967,397 | yes (37) | no | true | `active: false`, 173,610, 3,652,120, none, 4,075,730 |
| (iv) 2 | change, no profile | 3 | 5: yes (83,229) | 5,612,656,552,967,397 | yes (37) | no | true | `active: false`, 173,622, 3,652,120, none, 4,075,742 |
| (iv) 3 | change, no profile | 3 | 5: yes (83,229) | 5,612,656,552,967,397 | yes (37) | no | true | `active: false`, 173,610, 3,652,120, none, 4,075,730 |

In (iii) and (iv), `minimumGasFunds` stayed at the floor, 5,625,000,052,500,000 wei, before and after round 3's records: with the key off, or on `main`, the records do not change the requirement. The reveal's gas limit in these runs was about 4.69 million (measured on `main` in run 1: 4,686,300 for a reveal of 3,493,934 gas), whose admission need at the fee cap of 1,500,000,028 wei is about 7,030,000,000,000,000 wei, above the balance after the commit. `n2` revealed and claimed in the judged round, and the claim froze `n1`.

**Spread.** Every valid run of a condition gave the same outcome. The gas used of the edited reveal was 3,490,019 to 3,652,120 over all runs, of the edited claim 797,118 to 798,656, of a commit 83,217 to 173,622 (the first commit in a round writes slots another commit later finds already written; not checked further).

**Restart (run 1 of (i)+(ii)).** `n1` was stopped and started again between rounds 9 and 10. `fundsCheckGas` was `{active: true, commit: 155,474, reveal: 3,490,796, claim: 797,923, perRound: 4,444,193, rounds: 5}` before and after.

**Run not counted.** (iii) 1, the first `main` run: `n1` played round 4, won it, and its claim (837,027 gas) was mined at phase block 78 of round 4, two blocks into the claim phase, after the play check for round 5 at the start of that phase had passed at a balance 2 % above the floor. It committed round 5 (91,153 gas) with 4,345,230,047,052,740 wei left; its reveal was refused with `Insufficient funds for gas * price + value` (read from its log; the driver's count of those lines was written after this run), and it was frozen. The outcome is the same as in the valid runs, but its balance at the reveal was lower than the condition says. See "Departures".

### How the columns were taken

- **Gas used, gas limit, fee cap, committed, revealed:** every transaction from `n1` to the redistribution contract, read from anvil's blocks and receipts after each step.
- **`fundsCheckGas`, `minimumGasFunds`, `isFrozen`:** `n1`'s `GET /redistributionstate`; "after the first round" is in the claim phase of the first round with a mined reveal of `n1`.
- **Insufficient-funds lines:** `n1`'s log, `insufficient funds to play in next round` (the play check) and `Insufficient funds for gas * price + value` (the endpoint's answer to a reveal).

## Departures

- **The reveal's size.** The spec asks for a reveal of about 1,500,000 gas or more. That threshold assumed the base fee dominates the price. On anvil the tip dominates, and a reveal of about 3.5 million gas was needed for (iii) to fail at a balance 2 % above the floor (see "Why the reveal uses 3.5 million gas"). The claim edit (20 slots) gives a claim of about 800,000 gas.
- **The key is on for `n1` only.** `n2` ran the same build with no profile in every run, kept 10 ETH, and was the node that claimed and froze `n1` in (iii) and (iv).
- **`lottery n1 off` in round k-1.** The first `main` run did not have it: `n1` won round k-1 and claimed it after the play check for round k had passed, so that claim spent from the balance the check had approved. Its reveal was still refused and its stake frozen, but the balance at the reveal was lower than the condition says, so the run is reported and not counted, and a fourth `main` run replaced it. From the first `off` run on, the driver turns `n1`'s lottery off before the play check for round k-1 and on again before the play check for round k. Run 1 of (i)+(ii) ran before that change: `n1` played round k-1 (round 8: commit 155,474 and reveal 3,490,796 gas mined) and did not win it, so nothing was spent between the play check and round k; it is counted.
- **The first round's gas in (iii).** `main` has no `fundsCheckGas`, and the driver read `n1`'s transactions from round k-1 on, where `n1` sent none; so the (iii) rows do not give the first round's gas used. The run not counted gives 91,153 for a commit and 3,493,934 for a reveal on `main`, the same edit.
- **"Before the first recorded round".** The driver did not read the API before the first round; with no record, the requirement is the floor by code and by test T1.
- **Tests in the internal test package.** The spec says the tests are in the external test package. T0 to T16 of `pkg/storageincentives` use the package's existing internal harness, which drives the commit, reveal and claim paths on fake contracts; T0b and T13 are external.
- **Three tests pass on `main`.** T5 (reverted receipt), T6 (zero hash) and T16 (receipt timeout) are marked "fails" in the spec. On `main` with the declarations only, nothing is ever recorded, so "nothing recorded" holds and they pass; they fail under their mutations on the change. T11 was changed to judge the floor with no records, which passes on `main` as the spec says.

## Still open

- **The Gnosis replay share is a lower bound.** A record stays until five newer ones of the same kind replace it, so a node that won once keeps its claim record for at least its next five wins. In a 100-round window only 273 of the 1,156 addresses that committed sent a claim. Over a longer history more nodes carry a claim record, and the share of node-rounds above the floor with the key on is higher than 1.2 % to 1.7 %. Not measured.
- **The 3,750,000-gas floor on Sepolia** still covers a commit and its reveal by the calculation in Part B. Whether a Sepolia node has failed a reveal for lack of funds since the fork was not checked. In the window right after the fork, 400 commits had 327 reveals; in the windows of December, 289 to 482 commits had 288 to 479. Why reveals were missing after the fork is not known from these data (they do not include reverted transactions).
- **Whether the gas of a call depends on its sender** (spec, Part A) was not separated from its position in the round.
- **The first round on a new gas schedule** is not covered by this change (spec, "Remaining risks").

Generated with help of AI.
