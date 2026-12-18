// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// storeLaneRound writes the join-early state v0.1.6-rc.2 leaves for a
// lane round committed to target on chain: a commit key, its stored
// commit transaction when tx is set, and the contract and chain stored
// with the key.
func storeLaneRound(t *testing.T, h *switchHarness, round uint64, target common.Address, chain int64, revealed, tx bool) {
	t.Helper()
	status := NewStatus()
	rd := RoundData{CommitKey: []byte{1}, HasRevealed: revealed, ChainID: &chain}
	if target != (common.Address{}) {
		rd.Contract = &target
	}
	if tx && target != (common.Address{}) {
		hash := common.Hash{0x77, byte(round)}
		to := target
		h.stored[hash] = &transaction.StoredTransaction{To: &to}
		rd.CommitTx = hash
	}
	status.RoundData[round] = rd
	sd := SampleData{ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}
	status.RoundData[round-1] = RoundData{SampleData: &sd}
	if err := h.state.stateStore.Put(joinEarlyStatusKey, status); err != nil {
		t.Fatal(err)
	}
}

func laneKeyExists(t *testing.T, h *switchHarness) bool {
	t.Helper()
	err := h.state.stateStore.Get(joinEarlyStatusKey, NewStatus())
	if errors.Is(err, storage.ErrNotFound) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func drainInputs(h *switchHarness, chain int64) JoinEarlyDrainInputs {
	return JoinEarlyDrainInputs{Main: h.agent.revealer, Contracts: h.cs, ChainID: chain, Block: h.chain.block(), RoundLength: ljL, Logger: log.Noop}
}

// TestJoinEarlyDrainRevealsOwed: a lane round that v0.1.6-rc.2 committed
// to the new contract before the switch, with its reveal owed at the
// upgrade, is revealed there, by its stored commit transaction or, without
// one, by the contract stored with its key; then the key is deleted
// (#1008). Mutations caught: no drain; the reveal through the main play's
// round contract; deleting the key before the reveal.
func TestJoinEarlyDrainRevealsOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		target common.Address
		withTx bool
		want   string
	}{
		{swNew, true, "new"},
		{swNew, false, "new"},
		// a test chain's override address, unlisted, named by the key only
		{swThird, false, "third"},
	} {
		synctest.Test(t, func(t *testing.T) {
			h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
			h.state.SetCurrentBlock(h.chain.block())
			storeLaneRound(t, h, swS-1, tc.target, 100, false, tc.withTx)
			rv, refusal, err := StartJoinEarlyDrain(drainInputs(h, 100))
			if err != nil || refusal != nil || rv == nil {
				t.Fatalf("drain: rv %v refusal %v err %v", rv != nil, refusal, err)
			}
			time.Sleep(time.Duration(ljL/4) * testBlockTime)
			synctest.Wait()
			if err := rv.Close(); err != nil {
				t.Fatal(err)
			}
			h.only(t, "reveal", tc.want)
			if laneKeyExists(t, h) {
				t.Fatal("the join-early state was kept after the owed reveal")
			}
		})
	}
}

// TestJoinEarlyDrainDeletesKey: a join-early state with nothing owed, a
// revealed round or one past its reveal phase, builds no Revealer, sends
// nothing and is deleted at start; a node without the key starts as
// before (#1008). Mutation caught: keeping the key.
func TestJoinEarlyDrainDeletesKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		block    uint64
		revealed bool
		store    bool
	}{
		{"revealed round", (swS-1)*ljL + ljL/2, true, true},
		{"reveal phase over", (swS-1)*ljL + ljL/2, false, true},
		{"no key", (swS-1)*ljL + ljL/4, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSwitchHarness(t, tc.block)
			if tc.store {
				storeLaneRound(t, h, swS-1, swNew, 100, tc.revealed, true)
			}
			rv, refusal, err := StartJoinEarlyDrain(drainInputs(h, 100))
			if err != nil || refusal != nil || rv != nil {
				t.Fatalf("drain: rv %v refusal %v err %v", rv != nil, refusal, err)
			}
			if laneKeyExists(t, h) {
				t.Fatal("the join-early state was not deleted")
			}
			if n := len(h.log.list()); n != 0 {
				t.Fatalf("contract calls: %v", h.log.list())
			}
		})
	}
}

