// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	statestore "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
)

// noReceipts answers every receipt read with an error; the records come
// from the store.
type noReceipts struct{}

func (noReceipts) TransactionReceipt(context.Context, common.Hash) (*types.Receipt, error) {
	return nil, errors.New("not found")
}

type storedGas struct {
	Round uint64 `json:"round"`
	Gas   uint64 `json:"gas"`
}

// TestRedistributionStatusFundsCheckGas is T13 of the funds-check spec
// (#910): /redistributionstate shows fundsCheckGas from the stored
// records, and minimumGasFunds follows the formula with
// fees.funds-check.gas-from-receipts on and is today's with it off.
// Mutation caught: leaving fundsCheckGas unset in the handler.
func TestRedistributionStatusFundsCheckGas(t *testing.T) {
	t.Parallel()

	const price = 3
	for _, tc := range []struct {
		name     string
		on       bool
		claim    bool   // a claim is recorded
		claimGas uint64 // fundsCheckGas.claim
		perRound uint64
		minimum  int64 // in gas; the response is this times the price
	}{
		{"key on", true, true, 900_000, 1_800_000, 9_000_000},
		{"key off", false, true, 900_000, 1_800_000, 3_750_000},
		// no claim recorded: perRound counts 250,000 for it
		{"key on, no claim", true, false, 0, 1_150_000, 5_750_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := statestore.NewStateStore()
			if err := store.Put("redistribution_state", storageincentives.Status{Round: 1, Block: 16}); err != nil {
				t.Fatal(err)
			}
			// the records of chain 100, in the stored format of the spec
			records := map[string]any{
				"chainId": 100,
				"commit":  []storedGas{{Round: 1, Gas: 160_000}, {Round: 2, Gas: 400_000}},
				"reveal":  []storedGas{{Round: 1, Gas: 500_000}},
			}
			if tc.claim {
				records["claim"] = []storedGas{{Round: 1, Gas: 900_000}}
			}
			if err := store.Put("redistribution_gas_used", records); err != nil {
				t.Fatal(err)
			}
			var opts []storageincentives.AgentOption
			if tc.on {
				opts = append(opts, storageincentives.WithFundsCheckGasFromReceipts(true))
			}
			srv, _, _, _, _ := newTestServer(t, testServerOptions{
				StateStorer:             store,
				RedistributionGasReader: noReceipts{},
				RedistributionAgentOpts: opts,
				BackendOpts: []backendmock.Option{
					backendmock.WithBalanceAt(func(context.Context, common.Address, *big.Int) (*big.Int, error) {
						return big.NewInt(1), nil
					}),
					backendmock.WithSuggestedFeeAndTipFunc(func(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
						return big.NewInt(price), big.NewInt(1), nil
					}),
				},
			})
			var got api.RedistributionStatusResponse
			jsonhttptest.Request(t, srv, http.MethodGet, "/redistributionstate", http.StatusOK,
				jsonhttptest.WithUnmarshalJSONResponse(&got),
			)
			g := got.FundsCheckGas
			if g.Active != tc.on || g.Commit != 400_000 || g.Reveal != 500_000 || g.Claim != tc.claimGas || g.PerRound != tc.perRound || g.Rounds != 5 {
				t.Fatalf("fundsCheckGas %+v", g)
			}
			if want := big.NewInt(tc.minimum * price); got.MinimumGasFunds == nil || got.MinimumGasFunds.Cmp(want) != 0 {
				t.Fatalf("minimumGasFunds %v, want %s", got.MinimumGasFunds, want)
			}
			if got.HasSufficientFunds {
				t.Fatal("hasSufficientFunds with a balance of 1 wei")
			}
		})
	}
}
