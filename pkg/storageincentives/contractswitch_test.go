// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// The contract switch (#947, the #945 spec, section 2). The tests play a
// list with version 0 ("old") from round 0 and version 1 ("new") from
// round swS, with 48-block rounds, so that the round of a block is not
// block / 152: the selection is by round only.

const swS = ljRound // the switch round

var (
	swOld   = common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")
	swNew   = common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")
	swThird = common.HexToAddress("0x3333333333333333333333333333333333333333")
)

type switchHarness struct {
	*agentHarness
	third *fakeLotteryContract
	cs    *redistribution.Versioned
}

// newSwitchHarness is a lane harness without a lane whose agent and
// Revealer play the two-version list. Its old contract is h.main, named
// "old", its new one h.other, named "new"; an unlisted address gets
// "third".
func newSwitchHarness(t *testing.T, block uint64) *switchHarness {
	t.Helper()
	h := newAgentHarness(t, block, agentOpts{chain: &ChainState{RoundLength: ljL, ChainID: 100, RedistributionAddress: swOld}})
	h.main.name, h.other.name = "old", "new"
	h.other.salt = []byte{9}
	third := &fakeLotteryContract{name: "third", log: h.log, chain: h.chain, playing: true, salt: []byte{9}}
	versions := []config.ContractVersion{
		{Address: swOld, ABI: config.Mainnet.RedistributionVersions[0].ABI},
		{Address: swNew, ABI: config.Mainnet.RedistributionVersions[1].ABI, FromRound: swS},
	}
	cs, err := redistribution.NewVersioned(versions, func(a common.Address, _ abi.ABI) redistribution.Contract {
		switch a {
		case swOld:
			return h.main
		case swNew:
			return h.other
		default:
			return third
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	h.agent.contracts = cs
	h.agent.revealer.contracts = cs
	h.agent.batchExpirer = noExpire{}
	return &switchHarness{agentHarness: h, third: third, cs: cs}
}

// committed stores round r's commit key with a commit transaction to
// target, as a commit by this or another build leaves it; a zero target
// stores no transaction.
func (h *switchHarness) committed(t *testing.T, r uint64, target common.Address) {
	t.Helper()
	if err := h.state.SetCommitKey(r, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if target != (common.Address{}) {
		tx := common.Hash{0x70, byte(r)}
		to := target
		h.stored[tx] = &transaction.StoredTransaction{To: &to}
		if err := h.state.SetCommitTx(r, tx); err != nil {
			t.Fatal(err)
		}
	}
}

// commitRound runs the agent's commit of round r with a stored sample
// taken against anchor, in r's commit phase.
func (h *switchHarness) commitRound(t *testing.T, r uint64, anchor []byte, unchecked bool) {
	t.Helper()
	h.state.SetSampleData(r-1, SampleData{Anchor1: anchor, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
	if unchecked {
		// as a sample loaded from the store at start
		h.state.markUnchecked()
	}
	if err := h.agent.handleCommit(commitPhaseCtx(t, h.agentHarness, r), r); err != nil {
		t.Fatalf("handleCommit: %v", err)
	}
}

// revealRound runs the Revealer's reveal of round r until r's claim phase.
func (h *switchHarness) revealRound(t *testing.T, r uint64) {
	t.Helper()
	end := (r*ljL + ljL/2) - h.chain.block()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(end)*testBlockTime)
	defer cancel()
	h.agent.revealer.revealUntil(ctx, r)
}

func (h *switchHarness) only(t *testing.T, call, want string) {
	t.Helper()
	for _, name := range []string{"old", "new", "third"} {
		n := h.log.count(call + ":" + name)
		if name == want && n == 0 {
			t.Fatalf("no %s to the %s contract: %v", call, want, h.log.list())
		}
		if name != want && n != 0 {
			t.Fatalf("%d %s calls to the %s contract, want them on %s: %v", n, call, name, want, h.log.list())
		}
	}
}

func (h *switchHarness) record(t *testing.T) common.Address {
	t.Helper()
	cs, ok, err := LoadChainState(h.state.stateStore)
	if err != nil || !ok {
		t.Fatalf("no chain record: %v", err)
	}
	return cs.RedistributionAddress
}

// TestSwitchCommitAndRevealBeforeS: a commit in round S-1 and its reveal
// go to the old contract, and the record names it. Mutation caught: the
// agent commits with ForRound(round + 1).
func TestSwitchCommitAndRevealBeforeS(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL)
		h.commitRound(t, swS-1, []byte{9}, false)
		h.only(t, "commit", "old")
		if got := h.record(t); got != swOld {
			t.Fatalf("record %s, want the old contract", got)
		}
		h.revealRound(t, swS-1)
		h.only(t, "reveal", "old")
	})
}

// TestSwitchFirstCommitInS: the first commit in round S, and its reveal,
// go to the new contract, and the record moves to it. Mutation caught:
// ForRound(round - 1).
func TestSwitchFirstCommitInS(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, swS*ljL)
		h.commitRound(t, swS, []byte{9}, false)
		h.only(t, "commit", "new")
		if got := h.record(t); got != swNew {
			t.Fatalf("record %s, want the new contract", got)
		}
		h.revealRound(t, swS)
		h.only(t, "reveal", "new")
	})
}

