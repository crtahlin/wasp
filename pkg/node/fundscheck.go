// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// newLotteryState builds the storage-lottery state with the gas records
// of the funds check on chainID, read with receipts. The records are
// collected whatever fees.funds-check.gas-from-receipts says (#910).
func newLotteryState(logger log.Logger, ethAddress common.Address, store storage.StateStorer, txs transaction.Service, chainID int64, receipts storageincentives.ReceiptReader) (*storageincentives.RedistributionState, error) {
	state, err := storageincentives.NewRedistributionState(logger, ethAddress, store, nil, txs)
	if err != nil {
		return nil, err
	}
	state.UseGasRecords(chainID, receipts)
	return state, nil
}

// lotteryAgentOptions are the agent's options: the join-early drain's
// pending reveal, and fees.funds-check.gas-from-receipts of the profile.
func lotteryAgentOptions(drain *storageincentives.Revealer, p chainprofile.Profile) []storageincentives.AgentOption {
	return append(drainAgentOptions(drain), storageincentives.WithFundsCheckGasFromReceipts(p.Fees.FundsCheckGasFromReceipts))
}
