// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Tests of the round schedule with more than one round length (the
// contract-set-switch spec, section 4; #1026). The agent harness plays
// 48-block rounds up to epB and rounds of another length from it.

// epB is the first block of the new epoch: a multiple of 48, 96 and 24.
const epB = 960

// epochHarness is the agent harness whose list changes the round length at
// epB: the old contract (h.main, "old") plays epoch 0, the new one
// (h.other, "new") the new epoch.
type epochHarness struct {
	*agentHarness
	tracker *RoundTracker
	sched   config.Schedule
}

func newEpochHarness(t *testing.T, block, l1 uint64) *epochHarness {
	t.Helper()
	h := newAgentHarness(t, block, agentOpts{chain: &ChainState{RoundLength: ljL, ChainID: 100, RedistributionAddress: swOld}})
	h.main.name, h.other.name = "old", "new"
	versions := []config.ContractVersion{
		{Address: swOld, ABI: config.Mainnet.RedistributionVersions[0].ABI},
		{Address: swNew, ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: epB, RoundLength: l1},
	}
	cs, err := redistribution.NewVersioned(versions, func(a common.Address, _ abi.ABI) redistribution.Contract {
		if a == swNew {
			return h.other
		}
		return h.main
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := NewRoundTracker(RoundTrackerOptions{Length: ljL, Later: []config.Epoch{{FromBlock: epB, Length: l1}}, BlockTime: func() time.Duration { return testBlockTime }})
	h.agent.contracts = cs
	h.agent.revealer.contracts = cs
	h.agent.rounds = tr
	h.agent.revealer.UseRoundTracker(tr)
	h.agent.batchExpirer = noExpire{}
	h.state.SetCurrentBlock(block)
	return &epochHarness{agentHarness: h, tracker: tr, sched: tr.Schedule()}
}

// anchorBlocks records the blocks the round anchor is read at.
type anchorBlocks struct {
	*fakeLotteryContract
	blocks []uint64
}

func (c *anchorBlocks) RoundAnchorAt(ctx context.Context, block uint64) ([]byte, error) {
	c.mu.Lock()
	c.blocks = append(c.blocks, block)
	c.mu.Unlock()
	return c.fakeLotteryContract.RoundAnchorAt(ctx, block)
}

// TestAnchorReadAtEpochFirstBlock: the #933 anchor read for the first
// round of a new epoch is at its first block B, not at round x L of the
// old length, and the commit goes to the new epoch's contract (spec
// section 4.4). Mutation caught: the anchor read at round x the tracker's
// (epoch 0) length.
func TestAnchorReadAtEpochFirstBlock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newEpochHarness(t, epB, 96)
		rec := &anchorBlocks{fakeLotteryContract: h.other}
		versions := []config.ContractVersion{
			{Address: swOld, ABI: config.Mainnet.RedistributionVersions[0].ABI},
			{Address: swNew, ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: epB, RoundLength: 96},
		}
		cs, err := redistribution.NewVersioned(versions, func(a common.Address, _ abi.ABI) redistribution.Contract {
			if a == swNew {
				return rec
			}
			return h.main
		})
		if err != nil {
			t.Fatal(err)
		}
		h.agent.contracts, h.agent.revealer.contracts = cs, cs

		// the first new round is (1, 10), the last old one (0, 19), which
		// holds the sample
		if e, r, _ := h.sched.At(epB); e != 1 || r != 10 {
			t.Fatalf("At(B) = (%d, %d)", e, r)
		}
		h.state.SetSampleData(19, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 24*testBlockTime)
		defer cancel()
		if err := h.agent.handleCommit(ctx, 10); err != nil {
			t.Fatalf("handleCommit: %v", err)
		}
		rec.mu.Lock()
		blocks := append([]uint64(nil), rec.blocks...)
		rec.mu.Unlock()
		if len(blocks) == 0 || blocks[0] != epB {
			t.Fatalf("anchor read at blocks %v, want %d first", blocks, epB)
		}
		if h.log.count("commit:new") != 1 || h.log.count("commit:old") != 0 {
			t.Fatalf("commits %v, want one to the new contract", h.log.list())
		}
		if _, ok := h.state.CommitKey(10); !ok {
			t.Fatal("no commit key for the first new round")
		}
		if l := h.state.roundLength(10); l != 96 {
			t.Fatalf("stored round length %d, want 96", l)
		}
	})
}