// TestJoinEarlyDrainOtherChain: a lane reveal owed on another chain is a
// refusal that names the chain, as for the main play; nothing is sent and
// the key stays for a start on the right chain (#1008).
func TestJoinEarlyDrainOtherChain(t *testing.T) {
	t.Parallel()
	h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
	storeLaneRound(t, h, swS-1, swNew, 100, false, true)
	rv, refusal, err := StartJoinEarlyDrain(drainInputs(h, 11155111))
	if err != nil || rv != nil || refusal == nil || !strings.Contains(refusal.Error(), "owed on chain 100") {
		t.Fatalf("drain: rv %v refusal %v err %v", rv != nil, refusal, err)
	}
	if !laneKeyExists(t, h) {
		t.Fatal("the key of a reveal owed on another chain was deleted")
	}
}

// laneRevealer is a drain Revealer on the stored lane state that is not
// started, revealing through the new contract.
func laneRevealer(t *testing.T, h *switchHarness) *Revealer {
	t.Helper()
	state, err := NewJoinEarlyState(h.state)
	if err != nil {
		t.Fatal(err)
	}
	rv := h.agent.revealer.NewSibling(state, nil, log.Noop)
	rv.SetRevealTarget(func(uint64) redistribution.Contract { return h.other })
	t.Cleanup(func() { _ = rv.Close() })
	return rv
}

// TestJoinEarlyDrainStopKeepsKey: a stop (Close) before the owed lane
// reveal is mined keeps redistribution_join_early_state, so the next start
// sends the reveal again (#1008).
func TestJoinEarlyDrainStopKeepsKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+2)
		h.state.SetCurrentBlock(h.chain.block())
		storeLaneRound(t, h, swS-1, swNew, 100, false, true)
		rv, _, err := StartJoinEarlyDrain(drainInputs(h, 100))
		if err != nil || rv == nil {
			t.Fatalf("drain: %v", err)
		}
		synctest.Wait()
		if err := rv.Close(); err != nil {
			t.Fatal(err)
		}
		if !laneKeyExists(t, h) {
			t.Fatal("the key was deleted after a stop before the reveal")
		}
		if n := h.log.count("reveal:new"); n != 0 {
			t.Fatalf("revealed before the reveal phase: %v", h.log.list())
		}
	})
}

// headFails is the fake chain with every header read failing.
type headFails struct{ *fakeChain }

func (headFails) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return nil, errors.New("no header")
}

// TestJoinEarlyDrainKeepsKeyUnconfirmed: when the early reveal gives up
// on an estimate alone, with no real head to confirm that the round's
// reveal phase is over and no reveal, the key is kept for the next start
// (#1008). Mutation caught: deleting the key once the early reveal
// returns.
func TestJoinEarlyDrainKeepsKeyUnconfirmed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, swS*ljL)
		storeLaneRound(t, h, swS-1, swNew, 100, false, true)
		// the last block seen is past the claim start: the estimate says
		// nothing is owed, and no header can be read to confirm it
		h.state.SetCurrentBlock(swS * ljL)
		h.agent.revealer.backend = headFails{h.chain}
		in := drainInputs(h, 100)
		in.Block = (swS-1)*ljL + ljL/4 // the lane's own estimate: owed
		rv, _, err := StartJoinEarlyDrain(in)
		if err != nil || rv == nil {
			t.Fatalf("drain: %v", err)
		}
		time.Sleep(10 * testBlockTime)
		synctest.Wait()
		_ = rv.Close()
		if !laneKeyExists(t, h) {
			t.Fatal("the key was deleted without a reveal or a confirmed head")
		}
	})
}

// TestJoinEarlyDrainTargetFallback: a lane round whose contract neither
// the stored commit transaction nor the key names is revealed to version
// 1, the new contract every lane commit went to; with no version 1 known
// the key is kept and nothing is sent (#1008). Mutation caught: revealing
// to the zero address.
func TestJoinEarlyDrainTargetFallback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		h.state.SetCurrentBlock(h.chain.block())
		storeLaneRound(t, h, swS-1, common.Address{}, 100, false, false)
		rv, _, err := StartJoinEarlyDrain(drainInputs(h, 100))
		if err != nil || rv == nil {
			t.Fatalf("drain: %v", err)
		}
		time.Sleep(time.Duration(ljL/4) * testBlockTime)
		synctest.Wait()
		_ = rv.Close()
		h.only(t, "reveal", "new")
	})
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		h.state.SetCurrentBlock(h.chain.block())
		storeLaneRound(t, h, swS-1, common.Address{}, 100, false, false)
		in := drainInputs(h, 100)
		in.Contracts = redistribution.SingleAt(swOld, h.main)
		rv, _, err := StartJoinEarlyDrain(in)
		if err != nil || rv != nil {
			t.Fatalf("drain without a known contract: rv %v, err %v", rv != nil, err)
		}
		if !laneKeyExists(t, h) || len(h.log.list()) != 0 {
			t.Fatalf("key kept %v, calls %v", laneKeyExists(t, h), h.log.list())
		}
	})
}

