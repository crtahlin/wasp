// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	signermock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// The tests of the replacement fee-cap spec
// (docs/experiments/replacement-fee-cap/spec.md, #854).

const capTestTip = 3

// capTestPriorityTip is the tip capChain gives a fee priority.
const capTestPriorityTip = 77

// capChain is a backend whose base fee the test changes. It suggests a
// fee cap of twice the base fee plus a tip of 3 wei, as the wrapped
// backend does, answers the fee history the test sets, and records every
// signed and every sent transaction.
type capChain struct {
	mu        sync.Mutex
	block     uint64
	baseFee   int64
	headerErr error
	rewards   *big.Int // each block's 10th-percentile tip; nil: no history
	signed    []*types.Transaction
	sent      int
}

func (c *capChain) setBaseFee(v int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.baseFee = v
	c.block++
}

func (c *capChain) setHeaderErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.headerErr = err
}

func (c *capChain) setRewards(v *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rewards = v
	c.block++
}

func (c *capChain) last(t *testing.T) *types.Transaction {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.signed) == 0 {
		t.Fatal("nothing signed")
	}
	return c.signed[len(c.signed)-1]
}

func (c *capChain) sends() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent
}

func newCapService(t *testing.T, c *capChain, store storage.StateStorer, opts ...transaction.Option) transaction.Service {
	t.Helper()
	svc, err := transaction.NewService(log.Noop, common.HexToAddress("0xddff"),
		backendmock.New(
			backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				return c.block, nil
			}),
			backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.sent++
				return nil
			}),
			backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { return 1, nil }),
			backendmock.WithSuggestedFeeAndTipFunc(func(_ context.Context, gasPrice *big.Int, _ int) (*big.Int, *big.Int, error) {
				if gasPrice != nil {
					return new(big.Int).Set(gasPrice), big.NewInt(capTestTip), nil
				}
				c.mu.Lock()
				defer c.mu.Unlock()
				return big.NewInt(2*c.baseFee + capTestTip), big.NewInt(capTestTip), nil
			}),
			backendmock.WithSuggestFeeHistoryFunc(func(context.Context, int) (*big.Int, *big.Int, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				return big.NewInt(2*c.baseFee + capTestPriorityTip), big.NewInt(capTestPriorityTip), nil
			}),
			backendmock.WithFeeHistoryFunc(func(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				if c.rewards == nil {
					return nil, errors.New("method not found")
				}
				h := &ethereum.FeeHistory{OldestBlock: big.NewInt(1)}
				for range 20 {
					h.Reward = append(h.Reward, []*big.Int{new(big.Int).Set(c.rewards)})
				}
				return h, nil
			}),
			backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				if c.headerErr != nil {
					return nil, c.headerErr
				}
				return &types.Header{Number: big.NewInt(10), BaseFee: big.NewInt(c.baseFee)}, nil
			}),
		),
		signermock.New(signermock.WithSignTxFunc(func(tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.signed = append(c.signed, tx)
			return tx, nil
		})),
		store,
		big.NewInt(5),
		monitormock.New(monitormock.WithWatchTransactionFunc(func(common.Hash, uint64) (<-chan types.Receipt, <-chan error, error) {
			return nil, nil, nil
		})),
		0,
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CleanupCloser(t, svc)
	return svc
}

func capRequest(multiple uint64, fromHistory bool) *transaction.TxRequest {
	to := common.HexToAddress("0xabcd")
	return &transaction.TxRequest{
		To:                 &to,
		GasLimit:           100_000,
		Value:              big.NewInt(0),
		Description:        "reveal transaction",
		MinBaseFeeMultiple: multiple,
		SelfReplacing:      multiple > 0,
		TipFromHistory:     fromHistory,
	}
}