// TestFirstEpochRoundSampleWindow: the play check and the sample for the
// first round of an epoch start at B - min(L0, L1)/2, because the new
// contract answers the next anchor only in its own claim phase (spec
// section 4.5): from 152 to 76 not before B - 38, from 152 to 380 at
// B - 76, and in one epoch at the claim start. The agent waits for it.
// Mutation caught: the window B - L0/2 always.
func TestFirstEpochRoundSampleWindow(t *testing.T) {
	t.Parallel()

	const b = 50_157_720
	down, err := config.NewSchedule(config.Epoch{Length: 152}, config.Epoch{FromBlock: b, Length: 76})
	if err != nil {
		t.Fatal(err)
	}
	up, err := config.NewSchedule(config.Epoch{Length: 152}, config.Epoch{FromBlock: b, Length: 380})
	if err != nil {
		t.Fatal(err)
	}
	last := uint64(b/152 - 1)
	if got := sampleWindowStart(down, 0, last); got != b-38 {
		t.Errorf("152 to 76: sample starts at %d, want B - 38 = %d", got, b-38)
	}
	if got := sampleWindowStart(up, 0, last); got != b-76 {
		t.Errorf("152 to 380: sample starts at %d, want B - 76 = %d", got, b-76)
	}
	if got := sampleWindowStart(config.OneEpoch(152), 0, 100); got != 100*152+76 {
		t.Errorf("one epoch: sample starts at %d, want the claim start %d", got, 100*152+76)
	}
	// the sampling budget of the first new round is the shorter window:
	// 38 blocks to B plus 19 to its reveal start, less 2
	if got := samplingBudgetIn(down, 0, last); got != 38+19-2 {
		t.Errorf("152 to 76: budget %d, want 55", got)
	}
	if got := samplingBudgetIn(config.OneEpoch(152), 0, 100); got != samplingBudgetBlocks(152) {
		t.Errorf("one epoch: budget %d, want %d", got, samplingBudgetBlocks(152))
	}

	for _, tc := range []struct {
		l1, want uint64
	}{
		{24, epB - 12}, // shorter: the last 12 blocks before B
		{96, epB - 24}, // longer: the old claim phase, as today
	} {
		synctest.Test(t, func(t *testing.T) {
			// the old round 19's claim phase starts at 936
			h := newEpochHarness(t, 19*ljL+ljL/2, tc.l1)
			if _, err := h.agent.handleSample(context.Background(), 19); err != nil {
				t.Fatalf("L1=%d: handleSample: %v", tc.l1, err)
			}
			h.other.mu.Lock()
			at := append([]uint64(nil), h.other.playAt...)
			h.other.mu.Unlock()
			if len(at) == 0 || at[0] != tc.want {
				t.Fatalf("L1=%d: play check at blocks %v, want first at %d; calls %v", tc.l1, at, tc.want, h.log.list())
			}
			if h.log.count("play:old") != 0 {
				t.Fatalf("L1=%d: play check on the old contract", tc.l1)
			}
			if _, ok := h.state.SampleData(19); !ok {
				t.Fatalf("L1=%d: no sample stored for the first new round", tc.l1)
			}
		})
	}
}

