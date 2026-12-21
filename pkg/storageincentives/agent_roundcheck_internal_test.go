// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
)

// winnerCounter counts winner and play checks; the node did not win and
// does not play.
type winnerCounter struct {
	*fakeContract
	checks     atomic.Int64
	playChecks atomic.Int64
}

func (c *winnerCounter) IsWinner(context.Context) (bool, error) {
	c.checks.Add(1)
	return false, nil
}

func (c *winnerCounter) IsPlaying(context.Context, uint8) (bool, error) {
	c.playChecks.Add(1)
	return false, nil
}

// TestOwedRevealSurvivesNotPlaying: a commit is mined, then a round check
// disagrees, (a) the phase split before the reveal, (b) the pin of the
// round; once from one endpoint, and confirmed by a second endpoint. In
// each case the reveal is still sent and no claim is attempted; a later
// commit is refused only after a confirmed disagreement (spec section 1,
// section 5.4).
func TestOwedRevealSurvivesNotPlaying(t *testing.T) {
	t.Parallel()

	for _, check := range []string{"phase split", "pin"} {
		for _, confirmed := range []bool{false, true} {
			name := check
			if confirmed {
				name += ", confirmed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					// round 1 of 16-block rounds: commit 16-19, reveal 20-23,
					// claim 24-31; the contracts use 20-block rounds
					f := revealFixtureInRevealPhase(t) // block 21, commit mined
					contracts := &fakeContracts{length: 20, head: 21}
					if confirmed {
						contracts.other = &fakeContracts{length: 20}
					}
					tr := newTracker(contracts, RoundTrackerOptions{Length: testBlocksPerRound})
					f.agent.rounds = tr
					winner := &winnerCounter{fakeContract: f.contract}
					f.agent.contracts = redistribution.Single(winner)
					ctx := t.Context()

					switch check {
					case "phase split":
						tr.PhaseSplit(ctx, 0, 1, reveal)
					case "pin":
						contracts.setHead(testBlocksPerRound + 3)
						tr.Pin(ctx, 0, 1)
					}
					if tr.mismatches(t) != 1 || tr.Stopped() != confirmed {
						t.Fatalf("mismatches %v stopped %v", tr.mismatches(t), tr.Stopped())
					}

					if err := f.agent.handleReveal(ctx, 1); err != nil {
						t.Fatalf("reveal: %v", err)
					}
					if _, reveals := f.contract.counts(); reveals != 1 || !f.state().HasRevealed(1) {
						t.Fatalf("%d reveals: not playing skipped the owed reveal", reveals)
					}

					f.chain.mu.Lock()
					f.chain.baseBlock = 2*testBlocksPerRound - 4 // round 1's claim phase
					f.chain.mu.Unlock()
					if err := f.agent.handleClaim(ctx, 1); err != nil {
						t.Fatalf("claim: %v", err)
					}
					if n := winner.checks.Load(); n != 0 {
						t.Fatalf("%d winner checks in a round not played", n)
					}

					// the next round's commit
					f.setSample(2)
					f.chain.mu.Lock()
					f.chain.baseBlock = 2*testBlocksPerRound + 1
					f.chain.start = time.Now()
					f.chain.mu.Unlock()
					f.state().SetCurrentBlock(2*testBlocksPerRound + 1)
					_ = f.agent.handleCommit(ctx, 2)
					commits, _ := f.contract.counts()
					if want := map[bool]int{false: 1, true: 0}[confirmed]; commits != want {
						t.Fatalf("%d commits in the next round, want %d", commits, want)
					}

					// the sample for the round after: none once play stopped
					f.agent.store = mockstorer.NewReserve()
					if _, err := f.agent.handleSample(ctx, 2); err != nil {
						t.Fatalf("sample: %v", err)
					}
					if want := map[bool]int64{false: 1, true: 0}[confirmed]; winner.playChecks.Load() != want {
						t.Fatalf("%d play checks, want %d", winner.playChecks.Load(), want)
					}
				})
			})
		}
	}
}

