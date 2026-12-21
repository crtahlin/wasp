// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"errors"
	"fmt"
	"time"

	"github.com/ethersphere/bee/v2/pkg/config"
)

// The round structure follows the contract exactly (spec section 5.1):
// rounds of L blocks start at block 0, the commit phase is the blocks
// [0, L/4) of a round, the reveal phase [L/4, L/2) and the claim phase
// [L/2, L), with integer division. Every place that needs a phase boundary
// takes it from phaseOffsets, so the agent, the revealer and the reveal
// guard cannot disagree about where a phase starts.

// phaseOffsets returns how many blocks into a round of length l the reveal
// phase and the claim phase start; the round schedule computes them with
// the same function (config.PhaseOffsets, #1026).
func phaseOffsets(l uint64) (revealStart, claimStart uint64) {
	return config.PhaseOffsets(l)
}

// PhaseOffsets is phaseOffsets for readers outside the package, so they
// compute the phase boundaries with the same code (#916).
func PhaseOffsets(l uint64) (revealStart, claimStart uint64) {
	return phaseOffsets(l)
}

// LastRevealBlock is the last block of a round's reveal phase in rounds of
// length l: a reveal owed for the round must be mined by it.
func LastRevealBlock(round, l uint64) uint64 {
	_, claimStart := phaseOffsets(l)
	return round*l + claimStart - 1
}

// phaseOf returns the round and the phase of block in rounds of length l,
// which must not be 0.
func phaseOf(block, l uint64) (uint64, PhaseType) {
	revealStart, claimStart := phaseOffsets(l)
	p := block % l
	switch {
	case p < revealStart:
		return block / l, commit
	case p < claimStart:
		return block / l, reveal
	default:
		return block / l, claim
	}
}

// DefaultPhaseCheckBlocks is how many blocks apart the agent checks for a
// phase change when a phase is longer than 10 blocks, unless configured
// otherwise (storage-incentives.phase-check-blocks).
const DefaultPhaseCheckBlocks = 5

// phaseCheckInterval is the time between two phase checks: blocks block
// times when the shorter phase, L/4, is longer than 10 blocks, otherwise
// one block time (spec section 5.5).
func phaseCheckInterval(l, blocks uint64, blockTime time.Duration) time.Duration {
	if l/4 > 10 && blocks > 0 {
		return blockTime * time.Duration(blocks)
	}
	return blockTime
}

// DefaultCancelAtRemainingBlocks is the default of
// storage-incentives.reveal-guard.cancel-at-remaining-blocks.
const DefaultCancelAtRemainingBlocks = cancelAtRemainingBlocks

// ErrRoundCounts is returned by ValidateRoundCounts.
var ErrRoundCounts = errors.New("a block count does not fit the round length")

// ValidateRoundCounts checks every block count measured inside a phase
// against the round length l (spec section 5.1, "Block counts inside a
// phase", and section 5.5): each must end inside the phase it is used in.
// phaseCheckBlocks and cancelAt are the configured values; the others are
// fixed in code. The error names each count that does not fit, and l.
func ValidateRoundCounts(l, phaseCheckBlocks, cancelAt uint64) error {
	if l == 0 {
		return fmt.Errorf("%w: round length 0", ErrRoundCounts)
	}
	quarter := l / 4
	var errs []error
	below := func(name string, v, limit uint64, limitText string) {
		if v >= limit {
			errs = append(errs, fmt.Errorf("%s %d must be below %s (%d) for %d-block rounds", name, v, limitText, limit, l))
		}
	}
	below("revealStepBlocks", revealStepBlocks, quarter, "L/4")
	below("revealLateWarnBlocks", revealLateWarnBlocks, quarter, "L/4")
	below("commitSettleBlocks", commitSettleBlocks, quarter, "L/4")
	below("lastCommitBlockOffset", lastCommitBlockOffset, quarter, "L/4")
	below("revealLastChanceBlocks", revealLastChanceBlocks, quarter, "L/4")
	below("revealReplaceAfterBlocks", revealReplaceAfterBlocks, quarter, "L/4")
	below("playCheckAttempts", playCheckAttempts, quarter, "L/4")
	below("winnerCheckAttempts", winnerCheckAttempts, l/2, "L/2")
	if quarter < lastCommitBlockOffset || commitRoundAttempts-1 >= quarter-lastCommitBlockOffset {
		errs = append(errs, fmt.Errorf("commitRoundAttempts %d: its %d waits must end before the last block a commit succeeds in, L/4-%d, for %d-block rounds", commitRoundAttempts, commitRoundAttempts-1, lastCommitBlockOffset, l))
	}
	below("storage-incentives.reveal-guard.cancel-at-remaining-blocks", cancelAt, quarter, "L/4")
	errs = append(errs, fixedCountErrors(phaseCheckBlocks, cancelAt)...)
	if limit, ok := phaseCheckBound(l); ok && phaseCheckBlocks > limit {
		errs = append(errs, fmt.Errorf("storage-incentives.phase-check-blocks %d must be at most L/4-%d (%d) for %d-block rounds, or the reveal phase could be missed", phaseCheckBlocks, revealLastChanceBlocks+revealStepBlocks, limit, l))
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrRoundCounts, errors.Join(errs...))
}

// ValidateFixedCounts checks the bounds of the two configured counts that
// do not depend on the round length: cancelAt must be above
// minCancelMarginBlocks, and phaseCheckBlocks at least 1. A node checks
// them at start whether its round length is stated or learned (auto);
// ValidateRoundCounts checks them too.
func ValidateFixedCounts(phaseCheckBlocks, cancelAt uint64) error {
	errs := fixedCountErrors(phaseCheckBlocks, cancelAt)
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrRoundCounts, errors.Join(errs...))
}

func fixedCountErrors(phaseCheckBlocks, cancelAt uint64) []error {
	var errs []error
	if cancelAt <= minCancelMarginBlocks {
		errs = append(errs, fmt.Errorf("storage-incentives.reveal-guard.cancel-at-remaining-blocks %d must be above %d (minCancelMarginBlocks)", cancelAt, minCancelMarginBlocks))
	}
	if phaseCheckBlocks == 0 {
		errs = append(errs, errors.New("storage-incentives.phase-check-blocks must be at least 1"))
	}
	return errs
}

// phaseCheckBound is the largest phase-check interval in blocks that still
// notices the reveal phase with room for one reveal step and the
// last-chance send (spec section 5.5). It applies only when L/4 > 10;
// otherwise the interval is one block whatever the setting.
func phaseCheckBound(l uint64) (uint64, bool) {
	quarter := l / 4
	if quarter <= 10 {
		return 0, false
	}
	margin := uint64(revealLastChanceBlocks + revealStepBlocks)
	if quarter <= margin {
		return 0, true
	}
	return quarter - margin, true
}
