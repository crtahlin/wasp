# Pending transactions from a replaced history

Issue: [#985](https://github.com/crtahlin/wasp/issues/985). Found during the local test chain measurement of [#933](https://github.com/crtahlin/wasp/issues/933) ([#984](https://github.com/crtahlin/wasp/pull/984), `docs/experiments/stale-round-data/measurement.md` on branch `fix/933-stale-round-data`, scenario R). Related: [#934](https://github.com/crtahlin/wasp/issues/934) (the nonce floor, `docs/experiments/nonce-floor/spec.md`), [#819](https://github.com/crtahlin/wasp/issues/819) (the rule that keeps pending entries, `docs/experiments/send-everywhere/spec.md` part 3), [#912](https://github.com/crtahlin/wasp/issues/912).

Terms used below:

- A **history replacement** is a chain whose blocks and state are replaced by an older copy under the same chain ID: a testnet or local chain restarted from a saved state, or the harness's `fault stepback`. Account nonces go back with the state. A renumbering in which the contract state is kept, as Gnosis has said for its EEZ switch (`docs/operators/chain-switch.md`), is not one: block numbers change, account nonces continue.
- The **chain nonce** `C` is `NonceAt(sender, latest)`: the number of the node's transactions the endpoint has seen mined.
- The **pending nonce** `P` is `PendingNonceAt(sender)`: the chain nonce plus the node's transactions in that endpoint's pool that can be mined in order. A transaction in the pool with a missing nonce below it does not count in `P`.
- A **pending entry** is a state-store key `transaction_pending_<hash>` (`pkg/transaction/transaction.go:36`); the signed transaction itself is kept under a separate stored-transaction key that is never deleted.
- The **nonce floor** is the state-store key `transaction_nonce_floor` of #934: one above the highest nonce the node knows its own transactions used.
- A nonce `n` is **covered** when it is below `max(P, floor)`, or a pending entry is stored at `n`. The **first uncovered nonce** `g` is the lowest nonce at or above `max(P, floor)` with no pending entry. A pending entry **sits above a gap** when its nonce is above `g`. Nothing the node stores can be mined at `g`, so an entry above `g` can be mined only after some other transaction from the same account uses `g`.
- A node **owes a reveal** when its commit of the round is mined and the reveal is not (`docs/experiments/reveal-owed/spec.md`).

## Problem

After a history replacement, a node started once with `--resync` and `transaction-reset-nonce-floor` can sign every later transaction above its account's real nonce, so none of them is ever mined.

### What was observed (measured)

On the local test chain (`scripts/localchain/` as on branch `fix/933-stale-round-data`, anvil 1.5.1, 2 s blocks, 152-block rounds, 2 nodes), on `origin/main` at `b5e7b896a`: the chain was returned to a block saved in round 4 (`fault stepback`) during round 6's claim phase, and `n1` was stopped and started once with `--resync` and `transaction-reset-nonce-floor`. In 4 of 7 runs (runs 3 to 6) the node's next commit was sent and never mined:

- In runs 5 and 6, `eth_getTransactionCount` of `n1` read from anvil at the end of the run gave 8 and 9 for both `latest` and `pending`; the commit was signed with nonce 14 and 15. Runs 3 and 4 have no end-of-run nonce read (it was added to the driver after run 4).
- In runs 3 to 6, the proxy log shows a claim from the replaced history (nonces 12, 13, 13 and 14) that the node still had as a pending entry after the restart. The watchdog sent it again every few blocks and anvil answered `transaction already imported`.
- No `skipping round ... blocked` line appeared.
- In runs 4, 5 and 6, `n1` had won round 6 in the replaced history; in runs 1, 2 and 7, `n2` had won and the commit was mined. In run 3 the winner's claim had not been mined when the driver read the chain. That the claim in flight at the step back is what blocks the node is a reading of seven runs, not a tested cause.

### Why, from the code (`origin/main` at `b5e7b896a`)

Read from the code, not run:

1. **The next nonce counts every kept entry.** `nextNonce` (`pkg/transaction/transaction.go:780-811`) returns `max(P, floor, every kept pending nonce + 1)` (lines 802-805). The issue's reading is correct.
2. **An entry is kept unless its nonce is below the chain nonce.** `keptPending` (`pkg/transaction/pending.go:70-106`) reads `C` once (line 79), deletes every entry with a nonce below `C` after raising the floor (lines 89-101), and keeps every other entry, including one the endpoint does not know (comment at lines 61-69: "Nothing else removes a pending entry: no timer, no 'not found' answer"). The watchdog check applies the same rule (`pkg/transaction/watchdog.go:149-178`). An entry is also deleted when the send hook fails before the send (`transaction.go:549-554`). Nothing else deletes a pending entry.
3. **After the step back, the old claim's nonce is above `C` with a gap below it.** In run 5 the new history's chain nonce was 8 and the stored claim was at 13. The transactions at nonces 8 to 12 were mined in the replaced history only. Their entries were deleted when they were mined there (rule 2), and nothing else stores those nonces. So the claim's entry stays (13 is not below 8), counts in `nextNonce`, and every new transaction is signed at 14 or above. The account's next mined nonce must be 8, which the node never signs.
4. **The reset does not touch pending entries.** `transaction-reset-nonce-floor` (`cmd/bee/cmd/cmd.go:506`, passed as `transaction.WithResetNonceFloor` at `pkg/node/node.go:802`) runs `prepareFloor` (`pkg/transaction/noncefloor.go:79-108`): it deletes the floor and seeds it again from `C`. `NewService` then calls `waitForAllPendingTx` (`transaction.go:427-433`, `439-450`), which calls `keptPending` and starts a receipt wait for each kept entry. The issue's reading is correct: the floor was reset, and the entries were left as they were.
5. **`--resync` does not touch the transaction store.** In `NewBee` it rebuilds the postage batch store (`pkg/node/node.go:1393-1402`) and clears the storage lottery's highest head seen (`clearHighestHeadOnResync`, `node.go:851`, `2461-2476`). No transaction key is read or written. Confirmed from the code.
6. **The watchdog keeps the old claim alive and never marks it blocked.** An entry older than 12 blocks (`overdueBlocks`, `watchdog.go:25`) is sent again to every endpoint (`resendOverdue`, `watchdog.go:241-298`). Anvil's answer `transaction already imported` matches none of the texts in `answerTexts` (`pkg/transaction/sendanswer.go:99-116`; the accepted texts are `already known`, `known transaction`, `alreadyknown`), so `ClassifySendAnswer` (lines 122-148) gives `AnswerOther` for it, as a JSON-RPC error with no known text. `resendOverdue` then does nothing more: not accepted, not a used nonce, not a fee answer, not definite (lines 280-298). An entry is marked blocked only on a definite answer or at the fee raise limit, and the claim is self-replacing (`pkg/storageincentives/redistribution/redistribution.go:223`), so the watchdog never raises its fee either. `skipBehindBlockedNonce` (`pkg/storageincentives/agent.go:525-554`) asks `BlockedNonce`, which lists only blocked entries, so no `skipping round ... blocked` line appears. This explains the issue's last observation.
7. **The receipt wait never ends.** The monitor ends a watch as cancelled only when the nonce at a block `cancellationDepth` behind the head is above the watched nonce (`pkg/transaction/monitor.go:228-240`). With `C` = 8 below 13 it waits.

`transaction already imported` shows that anvil held the old claim in its pool (observed). The saved state was written before the claim was signed, so the claim reached the new chain's pool through a send after the step back: from the watchdog, of the old process before the stop or of the new one after the start (reasoned; which of the two was not recorded). Whether anvil's state file can carry a pool across a restart was not checked; here it cannot have carried the claim.

### How a stored entry relates to the new history

Read from the code, for an entry left from the replaced history:

| Entry's nonce on the new history | What happens on `main` | Blocks the next nonce? |
|---|---|---|
| Below `C` | `keptPending` or the watchdog deletes it and raises the floor to at most `C` (pending.go:89-101, watchdog.go:161-178) | No |
| From `C` up, with every nonce below it covered (no gap) | Kept, counts, the watchdog sends it again. The new chain can mine it at its nonce. This is the normal case of a transaction in flight, and also the case of an owed reveal sent just before the replacement when the commit is in the shared part of the history | No: the next nonce follows it, and the chain can mine both in order |
| Above a gap, the new chain's pool holds it | Kept, counts. The chain cannot mine it until another transaction from the account uses every nonce of the gap. The node never signs at a gap nonce, because `nextNonce` is above every kept entry | Yes, permanently. This is the observed case |
| Above a gap, the new chain does not know it | The same: `keptPending` keeps unknown entries on purpose (#819), and the watchdog sends its bytes to the new chain, which then holds it | Yes, permanently |

So the hash being known or unknown to the new chain does not decide anything in wasp: the watchdog puts an unknown entry into the new chain's pools itself. What decides it is the gap.

An entry above a gap could still be mined in two ways: someone sends transactions from the node's key with another tool at every gap nonce, or the node signs at those nonces. Neither happens on `main`.

**How often:** only after a history replacement that moves the account nonce back while a transaction of the node is in flight and at least one other transaction of the node was mined after the saved point. On Gnosis with state kept, nonces continue and the case does not arise (Assumption, from Gnosis's statement in `docs/operators/chain-switch.md`). On a reset testnet or local chain it arises whenever a transaction is in flight at the reset and the gap is not zero.

**Why it matters:** the operator runbook (`docs/operators/chain-switch.md`, "If block numbers did not continue", step 4) and the start-up refusal (`postageAheadOfHeadError`, `pkg/node/node.go:2449-2459`) name `transaction-reset-nonce-floor` as the recovery after a renumbering. In this case it is not enough: the node sends no commit, no reveal of a later commit, no withdrawal. After the reset, the floor warning of #934 stops (the floor is seeded at `C`), so the node shows no sign of the cause. There is no in-node recovery: the API's resend and cancel (`pkg/api/transaction.go:183`, `256`) sign at the stored entry's nonce, which is above the gap, and `bee db` has no command that deletes one key.

## Hypothesis

If the reset that the operator already uses for a replaced history also removes the pending entries that sit above a gap, and the lottery code is told that such a transaction will not be mined, then the node's next transaction is signed at the first uncovered nonce, which on the new history is the account's real next nonce, and it is mined. Entries without a gap below them stay, so a transaction in flight that the new history can still mine, such as an owed reveal whose commit is in the shared part of the history, is not lost.

## Options

| | What it does | Fixes the observed case | Risk | Effect on Gnosis without a history replacement |
|---|---|---|---|---|
| (a) The reset also removes entries above a gap | With `transaction-reset-nonce-floor`, at start, after the floor is seeded and before any receipt wait or watchdog check, remove every pending entry above `g`, computed from `max(C, P)` and the stored entries | Yes | If the endpoint lags at that start, `C` and `P` are too low, and entries that are still live can be removed. The node can then sign a new transaction at the nonce of a transaction that is still in a pool and later mined, which is the #934 defect in reverse. The reset already carries the same cost for the floor (its documentation says so). A removed transaction still held in some pool can be mined later, when the node's own sequence reaches its nonce; see Design, section 4 | None: the code runs only with the reset setting |
| (a') As (a), but remove an entry only when the chain does not know its hash | | No: in the observed runs anvil held the claim (`already imported`), and the watchdog puts any unknown entry into the new chain's pool itself | Lower than (a) for a lagging endpoint; but `not found` is also the normal answer from an endpoint that never saw a transaction, which is why #819 keeps unknown entries | None |
| (b) `nextNonce` never signs above a gap | Every send counts kept entries only up to the first uncovered nonce, and signs at `g` | Yes, without operator action | It changes the nonce choice on every send, always on. On Gnosis it differs from today whenever a kept entry sits above an uncovered nonce: an entry whose stored record cannot be read (`pending.go:84-87` leaves it out), or a transaction sent with the same key by another program and held by another endpoint. In those cases it signs at a nonce that may be in use, the #934 defect in reverse. The entries above the gap stay: the watchdog keeps sending them, and when the node's own sequence reaches their nonce, the stale transaction is mined there, executing an operation of the replaced history on the new one | Possible, in rare cases; hard to argue none |
| (c) A separate one-time setting that removes pending entries | As (a), under its own name | Yes | As (a) | None |
| (d) No code change, a documented manual recovery | The operator fills every gap nonce with transactions sent from the node's key by another tool, or deletes the state store | Only by hand | Exporting the key and signing by hand is error-prone. Deleting the state store also deletes the storage lottery's round data, so a reveal owed in the new history is lost and the stake frozen | None |

**Chosen: (a), without (a').** Reasons:

- The reset is already the operator's statement that the chain was replaced under the same chain ID; the node cannot tell that apart from a lagging endpoint at start (`docs/experiments/nonce-floor/spec.md`, section 4), and (a) asks for no second statement. The entries above a gap are left from the same event as the stale floor, and a reset that clears one and leaves the other is what the runbook already gets wrong.
- Rule 8 prefers no new setting, and a second setting for the same event invites an operator to apply half the recovery. (c) is rejected for that.
- (b) changes every send on every chain to fix a case that only an operator-confirmed event produces, and leaves the stale transactions to be mined later. Rejected.
- (a') does not fix the observed case. Rejected.
- (d) has no safe procedure. Rejected as the fix; the runbook keeps a short note for nodes on a build without the change (see "What the runbook should say").

## Design

All in `pkg/transaction`, plus documentation.

### 1. Removing entries above a gap at the reset

In `NewService` (`transaction.go:390-437`), between `prepareFloor` and `waitForAllPendingTx`, a new step runs **only when `WithResetNonceFloor(true)` is set**:

1. Read `C` (`NonceAt(latest)`) and `P` (`PendingNonceAt`). If either read fails, remove nothing, log a Warning (`transaction-reset-nonce-floor: the chain nonce could not be read; no pending transaction was removed`) and continue.
2. List the pending entries with their stored transactions (`pendingEntries`, `pending.go:118-137`). An entry whose stored transaction cannot be read is left alone, as today.
3. Compute `g`: start at `s = max(C, P)` and step up while a pending entry exists at the current nonce. Every entry at a nonce at or below `g` is kept. The floor is not part of `s` here: it was just seeded from `C`, so it adds nothing.
4. For each entry above `g`: mark its stored transaction `DroppedAtReset` (a new field of `StoredTransaction`, JSON `droppedAtReset`, omitted when false), then delete its pending entry, then call `t.watchdog.settled`. The floor is not raised for it: its nonce was not used.
5. Log one Warning per removed entry (`transaction-reset-nonce-floor: removed a pending transaction that cannot be mined on this chain: a nonce below it is used by no stored transaction`, with `tx`, `nonce`, `description`, `chain_nonce`, `pending_nonce`, `first_free_nonce`), and one Info line with the count, also when it is 0.

Entries below `C` are not touched by this step; `keptPending` in `waitForAllPendingTx` deletes them as today.

Order: marking before deleting means a crash between the two leaves a pending entry whose record is marked, which the next start with the setting removes again, and which, without the setting, `TransactionStatus` reports as cancelled (section 2) while the entry still counts as today. Neither sends anything.

Because the step runs before `waitForAllPendingTx` and before the watchdog starts, no receipt wait is started for a removed entry, and the restarted node never sends its bytes again.

### 2. What a removed transaction looks like to callers

A removed transaction's stored record stays, as every stored record does, because the lottery's round data refers to it by hash (`RevealTxs`, `pkg/storageincentives/revealer.go:731`).

- **`TransactionStatus`** (`transaction.go:955-992`): a receipt, when there is one, is still answered first (`TxMined` or `TxReverted`), so a removed transaction that was mined anyway is reported as mined. Otherwise, for a record marked `DroppedAtReset`, it answers `TxCancelled`, without asking the endpoint whether it holds the hash. Today it would answer `TxPending` when the pool holds it (lines 967-971), and the revealer and the commit and claim steps would then replace it at its own nonce (`revealer.go:760-766`, `pkg/storageincentives/phasetx.go:280-285`), which puts a new pending entry back above the gap. With `TxCancelled` they take their existing path for a used nonce: the revealer checks every listed reveal (`scanSent`, `phasetx.go:395-410`) and, when none is mined, signs a new reveal (`revealer.go:778-796`), which `nextNonce` now gives the first uncovered nonce.
- **`ReplaceTransaction`, `RebroadcastTransaction`, `ResendTransaction` and `CancelTransaction`** (`transaction.go:888`, `869`, `pkg/transaction/resend.go:42`, `transaction.go:1012`) refuse a hash marked `DroppedAtReset` with a new sentinel error, `ErrDroppedAtReset` (`transaction: removed by transaction-reset-nonce-floor`), and store and send nothing. That covers the API's resend and cancel too. Without it, a call on the old hash would sign at its nonce, above the gap, and store a new pending entry there.

**The owed-reveal path.** The cases, read from the code:

- The reveal in flight at the replacement, with its commit in the shared part of the history and no transaction of the node between them mined only in the replaced history: the reveal's nonce is `C`, there is no gap, the entry is kept and the reveal can be mined as today. This is the common case.
- The same, but a non-lottery transaction of the node was mined between the commit and the reveal in the replaced history only: the reveal sits above a gap and is removed. The revealer then sees `TxCancelled` and signs a new reveal at the first uncovered nonce. On `main` that reveal is replaced at its old nonce for the rest of the phase, is never mined, and the stake is frozen. Not measured here (see Measurement, "Not covered").
- A reveal whose commit exists only in the replaced history: nothing is owed in the new history. Whether the lottery then tries to reveal a stale commit is #933's subject, not this one.

### 3. A warning when an entry sits above a gap, without the reset

`nextNonce` already has `P`, the floor and the kept entries. After it has chosen the nonce exactly as today, it computes `g` from `max(P, floor)` and the kept nonces, with no further chain read, and, when any kept entry sits above `g`, logs a Warning (`a pending transaction sits above a nonce no stored transaction uses, so it cannot be mined until that nonce is used: if the chain was reset or replaced under the same chain ID, start once with transaction-reset-nonce-floor`, with `first_free_nonce`, `pending_nonce`, `floor`, and the lowest such entry's `tx`, `nonce` and `description`), once when the state starts and then at most every 10 minutes while it lasts, as the floor warning does (`noncefloor.go:122-136`). The chosen nonce does not change. This gives the operator the sign that `main` lacks after the floor reset, and names the recovery.

Including the floor in `max(P, floor)` keeps this warning quiet when an endpoint lags (#934): nonces below the floor are known to be used.

### 4. Remaining risks

- **A lagging endpoint at the reset.** If `C` and `P` are read from an endpoint behind the node's own transactions, entries that are live can sit above the computed `g` and be removed. The node then signs at a nonce that a removed transaction may still use. If that transaction is mined, the new one at the same nonce is refused (`nonce too low`) or replaces it in a pool; the caller of the new one sees `ErrTransactionCancelled`. For an owed reveal the revealer signs again at the next nonce within its phase (`revealer.go:778-796`). This is the same condition under which the reset already seeds the floor too low, and the setting's documentation (section "Configuration") is extended to say what it now also costs.
- **A removed transaction still held in a pool.** The node signs its new transactions from `g` up. When its sequence reaches a removed transaction's nonce, two things can happen: the removed one is already mined there (the pool promotes it as soon as the nonce below it is mined), and `P` then gives the node the next nonce; or the node signs at that nonce while the removed one waits, and an endpoint holding the removed one refuses the new one as an underpriced replacement unless its fee is at least 10% higher. In the second case the new transaction can lose its nonce to the old one, and its caller sees `ErrTransactionCancelled`. A removed transaction mined in the new history executes its operation of the replaced history: a lottery transaction for the wrong round reverts and costs its gas; a non-lottery transaction (a withdrawal, a deposit) runs again. A design that signs each new transaction at a removed nonce with a fee above the removed one's was considered and not chosen: it only helps when two of the node's transactions are sent within one block of each other, which no lottery step does, and it adds a second rule to every send.
- **Entries kept because they have no gap below them** are mined in the new history if the chain accepts them; that is today's behaviour, unchanged.

### 5. What does not change

- Without `transaction-reset-nonce-floor`, no entry is removed and no record is marked, so `TransactionStatus` and the four refusing calls behave as today for every hash. The warning of section 3 reads only values `nextNonce` already has and does not change the nonce. So with block numbers that only grow and no history replacement, every transaction signed and sent is the same as on `main`: the same nonce, the same fees, the same endpoints.
- With the setting on a chain that was not replaced, and an endpoint that is current, every stored entry is from `C` up with no gap (the node signs each new nonce at or above every kept entry plus one, and the chain mines in order), so nothing is removed. The start logs `removed 0`.
- `keptPending`, the watchdog's deletion rule, the floor, and replacements and cancellations of entries that were not removed are unchanged.
- No new chain read during normal operation; the reset step reads `C` and `P` once, at that start only.

### 6. Tests (written first; each must fail on `main` where marked)

In `pkg/transaction`, with the fake backend of the nonce floor tests (`noncefloor_test.go`), whose `NonceAt`, `PendingNonceAt` and `TransactionByHash` answers are set per test:

1. **The observed case.** Stored: a claim at nonce 13, not mined, pending; floor 14. Backend: `C` = `P` = 8, `TransactionByHash` knows the claim (a pool holds it). Start with the reset; the next send is signed with nonce 8. **Fails on `main`** (14).
2. **Unknown hash.** As 1, but the backend does not know the claim; next nonce 8. **Fails on `main`.**
3. **Only entries above the gap go.** Entries at 8, 9 and 11; `C` = `P` = 8. After the start with the reset, 8 and 9 are still pending, 11 is removed and marked, and the next send is 10. **Fails on `main`** (12).
4. **No reset, no change.** The store of test 3 without the reset: all three entries stay, the next send is 12, as on `main`. Passes on `main`; guards against acting without the setting.
5. **No gap: the in-flight reveal is kept.** One entry at 8, `C` = `P` = 8, with the reset: kept, a receipt wait is started for it, the next send is 9. Passes on `main`; guards the owed-reveal case.
6. **The pool's pending nonce covers.** `C` = 8, `P` = 10 (two transactions of the account in the pool that the node did not store), one entry at 10, with the reset: kept, next 11. Passes on `main`; kills a rule that starts the walk at `C` alone.
7. **Chain nonce unreadable at the reset.** `NonceAt` fails: nothing removed, the Warning is logged, the service starts.
8. **Status of a removed transaction.** After test 1's start: `TransactionStatus` of the claim is `TxCancelled`; with a receipt set on the backend it is `TxMined`. **Fails on `main`** (`TxPending`).
9. **Refusals.** After test 1's start: `ReplaceTransaction`, `RebroadcastTransaction`, `ResendTransaction` and `CancelTransaction` on the claim return `ErrDroppedAtReset`, and no new stored transaction or pending entry exists and the backend recorded no send. **Fails on `main`.**
10. **No resend after the start.** After test 1's start, a watchdog check with the claim older than 12 blocks sends nothing (a broadcasting fake records every send). **Fails on `main`** (it sends the claim).
11. **Order.** With a monitor that records every watch: no watch is registered for a removed entry; the record is marked before the pending entry is deleted (a recording store). **Fails on `main`** for the first part.
12. **The warning without the reset.** The store of test 1 without the reset: the next nonce is 14 (unchanged), the Warning of section 3 is logged once, again only after 10 minutes on a fake clock. With `P` below a floor that covers the gap (the #934 lag case: floor 13, entry at 13 removed, entry at 14, `P` = 12), no warning. **Fails on `main`** for the first part (no such line).

In `pkg/storageincentives`:

13. **The revealer signs a new reveal for a removed listed reveal.** A transaction service fake that answers `TxCancelled` for the listed reveal and no receipt: `revealStep` calls `contract.Reveal`, not `ReplaceTransaction`. If an existing test already covers the `TxCancelled` path with every listed reveal unmined, it is named in the pull request instead of adding one. Passes on `main` (the path exists); it pins the path section 2 relies on.

**Mutation table** (each mutation must make at least the named tests fail):

| Mutation | Tests that must fail |
|---|---|
| Remove the removal step | 1, 2, 3, 8, 9, 10, 11 |
| Run the removal without the reset setting | 4, 12 |
| Start the walk at `C` instead of `max(C, P)` | 6 |
| Remove every entry at or above `C` instead of above `g` | 3, 5 |
| Remove only entries whose hash the backend does not know | 1 |
| Run the removal after `waitForAllPendingTx` | 11 |
| Delete the pending entry without marking the record | 8, 9 |
| `TransactionStatus` ignores the mark | 8 |
| Remove the refusal from `ReplaceTransaction` (and, separately, from each of the other three) | 9 |
| Leave the floor out of the warning's start | 12 (second part) |
| Let the warning change the chosen nonce to `g` | 12 (first part) |

Each mutation is checked as `docs/agent-playbooks/experiment-lifecycle.md` asks: applied (file compared with the original), compiled, output read per mutation.

## Protocol impact

None. Nonces, the pending list and the state-store keys are between the node and the chain. No message format, protocol ID, overlay derivation or constant in `.github/protocol-freeze.lock` changes.

## Measurement

### Depends on #984

The steps use harness commands that exist only on branch `fix/933-stale-round-data` ([#984](https://github.com/crtahlin/wasp/pull/984)): `node stop`, `node start --resync --reset-nonce-floor`, `lottery NODE off`, `wait-block`, and the proxy's `sent` line, which records each passed-on `eth_sendRawTransaction` with the hash, the nonce and the method selector. **#984 must merge before this measurement runs**, and this branch is then brought up to date with `main`. Nothing here changes those commands.

The driver, a script outside the repository as in #934 and #933, also uses three plain JSON-RPC calls to anvil: `evm_setIntervalMining` with 0 to pause mining (as the #934 restart runs did), `eth_getRawTransactionByHash` to read a pooled transaction's signed bytes, and `eth_sendRawTransaction` to put them into the new chain. That anvil 1.5.1 answers `eth_getRawTransactionByHash` for a transaction in its pool is an assumption; the driver's first run checks it. If it does not, the harness addition is to write the raw bytes in the proxy's `sent` line, in this experiment's branch, with a unit test in `scripts/localchain/test_localchain.py`.

### Setup

Local test chain, `scripts/localchain/` with #984, anvil 1.5.1, 2 s blocks, 152-block rounds, 2 nodes, one endpoint per node through the proxy, `node/transaction` logging at `all` on `n1` through `/loggers` (for the `next nonce` debug line). Builds: `origin/main` at the time of the run, and the change merged with the same `main`, both `make binary REACHABILITY_OVERRIDE_PUBLIC=true`; one build for both nodes in each run. Every run starts a new chain. The run order alternates the builds. Host checks as `docs/agent-playbooks/local-test-chain.md` says; no other chain runs at the same time.

### Steps (one run)

1. Both nodes play rounds 3 and 4. In round 4's reveal phase, after both reveals are mined: `fault save s`, and the driver reads `n1`'s account nonce from anvil (`a`).
2. `lottery n2 off`. From round 5, `n1` is the only player, so its reveal is the round's truth and it wins the claim.
3. Round 5 in the replaced history: `n1`'s commit (nonce `a`) and reveal (`a + 1`) are mined.
4. In round 5's claim phase, as soon as the proxy shows `n1`'s claim sent, the driver pauses mining, confirms from anvil that the claim (nonce `a + 2`) has no receipt, and reads its signed bytes.
5. `fault stepback s`. Anvil starts again from the saved block, in round 4, with mining at 2 s. The driver sends the claim's bytes to the new anvil and records the answer. This puts the new chain in the state observed in #933 runs 3 to 6 (a pool holding a transaction above a gap) on both builds, whichever process would have sent it.
6. `node stop n1`, then `node start n1 --resync --reset-nonce-floor`.
7. The run continues to the end of round 7 of the new history.

### Recorded per run

From the chain (anvil directly): every transaction from `n1` from the step back on, with nonce, block and receipt status; whether the old claim's bytes were mined in the new history, and at which nonce; `eth_getTransactionCount` of `n1` (`latest` and `pending`) at the end. From `n1`'s log: the `next nonce` lines, the removal lines (change only), the warning of section 3, `skipping round` lines. From `/redistributionstate`: `isFrozen`, polled by the harness.

### Pass condition

On the change, in each of three valid runs:

- the start logs the old claim removed (nonce `a + 2`, first free nonce `a`), and removes nothing else;
- `n1`'s commit of round 5 in the new history is signed with nonce `a` and mined in its commit phase;
- its reveal of round 5 (owed once the commit is mined) is signed with `a + 1` and mined in its reveal phase;
- `n1` is not frozen at any poll, and commits again in round 6 or 7.

On `main`, three valid runs, expected in each (recorded as found if not): the commit is signed above `a + 2` and not mined, as in #933 runs 3 to 6.

A run is valid when step 4 caught the claim unmined and step 5's send was accepted by the new anvil. A run in which `n1` sent no claim in round 5 is stopped and repeated, and reported.

### Negative result

Any of these on the change: a new transaction signed above the first uncovered nonce; a removed entry that was at or below it; the commit or the reveal of round 5 not mined for a reason in the nonce path (signed at a wrong nonce, refused as `nonce too low` or as an underpriced replacement); the node frozen. A reveal not mined for a reason outside the nonce path (for example #933's stale round data) is recorded with its cause and does not count as a pass.

What the old claim's bytes do afterwards is recorded, not judged: by section 4 they are expected to be mined at `a + 2` right after the reveal, and to revert.

### Not covered on this setup

- The removed owed reveal (section 2, second case) needs a non-lottery transaction mined between the commit and the reveal in the replaced history only. It is covered by tests 8 and 13, not by a run.
- A lagging endpoint at the reset (section 4) is not run.

### Unchanged behaviour

The bench-1 testnet node (Sepolia, no chain profile), `origin/main` against the change, as for #934: three non-lottery sends per build through the API, each waited for until mined, `node/transaction` at `all`. For every send, the `next nonce` line's `nonce` equals its `pending_nonce`, and the warning of section 3 does not appear. The node is not started with the reset there: the change acts only with it, and the unit tests 3 to 6 cover its behaviour on a chain that was not replaced.

## Rollout and rollback

Nothing to turn on. The new behaviour runs only at a start with `transaction-reset-nonce-floor`, which an operator already sets for one start after a history replacement and then removes.

Rollback: an earlier build ignores the `droppedAtReset` field (unknown JSON fields are ignored when the record is read). The removed pending entries stay removed, so an earlier build no longer counts them, which is the intended state; `TransactionStatus` on such a hash then asks the endpoint again, as on `main`.

## Upstream portability

Bee `v2.8.3`, the base in `.upstream-base`, and `v2.8.4`, the latest release, choose the nonce the same way: `PendingNonceAt` minus one, raised to every listed pending transaction's nonce, plus one (`pkg/transaction/transaction.go:386-408` in v2.8.3, `597-622` in v2.8.4). The difference is in which entries stay listed. Bee's `filterPendingTransactions` (`transaction.go:461-491` in v2.8.3; the same code at `682` in v2.8.4) asks `TransactionByHash` for each entry and deletes it when the endpoint answers not found or not pending. So in Bee, after a history replacement, an old entry the new chain does not know is deleted at the next send, and only an entry that the new chain's pool holds stays listed and leaves the gap. Bee has no watchdog that sends stored transactions again (`waitForPendingTx`, `transaction.go:234` in v2.8.3, only waits for the receipt), so the new pool holds the old transaction only if something else put it there. Read from the code; not run on a stock node, and not tagged `affects-upstream` (rule 11): the case in Bee is narrower, and whether a pool keeps such a transaction across a real history replacement is not measured.

A port to Bee needs no floor and no reset setting: the same gap walk could run in `filterPendingTransactions`, but there it would act on every send, which is option (b) with its risks. Bee's own design would rather add a one-time start action that removes listed entries above a gap.

## Configuration

No new setting. The existing one-time start action `transaction-reset-nonce-floor` (default `false`) gains a second effect, and its documentation (`cmd/bee/cmd/cmd.go:506`, `docs/DIFFERENCES.md`) is extended:

- **Setting it** now also removes, at that start, every stored pending transaction that cannot be mined because a nonce below it is used by no stored transaction, and logs each one. Cost: if the endpoint lags at that start, live pending transactions can be removed as well, and the node can then sign a new transaction at a nonce that one of them later uses; the new one is then cancelled. That is in addition to the floor being seeded too low, which the documentation already names.
- **Leaving it set** repeats both effects at every start.
- It costs other nodes nothing.

## Documentation in the same pull request

- **`docs/DIFFERENCES.md`:** the `transaction-reset-nonce-floor` row (the settings table) gains the removal and its cost; the nonce floor row in the behaviour table says the reset also removes pending transactions above a gap; the logs-and-metrics row lists the new Warning and Info lines of sections 1 and 3. Both lines at the top are updated (rule 13).
- **`docs/operators/chain-switch.md`, "If block numbers did not continue", step 4:** start once with `transaction-reset-nonce-floor` when the node warns either that the endpoint's pending nonce is below the floor, or that a pending transaction sits above a nonce no stored transaction uses; the reset now also removes such transactions and logs each one; read the removal lines, and expect none on a chain whose state was kept, such as Gnosis by its own statement. For a node on a build without this change, the only recovery is to fill each gap nonce with a transaction from the node's key sent by another tool, and the runbook says that deleting the state store loses the round data an owed reveal needs.
- **`postageAheadOfHeadError`** (`pkg/node/node.go:2449-2459`): its last sentence names the reset for the floor; it adds "and for pending transactions left from the old chain".
- **`docs/experiments/INDEX.md`:** the ledger row after the merge.

Generated with help of AI.
