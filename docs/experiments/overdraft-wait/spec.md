# Wait for the overdraft refresh before storing as "want self"

Issue: [#986](https://github.com/crtahlin/wasp/issues/986). Part of the
hardening epic [#966](https://github.com/crtahlin/wasp/issues/966). Follows
[#979](https://github.com/crtahlin/wasp/issues/979), whose spec
([widen-on-want-self](../widen-on-want-self/spec.md)) this one builds on and
refers to for the canary rules.

Claims are labelled **code**, **measured** or **inference**, as in the #979
spec. Line numbers are at the head of the #979 code branch (`00a436fe1`)
unless stated otherwise.

## Problem

**Code:** in `pushToClosest` (`pkg/pushsync/pushsync.go` 424-595), when a
forwarder cannot reserve credit with the closer peer it picked
(`prepareCredit` fails, 544), it puts that peer on the delivery's local skip
list for the overdraft refresh time, `overDraftRefresh` = 600 ms (547), and
searches again. The peer is now skipped, so a full-node forwarder's search
returns `ErrWantSelf`. With no push in flight, `pushToClosest` returns it
(520-529), and the handler stores the chunk itself as "want self". Outside
the committed depth that receipt is shallow.

**Code:** wasp already waits for the refresh when the search returns
`ErrNotFound` and overdraft entries are present (489-518). It does not when
the search returns `ErrWantSelf`, which is what a full-node forwarder gets.

**Code:** Bee v2.8.4 (`pkg/pushsync/pushsync.go` 458-475 at tag `v2.8.4`)
waits on both: on `ErrNotFound` or `ErrWantSelf`, if
`skip.PruneExpiresAfter(idAddress, overDraftRefresh) > 0`, it waits
`overDraftRefresh`, bounded by the context, and searches again.

**Measured** (canary of #979, 16 December 2026, a flooded mainnet node with
`pushsync-widen-on-want-self` on, against a comparison node with it off; from
the issue, not re-measured):

Table: want-self stores outside the storage radius, per second, mean per round

| Round | Canary: outside stores | Canary: of which overdraft | Comparison: outside stores |
|---|---|---|---|
| Before the switch | 251 | 91 | 280 |
| Round 1 after | 118 | 117 | 214 |
| Round 2 after | 84 | 66 | 226 |
| Round 3 after | 110 | 106 | 288 |

After widening, the remaining outside stores are almost all the overdraft
case (`bee_pushsync_want_self_overdraft_total`). The canary's incoming push
rate did not fall relative to the host's other flooded nodes.

## Hypothesis

**Inference:** the overdraft is short-lived. Credit with a peer is refreshed
continuously (pseudosettle), so after one refresh time the closer peer can
usually take the chunk. Waiting once, then searching again, turns most of
these stores into forwards, and the shallow receipts that keep Bee v2.8.4
origins retrying stop.

## Design

A new setting `pushsync-wait-on-overdraft`, bool, **default `false`**
(today's behaviour, rule 8), wired like `pushsync-widen-on-want-self`: a flag,
a cmd helper read by `start.go`, a `node.Options` field, and a setter on
`*PushSync`.

When the setting is on, at the point where `pushToClosest` would return
`ErrWantSelf` with no push in flight (520-529):

1. if `skip.PruneExpiresAfter(idAddress, overDraftRefresh) > 0` (overdraft
   entries are present; the call also removes them, so the next search can
   pick those peers again), and
2. this delivery has waited fewer than `maxOverdraftWaits` times,

then it counts the wait in `bee_pushsync_want_self_overdraft_wait_total`,
waits `overDraftRefresh` or until the context ends, and searches again. When
the context ends first, it returns the context's error, as the existing
`ErrNotFound` wait does (516). Otherwise, and when the setting is off, it
counts `want_self_overdraft` and returns `ErrWantSelf` as today.

`maxOverdraftWaits` is 3, a constant. The existing `ErrNotFound` wait is not
changed.

### Bounds on the wait

**Code** unless stated:

- **Per delivery:** at most `maxOverdraftWaits` = 3 waits of 600 ms, so at
  most 1.8 s added to one delivery. The counter is local to one
  `pushToClosest` call.
- **Why a cap is needed:** a failed `prepareCredit` does not use the
  forwarder's error budget (`sentErrorsLeft` is decremented only on a push
  result, 582). Without a cap, a peer whose credit stays refused gives a loop
  of refuse, skip, wait, search, bounded only by the handler's 30 s context
  (213), up to about 50 waits. Bee v2.8.4 has no such cap (**code**, its
  458-475); this is a deliberate difference.
- **Context:** the wait is a `select` on `time.After(overDraftRefresh)` and
  `ctx.Done()`; it ends at once when the handler's context ends.
- **In flight:** the wait is taken only when no push is in flight
  (`inflight == 0`). With a push in flight, the loop waits for its result as
  today.
- **`maxPushErrors`:** applies to origins only (445). An origin never gets
  `ErrWantSelf` from its search (`includeSelf` false), so origins are not
  affected.
- **Retry:** after the wait, `retry()` queues one search, as the existing
  `ErrNotFound` wait does (513).

### Interaction with #979

`pushsync-widen-on-want-self` changes which peer the search finds; this
setting changes what happens when the search finds none because of
overdraft. They are independent and can be on together. With both on, a
want-self caused by overdraft first waits, then the search, widened, runs
again.

## Protocol impact

None. **Code:** no message, protocol or version changes; nothing under
`pkg/p2p/`, `pkg/swarm/` or `pkg/config/` is touched; the protocol-freeze lock
is unchanged. Only the timing of a local decision changes.

## Configuration

`pushsync-wait-on-overdraft`, bool, default `false`.

- **On costs this node:** a delivery whose closer peer is overdraft-skipped
  holds its inbound stream, a goroutine and the handler's context for up to
  1.8 s longer. It earns the price difference instead of the full price for a
  chunk it then forwards (as in the #979 spec).
- **On costs other nodes:** the previous hop waits up to 1.8 s longer for a
  receipt; the closer peer receives the chunk it should hold.
- **Off costs:** the shallow receipts described under Problem.

## Rollout and rollback

Set `pushsync-wait-on-overdraft: true` (or the environment variable or flag)
and restart under the restart rule of the #979 spec. Rollback: unset it and
restart, or return to the rollback binary.

## Stake risk

**Inference:** the setting does not touch the reserve at or beyond the
committed depth, which the lottery samples. Its risk is load: a forwarder can
hold a stream for up to 3 x 600 ms = 1.8 s longer per delivery. At the
measured 66 to 117 overdraft stores per second on one node, that is at most
about 210 more streams held at once (**inference**: 117 per second x 1.8 s).
The canary's resource stop rule covers it.

## Tests

In `pkg/pushsync`, with the #979 test setup:

1. **Refused once, then accepted.** Setting on: the chunk is forwarded to
   the closer peer after one wait (`want_self_overdraft_wait` 1). Setting off:
   it is stored here (`want_self_overdraft` 1, no wait).
2. **Context cancel.** With credit always refused and the setting on, a
   forwarder's `pushToClosest` with a context cancelled 100 ms in returns the
   context's error well before 600 ms.
3. **Bounded.** With credit always refused and the setting on, a delivery
   waits exactly 3 times, then stores here as today.
4. **Mutation checks:** no wait with the setting on; waiting regardless of the
   setting; ignoring the context during the wait; no cap.

In `cmd/bee/cmd`: the helper reads the setting from the config file, the
environment and the flag, and stays false when only
`pushsync-widen-on-want-self` is set.

## Measurement

A one-node canary, using the #979 spec's rules by reference: the builds and
rollback, the rate definition, the restart rule, the readable signals and
failure definition, the stop rule, the rchash rules, and the stage 1
comparison-node rules (same host, same `GOMEMLIMIT`, push rate within
plus or minus 25 %, outside the canary's neighbourhood).

- **Canary:** a flooded node with `pushsync-widen-on-want-self` on. The before
  window is 4 rounds with only that setting on; then the canary is restarted
  with both settings on.
- **Comparison:** the host's other flooded nodes, with both settings off;
  one of them is the named comparison node.
- **After window:** rounds 1 and 2 after the switch, with up to 2 extension
  rounds.

Table: canary pass rules

| Result | Rule |
|---|---|
| Positive | The canary's `want_self_stored{depth="outside"}` rate falls by at least 90 % against the before window, **and** the ratio of the canary's `bee_pushsync_total_received` rate to the mean of the host's other flooded nodes falls by at least 50 %, **and** no failure and no resource stop on the canary |
| Negative | The received-rate ratio falls by less than 20 % |
| Inconclusive | Anything else |

**Resource trend rule, with a noise floor** (a lesson from the #979 canary,
where small round-to-round changes looked like trends): a rise of
`go_goroutines` or resident memory counts as a trend only if it is more than
5 % over 3 consecutive rounds. Smaller rises are noise. A trend stops the
canary under the restart rule; the hard limits of the #979 stop rule
(goroutines twice the before mean, resident memory above 90 % of
`GOMEMLIMIT` for 5 minutes, within 10 % of `MemoryMax`) still apply.

Also reported: `want_self_overdraft_wait` per second, the share of waits
followed by a forward, and `want_self_overdraft` (overdraft stores left after
the cap).

## Upstream portability

Bee v2.8.4 already waits; wasp takes it early, behind a setting and with a
cap of 3 waits per delivery, which Bee does not have. Not labelled
`affects-upstream`.

## Docs

`docs/DIFFERENCES.md`, `docs/config-reference.yaml`, the packaging configs.
