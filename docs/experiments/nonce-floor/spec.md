# Never reuse a nonce the node saw mined, when an endpoint lags

Issue: [#934](https://github.com/crtahlin/wasp/issues/934). Found during the live checks of [#912](https://github.com/crtahlin/wasp/issues/912) ([#935](https://github.com/crtahlin/wasp/pull/935)). Related: [#819](https://github.com/crtahlin/wasp/issues/819) (the nonce rule this changes, `docs/experiments/send-everywhere/spec.md` part 3), [#930](https://github.com/crtahlin/wasp/issues/930) (a persistently wrong active endpoint).

Terms used below:
- A **lagging endpoint** is an RPC endpoint whose view of the chain is some blocks behind the chain head.
- The **chain nonce** is `NonceAt(sender, latest)`: the number of the node's transactions the endpoint has seen mined.
- The **pending nonce** is `PendingNonceAt(sender)`: the chain nonce plus the node's transactions in that endpoint's pool.
- A node **owes a reveal** when its commit of the round is mined and the reveal is not (`docs/experiments/reveal-owed/spec.md`).

## Problem

When the active endpoint falls behind a transaction the node already saw mined, the node can sign its next transaction with that transaction's nonce. The chain refuses it with `nonce too low`. When that transaction is an owed reveal, the stake is frozen.

**Seen on 2026-12-14** on the local test chain (`scripts/localchain/`, 2 s blocks, 152-block rounds, one endpoint per node), on a build of `fix/912-round-zero-block-break` whose nonce code equals `main`:

1. Node n1 committed in round 4; the commit was mined at block 612, and the node logged "pending transaction confirmed".
2. At block 628 its only endpoint was made to answer 160 blocks behind the chain (`fault lag n1 160`).
3. In the reveal phase, the reveal's gas estimate reverted at the lagging endpoint's block (`NoMatchingCommit`, the commit was not visible there), and the last-chance reveal (`revealLastChanceBlocks`) was refused by the chain with `nonce too low`.
4. No reveal of round 4 was mined. n1 was frozen in round 6 and could not commit again until round 9 (`MustStake2Rounds`).

One run. The cause below is read from the code; the run shows its effect.

**Why, from the code** (`origin/main` at `acefa4151`):

- `nextNonce` (`pkg/transaction/transaction.go:761-781`) returns `max(PendingNonceAt, every kept pending nonce + 1)`, both from the active endpoint.
- `keptPending` (`pkg/transaction/pending.go:70-100`) reads the chain nonce once and **deletes** every pending entry whose nonce is below it, including entries the node marked `Mined` when its receipt arrived (`transaction.go:570-576`). The watchdog check does the same (`pkg/transaction/watchdog.go:150-170`).
- So the commit's entry was deleted while the endpoint was still current (chain nonce N+1). When the endpoint then fell behind, `PendingNonceAt` answered N again, no kept entry was above it, and the next send got nonce N, the commit's.

Nothing else remembers that nonce N is used. Upstream `v2.8.3` has the same shape (`pkg/transaction/transaction.go:386-400`: `PendingNonceAt`, then the filtered pending list); not checked by running it.

**How often:** whenever the active endpoint lags behind the node's own last mined transaction at the moment of a send. With several endpoints, failover drops an endpoint that lags more than `rpc.max-block-lag` blocks (8 by default, `pkg/transaction/failover/failover.go:53`; 20 in the `gnosis-eez` preset and 4 in `ethereum`, `pkg/chainprofile/presets.go`), but the nonce is read from whichever endpoint is active, and a smaller lag is enough when the node's last transaction is that recent.

**`nextNonce` is the only place a new nonce is chosen.** Every other send reuses the nonce of a stored transaction: `ReplaceTransaction` (`transaction.go:889`), `CancelTransaction` (`transaction.go:1005`, at the stored transaction's nonce), `cancelAtNonce` (`pkg/transaction/cancelreveal.go:155`), the watchdog's `replaceWithin` (`watchdog.go:352`), and resends of stored signed bytes. So a floor applied in `nextNonce` covers every new send.

## Hypothesis

If the node keeps, in its own state, the lowest nonce it may still use (the **nonce floor**: one above the highest nonce it knows is used by its own transactions), and never signs a new transaction below it, then a lagging endpoint cannot make it reuse a nonce. An owed reveal sent while the endpoint lags then gets the next free nonce. Whether it is mined still depends on the endpoint passing it on: on the local test chain the lagging endpoint is a proxy in front of the real chain, so it does; a real client that is behind may hold a transaction whose nonce is ahead of its own view as not yet executable and not pass it on (depends on the client, not checked). With several endpoints the send also goes to the others (`docs/experiments/send-everywhere/spec.md`). This change removes the certain failure (a reused nonce is refused everywhere); it does not make one lagging endpoint enough.

## Design

### 1. The nonce floor

A new state-store key, `transaction_nonce_floor`, holds one number. It only ever rises, except through the explicit reset of section 4.

It is raised to `max(floor, N + 1)` for a transaction at nonce N in **every place where the node learns that N is used**:

1. **Its own receipt.** In `waitForPendingTx` (`transaction.go:567-577`), when `WaitForReceipt` returns without error (the transaction, or a replacement at its nonce, was mined), whether or not the pending entry still exists. This is the node's own evidence and the primary source.
2. **A settled entry is deleted.** At both places that delete a pending entry because its nonce is below the chain nonce, `keptPending` (`pkg/transaction/pending.go:89-94`) and the watchdog check (`pkg/transaction/watchdog.go:161-169`), **whether or not the entry is marked `Mined`**. Deleting the entry already relies on the endpoint's statement that N is used; the floor records that same statement instead of forgetting it.

Source 2 is what covers the two paths where source 1 comes too late or not at all:

- **A restart.** `waitForAllPendingTx` calls `keptPending` before any wait is started (`transaction.go:427-438`), so a commit mined while the node was stopped, or one whose `Mined` mark was not yet written, is deleted at start. Without source 2 nothing would remember its nonce, and a lagging endpoint after the restart would cause the #934 failure in exactly the restart-then-reveal path that `docs/experiments/reveal-owed/spec.md` exists for.
- **A race.** The monitor delivers receipts on its own polling loop (`pkg/transaction/monitor.go:159-171`), and `keptPending` or the watchdog can see the chain nonce past N and delete the entry first.

The write is a synced write (`PutSync`). At the deletion sites it is done before the entry is deleted, so a crash between the two leaves the entry with the floor already raised, which is harmless.

**First start after the upgrade.** The key is absent, so a nonce whose entry was deleted before the upgrade would not be covered. When the key is absent at start, the floor is seeded from the chain nonce (`NonceAt(latest)`) before `waitForAllPendingTx` runs. That trusts the endpoint exactly as today's deletion does; an endpoint that lags at that moment seeds a lower value, which is no worse than today, and the next settled transaction raises it.

**One lock.** Raising the floor is a read, a maximum and a write, and its callers run concurrently: `keptPending` under the service lock (`t.lock`, from `nextNonce`), the watchdog without it (it never holds `t.lock` while it sends), and `waitForPendingTx` on its own goroutine. A dedicated mutex guards the read, the maximum and the write, so a lower value can never overwrite a higher one.

**Read order in `nextNonce`.** The floor is read **after** `keptPending` has listed the pending entries. Because every deletion raises the floor before it deletes, an entry missing from that listing was deleted after the floor was raised, so the later read sees it; an entry still in the listing counts through `kept + 1`. Reading the floor first would leave a window: the watchdog (which does not take `t.lock`) could raise the floor and delete entry N between the two reads, and a lagging `PendingNonceAt` would then give N.

### 2. `nextNonce`

`nextNonce` returns `max(PendingNonceAt, floor, every kept pending nonce + 1)`.

While `PendingNonceAt` is below the floor, the node logs a warning naming the endpoint, its pending nonce and the floor ("the active endpoint's pending nonce is below a nonce this node knows is used: the endpoint is behind the node's latest transaction, or, if this lasts, the chain was reset; see transaction-reset-nonce-floor"): once when it starts, and again at most every 10 minutes while it lasts, so a lasting gap (section 4) stays visible. Under normal failover an active endpoint may be a few blocks behind (`rpc.max-block-lag`), so a short episode right after the node's own transaction is expected and is not a fault. Every send in that state counts in `bee_transaction_nonce_below_floor_total`. Every send also logs, at debug level, the endpoint's pending nonce next to the nonce chosen, so a difference from today's choice can be read from the log.

### 3. What does not change

- With an endpoint that is not behind, `PendingNonceAt` is at or above the floor, so every nonce is the same as today.
- `keptPending`'s deletion rule, the watchdog, replacements and cancellations are unchanged; they reuse stored nonces (see Problem).
- No new RPC call: the floor is read from the state store.

### 4. Remaining risks: a dropped or reset nonce

Both sources of the floor happen at zero confirmations: a receipt can come from the newest block, and the chain nonce is read at `latest`. So if the block holding a transaction is replaced by a reorganisation **and** the transaction is then dropped from every pool, the floor is one above a nonce that is free again. The node's next transaction then waits behind the missing nonce until something fills it. Spec choice: accept it and make it visible, because the alternative (forgetting a used nonce) is the defect this spec removes. On the chains in scope a transaction removed by a reorganisation normally returns to the pools and is mined again; one that is dropped everywhere is rarer than the lag this fixes (not measured).

A second case leaves the same gap: **a chain whose history is replaced under the same chain ID** (a testnet or local chain restarted, the renumbering case that `postageAheadOfHeadError` in `pkg/node/node.go` describes), or one wrong `NonceAt` answer from an endpoint on the right chain at a deletion. Afterwards the real account nonce is lower than the floor. Today a node without pending entries recovers from this by itself, because it trusts the endpoint again at the next send; with the floor it waits until the floor is reset. The damage is bounded: the floor only reaches one above a nonce the node itself signed, and an endpoint on another chain is refused at start and at dial (InitChain check 1, `pkg/node/chain.go`).

- Both cases are visible: the warning of section 2 repeats every 10 minutes with both numbers and names the reset setting, the counter grows with every send, and the watchdog reports the stuck transaction as today.
- Recovery: a one-time start setting, `transaction-reset-nonce-floor` (default `false`). When set, the node deletes the floor at start, logs one line with the value it deleted, and continues; the operator removes the setting afterwards. Not `--resync`: the node tells operators to use `--resync` both after a wrong endpoint, when the floor protects them, and after a renumbering, when the floor is stale. The two cannot be told apart at start, so `--resync` leaves the floor and `postageAheadOfHeadError` names `transaction-reset-nonce-floor` for the renumbering case. `bee db` has no key-delete command (its subcommands are `info`, `compact`, `validate-pin`, `repair-reserve`, `validate`, `export`, `import`, `nuke`).

### 5. Tests (written first; each must fail on `main` where marked)

- A fake backend whose `PendingNonceAt` and `NonceAt` follow the chain, then lag: a transaction mined at nonce N, its entry deleted while the endpoint was current; the endpoint then answers N; the next send uses N+1. **Fails on `main`.**
- **Restart:** a stored pending entry at nonce N, not marked `Mined`, with the chain nonce past N at start; the service starts (the entry is deleted by `waitForAllPendingTx`), the endpoint then lags; the next send uses N+1. **Fails on `main`.**
- **Race:** the entry is deleted by `keptPending` (and, separately, by the watchdog) before the receipt arrives; the next send with a lagging endpoint uses N+1. **Fails on `main`.**
- The floor is raised by each source alone (receipt; `keptPending` deletion; watchdog deletion). Mutation: remove any one source; a test fails.
- Concurrent raises from all three callers never lower the floor (run under `-race`). Mutation: remove the mutex; the test fails or races.
- The floor survives a restart, only rises, and is deleted at start only with `transaction-reset-nonce-floor`; `--resync` leaves it.
- **Read order:** a store that interleaves a watchdog deletion (raise, then delete) between `keptPending`'s listing and the floor read; with a lagging endpoint the nonce is still N+1. Mutation: read the floor before the listing; the test fails.
- **First start:** with the key absent, the floor is seeded from the chain nonce before `waitForAllPendingTx`.
- The synced write happens before the delete at both deletion sites (a recording store asserts the order).
- With an endpoint that is not behind, every nonce equals today's (a table over sends, replacements and cancellations).
- The warning repeats at most every 10 minutes while the gap lasts; the counter counts sends below the floor.

## Protocol impact

None. Nonces are between the node and the chain; no message format, protocol ID, overlay derivation or fingerprinted constant changes.

## Measurement

**The defect, before and after.** The run above, repeated on the local test chain with the change, three runs (rule 7): node committed, its only endpoint made to lag 160 blocks after the commit was mined. The lag is longer than a 152-block round, so the reveal reaches its phase through #912's step-back estimate (`pkg/storageincentives/revealer.go`) and goes out through the last-chance send (`revealLastChanceBlocks`), because its estimate at the lagged head reverts; the pass therefore also depends on those two paths. Each run records the reveal's nonce (expected N+1) and whether it was mined in its reveal phase and the node not frozen. On a build without the change the same steps reproduce `nonce too low`, three runs (expected in every run; record if not). The harness's lag mode also maps the `pending` block tag to the lagged head, so during the lag `PendingNonceAt` ignores the pool entirely; that is stricter than a real lagging client.

**The restart path, three runs.** The node is stopped after its commit is sent and before it is mined, and started again after it is mined and before the lag, so the commit's pending entry still exists at start and is deleted by `waitForAllPendingTx` (source 2), not settled earlier by the receipt.

**Unchanged behaviour.** The bench-1 testnet node, no profile, `origin/main` against the change (as the operator decided for the chain-profile pull requests), sized by transactions, not rounds: the node is selected in only about 1 of 8 rounds there, so each build also sends at least three non-lottery transactions through the API (for example a stake top-up and chequebook deposits). For every send, the debug line of section 2 shows the endpoint's pending nonce next to the chosen nonce; they must be equal, and no `nonce below floor` warning may appear.

A negative result would be any nonce different from today's with a current endpoint, or a reveal still refused with `nonce too low`. A reveal that is signed with the right nonce but not mined because the lagging endpoint does not pass it on is outside this change (see Hypothesis); it is recorded, not counted as a pass.

## Rollout and rollback

Nothing to turn on. A node that runs an earlier release afterwards ignores the key; its nonces are today's. `transaction-reset-nonce-floor` deletes the key on demand.

## Upstream portability

Bee `v2.8.3` chooses the nonce the same way (`pkg/transaction/transaction.go:386-400`: `PendingNonceAt`, then the filtered pending list) but keeps its pending list differently: it deletes a pending entry when its receipt arrives (`transaction.go:240`) and in `filterPendingTransactions` when `TransactionByHash` says it is no longer pending or not found (`transaction.go:481`). The not-found case includes transactions that were dropped and never mined, so raising the floor there would be wrong. A port to Bee raises the floor at the receipt only (source 1) and reads it in `nextNonce`; Bee's restart path then needs its own look. Not tagged `affects-upstream` until the run is repeated with a stock Bee v2.8.3 node (rule 11).

## Configuration

One new setting, `transaction-reset-nonce-floor`, a one-time start action, not a tuning value; default `false`, which is today's behaviour plus the floor.

- **Setting it** deletes the floor once at start. Cost: until the node's next transaction is mined, a lagging endpoint can again make it reuse a nonce, as on `main` today. Use it only to clear the gap of section 4.
- **Leaving it set** across restarts deletes the floor at every start, which removes the protection after every restart; the start line names the setting so the operator removes it.
- It costs other nodes nothing.

Generated with help of AI.
