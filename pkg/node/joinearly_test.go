// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

var oldMainnetAddr = common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")

// owedLaneRound is the lane round the tests store, committed on chain 100.
const owedLaneRound = 329000

// joinEarlySetup is a main Revealer on a store, with an owed lane round
// in the lane's key when owed is set, and lastBlock as the last block seen
// (0: not known).
func joinEarlySetup(t *testing.T, owed bool, lastBlock uint64) (*storageincentives.Revealer, storage.StateStorer) {
	t.Helper()
	return joinEarlySetupRevealed(t, owed, false, 100, lastBlock)
}

// joinEarlySetupRevealed is joinEarlySetup with the lane round revealed
// when revealed is set, committed on chain committedOn.
func joinEarlySetupRevealed(t *testing.T, owed, revealed bool, committedOn int64, lastBlock uint64) (*storageincentives.Revealer, storage.StateStorer) {
	t.Helper()
	store := mock.NewStateStore()
	txs := transactionmock.New()
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, erc20mock.New(), txs)
	if err != nil {
		t.Fatal(err)
	}
	if owed {
		lane, err := storageincentives.NewJoinEarlyState(state, joinearly.MainnetAddress, committedOn)
		if err != nil {
			t.Fatal(err)
		}
		if err := lane.SetCommitKey(owedLaneRound, []byte{1}); err != nil {
			t.Fatal(err)
		}
		if revealed {
			lane.SetHasRevealed(owedLaneRound)
		}
	}
	if lastBlock != 0 {
		state.SetCurrentBlock(lastBlock)
	}
	main := storageincentives.NewRevealer(state, nil, txs, backendmock.New(), func() time.Duration { return time.Second }, 152, log.Noop)
	return main, store
}

