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

	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
)

// Checks of the chain profile spec, section 12, that reach the agent
// (#907): the overlay check (check 7) and the sample budget warning.

// fixedGate is an overlay check with a fixed answer.
type fixedGate struct {
	play bool
	asks atomic.Int64
}

func (g *fixedGate) MayPlay(context.Context) bool {
	g.asks.Add(1)
	return g.play
}

// A staked overlay that is not the node's: the owed reveal is still sent,
// and no claim, no later commit and no sample follow. With the check
// agreeing, the same steps claim, commit and sample.
func TestOverlayCheckStopsPlayNotTheReveal(t *testing.T) {
	t.Parallel()

	for _, play := range []bool{false, true} {
		t.Run(map[bool]string{false: "disagrees", true: "agrees"}[play], func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := revealFixtureInRevealPhase(t) // round 1, commit mined
				gate := &fixedGate{play: play}
				f.agent.UseOverlayCheck(gate)
				winner := &winnerCounter{fakeContract: f.contract}
				f.agent.contracts = redistribution.Single(winner)
				ctx := t.Context()

				if err := f.agent.handleReveal(ctx, 1); err != nil {
					t.Fatalf("reveal: %v", err)
				}
				if _, reveals := f.contract.counts(); reveals != 1 || !f.state().HasRevealed(1) {
					t.Fatalf("%d reveals: the overlay check skipped the owed reveal", reveals)
				}

				f.chain.mu.Lock()
				f.chain.baseBlock = 2*testBlocksPerRound - 4 // round 1's claim phase
				f.chain.mu.Unlock()
				if err := f.agent.handleClaim(ctx, 1); err != nil {
					t.Fatalf("claim: %v", err)
				}
				want := map[bool]int64{false: 0, true: 1}[play]
				if n := winner.checks.Load(); n != want {
					t.Fatalf("%d winner checks, want %d", n, want)
				}

				f.setSample(2)
				f.chain.mu.Lock()
				f.chain.baseBlock = 2*testBlocksPerRound + 1
				f.chain.start = time.Now()
				f.chain.mu.Unlock()
				f.state().SetCurrentBlock(2*testBlocksPerRound + 1)
				_ = f.agent.handleCommit(ctx, 2)
				if commits, _ := f.contract.counts(); int64(commits) != want {
					t.Fatalf("%d commits in the next round, want %d", commits, want)
				}

				f.agent.store = mockstorer.NewReserve()
				if _, err := f.agent.handleSample(ctx, 2); err != nil {
					t.Fatalf("sample: %v", err)
				}
				if n := winner.playChecks.Load(); n != want {
					t.Fatalf("%d play checks, want %d", n, want)
				}
			})
		})
	}
}

// The sampling budget is 112 blocks at 152, and the warning fires only
// above its share.
func TestSampleBudget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ l, blocks uint64 }{{152, 112}, {76, 55}, {150, 110}, {4, 1}, {2, 0}} {
		if got := samplingBudgetBlocks(tc.l); got != tc.blocks {
			t.Errorf("samplingBudgetBlocks(%d) = %d, want %d", tc.l, got, tc.blocks)
		}
	}
	for _, tc := range []struct {
		dur    time.Duration
		bt     time.Duration
		share  float64
		budget time.Duration
		over   bool
	}{
		{448 * time.Second, 5 * time.Second, 0.8, 560 * time.Second, false},
		{449 * time.Second, 5 * time.Second, 0.8, 560 * time.Second, true},
		{180 * time.Second, 2 * time.Second, 0.8, 224 * time.Second, true},
		{180 * time.Second, 2 * time.Second, 0, 0, false},
	} {
		budget, over := overSampleBudget(tc.dur, 152, tc.bt, tc.share)
		if budget != tc.budget || over != tc.over {
			t.Errorf("overSampleBudget(%s, 152, %s, %v) = %s, %v; want %s, %v", tc.dur, tc.bt, tc.share, budget, over, tc.budget, tc.over)
		}
	}
}

// A sample over the share of the budget is warned about once; with the
// share 0, or a budget it fits, nothing is logged.
func TestSampleBudgetWarning(t *testing.T) {
	t.Parallel()

	const line = "sample-budget-warning"
	for _, tc := range []struct {
		name  string
		bt    time.Duration
		share float64
		lines int
	}{
		{"over", time.Nanosecond, 0.8, 1}, // a budget of 14 ns
		{"off", time.Nanosecond, 0, 0},
		{"fits", time.Hour, 0.8, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, _, logs := sampleFixture(t, 0)
			// The sample takes at least 1 ms: a mock sample can measure
			// 0 on a coarse clock (Windows), which no budget is below.
			f.agent.store = mockstorer.NewReserve(
				mockstorer.WithSample(storer.RandSample(t, nil)),
				mockstorer.WithSampleHook(func() { time.Sleep(time.Millisecond) }),
			)
			f.agent.blockTime = func() time.Duration { return tc.bt }
			f.agent.SetSampleBudgetWarning(tc.share)
			f.state().SetCurrentBlock(testBlocksPerRound + 9) // round 1, claim
			played, err := f.agent.handleSample(context.Background(), 1)
			if !played || err != nil {
				t.Fatalf("handleSample = %v, %v", played, err)
			}
			if n := logs.count(line); n != tc.lines {
				t.Fatalf("%d warnings, want %d", n, tc.lines)
			}
		})
	}
}
