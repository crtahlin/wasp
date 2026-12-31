// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	signermock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	storemock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// A request with MinTipCap is signed with a tip of at least that value and
// a fee cap raised by the same amount; a tip already above it, or a fixed
// gas price, is kept (wasp #1060). The fee cap multiple then applies on top
// of the raised tip.
func TestSendMinTipCap(t *testing.T) {
	t.Parallel()

	const base, tip = 1000, 3
	suggestedCap := big.NewInt(2*base + tip)

	for _, tc := range []struct {
		name     string
		minTip   *big.Int
		gasPrice *big.Int
		multiple uint64
		wantTip  *big.Int
		wantCap  *big.Int
	}{
		// without a multiple, a send gets DefaultBaseFeeMultiple (#936)
		{"none", nil, nil, 0, big.NewInt(tip), big.NewInt(transaction.DefaultBaseFeeMultiple*base + tip)},
		{"raised", big.NewInt(500), nil, 0, big.NewInt(500), big.NewInt(transaction.DefaultBaseFeeMultiple*base + 500)},
		{"below the suggestion", big.NewInt(2), nil, 0, big.NewInt(tip), big.NewInt(transaction.DefaultBaseFeeMultiple*base + tip)},
		{"raised, with the fee cap multiple", big.NewInt(500), nil, 4, big.NewInt(500), big.NewInt(4*base + 500)},
		{"fixed gas price", big.NewInt(500), big.NewInt(5000), 0, big.NewInt(5000 - base), big.NewInt(5000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var signed *types.Transaction
			recipient := common.HexToAddress("0xabcd")
			svc, err := transaction.NewService(log.Noop, common.HexToAddress("0xddff"),
				backendmock.New(
					backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error { return nil }),
					backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { return 1, nil }),
					backendmock.WithSuggestedFeeAndTipFunc(func(_ context.Context, gasPrice *big.Int, _ int) (*big.Int, *big.Int, error) {
						if gasPrice != nil {
							return new(big.Int).Set(gasPrice), new(big.Int).Sub(gasPrice, big.NewInt(base)), nil
						}
						return new(big.Int).Set(suggestedCap), big.NewInt(tip), nil
					}),
					backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
						return &types.Header{Number: big.NewInt(10), BaseFee: big.NewInt(base)}, nil
					}),
				),
				signermock.New(signermock.WithSignTxFunc(func(tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
					signed = tx
					return tx, nil
				})),
				storemock.NewStateStore(),
				big.NewInt(5),
				monitormock.New(monitormock.WithWatchTransactionFunc(func(common.Hash, uint64) (<-chan types.Receipt, <-chan error, error) {
					return nil, nil, nil
				})),
				0,
			)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, svc)

			request := &transaction.TxRequest{
				To:                 &recipient,
				GasLimit:           100_000,
				Value:              big.NewInt(0),
				GasPrice:           tc.gasPrice,
				MinTipCap:          tc.minTip,
				MinBaseFeeMultiple: tc.multiple,
			}
			if _, err := svc.Send(context.Background(), request, 0); err != nil {
				t.Fatal(err)
			}
			if signed == nil {
				t.Fatal("nothing signed")
			}
			if signed.GasTipCap().Cmp(tc.wantTip) != 0 {
				t.Fatalf("tip %s, want %s", signed.GasTipCap(), tc.wantTip)
			}
			if signed.GasFeeCap().Cmp(tc.wantCap) != 0 {
				t.Fatalf("fee cap %s, want %s", signed.GasFeeCap(), tc.wantCap)
			}
		})
	}
}
