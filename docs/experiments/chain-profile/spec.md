# Chain profile: run the storage incentives on any EVM chain by configuration

Status: spec, 2026-12-11. Nothing here is implemented.

Issues: epic [#900](https://github.com/crtahlin/wasp/issues/900); this spec is [#901](https://github.com/crtahlin/wasp/issues/901). It specifies the code of [#902](https://github.com/crtahlin/wasp/issues/902) (chain profile and presets), [#903](https://github.com/crtahlin/wasp/issues/903) (round and phase timing from the contract), [#904](https://github.com/crtahlin/wasp/issues/904) (remaining compiled-in chain values), [#905](https://github.com/crtahlin/wasp/issues/905) (fee parameters per chain), [#906](https://github.com/crtahlin/wasp/issues/906) (rollup specifics), [#907](https://github.com/crtahlin/wasp/issues/907) (start-up and runtime checks), [#909](https://github.com/crtahlin/wasp/issues/909) (debug-mode gas limit), [#910](https://github.com/crtahlin/wasp/issues/910) (funds check from used gas), [#912](https://github.com/crtahlin/wasp/issues/912) (round 0 and a break in block numbers), [#913](https://github.com/crtahlin/wasp/issues/913) (local test chain) and [#916](https://github.com/crtahlin/wasp/issues/916) (what the node believes about its chain, in the API).

It extends [the chain-readiness proposal](../chain-readiness/proposal.md) (2026-10-05), work items W2 to W7, and does not repeat its reasoning.

Not specified here:
- [#908](https://github.com/crtahlin/wasp/issues/908) and [#911](https://github.com/crtahlin/wasp/issues/911) are measurements. #908 gets `measurement.md` and `results.md` in this folder; this spec only lists the values it must measure (section "Measurement").
- [#914](https://github.com/crtahlin/wasp/issues/914) (switch to a new contract set at a declared block) carries `consensus-risk` and depends on a decision outside wasp. It gets its own spec. This spec only states what the profile must leave room for (section 15).
- [#915](https://github.com/crtahlin/wasp/issues/915) is operator documentation and needs no spec.

**Abbreviations used in this spec**
- **ABI**: application binary interface, the description of a contract's functions and how calls to them are encoded.
- **BZZ**: the Swarm token; on Gnosis Chain it is called xBZZ.
- **EEZ**: the name Gnosis uses for its planned move to 2-second blocks, described in GIP-153.
- **EIP-1559**: the Ethereum fee rule that splits a transaction's price into a base fee, which the chain sets per block and burns, and a tip to the block producer; a transaction states a fee cap and a tip cap.
- **ERC-20**: the standard interface of a fungible token contract on an EVM chain, such as `balanceOf` and `transfer`.
- **EVM**: Ethereum Virtual Machine; an EVM chain runs the same contract code as Ethereum.
- **GIP-153**: Gnosis Improvement Proposal 153, the proposal for that move.
- **Glamsterdam**: the name of a planned Ethereum network upgrade that changes gas costs.
- **L1**: layer 1, the base chain on which a rollup posts its data.
- **OP Stack**: the software stack of Optimism, on which several rollups are built.
- **PUSH4**: the EVM instruction that places a 4-byte value on the stack; a compiled contract uses it for each function selector it dispatches on.
- **RANDAO**: the random value Ethereum's consensus layer produces per block, read in a contract as `block.prevrandao`.
- **Reorg** (reorganisation): the chain replacing its most recent blocks with a different set, so that blocks the node already read are no longer part of the chain.
- **RPC**: remote procedure call; here, the JSON-RPC endpoint of a chain node that wasp reads from and sends to.
- **TTL**: time to live; for a postage stamp, how long it stays valid.

## Summary

A **chain profile** is one block of settings that describes a chain: chain ID, block time, contracts, finality, fees, RPC behaviour and polling. A node selects one with `chain-profile: <preset name or file path>`. Four presets are built in: `gnosis`, `gnosis-eez`, `ethereum` and `sepolia`. Any other EVM chain is a YAML file of the same shape.

Three rules hold throughout:

1. **With no profile set, the node behaves exactly as today on Gnosis.** It loads `gnosis` on network ID 1 and `sepolia` on network ID 10, built from the same Go values it uses today. Every default in this spec is today's compiled-in value. Each behaviour change is listed in section 16, with the reason it is acceptable.
2. **Today's fee logic is kept in full.** Every constant in it becomes a profile parameter with today's value. The logic, its order and its special cases are not replaced or simplified.
3. **Contract-bound values are read or checked, never trusted.** The round length and phase split are owned by the deployed contracts. A node confirms them with the contracts at explicit blocks, and does not play when they disagree.

Decisions this spec makes that differ from the issue texts, each explained where it is made:

**Table: decisions that differ from the issue texts**

| Issue text | This spec | Section |
|---|---|---|
| #903: `redistribution-blocks-per-round` defaults to `auto` | The `gnosis`, `gnosis-eez` and `sepolia` presets **state** 152, and the node confirms it. `auto` is for chains whose deployment no preset knows. A stated value lets a node that restarts in the reveal phase still reveal. | 5.3 |
| #903: infer the length from two changes of `currentRound()` | One pinned change gives the length exactly (`length = boundary block / round`); a second confirms that rounds start at block 0. Reads stay within 64 blocks of a real head. | 5.2 |
| #903 item 3 and #907 check 5: check the phase split before commit, reveal and claim | Before reveal and before claim only. The commit phase starts at the boundary block, and the pin already reads `currentRound()` on both contracts at `B - 1` and `B`, so a separate commit-phase read would repeat it. The existing round check before a commit (`waitForCommitRound`) also stays. | 5.2, 12 |
| #904 row 2: an unknown chain refuses to start | An unknown chain keeps today's fallback ABIs with a warning. The four storage-incentive ABIs in v0.9.4 are identical in the mainnet and testnet sets (checked), so the fallback is not wrong today. The selector check (check 2) is what refuses a chain whose contracts differ. | 8.2 |
| #904: block counts may also accept a duration | Block counts only, set per preset. All four presets have a fixed block time, and nothing measured yet shows a count is not enough. | 8.3 |
| #905: optional `lottery.max-fee` ceiling | Not part of this spec. It is new behaviour, not an exposed parameter, and its need rests on a calculation, not a measurement (rule 8). | 9.5 |
| #907 check 8: a jump limit in rounds | A step back of more than 64 blocks stops play. A forward jump only warns: it does not break any computation (section 7). No new setting. | 7, 12 |
| #907 check 12: after the first measurement; #902: refuse by default | At start, from two real headers 100 blocks apart, so the node decides before it runs. While running, today's warning stays. The refusal is on in `gnosis-eez` and `ethereum` only; `gnosis` and `sepolia` default to 0, so a node with no profile keeps today's behaviour. | 4 |
| #910: the required balance follows recorded gas | Behind `fees.funds-check.gas-from-receipts`, default `false`. A claim probably uses more than 250,000 gas: the median of on-chain claims over two rounds was 450,000 (earlier replay), too few rounds to set a default on; if that holds over more rounds, turning it on by default would change Gnosis behaviour. | 10.2 |
| #912: a "new numbering starts at" setting | No setting. Recovery is the existing `--resync`, which also clears the new record of the highest head seen and nothing else of the agent's state, and the start-up refusal names a renumbering as a possible cause. | 7 |
| #902, #904, #905: key names `finality.postage-confirmation-depth`, `logs.max-block-range`, `logs.min-block-range`, `polling.block-sync-interval`, `contracts.redistribution-blocks-per-round`, `finality.transaction-cancellation-depth`, `finality.batch-usable-blocks` | `postage.confirmation-depth`, `postage.log-page-max`, `postage.log-page-min`, `rpc.block-sync-interval`, `storage-incentives.blocks-per-round`, `transactions.cancellation-depth`, `postage.batch-usable-blocks`. Keys are grouped by the part of the node that reads them (postage listener, RPC client, storage incentives, transaction service), so one key has one reader; the round length is contract-bound but read by the storage incentives, not by contract code. | 3 |
| #902: `block-time.source: measured \| configured`, and a `deploy-block` on `redistribution`, `staking` and `price-oracle` | Dropped. The source follows from today's rule (an explicit `block-time` wins, otherwise measured, section 4), so a second key could only contradict it. Only the postage listener reads a deploy block (`postage-stamp-start-block`); no code reads one for the other three contracts. | 3 |
| #905: `fees.lottery.tip-from-history`, `fees.lottery.on-ambiguous-send`, and `fees.l1-data-fee` | `tip-from-history` and `on-ambiguous-send` are dropped: both are fixed parts of the lottery's logic (`lotteryPricing`, #772), not tuning values (section 9.2). `l1-data-fee` moves to the top level of the profile, because it states a property of the chain (section 11). | 9.2, 11 |
| #906: `l1-data-fee: arbitrum` | Not a value. No Arbitrum chain is in scope, and an Arbitrum chain is refused anyway through `block-number: parent-chain` and `randomness: constant`. | 11 |
| #903 item 3: check the phase split at start | Not at start. A phase-split read needs the boundary blocks of the current round, which the pin of the first round change provides; at start the node confirms the length with one `currentRound()` read (section 5.3), and the phase split is read before the first reveal and claim. | 5.2, 5.3 |
| #916: `round.source: compiled \| inferred \| stated` and `lastCheckedBlock` | `stated \| learned \| unconfirmed` and `confirmedAtBlock`. A length is stated (a preset or a setting, which covers today's compiled-in 152) or learned (`auto`); until a check confirms it, it is reported as `unconfirmed`, which is what an operator needs to know. Section 5.3 defines the three values. `confirmedAtBlock` names the block of the last agreeing read, not of the last read. | 13 |
| #902: `finality.postage-finality-tag: none \| safe \| finalized` | Dropped from this spec. It needs its own design (what the postage listener applies, how it combines with the confirmation depth, and a start check that the chain serves the tag), none of the four presets needs it, and #908 first measures whether the chains in scope serve `safe` and `finalized`. Today's behaviour, head minus `postage.confirmation-depth`, stays. | 3 |
| #902: a `network-id` key in each preset | Not a profile key, and a profile that sets it refuses the start. The network ID is part of the overlay derivation, so a profile that changed it would change the node's overlay; it stays a flag (Protocol impact). | 2 |
| #903 item 6: compute the minimum stake age from the stake's `lastUpdatedBlockNumber` and the learned length | Not computed by the node. The contract enforces it (`MustStake2Rounds()` in `commit` and in `isParticipatingInUpcomingRound`), and the node already asks the contract through its play check, so a node-side copy could only disagree with it. | 6 |
| #906 item 5: a setting for the sequencer-timestamp warning threshold, default 60 s | A constant of 60 s. It only produces a log line, so a setting would add surface without changing what the node does. | 11 |
| #907 check 8: block continuity owned by #907 | The highest-head record, the step-back detection and the node's response are built in #912, which needs them for its outcome and can be merged first; #907 only reports the detection as check 8. | 7, Implementation order |
| #909: the debug gas limit checked against `MinGasLimit` (21,000) and `MaxGasLimit` | Checked against `fees.lottery.min-gas-limit` (800,000) and `fees.gas.max` (10,000,000). A provided gas limit skips the estimate and the 800,000 minimum, so 21,000 would make every lottery transaction run out of gas, and a reveal that runs out of gas freezes the stake. | 10.1 |
| #913: the baseline run against `main` at 380-block rounds | At 76-block rounds. 380 does not fit `PriceOracle`'s `uint8` constant, so it needs a second source change, while #913 asks that the round length be the only change; 76 fits. 380 stays in the run matrix with the type change recorded. | 14 |
| #907's check table: check 12 owned by #902 | Owned by #907, with the other start checks; #902 supplies `block-time.refuse-factor`. | 12 |
| #907 check 8: after a step back the node does not play until the operator confirms | Play resumes by itself at the next round once a real head is at or above the record again. A lagging endpoint can cause a step back on Gnosis, and an operator step for each would stop play for hours for a cause that clears itself; a renumbered chain never reaches the record, so it still needs the operator (`--resync`). | 7 |
| #907 check 3: two `bzzToken()` reads | Seven reads: the two `bzzToken()` reads, `Redistribution.PostageContract()`, `.Stakes()`, `.OracleContract()`, `Staking.OracleContract()` and `PriceOracle.postageStamp()`, so that every contract the node uses is tied to the others. Light nodes make only the two `bzzToken()` reads. | 12 |
| #907 check 6: block-number semantics stop play | Also refuses the start when its read at a real head disagrees at start, like check 4, after a second read agrees with it (section 5.4). | 5.4, 12 |
| #905: `fees.lottery.late-cancel-base-fee-multiple` | `fees.cancellation.late-lottery-base-fee-multiple`. The cancellation keys are grouped under `cancellation`, because both kinds share their pricing (`cancelAtNonce`) and the tip boost. | 9.2 |
| #905: `history.timeout` kept "below one block time" per chain | 5 s in every preset. At 2 s blocks that is 2.5 blocks, which is still short against a 38-block phase, and #908 measures endpoint latency before another value is chosen. | 9.3 |
| #905: a `fees.lottery.no-send-on-estimate-revert` key | Dropped: it is a correctness decision (#851), kept fixed in code (section 9.2). | 9.2 |
| #905: the history and watchdog windows may also accept a duration | Block counts only, set per preset, for the same reason as #904's block counts (section 8.3): the four presets have fixed block times, and a duration form would move the effective count with every measurement. | 8.3, 9.4 |
| #904 row 8: the start-up message names `SepoliaETH` on Sepolia | `ETH`, today's `tokens.native.symbol` for the testnet (`chain.go:59`), so the message uses the profile value without a new symbol. | 8.7 |
| #903, on a mismatch: only an explicit `redistribution-blocks-per-round` that disagrees refuses the start; otherwise the node starts and does not play | A preset's stated value that disagrees at start also refuses the start. After a redeployment the preset is wrong, and a node that starts and never plays hides that from the operator; the refusal names the stated length and says to set the correct one or `auto`. The refusal runs after `startRevealer`, so an owed reveal is waited for (section 12). | 5.4 |
| #910: either #910 or #850 can be merged first; #910 refines #905's `gas-each` | #910 adds `fees.funds-check` with `gas-from-receipts` only, to the partial `fees` block that exists already (`pkg/chainprofile/file.go:139-142`); #905 later adds `transactions` and `gas-each` to the same block. Neither waits for the other, and the order against #850 stays free (`docs/experiments/funds-check-observed-gas/spec.md`, section 4). | Implementation order |

## Problem

wasp assumes one chain in several places. References are to `origin/main` at `e543983fa`.

**Table: chain assumptions compiled into wasp**

| Assumption | Where | Effect on another chain |
|---|---|---|
| Network ID 1 is chain ID 100 with 5 s blocks; network ID 10 is Sepolia with 12 s | `cmd/bee/cmd/start.go:580-597` (`getConfigByNetworkID`) | Ethereum mainnet under network ID 1 is refused as "connected to wrong network" (`pkg/node/chain.go:173-174`) |
| Chain configuration per known chain; an unknown chain gets the testnet ABIs and token symbols | `pkg/config/chain.go:53-117` | the node is never told which ABI set it uses |
| `block-time` in whole seconds | `cmd/bee/cmd/cmd.go:475` | 250 ms blocks cannot be expressed |
| 152-block round, phase = round / 4 | `pkg/storageincentives/agent.go:39-40`, `:238-248` | wrong phases on any deployment with another round length; never checked against the contract except `currentRound()` before a commit (`agent.go:345-356`) |
| Phase check every 5 blocks when a phase is longer than 10 blocks | `agent.go:290-293` | up to 10 s of the sampling window lost at 2 s blocks; the window from the claim start to the next reveal start is 114 blocks, 228 s (calculated) |
| Postage snapshot keyed to network ID 1 | `pkg/node/node.go:2245-2248` | Gnosis batch data loaded on another chain with network ID 1 |
| Cancellation depth 12, failover lag 8, batch usable after 10, all in blocks | `pkg/node/chain.go:41`, `pkg/transaction/failover/failover.go:53`, `pkg/postage/service.go:28` | the durations they stand for change with the block time |
| Fee constants in blocks and in gwei | `pkg/transaction/historytip.go:24-44`, `pkg/storageincentives/revealer.go:32, 43, 820-828`, `pkg/transaction/watchdog.go:22-31` | a 20-block history is 100 s on Gnosis and 240 s on Ethereum; a 100 gwei tip cap is worth about 1,450 times more in ETH than in xDAI (calculated from prices on 2026-12-11) |
| Round 0 and a step back in block numbers | `agent.go:827-847` | `uint64` arithmetic wraps (reasoned from the code, not run) |

The issues listed at the top give each item with its evidence. Gnosis Chain's move to 2-second blocks (EEZ, GIP-153) is expected "early 2027" and keeps chain ID 100, addresses and contract state (stated by Gnosis).

### Contract facts this spec relies on, checked against the source

The storage-incentive contract source in the `ethersphere/bee-localchain:0.9.4` image (`/app/src`), which matches `go-storage-incentives-abi` v0.9.4, was read on 2026-12-11:

- `Redistribution.sol:156`: `uint256 private constant ROUND_LENGTH = 152`. `PriceOracle.sol:42`: `uint8 private constant ROUND_LENGTH = 152`. Neither has a getter.
- `currentRound()` is `block.number / ROUND_LENGTH` in both (`Redistribution.sol:811-812`, `PriceOracle.sol:188-192`). Rounds start at block 0.
- Phases (`Redistribution.sol:818-933`): commit while `block.number % ROUND_LENGTH < ROUND_LENGTH / 4`; reveal from `ROUND_LENGTH / 4` to below `ROUND_LENGTH / 2`; claim from `ROUND_LENGTH / 2`. These are integer divisions.
- `commit` reverts with `PhaseLastBlock()` at `block.number % ROUND_LENGTH == ROUND_LENGTH / 4 - 1` (`:319-320`), and with `MustStake2Rounds()` when `_lastUpdate >= block.number - 2 * ROUND_LENGTH` (`:303`). With Solidity 0.8 checked arithmetic, that subtraction reverts below block `2 * ROUND_LENGTH`, so **no commit can succeed in rounds 0 and 1 of a new chain** (reasoned from the source, not run).
- The round seed is `keccak256(abi.encode(seed, block.prevrandao))` (`:675`).
- `Redistribution` exposes `PostageContract()`, `Stakes()` and `OracleContract()`; `PriceOracle` exposes `postageStamp()`; `PostageStamp` and `Staking` expose `bzzToken()`; `Staking` exposes `overlayOfAddress(address)` (from the ABI).

Two consequences that correct earlier documents:
- A 380-block round (#903, #913) does not fit `PriceOracle`'s `uint8` constant, whose largest value is 255. Such a deployment needs a second change, the type of the constant, besides its value. It is still a minimal contract change.
- wasp does not use the storage-incentive `PriceOracle` today. The `price-oracle-address` flag (`cmd/bee/cmd/cmd.go:100`) is the **swap** price oracle (`pkg/node/chain.go:424`). To read the storage-incentive `PriceOracle`, the node takes its address from `Redistribution.OracleContract()`.

## Hypothesis

Every chain-specific value wasp uses can be named, given today's Gnosis value as its default, and grouped per chain. If the contract-bound values among them are confirmed against the contracts instead of configured, a profile cannot make a node play with wrong round timing: a wrong profile is refused at start or stops play. Then a node can move to another EVM chain by changing configuration, and a node with no profile behaves exactly as it does now.

This is shown when (section "Measurement"): a node with no profile produces the same configuration, fees and phase timing as `origin/main`; a node on a local test chain with each preset at 0.25 s, 1 s, 2 s, 5 s and 12 s blocks, and with round lengths of 152 and another value, follows the contract; and each deliberately wrong profile produces exactly the outcome section 12 states.

A negative result would be a chain-specific value that cannot be expressed in the profile without changing the logic around it, or a check that refuses a correctly configured Gnosis node.

## Design

### 1. Terms

- A **chain profile** is the settings block of section 2. A **preset** is a profile compiled into wasp. A **file profile** is a YAML file an operator supplies.
- **Contract-bound** values are owned by the deployed contracts: round length, phase split, stamp validity, minimum stake age. A node never sets them; it checks them.
- **Chain-bound** values are properties of the chain: chain ID, block time, base-fee rule, finality, randomness source. A profile states them; checks confirm those that can be read.
- **Node-chosen** values only change how this node behaves: confirmation depth, poll intervals, fee policy, RPC endpoints.
- A node **plays** a round when it sends commit and reveal, and claim if it wins.
- A node **does not play** a round when it sends no new commit and no claim in it. A reveal owed from a commit already mined in that round is still attempted, as `docs/experiments/reveal-owed/spec.md` specifies, with the round timing the node last confirmed. Not playing never skips an owed reveal: a missed reveal freezes the stake, and today the node sends it. Every "does not play" in this spec has this meaning.
- A disagreement is **confirmed** when the same read disagrees again at the next check of the same kind (the next pin, phase-split read or real head), or when a second configured endpoint gives the same answer; with more than one endpoint, the node repeats a disagreeing read on another endpoint at once. An unconfirmed disagreement makes the node not play the current round only. Only a confirmed one stops play for the rest of the run, so one bad failover endpoint cannot stop play.
- A **real head** is a block header fetched from the endpoint, as opposed to the block number the wrapped backend estimates from elapsed time (`pkg/transaction/wrapped/wrapped.go:141-153`).
- A **boundary block** is the first block of a round.

### 2. The profile: selection, loading and precedence

**Selection.** A new setting `chain-profile` takes a preset name (`gnosis`, `gnosis-eez`, `ethereum`, `sepolia`) or a path to a YAML file. Without it:

**Table: profile loaded when `chain-profile` is not set**

| Network ID | Profile loaded | Same as today because |
|---|---|---|
| 1 | `gnosis` | built from `chaincfg.Mainnet` and today's constants |
| 10 | `sepolia` | built from `chaincfg.Testnet` |
| 5 (staging) | `sepolia` with `block-time.fallback` from the `block-time` default (5 s) | `start.go:589-590` gives staging the Sepolia chain ID and the flag default |
| any other | `custom`: chain ID from the endpoint. When that chain ID is 100 or 11155111, `custom` takes the values `config.GetByChainID` returns for it, which are the `gnosis` or `sepolia` contracts, ABIs, token symbols and chequebook hash, and nothing else from those presets: `block-time.fallback` stays the flag default of 5 s (`start.go:580-583, 595-596`), and every other key keeps today's compiled-in value. For any other chain ID it uses the v0.9.4 ABI set and testnet token symbols | `start.go:595-596` sets the chain ID to -1, so the node takes it from the endpoint, and `config.GetByChainID` (`chain.go:102-117`, called at `node.go:795, 915`) returns the full Mainnet or Testnet configuration for 100 and 11155111. Only another chain ID gets the fallback at `chain.go:108-116`. `custom` adds one warning line naming the ABI set in use for that fallback (section 8.2) |

Boot nodes stay keyed by network ID, as today (`start.go:586, 592`). They belong to the Swarm network, not to the chain.

**File profiles.** A file may name `base: <preset>`. Every key it omits takes the base's value. Without `base`, omitted node-chosen keys take the `gnosis` values. The chain-bound and contract-bound keys are each either required or take the default in the table below. A missing required key, or an unknown key, refuses the start (deferred until after `startRevealer`, section 12), so a misspelt key cannot silently keep a default.

**Table: chain-bound and contract-bound keys in a file profile without `base`**

| Key | Without `base` | Why |
|---|---|---|
| `chain-id` | required | check 1 compares it with the endpoint |
| `contracts.postage-stamp`, `contracts.redistribution`, `contracts.staking` | required | no other chain has today's addresses |
| `contracts.abi` | `v0.9.4` | the only built-in set; check 2 refuses code that does not match |
| `contracts.swap-factory`, `contracts.swap-price-oracle` | unset, as for an unknown chain today; a node with swap enabled then needs them, as today | no default is right on another chain |
| `contracts.chequebook-bytecode-hashes` | empty, as for an unknown chain today (`chain.go:108-116`), so no peer chequebook is accepted until it is set | accepting a wrong chequebook costs more than accepting none |
| `block-time.fallback` | required | Gnosis's 5 s is wrong on most other chains, and the fallback sets the stamp TTL and the phase timing until the first measurement |
| `randomness` | required | assuming `beacon` would let a node play on a chain whose round seed is predictable |
| `block-number` | `own-chain` | check 6 detects a parent-chain number independently |
| `block-production` | `regular` | a wrong value costs RPC calls or early phase changes, which the checks and the measurement show |
| `l1-data-fee` | `none` | on an OP Stack chain this underestimates the funds check; the operator states `op-stack` |
| `tokens.native.symbol`, `tokens.swarm.symbol`, `tokens.swarm.decimals` | the testnet values (`ETH`, `sBZZ`, 16), as for an unknown chain today | they change only log text |
| `tokens.native.funding-hint` | empty | the funding service does not fund an unknown chain |
| `tokens.swarm.address` | required | check 3 compares it with the contracts' `bzzToken()` |
| `postage.snapshot` | `off` | the snapshot holds chain-100 events only (check 11) |
| `fees.model` | `eip1559` | the only value; check 9 refuses a chain without a base fee |
| `fees.base-fee-max-change` | 12.5%, Ethereum's rule | the value most EVM chains keep; #908 measures it before a preset is accepted |
| `storage-incentives.blocks-per-round` | 152, stated | the v0.9.4 contracts' value; checks 4 and 6 refuse it, and the node does not play, if the deployment differs |
| `contracts.postage-stamp.deploy-block` | required with `contracts.postage-stamp` | the listener syncs from it; Gnosis's 31305656 would skip or replay another chain's events |
| `contracts.storage-price-oracle` | unset, so it is read from `Redistribution.OracleContract()` | check 3 reads the address from the deployed contracts, so no default can be wrong |

**Precedence**, lowest first: preset, then file profile, then individual flags. Only settings that already exist as flags today, plus the four new flags named in this spec, can be set individually. Everything else is set through a file profile. This keeps the number of new flags small.

**Table: existing settings and the profile key each one overrides**

| Existing setting | Profile key |
|---|---|
| `block-time` | `block-time.fallback`, and marks the block time as explicit (section 4) |
| `block-sync-interval` | `rpc.block-sync-interval` |
| `postage-confirmation-depth` | `postage.confirmation-depth` |
| `postage-sync-block-range` | `postage.log-page-max` |
| `skip-postage-snapshot` | `postage.snapshot: off` |
| `postage-stamp-address`, `postage-stamp-start-block` | `contracts.postage-stamp` |
| `redistribution-address`, `staking-address` | `contracts.redistribution`, `contracts.staking` |
| `swap-factory-address`, `price-oracle-address` | `contracts.swap-factory`, `contracts.swap-price-oracle` |
| `bzz-token-address` | `tokens.swarm.address` |
| `minimum-gas-tip-cap` | `fees.minimum-tip` |
| `gas-limit-fallback` | `fees.gas.fallback` |
| `blockchain-rpc-endpoint` | `rpc.endpoints` |

When a flag overrides a profile value, the node logs it once at info level with both values. A flag never overrides a contract-bound value without a check: an address set by flag goes through checks 2 and 3 like an address from the profile.

**New flags:** `chain-profile`, `redistribution-blocks-per-round`, `storage-incentives-phase-check-blocks` and `transaction-debug-gas-limit`.

**Where the code lives.** A new package `pkg/chainprofile`: the schema, YAML parsing, presets, precedence and validation. It returns one resolved `Profile` value that `cmd/bee/cmd/start.go` passes into `node.Options`. `pkg/config/chain.go` is not edited (section "Protocol impact").

### 3. Schema

Every key, with its type, the `gnosis` value, unit, class and owner. "Today" cites where the value is compiled in on `origin/main`.

**Table: chain profile keys**

| Key | Type | `gnosis` value (today) | Class | Owner |
|---|---|---|---|---|
| `name` | text | `gnosis` | none | #902 |
| `base` | preset name | none (file profiles only) | none | #902 |
| `status` | `accepted` or `proposed` | `accepted` | none; `proposed` logs a warning at load (#908) | #902 |
| `chain-id` | integer | 100 (`chaincfg.Mainnet.ChainID`) | chain-bound, checked (check 1) | #902, #904 row 1 |
| `block-time.fallback` | duration; a plain number means seconds | 5s (`start.go:587`) | chain-bound | #902 |
| `block-time.drift-warning` | percentage | 20% (`pkg/node/blocktime.go:24`) | node-chosen | #902 |
| `block-time.refuse-factor` | number, 0 = off | 0 (today: no check); 2 in `gnosis-eez` and `ethereum` | node-chosen | #907 check 12 |
| `block-production` | `regular` or `on-demand` | `regular` | chain-bound | #906 |
| `block-number` | `own-chain` or `parent-chain` | `own-chain` | chain-bound | #906 |
| `randomness` | `beacon`, `l1-origin`, `sequencer`, `constant` | `beacon` | chain-bound | #906 |
| `l1-data-fee` | `none` or `op-stack` | `none` | chain-bound | #906 |
| `contracts.abi` | `v0.9.4` or a directory of ABI files | `v0.9.4` | contract-bound, checked (check 2) | #904 row 2 |
| `contracts.postage-stamp` | `{address, deploy-block}` | `abi.MainnetPostageStampAddress`, block 31305656 | contract-bound, checked | #902 |
| `contracts.redistribution` | `{address}` | `abi.MainnetRedistributionAddress` | contract-bound, checked | #902 |
| `contracts.staking` | `{address}` | `abi.MainnetStakingAddress` | contract-bound, checked | #902 |
| `contracts.storage-price-oracle` | `{address}`, optional | unset; read from `Redistribution.OracleContract()` | contract-bound, checked when set | #903 |
| `contracts.swap-factory` | address | `chaincfg.Mainnet.CurrentFactoryAddress` | chain-bound | #902 |
| `contracts.swap-price-oracle` | address | `chaincfg.Mainnet.SwapPriceOracleAddress` | chain-bound | #902 |
| `contracts.chequebook-bytecode-hashes` | list of hashes | the one at `chain.go:97` | chain-bound; **preset-only on chain IDs 100 and 11155111** (Protocol impact) | #902 |
| `contracts.bytecode-hashes` | map of contract name to hash, optional | empty (no check) | contract-bound, checked when set | #907 check 2 |
| `storage-incentives.blocks-per-round` | integer or `auto` | 152, stated | contract-bound, checked (checks 4 to 6) | #903 |
| `storage-incentives.phase-check-blocks` | integer, 1 to `L / 4 - 7` when `L / 4 > 10`; not used otherwise (section 5.5) | 5 (`agent.go:290-293`) | node-chosen | #903 |
| `storage-incentives.reveal-guard.cancel-at-remaining-blocks` | blocks | 20 (`cancelAtRemainingBlocks`, `revealguard.go:23`) | node-chosen, validated against `L / 4` (section 5.1) | #903 |
| `storage-incentives.sample-budget-warning` | percentage, 0 = off | 80% (new, warning only) | node-chosen | #907 |
| `tokens.native.symbol` | text | `xDAI` (`chain.go:82`) | chain-bound | #904 row 8 |
| `tokens.native.funding-hint` | text with `{address}` | the `fund.ethswarm.org` link (`pkg/settlement/swap/chequebook/init.go:102-109`) | none | #904 row 9 |
| `tokens.swarm` | `{address, symbol, decimals}` | `abi.MainnetBzzTokenAddress`, `xBZZ`, 16 | chain-bound, checked (check 3) | #902 |
| `postage.snapshot` | `embedded` or `off` | `embedded` | chain-bound, checked (check 11) | #904 row 3 |
| `postage.confirmation-depth` | blocks, 1 to 64 | 4 (#545) | node-chosen | exists |
| `postage.batch-usable-blocks` | blocks | 10 (`pkg/postage/service.go:28`) | node-chosen | #904 row 6 |
| `postage.log-page-max` | blocks | 5000 (`listener.go:39`) | node-chosen | exists |
| `postage.log-page-min` | blocks | 100 (`listener.go:47`) | node-chosen | #902 |
| `rpc.endpoints` | list | empty (set by the operator) | node-chosen | exists |
| `rpc.max-block-lag` | blocks | 8 (`failover.go:53`) | node-chosen | #904 row 5 |
| `rpc.block-sync-interval` | blocks | 10 (`cmd.go:476`) | node-chosen | exists |
| `transactions.cancellation-depth` | blocks | 12 (`pkg/node/chain.go:41`) | node-chosen | #904 row 4 |
| `transactions.monitor-poll` | `configured` or `measured` | `configured` (`chain.go:182`) | node-chosen | #904 row 7 |
| `transactions.debug-gas-limit` | gas, `fees.lottery.min-gas-limit` (800,000) to `fees.gas.max` (10,000,000) | 1,000,000 (`transaction.go:117`) | node-chosen | #909 |
| `fees.*` | see section 9 | today's constants | per key, with type and unit: the fee table in section "Configuration"; `base-fee-max-change` and `model` are chain-bound, the others node-chosen | #905 |

Durations accept Go duration text (`250ms`, `2s`). Percentages accept `12.5%`. Native amounts accept wei with an optional unit (`100gwei`).

### 4. Block time

**Parsing.** `block-time` becomes a text flag that accepts a duration or a plain number. A plain number means seconds, so `block-time: 5`, `--block-time 5` and `BEE_BLOCK_TIME=5` keep working. `0` keeps its meaning of today. On network IDs 1 and 10 it means not set, so the network's block time applies (`start.go:256` applies the flag only when it is not 0). On any other network ID, an explicit `0` today becomes a configured block time of 0 s, because the default for those IDs is built from the flag value (`start.go:580-583`); the spec keeps that behaviour, and the 5 s flag default applies there only when the flag is not set. Any other value below 100 ms or above 30 s refuses the start, since no EVM chain in scope is outside that range. The upper bound is `maxAverageBlockTime` (30 s, `wrapped.go:22`), above which the wrapped backend treats a measured average as a stall and does not use it (`wrapped.go:169-173`); a configured block time above it could never be confirmed by a measurement. `maxAverageBlockTime` is kept fixed in code for the same reason: it separates a stall from a block time, which does not depend on the chain within the accepted range. Today a whole number of seconds above 30 is accepted, so this refusal is a behaviour change (section 16, change 12). `start.go:248-257` converts it, and nothing else changes in how the value is used: an explicit value wins (`pkg/node/blocktime.go:35-40`); otherwise the measured value is used once there is one.

**Check 12 at start.** When `block-time` is set explicitly and `block-time.refuse-factor` is not 0, the node reads two real headers at start: the head and the block 100 below it. Their timestamps give the mean block time over 100 blocks. If the explicit value is more than `refuse-factor` times larger or smaller than that mean, the node refuses to start, and the error names both values and says to remove `block-time` or correct it. If either header cannot be read, or the chain has fewer than 100 blocks, the check is skipped with a debug log, as a failed read keeps today's behaviour (section 12).

**Default.** `refuse-factor` is 0 in the `gnosis` and `sepolia` presets, so a node with no profile keeps today's behaviour (rule 1): an explicit `block-time` always wins and only produces the running warning. The `gnosis-eez` and `ethereum` presets set 2, because those are the profiles an operator chooses for a chain whose block time differs from today's Gnosis value, and a left-over `block-time: 5` is the mistake the check exists for.

Why at start and from headers: the issue text placed the check "after the first measurement", which happens while the node already runs. Refusing then would mean stopping a running node. Two headers give the same information before the node starts anything, at the cost of two RPC calls.

While the node runs, today's warning stays as it is (20% for 10 minutes, `blocktime.go:24, 27`). A node that runs through the EEZ switch with `block-time: 5` keeps running and warns. With the `gnosis` preset it keeps starting, as today; with `gnosis-eez` it refuses at its next start. On Gnosis today, `block-time: 5` against a measured 5.09 s (2026-12-11) is within a factor of 2, so a correctly configured node is not affected by the factor either.

**Sub-second chains.** Header timestamps are whole seconds. `computeAverageBlockTime` already falls back to the configured block time when the newer timestamp does not increase (`wrapped.go:161-163`), so a 0 s difference is handled today. The case that is wrong today is a difference of exactly 1 s across several sub-second blocks, where whole-second timestamps make the measured average too large. When two headers differ by less than 2 s, the change measures over the span since the last anchor whose timestamp differs by at least 2 s. On today's chains every measurement already spans more than 2 s, so this branch is not reached on Gnosis (`block-sync-interval` 10 × 5 s). It is listed in section 16, change 16.

The smoothing of the measured value for the stamp TTL stays with #556.

### 5. Round and phase timing from the contract (#903)

#### 5.1 What the node uses

The node keeps one value, the round length `L`, and derives everything from it exactly as the contract does. One shared function in `pkg/storageincentives` returns the phase boundaries of a round from `L`: the reveal start `L / 4` and the claim start `L / 2` into the round, with integer division as in the contract. The agent's phase check, the revealer and the reveal guard all call it; none of them computes a boundary from `blocksPerPhase` any more.

**Table: values derived from the round length `L`**

| Value | Formula | Today |
|---|---|---|
| round | `block / L` | `agent.go:238` |
| commit phase | `block % L < L / 4` | `agent.go:243` with `blocksPerPhase = 152 / 4` |
| reveal phase | `L / 4 <= block % L < L / 2` | `agent.go:245`, as `2 * blocksPerPhase` |
| claim phase | `block % L >= L / 2` | `agent.go:247`, as `2 * blocksPerPhase` |
| reveal start block | `round × L + L / 4` | `revealStart`, `revealer.go:215` |
| claim start block | `round × L + L / 2` | `claimStart`, `revealer.go:219`, as `2 * blocksPerPhase`; used by the reveal guard at `revealguard.go:72` and by the reveal loop, the last-chance reveal and the late-reveal warning |
| claim end block | `(round + 1) × L` | `agent.go:578` |
| last block a commit succeeds in | `block % L == L / 4 - 2`; a commit in `L / 4 - 1` reverts with `PhaseLastBlock()` | #863; `revealer.go:802` as reveal start less `lastCommitBlockOffset` (2, `revealer.go:62-67`) |
| phase-check timeout | block time × `L` | `agent.go:225` |
| batch-balance cut-off | `(block / L + 2) × L` | `agent.go:829` |
| stamp time cut-off | header of `(block / L - 1) × L` | `agent.go:837` |

**A length that is not a multiple of 4.** The phases are commit `[0, L / 4)`, reveal `[L / 4, L / 2)` and claim `[L / 2, L)`, exactly as the contract splits them. For 150 that is 37 commit blocks (0 to 36), 38 reveal blocks (37 to 74) and 75 claim blocks (75 to 149). The claim phase starts at `L / 2`, not at `2 × (L / 4)`: the two are the same for 152 but differ by one block when `L` is not a multiple of 4 (for 150: 75 against 74). Today's code computes the second in the agent (`agent.go:245, 247`), in the revealer (`revealer.go:219`) and, through it, in the reveal guard (`revealguard.go:72`). The change computes the first in all three, through the shared function, so the agent and the revealer cannot disagree about where the claim phase starts. The reveal start is `L / 4` in both today and after the change. On Gnosis every result is identical.

Other places that use 152 or `blocksPerRound` today and must take `L` from the round tracker: the round of a block in the revealer (`revealer.go:270, 899, 928`), the round length passed to `logOutcome` (`phasetx.go:521`), and the two places that pass the compiled-in constants in (`node.go:815` for the revealer, `node.go:1770-1771` for the agent). The lottery fee-pricing replay tool (`docs/experiments/lottery-fee-pricing/replay/main.go:749-750`) models today's Gnosis rounds and is out of scope.

**Block counts inside a phase.** The revealer and the reveal guard use fixed block counts measured from a phase boundary. Each one either stays a fixed count or becomes a profile key, and each is checked against `L / 4`, the length of the shorter of the commit and reveal phases (rounded down).

**Table: block counts inside a phase and what happens to each**

| Constant | Today | Meaning | Decision | Must hold |
|---|---|---|---|---|
| `revealStepBlocks` | 3 (`revealer.go:38`) | each reveal step, receipt wait included, ends after this many blocks | kept: it sets how often the loop looks again, in blocks of chain progress | `< L / 4` |
| `revealLateWarnBlocks` | 3 (`revealer.go:47`) | a reveal not mined this many blocks before the claim phase is logged at warning level | kept: a log threshold | `< L / 4` |
| `commitSettleBlocks` | 2 (`revealer.go:60`) | blocks past the reveal start before a commit counts as not mined | kept: it counts heads past a boundary, not time | `< L / 4` |
| `lastCommitBlockOffset` | 2 (`revealer.go:67`) | the last block a commit succeeds in is this many blocks before the reveal start | kept: it is a contract fact (`PhaseLastBlock()` at `L / 4 - 1`), the same for every `L` | `< L / 4` |
| `revealLastChanceBlocks` | 4 (`revealer.go:73`) | a reveal whose estimate keeps reverting is sent once with the estimation-failure gas limit this many blocks before the claim phase | kept: inclusion takes blocks, not seconds | `< L / 4` |
| `cancelAtRemainingBlocks` | 20 (`revealguard.go:23`) | the reveal guard cancels a blocker in front of an owed reveal only with at most this many blocks of the reveal phase left | **profile key** `storage-incentives.reveal-guard.cancel-at-remaining-blocks`, set per preset | `minCancelMarginBlocks <` value `< L / 4` |
| `commitRoundAttempts` | 6 (`agent.go:56`) | the commit waits at most this many reads, one block apart, for the contract to report the node's round | kept: each wait is one block | `commitRoundAttempts - 1 < L / 4 - lastCommitBlockOffset`, so the waits end before the last block a commit succeeds in |
| `winnerCheckAttempts` | 6 (`agent.go:61`) | the winner check is asked at most this many times, one block apart, in the claim phase | kept: each attempt is one block | `< L / 2`, the claim phase |
| `playCheckAttempts` | 6 (`agent.go:51`) | the play check is asked at most this many times, one block apart, when its error may pass a block later | kept: each attempt is one block | `< L / 4` |
| `minCancelMarginBlocks` | 4 (`revealguard.go:26`) | with fewer blocks left, the guard does not cancel | kept: inclusion of the cancellation and the reveal takes blocks | smaller than `cancel-at-remaining-blocks` |
| `revealReplaceAfterBlocks` | 6 (`revealer.go:32`) | see section 9 | profile key `fees.lottery.replacement.after-blocks` (section 9.4) | `< L / 4` |
| `revealFeeHeadroomBlocks` | 3 (`revealer.go:43`) | see section 9 | profile key `fees.lottery.replacement.fee-headroom-blocks` | none: it counts base-fee steps, not phase blocks |

`cancelAtRemainingBlocks` is the one count that follows the pattern of `replacement.after-blocks` (section 9.4): a profile key with a value per preset. On Gnosis today, 20 of the 38 reveal blocks are about 100 s of a 190 s phase (calculated at 5 s). On `gnosis-eez` with 152-block rounds, the whole reveal phase is 76 s, so 100 s cannot be kept; the preset keeps 20, which keeps today's share of the phase (20 of 38 blocks) and is 40 s (calculated). The `ethereum` preset also sets 20. The `gnosis` and `sepolia` presets keep 20.

**Validation.** With a stated `L`, a block count that does not satisfy its column above refuses the start, and the error names the count and `L`, and, when the node owes a reveal, the owed round and the last block for it. For 76-block rounds (`L / 4` = 19), the default 20 is refused, so the local test chain's file profile for 76 sets `cancel-at-remaining-blocks: 10` (section 14). With `auto`, the node does not play until it learns `L` (section 5.3); a learned `L` that a count does not fit is handled as a round-structure disagreement (section 5.4): the node does not play, and the error names the count. The smallest `L` the counts kept fixed in code support is 32 (`L / 4` = 8), set by `commitRoundAttempts`: 5 waits must end before block `L / 4 - 2`. With the default values of the profile keys, `cancel-at-remaining-blocks` 20 and `replacement.after-blocks` 6, which must each be below `L / 4`, the smallest `L` is 84 (`L / 4` = 21); a shorter round needs smaller values of those keys in a file profile, as the 76-block test profile sets. 152 fits every count and the `gnosis` values of both keys, so no Gnosis node is affected.

#### 5.2 Pinning a boundary block

A **pin** finds the exact boundary block `B` of round `r`: `currentRound()` answers `r` at `B` and `r - 1` at `B - 1`. The node pins with `eth_call` at explicit block numbers, through a new `CallAt(ctx, request, block)` on the transaction service. The wrapped backend already passes a block number to `CallContract` (`wrapped.go:220-223`); `transaction.Call` passes `nil` today (`transaction.go:591`).

Reads stay within the **read window**: at most 64 blocks below a real head. Providers that keep limited state history often keep about 128 blocks (stated by providers); 64 is half of that. The window is a constant, not a setting: #908 item 6 measures provider history, and a setting follows only if that shows a need (rule 8).

How a pin runs:
1. When the phase check's estimated round changes, the node fetches a real head `h`.
2. It reads `currentRound()` at `h`. If the answer is not the new round, it tries again at the next phase check.
3. With a stated length, it reads `currentRound()` at `r × L - 1` and `r × L` directly: 2 reads. With `auto`, it searches for `B` by halving the interval between the last block where it read round `r - 1` and `h`, both clipped to the read window: at most 6 reads for a 64-block window.
4. It reads `currentRound()` on the storage-incentive `PriceOracle` at `B - 1` and `B`. Both contracts must change round at the same block.

`ChainConfig` (`pkg/config/chain.go`) carries no storage-incentive `PriceOracle` ABI. The node uses `abi.MainnetPriceOracleABI` from `go-storage-incentives-abi` v0.9.4 for `currentRound()` here and for `postageStamp()` in check 3; it is identical to `abi.TestnetPriceOracleABI` in v0.9.4 (compared as parsed JSON).

A pin typically costs one header and 5 `eth_call` reads per round with a stated length: one at `h` (step 2), 2 at the predicted boundary (step 3) and 2 on `PriceOracle` (step 4); with `auto`, up to 9, since the search takes at most 6. These are not strict bounds: when the answer at `h` is not yet the new round, step 2 is repeated at the next phase check with a new header, and a read that fails on one endpoint is tried on the next (section 12). Since a phase change is noticed at most `phase-check-blocks` blocks late (at most 5 by default), the boundary is always inside the read window when the node runs normally.

**What a pin proves.** With rounds starting at block 0, `B = r × L` exactly, so `L = B / r`, one value with no ambiguity for `r >= 1`. A second pin `B2` of round `r + 1` confirms the origin: `B2 - B = L`. The issue text proposed taking the distance of two changes; one pin already gives the length when the origin is 0, and the second pin is what checks that assumption. The pin was verified live on 2026-12-11 at the boundary `B` = 49,736,072 on two Gnosis endpoints: `currentRound()` returned 327,210 at `B - 1` and 327,211 at `B`. One of the two endpoints had no state about 146 blocks back, which supports the 64-block read window. An `eth_call` at block `N` runs with `block.number == N`, verified on 2026-12-11 on three Gnosis clients (Tenderly, Nethermind v2.3.0 and Geth). An endpoint that ran it with `N + 1` would make every pin disagree by one block; the node counts that as a disagreement, not as a silent error, so it does not play once the disagreement is confirmed (section 5.4), and the error names the endpoint.

**Phase split.** When the estimated phase changes to reveal or claim, the node fetches a real head and reads, at the predicted boundary `b` (`L / 4` or `L / 2` into the round), `currentPhaseCommit()` at `b - 1` and `currentPhaseReveal()` at `b` (or `currentPhaseReveal()` at `b - 1` and `currentPhaseClaim()` at `b`). Both must answer `true`. The reads need a real head of at least `b`. When the fetched head is below `b`, the node fetches a head again at the next phase check; if no head of at least `b` is read before the phase ends, the read counts as failed, which keeps today's behaviour (section 5.4).

**The phase-split read never delays a send.** Before the reveal, the read runs next to the reveal and never holds it back: the reveal is sent as today, and a disagreement found later only stops the claim and later commits of that round (section 1). Before the claim, the read runs next to the claim's existing preparation (the winner check and the proofs). The claim is held back only by a read that has answered and disagrees. A read that agrees, or that has not answered by the time the claim is ready, does not delay it; a read that has not answered by then counts as failed. So a node with no profile on Gnosis sends its reveal and claim at the same block as today.

#### 5.3 Stated and learned length

`storage-incentives.blocks-per-round` (flag `redistribution-blocks-per-round`) is either a stated number or `auto`.

**Stated** (presets `gnosis`, `gnosis-eez`, `sepolia`: 152). The node plays with the stated length from start, as today, and confirms it:
- At start, one read of `currentRound()` at a real head `h` must equal `h / L`; a read that disagrees is read again before the start is refused (section 5.4). At Gnosis's round of about 327,000 (`currentRound()` returned 327,210 at block 49,736,004, read on 2026-12-11), only one integer length satisfies that (the interval of lengths that fit is narrower than one block). On a chain with small round numbers, several lengths fit, and the pins below decide.
- Every round, the pin must give `B / r = L`, and the second and later pins `B - B_previous = L`.
- Before reveal and before claim, the phase-split reads of that round must agree.

**`auto`** (preset `ethereum`, and any file profile that sets it). The node does not play until two pins agree on one length. That takes up to two rounds after start.

Without a length, the node cannot estimate when a round changes, so it finds the first two changes by reading. Until two pins agree, it reads `currentRound()` at every real head it fetches, and fetches a real head at least every 10 blocks (the default `block-sync-interval`; a larger setting is capped at 10 while the length is unknown). When the answer changes from `r - 1` to `r` between two heads `h1 < h2`, the boundary lies in `(h1, h2]`, at most 10 blocks wide, which is inside the 64-block read window. The pin of section 5.2 then halves that interval, at most 4 reads, and reads `PriceOracle` at `B - 1` and `B`. Cost while learning, calculated for a 152-block round: about 15 `currentRound()` reads per round, one per head, plus at most 6 for each pin, so about 21 `eth_call` reads per round for at most two rounds; a lower `block-sync-interval` raises this. After the length is learned, the pins run as in section 5.2.

Why the presets state 152 instead of `auto`: a node that restarts in the reveal phase must reveal its commit (`docs/experiments/reveal-owed/spec.md`), and the reveal phase of round `r` starts 38 blocks after the boundary, which may be outside the read window. A stated length lets that node reveal as today, and the check follows. With `auto`, the persisted length below covers the same case.

**Persisted length.** The node stores the round length it plays with, and the block of the read that last confirmed it, in the state store next to the highest-head record (section 7). With them it stores the chain ID and the redistribution contract address it commits with. It writes all four with a synced write before its first commit with that length, chain and address, and again whenever a check confirms the length at a later block. This applies to a learned length and to a stated one. Section 12 ("Refusals found while loading the profile") uses the chain ID and the address. #902's pull request builds this state and the pending-refusal mechanism of section 12; #903 writes the learned length into it (Implementation order).

**The early reveal after a restart** (`startRevealer`, `node.go:815-816`) uses the persisted length, not the configured one, because that is the length the commit was made with. A configured length that differs, or `auto`, does not change the early reveal; the checks of section 5.3 then apply to the new setting as the node runs. When a commit key is stored and no persisted length exists, the commit was made by a build before this spec, which always used the compiled-in 152 (`agent.go:39`), so the early reveal uses 152. This build writes the length before its first commit, so no other case can occur. This rule was chosen over refusing an `auto` start, which would leave the owed reveal without a length, and over making the `ethereum` preset state a length, which no deployment yet fixes. It is behaviour change 17 in section 16.

**Round source.** The node reports where its round length comes from with one of three values, used in `GET /chain` (section 13) and the metric label:
- `unconfirmed`: no check has confirmed the length in use since start. This covers a stated length before its first confirming read, a persisted length loaded at start, and `auto` before two pins agree (the length is then `null`).
- `stated`: the length comes from a preset or a setting, and at least one check has confirmed it since start.
- `learned`: the setting is `auto`, and two pins have agreed on the length since start.

`confirmedAtBlock` is the block of the last read that agreed with the length; `null` while the source is `unconfirmed`.

#### 5.4 Outcomes

**Table: round-structure outcomes**

| Situation | Outcome |
|---|---|
| A read answers and disagrees, at start | read again: on a second endpoint if one is configured, otherwise the same read once more at the next real head. Only when that read also disagrees, refuse to start, so one bad answer cannot refuse a Gnosis node. The error names the stated length, the head, the contract's round, and tells the operator to set the correct length or `auto`. This applies to a preset value as well: after a redeployment, the preset is wrong and the operator must know. When the node owes a reveal, the error also names the owed round and the last block by which the reveal must be mined. |
| A read answers and disagrees, while running | the node does not play that round (section 1: an owed reveal is still attempted); once the disagreement is confirmed (section 1), it does not play from that point on; one error line per round; counted in `bee_storageincentives_round_structure_mismatch_total`. It does not switch to the contract's length by itself: a restart with the corrected setting is needed, so the change is visible. |
| Redistribution and PriceOracle disagree with each other | same as a disagreement |
| A phase-split read disagrees | the node does not play that round: no claim is sent, and a reveal owed from a commit already mined is still attempted with the timing last confirmed (section 1); counted in the same metric. A confirmed disagreement stops play for the rest of the run. |
| A read fails (no answer, timeout, revert without data, block outside the provider's history) | **today's behaviour**: the node plays on its length, as `agent.go:352` commits on its own round when `currentRound()` cannot be read. Logged at debug level, counted in `bee_storageincentives_round_check_failures_total`. With `auto` and no length learned yet, there is no length to play on, so the node waits. |

The existing check before a commit stays as it is: `waitForCommitRound` (`agent.go:426`), called at `agent.go:346`, with its tolerance of one round in `roundsDiffer` (`agent.go:453`).

#### 5.5 Phase-check interval

`storage-incentives.phase-check-blocks` (flag `storage-incentives-phase-check-blocks`), default 5. The interval is that many block times when `L / 4 > 10`, and one block time otherwise, which is today's rule with 5 as a setting. Presets `gnosis-eez` and `ethereum` set 1.

**Upper bound.** Only the agent's reveal phase event starts a reveal while the node runs (`agent.go:187-191`); the revealer otherwise reveals only for the early reveal after a restart and for the stop wait (`revealer.go:904, 320`). An interval long enough to miss the reveal phase would therefore skip the reveal and freeze the stake. The value must be at most `L / 4 - revealLastChanceBlocks - revealStepBlocks`, so that the reveal phase is noticed with room left for one reveal step and the last-chance send (section 5.1): at most 31 for 152-block rounds and at most 12 for 76-block rounds. The presets set 5 (`gnosis`, `sepolia`) and 1 (`gnosis-eez`, `ethereum`), all inside the bound. A larger value refuses the start (deferred, section 12), and a learned `L` that it does not fit is a round-structure disagreement (section 5.4). The bound applies only when `L / 4 > 10`; otherwise the interval is one block whatever the setting (`agent.go:292`), as today. The smallest `L` the fixed counts support is 32, and with the default profile keys 84 (section 5.1). At 32, `L / 4` is 8, so the interval is one block; at 84, `L / 4` is 21, so the interval is `phase-check-blocks` (5 by default) and its bound is 14.

With the default `block-sync-interval` of 10, a check every block costs no RPC call: the block number is an estimate between header fetches (proposal W2). With `block-sync-interval` below the interval, each check can fetch a header. Checking more often removes the delay between checks, not the error of the estimate.

### 6. Values the contracts own that the node reads

Stamp validity (`PostageStamp.minimumValidityBlocks()`), price (`lastPrice()`), freeze length and minimum stake age stay owned by the contracts. The node keeps reading what it reads today and adds no setting for any of them. They count in blocks, so a shorter block time shortens them in wall-clock time; that is a contract matter (proposal, "Not in wasp's hands").

### 7. Round 0 and a break in block numbers (#912)

**Rounds 0 and 1.** The node does not play rounds 0 and 1: the gate is on the round the node would commit to (`round < 2`), not on the block at which the play check runs. A commit cannot succeed in those rounds: `MustStake2Rounds()` subtracts `2 × ROUND_LENGTH` from the block number with checked arithmetic (section "Contract facts"). It logs once at info level that the chain is too young.

**Round 2 is still lost, by the contract.** The sample and the play check for round `r` run in the claim phase of round `r - 1` (`agent.go:194-200`). The play check for round 2 therefore calls `isParticipatingInUpcomingRound` in round 1, and that function computes `block.number - 2 * ROUND_LENGTH` with checked arithmetic as well (`Redistribution.sol:842`, read from the v0.9.4 image on 2026-12-11), so it reverts for every block of round 1. The node handles the revert as any failed play check today (`isPlaying`, `agent.go:630`) and does not commit in round 2. Gating on the round does not change this, and no client that asks the contract in the previous round can play round 2. A wasp node's first commit on a new chain is therefore in round 3. This is the same on `origin/main`, so it is listed in section 16, change 7, as a fact and not as a change. `getPreviousRoundTime` returns block 0's time in round 0 instead of wrapping (`agent.go:837`); it is not reached while the node does not play, but it must not wrap if it is.

**`minBatchBalance`.** When the stored postage block `cs.Block` is above the next round's start, the node logs one error naming both, counts it in `bee_storageincentives_block_order_errors_total` and does not play that round. Today the `uint64` subtraction wraps (`agent.go:829-830`). With block numbers that only grow, this branch is not reached.

**A step back in block numbers (check 8).** The node records the highest real head it has seen, in its state store. It raises the record only from a confirmed head (section 1: the same head, or a higher one, read again at the next check, or reported by a second endpoint), the same rule the purge uses, so one endpoint that reports a head far ahead cannot raise it. Every real head the node fetches is compared with the record; this comparison needs no extra RPC call. When a real head is more than 64 blocks below it:
- the agent does not play (section 1: a reveal owed from a commit already mined is still attempted); one error line, counted in the same metric. A confirmed step back (section 1: the next real head is also more than 64 blocks below the record, or a second endpoint reports the same) stops play until real heads are back: play resumes at the next round once a real head is at or above the record again. A lagging endpoint, or a failover to one, can cause a step back on Gnosis; the node then misses the rounds until the heads return, and no more;
- the postage listener logs one error naming its stored block and the head, instead of skipping silently (`listener.go:577-580`), and counts it;
- stored round data is not compared across the step: rounds above the head's round are ignored, and are not deleted. **An owed reveal is exempt**: a round with a mined commit whose reveal is not yet mined is never ignored.

**The owed reveal across a step back.** The revealer finds the round from the block it reads today (`revealer.go:270, 899, 928`), so a stepped-back head would never find the commit key of the owed round. While a step back is not resolved, the revealer therefore never takes the owed round from the stepped-back head. It finds the owed reveal from the stored rounds: a round with a commit key and no mined reveal. Its deadline is that round's claim start under the persisted length (section 5.3), and the current block is estimated as the highest head plus the elapsed time divided by the block time, as `estimatedPending` does today (`revealer.go:921-935`). It sends the reveal while that estimate is below the deadline. If the chain was really renumbered, the reveal reverts or is not mined, which costs at most its fee; if one endpoint was wrong, the reveal reaches the other endpoints in time.

64 blocks is deeper than any reorganisation the postage confirmation depth is meant to absorb on the chains in scope (4 blocks on Gnosis). A step back that deep is a renumbering or a wrong endpoint.

**A forward jump** larger than `max(2 × L, 4 × expected blocks)` since the last head logs one warning and counts it. The expected blocks are the wall-clock time since the last real head was read, divided by the block time in use. It does not stop play: block numbers that only grow keep every computation above correct, and rounds that were skipped are simply not played.

**The purge keeps an owed round.** `purgeStaleRoundData` deletes the round data of every round more than 10 rounds below the current round (`purgeStaleDataThreshold`, `redistributionstate.go:27`; `:487-505`). A forward jump of more than 10 rounds, for example from one endpoint that reports a wrong head, would delete the commit key of an owed reveal. The purge therefore never deletes a round that still owes a reveal (a commit key stored and the reveal not mined) until a confirmed real head (section 1) is past that round's claim start.

**Recovery after a confirmed renumbering.** No new setting. The operator restarts with `--resync`, which rebuilds the postage batch store (today it reaches `useEmbeddedSnapshot` and `batchservice.New`, `node.go:1281, 1290`). The same flag also clears the new record of the highest head seen, so that the step-back check starts again from the new numbering. It clears nothing else. In particular it does not touch the agent's stored round data (`RoundData`, `redistributionstate.go:69`, with its accessors at `:308-401`): that holds commit keys, commit transactions and reveal transactions, and a reveal owed from before the restart needs its commit key (`docs/experiments/reveal-owed/spec.md`); without it the reveal is not sent and the stake is frozen. Rounds above the new head's round stay stored and are ignored, as above. Clearing the record is a new effect of `--resync` (section 16, change 13); it does not change the reveal or the stake, because the record is new and only the step-back check reads it. The start-up refusal at `node.go:1344-1350` names a renumbering of the chain as a possible cause next to a wrong endpoint. The operator runbook (#915) documents the step. A setting that tells the node where a new numbering starts was considered; it would be set wrongly more often than the event it handles happens.

### 8. Remaining compiled-in values (#904)

#### 8.1 Chain ID

With a profile, the expected chain ID comes from the profile and is checked against `eth_chainId` on every endpoint (check 1; the check exists at `chain.go:173-174`). `getConfigByNetworkID` keeps its role for boot nodes only.

#### 8.2 ABIs on an unknown chain

The four storage-incentive ABIs (PostageStamp, Redistribution, Staking, PriceOracle) are identical in the mainnet and testnet sets of `go-storage-incentives-abi` v0.9.4 (compared as parsed JSON on 2026-12-11; only the BZZ token ABI differs, and wasp does not use it from that package). The fallback at `chain.go:108-116` therefore gives an unknown chain the same ABIs a known chain gets.

So the `custom` profile keeps the fallback and logs one warning: the ABI set in use and that no preset describes this chain. Check 2 refuses a chain whose deployed code lacks the ABI's function selectors. This keeps private test chains working, including the one on `bench-1` that several merged specs used (`docs/experiments/lottery-fee-pricing/spec.md:294-306`). The issue text proposed a refusal; it would break those chains without protecting against anything the selector check does not catch.

#### 8.3 Block counts that stand for durations

Cancellation depth, failover lag, batch-usable delay and the watchdog intervals stay block counts. Each preset sets counts that keep today's duration on Gnosis (section 8.4). A duration form was considered (proposal W5): it would convert with the measured block time, so the effective count would move whenever the measurement moves, and every one of the four presets has a fixed block time. If #908 shows a chain where a count does not hold, a duration form follows as its own change.

#### 8.4 Presets

**Table: values that differ from `gnosis` in the other presets**

| Key | `gnosis-eez` | `ethereum` | `sepolia` | Label |
|---|---|---|---|---|
| `status` | `proposed` | `proposed` | `accepted` | `gnosis-eez` is accepted after the acceptance run on the EEZ test rollup (#908 comment) |
| `chain-id` | 100 | 1 | 11155111 | stated |
| `block-time.fallback` | 2s | 12s | 12s | stated (GIP-153; Ethereum protocol slot) |
| contracts | same as `gnosis` | **empty**; the node refuses to start until an operator supplies them (check 2) | today's testnet values | stated by Gnosis for the EEZ; no Ethereum deployment exists |
| `storage-incentives.blocks-per-round` | 152 | `auto` | 152 | 152 is the v0.9.4 deployment |
| `storage-incentives.phase-check-blocks` | 1 | 1 | 5 | calculated: 10 s and 60 s of delay at 5 blocks |
| `storage-incentives.reveal-guard.cancel-at-remaining-blocks` | 20 | 20 | 20 | calculated: keeps today's share of the reveal phase, 20 of 38 blocks (section 5.1) |
| `block-time.refuse-factor` | 2 | 2 | 0 | assumption from #902, to be confirmed by #908; `sepolia` keeps today's behaviour (section 4) |
| `tokens` | same as `gnosis` | ETH; BZZ at its Ethereum address | today's testnet values | stated |
| `tokens.native.funding-hint` | today's `fund.ethswarm.org` link, as on chain 100 today | empty | today's docs link | stated: `gnosis-eez` keeps today's Gnosis value |
| `postage.snapshot` | `embedded` | `off` | `off` | the snapshot holds Gnosis chain-100 events |
| `postage.confirmation-depth` | 6 (proposal from #545) | 4 | 4 | proposal until measured |
| `postage.batch-usable-blocks` | 25 | 5 | 10 | calculated to keep about 50 s, 60 s |
| `rpc.max-block-lag` | 20 | 4 | 8 | calculated to keep about 40 s, 48 s |
| `transactions.cancellation-depth` | 30 | 6 | 12 | calculated to keep about 60 s, 72 s |
| `transactions.monitor-poll` | `measured` | `measured` | `configured` | proposal |
| `randomness` | `sequencer` until Gnosis states the source | `beacon` | `beacon` | `sequencer` warns (section 11) |
| fee keys | section 9.4 | section 9.4 | today's | proposal until #908 |

The `ethereum` preset carries `network-id`-independent values only. With network ID 1 it would join the Swarm network that runs on Gnosis today, with a different chain's postage state; that is why it ships without contract addresses, and why a warning is logged whenever a profile's chain ID differs from the chain network ID 1 or 10 uses today (section "Protocol impact").

#### 8.5 Transaction monitor polling

`transactions.monitor-poll: measured` makes the transaction monitor poll at the block time in use (`blockTimeFunc`) instead of the configured value fixed at start (`chain.go:182`). Only the monitor changes: the transaction service already gets the block time through `WithBlockTime` (`chain.go:184`), which wraps it in `ObservedBlockTime` (`transaction.go:362-366`). `configured` is today's behaviour and the `gnosis` default.

The wrapped backend logs once when it falls back to the configured block time and once when it returns to a measured value (proposal W2; #916 item 3). That is a log line, not a behaviour change.

#### 8.6 Snapshot

`postage.snapshot: embedded` is honoured only when the chain ID is 100. On any other chain the node logs that the snapshot does not apply and syncs from the chain (check 11). `useEmbeddedSnapshot` (`node.go:2245-2248`) takes the chain ID in addition to its current inputs. No working configuration loads the snapshot on another chain today, because network ID 1 forces chain ID 100.

#### 8.7 Native token in the start-up message

When no RPC endpoint can be reached, the node logs that a working blockchain node "(for xDAI network in production, SepoliaETH in testnet)" is required (`pkg/node/chain.go:129`, #904 row 8). The text is wrong on any other chain. With this spec it names the profile's chain ID and `tokens.native.symbol`, for example "a working blockchain node for chain 100 (native token xDAI) is required". `tokens.native.symbol` is `xDAI` in `gnosis` and `gnosis-eez`, `ETH` in `ethereum` and `sepolia` (`chain.go:59, 82`). Only the wording of one log line changes (section 16, change 11).

### 9. Fee parameters (#905)

#### 9.1 Today's logic, step by step

This is what the defaults reproduce. Each constant named here becomes a parameter in 9.2. The logic is specified in [the lottery fee-pricing spec](../lottery-fee-pricing/spec.md) and the issues it came from.

**First send of a commit, reveal or claim** (`lotteryPricing`, `pkg/storageincentives/redistribution/redistribution.go:220-225`; `prepareTransaction`, `pkg/transaction/transaction.go:612-692`):
1. Gas limit, when the estimate succeeds: the estimate plus 33% (`GasBufferPercent`, `transaction.go:121`), at least 800,000 (the literal `800_000` in the `MinEstimatedGasLimit` field of each of the three requests, `redistribution.go:152, 176, 200`; it is not a named constant), at most 10,000,000 (`MaxGasLimit`, `transaction.go:119`).
   - When the estimate reverts, the transaction is not sent: `lotteryPricing` sets `NoSendOnEstimateRevert` for all three types, commit, reveal and claim (`redistribution.go:224`). The one exception is the revealer's last-chance reveal: when the reveal's estimate keeps reverting, it is sent once, at most `revealLastChanceBlocks` (4) blocks before the claim phase, with the gas limit of the next item (`revealer.go:69-73, 509-511`, `WithEstimateRevertFallback`).
   - When the estimate fails without a revert (or in that one exception), the gas limit is `MinEstimatedGasLimit` when one is set and `FallbackOnEstimateError` is not set, which is the case for all three lottery transactions (800,000). Otherwise a contract call gets `max(gas-limit-fallback, MinEstimatedGasLimit)` and a plain transfer 21,000 (`transaction.go:632-641`).
   - When the request carries a gas limit, the estimate is skipped and the gas limit is `min(max(limit, 21,000), 10,000,000)` (`transaction.go:663`); the 800,000 minimum does not apply. A lottery transaction carries one when `transaction-debug-mode` is set: its limit is `max(Gas-Limit header, the debug gas limit)` (`redistribution.go:151`, `node.go:778-783`). Section 10.1 states the range the debug gas limit is validated against.
2. Tip: the endpoint's suggested tip plus 50% (`BoostTipPercent`, `redistribution.go:23`), at least `minimum-gas-tip-cap` (default 0; the floor applies to the boosted tip, `fee.go:65-67`).
3. History tip: raised to the median, over the last 20 blocks (`historyTipBlocks`), of each block's 10th-percentile included tip (`historyTipPercentile`), plus 10% (`historyTipMarginPercent`), rounded up, at most 100 gwei (`maxHistoryTip`) (`historytip.go:24-44`). For an even count the median is the mean of the two middle values, rounded down (`median`, `historytip.go:217-225`). It never lowers the tip. Read at most once per block with a 5 s timeout (`historyTipTimeout`); without an answer the suggested tip stays.
4. Fee cap: 2 × the latest base fee plus the tip (`baseFeeMultiplier`, `pkg/transaction/wrapped/fee.go:16`, applied at `fee.go:79`), raised by the history tip's increase, then to at least 4 × the base fee plus the tip (`RevealBaseFeeMultiple`, `redistribution.go:30`; `raiseFeeCap`, `transaction.go:720-728`). When `raiseFeeCap` cannot read the latest header, the 2 × fee cap stays (`transaction.go:722-725`).

**Within the phase** (`pkg/storageincentives/phasetx.go`, `revealer.go`):
5. A pending lottery transaction is replaced when it is 6 blocks old (`revealReplaceAfterBlocks`, `revealer.go:32`), or sooner when its fee cap is below the base fee that 3 full blocks could reach at 9/8 per block (`revealFeeHeadroomBlocks`, `revealer.go:43`; `baseFeeAfterFullBlocks`, `revealer.go:820-828`).
6. A replacement (`ReplaceTransaction`, `transaction.go:836-880`), in this order:
   - the suggestion is taken with the boost stored with the transaction (`stored.GasTipBoost`, `transaction.go:846`), so `lottery.tip-boost` (50%) applies to a lottery replacement as to its first send;
   - for a lottery transaction, the tip is raised to the history tip and the recent tip over the last 3 blocks (`recentTipBlocks`, `historytip.go:31`), starting from the larger of the suggested tip and the stored tip plus 12%; the fee cap is raised by the amount this tip exceeds the suggested tip (`addToFeeCap`, `transaction.go:854-856`; `historytip.go:241-247`);
   - the fee cap and the tip are each at least the stored value plus 12% (`ReplacementBumpPercent`, `transaction.go:55`; `transaction.go:858-859`);
   - the fee cap is raised to at least 4 × the base fee plus the tip, kept from the first send (`transaction.go:860-864`, #854);
   - the fee cap is at least the tip (`transaction.go:865`).
7. Cancellations. Both kinds are a zero-value transfer to the node's own address at the nonce being cancelled, with a gas limit of 21,000 (`MinGasLimit`; `cancelAtNonce`, `pkg/transaction/cancelreveal.go:134-175`). Both are priced by `CancellationFees` (`cancelreveal.go:59-63`): the fee cap and the tip are each the larger of the endpoint's suggestion, taken with no tip boost (`cancelreveal.go:146`), and the cancelled transaction's value plus 12% (`ReplacementBumpPercent`); the fee cap is never below the tip. The suggestion's fee cap is 2 × the base fee plus the tip (`fee.go:16`), so every cancellation's fee cap is at least that.
   - `CancelForReveal` (`cancelreveal.go:75`) cancels a non-lottery transaction that blocks the nonce in front of an owed reveal (`revealguard.go:125`). It adds no floor of its own (it passes 0 to `cancelAtNonce`), so its fee cap is the larger of 2 × the base fee plus the tip and the bumped value.
   - `CancelLateLottery` (`cancelreveal.go:115`) cancels a lottery transaction that was not mined in its phase; on `origin/main` only a late commit is cancelled this way (`revealer.go:643`, #845). It also raises the fee cap to at least 4 times the latest base fee plus the tip (`lateCancelBaseFeeMultiple`, `cancelreveal.go:106`). It is not a lottery transaction, so the watchdog (step 10) also watches it and can raise its fee (`cancelreveal.go:108-114`).
8. An ambiguous send: commit and claim wait for a receipt as if sent; the reveal returns the error to the revealer (`redistribution.go:258-300`).

**Other sends** (stamps, staking, swap):
9. Fee cap 2 × the base fee plus the tip (`fee.go:16`), tip boost 25% (`DefaultTipBoostPercent`, `transaction.go:118`).
10. The watchdog checks pending transactions every 6 blocks (`checkBlocks`) and sends one that is more than 12 blocks old (`overdueBlocks`) again to every endpoint (`watchdog.go:22-31`). It replaces a transaction only when an endpoint answers that the fee is too low, or when the transaction's fee cap is below the latest base fee (`watchdog.go:276-288`). A replacement (`replaceWithin`, `watchdog.go:333-350`) takes the larger of the new suggestion, taken with the boost stored with the transaction (`stored.GasTipBoost`, `watchdog.go:340`, so `other-sends.tip-boost` of 25% applies again), and the stored value plus 12% (`ReplacementBumpPercent`), raises the fee cap to at least the tip (`watchdog.go:347`), and never has a fee cap above 4 times the original's (`maxFeeRaise`); past that, the transaction is marked blocked. Lottery transactions (`SelfReplacing`) are sent again but never replaced by the watchdog (`watchdog.go:278-282`); the lottery replaces them itself (steps 5 and 6).

**Funds check before a round** (`HasEnoughFundsToPlay`, `pkg/storageincentives/agent.go:1009-1031`):
11. The balance must exceed 15 transactions (`minTxCountToCover`, `agent.go:43`) × 250,000 gas (`avgTxGas`, `agent.go:46`) × a price. The price is the suggestion of `SuggestedFeeAndTip` with the lottery's 50% tip boost (`agent.go:1015`): 2 × the base fee (`fee.go:16`) plus the boosted tip, which `minimum-gas-tip-cap` floors; then raised by the history tip's increase over that tip, the history tip being capped at 100 gwei (`agent.go:1023-1025`, step 3). In short: 2 × base fee + max(max(1.5 × suggested tip, minimum tip), history tip).

**A request that carries a gas price** (the `Gas-Price` header of an API request, read with `sctx.GetGasPrice`):
12. The suggestion is the given price: the fee cap is the gas price and the tip is the gas price less the latest base fee (`SuggestedFeeAndTip`, `fee.go:28-47`). `prepareTransaction` then skips the history tip and the base-fee floor (`transaction.go:683-693`), and `ReplaceTransaction` skips them as well (`transaction.go:845-864`); the 12% bump over the stored values still applies to a replacement. The lottery requests read the gas price from their context (`redistribution.go:150, 174, 198`), but lottery sends never carry one: their context comes from the agent's phase events, not from an API request, and only the API sets it (`pkg/api/api.go:650`, `pkg/api/transaction.go:274`). No fee key changes this branch.

**A cancellation through the API** (`CancelTransaction`, `transaction.go:960-990`, the transaction cancel endpoint):
13. The suggestion is taken with no boost, or the API gas price when one is given. The tip is the larger of the suggested and the stored tip, times 110/100 with integer division. The fee cap is the larger of the suggested and the stored fee cap, plus that tip. The gas limit is the literal 21,000. The 10% (the literal `10` in `110/100`) is kept fixed in code (section 9.2).

#### 9.2 Parameters

Each compiled constant maps to exactly one key, and each default reproduces today's value in every place the constant is used. Where one constant feeds several steps, the key's comment lists them; splitting such a constant into several keys is a later change, made only when a measurement shows one of its uses needs another value.

```yaml
fees:                             # gnosis preset; every value is today's
  model: eip1559                  # only value; a header without a base fee is refused (check 9)
  base-fee-max-change: 12.5%      # step 5: the 9/8 in revealer.go:820-828
  minimum-tip: 0                  # flag minimum-gas-tip-cap; every suggestion (table below)
  suggested-fee-cap-multiple: 2   # fee.go:16; every suggestion (table below)
  replacement-bump: 12%           # transaction.go:55; steps 6, 7 and 10
  gas:
    buffer: 33%                   # step 1
    fallback: 900000              # flag gas-limit-fallback
    max: 10000000                 # step 1
  lottery:
    base-fee-multiple: 4          # steps 4 and 6
    tip-boost: 50%                # steps 2, 6 and 11 (table below)
    min-gas-limit: 800000         # step 1
    history:                      # steps 3, 6 and 11
      blocks: 20                  # also the included tip in logOutcome
      percentile: 10
      margin: 10%
      recent-blocks: 3            # step 6
      max-tip: 100gwei
      timeout: 5s
    replacement:
      after-blocks: 6             # step 5
      fee-headroom-blocks: 3      # step 5
  cancellation:                   # step 7
    tip-boost: 0%                 # cancelAtNonce and the reveal guard's fundsCover
    late-lottery-base-fee-multiple: 4   # CancelLateLottery (lateCancelBaseFeeMultiple)
  other-sends:
    tip-boost: 25%                # steps 9 and 10 (table below)
  watchdog:
    overdue-blocks: 12            # step 10
    check-blocks: 6
    max-fee-raise: 4
  funds-check:
    transactions: 15              # step 11
    gas-each: 250000
    gas-from-receipts: false      # #910, section 10.2
```

Besides `replacement-bump` (steps 6, 7 and 10), seven keys are read in more than one place. Each place must read the key, so that a changed value acts everywhere the constant acts today.

**Table: where each key with several uses is read**

| Key | Today's constant or literal | Every place it is used |
|---|---|---|
| `minimum-tip` | `minimumGasTipCap` (flag `minimum-gas-tip-cap`) | every `SuggestedFeeAndTip` call without a gas price, which floors the tip (`fee.go:65-67`); so every place in the next row |
| `suggested-fee-cap-multiple` | `baseFeeMultiplier` (`fee.go:16`, applied at `fee.go:79`) | every `SuggestedFeeAndTip` call without a gas price: the lottery's first send (`historytip.go:170`) and its fee cap when the header cannot be read (step 4); other sends (`transaction.go:686`, step 9); lottery replacements (`transaction.go:846`, step 6); watchdog replacements (`watchdog.go:340`, step 10); both cancellations (`cancelreveal.go:146`, step 7); the reveal guard's balance check for a cancellation (`fundsCover`, `revealguard.go:154, 166`); the funds check (`agent.go:1015`, step 11); and, without an API gas price, `CancelTransaction` (`transaction.go:966`) and the chequebook deployment (`pkg/settlement/swap/chequebook/init.go:63`) |
| `lottery.tip-boost` | `BoostTipPercent` (`redistribution.go:23`) | the lottery's first send (step 2), the funds check (step 11), and lottery replacements, through the boost stored with each transaction (`transaction.go:846`, step 6) |
| `other-sends.tip-boost` | `DefaultTipBoostPercent` (`transaction.go:118`) | other first sends (step 9), and their replacements by the watchdog and by `ReplaceTransaction`, through the stored boost (`watchdog.go:340`, `transaction.go:846`) |
| `lottery.replacement.after-blocks` | `revealReplaceAfterBlocks` (`revealer.go:32`) | the reveal loop (`revealer.go:447`) and the shared in-phase sender used by the commit and the claim (`phasetx.go:262`), step 5 |
| `cancellation.tip-boost` | the literal 0 | `cancelAtNonce` (`cancelreveal.go:146`) and `fundsCover` (`revealguard.go:154`), so the balance check prices the cancellation as it is sent |
| `lottery.history.blocks` | `historyTipBlocks` (`historytip.go:24`) | the history tip (steps 3, 6 and 11, `historytip.go:111`) and the included tip that `logOutcome` logs (`IncludedTip`, `phasetx.go:579`) |

Three keys of the issue text become one key each with another, because they are the same compiled constant. `other-sends.base-fee-multiple` and `funds-check.base-fee-multiple` are both `baseFeeMultiplier`, now `suggested-fee-cap-multiple`; #850 decides whether the funds check gets its own multiple, and then adds that key. `lottery.replacement.bump` is `ReplacementBumpPercent`, which the cancellations and the watchdog also use, now `replacement-bump`.

**Why about 30 fee keys are acceptable under rule 8** ("measure first, expose second"). They expose values the code already has, with today's values as defaults, so no behaviour changes until an operator sets one. The new fee keys can be set only in a profile file, never as flags; the two fee settings that are flags today, `minimum-gas-tip-cap` (`fees.minimum-tip`) and `gas-limit-fallback` (`fees.gas.fallback`), stay flags. The presets for other chains need them, and #908 measures the values those presets use. A fee ceiling (section 9.5) is different: it is new behaviour, not an existing value, so rule 8 asks for the measurement before it is added.

**Kept fixed in code, not exposed:**
- The per-type ambiguous-send handling (step 8). It is a correctness decision (#772), not a tuning value.
- `NoSendOnEstimateRevert` for commit, reveal and claim, with its one exception, the last-chance reveal (step 1). Same reason.
- `MinGasLimit`, 21,000 (`transaction.go:120`): the gas limit of a cancellation at a lottery nonce (step 7), of a plain transfer whose estimate fails (`transaction.go:640`), the floor of every estimated gas limit (`transaction.go:658-659`) and the floor of a provided one (`transaction.go:663`). It is the cost of a plain transfer on every EVM chain, not a tuning value. The API cancellation of step 13 uses its own literal 21000 in `CancelTransaction`, kept fixed for the same reason.
- The tip boost of 0 in `CancelTransaction` (`transaction.go:966`) and in the chequebook deployment (`pkg/settlement/swap/chequebook/init.go:63`). Both are operator or set-up sends that take an API gas price or the suggestion as it is; neither is a lottery send.
- The 10% tip raise of an API cancellation (step 13). It is an operator action through the API, never sent by the node on its own, and the operator can set the price with the `Gas-Price` header. The risk: on a chain whose nodes require a larger raise, or for a tip small enough that the integer division rounds the raise below 10%, the cancellation is refused as underpriced, and the operator must retry with a higher `Gas-Price`.
- `CancelForReveal`'s own base-fee floor of 0 (step 7). It is a literal in the call, not a constant; its fee cap follows `suggested-fee-cap-multiple` and `replacement-bump`.
- The mean-of-two-middle-values median, rounded down. It is part of the method, not a tuning value.
- `AmbiguousPendingTimeout`, 10 minutes (`transaction.go:61`, used at `sendwait.go:51`): how long a commit or claim waits for its receipt after an ambiguous send. It is wall-clock time, and the next phase event cancels the commit's and the claim's context anyway (`agent.go:180, 189`), so on any chain the wait ends with the phase.
- `lotteryAttemptTimeout`, 10 s (`agent.go:164`), the time one attempt of a lottery call gets on one endpoint before the next is asked. It matches the failover backend's floor for a shared deadline (`agent.go:160-163`), which is wall-clock time, not blocks. At 0.25 s blocks it is 40 blocks, still well inside a phase of 152-block rounds.

**Open fee issues.** #850, #852, #734 and #770 change the same code. #905 is merged after any of them that changes a default, so the defaults it records are the final ones. Whichever is merged first, the other rebases; neither duplicates the other.

#### 9.3 Chain-tied parameters

**Table: fee parameters tied to the block time, the native token or the chain's rules**

| Parameter | Tied to | At 5.09 s / 2 s / 12 s blocks | Chain-neutral form in this spec | Measured by #908 |
|---|---|---|---|---|
| `history.blocks` | block count | 102 s / 40 s / 240 s (calculated) | per-preset block count | tip variation over time |
| `history.recent-blocks` | block count | 15 s / 6 s / 36 s | per-preset block count | same |
| `history.max-tip` | native-token units | 100 gwei of xDAI is worth about 1,450 times less than 100 gwei of ETH | per-preset amount in the native token | sudden tip rises |
| `base-fee-max-change` | the chain's EIP-1559 rule | 12.5% on chains that keep Ethereum's rule | replaces the fixed 9/8 in `baseFeeAfterFullBlocks`; for 12.5% the result is identical | the chain's base-fee rule |
| `lottery.base-fee-multiple` | the same rule: 4 covers about 11 full blocks at 12.5% (1.125^11 = 3.65) | same | per preset, default 4 | same |
| `replacement-bump` | the execution client's replacement rule (often 10%) | same | per preset | smallest accepted bump |
| `watchdog.*-blocks` | block count | 61 s and 31 s / 24 s and 12 s / 144 s and 72 s | per-preset block count | inclusion delay |
| `lottery.tip-boost` | the endpoint's suggestion | no effect on Gnosis (suggestion 1 wei, measured 2026-12-11); can set the price on Ethereum | per preset | `eth_maxPriorityFeePerGas` from providers in use |
| `history.timeout` | wall clock | 2.5 blocks at 2 s | per preset, short against a phase: 5 s in every preset, which is 2.5 blocks of a 38-block phase at 2 s blocks | endpoint latency |

`base-fee-max-change` changes one formula: `baseFeeAfterFullBlocks` computes `baseFee × (1 + change)^n`, rounded up. The implementation keeps the integer form `(9^n / 8^n)` for 12.5%, so the `gnosis` result is bit-for-bit today's, and uses a rational form for other values.

#### 9.4 Fee values in the other presets

`gnosis-eez`: the block-count parameters scaled to keep today's durations (`history.blocks` 50, `recent-blocks` 8, `watchdog.overdue-blocks` 30, `check-blocks` 15, `replacement.after-blocks` 15); everything else as `gnosis`. `ethereum`: block counts scaled the same way (`history.blocks` 8, `recent-blocks` 1, `watchdog.overdue-blocks` 5, `check-blocks` 3, `replacement.after-blocks` 3), `history.max-tip` and `tip-boost` from the #908 fee history. All are proposals with `status: proposed` until #908 measures them; the replay in "Measurement" chooses the Ethereum values.

`replacement.after-blocks` at 15 on `gnosis-eez` keeps today's 30 s, which is 15 of the 38 blocks of a 2 s phase (calculated). It must stay well below `L / 4`; the profile refuses a value of `L / 4` or more.

#### 9.5 Not in this spec: a fee ceiling

#905 proposes `lottery.max-fee`, a ceiling above which the node skips a round. It is new behaviour, not a parameter of today's logic. Its need rests on a calculation for Ethereum (fees above about 2.2 gwei exceed rewards, under the assumption that the stamp price is rescaled), not on a measurement. Rule 8 says measure first. It is left to its own issue once #908's Ethereum fee history exists.

### 10. Gas limits

#### 10.1 Debug-mode gas limit (#909)

`transactions.debug-gas-limit` (flag `transaction-debug-gas-limit`), default 1,000,000 (`transaction.DefaultGasLimit`, `transaction.go:117`). It replaces `DefaultGasLimit` at `pkg/node/node.go:778-783` and is used only when `transaction-debug-mode` is set. A Gas-Limit header on an API request still wins when it is larger, as today (`max(header, c.gasLimit)`, `redistribution.go:151`).

**What #909 validates.** A provided gas limit skips the estimate and the 800,000 minimum of lottery transactions (section 9.1, step 1), so in debug mode the debug gas limit is the gas limit of every commit, reveal and claim. A value of 21,000 would make each of them run out of gas, and a reveal that runs out of gas is not mined, which freezes the stake. #909 therefore refuses the start on a value below `fees.lottery.min-gas-limit` (800,000 by default) or above `fees.gas.max` (10,000,000 by default, today's `MaxGasLimit`). Today's default, 1,000,000, is inside that range. The value is consumed at `node.go:778-783`, before the revealer starts, so a value out of range is a pending refusal, raised after `startRevealer` like the others (section 12, "Where the start checks run"); until then the node uses today's 1,000,000. Before #905 is merged, the profile has no `fees.*` keys, so #909 validates against today's values: the literal 800,000 of the lottery requests and `MaxGasLimit` (10,000,000).

The issue makes it depend on a measurement: #911's Sepolia run records the gas used by commit, reveal, claim, batch creation and stake deposit after Glamsterdam. If none comes near 1,000,000, the setting is still added only when the operator decides the surface is worth it. The key exists in the profile either way, so that the code reads one value.

#### 10.2 Funds check from used gas (#910)

**Refined by `docs/experiments/funds-check-observed-gas/spec.md`, which is what was built.** The records are in their own state-store key, `redistribution_gas_used`, with the chain ID, not in the persisted status; the check uses the highest of the last five records per kind, not the last one; the records are collected with the key off too; and the API field is `fundsCheckGas`, not `lastGasUsed`. The key name `fees.funds-check.gas-from-receipts` and its default `false` are kept. The outline below is the earlier version.

The node records, from receipts with status 1, the gas used by its last commit, reveal and claim, as a new field of the persisted redistribution status, next to `Fees` (`redistributionstate.go:54`, updated by `AddFee` at `:237-247`). It is not a separate state-store key. A reverted receipt is ignored: a revert is not what the next round will cost.

With `fees.funds-check.gas-from-receipts: true`:

```
per round   = gas(commit) + gas(reveal) + gas(claim)
              each the last recorded value, or gas-each before one is recorded
required    = max(transactions × gas-each, (transactions / 3) × per round) × price
```

`transactions / 3` uses integer division, rounded down, so a value that is not a multiple of 3 counts only the whole rounds it covers. With 15 transactions, `transactions / 3` is 5 rounds, which is today's 15. The price side is today's (step 11 of section 9.1: `suggested-fee-cap-multiple` × base fee plus the larger of the boosted, floored suggested tip and the history tip), and #850 may change it.

**Default `false`, which is today's formula.** A claim on Gnosis probably uses more than 250,000 gas: the median of on-chain claims over two rounds was 450,000 (the lottery fee-pricing replay, `docs/experiments/lottery-fee-pricing/replay/main.go:111-113`), too few rounds to set a default on, and a claim's calldata alone is 4,036 to 4,324 bytes; #910 measures the gas used over more rounds on `mainnet-canary`. If it holds, turning the change on by default would raise the required balance on Gnosis after a node's first win, which is a change of today's behaviour. A preset for a chain whose gas schedule differs (Glamsterdam's state gas) can turn it on.

The recorded values are shown in `/redistributionstate` as `lastGasUsed: {commit, reveal, claim}`, so an operator sees what the check is based on.

### 11. Rollup specifics (#906)

**Table: rollup keys and their values**

| Key | Values | Effect | Default |
|---|---|---|---|
| `randomness` | `beacon` | today | `beacon` |
| | `l1-origin` | plays; warns at start that the sequencer has a limited choice among recent L1 RANDAO values (OP Stack, stated in its specification) | |
| | `sequencer` | plays; warns at start that the sequencer sets the value | |
| | `constant` | **does not play**: the round seed would be predictable (Arbitrum returns 1, stated in its documentation). A fix is a contract change. | |
| `block-number` | `own-chain` | today | `own-chain` |
| | `parent-chain` | refused at start. Check 6 detects it independently: the contract's round at a block differs from `block / L`. | |
| `l1-data-fee` | `none` | today | `none` |
| | `op-stack` | the expected L1 data fee, read from the chain's `GasPriceOracle` predeploy for each game transaction's calldata, is **added** to the funds check. Tip, fee cap and replacements are not changed. Calldata sizes: commit 68 bytes, reveal 100 bytes, claim 4,036 to 4,324 bytes (measured on Gnosis, 2026-12-11). | |
| `block-production` | `regular` | today | `regular` |
| | `on-demand` | the wrapped backend fetches a header on every block-number read instead of estimating from elapsed time | |

**Sequencer timestamps.** The node warns once when the real head's timestamp and the local clock differ by more than 60 s, and again after it recovers. A constant, not a setting: it only produces a log line. Sub-second measurement is section 4.

Arbitrum's L1 fee is not specified: no Arbitrum chain is in scope, and its `block-number` behaviour is refused anyway.

### 12. Start-up and runtime checks (#907)

All checks report the same way: one log line per occurrence (error for a refusal or a stop, warning otherwise) and one counter, `bee_chain_check_failures_total{check="<name>"}`. A check that passes logs nothing after start; at start, one info line lists the checks that ran and passed.

**Table: the 12 checks**

| # | Check | What is read | When | Passes when | On a disagreement | Owner |
|---|---|---|---|---|---|---|
| 1 | Chain ID | `eth_chainId` on every endpoint | start | equals `chain-id` | refuse to start (exists); with a profile, a pending refusal raised after `startRevealer` when the endpoint matches the network-ID preset ("Check 1 with a profile") | #902 |
| 2 | Contracts exist and match the ABI | `eth_getCode` at each of the four contract addresses listed below the table (not the token) | start | code is non-empty; contains the 4-byte selector of every ABI function the node calls; matches `contracts.bytecode-hashes` when set | refuse to start | #907 |
| 3 | Contracts agree with each other and the token | `PostageStamp.bzzToken()`, `Staking.bzzToken()`, `Redistribution.PostageContract()`, `.Stakes()`, `.OracleContract()`, `Staking.OracleContract()`, `PriceOracle.postageStamp()` | start | each equals the profile's address; both `OracleContract()` reads are equal, and equal `storage-price-oracle` when set | refuse to start | #907 |
| 4 | Round length | `currentRound()` at a real head; pins (section 5.2) | start, then every round | section 5.3 | start: refuse; running: does not play | #903 |
| 5 | Phase split | `currentPhase*()` at `b - 1` and `b` | before reveal and before claim, every round | both `true` | does not play that round | #903 |
| 6 | Block-number semantics | `currentRound()` at a real head `h` | start, every round | equals `h / L` (with check 4 this is one read) | start: refuse; running: does not play | #903 |
| 7 | Overlay | `Staking.overlayOfAddress(owner)` for a staked node | start, after the overlay update at `node.go:1666-1673`, and after any stake change | equals the overlay the node computes | does not play | #907 |
| 8 | Block continuity | real head against the highest head stored | start (the postage-store check at `node.go:1324-1351` exists), then at every real head the node fetches | not more than 64 blocks below | step back: does not play (section 7); forward jump: warning | #907, #912 |
| 9 | Fee model | latest header | start | carries a base fee when `fees.model: eip1559` | refuse to start (today this fails at the first send with `ErrEIP1559NotSupported`, declared at `fee.go:19` and returned at `fee.go:74-75`) | #907 |
| 10 | Randomness | the profile | start | `beacon` | `constant`: does not play; `l1-origin`, `sequencer`: warning | #906 |
| 11 | Snapshot | chain ID | start | 100 when `postage.snapshot: embedded` | snapshot not used, the listener syncs from the chain; info line | #904 |
| 12 | Block time | two real headers 100 blocks apart | start, when `block-time` is explicit | within `block-time.refuse-factor` of their mean | refuse to start | #907 |

**When a read fails** (checks 2 to 8: no answer, timeout, revert without data, block outside history), today's behaviour is kept. At start, the read is tried on each failover endpoint; if none answers, the node starts with an error logged, as a node starts today without these checks. While running, a failed read does not stop play (`agent.go:352`). Only a read that answers and disagrees refuses a start or stops play. Changing what a failed read does is a behaviour change and is not part of this spec.

Check 2's selector test: a 4-byte function selector appears in the dispatch code of a compiled contract as the operand of a push instruction, usually `PUSH4`, and of a shorter push (`PUSH1` to `PUSH3`) when the selector's leading bytes are zero. The node scans the deployed code for each selector of the functions it calls and matches any `PUSH1` to `PUSH4` operand whose value equals the selector. This rejects a contract with a different interface. It does not prove the functions behave the same, which is what the optional bytecode hash is for. The scan would also refuse a correct deployment behind a proxy, whose own code does not contain the selectors of the implementation; a deployment behind a proxy is out of scope for v0.9.4, and supporting one is left to a later change.

Check 2 scans these addresses: `contracts.postage-stamp`, `contracts.redistribution`, `contracts.staking`, and the storage-incentive `PriceOracle` (from `contracts.storage-price-oracle` or `Redistribution.OracleContract()`), each against the ABI functions the node calls on it. The BZZ token (`tokens.swarm.address`) is not scanned: on Gnosis, xBZZ (`0xdBF3Ea6F5beE45c02255B2c26a16F300502F68da`) is a 286-byte proxy whose own code contains no ERC-20 selectors (read with `eth_getCode` by the reviewer on 2026-12-11), so the scan would refuse every Gnosis node. Check 3 ties the token to the contracts instead: `PostageStamp.bzzToken()` and `Staking.bzzToken()` must equal `tokens.swarm.address`. The swap factory and the swap price oracle are not scanned; this spec does not change how the node uses them. Today's Gnosis and Sepolia deployments must pass the scan; the Measurement section checks this on both chains before any check 2 refusal is merged.

**Where the start checks run.** Every new start refusal in this spec runs in `NewBee` after `startRevealer` (`node.go:815-816`; `startRevealer`, `node.go:2009-2013`): check 1 when a profile is set ("Check 1 with a profile" below), checks 2, 3, 4, 6, 9 and 12, the block-time range of section 4 and the block-count validation of section 5.1. A refusal there returns a build error, which goes through `shutdownAfterBuildError` (`node.go:2015-2030`); that waits for a pending reveal, bounded by its reveal phase, before the node exits. So a node that owes a reveal at a refused restart still sends it, as after any build error today. `block-time` is parsed in `cmd/bee/cmd/start.go`. A value outside the range is handled like the load-time refusals below: it is replaced by the network's default block time before it reaches `InitChain` (`node.go:752`, then the wrapped backend, `chain.go:294`) and `blockTimeFunc` (`node.go:773`), which feeds the revealer, and the refusal is raised after `startRevealer`. Otherwise a refused 50 ms would make the wrapped backend estimate the block number about 100 blocks ahead on Gnosis until a newer header arrives (`wrapped.go:146-152`, fallback `:161-163`), the early reveal would see the claim phase as started and give up (`revealer.go:897-901`), and the stop wait would end at once (`revealer.go:310-313`).

**The early reveal checks a real head before giving up.** Before the early reveal or the stop wait gives up because the block number is at or past the claim start, it reads one real head and gives up only if that head is at or past the claim start. This covers an accepted sub-second `block-time` (100 ms to 1 s) on `gnosis` or `sepolia`, where `refuse-factor` is 0: the estimate can run ahead for up to one `block-sync-interval` after start, until the first real header. Today's 1 s minimum limits that to about 5 blocks on Gnosis.

**Refusals found while loading the profile** are deferred to the same point. `pkg/chainprofile` and `cmd/bee/cmd/start.go` find these before `NewBee`: a file that cannot be read or parsed, an unknown key, a `network-id` key, `contracts.chequebook-bytecode-hashes` set on chain ID 100 or 11155111, a file without `base` that lacks a required key (section 2), a `transactions.debug-gas-limit` outside its range (section 10.1, consumed at `node.go:778-783`, before the revealer), a `block-time` outside 100 ms to 30 s (replaced by the network's default block time, as above), `block-number: parent-chain`, an unknown value for `randomness`, `block-production`, `l1-data-fee` or `fees.model`, a `postage.confirmation-depth` outside 1 to 64 (today's `validatePostageConfirmationDepth`, `node.go:527`, which runs before the revealer), a malformed address in `contracts.*` (today checked at `node.go:798-799`), a `fees.lottery.history.recent-blocks` above `fees.lottery.history.blocks`, a `fees.gas.max` below `fees.lottery.min-gas-limit`, and a `storage-incentives.phase-check-blocks` above its bound (section 5.5). The loader does not return them as errors. It passes them into `NewBee` as a pending refusal, with today's default in place of each refused value, and `NewBee` raises the pending refusal right after `startRevealer`.

While a refusal is pending, the early reveal does not depend on the configuration that failed. When a commit key is stored, it is built from the persisted chain ID, redistribution contract address and round length (section 5.3), the values the commit was made with, and the v0.9.4 ABI; `InitChain` accepts an endpoint whose chain ID equals the persisted one (below). When no commit key is stored, nothing is owed, and the node is built from the preset its network ID selects, with the flags applied, which is today's configuration. So the sentence above holds for every new start refusal in this spec. The endpoints are not persisted: endpoint URLs often carry API keys, and the state store holds no secrets today, so copying them there would widen where a key can leak (state dumps, backups). When the file that fails to load is the only place the endpoints are set, the node has no endpoint and the early reveal cannot be sent; the operator can still pass `--blockchain-rpc-endpoint` as a flag, which applies while the refusal is pending. This is a remaining stake risk (section 16, change 21). The other case it cannot cover is an endpoint whose chain ID differs from the persisted one: the reveal cannot be sent to the chain it is owed on, and the stake of that round is at risk until the operator points the node at that chain again before the claim phase. The error names the persisted chain ID, the owed round and the last block for the reveal. A commit key stored by a build before this spec has no persisted chain ID or address; it was made with today's configuration, so the network-ID preset is the right one for it.

**Check 1 with a profile.** Check 1 runs in `InitChain` (`node.go:746`), before `startRevealer`. `InitChain` reads the endpoint's chain ID and compares it with the profile's `chain-id`, the persisted chain ID (section 5.3) and the chain ID of the preset the network ID selects.
- It equals the profile's `chain-id`: the node is built from the profile.
- It differs from the profile's `chain-id` but equals the persisted chain ID or the network-ID preset's: check 1 becomes a pending refusal, and the early reveal is built as for a load error above; `NewBee` raises the refusal after `startRevealer`.
- It equals none of them: the node is refused at once in `InitChain`, as on `origin/main` when the endpoint serves another chain. No reveal can be owed on that chain.
On network IDs without a fixed chain ID, the network-ID preset accepts the endpoint's chain ID (`start.go:595-596`), as today.

**The reveal wait after a refusal.** `shutdownAfterBuildError` waits up to `WaitBudget`, which is the blocks left until the claim phase times the configured block time (`revealer.go:285-292`; `node.go:2019-2023`). A refused block time that is too short would end the wait early. For a refused start, the wait therefore uses the largest of the configured block time, the block time check 12 measured (when it ran), and the network's default block time (5 s on network ID 1, 12 s on network ID 10, `start.go:586-593`; the flag default, 5 s, on any other network ID). The wait still ends as soon as the reveal is mined or the claim phase starts, so a longer budget never holds the node longer than the reveal needs. The early reveal uses the persisted round length (section 5.3), the length the commit was made with, so it is not affected by a refusal that says the configured length is wrong (checks 4 and 6). The stake risk that remains is stated in section 16, change 2.

**Which checks run in each node mode.** A light node, and a full node with storage incentives disabled, never play, so a check that only protects the game does not run on them and cannot refuse them. The storage incentives run only on a full node that is not a boot node and has them enabled (`node.go:794`). An ultra-light node has no chain endpoint and runs none of the checks.

**Table: checks by node mode**

| # | Light node, or full node with storage incentives disabled | Full node with storage incentives |
|---|---|---|
| 1 | yes (exists) | yes (exists) |
| 2 | `PostageStamp` and `Staking` only, which these nodes use for stamps and stake | all four addresses |
| 3 | `PostageStamp.bzzToken()` and `Staking.bzzToken()` only | all seven reads |
| 4, 5, 6 | no | yes |
| 7 | no | yes, when staked |
| 8 | the postage listener's part only (section 7) | yes |
| 9 | yes: these nodes send postage and staking transactions | yes |
| 10 | no | yes |
| 11 | as today: the snapshot decision already depends on the node mode (`useEmbeddedSnapshot`, `node.go:2245`) | as today |
| 12 | yes: the block time sets the stamp TTL these nodes report | yes |

The block-count validation of section 5.1 runs only with storage incentives. The block-time range of section 4 applies to every node, because it is a parse rule.

Check 7 has no network-ID counterpart: the Staking contract has no network-ID getter, so the overlay is the only link between the node's network ID and the contract (#907).

**Sample budget warning** (proposal W3, runtime, warning only). The sampling budget here is the sampling window of section "Problem", from the claim start to the next reveal start, `L - L / 2 + L / 4` blocks (114 at 152), less 2 blocks for getting the commit mined and the last commit block: 112 blocks at 152, times the block time in use. This is why the table below shows 224 s at 2 s blocks where section "Problem" shows the whole window, 228 s. When the last measured sample (`lastSampleDurationSeconds`) took more than `storage-incentives.sample-budget-warning` of it, default 80%, the node warns once per round. Related: #494, #495, #566.

**Table: sampling budget (112 blocks) for 152-block rounds, against the 80% threshold**

| Chain | Budget | 80% of the budget | Label |
|---|---|---|---|
| Gnosis today, 5.09 s | 570 s | 456 s | block time measured 2026-12-11; the rest calculated |
| Gnosis EEZ, 2 s | 224 s | 179 s | block time stated; the rest calculated |
| Ethereum, 12 s | 1,344 s | 1,075 s | block time stated; the rest calculated |

A test node covering eight neighbourhoods took 145 to 192 s for its slowest neighbourhood in October 2026 (proposal W3, working measurements, not published), which is above 80% of the EEZ budget.

### 13. What an operator can see (#916)

A new endpoint `GET /chain` (the existing `/chainstate` describes the postage chain state and keeps its meaning):

```json
{
  "chainId": 100,
  "networkId": 1,
  "profile": {"name": "gnosis", "source": "preset", "status": "accepted"},
  "blockTime": {"inUse": "5.09s", "measured": "5.09s", "configured": "5s", "source": "measured"},
  "round": {"length": 152, "phaseSplit": [38, 76], "source": "stated", "confirmedAtBlock": 41234560, "lastMismatch": null},
  "samplingWindowSeconds": 570,
  "lastSampleSeconds": 131.4,
  "contracts": {"abi": "v0.9.4", "postageStamp": "0x...", "redistribution": "0x...", "staking": "0x...", "storagePriceOracle": "0x..."},
  "postageSnapshot": "used",
  "checks": [{"name": "chain-id", "result": "pass", "at": "2026-12-11T10:00:00Z"}]
}
```

`profile.source` is `preset` when `chain-profile` names a preset, `file` when it names a file, and `network-id` when `chain-profile` is not set and the network ID selected the profile (section 2). `blockTime.source` is `explicit`, `measured` or `fallback`; `round.source` is `unconfirmed`, `stated` or `learned`, as section 5.3 defines them. `samplingWindowSeconds` and its metric are the sampling budget of section 12 (112 blocks at 152). The example values are illustrative.

Metrics: `bee_chain_block_time_in_use_seconds`; `bee_chain_block_time_source{source}` (1 for the active one); `bee_storageincentives_blocks_per_round{source}`, with the round source as a label; `bee_storageincentives_sampling_window_seconds`; and the counters named in sections 5, 7 and 12. No existing field or metric changes name or meaning. `openapi/Swarm.yaml` gets the endpoint.

### 14. Local test chain (#913)

The test plans of #902 to #907 and #912 need a chain with a chosen block time and round length that does not exist anywhere else. The harness is test tooling in this repository: `scripts/localchain/`, documented in `docs/agent-playbooks/local-test-chain.md`.

1. **Chain.** anvil with a chosen block time: 0.25 s, 1 s, 2 s, 5 s and 12 s. The harness checks that anvil accepts a sub-second interval and records the header timestamps it produces; if it cannot, geth in development mode is used for that case.
2. **Contracts.** Built from the storage-incentive sources at the version that matches `go-storage-incentives-abi` v0.9.4, which the `ethersphere/bee-localchain:0.9.4` image carries at `/app/src`. The round length is the only value changed. For a length above 255, `PriceOracle`'s constant also changes type from `uint8` to `uint16` (section "Contract facts"). The harness records the source version and its diff in the run output. Lengths: 152, 76 (fits `uint8`, short phases of 19 blocks), and 380 (the length that keeps 12.7-minute rounds at 2 s blocks, calculated in #903).
3. **Block 0.** The chain starts at block 0, so rounds 0 to 3 are exercised. Nodes stake at the start. The contract accepts their first commit in round 2 (`MustStake2Rounds`), but a wasp node's first commit is in round 3, because the contract's play check for round 2, which the node calls in round 1, reverts (section 7).
4. **Faults on demand.** A reorganisation of chosen depth (anvil snapshot and revert); a step back in block numbers (restart from a state saved at an earlier block); an endpoint that lags (a second anvil following the first with a delay, or a proxy that withholds new heads); an endpoint that does not answer `eth_call`.
5. **Nodes.** Throwaway keys generated at run time; funds and stakes N nodes (default 2); writes one wasp configuration per node, and a file profile once #902 is merged. The file profile for 76-block rounds sets `storage-incentives.reveal-guard.cancel-at-remaining-blocks: 10`, since the default 20 does not fit a 19-block reveal phase (section 5.1). Network ID 4242, so the nodes never peer with Swarm mainnet or testnet. No addresses, host names or keys are committed (rule 10).
6. **Collection.** Per node and round: the block at which each phase change was noticed, the round length learned and its source, whether the node played, check outcomes, the stamp TTL in the API, the sample duration and budget warning.

Its default run (1 s blocks, 152-block rounds, v0.9.4 contracts) matches today's private chain on `bench-1`, so its results stay comparable with the merged specs that used that chain.

**Where it runs.** On a bench host, following `docs/agent-playbooks/test-bench.md`: check free memory and CPU first, and do not run it while a measurement is running on another bench on the same host. One anvil and two nodes are light; five block times by three round lengths by three runs is 45 runs, of which the 12 s ones take 30 minutes per 152-block round.

**Its own acceptance**, before any test relies on it:
- At 1 s and 152, a build without #855 reproduces the one-block-early `isWinner` revert (`docs/experiments/claim-iswinner-retry/spec.md:19-30`).
- From block 0, each node's first commit is expected in round 3, and no commit in rounds 0 to 2 (section 7). The run records the round of each node's first commit, for `main` and for a build with #912.
- At 2 s and 152, `main` plays three rounds in a row with commit, reveal and claim.
- At 2 s and 76, `main` (compiled-in 152) is shown committing in the wrong phase or being refused, which is the baseline #903 is measured against.

### 15. Room left for a contract cutover (#914)

#914 gets its own spec. This spec keeps three things open for it:
- The profile's `contracts` block is one contract set. A later key `cutover: {block, contracts}` can name a second set without changing the first.
- The round tracker of section 5 keeps its state per contract set, so a second set with another length can be tracked without restarting.
- The postage listener's start block and contract are read from the profile, not from separate constants.

Nothing in this spec switches contract sets while the node runs.

### 16. Every behaviour change

A node with no profile on Gnosis, configured correctly, sees no change in what it sends, when it sends it, or what it pays. The changes below affect other configurations, or add log lines and metrics. This section lists only changes to a node that keeps its current network; the values an operator gets by choosing a preset (`gnosis-eez`, `ethereum`, `sepolia`) are documented in sections 8.4 and 9.4.

**Table: behaviour changes**

| # | Change | Who is affected | Default that keeps today | Why it is acceptable |
|---|---|---|---|---|
| 1 | Refuse to start when an explicit `block-time` is more than 2 times off the chain's mean (check 12) | a node that chooses the `gnosis-eez` or `ethereum` preset, or sets the factor, with a wrong explicit value, such as `block-time: 5` after the EEZ switch | `gnosis` and `sepolia` set `block-time.refuse-factor: 0`, today's behaviour; no profile means no change | a node with a block time 2.5 times wrong reports stamp TTLs 2.5 times wrong and checks phases 2.5 times too rarely. **Stake risk: none**, except when the endpoint serves another chain than the persisted one: the refusal runs after `startRevealer`, and the early reveal uses the persisted chain ID, address and length (section 12, "Refusals found while loading the profile"). |
| 2 | Refuse to start or stop playing when the contract's round structure disagrees (checks 4 to 6) | a node on a deployment with another round length | none needed: on Gnosis the contract agrees | playing with wrong phases sends transactions the contract reverts, and can miss a reveal. **Stake risk while running: none**, because not playing still attempts an owed reveal (section 1), and only a confirmed disagreement stops play for the run. **Stake risk at start: limited**: the refusal runs after `startRevealer`, so an owed reveal is waited for, and the early reveal uses the persisted length, the length the commit was made with (section 5.3). The risk that remains is a persisted length that was itself wrong, for example after a redeployment during the round; then the commit was already made with that length. The error names the owed round and the last block by which the reveal must be mined |
| 3 | Phase-split reads before reveal and claim (check 5) | none on Gnosis | none needed | today only `currentRound()` before a commit is read. **Stake risk: none**, because a disagreement before the reveal still lets the owed reveal be attempted (section 1); only the claim is skipped, which costs at most one round's reward |
| 4 | Claim phase start computed as `L / 2` by one shared function, in the agent's phase check, the revealer (`revealer.go:215, 219`) and the reveal guard (`revealguard.go:72`) | a deployment with a length not divisible by 4 | identical for 152 | matches the contract; the agent and the revealer can no longer disagree about the claim start. **Stake risk: lower than today**: for `L` not divisible by 4, the revealer gets one more block to reveal, because today it stops at `2 × (L / 4)` (`revealer.go:219`) while the contract's reveal phase runs to `L / 2 - 1`; for 152 nothing changes |
| 5 | Refuse to start on a missing contract, a selector mismatch, contracts that do not reference each other, or a header without a base fee (checks 2, 3, 9) | a misconfigured node | none needed: the built-in addresses pass | such a node fails later today, at its first transaction. **Stake risk: none**, except when the endpoint serves another chain than the persisted one: the refusal runs after `startRevealer`, and the early reveal uses the persisted chain ID, address and length (section 12, "Refusals found while loading the profile"). |
| 6 | Not playing on an overlay that differs from the staked one (check 7) | none after the start-up overlay update | none needed | the contract would revert its commit. **Stake risk: none**: not playing never skips an owed reveal (section 1) |
| 7 | Not playing in rounds 0 and 1; not playing after a step back of more than 64 blocks; not playing when `minBatchBalance` would wrap (section 7). Round 2 on a new chain is also not played, but that is not a change: the contract's play check for it reverts in round 1, on `origin/main` as well | new chains, renumbered chains, and a node whose endpoint lags more than 64 blocks, which can happen on Gnosis | none needed for rounds 0 and 1 and the cut-off, which are not reachable on Gnosis; a step back stops play only until real heads are back at the record | today the arithmetic wraps, and an endpoint far behind gives the node a stale head. **Stake risk: none**: in rounds 0 and 1 no commit exists, and after a step back or a wrapping cut-off an owed reveal is still attempted (section 1) |
| 8 | Snapshot only on chain ID 100 (check 11) | a node on another chain with network ID 1 | none needed: refused today by the network-ID mapping | prevents loading another chain's batches. **Stake risk: none**: the snapshot holds postage batches, not round data |
| 9 | Phase check every block in `gnosis-eez` and `ethereum` | nodes that choose those presets | `gnosis` stays 5 | 10 s and 60 s of delay otherwise. **Stake risk: lower**: the reveal phase is noticed sooner, and the interval stays within the bound of section 5.5 |
| 10 | `transactions.monitor-poll: measured` in `gnosis-eez` and `ethereum` | nodes that choose those presets | `gnosis` stays `configured` | receipts noticed at the chain's speed. **Stake risk: none**: polling more often only notices a receipt sooner; the reveal loop's own steps are bounded in blocks (section 5.1) |
| 11 | New log lines (fallback block time, clock difference, ABI set on an unknown chain, flag overrides, checks passed), the native token named from the profile in the start-up RPC message (section 8.7) and new metrics and API fields | all nodes | n/a | information only. **Stake risk: none**: nothing sent changes |
| 12 | Refuse to start on a `block-time` below 100 ms or above 30 s; `0` still means not set (section 4) | a node configured with more than 30 s, which today is accepted | none needed: the defaults are 5 s and 12 s | no EVM chain in scope is outside that range, so such a value is a mistake. The range is checked in `NewBee`, not while parsing the flag. **Stake risk: none**, except when the endpoint serves another chain than the persisted one: the refused value is replaced by the network's default block time before `InitChain` and the early reveal, so the block estimate is not driven by it, and the refusal runs after `startRevealer` (section 12, "Where the start checks run"). |
| 13 | `--resync` also clears the record of the highest head seen (section 7) | a node restarted with `--resync` | none needed: the record is new | the record is read only by the step-back check, and without clearing it a renumbered chain would stop play for good. **Stake risk: none**, because `--resync` does not touch the stored round data, so a reveal owed across the restart keeps its commit key |
| 14 | Refuse to start, or do not play, when a block count inside a phase does not fit `L / 4` (section 5.1) | a deployment with short rounds, such as 76 blocks with the default `cancel-at-remaining-blocks` of 20 | none needed: 152 fits every default | a count longer than its phase makes the reveal guard or the reveal loop act on blocks that are not in the phase. **Stake risk while running: none**, because not playing still attempts an owed reveal (section 1). **Stake risk at start: none**, except when the endpoint serves another chain than the persisted one: the refusal runs after `startRevealer`, and the early reveal uses the persisted chain ID, address and length (section 12, "Refusals found while loading the profile") |
| 15 | More RPC calls from the round tracker and the checks | every node, including a node with no profile on Gnosis | none needed: the reads change nothing the node sends | per round, typically: 3 real-head fetches (one for the pin, one before reveal, one before claim) and 9 `eth_call` reads (5 for the pin with the stated 152, section 5.2, and 4 phase-split reads); a repeated step or a read retried on another endpoint adds to these, so they are not strict bounds. At Gnosis's 5.09 s blocks that is about 112 rounds a day, so typically about 340 header fetches and 1,000 `eth_call` reads a day per node (calculated). At start: one `eth_getCode` per contract address (check 2), 7 `eth_call` reads (check 3), one header and one `eth_call` (checks 4 and 6), one `eth_call` (check 7) and one header (check 9); check 12 adds 2 headers only when its factor is not 0. Each node pays these on its own RPC provider; no other node is affected. **Stake risk: none**: a read that fails keeps today's behaviour (section 5.4) |
| 16 | Block-time measurement over a longer span when two header timestamps differ by less than 2 s (section 4) | nodes on chains with blocks shorter than 2 s | none needed: it cannot occur on Gnosis, where every measurement spans `block-sync-interval` 10 × 5 s | today a 1 s difference across several sub-second blocks gives a block time that is too large (a 0 s difference already falls back to the configured value, `wrapped.go:161-163`). The measured block time feeds the phase timing and `WaitBudget`. **Stake risk: lower than today**: a block time that is too large makes the estimated block number fall behind, so the reveal phase could be noticed late; it cannot occur on Gnosis |
| 17 | The node persists the round length it plays with, the block that confirmed it, the chain ID and the redistribution contract address, and the early reveal after a restart uses them (sections 5.3 and 12) | every node that runs the storage incentives | none needed: on Gnosis the persisted length is 152, the length the early reveal uses today | without it, a node on `auto` that restarts while a reveal is owed has no length to reveal with. **Stake risk: lower than without it**, because the early reveal always has the length, chain and address the commit was made with, even when the profile fails to load, or 152 and today's configuration for a commit made by an older build. The risk that remains is an endpoint on another chain than the persisted one |
| 18 | The purge of old round data never deletes a round that still owes a reveal until a confirmed head is past that round's claim start (section 7) | a node that sees a forward jump of more than 10 rounds | none needed: it cannot be seen on Gnosis, where the purge removes only rounds whose reveal is long done | without it, one endpoint that reports a wrong head far ahead could delete an owed reveal's commit key. **Stake risk: lower than without it** |
| 19 | During an unresolved step back, the revealer finds an owed reveal from the stored rounds with a commit key and no mined reveal, with the deadline from the persisted length, not from the stepped-back head; and the highest-head record is raised only from a confirmed head (section 7) | a node whose endpoint steps back by more than 64 blocks while a reveal is owed, which a lagging endpoint can cause on Gnosis | none needed: without a step back the revealer reads the head as today | today the revealer derives the round from the head it reads, so a stale head can make it miss the owed round. **Stake risk: lower than without it**: the owed round no longer depends on any head, and one endpoint that reports a head far ahead cannot raise the record and turn every correct head into a step back. The risk that remains is a far-ahead head that is confirmed, by two endpoints or two checks, and then proves wrong; `--resync` clears the record (section 7) |
| 20 | The two existing start refusals that run before the revealer, a `postage-confirmation-depth` outside 1 to 64 (`validatePostageConfirmationDepth`, `node.go:527`) and a malformed redistribution address (`node.go:798-799`), become pending refusals raised after `startRevealer` (section 12) | a node with one of those mistakes | none needed: a correct configuration is not refused either way | today such a node exits before the early reveal starts. **Stake risk: lower than today**, because an owed reveal is now sent before the node exits |
| 21 | Endpoints are not persisted, so a pending refusal from a file profile that was the only place the endpoints were set leaves the early reveal without an endpoint (section 12) | a node whose endpoints are set only in a file profile that fails to load while a reveal is owed | set `blockchain-rpc-endpoint` as a flag, which still applies | storing endpoint URLs, which often carry API keys, in the state store would widen where a key can leak. **Stake risk: present** in that case, until the operator fixes the file or passes the flag before the claim phase |
| 22 | The early reveal and the stop wait read one real head before giving up because the claim phase has started (section 12) | a node with an accepted sub-second `block-time` on `gnosis` or `sepolia`, where `refuse-factor` is 0 | none needed: with today's whole-second values the estimate runs ahead at most about 5 blocks after start | an accepted value from 100 ms to 1 s can make the block estimate run ahead for up to one `block-sync-interval` after start, so the early reveal could give up on a reveal it still has time for. **Stake risk: lower than without it**; the remaining risk is an endpoint whose real head is itself wrong |

## Implementation order

From the order in the #900 comments, with the dependency of each step on this spec:

1. **#913**, the local test chain (section 14). Nothing below can be tested before the EEZ switch without it.
2. **#902**, the profile package, the presets and `block-time` as a duration (sections 2 to 4). Its pull request also builds the persisted chain state (round length, its confirmation block, chain ID and redistribution address, section 5.3) and the pending-refusal mechanism (section 12).
3. **#903**, round and phase timing (section 5) with `redistribution-blocks-per-round` and `storage-incentives-phase-check-blocks` as flags; they move into the profile once #902 is merged. It is built in parallel with #902 and merged with or after it, because it writes the learned length into #902's persisted state.
4. **#912**, round 0 and a break in block numbers (section 7). It can be built before #903 and #907. Its pull request implements the highest-head record, the step-back detection and what the node does on it (section 7). #907's pull request then reports that detection as check 8 through the shared check counter, and adds nothing else to it.
5. **#904** and **#905**, after #902, in either order.
6. **#907**, the checks (section 12), after #902, #903 and #912 (check 8 reports #912's detection). The checks owned by #904 and #906 follow those issues.
7. **#906**, after #903 (check 6 needs the round length) and #905 (the L1 data fee is added to the funds check).
8. **#910**, at any point after #902: it adds the `fees.funds-check` block with `gas-from-receipts` to the partial `fees` block; #905 adds `transactions` and `gas-each` to it later.
9. **#909**, after #902, whose pending-refusal mechanism its range refusal uses.
10. **#916**: the block-time and sample fields at any point; the `profile` and `round.source` fields after #902 and #903.

Each step is its own branch and pull request, with its tests and the `DIFFERENCES.md` rows for what it changes (rule 13).

## Tests

Written before the change where a test can fail on `main`; each states what a mutation must break.

**Profile (#902):**
- Each preset loads; `gnosis` and `sepolia` equal, field by field, the values `origin/main` derives from `chaincfg.Mainnet` and `chaincfg.Testnet` and today's constants. Mutation: change one preset value; the test fails.
- Precedence: preset, file, flag, with the info line on override. A file with an unknown key refuses. A file with `base`.
- `block-time` parsing: `5`, `"5"`, `5s`, `250ms` accepted; `0` accepted and treated as not set, as today; `30s` accepted; `50ms`, `31s` and `2m` refused.
- An unchanged-behaviour test: with no profile, network IDs 1, 10 and 5, and network ID 4242 against an endpoint with chain ID 11155111 and against one with an unknown chain ID, produce the same resolved chain configuration as `origin/main`, including a 5 s fallback block time for network ID 4242.

**Round timing (#903):** a fake backend that answers `currentRound()` and the phase functions per block for a given length and origin.
- Pinning finds `B` within the window with at most 6 reads; fails cleanly when `B` is outside the window.
- Stated 152 against a contract with 152, 76 and 380; with origin 0 and with an offset; Redistribution and PriceOracle disagreeing.
- Start-up refusal against running no-play, per section 5.4.
- A failed read keeps play on the stated length. Mutation: make a failed read stop play; the test fails.
- `auto` plays only after two agreeing pins.
- Persisted length: on `auto`, the node learns a length, commits, and restarts in the reveal phase; the early reveal is sent with the persisted length before any new pin. With a commit key and no persisted length (state written by `origin/main`), the early reveal uses 152. Mutation: make the early reveal use the configured length; the `auto` test fails.
- Deferred refusals: a file profile with an unknown key, started while a reveal is owed, sends the reveal before the node exits, and the exit reports the unknown key. The same for a `block-time` of 50 ms on Gnosis: the backend and the early reveal run with 5 s, the reveal is sent, and the exit reports the block time. An accepted `block-time` of 100 ms on Gnosis with the reveal owed: the early reveal reads a real head before giving up and sends the reveal. Mutation: let the early reveal give up on the estimate alone; the test fails.
- Persisted chain and address: a node runs with a file profile for a chain other than its network ID's, commits, and restarts while the reveal is owed, with an unknown key added to the file. The early reveal is sent to the persisted redistribution address on the persisted chain, and then the refusal is raised. With an endpoint on another chain than the persisted one, the error names the persisted chain ID and the owed round.
- An owed reveal survives not playing, one test per path: the commit is mined, then (a) a phase-split read before the reveal disagrees, (b) a pin disagrees while running, (c) a real head steps back 65 blocks across a round boundary, so the owed round is above the stepped-back head's round; the revealer finds the owed round from the stored round with a commit key and no mined reveal, and its deadline from the persisted length, not from the stepped-back head. A fourth case: one endpoint reports a head 100 blocks ahead once; the record does not move, later correct heads are not a step back, and the reveal is sent. In each, the reveal is still sent, and no claim and no later commit is sent. Mutation: make not playing skip the reveal; each test fails.
- Confirmation: one disagreement from one endpoint stops only that round; the same disagreement at the next check, or the same answer from a second endpoint, stops play for the run; a second endpoint that agrees with the stated length keeps play going.
- Claim start at `L / 2` for `L = 150`, in the agent's phase check, in `revealer.claimStart` and in the reveal guard's cut-off. Fails on `main`. Mutation: make any one of the three compute `2 × (L / 4)`; the test fails.
- Block counts inside a phase: a stated `L` of 76 with `cancel-at-remaining-blocks` 20 refuses the start, with 10 it starts; a learned `L` that a count does not fit stops play.
- Phase-check interval 5 and 1.

**Round 0 and block order (#912):** `getPreviousRoundTime` in rounds 0, 1, 2; `minBatchBalance` with the postage block behind, at and ahead of the next round start (fails on `main` for "ahead"); a head that steps back 65 blocks stops play and a step of 64 does not; a forward jump of 11 rounds from one endpoint does not let the purge delete an owed round's commit key, and a confirmed head past that round's claim start does; the listener logs once; `--resync` clears the highest-head record and leaves every round's commit key, commit transactions and reveal transactions unchanged. Mutation: make `--resync` clear the round data; the test fails.

**Checks (#907):** one test per check with a wrong value, asserting the exact outcome of the table, and one with a failed read asserting today's outcome. The selector scan against the real v0.9.4 deployed bytecode (from the local chain) and against a contract without one selector.

**Fees (#905):** for every parameter, the default equals the constant it replaces, in every place that constant is used (every place in the table "where each key with several uses is read" in section 9.2, and for `replacement-bump`: lottery replacements, cancellations and watchdog replacements). Mutation: make any one of those places keep the compiled constant; with a non-default value, the test fails. `baseFeeAfterFullBlocks` at 12.5% equals today's integer result for n = 1 to 12 and base fees from 1 wei to 10^12 wei. The replay in "Measurement".

**Gas (#909, #910):** debug gas limit reaches the four contracts only in debug mode; a value below `fees.lottery.min-gas-limit` (for example 21,000) or above `fees.gas.max` refuses the start; funds check with `gas-from-receipts: false` equals today's for any recorded gas, with `true` follows the formula, a reverted receipt ignored, survives a restart.

**Rollup (#906):** each `randomness` value; `parent-chain` refused; `on-demand` fetches a header per read; the `op-stack` L1 fee added to the funds check against a fake `GasPriceOracle`.

**API (#916):** each field per source; the fallback log line once on fallback and once on recovery.

## Protocol impact

**No wire change.** No message format, protocol ID, handshake field or overlay derivation changes. The network ID stays a flag and stays in the overlay derivation; no profile key sets it.

**Fingerprinted lines.** `.github/protocol-freeze.lock` fingerprints six lines of `pkg/config/chain.go` (the chain IDs, network IDs and chequebook hashes of `chaincfg.Mainnet` and `chaincfg.Testnet`). This spec does not edit that file. The `gnosis` and `sepolia` presets in `pkg/chainprofile` read their values from `chaincfg.Mainnet` and `chaincfg.Testnet` at run time, so the fingerprinted values remain the single source. `GetByChainID` keeps returning the same values. A pull request that has to edit a fingerprinted line follows the protocol-change process (rule 6) instead.

**Chequebook bytecode hashes.** The accepted chequebook bytecode hashes decide which peer chequebooks the node accepts (`AcceptedBytecodeHashes`, `node.go:1053`), and they are among the fingerprinted lines. `contracts.chequebook-bytecode-hashes` is therefore **preset-only on chain IDs 100 and 11155111**: on those chains the node always uses the `chaincfg.Mainnet` or `chaincfg.Testnet` value, and a file profile that sets the key there refuses the start. Only a profile for another chain ID can set it. So no profile can change which chequebooks a node on Gnosis or Sepolia accepts, and the fingerprinted values stay the only source there.

**What a profile can do to the network.** A profile changes which chain the node reads postage state from. A node with network ID 1 and a profile for another chain would join the Swarm network that runs on Gnosis with a different set of valid batches, and would refuse valid stamps or accept invalid ones. That is a consensus question, not a wire one. Three measures limit it: the `ethereum` preset ships without contract addresses, so check 2 refuses it until an operator supplies them; the node logs a warning at start whenever the profile's chain ID differs from the chain network ID 1 (100) or 10 (11155111) uses today; and the operator runbook (#915) says that a chain move is a network decision, not a node decision. A coordinated move of the whole network is #914.

**Stock Bee peers.** Nothing a wasp node sends to a peer depends on the profile. A wasp node with the `gnosis` profile and a stock Bee node agree on every batch and every round, since both read the same contracts.

## Measurement

**Gnosis, unchanged behaviour (every pull request under #900 must pass it before it is merged).** On `mainnet-canary`, with no profile, the build of each pull request against the previous build, at least three rounds per build (rule 7), comparing: the block at which each phase change is noticed, commit, reveal and claim sent and mined, fees paid per transaction, the funds-check result. Expected: identical within the spread of the previous build. The test-bench playbook's "Measuring between two nodes" applies.

**Fee replay (#905).** The replay model of the lottery fee-pricing spec, run with `origin/main`'s pricing and with the profile build's `gnosis` preset on the same recorded fee histories (three days of Gnosis): every tip and fee cap of every first send, replacement and cancellation identical. A single difference is a failure. The same replay with three Ethereum histories from #908 chooses the `ethereum` fee values.

**Local test chain (#903, #907, #912).** For each block time (0.25 s, 1 s, 2 s, 5 s, 12 s) and round length (152, 76, 380), three runs: the learned length and its source; how late each phase change is noticed with interval 5 and 1; refusal to play on a mismatch; refusal to start on a wrong stated length; the failed-read path; rounds 0 and 1 not played; a step back stops play and `--resync` recovers. Each deliberately wrong profile of section 12 produces its stated outcome.

**Sepolia.** A node with the `sepolia` preset passes all checks and plays three rounds as before.

**Checks 2 and 3 on today's deployments.** Before any check 2 or check 3 refusal is merged, the selector scan runs against the deployed code of every address of section 12, and the seven reads of check 3 are compared with the v0.9.4 addresses, on Gnosis and on Sepolia; both must pass on both chains. A failure stops the pull request. The reviewer of this spec ran that scan on 2026-12-11, and the v0.9.4 deployments of the four contracts passed on both chains; the seven reads of check 3 also matched the v0.9.4 addresses on both chains when the reviewer read them on 2026-12-11.

**Chain values (#908, `measurement.md`).** Before a non-Gnosis preset becomes `accepted`, on its chain, three runs at different times: block time over 10,000 blocks with the share of missed slots; deepest reorg over 7 days and whether `safe` and `finalized` are served; `eth_feeHistory` at percentiles 10, 50 and 90 over a week, and the base-fee rise in full blocks; `eth_maxPriorityFeePerGas` per provider; the largest accepted `eth_getLogs` range and the refusal error; endpoint lag and state history for calls at an explicit block; the smallest accepted replacement bump. For the EEZ, the acceptance run on the test rollup described in the #908 comment.

**A negative result** would be: any difference on `mainnet-canary` or in the replay; a check that refuses a correctly configured node on Gnosis or Sepolia; a pin that cannot be done within 64 blocks on a provider operators use. Each is recorded in `results.md` and stops the pull request until understood.

## Rollout and rollback

**Rollout.** A node with no profile needs nothing. An operator who wants another preset sets `chain-profile: <name>`; for another chain, `chain-profile: /path/to/profile.yaml` with `base:` and the chain's values. Before the EEZ switch, the runbook (#915) says when to move to `gnosis-eez` and to remove an explicit `block-time`.

**Rollback.** Remove `chain-profile`: the node returns to the preset its network ID selects, which is today's behaviour. To turn off the block-time refusal in `gnosis-eez` or `ethereum`, set `block-time.refuse-factor: 0` in a file profile with that `base`. Running a previous wasp release is always possible: nothing in this spec changes the on-disk format, except two new state-store entries, the highest head seen and the persisted round length with its confirmation block, chain ID and redistribution contract address, which an older release ignores (it uses the compiled-in 152 and its configured contracts), and one new field in the redistribution status, the recorded gas. An older release reads the status without that field and drops it on its next save; after a later upgrade the funds check uses `gas-each` until the gas is recorded again, which is the same as before the first recording.

## Upstream portability

Bee would need:
- the `pkg/chainprofile` package and the `chain-profile` setting, with presets built from its `pkg/config/chain.go` as here;
- `CallAt` on the transaction service, a small addition;
- the round tracker of section 5, which replaces two constants in `pkg/storageincentives/agent.go`; it depends on no other wasp change;
- the checks, each independent;
- the fee parameters only where Bee has the same fee logic. Much of it is wasp-only (history tip, replacement within the phase, watchdog, late cancellation; see `docs/DIFFERENCES.md`), so Bee would adopt the parameters of the logic it shares.

The contract facts of this spec (round 0 and 1 cannot commit; `PriceOracle`'s `uint8` round length) are facts about the shared contracts, not about wasp, and hold for Bee as well. Whether Bee's round arithmetic has the same wrap in round 0 has not been checked against the upstream tree, so no `affects-upstream` label is proposed here (rule 11); #912 records what would justify it.

## Configuration

Rule 8: every new setting, its default (today's value), and what raising and lowering it costs, including what it costs other nodes.

**Table: new settings and their costs**

| Setting | Default | Raising it costs | Lowering it costs |
|---|---|---|---|
| `chain-profile` | none: by network ID | not a number; a wrong profile is refused by the checks | same |
| `name` | the preset's name | not a number: a label in logs and in `GET /chain` | same |
| `base` | none (file profiles only) | not a number: a wrong base gives every omitted key that preset's value; the chain-bound checks (1 to 3) refuse a base whose chain does not match | same |
| `chain-id` | 100 (`gnosis`) | not a number: any value other than the endpoint's `eth_chainId` refuses the start (check 1) | same |
| `contracts.chequebook-bytecode-hashes` | today's hash (`chain.go:97`); preset-only on chain IDs 100 and 11155111 | not a number. On another chain: a list that accepts a chequebook code it should not lets this node take cheques that may not pay out, so it serves on credit it cannot collect; a list that misses the deployed hash makes this node refuse its peers' chequebooks, which **costs other nodes**: those peers cannot settle with it by cheque | same |
| `tokens.swarm.symbol` | `xBZZ` | not a number: the name in the funding log line (`init.go:88`); a wrong name misleads operators and does not change what is sent | same |
| `tokens.swarm.decimals` | 16 | not a number: descriptive. No code on `origin/main` reads a decimals value, and this spec adds no reader, so a wrong value changes nothing the node does | same |
| `status` | `accepted` (`gnosis`) | not a number: `proposed` only adds a warning at load; marking an unmeasured file profile `accepted` hides that warning | same |
| `contracts.abi` | `v0.9.4` | not a number: an ABI set that does not match the deployed code is refused by check 2 | same |
| `contracts.bytecode-hashes` | empty | not a number. Set: the start is refused after any redeployment until the hashes are updated; no extra RPC call, as check 2 already reads the code. Empty: only the selector test of check 2 runs | same |
| `contracts.storage-price-oracle` | unset | not a number: when set, it must equal `Redistribution.OracleContract()` (check 3), so a wrong value refuses the start | same |
| `tokens.native.symbol` | `xDAI` | not a number: the name given to the native token; a wrong name misleads operators and does not change what is sent | same |
| `tokens.native.funding-hint` | the `fund.ethswarm.org` link | not a number: text in the funding log line; a wrong link sends operators to a service that does not fund this chain | same |
| `block-time.fallback` | 5s | used only before the first measurement and after a failed one: phase changes and receipts noticed later | more polls in that time, so more RPC calls |
| `block-time.drift-warning` | 20% | a wrong explicit block time noticed later | warnings from normal jitter (#556) |
| `block-time.refuse-factor` | 0 (`gnosis`); 2 (`gnosis-eez`, `ethereum`) | a wrong explicit block time is accepted, with only the warning | below about 1.25, normal jitter could refuse a start; 0 turns the check off |
| `storage-incentives.blocks-per-round` | 152 stated (`gnosis`) | not a tuning value: any number other than the contract's refuses the start | same |
| `storage-incentives.phase-check-blocks` | 5 | a phase change noticed later; up to that many blocks of each phase and of the sampling window lost; above the bound of section 5.5 the reveal phase could be missed, the reveal skipped and the stake frozen, so such a value is refused | more checks; with `block-sync-interval` below it, more header fetches, which cost the RPC provider |
| `storage-incentives.reveal-guard.cancel-at-remaining-blocks` | 20 | the guard cancels a blocker earlier in the reveal phase, while it might still be mined or cancelled by the operator, and pays for a cancellation that was not needed; a value of `L / 4` or more is refused | less time for the cancellation and the reveal to be mined before the claim phase, so a missed reveal and a frozen stake are more likely; a value of 4 (`minCancelMarginBlocks`) or less is refused |
| `storage-incentives.sample-budget-warning` | 80% | the warning comes closer to a missed round | warnings for nodes that still finish in time |
| `postage.batch-usable-blocks` | 10 | a new batch usable later | a batch used before peers have seen it: **its first chunks are refused by other nodes**, which then receive chunks they reject |
| `postage.log-page-min` | 100 | fewer log queries after a refusal, but an endpoint with a small limit keeps refusing | more log queries during a catch-up, which cost the provider |
| `postage.snapshot` | `embedded` | not a number | `off` replays all postage events from the deploy block: many more log queries on the provider |
| `rpc.max-block-lag` | 8 | a lagging endpoint kept longer, so the node acts on an older head | healthy endpoints dropped on jitter; more failovers and more load on the remaining endpoints |
| `transactions.cancellation-depth` | 12 | a replaced transaction reported as cancelled later, so a waiting lottery send learns it later | a reorg deeper than the depth can bring back a transaction already reported as cancelled |
| `transactions.monitor-poll` | `configured` | not a number | not a number; `measured` polls more often on fast chains, more RPC calls |
| `transactions.debug-gas-limit` | 1,000,000 | each debug-mode send reserves more gas; a revert burns up to its limit | a send that needs more reverts with out-of-gas, hiding the revert debug mode exists to show; below 800,000 every lottery transaction would run out of gas, so such a value is refused |
| `fees.*` | today's constants | one row per key in the next table | same |
| `randomness`, `block-number`, `l1-data-fee` | today's | statements about the chain; a wrong statement refuses a usable chain or plays on a predictable seed; `op-stack` costs one `eth_call` per funds check | same |
| `block-production` | `regular` | `on-demand`: one header fetch per block-number read instead of an estimate between fetches, which costs the RPC provider; on a chain with regular blocks it adds calls and gains nothing | `regular` on an on-demand chain: the estimated block number runs ahead of the chain while no blocks are produced, so phases are noticed too early |

`fees.minimum-tip` and `fees.gas.fallback` are today's `minimum-gas-tip-cap` and `gas-limit-fallback` flags and are not new.

**Table: new fee settings and their costs**

| Setting | Type and unit | Class | Default | Raising it costs | Lowering it costs |
|---|---|---|---|---|---|
| `fees.model` | `eip1559` (only value) | chain-bound, checked (check 9) | `eip1559` | not a number: the only value | same |
| `fees.base-fee-max-change` | percentage per full block | chain-bound: the chain's EIP-1559 rule | 12.5% | earlier replacements, each paying the bump | a rising base fee is noticed later, and a pending lottery transaction can become unmineable before it is replaced |
| `fees.gas.buffer` | percentage of the estimate | node-chosen | 33% | a higher gas limit per send, so a larger balance must be held (the endpoint checks gas limit × fee cap); the fee paid does not change | a state change between estimate and inclusion can run a send out of gas; a lottery transaction that runs out of gas pays for the gas and can miss its phase |
| `fees.gas.max` | gas, at least `fees.lottery.min-gas-limit` | node-chosen | 10,000,000 | a wrong estimate can reserve more gas, so a larger balance must be held | a send that needs more gas is capped and runs out of gas; below `fees.lottery.min-gas-limit` a reveal could run out of gas and the stake be frozen, so such a value is refused |
| `fees.suggested-fee-cap-multiple` | integer multiple of the base fee | node-chosen | 2 | a larger balance must be held for every send, every cancellation and the funds check, which then needs a larger balance before the node plays | non-lottery sends and cancellations are mined later or replaced more often when fees rise; the funds check accepts a balance that may not cover a round; a lottery transaction is not affected while its 4 × floor applies |
| `fees.replacement-bump` | percentage | node-chosen, at least the chain's minimum | 12% | each lottery replacement, cancellation and watchdog replacement pays more | below the chain's minimum (often 10%) every replacement and cancellation is refused as underpriced |
| `fees.lottery.base-fee-multiple` | integer multiple of the base fee | node-chosen | 4 | a larger balance must be held; the fee paid does not change | a base-fee rise can leave a pending lottery transaction unmineable until it is replaced; more replacements |
| `fees.lottery.tip-boost` | percentage of the suggested tip | node-chosen | 50% | pays more per transaction where the suggestion is high (Ethereum); the funds check (step 11) uses the same boost, so it requires a larger balance | slower inclusion where the suggestion is the binding price; the funds check requires less |
| `fees.lottery.min-gas-limit` | gas | node-chosen | 800,000 | a larger balance must be held per lottery transaction | an estimate that is too low is no longer corrected; this is also the gas limit when an estimate fails, including the last-chance reveal (step 1), so a value that is too low can make that reveal run out of gas and freeze the stake |
| `fees.lottery.history.blocks` | blocks | node-chosen | 20 | the tip follows a rise later | the tip follows short sudden rises, so it pays more on average |
| `fees.lottery.history.percentile` | integer percentile, 0 to 100 | node-chosen | 10 | pays more per transaction | slower inclusion |
| `fees.lottery.history.margin` | percentage | node-chosen | 10% | pays more | slower inclusion at the margin |
| `fees.lottery.history.recent-blocks` | blocks, at most `fees.lottery.history.blocks` | node-chosen | 3 | a replacement follows a sudden rise later; above `history.blocks` the window would be longer than the history it is cut from (`historytip.go:199`), so such a value is refused | a replacement follows a one-block sudden rise |
| `fees.lottery.history.max-tip` | native amount (wei, with an optional unit) | node-chosen | 100 gwei | a sudden rise can cost more | in a sudden rise the tip stays below what blocks include, and the transaction waits |
| `fees.lottery.history.timeout` | duration | node-chosen | 5 s | a slow endpoint uses up more of a lottery phase | the history tip is skipped more often, so the suggested tip decides |
| `fees.lottery.replacement.after-blocks` | blocks, below `L / 4` | node-chosen | 6 | a stuck transaction waits longer; on a short phase it can miss the phase; a value of `L / 4` or more is refused | more replacements, each paying the bump |
| `fees.lottery.replacement.fee-headroom-blocks` | blocks (full blocks of base-fee rise) | node-chosen | 3 | earlier replacements, each paying the bump | later reaction to a rising base fee |
| `fees.cancellation.tip-boost` | percentage of the suggested tip | node-chosen | 0% | each cancellation pays more where the suggestion is the binding price | not possible: 0 is the lowest value |
| `fees.cancellation.late-lottery-base-fee-multiple` | integer multiple of the base fee | node-chosen | 4 | a larger balance must be held for the cancellation | a base-fee rise can leave the cancellation unmined, so the nonce stays blocked and holds back the next commit |
| `fees.other-sends.tip-boost` | percentage of the suggested tip | node-chosen | 25% | pays more per transaction where the suggestion is high | slower inclusion where the suggestion is the binding price |
| `fees.watchdog.overdue-blocks`, `fees.watchdog.check-blocks` | blocks | node-chosen | 12, 6 | a non-lottery transaction (which may block a nonce the lottery needs, #819) is sent again later | more sends to every endpoint, which cost the RPC providers |
| `fees.watchdog.max-fee-raise` | integer multiple of the original fee cap | node-chosen | 4 | a stuck non-lottery transaction can cost more | it can stay stuck and block later nonces |
| `fees.funds-check.transactions`, `fees.funds-check.gas-each` | transactions; gas | node-chosen | 15, 250,000 | the node does not play rounds with a balance that would have been enough | the node starts a round it cannot finish, and a missed reveal freezes its stake |
| `fees.funds-check.gas-from-receipts` | boolean | node-chosen | `false` | `true`: the node does not play rounds when its own transactions cost more than 250,000 gas each, with a balance today's check accepts | n/a |

The funds check (step 11) also depends on `fees.minimum-tip`, `fees.lottery.tip-boost` and the `fees.lottery.history.*` keys: a change that raises the lottery tip also raises the balance the funds check requires, so the node plays fewer rounds on a small balance.

Settings that cost other nodes: `postage.batch-usable-blocks` (chunks peers refuse), `contracts.chequebook-bytecode-hashes` on a chain other than Gnosis and Sepolia (peers that cannot settle by cheque), and every setting that adds RPC calls (`phase-check-blocks`, `block-production`, `postage.snapshot: off`, `log-page-min`, the watchdog's resends), which cost the RPC providers.

Which values are write-once: none. Every key is read at start and can be changed with a restart. Recorded gas and the highest head seen are state, not settings.

## Open questions outside wasp

- Do block numbers continue across the EEZ switch? Decides how urgent section 7 is (#912).
- Where does the EEZ's `prevrandao` come from? Decides `randomness` in `gnosis-eez`.
- Will the EEZ serve `safe` and `finalized`, and does it charge an L1 data fee?
- Will Swarm redeploy the contracts at the switch, for example to restore 12.7-minute rounds? If so, #914 becomes p1, and a round length above 255 needs `PriceOracle`'s constant type changed.

## Corrections to earlier documents

Carried with the findings, as rule 11 asks:
- The chain-readiness proposal (W1) and its issue list say the postage batch is measured "against the 500,000 fallback limit". On `origin/main` the fallback is 900,000 (`FallbackGasLimit`, `transaction.go:122`). Already corrected in #911.
- #903 and #913 name 380 as an example round length. It does not fit `PriceOracle`'s `uint8 ROUND_LENGTH`; such a deployment needs the type changed as well (section "Contract facts").
- #902's example profile lists `price-oracle` with the storage-incentive `PriceOracle` address. The existing `price-oracle-address` setting is the swap price oracle. This spec names the two `storage-price-oracle` and `swap-price-oracle`.
- #904 row 2 calls the unknown-chain ABI fallback wrong. For the four storage-incentive contracts the fallback ABIs are identical to the mainnet ones in v0.9.4 (section 8.2).
- #912 leaves open whether the node plays round 0. The contract makes a commit impossible in rounds 0 and 1 (section "Contract facts").

Generated with help of AI.
