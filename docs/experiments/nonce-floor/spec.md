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

**How often:** whenever the active endpoint lags behind the node's own last mined transaction at the moment of a send. With several endpoints, failover reduces how long a lagging endpoint stays active (`rpc.max-block-lag`, 8 blocks), but the nonce is read from whichever endpoint is active, and a lag of fewer than 8 blocks is enough when the last transaction is that recent.

## Hypothesis

If the node keeps, in its own state, the lowest nonce it may still use (the **nonce floor**: one above the highest nonce of its own transactions that it saw mined and settled), and never signs below it, then a lagging endpoint cannot make it reuse a nonce. An owed reveal sent while the endpoint lags then gets the next free nonce. Whether it is mined still depends on the endpoint passing it on: on the local test chain the lagging endpoint is a proxy in front of the real chain, so it does; a real client that is behind may hold a transaction whose nonce is ahead of its own view as not yet executable and not pass it on (depends on the client, not checked). With several endpoints the send also goes to the others (`docs/experiments/send-everywhere/spec.md`). This change removes the certain failure (a reused nonce is refused everywhere); it does not make one lagging endpoint enough.

## Design

### 1. The nonce floor

A new state-store key, `transaction_nonce_floor`, holds one number. It only ever rises.

It is raised at the two places that delete a settled pending entry, `keptPending` and the watchdog check. When an entry is deleted because its nonce is below the chain nonce **and** the entry is marked `Mined`, the floor becomes `max(floor, entry nonce + 1)`. The write is a synced write (`PutSync`) done before the entry is deleted, so a crash between the two cannot lose the nonce.

Both conditions are required. `Mined` is the node's own evidence: it received the transaction's receipt. The chain nonce past the entry is the endpoint's agreement. An entry deleted without `Mined` (a transaction replaced at its nonce, or mined while the node was stopped) does not raise the floor; the chain nonce covered it at that moment, and the case below does not need it.

### 2. `nextNonce`

`nextNonce` returns `max(PendingNonceAt, floor, every kept pending nonce + 1)`.

When `PendingNonceAt` is below the floor, the node logs one warning per episode naming the endpoint, its pending nonce and the floor ("the active endpoint's pending nonce is below a nonce this node saw mined; the endpoint is probably behind the chain"), and counts it in `bee_transaction_nonce_below_floor_total`. The episode ends when the endpoint's pending nonce is at or above the floor again.

### 3. What does not change

- With an endpoint that is not behind, `PendingNonceAt` is at or above the floor, so every nonce is the same as today.
- `keptPending`'s deletion rule, the watchdog, cancellations (`CancelTransaction` reads `NonceAt` directly, `transaction.go:954`) and replacements (they reuse the stored nonce) are unchanged.
- No new RPC call: the floor is read from the state store.

### 4. Remaining risk: a reorganisation deeper than the settle point

If a transaction that raised the floor is later removed by a reorganisation **and** dropped from every pool, the floor is one above a nonce that is free again. The node's next transaction then waits behind the missing nonce until something fills it. Spec choice: accept it and make it visible, because the alternative (forgetting a mined nonce) is the defect this spec removes:

- The entry is deleted only once the chain nonce is past it, which already needs the endpoint to have seen it mined; a reorganisation that later drops it from every pool is rarer than the lag this fixes.
- The warning of section 2 then fires on every send, with both numbers, and the watchdog reports the stuck transaction as today.
- Recovery: the floor is cleared by `--resync`, next to what that flag already resets, after which `PendingNonceAt` decides as before. `bee db` has no key-delete command today (its subcommands are `info`, `compact`, `validate-pin`, `repair-reserve`, `validate`, `export`, `import`, `nuke`), so no new command is added for one rare case. The DIFFERENCES row says so.

### 5. Tests (written first; each must fail on `main` where marked)

- A fake backend whose `PendingNonceAt` and `NonceAt` follow the chain, then lag: a transaction mined and settled at nonce N; the endpoint then answers N; the next send uses N+1. **Fails on `main`.**
- The floor is raised only for an entry that is both below the chain nonce and `Mined`, at both deletion sites (`keptPending`, watchdog). Mutation: raise it for every deleted entry, or for none; a test fails.
- The floor survives a restart (read from the state store at start) and only rises (a lower value never overwrites it); `--resync` clears it.
- The synced write happens before the delete (a recording store asserts the order).
- With an endpoint that is not behind, every nonce equals today's (a table over sends, replacements and cancellations).
- The warning fires once per episode and the counter counts episodes.

## Protocol impact

None. Nonces are between the node and the chain; no message format, protocol ID, overlay derivation or fingerprinted constant changes.

## Measurement

**The defect, before and after.** The run above, repeated on the local test chain with the change, three runs (rule 7): node committed, its only endpoint made to lag 160 blocks after the commit was settled, the owed reveal must be mined in its reveal phase and the node must not be frozen. On a build without the change the same steps reproduce `nonce too low` (expected in every run; record if not).

**Unchanged behaviour.** The bench-1 testnet node, no profile, three rounds against `origin/main` (as the operator decided for the chain-profile pull requests): no `nonce below floor` warning and no difference in sends.

A negative result would be any nonce different from today's with a current endpoint, or a reveal still refused with `nonce too low`. A reveal that is signed with the right nonce but not mined because the lagging endpoint does not pass it on is outside this change (see Hypothesis); it is recorded, not counted as a pass.

## Rollout and rollback

Nothing to turn on. A node that runs an earlier release afterwards ignores the key; its nonces are today's.

## Upstream portability

Bee's `nextNonce` has the same `PendingNonceAt` base and the same deletion of settled entries, so the change ports as is: one state-store key, raised where Bee drops a settled pending transaction. Not tagged `affects-upstream` until the run is repeated with a stock Bee v2.8.3 node (rule 11).

## Configuration

No new setting. The floor is state, not a tuning value. The only operator action is the recovery step of section 4 (`--resync`, which already exists).

Generated with help of AI.
