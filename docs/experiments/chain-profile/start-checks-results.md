# Chain profile start checks: results (#907)

Results of the checks [#907](https://github.com/crtahlin/wasp/issues/907)
adds, from [the spec](spec.md), section 12. Two parts: the read-only run
against today's deployments on Gnosis Chain and Sepolia that the spec's
"Measurement" section requires before any check 2 or check 3 refusal is
merged, and the runs on the local test chain
([`local-test-chain.md`](../../agent-playbooks/local-test-chain.md)) with
each deliberately wrong profile.

Terms: a **refusal** is a start that ends with an error after the early
reveal has started; a **read that fails** is a read with no answer, which
refuses nothing.

## Today's deployments, read-only (2026-12-14)

Run with the node's own check code, `pkg/chaincheck`, through the test
behind the `realchain` build tag, against public RPC endpoints, at
17:24 UTC:

```
WASP_RPC_GNOSIS=<url> WASP_RPC_SEPOLIA=<url> \
  go test -tags realchain -count=1 -v -run TestRealChain ./pkg/chaincheck/
```

No transaction was sent: the test makes `eth_chainId`, `eth_getBlockByNumber`,
`eth_getCode` and `eth_call` requests only. The endpoint URLs are not
recorded.

**Table: start checks against the v0.9.4 deployments, as a node that runs
the storage incentives**

| Chain | Head | Base fee (wei) | Checks passed | Not read | Refusal |
|---|---|---|---|---|---|
| Gnosis (100) | 49788052 | 11 | contracts, contract-links, fee-model | none | none |
| Sepolia (11155111) | 12337321 | 1047292 | contracts, contract-links, fee-model | none | none |

Check 2 scanned each contract for the selector of every function the node
calls on it (9 on PostageStamp, 13 on Redistribution, 11 on Staking, 3 on
the storage PriceOracle; the list is `calledFunctions` in
`pkg/chaincheck/selectors.go`, and a source test keeps it equal to the
calls in the code). Check 3 made all seven reads and every answer named
the v0.9.4 address the node is configured with. Check 12 does not run
without an explicit `block-time`.

**Table: code read by check 2**

| Contract | Gnosis address | Bytes | keccak256 of the runtime code |
|---|---|---|---|
| PostageStamp | `0x45a1502382541Cd610CC9068e88727426b696293` | 14698 | `0xd9078a1ac32fa871bdb11be9d933a1b94e5081882565c5c6dd8a1b1cd3057145` |
| Redistribution | `0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d` | 19487 | `0xda2b4dc29b5af0434ee0042588d6e016047afefe2d74610772d2f20b156a9c34` |
| Staking | `0xda2a16EE889E7F04980A8d597b48c8D51B9518F4` | 6951 | `0x0cd7843d8a890eb80befe3548683d3f83ddaf7bf86d3cf9323ab2093eb9f39e3` |
| PriceOracle | `0x47EeF336e7fE5bED98499A4696bce8f28c1B0a8b` | 5207 | `0xaeedfd9092f3c69e2c7e3af64172d8fc5b8e6e63dd95e16cdac9091ed6f2043a` |

On Sepolia (`0xcdfdC375…`, `0x5b718E36…`, `0xEEF13Ef9…`, `0x95Dc1838…`) the
sizes are the same and the hashes of PostageStamp, Redistribution and
PriceOracle are the same; the Staking code differs
(`0xa9f8ff80c886ae36ea486d6eeff198c00226329fdea3648f108bba8c61d353a1`).
Why is not examined here (a hypothesis: a value set at deployment and
stored in the code). It does not matter to the selector scan, which
passed on both. It shows that a `contracts.bytecode-hashes` entry is per
chain.

**Negative controls, same run, both chains.** Each was expected to fail
and did:

1. A selector the Staking code does not carry (`0xdeadbeef`) is reported
   missing by the scan.
2. The Staking address given as the postage stamp address is refused by
   check 2, naming the seven PostageStamp functions Staking lacks
   (`createBatch`, `expireLimited`, `expiredBatchesExist`, `increaseDepth`,
   `lastPrice`, `minimumValidityBlocks`, `topUp`).
3. A token address that is not the contracts' (`0x…dEaD`) is refused by
   check 3, naming `PostageStamp.bzzToken()` and `Staking.bzzToken()`.

The same runtime code of the four Gnosis contracts is kept in
`pkg/chaincheck/testdata` for the unit tests.

## Local test chain (2026-12-14)

On this workstation, one run at a time on a frozen copy of
`scripts/localchain/`, with at least 4 GB of memory available (the
harness checks it), and `down` after each run. Chain ID 12345, network ID
4242, the v0.9.4 contracts at the harness's deterministic addresses, a
wasp build of this branch (`wasp-907`, commit `0fc7f5c1c`) and, for the
comparison with `main`, of `d1172baee` (`wasp-main`). The profile is a
file with `base: sepolia`, `chain-id` and the deployed addresses; each run
changes one value.

**Table: each deliberately wrong profile and its outcome**

| Run | Block time | Node | What is wrong | Outcome | As spec section 12 states |
|---|---|---|---|---|---|
| L1 | 1 s | 2 full, staked | nothing: the harness's address settings, no profile, then `n1` restarted at block 313 with the profile and `refuse-factor: 2` (`block-time: 1` explicit) | first start of both nodes: `chain checks passed` lists `chain-id, contracts, contract-links, round-length, block-number, overlay, fee-model`; after the restart `n1` lists `chain-id, contracts, contract-links, round-length, block-number, overlay, block-continuity, fee-model, block-time` (block-continuity now that its batch store exists). Round 3: both nodes committed (blocks 457 and 460) and revealed (495, 497), and `n1` claimed (535) | yes |
| L2 | 1 s | full | `chain-id: 99999` | refused: `chain profile: the blockchain rpc endpoint is on chain 12345, but the chain profile is for chain 99999` (the pending check 1 refusal) | yes |
| L3 | 1 s | full | `contracts.staking` an address without code | refused: `chain check contracts: there is no contract code at 0x…bEEF, the staking address of contracts.staking (staking-address)` | yes |
| L4 | 1 s | full | `tokens.swarm.address` the PriceOracle's address (code, but not the token) | refused: `chain check contract-links: PostageStamp.bzzToken() answered 0x6AAB…, but tokens.swarm.address (bzz-token-address) is 0x538E…`, and the same for `Staking.bzzToken()` | yes |
| L5 | 2 s | light | `block-time: 5`, `refuse-factor: 2`, head 119 | refused: `chain check block-time: block-time is set to 5s, but the chain's mean block time over blocks 20 to 120 is 2s, more than block-time.refuse-factor 2 times off` | yes |
| L5 | 2 s | light | control: `block-time: 3`, `refuse-factor: 2` | started; `chain checks passed` lists `chain-id, contracts, contract-links, fee-model, block-time` | yes |
| L5 | 2 s | light | control: `block-time: 5`, `refuse-factor: 0` | started; `chain checks passed` without `block-time` (the check did not run; the drift warning comes after 10 minutes and was not waited for) | yes |
| L6 | 1 s | light | an anvil chain with `--hardfork berlin`, whose headers have no base fee (confirmed with `cast block`), no contracts | refused: `chain check fee-model: the latest block header (block 9) carries no base fee`, together with check 2 for the two missing contracts | yes |
| L7 | 1 s | light | every `eth_call` refused by the endpoint (proxy `nocall-error`) | the start checks refused nothing (two `chain check could not be read` error lines); the node then stopped at the existing stake read, `get potential stake: ... eth_call refused`, which a node with such an endpoint does without these checks too | yes, today's behaviour kept |
| L7b | 1 s | light | `eth_call` not answered for the first 15 s (proxy `nocall-silent`, then `pass`) | started after the 30 s bound of the start checks; `chain checks passed` lists `chain-id, contracts, fee-model` with `not_read` `contract-links` | yes |
| L8 | 1 s | 2 full, staked | `n1`'s staked overlay changed at block 312 on the local chain (anvil impersonation of `n1`'s address, `manageStake` with nonce 1 and nothing added), `n1` restarted | at start, the Error line `the overlay staked in the staking contract is not this node's; not playing`, with both overlays; `chain checks passed` without `overlay`; in round 2's claim phase `skipping sample: the overlay staked for this node's address is not its own`; in round 3 `n2` committed (block 457) and `n1` did not. The stake change also restarts the contract's two-round stake age for `n1`, so the contract would not have let it commit in round 3 either; the log line shows that the overlay check is what stopped the sample | yes |
| L9 | 1 s | 2 full, staked | `n1` committed in round 3 (block 458), was killed with SIGKILL at block 459, and restarted at block 495, in round 3's reveal phase, with a profile whose staking address has no code | `revealing early after a restart`, then the check 2 refusal, then `stop waits for the storage-lottery reveal` and `stop: storage-lottery reveal mined, stopping`; `n1`'s reveal was mined in block 497, and the node exited | yes: the refusal comes after the early reveal, which is still sent |

**A light node with no staking or postage stamp address, on `main` and on
this branch.** On a chain without built-in addresses (here, 12345), with the
address settings left out:

| Address left out | `main` (`d1172baee`) | this branch |
|---|---|---|
| staking | refused: `get potential stake: staking contract: failed to get stake: abi: attempting to unmarshal an empty string while arguments are expected` | refused: `chain check contracts: there is no contract code at 0x0000000000000000000000000000000000000000, the staking address of contracts.staking (staking-address)` |
| postage stamp | refused: `no known postage stamp addresses for this network` | refused: `chain check contracts: there is no contract code at 0x0000…0000, the postage-stamp address of contracts.postage-stamp (postage-stamp-address)` |

Both are refused either way; what changes is the message, and that the
refusal comes earlier in the start. This is recorded in
`docs/DIFFERENCES.md`.

**These runs were made with `0fc7f5c1c`, in which the start checks ran
before NewBee's wait for a synced endpoint.** Review round 1 of the pull
request moved them after that wait (a syncing endpoint can have a head
below the EIP-1559 fork or the contracts' deployment). On the local test
chain the endpoint is always synced, so the move does not change which
start is refused or with what message (reasoned from the code, not run
again). The one run whose path the move changes is L9: the refusal now
comes after the API server has started, and still goes through the build
error's shutdown, which waits for the owed reveal. L9 was run again
after the move; the next paragraph reports it.

**L9 again, after the move (2026-12-14, `37e146d31`).** Same steps on a new
chain, default port, with a binary built from `37e146d31`; another agent's
local chain on another port ran at the same time. `n1` committed in round
3 (block 460), was killed with SIGKILL at block 461 and restarted at
block 495 with the profile whose staking address has no code. The log
shows `revealing early after a restart`, then `starting debug & api
server` (the start checks now run after it and after the sync wait), then
the check 2 refusal, `stop waits for the storage-lottery reveal` and
`stop: storage-lottery reveal mined, stopping`. `n1`'s reveal was mined in
block 497 and the node exited with the check 2 refusal. The outcome is the
same as before the move.