// TestRevealPendingReportsDrain: with nothing pending on the main play,
// the API's RevealPending reports the drain's owed reveal and its deadline
// (#1008). Mutation caught: RevealPending ignores the drain.
func TestRevealPendingReportsDrain(t *testing.T) {
	t.Parallel()
	h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
	h.state.SetCurrentBlock(h.chain.block())
	storeLaneRound(t, h, swS-1, swNew, 100, false, true)
	if pending, _ := h.agent.RevealPending(); pending {
		t.Fatal("the main play has nothing pending")
	}
	h.agent.drain = laneRevealer(t, h)
	pending, safe := h.agent.RevealPending()
	if !pending || safe != (swS-1)*ljL+ljL/2-1 {
		t.Fatalf("pending %v, safe to restart after %d", pending, safe)
	}
}

// TestRevealerPairCoversLane: the stop guard over the main and the drain
// Revealer reports the drain's pending reveal and, on a stop, sends it
// (#1008). Mutations caught: Pending ignores the lane; Wait skips it.
func TestRevealerPairCoversLane(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		h.state.SetCurrentBlock(h.chain.block())
		storeLaneRound(t, h, swS-1, swNew, 100, false, true)
		pair := RevealerPair{Main: h.agent.revealer, Lane: laneRevealer(t, h)}
		round, deadline, ok := pair.Pending()
		if !ok || round != swS-1 || deadline != (swS-1)*ljL+ljL/2 {
			t.Fatalf("pending %v round %d deadline %d", ok, round, deadline)
		}
		if err := pair.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.only(t, "reveal", "new")
	})
}

// TestJoinEarlyDrainEstimateAhead: the estimated head is past the lane
// round's claim start, as after a downtime in which blocks came slower
// than the block time, while the real head is still in its reveal phase.
// The key is not deleted on the estimate: the reveal is sent, and the key
// goes once it is mined (#1008). Mutation caught: dropping the round on
// the estimate alone.
func TestJoinEarlyDrainEstimateAhead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		h.state.SetCurrentBlock(h.chain.block())
		storeLaneRound(t, h, swS-1, swNew, 100, false, true)
		in := drainInputs(h, 100)
		in.Block = (swS-1)*ljL + ljL/2 + 5 // the estimate: claim phase
		rv, refusal, err := StartJoinEarlyDrain(in)
		if err != nil || refusal != nil || rv == nil {
			t.Fatalf("drain: rv %v refusal %v err %v", rv != nil, refusal, err)
		}
		time.Sleep(time.Duration(ljL/4) * testBlockTime)
		synctest.Wait()
		_ = rv.Close()
		h.only(t, "reveal", "new")
		if laneKeyExists(t, h) {
			t.Fatal("the key was kept after the reveal was mined")
		}
	})
	// the same estimate with a real head that cannot be read: the key
	// stays for the next start
	synctest.Test(t, func(t *testing.T) {
		h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
		storeLaneRound(t, h, swS-1, swNew, 100, false, true)
		h.state.SetCurrentBlock((swS-1)*ljL + ljL/2 + 5)
		h.agent.revealer.backend = headFails{h.chain}
		in := drainInputs(h, 100)
		in.Block = (swS-1)*ljL + ljL/2 + 5
		rv, _, err := StartJoinEarlyDrain(in)
		if err != nil {
			t.Fatal(err)
		}
		if rv != nil {
			time.Sleep(10 * testBlockTime)
			synctest.Wait()
			_ = rv.Close()
		}
		if !laneKeyExists(t, h) {
			t.Fatal("the key was deleted on an estimate that no real head confirmed")
		}
	})
}
