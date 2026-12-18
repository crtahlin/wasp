// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// Test 15 of docs/experiments/pending-after-reset/spec.md (#985): a
// transaction removed by transaction-reset-nonce-floor is refused with 409
// by POST and DELETE /transactions/{hash}, in the schema of the used-nonce
// answer, with its own message and no usedBy.
func TestTransactionDroppedAtReset(t *testing.T) {
	t.Parallel()

	txHash := common.HexToHash("abcd")
	want := api.TransactionNonceUsedResponse{
		Code:            http.StatusConflict,
		Message:         "transaction was removed by transaction-reset-nonce-floor and is not sent again",
		TransactionHash: txHash,
	}
	dropped := fmt.Errorf("resend: %w", transaction.ErrDroppedAtReset)

	t.Run("POST", func(t *testing.T) {
		t.Parallel()
		testServer, _, _, _, _ := newTestServer(t, testServerOptions{
			TransactionOpts: []mock.Option{
				mock.WithResendTransactionFunc(func(context.Context, common.Hash) (*transaction.ResendResult, error) {
					return nil, dropped
				}),
			},
		})
		jsonhttptest.Request(t, testServer, http.MethodPost, "/transactions/"+txHash.String(), http.StatusConflict,
			jsonhttptest.WithExpectedJSONResponse(want),
		)
	})

	t.Run("DELETE", func(t *testing.T) {
		t.Parallel()
		testServer, _, _, _, _ := newTestServer(t, testServerOptions{
			TransactionOpts: []mock.Option{
				mock.WithCancelTransactionFunc(func(context.Context, common.Hash) (common.Hash, error) {
					return common.Hash{}, dropped
				}),
			},
		})
		jsonhttptest.Request(t, testServer, http.MethodDelete, "/transactions/"+txHash.String(), http.StatusConflict,
			jsonhttptest.WithExpectedJSONResponse(want),
		)
	})
}
