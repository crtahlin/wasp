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
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// A step back in block numbers and the owed reveal (spec
// docs/experiments/chain-profile/spec.md, section 7; #912; the owed-reveal
// test of #903, cases c and d).

// steppedChain is the fake chain seen through an endpoint whose head is
// back blocks behind it: the block number and the latest header.
type steppedChain struct {
	*fakeChain
	mu   sync.Mutex
	back uint64
}

func (c *steppedChain) setBack(n uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.back = n
}

func (c *steppedChain) behind() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.back
}

func (c *steppedChain) BlockNumber(ctx context.Context) (uint64, error) {
	b, err := c.fakeChain.BlockNumber(ctx)
	return b - c.behind(), err
}

func (c *steppedChain) HeaderByNumber(ctx context.Context, at *big.Int) (*types.Header, error) {
	h, err := c.fakeChain.HeaderByNumber(ctx, at)
	if err != nil || at != nil {
		return h, err
	}
	h.Number = new(big.Int).Sub(h.Number, new(big.Int).SetUint64(c.behind()))
	return h, nil
}

// Round 10 of 16-block rounds: commit 160-163, reveal 164-167, claim
// 168-175.
const (
	sbRound      = 10
	sbStart      = sbRound * testBlocksPerRound
	sbRevealFrom = sbStart + testBlocksPerPhase
	sbClaimFrom  = sbStart + testBlocksPerRound/2
)

// stepBackFixture has a commit for round 10 stored with commitStatus, the
// chain at block 161 seen through a stepped chain, and a block order check
// whose record is 161.
func stepBackFixture(t *testing.T, commitStatus transaction.TxState, extra ...transactionmock.Option) (*revealFixture, *steppedChain, *BlockOrder) {
	t.Helper()
	store := mock.NewStateStore()
	txs := newFakeTxs()
	txs.extra = extra
	f := newRevealFixture(t, store, newFakeChain(sbStart+1), txs)
	f.setSample(sbRound)
	if err := f.state().SetCommitKey(sbRound, []byte("key")); err != nil {
		t.Fatal(err)
	}
	h := f.txs.newHash()
	f.txs.set(h, commitStatus)
	if err := f.state().SetCommitTx(sbRound, h); err != nil {
		t.Fatal(err)
	}
	stepped := &steppedChain{fakeChain: f.chain}
	f.revealer.backend = stepped
	bo := NewBlockOrder(BlockOrderOptions{
		Store:     store,
		BlockTime: func() time.Duration { return testBlockTime },
		Length:    f.revealer.roundLength,
	})
	f.revealer.UseBlockOrder(bo)
	ctx := context.Background()
	f.revealer.realHead(ctx) // 161
	time.Sleep(testBlockTime)
	f.revealer.realHead(ctx) // 162: the record is 161
	if rec, ok := bo.Highest(); !ok || rec != sbStart+1 {
		t.Fatalf("record %d %v", rec, ok)
	}
	return f, stepped, bo
}

