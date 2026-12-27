// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	dto "github.com/prometheus/client_model/go"
)

// firstBlockFixture is a revealer with a mined commit for round 1, in
// rounds of perRound blocks, on a chain at block.
func firstBlockFixture(t *testing.T, perRound, block uint64, txs *fakeTxs) *revealFixture {
	t.Helper()
	f := &revealFixture{store: mock.NewStateStore(), chain: newFakeChain(block), txs: txs, blocksPerRound: perRound}
	f.contract = &fakeContract{txs: txs, chain: f.chain}
	f.restart(t)
	f.revealer.SetFirstBlockReveal(true)
	f.setSample(1)
	if err := f.state().SetCommitKey(1, []byte("key")); err != nil {
		t.Fatal(err)
	}
	h := txs.newHash()
	txs.set(h, transaction.TxMined)
	if err := f.state().SetCommitTx(1, h); err != nil {
		t.Fatal(err)
	}
	return f
}

// revealCtx records the gas limit and tip floor each reveal was sent with.
type revealCtx struct {
	mu       sync.Mutex
	gasLimit []uint64
	minTip   []*big.Int
}

func (c *revealCtx) record(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gasLimit = append(c.gasLimit, sctx.GetGasLimit(ctx))
	c.minTip = append(c.minTip, redistribution.MinTip(ctx))
}

// The reveal is sent at the last block of the commit phase, revealStart-1,
// whatever the round length, with the fixed gas limit and the tip floor
// (wasp #1060).
func TestFirstBlockRevealSentAtLastCommitBlock(t *testing.T) {
	t.Parallel()

	for _, perRound := range []uint64{16, 152} {
		synctest.Test(t, func(t *testing.T) {
			// round 1 starts at perRound; start in its commit phase,
			// more than firstBlockPollStartBlocks before the trigger
			f := firstBlockFixture(t, perRound, perRound, newFakeTxs())
			var seen revealCtx
			f.contract.revealResult = func(ctx context.Context, _ common.Hash) error {
				seen.record(ctx)
				return nil
			}

			res := f.revealer.FirstBlockReveal(context.Background(), 1)
			if res != firstBlockSent {
				t.Fatalf("%d-block rounds: result %q, want %q", perRound, res, firstBlockSent)
			}
			want := f.revealer.revealStart(1) - 1
			if len(f.contract.attemptAt) != 1 || f.contract.attemptAt[0] != want {
				t.Fatalf("%d-block rounds: reveals at blocks %v, want one at %d", perRound, f.contract.attemptAt, want)
			}
			if seen.gasLimit[0] != revealGasLimit {
				t.Fatalf("gas limit %d, want %d", seen.gasLimit[0], revealGasLimit)
			}
			if seen.minTip[0] == nil || seen.minTip[0].Cmp(firstBlockTipFloor) != 0 {
				t.Fatalf("tip floor %v, want %v", seen.minTip[0], firstBlockTipFloor)
			}
		})
	}
}

// The trigger goes by the real head, never the block number estimate:
// with the latest header one block behind the estimate, the reveal waits
// until the header shows the last commit-phase block, which is then sealed
// (wasp #1060).
func TestFirstBlockRevealWaitsForTheRealHead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound, newFakeTxs())
		f.chain.setHeadLag(1)

		if res := f.revealer.FirstBlockReveal(context.Background(), 1); res != firstBlockSent {
			t.Fatalf("result %q, want %q", res, firstBlockSent)
		}
		// the header showed revealStart-1 when the chain was one block on
		want := f.revealer.revealStart(1)
		if len(f.contract.attemptAt) != 1 || f.contract.attemptAt[0] != want {
			t.Fatalf("reveals at blocks %v, want one at %d", f.contract.attemptAt, want)
		}
	})
}

// Nothing is sent when the head is already past the trigger, when the
// commit is not known to be mined, or when a reveal is listed; the reveal
// loop handles the round as before (wasp #1060).
func TestFirstBlockRevealNotSent(t *testing.T) {
	t.Parallel()

	t.Run("head past the trigger", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound+testBlocksPerPhase, newFakeTxs())
			if res := f.revealer.FirstBlockReveal(context.Background(), 1); res != firstBlockHeadMissed {
				t.Fatalf("result %q, want %q", res, firstBlockHeadMissed)
			}
			if _, reveals := f.contract.counts(); reveals != 0 {
				t.Fatalf("%d reveals, want 0", reveals)
			}
		})
	})

	t.Run("commit pending", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			txs := newFakeTxs()
			f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound, txs)
			for _, h := range f.state().CommitTxs(1) {
				txs.set(h, transaction.TxPending)
			}
			if res := f.revealer.FirstBlockReveal(context.Background(), 1); res != firstBlockNotOwed {
				t.Fatalf("result %q, want %q", res, firstBlockNotOwed)
			}
			if _, reveals := f.contract.counts(); reveals != 0 {
				t.Fatalf("%d reveals, want 0", reveals)
			}
		})
	})

	t.Run("reveal listed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			txs := newFakeTxs()
			f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound, txs)
			h := txs.newHash()
			txs.set(h, transaction.TxPending)
			if err := f.state().AddRevealTx(1, h, testBlocksPerRound); err != nil {
				t.Fatal(err)
			}
			if res := f.revealer.FirstBlockReveal(context.Background(), 1); res != firstBlockNotOwed {
				t.Fatalf("result %q, want %q", res, firstBlockNotOwed)
			}
			if _, reveals := f.contract.counts(); reveals != 0 {
				t.Fatalf("%d reveals, want 0", reveals)
			}
		})
	})
}

