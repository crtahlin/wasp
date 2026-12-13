// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
)

// TestPhaseOfMatchesTheOld152Arithmetic: for 152-block rounds the shared
// function gives every block the round and phase the agent computed before
// it, from blocksPerPhase = 38 (spec section 5.1: "On Gnosis every result is
// identical").
func TestPhaseOfMatchesTheOld152Arithmetic(t *testing.T) {
	t.Parallel()

	const perRound, perPhase = 152, 38
	for block := uint64(0); block < 5*perRound; block++ {
		var want PhaseType
		p := block % perRound
		switch {
		case p < perPhase:
			want = commit
		case p < 2*perPhase:
			want = reveal
		default:
			want = claim
		}
		round, phase := phaseOf(block, perRound)
		if round != block/perRound || phase != want {
			t.Fatalf("block %d: round %d phase %s, want round %d phase %s", block, round, phase, block/perRound, want)
		}
	}
}

// TestPhasesOfALengthNotDivisibleByFour: for 150-block rounds the contract's
// phases are commit 0 to 36, reveal 37 to 74 and claim 75 to 149; the claim
// phase starts at L/2 = 75, not at 2 x (L/4) = 74 (spec section 5.1).
func TestPhasesOfALengthNotDivisibleByFour(t *testing.T) {
	t.Parallel()

	const l = 150
	for _, tc := range []struct {
		offset uint64
		want   PhaseType
	}{
		{0, commit},
		{36, commit},
		{37, reveal},
		{74, reveal},
		{75, claim},
		{149, claim},
	} {
		block := 3*l + tc.offset
		round, phase := phaseOf(block, l)
		if round != 3 || phase != tc.want {
			t.Errorf("phase block %d: round %d phase %s, want round 3 phase %s", tc.offset, round, phase, tc.want)
		}
	}
	if round, phase := phaseOf(4*l, l); round != 4 || phase != commit {
		t.Errorf("first block of round 4: round %d phase %s", round, phase)
	}
}

// TestRevealerClaimStartIsHalfTheRound: the revealer's reveal and claim
// starts, its claim end and the owed-reveal deadline follow the contract
// for 150-block rounds. Fails on the code before the shared function, which
// used 2 x (L/4) for the claim start.
func TestRevealerClaimStartIsHalfTheRound(t *testing.T) {
	t.Parallel()

	r := NewRevealer(newGuardFixture(t).revealer.state, nil, nil, nil, func() time.Duration { return time.Second }, 150, log.Noop)
	if got := r.revealStart(3); got != 3*150+37 {
		t.Errorf("reveal start %d, want %d", got, 3*150+37)
	}
	if got := r.claimStart(3); got != 3*150+75 {
		t.Errorf("claim start %d, want %d", got, 3*150+75)
	}
	if got := r.claimEnd(3); got != 4*150 {
		t.Errorf("claim end %d, want %d", got, 4*150)
	}
}

// TestRevealGuardCutOffIsHalfTheRound: with 150-block rounds, block 74 of
// the round is still in the reveal phase, so the reveal guard still acts
// for an owed reveal there. With the claim start at 2 x (L/4) = 74 it
// would see the claim phase and stop.
func TestRevealGuardCutOffIsHalfTheRound(t *testing.T) {
	t.Parallel()

	f := newGuardFixtureLength(t, 150)
	f.chain.set(func(c *guardChain) { c.block = guardRound*150 + 74 })
	f.revealer.guardOwedReveal(t.Context(), guardRound)
	// one block of the reveal phase is left, so the guard logs the owed
	// reveal and that it is too late to cancel, naming block 1574, the
	// reveal phase's last
	if n := f.logs.count("not mined by block 1574"); n != 1 {
		t.Fatalf("the guard did not act at phase block 74 of a 150-block round\n%s", f.logs.String())
	}
}

