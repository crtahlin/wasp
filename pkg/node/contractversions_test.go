// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"errors"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// TestValidateContractVersionsAtStart: the compiled-in lists pass; a
// malformed redistribution or staking list is refused with the reason.
func TestValidateContractVersionsAtStart(t *testing.T) {
	t.Parallel()
	unknown, _ := config.GetByChainID(4242)
	for _, cfg := range []config.ChainConfig{config.Mainnet, config.Testnet, unknown} {
		if err := validateContractVersions(cfg); err != nil {
			t.Fatalf("chain %d: %v", cfg.ChainID, err)
		}
	}
	bad := config.Mainnet
	bad.RedistributionVersions = []config.ContractVersion{{Address: common.HexToAddress("0x1")}, {Address: common.HexToAddress("0x2")}}
	if err := validateContractVersions(bad); !errors.Is(err, config.ErrInvalidContractVersions) {
		t.Fatalf("redistribution: %v", err)
	}
	bad = config.Mainnet
	bad.StakingVersions = nil
	if err := validateContractVersions(bad); !errors.Is(err, config.ErrInvalidContractVersions) {
		t.Fatalf("staking: %v", err)
	}
}

// TestStakingVersionZero: staking does not switch; the node builds it
// from version 0 of the staking list, also when a list had a second
// entry, and on mainnet from the address and ABI v0.1.6-rc.1 uses (#947,
// the #945 spec, section 5). Mutation caught: reading version 1.
func TestStakingVersionZero(t *testing.T) {
	t.Parallel()
	two := []config.ContractVersion{{Address: common.HexToAddress("0x1"), ABI: "a"}, {Address: common.HexToAddress("0x2"), ABI: "b", FromRound: 5}}
	if v := stakingVersion0(two); v.Address != two[0].Address || v.ABI != "a" {
		t.Fatalf("two entries: %+v", v)
	}
	if v := stakingVersion0(config.Mainnet.StakingVersions); v.Address != common.HexToAddress("0xda2a16EE889E7F04980A8d597b48c8D51B9518F4") {
		t.Fatalf("mainnet staking %s", v.Address)
	}
}

// TestConfirmChainAfterRestartKeepsRecord: after a restart whose stored
// record names the new contract with an earlier confirmation block, the
// record seed is the persisted address, so a confirming check before any
// commit of the run writes the later block and keeps the address (#947,
// the #945 spec, section 2). Mutation caught: seeding version 0 or a
// zero address when a record exists (nothing is written).
func TestConfirmChainAfterRestartKeepsRecord(t *testing.T) {
	t.Parallel()
	store := mock.NewStateStore()
	newAddr := config.Mainnet.RedistributionVersions[1].Address
	if err := store.Put("redistribution_chain", storageincentives.ChainState{RoundLength: 152, ConfirmedAtBlock: 100, ChainID: 100, RedistributionAddress: newAddr}); err != nil {
		t.Fatal(err)
	}
	persisted, have, err := loadPersistedChain(log.Noop, store)
	if err != nil || !have {
		t.Fatalf("record not loaded: %v", err)
	}
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, erc20mock.New(), transactionmock.New())
	if err != nil {
		t.Fatal(err)
	}
	rv := storageincentives.NewRevealer(state, nil, transactionmock.New(), backendmock.New(), func() time.Duration { return time.Second }, 152, log.Noop)
	defer rv.Close()
	rv.SetChain(storageincentives.ChainState{RoundLength: 152, ChainID: 100, RedistributionAddress: recordSeed(config.Mainnet.RedistributionVersions, common.Address{}, persisted, have)})
	rv.ConfirmChain(500)
	got, ok, err := storageincentives.LoadChainState(store)
	if err != nil || !ok {
		t.Fatalf("record gone: %v", err)
	}
	if got.ConfirmedAtBlock != 500 || got.RedistributionAddress != newAddr {
		t.Fatalf("record %+v, want block 500 and the new contract", got)
	}
}