// TestSwitchPlayCheckBeforeS: the play check and the sample salt in round
// S-1's claim phase prepare the commit of S, so they ask the new contract.
// Mutation caught: ForRound(round) in handleSample.
func TestSwitchPlayCheckBeforeS(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/2)
		h.state.SetCurrentBlock(h.chain.block())
		if _, err := h.agent.handleSample(context.Background(), swS-1); err != nil {
			t.Fatalf("handleSample: %v", err)
		}
		h.only(t, "play", "new")
		h.only(t, "salt", "new")
	})
}

// TestSwitchRestartAcrossS: a node restarted in round S-1's reveal phase
// with S-1 owed reveals to the old contract its commit went to; restarted
// in S's commit phase it commits a sample taken against the new
// contract's anchor to the new contract, and drops one taken against the
// old contract's anchor (#984's check before every commit). Mutations
// caught: revealing to ForRound(round + 1); reading the anchor on version
// 0 for every round.
func TestSwitchRestartAcrossS(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		h.committed(t, swS-1, swOld)
		h.state.SetSampleData(swS-2, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
		h.state.SetCurrentBlock(h.chain.block())
		// the restart: a new Revealer on the stored state
		rv := NewRevealer(h.state, h.cs, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
		defer rv.Close()
		h.agent.revealer = rv
		h.revealRound(t, swS-1)
		h.only(t, "reveal", "old")
	})
	for _, tc := range []struct {
		name   string
		anchor []byte
		commit bool
	}{
		{"sample on the new contract's anchor", []byte{9}, true},
		{"sample on the old contract's anchor", []byte{8}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newSwitchHarness(t, swS*ljL)
				h.main.salt = []byte{8}
				h.commitRound(t, swS, tc.anchor, true)
				if tc.commit {
					h.only(t, "commit", "new")
					return
				}
				if n := h.log.count("commit:new") + h.log.count("commit:old"); n != 0 {
					t.Fatalf("a sample on the old anchor was committed: %v", h.log.list())
				}
			})
		})
	}
}

// TestSwitchClaim: the winner check, the claim salt and the claim of a
// round go to the contract its commit went to: the old one in S-1, the
// new one in S, and the old one in S when an older build committed there.
// Mutations caught: the claim on ForRound(round + 1); the claim salt on
// ForRound(round + 1).
func TestSwitchClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		round  uint64
		target common.Address
		want   string
	}{
		{"claim in S-1", swS - 1, swOld, "old"},
		{"claim in S", swS, swNew, "new"},
		{"claim in S of an older build's commit on the old contract", swS, swOld, "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newSwitchHarness(t, tc.round*ljL+ljL/2)
				h.state.SetCurrentBlock(h.chain.block())
				h.committed(t, tc.round, tc.target)
				h.state.SetHasRevealed(tc.round)
				sample := storer.RandSample(t, []byte{9})
				h.state.SetSampleData(tc.round-1, SampleData{Anchor1: []byte{9}, ReserveSampleItems: sample.Items, StorageRadius: 1}, 0)
				h.main.winner, h.other.winner = true, true
				if err := h.agent.handleClaim(context.Background(), tc.round); err != nil {
					t.Fatalf("handleClaim: %v", err)
				}
				h.only(t, "winner", tc.want)
				h.only(t, "salt", tc.want)
				h.only(t, "claim", tc.want)
			})
		})
	}
}

// TestOwedRevealFollowsCommitTarget: the owed-reveal rule (the #945 spec,
// section 2). Mutations caught: preferring the record over the commit's
// target; dropping an unlisted target; ForRound(r) instead of version 0
// for a key without a commit transaction; ignoring the record when the
// stored transaction cannot be read.
func TestOwedRevealFollowsCommitTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		target    common.Address // zero: no commit transaction
		unstored  bool           // the commit transaction is not in the store
		confirmed bool
		record    common.Address // zero: no record
		want      string
	}{
		{name: "round S committed to the old contract, record on the new", target: swOld, record: swNew, want: "old"},
		{name: "round S committed to the old contract, no record", target: swOld, want: "old"},
		{name: "unlisted stored target", target: swThird, record: swNew, want: "third"},
		{name: "a key without a commit transaction: version 0", record: swNew, want: "old"},
		{name: "commit transaction not readable: the record", target: swNew, unstored: true, record: swNew, want: "new"},
		{name: "confirmed at the estimate: the record", confirmed: true, record: swOld, want: "old"},
		{name: "confirmed at the estimate, no record: the round's version", confirmed: true, want: "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newSwitchHarness(t, swS*ljL+ljL/4)
				h.committed(t, swS, tc.target)
				if tc.unstored {
					delete(h.stored, h.state.CommitTx(swS))
				}
				if tc.confirmed {
					if err := h.state.SetCommitConfirmed(swS); err != nil {
						t.Fatal(err)
					}
				}
				if tc.record != (common.Address{}) {
					if err := saveChainStateSync(h.state.stateStore, ChainState{RoundLength: ljL, ChainID: 100, RedistributionAddress: tc.record}); err != nil {
						t.Fatal(err)
					}
				}
				h.state.SetSampleData(swS-1, SampleData{ReserveSampleHash: swarm.RandAddress(t), StorageRadius: 1}, 0)
				h.state.SetCurrentBlock(h.chain.block())
				h.revealRound(t, swS)
				h.only(t, "reveal", tc.want)
			})
		})
	}
}