// TestClaimAndThePhaseSplit: the claim is held back by a phase-split read
// before it only when the read has answered and disagrees; a read that
// has not answered when the claim is ready does not delay it and counts
// as failed (spec section 5.2).
func TestClaimAndThePhaseSplit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		contracts *fakeContracts
		wantClaim bool
		failures  float64
	}{
		{"agrees", &fakeContracts{length: ptBlocksPerRound}, true, 0},
		{"has not answered", &fakeContracts{length: ptBlocksPerRound, block: true}, true, 1},
		{"disagrees", &fakeContracts{length: ptBlocksPerRound + 8}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h, _ := estimating(t, ptClaimStart, func(string, int) error { return nil })
				claimHarness(t, h)
				h.chain.mineOnSign = func(int) bool { return true }
				tc.contracts.head = ptClaimStart
				tr := newTracker(tc.contracts, RoundTrackerOptions{Length: ptBlocksPerRound})
				h.agent.rounds = tr

				ctx, cancel := context.WithCancel(roundCtx(t))
				defer cancel()
				done := make(chan struct{})
				go func() {
					tr.PhaseSplit(ctx, 0, 1, claim)
					close(done)
				}()
				synctest.Wait() // the read has answered, or waits for its context

				if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
					t.Fatalf("handleClaim: %v", err)
				}
				if got := len(h.chain.signedTxs()) > 0; got != tc.wantClaim {
					t.Fatalf("claim sent %v, want %v", got, tc.wantClaim)
				}
				if got := tr.failures(t); got != tc.failures {
					t.Fatalf("failures %v, want %v", got, tc.failures)
				}
				cancel()
				<-done
			})
		})
	}
}

// TestPinAndTheCommitOfItsRound: the commit does not wait for the pin of
// its round (the commit's own guard is waitForCommitRound). A pin that
// answers and disagrees after the round's commit was sent does not stop
// that commit, but stops the round's claim; a pin that answered before
// the commit stops the commit. Here the pin's reads are held until the
// commit has been broadcast, which is the order of a normal round.
func TestPinAndTheCommitOfItsRound(t *testing.T) {
	t.Parallel()

	for _, pinFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "the pin answers after the commit", true: "the pin answered before the commit"}[pinFirst], func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// round 1 of 16-block rounds, commit phase; the contracts
				// use 20-block rounds
				f := newRevealFixture(t, mock.NewStateStore(), newFakeChain(testBlocksPerRound+1), newFakeTxs())
				f.setSample(1)
				f.state().SetCurrentBlock(testBlocksPerRound + 1)
				contracts := &fakeContracts{length: 20, head: testBlocksPerRound + 1}
				tr := newTracker(contracts, RoundTrackerOptions{Length: testBlocksPerRound})
				f.agent.rounds = tr
				winner := &winnerCounter{fakeContract: f.contract}
				f.agent.contracts = redistribution.Single(winner)
				ctx := t.Context()

				pinned := make(chan struct{})
				if pinFirst {
					tr.Pin(ctx, 0, 1)
					close(pinned)
				} else {
					// the pin starts with the commit, as the agent starts
					// both at the first phase check of the round, and its
					// reads answer only once the commit is broadcast
					contracts.gate = make(chan struct{})
					f.contract.commitResult = func(context.Context, common.Hash) error {
						close(contracts.gate)
						return nil
					}
					go func() {
						tr.Pin(ctx, 0, 1)
						close(pinned)
					}()
				}
				if err := f.agent.handleCommit(ctx, 1); err != nil {
					t.Fatalf("commit: %v", err)
				}
				<-pinned
				commits, _ := f.contract.counts()
				if want := map[bool]int{false: 1, true: 0}[pinFirst]; commits != want {
					t.Fatalf("%d commits, want %d", commits, want)
				}
				if tr.mismatches(t) != 1 || tr.MayPlay(0, 1) {
					t.Fatalf("mismatches %v, may play %v", tr.mismatches(t), tr.MayPlay(0, 1))
				}

				// the round's claim, after a reveal
				f.state().SetHasRevealed(1)
				if err := f.agent.handleClaim(ctx, 1); err != nil {
					t.Fatalf("claim: %v", err)
				}
				if n := winner.checks.Load(); n != 0 {
					t.Fatalf("%d winner checks: the claim of the round was not stopped", n)
				}
			})
		})
	}
}
