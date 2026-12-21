# Running a wasp node through a chain change

This runbook is for operators of wasp nodes that take part in the storage
lottery. It says what to do before, during and after a change of the chain
under the node:

- **Part 1:** Gnosis Chain's move to 2-second blocks (the EEZ switch).
- **Part 2:** moving a node to another chain.
- **Part 3:** one table of what to watch.

It describes `main` at the merges of issues
[#902](https://github.com/crtahlin/wasp/issues/902) (chain profile),
[#903](https://github.com/crtahlin/wasp/issues/903) (round and phase timing
from the contracts),
[#912](https://github.com/crtahlin/wasp/issues/912) (round 0 and a break in
block numbers),
[#907](https://github.com/crtahlin/wasp/issues/907) (start-up and runtime
checks) and
[#934](https://github.com/crtahlin/wasp/issues/934) (nonce floor). It is
tracked in [#915](https://github.com/crtahlin/wasp/issues/915) and will be
updated after the EEZ test rollup run
([#908](https://github.com/crtahlin/wasp/issues/908)) and again after the real
switch.

## How to read the labels

Each statement that is not an instruction carries one label:

- **Measured:** observed, with where and when.
- **Stated by Gnosis:** from Gnosis's proposal GIP-153 or Gnosis's
  announcements. **Stated by the contracts:** read from the storage-incentive
  contract source, version 0.9.4.
- **Calculated:** arithmetic from stated or measured values.
- **Code:** what wasp on `main` does, read from its code and tests. Not run on
  a real chain for this document unless it also says measured.
- **Assumption:** not known yet. The document says what would settle it.

## Terms

- **Chain switch:** a change of the chain the node's postage and storage
  lottery run on. Either the chain itself changes (Part 1) or the node moves
  (Part 2).
- **EEZ:** the name Gnosis uses for the move of Gnosis Chain into the Ethereum
  Economic Zone, described in GIP-153 (Gnosis Improvement Proposal 153).
  Gnosis Chain then records its blocks on Ethereum and makes a block every
  2 seconds instead of every 5.
- **Storage lottery:** the game in which staked nodes prove they store their
  share of the data and one of them wins the round's reward. The contracts
  call it redistribution.
- **Round:** one game of the storage lottery, 152 blocks long on Gnosis today.
  It has three **phases**: commit (blocks 0 to 37 of the round), reveal (38 to
  75) and claim (76 to 151).
- **Commit, reveal, claim:** the three transactions a node sends in a round.
  The commit hides the node's answer; the reveal shows it; the claim collects
  the reward if the node won.
- **Sample:** the proof of storage a selected node computes from its reserve
  before it commits. It is computed between the start of the previous round's
  claim phase and the commit.
- **Sampling window:** the time from the start of the claim phase to the start
  of the next round's reveal phase, 114 blocks with 152-block rounds. A sample
  that takes longer cannot be committed.
- **Frozen stake:** a node that commits and does not reveal, or reveals a
  wrong answer, is excluded from the lottery for a number of rounds.
- **Owed reveal:** a reveal for a commit that is already mined. If it is not
  sent within the reveal phase, the stake is frozen.
- **Explicit `block-time`:** the `block-time` setting given in the
  configuration file, on the command line, or as the `BEE_BLOCK_TIME`
  environment variable. With it set, the node uses that value. Without it, the
  node measures the block time from the chain.
- **Chain profile:** one set of settings that describes a chain, selected
  with the `chain-profile` setting. A **preset** is a profile built into wasp:
  `gnosis`, `gnosis-eez`, `ethereum` or `sepolia`. A **file profile** is a
  YAML file an operator writes.
- **RPC endpoint:** the chain node the wasp node reads from and sends
  transactions to, set with `blockchain-rpc-endpoint`.
- **Renumbering:** block numbers that do not continue across the switch, for
  example because they start again from a lower number.
- **Reorganisation (reorg):** the chain replacing its most recent blocks with
  different ones, so blocks the node already read are no longer part of it.
- **TTL** (time to live): for a postage stamp batch, how long it stays valid.
- **Wei:** the smallest unit of a chain's native token; 10^18 wei are one
  token.
- **Nonce:** the sequence number of a transaction from one wallet; each nonce
  can be used once. The **nonce floor** is the lowest nonce the node will
  still sign with, one above the highest nonce it knows its own transactions
  used.
- **Overlay:** the node's address in the Swarm network, which the staking
  contract records with the stake.
- **Neighbourhood:** the part of the address space a group of nodes stores
  data for. The storage lottery selects one neighbourhood per round.
- **Batch store:** the node's local copy of the postage batches it learns
  from the postage stamp contract's events.
- **Commit key:** the random key a node stores before it commits, which it
  needs to send the reveal.

## Which wasp version

Run the first wasp release after v0.1.5 that contains the changes listed at the
top (not yet released). Until it exists, these changes are on `main` only.
v0.1.5 has none of them: it uses the compiled-in 152-block round, does not
check it against the contracts, and does not handle a break in block numbers
(Code). The release candidate v0.1.6-rc.1, tagged on 2026-11-30, contains none
of #902, #903, #907, #912 and #934 either, so it is not the version meant here
(Code: none of their packages are in that tag).

Run that version **before** the switch, not at it, so a problem shows while
the chain is still the one you know.

## Part 1: the Gnosis EEZ switch

### What changes for a node

**Table: what the EEZ switch changes, and what it means for a node**

| Change | What it means for a node | Label |
|---|---|---|
| Blocks every 2 s instead of every 5 s | Everything the contracts count in blocks gets 2.5 times shorter in time | Stated by Gnosis |
| Chain ID 100, contract addresses and contract state stay | No new contracts, no new stake, no new wallet funding is needed for the switch itself | The fact is stated by Gnosis; what it means for a node is this document's conclusion from it |
| Date: "early 2027" | No block number or day is announced yet | Stated by Gnosis |
| A round of 152 blocks lasts about 5.1 minutes instead of about 12.7 | The node plays 2.5 times more rounds per day, and a selected node sends 2.5 times more transactions per day | Calculated (152 × 2 s, 152 × 5 s) |
| The commit and reveal phases last 76 s each instead of 190 s; the claim phase 152 s instead of 380 s | Less time for each transaction to be mined | Calculated |
| The sampling window is 228 s instead of 570 s | A node whose sample takes longer than about 224 s misses every round in which it is selected | Calculated (114 blocks; 112 blocks of budget, see step 3 below) |
| The stamp price is a price per block | Stamps run out 2.5 times faster in time, unless the price is changed in the contract. That is a decision for the contract's administrators, not for wasp | Stated by the contracts |
| Ethereum reorganisations reach Gnosis Chain | Postage events may need more confirmation blocks than today's 4. Not measured yet | Assumption; to be measured in [#545](https://github.com/crtahlin/wasp/issues/545) and [#908](https://github.com/crtahlin/wasp/issues/908) |
| Whether block numbers continue across the switch | If they do not, the node stops playing until it is restarted with `--resync` (see "If block numbers did not continue") | Assumption: not announced by Gnosis |

wasp follows a change of block time without a restart, as long as `block-time`
is not set explicitly: it measures the block time from the chain headers and
uses the measured value for the stamp TTL in the API, for how often the
lottery checks for a new phase, and for how long the postage listener sleeps
(Code, [#540](https://github.com/crtahlin/wasp/issues/540)).

### Before the switch

Do these in order, at least a few days before the switch.

**1. Run the version named above.** After the restart, the log has
`using chain profile` with `profile=gnosis` and `source=network-id`, and one
`chain checks passed` line (Code).

**2. Remove an explicit `block-time`.** Look in the configuration file (often
`/etc/bee/bee.yaml`), the command line and the environment (`BEE_BLOCK_TIME`).
The packaged configuration file has it commented out. If you find it set to 5
or `5s`, remove it, then restart the node at a safe moment (step 6).

Why:

- With `block-time: 5` the node keeps using 5 s after the switch. It then
  reports stamp TTLs 2.5 times too long, notices new phases late, and computes
  the sample budget of step 3 at 5 s, so its warning stays silent (Code).
- While the node runs, the only sign is one warning, 10 minutes after the
  measured block time moves more than 20% away from the setting: `the chain's
  observed block time differs from the block-time setting, which is used
  because it is set explicitly` (Code).
- With the `gnosis-eez` profile, a node that still has `block-time: 5` refuses
  to start on the 2-second chain. The error starts with `chain check
  block-time:` and says to remove `block-time` or correct it (Code: in
  `gnosis-eez` the setting `block-time.refuse-factor` is 2, and 5 s is 2.5
  times the chain's mean).

Do not set `block-time: 2` in advance. On today's 5-second chain it would
report stamp TTLs 2.5 times too short, and the node's estimate of the current
block would run ahead of the chain between header reads (Code).

Keep `block-time` only if you have a reason the measured value is wrong for
your node. Then change it to `2s` at the switch.

**3. Check how long your sample takes.** Read `lastSampleDurationSeconds` from
`GET /redistributionstate` on the node's API. It is the time the last reserve
sample took, in seconds; it is 0 until the node has made a sample.

```bash
curl -s http://localhost:1633/redistributionstate
```

The sampling budget is the sampling window less 2 blocks for getting the
commit mined: 112 blocks. The node warns, once per round, when a sample takes
more than 80% of it (`storage-incentives.sample-budget-warning` in the chain
profile): `the reserve sample took more than
storage-incentives.sample-budget-warning of the sampling window; a slower sample
would miss the commit` (Code).

**Table: sampling budget for 152-block rounds**

| Chain | Budget (112 blocks) | 80% of it, where the warning starts | Label |
|---|---|---|---|
| Gnosis today, 5 s blocks | 560 s | 448 s | Calculated |
| Gnosis after the switch, 2 s blocks | 224 s | 179 s | Calculated |

If your sample takes more than about 179 s today, the node is likely to miss
rounds after the switch. What helps:

- A faster disk, and fewer other nodes or busy processes on the same disk
  while the sample runs.
- Lowering `reserve-capacity-doubling` does not shorten the sample by itself:
  a node that covers more than one neighbourhood samples only the
  neighbourhood selected in that round (Code; see "Index scan of the reserve
  sample" in [`DIFFERENCES.md`](../DIFFERENCES.md)). It can help only by
  taking load off the disk.
- Related measurements and tools:
  [#494](https://github.com/crtahlin/wasp/issues/494) (a sampling estimator to
  run before staking) and [#566](https://github.com/crtahlin/wasp/issues/566)
  (resources of one node covering 8 neighbourhoods).

For comparison, a test node covering eight neighbourhoods took 145 to 192 s
for its slowest neighbourhood in October 2026, while other nodes on the same
machine were syncing (Measured, working measurement on a test machine, not
published in this repository; the chain-readiness proposal does not say how
many runs it covers, so treat it as one run). That is above 179 s.

**4. Check the wallet balance.** In the same response, `minimumGasFunds` is the
balance in wei the node needs to play a round, and `hasSufficientFunds` says
whether the wallet has it. The node computes it as 15 transactions of 250,000
gas at the current fee (Code). That is the default. With
`fees.funds-check.gas-from-receipts: true` in a chain profile file, the node
instead requires the larger of that figure and five rounds of the gas its own
recent lottery transactions used: the highest gas used of its last five
commits, plus that of its last five reveals, plus that of its last five
claims, with 250,000 for a kind it has not sent yet (Code, #910). The same
response shows those figures as `fundsCheckGas`, with the key on or off, so
you can see what turning it on would require. The figures are kept per chain:
after a chain switch to a chain with another chain ID, the records of the old
chain are ignored and the check uses the fixed figure until new ones are
recorded. Gnosis EEZ keeps the chain ID of Gnosis Chain, so there the records
of the old chain stay until newer ones replace them. After the switch a selected node plays up to
2.5 times more rounds per day, so the same balance lasts up to 2.5 times
fewer days (Calculated). Fund the wallet for that.

**5. Decide when to select the `gnosis-eez` profile.** The recommendation is
to keep the default (no `chain-profile`, which selects `gnosis`) until the
switch, and to select `gnosis-eez` after it, at a safe restart. Both profiles
run on both sides of the switch, because the measured block time replaces the
profile's block time after the first measurement (Code). So this is not
urgent, and a restart during the switch is the one thing to avoid.

**Table: what `gnosis-eez` changes in this build, compared with `gnosis`**

| Value | `gnosis` | `gnosis-eez` | Effect | Label |
|---|---|---|---|---|
| Block time used before the first measurement | 5 s | 2 s | Only until the first measurement after start or after a switch of RPC endpoint | Code |
| `block-time.refuse-factor` | 0 (off) | 2 | Refuses to start with an explicit `block-time` more than 2 times off the chain's mean | Code |
| Phase check interval (`storage-incentives.phase-check-blocks`) | every 5 blocks | every block | A new phase is noticed up to 4 blocks earlier; at 2 s that is up to 8 s more of each phase | Code; Calculated |
| Postage confirmation depth (`postage-confirmation-depth`) | 4 | 6 | Postage events are applied 2 blocks later. On the first start with 6, postage syncing pauses until the chain has moved 2 blocks | Code; 6 is a proposal, not measured |
| `status` | accepted | proposed | Logs `chain profile values are proposals that have not been measured on the chain yet (#908)` at every start | Code |

`gnosis-eez` also carries values this build does not use yet. The node lists
them at start in the warning `chain profile values not applied by this build`,
each with the issue that will use it: `randomness`,
`postage.batch-usable-blocks`, `rpc.max-block-lag`,
`transactions.cancellation-depth` and `transactions.monitor-poll` (Code). The
warning is expected.

You can get the earlier phase check without changing profile: set
`storage-incentives-phase-check-blocks: 1`. With the default
`block-sync-interval` of 10, checking every block costs no extra RPC calls,
because between header reads the block number is an estimate (Code).

**6. Learn how to tell a safe moment to restart.** Read `revealPending` in
`GET /redistributionstate`. When it is `true`, the node has committed in this
round and its reveal is not mined yet. A restart then can miss the reveal and
freeze the stake. `safeToRestartAfterBlock` is the last block of that reveal
phase; restart after it. With the default `stop-wait-for-reveal: true` a stop
waits for the reveal, up to the end of the reveal phase, but a restart when
`revealPending` is `false` avoids depending on that (Code;
[#725](https://github.com/crtahlin/wasp/issues/725)).

**7. Check your RPC endpoints.** Each endpoint in `blockchain-rpc-endpoint`
must serve Gnosis Chain after the switch. If you use a provider, ask whether
and when it follows the switch. If you run your own Gnosis node, follow
Gnosis's instructions for the switch (Assumption: the client software or its
configuration may need a change; not announced). Configure at least two
endpoints, so a read fails over when one of them lags or stops at the switch
(Code).

### During the switch

- **Do not restart the node in the minutes around the switch.** If you must,
  do it only when `revealPending` is `false` (step 6).
- **Without an explicit `block-time`, the node needs no action.** It reads a
  real block header every 10 blocks (`block-sync-interval`) and measures the
  block time from it. Within a few header reads after the switch,
  `blockTime.windowSeconds` in `GET /chain` moves from about 5 to about 2, and
  `blockTime.spanSeconds` and `blockTime.inUseSeconds` follow over about five
  minutes (Code). Until then the node's estimate of the current block runs behind the
  chain, so it notices phases a few blocks late (Code).
- **A round may be missed at the switch, and that is expected.** The round in
  progress keeps its block count, so its remaining phases get shorter in time.
  A sample started under 5-second blocks may then not finish before the commit
  phase ends. The sign is that `lastPlayedRound` in `GET /redistributionstate`
  does not move to that round. One missed round is not a fault. A node that
  misses every round in which it is selected after the switch has a sample
  that is too slow (step 3).
- **If block numbers jump forward** by more than the larger of two rounds
  (304 blocks) and 4 times the blocks expected for the time since the node
  last read a header, the node logs the warning `the chain head jumped forward
  by more than expected; rounds in between are not played`, counts it in
  `bee_storageincentives_block_forward_jumps_total` and in
  `bee_chain_check_failures_total{check="block-continuity"}`, and keeps
  playing from the new head (Code).
- **If block numbers step back,** see "If block numbers did not continue"
  below.

### After the switch

**1. Watch the node** for at least three rounds (about 16 minutes) with the
table in Part 3. The most important signs:

- In `GET /chain`, `blockTime.inUseSeconds` is near 2 with `blockTime.source`
  `measured`. `explicit` with 5 means the node still uses a `block-time`
  setting: remove it (step 2 of "Before the switch") (Code).
- In `GET /chain`, `round.length` is 152, `round.source` is `stated`,
  `round.confirmedAtBlock` keeps rising at every agreeing round check (several
  times per round), and `round.stopped` is `false` (Code; Measured on the local
  test chain, `docs/experiments/chain-state-api/measurement.md`).
- `lastPlayedRound` advances in rounds in which the node is selected.
- `bee_chain_check_failures_total`, which `checks.failures` in `GET /chain`
  shows with the same numbers, stays 0 for every `check` label, with one
  exception: `check="block-continuity"` rising together with
  `bee_storageincentives_block_forward_jumps_total` at the switch is a forward
  jump in block numbers and is expected (Code).
- A node without an explicit `block-time` on the default `gnosis` profile logs,
  about 10 minutes after the switch, the warning `the chain's observed block
  time differs from the default for this network; the observed value is
  used`. It is expected and harmless: the node already uses the measured 2 s.
  It compares the measurement with the profile's 5 s and warns once per run,
  so it does not come back after you select `gnosis-eez` (Code: the warning is
  logged once per run against the profile's block time; Measured once on the
  local test chain, see below, where the node on `gnosis-eez` did not log it).
- The stamp TTL (`batchTTL` in `GET /stamps`) fell to about 2 in 5 of what it
  was before the switch, unless the stamp price was changed in the contract
  (Calculated from the price per block).

**2. Select `gnosis-eez`** at a safe restart (step 6 of "Before the switch"):
`chain-profile: gnosis-eez`. Check the log for `using chain profile` with
`profile=gnosis-eez`, and expect the two warnings named in step 5.

**3. Confirmation depth.** The right `postage-confirmation-depth` for the EEZ
is not known yet. The measurement needs a test rollup that accepts the Swarm
contracts, which it does not yet ([#545](https://github.com/crtahlin/wasp/issues/545),
[#908](https://github.com/crtahlin/wasp/issues/908)). Until then, keep the
preset's value (6 in `gnosis-eez`, 4 otherwise) unless an announcement says
otherwise. The setting takes 1 to 64. Raising it delays when this node sees
stamp purchases and top-ups by one block per step (Code). Lowering it below
the chain's real reorganisation depth can make this node apply events from
blocks that are later replaced, and so disagree with its peers on which stamps
are valid (reasoned from the code and the setting's documentation, not
observed).

**4. Stamp TTL.** The TTL in the API uses the measured block time. It can jump
by about 11% between header reads when a slot is missed
([#556](https://github.com/crtahlin/wasp/issues/556), not built), so read it
over several minutes before acting on it. Calculated for today's chain: the
node reads a header every 10 blocks, 50 s at 5 s blocks; with one slot missed
only 9 blocks arrive in those 50 s, so the measured block time is 5.56 s
instead of 5 s.

### If block numbers did not continue

Gnosis has not said whether block numbers continue across the switch
(Assumption). This section is the recovery path if they start again from a
lower number.

**What you see (Code):**

- The error `the chain head is more than 64 blocks below the highest head
  seen; not playing until it is back (an owed reveal is still sent)`, and
  `bee_storageincentives_block_order_errors_total` rises.
- From the postage listener: `the block number the blockchain backend reports
  is more than 64 blocks below the block the batch store has synced to; waiting
  for it`, and `bee_postage_listener_block_order_errors_total` rises.
- At the next start, a refusal that begins `blockchain-rpc-endpoint reports
  block ... but the local batch store has already synced past it`.

A lagging RPC endpoint produces the same signs, and they then clear by
themselves: the node plays again from the round after the head is back
(`the chain head is back at the highest head seen; playing again from the next
round`) (Code).

**What to do:**

1. Compare `eth_blockNumber` and `eth_chainId` of your endpoint with a second
   endpoint you trust. If only yours is behind, fix or replace the endpoint,
   and do not use `--resync`.
2. If every endpoint shows the lower numbers, the chain was renumbered. Wait
   until `revealPending` is `false`. A reveal owed from before the switch is
   still sent across a step back (Code).
3. Restart once with `--resync`, and with `skip-postage-snapshot: true` for
   that start (reasons below). `--resync` rebuilds the postage batch store
   from the chain and clears the storage lottery's record of the highest head
   seen. It keeps the stored round data, which holds the commit keys an owed
   reveal needs. Remove both settings after that start.
4. If the node then keeps warning either `the active endpoint's pending nonce
   is below a nonce this node knows is used`, or `a pending transaction sits
   above a nonce no stored transaction uses`, start once with
   `transaction-reset-nonce-floor: true`, then remove that setting. `--resync`
   does not reset the nonce floor (Code). The reset also removes every pending
   transaction that sits above a nonce no stored transaction uses, marks the
   stored transactions from the first free nonce up so the node never sends
   them again, and sends one zero-value transfer to the node's own address at
   each removed nonce, so that pools drop the old transaction. It logs each
   removed transaction (`transaction-reset-nonce-floor: removed a pending
   transaction that cannot be mined on this chain`) and the counts
   (`transaction-reset-nonce-floor: looked for pending transactions above the
   first free nonce`); read those lines. On a chain whose state was kept, such
   as Gnosis by its own statement, expect none removed (Code,
   [#985](https://github.com/crtahlin/wasp/issues/985)). With the contract
   state kept, account nonces continue, so this is expected only if a warning
   appears (Assumption, reasoned from the code). The start-up refusal named
   above tells you to start once with `transaction-reset-nonce-floor` after
   any renumbering; this runbook follows the setting's own documentation
   instead, which asks for it only while a warning lasts, because a reset
   while the endpoint lags seeds the floor too low and can remove and replace
   live transactions, an owed reveal included. Every start with the setting
   logs a warning saying to remove it.

   Where you can, stop the node before the chain is replaced, so that it does
   not send old transactions into the new chain.

   A node on a build without
   [#985](https://github.com/crtahlin/wasp/issues/985) has no recovery inside
   the node for a pending transaction above such a gap: it keeps every later
   transaction above it, so none is mined. The only recovery there is to send a
   transaction from the node's key with another tool at each nonce of the gap,
   which also lets any pool that still holds the old transactions mine them.
   Deleting the state store instead loses the round data an owed reveal needs.

**This recovery has never been run.** Steps 3 and 4 are an assumption,
reasoned from the code, not run on any chain, and no test covers rebuilding
the batch store on a renumbered chain. Two open questions:

- **The embedded postage snapshot.** On network ID 1, `--resync` loads the
  postage snapshot built into wasp before it syncs from the chain (Code:
  `useEmbeddedSnapshot` is true when the store is rebuilt, unless
  `skip-postage-snapshot` is set). The snapshot's events carry block numbers
  of the old numbering. If the new numbers are lower, the batch store would
  again be ahead of the chain head after the rebuild, and the same refusal
  would follow (reasoned from the code, not run). That is why step 3 adds
  `skip-postage-snapshot: true`: the store is then rebuilt from the chain
  only, which takes longer and costs the RPC provider more log queries.
- **The postage stamp contract's deploy block.** Without the snapshot, the
  node syncs postage events from the contract's deploy block, which is also a
  block number of the old numbering. Whether the chain's history and events
  keep their old numbers after a renumbering is not known; if they do not,
  `postage-stamp-start-block` may need the new number (Assumption).

**Round data from before the renumbering**
([#933](https://github.com/crtahlin/wasp/issues/933),
`docs/experiments/stale-round-data/spec.md`):

- `--resync` keeps the stored round data. The node no longer uses it blindly.
  Before every commit it reads the contract's round anchor (the value a sample
  is taken against) at the round's first block. A stored sample taken against
  another anchor is not committed and is removed. A stored commit key carries
  the anchor it was made with; if that differs from the contract's, the key is
  removed only when none of its commit transactions is pending or mined and
  the contract reports no commit by this node's overlay in the round. The
  round is then committed with the stored sample of the round before, once
  that sample passes the same anchor check. This is reasoned from the
  contract and the code and checked on the local test chain:
  in three runs per build on 2026-12-16 and 2026-12-17, after a step back
  and a restart with `--resync`, `main` committed the sample from before the
  step back and revealed it, while this change removed the stale commit key,
  committed that round with a sample taken after the step back (which passed
  the anchor check) and never committed the stale sample; after a step back without a restart, `main` sent a commit of the
  stale sample and this change did not
  (`docs/experiments/stale-round-data/measurement.md`). The freeze itself
  was not reproduced there, and how often the anchor read fails on Gnosis
  endpoints has not been measured yet.
- What you see: the error `not committing: the stored sample was taken
  against a different round anchor than the contract's; round data from before
  a renumbering or step back of the chain causes this`, and the warnings `not
  committing: the round anchor of a sample from before a restart or step back
  could not be read`, `removed a stored commit key made against a different
  round anchor than the contract's for this round; ...` and `a stored commit
  key differs from the round's anchor, but ...; keeping the key`, each at most
  once per affected round, and `bee_storageincentives_stale_round_data_total`
  by kind. Nothing to do.
- Upgrade at least 11 rounds (about 2.3 hours at 152 blocks of 5 s) before a
  planned switch, so that every stored commit key with a mined reveal carries
  its anchor. Keys of rounds whose reveal was missed can still be without one.
- After the restart, a stale key in a round whose commit phase the node
  missed (it started after that phase) can still cost failing reveal attempts
  and their fees in that round, never a freeze.
- After a history replacement (the blocks after some point replaced by
  others), start once with `transaction-reset-nonce-floor`, as step 4 says:
  without it, every new transaction, commits included, waits behind the gap
  between the nonce floor and the account's real nonce.

### If Swarm deploys new contracts at the switch

Not announced (Assumption). If the new contracts use another round length:

- A node that states 152 (every preset except `ethereum` does) refuses to start
  on a chain whose contracts disagree, and a running node stops playing with
  `the contracts' round structure disagrees with the node's` (Code). Set
  `redistribution-blocks-per-round` to the new length, or to `auto` to learn it
  from the contracts. `auto` plays only after two round changes agree, up to
  two rounds after start (Code).
- wasp cannot switch to a new contract set at a declared block yet
  ([#914](https://github.com/crtahlin/wasp/issues/914), not built). The new
  addresses can only be set with a restart after the switch, as in Part 2.

### What this looked like on a local test chain

Measured on 2026-12-15, once, on the local test chain
(`docs/agent-playbooks/local-test-chain.md`): two wasp nodes built from `main`
at `0035efe1a`, 152-block rounds, both configured with `block-time: 5`. The
chain ran at 5 s blocks until block 608 (the first block of round 4) and was
then switched to 2 s blocks while everything kept running. One run is not a
measurement of how often anything happens; it shows the sequence of signs.

The nodes kept `block-time: 5` through the switch. So the run tested the path
of an operator who did not follow step 2 of "Before the switch", followed by
the refusal and the recovery. A node that followed every step from the start
(no `block-time` before the switch) was not run.

- Both nodes committed, revealed and, where they won, claimed in every round
  from round 3 to round 8, before and after the switch, with no reverted
  transaction.
- With `block-time: 5` at 2 s blocks, the nodes noticed each new phase 4 to 8
  blocks after it began, against 0 to 3 blocks before the switch.
  `bee_eth_backend_average_block_time_seconds` read 2 within one round.
- 11 minutes after the switch both nodes logged `the chain's observed block
  time differs from the block-time setting, which is used because it is set
  explicitly` with `observed=2s` and `configured=5s`.
- At a moment when `revealPending` was `false`, one node was restarted without
  `block-time`, and the other with a file profile based on `gnosis-eez` and
  `block-time: 5` still set. The second refused to start with `chain check
  block-time: block-time is set to 5s, but the chain's mean block time over
  blocks 900 to 1000 is 2s, more than block-time.refuse-factor 2 times off;
  remove block-time to use the measured block time, or correct it`. After
  `block-time` was removed it started.
- After the restart, the node on the `gnosis-eez` profile noticed each phase 0
  blocks late in rounds 7 and 8 (phase check every block), and the node with
  the default profile 0 to 4 blocks late (every 5 blocks). Both played rounds
  7 and 8.
- About 12 minutes after the restart, the node without `block-time` on the
  default profile logged `the chain's observed block time differs from the
  default for this network; the observed value is used` (`observed=2s`,
  `default=5s`). The node on the `gnosis-eez` based profile did not.
- A stop during round 9's reveal phase waited for the reveal with `stop waits
  for the storage-lottery reveal`.

The local chain has no reorganisations, no missed slots and samples that take
well under a second, so it says nothing about sample time or confirmation
depth on the real EEZ.

## Part 2: moving a node to another chain

A Swarm network runs on one chain. Moving one node to another chain while the
rest of the network stays is a network decision, not a node decision, and a
node with network ID 1 on a chain other than Gnosis logs a warning that says so
(Code). This part is for a network that moves as a whole, or for a test network
on a chain of your own.

**Before the move:**

1. **Recover what you can from the old chain.** Stake stays in the old chain's
   Staking contract. The node can reach that contract only while it is
   configured for the old chain. `GET /stake/withdrawable` shows the part of
   the stake the contract lets the node withdraw now, and
   `DELETE /stake/withdrawable` withdraws it.
   The whole stake can be taken out with `DELETE /stake` only after the
   contract is paused by its administrators (Code). Stake in older, retired
   Staking contracts on the same chain is listed by `GET /stake/legacy` (see
   [the stake-recovery spec](../experiments/stake-recovery/spec.md)).
2. **Wait for an owed reveal.** Move only when `revealPending` is `false`.

**Configure the new chain.** Write a file profile and select it with
`chain-profile: /path/to/profile.yaml`. Start from a preset with `base:`, so
that every key you leave out takes that preset's value. A file without `base`
must give at least `chain-id`, `block-time.fallback`, `randomness`, the postage
stamp, redistribution and staking contracts, the postage stamp's deploy block,
and the token address. An unknown or misspelt key refuses the start
([spec, section 2](../experiments/chain-profile/spec.md)).

The `ethereum` preset is a useful base for a chain that is not Gnosis: it has
no contract addresses, so the node refuses to start until you give them, it
learns the round length from the contracts (`auto`), and its postage snapshot
is off (Code). Give every value in angle brackets:

```yaml
base: ethereum
chain-id: <the chain's ID>
block-time:
  fallback: <the chain's block time, such as 2s>
contracts:
  postage-stamp:
    address: "<postage stamp contract>"
    deploy-block: <block the postage stamp contract was deployed in>
  redistribution:
    address: "<redistribution contract>"
  staking:
    address: "<staking contract>"
tokens:
  swarm:
    address: "<BZZ token on that chain>"
postage:
  snapshot: off
```

At every start with this base, expect two warnings (Code). `chain profile
values are proposals that have not been measured on the chain yet (#908)`
comes from the preset's `proposed` status. `chain profile values not applied
by this build` lists values this build does not use yet, such as
`transactions.monitor-poll`, and can list the token names and funding hint,
which this build still takes from the chain ID (#904). Both are expected.

What each part needs:

- **Contracts.** At start the node checks that each contract has code with
  every function it calls, and that the contracts and the token name each
  other. A wrong address refuses the start with an error that starts `chain
  check contracts:` or `chain check contract-links:` (Code). Settings that
  already exist, such as `postage-stamp-address` and `staking-address`,
  override the profile, and the node logs each override once (Code).
- **Round length.** If the deployment's round length is not 152, set
  `storage-incentives.blocks-per-round` in the profile, or
  `redistribution-blocks-per-round`, to the length or to `auto`. The
  `ethereum` preset already uses `auto` (Code).
- **Postage snapshot off.** The embedded postage snapshot holds Gnosis
  postage events only, and this build chooses it by network ID, not by chain
  ID (Code; [#904](https://github.com/crtahlin/wasp/issues/904) will tie it to
  the chain ID). Set `postage.snapshot: off` in the profile or
  `skip-postage-snapshot: true`, or a node with network ID 1 loads Gnosis
  batch data on the new chain.
- **RPC endpoints and their log limits.** Set `blockchain-rpc-endpoint` to at
  least two endpoints of the new chain. The node checks each endpoint's chain
  ID against the profile (Code). Providers limit how many blocks one
  `eth_getLogs` request may cover. Set `postage-sync-block-range` (default
  5,000 blocks) at or below your provider's limit. After a failed request the
  page halves, down to 100 blocks, and it doubles again after three pages,
  up to this setting. A setting above the limit still makes progress, but it
  fails again every few pages and slows the catch-up (Code;
  [#896](https://github.com/crtahlin/wasp/issues/896) and
  [#583](https://github.com/crtahlin/wasp/issues/583) are open).
- **Block time.** Leave `block-time` unset unless you have a reason; the
  profile's `block-time.fallback` is used until the first measurement.
- **Wallet in the new chain's gas token.** After the start, read
  `minimumGasFunds` in `GET /redistributionstate` and fund the wallet above it
  (Code). Fund it with the new chain's native token, which pays the gas. The
  message the node logs when no endpoint connects still names xDAI and
  SepoliaETH whatever the chain ([#904](https://github.com/crtahlin/wasp/issues/904));
  it is text only.
- **Stake on the new chain.** Deposit with `POST /stake/{amount}`. The
  contract accepts a commit only two rounds after the stake was last changed
  (Stated by the contracts: `MustStake2Rounds`). After a stake change, the node
  checks that the overlay staked for its address is its own; if not, it logs
  `the overlay staked in the staking contract is not this node's; not playing`
  (Code).

**After the move,** watch the node with Part 3. `chain checks passed` at start
lists every check that ran, and lists as `not_read` those whose reads failed
(Code).

## Part 3: what to watch

The metrics are on the node's `/metrics` endpoint. The API fields are on the
node's API. `GET /chain` answers from memory, without a call to the RPC
endpoint, and from the moment the API server starts, so it can be polled while
the node restarts (Code).

**Table: what to watch through a chain switch**

| Metric or API field | Normal | Needs action | Action |
|---|---|---|---|
| `blockTime.source` and `blockTime.inUseSeconds` in `GET /chain` | `measured`, about 5 on Gnosis today and about 2 after the switch | `explicit` with 5 after the switch | Remove `block-time` (Part 1, step 2), restart at a safe moment |
| `round.source`, `round.confirmedAtBlock` and `round.stopped` in `GET /chain` | `stated`, `confirmedAtBlock` rising at every agreeing round check, `stopped` `false` | `stopped` `true`, or `lastMismatchRound` set | "If Swarm deploys new contracts at the switch" |
| `lottery.activeRedistributionVersion` and `lottery.nextSwitchRound` in `GET /chain` | On Gnosis, 0 and 329983 before round 329983, then 1 and `null` | Version 0 after round 329983, or a `nextSwitchRound` you did not expect | Check "Which wasp version" and the chain profile's redistribution versions |
| `checks.failures` in `GET /chain` | The same numbers as `bee_chain_check_failures_total` below | As in that row | As in that row |
| `blockOrder.stepBack` in `GET /chain` | `none` | `unconfirmed` or `confirmed` | "If block numbers did not continue" |
| `bee_eth_backend_average_block_time_seconds` | Near the chain's block time: about 5 on Gnosis today, about 2 after the switch | Stays near 5 for more than a few minutes after the switch | Check that the endpoints follow the new chain. This value is measured even with an explicit `block-time`, so compare it with your setting. The metric is the window value: it shows the configured value while nothing is measured, and it is missing when more than one RPC endpoint is configured ([#1024](https://github.com/crtahlin/wasp/issues/1024)). `blockTime` in `GET /chain` replaces it for this check (Code) |
| Warning `the chain's observed block time differs from the block-time setting` | Absent | Present | Remove `block-time` (Part 1, step 2), restart at a safe moment |
| Warning `the chain's observed block time differs from the default for this network; the observed value is used` | Absent before the switch; once, about 10 minutes after the switch, on a node without `block-time` on the `gnosis` profile | Nothing: it is expected and harmless | Select `gnosis-eez` at a safe restart; the warning then stops |
| `lastPlayedRound` in `GET /redistributionstate` | Advances in rounds in which the node is selected | Does not advance for several selected rounds | Check `lastSampleDurationSeconds`, funds and the log for the reason |
| `lastSampleDurationSeconds` in `GET /redistributionstate` | Below 80% of the sampling budget: 448 s at 5 s blocks, 179 s at 2 s blocks (Calculated) | Above it, or the warning `the reserve sample took more than storage-incentives.sample-budget-warning` | Part 1, step 3 |
| `hasSufficientFunds` and `minimumGasFunds` in `GET /redistributionstate` | `true` | `false` | Fund the wallet with the chain's native token |
| `revealPending` and `safeToRestartAfterBlock` in `GET /redistributionstate` | `false` most of the time | `true` when you want to restart | Wait until the block after `safeToRestartAfterBlock` |
| `phase` and `round` in `GET /redistributionstate` | Change with the chain; a round of 152 blocks takes about 5.1 minutes at 2 s blocks (Calculated) | A phase that lasts much longer than its block count times the block time | Check the endpoints and the block time |
| `batchTTL` in `GET /stamps` | About 2 in 5 of its value before the switch, unless the stamp price changes (Calculated) | Unchanged after the switch | The node uses an explicit `block-time`: remove it |
| `chainTip` and `block` in `GET /chainstate` | `block` close behind `chainTip` | `block` stops moving while `chainTip` moves | Check the postage listener's errors and the endpoints' log limits (Part 2) |
| `bee_chain_check_failures_total{check}` | 0 for every check; `check="block-continuity"` rising at the switch together with `bee_storageincentives_block_forward_jumps_total` is an expected forward jump | Above 0 for any other label, or `block-continuity` rising with `bee_storageincentives_block_order_errors_total` (a step back) | The `check` label names the check; the log has the error. For a step back, "If block numbers did not continue". `checks.failures` in `GET /chain` has the same numbers, and `checks.atStart` the outcome of each check at start |
| `bee_storageincentives_round_structure_mismatch_total` | 0 | Above 0 | The contracts' round length differs from the node's; see "If Swarm deploys new contracts at the switch" |
| `bee_storageincentives_round_check_failures_total` | 0, or rising slowly | Rising every round | The endpoint cannot answer calls at past blocks; add an endpoint that can |
| `bee_storageincentives_block_order_errors_total` and `bee_postage_listener_block_order_errors_total` | 0 | Above 0 | "If block numbers did not continue" |
| `bee_storageincentives_block_forward_jumps_total` | 0; rising at the switch is expected | Rising again later, away from the switch | Compare the endpoints' heads; an endpoint that reports a head far ahead is wrong |
| `bee_transaction_nonce_below_floor_total` | 0 | Rising for longer than a few minutes | An endpoint is behind; if it lasts after a chain reset, use `transaction-reset-nonce-floor` once |
| `bee_storageincentives_round_mismatch_total` | 0 | Above 0 | The node's round and the contract's differ by more than one before a commit; check the block time and the endpoints |

Generated with help of AI.
