# Show the chain the node believes it is on, in one API endpoint

Status: spec, 2026-12-21. Nothing here is implemented.

Issue: [#916](https://github.com/crtahlin/wasp/issues/916), part of the epic [#900](https://github.com/crtahlin/wasp/issues/900) (run the storage incentives on any EVM chain). It exposes values built by [#902](https://github.com/crtahlin/wasp/issues/902) (chain profile), [#903](https://github.com/crtahlin/wasp/issues/903) (round and phase timing from the contracts), [#907](https://github.com/crtahlin/wasp/issues/907) (start-up and runtime checks), [#912](https://github.com/crtahlin/wasp/issues/912) (round 0 and a break in block numbers), [#556](https://github.com/crtahlin/wasp/issues/556) (block time measured over five minutes) and [#946](https://github.com/crtahlin/wasp/issues/946) to [#948](https://github.com/crtahlin/wasp/issues/948) (versioned redistribution contracts). Related documents: `docs/experiments/chain-profile/spec.md` (section 13 sketched this endpoint), `docs/experiments/block-time-smoothing/spec.md`, `docs/experiments/redistribution-contract-switch/spec.md` and the operator runbook `docs/operators/chain-switch.md`.

References are to `origin/main` at `e88036997` unless stated otherwise. Each claim says how it is known: **code** (read from the source, with file and line), **measured** (on a node or chain, with the date), **calculated**, or **assumption**. Nothing in this spec has been run.

Terms used below:
- An **API endpoint** is one path of the node's HTTP API. An **RPC endpoint** is the chain node the wasp node reads from and sends transactions to (`blockchain-rpc-endpoint`). This spec says which one it means each time.
- The **block time in use** is what `blockTimeFunc` returns (`pkg/node/blocktime.go:36-41`): an explicit `block-time` when the operator set one, otherwise the measured value, otherwise the configured value. Almost every part of the node that turns blocks into time reads it.
- The **configured block time** is the chain profile's `block-time.fallback`, or the operator's `block-time` when set (`cmd/bee/cmd/chainprofile.go:76-77`). It is `Options.BlockTime` in `pkg/node`.
- The **explicit** flag says the operator set `block-time` (`Options.BlockTimeSet`, `pkg/node/node.go:167-170`).
- The **window value** is the block time measured between the RPC client's two last header reads (`WindowBlockTime`, `pkg/transaction/wrapped/wrapped.go:340-342`). The **span value** is the block time measured over about the last five minutes of headers (`AverageBlockTime`, `wrapped.go:333-335`). `docs/experiments/block-time-smoothing/spec.md` defines both.
- The **fallback** is the configured block time used while the RPC client has measured nothing yet (`transaction.ObservedBlockTime`, `pkg/transaction/backend.go:151-162`).
- The **round length** `L` is the number of blocks in one storage-lottery round; the contracts on Gnosis Chain use 152. Its **source** is `unconfirmed`, `stated` or `learned` (`docs/experiments/chain-profile/spec.md`, section 5.3).
- A **contract version** is one entry of a redistribution or staking contract list: an address, an ABI and the round from which it is used (`config.ContractVersion`, `pkg/config/chain.go:31-37`). The **switch round** is the `FromRound` of the next version. ABI means application binary interface, the description of a contract's functions.
- The **highest head** is the highest block number the node has confirmed from its RPC endpoints; a **step back** is a head more than 64 blocks below it (`pkg/storageincentives/blockorder.go:36-52`).
- **EEZ** is the name Gnosis uses for its planned move to 2-second blocks (GIP-153, Gnosis Improvement Proposal 153). **TTL** (time to live) is how long a postage batch stays valid; the API reports it as `batchTTL`.
- The **early reveal** is the reveal the node sends right after a restart, before the rest of the node is built, for a commit made before the restart (`startRevealer`, `pkg/node/node.go:2191-2195`). A reveal is **owed** when the node's commit of a round is mined and its reveal is not; a missed owed reveal freezes the stake (`docs/experiments/reveal-owed/spec.md`).
- An **inert block order** is the `BlockOrder` built without a state store (`inertBlockOrder`, `blockorder.go:120-122`): it checks nothing and lets the node play, as before #912.
- The **technical debug group** is the set of API endpoints `mountTechnicalDebug` mounts (`pkg/api/router.go:109-182`): `/node`, `/addresses`, `/chainstate`, `/metrics`, `/health` and others. They answer from the moment the API server starts, at the root path only. The **business debug group** (`mountBusinessDebug`, `router.go:439-755`) answers only once the node has finished starting (`checkRouteAvailability`, `router.go:183-191`), at the root path and under `/v1`.

## Summary

A new API endpoint, `GET /chain`, in the technical debug group, answers one JSON object with what the node believes about its chain: chain and network ID, the chain profile and where it came from, the block time in use with all three of its inputs and which consumers read which, the round length with its source and its last confirmation, the phase offsets and the sampling budget, the redistribution contract versions with the active one and the next switch round, the staking and postage contracts, the postage confirmation depth and snapshot use, the outcome of each start check and the count of each check's failures, and the highest head with the step-back state.

Every value is already held by the node in memory. The handler makes no RPC call. It adds no setting, changes no existing field or metric, and changes nothing the node sends or when it sends it.

## Problem

An operator going through a chain change (the Gnosis EEZ switch to 2-second blocks, or a move to another chain, `docs/operators/chain-switch.md`) needs to know which chain and which timing the node uses. Most of it is not visible. Some of it is visible only in a start-up log line, some only as a metric, and one value, the measured block time, disappears from the metrics as soon as more than one RPC endpoint is configured.

### Every value an operator needs, where the node holds it, and where it is visible today

**Table: chain values held by the node on `origin/main`, read from code**

| # | Value | Held at | Visible today |
|---|---|---|---|
| V1 | Chain ID | returned by `InitChain`, `node.go:794`; checked against the profile, the persisted chain and the network's chain (`node.go:798-801`) | log line `using chain with network`, `node.go:831`; field `chainID` of `GET /wallet` (`pkg/api/wallet.go:24`), whose handler reads two balances over RPC on each request (`wallet.go:29` and following) |
| V2 | Network ID | parameter of `NewBee`, `node.go:536` | log line `node.go:831` only |
| V3 | Chain profile name, source (`preset`, `file`, `network-id`) and status (`accepted`, `proposed`) | `chainprofile.Profile` fields `Name`, `Source`, `Status`, `pkg/chainprofile/profile.go:101-104`; source values `profile.go:26-36`; set at `pkg/chainprofile/load.go:121` (network ID), `:145` (preset), `pkg/chainprofile/file.go:205-214` (file; the name falls back to the file's base name without extension, `file.go:209-210`); in the node as `Options.ChainProfile`, `node.go:171-174`, resolved at `node.go:557-561` | log line `using chain profile`, `cmd/bee/cmd/chainprofile.go:68`; a warning for `proposed`, `load.go:402-404`. Not in the API |
| V4 | Configured block time and the explicit flag | `Options.BlockTime` and `Options.BlockTimeSet`, `node.go:166-170`, set from the profile at `cmd/bee/cmd/chainprofile.go:76-77` | not visible, apart from the drift warning below |
| V5 | Span value | `wrappedBackend.observed`, `wrapped.go:69-71`; `AverageBlockTime`, `wrapped.go:333-335`; with more than one RPC endpoint, the active endpoint's value, `pkg/transaction/failover/failover.go:414-422` | not visible. The metric `bee_eth_backend_average_block_time_seconds` carries the window value, not the span value (`wrapped.go:155`) |
| V6 | Window value | `wrappedBackend.window`, `wrapped.go:72-74`, stored at `wrapped.go:156-158`; `WindowBlockTime`, `wrapped.go:340-342`; failover pass-through `failover.go:424-431` | metric `bee_eth_backend_average_block_time_seconds` (`pkg/transaction/wrapped/metrics.go:140-145`), set at every header read (`wrapped.go:155`). The metric shows the configured value while nothing is measured and 30 s during a stall (`wrapped.go:214-236`), so it cannot tell a measurement from the fallback. **With more than one RPC endpoint it is not registered at all**: the node then uses the failover backend (`pkg/node/chain.go:220-230`), and only the chain backend's own collectors are registered (`node.go:2068-2072`), which for the failover backend are its own metrics (`failover/metrics.go:51-56`). Read from code, not checked on a running node |
| V7 | Block time in use and its source (explicit, measured, fallback) | `blockTimeFunc`, `blocktime.go:36-41`, built once at `node.go:850`; the fallback rule, `backend.go:151-162` | not visible. A warning appears when the measured value has differed from the configured one by more than 20% for 10 minutes (`blocktime.go:101-131`); the fallback itself is used silently |
| V8 | Block time of the lottery transaction steps | `stepBlockTimeFunc`, `blocktime.go:50-55`, handed to the revealer at `node.go:910` | not visible |
| V9 | Mean block time measured by start check 12 | `chaincheck.Result.MeasuredBlockTime`, `pkg/chaincheck/start.go:111-113`, filled at `start.go:216`; used only for the reveal wait of a refused start, `node.go:1088-1091` | not visible; a refusal names it in its error |
| V10 | Round length `L`, 0 while `auto` has not learned one | `RoundTracker.Length`, `pkg/storageincentives/roundtracker.go:171-177` | not visible. `GET /redistributionstate` shows `round` and `phase` (`pkg/api/redistribution.go:21-22`), not the length |
| V11 | Round length setting: a stated number or `auto` | `chainprofile.StorageIncentives`, `profile.go:164-173` | log line `using chain profile` does not include it; not visible |
| V12 | Round source (`unconfirmed`, `stated`, `learned`) and the block of the last agreeing read | `RoundTracker.Source`, `roundtracker.go:178-185`; values `roundtracker.go:39-50`; updated in `agreed`, `roundtracker.go:401-426` | log line `round length confirmed by the contracts` once, when the source changes (`roundtracker.go:418-419`); later confirmations only at debug level |
| V13 | Round checks stopped for the run after a confirmed disagreement | `RoundTracker.Stopped`, `roundtracker.go:199-206`; set in `disagreed`, `roundtracker.go:437-472` | error log line; the counter `bee_storageincentives_round_structure_mismatch_total` (`roundtracker.go:803-808`) counts every disagreement, not whether play has stopped |
| V14 | Round of the last disagreement | not kept: `disagreed` records the round in `noPlay` (`roundtracker.go:442`) and logs it, and keeps no "last" value | error log line only |
| V15 | Phase offsets: reveal start `L / 4`, claim start `L / 2` | `phaseOffsets`, `pkg/storageincentives/roundtiming.go:20-24`, unexported | not visible |
| V16 | Phase-check interval in blocks | `RoundTracker.PhaseCheckBlocks`, `roundtracker.go:169`; the interval rule, `roundtiming.go:53-61` | not visible |
| V17 | Sampling budget in blocks and in seconds, and the warning share | `samplingBudgetBlocks`, `pkg/storageincentives/agent.go:168-179`; `overSampleBudget`, `agent.go:181-189`; share `agent.go:127-129`, set at `agent.go:162-166` from the profile (`node.go:1961`) | warning line only, `agent.go:191-206`. The last sample's duration is `lastSampleDurationSeconds` of `GET /redistributionstate` (`redistribution.go:27`) |
| V18 | Redistribution contract versions: address, ABI, first round | `ChainConfig.RedistributionVersions`, `pkg/config/chain.go:104-108`, from `profile.ChainConfig(chainID)` at `node.go:833`; compiled-in lists `chain.go:128-141`, switch rounds 329983 (`chain.go:29`) and 81023 (`chain.go:22`) | override notices at start (`node.go:840-842`); otherwise not visible |
| V19 | Redistribution version in use for the current round, and the next switch round | `config.VersionIndex`, `chain.go:73-85`, from the round; the agent's current round is `Status.Round` (`agent.go:1456-1458`, a state-store read) | not visible |
| V20 | Staking contract versions | `ChainConfig.StakingVersions`; version 0 used at `node.go:1800-1801` | not visible |
| V21 | Postage stamp contract and its start block | `chainCfg.PostageStampAddress`, `PostageStampStartBlock`, `node.go:1296` | not visible |
| V22 | BZZ token contract | `chainCfg.TokenContractAddress`, `node.go:1096` | log line `using bzz token address`, `node.go:1102` |
| V23 | Storage-incentive price oracle setting | `Profile.Contracts.StoragePriceOracle`, `profile.go:150`; unset means the node reads it from `Redistribution.OracleContract()` | not visible |
| V24 | Postage confirmation depth | `Options.PostageConfirmationDepth`, `node.go:185-187`, used at `node.go:1315` | not visible |
| V25 | Whether this start rebuilt the batch store from the embedded postage snapshot | `snapshotLoaded`, returned by `batchservice.New`, `node.go:1456-1461`; not kept. The earlier decision `useEmbeddedSnapshot` (`node.go:1448`, `node.go:2424-2430`) is not the answer: `snapshot.New` can fail, and the node then rebuilds from the chain (`node.go:1450-1453`) | log lines of the snapshot only |
| V26 | Start checks: which passed, which could not be read | `startCheckReport`, `pkg/node/startchecks.go:111-152`, filled at `node.go:828`, `:963-965`, `:1087`, `:1511-1516`, `:1864`; not kept after `node.go:1868` | one info line `chain checks passed`, `startchecks.go:138-152` |
| V27 | Disagreements of each check since start | `bee_chain_check_failures_total{check}`, `pkg/chaincheck/chaincheck.go:65-101`, every check name present at 0 (`chaincheck.go:73-85`); registered at `node.go:2038`; `Failures.Count`, `chaincheck.go:103-117`, reads it in memory | the metric |
| V28 | Highest head and whether a step back is unresolved (none, unconfirmed, confirmed) | `BlockOrder.Highest`, `blockorder.go:341-348`; step state `blockorder.go:64-70`, `SteppedBack` `blockorder.go:319-327` (a yes or no only); the block order is built at `node.go:928-934` | metrics `bee_storageincentives_block_order_errors_total` and `bee_storageincentives_block_forward_jumps_total` (`blockorder.go:378-404`); the highest head and the step state are not visible |
| V29 | Round length, chain ID, redistribution address and confirmation block the node commits with (the persisted chain state) | `Revealer.CommittingWith`, `pkg/storageincentives/revealer.go:389-396`; persisted form `pkg/storageincentives/chainstate.go:22-34` | not visible |
| V30 | Which RPC endpoint is active, by position | `failover.Backend.current`, `failover.go:146-150`; `ActivePublicName`, `failover.go:440-446`, adds scheme and host | log line `blockchain rpc failover enabled` at start (`chain.go:228`) and failover log lines |
| V31 | Nonce floor (#934) | state-store key `transaction_nonce_floor`, `pkg/transaction/noncefloor.go:16-20`; gap flag `floorGap` in the transaction service, `transaction.go:371-373` | metric `bee_transaction_nonce_below_floor_total` (`pkg/transaction/metrics.go:67`) and a warning, `noncefloor.go:122-140` |

### Which consumer reads which block time

**Table: block time per consumer, read from code**

| Consumer | Reads | Where it is wired |
|---|---|---|
| Stamp TTL in the API | block time in use (span value, or explicit, or fallback) | `ExtraOptions.BlockTimeFunc`, `node.go:2004`; used at `pkg/api/postage.go:512` |
| Agent: phase-check interval, one-block waits, phase-check timeout, sampling budget warning | block time in use | `node.go:1946` |
| Round tracker: learning interval, head waits, pin and phase-split timeouts | block time in use | `node.go:925` |
| Block order: expected blocks for the jump threshold, estimate after a step back | block time in use | `node.go:930` |
| Revealer: stop-wait budget, early-reveal waits, pending estimate | block time in use | `node.go:909` |
| Revealer: steps of a reveal or claim transaction | window value, or explicit, or fallback (`stepBlockTimeFunc`) | `node.go:910` |
| Postage listener and snapshot listener: sleep until the next batch of blocks | block time in use | `node.go:1315`, `node.go:1449` |
| Round check at start: its timeout | block time in use | `node.go:959` |
| Drift warning | span value, compared with the configured value | `blocktime.go:103-131`, started at `node.go:851` |
| Block-number estimate between header reads | window value; the configured value while nothing is measured. **It ignores an explicit `block-time`** | `wrapped.go:186-198` |
| Transaction watchdog: check interval and overdue age | span value, or the configured value while nothing is measured. **It ignores an explicit `block-time`** | `transaction.WithBlockTime`, `pkg/transaction/transaction.go:390-396`, wired at `chain.go:253` |
| Transaction monitor polling | configured value, fixed at start | `chain.go:251` |

So an operator who reads one number cannot know which of three values a given part of the node is using. With an explicit `block-time`, the stamp TTL and the phase checks use it while the block-number estimate and the watchdog follow the chain.

### Why the existing API endpoints are not enough

- `GET /chainstate` (`pkg/api/postage.go:450-480`) describes the postage state: the head, the last postage event block, the price. It makes an RPC call on every request: `MinimumValidityBlocks` is an `eth_call` (`postage.go:465`, `pkg/postage/postagecontract/contract.go:508-514`), and `BlockNumber` reads a header when the estimate is due for one (`postage.go:455`, `wrapped.go:131-179`). It answers 500 when either fails (`postage.go:456-471`), which is exactly when an operator going through a chain change needs an answer.
- `GET /redistributionstate` (`pkg/api/redistribution.go:50-102`) exists only on a full node with storage incentives (`router.go:715-721`), answers only after the node has finished starting (`router.go:440-444`), and reads balances and the fee history over RPC on every request through `HasEnoughFundsToPlay` (`redistribution.go:66-72`), answering 500 when that fails.
- `GET /status` (`pkg/api/status.go:75-108`) is the node's status protocol snapshot (`pkg/status/status.go:33`, sent to peers at `status.go:213`), shared with `/status/peers`. Chain values do not belong to peers' snapshots, and the status protocol is part of the frozen wire surface (`.github/protocol-freeze.lock:40-41`).

## Hypothesis

If one API endpoint returns, from memory, every value in the table above that an operator needs, each with the source it came from, then an operator can confirm after a start, a contract switch round or a block-time change that the node follows the chain, without reading logs or computing, and without adding load on the RPC endpoint. Because every value already exists in the node, the endpoint needs no new behaviour, only read access.

This is shown when (section "Measurement"): on the local test chain, each field equals the value the profile, the chain, the logs and the existing metrics give, after a start, across a switch round and across a change of the chain's block time; and handler tests show that no RPC method is called.

A negative result would be a field that disagrees with its other source, or a value that cannot be read without an RPC call or without changing what the node does.

## Design

### 1. A new endpoint, not fields on an existing one

`GET /chain`, a new path. Reasons, from the section "Why the existing API endpoints are not enough":
- `/chainstate` and `/redistributionstate` are Bee's (upstream) responses. Their schemas, `ChainState` and `RedistributionStatusResponse` in `openapi/SwarmCommon.yaml`, would gain fork-only fields, which every later upstream sync would have to keep apart.
- Both make RPC calls per request and answer 500 when the RPC endpoint fails. A new handler can answer from memory and keep answering when the RPC endpoint does not.
- `/redistributionstate` is missing on light nodes and while the node starts; the chain values exist on every node with a chain, and are most needed while a node restarts after a chain change.
- `/status` is the status protocol snapshot (wire surface).

The name follows the issue and `docs/experiments/chain-profile/spec.md`, section 13. No existing path is `/chain` (`router.go`, code).

### 2. Where it is mounted, when it answers, who can read it

- **Group:** the technical debug group, next to `/chainstate` and `/node`, at the root path only, as those are (`router.go:109-120`). **Decided:** root path only, like `/chainstate`; it is not mounted under `/v1`, which no technical debug route is. So it answers before the node has finished starting, for example during the postage catch-up after a restart, which on a node without a batch store reads every postage event from the contract's start block on (code: `node.go:1296`, `node.go:1521`).
- **When the values are set (decided):** the API server starts at `node.go:1041-1058`. `NewBee` hands the chain information to the API right there, after `b.apiServer` is set (`node.go:1057-1058`) and **before** the chain sync wait and the start checks (`node.go:1060-1094`), with a new `apiService.SetChainInfo(view)`. From then on `checks.startComplete` is `false` and each check's outcome in `checks.atStart` is filled as the check runs (section 7), so an operator who reads the endpoint while the node waits for its RPC endpoint to sync, or while the start checks run, sees which checks have passed, which could not be read and which refused. `startComplete` turns `true` when the report is logged (`node.go:1868`). Before `SetChainInfo` the endpoint answers **503** with the message "chain information is not available yet"; that window is only the API server's own start, since everything the view holds exists by `node.go:1041` (the profile at `node.go:557-561`, the chain at `node.go:794-833`, the round tracker and block order at `node.go:925-934`).
- **A refused start.** Which start refusals the endpoint can show depends on when they are raised (code):
  - The refusals collected in `pending` (a profile refusal, the chain-ID check in `InitChain`, the round check at start) are raised at `node.go:970-978`, **before** the API server exists, so no endpoint can show them. The log stays their only source, as today.
  - The start checks 9, 12, 2 and 3 (`node.go:1083-1094`), and the postage block-continuity check (`node.go:1508-1517`) run **after** `SetChainInfo`, so a refusal by one of them is recorded as `refused` before `NewBee` returns the build error. The overlay check (`node.go:1864`) also runs after it; it never refuses a start, and a disagreement is recorded as `disagreed`.
  - A returned build error goes through `shutdownAfterBuildError` (`node.go:629`, `node.go:2200-2213`), whose `Shutdown` closes the API server in its second step, before it waits for an owed reveal (`runShutdown`, `node.go:2168-2186`; the `api` step `node.go:2267-2280` runs before `waitReveal`). **From the code, the API is therefore expected not to answer during a refused start's reveal wait.** Measurement run R9 checks this once on the local test chain. If the API does not answer then, the endpoint is not reachable during that wait and the log stays the source of the refusal, as today; the endpoint still shows a refusal to an operator who reads it in the moment between the check and the shutdown, and every check's outcome while the start runs. Keeping the API server open during the reveal wait would change the shutdown order and is not part of this spec.
- **Ultra-light node** (no chain): **403** through the existing `checkChainAvailability` (`router.go:223-232`), with its message "Chain is disabled. This endpoint is unavailable.", as `/wallet` answers (`router.go:587-592`).
- **Light node, and full node without storage incentives:** **200**; the fields that only the storage incentives hold (`round`, `lottery`, `blockOrder`) are `null`.
- **Access log:** suppressed with `httpaccess.NewHTTPAccessSuppressLogHandler()`, as for `/status` and `/health` (`router.go:177-180`, `:723-728`), because the runbook asks operators to poll it.
- **Authentication and restricted mode:** this API has no authentication layer (code: `pkg/api/api.go:178-180` says so for `POST /wasp/ingest`, and no handler or middleware in `pkg/api` checks credentials). The endpoint is therefore readable by anyone who can reach the API port, like `/chainstate`, `/node`, `/wallet` and `/metrics`. Section 6 lists what it leaves out so that this is safe.
- **Method:** `GET` only; any other method answers 405 through `jsonhttp.MethodHandler`, as every route does.

### 3. Response shape

Example for a full node with storage incentives on Gnosis Chain before the round-329983 switch. **The values are illustrative**, not measured.

```json
{
  "chainID": 100,
  "networkID": 1,
  "profile": {"name": "gnosis", "source": "network-id", "status": "accepted"},
  "rpc": {"endpoints": 2, "active": 1},
  "blockTime": {
    "inUseSeconds": 5.085,
    "source": "measured",
    "configuredSeconds": 5,
    "explicit": false,
    "spanSeconds": 5.085,
    "windowSeconds": 5,
    "lotteryStepSeconds": 5,
    "checkedAtStartSeconds": null
  },
  "round": {
    "length": 152,
    "auto": false,
    "configuredLength": 152,
    "source": "stated",
    "confirmedAtBlock": 50143280,
    "stopped": false,
    "lastMismatchRound": null,
    "revealStartOffset": 38,
    "claimStartOffset": 76,
    "phaseCheckBlocks": 5,
    "samplingBudgetBlocks": 112,
    "samplingBudgetSeconds": 569.52,
    "sampleBudgetWarningShare": 0.8
  },
  "lottery": {
    "round": 329890,
    "activeRedistributionVersion": 0,
    "nextSwitchRound": 329983,
    "committingWith": {"roundLength": 152, "chainID": 100, "redistribution": "0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d", "confirmedAtBlock": 50143280}
  },
  "contracts": {
    "redistribution": [
      {"version": 0, "address": "0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d", "abi": "v0.9.4", "fromRound": 0},
      {"version": 1, "address": "0xf33a7b949c077b5c88534180b84876e07f8a4d06", "abi": "v0.9.5", "fromRound": 329983}
    ],
    "staking": [
      {"version": 0, "address": "0x...", "abi": "v0.9.4", "fromRound": 0}
    ],
    "postageStamp": "0x...",
    "postageStampStartBlock": 31305656,
    "token": "0x...",
    "storagePriceOracle": "0x...",
    "storagePriceOracleSource": "read-at-start"
  },
  "postage": {"confirmationDepth": 4, "snapshotUsedAtStart": false},
  "checks": {
    "startComplete": true,
    "atStart": {
      "chain-id": "passed", "contracts": "passed", "contract-links": "passed",
      "round-length": "passed", "phase-split": "not-run", "block-number": "passed",
      "overlay": "passed", "block-continuity": "passed", "fee-model": "passed",
      "randomness": "not-run", "snapshot": "not-run", "block-time": "not-run"
    },
    "failures": {
      "chain-id": 0, "contracts": 0, "contract-links": 0, "round-length": 0,
      "phase-split": 0, "block-number": 0, "overlay": 0, "block-continuity": 0,
      "fee-model": 0, "randomness": 0, "snapshot": 0, "block-time": 0
    }
  },
  "blockOrder": {"highestHead": 50143300, "stepBack": "none"}
}
```

Every field is always present. A value the node does not have is `null`, not left out, so a client can tell "not known" from "not provided by this version". Addresses are `0x`-prefixed hex strings, as `chequebookContractAddress` in `GET /wallet` (`wallet.go:25`). The two contract addresses in the example are the compiled-in mainnet ones (`docs/experiments/redistribution-contract-switch/spec.md`, section 9); they are public chain data compiled into every build.

### 4. Every field, its type, its unit and its source

**Table: fields of `GET /chain`**

| Field | JSON type | Unit | Source (code) | `null` when |
|---|---|---|---|---|
| `chainID` | integer | | V1: `chainID` from `InitChain`, `node.go:794` | never |
| `networkID` | integer | | V2: `networkID`, `node.go:536` | never |
| `profile.name` | string | | V3: `profile.Name`, `node.go:557-561` | never |
| `profile.source` | `preset`, `file`, `network-id` | | V3: `profile.Source`, `profile.go:26-36` | never |
| `profile.status` | `accepted`, `proposed` | | V3: `profile.Status` | never |
| `rpc.endpoints` | integer | count | V30: the number of RPC endpoints in use after `verifySameChain` (`chain.go:297`): 1 for the plain backend (`chain.go:220-221`), else the failover backend's count | never |
| `rpc.active` | integer | 1-based position | V30: position of the active endpoint, from a new `failover.Backend.ActiveIndex()` (section 7); 1 for the plain backend | never |
| `blockTime.inUseSeconds` | number | seconds | V7: the value `blockTime()` from `node.go:850` would return, computed from the same single `AverageBlockTime()` read as `blockTime.source` (section 7) | never |
| `blockTime.source` | `explicit`, `measured`, `fallback` | | V7: `explicit` when `Options.BlockTimeSet`; otherwise `measured` when the backend implements `transaction.BlockTimer` and `AverageBlockTime() > 0`; otherwise `fallback`. The same order as `blockTimeFunc` and `ObservedBlockTime` (`blocktime.go:36-41`, `backend.go:151-162`) | never |
| `blockTime.configuredSeconds` | number | seconds | V4: `Options.BlockTime` | never |
| `blockTime.explicit` | boolean | | V4: `Options.BlockTimeSet` | never |
| `blockTime.spanSeconds` | number | seconds | V5: `AverageBlockTime()` of the chain backend | nothing measured yet (0), or the backend reports none |
| `blockTime.windowSeconds` | number | seconds | V6: `WindowBlockTime()` of the chain backend | as above |
| `blockTime.lotteryStepSeconds` | number | seconds | V8: the function `stepBlockTimeFunc` returns, `node.go:910` | never |
| `blockTime.checkedAtStartSeconds` | number | seconds | V9: `Result.MeasuredBlockTime` of the start checks, kept by the report (section 7) | check 12 did not measure (it runs only with an explicit `block-time` and a non-zero `refuse-factor`) |
| `round` | object | | | the node does not run the storage incentives (no round tracker, `node.go:873-876`) |
| `round.length` | integer | blocks | V10: `RoundTracker.Length()` | `auto` has not learned a length (0) |
| `round.auto` | boolean | | V11: `profile.StorageIncentives.Auto` | never (inside `round`) |
| `round.configuredLength` | integer | blocks | V11: `profile.StorageIncentives.BlocksPerRound` | `auto` |
| `round.source` | `unconfirmed`, `stated`, `learned` | | V12: first result of `RoundTracker.Source()` | never (inside `round`) |
| `round.confirmedAtBlock` | integer | block number | V12: second result of `RoundTracker.Source()` | 0, that is while `unconfirmed` |
| `round.stopped` | boolean | | V13: `RoundTracker.Stopped()`. It is set by a confirmed disagreement (`roundtracker.go:437-472`) and also when a learned length fails the block-count validation (`roundtracker.go:762-770`); both now record their round in `lastMismatchRound` | never (inside `round`) |
| `round.lastMismatchRound` | integer | round number | V14: a new `RoundTracker.LastMismatchRound()` (section 7) | no disagreement since start |
| `round.revealStartOffset`, `round.claimStartOffset` | integer | blocks into the round | V15: `phaseOffsets(L)`, through a new exported `PhaseOffsets` (section 7) | `round.length` is `null` |
| `round.phaseCheckBlocks` | integer | blocks | V16: `RoundTracker.PhaseCheckBlocks()`; the interval is one block whatever this says when `L / 4` is 10 or less (`roundtiming.go:56-61`), which the OpenAPI description states | never (inside `round`) |
| `round.samplingBudgetBlocks` | integer | blocks | V17: `samplingBudgetBlocks(L)`, through a new exported `SamplingBudgetBlocks` (section 7) | `round.length` is `null` |
| `round.samplingBudgetSeconds` | number | seconds | V17: `samplingBudgetBlocks(L)` times `blockTime.inUseSeconds`, the same product `overSampleBudget` forms (`agent.go:183-189`) | `round.length` is `null` |
| `round.sampleBudgetWarningShare` | number | fraction, 0 is off | V17: `profile.StorageIncentives.SampleBudgetWarning`, the value set on the agent at `node.go:1961` | never (inside `round`) |
| `lottery` | object | | | the node does not run the storage incentives |
| `lottery.round` | integer | round number | V19: `Agent.Status().Round`, the round `/redistributionstate` reports, one local state-store read (`redistributionstate.go:344-350`), no RPC. After a restart it is the round persisted before the stop until the agent's first phase change sets it (`agent.go:419`); the OpenAPI description says so, and that `activeRedistributionVersion` follows it | the agent is not built yet (before `node.go:2097`), or the read fails |
| `lottery.activeRedistributionVersion` | integer | index into `contracts.redistribution` | V19: `config.VersionIndex(chainCfg.RedistributionVersions, lottery.round)` | `lottery.round` is `null` |
| `lottery.nextSwitchRound` | integer | round number | V19: `FromRound` of the entry after the active one | the active version is the last one, or `lottery.round` is `null` |
| `lottery.committingWith` | object `{roundLength, chainID, redistribution, confirmedAtBlock}` | blocks, ID, address, block number | V29: `Revealer.CommittingWith()` (`revealer.go:389-396`); `confirmedAtBlock` is `null` when 0 | the node does not run the storage incentives (the revealer is nil only then, or on a refused start, `node.go:950-952`, when the API is not serving) |
| `contracts.redistribution` | array of `{version, address, abi, fromRound}` | | V18: `chainCfg.RedistributionVersions`, `node.go:833`; `abi` is the ABI's name from a new exported `chainprofile.RedistributionABIName` (section 7), or `unnamed` for an ABI no name stands for | never; never empty on a serving node, since an empty list refuses the start (`validateContractVersions`, `node.go:836`; `config.ValidateContractVersions`, `pkg/config/chain.go:46-62`) |
| `contracts.staking` | array, as above | | V20: `chainCfg.StakingVersions`; `abi` from `chainprofile.StakingABIName` | never |
| `contracts.postageStamp` | string | address | V21: `chainCfg.PostageStampAddress` | never |
| `contracts.postageStampStartBlock` | integer | block number | V21: `chainCfg.PostageStampStartBlock` | never |
| `contracts.token` | string | address | V22: `chainCfg.TokenContractAddress` | never |
| `contracts.storagePriceOracle` | string | address | V23: `profile.Contracts.StoragePriceOracle` when the profile sets it; otherwise the address `Redistribution.OracleContract()` answered in start check 3, which the check now keeps (`chaincheck.Result.StoragePriceOracle`, section 7) | neither: the profile does not set it and check 3 did not read it (a light node or a full node without storage incentives, which do not make that read, `startchecks.go:30-34`; a read that failed; or check 3 not run yet) |
| `contracts.storagePriceOracleSource` | `configured`, `read-at-start` | | `configured` when the profile sets the address, `read-at-start` when it comes from check 3 | `contracts.storagePriceOracle` is `null` |
| `postage.confirmationDepth` | integer | blocks | V24: `Options.PostageConfirmationDepth` | never |
| `postage.snapshotUsedAtStart` | boolean | | V25: `snapshotLoaded` from `batchservice.New` (`node.go:1456-1461`), kept in an atomic of the view (section 7); `false` until the batch service is built. Not the `useEmbeddedSnapshot` decision (`node.go:1448`), which is true also when `snapshot.New` fails and the store is rebuilt from the chain (`node.go:1450-1453`) | never |
| `checks.startComplete` | boolean | | V26: set when `startChecks.log` runs, `node.go:1868` | never |
| `checks.atStart` | object, one key per check name of `chaincheck.Names()` (`chaincheck.go:36-38`); values `passed`, `not-read`, `disagreed`, `refused`, `not-run` | | V26: the report, now filled as each check runs (section 7): `passed` and `not-read` as today, `refused` for a check that answered, disagreed and refused the start, `disagreed` for the overlay check (check 7), which disagrees without refusing, `not-run` for a check that has not run (yet). An outcome only moves up in the order `passed`, `not-read`, `disagreed`, `refused`, as `run.set` orders its outcomes today (`pkg/chaincheck/start.go:127-149`). While `startComplete` is false, `not-run` can still change | never |
| `checks.failures` | object, one key per check name | count since start | V27: `Failures.Count(name)` (`chaincheck.go:103-117`), the value of `bee_chain_check_failures_total{check=name}` | never |
| `blockOrder` | object | | | the node does not run the storage incentives (the block order is built only then, `node.go:928-934`) |
| `blockOrder.highestHead` | integer | block number | V28: `BlockOrder.Highest()` | no record yet |
| `blockOrder.stepBack` | `none`, `unconfirmed`, `confirmed` | | V28: a new `BlockOrder.StepBackState()` (section 7) | never (inside `blockOrder`) |

**A start refused by a check:** section 2, "A refused start", says which refusals the endpoint can show and when the API stops answering.

### 5. Durations: numbers of seconds

Every duration is a JSON number of seconds, with a field name ending in `Seconds`. Reasons:
- It is the convention of this API: `lastSampleDurationSeconds` (`redistribution.go:27`), `postageSecondsSinceProgress` (`status.go:40`), `durationSeconds` (`pkg/api/rchash.go:21`, `pkg/api/probesample.go:24`), and `batchTTL`, a number of seconds (`postage.go:154`). No response in `pkg/api` uses Go duration text (code: no `time.Duration` field with a JSON tag, and no duration formatted as text).
- It matches the metrics, which are in seconds (`bee_eth_backend_average_block_time_seconds`), so a value read from the API and one read from `/metrics` compare directly.
- A client can compute with a number. Go duration text (`5.085s`, `250ms`, `1m0s`) needs a Go-compatible parser.

The values are `time.Duration.Seconds()`, so they keep sub-second precision; a 250 ms block reads `0.25`. `docs/experiments/chain-profile/spec.md`, section 13, sketched Go duration text; this spec decides otherwise for the reasons above.

### 6. What the endpoint leaves out, and why

- **No RPC endpoint URL, host, scheme, path or key.** Endpoint URLs often carry API keys (`docs/experiments/chain-profile/spec.md`, section 12), and rule 10 of `AGENTS.md` keeps hosts out of anything shared. The endpoint reports only the number of RPC endpoints and the position of the active one. It does not use `ActivePublicName` (`failover.go:440-446`), which includes the host.
- **No log text and no error messages.** The start report's warnings (`startchecks.go:116-118`) and a check's refusal text can name endpoints and are free text. The endpoint reports check names and outcomes only.
- **No profile file path.** Only the profile's name, which for a file without `name` is the file's base name without extension (`file.go:209-210`).
- **No wallet address, nonce or balance.** They describe the node's wallet, not its chain, and `/wallet` and `/addresses` already report the address.
- **The nonce floor (V31) is left out.** It is a property of the wallet's transactions, not of the chain, it is held in the state store (`noncefloor.go:41-51`), and its gap is already a metric and a warning. A later change can add it, for example the floor and whether the active RPC endpoint's pending nonce is below it, if the runbook's step after a chain reset needs it.
- **No new metric and no new log line (decided).** The issue proposes gauges for the block time in use and its source, the round length and its source, and the sampling budget (issue item 2), and a log line when the RPC client uses the fallback block time (issue item 3, from W2 of `docs/experiments/chain-readiness/proposal.md`). They are not wanted: the endpoint covers what they were for. The fallback is visible as `blockTime.source: fallback`, which is what the log line was meant to show, and the block time in use, the round length with its source and the sampling budget are fields of the endpoint. Adding them as well would add permanent metric names and a new log line, a behaviour change, for no information the endpoint does not already give.
- **No values read from the chain for the request.** The stake and the contract's own round would each be an RPC call. The storage-incentive price oracle address is shown only as check 3 read it at start (section 4), not read again.

### 7. Code changes

All additions are read access to values the node already holds. None changes a decision the node takes.

**`pkg/api`** (new file `chain.go`, fork copyright header):
- `type ChainInfo struct` with the fields of section 4 as Go values (durations as `time.Duration`, optional values as pointers), and `type ChainInfoSource interface { ChainInfo() ChainInfo }`.
- `func (s *Service) SetChainInfo(src ChainInfoSource)`, stored in an `atomic.Pointer` so that it can be set while the API serves.
- `chainGetHandler`: 503 while no source is set; otherwise one call to `ChainInfo()` and the JSON response. It never calls `s.chainBackend`, and it does not read `s.redistributionAgent`: that is a plain field (`pkg/api/api.go:261`, set by `SetRedistributionAgent`, `api.go:279-283`) written at `node.go:2097`, long after `/chain` serves, so reading it from the handler would be a data race. The agent is reached through the view instead (below).
- `router.go`, in `mountTechnicalDebug`: `/chain` with `checkChainAvailability`, the access-log suppression and `GET`.

**`pkg/node`** (new file `chainview.go`):
- `type chainView` implementing `api.ChainInfoSource`. It holds references set once in `NewBee`: network ID, chain ID, the profile, `chainCfg`, the chain backend (for `BlockTimer`, `WindowBlockTimer` and the failover position only), the three block-time functions, `Options.BlockTime`, `Options.BlockTimeSet` and `Options.PostageConfirmationDepth`, the round tracker, the block order, the revealer, the check counter, the start-check report and the snapshot decision.
- `startCheckReport` gets a mutex, a `refused` list next to `passed` and `notRead`, the measured block time of check 12, the storage price oracle address check 3 read, and a `complete` flag set in `log`. Today it is written only by `NewBee`'s goroutine and read once (`startchecks.go:113-152`); the view reads it while `NewBee` still writes it.
- The report is filled as each check runs, not only when `chaincheck.Start` returns: `runStartChecks` (`startchecks.go:42-101`) passes the report's `record` method as the new `StartOptions.OnOutcome`. The places in `NewBee` that refuse today also record `refused` before they return: the chain-ID refusal (`node.go:818-819`, where `checkFailures.Fail(chaincheck.ChainID)` is already called), the round check at start (`node.go:957-966`) and the block-continuity refusal (`node.go:1512-1514`). The overlay check at start (`node.go:1864`) does not refuse; when it answers `OverlayDisagrees` (`pkg/chaincheck/overlay.go:33-34`) the report records `disagreed`, since today `startCheckReport.overlay` drops that outcome (`startchecks.go:129-136`). Recording an outcome changes no decision: the same errors are returned at the same places.
- `NewBee` keeps the block order it builds at `node.go:928-934` in a variable, builds the view right after the API server starts (after `node.go:1057-1058`, before the chain sync wait at `node.go:1060-1075`), and calls `apiService.SetChainInfo(view)` when the API is on.
- Two values exist only after the view is handed to the API, so the view keeps them in atomics, written once and read by the handler: the agent, an `atomic.Pointer[storageincentives.Agent]` stored next to `apiService.SetRedistributionAgent` (`node.go:2097`), which `lottery.round` reads (`Agent.Status().Round`, `null` while the pointer is nil); and `snapshotUsedAtStart`, an `atomic.Bool` stored right after `batchservice.New` returns `snapshotLoaded` (`node.go:1456-1461`).
- The view takes `Revealer.CommittingWith()` (`revealer.go:389-396`) without holding any other lock, in particular not the block order's mutex. `CommittingWith` takes `commitGate`, which `beginCommit`, `ConfirmChain` and `Pending` hold across synced state-store writes (`revealer.go:559-580`, `:364-388`), and `Pending` takes `commitGate` and then the block order's lock (`revealer.go:672-679`); taking them in the other order could deadlock. Waiting for `commitGate` is harmless: it is held for at most one synced write, and the handler delays nothing the node does.
- `blockTime.source` and `blockTime.inUseSeconds` come from one `AverageBlockTime()` read: the view reads the span value once and applies the order of `blockTimeFunc` itself, so the two fields cannot disagree when a header read lands between two calls.
- `lottery.round` costs one local state-store read per request, `Agent.Status()` (`redistributionstate.go:344-350`), the same read `GET /redistributionstate` makes (`redistribution.go:58`). **Decided: acceptable**, since it is local, needs no RPC, and an operator who polls `/redistributionstate` already pays it; no in-memory accessor is added.

**`pkg/storageincentives`:**
- `PhaseOffsets(l uint64) (revealStart, claimStart uint64)` and `SamplingBudgetBlocks(l uint64) uint64`, exported wrappers of `phaseOffsets` and `samplingBudgetBlocks`, so that the view and the node compute them with the same code.
- `RoundTracker.LastMismatchRound() (uint64, bool)`: `disagreed`, `learnDisagreed` and the validation stop of a learned length (`roundtracker.go:762-770`, which sets `stopped` and records the round `c` of the pin) also record the round in a new field under the tracker's mutex, so `stopped: true` always comes with a round. Nothing reads it except this accessor.
- `BlockOrder.StepBackState() string` returning `none`, `unconfirmed` or `confirmed` from `state` under the mutex; `none` for an inert block order.

**`pkg/transaction/failover`:** `ActiveIndex() int` and `Len() int` from `current()` and `len(b.endpoints)`.

**`pkg/chainprofile`:** `RedistributionABIName` and `StakingABIName` exported, the first from the existing `redistributionABIName` (`profile.go:84-93`) with `unnamed` for an ABI no name stands for.

**`pkg/chaincheck`:**
- `StartOptions.OnOutcome func(check, outcome string)`, called from `run.set` (`start.go:145-149`) whenever a check's outcome moves up, with `passed`, `not-read` or `refused` (the existing `disagreed` outcome, `start.go:132`). It is not called in the warn-only runs of the other redistribution versions (`run.warnOnly`, `start.go:139-142`), whose disagreements do not refuse. Nil calls nothing.
- `Result.StoragePriceOracle *common.Address`: the address `Redistribution.OracleContract()` answered in `run.links` (`start.go:409`), set when that read answered, in the run of the active version only. Nothing in the check's decisions changes.
- The comment on `Failures.Count` (`chaincheck.go:103`) changes from "for tests" to "for tests and the API".

**`openapi/`:** the path in `Swarm.yaml`, tag `Status` as `/chainstate`, and the schemas `ChainInfo`, `ChainBlockTime`, `ChainRound`, `ChainLottery`, `ChainContracts`, `ChainContractVersion`, `ChainChecks` and `ChainBlockOrder` in `SwarmCommon.yaml`. Each field's description says its unit, when it is `null`, and for `blockTime` which consumers read which value (the table "Which consumer reads which block time"). The endpoint's description says it is wasp-only, as the file's top description asks for divergences (`Swarm.yaml:7`).

**API version.** `openapi/Swarm.yaml` goes from 8.5.0 to **8.6.0** and `openapi/SwarmCommon.yaml` from 5.0.1 to **5.1.0**: a new path and new schemas are a backward-compatible addition, a minor version under semantic versioning, which upstream's `AGENTS.md` says the API version follows. It is also what wasp did when it added fields to `/redistributionstate` (8.2.2 to 8.3.0, commit `29bb31bbe`) and to the pending-transaction responses (8.4.0 to 8.5.0, commit `abdb82a5c`).

### 8. Decisions that differ from the issue text and from the chain profile spec, section 13

**Table: decisions that differ**

| Issue #916 or chain profile spec section 13 | This spec | Why |
|---|---|---|
| Durations as Go text (`"5.09s"`) | numbers of seconds, `...Seconds` | section 5 |
| `chainId`, `networkId` | `chainID`, `networkID` | `GET /wallet` already names it `chainID` (`wallet.go:24`); one spelling in one API |
| `blockTime: {inUse, measured, configured, source}` | adds `spanSeconds`, `windowSeconds`, `lotteryStepSeconds`, `explicit`, `checkedAtStartSeconds` | since #556 the node has two measured values, and the lottery steps read the window value (`blocktime.go:43-55`) |
| `round.phaseSplit: [38, 76]` | `revealStartOffset`, `claimStartOffset` | a named field says which boundary it is |
| `round.lastMismatch` | `lastMismatchRound` and `stopped` | `stopped` is what tells an operator the node no longer plays; the round says when the last disagreement was |
| `samplingWindowSeconds` and `lastSampleSeconds` | `samplingBudgetBlocks`, `samplingBudgetSeconds` and `sampleBudgetWarningShare`; the last sample stays in `/redistributionstate` | the budget is what the agent warns against (two blocks less than the window, `agent.go:168-179`); repeating the last sample would add a second source for one value |
| `contracts: {abi, postageStamp, redistribution, staking, storagePriceOracle}` | version lists for redistribution and staking, plus `lottery.activeRedistributionVersion` and `nextSwitchRound` | since #946 to #948 the redistribution contract changes by round |
| `postageSnapshot: "used"` | `postage.snapshotUsedAtStart` and `postage.confirmationDepth` | the snapshot is a decision of one start (`node.go:1448`) |
| `checks: [{name, result, at}]` | `checks.atStart` and `checks.failures`, keyed by check name, no time | the report keeps no times (`startchecks.go:113-119`); the runtime checks report through the counter only |
| Metrics `bee_chain_block_time_in_use_seconds`, `bee_chain_block_time_source`, `bee_storageincentives_blocks_per_round`, `bee_storageincentives_sampling_window_seconds`; fallback log line | not added (decided) | section 6: the endpoint covers what they were for |
| Not in the issue | `rpc`, `lottery.committingWith`, `blockOrder` | the active RPC endpoint is the one whose measurement `blockTime` shows; the committed-with values are what an owed reveal after a restart uses; the step-back state is check 8's state, which the counter does not show |

## Protocol impact

None. The change adds one local HTTP API endpoint and read accessors in `pkg/api`, `pkg/node`, `pkg/storageincentives`, `pkg/transaction/failover`, `pkg/chainprofile` and `pkg/chaincheck`. It touches no message format, protocol name or version, handshake field, overlay derivation, chain ID, network ID, contract ABI or chequebook hash. `.github/protocol-freeze.lock` fingerprints those (`pkg/config/chain.go` chain and network IDs and chequebook hashes, protocol names and versions, handshake fields; read from the file); this change edits none of the fingerprinted lines and does not edit `pkg/config` at all. `/status`, whose snapshot is the status protocol message, is not changed. `make protocol-freeze` must stay green.

## Rule 8 and behaviour

No setting is added and no constant changes. The node sends the same transactions at the same moments: the new code only reads values, and the values it records that were not recorded before (`lastMismatchRound`, the start-check outcomes as they happen, including `refused` and `disagreed`, and the price oracle address check 3 read) are read by nothing but the API. Every start refusal is raised at the same place with the same error as today. The handler makes no RPC call; tests prove it (section "Tests"). The only state-store read per request is `Agent.Status()`, the same read `GET /redistributionstate` makes (`redistribution.go:58`); this is decided as acceptable (section 7).

## Tests

Written before the code. Each test below fails on `origin/main`: the API tests because `/chain` answers 404 there (`router.go:38`, the not-found handler), the others because the accessors they call do not exist, which is a compile failure of the test package until the code lands.

**`pkg/api`, `chain_test.go` (`package api_test`), with a fake `ChainInfoSource`:**
- `TestChainGet`: a fixed `ChainInfo` with every field set gives exactly the JSON of section 3 (field names, numbers of seconds, `0x` addresses, check maps with all 12 names).
- `TestChainGetNulls`: a light-node `ChainInfo` (no round, no lottery, no block order, nothing measured, check 12 not run) gives `null` for exactly the fields section 4 says, and every field is present.
- `TestChainGetNotReady`: no source set gives 503 with the message.
- `TestChainGetChainDisabled`: the no-op chain backend gives 403.
- `TestChainGetNoRPC`: the test server's chain backend is a mock whose every method fails the test; the request answers 200.
- `TestEndpointOptions` (`pkg/api/router_test.go:16`): `/chain` with `GET` in every mode list, next to `/chainstate` (`router_test.go:43`, `:138`, `:233`, `:328`).

**`pkg/node`, `chainview_test.go`:**
- `TestChainViewBlockTimeSource`: explicit with a backend that measures 2 s gives `explicit` and `inUse` = configured; not explicit and a span of 2 s gives `measured` and 2 s; not explicit and nothing measured gives `fallback` and the configured value; `lotteryStepSeconds` is the window value when not explicit and the configured value when explicit.
- `TestChainViewActiveVersion`: the mainnet list (switch at 329983): round 329982 gives version 0 and next switch 329983; round 329983 gives version 1 and next switch `null`; a one-entry list gives version 0 and `null`.
- `TestChainViewRound`: an `unconfirmed` tracker gives `confirmedAtBlock` `null`; after an agreeing check at block B, `stated` and B; `auto` before learning gives `length`, offsets and budget `null`; L = 152 at 5 s gives offsets 38 and 76, budget 112 blocks and 560 s (calculated: 112 × 5).
- `TestChainViewChecks`: a report with passed and not-read names and a counter with one failure of `block-continuity` gives those outcomes, `not-run` for the rest, and 1 for `block-continuity`.
- `TestChainViewChecksFillAsTheyRun`: the view is read before any check (every name `not-run`, `startComplete` false), after `record(chain-id, passed)` (only `chain-id` changed), after a refusal recorded for `contracts` (`refused`), after the overlay check answers `OverlayDisagrees` (`disagreed`), and after `log` (`startComplete` true). An outcome never moves down: `passed` after `refused` keeps `refused`.
- `TestStartChecksRecordRefusal` (`pkg/node`, through `runStartChecks` with a backend whose `PostageStamp` address has no code): the report holds `contracts: refused` when `runStartChecks` returns its error.
- `TestChainViewStoragePriceOracle`: a profile address gives that address and `configured`; no profile address and a check-3 result with an address gives that address and `read-at-start`; neither gives `null` for both fields.
- `TestChainViewNoRPC`: the view built over a backend whose every chain method fails the test, apart from `AverageBlockTime`, `WindowBlockTime`, `ActiveIndex` and `Len`, returns its `ChainInfo`.
- `TestChainViewNoSecrets`: a failover backend over two endpoints whose URLs carry a user, a password, a host, a path and a query; the JSON of the response contains none of those strings.
- `TestStartCheckReportConcurrent`: the view's `ChainInfo()` runs in one goroutine while another adds outcomes to the report, stores the agent pointer (as `node.go:2097` does) and stores the snapshot flag (as after `node.go:1456-1461`); run with `-race`, which reports any of the three written without its lock or atomic.
- `TestChainViewSnapshot`: `snapshotUsedAtStart` is `false` before the flag is stored, `true` after `snapshotLoaded` true is stored, and `false` when the snapshot was chosen (`useEmbeddedSnapshot` true) but `batchservice.New` reported it not loaded.
- `TestSetChainInfoBeforeStartChecks` (`pkg/node`): a source-order assertion of the kind `TestNewBeeReadsProfileKeys` makes (`pkg/node/chainprofile_test.go:128`, its ordered list from line 156): in the source of `NewBee`, `apiService.SetChainInfo(` appears after `b.apiServer = apiServer` and before `transaction.IsSynced(ctx, chainBackend, maxDelay)` and `runStartChecks(`.

**`pkg/storageincentives`:**
- `TestRoundTrackerLastMismatchRound`: none before a disagreement; round r after a disagreement in r; a later disagreement in r + 2 gives r + 2; an `auto` tracker whose learned length `Validate` refuses gives `stopped` and the round of that pin. The same test asserts that `MayPlay` and `Stopped` give the same answers as the existing tests expect (behaviour unchanged).
- `TestBlockOrderStepBackState`: `none` at start and for an inert block order; `unconfirmed` after one head 65 blocks below the record; `confirmed` after a second; `none` once a head is at or above the record.
- `TestPhaseOffsetsExported`, `TestSamplingBudgetBlocksExported`: equal the unexported functions for L = 32, 76, 150, 152.

**`pkg/transaction/failover`:** `TestActiveIndex`: 0 at start; 1 after `advance`; back to 0 after `Recover` moves back.

**`pkg/chaincheck`:**
- `TestStartOnOutcome`: `Start` with an `OnOutcome` recorder over a backend where check 9 passes, a check-2 read fails and check 3 disagrees; the recorder gets `fee-model passed`, `contracts not-read` and `contract-links refused`, in the order they run, each before `Start` returns. A warn-only run of another redistribution version calls the recorder for nothing.
- `TestStartKeepsStoragePriceOracle`: `Redistribution.OracleContract()` answers an address; `Result.StoragePriceOracle` is that address. When the read fails it is nil. With `StoragePriceOracle` configured and a different answer, the check refuses as today and the result holds the address that was read.

**`pkg/chainprofile`:** `TestABINames`: v0.9.4 and v0.9.5 of mainnet and the Sepolia v0.9.3-rc5 and v0.9.5-rc1 ABIs give the names of `profile.go:51-52`; another ABI gives `unnamed`.

**Mutation checks.** Each mutation is applied, checked against the original file (`docs/agent-playbooks/experiment-lifecycle.md`, "Mutation checks that actually prove something"), and must make the named test fail.

**Table: mutations and the test that must fail**

| # | Mutation | Test that fails |
|---|---|---|
| M1 | The handler calls `s.chainBackend.BlockNumber` before answering | `TestChainGetNoRPC` |
| M2 | The view calls `HeaderByNumber` on the backend to fill `highestHead` | `TestChainViewNoRPC` |
| M3 | `blockTime.source` checks the measured value before the explicit flag | `TestChainViewBlockTimeSource` (explicit case) |
| M4 | `measured` is reported when `AverageBlockTime()` is 0 | `TestChainViewBlockTimeSource` (fallback case) |
| M5 | `lotteryStepSeconds` is filled from the span value | `TestChainViewBlockTimeSource` |
| M6 | `nextSwitchRound` is taken from the active entry instead of the next one | `TestChainViewActiveVersion` |
| M7 | `VersionIndex` is called with `round - 1` | `TestChainViewActiveVersion` (round 329983) |
| M8 | `confirmedAtBlock` is 0 instead of `null` while unconfirmed (pointer not used) | `TestChainViewRound` |
| M9 | `samplingBudgetSeconds` uses the window value | `TestChainViewRound` with a window value different from the span value |
| M10 | `checks.atStart` marks every name in the report as `passed`, ignoring the not-read list | `TestChainViewChecks` |
| M11 | `checks.failures` reads the counter of the wrong name (for example always `chain-id`) | `TestChainViewChecks` |
| M12 | `rpc` is filled from `ActivePublicName` | `TestChainViewNoSecrets` |
| M13 | `omitempty` on a nullable field | `TestChainGetNulls` |
| M14 | `/chain` mounted with `handle` in the business debug group | `TestEndpointOptions` (full API disabled: 503 instead of the 204 the options test expects for technical debug routes, `router_test.go:43`) |
| M15 | `disagreed` does not record the round | `TestRoundTrackerLastMismatchRound` |
| M16 | `StepBackState` returns `confirmed` for `stepUnconfirmed` | `TestBlockOrderStepBackState` |
| M17 | The report's mutex is removed | `TestStartCheckReportConcurrent` under `-race` |
| M18 | `ActiveIndex` returns `b.active` before the move in `advance` | `TestActiveIndex` |
| M19 | `OnOutcome` called only once at the end of `Start` instead of from `run.set` | `TestStartOnOutcome` (outcomes in order, before `Start` returns) |
| M20 | `OnOutcome` called in the warn-only runs too | `TestStartOnOutcome` |
| M21 | `links` does not set `Result.StoragePriceOracle` | `TestStartKeepsStoragePriceOracle`, `TestChainViewStoragePriceOracle` |
| M22 | `SetChainInfo` moved back after the start checks (`node.go:1094`) | `TestSetChainInfoBeforeStartChecks` |
| M25 | The handler reads `s.redistributionAgent` instead of the view's atomic | `TestStartCheckReportConcurrent` under `-race` (through the API test server with the agent set while requests run) |
| M26 | `snapshotUsedAtStart` taken from `useEmbeddedSnapshot` instead of `snapshotLoaded` | `TestChainViewSnapshot`: a `batchservice.New` stand-in that reports `false` after a snapshot that failed to load gives `false` |
| M27 | `blockTime.source` and `inUseSeconds` from two separate `AverageBlockTime()` calls | `TestChainViewBlockTimeSource` with a backend whose value changes from 0 to 2 s between calls: `source` and `inUseSeconds` must agree |
| M28 | The validation stop of a learned length does not record its round | `TestRoundTrackerLastMismatchRound` (case: learned length refused by `Validate`) |
| M23 | The report lets an outcome move down (last write wins) | `TestChainViewChecksFillAsTheyRun` |
| M24 | `startCheckReport.overlay` keeps dropping `OverlayDisagrees` | `TestChainViewChecksFillAsTheyRun` |

## Measurement

No performance claim is made: the change exposes values. What must be shown is that on a running node each field equals the same value from its other source, at the moments an operator would read it. **One run per condition is enough** for that: rule 7 asks for three runs where a claim is a measured effect whose size varies between runs, and none is claimed here. A field that disagrees once is a defect whatever the other runs show.

All runs are on the local test chain (`docs/agent-playbooks/local-test-chain.md`), 2 nodes, network ID 4242, on a bench host following `docs/agent-playbooks/test-bench.md`, while no other measurement runs on that host. Results go into `results.md` in this folder.

**Table: conditions and what each must show**

| # | Run | Compared with | Must show |
|---|---|---|---|
| R1 | Start, `LC_BLOCK_TIME=2`, `LC_ROUND_LENGTH=152`, default `LC_NODE_BLOCK_TIME` (the harness writes an explicit `block-time`) | `bee.yaml`, the log lines `using chain profile` and `using chain with network`, `deployed.json`, `/metrics` | `chainID` 12345 and `networkID` 4242; `profile.source` `network-id`; `blockTime.source` `explicit` and `inUseSeconds` 2 while `spanSeconds` and `windowSeconds` follow the headers; `contracts` equal `deployed.json`; `checks.atStart` matches the `chain checks passed` line; `checks.failures` equal the metric |
| R2 | As R1 with `LC_NODE_BLOCK_TIME=unset`, `GET /chain` polled every second from the moment the API answers | `bee_eth_backend_average_block_time_seconds`, header timestamps in `headers.tsv` | `fallback` with the configured value until the second header read, then `measured`; `windowSeconds` equals the metric at each read; `spanSeconds` equals the mean of the header timestamps over the span (`docs/experiments/block-time-smoothing/spec.md`, section 2) |
| R3 | Rounds after start | log line `round length confirmed by the contracts`, `GET /redistributionstate` | `round.source` `unconfirmed` then `stated`; `confirmedAtBlock` rises once per round; `lottery.round` equals `/redistributionstate`'s `round`; offsets 38 and 76 |
| R4 | `LC_SECOND_REDISTRIBUTION=v0.9.5`, `LC_SWITCH_ROUND=S` (each node gets a profile file) | the blocks' commit transactions (the `to` address), `deployed.json` | `profile.source` `file` and `name` `localchain`; two redistribution versions; `activeRedistributionVersion` 0 and `nextSwitchRound` S in round S - 1; 1 and `null` from round S; the commit of round S goes to the address version 1 names |
| R5 | `LC_NODE_BLOCK_TIME=unset`, then `fault blocktime 1` while the chain runs, then `fault blocktime 2` again | `headers.tsv`, `faults.log`, the metric | `windowSeconds` near 1 within one header-read window after the change; `spanSeconds` moving to 1 over about five minutes (within the 337 s the smoothing spec calculates for 5 s to 2 s, section 4) and `inUseSeconds` equal to it; `lotteryStepSeconds` equal to `windowSeconds`; back to 2 after the second fault |
| R6 | As R5 but with the explicit `block-time: 2` | as R5 | `inUseSeconds` and `lotteryStepSeconds` stay 2 and `source` stays `explicit` while `spanSeconds` and `windowSeconds` move to 1 |
| R7 | `fault save`, then `fault stepback` | `bee_storageincentives_block_order_errors_total`, `bee_chain_check_failures_total{check="block-continuity"}`, the log | `blockOrder.stepBack` `unconfirmed` then `confirmed`, back to `none` once heads pass the record; `highestHead` equals the record in the log; `checks.failures.block-continuity` equals the metric |
| R8 | During R1, 10 requests a second for 60 s, then 60 s without requests | `bee_eth_backend_total_rpc_calls` (one RPC endpoint per node, so the wrapped backend's metrics are registered) | no difference between the two minutes beyond the variation of the node's own calls. This is an observation, not proof; the proof is `TestChainGetNoRPC` and `TestChainViewNoRPC` |
| R10 | Two RPC endpoints per node: the node's proxy first and a second endpoint (a second proxy instance, or anvil directly) in `blockchain-rpc-endpoint`. The harness writes one endpoint per node today (`docs/agent-playbooks/local-test-chain.md`, "Endpoint per node"), so this run edits `bee.yaml` or adds the second endpoint to the harness. Then the first endpoint is made to fail at the transport level: its proxy process is stopped, or `fault nocall NODE silent` leaves its `eth_call` unanswered past the attempt deadline. Only a transport failure moves the active endpoint (`call`, `failover.go:226-254`; a lagging endpoint is only warned about, `failover.go:302-313`, so `fault lag` does not move it). That the silent mode counts as a transport failure is an **assumption** this run checks. Then the first endpoint is restored | the failover log lines (`blockchain rpc failover enabled`, the move and the move back), `headers.tsv` | `rpc.endpoints` 2; `rpc.active` moves from 1 to 2 after the failure and back to 1 once `Recover` finds the first endpoint healthy again; `spanSeconds` and `windowSeconds` are those of the active endpoint (the failover backend passes them through, `failover.go:414-431`), so they can read `null` with `source: fallback` right after a move to an endpoint that has measured nothing yet. `/metrics` has no `bee_eth_backend_average_block_time_seconds` in this run (V6; filed as [#1024](https://github.com/crtahlin/wasp/issues/1024)) |
| R9 | A refused start with an owed reveal: a node commits in round r, is stopped, and is restarted in the reveal phase of round r with a `chain-profile` file whose PostageStamp address has no code, so check 2 refuses after the API server has started. `GET /chain` is polled every second from the start | the log (`chain check contracts: ...` and the reveal wait), `faults.log`, the reveal transaction in the blocks | while the checks run, `checks.startComplete` false and outcomes filling in; whether the API answers at all after the refusal, during the reveal wait. The code predicts it does not (section 2: the `api` shutdown step runs before `waitReveal`). If it does not, that is recorded as the result: during the wait the endpoint is not reachable and the log stays the source of the refusal. The owed reveal must still be mined, as today |

After the merge, one read on the `bench-1` testnet node (Sepolia) is compared with its `/redistributionstate`, `/metrics` and log, to show the endpoint on a real chain with the Sepolia version list (switch at 81023). No values from it go into the repository that rule 10 forbids; contract addresses are public and compiled in.

Every R run uses `skip-postage-snapshot` on network ID 4242, and the embedded snapshot is used only on network ID 1 (`node.go:2424-2430`), so no local run makes `postage.snapshotUsedAtStart` true; that field is covered by `TestChainViewSnapshot` and by the `bench-1` read only as `false`.

**A negative result** would be any field that differs from its other source in one of R1 to R7 and is not explained by the moment of reading (for example a read between two header reads), or an increase of RPC calls in R8 that the tests then confirm.

## Rollout and rollback

On by default; there is nothing to turn on. A client that does not call `/chain` sees no change. Rollback is running an older build; `/chain` then answers 404. No state is written by this change, so nothing needs cleaning up.

## Configuration

No new setting. The endpoint exposes values; there is no constant to tune.

## Upstream portability

Bee v2.8.5 has no endpoint like this (code: no `/chain` route at `upstream/v2.8.5`). A reduced endpoint is portable, because Bee v2.8.5 holds part of the values: chain and network ID, the configured block time, the window value (`pkg/transaction/wrapped/wrapped.go:128-129` at `upstream/v2.8.5`, which sets the same metric), and the versioned redistribution contracts with selection by round (`pkg/storageincentives/redistribution/versioned.go:47` at `upstream/v2.8.5`). The profile, the span value, the round tracker, the start checks, the block order and the lottery step block time are wasp packages and have no counterpart there. Ethersphere would need the endpoint's handler and the reduced view, and would have to decide whether a fork-specific path belongs in the upstream API.

This is a missing feature, not a defect, so the issue does not get `affects-upstream` (rule 11). Nothing here is sent to Ethersphere (rule 1).

## `docs/DIFFERENCES.md` impact

A new API endpoint is a difference from Bee (rule 13). The implementation's pull request adds one row to the table "HTTP endpoints wasp adds to Bee v2.8.3", in its own wording, along these lines:

| Endpoint | What it does | In wasp | Record |
|---|---|---|---|
| `GET /chain` | Reports, from memory and without an RPC call, the chain the node believes it is on: chain and network ID, the chain profile and its source, the block time in use with its source (explicit, measured, fallback) and the measured span and window values, the round length with its source and last confirmation, the phase offsets and the sampling budget, the redistribution contract versions with the active one and the next switch round, the staking and postage contracts, the postage confirmation depth, the start checks' outcomes and failure counts, and the highest head with the step-back state. In the technical debug group, root path only; it answers from the start of the API server, before the start checks, and fills in each start check's outcome as it runs. API version 8.6.0. | `main` | [#916](https://github.com/crtahlin/wasp/issues/916) ([spec](experiments/chain-state-api/spec.md)) |

The sentence before that table, which says which route group each added endpoint sits in, gains `/chain` in the technical debug group. The two lines at the top of the file are refreshed as rule 13 says, with the merge of #916 named.

## Other documents the implementation updates

- **The `block-time` flag help** (`cmd/bee/cmd/cmd.go:506`) says "If set, used as is". That overstates it: with an explicit value the block-number estimate and the transaction watchdog still follow the chain (section "Which consumer reads which block time"). The implementation's pull request corrects the help text to say which parts use the setting and which follow the chain, and points to `GET /chain`. This changes text only.
- **`docs/DIFFERENCES.md` still compares wasp with Bee v2.8.3**, while Bee v2.8.5 is released (`upstream/v2.8.5` exists). Rule 13 moves the comparison at the next upstream sync; this change only adds its row and does not do that refresh.

## Runbook impact

`docs/operators/chain-switch.md` is updated in the implementation's pull request, not in this spec's:
- Part 3, "what to watch", gets `GET /chain` as its first rows, each with "Normal", "Needs action" and "Action" as the table has now: `blockTime.source` and `inUseSeconds` (after the EEZ switch: `measured` and about 2; `explicit` with 5 needs the existing action of removing `block-time`), `round.source` and `confirmedAtBlock` (`stated` and rising every round; `stopped: true` needs the action of "If Swarm deploys new contracts at the switch"), `lottery.activeRedistributionVersion` and `nextSwitchRound` (around round 329983 on Gnosis), `checks.failures` (the same reading as the counter's row), `blockOrder.stepBack` (`none`; anything else leads to "If block numbers did not continue").
- The row on `bee_eth_backend_average_block_time_seconds` says that the metric is the window value, that it shows the configured value while nothing is measured, and that it is missing with more than one RPC endpoint; `GET /chain` `blockTime` replaces it for that check.
- The row on `bee_chain_check_failures_total` points to `checks.failures`, which has the same numbers.
- Part 1, "After the switch", uses `GET /chain` for its checks of the block time and the round length.

Generated with help of AI.
