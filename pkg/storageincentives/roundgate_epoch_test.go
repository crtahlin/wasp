// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"sync"
	"testing"
)

// roundGateRecorder is a RoundGate that records what it is asked and lets
// nothing play.
type roundGateRecorder struct {
	mu    sync.Mutex
	asked []roundPos
}

func (g *roundGateRecorder) MayPlay(context.Context) bool { return false }

func (g *roundGateRecorder) MayPlayRound(_ context.Context, epoch int, round uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, roundPos{epoch: epoch, round: round})
	return false
}

func (g *roundGateRecorder) last() (roundPos, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.asked) == 0 {
		return roundPos{}, false
	}
	return g.asked[len(g.asked)-1], true
}

// TestRoundGateAskedWithEpoch: the commit and the claim of the first round
// of a new epoch, R1 = epB / L1, ask the contract set gate with epoch 1,
// and the sample in the last old round's claim phase asks it for the
// schedule's next round, (1, R1), not for round + 1 of epoch 0 (#1025 with
// #1026). With L1 = 96 the round number falls from 19 to 10, so epoch 0
// would select the old contract set. Mutations caught: passing epoch 0, or
// round + 1, to the gate.
func TestRoundGateAskedWithEpoch(t *testing.T) {
	t.Parallel()

	const l1 = 96
	r1 := uint64(epB / l1)
	want := roundPos{epoch: 1, round: r1}

	// the sample for R1, in the claim phase of (0, 19)
	h := newEpochHarness(t, 19*ljL+ljL/2, l1)
	gate := &roundGateRecorder{}
	h.agent.UseOverlayCheck(gate)
	if played, err := h.agent.handleSample(context.Background(), 19); err != nil || played {
		t.Fatalf("handleSample: %t, %v", played, err)
	}
	if got, ok := gate.last(); !ok || got != want {
		t.Fatalf("sample asked %+v (%t), want %+v", got, ok, want)
	}

	// the commit and the claim of R1, at R1's first block
	h = newEpochHarness(t, epB, l1)
	h.agent.pos.store(roundPos{epoch: 1, round: r1})
	gate = &roundGateRecorder{}
	h.agent.UseOverlayCheck(gate)
	if h.agent.mayCommit(context.Background(), r1) {
		t.Fatal("mayCommit let a commit through a gate that refuses")
	}
	if got, ok := gate.last(); !ok || got != want {
		t.Fatalf("commit asked %+v (%t), want %+v", got, ok, want)
	}
	h.state.SetHasRevealed(r1)
	if err := h.agent.handleClaim(context.Background(), r1); err != nil {
		t.Fatal(err)
	}
	if n := len(gate.asked); n != 2 {
		t.Fatalf("the claim did not ask the gate: %+v", gate.asked)
	}
	if got, _ := gate.last(); got != want {
		t.Fatalf("claim asked %+v, want %+v", got, want)
	}
}