// sendAt sends request at base fee 1,000 wei and checks the first send's
// fee cap.
func sendAt(t *testing.T, c *capChain, svc transaction.Service, request *transaction.TxRequest, wantCap int64) common.Hash {
	t.Helper()
	c.setBaseFee(1000)
	txHash, err := svc.Send(context.Background(), request, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.last(t).GasFeeCap(); got.Cmp(big.NewInt(wantCap)) != 0 {
		t.Fatalf("first send's fee cap %s, want %d", got, wantCap)
	}
	return txHash
}

func wantFees(t *testing.T, what string, tx *types.Transaction, feeCap, tip int64) {
	t.Helper()
	if tx.GasFeeCap().Cmp(big.NewInt(feeCap)) != 0 || tx.GasTipCap().Cmp(big.NewInt(tip)) != 0 {
		t.Fatalf("%s: fee cap %s and tip %s, want %d and %d", what, tx.GasFeeCap(), tx.GasTipCap(), feeCap, tip)
	}
}

// Test 1: the base fee rose between the send and the replacement; the
// replacement's fee cap is four times the new base fee plus the signed
// tip, not the stored cap plus 12 %.
func TestReplacementKeepsTheBaseFeeMultiple(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	svc := newCapService(t, c, mock.NewStateStore())
	original := sendAt(t, c, svc, capRequest(4, false), 4*1000+capTestTip)

	c.setBaseFee(2000)
	if _, err := svc.ReplaceTransaction(context.Background(), original, nil); err != nil {
		t.Fatal(err)
	}
	wantFees(t, "replacement", c.last(t), 4*2000+4, 4)
}

// Test 2: the floor uses the tip that is signed, here the history tip.
func TestReplacementFloorUsesTheSignedTip(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	svc := newCapService(t, c, mock.NewStateStore())
	original := sendAt(t, c, svc, capRequest(4, true), 4*1000+capTestTip)

	c.setBaseFee(2000)
	c.setRewards(big.NewInt(910)) // the history tip: 910 plus 10 %, 1,001 wei
	if _, err := svc.ReplaceTransaction(context.Background(), original, nil); err != nil {
		t.Fatal(err)
	}
	tx := c.last(t)
	if tx.GasTipCap().Cmp(big.NewInt(1000)) < 0 {
		t.Fatalf("replacement tip %s, want the history tip of at least 1000", tx.GasTipCap())
	}
	if want := new(big.Int).Add(big.NewInt(4*2000), tx.GasTipCap()); tx.GasFeeCap().Cmp(want) < 0 {
		t.Fatalf("replacement fee cap %s, want at least four times the base fee plus the signed tip, %s", tx.GasFeeCap(), want)
	}
}

// Test 3 (guard): with the base fee unchanged or fallen, the floor is
// below the stored cap plus 12 %, which stays the fee cap; the cap and
// the tip each rise at least 10 %, as a replacement must.
func TestReplacementMultipleOnlyRaises(t *testing.T) {
	t.Parallel()

	for _, base := range []int64{1000, 500} {
		c := &capChain{}
		svc := newCapService(t, c, mock.NewStateStore())
		original := sendAt(t, c, svc, capRequest(4, false), 4*1000+capTestTip)
		stored, err := svc.StoredTransaction(original)
		if err != nil {
			t.Fatal(err)
		}

		c.setBaseFee(base)
		if _, err := svc.ReplaceTransaction(context.Background(), original, nil); err != nil {
			t.Fatal(err)
		}
		tx := c.last(t)
		wantFees(t, "replacement", tx, 4484, 4)
		atLeastPercent(t, "replacement fee cap", tx.GasFeeCap(), stored.GasFeeCap, 10)
		atLeastPercent(t, "replacement tip", tx.GasTipCap(), stored.GasTipCap, 10)
	}
}

// Test 4: a replacement of a replacement keeps the multiple, and both
// replacements store it.
func TestReplacementOfAReplacementKeepsTheMultiple(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	svc := newCapService(t, c, mock.NewStateStore())
	original := sendAt(t, c, svc, capRequest(4, false), 4*1000+capTestTip)

	c.setBaseFee(2000)
	first, err := svc.ReplaceTransaction(context.Background(), original, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.setBaseFee(4000)
	second, err := svc.ReplaceTransaction(context.Background(), first, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.last(t).GasFeeCap(); got.Cmp(big.NewInt(4*4000+5)) < 0 {
		t.Fatalf("second replacement's fee cap %s, want at least %d", got, 4*4000+5)
	}
	for _, h := range []common.Hash{first, second} {
		stored, err := svc.StoredTransaction(h)
		if err != nil {
			t.Fatal(err)
		}
		if stored.MinBaseFeeMultiple != 4 {
			t.Fatalf("replacement %s stores multiple %d, want 4", h, stored.MinBaseFeeMultiple)
		}
	}
}

// Test 5 (guard): a stored transaction from an older build, without the
// MinBaseFeeMultiple key, is replaced as today. The multiple is not
// inferred from the description.
func TestReplacementOfATransactionFromAnOlderBuild(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	c.setBaseFee(1000)
	store := mock.NewStateStore()
	svc := newCapService(t, c, store)

	to := common.HexToAddress("0xabcd")
	tx := types.NewTx(&types.DynamicFeeTx{
		Nonce: 1, ChainID: big.NewInt(5), To: &to, Value: big.NewInt(0), Gas: 100_000,
		GasTipCap: big.NewInt(capTestTip), GasFeeCap: big.NewInt(4*1000 + capTestTip),
	})
	raw, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(transaction.StoredTransaction{
		To: &to, GasPrice: tx.GasPrice(), GasLimit: tx.Gas(), GasTipCap: tx.GasTipCap(),
		GasFeeCap: tx.GasFeeCap(), Value: tx.Value(), Nonce: tx.Nonce(),
		Description: "reveal transaction", Raw: raw, SelfReplacing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]json.RawMessage
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	delete(old, "MinBaseFeeMultiple") // as an older build wrote it
	if err := store.Put(transaction.StoredTransactionKey(tx.Hash()), old); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(transaction.PendingTransactionKey(tx.Hash()), struct{}{}); err != nil {
		t.Fatal(err)
	}

	c.setBaseFee(2000)
	if _, err := svc.ReplaceTransaction(context.Background(), tx.Hash(), nil); err != nil {
		t.Fatal(err)
	}
	wantFees(t, "replacement", c.last(t), 4484, 4)
}

// Test 6: a request without a multiple gets DefaultBaseFeeMultiple at the
// first send (#936), and its replacement keeps it. A stored transaction
// without a multiple, from an older build, is still replaced as before
// (test 5).
func TestReplacementWithoutAMultiple(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	svc := newCapService(t, c, mock.NewStateStore())
	original := sendAt(t, c, svc, capRequest(0, false), transaction.DefaultBaseFeeMultiple*1000+capTestTip)

	c.setBaseFee(2000)
	if _, err := svc.ReplaceTransaction(context.Background(), original, nil); err != nil {
		t.Fatal(err)
	}
	wantFees(t, "replacement", c.last(t), transaction.DefaultBaseFeeMultiple*2000+4, 4)
}

// Test 7 (guard): with a fixed gas price the multiple is not applied.
func TestReplacementWithAFixedGasPrice(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	svc := newCapService(t, c, mock.NewStateStore())
	original := sendAt(t, c, svc, capRequest(4, false), 4*1000+capTestTip)

	c.setBaseFee(2000)
	ctx := sctx.SetGasPrice(context.Background(), big.NewInt(5000))
	if _, err := svc.ReplaceTransaction(ctx, original, nil); err != nil {
		t.Fatal(err)
	}
	wantFees(t, "replacement", c.last(t), 5000, 4)
}

// Test 8 (guard): when the base fee cannot be read at the replacement,
// the replacement is priced as today and sent.
func TestReplacementWithoutABaseFee(t *testing.T) {
	t.Parallel()

	c := &capChain{}
	svc := newCapService(t, c, mock.NewStateStore())
	original := sendAt(t, c, svc, capRequest(4, false), 4*1000+capTestTip)
	sends := c.sends()

	c.setBaseFee(2000)
	c.setHeaderErr(errors.New("header unavailable"))
	if _, err := svc.ReplaceTransaction(context.Background(), original, nil); err != nil {
		t.Fatalf("replacement returned %v, want it sent", err)
	}
	wantFees(t, "replacement", c.last(t), 4484, 4)
	if got := c.sends(); got != sends+1 {
		t.Fatalf("%d sends after the replacement, want %d", got, sends+1)
	}
}

// Test 9: the multiple is stored at the first send; without one,
// DefaultBaseFeeMultiple (#936), and 0 with a fixed gas price.
func TestMultipleIsStoredAtTheFirstSend(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		multiple uint64
		gasPrice *big.Int
		want     uint64
	}{
		{4, nil, 4},
		{6, nil, 6},
		{0, nil, transaction.DefaultBaseFeeMultiple},
		{0, big.NewInt(5000), 0},
	} {
		c := &capChain{}
		c.setBaseFee(1000)
		svc := newCapService(t, c, mock.NewStateStore())
		request := capRequest(tc.multiple, false)
		request.GasPrice = tc.gasPrice
		txHash, err := svc.SendWithHook(context.Background(), request, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := svc.StoredTransaction(txHash)
		if err != nil {
			t.Fatal(err)
		}
		if stored.MinBaseFeeMultiple != tc.want {
			t.Fatalf("multiple %d, gas price %v: stored multiple %d, want %d", tc.multiple, tc.gasPrice, stored.MinBaseFeeMultiple, tc.want)
		}
	}
}
