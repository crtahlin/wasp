# Local test chain

A private chain on one machine, with a chosen block time and a chosen round
length, the real storage-incentive contracts and N staked wasp nodes. It is
test tooling for the chain-profile work (issue
[#913](https://github.com/crtahlin/wasp/issues/913), specified in
`docs/experiments/chain-profile/spec.md`, section 14). The scripts are in
`scripts/localchain/`.

Terms used below:

- **Round length** (`L`): the number of blocks in one lottery round. The
  contracts call it `ROUND_LENGTH`. Gnosis uses 152.
- **Phase block**: the position of a block inside its round, `block % L`.
- **Contract round**: `block / L` with the deployed `L`. A node with a
  different length compiled in counts rounds differently; the scripts always
  report the contract's round.

## What it builds

| Part | What | Default |
|---|---|---|
| Chain | anvil (from Foundry) on `127.0.0.1`, chain ID 12345, gas limit 17,000,000, transactions ordered by fee, started at block 0. It mines one block per transaction until the contracts are deployed (and, with `start`, the nodes are staked), then one block every `LC_BLOCK_TIME` seconds; see "Mining during the setup" | 1 s blocks |
| Contracts | Built inside the `ethersphere/bee-localchain:0.9.4` image from its sources (storage-incentives commit `169795d6ac31034d439efde58b4d169b5f8ea089`, which matches `go-storage-incentives-abi` v0.9.4), then deployed with the image's own deploy scripts | `L` = 152 |
| Nodes | wasp nodes with fresh keys, funded and staked by the scripts, network ID 4242 | 2 nodes |
| Endpoint per node | a small proxy (`rpcproxy.py`) between each node and anvil, so endpoint faults can be switched on without a restart | passes everything |

The default run (1 s blocks, 152-block rounds, v0.9.4 contracts) follows the
same steps as the private chain on `bench-1` that earlier specs used, so
results stay comparable. The differences are listed under "Deviations from
production".

## Before you start

- Docker, Foundry (`anvil`, `cast`), Go, Python 3 and `nc`.
- The image: `docker pull ethersphere/bee-localchain:0.9.4`.
- The first build downloads the Solidity compiler 0.8.19 (a few MB) into
  `~/.cache/wasp-localchain/hardhat`; later builds are offline.
- A wasp binary built for loopback clusters:

  ```bash
  make binary REACHABILITY_OVERRIDE_PUBLIC=true
  ```

  Without it, pushsync never stores on a peer, because on loopback the node
  never considers itself publicly reachable.
- **Check the host first.** The scripts refuse to start with less than 4 GB
  of memory available (`LC_MIN_FREE_MB`). One anvil and two nodes are light,
  but do not start a run while a measurement runs elsewhere on the same host,
  and never run two of these chains at once. On a bench host, follow
  `docs/agent-playbooks/test-bench.md` as well.

## Commands

Everything is `scripts/localchain/localchain.sh COMMAND`, configured by
environment variables:

| Variable | Meaning | Default |
|---|---|---|
| `LC_BLOCK_TIME` | seconds per block, fractions allowed (0.25, 1, 2, 5, 12) | 1 |
| `LC_ROUND_LENGTH` | `L` compiled into the contracts, 32 to 65535 | 152 |
| `LC_NODES` | number of nodes; read by `up` and `start` and recorded in `run.json`, which every later command reads instead | 2 |
| `LC_BIN` | the wasp binary | required for nodes |
| `LC_BIN_N<i>` | the binary of node `i`, for example `LC_BIN_N2` for `n2`, so that two builds can be compared in one run on the same chain | `LC_BIN` |
| `LC_NODE_BLOCK_TIME` | `unset` leaves `block-time` out of every `bee.yaml`, so the nodes use the block time they measure from the chain's headers (an explicit `block-time` wins over the measured one) | the chain's block time in whole seconds |
| `LC_SECOND_REDISTRIBUTION` | `v0.9.5` also builds storage-incentives v0.9.5 (commit `86242daa`, archive checked against a pinned sha256), checks its Redistribution bytecode against ABI module v0.9.5 at L = 152, deploys it with the first deploy's staking, postage stamp and price oracle, grants it `PRICE_UPDATER_ROLE` and `REDISTRIBUTOR_ROLE`, and adds it to `deployed.json` as `redistribution_v095` (#1001) | unset: one contract |
| `LC_SWITCH_ROUND` | with `LC_SECOND_REDISTRIBUTION=v0.9.5`: each node gets a chain profile file, `nodes/n<i>/chain-profile.yaml`, whose redistribution `versions` list has the first contract (ABI `v0.9.4`) from round 0 and the second (ABI `v0.9.5`) from this round (#948); `bee.yaml` then has `chain-profile` instead of `redistribution-address`. The file also states `L` and, for `L` / 4 of 20 or less, a `cancel-at-remaining-blocks` that fits (10 at `L` = 76) | unset: no profile file |
| `LC_GAS_BURN_REVEAL`, `LC_GAS_BURN_CLAIM` | numbers from 0 to 1000: Redistribution's `reveal()` and `claim()` each write that many storage slots that were zero, new ones on every call, so that each uses a known larger amount of gas, as state gas under EIP-8037 would (#910; anvil 1.5.1 cannot run the Amsterdam hardfork). The edit is in `contracts/diff.patch`, the counts in `contracts/build.txt` (`gas_burn_slots`). With either set, Redistribution's bytecode is not compared with the image's; PriceOracle's still must match at `L` = 152. The contract's ABI does not change | unset: no edit |
| `LC_RUN` | run directory | `~/.cache/wasp-localchain/runs/<UTC time>` |
| `LC_PORT` | anvil port; node `i` uses `LC_PORT+10i+88` (API), `+89` (p2p), `+90` (its proxy). Read by `up`, `start` and `selftest` and recorded in `run.json`; every later command (`nodes`, `status`, `fault`, `wait-round`, `wait-block`, `node`, `anchor`, `lottery`, `switch-round`, `report`) takes the port and the node count from there, so it reaches the run's chain whatever `LC_PORT` says then (#923). A `run.json` from before #923 has neither, and the environment decides | 19545 |
| `LC_RESERVE`, `LC_UPLOAD_KB` | reserve capacity of each node, data uploaded to fill it | 4096 chunks, 10240 KB |

| Command | What it does |
|---|---|
| `start` | `up`, then `nodes`, with one block per transaction until the nodes are staked |
| `up` | checks memory and ports, starts anvil with one block per transaction, builds and deploys the contracts, switches to one block every `LC_BLOCK_TIME` seconds, starts the header recorder and the round check |
| `nodes` | creates the nodes, funds and stakes them, switches to timed blocks if the chain still mines per transaction (after `start`), starts the nodes, connects them, buys a batch on `n1`, uploads data and waits until every node holds half its reserve |
| `wait-round R` | returns once the contract round is at least `R` |
| `wait-block B` | returns once the head is at least `B`, so that a fault can be switched at a phase boundary. Without a current run it uses `LC_PORT` |
| `node stop NODE` | stops one node (SIGTERM, up to 60 s, as `down` does); `faults.log` gets a line |
| `node start NODE [--resync] [--reset-nonce-floor]` | starts one node again with the same configuration; `--resync` and `--reset-nonce-floor` (the node's `transaction-reset-nonce-floor`) apply to this start only. It waits for the API, raises `node/storageincentives` to debug again and connects the node to the others with `POST /connect`. The binary is `LC_BIN_N<i>` or `LC_BIN` when set, otherwise the one the run started the node with (`run.json`) |
| `anchor [BLOCK]` | prints Redistribution's `currentRoundAnchor()` at `BLOCK` (default the head) and adds the line to `faults.log` |
| `switch-round R` | writes every node's `bee.yaml` and chain profile file again with the switch at round `R` (as `LC_SWITCH_ROUND` does) and records it in `run.json` and `faults.log`; each node reads it at its next start, so stop and start the nodes after it. Needs `redistribution_v095` in `deployed.json` |
| `lottery NODE off\|on` | `PATCH /redistributionstate` on that node: switched off, it stays connected (so the other node stays healthy) but enters no new round |
| `fault ...` | see "Faults" |
| `report` | scans the chain and writes `rounds.tsv` and `summary.md`. When the chain does not answer (after `down`, for example), it says so on stderr and in `summary.md`, and the summary has only the transactions of an earlier `txs.tsv`, or none |
| `status` | processes, head, round |
| `down` | stops every process the run started. anvil keeps no state after it stops (it runs without `--dump-state`); to keep a state, use `fault save` first |
| `selftest` | chain-only checks, no wasp node; see "Checking the harness" |

A typical run:

```bash
export LC_BIN=/path/to/wasp LC_BLOCK_TIME=2 LC_ROUND_LENGTH=152
scripts/localchain/localchain.sh start
scripts/localchain/localchain.sh wait-round 6
scripts/localchain/localchain.sh report
scripts/localchain/localchain.sh down
```

**Do not edit the scripts while a run uses them.** bash reads a script as it
runs, so an edit during a long `wait-round` can make the running copy fail
with a syntax error and stop the run. For a series of runs, copy
`scripts/localchain/` somewhere else and run the copy.

Nothing is written into the repository. The last run started is remembered
in `~/.cache/wasp-localchain/current`, so the other commands find it.

## How the contracts are built

`deploy.sh` runs one container of the image with the run's `contracts/`
folder mounted. Inside it (`deploy-inner.sh`, `deploy-helpers.js`):

1. `ROUND_LENGTH = 152` becomes `L` in `src/Redistribution.sol` and
   `src/PriceOracle.sol`. For `L` above 255, `PriceOracle`'s constant also
   changes type from `uint8` to `uint16`, since `uint8` holds at most 255.
   Each edit must match exactly one line, or the build stops.
2. The deploy configuration changes in three places: the StakeRegistry's
   Swarm network ID (0 to 4242, so the overlay the contract derives matches
   the node's), the RPC URL of the `localhost` network, and the accounts it
   signs with (the test accounts the image lists for its `hardhat`
   network; their keys stay in the container).
3. All of it is written to `contracts/diff.patch`, with the keys replaced.
4. `npx hardhat compile --force`. The bytecode of Redistribution and
   PriceOracle is compared with the image's prebuilt artifacts and written to
   `contracts/build.txt`. **For `L` = 152 they must be identical, or the build
   stops**: that shows the build reproduces the image.
5. **anvil runs with `--accounts 0`, so the image's test accounts have no
   balance.** The script gives each of them 10,000 ETH with
   `anvil_setBalance` before the deploy.
6. `npx hardhat deploy --network localhost` with the image's scripts
   unchanged. Addresses and deploy blocks go to `contracts/deployed.json`.

The deploy takes 50 to 60 seconds of wall time. It runs while anvil mines
one block per transaction, so it uses a block for each of its transactions
and no others, whatever the block time; see the next section.

## Mining during the setup

anvil starts without `--block-time`, so it mines one block for each
transaction as it arrives and no block otherwise. The contract deploy, and
with `start` the funding and staking of the nodes, therefore end within the
first few dozen blocks at every block time (the v0.9.4 deploy ended at block
13 and two stakes at block 20 on 2026-12-20), and rounds 0 to 2 stay free for
the nodes even with short rounds (#922). Then the chain switches to timed
blocks:

- `up` on its own and `selftest` switch right after the deploy; `start`
  switches after the stakes, before the nodes start.
- A whole-second block time is set with `evm_setIntervalMining`, with no
  restart. That call takes whole seconds only, so for a fractional block
  time (0.25) anvil is stopped and started again from its saved state
  (`chain/paused.json`) with `--block-time`, as `fault stepback` does; the
  block numbers, blocks and receipts before it stay.
- `run.json` has `"mining": "per-transaction"` from `up` until the switch,
  then `"timed"`, and records the last block mined per transaction as
  `paused_until_block`; the first timed block is the next one. `nodes`
  switches only when `mining` is `per-transaction`, so on a run made before
  #922 (no `mining`) it does not switch again.
- Several blocks mined in the same second share a header timestamp, and the
  first timed block can be many seconds after the last paused one, so a
  block time taken over blocks from 0 is wrong. `summary.md` and the
  selftest measure from `paused_until_block` + 1 (the summary after the last
  step back, if there was one).
- The measured block time of a running node comes from the headers it reads
  after it starts (`pkg/transaction/wrapped`; read from the code, not
  tested here). The start check of an explicit `block-time` (check 12,
  `pkg/chaincheck/start.go`, which the harness's `bee.yaml` triggers) is
  different: it compares the head with the header 100 blocks before it. A
  node started or restarted within about 100 blocks after the switch
  therefore gets a mean that includes blocks mined per transaction, which
  is wrong (estimated at about 0.55 s near block 105 on a 0.25 s chain, not
  measured), and the check can refuse the start when that mean is more than
  `block-time.refuse-factor` off. A node first started below block 100
  skips the check, as `start` does.

Runs made before this change (without `paused_until_block` in `run.json`,
before `1aed5c806` (the merge of #922)) mined at the block time from block 0, and their
deploy took about 220 blocks at 0.25 s and about 55 at 1 s of round 0. The
default (1 s, 152) is unchanged otherwise, so their round results remain
comparable: in both, the nodes are staked in round 0.

## How the nodes are set up

- `bee init` creates each node's keys in its own data directory, with a
  random password in a mode-600 file. The scripts read only the node's
  address, from `keys/swarm.key`.
- Funding and staking use anvil impersonation, so no private key is
  extracted. Each node gets 10 ETH and 10,000 BZZ and stakes 100 BZZ with
  overlay nonce 0 and height 0. A fresh node uses nonce 0
  (`overlayNonceExists` in `pkg/node/statestore.go`), so the staked overlay
  is its own and it does not change its stake at start.
- The configuration: network ID 4242, `swap-enable: false`,
  `skip-postage-snapshot: true`, `warmup-time: 20s`, `reserve-capacity: 4096`
  (the smallest accepted), `bootnode: []`. The scripts write `block-time` in
  whole seconds, so that a build before #902 accepts it, and a sub-second
  chain is configured with 1 s; `run.json` records the value used
  (`node_block_time`). A build with #902 accepts a duration such as `250ms`;
  edit the generated `bee.yaml` to use one. With `LC_NODE_BLOCK_TIME=unset`
  the line is left out and `node_block_time` is `unset`; on network ID 4242
  the 5 s flag default is then used until the node's first measurement.
- **The nodes are connected with `POST /connect`, not as bootnodes.**
  Observed on 2026-12-11 with two nodes and `n1` as `n2`'s bootnode: `n2`
  never learned the network storage radius (its health-check counters stayed
  at 0), a goroutine dump showed its pushsync handlers waiting for the
  radius, every chunk `n1` pushed was held, and `n2`'s reserve stayed empty.
  With `POST /connect` instead, every run synced. **The cause is a
  hypothesis, reasoned from the code and not tested on its own:** kademlia
  leaves bootnode connections out of the peers the health check
  (`pkg/salud`) asks (`excludeFromIterator`, `pkg/topology/kademlia`), so a
  node whose only peer is its bootnode never gets a radius. Why the bench-1
  chain, with three nodes, did not show it is also unverified.
- After every node has run the health check once, `n1` buys a batch and
  uploads random data until every node holds at least half its reserve
  capacity. That is one of the conditions the lottery agent checks before it
  samples.
- `node/storageincentives` logs at debug level (set through `/loggers`), so
  that the winner-check retries are visible.

## Deviations from production, and why

| Deviation | Why |
|---|---|
| `REACHABILITY_OVERRIDE_PUBLIC=true` build | on loopback a node never counts as publicly reachable, and pushsync then never stores |
| `reserve-capacity: 4096` | a node counts as synced only with half its reserve filled; the default reserve would need millions of chunks |
| `setSampleMaxValue(2^256-1)` on Redistribution, sent by the admin through impersonation | the deployed value lets a claim pass the reserve estimate only with about 1.4 M chunks at depth 0 |
| network ID 4242 in the StakeRegistry deploy | so the nodes never connect to Swarm mainnet or testnet, and the overlay the contract derives matches the node's |
| no swap contracts | swap is off; bandwidth is settled by pseudosettle only |
| whole-second `block-time` | a build before #902 cannot express 250 ms; one with #902 can, but the scripts still write whole seconds |

## What a run records

In the run directory:

| File | Content |
|---|---|
| `run.json` | block time, `L`, node count, anvil port, `mining` (`per-transaction` or `timed`), the last block mined per transaction (`paused_until_block`), the node block time, anvil version, image digest, source commit, bytecode check, wasp version and commit, first 16 hex digits of the binary's SHA-256 (of `LC_BIN`, and per node under `node_binaries`), stake blocks |
| `contracts/diff.patch` | every change to the sources and the deploy configuration |
| `headers.tsv` | each block: number, header timestamp, local time it was seen |
| `roundcheck.tsv` | at each boundary `kL`: `currentRound()` on Redistribution and PriceOracle at `kL-1` and `kL`, and the phase split read at `kL+L/4` and `kL+L/2` |
| `txs.tsv` | every transaction to Redistribution: block, contract round, phase block, phase, commit/reveal/claim, node, status, revert error name, and the revealed hash and depth (a reveal's `Revealed` event), the truth (a claim's `TruthSelected`), a commit's round argument and the transaction hash |
| `poll.jsonl` | each node's `/redistributionstate`, the first batch of `/batches` (`batchID`, `batchTTL`, `batchValue`) and `/chainstate` (`chainTip`, `totalAmount`, `currentPrice`), every half block. The block time the TTL implies is `batchTTL * currentPrice / (batchValue - totalAmount)` |
| `rounds.tsv` | per node and contract round, see below |
| `summary.md` | first commit round, round-2 reason, winner-check reverts and retries, round disagreements, consecutive full rounds, every reverted lottery transaction, the seconds per block of the timed blocks (after the last step back, if any; the mean over all recorded blocks counts the blocks recorded again after a step back as well), and a line when the chain scan could not be made |
| `nodes/nX/bee.log`, `chain/anvil.log`, `proxy/` | raw logs. `proxy/nX.log` also has one `sent` line for every `eth_sendRawTransaction` the node's proxy passed on: the hash the chain answered (or its error), the nonce, the target, the method selector and, for a commit, its round. A commit counts as sent there whether or not it is ever mined. Every `eth_call` of `currentRoundAnchor()` or `commit(bytes32,uint64)` gets a `call` line with the block it was asked at (the anchor read before a commit, and the commit simulation of a stale key check, #933) |
| `faults.log` | every fault, node stop and start, lottery switch and anchor read, each line starting with its UTC time |

`rounds.tsv` columns:

- `noticed_commit`, `noticed_reveal`, `noticed_claim`: the block the node
  logged on "entered new phase" (its own estimate), the phase block and the
  contract's phase at that block, and `head=`: the highest block the header
  recorder had seen when the line was written. The recorder polls every
  50 ms and then fetches the header, so it can trail the chain by a
  fraction of a block: `head=` one below the logged block does not by itself
  show that the node was ahead of the chain.
- `commit`, `reveal`, `claim`: block, phase block, contract phase, status
  and revert error of each transaction.
- `played`: a commit mined successfully in that round.
- `not_played_reason`: the agent's reason, attributed to the round it is
  about. **Log lines are attributed through the node's own phase changes,
  not through the chain head at the time of the line**, because the node's
  estimate of the block can run ahead of the chain. A line about the
  current round (a commit refused, a winner check) counts for the contract
  round of the node's most recent "entered new phase" block; "the node's
  round disagrees" uses its own `contract_round` field. A line the node
  writes in its claim phase about the next round (the play check, the
  sample, the reasons for skipping them) counts for the contract round in
  which the node's next commit phase starts.
- Revert names in reasons: Solidity's `Panic` only when the error text says
  `panic: ... (0xNN)`, a custom error by its name from its selector,
  otherwise the end of the error text.
- `winner_check_reverts`: winner checks that failed with `NotClaimPhase()`
  (`0x6f118d82`). `winner_check_retries`: retries by a build with #855.
- `round_disagreement`: "the node's round disagrees with the redistribution
  contract's".
- `learned_length`, `length_source`, `budget_warning`: `n/a` until #903 and
  #907 add them.
- `round_check`: the contract-side boundary check for that round.
- `batch_ttl`: the batch TTL the node's API reported in that round (`-1`
  while the price is 0, before the first claim).
- `samples`: each "produced sample" hash of the round (attributed like the
  play check, to the round the sample is for), marked `@before` or `@after`
  the last step back in `faults.log`.
- `revealed`: the hash and depth of the node's `Revealed` event in that round;
  `truth`: the hash and depth of the round's `TruthSelected` (the reveal the
  winner was drawn from), on the claiming node's row.
- `commit_sent`: each commit for that round that the node's proxy passed on
  (first 10 characters of the hash, and the nonce), mined or not.
- `blocked_skip`: `skipping round ... nonce ... blocked` lines for that round.
- `stale`: the stale round data lines of #933 by kind (`sample`,
  `sample_unverified`, `commit_key`, `commit_key_kept`), and two labels of
  this harness for log lines that the node does not count:
  `unchecked_commit` for the warning `committing without checking the
  sample's round anchor: the read failed`, and `anchor_match` for each debug
  line that found the anchor equal; by the round the line names. `stale_counter`: the node's
  `bee_storageincentives_stale_round_data_total` by kind, as last polled in
  the round.
- `sample_seconds`: `logged` when the node logged "produced sample" for that
  round; replaced by `lastSampleDurationSeconds` from the first poll after
  that line in which the value changed. (The API's `lastPlayedRound` counts
  the node's own rounds, which differ from the contract's when `L` is not
  152, so it is not used.)

## A contract switch run

A switch run checks that a node moves from the first Redistribution contract
to the second at a chosen round, through its chain profile (#948, and #950
Part 2). The switch round is set per run, with no change to the node binary:

```bash
export LC_BIN=/path/to/wasp LC_SECOND_REDISTRIBUTION=v0.9.5 LC_SWITCH_ROUND=100000
scripts/localchain/localchain.sh start
# once both nodes commit, pick S a few rounds ahead and restart the nodes in
# a claim phase before round S-1
scripts/localchain/localchain.sh switch-round S
scripts/localchain/localchain.sh node stop n1 && scripts/localchain/localchain.sh node start n1
scripts/localchain/localchain.sh node stop n2 && scripts/localchain/localchain.sh node start n2
```

The commit, reveal and claim of round `S-1` must go to the first contract and
the commit of round `S` to the second. `report` and `txscan` read the first
contract only, so the transactions to `redistribution_v095` are read from the
blocks directly. A node with the profile logs `using chain profile` with the
profile name `localchain` and source `file`.

## Faults

| Command | Effect | How to see it worked |
|---|---|---|
| `fault reorg D` | `anvil_reorg`: the last `D` blocks are replaced at the same height; a marker transaction goes into the first new block so the new blocks always differ. Transactions in the replaced blocks are dropped; their hashes are printed | block hashes before and after, printed |
| `fault snapshot`, `fault revert ID` | `evm_snapshot` and `evm_revert`: back to an earlier state; the chain then grows from there | head before and after |
| `fault save NAME`, `fault stepback NAME` | save the state now; later, stop anvil and start it again from that state, so block numbers step back to the saved block | `<UTC time> step back: X -> Y` in `faults.log` |
| `fault lag NODE N` | that node's proxy acts as an endpoint `N` blocks behind: head, "latest", headers, receipts and logs above it are not there | `eth_blockNumber` through the proxy |
| `fault nocall NODE` | that node's proxy answers every `eth_call` with an error; everything else passes | |
| `fault nocall NODE silent` | `eth_call` gets no answer for 60 s | |
| `fault nologs NODE` | that node's proxy answers every `eth_getLogs` with an error; everything else passes (an endpoint fault; added for the join-early lane of #1001, which #1008 removed) | |
| `fault pass NODE` | back to normal | |
| `fault blocktime N` | `evm_setIntervalMining`: from now on anvil mines a block every `N` seconds, a whole number; the chain keeps running | the line in `faults.log` names the head at the command; the header timestamps in `headers.tsv` step by `N` from the next block or the one after |

Faults are logged in `faults.log` of the run.

## When something fails

If `start`, `up`, `nodes` or `selftest` fails, the script stops everything
the run had started (anvil, header recorder, round check, poll loop,
proxies, nodes) before it exits. `up` and `selftest` refuse to start while
any process of the current run is still alive, and check every port they
will use. The background loops and the proxies also stop on their own when
the run's `STOP` file appears, when the run directory is removed, or when
the run's anvil has not been running for 2 minutes.

## Checking the harness

```bash
python3 -m unittest scripts/localchain/test_localchain.py
LC_BLOCK_TIME=0.25 scripts/localchain/localchain.sh selftest
```

The unit tests need no chain. They cover the phase arithmetic (including a
length that is not a multiple of 4), log parsing, the assignment of log lines
and transactions to contract rounds (including a node one block ahead of
the chain at each boundary), the chain scan and the first boundary against a
fake RPC endpoint, when the background loops stop, the consecutive-round
count, every proxy mode against a fake upstream, the record of sent
transactions, the stale round data columns, and `node`, `wait-block`,
`anchor`, `lottery` and `switch-round` against stand-ins for a node and the
chain, and the chain profile file of a switch run, which must equal
`pkg/chainprofile/testdata/localchain-switch.yaml`, the file a Go test loads;
that later commands use the port and node count of `run.json` and that
`report` says when the chain does not answer; and the block rate check and
summary line measured from the first timed block (#922, #923); and the
mining switch of `up`, `start` and `nodes` against a stub anvil, a stub
deploy (`LC_DEPLOY_SCRIPT`) and stub nodes: one `evm_setIntervalMining`
for a whole-second block time, a restart with `--load-state` for a
fractional one, `start` switching only after the stakes, and `nodes`
leaving a run from before #922 alone.
Each test was checked by breaking the
code it covers and confirming that it fails.

`selftest` runs anvil at the chosen block time for `L` = 76, 152 and 380
(`LC_SELFTEST_LENGTHS` to change), without nodes. It checks: the seconds
per block of the timed blocks (from `paused_until_block` + 1), by the time
the header recorder saw them and by their header timestamps, are each within
10% of the setting, and no header timestamp is below the one before it;
the 152 build reproduces the image's bytecode; `currentRound()` on both contracts changes at exactly
`kL` and the phase split is where `L` puts it; on the first chain, each fault
has the effect in the table above, and, last, after `fault blocktime 2` (1
on a 2 s chain) the header timestamps of the next 15 blocks are 2 s (1 s)
apart on average, within 10%. That `evm_setIntervalMining` takes whole
seconds and applies from the next block was an assumption from Foundry's
documentation; this check is what confirms it on the installed anvil.

At 0.25 s, anvil produces four blocks per second, and header timestamps
advance in whole seconds, so four blocks in a row share a timestamp. That is
the condition a block-time measurement on a sub-second chain has to handle.

## Known limits

- Without `LC_SWITCH_ROUND`, `nodes` does not write a chain profile file
  (#902); it configures the contracts through the address settings. The
  profile file of a switch run states the round length and, for 76-block
  rounds, `storage-incentives.reveal-guard.cancel-at-remaining-blocks: 10`,
  because the default 20 does not fit a 19-block reveal phase; the value
  must be above 4 and below `L` / 4, so for `L` / 4 of 5 or less no value
  fits, and the node refuses to start. A build with #903
  refuses to start with 20 there. Against 76- or 380-block contracts the
  stated 152 (the default) is not playable either: a node started on the
  young chain passes the start check, because block / 152 and block / 76
  are both 0 below block 76, and then stops playing once its pins and phase
  checks disagree (observed on 2026-12-13, confirmed in round 1); a node
  started later refuses to start. Such a run needs a file profile that
  states the length, or `redistribution-blocks-per-round: auto`.
- `learned_length` and `length_source` stay `n/a`: the node logs
  `round length learned from the contracts` and `round length confirmed by
  the contracts` (#903), but `collect.py` does not read them yet.
- At 1 s blocks the data upload finished around block 290 before #922,
  after the play check for round 2 (block 228). That does not change when
  the first commit happens: the play check reverts in rounds 0 and 1
  regardless (section 7 of the spec), and it runs before the sync check.
- Before #922, at 0.25 s blocks the deploy ended at about block 215 to 235,
  so with `L` = 76 the nodes were staked in round 2 or 3 and could not
  commit in round 3. With mining per transaction during the setup the
  stakes are in round 0 at every block time; the upload of data, after the
  switch, still takes wall time, which at short block times and short
  rounds can be several rounds.
- A reorganisation drops the node transactions in the replaced blocks; the
  node has to send them again. That is the behaviour under test, not a
  harness defect, but it means a reorg in the commit phase can cost a round.