// TestJoinEarlyRefusalAfterLaneReveal: an invalid or refused join-early
// setting is returned as a pending refusal, never raised before the lane;
// an owed lane round on the endpoint's chain builds the lane, reveal and
// claim only, whatever the setting, the overrides, the main address or
// the round, and registers the pair as the stop guard; a round owed on
// another chain builds nothing and refuses; a round past its reveal
// deadline builds nothing (spec section 5, "Start refusals" and "When the
// lane is built"; section 1, "The chain must match"). Mutations caught:
// returning the refusal before the lane is built; building the lane only
// when the setting is on; only on a qualifying chain; ignoring the stored
// chain; counting a round past its deadline as owed.
func TestJoinEarlyRefusalAfterLaneReveal(t *testing.T) {
	t.Parallel()
	valid := JoinEarlyOptions{Enabled: true, WatchBlocks: 20, PrecedenceRounds: 4}
	off := JoinEarlyOptions{WatchBlocks: 20, PrecedenceRounds: 4}
	override := JoinEarlyOptions{Enabled: true, WatchBlocks: 20, OverrideAddress: "0x0000000000000000000000000000000000001234", OverrideUntil: 9}
	for _, tc := range []struct {
		name     string
		opts     JoinEarlyOptions
		chainID  int64
		mainAddr common.Address
		owed     bool
		block    uint64
		refused  bool
		lane     bool
		plays    bool
	}{
		{name: "valid on mainnet", opts: valid, chainID: 100, mainAddr: oldMainnetAddr, lane: true, plays: true},
		{name: "off, nothing owed", opts: off, chainID: 100, mainAddr: oldMainnetAddr},
		{name: "off, owed", opts: off, chainID: 100, mainAddr: oldMainnetAddr, owed: true, lane: true},
		{name: "precedence 65, owed", opts: JoinEarlyOptions{Enabled: true, PrecedenceRounds: 65}, chainID: 100, mainAddr: oldMainnetAddr, owed: true, refused: true, lane: true},
		{name: "precedence 65, nothing owed", opts: JoinEarlyOptions{Enabled: true, PrecedenceRounds: 65}, chainID: 100, mainAddr: oldMainnetAddr, refused: true},
		{name: "watch blocks unset is valid", opts: JoinEarlyOptions{Enabled: true, PrecedenceRounds: 4}, chainID: 100, mainAddr: oldMainnetAddr, lane: true, plays: true},
		{name: "override on mainnet, owed", opts: override, chainID: 100, mainAddr: oldMainnetAddr, owed: true, refused: true, lane: true},
		{name: "override on Sepolia, owed on chain 100", opts: override, chainID: 11155111, mainAddr: oldMainnetAddr, owed: true, refused: true},
		{name: "Sepolia endpoint, owed on chain 100", opts: valid, chainID: 11155111, mainAddr: oldMainnetAddr, owed: true, refused: true},
		{name: "Sepolia, nothing owed", opts: valid, chainID: 11155111, mainAddr: oldMainnetAddr},
		{name: "main address equals the lane's, owed", opts: valid, chainID: 100, mainAddr: joinearly.MainnetAddress, owed: true, lane: true},
		{name: "main address equals the lane's, nothing owed", opts: valid, chainID: 100, mainAddr: joinearly.MainnetAddress},
		{name: "owed in its reveal phase", opts: off, chainID: 100, mainAddr: oldMainnetAddr, owed: true, block: owedLaneRound*152 + 75, lane: true},
		{name: "owed round past its reveal deadline", opts: off, chainID: 100, mainAddr: oldMainnetAddr, owed: true, block: owedLaneRound*152 + 76},
		{name: "test chain with both overrides", opts: JoinEarlyOptions{Enabled: true, WatchBlocks: 5, OverrideAddress: "0x0000000000000000000000000000000000001234", OverrideUntil: 9}, chainID: 4242, mainAddr: oldMainnetAddr, lane: true, plays: true},
		// the main play's switch round, version 1's round since #947:
		// before it the lane plays; once the last block seen is in it or
		// later the main play plays the new contract and there is nothing
		// to join
		{name: "valid, a round today", opts: valid, chainID: 100, mainAddr: oldMainnetAddr, block: 327970*152 + 100, lane: true, plays: true},
		{name: "valid, after the switch round", opts: valid, chainID: 100, mainAddr: oldMainnetAddr, block: 329990*152 + 100},
		{name: "valid, the round before the main play switches", opts: valid, chainID: 100, mainAddr: oldMainnetAddr, block: (joinearly.MainnetUntilRound-1)*152 + 100, lane: true, plays: true},
		{name: "valid, main play switch round past, nothing owed", opts: valid, chainID: 100, mainAddr: oldMainnetAddr, block: joinearly.MainnetUntilRound * 152},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			main, store := joinEarlySetup(t, tc.owed, tc.block)
			b := &Bee{revealGuard: main}
			lane, refusal, err := b.startJoinEarly(joinEarlyInputs{
				opts: tc.opts, chainID: tc.chainID, mainAddr: tc.mainAddr, main: main,
				txService: transactionmock.New(), logs: backendmock.New(), store: store,
				overlay: swarm.RandAddress(t), owner: common.Address{}, logger: log.Noop,
				roundLength: 152, blockTime: func() time.Duration { return 5 * time.Second },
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

// countingLogs counts eth_getLogs calls.
type countingLogs struct{ n int }

func (c *countingLogs) FilterLogs(context.Context, ethereum.FilterQuery) ([]types.Log, error) {
	c.n++
	return nil, nil
}

// TestSettingOffNoLane: with the setting off and no lane round in the
// state, no lane is built, the stop guard stays the main Revealer, no log
// is read and nothing is refused, so the node runs main's code paths
// (#1001, spec section 11). Mutation caught: building the lane whatever
// the setting.
func TestSettingOffNoLane(t *testing.T) {
	t.Parallel()
	for _, chainID := range []int64{100, 11155111, 4242} {
		main, store := joinEarlySetup(t, false, 0)
		b := &Bee{revealGuard: main}
		logs := &countingLogs{}
		lane, refusal, err := b.startJoinEarly(joinEarlyInputs{
			opts: JoinEarlyOptions{PrecedenceRounds: 4}, chainID: chainID, mainAddr: oldMainnetAddr, main: main,
			txService: transactionmock.New(), logs: logs, store: store,
			overlay: swarm.RandAddress(t), logger: log.Noop, roundLength: 152, blockTime: func() time.Duration { return time.Second },
		})
		if lane != nil || refusal != nil || err != nil {
			t.Fatalf("chain %d: lane %v, refusal %v, err %v; want none", chainID, lane != nil, refusal, err)
		}
		if b.revealGuard != revealGuard(main) || logs.n != 0 {
			t.Fatalf("chain %d: guard changed or %d log reads", chainID, logs.n)
		}
		// redistribution-use-new-contract off: no new contract, no
		// refusal
		if addr, err := useNewContract(JoinEarlyOptions{PrecedenceRounds: 4}, chainID); addr != (common.Address{}) || err != nil {
			t.Fatalf("chain %d: use-new-contract off gives %s, %v", chainID, addr, err)
		}
	}
}

// TestJoinEarlyClaimOnlyAfterRestart: a revealed lane round inside its
// claim phase, with the setting off, builds the lane for its claim only;
// after its claim phase, or when it was committed on another chain, no
// lane is built and nothing is refused (code review round 1, W3).
// Mutation caught: dropping revealed rounds from the live rounds.
func TestJoinEarlyClaimOnlyAfterRestart(t *testing.T) {
	t.Parallel()
	off := JoinEarlyOptions{PrecedenceRounds: 4}
	for _, tc := range []struct {
		name        string
		committedOn int64
		block       uint64
		lane        bool
	}{
		{"in its claim phase", 100, owedLaneRound*152 + 100, true},
		{"after its claim phase", 100, (owedLaneRound + 1) * 152, false},
		{"committed on another chain", 11155111, owedLaneRound*152 + 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			main, store := joinEarlySetupRevealed(t, true, true, tc.committedOn, tc.block)
			b := &Bee{revealGuard: main}
			lane, refusal, err := b.startJoinEarly(joinEarlyInputs{
				opts: off, chainID: 100, mainAddr: oldMainnetAddr, main: main,
				txService: transactionmock.New(), logs: backendmock.New(), store: store,
				overlay: swarm.RandAddress(t), logger: log.Noop, roundLength: 152, blockTime: func() time.Duration { return time.Second },
			})
			if err != nil || refusal != nil {
				t.Fatalf("err %v refusal %v", err, refusal)
			}
			if (lane != nil) != tc.lane {
				t.Fatalf("lane built %v, want %v", lane != nil, tc.lane)
			}
			if lane != nil {
				t.Cleanup(func() { _ = b.revealGuard.Close() })
				if lane.Plays() {
					t.Fatal("a claim-only lane plays")
				}
			}
		})
	}
}

// TestUseNewContract: redistribution-use-new-contract resolves to the
// compiled-in new contract on chain 100 and to the test override on a test
// chain, and is refused on any other chain or with an override on chain
// 100 (#1001). Mutations caught: accepting it on Sepolia or on a test
// chain without the override; ignoring the override.
func TestUseNewContract(t *testing.T) {
	t.Parallel()
	override := "0x2524f04d30f8B3e78927FBbF4bCd32a5ce1F6a5C"
	for _, tc := range []struct {
		name    string
		o       JoinEarlyOptions
		chainID int64
		want    common.Address
		refused bool
	}{
		{name: "off", o: JoinEarlyOptions{}, chainID: 100},
		{name: "off on any chain", o: JoinEarlyOptions{}, chainID: 5},
		{name: "mainnet", o: JoinEarlyOptions{UseNewContract: true}, chainID: 100, want: joinearly.MainnetAddress},
		{name: "sepolia", o: JoinEarlyOptions{UseNewContract: true}, chainID: 11155111, refused: true},
		{name: "test chain without override", o: JoinEarlyOptions{UseNewContract: true}, chainID: 12345, refused: true},
		{name: "test chain with override", o: JoinEarlyOptions{UseNewContract: true, OverrideAddress: override, OverrideUntil: 50}, chainID: 12345, want: common.HexToAddress(override)},
		{name: "override on mainnet", o: JoinEarlyOptions{UseNewContract: true, OverrideAddress: override, OverrideUntil: 50}, chainID: 100, refused: true},
		{name: "bad override", o: JoinEarlyOptions{UseNewContract: true, OverrideAddress: "0x12", OverrideUntil: 50}, chainID: 12345, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := useNewContract(tc.o, tc.chainID)
			if (err != nil) != tc.refused {
				t.Fatalf("refusal %v, want refused %v", err, tc.refused)
			}
			if err != nil && !strings.Contains(err.Error(), "redistribution-use-new-contract") {
				t.Fatalf("refusal does not name the setting: %v", err)
			}
			if got != tc.want {
				t.Fatalf("address %s, want %s", got, tc.want)
			}
		})
	}
}

// TestPlanLotteryUseNew: with the setting resolved, the main play's
// set plays the new contract and the record starts from it without a
// persisted one; a refused start plays nothing new and keeps the
// persisted record; a persisted record that names the other contract is
// no refusal (#1001, #947). Mutations caught: switching on a refused
// start; refusing on an address change.
func TestPlanLotteryUseNew(t *testing.T) {
	t.Parallel()
	local := chainprofile.Gnosis()
	local.ChainID = 12345
	local.Contracts.Redistribution = common.HexToAddress("0x8000000000000000000000000000000000000001")
	newAddr := common.HexToAddress("0x8000000000000000000000000000000000000009")
	persisted := storageincentives.ChainState{RoundLength: 152, ChainID: 12345, RedistributionAddress: local.Contracts.Redistribution}

	p := planLottery(lotteryInputs{profile: local, chainID: 12345, owedRound: 9, owed: true, useNew: newAddr})
	if p.refusal != nil || !p.startEarlyReveal || p.useNew != newAddr || p.persist.RedistributionAddress != newAddr {
		t.Fatalf("refusal %v, early reveal %v, use new %s, persist %s", p.refusal, p.startEarlyReveal, p.useNew, p.persist.RedistributionAddress)
	}

	refused := planLottery(lotteryInputs{pending: errors.New("bogus"), profile: local, chainID: 12345, persisted: persisted, havePersisted: true, owedRound: 9, owed: true, useNew: newAddr})
	if refused.useNew != (common.Address{}) || !refused.startEarlyReveal || refused.persist.RedistributionAddress != local.Contracts.Redistribution {
		t.Fatalf("refused start: use new %s, early reveal %v, persist %s", refused.useNew, refused.startEarlyReveal, refused.persist.RedistributionAddress)
	}

	back := storageincentives.ChainState{RoundLength: 152, ChainID: 12345, RedistributionAddress: newAddr}
	off := planLottery(lotteryInputs{profile: local, chainID: 12345, persisted: back, havePersisted: true, owedRound: 9, owed: true})
	if off.refusal != nil || !off.startEarlyReveal || off.useNew != (common.Address{}) {
		t.Fatalf("off again: refusal %v, early reveal %v, use new %s", off.refusal, off.startEarlyReveal, off.useNew)
	}
}

// TestPlayedContracts: redistribution-use-new-contract plays the new
// contract from round 0 while the switch round is ahead, changes nothing
// once the last block seen is at or past it, and pins an unlisted test
// chain address; off, the list's own selection plays (#947). Mutations
// caught: ignoring the setting; keeping the floor after the switch.
func TestPlayedContracts(t *testing.T) {
	t.Parallel()
	oldAddr, newAddr, other := common.HexToAddress("0x01"), common.HexToAddress("0x02"), common.HexToAddress("0x03")
	abiJSON := config.Mainnet.RedistributionVersions[0].ABI
	versions := []config.ContractVersion{{Address: oldAddr, ABI: abiJSON}, {Address: newAddr, ABI: abiJSON, FromRound: 100}}
	built := map[common.Address]redistribution.Contract{}
	v, err := redistribution.NewVersioned(versions, func(a common.Address, _ abi.ABI) redistribution.Contract {
		c := &namedContract{addr: a}
		built[a] = c
		return c
	})
	if err != nil {
		t.Fatal(err)
	}
	at := func(block uint64) func() (uint64, time.Time) {
		return func() (uint64, time.Time) { return block, time.Time{} }
	}
	for _, tc := range []struct {
		name   string
		useNew common.Address
		block  uint64
		at50   common.Address
		at100  common.Address
	}{
		{"off", common.Address{}, 0, oldAddr, newAddr},
		{"on before the switch", newAddr, 99 * 152, newAddr, newAddr},
		{"on, no block seen", newAddr, 0, newAddr, newAddr},
		{"on after the switch: nothing to do", newAddr, 100 * 152, oldAddr, newAddr},
		{"unlisted test chain address", other, 0, other, other},
	} {
		cs := playedContracts(log.Noop, v, tc.useNew, at(tc.block), 152)
		if got := cs.AddressForRound(50); got != tc.at50 {
			t.Errorf("%s: round 50 plays %s, want %s", tc.name, got, tc.at50)
		}
		if got := cs.AddressForRound(100); got != tc.at100 {
			t.Errorf("%s: round 100 plays %s, want %s", tc.name, got, tc.at100)
		}
		if got := cs.ForRound(50).(*namedContract).addr; got != tc.at50 {
			t.Errorf("%s: round 50 contract %s, want %s", tc.name, got, tc.at50)
		}
	}
}

// namedContract is a redistribution contract that knows its address.
type namedContract struct {
	redistribution.Contract
	addr common.Address
}
