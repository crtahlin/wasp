// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// The tests of docs/experiments/reveal-owed/spec.md, parts 1 and 2, on the
// revealer fixture: round 1, commit phase blocks 12 to 15, the contract
// accepts a commit up to block 14, reveal phase 16 to 19.

const (
	owedRound       = 1
	owedRevealStart = owedRound*testBlocksPerRound + testBlocksPerPhase
	owedLastCommit  = owedRevealStart - 2 // the last block a commit is accepted in
	owedCommitNonce = 5
)

// lateCancel is a recorded CancelLateLottery call.
type lateCancel struct {
	tx    common.Hash
	round uint64
	phase string
}

type owedFixture struct {
	*revealFixture
	logs *lockedBuffer

	mu        sync.Mutex
	cancels   []lateCancel
	cancelErr error // returned with the cancellation's hash, as a refused send is
}

// newOwedFixture builds the fixture with the chain at head, the round's
// key stored, and one listed commit per state, oldest first, each at
// owedCommitNonce. The node's nonce at the last commit block is nonce.
func newOwedFixture(t *testing.T, head uint64, nonce func() (uint64, error), states ...transaction.TxState) (*owedFixture, []common.Hash) {
	t.Helper()
	o := &owedFixture{logs: &lockedBuffer{}}
	txs := newFakeTxs()
	txs.extra = []transactionmock.Option{transactionmock.WithCancelLateLotteryFunc(func(_ context.Context, h common.Hash, round uint64, phase string) (common.Hash, error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.cancels = append(o.cancels, lateCancel{h, round, phase})
		return common.Hash{0xcc, byte(len(o.cancels))}, o.cancelErr
	})}
	o.revealFixture = newRevealFixture(t, mock.NewStateStore(), newFakeChain(head), txs)
	logger := log.NewLogger(t.Name(), log.WithSink(o.logs), log.WithVerbosity(log.VerbosityAll)).Build()
	o.revealer.logger = logger
	o.agent.logger = logger
	o.setSample(owedRound)
	if err := o.state().SetCommitKey(owedRound, []byte("key")); err != nil {
		t.Fatal(err)
	}
	hashes := make([]common.Hash, 0, len(states))
	for _, st := range states {
		h := o.txs.newHash()
		o.txs.set(h, st)
		o.txs.nonces[h] = owedCommitNonce
		if err := o.state().SetCommitTx(owedRound, h); err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, h)
	}
	o.chain.setNonceAt(func(block uint64) (uint64, error) {
		if block != owedLastCommit {
			return 0, errors.New("nonce asked at the wrong block")
		}
		return nonce()
	})
	return o, hashes
}

func atNonceUnused() (uint64, error) { return owedCommitNonce, nil }
func atNonceUsed() (uint64, error)   { return owedCommitNonce + 1, nil }

func (o *owedFixture) lateCancels() []lateCancel {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]lateCancel(nil), o.cancels...)
}

