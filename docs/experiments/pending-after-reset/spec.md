# Pending transactions from a replaced history

Issue: [#985](https://github.com/crtahlin/wasp/issues/985). Found during the local test chain measurement of [#933](https://github.com/crtahlin/wasp/issues/933) ([#984](https://github.com/crtahlin/wasp/pull/984), `docs/experiments/stale-round-data/measurement.md` on branch `fix/933-stale-round-data`, scenario R). Related: [#934](https://github.com/crtahlin/wasp/issues/934) (the nonce floor, `docs/experiments/nonce-floor/spec.md`), [#819](https://github.com/crtahlin/wasp/issues/819) (the rule that keeps pending entries, `docs/experiments/send-everywhere/spec.md` part 3), [#912](https://github.com/crtahlin/wasp/issues/912).

Terms used below:

- A **history replacement** is a chain whose blocks and state are replaced by an older copy under the same chain ID: a testnet or local chain restarted from a saved state, or the harness's `fault stepback`. Account nonces go back with the state. A renumbering in which the contract state is kept, as Gnosis has said for its EEZ switch (`docs/operators/chain-switch.md`), is not one: block numbers change, account nonces continue.
- The **chain nonce** `C` is `NonceAt(sender, latest)`: the number of the node's transactions the endpoint has seen mined.
- The **pending nonce** `P` is `PendingNonceAt(sender)`: the chain nonce plus the node's transactions in that endpoint's pool that can be mined in order. A transaction in the pool with a missing nonce below it does not count in `P`.
- A **pending entry** is a state-store key `transaction_pending_<hash>` (`pkg/transaction/transaction.go:36`). The signed transaction itself is kept under a separate **stored record** that is never deleted.
- The **nonce floor** is the state-store key `transaction_nonce_floor` of #934: one above the highest nonce the node knows its own transactions used.
- A nonce `n` is **covered** when it is below `max(P, floor)`, or a pending entry is stored at `n`. The **first free nonce** `g` is the lowest nonce at or above `max(P, floor)` with no pending entry; the logs call it `first_free_nonce`. A pending entry **sits above a gap** when its nonce is above `g`. Nothing the node stores can be mined at `g`, so a transaction above `g` can be mined only after some other transaction from the same account uses `g`.
- A transaction is **unconfirmed** when it was sent and no receipt for it has been seen.
- A node **owes a reveal** when its commit of the round is mined and the reveal is not (`docs/experiments/reveal-owed/spec.md`).

## Problem

After a history replacement, a node started once with `--resync` and `transaction-reset-nonce-floor` can sign every later transaction above its account's real nonce, so none of them is ever mined.

### What was observed (measured)

On the local test chain (`scripts/localchain/` as on branch `fix/933-stale-round-data`, anvil 1.5.1, 2 s blocks, 152-block rounds, 2 nodes), on `origin/main` at `b5e7b896a`: the chain was returned to a block saved in round 4 (`fault stepback`) during round 6's claim phase, and `n1` was then stopped and started once with `--resync` and `transaction-reset-nonce-floor`. In 4 of 7 runs (runs 3 to 6) the node's next commit was sent and never mined:

- In runs 5 and 6, `eth_getTransactionCount` of `n1` read from anvil at the end of the run gave 8 and 9 for both `latest` and `pending`; the commit was signed with nonce 14 and 15. Runs 3 and 4 have no end-of-run nonce read (it was added to the driver after run 4).
- In runs 3 to 6, the proxy log shows a claim from the replaced history (nonces 12, 13, 13 and 14) that the node still had as a pending entry after the restart. The watchdog sent it again every few blocks and anvil answered `transaction already imported`.
- No `skipping round ... blocked` line appeared.
- In runs 4, 5 and 6, `n1` had won round 6 in the replaced history; in runs 1, 2 and 7, `n2` had won and the commit was mined. In run 3 the winner's claim had not been mined when the driver read the chain. That the claim unconfirmed at the step back is what blocks the node is a reading of seven runs, not a tested cause.

### Why, from the code (`origin/main` at `b5e7b896a`)

Read from the code, not run:

1. **The next nonce counts every kept entry.** `nextNonce` (`pkg/transaction/transaction.go:780-811`) returns `max(P, floor, every kept pending nonce + 1)` (lines 802-805). The issue's reading is correct.
2. **An entry is kept unless its nonce is below the chain nonce.** `keptPending` (`pkg/transaction/pending.go:70-106`) reads `C` once (line 79), deletes every entry with a nonce below `C` after raising the floor (lines 89-101), and keeps every other entry, including one the endpoint does not know (comment at lines 61-69: "Nothing else removes a pending entry: no timer, no 'not found' answer"). The watchdog check applies the same rule (`pkg/transaction/watchdog.go:149-178`). An entry is also deleted when the send hook fails before the send (`transaction.go:549-554`). Nothing else deletes a pending entry.
3. **After the step back, the old claim's nonce is above `C` with a gap below it.** In run 5 the new history's chain nonce was 8 and the stored claim was at 13. The transactions at nonces 8 to 12 were mined in the replaced history only. Their entries were deleted when they were mined there (rule 2), and nothing else stores those nonces. So the claim's entry stays (13 is not below 8), counts in `nextNonce`, and every new transaction is signed at 14 or above. The account's next mined nonce must be 8, which the node never signs.
4. **The reset does not touch pending entries.** `transaction-reset-nonce-floor` (`cmd/bee/cmd/cmd.go:506`, passed as `transaction.WithResetNonceFloor` at `pkg/node/node.go:802`) runs `prepareFloor` (`pkg/transaction/noncefloor.go:79-108`): it deletes the floor and seeds it again from `C`. `NewService` then calls `waitForAllPendingTx` (`transaction.go:427-433`, `439-450`), which calls `keptPending` and starts a receipt wait for each kept entry. The issue's reading is correct: the floor was reset, and the entries were left as they were.
5. **`--resync` does not touch the transaction store.** In `NewBee` it rebuilds the postage batch store (`pkg/node/node.go:1393-1402`) and clears the storage lottery's highest head seen (`clearHighestHeadOnResync`, `node.go:851`, `2461-2476`). No transaction key is read or written. Confirmed from the code.
6. **The watchdog keeps sending the old claim and never marks it blocked.** An entry older than 12 blocks (`overdueBlocks`, `watchdog.go:25`) is sent again to every endpoint (`resendOverdue`, `watchdog.go:241-298`). Anvil's answer `transaction already imported` matches none of the texts in `answerTexts` (`pkg/transaction/sendanswer.go:99-116`; the accepted texts are `already known`, `known transaction`, `alreadyknown`), so `ClassifySendAnswer` (lines 122-148) gives `AnswerOther` for it, as a JSON-RPC error with no known text. `resendOverdue` then does nothing more: not accepted, not a used nonce, not a fee answer, not definite (lines 280-298). An entry is marked blocked only on a definite answer or at the fee raise limit (`watchdog.go:296`, `324`), and the claim replaces its own fees (`SelfReplacing`, `pkg/storageincentives/redistribution/redistribution.go:223`), so the watchdog never raises its fee either. `skipBehindBlockedNonce` (`pkg/storageincentives/agent.go:525-554`) asks `BlockedNonce`, which lists only blocked entries, so no `skipping round ... blocked` line appears. This explains the issue's last observation.
7. **The receipt wait never ends.** The monitor ends a watch as cancelled only when the nonce at a block `cancellationDepth` behind the head is above the watched nonce (`pkg/transaction/monitor.go:228-240`). With `C` = 8 below 13 it waits.

`transaction already imported` shows that anvil held the old claim in its pool (observed). The saved state was written before the claim was signed, so the claim reached the new chain's pool through a send after the step back: from the watchdog, of the old process before the stop or of the new one after the start (reasoned; which of the two was not recorded). Whether anvil's state file can carry a pool across a restart was not checked; here it cannot have carried the claim.

### How a stored transaction relates to the new history

Read from the code, for a transaction left from the replaced history:

| Stored transaction on the new history | What happens on `main` | Blocks the next nonce? |
|---|---|---|
| Pending entry, nonce below `C` | `keptPending` or the watchdog deletes it and raises the floor to at most `C` (pending.go:89-101, watchdog.go:161-178) | No |
| Pending entry from `C` up, every nonce below it covered (no gap) | Kept, counts, the watchdog sends it again. The new chain can mine it at its nonce. This is the normal case of an unconfirmed transaction, and also the case of an owed reveal sent just before the replacement when the commit is in the shared part of the history | No: the next nonce follows it, and the chain can mine both in order |
| Pending entry above a gap, the new chain's pool holds it | Kept, counts. The chain cannot mine it until another transaction from the account uses every nonce of the gap. The node never signs at a gap nonce, because `nextNonce` is above every kept entry | Yes, permanently. This is the observed case |
| Pending entry above a gap, the new chain does not know it | The same: `keptPending` keeps unknown entries on purpose (#819), and the watchdog sends its bytes to the new chain, which then holds it | Yes, permanently |
| No pending entry (it was mined in the replaced history and deleted then), nonce at or above `C`, hash still listed in the lottery's round data | `TransactionStatus` finds no receipt and no transaction, and `C` is not above its nonce, so it answers `TxNotFound` (`transaction.go:955-992`). The revealer then rebroadcasts the bytes or calls `ReplaceTransaction` (`pkg/storageincentives/revealer.go:767-777`), which signs at the stored nonce and stores a new pending entry there (`transaction.go:888-942`) | Yes, when its nonce is above a gap: the replacement recreates the observed state |

So whether the new chain knows the hash does not decide anything in wasp: the watchdog puts an unknown pending transaction into the new chain's pools itself. What decides it is the gap. The last row matters because it is a way back into the same state after any fix that only looks at pending entries.

On `main`, a transaction above a gap can be mined only if someone sends transactions from the node's key with another tool at every gap nonce. The node never does. In particular, a non-lottery transaction of the replaced history (a withdrawal, a deposit) that sits above a gap can never run on the new history on `main`.

**How often:** only after a history replacement that moves the account nonce back while a transaction of the node is unconfirmed, or while round data lists one, and at least one other transaction of the node was mined after the saved point. On Gnosis with state kept, nonces continue and the case does not arise (Assumption, from Gnosis's statement in `docs/operators/chain-switch.md`). On a reset testnet or local chain it arises whenever a transaction is unconfirmed at the reset and the gap is not zero.

**Why it matters:** the operator runbook (`docs/operators/chain-switch.md`, "If block numbers did not continue", step 4) and the start-up refusal (`postageAheadOfHeadError`, `pkg/node/node.go:2449-2459`) name `transaction-reset-nonce-floor` as the recovery after a renumbering. In this case it is not enough: the node sends no commit, no reveal of a later commit, no withdrawal. After the reset, the floor warning of #934 stops (the floor is seeded at `C`), so the node shows no sign of the cause. There is no in-node recovery: the API's cancel (`pkg/api/transaction.go:276`) signs a zero-value transfer at the stored nonce, which is above the gap; the API's resend (`pkg/api/transaction.go:205`, `ResendTransaction`, `pkg/transaction/resend.go:38-42`) sends the stored bytes unchanged, which only puts them back into a pool; and `bee db` has no command that deletes one key.

## Hypothesis

If the reset that the operator already uses for a replaced history also removes the pending entries that sit above a gap, marks every stored transaction at or above the first free nonce as not to be used again, and replaces each removed transaction in the pools with a transfer that does nothing, then the node's next transaction is signed at the first free nonce, which on the new history is the account's real next nonce, and it is mined. Entries without a gap below them stay, so an unconfirmed transaction that the new history can still mine, such as an owed reveal whose commit is in the shared part of the history, is not lost.

## Options

| | What it does | Fixes the observed case | Risk | Effect on Gnosis without a history replacement |
|---|---|---|---|---|
| (a) The reset also removes entries above a gap | With `transaction-reset-nonce-floor`, at start, after the floor is seeded and before any receipt wait or watchdog check, remove every pending entry above `g`, computed from `max(C, P)` and the stored entries | Yes | If the endpoint lags at that start, `C` and `P` are too low, and entries that are still live can be removed. The node can then sign a new transaction at the nonce of a removed transaction that is still in a pool and later mined, so the new one is cancelled. The reset already has the same cost for the floor (its documentation says so). A removed transaction that a pool still holds becomes executable once the node's own sequence reaches its nonce; see Design, section 4 | None: the code runs only with the reset setting |
| (a') As (a), but remove an entry only when the chain does not know its hash | | No: in the observed runs anvil held the claim (`already imported`), and the watchdog puts any unknown entry into the new chain's pool itself | Lower than (a) for a lagging endpoint; but `not found` is also the normal answer from an endpoint that never saw a transaction, which is why #819 keeps unknown entries | None |
| (b) `nextNonce` never signs above a gap | Every send counts kept entries only up to the first free nonce, and signs at `g` | Yes, without operator action | It changes the nonce choice on every send, always on. On Gnosis it differs from today whenever a kept entry sits above a nonce that is not covered: an entry whose stored record cannot be read (`pending.go:84-87` leaves it out), or a transaction sent with the same key by another program and held by another endpoint. In those cases it signs at a nonce that may be in use, and the new transaction is refused or cancelled when the other one is mined. Like (a), it makes stale transactions executable once the gap is filled; unlike (a), it has no single point at which to replace them | Possible, in the rare cases above |
| (c) A separate one-time setting that removes pending entries | As (a), under its own name | Yes | As (a) | None |
| (d) No code change, a documented manual recovery | The operator fills every gap nonce with transactions sent from the node's key by another tool, or deletes the state store | Only by hand | Exporting the key and signing by hand is error-prone. Deleting the state store also deletes the storage lottery's round data, so a reveal owed in the new history is lost and the stake frozen | None |

**Chosen: (a), without (a').** Reasons:

- The reset is already the operator's statement that the chain was replaced under the same chain ID; the node cannot tell that apart from a lagging endpoint at start (`docs/experiments/nonce-floor/spec.md`, section 4), and (a) asks for no second statement. The entries above a gap are left from the same event as the stale floor, and a reset that clears one and leaves the other is what the runbook already gets wrong.
- Rule 8 prefers no new setting, and a second setting for the same event invites an operator to apply half the recovery. (c) is rejected for that.
- (b) changes the nonce choice on every send on every chain, to fix a case that only an operator-confirmed event produces. Rejected for that reason. Both (a) and (b) make a stale transaction executable once the node fills the gap below it; (a) can answer that at the one moment it acts (section 1, step 6), (b) cannot.
- (a') does not fix the observed case. Rejected.
- (d) has no safe procedure. Rejected as the fix; the runbook keeps a short note for nodes on a build without the change (see "Documentation in the same pull request").

**Stated plainly:** on `main` a transaction above a gap, lottery or not, can never be mined. Removing its pending entry, by (a) or (b), lets the node fill the gap, after which any pool that still holds the old transaction can mine it at its nonce. A withdrawal or deposit of the replaced history would then run on the new one. That is why the design replaces each removed transaction (section 1, step 6).

## Design

All in `pkg/transaction`, plus the API's status for one new error and documentation.

### 1. What the reset does to stored transactions

In `NewService` (`transaction.go:390-437`), between `prepareFloor` and `waitForAllPendingTx`, a new step runs **only when `WithResetNonceFloor(true)` is set**:

1. Read `C` (`NonceAt(latest)`) and `P` (`PendingNonceAt`). If either read fails, change nothing, log a Warning (`transaction-reset-nonce-floor: the chain nonce could not be read; no pending transaction was removed`) and continue.
2. List the pending entries with their stored transactions (`pendingEntries`, `pending.go:118-137`). An entry whose stored transaction cannot be read is left alone, as today.
3. Compute `g`: start at `s = max(C, P)` and step up while a pending entry exists at the current nonce. Every pending entry at a nonce below `g` is kept. The floor is not part of `s` here: it was just seeded from `C`, so it adds nothing.
4. **Mark.** Set `DroppedAtReset` (a new field of `StoredTransaction`, JSON `droppedAtReset`, omitted when false) on every stored record whose nonce is at or above `g` and which is not a kept pending entry. That is each pending entry above `g`, and each record without a pending entry at or above `g`: a transaction mined in the replaced history only, whose hash the lottery's round data may still list (the last row of the table above). The records are found by one pass over the stored-transaction keys, as `storedAtNonce` does (`pending.go:290-306`); this pass runs once, at that start. A record below `g` is not marked: below `max(C, P)` its nonce is used or held in order on the new chain, and the records in `[max(C, P), g)` are kept pending entries.
5. **Remove.** For each pending entry above `g`: delete the pending entry, then call `t.watchdog.settled`. The floor is not raised for it: its nonce was not used on this chain.
6. **Replace in the pools.** For each nonce of a removed pending entry, sign a zero-value transfer to the node's own address at that nonce, priced with `CancellationFees` (`pkg/transaction/cancelreveal.go:59`) against the newest stored transaction at that nonce (`newestPerNonce`, `pending.go:143-172`), so its fee cap and tip are each at least that transaction's plus `ReplacementBumpPercent` (12, `transaction.go:55`). Store its record with `Replaces` set, `CancelReason` `reset` and `DroppedAtReset` set, **without** a pending entry, and send it once to every endpoint (`broadcast`). A send error is logged and not repeated. Because it has no pending entry, it does not count in `nextNonce`, no receipt wait is started, and the watchdog never sends it again. An endpoint that still holds the removed transaction replaces it with this transfer (reasoning: go-ethereum's pool accepts a replacement at the same nonce whose fees are at least 10% higher; anvil's rule was not checked). When the node's own sequence later reaches that nonce, the pool mines the transfer, which does nothing, instead of the old operation. It costs 21,000 gas at its fee, which is at least the old transaction's fee plus 12%; for a lottery transaction whose fee was raised several times that can be well above a normal transfer.
7. **Remember the transfers.** Write the nonce, fee cap and tip of each transfer sent in step 6 to one state-store key, `transaction_reset_transfers`, and keep them in memory. Every start reads that key once (one store read, no chain read), with or without the setting, so a restart before the transfers are mined keeps them. An entry is deleted when `keptPending` or the watchdog reads a chain nonce above its nonce (both already read `C`); the key is deleted when it is empty. See section 1a.
8. Log one Warning per removed pending entry (`transaction-reset-nonce-floor: removed a pending transaction that cannot be mined on this chain: a nonce below it is used by no stored transaction`, with `tx`, `nonce`, `description`, `chain_nonce`, `pending_nonce`, `first_free_nonce`, and `replacement`), and one Info line with the number of removed entries and of marked records, also when both are 0.

Entries below `C` are not touched by this step; `keptPending` in `waitForAllPendingTx` deletes them as today.

**Order.** Marking (step 4) comes before deleting (step 5). A crash between them leaves a pending entry whose record is marked. If the next start has the setting, it removes the entry again. If it does not, the entry still counts in `nextNonce` as on `main`, while `TransactionStatus` reports it as cancelled (section 2); the revealer can then sign a new reveal, which is placed above the entry that still counts, so above the gap, and is not mined. That is the same stuck state as `main`, and the warning of section 3 names the reset. Deleting first would be worse: a crash would leave an unmarked record that the revealer can replace at its old nonce.

Because the step runs before `waitForAllPendingTx` and before the watchdog starts, no receipt wait is started for a removed entry, and the restarted node never sends the removed bytes again.

**A Warning at every start with the setting.** Whenever the service starts with `transaction-reset-nonce-floor` set, it logs a Warning (`transaction-reset-nonce-floor is set: this start removed and replaced the transactions listed above; remove the setting now, because at a start with a lagging endpoint it can remove and replace live transactions, owed reveals included`), in addition to the existing Info line of `prepareFloor`.

### 1a. Pricing a new transaction at a transfer's nonce

The endpoint that `P` is read from may not hold a reset transfer, while another pool does: the transfer can have been evicted there (go-ethereum drops a transaction that waits for a missing nonce after `txpool.lifetime`, 3 hours by default), refused, or never received. `P` then does not move past the transfer's nonce, and `nextNonce` can choose it. A new transaction signed there at the suggested fee can be below the transfer's fee; a pool that holds the transfer refuses it as an underpriced replacement and can mine the transfer instead. If the new transaction is a reveal near the end of its phase, the reveal is lost and the stake is frozen. The same can happen when the setting is left on and a start with a lagging endpoint replaces a live owed reveal with a transfer, and the revealer then signs a new reveal at that nonce.

So: when the nonce chosen for a new transaction (`SendWithHook`, `transaction.go:459-487`) is the nonce of a remembered transfer, `prepareTransaction` raises the fee cap and the tip to at least the transfer's plus `ReplacementBumpPercent`, as `CancellationFees` does for a blocker. Replacements of that transaction start from its stored fees and so stay above the transfer. The check reads only the in-memory list; with the list empty, which is every node that never ran the reset step or whose transfers are all below the chain nonce, nothing is checked and every fee is today's.

### 2. What a marked transaction looks like to callers

A marked transaction's stored record stays, as every stored record does, because the lottery's round data refers to it by hash (`RevealTxs`, `revealer.go:731`).

- **`TransactionStatus`** (`transaction.go:955-992`): a receipt, when there is one, is still answered first (`TxMined` or `TxReverted`), so a marked transaction that was mined anyway is reported as mined. Otherwise, for a record marked `DroppedAtReset`, it answers `TxCancelled`, without asking the endpoint whether it holds the hash. Today it would answer `TxPending` when a pool holds it (lines 967-971) or `TxNotFound` when nothing does, and the revealer and the commit and claim steps would then replace it at its own nonce (`revealer.go:760-777`, `pkg/storageincentives/phasetx.go:280-297`), which stores a new pending entry above the gap. With `TxCancelled` they take their existing path for a used nonce: the revealer checks every listed reveal (`scanSent`, `phasetx.go:395-410`) and, when none is mined, signs a new reveal (`revealer.go:778-796`), which `nextNonce` gives the first free nonce.
- **Calls that sign at a stored nonce** refuse a hash marked `DroppedAtReset` with a new sentinel error, `ErrDroppedAtReset` (`transaction: removed by transaction-reset-nonce-floor`), and sign, store and send nothing:
  - `ReplaceTransaction` (`transaction.go:888-942`): would sign at the stored nonce and store a new pending entry there.
  - `CancelTransaction` (`transaction.go:1012-1068`): the same, with a zero-value transfer.
  - `cancelAtNonce` (`pkg/transaction/cancelreveal.go:134-175`): the same; it serves `CancelForReveal` (line 75, called from `pkg/storageincentives/revealguard.go:129`) and `CancelLateLottery` (line 115, called from `revealer.go:944`). The refusal is in `cancelAtNonce`, so both are covered.
- **Calls that send stored bytes unchanged** also refuse a marked hash with `ErrDroppedAtReset`, but only where they would send: `ResendTransaction` first checks whether the chain nonce has passed the stored nonce and answers `Mined` or `NonceUsed` as today (`resend.go:47-65`), and refuses a marked hash only after that check, as `TransactionStatus` answers a receipt before the mark. They store nothing, so they cannot recreate a pending entry; the harm they would do is putting the old bytes back into a pool, where they become executable once the gap is filled:
  - `RebroadcastTransaction` (`transaction.go:869-885`), called from `revealer.go:777` and the commit and claim steps.
  - `ResendTransaction` (`resend.go:38-42` and on), called from `revealguard.go:140` and the API.
- **The API.** `POST /transactions/{hash}` (`pkg/api/transaction.go:205`) and `DELETE /transactions/{hash}` (`pkg/api/transaction.go:276`) answer `ErrDroppedAtReset` with `409 Conflict` and the message `transaction was removed by transaction-reset-nonce-floor and is not sent again`. `POST` already answers 409 for a used nonce with `transactionNonceUsedResponse` (`code`, `message`, `transactionHash`, `usedBy`); the new answer uses the same schema with its own message and no `usedBy`, and `DELETE` uses it too. Today, on the error path of both handlers, any error other than an unknown hash gives 500. `openapi/Swarm.yaml` documents the new 409 message for `POST` and the new 409 for `DELETE`.

**The owed-reveal path.** The cases, read from the code:

- The reveal unconfirmed at the replacement, with its commit in the shared part of the history and no transaction of the node between them mined only in the replaced history: the reveal's nonce is `C`, there is no gap, the entry is kept and the reveal can be mined as today. This is the common case.
- The same, but a non-lottery transaction of the node was mined between the commit and the reveal in the replaced history only: the reveal sits above a gap and is removed and marked. The revealer then sees `TxCancelled` and signs a new reveal at the first free nonce. On `main` that reveal is replaced at its old nonce for the rest of the phase, is never mined, and the stake is frozen. Not measured here (see Measurement, "Not covered").
- A reveal whose commit exists only in the replaced history: nothing is owed in the new history. Its listed hash is marked, so the revealer will not replace it at the old nonce; whether the lottery then tries to reveal a stale commit is #933's subject.

### 3. A warning when an entry sits above a gap, without the reset

`nextNonce` already has `P`, the floor and the kept entries. After it has chosen the nonce exactly as today, it computes `g` from `max(P, floor)` and the kept nonces, with no further chain read, and, when any kept entry sits above `g`, logs a Warning (`a pending transaction sits above a nonce no stored transaction uses, so it cannot be mined until that nonce is used: if the chain was reset or replaced under the same chain ID, start once with transaction-reset-nonce-floor`, with `first_free_nonce`, `pending_nonce`, `floor`, and the lowest such entry's `tx`, `nonce` and `description`), once when the state starts and then at most every 10 minutes while it lasts, as the floor warning does (`noncefloor.go:122-136`). The chosen nonce does not change. This gives the operator the sign that `main` lacks after the floor reset, and names the recovery.

Including the floor in `max(P, floor)` keeps this warning quiet when an endpoint lags (#934): nonces below the floor are known to be used.

### 4. Remaining risks

- **A lagging endpoint at the reset.** If `C` and `P` are read from an endpoint behind the node's own transactions, entries that are live can sit above the computed `g` and be removed, and records of transactions that are mined can be marked. The node then signs at a nonce that a removed transaction may still use. If that transaction is mined, the new one at the same nonce is refused (`nonce too low`) or replaces it in a pool; the caller of the new one sees `ErrTransactionCancelled`. For an owed reveal the revealer signs again at the next nonce within its phase (`revealer.go:778-796`). The replacement transfer of step 6 makes this worse in one way: a pool that holds the live transaction may replace it with the transfer, so the live operation does not run. This is the same condition under which the reset already seeds the floor too low, and the setting's documentation (section "Configuration") is extended to say what it now also costs.
- **A removed transaction that the replacement does not reach.** Step 6 sends the transfer once, to the node's endpoints. A pool it does not reach, or one that does not accept it as a replacement, can still mine the old transaction when the node's sequence reaches its nonce. A lottery transaction for the wrong round then reverts and costs its gas; a non-lottery transaction runs its operation of the replaced history. On a public chain, pools pass replacements to each other, so this needs a pool the node and its peers do not reach (reasoning, not measured). On anvil there is one pool.
- **A new transaction at a removed nonce while the old one waits.** With one endpoint, once the nonce below is mined, the pool can mine the transaction it holds at the next nonce, and `P` moves past it, so the node does not sign there (reasoning). If the node signs at that nonce while the held transaction still waits for the nonce below, that endpoint refuses the new one as an underpriced replacement unless its fee is high enough, and the held one may then be mined first; the new one is cancelled. After step 6 the held transaction is the zero-value transfer, and section 1a prices the new one above it, so a pool that holds the transfer accepts the new one as its replacement. What remains is a pool that holds the old transaction itself (the transfer never reached it) at a fee above the transfer's: not expected (reasoning), since the transfer is priced above the newest stored transaction at that nonce, and the new transaction is priced above the transfer.
- **Entries kept because they have no gap below them** are mined in the new history if the chain accepts them; that is today's behaviour, unchanged.
- **Records not marked because they are below `max(C, P)`** cannot be replaced at a nonce the chain still accepts, so they are harmless.

### 5. What does not change

- Without `transaction-reset-nonce-floor` ever set, no entry is removed, no record is marked, no replacement is sent, the remembered transfer list is empty so section 1a changes no fee, so `TransactionStatus` and the refusing calls behave as today for every hash. The warning of section 3 reads only values `nextNonce` already has and does not change the nonce. So with block numbers that only grow and no history replacement, every transaction signed and sent is the same as on `main`: the same nonce, the same fees, the same endpoints. Rollback needs nothing: an earlier build reads `StoredTransaction` with `json.Unmarshal`, which ignores the unknown `droppedAtReset` field.
- With the setting on a chain that was not replaced, and an endpoint that is current, every pending entry is from `C` up with no gap (the node signs each new nonce at or above every kept entry plus one, and the chain mines in order), and no stored record is at or above `g` without being one of those entries. So nothing is removed, marked or sent. The start logs both counts as 0.
- `keptPending`, the watchdog's deletion rule, the floor, and replacements and cancellations of transactions that were not marked are unchanged.
- No new chain read during normal operation; the reset step reads `C` and `P` once, at that start only.

### 6. Tests (written first; each must fail on `main` where marked)

In `pkg/transaction`, with the fake backend of the nonce floor tests (`noncefloor_test.go`), whose `NonceAt`, `PendingNonceAt`, `TransactionByHash` and `TransactionReceipt` answers are set per test, and a broadcasting fake that records every send:

1. **The observed case.** Stored: a claim at nonce 13, not mined, pending; floor 14. Backend: `C` = `P` = 8, `TransactionByHash` knows the claim (a pool holds it). Start with the reset; the next send is signed with nonce 8. **Fails on `main`** (14).
2. **Unknown hash.** As 1, but the backend does not know the claim; next nonce 8. **Fails on `main`.**
3. **Only entries above the gap go.** Entries at 8, 9 and 11; `C` = `P` = 8. After the start with the reset, 8 and 9 are still pending, 11 is removed and marked, and the next send is 10. **Fails on `main`** (12).
4. **No reset, no change.** The store of test 3 without the reset: all three entries stay, nothing is marked or sent at start, the next send is 12, as on `main`. Passes on `main`; guards against acting without the setting.
5. **No gap: the unconfirmed reveal is kept.** One entry at 8, `C` = `P` = 8, with the reset: kept, not marked, a receipt wait is started for it, the next send is 9. Passes on `main`; guards the owed-reveal case.
6. **The pool's pending nonce covers.** `C` = 8, `P` = 10 (two transactions of the account in the pool that the node did not store), one entry at 10, with the reset: kept, next 11. Passes on `main`; kills a rule that starts the walk at `C` alone.
7. **Chain nonce unreadable at the reset.** `NonceAt` fails: nothing removed, marked or sent, the Warning is logged, the service starts.
8. **Status of a marked transaction.** After test 1's start: `TransactionStatus` of the claim is `TxCancelled`; with a receipt for the claim set on the backend it is `TxMined`. **Fails on `main`** for the first part (`TxPending`).
9. **Refusals.** After test 1's start: `ReplaceTransaction`, `CancelTransaction`, `CancelForReveal`, `CancelLateLottery`, `RebroadcastTransaction` and `ResendTransaction` on the claim each return `ErrDroppedAtReset`; no new stored transaction or pending entry exists and the broadcasting fake recorded no send. A second case: a marked record whose nonce the chain nonce has passed, with a receipt: `ResendTransaction` answers `Mined` as today, not `ErrDroppedAtReset`. **Fails on `main`** for the first part.
10. **No resend after the start.** After test 1's start, a watchdog check with the claim older than 12 blocks sends nothing. **Fails on `main`** (it sends the claim).
11. **Order.** With a monitor that records every watch: no watch is registered for a removed entry; the record is marked before the pending entry is deleted (a recording store). **Fails on `main`** for the first part.
12. **The warning without the reset.** The store of test 1 without the reset: the next nonce is 14 (unchanged), the Warning of section 3 is logged once, again only after 10 minutes on a fake clock. In the #934 lag case, no warning: an entry at 13 settled earlier (deleted, so the floor is 14), a pending entry at 14, `P` = 12; `g` = `max(12, 14)` = 14 is covered by the entry, so `g` = 15 and nothing sits above it. **Fails on `main`** for the first part (no such line).
13. **A record mined only in the replaced history.** Stored records for a commit at 8 and a reveal at 9, both without pending entries (mined in the replaced history); a pending claim at 10; `C` = `P` = 8; start with the reset. All three records are marked; `TransactionStatus` of the reveal is `TxCancelled`; `ReplaceTransaction` on it returns `ErrDroppedAtReset` and stores no pending entry. **Fails on `main`** (`TxNotFound`, and the replacement stores a pending entry at 9).
14. **The replacement transfer.** After test 1's start, the broadcasting fake recorded exactly one send at start: a zero-value transfer to the node's address at nonce 13, with fee cap and tip each at least the claim's plus 12%; its record is stored with `Replaces` = the claim, `CancelReason` `reset` and `DroppedAtReset`; no pending entry exists for it, and the next nonce is still 8. **Fails on `main`.**
15. **API status.** With a transaction service mock returning `ErrDroppedAtReset`, `POST` and `DELETE /transactions/{hash}` answer 409 with the message above. **Fails on `main`** (500).
17. **Pricing at a transfer's nonce.** After test 1's start, the endpoint's `P` stays at 13 after nonces 8 to 12 are mined (it does not hold the transfer), and the suggested fee is below the transfer's. The send at 13 has a fee cap and tip each at least the transfer's plus 12%; the send at 14 has the suggested fees. After a restart without the setting, before the transfer is mined, the same holds (the list is read from the store). With the chain nonce above 13, the list is empty and the key deleted. **Fails on `main`.**
18. **Warning while the setting is on.** A start with the setting logs the Warning of section 1; a start without it does not.

In `pkg/storageincentives`:

16. **The revealer signs a new reveal for a marked listed reveal.** A transaction service fake that answers `TxCancelled` for the listed reveal and no receipt: `revealStep` calls `contract.Reveal`, not `ReplaceTransaction` or `RebroadcastTransaction`. If an existing test already covers the `TxCancelled` path with every listed reveal unmined, it is named in the pull request instead of adding one. Passes on `main` (the path exists); it pins the path section 2 relies on.

**Mutation table** (each mutation must make at least the named tests fail):

| Mutation | Tests that must fail |
|---|---|
| Remove the removal step | 1, 2, 3, 8, 9, 10, 11 |
| Run the step without the reset setting | 4, 12 |
| Start the walk at `C` instead of `max(C, P)` | 6 |
| Remove every entry at or above `C` instead of above `g` | 3, 5 |
| Remove only entries whose hash the backend does not know | 1 |
| Run the removal although `NonceAt` failed (treat `C` as 0) | 7 |
| Run the removal after `waitForAllPendingTx` | 11 |
| Delete the pending entry without marking the record | 8, 9 |
| Mark only pending entries, not records without one | 13 |
| `TransactionStatus` ignores the mark | 8, 13 |
| `TransactionStatus` checks the mark before the receipt | 8 (second part) |
| Remove the refusal from `ReplaceTransaction`; separately from `CancelTransaction`, `cancelAtNonce`, `RebroadcastTransaction`, `ResendTransaction` | 9 (and 13 for `ReplaceTransaction`) |
| Leave out the replacement transfer; separately, store it with a pending entry | 14 (the second also 1) |
| Map `ErrDroppedAtReset` to 500 in the API | 15 |
| `ResendTransaction` checks the mark before the chain-nonce check | 9 (second case) |
| Leave out the pricing of section 1a; separately, keep the list only in memory | 17 (the second, its restart part) |
| Never prune the list | 17 (last part) |
| Leave out the start Warning | 18 |
| Leave the floor out of the warning's start | 12 (second part) |
| Let the warning change the chosen nonce to `g` | 12 (first part) |

Each mutation is checked as `docs/agent-playbooks/experiment-lifecycle.md` asks: applied (file compared with the original), compiled, output read per mutation.

## Protocol impact

None. Nonces, the pending list and the state-store keys are between the node and the chain. The replacement transfer is an ordinary chain transaction. No message format, protocol ID, overlay derivation or constant in `.github/protocol-freeze.lock` changes.

## Measurement

### Depends on #984

The steps use harness commands that exist only on branch `fix/933-stale-round-data` ([#984](https://github.com/crtahlin/wasp/pull/984)): `node stop`, `node start --resync --reset-nonce-floor`, `lottery NODE off`, `wait-block`, `anchor`, and the proxy's `sent` line, which records each passed-on `eth_sendRawTransaction` with the hash, the nonce and the method selector. **#984 must merge before this measurement runs**, and this branch is then brought up to date with `main`. Nothing here changes those commands.

The driver, a script outside the repository as in #934 and #933, also uses three plain JSON-RPC calls to anvil: `evm_setIntervalMining` with 0 to pause mining (as the #934 restart runs did), `eth_getRawTransactionByHash` to read a pooled transaction's signed bytes, and `eth_sendRawTransaction` to put them into the new chain. That anvil 1.5.1 answers `eth_getRawTransactionByHash` for a transaction in its pool is an assumption; the driver's first run checks it. If it does not, the harness addition is to write the raw bytes in the proxy's `sent` line, in this experiment's branch, with a unit test in `scripts/localchain/test_localchain.py`.

### Which rounds are judged, and why

Three things decide which round can show the difference, all read from #984's measurement and the code:

- **Round 5 is skipped on both builds.** #984's scenario R saved the chain at the same point (round 4's reveal phase) and found that both builds skip round 5 after the step back: both histories share round 5's anchor, so the stored commit key of round 5 matches and the node does not commit again (measured there, three runs per build). In addition, the round data still lists round 5's reveal of the replaced history, whose pending entry was deleted when it was mined there. On `main`, `TransactionStatus` gives `TxNotFound` for it, and the revealer rebroadcasts it or replaces it (`revealer.go:767-777`); a replacement stores a new pending entry at its old nonce (the last row of the table in Problem). Round 5 is recorded, not judged.
- **Round 6 may be skipped on both builds for stale round data.** The step back here is in round 5's claim phase. At the start of the claim phase the agent publishes the sample event before it handles the claim (`pkg/storageincentives/agent.go:280-287`), so when `n1`'s claim is seen, its sample for the commit of round 6 is usually already stored, taken against the replaced history's anchor. With #984 merged, which this measurement requires, both builds refuse to commit that sample when the anchor differs (#984's scenario W), and skip round 6. That is #933's behaviour, not this change's. `n1` holds no commit key for round 6 or later from the replaced history (the old history ends in round 5's claim phase), so no round after 5 is skipped for a stale commit key.
- **So the judged round is the first round after the restart in which `n1` sends a commit**: 6, 7 or 8. On the change its commit and reveal must be mined; on `main` the commit is expected to be signed above the gap and not mined.

### Setup

Local test chain, `scripts/localchain/` with #984, anvil 1.5.1, 2 s blocks, 152-block rounds, 2 nodes, one endpoint per node through the proxy, `node/transaction` logging at `all` on `n1` through `/loggers` (for the `next nonce` debug line). Builds: `origin/main` at the time of the run (with #984), and the change merged with the same `main`, both `make binary REACHABILITY_OVERRIDE_PUBLIC=true`; one build for both nodes in each run. Every run starts a new chain. The run order alternates the builds. Host checks as `docs/agent-playbooks/local-test-chain.md` says; no other chain runs at the same time.

### Steps (one run)

1. Both nodes play rounds 3 and 4. In round 4's reveal phase, after both reveals are mined: `fault save s`.
2. `lottery n2 off`. From round 5, `n1` is the only player, so its reveal is the round's truth and it wins the claim.
3. Round 5 in the replaced history: `n1`'s commit and reveal are mined. Their nonces are taken from the proxy's `sent` lines, not from a read in round 4: if `n1` won round 4, its claim of round 4 takes the nonce after the save, and round 5's transactions move up by one. Call the commit's nonce `c`; the reveal is `c + 1` and the claim `c + 2`. The account nonce at the saved block, `a`, is read from anvil after the step back (step 6).
4. In round 5's claim phase, as soon as the proxy shows `n1`'s claim sent, the driver pauses mining, confirms from anvil that the claim has no receipt, reads its signed bytes, and reads `anchor` at the head (the replaced history's anchor for round 6's sample).
5. `node stop n1`, so the old process can send nothing between the step back and the restart. (A claim unconfirmed at the stop does not hold it: `stop-wait-for-reveal` waits for an unconfirmed commit only; in #984's runs `n1` stopped with its claim unconfirmed.)
6. `fault stepback s`. Anvil starts again from the saved block, in round 4, with mining at 2 s. The driver reads `a` (`eth_getTransactionCount`, `latest` and `pending`), sends the claim's bytes to the new anvil and records the answer. This puts the new chain in the state observed in #933 runs 3 to 6 (a pool holding a transaction above a gap) on both builds.
7. `node start n1 --resync --reset-nonce-floor`.
8. The run continues to the end of round 8 of the new history.

### Recorded per run

- From the chain (anvil directly): every transaction from `n1` from the step back on, with nonce, block, target, selector and receipt status; whether the old claim's bytes or the change's replacement transfer were mined in the new history, at which nonce and with which status; `eth_getTransactionCount` of `n1` (`latest` and `pending`) right after the start and at the end.
- From the proxy: every send of `n1` from the start on, with its nonce, round argument and answer, including the replacement transfer (change only) and any send of round 5's old reveal bytes or a replacement of them.
- From `n1`'s log: the `next nonce` lines, the removal, marking and start Warning lines (change only), the warning of section 3, every `produced sample` line with its round, every stale round data line (#984) with its round, `skipping round` lines, the revealer's lines for round 5.
- From the chain with `anchor`: the anchor read in step 4, and the anchor in the new history's round 5 claim phase and at each later claim phase, so each produced sample can be matched to the anchor it was taken against.
- From `/redistributionstate`: `isFrozen`, polled by the harness.

### Pass condition

On the change, in each of three valid runs:

- the start logs the old claim removed (nonce `c + 2`, `first_free_nonce` `a`), every stored record of `n1` from nonce `a` up marked (round 5's commit and reveal, and round 4's claim if `n1` won round 4), nothing else removed, and one replacement transfer sent at `c + 2`;
- in the judged round, `n1`'s commit is signed with the endpoint's pending nonce at that moment (the `next nonce` line shows `nonce` equal to `pending_nonce`) and mined in its commit phase, and its reveal, owed once the commit is mined, is signed with the next nonce and mined in its reveal phase;
- `n1` is not frozen at any poll;
- no send of `n1` after the start reuses the bytes of a marked transaction, and any send at nonce `c + 2` other than the start's transfer is priced at least 12% above the transfer (section 1a).

A round before the judged round that `n1` skips for stale round data (#984's check) is recorded and is neither a pass nor a failure. What round 5 does after the step back is recorded (expected from #984: no commit; on the change, the revealer sees round 5's old reveal as cancelled and may try a new reveal of round 5, whose outcome belongs to #933). Any transaction it sends counts in the nonces above, which is why the pass condition reads the nonce from the `next nonce` line.

On `main`, three valid runs, expected in each (recorded as found if not): the commit of the judged round is signed above `c + 2` and not mined, as in #933 runs 3 to 6, and round 5's old reveal is rebroadcast or replaced at `c + 1`.

A run is **valid** when: step 4 caught the claim unmined; step 6's send was accepted by the new anvil; `n1` sent no commit for round 6 or later in the replaced history (proxy `sent` lines with the round argument); and `n1` sent a commit in round 6, 7 or 8 of the new history. A run in which `n1` sent no claim in round 5, or sent no commit in rounds 6 to 8 for a reason recorded outside the nonce path (for example stale round data in all three), is **invalid**, not failed: it is reported with its reason and repeated.

### Negative result

Any of these on the change, in a valid run: a new transaction signed above the first free nonce; a removed entry or a marked record that was below it; the judged round's commit or reveal not mined for a reason in the nonce path (signed at a wrong nonce, refused as `nonce too low` or as an underpriced replacement); a send of a marked transaction's bytes or a replacement at its nonce other than the start's transfer; the node frozen. A reveal not mined for a reason outside the nonce path (for example #933's stale round data) is recorded with its cause and does not count as a pass.

What the old claim's bytes and the replacement transfer do afterwards is recorded, not judged. By section 4 the transfer is expected to replace the claim in anvil's pool and be mined, doing nothing, when the node's sequence reaches `c + 2`; whether anvil accepts it as a replacement is part of what the run shows.

### Not covered on this setup

- The removed owed reveal (Design, section 2, second case) needs a non-lottery transaction mined between the commit and the reveal in the replaced history only. It is covered by tests 8, 13 and 16, not by a run.
- A lagging endpoint at the reset (section 4) is not run.
- Pools that the replacement transfer does not reach, and a pool that evicts it (sections 1a and 4): anvil has one pool. Covered by test 17.

### Unchanged behaviour

The bench-1 testnet node (Sepolia, no chain profile), `origin/main` against the change, as for #934: three non-lottery sends per build through the API, each waited for until mined, `node/transaction` at `all`. For every send, the `next nonce` line's `nonce` equals its `pending_nonce`, and the warning of section 3 does not appear. The node is not started with the reset there: the change acts only with it, and tests 3 to 6 cover its behaviour on a chain that was not replaced.

## Rollout and rollback

Nothing to turn on. The new behaviour runs only at a start with `transaction-reset-nonce-floor`, which an operator already sets for one start after a history replacement and then removes.

Rollback: an earlier build ignores the `droppedAtReset` field (plain `json.Unmarshal` ignores unknown fields). The removed pending entries stay removed, so an earlier build no longer counts them, which is the intended state. On an earlier build, `TransactionStatus` and the replacing calls treat marked records as unmarked again, so its revealer can again replace a listed reveal of the replaced history at its old nonce (the last row of the table in Problem).

## Upstream portability

Bee `v2.8.3`, the base in `.upstream-base`, and `v2.8.5`, the latest release (tagged 2026-12-16), choose the nonce the same way: `PendingNonceAt` minus one, raised to every listed pending transaction's nonce, plus one (`pkg/transaction/transaction.go:386-408` in v2.8.3). `pkg/transaction` has the same `nextNonce` and `filterPendingTransactions` code in v2.8.4 and v2.8.5. The difference is in which entries stay listed. Bee's `filterPendingTransactions` (`transaction.go:461-491` in v2.8.3) asks `TransactionByHash` for each entry and deletes it when the endpoint answers not found or not pending. So in Bee, after a history replacement, an old entry the new chain does not know is deleted at the next send, and only an entry that the new chain's pool holds stays listed and leaves the gap. Bee has no watchdog that sends stored transactions again (`waitForPendingTx`, `transaction.go:234` in v2.8.3, only waits for the receipt), so the new pool holds the old transaction only if something else put it there. Read from the code; not run on a stock node, and not tagged `affects-upstream` (rule 11): the case in Bee is narrower, and whether a pool keeps such a transaction across a real history replacement is not measured.

A port to Bee needs no floor and no reset setting: the same gap walk could run in `filterPendingTransactions`, but there it would act on every send, which is option (b) with its risks. In Bee the change would rather be a one-time start action that removes listed entries above a gap and replaces them in the pools.

## Configuration

No new setting. The existing one-time start action `transaction-reset-nonce-floor` (default `false`) gains a second effect, and its documentation (`cmd/bee/cmd/cmd.go:506`, `docs/DIFFERENCES.md`) is extended:

- **Setting it** now also, at that start, removes every stored pending transaction that cannot be mined because a nonce below it is used by no stored transaction, marks every stored transaction at or above the first free nonce so that the node never sends or replaces it again, and sends, for each removed nonce, a zero-value transfer to the node's own address at a higher fee so that pools drop the old transaction. Each is logged. Cost: each replacement transfer costs 21,000 gas times its fee when it is mined, and its fee is at least the removed transaction's plus 12%, which for a lottery transaction whose fee was raised several times can be many times a normal transfer's. If the endpoint lags at that start, live pending transactions can be removed and replaced as well, so their operations may not run, and the node can then sign a new transaction at a nonce that one of them later uses; the new one is then cancelled. That is in addition to the floor being seeded too low, which the documentation already names.
- **Leaving it set** repeats all of this at every start. Every restart at which the endpoint lags can then remove, mark and replace live transactions, lottery commits and owed reveals included, and the replacement transfer can take an owed reveal's nonce; section 1a keeps a new reveal at that nonce priced above the transfer, but the reveal that was replaced is lost. Each start with the setting logs a Warning saying to remove it.
- It costs other nodes nothing beyond one ordinary transaction per removed nonce in their pools.

## Documentation in the same pull request

- **`docs/DIFFERENCES.md`:** the `transaction-reset-nonce-floor` row (the settings table) gains the removal, the marking, the replacement transfer and their cost; the nonce floor row in the behaviour table says the reset also removes pending transactions above a gap; the logs-and-metrics row lists the new Warning and Info lines of sections 1 and 3, including the Warning at every start with the setting; the fee rule of section 1a is listed with the reset; the API row for `/transactions/{hash}` gains the 409 answer. Both lines at the top are updated, with Bee v2.8.5 as the comparison point (rule 13).
- **`openapi/Swarm.yaml`:** the 409 answer of `POST` and `DELETE /transactions/{hash}`.
- **`docs/operators/chain-switch.md`, "If block numbers did not continue", step 4:** start once with `transaction-reset-nonce-floor` when the node warns either that the endpoint's pending nonce is below the floor, or that a pending transaction sits above a nonce no stored transaction uses; the reset now also removes and replaces such transactions and logs each one; read those lines, and expect none on a chain whose state was kept, such as Gnosis by its own statement. Stop the node before the chain is replaced where that is possible, so it does not send old transactions into the new chain. For a node on a build without this change, the only recovery is to fill each gap nonce with a transaction from the node's key sent by another tool, which also lets any pool that holds the old transactions mine them; and deleting the state store loses the round data an owed reveal needs.
- **`postageAheadOfHeadError`** (`pkg/node/node.go:2449-2459`): its last sentence names the reset for the floor; it adds "and for pending transactions left from the old chain".
- **`docs/experiments/INDEX.md`:** the ledger row after the merge.

Generated with help of AI.