// storeStatus writes a raw redistribution_state, as a build writes it.
func storeStatus(t *testing.T, raw string) *RedistributionState {
	t.Helper()
	store := mock.NewStateStore()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(redistributionStatusKey, v); err != nil {
		t.Fatal(err)
	}
	s, err := NewRedistributionState(log.Noop, common.Address{}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestOwedRoundOrdersByFirstBlock: after a switch from 152 to 380 the
// stored old rounds (about 329,985) are numerically above every new round
// (about 131,994). The owed round is the one with the latest first block,
// and the purge deletes rounds by first block (spec section 4.3).
// Mutation caught: OwedRound back to numeric comparison.
func TestOwedRoundOrdersByFirstBlock(t *testing.T) {
	t.Parallel()

	const raw = `{"Reward":0,"Fees":0,"Round":132011,"Block":50163900,"RoundData":{
		"329984":{"CommitKey":"AQ==","HasRevealed":false},
		"329980":{"SampleData":{"Anchor1":"CQ=="}},
		"131995":{"CommitKey":"Ag==","HasRevealed":false,"RoundLength":380},
		"132005":{"CommitKey":"Aw==","HasRevealed":true,"RoundLength":380}}}`
	s := storeStatus(t, raw)
	if r, ok := s.OwedRound(); !ok || r != 131995 {
		t.Fatalf("OwedRound = %d, %t; want 131995, the new round", r, ok)
	}

	sched, err := config.NewSchedule(config.Epoch{Length: 152}, config.Epoch{FromBlock: 50_157_720, Length: 380})
	if err != nil {
		t.Fatal(err)
	}
	// the current round is (1, 132011): rounds with a first block more
	// than 10 rounds of 380 back go, old ones included
	s.purgeStaleRoundData(sched, nil)
	for _, gone := range []uint64{329984, 329980, 131995} {
		if _, ok := s.status.RoundData[gone]; ok {
			t.Errorf("round %d kept", gone)
		}
	}
	if _, ok := s.status.RoundData[132005]; !ok {
		t.Error("round 132005, 6 rounds back, deleted")
	}
}

// TestRoundKeyCollisionAcrossEpochs: once new round numbers climb back to
// a stored old round that is still owed, a write for the new round of the
// same number does not overwrite the old commit key; the node does not
// play that round (spec section 4.3).
func TestRoundKeyCollisionAcrossEpochs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// rounds of 48 to 960, then of 96: new round 15 starts at 1440,
		// old round 15 was at 720
		h := newEpochHarness(t, 15*96, 96)
		oldKey := []byte{7}
		if err := h.state.SetCommitKey(15, oldKey); err != nil {
			t.Fatal(err)
		}
		if err := h.state.setSampleDataIn(1, 14, 96, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 24*testBlockTime)
		defer cancel()
		if err := h.agent.handleCommit(ctx, 15); err != nil {
			t.Fatalf("handleCommit: %v", err)
		}
		if n := h.log.count("commit:new") + h.log.count("commit:old"); n != 0 {
			t.Fatalf("%d commits sent over another epoch's owed round: %v", n, h.log.list())
		}
		if key, ok := h.state.CommitKey(15); !ok || !bytes.Equal(key, oldKey) {
			t.Fatalf("the old round's key was overwritten: %x", key)
		}
		if l := h.state.roundLength(15); l != 0 {
			t.Fatalf("the old round got round length %d", l)
		}
		// the sample write of round 15 of the new epoch is refused too
		err := h.state.setSampleDataIn(1, 15, 96, SampleData{Anchor1: []byte{1}}, 0)
		if err == nil {
			t.Fatal("a sample of a new round was written over an owed old round")
		}
		if _, ok := h.state.SampleData(15); ok {
			t.Fatal("the old round got a sample")
		}
		// a stored round of another length without a key is replaced
		if err := h.state.setSampleDataIn(0, 3, ljL, SampleData{Anchor1: []byte{2}}, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.state.setSampleDataIn(1, 3, 96, SampleData{Anchor1: []byte{3}}, 0); err != nil {
			t.Fatalf("a keyless old round blocks the new one: %v", err)
		}
		if sd, ok := h.state.SampleData(3); !ok || !bytes.Equal(sd.Anchor1, []byte{3}) || h.state.roundLength(3) != 96 {
			t.Fatalf("round 3: %+v, length %d", sd, h.state.roundLength(3))
		}
	})
}

// mainRoundData is RoundData as main stores it, before the round
// schedule: no RoundLength.
type mainRoundData struct {
	CommitKey       []byte
	SampleData      *SampleData
	HasRevealed     bool
	CommitTx        common.Hash
	CommitTxs       []common.Hash
	CommitConfirmed bool
	RevealTxs       []common.Hash
	RevealSentBlock uint64
	CommitAnchor    []byte          `json:",omitempty"`
	Contract        *common.Address `json:"Contract,omitempty"`
	ChainID         *int64          `json:"ChainID,omitempty"`
}

