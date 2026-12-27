# Upstream sync to Bee v2.8.5: notes and audit

Issues: [#1059](https://github.com/crtahlin/wasp/issues/1059) and
[#954](https://github.com/crtahlin/wasp/issues/954), under the epic
[#964](https://github.com/crtahlin/wasp/issues/964). This sync is exempt from
a spec (see `docs/agent-playbooks/upstream-sync.md`).

## What was done

Bee v2.8.5, the latest Bee release (2026-12-16), was merged into wasp `main`,
whose base was Bee v2.8.3, on branch `sync/upstream/v2.8.5`, with
`git merge --no-ff upstream/v2.8.5`, a real two-parent merge. It carries
Bee v2.8.4 (2026-12-14) and v2.8.5. The merge reported 75 conflicting paths
and 257 conflict hunks.

Method: before a conflict was resolved, each area where Bee changed code that
a wasp change also touches was decided as keep wasp, adopt Bee, or combine,
and recorded below with its reason. The standing rule is the one set in
[#952](https://github.com/crtahlin/wasp/issues/952) and the epic: wasp's
deliberate improvements stay unless keeping them breaks compatibility with
the network or the contracts, or Bee's version is better, shown by
measurement or by reasoning checked in the code. Every Bee security fix had
to end up in the merged tree. Each reason is labelled measured, checked in
code or inference. Files merged without a conflict were checked too where
they change behaviour: two of them had taken Bee's behaviour over
wasp's (`pkg/api/bzz.go`, `pkg/status/status.go`) and were corrected.

Nothing here was run on a bench node. The tests named are unit and package
tests.

## Decisions

**Table: transactions, configuration, storage incentives, puller, node and start command**

| Area | Files | Decision | Reason |
|---|---|---|---|
| Transaction service design | `pkg/transaction/transaction.go`, `resend.go`, `export_test.go`, `transaction_test.go`, `mock/transaction.go` | keep wasp | wasp's service (pending records, watchdog, same-nonce replacements linked by `Replaces`, byte-identical resend, broadcast to every endpoint, #802 receipt rule, #819, #934, #985) is a different design from Bee's resend chain (#5718). Merging the two inside one service would give two owners of a nonce. Bee's `resend.go` (same file and type names), `send_error.go`, `send_error_fuzz_test.go`, `resend_test.go` and `send_admission_test.go` are not taken; wasp's `resend.go` stays. Bee's `KnownTransaction`, `ResendTransaction(ctx, hash, bumpPercent)` and its rewritten `CancelTransaction` are not taken. Follow-up #955 (checked in code). |
| `SendAndWait` with out-of-gas retry (#5668, #5700) | `pkg/transaction/transaction.go`, `mock/transaction.go` | combine | Bee's `SendAndWait`, `ReceiptTimeoutError`, `NewReceiptTimeout`, `NewApprovalTimeout` are adopted, so Bee's postage, staking and chequebook callers merge unchanged. Inside, a send whose outcome is unknown follows wasp's #802 rule: `SendAndWait` waits through `WaitForSentReceipt` instead of returning the send error. The mock does the same. wasp's staking tests for an ambiguous approve (`TestDepositStakeAfterAmbiguousApprove`) failed until the mock followed the rule, and pass now (checked in code, tests). |
| `TransactionReceipt` on the service | `pkg/transaction/transaction.go`, `mock/transaction.go` | combine | Bee's cashout reads the receipt through the service. wasp's version looks up the hash and then a mined replacement of the same operation at its nonce (`receiptAtNonce` plus `receiptOutcome`), the equivalent of Bee's walk along its resend chain (checked in code). |
| Fee priority (#5695) | `pkg/transaction/transaction.go`, `fee_priority.go`, `backend.go`, `failover/failover.go`, `backendsimulation/chain.go`, `wrapped/*` | combine | `TxRequest.FeePriority`, `StoredTransaction.FeePriority`, `SuggestFeeHistory` and the fee-history block count are adopted for API transactions (Fee-Priority header, `transaction-fee-priority-min` and `-max`, `fee-history-block-count`). A fee priority takes precedence over wasp's history tip in `prepareTransaction`, and a transaction priced with it is stored with tip boost 0, as in Bee. The failover backend forwards `SuggestFeeHistory` to the active endpoint. wasp's and Bee's `FeeHistory` on the wrapped backend, the mocks and the metrics were duplicates and are kept once, with the shared metric name `bee_eth_backend_calls_fee_history` (checked in code). |
| Lottery pricing and `redistribution-game-fee-priority` | `pkg/storageincentives/agent.go`, `redistribution/redistribution.go`, `cmd/bee/cmd/cmd.go`, `start.go` | keep wasp | wasp prices commit, reveal and claim from fee history in its own way (#796, #846, #793). Bee's setting would replace that pricing for the lottery, so it is not registered, the agent sets no fee priority and the three `FeePriority: sctx.GetFeePriority(ctx)` lines Bee added to the lottery requests are removed. Bee's `TestRedistributionFeePriority` and `TestHasEnoughFundsFeePriority` are not taken (checked in code). |
| Contract versions (#5713, #5742, #5752) | `pkg/config/chain.go`, `chain_test.go`, `pkg/node/contractversions.go` and test, `pkg/storageincentives/redistribution/versioned.go` and test | keep wasp | wasp's lists (#946, #947, #1025, #1026) have the same addresses, ABIs and switch rounds as Bee v2.8.5 (mainnet round 329983, testnet 81023), and add round-schedule epochs, per-round reveal routing and staking versions. Bee's maps rounds to blocks with a fixed 152 blocks per round, which wasp's chain profiles do not assume. Bee's tests in `chain_test.go` pass against wasp's lists; Bee's `TestValidateContractVersions` there is renamed `TestValidateContractVersionsUpstreamCases` next to wasp's own test of that name. Bee's new `pkg/contractversion` package merges as it is and is not used (checked in code, tests). |
| Staking contract and versions | `pkg/storageincentives/staking/contract.go`, `staking/versioned.go` | combine | `contract.go` takes Bee's `SendAndWait` with the 120 s receipt wait and approval timeout (see above for the #802 rule). Bee's `staking/versioned.go` and its test are not taken: wasp's `staking.Versions` (#1025) chooses the staking contract by round, Bee's by block height, and Bee's type does not implement wasp's `Contract` interface (checked in code). |
| Lottery agent | `pkg/storageincentives/agent.go`, `agent_test.go`, `agent_switch_test.go` | keep wasp | wasp's agent already selects the contract per round (#947) and adds the round tracker, revealer and blocked-nonce handling; Bee's per-round selection is the same idea with a fixed round length. SWIP-44 eligibility is not adopted (next row). `agent_test.go` is wasp's; `agent_switch_test.go` is not taken (it builds Bee's agent) (checked in code). |
| Sync eligibility, SWIP-44 (#5633) | `pkg/puller/puller.go`, `metrics.go`, `mock/puller.go`, `puller_test.go`, `pkg/status/status.go`, `pkg/node/node.go` | keep wasp | wasp keeps one historical rate summed over all bins with `redistribution-sync-rate-threshold` (#219) and its radius decrease after sync (#696). Bee's per-bin rates, `IsReserveSynced(depth)` and `SyncRateWithinRadius` are not taken; adopting them changes when a staked node plays and needs its own measurement. Follow-up #957. The status protocol keeps reporting `SyncRate()`. Bee's #5753 fix in `status.go` (a peer's NaN or infinite rate reads as 0) is kept (checked in code, tests). |
| Node mode (#5596, #5690) | `cmd/bee/cmd/cmd.go`, `start.go`, `export_test.go`, `resolve_node_mode_test.go`, `pkg/node/node.go`, `node_test.go`, `export_test.go` | combine | `node-mode` is added. Unset, wasp behaves exactly as before: `full-node` decides full mode and NewBee decides light or ultra-light from whether the chain backend has endpoints, which can come from a chain profile (#902). Bee infers a mode here, warns, and rejects some configurations at start; wasp does neither, because the endpoints are not known before the chain profile loads and a v0.1.6 configuration must keep starting (epic criterion 2). Set, Bee's explicit regime applies, with the endpoint check reading `rpcEndpoints` or a `chain-profile` setting; `node-mode: ultra-light` runs without the chain backend whatever endpoints are set. Inside NewBee, wasp's `FullNodeMode` stays the source of truth (`FullNodeMode = NodeMode == FullMode` when the mode is set). Bee's legacy-regime tests are removed; `TestResolveNodeModeLegacyLeavesModeUnset` covers the unset regime; the explicit-regime tests pass (checked in code, tests). `full-node` and `bootnode-mode` are marked deprecated as in Bee; they keep working. |
| New settings | `cmd/bee/cmd/cmd.go`, `start.go`, `pkg/node/node.go` | adopt Bee | `log-caller`, `bps-broker`, `postage-snapshot-file`, `fee-history-block-count`, `transaction-fee-priority-min`, `transaction-fee-priority-max`, `node-mode` are registered and passed to the node. `redistribution-game-fee-priority` is not (see above). |
| Postage snapshot source | `pkg/node/node.go` | adopt Bee | Bee's `chooseSnapshotSource` and `snapshot.Load` replace wasp's `snapshot.New` call, so a snapshot is also replayed after an unclean shutdown (#5750) and `postage-snapshot-file` works; wasp's `chainInfo.setSnapshotUsed` stays. The snapshot package is resolved in its own row (checked in code). |
| API service closed on shutdown (#5671) | `pkg/node/node.go`, `node_test.go` | combine | wasp's shutdown steps gain `tryClose(b.apiServiceCloser, "api service")` after the API server closer; Bee's `TestShutdownClosesAPIService` passes against wasp's shutdown (checked in code, test). |
| Chain init | `pkg/node/chain.go`, `initchain_test.go`, `noncefloor_test.go` | combine | wasp's multi-endpoint `InitChain` and `dialEndpoint` gain Bee's fee-history block count, passed to every wrapped endpoint. Bee's 3-argument `NewCashoutService` merged cleanly (checked in code). |
| Chequebook metrics registration | `pkg/node/node.go` | combine | wasp's cheque store metrics and Bee's chequebook service metrics are both registered. |
| Reserve worker wake-up | `pkg/node/node.go` | keep wasp | wasp's `reserve-wake-up-duration` (#58) stays. Bee's comment that the wake-up must exceed the puller's rate window applies to SWIP-44, which is not taken. |
| Logger option name clash | `cmd/bee/cmd/cmd.go` | combine | Bee's `newLogger(..., opts ...log.Option)` clashed with wasp's local `opts`; the parameter is `defaultOpts`. |
| go.mod | `go.mod`, `go.sum` | adopt Bee, union | Go 1.27.4, go-libp2p 0.52.0, Bee's other bumps, wasp's pebble and singleflight. `klauspost/compress` raised to v1.20.1, the version minimum version selection needs with Bee's bumps. |

**Table: HTTP API and OpenAPI**

| Area | Files | Decision | Reason |
|---|---|---|---|
| Service struct, extra options | `pkg/api/api.go`, `pkg/api/api_test.go` | combine | Bee adds the `bps` (pubsub) service; wasp's fields (providers, local ingest, staking versions, legacy stake, hint wait) stay. Test server gets both `Bps` and wasp's options, and Bee's `Service` out-pointer next to wasp's `SetHintConnectWait` (checked in code). |
| CORS allowed headers | `pkg/api/api.go` | combine | wasp's `Wasp-Providers` plus Bee's `Swarm-Cache` (#5698). `Gas-Fee-Bump-Percent` removed from the list and its constant deleted, because wasp's resend does not read it (checked in code). |
| No peer found on `GET /chunks`, `/bzz`, `/bytes` | `pkg/api/chunk.go`, `pkg/api/bzz.go`, `chunk_test.go`, `bytes_test.go` | keep wasp | DIFFERENCES row for #440 (checked against v2.8.5 on 2026-12-23) keeps 404 for `topology.ErrNotFound`. `bzz.go` merged **without a conflict** and silently took Bee's 503 in two places; both reverted to 404. The 503 arm in the `/bzz` path branch also skipped wasp's provider lookup on a missing root (#498), so taking it would have disabled that retry for no-peer failures (checked in code). Bee's two no-peer tests now expect 404. |
| ACT history, feed update by index, chunk stream: no peer found | `accesscontrol.go`, `feed.go`, `chunk_stream.go` (no conflict) | adopt Bee | These are new Bee paths or paths wasp's #440 row explicitly left unchanged (ACT). They answer 503. Inconsistent with #440's 404, noted as a follow-up question rather than changed in a sync (inference). |
| Directory upload errors | `pkg/api/dirs.go` | combine | Bee's `mantaray.ErrPathTooLong` answer 400 (#5753 hardening) added before wasp's multipart and truncated-archive cases (#424, #455, #409) (checked in code). |
| Feed GET | `pkg/api/feed.go` | combine | Bee's version (#5685 `index` parameter, epoch feeds removed, `at` removed) with wasp's `withProviders` hint inserted before the fetch (checked in code). |
| Transaction resend `POST /transactions/{hash}` | `pkg/api/transaction.go`, `transaction_test.go`, `export_test.go` | keep wasp | wasp's byte-identical resend and its answers (mined, nonce used 409, per-endpoint answers, dropped-at-reset 409, malformed hash 400). Bee's fee-bump chain, `Gas-Fee-Bump-Percent`, `Gas-Price` on resend and the superseded/cancellation/not-in-chain 409 answers are not adopted (follow-up #955). Bee's resend tests dropped. |
| Transaction cancel errors | `pkg/api/transaction.go`, `transaction_test.go` | adopt Bee (part) | A failed cancel now answers `can't cancel transaction` instead of `can't resend transaction` (Bee v2.8.4 fix). Bee's resend-chain 409 cases are not adopted. A small test covers both remaining cases. The `Gas-Price` cap on cancel (#5651) merged cleanly. |
| Transaction info `feePriority` | `pkg/api/transaction.go`, `SwarmCommon.yaml` | combine | Bee's `feePriority` field added to wasp's shared `newTransactionInfo` builder, so list and detail both carry it with wasp's `state` and `blockedReason` (checked in code). |
| Security and correctness fixes (#5651 cross-site write refusal, nosniff, Gas-Price cap, lookahead bound; #5738 all-zero reference; #5736 could-not-sync; #5698; #5706; #5618; #5662) | `api.go`, `router.go`, `bzz.go`, `bytes.go`, `chunk_stream.go`, others | adopt Bee | All merged without conflict and are present in the merged tree (checked by grep: `isForbiddenCrossOriginRequest`, `nosniff`, `gasPriceOutOfRange`, the lookahead `lte=4194304` bound, `ErrCouldNotSync`). The cross-site check covers every non-GET route, wasp's included. |
| OpenAPI transaction resend | `openapi/Swarm.yaml` | keep wasp | wasp's summary, 200 and inline 409; Bee's bump and gas price parameters removed from this path; Bee's 403 (cross-site refusal) added; duplicate 409 key removed. Bee's "cancellation outbids the latest resend" text removed from DELETE, since wasp's cancel does not track resend chains. |
| OpenAPI stake endpoints | `openapi/Swarm.yaml` | combine | Bee's 403 plus wasp's 409 and 503 (#1025). |
| OpenAPI schemas | `openapi/SwarmCommon.yaml` | mostly adopt Bee | Bee's #5674 schema corrections (nullable thresholds, nullable cheques, nullable peer lists, batch owner without `0x`, Ethereum address with `0x`, `FeedType` removed with epoch feeds, grantee list reference) taken; wasp's descriptions kept where they did not contradict. Bee's `TransactionResendResponse` duplicate removed, wasp's kept. `GasFeeBumpPercentParameter` dropped; `FeePriorityParameter` added next to wasp's `StakingVersionParameter`. |

**Table: push-sync, retrieval, kademlia, libp2p**

| Area | Files | Decision | Reason |
|---|---|---|---|
| PSS and GSOC dispatch after stamp validation (Bee #5737) | `pkg/pushsync/pushsync.go` | adopt Bee, combined with wasp's chunk-type classification (#810) | Security fix. The handler now only classifies the chunk (CAC or SOC, for `ReservePutVerified`) before stamp validation; PSS and GSOC see it only after `validStamp` and the reserve put succeed, through a new `dispatch` helper. A held chunk (#583) is never handed to PSS or GSOC, since its stamp is not validated. The repeat fast path (#969) dispatches too, because the same chunk with this exact stamp passed validation when it entered the reserve and its batch is still known; this keeps Bee's one-dispatch-per-stored-delivery behaviour. Checked in code; `TestHandlerDispatchAfterStamp` (Bee) and `TestRepeatFastPathSOC` (wasp) catch the two mutations. |
| No unwrap at the origin (Bee #5739) | `pkg/pushsync/pushsync.go`, `pkg/pss/pss.go` (auto-merged) | adopt Bee | Security fix; came in with Bee's `pushToClosest`. Bee's `TestOriginNoUnwrap` and `TestForwarderOutOfDepthNoUnwrap` pass. |
| Forwarding constraint, ErrFwdOut (Bee #5754) | `pkg/pushsync/pushsync.go` | adopt Bee, placed after wasp's committed-depth store gate | Loop protection (#997). A full peer closer to the chunk than this node is refused unless this node stores the chunk. wasp's direct-store gate stays at the committed depth (#62, #222), so on a node using reserve capacity doubling a chunk between the radius and the committed depth now goes to the FwdOut check; such a node refuses it from a closer full peer instead of forwarding or storing it. Checked in code. |
| Inflight cache, ErrChunkInflight (Bee #5756) | `pkg/pushsync/pushsync.go` | adopt Bee | Loop protection (#997). Taken unchanged, including the extra `inflightKey` parameter of `pushToClosest`. |
| Receipts: strict `po >= radius`, deepest shallow receipt kept, origin waits for pushes in flight (Bee #5390) | `pkg/pushsync/pushsync.go`, tests | adopt Bee; wasp's `shallowReceiptTolerance` removed | Bee removed the tolerance entirely. wasp's #62 change only made the tolerance arithmetic safe (no uint8 wrap); with no tolerance there is nothing to wrap, so Bee's version supersedes it. Checked in code. `pushsync.New` now ends `..., stabilizer, capacityDoubling uint8)`. |
| Want self below the storage radius (Bee #5390) | `pkg/pushsync/pushsync.go` | adopt Bee, keep wasp's counter | Bee refuses with `ErrOutOfDepthStoring` instead of storing a chunk outside its neighbourhood that retrieval cannot find. wasp only measured these stores (#967, `want_self_out_of_radius_total`), it did not decide to keep them; the counter still counts the attempt. Checked in code. |
| First-hop memory (Bee #5710) | `pkg/pushsync/firsthop.go`, `internal/firsthop` | adopt Bee | No wasp counterpart. |
| Overdraft wait (`pushsync-wait-on-overdraft`, #986) | `pkg/pushsync/pushsync.go` | combine | The DIFFERENCES row left this to the sync's audit. Off (default) is now Bee v2.8.5: a forwarder whose search ends in want self or not found while peers are skipped for overdraft waits for the refresh, without a cap and also with pushes in flight. On keeps wasp's bounded variant for the want-self case exactly as before: at most 3 waits per delivery and none while a push is in flight. The option stays valid (seamless criterion 2); an operator who set it on keeps the old behaviour; one who left it off moves to the new Bee base, as any sync does. Reason for keeping the bounded variant: without a cap only the context (30 s) ends the waits, holding the stream (reasoning checked in code, not measured). `want_self_overdraft_wait_total` now counts want-self waits in both modes. |
| Widening on want self (`pushsync-widen-on-want-self`, #979) | `pkg/pushsync/pushsync.go` | combine | Same shape. Off (default) is Bee v2.8.5: widen to reachable, then to any peer. On keeps wasp's narrower search that never widens to an unreachable peer (new `closestPeerReachable`, the old code path unchanged). The original reason for stopping at reachable peers, an unreachable Bee v2.8.3 or wasp peer leaving itself out of its own search, no longer applies to wasp after this sync (Bee #5688 is in), and a copy sent back would now be refused by the inflight key; it still applies to Bee v2.8.3 peers on the network, so the option stays useful. `want_self_widened_total` counts in both modes. |
| Repeat fast path (#969), repeat counters (#967), held chunks (#583), verified chunk type (#810), committed-depth gate (#62, #222) | `pkg/pushsync/*` | keep wasp | Untouched by Bee; combined around Bee's handler changes. Tests that relied on want-self stores below the radius or on a sender that happened to be closer to a random chunk were adjusted (see below). |
| Retrieval: no health mark, not-found once a peer answered (Bee #5719, #5708) | `pkg/retrieval/retrieval.go` | adopt Bee, keep wasp's provider fields | Both struct field sets kept (wasp's providers, miss limiters, provider credit; Bee's `notFoundSkip`). Bee's closest-peer search and not-found return auto-merged. |
| Closest peer counts self whatever its reachability, no early stop (Bee #5688) | `pkg/topology/kademlia/kademlia.go` | adopt Bee | Auto-merged. The one conflict hunk was Bee's `errors.AsType` refactor against wasp's breaker handling; kept wasp's (same behaviour). |
| Retry table sweep (Bee #5753) | `pkg/topology/kademlia/internal/waitnext/waitnext.go`, `sweep_test.go` | combine | Security fix (unbounded memory). wasp's WaitNext carries more per entry (recorded connection, short-lived count, reduced-entry expiry, #607) and has no `Set`/`SetTryAfter`. Bee's amortized sweep is added to wasp's `entry()` creation path; an entry is deleted only when it holds no failure count, no short-lived count, no recorded connection, no wait still running and no live reduced-entry expiry, or when its reduced-entry expiry has passed. Bee's test is rewritten for wasp's API; Bee's `export_test.go` (`Len`) is dropped because wasp already has `Len`. Mutation-checked: removing the sweep, or letting it drop short-lived or connected entries, fails the test. |
| Missing address-book entry removes the retry entry (Bee #5753) | `pkg/topology/kademlia/kademlia.go` | adopt Bee | Auto-merged. |
| 512 inbound streams per peer (Bee #5753) | `pkg/p2p/libp2p/libp2p.go` | combine | Security fix. Bee's per-peer default goes into wasp's `baseLimitConfig()`, so it applies whatever `p2p-inbound-stream-limits` says. With that setting on, `p2p-inbound-streams-per-peer` (default 256) replaces it as before; set to -1 it no longer means "no per-peer limit" but leaves Bee's 512. `TestInboundStreamsPerPeerLimit` (Bee) catches removing it. |
| Connection rate limiter | `pkg/p2p/libp2p/libp2p.go` | keep wasp | wasp's configurable per-IP limits (`buildPerIPLimits`) already replace Bee's hard-coded limiter with the same defaults; Bee's v2.8.5 change there is only the go-libp2p 0.52 field shape, which wasp's code already compiles against (embedded `Limit`). |
| Private-address dial gater, light-peer eviction by source address, handshake address cache, observed-address peer ID check, timestamp skew, static resolver, DNS discovery depth, rcmgr metrics of helper hosts (Bee #5753, #5687) | `pkg/p2p/**` | adopt Bee | Auto-merged. In wasp, light-peer eviction only happens in `bootnode-mode` (wasp refuses at the limit otherwise, #593); there it now uses Bee's source-address choice instead of a uniformly random one. |
| `streamtest` imports | `pkg/p2p/streamtest/streamtest.go` | union | Both imports used. |
| libp2p test options, export_test | `pkg/p2p/libp2p/libp2p_test.go`, `export_test.go` | union | wasp's `swarmKey` and identify-wait export next to Bee's `denyPrivateCIDRs`, `PickLightNodeToEvict`, `IPSource`. |

Test changes made because Bee's behaviour is now the base (each still checks what it was written for):

- `widen_test.go`: the forwarder now sits at the storage radius with doubling 1 (within the radius, below the committed depth), so a want-self store is allowed. "Setting off" now expects Bee's widening; new `TestWidenOffUnreachableCloserPeer`; the filter-list check ignores the handler's single unfiltered search for the inflight key; `TestWantSelfOverdraft` uses the bounded wait.
- `overdraft_wait_test.go`: off now waits once and forwards; new `TestWaitOnOverdraftOffUncapped`.
- `repeats_test.go`, `fastpath_test.go`: chunks are chosen so the sender is not closer than the node (ErrFwdOut) and so stores stay within the radius; the below-radius case of `TestWantSelfOutOfRadius` now expects the refusal and no store.
- `pushsync_test.go`: Bee's file plus wasp's `TestStoreGateCommittedDepth`, wasp's `testStorer` methods and a `createPushSyncNodeWithDoubling` helper. wasp's `TestShallowReceiptTolerance` is dropped with the tolerance.

Mutation checks (each break reverted after): fast path without dispatch, dispatch before the stamp check, bounded wait while in flight, bounded wait without cap, off mode capped, widen setting ignored, off mode not widening on want self, want-self store below radius, no FwdOut, no inflight reject, gate at radius instead of committed depth, waitnext sweep removed or too eager (two ways), per-peer stream default removed: every one fails at least one test.

**Table: postage, chequebook, token transfers, storer**

| Area | Files | Decision | Reason |
|---|---|---|---|
| Postage contract sends (Bee #5668) | `pkg/postage/postagecontract/contract.go` | adopt Bee | Bee's `SendAndWait(..., receiptWaitTimeout)` (120 s per wait, out-of-gas retry with twice the limit) replaces wasp's `Send` + `WaitForSentReceipt`. The #802 rule (a send whose outcome is unknown is waited for) now lives inside the transaction service's `SendAndWait`. Checked in code: `ambiguous_send_test.go` runs the real transaction service and passes for all 5 cases. Bee's 1,000,000 gas floor on postage contract calls auto-merged; wasp had no floor there, so it is higher (checked in code). An approve that times out now returns Bee's `ErrApprovalTimeout` (HTTP 504, no hash); the approve's hash is still logged by wasp's warning. `TestCreateBatchApproveNeverMined` was changed to expect that error. |
| Gas floors on chequebook and token transfers | `chequebook/cashout.go`, `chequebook/chequebook.go` (Withdraw), `erc20/erc20.go` | combine | wasp's `MinEstimatedGasLimit` floors and `FallbackOnEstimateError` (#541) kept; Bee's `FeePriority: sctx.GetFeePriority(ctx)` added to each request (checked in code). |
| Cashout status (Bee #5718 part) | `chequebook/cashout.go`, `cashout_test.go` | combine | Bee's 3-argument `NewCashoutService` (no backend), as `pkg/node/chain.go` auto-merged. Bee asks `KnownTransaction` for the newest hash of its resend chain; wasp does not adopt Bee's resend chain (follow-up #955), so the status reads `transactionService.TransactionReceipt(ctx, action.TxHash)`, and not-found means pending, as the base code treated a not-found transaction (checked in code). Bee's two resend-chain tests (`TestCashoutStatusPendingReplacement`, `TestCashoutStatusResent`) removed; the pending test answers not-found from the receipt lookup. |
| Chequebook covering balance (Bee #5610) | `chequebook/chequebook.go`, `export_test.go`, `chequebook_test.go` | combine | Bee's covering-balance cache, withdrawal reservation and metrics fields added next to wasp's per-beneficiary lock in `Issue` (#317); the auto-merged `Issue` takes the wasp lock first, then Bee's reservation (checked in code). `chequebook.New` and `Init` gained Bee's block time argument; wasp tests pass 0. |
| Withdrawal whose send outcome is unknown | `chequebook/chequebook.go` | combine | Bee drops the withdrawal's reservation on any send error. wasp's service can return a hash with an error whose transaction may still be mined (#802), so such a withdrawal stays deducted and watched until its receipt decides, and the error is still returned, as before. Reason: a second withdrawal must not spend the same balance (inference from the code; no test injects an ambiguous withdrawal send). |
| Chequebook metrics, same file name | `chequebook/metrics.go`, new `chequebook/chequestore_metrics.go` | combine | `metrics.go` is Bee's (service metrics, subsystem `chequebook`); wasp's cheque store metrics moved unchanged to `chequestore_metrics.go` with the type renamed `chequeStoreMetrics`. Metric names `bee_chequestore_chain_reads` and `bee_chequestore_chain_reads_avoided` unchanged. `pkg/node/node.go` registers both collectors (checked in code). |
| Cheque method renames (Bee #5692) | `chequestore.go`, `gaslimit_test.go`, `chequestore_cache_test.go`, `chequebook_test.go` | adopt Bee | `LastCheque` to `LastReceivedCheque`, `LastCheques` to `LastReceivedCheques`; wasp's `issuerKey` (#301) kept. A test's call sequence now lists `totalPaidOut` before `balance`, the order Bee's covering balance reads them. |
| Postage snapshot (Bee #5629, #5750) | `snapshot/factory.go`, `snapshot_test.go`, `batchservice_test.go` | combine | Bee's `Load(logger, src, Config)` with file or embedded source and eager checks replaces wasp's `snapshot.New`. Its replay listener is built with wasp's listener signature: block time as a function, the default confirmation depth 4 (the tail Bee's `SyncTarget` check in `Load` assumes; snapshot logs are long confirmed and the chain listener syncs the rest at the node's `postage-confirmation-depth`), `WithSnapshotReplay()` and `WithBlockPage(50000)`. No `syncingStopped`, as in Bee: replay errors return through `Listen` and the node falls back. Both sets of batch service tests kept (wasp's #757/#759 and Bee's `TestDirtyShutdown`). |
| Postage listener | `listener/listener.go`, `export_test.go`, `listener_test.go` | keep wasp, with two Bee parts | wasp's listener (adaptive pager, `postage-confirmation-depth`, stale tracking, step-back check, block time function) kept. Bee's "synced only after the final page is stored" is already wasp's behaviour (`caughtUpPage` then `sendSynced` after `processEvents`, #583), so Bee's extra `final` signal was dropped (checked in code). Bee's exported `SyncTarget` kept at the default depth; the loop uses `syncTarget(head, l.confirmationDepth)`. Bee's snapshot filterer no longer has `GetBatchSnapshot`, so the snapshot replay is now marked by the new `WithSnapshotReplay()` option (otherwise the replay listener would lose its 50,000 block page, the stale-wait exception and the step-back exception). `ErrParseSnapshot` handling removed from the listener: Bee parses eagerly in `Load`. Bee's `TestListenerFinalPageError` adapted to wasp's signature and passes. |
| Reserve worker radius decrease (SWIP-44, Bee #5633) | `pkg/storer/reserve.go` and storer tests | keep wasp, SWIP-44 deferred to #957 | the puller keeps wasp's single summed rate (`SyncRate()`), so `storer.Syncer` stays `SyncRate()` + `Start` and the reserve worker keeps `SyncRate() == 0` with the #822, #583 and #696 gates. Bee's storer test changes that only swapped `NewMockRateReporter(0)` for `NewMockSyncer(true)`, and Bee's SWIP-44 subtest with `depthSyncer`, are not taken (files restored to wasp's `HEAD`). |
| Reserve deadlock fix (Bee #5753) | `pkg/storer/internal/reserve/*` | adopt Bee (auto-merged) | Reserve puts lock chunks in address order; `collision_deadlock_test.go` is in the tree and passes (checked by test run). |

**Table: repository, workflows, build and packaging**

| Area | Files | Decision | Reason |
|---|---|---|---|
| `.github/workflows/beekeeper.yml`, `beekeeper-autotls.yml` | `.github/workflows/beekeeper.yml`, `beekeeper-autotls.yml` | keep deleted (wasp) | Need DigitalOcean beekeeper keys, Docker Hub login and `GHA_PAT_BASIC`, and run Ethersphere's beekeeper clusters. Bee only bumped actions and added a bps check and the OpenAPI conformance test inside them. |
| `.github/workflows/docs.yaml` | `.github/workflows/docs.yaml` | keep deleted (wasp) | Publishes the OpenAPI spec to Ethersphere's DigitalOcean bucket with `DO_OPENAPI_*` secrets. |
| `.github/workflows/go.yml` | `.github/workflows/go.yml` | keep wasp, take Bee's action bumps | wasp's job layout stays (changes job, race shards, SIMD stub guard, Green Tea guard, recover job). Taken: `actions/checkout@v7`, `actions/setup-go@v7`, `golangci-lint-action` v9.3.0 and golangci-lint v2.15.0, applied to every job including the cgo-off lint in `test-recover` so the two lint runs use one version. Not taken: Bee's `coverage` job (`CODECOV_TOKEN`, `fail_ci_if_error: true`) and `trigger-beekeeper` job (`GHA_PAT_BASIC`, repository dispatch), both also `master`-only; Bee's `RUN_CHECKS` step conditions, which belong to Bee's layout. |
| `.github/workflows/release.yaml` | `.github/workflows/release.yaml` | keep wasp, take Bee's pinned action SHAs | Taken: checkout v7.0.1, setup-go v7.0.0, cache v6.1.0 by SHA (merged cleanly). Not taken: the `release-ci` environment, Docker Hub login, QEMU, the bee-releaser app token for `ethersphere/homebrew-tap` and `ethersphere/scoop`, Gemfury and GPG secrets. Removed a duplicate top-level `permissions:` key that the clean part of the merge added (Bee's block next to wasp's), which made the file invalid YAML for GitHub. |
| `.goreleaser.yml` | `.goreleaser.yml` | keep wasp (identical to wasp's file) | Bee only removed Quay images; wasp publishes to GitHub Releases and `ghcr.io/crtahlin/wasp` and already had none of them. `GOEXPERIMENT=nogreenteagc` and the `upstreamBase` ldflag stay in every build. |
| `.github/workflows/cut-release.yaml` (new in Bee, #5703) | `.github/workflows/cut-release.yaml` (new in Bee, #5703) | delete | Needs the bee-releaser GitHub App (`RELEASE_APP_ID`, `RELEASE_APP_KEY`) and a `release` environment, defaults to `master`, and only allows Bee's `vX.Y.Z` tag form. wasp tags releases with `prepare-release.yml` and `tag-release.yml`. |
| `.github/workflows/openapi-checks.yml` (new in Bee, #5673) | `.github/workflows/openapi-checks.yml` (new in Bee, #5673) | keep, adapted | Needs only public tools (Redocly CLI from npm, oasdiff from GitHub releases) and the default token. Push trigger changed from `master` to `main`. Runs only when `openapi/**` changes. The breaking-change job is advisory. Its Lint job first failed on four parameter `$ref`s that wasp's `/wasp/ingest` and provider-announce blocks had inside a `schema`; those were fixed in this sync, and the job passes on the sync pull request. |
| `.github/workflows/codeql.yml`, `pr-title.yml` | `.github/workflows/codeql.yml`, `pr-title.yml` | Bee's changes taken (clean merge) | Action bumps and `npm install --ignore-scripts`; no secrets. |
| `.github/CODEOWNERS` (new in Bee, #5743, #5722) | `.github/CODEOWNERS` (new in Bee, #5743, #5722) | delete | Names Ethersphere people and the `@ethersphere/release-reviewers` team. Kept, GitHub would request their review on wasp pull requests, which is contact with upstream (rule 1). wasp has one owner, so a replacement file adds nothing. |
| `.github/instructions/openapi.instructions.md` (new, #5673) | `.github/instructions/openapi.instructions.md` (new, #5673) | keep | Review guidance for keeping `pkg/api` and `openapi/` consistent. No secrets, no effect on CI, and it applies to wasp too. |
| `.github/pull_request_template.md` | `.github/pull_request_template.md` | keep wasp, take Bee's comment | wasp's sections stay (Protocol impact, Upstream portability, the AI line). Bee's guidance on writing `Closes #N` versus `Part of #N` is added above wasp's existing `Closes #`. Bee's `### Related Issue` heading is not taken, it would duplicate wasp's `Closes #`. |
| `Makefile` | `Makefile` | combine | wasp kept: `VERSION` from `git describe --match 'v[0-9]*'`, `UPSTREAM_BASE` ldflag, `GOEXPERIMENT := nogreenteagc` exported, `TEST_TIMEOUT`, `TEST_PKGS` in `test-ci` and `test-ci-race` (the one conflict), `protocol-freeze` target. Bee taken (clean merge): golangci-lint v2.15.0 installed with `go install` (#5725), pinned `gofumpt` v0.11.0 and `gci` v0.14.0, `format` is gofumpt only and import grouping moved to a new optional `format-imports` target. |
| `Dockerfile`, `Dockerfile.dev`, `Dockerfile.goreleaser`, `Dockerfile.scratch` | `Dockerfile`, `Dockerfile.dev`, `Dockerfile.goreleaser`, `Dockerfile.scratch` | Bee's changes taken (clean merge) | `golang:1.27` build image, `debian:12.15-slim`. The two build images run `make binary`, which exports `GOEXPERIMENT=nogreenteagc`, so the Green Tea setting holds. `go.mod` says `go 1.27.4`; the `golang:1.27` tag is the newest 1.27 patch. |
| `packaging/bee.yaml`, `packaging/homebrew-amd64/bee.yaml`, `packaging/homebrew-arm64/bee.yaml`, `packaging/scoop/bee.yaml` | `packaging/bee.yaml`, `packaging/homebrew-amd64/bee.yaml`, `packaging/homebrew-arm64/bee.yaml`, `packaging/scoop/bee.yaml` | combine: wasp's file, plus Bee's new settings | Bee rewrote these files into sections. wasp's flat alphabetical file stays, with every wasp setting and comment. Added Bee's new settings: `node-mode` (with Bee's description of the four modes), `log-caller`, `fee-history-block-count`, `transaction-fee-priority-min`, `transaction-fee-priority-max`, `postage-snapshot-file`, `bps-broker`. `redistribution-game-fee-priority` was not added, because wasp does not register it (see the lottery pricing row); it was also removed from the docker env and compose files. Updated descriptions as Bee did: `allow-private-cidrs` (now also allows dialling private addresses, #5753), `resolver-options` (Universal Resolver, #5681), and `full-node` and `bootnode-mode` marked deprecated in favour of `node-mode`. Bee dropped `full-node` from its file; wasp keeps it. wasp's `postage-sync-block-range` default 5000 stays. |
| `packaging/docker/*` | `packaging/docker/*` | Bee's changes taken (clean merge) | New environment variables for Bee's settings. wasp's image `ghcr.io/crtahlin/wasp` and `stop_grace_period: 10m` survive the merge (checked). |

Also removed: Bee's agent skill `.claude/skills/release-test-plan` (Bee #5649).
It plans release tests for the pull requests merged to Bee's `master` since
the last release tag, which does not fit wasp's branches or releases.

## #997: upstream loop protection

The merged tree has both of Bee v2.8.5's loop protections. `ErrFwdOut` (#5754): a node that would forward refuses a chunk from a full peer closer to the chunk than itself; it runs after wasp's direct-store gate, which stays at the committed depth, so a node that stores the chunk (within the committed depth and reachable) never refuses it. `ErrChunkInflight` (#5756): a forwarder holds a key of identity address plus raw stamp until its handler and every push it started are done, and refuses a second copy meanwhile. How it combines with wasp's pushsync changes: the repeat fast path (#969) runs only on store paths, where no key is taken, so it is unaffected; a repeat of a chunk the node is still forwarding is now refused instead of forwarded a second time. The repeat counters (#967) count before both checks, so refused copies are still counted. With `pushsync-widen-on-want-self` off, wasp now widens to unreachable peers as Bee does; a copy such a peer sends back is refused by the inflight key, which is what made full widening safe in Bee. With it on, the old reachable-only search is kept. The overdraft wait runs inside `pushToClosest` while the key is held, so a waiting forwarder also refuses copies arriving by another route, as in Bee. Verified by Bee's `TestHandlerRejectsForwardAway`, `TestForwardLoopRejected`, `TestForwardInflightKey` (all pass) and by mutation (no FwdOut, no inflight reject both fail).

## Security fixes: presence in the merged tree

Method: every non-comment line that Bee commits 1e2944ec2 (#5753), 38ec03b78 (#5754), e7eff1854 (#5756), 9eb21e629 (#5737) and 269b805c9 (#5739) add to a non-test file was searched for in the working tree (checked in code, line match; not a proof that every call site is reached).

| Fix | File | Present |
|---|---|---|
| joiner bounds, malformed trees | `pkg/file/joiner/joiner.go` | yes, identical to v2.8.5 |
| manifest path length | `pkg/manifest/mantaray/node.go`, `pkg/api/bzz.go`, `pkg/api/dirs.go` | yes (dirs.go is another fork's conflict file; the added lines are there) |
| reserve puts lock chunks in address order | `pkg/storer/internal/reserve/reserve.go`, `items.go`, `stampindex.go` | yes; wasp's `Put` and `PutVerified` share one `put`, which calls `lockInOrder` once |
| bad pull-sync rate reads as 0 | `pkg/status/status.go` | yes (the file differs from Bee only in `SyncRate` naming, which is the puller fork's area) |
| DNS discovery depth bound | `pkg/p2p/discover.go` | yes, identical to v2.8.5 |
| handshake address cache, observed-address peer ID check, timestamp skew | `pkg/p2p/libp2p/internal/handshake/*` | yes (wasp's NAT and stabilisation changes differ elsewhere in the files) |
| private-address dial gater, `allow-private-cidrs` | `pkg/p2p/libp2p/gater.go`, `libp2p.go`, `cmd/bee/cmd/cmd.go`, packaging | yes; `o.AllowPrivateCIDRs` must be wired in `pkg/node/node.go` (another fork) |
| light-peer eviction by source address | `pkg/p2p/libp2p/lightnode_eviction.go` | yes (used in `bootnode-mode` only, see above) |
| 512 inbound streams per peer | `pkg/p2p/libp2p/libp2p.go` | yes, in `baseLimitConfig()` |
| static resolver | `pkg/p2p/libp2p/static_resolver.go` | yes |
| pss trojan, jsonhttp, fgprof, router | `pkg/pss/trojan.go`, `pkg/jsonhttp/jsonhttp.go`, `pkg/api/fgprof.go`, `pkg/api/router.go` | yes |
| kademlia retry table sweep | `waitnext.go`, `kademlia.go` | yes, combined (see table) |
| #5754, #5756 | `pkg/pushsync/pushsync.go`, `metrics.go` | yes |
| #5737, #5739 | `pkg/pushsync/pushsync.go`, `pkg/pss/pss.go` | yes (dispatch moved into a helper) |

Also present, from the other areas:

- API (Bee #5651, #5738, #5736, #5698, #5706, #5618, #5662): cross-site write
  refusal (it covers wasp's own write routes too), `nosniff`, the `Gas-Price`
  cap, the lookahead bound, one full pin integrity check at a time, the
  all-zero reference refusal, `could not sync chunk`. Checked by grep in the
  merged tree.
- Reserve puts lock chunks in address order (Bee #5753): auto-merged in
  `pkg/storer/internal/reserve`; `collision_deadlock_test` passes.
- A peer's NaN or infinite pull-sync rate in the status protocol reads as 0
  (Bee #5753): kept in `pkg/status/status.go` while its interface stays on
  wasp's `SyncRate()`.
- ACT key wraps without key stream reuse (Bee #5744): new files in
  `pkg/accesscontrol` merged without a conflict.

## Workflow changes

- `beekeeper.yml`: stays deleted. DigitalOcean beekeeper keys, Docker Hub credentials, `GHA_PAT_BASIC`, Ethersphere's clusters.
- `beekeeper-autotls.yml`: stays deleted. Same infrastructure.
- `docs.yaml`: stays deleted. `DO_OPENAPI_ACCESS_KEY_ID` and `DO_OPENAPI_SECRET_ACCESS_KEY`, pushes to Ethersphere's spec bucket.
- `go.yml`: kept wasp's; Bee's `coverage` job (`CODECOV_TOKEN`) and `trigger-beekeeper` job (`GHA_PAT_BASIC`) not added; action versions bumped.
- `release.yaml`: kept wasp's; Bee's `release-ci` environment, `RELEASE_APP_KEY` app token into `ethersphere/homebrew-tap` and `ethersphere/scoop`, Docker Hub, Gemfury and GPG secrets not added; pinned action SHAs taken; duplicate `permissions:` key removed.
- `cut-release.yaml`: added by Bee, deleted. `RELEASE_APP_ID` and `RELEASE_APP_KEY`, `release` environment.
- `openapi-checks.yml`: added by Bee, kept, push branch `master` changed to `main`. No secrets.
- `codeql.yml`, `pr-title.yml`: Bee's action bumps taken.
- No workflow left uses a secret other than `GITHUB_TOKEN`, and none uses a self-hosted runner (checked with grep over `.github/workflows/`).
- wasp's own workflows (`upstream-sync.yml`, `protocol-freeze.yml`, `packaging.yml`, `recover-equivalence.yml`, `localchain.yml`, `prepare-release.yml`, `tag-release.yml`, `auto-assign-author.yml`) were not touched by Bee and are unchanged.

## Protocol freeze

`scripts/protocol-freeze.sh` gives the same fingerprint as before the sync,
`342d5abd7aa75744963a3b402dfe43558e7c9557a0d84474f1bae63b061559cf` (checked).
Bee v2.8.4 and v2.8.5 do not move any protocol name or version in the frozen
surface, and the ABI module line was already v0.9.5 on wasp. Bee's new `bps`
protocol, version 1.0.0, is registered only on a node with `bps-broker` on
(off by default); it is not in the freeze surface yet, which is
[#961](https://github.com/crtahlin/wasp/issues/961).

## API version

- `openapi/Swarm.yaml`: **9.4.0**, title stays `Wasp API`. Convention found in the history: wasp follows Bee's line and bumps the minor for each wasp API addition. At the v2.8.3 sync Bee was 8.2.1, wasp 8.3.0, and the union became 8.4.0 (one minor above the higher side); wasp then added five minors (8.5.0 to 8.9.0). Bee v2.8.4/v2.8.5 is 9.3.0 with breaking changes (major 9), so the union is one minor above the higher side: 9.4.0.
- `openapi/SwarmCommon.yaml`: **5.4.0** by the same rule (Bee 5.2.0, wasp 5.3.0, both from 5.0.0).

## Go version

`go.mod` says `go 1.27.4`, as in Bee v2.8.4 (Bee #5617, #5672), with
go-libp2p 0.52.0 and Bee's other bumps, plus wasp's pebble and singleflight.
The Docker build images are `golang:1.27`. `GOEXPERIMENT=nogreenteagc` is
still set in the `Makefile` and in every goreleaser build, and the build
images run `make binary`, so the Green Tea setting holds (checked).

## Lint and format tools

Bee v2.8.4 moves golangci-lint to v2.15.0 and pins gofumpt; v2.11.3 cannot
read Go 1.27 export data, so the bump is needed. The new versions flag code
that wasp's tree already carried: receives from error channels in tests
(errcheck), now written `err := <-c` followed by `_ = err`; repeated string
literals (goconst), now shared constants for the metric subsystems
`storageincentives`, `localstore` and `postage`, and a `nolint:goconst`
comment on the other literals; the raw key coordinates in
`pkg/crypto/recover_cgo.go` (staticcheck, kept with a `nolint` comment,
since the btcec key needs them); and three test files that gofumpt now
formats differently. No behaviour changes.

## Follow-ups

- [#955](https://github.com/crtahlin/wasp/issues/955): Bee's resend chain,
  `Gas-Fee-Bump-Percent`, `KnownTransaction` and its cancellation rules, next
  to wasp's pending-transaction design.
- [#956](https://github.com/crtahlin/wasp/issues/956): Bee's fee priority next
  to wasp's lottery pricing (`redistribution-game-fee-priority` is not
  accepted now).
- [#957](https://github.com/crtahlin/wasp/issues/957): SWIP-44 per-bin sync
  eligibility, not taken.
- [#958](https://github.com/crtahlin/wasp/issues/958): push-sync receipts,
  first-hop memory and stamp-first PSS and GSOC are taken; what remains there
  is the bench check of the new defaults listed below.
- [#959](https://github.com/crtahlin/wasp/issues/959): `node-mode`; wasp keeps
  the unset regime as before, and the test of every v0.1.6 configuration
  belongs there.
- [#960](https://github.com/crtahlin/wasp/issues/960): record the v2.8.4 API
  changes (503 for no peer on Bee's new paths against wasp's 404 elsewhere is
  one open question).
- [#961](https://github.com/crtahlin/wasp/issues/961): add `bps` to the freeze
  surface.
- [#1058](https://github.com/crtahlin/wasp/issues/1058): report the Bee release
  version on the wire; another session owns it after this sync lands.
- The weekly upstream-sync workflow, paused in
  [#953](https://github.com/crtahlin/wasp/issues/953), is to be enabled again
  after the merge.

## What was not run

No bench or network run. These behaviour changes reach a running node with no
configuration change, and none has been measured:

- Push-sync forwarding now follows Bee v2.8.5 by default: an overdraft wait
  without a cap, also with pushes in flight, and widening to unreachable
  peers (`pushsync-wait-on-overdraft` and `pushsync-widen-on-want-self` on
  keep wasp's earlier behaviour).
- A want-self store below the storage radius is refused
  (`ErrOutOfDepthStoring`).
- On a node with reserve capacity doubling, a chunk between the radius and the
  committed depth from a closer full peer is refused (`ErrFwdOut`); a second
  copy of a chunk still being forwarded is refused (`ErrChunkInflight`).
- Receipts count only from a storer within the radius (`po >= radius`); the
  shallow-receipt tolerance is gone. A direct upload whose chunks get no
  valid receipt can now answer 500 `could not sync chunk` (Bee #5736).
- Each peer is limited to 512 inbound streams with `p2p-inbound-stream-limits`
  off. With the limits on, `p2p-inbound-streams-per-peer: -1` now leaves
  Bee's 512 in place; before the sync it removed the per-peer limit.
- Outbound dials to private addresses are refused unless
  `allow-private-cidrs` is set (default `false`), also for DNS names that
  resolve to them. This covers static nodes, bootnodes and peers on the
  same host or local network: a test or bench setup that peers nodes over
  private addresses needs `allow-private-cidrs: true` (Bee #5753). The
  local test chain script already writes it into every node's config.
- Postage and staking transactions wait at most 120 s for each receipt, then
  the API answers 504; postage contract calls have a gas floor of 1,000,000;
  a transaction that ran out of estimated gas is sent once more with twice the
  limit.
- **A 504 does not mean the operation failed.** The transaction behind it
  can still be mined after the answer. A client that retries a batch
  purchase, top-up, dilution or stake deposit on a 504 can buy a second
  batch or deposit twice. Check the chain or `GET /stamps` and
  `GET /stake` before trying again. The local test chain script
  (`scripts/localchain/localchain.sh`) already does this: after a purchase
  that got no answer it looks for the batch for the same time before it
  buys again; it stakes through the contracts, not the API. No other
  script in the repository buys batches or stakes through the API (checked
  by grep in `scripts/`, `packaging/` and `docs/`).
- Held chunks (#583) are no longer handed to PSS or GSOC.
- A chequebook withdrawal whose send outcome is unknown stays deducted until
  its receipt decides (no test injects that case).
- In `bootnode-mode` the evicted light peer is chosen by source address.
- A postage snapshot is also replayed after an unclean shutdown.
- Epoch feeds are removed (Bee #5685): `/bzz` on a manifest that points to
  an epoch feed answers 404, and `GET /feeds` has an `index` parameter.
- Every route that is not a GET refuses a cross-site write request with
  403 (Bee #5651), wasp's own routes included (`/wasp/ingest`,
  `/wasp/providers`, `/stake/legacy`, `PATCH /redistributionstate`). A
  browser page on another origin can no longer call them.

## Coverage of the audit sources

### docs/DIFFERENCES.md

Changed by the sync (rewritten in `docs/DIFFERENCES.md`):

- Behaviour that differs with no configuration: `GET /chunks` and `POST /pins` when retrieval runs out of peers to ask
- Behaviour that differs with no configuration: Push-sync on a node using reserve capacity doubling
- Behaviour that differs with no configuration: Chunks of a batch the node has not seen yet
- Behaviour that differs with no configuration: A light peer arriving at a node at its light limit
- Behaviour that differs with no configuration: How storage-lottery commits, reveals and claims are priced, and whether commits and claims are replaced
- Behaviour that differs with no configuration: Postage and staking transactions whose send returned an error
- Behaviour that differs with no configuration: Pending transactions that are not mined
- Existing Bee settings that behave differently: `light-node-limit`
- Settings wasp adds: `redistribution-sync-rate-threshold`
- Settings wasp adds: `p2p-inbound-stream-limits`
- Settings wasp adds: `p2p-inbound-streams-per-peer`
- Settings wasp adds: `pushsync-repeat-fast-path`
- Settings wasp adds: `pushsync-wait-on-overdraft`
- Settings wasp adds: `pushsync-widen-on-want-self`
- Metrics and log lines: Adds counters of repeated work, measurement only: in pushsync `bee_pushsync_repeat_held_total` (a store-path ...
- Metrics and log lines: Adds `bee_pushsync_want_self_stored_total{depth}`, pushed chunks this node stored and receipted as "want ...
- Metrics and log lines: Adds `bee_pushsync_want_self_overdraft_wait_total`, overdraft refresh waits a forwarder took under ...

Added by the sync:

- Behaviour that differs with no configuration: Storage-lottery eligibility while the reserve syncs
- Behaviour that differs with no configuration: Sync rate in the status snapshot
- Behaviour that differs with no configuration: A chequebook withdrawal whose send returned an error
- Existing Bee settings that behave differently: `node-mode`
- Existing Bee settings that behave differently: `redistribution-game-fee-priority`

Outside the tables: the header, the paragraph on the exceptions in "Settings wasp adds" (removed: unset, the two pushsync settings and the stream limit now behave as Bee v2.8.5), the API version paragraph, "Repository and CI", "Bee changes wasp does not have yet" (emptied) and "Tried and removed" (one entry added). "What stays the same" and "Version, identity and packaging" are not touched: the protocol-freeze fingerprint is unchanged and the release, package and compose entries still hold (the compose file and the release targets were checked after the merge).


Not touched (one line each). Each was compared with Bee v2.8.5 on 2026-12-23; the sync kept wasp's side of the code each describes, and no conflict decision above changes it (checked against the decision tables; not re-read line by line):

- Behaviour that differs with no configuration: Pull-sync requests a peer asks again for
- Behaviour that differs with no configuration: Pull-sync requests whose requester is gone
- Behaviour that differs with no configuration: Shared calls (singleflight)
- Behaviour that differs with no configuration: Pull-sync request for a bin that cannot exist
- Behaviour that differs with no configuration: Puller recalculation blocked by one peer
- Behaviour that differs with no configuration: Radius decrease while the puller has not synced
- Behaviour that differs with no configuration: Radius decrease into a lower radius that is already full, and below the neighbourhood's depth on a doubled ...
- Behaviour that differs with no configuration: Epoch check after a failed statestore access
- Behaviour that differs with no configuration: Reserve eviction
- Behaviour that differs with no configuration: Storage lottery and reserve eviction
- Behaviour that differs with no configuration: Samples other than the lottery and eviction
- Behaviour that differs with no configuration: Four malformed multipart directory uploads
- Behaviour that differs with no configuration: Downloads in the first seconds after a restart
- Behaviour that differs with no configuration: A hinted download whose provider connects after the download starts
- Behaviour that differs with no configuration: A download, with `providers-enable` on, whose root chunk only a provider holds
- Behaviour that differs with no configuration: A chunk retrieval that runs out of error budget while a provider is answering
- Behaviour that differs with no configuration: Overdraft limit when the clock steps backwards
- Behaviour that differs with no configuration: Payment amount when the clock steps backwards
- Behaviour that differs with no configuration: Payment threshold after a peer reconnects
- Behaviour that differs with no configuration: Pruning an over-saturated bin holding a static peer
- Behaviour that differs with no configuration: Dial backoff
- Behaviour that differs with no configuration: Zero peers
- Behaviour that differs with no configuration: Dials and shutdown
- Behaviour that differs with no configuration: `/readiness`
- Behaviour that differs with no configuration: Logging
- Behaviour that differs with no configuration: SIMD hashing, safety
- Behaviour that differs with no configuration: SIMD hashing, default
- Behaviour that differs with no configuration: SIMD code
- Behaviour that differs with no configuration: Garbage collector
- Behaviour that differs with no configuration: Index store shutdown
- Behaviour that differs with no configuration: Read-only open
- Behaviour that differs with no configuration: Reserve scan
- Behaviour that differs with no configuration: Reserve size
- Behaviour that differs with no configuration: Reserve worker and shutdown
- Behaviour that differs with no configuration: Stop during an eviction round or during startup
- Behaviour that differs with no configuration: Upload that fills a postage bucket on the last chunk
- Behaviour that differs with no configuration: Chequebook API
- Behaviour that differs with no configuration: Gas for the chequebook's transactions
- Behaviour that differs with no configuration: Malformed index-document header
- Behaviour that differs with no configuration: Upload body that is not a usable archive
- Behaviour that differs with no configuration: Index engine for a new data directory
- Behaviour that differs with no configuration: Pull-sync during sampling
- Behaviour that differs with no configuration: Index scan of the reserve sample
- Behaviour that differs with no configuration: Peers a new peer outside the neighbourhood is told about
- Behaviour that differs with no configuration: Reserve sample when the batch store fails
- Behaviour that differs with no configuration: Reserve sample with a malformed chunk
- Behaviour that differs with no configuration: Reserve sample: chunk data and type check
- Behaviour that differs with no configuration: Advertised address behind NAT
- Behaviour that differs with no configuration: Answering a connection from a peer behind NAT
- Behaviour that differs with no configuration: Block time used to turn blocks into time
- Behaviour that differs with no configuration: Committing in the storage game
- Behaviour that differs with no configuration: Committing at the start of a round
- Behaviour that differs with no configuration: Checking whether the node plays the coming round
- Behaviour that differs with no configuration: Checking whether the node won the round
- Behaviour that differs with no configuration: `POST /connect` to a peer that is already connected
- Behaviour that differs with no configuration: Payment threshold announcements
- Behaviour that differs with no configuration: Verifying a received cheque
- Behaviour that differs with no configuration: Pulling from a peer whose pull-sync requests keep failing or bring nothing
- Behaviour that differs with no configuration: Postage listener stall
- Behaviour that differs with no configuration: A light peer disconnecting
- Behaviour that differs with no configuration: New inbound connections
- Behaviour that differs with no configuration: Announcements to a light peer that reconnects
- Behaviour that differs with no configuration: Dialling a peer that drops the connection right after it is made
- Behaviour that differs with no configuration: Stopping or restarting a node between its storage-lottery commit and reveal
- Behaviour that differs with no configuration: A storage-lottery reveal that no block includes because the base fee rose above its fee cap
- Behaviour that differs with no configuration: A storage-lottery commit not mined in its commit phase, and a commit, reveal or claim whose gas estimate ...
- Behaviour that differs with no configuration: A storage-lottery claim refused by the shared price oracle
- Behaviour that differs with no configuration: Storage lottery switched off with `PATCH /redistributionstate`
- Behaviour that differs with no configuration: Chunk type check when a pulled or pushed chunk is stored
- Behaviour that differs with no configuration: A retrieval request from a light peer whose debit would overdraw it
- Behaviour that differs with no configuration: Chain configuration
- Behaviour that differs with no configuration: A start refused for its chain configuration while a storage-lottery reveal is owed
- Behaviour that differs with no configuration: What a storage-lottery commit depends on
- Behaviour that differs with no configuration: Balance check before a storage-lottery round
- Behaviour that differs with no configuration: A storage-lottery reveal when the estimated block number is past the reveal phase
- Behaviour that differs with no configuration: Block time measured on a chain with blocks shorter than 2 s
- Behaviour that differs with no configuration: Storage-lottery round and phase timing
- Behaviour that differs with no configuration: Storage-lottery rounds 0 and 1, and a break in block numbers
- Behaviour that differs with no configuration: Storage-lottery contract switch
- Behaviour that differs with no configuration: Staking contract switch
- Behaviour that differs with no configuration: Storage-lottery round length change between contract versions
- Behaviour that differs with no configuration: A storage-lottery commit after a renumbering or step back of block numbers
- Behaviour that differs with no configuration: The chain and contracts at start
- Behaviour that differs with no configuration: The overlay staked for the node's address
- Behaviour that differs with no configuration: A transaction sent while the active endpoint is behind the node's own last mined transaction, an owed ...
- Existing Bee settings that behave differently: `payment-tolerance-percent`
- Existing Bee settings that behave differently: `blockchain-rpc-endpoint`
- Existing Bee settings that behave differently: `nat-addr`
- Existing Bee settings that behave differently: `use-simd-hashing`
- Existing Bee settings that behave differently: `db-block-cache-capacity`
- Existing Bee settings that behave differently: `postage-sync-block-range`
- Existing Bee settings that behave differently: `block-time`
- Existing Bee settings that behave differently: `resync`
- Settings wasp adds: `postage-confirmation-depth`
- Settings wasp adds: `chain-profile`
- Settings wasp adds: `redistribution-blocks-per-round`
- Settings wasp adds: `storage-incentives-phase-check-blocks`
- Settings wasp adds: `refresh-allowance-accrual`
- Settings wasp adds: `storage-engine`
- Settings wasp adds: `db-compaction-l0-trigger`
- Settings wasp adds: `db-write-slowdown-trigger`
- Settings wasp adds: `db-write-pause-trigger`
- Settings wasp adds: `sampler-read-concurrency`
- Settings wasp adds: `sampler-sort-window`
- Settings wasp adds: `reserve-has-concurrency`
- Settings wasp adds: `reserve-eviction-rate`
- Settings wasp adds: `local-ingest-enable`
- Settings wasp adds: `local-ingest-limit`
- Settings wasp adds: `reserve-wakeup-duration`
- Settings wasp adds: `reserve-batch-sweep-interval`
- Settings wasp adds: `max-reserve-capacity-doubling`
- Settings wasp adds: `pullsync-max-chunks-per-second`
- Settings wasp adds: `puller-max-chunks-per-second`
- Settings wasp adds: `pullsync-recalc-interval`
- Settings wasp adds: `kademlia-saturation-peers`
- Settings wasp adds: `kademlia-over-saturation-peers`
- Settings wasp adds: `log-sink-buffer`
- Settings wasp adds: `stake-recovery-on-startup`
- Settings wasp adds: `reserve-proof-mode`
- Settings wasp adds: `providers-enable`
- Settings wasp adds: `providers-payment-threshold`
- Settings wasp adds: `providers-credit-budget`
- Settings wasp adds: `reserve-capacity`
- Settings wasp adds: `ultra-light-node-limit`
- Settings wasp adds: `p2p-max-connections-per-ip`
- Settings wasp adds: `p2p-connection-rate-per-ip`
- Settings wasp adds: `p2p-connection-burst-per-ip`
- Settings wasp adds: `p2p-inbound-connection-rate`
- Settings wasp adds: `p2p-inbound-connection-burst`
- Settings wasp adds: `p2p-inbound-stream-reserve-pullsync`
- Settings wasp adds: `p2p-inbound-stream-reserve-other`
- Settings wasp adds: `p2p-inbound-streams-transient`
- Settings wasp adds: `p2p-inbound-streams-unnegotiated-per-peer`
- Settings wasp adds: `stop-wait-for-reveal`
- Settings wasp adds: `redistribution-join-early-contract`, `redistribution-join-early-watch-blocks`, ...
- Settings wasp adds: `transaction-reset-nonce-floor`
- API endpoints wasp adds: `GET /stake/legacy`
- API endpoints wasp adds: `POST /stake/legacy?mode=withdraw\
- API endpoints wasp adds: `GET /stake/legacy/{id}`, `POST /stake/legacy/{id}?mode=withdraw\
- API endpoints wasp adds: `GET /probesample/{depth}/{anchor}/{k}`
- API endpoints wasp adds: `POST /wasp/providers/{reference}`
- API endpoints wasp adds: `DELETE /wasp/providers/{reference}`
- API endpoints wasp adds: `GET /wasp/providers`
- API endpoints wasp adds: `GET /wasp/providers/{reference}/lookup`
- API endpoints wasp adds: `POST /wasp/ingest`
- API endpoints wasp adds: `Swarm-Postage-Batch-Id` on `POST /wasp/ingest`
- API endpoints wasp adds: `Wasp-Providers` request header on `GET /bzz`, `/bytes`, `/chunks` and `/feeds`
- API endpoints wasp adds: `GET /chain`
- Metrics and log lines: Adds `bee_postage_listener_stale` (1 while the batch store is stale), ...
- Metrics and log lines: Adds `bee_localstore_reserve_eviction_workers`, the goroutines a paced eviction deletes with (0 when ...
- Metrics and log lines: Adds `bee_storageincentives_play_check_retries` and `bee_storageincentives_play_check_recovered`; a Debug ...
- Metrics and log lines: Adds `bee_storageincentives_commit_round_waits` and `bee_storageincentives_commit_round_caught_up`; a Debug ...
- Metrics and log lines: Adds `bee_storageincentives_winner_check_retries` and `bee_storageincentives_winner_check_recovered`; a Debug ...
- Metrics and log lines: Adds `bee_storageincentives_skipped_while_evicting`, `bee_localstore_eviction_paused_seconds_total`, ...
- Metrics and log lines: Adds `bee_storageincentives_skipped_while_evicting`, `bee_localstore_eviction_paused_seconds_total`, ...
- Metrics and log lines: Adds `bee_localstore_eviction_remaining` (chunks above capacity, from the reserve's eviction target) and ...
- Metrics and log lines: Adds `bee_kademlia_short_lived_connections`, connections kademlia counted that ended less than one minute ...
- Metrics and log lines: Adds `bee_storageincentives_round_mismatch_total` and an error, `the node's round disagrees with the ...
- Metrics and log lines: Adds Info lines `using chain profile` (name, source, status, chain ID) and `chain profile value overridden by ...
- Metrics and log lines: Adds `bee_storageincentives_round_structure_mismatch_total` (round checks whose answer disagreed with the ...
- Metrics and log lines: Adds `bee_storageincentives_block_order_errors_total` (a real head more than 64 blocks below the highest head ...
- Metrics and log lines: Adds `bee_chain_check_failures_total{check}`, one counter shared by every chain check: each answer that ...
- Metrics and log lines: Adds `bee_handshake_nat_addr_mismatch_total` and a warning, `configured nat-addr IP is not the IP peers ...
- Metrics and log lines: Adds index store level-0 depth and write-pause state. The Bee histogram for level-0 depth stops at 10, below ...
- Metrics and log lines: Adds the duration of each pass over the reserve index.
- Metrics and log lines: Adds `bee_localstore_reserve_has_wait_duration`, time spent waiting for a reserve lookup slot.
- Metrics and log lines: Adds the read concurrency used to the reserve sample statistics.
- Metrics and log lines: Adds `ChunkBinScanned`, the number of index entries the reserve sample walked, to the statistics in the ...
- Metrics and log lines: Adds `MalformedChunk` and `NotCandidate` to the statistics in the `reserve sampler finished` log line, and ...
- Metrics and log lines: Adds a log line when the index store stops accepting writes.
- Metrics and log lines: Adds Pebble's physical write bytes.
- Metrics and log lines: Adds `bee_retrieval_preferred_attempts`, `bee_retrieval_preferred_hits`, `bee_retrieval_preferred_misses`, ...
- Metrics and log lines: Adds `bee_retrieval_preferred_rebuilds`, counting rebuilds of a preferred candidate list that found a peer ...
- Metrics and log lines: Adds `bee_chequestore_chain_reads` and `bee_chequestore_chain_reads_avoided`, chain calls made and not made ...
- Metrics and log lines: Adds `bee_retrieval_preferred_overdrafts` and `bee_retrieval_preferred_readmits`, preferred-peer attempts ...
- Metrics and log lines: Adds `bee_accounting_provider_grants`, `bee_accounting_provider_grants_refused` and ...
- Metrics and log lines: Adds `bee_providers_hinted_record_dials`, dials to a hinted provider at the address in its provider record, ...
- Metrics and log lines: Adds `bee_localstore_local_ingest_chunks`, distinct chunks held from local ingests, and a warning log line ...
- Metrics and log lines: Adds a V(2) debug line at an overdraft refusal, `credit refused, would overdraw`, carrying the peer and both ...
- Metrics and log lines: Adds `bee_providers_discoveries_started`, `bee_providers_hinted_connects_started`, ...
- Metrics and log lines: Adds `bee_retrieval_preferred_candidates_selected`, flights that began with at least one preferred candidate, ...
- Metrics and log lines: Adds `bee_libp2p_light_peer_refusals` with a `reason` label: `light_limit_picker` (refused in the handshake), ...
- Metrics and log lines: Adds `bee_libp2p_light_announcements_skipped`, announcements not sent to a light peer because it received one ...
- Metrics and log lines: Adds `bee_puller_on_change_runs`, recalculations of the sync peers, and `bee_kademlia_depth_recalculations`, ...
- Metrics and log lines: Adds `bee_puller_on_change_started_timestamp_seconds` (start of the recalculation in progress, 0 when none), ...
- Metrics and log lines: Adds `bee_puller_acted_radius`, the radius at which the puller last started syncing from a neighbour, and ...
- Metrics and log lines: Adds `bee_localstore_radius_floor`, `bee_localstore_radius_floor_network_depth`, ...
- Metrics and log lines: Adds `bee_puller_no_progress_total`, pull-sync calls that returned no error and did not advance the interval ...
- Metrics and log lines: Adds `bee_libp2p_inbound_admitted` and `bee_libp2p_inbound_refusals`, with a `bucket` label (`general`, ...
- Metrics and log lines: Adds `bee_libp2p_streams_refused_by_peer_total{protocol, stream}`, streams this node opened that the peer ...
- Metrics and log lines: Adds `bee_libp2p_inbound_streams_per_peer_max`, the largest number of inbound streams one peer holds, and ...
- Metrics and log lines: Adds `bee_libp2p_inbound_streams_per_peer_high_water` and `bee_libp2p_inbound_streams_transient_high_water`, ...
- Metrics and log lines: `bee_kademlia_total_inbound_disconnections` counts only peers kademlia had in its peer list. In Bee it also ...
- Metrics and log lines: A handshake refused by the picker, for a light peer at the light limit or a full peer in a saturated bin, is ...
- Metrics and log lines: Adds the gauges `bee_storageincentives_stop_waited_for_reveal`, `bee_storageincentives_reveal_missed_on_stop` ...
- Metrics and log lines: Adds the line `stop in progress`, every 30 s while a stop runs, at Info level for the first 60 s and at ...
- Metrics and log lines: Adds `bee_retrieval_light_peer_debit_refusals`, retrieval requests from light peers refused before serving ...
- Metrics and log lines: Adds `bee_storageincentives_reveal_not_owed` (rounds whose commit cannot be on chain, so no reveal was sent: ...
- Metrics and log lines: A storage-lottery commit or claim whose phase ends with none of its transactions mined is logged once, at the ...
- Metrics and log lines: Adds `bee_storageincentives_stale_round_data_total{kind}`, once per round and kind: `sample`, ...
- Metrics and log lines: Adds `bee_transaction_nonce_below_floor_total`, the nonces chosen while the active endpoint's pending nonce ...
- Metrics and log lines: Removes four hive ping metrics that Bee declares but never records.
- Metrics and log lines: Adds `bee_localstore_reserve_chunk_type_shadow_mismatch_total`, sampled reserve puts whose caller-verified ...
- Metrics and log lines: Adds `bee_pushsync_repeat_fast_path_total`, store-path deliveries already in the reserve that ...

### docs/UPSTREAM.md

Rows re-read against the merged tree, with what v2.8.4 and v2.8.5 change, recorded in the paragraph above the table: #430, #440, #541, #607, #696, #819, #821; #578 was settled at the v2.8.3 sync. No status, branch, commit or label changes.

Not touched (one line each): the sync does not change the code of the fix on wasp's side, and the merge kept it:

- #21: Improve peer discovery and reduce aggressive pruning
- #22: Scale the isFullySynced threshold by reserve capacity doubling
- #24: Revert CompactionL0Trigger to the LevelDB default
- #28: countWithinRadius performs a full O(n) reserve scan every wake-up
- #34: Reserve size within radius is computed two different ways
- #35: Add descriptions to OpenAPI schema properties
- #36: Fix typos and parameter naming in the OpenAPI spec
- #69: fix(build): Green Tea GC in Go 1.26 corrupts the heap, build with ...
- #73: Node segfaults in goleveldb's block-cache buffer pool after the Green Tea fix
- #74: Node reports ready with zero peers and never recovers, p2p dial breaker stays tripped
- #76: Node dies with concurrent map writes in peerRegistry.addStream under load
- #77: SIMD BMT hasher segfaults in hashLeavesBatch, nil node dereference
- #79: Flaky CI: pkg/api hangs on macOS, TestDebugInfo/disk fails on Windows
- #85: Node with zero peers cannot self-recover: breaker blocks the bootnode fallback
- #89: XKCP generator emits a stack frame smaller than the code it generates needs
- #90: keccak .syso blobs cannot be rebuilt from source; build fails on modern gcc
- #91: XKCP go_wrapper writes out of bounds when a lane is shorter than the longest
- #92: SIMD assembly stub runs foreign code on the goroutine stack and passes Go pointers to it
- #99: TestGetter cancellation waits are bounded at scheduling-latency timescale
- #109: blockchain-rpc-endpoint accepts only one endpoint, and a 10-minute outage shuts the node ...
- #114: goleveldb races on close when a writer is paused at the L0 trigger
- #115: Store.Close writes, so a stalled index store cannot shut down cleanly
- #122: leveldbstore cannot open a database read-only
- #128: TestPostageAccessHandler deadlocks when its 100ms sleep is not enough
- #138: Four hive ping metrics are declared but never observed
- #146: Seven storage benchmarks fail on Go 1.26, and the rest depend on which selection is run
- #156: A blocked log sink deadlocks peer connectivity: node goes deaf and never recovers
- #158: kademlia's manage loop waits on dials without a bound
- #160: The chunkstore benchmarks read addresses that could never exist
- #162: ReadRandomMissing measures range rejection, not a missing-key lookup
- #167: kademlia's bounded dial wait ignores shutdown
- #173: The store read benchmarks charge harness overhead to the engine
- #176: A write-stalled index store has no in-process recovery
- #282: Research: can a light node serve its cache to offload retrieval bandwidth from full nodes?
- #291: Kademlia pruning can disconnect a static peer it is meant to protect
- #300: swap: three chain calls per received cheque cap how fast one peer can serve another
- #301: chequebook: read the chequebook issuer once instead of on every cheque
- #302: chequebook: do not make cheque acceptance wait for the liquidity check
- #316: accounting: the refresh allowance in settle is not clamped, so a backwards clock step ...
- #333: accounting: Connect rewinds the threshold-growth checkpoint but not the counter it is ...
- #337: file: hashtrie.Sum formats the dispersed-replica failure with %s against err.Error() ...
- #359: accounting: the refresh allowance is granted as a step, and nearly all refusals fall in ...
- #366: api: a malformed Swarm-Index-Document header returns 500 instead of 400
- #382: p2p: already-connected is decided per address, so a connect over an open connection runs ...
- #387: postage: TestCrashRecovery assumes two random addresses land in different buckets, so it ...
- #399: Shutdown race: reserve worker iterates the store while it is being closed, SIGSEGV under ...
- #407: Reserve worker's evict and unreserve store operations are not interrupted on shutdown
- #409: api: a directory upload with a non-tar body returns 500 instead of 400
- #424: api: two malformed multipart directory uploads return 500 instead of 400
- #455: api: two more malformed multipart bodies answer 500, which #424 did not cover
- #438: retrieval: a flight ends on the error budget while a request is still in flight, so the ...
- #449: api: POST /pins answers 500 when the peer walk is exhausted, the same defect as #440 on a ...
- #511: A peer behind NAT waits 10 s for its addresses before the handshake
- #522: api: POST /connect to an already connected peer answers 500, and on the reverse direction ...
- #548: swap: a reverted initial deposit into a new chequebook is never retried
- #573: Puller: a peer that keeps failing pull-sync is retried with no pause (2,000 attempts/s, ...
- #579: Swap: each invalid first cheque costs a chain call under a global lock, and the peer can ...
- #583: Postage listener: when postage sync stalls, a running node stops and the process exits ...
- #640: pull-sync: a peer that asks again for a bin leaves its older waiting request open, and ...
- #643: pull-sync: the requested bin is not checked against the number of bins, so a request for ...
- #647: pull-sync: data race inside the singleflight library when a caller leaves while another ...
- #695: puller: one peer that does not answer the cursors request blocks the whole recalculation, ...
- #576: Puller: a peer that keeps answering with an empty offer is still retried with no pause
- #590: puller: a failed epoch read or write after GetCursors skips the peer's epoch reset for ...
- #725: storage incentives: a stop between commit and reveal freezes the node for twice as long; ...
- #773: storage incentives: the play check at the start of the claim phase reverts on a backend ...
- #783: storage incentives: an RPC endpoint that never answers blocks the commit for the whole ...
- #822: storer: a node with reserve-capacity doubling lowers its radius below its neighbourhood's ...
- #879: Reacher: a ping started before a disconnect is applied to the next connection
- #924: cmd: bee deploy refuses every chain because it passes chain ID 0

### docs/experiments/INDEX.md

Every row records an experiment at its own base and outcome; none is made false by the sync, so no row is edited. Rows whose code the sync changed, and how:

- #62 has no ledger row; its clamp is under "Tried and removed" in DIFFERENCES.md.
- #979 and #986 have no ledger row; their settings rows in DIFFERENCES.md are rewritten.
- #638 (inbound stream limits): with the setting off a peer now has Bee's 512 per peer; the ledger row describes the setting as merged and stays true.
- #600 (light peer slots): unchanged outside bootnode-mode; in bootnode-mode eviction now picks by source address as in Bee.
- #696 and #822: kept; SWIP-44 is not taken.
- #802 and #819: kept; postage and staking waits are now 120 s through `SendAndWait` (see the transaction tables).

Not touched (one line each):

- #33: chequebook-chain-disabled
- #69: green-tea-gc
- #8: sharky-concurrent-reads
- #92: simd-scratch-stack
- #74: breaker-backoff-reset
- #85: breaker-never-isolates
- #74: readiness-requires-peers
- #79: storer-shutdown-timeout
- #90: keccak-blob-rebuild
- #91: xkcp-tail-clamp
- #89: xkcp-generated-frame
- #99: replicas-cancellation-timing
- #54: simd-by-default
- #24: compaction-l0-trigger
- #109: rpc-endpoint-failover
- #9: sampler-io-split
- #28: reserve-scan
- #122: leveldb-readonly-open
- #25: sync-rate-limits
- #98: inert-gitignore
- #34: reserve-size-one-definition
- #128: postage-test-deadlock
- #58: sync-intervals
- #11: sampler-read-ordering
- #20: reserve-has-semaphore
- #115: leveldb-close-without-writing
- #119: rpc-redial
- #12: leveldb-block-cache
- #198: storage-engine-eval/followups
- #236: sampler-bmt-hashing
- #235: reserve-size-independent-sampling
- #241: probe-sample-cost
- #245: probe-sample-k
- #251: client-resource-curves
- #256: stake-recovery
- #283: reserve-capacity
- #286: pebble-readamp
- #273: reserve-proof-mode
- #248: probe-proof-equivalence
- #271: sound-sublinear-proof
- #301: cheque-acceptance-cost
- #290: content-providers
- #303: accounting-gates
- #324: overdraft-retry
- #326: local-ingest
- #327: per-peer-threshold
- #343: retrieval-rate
- #340: directory-ingest
- #353: overdraft-observability
- #369: discovery-lifetime, results
- #299: erasure-preferred
- #382: already-connected
- #359: continuous-accrual, results
- #500: nat-addr-port-only, results
- #499: hint-connect, results
- #498: lookup-on-miss, results
- #511: identify-wait, results
- #519: ci-speed, results
- #522: connect-already-connected, results
- #503: ingest-announce, results
- #541: swap-gas-estimation
- #540: observed-block-time, results
- #545: postage-confirmation-depth, results
- #392: provider-retention, results
- #398: radius-wait, results
- #399: shutdown-race
- #387: crash-recovery-flake
- #366: index-document-status
- #337: replica-error-chain
- #333: threshold-growth-reconnect
- #291: static-peer-pruning
- #409: non-tar-body-status
- #317: chequebook-issue-lock
- #407: shutdown-interrupt
- #316: settle-refresh-cap
- #438: flight-exit
- #444: refresh-split, results
- #440: chunk-notfound
- #449: pin-notfound
- #424: multipart-status
- #428: close-timeout
- #430: migrate-peer
- #455: multipart-part-errors
- #435: preferred-rebuild, measurement, results
- #474: wasp-user-agent
- #555: pebble-block-cache
- #568: sampler-bin-range
- #573: puller-retry-backoff, measurement
- #578: listener-retry-backoff
- #607: kademlia-short-connection-backoff
- #608: total-inbound-limit
- #623: paced-eviction
- #583: postage-listener-stall
- #636: stream-refusal-metrics
- #640: pullsync-duplicate-requests
- #649: lottery-skip-while-evicting
- #651: eviction-rate-default
- #641: pullsync-requester-gone
- #643: pullsync-bin-check
- #648: pullsync-waiting-followups
- #647: singleflight-leave-join-race
- #695: puller-cursors-deadline
- #663: lottery-gate-expiry-and-depth
- #576: puller-no-progress-and-epoch
- #672: pullsync-metric-fixes
- #634: clean-stop
- #626: eviction-progress-pause-bound
- #725: reveal-before-stop
- #732: -
- #725: reveal-before-stop
- #745: reveal-before-stop
- #757: -
- #759: -
- #772: send-failover-identical-bytes
- #779: -
- #773: play-check-retry
- #783: bounded-lottery-rpc
- #793: reveal-fee-raise-within-phase
- #913: chain-profile (section 14)
- #902: chain-profile
- #903: chain-profile (section 5)
- #912: chain-profile (section 7)
- #907: chain-profile (section 12)
- #934: nonce-floor
- #556: block-time-smoothing
- #933: stale-round-data
- #985: pending-after-reset
- #1001: join-early-contract
- #916: chain-state-api
- #1026: contract-set-switch (914-B)
- #910: funds-check-observed-gas
- #1025: contract-set-switch (914-A)
- #1028: contract-set-switch (914-D)
- #1042: contract-set-switch (corrections, "The staking contract's oracle")