// A first-block reveal still pending when its wait ends is found by the
// reveal loop in the reveal phase, which sends no second reveal for it
// (wasp #1060).
func TestFirstBlockRevealNotSentTwice(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		txs := newFakeTxs()
		f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound, txs)
		f.contract.revealResult = func(ctx context.Context, h common.Hash) error {
			txs.set(h, transaction.TxPending)
			<-ctx.Done()
			return ctx.Err()
		}

		if res := f.revealer.FirstBlockReveal(context.Background(), 1); res != firstBlockSent {
			t.Fatalf("result %q, want %q", res, firstBlockSent)
		}
		f.contract.mu.Lock()
		f.contract.revealResult = nil
		f.contract.mu.Unlock()

		done, err := f.revealer.Reveal(context.Background(), 1)
		if err != nil || done {
			t.Fatalf("got done %v err %v, want a wait on the pending reveal", done, err)
		}
		if _, reveals := f.contract.counts(); reveals != 1 {
			t.Fatalf("%d reveals, want 1", reveals)
		}
	})
}

// A reveal that reverted in a block before the reveal phase, which only a
// reorganisation of the last commit-phase block allows, used its nonce but
// does not end the round: a new reveal is sent. A revert inside the reveal
// phase ends the round as before (wasp #1060).
func TestRevealRevertedBeforePhase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		minedAt    func(revealStart uint64) uint64
		unreadable bool
		wantNew    bool
		wantWait   bool
	}{
		{"before the reveal phase", func(s uint64) uint64 { return s - 1 }, false, true, false},
		{"in the reveal phase", func(s uint64) uint64 { return s }, false, false, false},
		{"receipt unreadable", nil, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			txs := newFakeTxs()
			var revealStart uint64
			reverted := txs.newHash()
			txs.extra = []transactionmock.Option{
				transactionmock.WithWaitForReceiptFunc(func(_ context.Context, h common.Hash) (*types.Receipt, error) {
					if h != reverted || tc.unreadable {
						return nil, errors.New("no receipt")
					}
					return &types.Receipt{Status: 0, TxHash: h, BlockNumber: new(big.Int).SetUint64(tc.minedAt(revealStart))}, nil
				}),
			}
			f := revealFixtureInRevealPhase(t)
			f.txs = txs
			f.contract.txs = txs
			f.restart(t)
			revealStart = f.revealer.revealStart(1)
			txs.set(reverted, transaction.TxReverted)
			if err := f.state().AddRevealTx(1, reverted, revealStart-1); err != nil {
				t.Fatal(err)
			}

			done, err := f.revealer.Reveal(context.Background(), 1)
			_, reveals := f.contract.counts()
			if tc.wantNew {
				if err != nil || !done || reveals != 1 {
					t.Fatalf("got done %v err %v reveals %d, want a new reveal sent and mined", done, err, reveals)
				}
				return
			}
			if tc.wantWait {
				if err != nil || done || reveals != 0 {
					t.Fatalf("got done %v err %v reveals %d, want another step without a send", done, err, reveals)
				}
				return
			}
			if !errors.Is(err, errRevealReverted) || !done || reveals != 0 {
				t.Fatalf("got done %v err %v reveals %d, want the round ended with errRevealReverted", done, err, reveals)
			}
		})
	}
}

// The agent starts one first-block wait per round, and none when the
// setting is off (wasp #1060).
func TestStartFirstBlockRevealOncePerRound(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound, newFakeTxs())
		f.agent.quit = make(chan struct{})

		f.revealer.SetFirstBlockReveal(false)
		f.agent.startFirstBlockReveal(1)
		f.agent.wg.Wait()
		if f.agent.firstBlockRound.Load() != 0 {
			t.Fatal("a first-block wait started with the setting off")
		}

		f.revealer.SetFirstBlockReveal(true)
		f.agent.startFirstBlockReveal(1)
		f.agent.startFirstBlockReveal(1)
		f.agent.wg.Wait()
		if _, reveals := f.contract.counts(); reveals != 1 {
			t.Fatalf("%d reveals, want 1", reveals)
		}
		// one wait, not a second one that found the round revealed
		for _, res := range []firstBlockResult{firstBlockSent, firstBlockNotOwed, firstBlockHeadMissed} {
			want := 0.0
			if res == firstBlockSent {
				want = 1
			}
			if got := gaugeValue(t, f.revealer.metrics.FirstBlockReveals.WithLabelValues(string(res))); got != want {
				t.Fatalf("%v first-block waits ended %q, want %v", got, res, want)
			}
		}
		if got := f.contract.attemptAt; len(got) != 1 || got[0] != f.revealer.revealStart(1)-1 {
			t.Fatalf("reveals at %v, want one at %d", got, f.revealer.revealStart(1)-1)
		}
	})
}