// The commit of round 10 is mined (or its receipt is not seen), then the
// endpoint's head steps back, across round boundaries, so the
// owed round is above the stepped-back head's round. The endpoint lags
// 100 blocks, more than the 65 the check needs, so the step back lasts. The reveal is still
// sent, from the stored round, in round 10's reveal phase as estimated
// from the highest head seen; the key is not removed; no claim and no
// later commit is sent; the stop wait sees the owed round.
func TestOwedRevealAcrossStepBack(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		status transaction.TxState
	}{
		{"commit mined", transaction.TxMined},
		{"commit receipt not seen", transaction.TxNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, stepped, bo := stepBackFixture(t, tc.status)
				ctx := context.Background()

				// The chain is at 162; the endpoint lags 100 blocks, so its
				// heads stay more than 64 below the record of 161 for the
				// whole round (a lag of 66 would end the step back two
				// blocks later, as the chain moves on).
				stepped.setBack(100)
				f.revealer.realHead(ctx) // a step back, round 3
				f.state().SetCurrentBlock(sbStart + 2 - 100)
				if !bo.SteppedBack() {
					t.Fatal("no step back")
				}
				if round, deadline, ok := f.revealer.Pending(); !ok || round != sbRound || deadline != sbClaimFrom {
					t.Fatalf("Pending = %d, %d, %v; want round %d up to %d", round, deadline, ok, sbRound, sbClaimFrom)
				}
				time.Sleep(testBlockTime)
				f.revealer.realHead(ctx) // confirmed

				// the agent: no reveal from the stepped-back head's round,
				// no claim, no commit of the next round
				winner := &winnerCounter{fakeContract: f.contract}
				f.agent.contracts = redistribution.Single(winner)
				if err := f.agent.handleReveal(ctx, 3); err != nil {
					t.Fatal(err)
				}

				time.Sleep(10 * testBlockTime) // past round 10's claim start
				synctest.Wait()
				if !bo.SteppedBack() {
					t.Fatal("the step back ended while the endpoint still lags")
				}

				f.contract.mu.Lock()
				attempts := append([]uint64(nil), f.contract.attemptAt...)
				reveals := f.contract.reveals
				f.contract.mu.Unlock()
				if reveals != 1 || len(attempts) != 1 || attempts[0] < sbRevealFrom || attempts[0] >= sbClaimFrom {
					t.Fatalf("%d reveals at blocks %v; want one in [%d, %d)", reveals, attempts, sbRevealFrom, sbClaimFrom)
				}
				if !f.state().HasRevealed(sbRound) {
					t.Fatal("round not marked revealed")
				}
				if _, ok := f.state().CommitKey(sbRound); !ok {
					t.Fatal("the commit key was removed")
				}

				if err := f.agent.handleClaim(ctx, sbRound); err != nil {
					t.Fatal(err)
				}
				if n := winner.checks.Load(); n != 0 {
					t.Fatalf("%d winner checks across a step back", n)
				}
				f.setSample(sbRound + 1)
				if err := f.agent.handleCommit(ctx, sbRound+1); err != nil {
					t.Fatal(err)
				}
				if commits, _ := f.contract.counts(); commits != 0 {
					t.Fatalf("%d commits across a step back", commits)
				}
				if err := f.revealer.Close(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// One endpoint reports a head 100 blocks ahead once (case d): the record
// does not move, later correct heads are not a step back, and the reveal
// is sent by the agent's reveal phase as before.
func TestOneHeadFarAheadDoesNotStopTheReveal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f, stepped, bo := stepBackFixture(t, transaction.TxMined)
		ctx := context.Background()

		bo.Observe(sbStart + 2 + 100)
		time.Sleep(testBlockTime)
		stepped.setBack(0)
		f.revealer.realHead(ctx) // 163
		if rec, _ := bo.Highest(); rec >= sbStart+100 {
			t.Fatalf("record %d after one far-ahead head", rec)
		}
		if bo.SteppedBack() {
			t.Fatal("a correct head after a far-ahead one is a step back")
		}

		rctx, cancel := context.WithTimeout(ctx, 10*testBlockTime)
		defer cancel()
		if err := f.agent.handleReveal(rctx, sbRound); err != nil {
			t.Fatal(err)
		}
		if _, reveals := f.contract.counts(); reveals != 1 || !f.state().HasRevealed(sbRound) {
			t.Fatalf("%d reveals", reveals)
		}
		if err := f.revealer.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

// The purge keeps a round that still owes a reveal, and the round before
// it with its sample, through a forward jump of 11 rounds, until a
// confirmed head is past its claim start.
func TestPurgeKeepsOwedRound(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f, _, bo := stepBackFixture(t, transaction.TxMined)
		ctx := context.Background()
		// an older round, revealed: purged as before
		if err := f.state().SetCommitKey(3, []byte("old")); err != nil {
			t.Fatal(err)
		}
		f.state().SetHasRevealed(3)

		f.state().SetCurrentEvent(commit, sbRound+11)
		f.state().purgeStaleRoundData(config.Schedule{}, f.revealer.stillOwed)
		if _, ok := f.state().CommitKey(sbRound); !ok {
			t.Fatal("the owed round's commit key was purged after a forward jump")
		}
		if _, ok := f.state().SampleData(sbRound - 1); !ok {
			t.Fatal("the owed round's sample was purged after a forward jump")
		}
		if _, ok := f.state().CommitKey(3); ok {
			t.Fatal("a revealed old round was kept")
		}

		// confirmed heads past round 10's claim start
		time.Sleep((sbClaimFrom - sbStart) * testBlockTime)
		f.revealer.realHead(ctx)
		time.Sleep(testBlockTime)
		f.revealer.realHead(ctx)
		if rec, _ := bo.Highest(); rec < sbClaimFrom {
			t.Fatalf("record %d", rec)
		}
		f.state().purgeStaleRoundData(config.Schedule{}, f.revealer.stillOwed)
		if _, ok := f.state().CommitKey(sbRound); ok {
			t.Fatal("kept after a confirmed head passed its claim start")
		}
		if _, ok := f.state().SampleData(sbRound - 1); ok {
			t.Fatal("the sample was kept after a confirmed head passed the claim start")
		}
	})
}

// Pins of the round tracker on a lagging endpoint (#903 and #912): a pin
// of a stepped-back round reads blocks the endpoint has, and agrees; a
// pin of a round whose first block is above the lagging head finds no
// head and counts as a failed read. Neither stops play.
func TestPinsOnALaggingEndpoint(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		contracts := &fakeContracts{length: testBlocksPerRound, head: sbStart + 2 - 65}
		tr := newTracker(contracts, RoundTrackerOptions{Length: testBlocksPerRound})
		ctx := context.Background()

		tr.Pin(ctx, 0, 6)
		if tr.mismatches(t) != 0 || tr.failures(t) != 0 {
			t.Fatalf("pin of a stepped-back round: mismatches %v failures %v", tr.mismatches(t), tr.failures(t))
		}
		tr.Pin(ctx, 0, sbRound)
		if tr.mismatches(t) != 0 || tr.failures(t) != 1 {
			t.Fatalf("pin above the lagging head: mismatches %v failures %v", tr.mismatches(t), tr.failures(t))
		}
		if tr.Stopped() || !tr.MayPlay(0, sbRound+1) {
			t.Fatal("pins on a lagging endpoint stopped play")
		}
	})
}

