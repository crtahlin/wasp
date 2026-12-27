// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// listReveals lists one reveal per state, oldest first.
func listReveals(t *testing.T, f *revealFixture, states ...transaction.TxState) []common.Hash {
	t.Helper()
	hashes := make([]common.Hash, 0, len(states))
	for _, st := range states {
		h := f.txs.newHash()
		f.txs.set(h, st)
		if err := f.state().AddRevealTx(1, h, 21); err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, h)
	}
	return hashes
}

// Test 25 of the reveal-owed spec: two listed reveals, the older reverted,
// the newest cancelled: the reverted one used the nonce, so no new reveal
// is sent and the round ends with errRevealReverted. The older one's
// receipt shows it mined in the reveal phase: one mined before the phase
// is skipped (wasp #1060, TestRevealCancelledAfterRevertBeforePhase), and
// one whose receipt cannot be read is looked at again.
func TestRevealCancelledOlderReverted(t *testing.T) {
	t.Parallel()

	f := revealFixtureInRevealPhase(t)
	revealStart := f.revealer.revealStart(1)
	f.txs.extra = []transactionmock.Option{
		transactionmock.WithWaitForReceiptFunc(func(_ context.Context, h common.Hash) (*types.Receipt, error) {
			return &types.Receipt{Status: 0, TxHash: h, BlockNumber: new(big.Int).SetUint64(revealStart)}, nil
		}),
	}
	f.restart(t)
	listReveals(t, f, transaction.TxReverted, transaction.TxCancelled)
	done, err := f.revealer.Reveal(context.Background(), 1)
	if !done || !errors.Is(err, errRevealReverted) {
		t.Fatalf("done %v err %v; want done with errRevealReverted", done, err)
	}
	if _, reveals := f.contract.counts(); reveals != 0 {
		t.Fatalf("reveals %d, want none", reveals)
	}
}

// Test 26: as test 25 with the older reveal's lookup failing: nothing is
// sent in that step, and the step is not done.
func TestRevealCancelledOlderLookupFails(t *testing.T) {
	t.Parallel()

	f := revealFixtureInRevealPhase(t)
	hashes := listReveals(t, f, transaction.TxReverted, transaction.TxCancelled)
	f.txs.mu.Lock()
	f.txs.lookupErrs = map[common.Hash]error{hashes[0]: errors.New("rpc down")}
	f.txs.mu.Unlock()
	done, err := f.revealer.Reveal(context.Background(), 1)
	if done || err != nil {
		t.Fatalf("done %v err %v; want a check at the next block", done, err)
	}
	if _, reveals := f.contract.counts(); reveals != 0 {
		t.Fatalf("reveals %d, want none", reveals)
	}
}