// step takes n reveal steps, one block apart, and returns the last answer.
func (o *owedFixture) step(t *testing.T, n int) bool {
	t.Helper()
	var done bool
	for i := range n {
		if i > 0 {
			time.Sleep(testBlockTime)
		}
		var err error
		done, err = o.revealer.Reveal(context.Background(), owedRound)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	return done
}

func (o *owedFixture) hasKey() bool {
	_, ok := o.state().CommitKey(owedRound)
	return ok
}

func (o *owedFixture) reveals() int {
	_, n := o.contract.counts()
	return n
}

const notOwedLine = "commit not mined in the commit phase; not revealing"

// Tests 1 and 10: a commit still pending at the reveal phase start, its
// nonce unused at the last commit block, at synced heads reveal start + 2
// and + 3: no reveal, the key removed, reveal_not_owed 1, ErrReveal 0, one
// warning line; one cancellation of the commit, for its round and phase,
// counted.
func TestRevealNotOwedPendingCommit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, commits := newOwedFixture(t, owedRevealStart+commitSettleBlocks, atNonceUnused, transaction.TxPending)

		if err := o.agent.handleReveal(context.Background(), owedRound); err != nil {
			t.Fatalf("handleReveal: %v", err)
		}
		if o.reveals() != 0 || o.hasKey() {
			t.Fatalf("reveals %d, key kept %v; want no reveal and the key removed", o.reveals(), o.hasKey())
		}
		if got := gaugeValue(t, o.revealer.metrics.RevealNotOwed); got != 1 {
			t.Fatalf("reveal_not_owed %v, want 1", got)
		}
		if got := gaugeValue(t, o.agent.metrics.ErrReveal); got != 0 {
			t.Fatalf("reveal_phase_errors %v, want 0", got)
		}
		if n := o.logs.count(notOwedLine); n != 1 {
			t.Fatalf("not-owed line logged %d times, want 1\n%s", n, o.logs)
		}
		// test 10, the revealer side
		if got, want := o.lateCancels(), []lateCancel{{commits[0], owedRound, commit.String()}}; !slices.Equal(got, want) {
			t.Fatalf("cancellations %v, want %v", got, want)
		}
		if got := gaugeValue(t, o.revealer.metrics.LateLotteryCancellations.WithLabelValues(commit.String())); got != 1 {
			t.Fatalf("late_lottery_cancellations{commit} %v, want 1", got)
		}
	})
}

// Tests 2, 3 and 5: a pending commit whose nonce is used at the last commit
// block (a view without the receipt), or whose nonce read fails, is
// revealed; so is a mined commit, at once and without a nonce read.
func TestRevealOwedCommit(t *testing.T) {
	t.Parallel()

	errNonce := errors.New("block not available")
	for _, tc := range []struct {
		name     string
		state    transaction.TxState
		head     uint64
		nonce    func() (uint64, error)
		noncesOK func(blocks []uint64) bool
	}{
		{"test 2: pending, nonce used", transaction.TxPending, owedRevealStart + commitSettleBlocks, atNonceUsed, nil},
		{"test 3: pending, nonce read fails", transaction.TxPending, owedRevealStart + commitSettleBlocks, func() (uint64, error) { return 0, errNonce }, nil},
		{"test 5: mined, at the reveal start", transaction.TxMined, owedRevealStart, atNonceUnused, func(b []uint64) bool { return len(b) == 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				o, _ := newOwedFixture(t, tc.head, tc.nonce, tc.state)
				if done := o.step(t, 1); !done || o.reveals() != 1 || !o.hasKey() {
					t.Fatalf("done %v, reveals %d, key kept %v; want one reveal at once", done, o.reveals(), o.hasKey())
				}
				if tc.noncesOK != nil && !tc.noncesOK(o.chain.nonceBlocks) {
					t.Fatalf("nonce read at blocks %v", o.chain.nonceBlocks)
				}
				if len(o.lateCancels()) != 0 {
					t.Fatal("an owed commit was cancelled")
				}
			})
		})
	}
}

// Test 4: a pending commit at head reveal start + 1: no decision and no
// reveal in that step, and no nonce read.
func TestRevealPendingCommitNeedsSettledHead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, _ := newOwedFixture(t, owedRevealStart+commitSettleBlocks-1, atNonceUnused, transaction.TxPending)
		if done := o.step(t, 1); done || o.reveals() != 0 || !o.hasKey() || len(o.chain.nonceBlocks) != 0 {
			t.Fatalf("done %v, reveals %d, key kept %v, nonce reads %v; want a check at the next block", done, o.reveals(), o.hasKey(), o.chain.nonceBlocks)
		}
	})
}

