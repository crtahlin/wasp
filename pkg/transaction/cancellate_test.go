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

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// lateCommit sends a lottery-like commit to contract on h: self-replacing,
// with call data, so that it is a lottery transaction.
func (h *harness) lateCommit(contract common.Address) common.Hash {
	h.t.Helper()
	txHash, err := h.svc.Send(context.Background(), &transaction.TxRequest{
		To: &contract, Data: []byte{1, 2, 3}, Value: big.NewInt(0), GasLimit: 100_000,
		Description: "commit transaction", SelfReplacing: true,
	}, 0)
	if txHash == (common.Hash{}) {
		h.t.Fatalf("commit not stored: %v", err)
	}
	return txHash
}

// atLeastPercentAbove reports whether v is at least pct % above old.
func atLeastPercentAbove(v, old *big.Int, pct int64) bool {
	return new(big.Int).Mul(v, big.NewInt(100)).Cmp(new(big.Int).Mul(old, big.NewInt(100+pct))) >= 0
}

// Tests 10 and 12 of the reveal-owed spec, the transaction side: a late
// commit is cancelled with a zero-value transfer to the node's own address
// at its nonce, 21,000 gas, tip and fee cap each at least 12 % above the
// commit's and the fee cap at least 4 times the base fee plus the tip,
// stored with Replaces and CancelReason "late" before it is sent. It is not
// a lottery transaction, and the commit's caller gets
// ErrTransactionCancelled, not ErrCancelledForReveal.
func TestCancelLateLottery(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1})
	contract := common.HexToAddress("0xc0ffee")
	h.svc.SetLotteryContracts(contract)

	commit := h.lateCommit(contract)
	stored := h.stored(commit)
	// the commit cannot be mined: the base fee rose above its fee cap
	baseFee := new(big.Int).Add(stored.GasFeeCap, big.NewInt(1))
	h.chain.SetBaseFee(baseFee)
	h.chain.Mine()
	if h.chain.Receipt(commit) != nil {
		t.Fatal("the test needs the commit unmined")
	}

	var (
		mu           sync.Mutex
		storedBefore = true
		seen         bool
	)
	h.chain.SetSendFunc(func(_ string, tx *types.Transaction) error {
		if tx.Nonce() != stored.Nonce || tx.Hash() == commit {
			return nil
		}
		st, err := h.svc.StoredTransaction(tx.Hash())
		mu.Lock()
		defer mu.Unlock()
		seen = true
		if err != nil || st.Replaces != commit || st.CancelReason != transaction.CancelReasonLate {
			storedBefore = false
		}
		return nil
	})

	cancellation, err := h.svc.CancelLateLottery(context.Background(), commit, 7, "commit")
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	mu.Lock()
	if !seen || !storedBefore {
		mu.Unlock()
		t.Fatalf("sent %v, stored before the send with Replaces and CancelReason late %v", seen, storedBefore)
	}
	mu.Unlock()

	c := h.stored(cancellation)
	if c.Value.Sign() != 0 || *c.To != h.sender || c.Nonce != stored.Nonce || c.GasLimit != 21_000 || len(c.Data) != 0 {
		t.Fatalf("not a 21,000-gas zero-value transfer to self at the commit's nonce: %+v", c)
	}
	if !atLeastPercentAbove(c.GasTipCap, stored.GasTipCap, 12) || !atLeastPercentAbove(c.GasFeeCap, stored.GasFeeCap, 12) {
		t.Fatalf("tip %s, fee cap %s; want each 12 %% above the commit's %s, %s", c.GasTipCap, c.GasFeeCap, stored.GasTipCap, stored.GasFeeCap)
	}
	floor := new(big.Int).Add(new(big.Int).Mul(baseFee, big.NewInt(4)), c.GasTipCap)
	if c.GasFeeCap.Cmp(floor) < 0 {
		t.Fatalf("fee cap %s, want at least 4 x base fee + tip = %s", c.GasFeeCap, floor)
	}
	if c.Replaces != commit || c.CancelReason != transaction.CancelReasonLate || c.SelfReplacing {
		t.Fatalf("stored %+v; want Replaces the commit, CancelReason late, not self-replacing", c)
	}
	if want := "cancellation of the commit of round 7, not mined in its phase"; c.Description != want {
		t.Fatalf("description %q, want %q", c.Description, want)
	}
	if h.stored(commit).CancelledForReveal {
		t.Fatal("the commit is marked cancelled to protect a reveal")
	}
	if h.svc.IsLotteryTransaction(cancellation) {
		t.Fatal("the late cancellation counts as a lottery transaction")
	}

	_, err = h.waitReceipt(commit)
	if !errors.Is(err, transaction.ErrTransactionCancelled) || errors.Is(err, transaction.ErrCancelledForReveal) {
		t.Fatalf("the commit's caller got %v, want ErrTransactionCancelled only", err)
	}
	if r := h.chain.Receipt(cancellation); r == nil {
		t.Fatal("the cancellation was not mined")
	}
}

// Test 12 of the reveal-owed spec, the watchdog: a late cancellation that
// is overdue and below the base fee is replaced with raised fees, as any
// other pending transaction; the commit it cancels is not.
func TestLateCancellationRaisedByWatchdog(t *testing.T) {
	t.Parallel()

	h, _ := newRefusing(t, errors.New("connection refused"))
	contract := common.HexToAddress("0xc0ffee")
	h.svc.SetLotteryContracts(contract)
	commit := h.lateCommit(contract)

	cancellation, _ := h.svc.CancelLateLottery(context.Background(), commit, 7, "commit")
	if cancellation == (common.Hash{}) {
		t.Fatal("cancellation not stored")
	}
	h.chain.SetBaseFee(new(big.Int).Add(h.stored(cancellation).GasFeeCap, big.NewInt(1)))
	h.clock.advanceBlocks(transaction.OverdueBlocks + 1)
	h.check()
	if h.replacementOf(cancellation) == (common.Hash{}) {
		t.Fatal("the overdue late cancellation was not replaced with raised fees")
	}
	if replaced := transaction.WatchdogMetrics(h.svc).Replacements.WithLabelValues("below_base_fee"); metricValue(t, replaced) != 1 {
		t.Fatalf("replacements{below_base_fee} = %v, want 1 (the cancellation only)", metricValue(t, replaced))
	}
}
