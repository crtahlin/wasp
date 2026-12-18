// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"fmt"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

// useNewContract resolves redistribution-use-new-contract (#1001): the new
// redistribution contract the main play uses from this start, or the zero
// address when the setting is off. It is the compiled-in contract on chain
// 100, and on a test chain the join-early test override; on any other
// chain, or with a bad override, the setting is refused, which the caller
// raises with the other pending refusals after the early reveals.
func useNewContract(o JoinEarlyOptions, chainID int64) (common.Address, error) {
	if !o.UseNewContract {
		return common.Address{}, nil
	}
	addr, err := newContractAddress(o, chainID)
	if err == nil && addr == (common.Address{}) {
		err = fmt.Errorf("chain %d has no new redistribution contract", chainID)
	}
	if err != nil {
		return common.Address{}, fmt.Errorf("redistribution-use-new-contract: %w", err)
	}
	return addr, nil
}

// newContractAddress is the chain's new redistribution contract, whatever
// the settings: the compiled-in one on chain 100, the join-early test
// override on a test chain; zero when the chain has none.
func newContractAddress(o JoinEarlyOptions, chainID int64) (common.Address, error) {
	settings := joinearly.Options{OverrideUntilRound: o.OverrideUntil}
	addr, err := joinearly.ParseAddress(o.OverrideAddress)
	if err != nil {
		return common.Address{}, err
	}
	settings.OverrideAddress = addr
	if err := settings.Validate(); err != nil {
		return common.Address{}, err
	}
	lane, ok, err := settings.ForChain(chainID)
	if err != nil || !ok {
		return common.Address{}, err
	}
	return lane.Address, nil
}

// redistributionABIFor is the ABI the node drives a redistribution
// contract with: the new contract's own (v0.9.5) for newAddr, the
// profile's for any other.
func redistributionABIFor(addr, newAddr common.Address, profileABI abi.ABI) abi.ABI {
	if newAddr != (common.Address{}) && addr == newAddr {
		return joinearly.MustParseABI()
	}
	return profileABI
}

// earlierRecord is the contract a round committed before this start went
// to when no commit transaction of it is stored: the one the persisted
// chain state names, or, with none persisted, the configured one, which a
// build before the persisted chain state committed to.
func earlierRecord(persisted common.Address, havePersisted bool, configured common.Address) common.Address {
	if havePersisted && persisted != (common.Address{}) {
		return persisted
	}
	return configured
}

// routeEarlierRounds sets up the main Revealer's earlier-contract routing
// when the contract played now differs from record, the one a round before
// this start went to: after a restart into or out of
// redistribution-use-new-contract. It reports whether it did; with the
// same contract the Revealer is left as it was.
func routeEarlierRounds(rv *storageincentives.Revealer, contract, record common.Address, forAddress func(common.Address) redistribution.Contract) bool {
	if record == contract {
		return false
	}
	rv.SetEarlierContract(contract, record, forAddress)
	return true
}