// Test 6: three listed commits, the oldest mined, the newest pending, the
// nonce unused at the last commit block on a lagging view: reveal at once,
// key kept.
func TestRevealOlderListedCommitMined(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, _ := newOwedFixture(t, owedRevealStart+commitSettleBlocks, atNonceUnused,
			transaction.TxMined, transaction.TxPending, transaction.TxPending)
		if done := o.step(t, 1); !done || o.reveals() != 1 || !o.hasKey() {
			t.Fatalf("done %v, reveals %d, key kept %v; want one reveal at once", done, o.reveals(), o.hasKey())
		}
		if len(o.lateCancels()) != 0 {
			t.Fatal("a mined commit was cancelled")
		}
	})
}

// Test 7: the nonce is read at the last block the contract accepts a
// commit in, the block before the commit phase's last.
func TestCommitNonceReadAtLastAcceptingBlock(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, _ := newOwedFixture(t, owedRevealStart+commitSettleBlocks, atNonceUsed, transaction.TxPending)
		o.step(t, 1)
		if got := o.chain.nonceBlocks; len(got) != 1 || got[0] != owedLastCommit {
			t.Fatalf("nonce read at blocks %v, want [%d]", got, owedLastCommit)
		}
	})
}

// Test 8: the stop wait with a pending commit whose nonce stays unused:
// "no storage-lottery commit to reveal", no missed reveal, no reveal.
func TestWaitNotOwedPendingCommit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, _ := newOwedFixture(t, owedRevealStart-1, atNonceUnused, transaction.TxPending)
		o.state().SetCurrentBlock(o.chain.block())

		if err := o.revealer.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		st, _ := o.state().Status()
		if o.reveals() != 0 || st.RevealMissedOnStop != 0 {
			t.Fatalf("reveals %d, missed %d; want none", o.reveals(), st.RevealMissedOnStop)
		}
		if n := o.logs.count("stop: no storage-lottery commit to reveal, stopping"); n != 1 {
			t.Fatalf("stop line logged %d times\n%s", n, o.logs)
		}
	})
}

// Test 9: handleReveal for a round whose key the reveal step removed, here
// for a reverted commit, counts no reveal-phase error.
func TestHandleRevealNotOwedNoErrReveal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, _ := newOwedFixture(t, owedRevealStart, atNonceUnused, transaction.TxReverted)
		if err := o.agent.handleReveal(context.Background(), owedRound); err != nil {
			t.Fatalf("handleReveal: %v", err)
		}
		if o.hasKey() || o.reveals() != 0 {
			t.Fatalf("key kept %v, reveals %d; want the key removed and no reveal", o.hasKey(), o.reveals())
		}
		if got := gaugeValue(t, o.agent.metrics.ErrReveal); got != 0 {
			t.Fatalf("reveal_phase_errors %v, want 0", got)
		}
		// H7: a reverted commit counts as not owed, is never cancelled
		if got := gaugeValue(t, o.revealer.metrics.RevealNotOwed); got != 1 {
			t.Fatalf("reveal_not_owed %v, want 1", got)
		}
		if len(o.lateCancels()) != 0 {
			t.Fatal("a reverted commit was cancelled")
		}
	})
}

// Test 11: a lost commit that is not owed is cancelled; a reverted or
// cancelled commit, a commit the contract confirmed, and a pending commit
// whose nonce is used are not.
func TestRevealNotOwedCancellation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		state     transaction.TxState
		nonce     func() (uint64, error)
		confirmed bool
		cancel    bool
		reveal    bool
	}{
		{"not found, not owed", transaction.TxNotFound, atNonceUnused, false, true, false},
		{"reverted", transaction.TxReverted, atNonceUnused, false, false, false},
		{"cancelled", transaction.TxCancelled, atNonceUnused, false, false, false},
		{"confirmed by AlreadyCommitted", transaction.TxPending, atNonceUnused, true, false, true},
		{"pending, nonce used", transaction.TxPending, atNonceUsed, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				o, commits := newOwedFixture(t, owedRevealStart+commitSettleBlocks, tc.nonce, tc.state)
				if tc.confirmed {
					if err := o.state().SetCommitConfirmed(owedRound); err != nil {
						t.Fatal(err)
					}
				}
				if done := o.step(t, 2); !done {
					t.Fatal("no decision after two settled heads")
				}
				cancels := o.lateCancels()
				switch {
				case tc.cancel && (len(cancels) != 1 || cancels[0].tx != commits[0]):
					t.Fatalf("cancellations %v, want one of %s", cancels, commits[0])
				case !tc.cancel && len(cancels) != 0:
					t.Fatalf("cancellations %v, want none", cancels)
				}
				if (o.reveals() == 1) != tc.reveal {
					t.Fatalf("reveals %d, want reveal %v", o.reveals(), tc.reveal)
				}
			})
		})
	}
}

