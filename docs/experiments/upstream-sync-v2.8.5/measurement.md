# Measurement: bench gate for the Bee v2.8.5 sync

Issue: [#962](https://github.com/crtahlin/wasp/issues/962). Pull request:
[#1065](https://github.com/crtahlin/wasp/pull/1065). The conditions and
their order are the ones in the latest comment on #962. This file fixes
each condition's pass rule before the first run (rule 7 in `AGENTS.md`), then
records the runs.

## Builds

| Role | Commit | Version string | sha256 prefix of the linux/amd64 binary |
|---|---|---|---|
| Sync build (branch `sync/upstream/v2.8.5`) | `c47dcdf83` | `0.1.6-rc.3-c47dcdf83` | `d207f112985cb0cf` |
| Comparison: current release candidate v0.1.6-rc.3 | `a84719d7` | `0.1.6-rc.3-a84719d7` | `92118f94359bb4a8` (release asset, checked against the release checksums) |

Both are built with `make binary` and carry `GOEXPERIMENT=nogreenteagc`
(checked with `go version -m`). The sync build was built for linux/amd64
from a clean checkout of `c47dcdf83`. The local test chain needs binaries
built with `REACHABILITY_OVERRIDE_PUBLIC=true` (see
`docs/agent-playbooks/local-test-chain.md`); both commits are built that way
for darwin/arm64 for those runs, and their sha256 prefixes are recorded in
the results.

## Where each condition can run

Three places are available:

- **The bench-1 Sepolia node** (staked full node, Sepolia testnet,
  v0.9.5-rc1 redistribution contract). It is reached only through two
  existing operator scripts: one that points the node's unit at a given
  build, and one read-only status script that prints the node's health, its
  lottery state, two first-block reveal metrics and the lottery log lines.
- **Public Sepolia chain data**, read from a public RPC endpoint without any
  credential: the node's lottery transactions and their fee fields.
- **The local test chain** (`scripts/localchain/`, anvil with the real
  storage-incentive contracts, network ID 4242) on the operator's
  workstation, which is not a bench host. Two builds can run side by side
  on one chain (`LC_BIN_N<i>`).

Nothing else on the bench host can be changed or read in this gate. Rule 16
in `AGENTS.md` allows host access only through the existing ssh configuration
and existing scripts that use secrets without printing them; no existing
script swaps the bench-1 mainnet node's build, reads its metrics, uploads
through a bench node or starts a throwaway node, and writing a new script
that uses the host credentials was refused. Conditions that need those
operations are recorded below as not run, with the reason and a proposal.

General rules for every condition:

- At least three runs per condition and build, with the spread.
- Matched node state: the same node, chain and data directory for both
  builds where the condition compares builds; on the Sepolia node, rounds
  are compared only while `isFullySynced` and `isHealthy` are true.
- A run in which the node has no peers, or is not doing the work the
  condition is about, is recorded as an invalid run, not as a pass.
- bench-1 and bench-2 share one host: one measurement at a time, and the
  workstation's `com.wasp.rchash` agent is paused for the whole gate.
- The Sepolia lottery node is restarted only after a played round's reveal
  is mined, and never during a claim phase.

## Conditions and pass rules

### 1. Pushsync on a node with `reserve-capacity-doubling`

What: `ErrFwdOut` refusals (`bee_pushsync_chunk_forward_out`), the want-self
stored and refused counters (`want_self_stored_total`,
`out_of_depth_storing`), and the receipt rate (`receipts_signed_total`), on
the bench-1 mainnet node (doubling 2), rc.3 against the sync build, three
windows of one hour each per build after a 30-minute settle.

Pass rule: on the sync build, reserve size within the radius is not more
than 1 % below the rc.3 level at the same storage radius and committed
depth; the reserve sample (`/rchash` at the committed depth with the node's
overlay as the first anchor and three fixed second anchors) gives the same
hash on both builds; and receipts signed per hour are not below the lowest
rc.3 window by more than the spread of the rc.3 windows. A share of
`ErrFwdOut` refusals above 10 % of deliveries received is reported as a Bee
default to review, not as a failure.

### 2. Uploads from a stock origin and from a light origin

What: with the shallow-receipt tolerance gone, the rate of HTTP 500 `could
not sync chunk` and of slow uploads (over 60 s for 1 MB), for uploads from a
stock Bee v2.8.5 origin and from a light wasp origin, 3 runs of 20 uploads
each, against rc.3 forwarders and against sync-build forwarders.

Pass rule: the 500 rate with sync-build forwarders is not higher than with
rc.3 forwarders by more than one upload in 20 in any run, and the median
upload time is not more than 1.5 times the rc.3 median.

### 3. Forwarders with both pushsync options unset

What: `pushsync-wait-on-overdraft` and `pushsync-widen-on-want-self` unset
(Bee v2.8.5 behaviour) on a busy mainnet forwarder: stream hold time
(`bee_pushsync_total_handler_time`), how often the search widens
(`want_self_widened_total`), uncapped overdraft waits
(`want_self_overdraft_wait_total`) and `inflight_rejected`, three windows of
one hour each.

Pass rule: the 99th percentile handler time is below 30 s (the delivery
context) in every window and not more than twice the rc.3 value; uncapped
overdraft waits are less than 1 % of deliveries received.

### 4. 512 inbound streams per peer, 24-hour soak

What: `p2p-inbound-stream-limits` off, libp2p v0.52, on a mainnet node for
24 hours: peer count and connection errors, with load evidence (peers above
zero and load above idle, as `test-bench.md` requires).

Pass rule: the peer count after 24 hours is not below 80 % of the rc.3 level
on the same node, the node never restarts, and the rate of `stream reset`
and resource-limit errors per hour is not more than twice the rc.3 rate.

### 5. Private-address dial gater

What: Bee v2.8.5 refuses outbound dials to private addresses unless
`allow-private-cidrs` is set. On the local test chain the nodes reach each
other only over 127.0.0.1. Three runs per arm, each a node restart followed
by `POST /connect` to the other node's loopback address:

- arm A: sync build, `allow-private-cidrs` removed from its configuration;
- arm B: rc.3 with the same configuration;
- arm C: sync build with `allow-private-cidrs: true`.

Pass rule: arm A refuses the dial and the node ends with no peer; arms B and
C connect in every run. That result is the expected behaviour, not a
failure. It becomes a failure only if bench nodes lose peers they need: on
the Sepolia node the connected peer count on the sync build, read with the
status script, must not fall below 80 % of the count on the build before it.

### 6. Batch purchase and stake deposit with the 120 s limit and the 504 answer

What: on the local test chain, with the block time raised above 120 s, a
batch purchase (`POST /stamps`) and a stake deposit (`POST /stake`) through
the sync build's API, three runs each. After each 504, the chain is mined
and the node's `GET /stamps` and `GET /stake` are read.

Pass rule: each request answers 504 with a transaction hash after 120 s
(within 10 s), the transaction is mined later, and each request produces
exactly one batch or one deposit (no duplicate). The 1,000,000 gas floor
fits the Sepolia node's wallet: its native balance, read from the public
chain, covers at least 10 transactions of 1,000,000 gas at the highest
`maxFeePerGas` the node used in its recent lottery transactions. The
out-of-gas resend cannot be caused with the real contracts (the floor is
above what a purchase uses); it is covered by unit tests only, and this
file says so.

### 7. Lottery on the bench-1 Sepolia node

What: the sync build on the Sepolia node, on the v0.9.5-rc1 contract, until
it has played at least three rounds; rounds the node played on rc.3 and on
the #1062 build before the swap are the comparison. On the local test chain
the same comparison runs with one node per build on one chain.

Pass rule:

- every commit, reveal and claim the sync build sends is mined in its own
  phase; no lottery transaction reverts;
- the #1062 first-block reveal still lands: in each played round the log
  shows `sending the reveal at the last block of the commit phase` and
  `reveal mined` with `first_reveal_block=true`;
- pricing is the same as on rc.3: for each transaction type the gas limit
  and the fee fields (`maxPriorityFeePerGas` and `maxFeePerGas` relative
  to the base fee of the block before) follow the same rule as on rc.3, read
  from the public chain data. On the local test chain, where both builds see
  the same chain, the values must be equal for the same round phase;
- the node plays on v0.9.5-rc1 only, never on the retired contract.

### 8. Rollback from the sync build to rc.3

What: on the local test chain, a node that ran the sync build (bought a
batch, played rounds) is stopped and started on rc.3: three runs after a
clean stop, three after `kill -9`. On the Sepolia node, the final return to
rc.3 at the end of the gate is a fourth clean run.

Pass rule: rc.3 starts on the data directory the sync build left, reaches
`/readiness` 200, keeps its batches (`GET /stamps` lists the same batch IDs
as usable), and plays the next round it is selected for. After `kill -9` the
node also starts, and either keeps or rebuilds its batch store from the
chain, ending with the same usable batches. The postage snapshot replay
cannot run on the local chain (no snapshot exists there,
`skip-postage-snapshot: true`), so that part is recorded as not run.

### 9. Configuration compatibility

What: a v0.1.6 configuration with `node-mode` unset starts unchanged (#959).
Runs: the Sepolia node on the sync build with its unchanged v0.1.6
configuration (one run); the local test chain nodes' configuration (full node,
`swap-enable: false`, no `node-mode`) on each build (two runs); and an
ultra-light configuration (`full-node: false`, `swap-enable: false`, no
`node-mode`) started on each build on the workstation (three runs).

Pass rule: on each run the sync build starts, and `beeMode` in `/status` (and
`/node` where it answers) is the same as on rc.3 with the same file.

### 10. Chunk exchange in both directions

What: on the local test chain, node n1 on the sync build and node n2 on
rc.3, connected only to each other. Three runs per direction: upload 1 MB of
fresh random data on one node, download it on the other with
`Swarm-Cache: false`.

Pass rule: every download returns the uploaded bytes (checksum equal) in
both directions, and the downloading node's retrieval metrics show the
chunks came from the other node.

### 11. Play eligibility stays on the summed sync rate

What: SWIP-44 per-bin eligibility is not taken (#957). Checked in the code
and on the Sepolia node.

Pass rule: the full-sync check in `pkg/node/node.go` still reads
`pullerService.SyncRate()` (the summed rate), unchanged from rc.3; and on the
sync build the Sepolia node reports `isFullySynced: true` and plays each
round it is selected for (the same three rounds as condition 7).

## Pass rules for conditions 1 to 4 as run under #1066

Issue [#1066](https://github.com/crtahlin/wasp/issues/1066). Conditions 1
to 4 did not run on 2026-12-27 (see "Not run, and how to cover it" below).
The operator has since allowed host access for this gate through private
wrapper scripts that use the bench credentials without printing them. This
section fixes, before the first run, how conditions 1 to 4 run and where the
rules above change. Where it says nothing, the rules above apply.

### Builds for these runs

| Role | Commit | sha256 prefix of the linux/amd64 binary |
|---|---|---|
| Build under test, first chosen: `origin/main`, which carries the sync (#1065) and the Bee version on the wire (#1070) | `9628aa62b` | `93bf1293018bf0ee` |
| Build under test for the soak (see below): `origin/main` with #1075 | `af8c8adee` | `ed83548031211eea` |
| Comparison: v0.1.6-rc.3 release asset | `a84719d7` | `92118f94359bb4a8` |

The main build is built with `make binary` for linux/amd64 from a clean
checkout and carries `GOEXPERIMENT=nogreenteagc` (`go version -m`). It
replaces the sync branch build `c47dcdf83` of the runs above, because the
fleet will get `main`, not the branch.

**Change made during the rc.3 windows, before the soak started:** the fleet
build must also carry #1075 (merged as `af8c8adee`, #1077), which changes
only where the storer's duration metrics are recorded, so that the labels in
the status protocol match Bee v2.8.5; `git diff 9628aa62b af8c8adee` touches
`pkg/storer` metrics code and tests and documentation only. The soak and the
reserve samples on main therefore run `af8c8adee` (linux/amd64 sha256
prefix `ed83548031211eea`, built with `make binary` from a clean export of
that commit, `GOEXPERIMENT=nogreenteagc`). Condition 2 had already started
on the local chain with `9628aa62b` in its main arm and light origin and
keeps that build to the end of the series; the results say which commit
each run and window used.

### The node for conditions 1, 3 and 4

The bench-1 mainnet node: full node, `reserve-capacity-doubling: 2`
(storage radius 8, committed depth 10 when this was written), unstaked, so it
never plays, Pebble storage engine, about 160 connected peers. Its
configuration sets neither `pushsync-wait-on-overdraft` nor
`pushsync-widen-on-want-self` nor `p2p-inbound-stream-limits` (read from the
file before the run), so one schedule covers conditions 1, 3 and 4 at once.
Before the run it runs wasp 0.1.5 (`0.1.5-f74c558a`) through a systemd
drop-in; that build and that drop-in are put back at the end.

Schedule, on the same node, data directory and configuration:

1. Switch to rc.3 (one restart). In the same restart the
   `withdrawal-addresses-whitelist` line that the #1046 run left in the
   configuration is removed; it does not affect pushsync or libp2p.
2. Settle for 30 minutes, then three rc.3 windows of 3 hours each, back to
   back (R1 to R3).
3. Three reserve samples on rc.3 (below), then switch to the main build (one
   restart), settle for 30 minutes and take three samples on main.
4. The 24-hour soak on main, in eight windows of 3 hours each (M1 to M8).
5. Put back the build the node had before (one restart).

A read-only script reads the node every 15 minutes: the pushsync and libp2p
metrics, `/status`, `/peers`, `/topology`, the process's resident memory,
the unit's restart count, the load average, and counts of log lines since
the previous reading. A window's value of a counter is the difference
between its first and last reading; a restart inside a window makes that
window invalid. No other load is put on the node; it works only for the
network.

Mainnet upload traffic changes over the day, and the rc.3 windows and the
main windows fall at different times of day. So rates per hour can differ
for reasons other than the build. The primary figure for each pushsync
quantity is therefore its count **per delivery received**
(`bee_pushsync_total_received`), the node's unit of work (rule 7); rates per
hour are reported beside it. A window with fewer than 500 deliveries is
reported but not used for a pass or fail.

bench-1 and bench-2 share one host. Nothing else is measured on that host
during the windows by this gate, and the workstation's `com.wasp.rchash`
agent is unloaded from the first rc.3 window to the end of the soak. The
bench-1 Sepolia node on the same host is not changed. The fee probe of
another session may run and is left alone.

### Condition 1, as run

Counters, both builds where they exist: `receipts_signed_total`,
`want_self_stored_total{depth}`, `want_self_out_of_radius_total`,
`total_received`. On main only, because rc.3 does not have them:
`chunk_forward_out` (`ErrFwdOut`), `out_of_depth_storing`.

Pass rule:

- **Receipts:** receipts signed per delivery received in the lowest main
  window is not below the lowest rc.3 window by more than the spread
  (highest minus lowest) of the three rc.3 windows.
- **Reserve size:** `reserveSizeWithinRadius` on main, at the same storage
  radius and committed depth, is not more than 1 % below the last rc.3
  reading. If the radius or committed depth changes, the comparison is
  recorded as not matched instead of passed or failed.
- **Reserve sample:** `/rchash` at the committed depth with the node's
  overlay as the first anchor and three fixed second anchors (A, B, C), run
  once each on rc.3 right before the switch and on main right after the
  settle. Anchor A is run twice on rc.3, about 10 minutes apart, as a
  control: on a live node new chunks arrive all the time and can change the
  sample without any change of build. If the control gives two different
  hashes, equal hashes across builds cannot be expected, and the rule is
  instead: each sample on main finishes without error, and its chunk count
  in the sampled neighbourhood (`TotalIterated` in the log line `reserve
  sampler finished`) is within 1 % of the rc.3 run with the same anchor.
  The samples are started only in the commit or reveal phase of the Sepolia
  node on the same host, never in its claim phase, when it may be sampling
  itself.
- **`ErrFwdOut`:** a share above 10 % of deliveries received is reported as
  a Bee default to review, not as a failure (as above).

### Condition 3, as run

With both options unset, rc.3 stores a chunk here when no healthy peer is
closer or closer peers are in overdraft, and main follows Bee v2.8.5: it
widens the search to any closer peer and waits for the overdraft refresh
without a cap. Read: `total_handler_time` by status, `want_self_widened_total`,
`want_self_overdraft_wait_total`, `overdraft_refresh`, `inflight_rejected`
(main only).

Pass rule, in every main window:

- the share of handler calls above 10 s, the largest finite bucket of
  `total_handler_time`, is below 1 %, which puts the 99th percentile below
  10 s and so below the 30 s delivery context (the histogram cannot resolve
  a percentile above 10 s, so "below 30 s" is tested this way);
- the 99th percentile, read as the upper bound of its bucket, is not more
  than twice the highest rc.3 window's (one bucket step up is allowed when
  the rc.3 value sits at a bucket boundary, since buckets are 2 to 2.5
  times apart);
- uncapped overdraft waits (`want_self_overdraft_wait_total`) are below 1 %
  of deliveries received.

`want_self_widened_total` counts widened searches that found a closer peer;
with the option off it does not separate reachable from unreachable peers,
so it is reported as an upper bound on widening to unreachable peers.
`inflight_rejected` per delivery is reported; it has no rc.3 counterpart.

### Condition 4, as run

The soak is the 24 hours of M1 to M8. The per-peer limit of 512 inbound
streams is enforced inside libp2p's resource manager, which wasp does not
count when it refuses a stream, so the evidence is read from three places:
`bee_libp2p_inbound_streams_per_peer_high_water` (the most inbound streams
any one peer held; it shows how close a peer came to 512), the log lines
with `resource limit` or `resource scope`, and the stream counters
(`stream_reset_count`, `streams_refused_by_peer_total`,
`stream_handler_error_reset_count`, `disconnect_count`).

Pass rule:

- the node does not restart during the soak (`NRestarts` unchanged, the
  same process ID);
- peers above zero and load above idle in every reading (load evidence, as
  `test-bench.md` requires); a reading without it makes the soak invalid,
  not passed;
- the connected peer count in the last hour of the soak is not below 80 %
  of the mean over the three rc.3 windows;
- stream resets per hour and resource-limit log lines per hour, averaged
  over the soak, are not more than twice the rc.3 average;
- resident memory: at the uptime the rc.3 run ended (about 9.5 hours after
  its start), main uses not more than 1.5 times rc.3's memory, and on main
  it grows by less than 50 % from hour 12 to hour 24 of the soak (a larger
  growth is reported as a possible leak).

### Condition 2, as run

On the local test chain on the workstation (not a bench host), with the
harness of `scripts/localchain/` (copied outside the repository and
extended so that chosen nodes start as light nodes and a stock Bee node
gets no wasp-only setting), 2 s blocks, 152-block rounds:

- forwarders and storers: four wasp full nodes, `n1` to `n4`, with the
  harness's reserve of 4,096 chunks, so their storage radius rises above 0
  as data arrives;
- the stock origin: `n5`, stock Bee v2.8.5 built from the upstream tag, as
  a light node. A stock full node is not used as an origin: stock Bee
  refuses the `reserve-capacity` setting, so its reserve would be the
  default 4 million chunks, it would stay at radius 0 and store many
  uploaded chunks itself, and the strict receipt check would rarely run;
- the light origin: `n6`, the main build as a light node.

The wasp binaries are built for darwin/arm64 with
`REACHABILITY_OVERRIDE_PUBLIC=true` (rc.3 from `a84719d7`, main from
`9628aa62b`); the sha256 prefixes go into the results. Each origin buys its
own batch.

Arms: R, forwarders on rc.3; M, forwarders on main. Six runs on one chain,
in the order R, M, R, M, R, M, switching the four forwarders' binary between
runs (stop, start, wait for peers). In each run, 20 uploads per origin,
alternating between the two origins: each 1 MB of fresh random data to
`/bytes` with `Swarm-Deferred-Upload: false`, so the answer waits for the
receipts, with a client limit of 300 s. Recorded per upload: HTTP status,
body on a non-201 answer, time. Recorded per run: the origins'
`shallow_receipt` counters, and the forwarders' want-self counters and
storage radii.

Pass rule: for each origin, the number of HTTP 500 `could not sync chunk`
answers in an M run is not higher than in the R run before it by more than
one in 20, and the median upload time over the three M runs is not more than
1.5 times the median over the three R runs. Slow uploads (over 60 s) are
counted and reported. Known limit: the local chain has six nodes on one
machine and none of mainnet's peer mix, so it tests the receipt rules
between these builds, not mainnet's uneven neighbourhoods.

**Amendment after the first series, before the second.** In the first
series the four forwarders' overlays fell into only three of the four
neighbourhoods at radius 2 (none started with `01`), and their reserves of
4,096 chunks reached radius 2 after about nine uploads per origin, and
radius 3 later. From then on a quarter or more of each upload's chunks had
no node in their neighbourhood, so no build could give a valid receipt for
them, and every upload in both arms ended at the 300 s client limit. That
series compares nothing between the builds; it is reported as a stress
case only. The second series changes two things and keeps the rest:

- the four forwarders' overlays are mined into the four neighbourhoods at
  radius 2 (`target-neighborhood` `00`, `01`, `10`, `11`);
- each forwarder's reserve is 16,384 chunks (the harness fills it to half
  with 36,000 KB first), so the radius stays at 2 or below for the whole
  series. A run in which any forwarder's storage radius is above 2 is
  invalid, not passed or failed.

The pass rule is unchanged.

### The Sepolia part of condition 6

It needs a batch purchase and a stake deposit through the bench-1 Sepolia
node's API on a build that has the 120 s limit and the 504 answer. That node
runs rc.3, which has neither (the rc.3 control in the local chain series
above answered after more than 400 s), and its build is not to be changed
for this gate. A call on rc.3 would therefore test nothing about the main
build and would change a staked node's stake. It is not run; this file says
so in the results.

## Results

Run on 2026-12-27. The pass rules above were committed before the first run
(`45c2a9f77`).

### Summary

| # | Condition | Where | Runs | Result |
|---|---|---|---|---|
| 1 | Pushsync with reserve capacity doubling | not run on 2026-12-27 | 0 | run under #1066: see "Results of conditions 1 to 4 (#1066)" |
| 2 | Uploads from stock and light origins | not run on 2026-12-27 | 0 | run under #1066: see below |
| 3 | Forwarders with both pushsync options unset | not run on 2026-12-27 | 0 | run under #1066: see below |
| 4 | 512 inbound streams, 24-hour soak | not run on 2026-12-27 | 0 | run under #1066: see below |
| 5 | Private-address dial gater | local test chain, Sepolia node | 9 + 1 | pass, with a correction to the expected result (see below) |
| 6 | 120 s limit and 504 answer | local test chain, public Sepolia data | 6 + 7 + 1 control | pass |
| 7 | Lottery | Sepolia node, local test chain | 3 + 9 | pass |
| 8 | Rollback to rc.3 | local test chain, Sepolia node | 6 + 1 | pass; snapshot replay not run |
| 9 | Configuration compatibility | Sepolia node, local test chain, workstation | 1 + 2 + 6 | pass |
| 10 | Chunk exchange in both directions | local test chain | 6 | pass |
| 11 | Play eligibility on the summed sync rate | code, Sepolia node | code + 15 rounds | pass |

No Bee default failed a pass rule in the conditions that ran. The drop in
the Sepolia node's reserve after the swap was checked and is normal batch
expiry on chain (see "The Sepolia node's reserve after the swap"). Conditions 1 to
4 are the ones that test the Bee defaults most directly, and they did not
run; the gate is therefore not complete.

### Set-up

- **Sepolia node:** the bench-1 testnet node (staked full node, storage
  radius 2, about 3 million chunks in its reserve, 17 connected peers). It
  ran the #1062 build `783d2cd51` before the gate. The sync build was
  deployed on 2026-12-27 at 13:18 CET, in the commit phase of round 81731,
  a round the node was not selected for; the round before (81730) had its
  reveal mined at 12:52. The status script and a 5-minute log of it are
  the only reads of the node. A fee probe from another session runs on the
  same host; it was left alone.
- **Public Sepolia data:** every lottery transaction from the node's wallet
  in blocks 12415500 to 12423116 (rc.3 and then the #1062 build) and from
  12423116 on (sync build), with fee fields, gas limit, gas used and the
  base fee of the block before, read from a public RPC endpoint.
- **Local test chain:** `scripts/localchain/` from `c47dcdf83`, anvil
  1.5.1, v0.9.4 contracts, 2 s blocks, 152-block rounds, two nodes on one
  chain: n1 on the sync build, n2 on rc.3. Both binaries built for
  darwin/arm64 with `REACHABILITY_OVERRIDE_PUBLIC=true`: rc.3 from
  `a84719d7` (sha256 `6b411a051508442e`), the sync build from `45c2a9f77`,
  which is `c47dcdf83` plus this file only (sha256 `6c8fbc900cca2cb7`).
- **Workstation runs (condition 9):** the darwin/arm64 rc.3 release binary
  (sha256 `7d35d0190ebbcd0d`) and the local sync build above.
- The workstation's `com.wasp.rchash` agent was paused from 13:05 CET for
  the whole gate. Nothing else ran on the bench host on behalf of this gate;
  bench-2 and the bench-1 mainnet node were not touched.

### 5. Private-address dial gater

Local test chain, node n1, each run a restart followed by `POST /connect`
to n2's loopback address and to the same address with a closed port.

| Arm | Build | `allow-private-cidrs` | Answer in each of 3 runs | Peers after |
|---|---|---|---|---|
| A | sync | not set | 500 `network status unknown: no supported addresses` | 0, 0, 0 |
| B | rc.3 | not set | 500 `network status unknown: no supported addresses` | 0, 0, 0 |
| C | sync | `true` | 200, connected | 1, 1, 1 |

The pass rule expected arm B to connect. It did not: rc.3 already refuses
dials to loopback and private IP addresses when `allow-private-cidrs` is not
set, with the same answer as the sync build. So for addresses given as IP
addresses the gater changes nothing compared with rc.3; what Bee v2.8.5 adds
(DNS names that resolve to private addresses, checked in the notes, not
measured here) did not occur in this set-up. Without the setting neither
build reached `/readiness` 200 within 300 s, because it had no peer.

On the Sepolia node, which peers over public addresses, the connected peer
count was 17 before the swap and 17 three hours after it on the sync
build (neighbourhood size 7 both times). Pass: no bench node that connected
before loses peers it needs. Not checked: bench-1 and bench-2 peering with
each other (their configurations cannot be read in this gate).

### 6. 120 s receipt limit and the 504 answer

Local test chain, node n1 (sync build) unless stated. Three series:

**Series 1, blocks every 150 s (the node still configured for 2 s
blocks).** Three batch purchases and three stake deposits. Every request
answered 504 `approval was not mined before the wait timed out` after
120.0 s, without a transaction hash. In each case the token approval was
mined later and the node sent nothing else: no purchase and no deposit
transaction, so a client that tries again cannot buy twice. Control on n2
(rc.3): the purchase request had no answer after 400 s (client timeout);
its approval and purchase were mined about 150 s and 300 s after the
request.

**Series 2, blocks every 2 s, the purchase or deposit receipt hidden past
the limit.** As soon as the purchase or deposit transaction reached the
pool, n1's endpoint proxy was switched to act 65 blocks (130 s) behind
(`fault lag n1 65`), and back after the answer.

| Run | Operation | Answer | Time to answer | Transactions sent by the node | Mined | Result on chain |
|---|---|---|---|---|---|---|
| 1 | batch purchase | 504 with the purchase hash | 126.0 s | approve, createBatch | both, status 1 | one batch |
| 2 | batch purchase | 504 with the purchase hash | 122.0 s | approve, createBatch | both, status 1 | one batch |
| 3 | batch purchase | 504 with the purchase hash | 122.0 s | approve, createBatch | both, status 1 | one batch |
| 4 | batch purchase | 504 with the purchase hash | 122.0 s | approve, createBatch | both, status 1 | one batch |
| 5 | stake deposit | 504 with the deposit hash | 122.0 s | approve, deposit | both, status 1 | stake up by exactly the amount |
| 6 | stake deposit | 504 with the deposit hash | 122.0 s | approve, deposit | both, status 1 | stake up by exactly the amount |
| 7 | stake deposit | 504 with the deposit hash | 122.0 s | approve, deposit | both, status 1 | stake up by exactly the amount |

One more purchase run is left out of the table as invalid for this arm: both
of its transactions were mined in one block before the fault could be
switched, and it answered 201 after 4.1 s with one batch. A baseline
purchase with no fault answered 201 after 44.1 s. The transactions per run
were counted from the node's nonces on chain, so a duplicate would show.

Pass for the answer and for duplicates: each 504 came 120 s after the
transaction it names (122 s to 126 s after the request, within the 10 s the
rule allows), the transaction was mined, and each request produced one
batch or one deposit.

**Observation, cause not established:** after series 2, `GET /stamps` and
`GET /batches` on n1 did not list the four batches bought with a 504, nor
the 201 baseline batch bought shortly before, nor two batches bought by
interrupted trial runs, although all seven were on chain. n2, which had no
fault, had four of the seven in its batch store. After
`node start n1 --resync` all seven were listed as usable on n1. The fault
makes the endpoint's head step back by 65 blocks; a hypothesis is that n1's
postage listener lost these events across that step back. The listener is
wasp's own code (the sync kept it, `notes.md`), and this was not tried on
rc.3, so this is not a finding about the sync. Proposed: a separate issue to
check the postage listener against an endpoint whose head steps back, on
rc.3 and on the sync build.

**Observation, both builds:** in series 1 (the chain's blocks 75 times
slower than the node's configured block time) and in a stopped trial with
hand-mined blocks, n1 reported an approval timeout although the approval
was mined within seconds of being sent, and rc.3 answered late in the
same set-up. This set-up does not occur with a correctly configured node,
and it is not specific to the sync.

**Gas floor and wallet balance on Sepolia:** the node's wallet held
0.0969 sETH (public chain, 2026-12-27). The highest `maxFeePerGas` of its
lottery transactions in the 14 rc.3 rounds was 56.4 Mwei (0.056 gwei), so
10 transactions at 1,000,000 gas cost at most 0.00056 sETH. Pass.

**Not covered:** the out-of-gas resend (unit tests only, as stated in the
pass rule), and a purchase or deposit through the Sepolia node's API (no
allowed way to call it).

### 7. Lottery

**Sepolia node**, sync build from 13:18 to 21:00 CET (rounds 81731 to
81745). Transactions read from the public chain; phase block is the block's
position in its 152-block round (commit 0 to 37, reveal 38 to 75, claim 76
to 151).

| Round | Build | Commit (phase block, gas limit) | Reveal (phase block, gas limit, log) | Claim | Status |
|---|---|---|---|---|---|
| 81736 | sync | 3, 800,000 | 38, 800,000, `first_reveal_block=true`, offset 38 | not won | all mined, status 1 |
| 81743 | sync | 3, 800,000 | 38, 800,000, `first_reveal_block=true`, offset 38 | won, phase block 78, gas limit 869,467 | all mined, status 1 |
| 81745 | sync | 2, 800,000 | 38, 800,000, `first_reveal_block=true`, offset 38 | not won | all mined, status 1 |

Each played round logged `sending the reveal at the last block of the
commit phase` one block before the reveal was mined. The node played on the
v0.9.5-rc1 redistribution contract (the reveals went to the same contract
address as the round 81730 reveal on the #1062 build). No lottery
transaction reverted.

Pricing, by transaction type, with the ratio (`maxFeePerGas` minus the tip)
divided by the base fee of the block before:

| Build | Rounds | Commit | Reveal | Claim |
|---|---|---|---|---|
| rc.3 | 14 rounds, 81681 to 81724 | ratio 3.88 to 4.09, gas limit 800,000, tip from the endpoint (3 wei to 11 Mwei) | ratio 4.00 to 4.16, gas limit 800,000 to 1,001,712 (estimated), tip from the endpoint | 4 claims, ratio 4.00, gas limit 800,000 to 904,567 |
| #1062 build | 81730 | ratio 4.00, 800,000, tip 220,000 | ratio 4.00, 800,000, tip 0.1 gwei | none |
| sync | 81736, 81743, 81745 | ratio 4.00, 800,000, tip 599 to 220,000 | ratio 4.00, 800,000, tip 0.1 gwei | 1 claim, ratio 4.00, gas limit 869,467 (estimated) |

The fee cap rule (about 4 times the base fee plus the tip) and the commit
gas limit are the same on all three builds. The fixed reveal gas limit and
the 0.1 gwei reveal tip floor differ from rc.3. Both come from #1062
(`firstBlockTipFloor` and `revealGasLimit` in `pkg/storageincentives`),
which is on `main` after rc.3, and the sync build prices exactly as the
#1062 build. Pass: nothing in the pricing comes from the Bee merge.

Selection: the node can play a round only when the round anchor is within
its storage radius (2) of its overlay. That proximity, read from the
contract's `currentRoundAnchor` in each round, was 2 or more in rounds
81736, 81743 and 81745 only. The node played all three of those rounds and
no others, so it missed none.

**Local test chain**, both builds on one chain, rounds 3 to 11 (before the
other conditions disturbed the chain):

| Node | Build | Rounds played | Commit phase blocks | Reveal phase blocks | Claim phase blocks | Reverts |
|---|---|---|---|---|---|---|
| n1 | sync | 3, 6, 8, 10 | 1 to 5 | 38 in every round | 79 to 81 | 0 |
| n2 | rc.3 | 3, 4, 5, 7, 9 (and 11, commit only) | 1 to 5 | 40 to 43 | 77 to 81 | 0 in these rounds |

Every transaction of both nodes in these rounds had gas limit 800,000, tip
1.5 gwei and `maxFeePerGas` equal to 4 times the base fee plus the tip:
identical on both builds. The sync build reveals in the first block of the
reveal phase (phase block 38), which is #1062 and is not in rc.3.

Later, while condition 6 changed the block time to 150 s, n2 (rc.3) sent its
round 11 reveal in the commit phase and it reverted (`NotRevealPhase`).
That was caused by the test (the node still assumed 2 s blocks) and is not
counted. n1 missed rounds 13 to 17 and 20 to 26 while conditions 6, 8 and 5
restarted it or cut it off from its peer; it played rounds 12, 18 and 19
with every transaction mined in its phase.

### 8. Rollback to rc.3

Local test chain, node n1, with 9 batches it owned and rounds it had played.
Each run: stop the sync build, start rc.3 on the same data directory, read,
then go back to the sync build.

| Run | How the sync build stopped | rc.3 `/readiness` 200 after | Batches before and after | Mode, peers |
|---|---|---|---|---|
| 1 | clean | 2 s | same 9, all usable | full, 1 |
| 2 | clean | 8 s | same 9, all usable | full, 1 |
| 3 | clean | 0 s | same 9, all usable | full, 1 |
| 4 | `kill -9` | 6 s | same 9, all usable | full, 1 |
| 5 | `kill -9` | 6 s | same 9, all usable | full, 1 |
| 6 | `kill -9` | 8 s | same 9, all usable | full, 1 |

After each `kill -9`, rc.3 logged `localstore sharky .DIRTY file exists:
starting recovery due to previous dirty exit` and kept the batch store
(rc.3 has no batch store reset after an unclean shutdown). The node played
lottery rounds between and after the rollbacks (`lastPlayedRound` rose from
12 to 18). Pass. The Sepolia node's return to rc.3 at the end of the gate is
recorded under "Bench host state": rc.3 started on the data directory
the sync build left after the round 81745 reveal was mined, and reached
health `ok` with 17 peers, `beeMode` full and its reserve intact.

Not run: the postage snapshot replay. The local chain has no snapshot, and
the bench-1 mainnet node, which has one, cannot be used in this gate.

### 9. Configuration compatibility

| Run | Configuration (no `node-mode`) | rc.3 | Sync build |
|---|---|---|---|
| Sepolia node | its unchanged v0.1.6 file | `beeMode` full | `beeMode` full, version `0.1.6-rc.3-c47dcdf83`, no restart |
| Local chain n1 and n2 | `full-node: true`, `swap-enable: false` | full | full |
| Workstation, 3 starts per build | `mainnet: true`, `full-node: false`, `swap-enable: false` | ultra-light, chequebook enabled, swap disabled, 3 of 3 | the same, 3 of 3 |

Pass.

### 10. Chunk exchange in both directions

Local test chain, n1 (sync) and n2 (rc.3), each other's only peer. 1 MB of
fresh random data per run, uploaded with `/bytes`, downloaded on the other
node with `Swarm-Cache: false`.

| Run | Direction | Upload | Download | Checksum | Pushsync to the other node | Chunks fetched by retrieval |
|---|---|---|---|---|---|---|
| 1 | sync to rc.3 | 201, 14.5 s | 200 | equal | 276 received | 0 |
| 1 | rc.3 to sync | 201, 10.9 s | 200 | equal | 276 received | 0 |
| 2 | sync to rc.3 | 201, 10.9 s | 200 | equal | 276 received | 0 |
| 2 | rc.3 to sync | 201, 10.9 s | 200 | equal | 276 received, 250 stored | 24 |
| 3 | sync to rc.3 | 201, 4.9 s | 200, 5.4 s | equal | 276 received, 131 stored | 188 |
| 3 | rc.3 to sync | 201, 10.9 s | 200, 1.2 s | equal | 276 received, 146 stored | 144 |

In runs 1 and 2 both nodes stored every chunk (storage radius 0), so the
download was served locally after pushsync and pull sync carried the chunks
across. From run 2 the reserves passed their capacity and the radius rose to
1, so each node stored only its half and fetched the rest from the other
node by retrieval, in both directions. Pass: 6 of 6 downloads equal; pushsync
and pull sync in both directions in every run, retrieval in both directions.

### 11. Play eligibility on the summed sync rate

Code: `pkg/node/node.go` on the sync branch still decides "fully synced"
with `syncedWithinThreshold(pullerService.SyncRate(), ...)`, and
`pkg/puller` is unchanged from `783d2cd51`; `SyncRate()` is the puller's
single summed rate. SWIP-44's per-bin check is not in the tree.

Sepolia node: in rounds 81731 to 81745 on the sync build it reported
`isFullySynced: true` in every 5-minute reading from 13:43 to 21:00 CET
(it read false at 13:23, five minutes after the restart), and it played every round it was selected for (81736,
81743, 81745). Pass.

### The Sepolia node's reserve after the swap

The node's reserve fell from 3,275,123 chunks (13:05, #1062 build) to
2,819,993 (16:19, sync build), and its batch commitment fell from
340,525,056 to 336,330,752 in the same interval. This was checked as a
possible defect of the sync (a batch store reset or missed batches at the
swap).

Measured from the public chain:

- The difference in commitment is 4,194,304 = 2^22, one depth-22 batch.
- The testnet postage contract's lowest-balance batch was a depth-22 batch.
  Its normalised balance fell below the contract's total outpayment at block
  12423063 (historical `eth_call` at each block from 12423060 to 12423066),
  about 13:06 CET. That is 12 minutes before the swap, while the #1062 build
  ran. A claim removed it from the contract by block 12423193.
- At 18:44 the commitment was 453,771,264: 336,330,752 plus 8 depth-24
  batches created on chain from block 12424329 (all valid), minus one
  depth-24 batch that expired on chain at block 12424617, below the node's
  last synced block 12424640. The sync build's batch store matches the chain
  exactly, so it did not miss a batch.

Cause: normal expiry of a batch on chain, not the sync. That the evicted
chunks are that batch's chunks is inferred from the sizes (a depth-22 batch
holds at most 1,048,576 chunks per neighbourhood at radius 2), not read from
the node: the allowed status script does not print the eviction log lines or
the batch list. The reserve was refilling afterwards (2,931,677 at 18:44).

After the return to rc.3 at 21:00 the commitment read 336,330,752, against
453,771,264 on the sync build at 18:44. The difference, 117,440,512, is
7 x 2^24: seven more depth-24 batches of one earlier purchase expired on
chain at blocks 12424674 to 12424838, between the two readings (expiry blocks
found by historical `eth_call`, as above). So rc.3 also reads the batch store
the sync build left in agreement with the chain.

### Bench host state

Before the gate (2026-12-27, 13:05 CET): the bench-1 testnet node on the
#1062 build `783d2cd51` through the drop-in `zz-chainprofile-gate.conf`, up
since 12:01, no restarts, 17 peers, fully synced; the bench-1 mainnet node
(`bee-provider`) on wasp 0.1.5, up 31 days, 166 peers, storage radius 8,
committed depth 10; host load 0.27; disk 78 % used. The fee probe of
another session was running and was not touched.

During the gate: the testnet node ran the sync build from 13:18:29 to
21:00:09 CET, started both times in a reveal or commit phase after the last
played round's reveal was mined, never in a claim phase. Nothing else on
the host was changed.

After the gate (21:06 CET): the testnet node on rc.3 (`0.1.6-rc.3-a84719d7`,
binary sha256 `92118f94359bb4a8`) through the same drop-in, which now names
the rc.3 binary; no restarts since 21:00:09; 17 peers; `beeMode` full;
reserve 3,031,581 chunks at storage radius 2; pull sync running. The
bench-1 mainnet node unchanged. The workstation's `com.wasp.rchash` agent
loaded again.

### Not run, and how to cover it

Conditions 1 to 4 and the Sepolia part of 6 need one of: swapping the build
of the bench-1 mainnet node and reading its metrics, uploading through a
bench node, calling the Sepolia node's API, or starting a throwaway node on
the bench host. None of the existing operator scripts does any of these, and
a new script that uses the host credentials was refused under rule 16. The
smallest change that covers them is two operator-reviewed scripts in the
private bench folder, used the same way as the existing gate scripts:

1. a build swap for the bench-1 mainnet node through a systemd drop-in,
   with a revert, like the testnet gate script;
2. a read-only metrics and status reader for that node that prints only the
   named metrics.

With these, conditions 1, 3 and 4 run together: three one-hour windows on
rc.3, then the sync build for 24 hours (the soak), with the condition 1
and 3 windows inside it, then the previous build restored. Condition 2
needs an uploading origin: on Sepolia, a light node funded from the testnet
node needs a withdrawal whitelist change, which this gate was not allowed
to make; the alternative is the local test chain with a stock Bee v2.8.5
binary as an extra node and a light wasp node, which covers the receipt
rules but not mainnet's peer mix.

## Results of conditions 1 to 4 (#1066)

Run from 2026-12-28 08:29 to 2026-12-29 19:31 CET under the pass rules in
"Pass rules for conditions 1 to 4 as run under #1066", committed before the
first run (`037b32db5`). Two amendments were each committed before the
part they concern: `70c4b9b2b` (the soak runs `af8c8adee`) and `7be18c846`
(the second local chain series). Every figure below is measured unless it
is marked as calculated (derived from measured figures) or as a hypothesis.

### Summary

| # | Condition | Where | Runs or windows | Result |
|---|---|---|---|---|
| 1 | Pushsync with reserve capacity doubling | bench-1 mainnet node | 3 rc.3 windows, 8 main windows, 4 + 3 reserve samples | pass; `ErrFwdOut` above 10 % of deliveries in 2 of 8 main windows, reported as a Bee default to review |
| 2 | Uploads from a stock and a light origin | local test chain | 3 valid pairs of runs (240 uploads), plus invalid runs reported separately | pass |
| 3 | Forwarders with both pushsync options unset | bench-1 mainnet node | 3 rc.3 windows, 8 main windows | pass |
| 4 | 512 inbound streams, 24-hour soak | bench-1 mainnet node | 24 hours, 97 readings | every measured criterion met; the load clause is not met in 10 of 97 readings (load average 0.00), see below |
| 6, Sepolia part | 504 through the Sepolia node's API | not run | 0 | not run: that node runs rc.3, which has no 120 s limit, and its build is not to be changed |

No condition failed a pass rule. One Bee v2.8.5 default is reported for
review, not as a failure: the `ErrFwdOut` refusal (condition 1).

### Builds and set-up

| Role | Commit | Where and when | sha256 prefix |
|---|---|---|---|
| rc.3, release asset | `a84719d7` | bench-1 mainnet node, 2026-12-28 08:29 to 18:37 | `92118f94359bb4a8` (linux/amd64) |
| main with #1075 | `af8c8adee` | bench-1 mainnet node, 2026-12-28 18:37 to 2026-12-29 19:31 | `ed83548031211eea` (linux/amd64) |
| rc.3, `REACHABILITY_OVERRIDE_PUBLIC=true` | `a84719d7` | local chain forwarders, arm R | `3572f56fe9318d8b` (darwin/arm64) |
| main, `REACHABILITY_OVERRIDE_PUBLIC=true` | `037b32db5` (`9628aa62b` plus this file only) | local chain forwarders, arm M, and the light origin | `c0a5682e6354a5b3` (darwin/arm64) |
| stock Bee v2.8.5, built from the upstream tag | `e7eff1854` | local chain stock origin | `f3a2e17ec8657f73` (darwin/arm64) |

All wasp builds carry `GOEXPERIMENT=nogreenteagc`. The first main build
chosen, `9628aa62b` (sha256 prefix `93bf1293018bf0ee`), was copied to the
host but never ran there: the soak moved to `af8c8adee` before it started.

The bench-1 mainnet node: full node, `reserve-capacity-doubling: 2`, storage
radius 8 and committed depth 10 throughout, reserve about 16.77 million
chunks, unstaked, Pebble storage engine. Before the run it ran wasp 0.1.5
(`0.1.5-f74c558a`) through its existing systemd drop-in. The switch to rc.3
also removed the `withdrawal-addresses-whitelist` line that the #1046 run
had left in its configuration; that line is the only difference from the
file before the run (checked with `diff` against a backup taken first). The
first start of rc.3 ran the rogue-chunk migration over 2,522,378 reserve
entries that are not content-addressed: it removed 0 and retyped 0, and the
node was ready 14 minutes after the switch. The main build was ready 1
minute after its switch. rc.3 windows R1 to R3: 2026-12-28 09:13 to 18:13.
Main windows M1 to M8: 2026-12-28 19:28 to 2026-12-29 19:28. A read-only
script read the node every 15 minutes; all 141 readings succeeded.

The workstation's `com.wasp.rchash` agent was unloaded from 2026-12-28
08:29 to the end of the run. Nothing else was measured on the shared host
by this gate. The bench-1 Sepolia node, bench-2 and the stake-1 node were
not changed. The reserve samples were started only while the Sepolia node
was in its commit or reveal phase.

### Condition 1

Table: bench-1 mainnet node, Swarm mainnet, doubling 2, per 3-hour window;
"per delivery" means per delivery received (`bee_pushsync_total_received`)

| Window | Build | Deliveries | Receipts per delivery | Receipts per hour | Forwarded per delivery | Want-self stores below committed depth per delivery | `ErrFwdOut` per delivery |
|---|---|---|---|---|---|---|---|
| R1 | rc.3 | 934 | 1.000 | 311 | 0 | 0 | no counter |
| R2 | rc.3 | 5,154 | 0.200 | 344 | 0.800 | 0.68 % | no counter |
| R3 | rc.3 | 5,174 | 0.269 | 464 | 0.731 | 1.14 % | no counter |
| M1 | main | 968 | 1.000 | 323 | 0 | 0 | 0 |
| M2 | main | 484 | 0.969 | 156 | 0.031 | 0 | 0 |
| M3 | main | 734 | 0.992 | 243 | 0.008 | 0 | 0 |
| M4 | main | 891 | 1.000 | 297 | 0 | 0 | 0 |
| M5 | main | 1,111 | 0.893 | 331 | 0.043 | 0 | 1.9 % |
| M6 | main | 2,656 | 0.471 | 417 | 0.435 | 0 | 9.4 % |
| M7 | main | 1,514 | 0.265 | 134 | 0.589 | 0 | 14.7 % |
| M8 | main | 1,579 | 0.163 | 86 | 0.671 | 0 | 16.5 % |

M2 had fewer than 500 deliveries and is reported but not used for a pass or
fail. `out_of_depth_storing` (main only) was 0 in every window.

- **Receipts: pass under the rule, but the rule cannot tell much here.**
  The lowest counted main window (M8, 0.163) is not below the lowest rc.3
  window (0.200) minus the rc.3 spread (1.000 minus 0.200, so 0.800)
  (calculated). The ratio follows the traffic mix more than the build: on
  rc.3 it went from 1.000 (R1, every delivery was for the node's own
  neighbourhood) to 0.200 (R2, 80 % of deliveries forwarded), on main from
  1.000 to 0.163. M8 is lower than every rc.3 window. In M6 to M8, forwarded
  deliveries (44 % to 67 %) and `ErrFwdOut` refusals (9 % to 17 %) together
  account for the drop (calculated from the counters). That the refusals,
  and not lost receipts for the node's own chunks, explain it is a
  hypothesis consistent with these counters; the windows cannot separate
  the two.
- **Reserve size: pass.** `reserveSizeWithinRadius` was 10,184,514 on rc.3
  right before the switch, 10,185,417 on main after the settle, and
  10,200,533 at the end of the soak, all at radius 8 and committed depth 10.
- **Reserve sample: pass.** `/rchash` at depth 10 with the node's overlay as
  first anchor. The same-build control on rc.3 (anchor A twice, 18 minutes
  apart) gave the same hash, so a comparison across builds is valid. All
  seven samples gave the same hash: rc.3 A, A, B, C and main A, B, C. Chunks
  iterated: rc.3 2,546,727 to 2,546,939; main 2,547,050 to 2,547,185, within
  0.02 % (calculated). Sample time 68 s to 126 s. The second anchor did not
  change the hash in any run.
- **Want-self stores:** rc.3 stored and receipted chunks below its committed
  depth in R2 and R3 (0.68 % and 1.14 % of deliveries); those receipts are
  the ones a strict uploader rejects as shallow. Main stored none in 24
  hours.
- **`ErrFwdOut`: reported as a Bee default to review.** Over the soak, main
  refused 7.6 % of deliveries with `ErrFwdOut` (calculated): above 10 % in
  M7 (14.7 %) and M8 (16.5 %). rc.3 has no such refusal. See "Bee default to
  review" below.

### Condition 2

Local test chain on the workstation, 2 s blocks, 152-block rounds. Four
wasp full nodes as forwarders, `n5` stock Bee v2.8.5 as a light origin,
`n6` main as a light origin, each origin with its own batch. Per run, 20
direct uploads (`Swarm-Deferred-Upload: false`) of 1 MB of fresh random data
per origin, alternating between the origins, client limit 300 s.

**Series 1, invalid, reported as a stress case.** The forwarders were not
mined into the neighbourhoods, and their reserve was 4,096 chunks. Run 1 (R)
had 19 uploads of 40 answer 201. Then the radius reached 2, with one of the
four neighbourhoods empty, and from that point every upload from either
origin ended at the 300 s limit: in the rest of run 1, in runs 2 (M) and 3
(R), and at the start of run 4 (M), when the series was stopped. The rc.3
forwarders stored 7,083 chunks outside their radius, and the origins counted
about 6,300 shallow receipts; the main forwarders refused such chunks
(`out_of_depth_storing`). No upload answered HTTP 500.

**Series 2 and 3, the measured runs.** The forwarders were mined into the
four radius-2 neighbourhoods, with a reserve of 16,384 chunks.

Table: local test chain, one chain per series, 20 uploads per origin per
run; radius is the four forwarders' storage radius before and after the run

| Series, run | Arm | Radius | Stock origin: 201 / at limit / 500, median s, over 60 s | Light origin: 201 / at limit / 500, median s, over 60 s | Origins' shallow receipts | Forwarders' stores outside radius | Forwarders' widened searches |
|---|---|---|---|---|---|---|---|
| 2, 1 | R | 0 to 1 | 20 / 0 / 0, 57.9, 3 | 20 / 0 / 0, 56.4, 4 | 474 | 906 | 0 |
| 2, 2 | M | 1 to 2 | 20 / 0 / 0, 56.7, 0 | 20 / 0 / 0, 57.3, 0 | 0 | 0 | 5,115 |
| 2, 3 | R | 1 to 2 | 20 / 0 / 0, 57.0, 4 | 20 / 0 / 0, 56.4, 2 | 425 | 1,290 | 0 |
| 2, 4 | M | 2 | 20 / 0 / 0, 54.0, 2 | 20 / 0 / 0, 55.5, 0 | 0 | 0 | 1,823 |
| 3, 1 | R | 0 to 1 | 20 / 0 / 0, 57.8, 3 | 20 / 0 / 0, 57.9, 3 | 491 | 931 | 0 |
| 3, 2 | M | 1 to 2 | 20 / 0 / 0, 57.9, 2 | 20 / 0 / 0, 58.2, 2 | 0 | 0 | 5,427 |

Runs 5 (R) and 6 (M) of series 2 are invalid under the amended rule. The
forwarders' radius rose to 3 during run 5, which leaves half the
neighbourhoods without a forwarder. In run 5 (rc.3) 31 of 40 uploads
answered 201 and 9 reached the limit; in run 6 (main) all 40 reached the
limit, with 40,955 refusals as `out_of_depth_storing` on the forwarders.
Series 3 (a fresh chain, one R run and one M run) was added in their place,
so that there are three valid pairs.

Pass: no upload answered HTTP 500 in any run, so the 500 count with main
forwarders was never higher than with rc.3 forwarders. Median upload time
over the three valid runs per arm: stock origin 57.8 s (R) and 56.4 s (M);
light origin 56.7 s (R) and 56.7 s (M); ratios 0.98 and 1.00 (calculated),
well inside 1.5. Uploads over 60 s: 19 of 120 on R, 6 of 120 on M.

What this shows, and what it does not. With every neighbourhood populated,
rc.3 forwarders store chunks outside their radius and so produce shallow
receipts; the strict origins retry them and still finish. Main forwarders
widen the search instead and produce no shallow receipts. With an empty
neighbourhood (series 1, and run 6 of series 2), uploads into it cannot
finish on either build, and both the stock and the wasp light origin wait
until the client gives up instead of answering 500. On main this happens
sooner, because its forwarders refuse such chunks instead of storing them.
A mainnet neighbourhood with no node is not expected, so this is recorded
as a property of the local chain set-up, not as a finding about mainnet.
Mainnet's uneven neighbourhood radii are not reproduced here.

### Condition 3

Table: bench-1 mainnet node, pushsync handler time (both statuses), per
3-hour window

| Window | Build | 99th percentile, upper bound of its bucket | Calls above 10 s | Uncapped overdraft waits | Widened searches per delivery | `inflight_rejected` per delivery |
|---|---|---|---|---|---|---|
| R1 | rc.3 | 0.1 s | 0 | 0 | 0 | no counter |
| R2 | rc.3 | 0.25 s | 0 | 0 | 0 | no counter |
| R3 | rc.3 | 0.25 s | 0 | 0 | 0 | no counter |
| M1 | main | 0.1 s | 0 | 0 | 0 | 0 |
| M2 | main | 0.5 s | 0 | 0 | 0 | 0 |
| M3 | main | 0.1 s | 0 | 0 | 0 | 0 |
| M4 | main | 0.05 s | 0 | 0 | 0 | 0 |
| M5 | main | 0.5 s | 0 | 0 | 0 | 4.5 % |
| M6 | main | 0.25 s | 0 | 0 | 1.36 % | 0 |
| M7 | main | 0.25 s | 0 | 0 | 1.06 % | 0 |
| M8 | main | 0.25 s | 0 | 0 | 0 | 0 |

Pass. No handler call took more than 10 s in any window, so the 99th
percentile is below 30 s. The highest main 99th percentile bucket, 0.5 s, is
twice the highest rc.3 bucket (0.25 s), which the rule allows. There was no
uncapped overdraft wait at all (`want_self_overdraft_wait_total` 0,
`overdraft_refresh` 0). Over the soak, widened searches were 0.52 % of
deliveries (an upper bound on widening to unreachable peers) and
`inflight_rejected` 0.50 % (calculated).

### Condition 4

Table: bench-1 mainnet node, `p2p-inbound-stream-limits` off on both builds

| Quantity | rc.3, R1 to R3 (9 h) | main soak, M1 to M8 (24 h, libp2p v0.52) |
|---|---|---|
| Process restarts | 0, one process | 0, one process, `NRestarts` 0 |
| Connected peers | 137 to 159, mean 147.8 | 147 to 161, mean 153.8; 156 to 159 in the last hour |
| Most inbound streams held by one peer (`inbound_streams_per_peer_high_water`) | 27 | 27 |
| Stream resets per hour (`stream_reset_count`) | 50,914 | 43,256 (0.85 times rc.3, calculated) |
| Log lines with `resource limit` or `resource scope` | 0 | 0 |
| `streams_refused_by_peer_total` | 0 | 0 |
| Resident memory | 614 to 747 MB; 737 MB at 9.7 h uptime | 534 to 688 MB; 557 to 639 MB at 9.4 to 9.9 h uptime; 606 MB at soak hour 12, 544 MB at hour 24 |
| Load average (1 min) | 0.05 to 1.67 | 0.00 to 7.45 |
| 15-minute intervals with pushsync deliveries | 36 of 36 | 96 of 96 |

Every measured criterion is met. There was no restart. Peers in the last
hour were at or above 105 % of the rc.3 mean (calculated; the rule asks for
80 %). Stream resets per hour were below rc.3, and there were no
resource-limit lines (the rule allows twice rc.3). Memory at matched uptime
was below rc.3 (the rule allows 1.5 times), and lower at hour 24 than at
hour 12 (the rule allows growth below 50 %). No peer came near the per-peer
limit of 512 inbound streams: the most any peer held at once was 27, on both
builds.

**The load clause is not met in full.** In 10 of the 97 readings the
1-minute load average was 0.00 (28 readings below 0.05), against none on
rc.3. Under the rule as written, those readings make the soak invalid
rather than passed. By the other measures the node was working throughout:
it never had fewer than 147 peers, and it received pushsync deliveries in
every one of the 96 intervals between readings. Why main shows more idle
readings is not explained; that main does less background work than rc.3 is
a hypothesis and was not checked.

### Bee default to review: the `ErrFwdOut` refusal

Bee v2.8.5 refuses a pushed chunk with `ErrFwdOut` when the sending peer is a
full node closer to the chunk than this node, that is, when the sender
forwarded the chunk away from its neighbourhood (`pkg/pushsync/pushsync.go`,
the `FwdOut` counter). rc.3 has no such check and handles the delivery like
any other. Evidence: over the 24-hour soak, the main build refused 753 of
9,937 deliveries this way (7.6 %, calculated): none in M1 to M4, then
1.9 %, 9.4 %, 14.7 % and 16.5 % in M5 to M8, above the 10 % reporting line
in two windows. These refusals make up most of the rise of
`total_handler_errors`, which was 8.4 % of deliveries over the soak against
0.5 % on rc.3 (calculated).

Assessment: the refusal is not shown to be harmful. The refused sender tries
another peer, the refusal stops a chunk from being carried away from its
neighbourhood, and it gives a strict uploader no shallow receipt. What this
gate cannot see is whether the refused deliveries then reach a storer.
Proposed: keep the Bee default, and review it again if a mainnet node shows
a rising `ErrFwdOut` share together with failed uploads. If a revert is
wanted, it is to remove the `closer` check from the handler, as in rc.3, so
that wasp again accepts deliveries that Bee refuses.

### Host state before and after

Before (2026-12-28 08:20 CET): the bench-1 mainnet node on `wasp-evict-old`
(`0.1.5-f74c558a`, sha256 prefix `fc3a6b3dcdd9593d`) through the drop-in
`evict-baseline.conf`, up since 2026-12-27 22:28 with no restarts, 159
peers, radius 8, committed depth 10. Its configuration still had the #1046
`withdrawal-addresses-whitelist` line. Host load 0.07, disk 78 % used. The
Sepolia node on rc.3.

During the run: one added drop-in pointed the unit first at rc.3 and then at
main; the main binaries were copied to the host. The mainnet node was
restarted three times in all: to rc.3 (with the whitelist line removed), to
main, and back.

After (2026-12-29 19:31 CET): the added drop-in and the main binaries are
removed, so the unit again runs `wasp-evict-old` through
`evict-baseline.conf`. It was ready after 2 minutes, with 149 peers at
19:33, and has not restarted since. Its configuration is the one from
before the run, less the whitelist line. A backup of the configuration
taken before the run stays on the host. The workstation's
`com.wasp.rchash` agent is loaded again.