// TestRoundDataEpochZeroBytes: with one round length, what the agent
// writes to redistribution_state for its sample and its commit is
// byte-identical to what main writes: each round's entry encodes exactly
// as main's RoundData does, with no RoundLength (spec section 4.3,
// rollback safety). A guard. Mutation caught: RoundLength written for
// rounds of epoch 0.
func TestRoundDataEpochZeroBytes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const r = ljRound
		h := newAgentHarness(t, (r-1)*ljL+ljL/2, agentOpts{chain: &ChainState{RoundLength: ljL, ChainID: 100}})
		h.state.SetCurrentBlock(h.chain.block())
		if played, err := h.agent.handleSample(context.Background(), r-1); err != nil || !played {
			t.Fatalf("handleSample: %t, %v", played, err)
		}
		time.Sleep(time.Duration(r*ljL-h.chain.block()) * testBlockTime)
		h.state.SetCurrentBlock(h.chain.block())
		if err := h.agent.handleCommit(commitPhaseCtx(t, h, r), r); err != nil {
			t.Fatalf("handleCommit: %v", err)
		}
		if _, ok := h.state.CommitKey(r); !ok {
			t.Fatal("no commit")
		}

		var raw struct {
			RoundData map[string]json.RawMessage
		}
		if err := h.state.stateStore.Get(redistributionStatusKey, &raw); err != nil {
			t.Fatal(err)
		}
		if len(raw.RoundData) != 2 {
			t.Fatalf("%d rounds stored, want the sample's and the commit's", len(raw.RoundData))
		}
		for round, entry := range raw.RoundData {
			var m mainRoundData
			if err := json.Unmarshal(entry, &m); err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(entry, want) {
				t.Errorf("round %s stored as\n%s\nmain stores\n%s", round, entry, want)
			}
		}
	})
}

// TestStepBackSkipAcrossFall: the step-back skip is kept as the first
// block after the skipped rounds, so a skip set in round 329,984 under
// 152-block rounds does not block round 131,994 under 380-block rounds
// once the step back is resolved (spec section 4.4). Mutation caught: the
// skip compared by round number.
func TestStepBackSkipAcrossFall(t *testing.T) {
	t.Parallel()

	const b = 50_157_720
	sched, err := config.NewSchedule(config.Epoch{Length: 152}, config.Epoch{FromBlock: b, Length: 380})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	o := NewBlockOrder(BlockOrderOptions{
		Store:    mock.NewStateStore(),
		Schedule: func() config.Schedule { return sched },
		Now:      func() time.Time { return now },
	})
	h := uint64(b - 10) // in round 329,984
	o.Observe(h)
	o.Observe(h) // confirms h as the record
	o.Observe(h - 100)
	o.Observe(h - 100) // a confirmed step back
	if o.MayPlay(0, 329984) {
		t.Fatal("plays during a step back")
	}
	o.Observe(h) // back at the record, in round 329,984
	if o.MayPlay(0, 329984) {
		t.Error("plays in the round the step back ended in")
	}
	if !o.MayPlay(1, 131994) {
		t.Error("the first round of the new epoch is blocked by a skip of the old one")
	}
	if !o.MayPlay(1, 131995) {
		t.Error("round 131,995 is blocked")
	}
}

