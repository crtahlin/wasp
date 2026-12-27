// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionMock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// TestRevealCarriesFirstBlockPricing checks that the first-block reveal's
// gas limit and tip floor reach the request (wasp #1060): a set gas limit
// is what keeps prepareTransaction from estimating, which reverts before
// the reveal phase.
func TestRevealCarriesFirstBlockPricing(t *testing.T) {
	t.Parallel()

	floor := big.NewInt(100_000_000)
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		gasLimit uint64
		minTip   *big.Int
	}{
		{"plain", context.Background(), 0, nil},
		{"first block", redistribution.WithMinTip(sctx.SetGasLimit(context.Background(), 800_000), floor), 800_000, floor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got *transaction.TxRequest
			txHash := common.HexToHash("0x1")
			contract := redistribution.New(
				swarm.RandAddress(t),
				common.HexToAddress("0x2"),
				log.Noop,
				transactionMock.New(
					transactionMock.WithSendFunc(func(_ context.Context, request *transaction.TxRequest, _ int) (common.Hash, error) {
						got = request
						return txHash, nil
					}),
					transactionMock.WithWaitForReceiptFunc(func(context.Context, common.Hash) (*types.Receipt, error) {
						return &types.Receipt{Status: 1}, nil
					}),
				),
				common.HexToAddress("0x3"),
				redistributionContractABI,
				0,
			)

			if _, err := contract.Reveal(tc.ctx, 10, common.Hex2Bytes("hash"), common.Hex2Bytes("nonce"), nil); err != nil {
				t.Fatal(err)
			}
			if got == nil {
				t.Fatal("no reveal sent")
			}
			if got.GasLimit != tc.gasLimit {
				t.Fatalf("gas limit %d, want %d", got.GasLimit, tc.gasLimit)
			}
			if (got.MinTipCap == nil) != (tc.minTip == nil) || (tc.minTip != nil && got.MinTipCap.Cmp(tc.minTip) != 0) {
				t.Fatalf("tip floor %v, want %v", got.MinTipCap, tc.minTip)
			}
		})
	}
}
