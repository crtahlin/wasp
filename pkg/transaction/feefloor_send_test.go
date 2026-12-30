// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"errors"
	"math/big"
	"reflect"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
)

// The send-side tests of docs/experiments/fee-floor-all-transactions/spec.md
// (#936), on the capChain backend of replacement_fee_cap_test.go: base fee
// 1,000 wei, a suggested tip of 3 wei, and a fee history whose tip the test
// sets.

// defaultRequest is a request as the callers of #936 build it: no gas
// price, no fee priority, no multiple, no history tip.
func defaultRequest() *transaction.TxRequest {
	to := common.HexToAddress("0xabcd")
	return &transaction.TxRequest{To: &to, GasLimit: 100_000, Value: big.NewInt(0), Description: "stake deposit"}
}

func storedOf(t *testing.T, svc transaction.Service, txHash common.Hash) *transaction.StoredTransaction {
	t.Helper()
	st, err := svc.StoredTransaction(txHash)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Tests 1 and 2: a default request signed at base fee B has a fee cap of
// at least DefaultBaseFeeMultiple x B + tip, its tip is the history tip,
// and both are stored for its replacements.
func TestDefaultPricingAtSend(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	c.setRewards(big.NewInt(2_000_000))
	c.setBaseFee(1000)
	svc := newCapService(t, c, mock.NewStateStore())

	txHash, err := svc.Send(context.Background(), defaultRequest(), 0)
	if err != nil {
		t.Fatal(err)
	}
	const historyTip = 2_200_000 // the median 10th-percentile tip plus 10 %
	wantFees(t, "default send", c.last(t), transaction.DefaultBaseFeeMultiple*1000+historyTip, historyTip)
	st := storedOf(t, svc, txHash)
	if st.MinBaseFeeMultiple != transaction.DefaultBaseFeeMultiple || !st.TipFromHistory {
		t.Fatalf("stored multiple %d and history tip %v, want %d and true", st.MinBaseFeeMultiple, st.TipFromHistory, transaction.DefaultBaseFeeMultiple)
	}
}

// Test 3: a request with a gas price is signed with exactly that price and
// stores neither the multiple nor the history tip.
func TestFixedGasPriceKeepsItsPrice(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	c.setRewards(big.NewInt(2_000_000))
	c.setBaseFee(1000)
	svc := newCapService(t, c, mock.NewStateStore(), transaction.WithFeeCapBounds(1_000_000, 0))

	request := defaultRequest()
	request.GasPrice = big.NewInt(5000)
	txHash, err := svc.Send(context.Background(), request, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantFees(t, "fixed gas price", c.last(t), 5000, capTestTip)
	st := storedOf(t, svc, txHash)
	if st.MinBaseFeeMultiple != 0 || st.TipFromHistory {
		t.Fatalf("stored multiple %d and history tip %v, want 0 and false", st.MinBaseFeeMultiple, st.TipFromHistory)
	}
}

// Test 4: a fee priority keeps its own tip, gets the floor on its fee cap,
// and does not store the history tip.
func TestFeePriorityGetsTheFloorButKeepsItsTip(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	c.setRewards(big.NewInt(2_000_000))
	c.setBaseFee(1000)
	svc := newCapService(t, c, mock.NewStateStore())

	request := defaultRequest()
	request.FeePriority = transaction.FeePriorityMarket
	txHash, err := svc.Send(context.Background(), request, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantFees(t, "fee priority", c.last(t), transaction.DefaultBaseFeeMultiple*1000+capTestPriorityTip, capTestPriorityTip)
	if st := storedOf(t, svc, txHash); st.TipFromHistory {
		t.Fatal("a fee priority stored the history tip")
	}
}

// Test 5: a request's own multiple is kept, and the caller's request is
// not changed by the defaults.
func TestOwnMultipleIsKeptAndRequestUnchanged(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	c.setBaseFee(1000)
	svc := newCapService(t, c, mock.NewStateStore())

	request := defaultRequest()
	request.MinBaseFeeMultiple = 6
	before := *request
	if _, err := svc.Send(context.Background(), request, 0); err != nil {
		t.Fatal(err)
	}
	wantFees(t, "own multiple", c.last(t), 6*1000+capTestTip, capTestTip)
	if !reflect.DeepEqual(*request, before) {
		t.Fatalf("the caller's request changed: %+v, was %+v", *request, before)
	}

	request = defaultRequest()
	before = *request
	if _, err := svc.Send(context.Background(), request, 0); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*request, before) {
		t.Fatalf("the caller's default request changed: %+v, was %+v", *request, before)
	}
}

// Test 14: transaction-min-fee-cap raises the fee cap of a default send
// and of a lottery send, never the tip; 0 changes nothing.
func TestMinFeeCapAtSend(t *testing.T) {
	t.Parallel()

	const minFeeCap = 1_000_000
	for _, tc := range []struct {
		name    string
		min     uint64
		request *transaction.TxRequest
		wantCap int64
	}{
		{"default", minFeeCap, defaultRequest(), minFeeCap},
		{"lottery", minFeeCap, capRequest(4, true), minFeeCap},
		{"off", 0, defaultRequest(), transaction.DefaultBaseFeeMultiple*1000 + capTestTip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &capChain{}
			c.setBaseFee(1000)
			svc := newCapService(t, c, mock.NewStateStore(), transaction.WithFeeCapBounds(tc.min, 0))
			if _, err := svc.Send(context.Background(), tc.request, 0); err != nil {
				t.Fatal(err)
			}
			wantFees(t, tc.name, c.last(t), tc.wantCap, capTestTip)
		})
	}
}

// Test 15: transaction-max-fee-cap limits what the floor adds to a send
// that is not SelfReplacing, never below the suggestion; a lottery send is
// not limited.
func TestMaxFeeCapAtSend(t *testing.T) {
	t.Parallel()

	const maxFeeCap = 3000
	for _, tc := range []struct {
		name    string
		baseFee int64
		request *transaction.TxRequest
		wantCap int64
	}{
		{"floor limited", 1000, defaultRequest(), maxFeeCap},
		{"suggestion above the maximum kept", 2000, defaultRequest(), 2*2000 + capTestTip},
		{"lottery not limited", 1000, capRequest(4, false), 4*1000 + capTestTip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &capChain{}
			c.setBaseFee(tc.baseFee)
			svc := newCapService(t, c, mock.NewStateStore(), transaction.WithFeeCapBounds(0, maxFeeCap))
			if _, err := svc.Send(context.Background(), tc.request, 0); err != nil {
				t.Fatal(err)
			}
			wantFees(t, tc.name, c.last(t), tc.wantCap, capTestTip)
		})
	}
}