// TestNextEpochPreconfirmation: from 4 rounds before B the tracker reads
// currentRound() of the next epoch's contracts at a real head, once per
// round, and compares it with head / L1. A disagreement is logged and
// counted and does not stop play before B; confirmed by a second read,
// the node does not play from B on (spec section 4.4).
func TestNextEpochPreconfirmation(t *testing.T) {
	t.Parallel()

	newTracker := func(next *fakeContracts) (*RoundTracker, *fakeContracts) {
		old := &fakeContracts{length: ljL}
		return NewRoundTracker(RoundTrackerOptions{
			Length:    ljL,
			Later:     []config.Epoch{{FromBlock: epB, Length: 96}},
			Reader:    old,
			Head:      next.Head,
			BlockTime: func() time.Duration { return time.Millisecond },
			// epoch 1's contracts are next; any other epoch's are the old
			// ones, which count 48-block rounds and so disagree
			EpochReader: func(e int) redistribution.RoundReader {
				if e == 1 {
					return next
				}
				return old
			},
		}), old
	}

	// more than 4 rounds before B: no read
	wrong := &fakeContracts{length: 96, origin: 96 * 3}
	tr, _ := newTracker(wrong)
	wrong.setHead(epB - 5*ljL)
	tr.PreconfirmNext(context.Background(), 0, (epB-5*ljL)/ljL)
	if wrong.readCount() != 0 {
		t.Fatalf("%d reads more than 4 rounds before B", wrong.readCount())
	}

	// a disagreement in round B/L0 - 4 is counted and stops nothing
	wrong.setHead(epB - 4*ljL + 3)
	tr.PreconfirmNext(context.Background(), 0, epB/ljL-4)
	if got := counter(t, tr.metrics.RoundStructureMismatch); got != 1 {
		t.Fatalf("mismatch count %v, want 1", got)
	}
	if !tr.MayPlay(0, epB/ljL-3) || !tr.MayPlay(1, epB/96) {
		t.Fatal("one disagreement stopped play")
	}
	// the next round's read disagrees again: confirmed, no play from B,
	// still play before it
	wrong.setHead(epB - 3*ljL + 3)
	tr.PreconfirmNext(context.Background(), 0, epB/ljL-3)
	if tr.MayPlay(1, epB/96) || tr.ClaimAllowed(1, epB/96) {
		t.Fatal("plays from B after a confirmed disagreement of the next epoch's contracts")
	}
	if !tr.MayPlay(0, epB/ljL-1) {
		t.Fatal("a disagreement of the next epoch stopped play before B")
	}

	// contracts that agree: read, no disagreement
	right := &fakeContracts{length: 96}
	tr, _ = newTracker(right)
	right.setHead(epB - 2*ljL + 1)
	tr.PreconfirmNext(context.Background(), 0, epB/ljL-2)
	if right.readCount() != 2 {
		t.Fatalf("%d reads, want currentRound() of Redistribution and of PriceOracle", right.readCount())
	}
	if got := counter(t, tr.metrics.RoundStructureMismatch); got != 0 || !tr.MayPlay(1, epB/96) {
		t.Fatalf("agreeing contracts: mismatch count %v", got)
	}
}

// TestOwedRevealUsesStoredLength: a reveal owed for a round of a new epoch
// is timed with the length stored with its key, after a restart too,
// while a round of epoch 0 keeps epoch 0's length (spec section 4.3).
// Mutation caught: the revealer ignores RoundLength.
func TestOwedRevealUsesStoredLength(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newEpochHarness(t, epB+10, 96)
		rv := h.agent.revealer
		if err := rv.beginCommitIn(1, 10, 96, []byte{1}, nil); err != nil {
			t.Fatal(err)
		}
		rv.endCommit(10, nil)
		if got := rv.claimStart(10); got != epB+48 {
			t.Fatalf("claim start of (1, 10) = %d, want %d", got, epB+48)
		}
		// a restart: the startup rounds and the stored length
		rv2 := NewRevealer(h.state, h.agent.contracts, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
		rv2.UseRoundTracker(h.tracker)
		round, last, ok := rv2.OwedAtStart()
		if !ok || round != 10 || last != epB+47 {
			t.Fatalf("OwedAtStart = %d, %d, %t; want 10, %d", round, last, ok, epB+47)
		}
		if r, owed := rv2.owedAt(epB + 20); !owed || r != 10 {
			t.Fatalf("owedAt(B+20) = %d, %t", r, owed)
		}
		// an old round of epoch 0 keeps its length
		if err := h.state.SetCommitKey(3, []byte{2}); err != nil {
			t.Fatal(err)
		}
		if got := rv2.claimStart(3); got != 3*ljL+ljL/2 {
			t.Fatalf("claim start of (0, 3) = %d", got)
		}
	})
}

