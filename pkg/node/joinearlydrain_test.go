// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// TestJoinEarlyDrainGuard: with a lane reveal owed in the state rc.2
// left, startJoinEarlyDrain makes the stop guard the pair over the main
// and the drain Revealer, so a stop waits for that reveal; with nothing
// owed the guard stays the main Revealer (#1008). Mutation caught: the
// guard never set to the pair.
func TestJoinEarlyDrainGuard(t *testing.T) {
	t.Parallel()
	const round = 329000
	for _, owed := range []bool{true, false} {
		store := mock.NewStateStore()
		if owed {
			chain := int64(100)
			contract := common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")
			status := storageincentives.NewStatus()
			status.RoundData[round] = storageincentives.RoundData{CommitKey: []byte{1}, Contract: &contract, ChainID: &chain}
			if err := store.Put("redistribution_join_early_state", status); err != nil {
				t.Fatal(err)
			}
		}
		txs := transactionmock.New()
		state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, erc20mock.New(), txs)
		if err != nil {
			t.Fatal(err)
		}
		state.SetCurrentBlock(round*152 + 40)
		main := storageincentives.NewRevealer(state, redistribution.Single(nil), txs, backendmock.New(), func() time.Duration { return time.Second }, 152, log.Noop)
		b := &Bee{revealGuard: main}
		drain, refusal, err := b.startJoinEarlyDrain(storageincentives.JoinEarlyDrainInputs{
			Main: main, Contracts: redistribution.SingleAt(common.HexToAddress("0x01"), nil), ChainID: 100, RoundLength: 152, Logger: log.Noop,
		}, func() time.Duration { return time.Second })
		if err != nil || refusal != nil {
			t.Fatalf("owed %v: refusal %v err %v", owed, refusal, err)
		}
		if !owed {
			if drain != nil || b.revealGuard != revealGuard(main) {
				t.Fatal("nothing owed: the guard changed")
			}
			continue
		}
		if drain == nil {
			t.Fatal("no drain for an owed lane reveal")
		}
		pair, ok := b.revealGuard.(storageincentives.RevealerPair)
		if !ok || pair.Main != main || pair.Lane != drain {
			t.Fatalf("stop guard %T, want the pair over both Revealers", b.revealGuard)
		}
		_ = drain.Close()
	}
}
