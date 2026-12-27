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

## Results

Not yet run.