// TestSwitchPastAtStart: a node started when the switch round is long
// past reveals a round an older build committed to the old contract
// there, and claims it there; and with nothing owed it commits its next
// round to the new contract and sends nothing to the old one (the switch
// round moved into the past, Bee master af2ae9757).
func TestSwitchPastAtStart(t *testing.T) {
	t.Parallel()
	r := uint64(swS + 5)
	t.Run("old reveal owed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newSwitchHarness(t, r*ljL+ljL/4)
			h.committed(t, r, swOld)
			h.state.SetSampleData(r-1, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.RandAddress(t), StorageRadius: 1}, 0)
			h.state.SetCurrentBlock(h.chain.block())
			rv := NewRevealer(h.state, h.cs, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
			defer rv.Close()
			h.agent.revealer = rv
			h.revealRound(t, r)
			h.only(t, "reveal", "old")
		})
	})
	t.Run("nothing owed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newSwitchHarness(t, r*ljL)
			h.commitRound(t, r, []byte{9}, true)
			h.only(t, "commit", "new")
			if n := h.log.count("salt:old") + h.log.count("reveal:old"); n != 0 {
				t.Fatalf("the old contract was asked: %v", h.log.list())
			}
		})
	})
}

// TestRoundReadsNearSwitch: with a start-up length (40) that maps a block
// of round S-1 (by the chain's 48-block rounds) into a later round, the
// round reads go to the version of the mapped round, the new contract;
// its answer disagrees with the node's round, so the tracker stops play
// in that round; and the reveal owed for S-1 is still sent, to the old
// contract its commit went to (#947, the #945 spec, section 2, R15).
// Mutation caught: the revealer waits for the tracker's MayPlay before a
// reveal.
func TestRoundReadsNearSwitch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const startupLength = 40
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		var (
			mu    sync.Mutex
			reads = map[uint64]common.Address{}
		)
		redistABI := h.cs.ABI(0)
		oracle := common.HexToAddress("0x0bac1e")
		txs := transactionmock.New(transactionmock.WithCallAtFunc(func(_ context.Context, req *transaction.TxRequest, block uint64, _ bool) ([]byte, error) {
			if *req.To != oracle {
				mu.Lock()
				reads[block] = *req.To
				mu.Unlock()
			}
			// the contracts' round by the chain's own 48-block rounds
			return redistABI.Methods["currentRound"].Outputs.Pack(block / ljL)
		}))
		versionAt := func(block uint64) int { return config.VersionIndex(h.cs.Versions(), block/startupLength) }
		reader := redistribution.NewVersionedRoundReader(txs, redistribution.RoundReaderVersionsOf(h.cs), versionAt, &oracle)
		tracker := NewRoundTracker(RoundTrackerOptions{
			Length:    startupLength,
			Reader:    reader,
			Head:      func(context.Context) (uint64, error) { return h.chain.block(), nil },
			BlockTime: func() time.Duration { return testBlockTime },
		})
		// round 11 by the start-up length starts at block 440, which is in
		// round 9 = S-1 by the chain's rounds
		mapped := uint64(11)
		tracker.Pin(context.Background(), 0, mapped)
		mu.Lock()
		for _, b := range []uint64{mapped*startupLength - 1, mapped * startupLength} {
			if reads[b] != swNew {
				t.Fatalf("read at block %d went to %s, want the version of the mapped round, %s", b, reads[b], swNew)
			}
		}
		mu.Unlock()
		if tracker.MayPlay(0, mapped) {
			t.Fatal("the tracker plays a round whose reads disagree")
		}

		// the owed reveal of S-1, committed to the old contract before
		// the start, with the start-up length of that commit
		h.committed(t, swS-1, swOld)
		h.state.SetSampleData(swS-2, SampleData{ReserveSampleHash: swarm.RandAddress(t), StorageRadius: 1}, 0)
		h.state.SetCurrentBlock(h.chain.block())
		rv := NewRevealer(h.state, h.cs, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
		defer rv.Close()
		rv.SetStartupRoundLength(ljL)
		rv.UseRoundTracker(tracker)
		h.agent.revealer = rv
		// a second, confirmed disagreement stops play for the run, the
		// owed round included; the reveal must still go out
		tracker.disagreed("pin", 0, swS-1, "test", true, false)
		if tracker.MayPlay(0, swS-1) || !tracker.Stopped() {
			t.Fatal("the tracker still plays")
		}
		h.revealRound(t, swS-1)
		h.only(t, "reveal", "old")
	})
}
