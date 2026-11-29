// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"

	signermock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	storemock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// estimateAnswerError is a JSON-RPC error answer to eth_estimateGas, with
// revert data when data is not empty.
type estimateAnswerError struct {
	code int
	msg  string
	data string
}

func (e estimateAnswerError) Error() string  { return e.msg }
func (e estimateAnswerError) ErrorCode() int { return e.code }
func (e estimateAnswerError) ErrorData() any { return e.data }

var (
	_ rpc.Error     = estimateAnswerError{}
	_ rpc.DataError = estimateAnswerError{}

	// NotStaked() with code 3, as go-ethereum answers a revert
	errRevertWithData = estimateAnswerError{code: 3, msg: "execution reverted", data: "0x039f2e18"}
	// as some endpoints answer a revert: no code 3, no data
	errRevertByMessage = estimateAnswerError{code: -32000, msg: "execution reverted"}
	// code 3 alone, with a message that does not say "execution reverted"
	errRevertByCode = estimateAnswerError{code: 3, msg: "VM Exception while processing transaction: revert"}
)

// estimateService is a transaction service whose gas estimate answers
// estimateErr; signed collects the gas limit of every signed transaction.
func estimateService(t *testing.T, estimateErr error) (transaction.Service, *[]uint64) {
	t.Helper()
	sender := common.HexToAddress("0xddff")
	var signed []uint64
	signer := signermock.New(
		signermock.WithSignTxFunc(func(tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
			signed = append(signed, tx.Gas())
			return tx, nil
		}),
		signermock.WithEthereumAddressFunc(func() (common.Address, error) { return sender, nil }),
	)
	service, err := transaction.NewService(log.Noop, sender,
		backendmock.New(
			backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error { return nil }),
			backendmock.WithEstimateGasFunc(func(context.Context, ethereum.CallMsg) (uint64, error) {
				return 0, estimateErr
			}),
			backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { return 1, nil }),
			backendmock.WithSuggestedFeeAndTipFunc(func(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
				return big.NewInt(3), big.NewInt(2), nil
			}),
		),
		signer,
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
	testutil.CleanupCloser(t, service)
	return service, &signed
}

// Test 13 (reveal-owed spec): a request with NoSendOnEstimateRevert whose
// estimate answers a revert, with code 3 and revert data or with code
// -32000 and "execution reverted", is not signed, stored or sent; the
// error wraps ErrEstimateReverted, ErrNotBroadcast and the estimate's
// error.
func TestEstimateRevertNotSent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		answer estimateAnswerError
	}{
		{"code 3 with revert data", errRevertWithData},
		{"code -32000, execution reverted", errRevertByMessage},
		{"code 3 without execution reverted", errRevertByCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			service, signed := estimateService(t, tc.answer)
			recipient := common.HexToAddress("0xabcd")
			var hooked bool
			txHash, err := service.SendWithHook(context.Background(), &transaction.TxRequest{
				To:                     &recipient,
				Data:                   []byte{1, 2, 3},
				Value:                  big.NewInt(0),
				MinEstimatedGasLimit:   800_000,
				NoSendOnEstimateRevert: true,
			}, 0, func(common.Hash) error { hooked = true; return nil })
			if len(*signed) != 0 || hooked || txHash != (common.Hash{}) {
				t.Fatalf("signed %v, listed %v, hash %s; want nothing signed", *signed, hooked, txHash)
			}
			if !errors.Is(err, transaction.ErrEstimateReverted) || !errors.Is(err, transaction.ErrNotBroadcast) {
				t.Fatalf("error %v; want it to wrap ErrEstimateReverted and ErrNotBroadcast", err)
			}
			var answer estimateAnswerError
			if !errors.As(err, &answer) || answer != tc.answer {
				t.Fatalf("error %v does not carry the estimate's answer", err)
			}
			if pending, err := service.PendingTransactions(); err != nil || len(pending) != 0 {
				t.Fatalf("pending %v, %v; want nothing stored", pending, err)
			}
		})
	}
}