// A fresh reveal whose own receipt shows a revert before the reveal phase
// does not end the round: the step is not done, and the next step sends a
// new reveal (wasp #1060).
func TestFreshRevealRevertedBeforePhase(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		txs := newFakeTxs()
		var revealStart uint64
		var first common.Hash
		txs.extra = []transactionmock.Option{
			transactionmock.WithWaitForReceiptFunc(func(_ context.Context, h common.Hash) (*types.Receipt, error) {
				if h != first {
					return nil, errors.New("no receipt")
				}
				return &types.Receipt{Status: 0, TxHash: h, BlockNumber: new(big.Int).SetUint64(revealStart - 1)}, nil
			}),
		}
		f := firstBlockFixture(t, testBlocksPerRound, testBlocksPerRound+testBlocksPerPhase-1, txs)
		revealStart = f.revealer.revealStart(1)
		f.contract.revealResult = func(_ context.Context, h common.Hash) error {
			if first == (common.Hash{}) {
				first = h
				txs.set(h, transaction.TxReverted)
				return transaction.ErrTransactionReverted
			}
			return nil
		}

		done, err := f.revealer.Reveal(context.Background(), 1)
		if done {
			t.Fatalf("done after a revert before the reveal phase (err %v), want another step", err)
		}
		done, err = f.revealer.Reveal(context.Background(), 1)
		if err != nil || !done {
			t.Fatalf("second step: done %v err %v, want a new reveal mined", done, err)
		}
		if _, reveals := f.contract.counts(); reveals != 2 {
			t.Fatalf("%d reveals, want 2", reveals)
		}
	})
}

// receiptChain is a fakeChain that can read receipts by hash.
type receiptChain struct {
	*fakeChain
	blockOf func(common.Hash) uint64
}

func (c receiptChain) TransactionReceipt(_ context.Context, h common.Hash) (*types.Receipt, error) {
	return &types.Receipt{Status: 1, TxHash: h, BlockNumber: new(big.Int).SetUint64(c.blockOf(h))}, nil
}

// A mined reveal records its block offset in the round (wasp #1060).
func TestRevealMinedOffsetRecorded(t *testing.T) {
	t.Parallel()

	f := revealFixtureInRevealPhase(t)
	revealStart := f.revealer.revealStart(1)
	f.revealer.backend = receiptChain{fakeChain: f.chain, blockOf: func(common.Hash) uint64 { return revealStart }}

	if done, err := f.revealer.Reveal(context.Background(), 1); err != nil || !done {
		t.Fatalf("done %v err %v, want a mined reveal", done, err)
	}
	var d dto.Metric
	if err := f.revealer.metrics.RevealMinedOffset.Write(&d); err != nil {
		t.Fatal(err)
	}
	h := d.GetHistogram()
	want := float64(revealStart - f.revealer.firstBlock(1))
	if h.GetSampleCount() != 1 || h.GetSampleSum() != want {
		t.Fatalf("offsets: %d recorded, sum %v, want one at %v", h.GetSampleCount(), h.GetSampleSum(), want)
	}
}

// After a reveal reverted before the reveal phase and a new one was sent
// on the next nonce, the new one losing its nonce to another transaction
// sends a third reveal; the old revert does not end the round (wasp #1060).
func TestRevealCancelledAfterRevertBeforePhase(t *testing.T) {
	t.Parallel()

	txs := newFakeTxs()
	var revealStart uint64
	early := txs.newHash()
	cancelled := txs.newHash()
	txs.extra = []transactionmock.Option{
		transactionmock.WithWaitForReceiptFunc(func(_ context.Context, h common.Hash) (*types.Receipt, error) {
			if h != early {
				return nil, errors.New("no receipt")
			}
			return &types.Receipt{Status: 0, TxHash: h, BlockNumber: new(big.Int).SetUint64(revealStart - 1)}, nil
		}),
	}
	f := revealFixtureInRevealPhase(t)
	f.txs = txs
	f.contract.txs = txs
	f.restart(t)
	revealStart = f.revealer.revealStart(1)
	txs.set(early, transaction.TxReverted)
	txs.set(cancelled, transaction.TxCancelled)
	if err := f.state().AddRevealTx(1, early, revealStart-1); err != nil {
		t.Fatal(err)
	}
	if err := f.state().AddRevealTx(1, cancelled, revealStart); err != nil {
		t.Fatal(err)
	}

	done, err := f.revealer.Reveal(context.Background(), 1)
	if _, reveals := f.contract.counts(); err != nil || !done || reveals != 1 {
		t.Fatalf("got done %v err %v reveals %d, want a new reveal sent and mined", done, err, reveals)
	}
}
