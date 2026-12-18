// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"context"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// OraclePauseReader is implemented by a contract that can tell whether the
// PriceOracle it names is paused (#1001): while it is, adjustPrice() does
// not revert with PriceAlreadyAdjusted(), so such a claim revert is not
// final for the round.
type OraclePauseReader interface {
	OraclePaused(ctx context.Context) (bool, error)
}

var _ OraclePauseReader = (*contract)(nil)

// oraclePausedABI is the PriceOracle's public isPaused flag
// (PriceOracle.sol v0.9.4 and v0.9.5, line 22).
var oraclePausedABI = func() abi.ABI {
	a, err := abi.JSON(strings.NewReader(`[{"inputs":[],"name":"isPaused","outputs":[{"internalType":"bool","name":"","type":"bool"}],"stateMutability":"view","type":"function"}]`))
	if err != nil {
		panic(err)
	}
	return a
}()

// OraclePaused reads OracleContract() on the redistribution contract and
// isPaused() on that oracle, at the latest block.
func (c *contract) OraclePaused(ctx context.Context) (bool, error) {
	data, err := c.incentivesContractABI.Pack("OracleContract")
	if err != nil {
		return false, err
	}
	res, err := c.callTx(ctx, data)
	if err != nil {
		return false, fmt.Errorf("OracleContract(): %w", err)
	}
	out, err := c.incentivesContractABI.Unpack("OracleContract", res)
	if err != nil || len(out) != 1 {
		return false, fmt.Errorf("OracleContract(): %w", err)
	}
	oracle, ok := out[0].(common.Address)
	if !ok {
		return false, fmt.Errorf("OracleContract(): unexpected type %T", out[0])
	}
	data, err = oraclePausedABI.Pack("isPaused")
	if err != nil {
		return false, err
	}
	res, err = c.txService.Call(ctx, &transaction.TxRequest{To: &oracle, Data: data})
	if err != nil {
		return false, fmt.Errorf("isPaused(): %w", err)
	}
	out, err = oraclePausedABI.Unpack("isPaused", res)
	if err != nil || len(out) != 1 {
		return false, fmt.Errorf("isPaused(): %w", err)
	}
	paused, ok := out[0].(bool)
	if !ok {
		return false, fmt.Errorf("isPaused(): unexpected type %T", out[0])
	}
	return paused, nil
}
