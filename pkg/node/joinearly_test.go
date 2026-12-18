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
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

var oldMainnetAddr = common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")

// joinEarlySetup is a main Revealer on a store, with an owed lane round
// in the lane's key when owed is set.
func joinEarlySetup(t *testing.T, owed bool) (*storageincentives.Revealer, storage.StateStorer) {
	t.Helper()
	store := mock.NewStateStore()
	txs := transactionmock.New()
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, erc20mock.New(), txs)
	if err != nil {
		t.Fatal(err)
	}
	if owed {
		lane, err := storageincentives.NewJoinEarlyState(state, joinearly.MainnetAddress, 100)
		if err != nil {
			t.Fatal(err)
		}
		if err := lane.SetCommitKey(329000, []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	main := storageincentives.NewRevealer(state, nil, txs, backendmock.New(), func() time.Duration { return time.Second }, 152, log.Noop)
	return main, store
}

// TestJoinEarlyRefusalAfterLaneReveal: an invalid or refused join-early
// setting is returned as a pending refusal, never raised before the lane;
// an owed lane round builds the lane, reveal and claim only, whatever the
// setting, the chain, the overrides or the main address, and registers the
// pair as the stop guard (spec section 5, "Start refusals" and "When the
// lane is built"). Mutations caught: returning the refusal before the lane
// is built; building the lane only when the setting is on; only on a
// qualifying chain.
func TestJoinEarlyRefusalAfterLaneReveal(t *testing.T) {
	t.Parallel()
	valid := JoinEarlyOptions{Enabled: true, WatchBlocks: 20, PrecedenceRounds: 4}
	for _, tc := range []struct {
		name     string
		opts     JoinEarlyOptions
		chainID  int64
		mainAddr common.Address
		owed     bool
		refused  bool
		lane     bool
		plays    bool
	}{
		{"valid on mainnet", valid, 100, oldMainnetAddr, false, false, true, true},
		{"off, nothing owed", JoinEarlyOptions{WatchBlocks: 20, PrecedenceRounds: 4}, 100, oldMainnetAddr, false, false, false, false},
		{"off, owed", JoinEarlyOptions{WatchBlocks: 20, PrecedenceRounds: 4}, 100, oldMainnetAddr, true, false, true, false},
		{"watch blocks 0, owed", JoinEarlyOptions{Enabled: true, PrecedenceRounds: 4}, 100, oldMainnetAddr, true, true, true, false},
		{"watch blocks 0, nothing owed", JoinEarlyOptions{Enabled: true, PrecedenceRounds: 4}, 100, oldMainnetAddr, false, true, false, false},
		{"override on mainnet, owed", JoinEarlyOptions{Enabled: true, WatchBlocks: 20, OverrideAddress: "0x0000000000000000000000000000000000001234", OverrideUntil: 9}, 100, oldMainnetAddr, true, true, true, false},
		{"override on Sepolia, owed", JoinEarlyOptions{Enabled: true, WatchBlocks: 20, OverrideAddress: "0x0000000000000000000000000000000000001234", OverrideUntil: 9}, 11155111, oldMainnetAddr, true, true, true, false},
		{"Sepolia, owed", valid, 11155111, oldMainnetAddr, true, false, true, false},
		{"Sepolia, nothing owed", valid, 11155111, oldMainnetAddr, false, false, false, false},
		{"main address equals the lane's, owed", valid, 100, joinearly.MainnetAddress, true, false, true, false},
		{"main address equals the lane's, nothing owed", valid, 100, joinearly.MainnetAddress, false, false, false, false},
		{"bad address, owed", JoinEarlyOptions{Enabled: true, WatchBlocks: 20, OverrideAddress: "0xnothex", OverrideUntil: 9}, 4242, oldMainnetAddr, true, true, true, false},
		{"test chain with both overrides", JoinEarlyOptions{Enabled: true, WatchBlocks: 5, OverrideAddress: "0x0000000000000000000000000000000000001234", OverrideUntil: 9}, 4242, oldMainnetAddr, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			main, store := joinEarlySetup(t, tc.owed)
			b := &Bee{revealGuard: main}
			lane, refusal, err := b.startJoinEarly(joinEarlyInputs{
				opts: tc.opts, chainID: tc.chainID, mainAddr: tc.mainAddr, main: main,
				txService: transactionmock.New(), logs: backendmock.New(), store: store,
				overlay: swarm.RandAddress(t), owner: common.Address{}, logger: log.Noop,
			})
			if err != nil {
				t.Fatal(err)
			}
			if (refusal != nil) != tc.refused {
				t.Fatalf("refusal %v, want refused %v", refusal, tc.refused)
			}
			if (lane != nil) != tc.lane {
				t.Fatalf("lane built %v, want %v", lane != nil, tc.lane)
			}
			if lane == nil {
				if b.revealGuard != revealGuard(main) {
					t.Fatal("the stop guard changed without a lane")
				}
				return
			}
			t.Cleanup(func() { _ = b.revealGuard.Close() })
			if lane.Plays() != tc.plays {
				t.Fatalf("lane plays %v, want %v", lane.Plays(), tc.plays)
			}
			pair, ok := b.revealGuard.(storageincentives.RevealerPair)
			if !ok || pair.Main != main || pair.Lane != lane.Revealer() {
				t.Fatalf("stop guard %T, want the pair over both revealers", b.revealGuard)
			}
		})
	}
}