// TestCommitAndRevealFirstRoundOfEpoch: across a change of the round
// length the node samples in the last old round's claim phase, commits the
// first new round R1 = B / L1 on the new contract and reveals it there,
// with the sample stored under the last old round, for a length above and
// below the old one (#1026). Mutation caught: the reveal reads the sample
// of round - 1, which at R1 is not the round before it.
func TestCommitAndRevealFirstRoundOfEpoch(t *testing.T) {
	t.Parallel()
	for _, l1 := range []uint64{96, 24} {
		synctest.Test(t, func(t *testing.T) {
			r1 := uint64(epB) / l1
			h := newEpochHarness(t, 19*ljL+ljL/2, l1)
			if played, err := h.agent.handleSample(context.Background(), 19); err != nil || !played {
				t.Fatalf("L1=%d: handleSample: %t, %v", l1, played, err)
			}
			time.Sleep(time.Duration(epB-h.chain.block()) * testBlockTime)
			h.state.SetCurrentBlock(h.chain.block())
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(l1/4)*testBlockTime)
			if err := h.agent.handleCommit(ctx, r1); err != nil {
				t.Fatalf("L1=%d: handleCommit: %v", l1, err)
			}
			cancel()
			if h.log.count("commit:new") != 1 {
				t.Fatalf("L1=%d: commits %v", l1, h.log.list())
			}
			end := epB + l1/2 - h.chain.block()
			rctx, rcancel := context.WithTimeout(context.Background(), time.Duration(end)*testBlockTime)
			defer rcancel()
			if !h.agent.revealer.revealUntil(rctx, r1) {
				t.Fatalf("L1=%d: round %d not revealed; calls %v", l1, r1, h.log.list())
			}
			if h.log.count("reveal:new") == 0 || h.log.count("reveal:old") != 0 {
				t.Fatalf("L1=%d: reveals %v, want them on the new contract", l1, h.log.list())
			}
		})
	}
}

// TestEpochOfPreviousRound: a handler given the round before the current
// one, at the first round of a new epoch, places it in the epoch before
// (#1026). Mutation caught: no Prev branch in epochOf.
func TestEpochOfPreviousRound(t *testing.T) {
	t.Parallel()
	h := newEpochHarness(t, epB, 96)
	h.agent.pos.store(roundPos{epoch: 1, round: 10})
	if e := h.agent.epochOf(19); e != 0 {
		t.Fatalf("epochOf(19) = %d, want 0, the last old round", e)
	}
	if e := h.agent.epochOf(11); e != 1 {
		t.Fatalf("epochOf(11) = %d, want 1", e)
	}
	if e := h.agent.epochOf(10); e != 1 {
		t.Fatalf("epochOf(10) = %d, want 1", e)
	}
}

// TestPurgeKeepsKeyWrittenDuringCheck: the purge asks stillOwed without
// the state lock (#1026); a commit key written in that window for a round
// that is already stale is kept, with the sample of the round before it,
// and not deleted unasked.
func TestPurgeKeepsKeyWrittenDuringCheck(t *testing.T) {
	t.Parallel()

	const raw = `{"Reward":0,"Fees":0,"Round":30,"Block":1440,"RoundData":{
		"5":{"CommitKey":"AQ==","HasRevealed":false},
		"11":{"SampleData":{"Anchor1":"CQ=="}}}}`
	s := storeStatus(t, raw)
	asked := 0
	s.purgeStaleRoundData(config.Schedule{}, func(round uint64) bool {
		asked++
		if err := s.SetCommitKey(12, []byte{2}); err != nil {
			t.Error(err)
		}
		return false
	})
	if asked != 1 {
		t.Fatalf("stillOwed asked %d times, want once, for round 5", asked)
	}
	if _, ok := s.CommitKey(12); !ok {
		t.Fatal("a key written during the purge's check was deleted")
	}
	if _, ok := s.SampleData(11); !ok {
		t.Fatal("the sample of the round before the new key was deleted")
	}
	if _, ok := s.CommitKey(5); ok {
		t.Fatal("round 5, not owed, was kept")
	}
}

// TestOwedAtStartNewestByFirstBlock: after the round length rose, the
// newest owed round at a start is the one with the latest first block,
// not the highest number (#1026). Mutation caught: ordering by number.
func TestOwedAtStartNewestByFirstBlock(t *testing.T) {
	t.Parallel()
	h := newEpochHarness(t, epB+10, 96)
	if err := h.state.SetCommitKey(19, []byte{1}); err != nil { // old round 19, from block 912
		t.Fatal(err)
	}
	if err := h.state.setCommitKeyIn(1, 10, 96, []byte{2}, nil); err != nil { // new round 10, from block 960
		t.Fatal(err)
	}
	rv := NewRevealer(h.state, h.agent.contracts, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
	rv.UseRoundTracker(h.tracker)
	if round, last, ok := rv.OwedAtStart(); !ok || round != 10 || last != epB+47 {
		t.Fatalf("OwedAtStart = %d, %d, %t; want round 10, last block %d", round, last, ok, epB+47)
	}
}
