// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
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
