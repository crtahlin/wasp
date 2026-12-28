# Keep wasp-only metric labels out of the status protocol

Issue: [#1075](https://github.com/crtahlin/wasp/issues/1075)

## Problem

The operator decided on 2026-12-27 that a wasp node must not be
identifiable as wasp on the network. #1070 (#1058) made the version and the
user agent match stock Bee. The status protocol still tells a wasp node
apart.

A peer that asks for a node's status receives a snapshot of three metric
collectors: storer `bee_localstore_method_calls_duration`, the storer
transaction `MethodDuration`, and libp2p `HeadersExchangeDuration`
(`pkg/node/node.go`, `statusMetricsRegistry`). `status.encodeMetrics`
(`pkg/status/status.go`) sends each one in Prometheus text format, so the
peer sees every label value, the `# HELP` text and the bucket boundaries.

Checked against Bee v2.8.5 on 2026-12-28:

- The `# HELP` text and the buckets of all three collectors are identical
  to Bee's.
- Of the literal label values recorded in these collectors, exactly one is
  wasp-only: `("reserve", "ReserveContains")`, recorded by
  `DB.ReserveContains` (`pkg/storer/reserve.go`, #967).
- One label value built from a component name is wasp-only:
  `("localingest", "Put")`, recorded by the local ingest putter
  (`pkg/storer/localingest.go`). It appears only on a node that uses local
  ingest.

A node that ran either path once carries that label value in every status
snapshot afterwards, and Bee never has it.

The issue also names a second difference: the status sync rate. Bee v2.8.5
sends `SyncRateWithinRadius()`, a sum of per-bin historical sync rates over
the bins at or above the storage radius. wasp sends one historical sync rate
over all bins. **Reasoned from the code, not measured:**

- Bee files each historically synced chunk under the local bin it maps to
  (`localBin`).
- Every bin the puller syncs maps to a local bin at or above the storage
  radius: neighbours sync only bins at or above the radius, and a peer below
  the radius syncs only its own proximity order bin, which maps to the top
  bin.
- So Bee's within-radius sum counts the same chunks as wasp's overall sum.
- The two differ only after the storage radius rises: Bee then leaves out
  counts recorded in bins that are now below the radius, until they age out
  of the rate window.

This spec therefore leaves the sync rate unchanged and records the reasoning.

## Hypothesis

If no label value outside Bee v2.8.5's set reaches the three status
collectors, a peer reading the status snapshot cannot tell a wasp node from
a stock node by its labels, help text or buckets.

## Design

- **New collector.** `bee_localstore_method_calls_local_duration` is a histogram
  with the same labels and buckets as `bee_localstore_method_calls_duration`. It
  is registered with the node's own `/metrics` (`Metrics()`), and **not**
  returned by `StatusMetrics()`.
- **What moves to it.** `DB.ReserveContains` and the local ingest putter
  record their duration there. Their `method_calls` counters stay where they
  are: that counter is not part of the status snapshot.
- **How a recording chooses.** Changed in review: every storer duration,
  literal calls and the metric wrappers alike, goes through one function,
  `observeDuration`. It holds Bee v2.8.5's 16 (component, method) pairs and
  sends any other pair to the local histogram. A leak then needs a direct use
  of the shared histogram, which test 1 forbids.
- **Test 1, a source scan.** Changed in review: the test fails on any line
  of non-test code in `pkg/storer` that names the shared histogram, except
  its field, its constructor, the pick in `observeDuration` and
  `StatusMetrics`. The first version, described next, matched label
  literals and missed one-line wrappers, components in variables and calls
  through `With`. A test reads the non-test Go files of
  `pkg/storer` and its internal packages. It collects every literal label
  pair recorded in `MethodCallsDuration`, and every component name of a
  `putterWithMetrics` or `getterWithMetrics` that uses the shared histogram.
  It fails on any value not in an allowlist copied from Bee v2.8.5. The
  allowlist names its source tag. A label value wasp adds later then fails
  the test until it is moved to the local histogram, or the allowlist is
  changed on purpose.
- **Test 2, at run time.** A test calls `ReserveContains`, gathers the
  collectors of `StatusMetrics()`, and checks that no wasp-only label value
  is present.

The storer transaction's `MethodDuration` labels match Bee's today. #1073
keeps them that way and adds its own narrow test.

## Protocol impact

The status protocol message format is unchanged. Only the content of the
metrics map changes: two label values that stock Bee never sends are no
longer sent. Bee does not parse these values for any decision; salud reads
only the status fields, not the metrics map: nothing outside the generated
protobuf code reads it, in Bee v2.8.5 or in wasp (checked 2026-12-28). `make protocol-freeze` must
stay green.

## Measurement

1. The two tests above, each mutation-checked: moving either label value
   back to the shared histogram must fail them.
2. On a local test chain node that has run `ReserveContains`: a status
   request from the other node returns no `ReserveContains` label.

## Rollout and rollback

It goes out with the next build the fleet installs, after #1066. Rollback is
the previous binary. Local dashboards that read `ReserveContains` or
`localingest` from `bee_localstore_method_calls_duration` must read
`bee_localstore_method_calls_local_duration` instead.

## Upstream portability

None. This only keeps wasp-only labels local.

## Configuration

None.