// While a commit of the round is in progress, a commit that otherwise
// reads as not owed (pending, nonce unused, settled heads) is checked again
// at the next block: the key is kept, nothing is cancelled or revealed, and
// the nonce is not read (#845, the in-progress rule).
func TestRevealNoDecisionWhileCommitInProgress(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, _ := newOwedFixture(t, owedRevealStart+commitSettleBlocks, atNonceUnused, transaction.TxPending)
		o.revealer.commitGate.Lock()
		o.revealer.inProgress[owedRound] = struct{}{}
		o.revealer.commitGate.Unlock()

		if done := o.step(t, 3); done {
			t.Fatal("a decision while the commit is in progress")
		}
		if !o.hasKey() || o.reveals() != 0 || len(o.lateCancels()) != 0 || len(o.chain.nonceBlocks) != 0 {
			t.Fatalf("key kept %v, reveals %d, cancellations %v, nonce reads %v; want no decision",
				o.hasKey(), o.reveals(), o.lateCancels(), o.chain.nonceBlocks)
		}
		if got := gaugeValue(t, o.revealer.metrics.RevealNotOwed); got != 0 {
			t.Fatalf("reveal_not_owed %v, want 0", got)
		}
	})
}

// A listed commit whose lookup fails may be the mined one: the commit is
// possibly on chain and the reveal is sent at once, without reading the
// newest commit's status further or the nonce, although the newest reads
// as pending and the nonce at the last commit block as unused (#845, the
// failed-lookup rule of the scan).
func TestRevealOwedWhenCommitLookupFails(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, commits := newOwedFixture(t, owedRevealStart+commitSettleBlocks, atNonceUnused,
			transaction.TxPending, transaction.TxPending)
		o.txs.mu.Lock()
		o.txs.lookupErrs = map[common.Hash]error{commits[0]: errors.New("rpc down")}
		o.txs.mu.Unlock()

		if done := o.step(t, 1); !done || o.reveals() != 1 || !o.hasKey() {
			t.Fatalf("done %v, reveals %d, key kept %v; want one reveal at once", done, o.reveals(), o.hasKey())
		}
		if len(o.chain.nonceBlocks) != 0 || len(o.lateCancels()) != 0 {
			t.Fatalf("nonce reads %v, cancellations %v; want none", o.chain.nonceBlocks, o.lateCancels())
		}
	})
}

// oldRoundData is RoundData as a build before #845 stored it: no CommitTxs
// and no CommitConfirmed.
type oldRoundData struct {
	CommitKey       []byte
	SampleData      *SampleData
	HasRevealed     bool
	CommitTx        common.Hash
	RevealTxs       []common.Hash
	RevealSentBlock uint64
}