// revealsMined reports the reveals sent and whether round 10 is revealed.
func revealsMined(f *revealFixture) (int, bool) {
	_, reveals := f.contract.counts()
	return reveals, f.state().HasRevealed(sbRound)
}

// The step back alone starts the reveal across it, with no reveal phase of
// the agent's: (a) a step back seen by the early reveal or another read at
// start, before any phase; (b) a step back that begins after the agent's
// reveal-phase handler for the round has run and ended.
func TestStepBackStartsTheRevealOnItsOwn(t *testing.T) {
	t.Parallel()

	for _, handlerRanFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "no reveal phase handler", true: "after the reveal phase handler ended"}[handlerRanFirst], func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, stepped, bo := stepBackFixture(t, transaction.TxMined)
				ctx := context.Background()
				if handlerRanFirst {
					// the handler of round 10's reveal phase, ended before
					// the reveal phase opened (its phase context ended)
					hctx, cancel := context.WithTimeout(ctx, testBlockTime)
					_ = f.agent.handleReveal(hctx, sbRound)
					cancel()
					if n, _ := revealsMined(f); n != 0 {
						t.Fatal("the handler revealed before the reveal phase")
					}
				}
				stepped.setBack(100)
				f.revealer.realHead(ctx)
				if !bo.SteppedBack() {
					t.Fatal("no step back")
				}

				time.Sleep(10 * testBlockTime)
				synctest.Wait()
				if n, revealed := revealsMined(f); n != 1 || !revealed {
					t.Fatalf("%d reveals, revealed %v: the step back did not start the owed reveal", n, revealed)
				}
				if err := f.revealer.Close(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// The agent's reveal phase starts the reveal across a step back when the
// step back's own start found nothing owed: the commit key was stored just
// after the step back began (a commit decided before it, whose key was
// written after it was seen).
func TestRevealPhaseStartsTheRevealAcrossAStepBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f, stepped, bo := stepBackFixture(t, transaction.TxMined)
		ctx := context.Background()
		if err := f.state().RemoveCommitKey(sbRound); err != nil {
			t.Fatal(err)
		}
		stepped.setBack(100)
		f.revealer.realHead(ctx) // the step back starts, nothing owed yet
		synctest.Wait()
		if !bo.SteppedBack() {
			t.Fatal("no step back")
		}
		if err := f.state().SetCommitKey(sbRound, []byte("key")); err != nil {
			t.Fatal(err)
		}

		// the agent's reveal phase of the stepped-back head's round
		if err := f.agent.handleReveal(ctx, 3); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * testBlockTime)
		synctest.Wait()
		if n, revealed := revealsMined(f); n != 1 || !revealed {
			t.Fatalf("%d reveals, revealed %v: the reveal phase did not start the owed reveal", n, revealed)
		}
		if err := f.revealer.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

// The reveal guard counts blocks across a step back from the highest head
// seen, as the reveal steps do: once that estimate is past the claim
// start, the owed reveal behind a blocked nonce is no longer reported,
// although the stepped-back block number is far below it.
func TestRevealGuardAcrossStepBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		blocker := transaction.BlockedTransaction{Hash: common.Hash{0xbb}, Nonce: 0, Reason: "test"}
		f, stepped, bo := stepBackFixture(t, transaction.TxMined,
			transactionmock.WithBlockedBeforeFunc(func(uint64) []transaction.BlockedTransaction {
				return []transaction.BlockedTransaction{blocker}
			}))
		ctx := context.Background()
		// the reveal is listed and never broadcast
		f.contract.revealPre = func(int) error { return errors.New("not sent") }
		h := f.txs.newHash()
		if err := f.state().AddRevealTx(sbRound, h, sbRevealFrom); err != nil {
			t.Fatal(err)
		}

		stepped.setBack(100)
		f.revealer.realHead(ctx)
		if !bo.SteppedBack() {
			t.Fatal("no step back")
		}
		time.Sleep(10 * testBlockTime) // the estimate is past 168
		synctest.Wait()
		if est, _ := bo.EstimatedBlock(); est < sbClaimFrom {
			t.Fatalf("estimate %d", est)
		}

		f.revealer.metrics.RevealOwedBehindBlockedNonce.Set(1)
		f.revealer.guardOwedReveal(ctx, sbRound)
		if g := gaugeValue(t, f.revealer.metrics.RevealOwedBehindBlockedNonce); g != 0 {
			t.Fatalf("owed-behind-blocked gauge %v past the estimated claim start; the guard counted from the stepped-back block", g)
		}
		if err := f.revealer.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
