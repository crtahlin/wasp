# Contract set switch: measurements on the local test chain

Issue: [#1029](https://github.com/crtahlin/wasp/issues/1029), work item
914-E of the [contract set switch spec](spec.md) (section "Measurement",
conditions M1 to M10, and "Corrections after implementation").

Status: measured on 2026-12-23. Four defects found, none in the switch
of lottery transactions itself: D1 and D2 in the recovery of the old stake
(M2), D3 after a fall in round numbers on a young chain (M5), and D4, a
node killed with SIGKILL loses reserve entries, which froze its healthy
neighbour once (M8b); see "Defects and surprises". M2 and M8 were stopped
after their defect; M5 at the spec's block was stopped and measured again
as a variant that avoids D3. M3, M4, M9 and M10 were not run (they need
#1027, the postage switch, which is not implemented).

**How claims are labelled.** **Measured**: read from a run on the local
test chain on 2026-12-23 (chain scan `txs.tsv`, node logs, the proxy
record of every transaction a node sent, node API answers, or the node's
state store read after the run). **Calculated**: arithmetic on measured or
code values. **Code**: read in source at `771ed5a70`. **Inference**:
reasoned from code and measurements, not observed directly.

## Pass rules, written before the first run

Each condition runs at least three times (AGENTS.md rule 7). A run that is
not valid for a reason outside the condition (for example a node that was
not ready before the deposit round) is replaced and the reason recorded; it
is not counted as a pass or a failure. Every run starts from a fresh chain
and fresh nodes, so node state is the same at the start of every run of a
condition: two staked nodes (100 BZZ each on the first staking contract),
one batch, the same upload size, both reserves at least half full.

Terms: `S` is the switch round (a staking switch at a round), `B` the switch
block and `R1 = B / L1` the first round of the new round length. "Set 1" is
the first deployment (`redistribution`, `staking`), "set 2" the second
contract set of the harness (`redistribution_2`, and `staking_2` when the
condition switches staking).

A transaction is placed in a round by the contract it was sent to, with
that contract's round length (`txs.tsv` of the harness). "Wrong contract"
means a commit, reveal or claim for a round sent to a Redistribution that
is not the one of that round's set.

| # | Condition | Pass, for every run |
|---|---|---|
| M1 | staking switch at `S`; both nodes deposit 100 BZZ on `staking_2` with `POST /stake/{amount}?version=1` in the first half of round `S-4` | each node has a successful commit and reveal in `S-1` on set 1 and in `S` on set 2; no lottery transaction to a wrong contract; no reverted lottery transaction from `S-1` to `S+2`; no freeze |
| M2 | staking switch at `S`, no deposit; after `S+2`, `pause staking_1`, then `POST /stake/legacy/profile-staking-v0?mode=migrate` on each node | no commit sent from `S` to `S+2` (proxy record and chain); no reverted lottery transaction; the warning `staking switch coming` logged, at most once per round per node, from `S-4`; the migrate takes the stake out of `staking_1`; where it lands is recorded (see M2 below for the expectation on a chain without compiled-in staking entries) |
| M5 | round length 76 to 152 at `B`, a multiple of 152, round numbers fall; set 2 shares `staking` (playable since #1042) | each node commits and reveals in the last old round and in `R1`, on the right contract; no reveal sent to set 1 after `B`; no reverted lottery transaction; old rounds removed from the node's round data by the purge where that can be observed within the run (see M5 below) |
| M6 | round length 152 to 76 at `B`, round numbers rise | as M5, and each node's sample for `R1` starts at or after block `B - 38` (from the node's "produced sample" timing, see M6 below) |
| M7 | staking switch together with 76 to 152 at one `from-block`; deposit on `staking_2` with `version=1` early enough for `R1` counted in 152-block rounds | as M1 at `R1`: commit and reveal in the last old round on set 1 and in `R1` on set 2 |
| M8a | staking switch: a node is stopped after its commit in `S-1` mined and started again inside the reveal phase of `S-1` | that node's reveal of `S-1` is mined on set 1 within that reveal phase; it commits in `S` on set 2 (deposit as in M1) |
| M8b | round length 76 to 152: as M8a for the last old round | the reveal of the last old round on set 1; a commit in `R1` on set 2 |

Negative result (any of these in any run, spec "Measurement"): a lottery
transaction to a contract not of its round's set; a missed reveal after a
commit; a freeze on either node; an automatic transfer of BZZ; a sample for
`R1` started outside its window.

M3, M4, M9 and M10 need the postage versions of #1027, which is not
implemented; they are not run (see "Skipped").

Two changes to the plan were made after runs had started, both recorded
where they apply: M8 runs stop the node with SIGKILL instead of SIGTERM
(M8a run 1 showed that a graceful stop sends the owed reveal itself), and
M5, M7 and M8b were also run with the lottery switched off on both nodes
until block 860 (M5 at `B` = 1064 showed defect D3).

## Setup

| Item | Value |
|---|---|
| wasp | `771ed5a70` (`origin/main` with #1025, #1026, #1041 and #1042), built with `make binary REACHABILITY_OVERRIDE_PUBLIC=true`; binary SHA-256 prefix `803adac87a2eb201` |
| chain | anvil 1.5.1, 1 s blocks, chain ID 12345; contracts from `ethersphere/bee-localchain:0.9.4` (storage-incentives `169795d6`), set 2's Redistribution at v0.9.5 (`86242daa`) |
| nodes | 2 (`n1`, `n2`), one neighbourhood, `reserve-capacity` 4096, 10 MB uploaded through `n1`, 100 BZZ staked on set 1's staking contract |
| harness | `scripts/localchain` at `771ed5a70`, run from a copy; one chain at a time; every run ended with `down` |
| checks | `txs.tsv` (every transaction to a Redistribution contract, with its contract and status), the proxy record of every transaction each node sent (`proxy/nX.log`), node logs at debug level for `node/storageincentives`, `poll.jsonl` (`isFrozen`), and the node's `redistribution_state` read from its state store after `down` |

How the time of a sample was placed (M5, M6): the proxy records each
`currentRoundAnchor()` call at `latest` with its wall time; the header
recorder gives the highest block seen at that time (it trails the chain by
under one block). The "produced sample" log line is placed the same way.
The two were at most one block apart in every run (measured; the sampler
itself reported 31 to 119 ms per sample over all runs).

## Results

### M1: staking switch with a deposit in `S-4`

`L` = 76; run 1 `S` = 14, runs 2 and 3 `S` = 10 (run 1 was also used to
learn when the nodes are ready: block 250 to 252, round 3, in every run,
measured). Each node deposited 100 BZZ on `staking_2` with
`POST /stake/1000000000000000000?version=1` at phase block 5 of round
`S-4` (measured: the head when the request was sent, 765 in run 1, 461 in
runs 2 and 3).

| Run | `S` | Commit and reveal in `S-1` on set 1 | Commit and reveal in `S` on set 2 | Wrong contract | Reverted | Frozen polls | Outcome |
|---|---|---|---|---|---|---|---|
| 1 | 14 | both | both | 0 | 0 | 0 | pass |
| 2 | 10 | both | both | 0 | 0 | 0 | pass |
| 3 | 10 | both | both | 0 | 0 | 0 | pass |

Spread: none; every run passed every rule. Further, measured in all three
runs: claims of `S` and later went to set 2 and succeeded (run 1: `S` to
`S+2`; runs 2 and 3: `S` to `S+2`); every node played every round from 4
to the end of the run (`summary.md`); the only transaction to a staking
contract was the deposit itself (`staking_2.manageStake`, one per node), so
no BZZ moved without a request; the warning `staking switch coming` was
logged once per node, in round `S-4`, before the deposit, and named
`earliest_round` = `S` (the correction "earliest playable round is never
before the switch round").

### M2: staking switch, no deposit, then recovery of the old stake

`L` = 76, `S` = 10. Stopped after two runs because of defects D1 and D2
(below); the instruction for this measurement is to stop a condition that
shows a defect.

| Run | Commits sent from `S` | Reverted | Switch warning (rounds) | Error per round from `S` | Migrate answer | Stake after |
|---|---|---|---|---|---|---|
| 1 | 0 | 0 | 6, 7, 8, 9 (once each, both nodes) | play check `NotStaked()`, for rounds 10 to 14 (each in the claim phase before the round) | HTTP 400, "redeposit: staking version 1 ... give the version explicitly with the version parameter" | `staking_1`: 0; `staking_2`: 0; entry phase `withdrawn` (the 100 BZZ went to the wallet, inference) |
| 2 | 0 | 0 | 6, 7, 8, 9 | the same | the same | the same |

Measured, both runs: the proxy record shows no commit sent to either
Redistribution from round `S` on, and no reverted lottery transaction.
From `S` the node logs, once per round, `phase failed` at error level with
the play check's `NotStaked()` revert; the `staking switch coming` warning
stops at `S-1`. The spec's M2 rule asks for "one warning per round"; the
node gives one warning per round before `S` and one error line per round
from `S` (code: `stakeSwitchWarner` warns only before the switch,
`pkg/node/stakingversions.go`). This is a difference from the spec text,
not a defect: nothing is sent and the operator is told every round.

After `pause staking_1` (block 991), `GET /stake/legacy` listed
`profile-staking-v0` as paused with 100 BZZ recoverable. The migrate call
sent `migrateStake()` on `staking_1` (proxy record, one per node), the
stake left `staking_1` (`recoverableStake` 0 afterwards), and the
redeposit was refused: `staking_2` is the current round's version but
comes from a profile entry beyond the compiled-in list, and on chain 12345
there is none, so the spec's trust rule (section 2.3, K9) keeps it from
receiving a deposit without an explicit version. The refusal itself is
the designed behaviour. So the spec's M2 rule "lands in the new staking"
cannot hold on a chain without compiled-in staking entries; the stake
lands in the wallet, and the operator deposits it with
`POST /stake/{amount}?version=1`. What is wrong is how the API reports it:
see D1 and D2.

### M5: round length 76 to 152 at `B` = 1064, round numbers fall

`R1` = 7 (1064 / 152); the last old round is 13 (1064 / 76 - 1).

**At `B` = 1064 with the nodes playing from round 4 (the spec's setup):
fails, defect D3.** Two runs, stopped after the reproduction.

| Run | Last old round 13 | `R1` = 7 and later | Reverted | Outcome |
|---|---|---|---|---|
| 1 | commit and reveal on set 1, both nodes | no commit in rounds 7 to 12 on either node; each logs "not playing the round: its number is also a round of the other round length" for each of them | 0 | fail (D3) |
| 2 | the same | no commit in rounds 7 to 9 (end of run) | 0 | fail (D3) |

**Variant M5v: the same switch, with both nodes' lottery switched off
(`PATCH /redistributionstate`) from the moment they are ready until block
860, so they store round data only for rounds 11 to 13.** The new numbers
7 to 10 then hold no stored old round. This variant measures what the
switch does when D3 does not apply.

| Run | Rounds 12 and 13 on set 1 | `R1` = 7 on set 2 | Rounds 8, 9 on set 2 | Wrong contract | Reverted | Sample for `R1` read its anchor at | Outcome |
|---|---|---|---|---|---|---|---|
| 1 | commit, reveal, both | commit, reveal, both | commit, reveal, both | 0 | 0 | `B-37` (n1), `B-36` (n2) | pass |
| 2 | commit, reveal, both | commit, reveal, both | commit, reveal, both | 0 | 0 | `B-37` (n1), `B-36` (n2) | pass |
| 3 | commit, reveal, both | commit, reveal, both | commit, reveal, both | 0 | 0 | `B-37` (n1), `B-36` (n2) | pass |

Spread: none; the sample for `R1` started between `B-37` and `B-36` in
every run, inside the window that starts at `B-38` (for a rise in length
the window is the old claim phase, spec section 4.5).

Measured in each pass: no reveal went to set 1 after `B` (all set 1
reveals are in rounds 12 and 13); the stored round data after the run has
the new rounds with `RoundLength` 152 and the old rounds without the field
(the bytes rule of spec section 4.3).

The purge of old rounds by first block could not be observed in M5 or
M5v. After `B` the purge keeps every round whose first block is less than
10 rounds of the current length (1520 blocks) before the current round's
first block (code: `purgeStaleRoundData`). The oldest stored old round
(first block 836 in M5v, 304 in M5) is therefore deleted only in the first
152-block round that starts after block 2356 (M5v) or 1824 (M5)
(calculated), after the runs ended. M6 shows the purge.

### M6: round length 152 to 76 at `B` = 1064, round numbers rise

`R1` = 14 (1064 / 76); the last old round is 6.

| Run | Round 6 on set 1 | `R1` = 14 and 15, 16 on set 2 | Wrong contract | Reverted | Sample for `R1` | Old rounds purged | Outcome |
|---|---|---|---|---|---|---|---|
| 1 | commit, reveal, both | commit, reveal, both | 0 | 0 | waited from `B-76`, produced at `B-38` (both) | round 3 deleted, rounds 4 to 6 kept | pass |
| 2 | commit, reveal, both | commit, reveal, both | 0 | 0 | waited from `B-76`, produced at `B-38` (both) | round 3 deleted, rounds 4 to 6 kept | pass |
| 3 | commit, reveal, both | commit, reveal, both | 0 | 0 | waited from `B-76`, produced at `B-38` (both) | round 3 deleted, rounds 4 to 6 kept | pass |

Spread: none. Measured: each node logged "the next round starts a new
round length; the play check and the sample wait for its contract's claim
phase" with
`from_block` 1026 at block 988 (the start of the old claim phase, `B-76`),
and produced the sample for `R1` at block 1026, `B-38`, the start of the
window (spec section 4.5: `B - min(L0, L1)/2`). The one anchor read at
block 988 in each run is made by the node that won round 6's claim (`n2`
in run 1, `n1` in runs 2 and 3), at its claim, not for the sample; the
other node has none. The purge: after
the run, the stored rounds were 4, 5, 6 (no `RoundLength`) and 14 to 17
(`RoundLength` 76); round 3, which both nodes had played, was gone. The
purge threshold at the last round is 1292 - 760 = 532 (calculated), and
round 3's first block is 456 (< 532, deleted), round 4's 608 (kept), so
the purge orders old and new rounds by first block as specified.

### M7: staking switch with 76 to 152 at `B` = 1064

Run only as the variant with the lottery off until block 860 (inference
from M5: D3 would otherwise block `R1`). Both nodes deposited on
`staking_2` with `version=1` with the head at block 460, phase block 4 of
round 3 in 152-block numbering, which is `R1 - 4` counted in the new
epoch's rounds.

| Run | Rounds 12, 13 on set 1 | `R1` = 7, 8, 9 on set 2 | Wrong contract | Reverted | Outcome |
|---|---|---|---|---|---|
| 1 | commit, reveal, both | commit, reveal, both | 0 | 0 | pass |
| 2 | commit, reveal, both | commit, reveal, both | 0 | 0 | pass |
| 3 | commit, reveal, both | commit, reveal, both | 0 | 0 | pass |

Spread: none. In each run the only staking transaction was the deposit
(`staking_2.manageStake`, one per node), and no freeze was polled.

### M8a: restart inside the reveal phase of `S-1`, staking switch

`L` = 76, `S` = 10, deposit as in M1. `n1` is stopped once its commit for
round 9 is mined and started at the first block after the start of round
9's reveal phase (block 703).

Run 1 stopped `n1` with SIGTERM, as `localchain.sh node stop` does. The
node then logged "stop waits for the storage-lottery reveal", sent its
reveal of round 9 itself in the reveal phase and stopped only after it was
mined ("stop: storage-lottery reveal mined, stopping"), so no reveal was
owed at the restart (measured). That run passed every rule but did not
test the restart path, so it is recorded here and not counted. The counted
runs stop `n1` with SIGKILL (`kill -KILL`, written to `faults.log`).

| Run | Stop | `n1` commit of 9 mined / killed at | Started at | Reveal of 9 (set 1) mined at | Commit in `S` = 10 on set 2 | Outcome |
|---|---|---|---|---|---|---|
| graceful | SIGTERM | 687 / stopped 705 | 705 | sent by the stopping node | yes | not counted |
| 1 | SIGKILL | 688 / 688 | 704 | 705 ("revealing early after a restart") | 761 | pass |
| 2 | SIGKILL | 687 / 687 | 704 | 705 ("revealing early after a restart") | 762 | pass |

No third SIGKILL run: M8 was stopped after M8b run 2 showed a freeze
(D4). Both counted runs also had: no wrong-contract and no reverted
lottery transaction, `n1`'s sample for `S` taken at `B-36`, inside its
window, and the warning "start-up stake update on the next staking version
not sent: its switch point is 4 rounds away or less" at the restart (the
correction for start-up updates).

### M8b: restart inside the reveal phase of the last old round, 76 to 152

Run only as the variant with the lottery off until block 860 (D3), with
SIGKILL. `n1` is killed once its commit for round 13 is mined and started
at the first block after 1007, the start of round 13's reveal phase.

| Run | Commit of 13 mined / killed at | Started at | Reveal of 13 (set 1) mined at | Commit in `R1` = 7 on set 2 | Outcome |
|---|---|---|---|---|---|
| 1 | 989 / 989 | 1008 | 1009 ("revealing early after a restart") | 1065 | pass |
| 2 | 989 / 989 | 1008 | 1009 ("revealing early after a restart") | 1066 | **fail: `n2` frozen** (D4) |

Run 2 did everything the switch asks for: the owed reveal of round 13 on
set 1 at block 1009, both nodes' commits and reveals in `R1` = 7 on set 2,
no wrong-contract and no reverted transaction. But the two nodes revealed
different reserve sample hashes in round 7 (`n1` `0xc47514b2...` at block
1106, `n2` `0x71ba90c4...` at block 1104), the truth of `n1`'s claim at
block 1141 was `n1`'s hash, and `n2`, the node that was never restarted,
was frozen from then on (`isFrozen` true in every poll from block 1144;
its play checks for rounds 8 and 9 reverted `MustStake2Rounds()`). The
likely cause is D4 (inference): `n1` lost reserve entries when it was
killed; the number of reserve entries each sampler read for round 7
(2763 on `n1`, 2786 on `n2`) is the one difference between the two
nodes' sample inputs that the logs show. This is a negative result under the spec's rules,
and M8 was stopped there. In every other run of this measurement (20 runs,
5 to 13 rounds each in which both nodes revealed) the two nodes' reveal
hashes agreed in every round (measured).

## Defects and surprises

### D1: a migrate whose redeposit is refused answers 400 although the stake already left

Measured in M2 runs 1 and 2, both nodes. `POST
/stake/legacy/profile-staking-v0?mode=migrate` sent `migrateStake()` on the
paused `staking_1` (proxy record), the stake left `staking_1`
(`recoverableStake` 0, `GET /stake` version 0 at 0), and `GET
/stake/legacy/profile-staking-v0` then answered `"phase":"withdrawn"`
with `"amount":"1000000000000000000"`. The wallet balance read in run 2
fits the 100 BZZ having come back to the wallet (inference: no balance was
read before the migrate). The answer to the migrate request itself
was `{"code":400,"message":"redeposit: staking version 1 (...) is the
current round's version but comes from a profile entry beyond the
compiled-in list, so no deposit goes to it without asking; give the
version explicitly with the version parameter"}`.

Two things are wrong with that answer. A 400 says the request was refused,
but half of it was carried out, and the answer does not say that the
withdrawal transaction was sent or how much was recovered (code:
`legacyStakeRecoverHandler` in `pkg/api/staking.go` writes only the error
when `refusedStakeRecovery(err)` holds, and drops `res.WithdrawTx` and
`res.Recovered`). And the message asks for a `version` parameter that this
endpoint does not take (code: the handler reads only `mode`). The
operator's actual next step is `POST /stake/{amount}?version=1`.

Who it reaches (inference): any chain where the deposit target is not
trusted for an automatic deposit, which is every local or custom chain,
and on Gnosis Chain or Sepolia a staking version that only a profile file
adds. Funds are not lost: they are in the wallet.

### D2: after D1, a withdraw of the same entry tries the redeposit again

Measured in M2 run 2, both nodes: after the refused migrate, `POST
/stake/legacy/profile-staking-v0?mode=withdraw` answered the same 400
("redeposit: ...") and sent no transaction. Code:
`legacyStakeService.Recover` (`pkg/storageincentives/staking/legacy.go`)
skips step one when the stored phase is `withdrawn` and then runs step two,
the redeposit, whatever the mode. So an entry left in `withdrawn` can
never be closed as a withdrawal; it answers 400 on every call. The step-two
code is from 2026-09-10 (stake recovery, `git blame`). Inference: before
#1025 a redeposit into the single staking contract failed only for gas or
a freeze, so the state was hard to reach; the trust refusal of #1025 makes
it the normal outcome of a migrate on a chain without compiled-in staking
entries.

### D3: after a fall in round numbers, stored old rounds with the same numbers block play

Measured in M5 runs 1 and 2, both nodes, 76 to 152 at block 1064. The
nodes had played rounds 4 to 13 under 76-block rounds. From `B` the new
rounds are numbered 7, 8, ... and the stored old rounds 7 to 13 still hold
commit keys, so the node refused to play each new round with "not playing
the round: its number is also a round of the other round length, and the
node does not overwrite that round's data" (the collision guard of spec
section 4.3, test `TestRoundKeyCollisionAcrossEpochs`). No commit was sent
in rounds 7 to 12 (run 1, to the end of the run).

In the same rounds each node ran its claim-phase winner check, six tries
per round, each reverting `NotClaimPhase()`, with no transaction sent.
Code: `handleClaim` (`pkg/storageincentives/agent.go`) reads
`HasRevealed(round)` and the round's contract by round number alone, so
for new round 7 it finds old round 7's reveal and its contract. Inference
that the check went to set 1: at block 1143 (the first try in run 1) set
1's phase is commit (1143 mod 76 = 3), where `isWinner` reverts
`NotClaimPhase()`, while set 2 is in its claim phase (1143 mod 152 = 79)
and would revert `NoReveals()` (code: `isWinner` and `currentPhaseClaim` of
the v0.9.5 source the harness pins). The proxy does not record `isWinner`
calls, so the target itself was not observed.

Why the spec expected this not to happen: section 4.3 says such a
collision "can happen only after the new numbering has climbed back to a
stored old round (about 198,000 rounds, years, in the example) while that
old round was kept, which only an owed round is". That is false: the purge
keeps every round, owed or not, whose first block is within 10 rounds of
the current round length (code: `purgeStaleRoundData`), and the guard
counts any stored round with a commit key, revealed or not. With a fall
from `L0` to `L1` at `B`, the new round `B / L1` collides with a kept old
round when `B / L1 >= (B - 10 L1) / L0`, that is when
`B <= 10 L1^2 / (L1 - L0)` (calculated): 3040 blocks for 76 to 152, 6333
for 152 to 380. On Gnosis Chain (`B` about 50 million) it cannot happen;
on a young test chain or a new local chain it does, and every new round
whose number is still held by a kept old round is lost.

Not labelled `affects-upstream`: Bee has no round schedule.

### D4: a node killed with SIGKILL loses reserve index entries, and a peer is frozen for it

Measured in all four SIGKILL runs (M8a runs 1 and 2, M8b runs 1 and 2):
before the kill, `n1`'s reserve sampler iterated 2786 entries per sample,
the same as `n2`; after the restart it iterated 2761 to 2765 in every
sample to the end of the run (`TotalIterated` and `ChunkBinScanned` in
"reserve sampler finished", `ChunkLoadFailed` 0), while `n2` stayed at
2786. The graceful restart of M8a's first run lost nothing (2786 before
and after). At the restart the node logged its index store's write-ahead
log replay ("stopped reading at offset ... replayed ... keys") and
"localstore sharky .DIRTY file exists: starting recovery due to previous
dirty exit", and its recovery logged no corrupted chunk, so the entries
were not removed by the recovery (code: `validateAndAddLocations` in
`pkg/storer/recover.go` logs every entry it removes).

In three of the four runs the missing entries did not change the sample,
and the reveal hashes agreed. In M8b run 2 they did: `n1`'s sample for
round 7 differed from `n2`'s, `n1` won the claim with its own hash as the
truth, and `n2`, whose reserve was complete, was frozen (M8b above).

The nodes' index store is Pebble (measured: the `.storage-engine` marker
in the node's `localstore/indexstore` reads `pebble`). Hypothesis, not
checked: `pkg/storage/pebblestore` writes most items with
`pebble.NoSync`, and some index writes made before the kill never reached
the write-ahead log file. What would settle it: count the reserve's
entries in the index store right before a SIGKILL and right after the
restart, without any contract switch, and repeat with the LevelDB index
store. This is not a contract
switch defect: the switch only made the restart happen at a point where a
sample was taken right after. It matters because a crash of one node can
get a healthy neighbour frozen. Not labelled `affects-upstream`: the
Pebble index store is wasp's.

### Surprises that are not defects

- **A graceful stop sends the owed reveal** (M8a run 1): the reveal wait on
  stop means a SIGTERM after a commit does not leave a reveal owed, so M8
  needs SIGKILL to test the restart path.
- **The staking oracle warning of #1042** is logged once, at the first
  play of set 2 (in the claim phase before `B`, block 1028 in M5 run 1),
  not at start: a later version is not checked for it at start (code:
  `warnOracles` in `pkg/node/stakingversions.go`). M5, M5v, M6 and M8b
  show it; M7 does not, because `staking_2` uses set 2's oracle.
- **"chain profile value overridden by flag"** for `contracts.staking` with
  `profile_value` 0x000...: the harness writes `staking-address` in
  `bee.yaml` next to a profile with a staking `versions` list; the flag
  replaces version 0 with the same address. The zero is the list form
  having no single address, not a wrong value (inference).
- **`down` cuts a stopping node off its chain endpoint.** In several runs
  a node logged `connection refused` to its RPC proxy during `down`, while
  its stop waited for a reveal ("stop waits for the storage-lottery
  reveal"). `down` writes the run's `STOP` file first, on which the
  proxies end by themselves, and stops the nodes after it (code:
  `cmd_down` in `scripts/localchain/localchain.sh`), so the reveal wait on
  stop cannot work under `down`. It happened after the measured rounds in
  every run here; a measurement of the stop-time reveal would need the
  nodes stopped before `down`.

## Skipped

| Condition | Why |
|---|---|
| M3 postage switch, all batches copied | needs #1027 (postage versions): no profile can list `postageStamp_2`, the start check reports `redistribution_2`'s `PostageContract()` as different from the configured stamp, and `pause postage_1` stops the node (local-test-chain playbook, "What waits on #1027"). No part of M3 is meaningful without it: the reveal hashes compared in M3 depend on the postage view |
| M4 one batch left out | needs #1027, as M3 |
| M9 postage log lag | needs #1027; `fault logsdelay` alone was shown to work in the harness smoke runs (#1041) |
| M10 different copied balance | needs #1027, as M3 |
| M2 run 3 | stopped after D1 and D2 were shown and reproduced |
| M5 run 3 at `B` = 1064, M7 and M8b at `B` = 1064 | stopped after D3 was shown and reproduced; M7 and M8b would hit D3 at the same block. Run as variants instead |

## What this means for #914

Inference from the runs above: a staking switch at a declared round
(M1, M8a) and a change of round length in both directions (M5v, M6, M7,
M8b) work on the local chain as the spec describes, with the reveal of the
last old round on the old set, the first commit of the new set at `S` or
`R1`, and the first sample of a new round length inside its window. No run
sent a lottery transaction to a wrong contract, none had a reverted
lottery transaction, and none moved BZZ without a request.

Not shown: M3, M4, M9 and M10 (postage, #1027); a third run of M2 and M8;
M5, M7 and M8b with the nodes playing every old round up to `B` on a chain
old enough to avoid D3 (that needs `B` above 3040 for 76 to 152, about an
hour per run at 1 s blocks); a length change from 152 to 380, the case the
spec's examples use.

D3 does not reach Gnosis Chain but does reach any young chain used for
testing. D1 and D2 affect how an operator recovers the old stake after a
staking switch on any chain where the new staking contract is not
compiled in. D4 is not a switch defect, but it froze a healthy node in one
of four crash restarts. Each needs its own issue; none was fixed here.

Generated with help of AI.
