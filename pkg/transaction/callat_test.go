// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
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

// elsewhereBackend records every eth_call by the block it asked for and
// whether it went to the active endpoint or elsewhere.
type elsewhereBackend struct {
	transaction.Backend
	mu    sync.Mutex
	calls []string
}

func (b *elsewhereBackend) record(kind string, n *big.Int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := "latest"
	if n != nil {
		at = n.String()
	}
	b.calls = append(b.calls, kind+"@"+at)
}

func (b *elsewhereBackend) CallContract(_ context.Context, _ ethereum.CallMsg, n *big.Int) ([]byte, error) {
	b.record("active", n)
	return []byte{1}, nil
}

func (b *elsewhereBackend) CallContractElsewhere(_ context.Context, _ ethereum.CallMsg, n *big.Int) ([]byte, error) {
	b.record("elsewhere", n)
	return []byte{2}, nil
}

func (b *elsewhereBackend) list() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}

// TestCallAtAndElsewhere: CallAt asks the active endpoint at the given
// block; CallAtElsewhere asks another endpoint at the given block; Call
// still asks for the latest block; and a send never reaches the read on
// another endpoint (#903).
func TestCallAtAndElsewhere(t *testing.T) {
	t.Parallel()

	sender := common.HexToAddress("0xddff")
	recipient := common.HexToAddress("0xabcd")
	chainID := big.NewInt(5)
	nonce := uint64(2)
	estimated := uint64(30000)
	gasLimit := estimated + estimated*transaction.GasBufferPercent/100
	gasFeeCap := new(big.Int).Add(new(big.Int).Mul(baseFee, big.NewInt(2)), minimumTip)
	signedTx := types.NewTx(&types.DynamicFeeTx{
		ChainID: chainID, Nonce: nonce, To: &recipient, Value: big.NewInt(1),
		Gas: gasLimit, GasFeeCap: gasFeeCap, GasTipCap: minimumTip, Data: []byte{0xab},
	})
	backend := &elsewhereBackend{Backend: backendmock.New(
		backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error { return nil }),
		backendmock.WithEstimateGasFunc(func(context.Context, ethereum.CallMsg) (uint64, error) { return estimated, nil }),
		backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { return nonce - 1, nil }),
		backendmock.WithSuggestedFeeAndTipFunc(func(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
			return gasFeeCap, minimumTip, nil
		}),
	)}
	svc, err := transaction.NewService(log.Noop, sender, backend, signerMockForTransaction(t, signedTx, sender, chainID),
		storemock.NewStateStore(), chainID,
		monitormock.New(monitormock.WithWatchTransactionFunc(func(common.Hash, uint64) (<-chan types.Receipt, <-chan error, error) {
			return nil, nil, nil
		})), 0)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CleanupCloser(t, svc)

	ctx := context.Background()
	req := &transaction.TxRequest{To: &recipient, Data: []byte{0xab}, Value: big.NewInt(1)}
	if _, err := svc.Send(ctx, req, 0); err != nil {
		t.Fatal(err)
	}
	if got := backend.list(); len(got) != 0 {
		t.Fatalf("the send made eth_calls %v", got)
	}
	if v, err := svc.Call(ctx, req); err != nil || v[0] != 1 {
		t.Fatalf("call: %v %v", v, err)
	}
	if v, err := svc.CallAt(ctx, req, 41); err != nil || v[0] != 1 {
		t.Fatalf("call at: %v %v", v, err)
	}
	if v, err := svc.CallAtElsewhere(ctx, req, 42); err != nil || v[0] != 2 {
		t.Fatalf("call elsewhere: %v %v", v, err)
	}
	want := []string{"active@latest", "active@41", "elsewhere@42"}
	if got := backend.list(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("calls %v, want %v", got, want)
	}
}

// TestCallAtElsewhereWithOneEndpoint: a backend that cannot ask another
// endpoint gives ErrNoOtherEndpoint and makes no call.
func TestCallAtElsewhereWithOneEndpoint(t *testing.T) {
	t.Parallel()

	var calls int
	svc, err := transaction.NewService(log.Noop, common.Address{}, backendmock.New(
		backendmock.WithCallContractFunc(func(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
			calls++
			return nil, nil
		}),
	), signermock.New(), storemock.NewStateStore(), big.NewInt(5), monitormock.New(), 0)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CleanupCloser(t, svc)

	if _, err := svc.CallAtElsewhere(context.Background(), &transaction.TxRequest{}, 7); !errors.Is(err, transaction.ErrNoOtherEndpoint) {
		t.Fatalf("got %v, want ErrNoOtherEndpoint", err)
	}
	if calls != 0 {
		t.Fatalf("%d calls on the only endpoint", calls)
	}
}
