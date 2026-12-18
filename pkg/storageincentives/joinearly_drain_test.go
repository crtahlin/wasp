// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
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
	rd := RoundData{CommitKey: []byte{1}, HasRevealed: revealed, Contract: &target, ChainID: &chain}
	if tx {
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
	for _, withTx := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h := newSwitchHarness(t, (swS-1)*ljL+ljL/4)
			h.state.SetCurrentBlock(h.chain.block())
			storeLaneRound(t, h, swS-1, swNew, 100, false, withTx)
			rv, refusal, err := StartJoinEarlyDrain(drainInputs(h, 100))
			if err != nil || refusal != nil || rv == nil {
				t.Fatalf("drain: rv %v refusal %v err %v", rv != nil, refusal, err)
			}
			time.Sleep(time.Duration(ljL/4) * testBlockTime)
			synctest.Wait()
			if err := rv.Close(); err != nil {
				t.Fatal(err)
			}
			h.only(t, "reveal", "new")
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
