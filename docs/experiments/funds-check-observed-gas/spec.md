# A funds check from the gas the node's own lottery transactions used

Issue: [#910](https://github.com/crtahlin/wasp/issues/910). Part of [#900](https://github.com/crtahlin/wasp/issues/900), work item W1 of `docs/experiments/chain-readiness/proposal.md`. Related: [#541](https://github.com/crtahlin/wasp/issues/541) (Glamsterdam state-gas costs, measured on Sepolia), [#850](https://github.com/crtahlin/wasp/issues/850) (the price side of the same check), [#905](https://github.com/crtahlin/wasp/issues/905) (fee parameters per chain), [#911](https://github.com/crtahlin/wasp/issues/911) (Sepolia gas measurements after Glamsterdam), `docs/experiments/chain-profile/spec.md` section 10.2 (an earlier outline of this change, corrected below).

Code references are to `origin/main` at `e88036997`.

Terms used below:
- The **funds check** is `HasEnoughFundsToPlay`: before a round, the node compares its native-token balance with a **required balance** and does not play the round when the balance is not above it.
- A **lottery transaction** is one of the node's own commit, reveal or claim transactions to the redistribution contract. The three are called **kinds**.
- **Gas used** is the `gasUsed` field of a transaction's receipt: the gas the transaction consumed after refunds. It is not the **gas limit**, the most gas the transaction may consume, which the node sets when signing.
- The **price** P is the fee per gas the check multiplies by. Today it is the suggested fee cap: two times the latest base fee plus the tip.
- **State gas** is the higher cost that EIP-8037 (part of Ethereum's Glamsterdam upgrade) charges for creating state, for example writing a storage slot that was zero.
- The **floor** is today's required balance, 15 × 250,000 gas × P = 3,750,000 × P (`minTxCountToCover × avgTxGas × P`). With the change, the requirement is never below it.
- Each claim below is labelled: **measured** (with where), **calculated** (from what), **read from code** (with file and line), or **assumption**.

## Problem

### How the funds check works today (read from code)

- `minTxCountToCover = 15` (`pkg/storageincentives/agent.go:55`) and `avgTxGas = 250_000` (`agent.go:58`).
- `HasEnoughFundsToPlay` (`agent.go:1540-1562`) reads the balance (`:1541`), takes the suggested fee cap and tip with the 50 % lottery boost (`:1546`, `redistribution.BoostTipPercent`), raises the fee cap by however much the history tip raises the tip (`:1554-1556`), and returns `required = 250,000 × price × 15` (`:1558-1559`). The node plays only when `balance > required` (`:1561`, `Cmp(...) >= 1`).
- It is called before each round in the sample handler (`agent.go:1193`). On `false` the node logs `insufficient funds to play in next round`, increments the counter `insufficient_funds_to_play` (`metrics.go:98-103`) and skips the round (`agent.go:1196-1199`).
- `GET /redistributionstate` calls it too and shows the result as `minimumGasFunds` and `hasSufficientFunds` (`pkg/api/redistribution.go:66`, `:78-79`; schema `openapi/SwarmCommon.yaml:1142`).

So the required balance is always `3,750,000 gas × price`, whatever the contracts consume.

The issue cites `agent.go:43`, `:46` and `:1009-1031`. Those were correct when it was filed; on `e88036997` the same code is at the lines above.

### Where the node's own receipts are seen (read from code)

Every lottery transaction is sent through `sendAndWait` (`pkg/storageincentives/redistribution/redistribution.go:339-374`), which waits for the receipt (`:365`), checks only `receipt.Status` (`:370`), and discards the receipt. The node then records the transaction in three places, each with the hash of a mined transaction whose receipt has status 1:

| Kind | Where the mined hash is known | Records today |
|---|---|---|
| Commit | `Agent.commit`, after `sendInPhase` returns (`agent.go:1399-1423`); zero hash when the contract confirmed an existing commit (`AlreadyCommitted`) at its gas estimate | `a.state.AddFee(ctx, txHash)` at `agent.go:1422` |
| Reveal | `Revealer.revealed` (`revealer.go:1124-1133`), reached from a mined listed reveal (`:902`, `:939`, `:1117`) or a completed send (`:992`); zero hash for `AlreadyRevealed` (`:1005`) | `r.state.AddFee(ctx, txHash)` at `revealer.go:1128` |
| Claim | `handleClaim`, after `a.claim` returns without error (`agent.go:974-1006`) | `a.state.AddFee(ctx, txHash)` at `agent.go:1006` |

`AddFee` (`pkg/storageincentives/redistributionstate.go:451-462`) asks `TransactionFee` (`pkg/transaction/transaction.go:1132-1138`) and adds the answer to `Status.Fees`. **No per-kind gas figure is kept anywhere.**

Whether `Status.Fees` counts the fee paid or the maximum cost is [#1020](https://github.com/crtahlin/wasp/issues/1020); it does not affect the funds check and is not changed here.

### What a lottery transaction's gas limit is (read from code)

The commit, reveal and claim requests set `MinEstimatedGasLimit: 800_000` (`redistribution.go:165`, `:189`, `:213`). `prepareTransaction` takes the estimate plus 33 % (`GasBufferPercent`, `transaction.go:121`, applied at `:721`), and at least 800,000 (`:724-726`). The fee cap is at least 4 × base fee plus the tip (`RevealBaseFeeMultiple`, `redistribution.go:30`).

### What changes under Glamsterdam

From #541 (EIP-8037 as cited there; the EIP values are "not yet final"):

- A new storage slot goes from 20,000 to 97,920 gas, +77,920 per slot written from zero (calculated from the EIP table quoted in #541).
- **Measured** on Sepolia after the fork, 3 runs of 3 (#541 comments of 2026-10-06 and 2026-10-07): a chequebook deployment used 623,827 gas, 4.4 times its 141,893 before the fork; a first token deposit 131,239 against 48,835; a withdrawal 157,402 against 67,182. This also shows that receipt `gasUsed` includes the new state gas.
- **Not measured:** how much the commit, reveal and claim grow. Commit and reveal each add an entry to a per-round list in the contract (`currentCommits`, cited in `docs/experiments/stale-round-data/spec.md` and `docs/experiments/reveal-owed/spec.md`), and the claim reads those lists. How many storage slots each call writes from zero was not counted for this spec (assumption that it is at least one per call). Each fresh slot adds 77,920 gas, so a call that writes four fresh slots grows by about 312,000 gas (calculated, the four is an assumption for scale).
- Gnosis Chain adopts Ethereum's EIPs at a date not announced. The Swarm testnet runs on Sepolia, where Glamsterdam has been active since 2026-10-06 (#541).

### What the node uses on Gnosis today

The lottery fee-pricing replay uses medians of 160,000 (commit), 200,000 (reveal) and 450,000 (claim) gas used, "from the redistribution contract's transactions over two rounds" (`docs/experiments/lottery-fee-pricing/replay/main.go:112-114`). These are model inputs from two rounds, not a measurement for this issue. If they hold, one round costs 810,000 gas when the node wins and 360,000 when it does not (calculated), against the 750,000 per round that 15 × 250,000 corresponds to for five rounds.

### Why it matters

The commit spends from the balance the check approved; the reveal must still be sent afterwards. If the gas of commit plus reveal rises above what the balance covers, the reveal is refused by the endpoint and the missed reveal freezes the stake. An endpoint's transaction pool accepts a transaction only when the balance covers gas limit × fee cap plus value; this amount is called the **admission need** below (stated in #850; the usual execution-client rule, not checked per client). Today's check leaves a margin for this on Gnosis: 3,750,000 gas at 2 × base fee + tip, against one reveal's admission need of at least 800,000 gas at 4 × base fee + tip (calculated: 7.5 M × base fee against 3.2 M × base fee for the base-fee part). That margin is fixed, and a large enough increase in gas used removes it. When the real gas is below the fixed figure, the check is only stricter than needed, which is today's state.

## Hypothesis

If the node remembers the gas its own recent commits, reveals and claims used, from their receipts, and, where the chain profile turns it on, the check requires the larger of today's figure and five rounds of that gas, then:

1. on a chain whose gas schedule or contract makes the lottery more expensive, a node with the key on stops starting rounds it cannot finish after it has seen one round's real gas, instead of committing and then failing its reveal;
2. with the key on, the required balance is never lower than today's, and equals today's for a node whose commit plus reveal plus claim stays at or below 750,000 gas per round;
3. with no profile and in the `gnosis` preset the key is off, so a Gnosis node decides exactly as today. The records are still collected and shown, so an operator, and Part A of the measurement, can see what the check would require.

What this does not cover: the very first round on a new gas schedule (no receipt from it yet), and a claim on a node that has never won (no claim receipt). Both keep today's fixed figure for the missing part. See "Remaining risks".

## Options

**A. The last value per kind** (the issue's text, and chain-profile spec section 10.2). One number per kind, replaced by each new receipt. Simple. Claim gas varies between rounds with the number of reveals and the proofs (assumption: the claim loops over the round's reveals; its calldata is 4,036 to 4,324 bytes, measured on Gnosis on 2026-12-11, chain-profile spec section 11), and the commit and reveal may cost more or less depending on what the round's lists already hold (assumption). A cheap round after an expensive one lowers the requirement for the next round, which can be the expensive one again.

**B. The highest of the last N per kind.** Keep the gas used of the last N mined transactions of each kind and use the highest of them. A cheap round does not erase an expensive one until N newer ones have been seen. Costs N numbers per kind in the state store.

**C. Estimate the next round's gas with `eth_estimateGas` before the round.** Not possible: outside its phase a commit, reveal or claim estimate reverts (the contract checks the phase), and a reveal or claim cannot be simulated before the commit exists.

**D. Read other nodes' lottery transactions from the chain.** Gives a claim figure before this node has won. Costs a block or log scan per round against the RPC providers, and depends on transaction shapes the node does not control. Larger than the problem.

**E. Use the gas limit the node sent instead of the gas used.** Each lottery transaction is sent with at least 800,000 (read from code, above), so five rounds would be at least 12,000,000 gas, 3.2 times today's (calculated). That changes behaviour on Gnosis for every node, which rule 8's "defaults equal today" excludes.

**Chosen: B, with N = 5.** It follows the issue's intent, adds one small persisted record, and is robust to the round-to-round variation that A is not. N = 5 is a compiled-in constant, not a setting: it only decides how long an expensive receipt is remembered, and nothing measured says another value is better (rule 8). The fallback for a kind with no record is today's 250,000, so a node that has not played is exactly where it is today. Whether the check uses the records at all is the chain-profile key of section 4, off by default.

## Design

### 1. The record

A new state-store key `redistribution_gas_used`, separate from `redistribution_state`. It holds:

```json
{
  "chainId": 100,
  "commit": [{"round": 330001, "gas": 160123}, ...],
  "reveal": [...],
  "claim":  [...]
}
```

At most 5 entries per kind, newest last; adding a sixth drops the oldest.

**Why a separate key, against chain-profile spec section 10.2.** That section placed the values in the persisted status. `chainstate.go:16-20` records why `redistribution_chain` is its own key: an older release decodes the status, drops the fields it does not know, and saves it again. A separate key survives a downgrade and a re-upgrade, and an older build never reads it. It also carries its own chain ID without touching the status format.

**Per chain.** `chainId` is the chain the node runs on (`chainID` in `pkg/node/node.go:794`, passed to the state at construction). On load, a record whose `chainId` differs from the node's is ignored, and the first new receipt replaces it. One Info line when that happens: `funds check: gas records from another chain ignored`, with both chain IDs. A missing key, or one that does not decode, gives an empty record; the second logs a Warning once. Neither is an error: the check then uses today's figure.

**Not per contract.** At a contract switch (#947), the records of the old contract stay until five receipts of the new one have pushed them out. If the new contract costs less, the requirement stays higher for up to five rounds of that kind, which is safe. If it costs more, the first round on it uses the old figures or the floor, the same exposure as the first round after a gas-schedule change. Filtering by contract would add a contract field and a lookup to every check for no change in that exposure.

**Writes.** One `Put` (not a synced write) after each recorded receipt. Losing the last record in a crash only means the next check uses the records before it.

### 2. Which receipts count

At each of the three sites in the table above, next to `AddFee`, the state calls `RecordGas(ctx, kind, round, txHash)`, which:

- skips a zero hash (the `AlreadyCommitted` and `AlreadyRevealed` paths, where the node sent nothing that was mined);
- reads the receipt through a narrow `receiptReader` interface (`TransactionReceipt(ctx, hash)`), satisfied by the chain backend the node already passes around (`pkg/transaction/backend.go:72` uses the same call);
- records `receipt.GasUsed` only when `receipt.Status == 1`. A reverted receipt is not recorded: a revert stops early and says nothing about what a successful call costs;
- ignores a receipt whose round is already held for that kind. `revealed()` is reached from several paths (`revealer.go:902`, `:939`, `:992`, `:1117`), so the same round can be reported twice, and a duplicate would push an older entry out early;
- reads the receipt with its own timeout, `gasRecordTimeout` = 5 s (the same value as the history-tip read, `historyTipTimeout`), so a slow endpoint cannot delay the work that follows the record call on the same path, such as the next reveal step or the end of the claim handler;
- on any read error or timeout, records nothing and logs at Debug. The round is not affected.

This adds one `eth_getTransactionReceipt` per mined lottery transaction, at most three per round (read from code: one per site). Passing the receipt out of `sendAndWait` instead would avoid it, but would change the `Contract` interface and every test double; one call per transaction is cheaper than that change.

Not recorded: cancellations of late commits (`cancelLateCommit`, `revealer.go:1090-1110`) and of blocking transactions, which are zero-value transfers and never reach `AddFee`; reveals sent by the join-early drain (`joinearly_drain.go`), which go to another contract and only once.

### 3. The formula

```
rounds     = minTxCountToCover / 3                    (= 5, integer division)
gas(kind)  = highest gas of the kind's records, or avgTxGas (250,000) with none
per round  = gas(commit) + gas(reveal) + gas(claim)
required   = max(minTxCountToCover × avgTxGas, rounds × per round) × P
```

P is unchanged: today's fee cap with the history tip (`agent.go:1546-1556`). `rounds × per round` equals `minTxCountToCover × avgTxGas` when nothing is recorded, so the `max` is reached by both terms in that case.

**No extra margin.** The five-round count is itself the margin: a single round needs at most a fifth of the required gas, and P is a fee cap, at least twice the base fee, while a transaction pays the base fee plus its tip (read from code, `pkg/transaction/wrapped/fee.go`). Adding a percentage on top would raise the requirement on Gnosis with no measurement behind it.

**Admission of the next send is covered.** A lottery send needs `gas limit × fee cap` in the balance. With gas limit = 1.33 × estimate and fee cap = 4 × base fee + tip, a reveal whose estimate is E needs 5.32 E × base fee + 1.33 E × tip. The required balance is at least 5 × E × (2 × base fee + tip) = 10 E × base fee + 5 E × tip (calculated, under the assumption that the estimate is close to the gas used). So the check stays above one send's admission need when gas rises.

**Combination with #850.** #850 asks whether P should use 4 × base fee, as the lottery sends do. It changes P only. The combined formula is the one above with #850's P. The two can land in either order, and neither test set depends on the other's P.

**Combination with #905.** #905 will make 15 and 250,000 the chain-profile parameters `fees.funds-check.transactions` and `fees.funds-check.gas-each`. With them, `rounds = transactions / 3` and the fallback per kind is `gas-each`. Integer division counts only whole rounds: a value that is not a multiple of 3 rounds down. Until #905 lands, the compiled-in constants are used. #910 does not wait for #905 (section 4).

### 4. The switch, and what changes on Gnosis

**The key.** `fees.funds-check.gas-from-receipts`, a boolean in the chain profile, the name chain-profile spec section 10.2 gave it. The profile already has a partial `fees` block: `rawFees` with `minimum-tip` and `gas.fallback` (`pkg/chainprofile/file.go:139-142`), and `Fees` notes "#905 adds the rest" (`pkg/chainprofile/profile.go:208`). #910 adds `FundsCheck *rawFundsCheck` to `rawFees`, with one field, `GasFromReceipts *bool` (`yaml:"gas-from-receipts"`), and the matching field in `Fees`. #905 later adds `transactions` and `gas-each` to the same struct. The file is parsed with `yaml.UnmarshalStrict` (`file.go:144-153`), so a key is either known or refused; adding a key leaves every file that was valid before valid. So #910 does not depend on #905, and the chain-profile spec's implementation order is changed to match.

| Profile | Value | Why |
|---|---|---|
| no profile | `false` | the epic's constraint: defaults keep today's Gnosis behaviour |
| `gnosis` | `false` | same |
| `gnosis-eez` | `false` | no measurement of gas on that chain exists |
| `sepolia` | `false` until Part B | Part B measures commit, reveal and claim gas after Glamsterdam; turning it on is a later, separate change gated on that measurement |
| `ethereum` | `false` until measured | same shape: measure first, then change the preset (rule 8) |

**Records are collected in every case.** Sections 1 and 2 run whatever the key says: the receipt read costs at most three RPC calls per round, and the records make `fundsCheckGas` (section 5) and Part A of the measurement useful on a node with the key off. Only the formula of section 3 depends on the key. With the key off, `required = minTxCountToCover × avgTxGas × P`, today's formula, unchanged.

**What changes on Gnosis.**

- **By default: nothing.** No profile, or the `gnosis` preset, leaves the key off. The required balance is today's 3,750,000 × P in every case. The only visible difference is the new `fundsCheckGas` object in `GET /redistributionstate`, with `active: false`.
- **With the key turned on by the operator:**
  - a node that has not played, or whose records are low, has exactly today's requirement. Before a claim is recorded, the claim counts as 250,000, so the requirement rises only when the highest commit plus the highest reveal of the last five exceeds 500,000 gas (calculated: 750,000 − 250,000). With the replay's medians (160,000 + 200,000 = 360,000) it does not;
  - a node that has won at least once in its last five claims has a higher requirement when its highest commit, reveal and claim of the last five add up to more than 750,000. With the replay's medians that sum is 810,000, so the requirement is 4,050,000 × P instead of 3,750,000 × P, **8 % higher** (calculated from model inputs over two rounds; Part A gives the real figure). **Corrected after measurement** (`measurement.md`, Part A): the measured claim median is 462,286 to 477,115, so with the measured medians the sum is 820,012 to 834,853 and the requirement 9.3 % to 11.3 % higher (calculated). The formula takes the highest of the last five, not the median: replaying each node's own receipts, the requirement was higher in 1.2 % to 1.7 % of node-rounds, a lower bound, by 12 % to 13 % (median) and at most 18 % (measured);
  - the requirement is never lower than today's;
  - a node whose balance lies between today's requirement and the new one skips a round it plays today. It logs the same `insufficient funds to play in next round` line and increments the same counter; the API shows `hasSufficientFunds: false` and the higher `minimumGasFunds`.

**Rule 8: what each value of the key costs.**

| Value | What it costs |
|---|---|
| `true` | more skipped rounds when the balance is near the requirement. On Gnosis, about 8 % more balance is needed after a win (calculated from the replay's medians; **corrected after measurement**: 12 % to 13 % more in the median and at most 18 %, in 1.2 % to 1.7 % of node-rounds, a lower bound, replayed from measured receipts, `measurement.md`, Part A), and a node in that gap skips rounds that, when it does not win, would cost it only 360,000 gas (calculated) |
| `false` | on a chain whose gas is above what the fixed figure assumes, as after Glamsterdam, the node can start a round it cannot finish. If commit plus reveal exceed the balance, the reveal is refused and the missed reveal freezes the stake. If commit and reveal are mined but the claim is not affordable, the node loses that round's reward |

None of this costs other nodes anything. The receipt reads cost the RPC provider at most three calls per round, with the key on or off.

**An owed reveal is never held back by the check.** `HasEnoughFundsToPlay` is called only before the commit, in the sample handler (`agent.go:1193`), and by the API (`pkg/api/redistribution.go:66`). The reveal path (`Revealer.Reveal` and `revealStep`, `revealer.go:852-1000`) and the claim path (`handleClaim`, `agent.go:885-1008`) never call it (read from code: those are its only two callers). So a node with the key on whose requirement rises above its balance after a commit, for example because that commit recorded a high gas figure, still sends its reveal. Test T14 and a mutation guard this.

**N = 5 is compiled in, not a setting.** Raising it would keep an expensive round in the requirement for longer; lowering it would let a cheap round lower the requirement sooner. No measurement says another value is better.

### 5. API

`GET /redistributionstate` gains one object:

```json
"fundsCheckGas": {"active": false, "commit": 160123, "reveal": 201456, "claim": 0, "perRound": 611579, "rounds": 5}
```

`commit`, `reveal` and `claim` are the highest recorded gas used of the last five, 0 when none is recorded; `perRound` is the sum used by the formula, with 250,000 for each kind with no record; `rounds` is the multiplier; `active` is the value of `gas-from-receipts`. The figures are shown with the key off too, so an operator can see what turning it on would require. `minimumGasFunds` keeps its meaning (the required balance in wei) and its name; with the key on, its value is the formula's. The field is additive, so the API version takes a minor increase (`openapi/Swarm.yaml:4`, and the schema in `openapi/SwarmCommon.yaml:1140`).

The name differs from chain-profile spec section 10.2's `lastGasUsed`, because the values are the highest of five, not the last.

### 6. Remaining risks

- **With the key off** (the default everywhere until a measurement changes a preset), none of the protection applies: the node behaves as today, with the exposure described in the rule 8 table of section 4.
- **The first round after a gas increase** runs on old records or on the floor. It is the round that records the new gas. If the increase is large enough that the floor does not cover commit plus reveal, that round can still fail its reveal. Only a figure from outside the node closes this, for example option D, or a per-chain `gas-each` value, which #905 owns and this spec does not decide.
- **A claim before the first win** counts as 250,000. A claim that fails for lack of funds loses that round's reward but does not freeze the stake: the contract freezes commits without a reveal (`docs/experiments/reveal-owed/spec.md`, "a commit without a reveal freezes the stake"); nothing is owed after a reveal.
- **Price changes between the check and the reveal** are outside this change; P is today's.

### 7. What does not change

`AddFee` and `Status.Fees`; the gas limit and fee cap of every lottery send; the price side of the check; every other caller of the state; the wire.

### 8. Tests (written first; each must fail on `main` where marked)

Package `storageincentives`, external test package, with the existing transaction and backend mocks. T1 to T13 run with the key on, except where marked; T0b is in `pkg/chainprofile`. P is fixed in each test through the mock backend's `SuggestedFeeAndTip` and a history tip equal to the tip.

| # | Test | Expected | On `main` |
|---|---|---|---|
| T0 | Key off (no profile), records commit 400,000, reveal 500,000, claim 900,000 | `minimumGasFunds` = 3,750,000 × P; `fundsCheckGas.active` false and the records shown | does not compile on main (records cannot be written); a guard of today's default after the change |
| T0b | `gnosis` preset and no profile | `gas-from-receipts` is `false` | **fails** (no such key on main) |
| T1 | Key on, no record | `minimumGasFunds` = 3,750,000 × P | passes (guards today's value) |
| T2 | Records commit 160,000, reveal 200,000, claim 300,000 | 3,750,000 × P (5 × 660,000 = 3,300,000 is below the floor) | passes (guard) |
| T3 | Records commit 400,000, reveal 500,000, claim 900,000 | 9,000,000 × P | **fails** (main gives 3,750,000 × P; on main the record call does not compile) |
| T3b | Only a commit of 700,000 recorded | 5 × (700,000 + 250,000 + 250,000) × P = 6,000,000 × P | **fails** |
| T4 | Claims 900,000 then four of 300,000; then a fifth 300,000 | first 5 × (250,000 + 250,000 + 900,000) × P = 7,000,000 × P; after the sixth claim the 900,000 is dropped, and the requirement is 5 × (250,000 + 250,000 + 300,000) × P = 4,000,000 × P, still above the floor | **fails** |
| T5 | A receipt with status 0 | nothing recorded | **fails** |
| T6 | Zero hash (`AlreadyCommitted`, `AlreadyRevealed`) | nothing recorded, no receipt read | **fails** |
| T7 | Records written, a new state built on the same store | same requirement as before the restart | **fails** |
| T8 | Stored `chainId` 11155111, node on chain 100 | floor; one Info line; a new receipt replaces the record | **fails** |
| T9 | Key holds bytes that do not decode | floor; one Warning; no error from the check | **fails** |
| T10 | Receipt read returns an error | nothing recorded; the commit, reveal or claim path returns as today | **fails** |
| T11 | Balance exactly equal to the requirement | `hasSufficientFunds` false | passes (guards `>`) |
| T12a/b/c | Commit, reveal and claim paths with a mock receipt of 400,000 gas used, key **off** | the record of that kind holds 400,000 after the path returns (records are collected with the key off) | **fails** |
| T13 | `GET /redistributionstate` with records | `fundsCheckGas` as in section 5, `minimumGasFunds` from the formula | **fails** |
| T14 | Key on; a commit is mined and its record raises the requirement above the balance; reveal phase | the reveal is sent and mined; no funds check runs on the reveal path | does not compile on main (no key, no records); a guard after the change |
| T15 | The same reveal reported twice for one round (two `revealed()` paths) | one entry for that round; the four older entries stay | **fails** |
| T16 | Receipt read that does not answer within `gasRecordTimeout` | the record call returns after the timeout; nothing recorded; the reveal step returns | **fails** |

**Mutation table.** Each mutation is applied by hand, checked to compile, and checked to be in the file before the tests run (experiment-lifecycle, "Mutation checks that actually prove something").

| Mutation | Caught by |
|---|---|
| Ignore the key (always use the records) | T0 |
| Default the key to `true` in the `gnosis` preset or with no profile | T0b, T0 |
| Collect records only when the key is on | T12a/b/c |
| Remove the `max` with the floor (observed gas only) | T2 |
| Use the last record instead of the highest | T4 |
| Never drop records beyond five | T4 (second step) |
| Fallback for an empty kind 0 instead of 250,000 | T3b |
| Record reverted receipts | T5 |
| Read the receipt for a zero hash | T6 |
| Keep records in memory only | T7 |
| Skip the chain-ID comparison | T8 |
| Return the decode error from the check | T9 |
| Remove the record call at the commit site / reveal site / claim site | T12a / T12b / T12c, one each |
| `rounds` = 1 instead of `minTxCountToCover / 3` | T3 |
| Compare with `>=` instead of `>` | T11 |
| Leave `fundsCheckGas` unset in the handler | T13 |
| Call `HasEnoughFundsToPlay` in the reveal step and skip the reveal when it is false | T14 |
| Record a round already held for the kind | T15 |
| Read the receipt with the caller's context, without the timeout | T16 |

## Protocol impact

None. The check reads the node's own balance, its own receipts and its own state store. No peer message, protocol ID, overlay derivation or constant fingerprinted in `.github/protocol-freeze.lock` changes. The node sends the same transactions with the same gas limits and fees; with the key on, it only decides differently, in some cases, whether to start a round; with the key off it decides as today. Calls to the redistribution contract are unchanged.

## Measurement

Nothing here runs on `bench-1`: its mainnet and testnet nodes are in use by others. All chain data below is read-only and public.

### Part A: gas used on Gnosis, read-only (what turning the key on would do there)

A script reads the receipts of commit, reveal and claim transactions to the Gnosis redistribution contract over at least 100 consecutive rounds, in **three windows on different days** (rule 7: three runs, with the spread). It reports, per kind: count, median, 90th percentile, maximum. Then, for each node address seen, the formula of section 3 replayed over its own receipts in order, giving the fraction of that node's rounds in which the new requirement exceeds today's, and by how much.

Recorded in `measurement.md` as aggregates only: no node addresses, no transaction hashes of other operators (rule 10). The contract address is in the compiled-in configuration already and may be named.

Pass for "Gnosis behaviour as described in section 4": the reported distributions agree with the replay's medians within the spread, and the fraction of rounds where the requirement would rise with the key on is stated. If the medians disagree, the measured figures replace the replay's in section 4 and the 8 % is recomputed from them, in the results pull request. The default stays off whatever the figures; they tell an operator what turning the key on costs.

**Why public chain data and not `mainnet-canary`.** The issue planned this measurement on `mainnet-canary`. Public receipts replace it: they cover every node's commits, reveals and claims on the contract, which is several transactions in every round, where one node is selected in about 5.7 % of rounds (measured earlier on the `bench-1` testnet node, not on Gnosis); reading them needs no node and takes nothing from the bench machines, which are in use by others; and the gas a call uses depends on the contract state of the round and the call's input, not on which node sent it (assumption, checked by comparing commits and reveals of the same round in Part A).

### Part B: gas used on Sepolia after Glamsterdam, read-only

The same script against the Swarm testnet's redistribution contract on Sepolia, three windows after 2026-10-06. This gives the first real figure for commit, reveal and claim under state gas, which #911 also asks for. Reported against Part A per kind: the ratio post-fork Sepolia to Gnosis, and whether the per-round sum exceeds 750,000.

Part B is the gate for turning the key on in the `sepolia` preset. That preset change is a later, separate pull request with Part B's figures in its description; it is not part of this change. The same applies to `ethereum`, with figures from that chain.

### Part C: the change on a local test chain (shows it works)

`scripts/localchain/` (`docs/agent-playbooks/local-test-chain.md`), two nodes, default 1 s blocks and 152-block rounds.

1. **Raising the gas.** First check whether the installed anvil can run with EIP-8037 (`anvil --hardfork` with an Amsterdam fork name). The anvil 1.5.1 installed on 2026-12-21 (built 2025-12-22) lists only `prague` and older in its help text; that list is given as examples, so support is not established either way. If it cannot, the harness applies a contract patch that writes a fixed number of fresh storage slots in `reveal()` and `claim()`, so that each uses a known, larger amount of gas. That needs a harness option to accept a build that does not reproduce the image's bytecode (step 4 of "How the contracts are built" stops on that today); the option is part of the measurement pull request, not of this change.
2. **Conditions,** three runs each:
   - The contract patch is sized so that the reveal's gas estimate E_r is about 1,500,000 or more. Below about 1,400,000 the failure in (iii) cannot happen (calculated: at a balance just above the floor, 7,500,000 × base fee, less a commit of about 160,000 × base fee already paid, covers a reveal's admission need of 1.33 × E_r × 4 × base fee while E_r is below about 1,380,000, tips ignored). A gas limit of 1.33 × 1,500,000 = 2,000,000 fits in the 17,000,000 block gas limit.
   - (i) change build with `gas-from-receipts: true` in a file profile, after one round has been recorded, balance set with `anvil_setBalance` just above the floor: the requirement is five rounds of the recorded gas, far above the balance, so the node logs `insufficient funds to play in next round` and does not commit;
   - (ii) change build with the key on, balance just above it: the node commits, reveals, and claims when selected;
   - (iii) `main` build, the same balance just above the floor: it passes today's check and commits; its reveal is refused with `insufficient funds` and the stake is frozen. That shows the failure this change prevents. If it is not refused, the 1,400,000 calculation above is wrong, and (iii) is reported as not shown with the figures.
3. Recorded per run: the receipts' gas used per kind, `fundsCheckGas` and `minimumGasFunds` from the API before and after the first recorded round, the balance, and whether the node played.
4. One run also restarts the node between rounds and checks that `fundsCheckGas` is unchanged afterwards.
5. (iv) change build with the key off (no profile), same balance as (i), three runs: it commits, as `main` does, and `fundsCheckGas` shows the records with `active: false`. Its reveal then fails as in (iii); that is the default's documented cost (section 4).

### Negative result

- **Part A shows no Gnosis node whose per-round sum exceeds 750,000:** the change does nothing on Gnosis today. That is not a failure: its purpose is a chain with higher gas. Reported as such.
- **Part B also shows per-round sums below 750,000 on Sepolia after Glamsterdam:** the fixed figure still covers the known chains. The `sepolia` preset keeps the key off, and the evidence is kept for a later chain.
- **Part C (i) plays, or (ii) skips, or (iv) skips:** the change does not do what it claims. Not merged.

## Rollout and rollback

After the upgrade, every node collects records and shows them in the API; none changes its decision, because the key is off with no profile and in every preset. An operator turns it on with `fees.funds-check.gas-from-receipts: true` in a file profile (chain-profile spec section 2) and restarts. Turning it off again is the same edit; the records stay and are used again if it is turned back on.

Rollback: install the previous build. It never reads `redistribution_gas_used`, so the key is ignored and stays; `fundsCheckGas` disappears from the API; `minimumGasFunds` is 3,750,000 × P, as it is with the key off. **Remove `gas-from-receipts` from the profile file before installing an older build.** An older build parses the file strictly and refuses an unknown key, so with the key present it does not start (the refusal waits until any owed reveal is sent, chain-profile spec section 12). A later upgrade on the same chain reads the key again, which is still valid. Deleting the key by hand is never needed.

## Upstream portability

Checked with `git show`:

- `upstream/v2.8.3`: `minTxCountToCover = 15` and `avgTxGas = 250_000` at `pkg/storageincentives/agent.go:43`, `:46`; `HasEnoughFundsToPlay` at `:641-656` with the same product; `AddFee` at `:326`, `:401`, `:554`.
- `upstream/v2.8.5`: the same constants at `agent.go:44`, `:47`; `HasEnoughFundsToPlay` at `:658-678`, with the same product. Its price is either `SuggestFeeHistory` with a configured fee priority or `SuggestedFeeAndTip` (`:664-669`), which differs from wasp's price side but not from the gas side this spec changes. `AddFee` at `:331`, `:408`, `:567`.
- Both: lottery requests with `MinEstimatedGasLimit: 800_000` (`redistribution.go:114`, `:137`, `:160` in v2.8.3; `:115`, `:139`, `:163` in v2.8.5).

What Ethersphere would need: the new key, one record call at each of its three `AddFee` sites, the formula in `HasEnoughFundsToPlay`, and the API field. Upstream sends each lottery transaction once and waits for it, so the hash at its `AddFee` sites is the mined one, as here.

**Not tagged `affects-upstream`.** The fixed figure is not shown to be wrong on any chain Bee runs on: on Gnosis it is above the replay's medians. Part B is the evidence that would justify the tag: if the Swarm testnet's commit plus reveal on Sepolia after Glamsterdam needs more than today's requirement covers, upstream testnet nodes can pass the check and fail their reveal.

## Configuration

One new chain-profile key, `fees.funds-check.gas-from-receipts`, default `false` with no profile and in every preset (section 4 has the table and what each value costs). It is not a command-line flag: like the rest of `fees.*`, it is set in the chain profile. Turning it on in a preset is a separate later change, gated on a measurement of that chain (Part B for `sepolia`). `minTxCountToCover` and `avgTxGas` remain the floor; #905 makes them profile parameters and owns any per-chain value of `gas-each`; #910 does not wait for it. N = 5 is compiled in.

## Documentation in the same pull request

- `docs/DIFFERENCES.md`: a new row, "Balance check before a storage-lottery round": Bee requires 15 × 250,000 gas at the price; wasp shows, as `fundsCheckGas`, the highest gas used of the node's last five commits, reveals and claims, per chain; with `fees.funds-check.gas-from-receipts: true` in the chain profile (default `false`), it requires the larger of Bee's figure and five rounds of that gas; `main` in the *In wasp* column; no wire change.
- `docs/operators/chain-switch.md:211-215` says the node computes `minimumGasFunds` "as 15 transactions of 250,000 gas at the current fee (Code)". Kept as the default, with a sentence on the key, the formula it turns on, and the note that after a chain switch the records of the old chain are ignored.
- `openapi/SwarmCommon.yaml`: `fundsCheckGas` in `RedistributionStatusResponse`; `minimumGasFunds`' description names both formulas.
- The chain-profile configuration reference: the key, its default, and the cost table.
- `docs/experiments/chain-profile/spec.md`, changed in this spec's own commit: the summary row on #910 and item 8 of "Implementation order" no longer order #910 after #905.
- `docs/experiments/chain-profile/spec.md` section 10.2: a note that this spec refines its outline (separate state-store key, highest of five, records collected with the key off, `fundsCheckGas`); the key name and its `false` default are kept.

## Corrections to earlier documents

- Issue #910 cites `agent.go:43`, `:46`, `:1009-1031`, `:716` and `redistributionstate.go:237-247`. On `e88036997` these are `agent.go:55`, `:58`, `:1540-1562`, `:1193` and `redistributionstate.go:451-462`.
- Chain-profile spec section 10.2 places the records in the persisted status ("It is not a separate state-store key"). This spec uses a separate key, for the downgrade reason `chainstate.go:16-20` gives. It also keeps the last value per kind; this spec keeps the highest of five. Its key `gas-from-receipts`, default `false`, is kept.

## Open questions

1. With Part A's figures, should the `gnosis` preset ever turn the key on, for example once Gnosis adopts Glamsterdam? That is a later preset change with its own measurement, not part of this change.
2. Per-chain values of `gas-each`, which would cover the first round after a gas increase, belong to #905 and are not decided here.

Generated with help of AI.