// TestPhaseCheckInterval: the configured number of blocks when L/4 is
// longer than 10 blocks, otherwise one block (spec section 5.5).
func TestPhaseCheckInterval(t *testing.T) {
	t.Parallel()

	const bt = 2 * time.Second
	for _, tc := range []struct {
		l, blocks uint64
		want      time.Duration
	}{
		{152, 5, 5 * bt},
		{152, 1, bt},
		{76, 5, 5 * bt},
		{44, 5, 5 * bt}, // L/4 = 11
		{43, 5, bt},     // L/4 = 10
		{12, 5, bt},
	} {
		if got := phaseCheckInterval(tc.l, tc.blocks, bt); got != tc.want {
			t.Errorf("L %d, %d blocks: %v, want %v", tc.l, tc.blocks, got, tc.want)
		}
	}
}

// TestValidateRoundCounts checks the block counts of spec section 5.1 and
// the phase-check bound of section 5.5 against the round length, each at
// its edge.
func TestValidateRoundCounts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name               string
		l, check, cancelAt uint64
		wantIn             string // empty: no error
	}{
		{"gnosis", 152, 5, 20, ""},
		{"gnosis, the largest interval", 152, 31, 20, ""},
		{"gnosis, interval above the bound", 152, 32, 20, "phase-check-blocks 32"},
		{"76 with the default cancel-at", 76, 5, 20, "cancel-at-remaining-blocks 20"},
		{"76 with cancel-at 18", 76, 5, 18, ""},
		{"76 with cancel-at 19", 76, 5, 19, "cancel-at-remaining-blocks 19"},
		{"76 with cancel-at 10", 76, 5, 10, ""},
		{"76, the largest interval", 76, 12, 10, ""},
		{"76, interval above the bound", 76, 13, 10, "phase-check-blocks 13"},
		{"cancel-at at the margin", 152, 5, 4, "must be above 4"},
		{"cancel-at above the margin", 152, 5, 5, ""},
		{"interval 0", 152, 0, 20, "at least 1"},
		{"84, the shortest with the defaults", 84, 5, 20, ""},
		{"80 with the defaults", 80, 5, 20, "cancel-at-remaining-blocks 20"},
		{"32, the shortest the fixed counts allow", 32, 5, 5, ""},
		{"28", 28, 5, 5, "commitRoundAttempts"},
		{"0", 0, 5, 20, "round length 0"},
	} {
		err := ValidateRoundCounts(tc.l, tc.check, tc.cancelAt)
		switch {
		case tc.wantIn == "" && err != nil:
			t.Errorf("%s: %v, want no error", tc.name, err)
		case tc.wantIn != "" && (err == nil || !strings.Contains(err.Error(), tc.wantIn) || !errors.Is(err, ErrRoundCounts)):
			t.Errorf("%s: %v, want an ErrRoundCounts naming %q", tc.name, err, tc.wantIn)
		}
	}
}

// TestLastRevealBlock: the last block a reveal can be mined in is the one
// before the claim phase, L/2 into the round.
func TestLastRevealBlock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ round, l, want uint64 }{
		{9, 152, 9*152 + 75},
		{9, 76, 9*76 + 37},
		{3, 150, 3*150 + 74},
	} {
		if got := LastRevealBlock(tc.round, tc.l); got != tc.want {
			t.Errorf("round %d of %d blocks: %d, want %d", tc.round, tc.l, got, tc.want)
		}
	}
}

// TestValidateFixedCounts: the bounds that do not depend on the round
// length, checked at start also with auto.
func TestValidateFixedCounts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		check, cancelAt uint64
		wantIn          string
	}{
		{5, 20, ""},
		{1, 5, ""},
		{40, 300, ""}, // the L-dependent bounds are not checked here
		{5, 4, "must be above 4"},
		{0, 20, "at least 1"},
	} {
		err := ValidateFixedCounts(tc.check, tc.cancelAt)
		switch {
		case tc.wantIn == "" && err != nil:
			t.Errorf("%d, %d: %v", tc.check, tc.cancelAt, err)
		case tc.wantIn != "" && (err == nil || !strings.Contains(err.Error(), tc.wantIn) || !errors.Is(err, ErrRoundCounts)):
			t.Errorf("%d, %d: %v, want %q", tc.check, tc.cancelAt, err, tc.wantIn)
		}
	}
}