// Test 21: a minimum above the maximum, both on, is refused at start;
// either at 0 is accepted.
func TestFeeCapBoundsAreValidated(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		min, max uint64
		refused  bool
	}{
		{5, 4, true},
		{4, 5, false},
		{4, 4, false},
		{5, 0, false},
		{0, 4, false},
	} {
		err := transaction.ValidateFeeCapBounds(tc.min, tc.max)
		if got := errors.Is(err, transaction.ErrFeeCapBounds); got != tc.refused {
			t.Fatalf("ValidateFeeCapBounds(%d, %d) = %v, want refused %v", tc.min, tc.max, err, tc.refused)
		}
	}

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := transaction.NewService(log.Noop, common.HexToAddress("0xddff"), backendmock.New(), crypto.NewDefaultSigner(key),
		mock.NewStateStore(), big.NewInt(5), monitormock.New(), 0, transaction.WithFeeCapBounds(5, 4))
	if err == nil {
		_ = svc.Close()
	}
	if !errors.Is(err, transaction.ErrFeeCapBounds) {
		t.Fatalf("NewService with a minimum above the maximum returned %v, want ErrFeeCapBounds", err)
	}
}

// Test 14, replacement: a transaction sent before transaction-min-fee-cap
// was set is replaced with a fee cap of at least the minimum.
func TestMinFeeCapAtReplacement(t *testing.T) {
	t.Parallel()

	const minFeeCap = 1_000_000
	c := &capChain{}
	c.setBaseFee(1000)
	store := mock.NewStateStore()
	txHash, err := newCapService(t, c, store).Send(context.Background(), defaultRequest(), 0)
	if err != nil {
		t.Fatal(err)
	}
	svc := newCapService(t, c, store, transaction.WithFeeCapBounds(minFeeCap, 0))
	if _, err := svc.ReplaceTransaction(context.Background(), txHash, nil); err != nil {
		t.Fatal(err)
	}
	wantFees(t, "replacement", c.last(t), minFeeCap, 4)
}
