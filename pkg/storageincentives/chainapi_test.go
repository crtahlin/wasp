// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"testing"

	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
)

// The read-only accessors GET /chain uses (#916, spec section 7).

// LastMismatchRound is the round of the last disagreement, and a stop
// always comes with a round; MayPlay and Stopped answer as before.
func TestRoundTrackerLastMismatchRound(t *testing.T) {
	t.Parallel()

	t.Run("disagreements", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, head: 1000*152 + 2}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		if r, ok := tr.LastMismatchRound(); ok {
			t.Fatalf("a mismatch round %d before any disagreement", r)
		}
		tr.Pin(t.Context(), 0, 1000)
		if r, ok := tr.LastMismatchRound(); !ok || r != 1000 {
			t.Fatalf("last mismatch round %d %v, want 1000", r, ok)
		}
		if tr.Stopped() || tr.MayPlay(0, 1000) || !tr.MayPlay(0, 1001) {
			t.Fatalf("after one disagreement: stopped %v, may play 1000 %v, 1001 %v", tr.Stopped(), tr.MayPlay(0, 1000), tr.MayPlay(0, 1001))
		}
		f.setHead(1002*152 + 2)
		tr.Pin(t.Context(), 0, 1002)
		if r, ok := tr.LastMismatchRound(); !ok || r != 1002 {
			t.Fatalf("last mismatch round %d %v, want 1002", r, ok)
		}
		if !tr.Stopped() || tr.MayPlay(0, 1003) {
			t.Fatal("the confirmed disagreement did not stop play")
		}
	})

	t.Run("learned length refused by Validate", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76}
		tr := newTracker(f, RoundTrackerOptions{Auto: true, Validate: func(l uint64) error { return ValidateRoundCounts(l, 5, 20) }})
		learn(t, tr, f, 745, 845)
		if !tr.Stopped() || tr.MayPlay(0, 11) || tr.Length() != 0 {
			t.Fatalf("stopped %v, length %d", tr.Stopped(), tr.Length())
		}
		// the second pin, round 11 at block 836, gave the refused length
		if r, ok := tr.LastMismatchRound(); !ok || r != 11 {
			t.Fatalf("last mismatch round %d %v, want 11", r, ok)
		}
	})

	t.Run("a structure auto cannot learn", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, origin: 5}
		tr := newTracker(f, RoundTrackerOptions{Auto: true})
		learn(t, tr, f, 745, 1000)
		if _, ok := tr.LastMismatchRound(); !ok {
			t.Fatal("no mismatch round after a disagreement while learning")
		}
	})
}

// StepBackState follows the step-back state: none, unconfirmed after one
// head 65 blocks below the record, confirmed after a second, none again
// once a head reaches the record; none for an inert block order.
func TestBlockOrderStepBackState(t *testing.T) {
	t.Parallel()

	if s := inertBlockOrder().StepBackState(); s != "none" {
		t.Fatalf("inert block order: %q", s)
	}
	clock := newFakeClock()
	b := newTestBlockOrder(mock.NewStateStore(), clock)
	if s := b.StepBackState(); s != "none" {
		t.Fatalf("at start: %q", s)
	}
	observeHeads(b, clock, 15_200, 15_205) // record 15,200
	if s := b.StepBackState(); s != "none" {
		t.Fatalf("with a record: %q", s)
	}
	observeHeads(b, clock, 15_200-65)
	if s := b.StepBackState(); s != "unconfirmed" {
		t.Fatalf("after one head 65 below the record: %q", s)
	}
	observeHeads(b, clock, 15_130) // 70 below: the step back is confirmed
	if s := b.StepBackState(); s != "confirmed" {
		t.Fatalf("after a second: %q", s)
	}
	observeHeads(b, clock, 15_200)
	if s := b.StepBackState(); s != "none" {
		t.Fatalf("at the record again: %q", s)
	}
}

func TestPhaseOffsetsExported(t *testing.T) {
	t.Parallel()
	for _, l := range []uint64{32, 76, 150, 152} {
		r1, c1 := PhaseOffsets(l)
		r2, c2 := phaseOffsets(l)
		if r1 != r2 || c1 != c2 {
			t.Errorf("L %d: %d %d, want %d %d", l, r1, c1, r2, c2)
		}
	}
}

func TestSamplingBudgetBlocksExported(t *testing.T) {
	t.Parallel()
	for _, l := range []uint64{32, 76, 150, 152} {
		if got, want := SamplingBudgetBlocks(l), samplingBudgetBlocks(l); got != want {
			t.Errorf("L %d: %d, want %d", l, got, want)
		}
	}
	if got := SamplingBudgetBlocks(152); got != 112 {
		t.Errorf("L 152: %d, want 112", got)
	}
}