// Round data written by an older build, which kept only the newest commit
// hash (CommitTx), is read through the real state store, and the reveal
// decision uses that hash: a reverted commit is not owed and nothing is
// sent; a mined one is revealed; a pending one whose nonce is unused at
// the last commit block is not owed and is cancelled (#845).
func TestRevealDecisionOnOlderRoundData(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		state  transaction.TxState
		steps  int
		reveal bool
		cancel bool
	}{
		{"reverted", transaction.TxReverted, 1, false, false},
		{"mined", transaction.TxMined, 1, true, false},
		{"pending, nonce unused", transaction.TxPending, 2, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				commitTx := common.Hash{0xc0, 0x77}
				sample := &SampleData{ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}
				old, err := json.Marshal(map[string]any{
					"Reward": 0, "Fees": 0,
					"RoundData": map[string]oldRoundData{
						"0": {SampleData: sample},
						"1": {CommitKey: []byte("key"), CommitTx: commitTx},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(old, []byte("CommitTxs")) || bytes.Contains(old, []byte("CommitConfirmed")) {
					t.Fatal("the stored data is not in the older format")
				}
				store := mock.NewStateStore()
				if err := store.Put(redistributionStatusKey, json.RawMessage(old)); err != nil {
					t.Fatal(err)
				}

				txs := newFakeTxs()
				txs.set(commitTx, tc.state)
				txs.nonces[commitTx] = owedCommitNonce
				var cancels []common.Hash
				txs.extra = []transactionmock.Option{transactionmock.WithCancelLateLotteryFunc(func(_ context.Context, h common.Hash, _ uint64, _ string) (common.Hash, error) {
					cancels = append(cancels, h)
					return common.Hash{0xcc}, nil
				})}
				chain := newFakeChain(owedRevealStart + commitSettleBlocks)
				chain.setNonceAt(func(uint64) (uint64, error) { return owedCommitNonce, nil })
				f := newRevealFixture(t, store, chain, txs)
				if _, ok := f.state().CommitKey(owedRound); !ok {
					t.Fatal("the older round data was not loaded")
				}

				var done bool
				for i := range tc.steps {
					if i > 0 {
						time.Sleep(testBlockTime)
					}
					done, _ = f.revealer.Reveal(context.Background(), owedRound)
				}
				_, reveals := f.contract.counts()
				_, hasKey := f.state().CommitKey(owedRound)
				if !done || (reveals == 1) != tc.reveal || hasKey != tc.reveal {
					t.Fatalf("done %v, reveals %d, key kept %v; want reveal %v", done, reveals, hasKey, tc.reveal)
				}
				if tc.cancel != (len(cancels) == 1 && cancels[0] == commitTx) || (!tc.cancel && len(cancels) != 0) {
					t.Fatalf("cancellations %v, want cancel of %s: %v", cancels, commitTx, tc.cancel)
				}
			})
		})
	}
}

// A late commit's cancellation that is stored but whose send is refused,
// for example nonce too low because the commit was mined late, is not
// counted and not logged as cancelled; one line says it was not accepted,
// with the error (#845).
func TestLateCancellationNotAccepted(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		o, commits := newOwedFixture(t, owedRevealStart+commitSettleBlocks, atNonceUnused, transaction.TxPending)
		o.cancelErr = errors.New("nonce too low")

		if done := o.step(t, 2); !done || o.hasKey() {
			t.Fatalf("done %v, key kept %v; want the commit not owed", done, o.hasKey())
		}
		if got := o.lateCancels(); len(got) != 1 || got[0].tx != commits[0] {
			t.Fatalf("cancellations %v, want one of %s", got, commits[0])
		}
		if got := gaugeValue(t, o.revealer.metrics.LateLotteryCancellations.WithLabelValues(commit.String())); got != 0 {
			t.Fatalf("late_lottery_cancellations{commit} %v, want 0 for a refused send", got)
		}
		if n := o.logs.count("the late commit's cancellation was not accepted"); n != 1 || !strings.Contains(o.logs.String(), "nonce too low") {
			t.Fatalf("not-accepted line logged %d times, or without the error\n%s", n, o.logs)
		}
		if n := o.logs.count("cancelled the late commit"); n != 0 {
			t.Fatalf("logged as cancelled %d times", n)
		}
	})
}
