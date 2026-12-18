// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

// errPriceAlreadyAdjusted is the shared PriceOracle's answer once a claim on
// any contract sharing it adjusted the round's price (#1001).
var errPriceAlreadyAdjusted = estimateRevertError{"0x08a5cb4c"}

// TestPriceAlreadyAdjustedEndsClaim: a claim whose estimate answers
// PriceAlreadyAdjusted() at two heads sends nothing, asks twice, logs one
// info line and counts it under "current"; nothing at error level (spec
// section 7). Mutations caught: the class RevertRetry, which asks again at
// every block until the claim phase ends; ending on the first answer.
func TestPriceAlreadyAdjustedEndsClaim(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := estimating(t, ptClaimStart, func(string, int) error { return errPriceAlreadyAdjusted })
		claimHarness(t, h)

		if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		if n := len(h.chain.signedTxs()); n != 0 || h.chain.estimateCalls != 2 {
			t.Fatalf("signed %d, estimates %d; want none and two", n, h.chain.estimateCalls)
		}
		if n := lines(logs, levelInfo, priceAdjustedLine); n != 1 {
			t.Fatalf("price-adjusted line logged %d times\n%s", n, logs)
		}
		if n := lines(logs, levelError); n != 0 {
			t.Fatalf("%d error lines, want none\n%s", n, logs)
		}
		if got := gaugeValue(t, h.agent.metrics.ClaimPriceAdjusted.WithLabelValues(claimContractCurrent)); got != 1 {
			t.Fatalf("claim_price_adjusted_total{current} %v, want 1", got)
		}
		if got := gaugeValue(t, h.agent.metrics.ErrClaim); got != 0 {
			t.Fatalf("claim_phase_errors %v, want 0", got)
		}
	})
}

// TestPriceAlreadyAdjustedOnceThenClaims: a single PriceAlreadyAdjusted()
// answer, as after a short reorganisation, followed by a passing estimate
// sends the claim (spec section 7). Mutation caught: ending on the first
// answer.
func TestPriceAlreadyAdjustedOnceThenClaims(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := estimating(t, ptClaimStart, func(_ string, n int) error {
			if n == 1 {
				return errPriceAlreadyAdjusted
			}
			return nil
		})
		claimHarness(t, h)

		if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		// the harness never mines, so the claim is also replaced; what
		// matters is that it was sent
		if n := len(h.chain.signedTxs()); n == 0 {
			t.Fatalf("no claim signed\n%s", logs)
		}
		if n := lines(logs, levelInfo, priceAdjustedLine); n != 0 {
			t.Fatalf("price-adjusted line logged %d times", n)
		}
	})
}

// TestRevealPriceAlreadyAdjustedRetried: a reveal whose estimate answers
// the selector 0x08a5cb4c is asked again, as any revert that is not the
// reveal's own: only the claim path ends on PriceAlreadyAdjusted() (spec
// section 7). Mutation caught: ending every phase on the class.
func TestRevealPriceAlreadyAdjustedRetried(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, _ := estimating(t, ptRevealStart, func(_ string, n int) error {
			if n <= 2 {
				return errPriceAlreadyAdjusted
			}
			return nil
		})
		h.chain.mineOnSign = func(int) bool { return true }
		if err := h.state.SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}
		commit := common.Hash{0xc0}
		h.chain.mu.Lock()
		h.chain.mined[commit] = true
		h.chain.mu.Unlock()
		if err := h.state.SetCommitTx(1, commit); err != nil {
			t.Fatal(err)
		}
		if !h.agent.revealer.revealUntil(roundCtx(t), 1) {
			t.Fatal("not revealed after the PriceAlreadyAdjusted() answers")
		}
		if n := len(h.chain.signedTxs()); n != 1 {
			t.Fatalf("signed %d reveals, want 1", n)
		}
	})
}

// pausableClaimer is a claiming contract that reports the oracle paused.
type pausableClaimer struct {
	claimingContract
	paused bool
}

func (c pausableClaimer) OraclePaused(context.Context) (bool, error) { return c.paused, nil }

// TestPriceAlreadyAdjustedWhileOraclePaused: while the oracle reports
// paused, PriceAlreadyAdjusted() does not end the claim; it is asked again
// (spec section 7). Mutation caught: ignoring the pause.
func TestPriceAlreadyAdjustedWhileOraclePaused(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := estimating(t, ptClaimStart, func(string, int) error { return errPriceAlreadyAdjusted })
		claimHarness(t, h)
		h.agent.contracts = redistribution.Single(pausableClaimer{claimingContract: h.agent.contracts.ForRound(1).(claimingContract), paused: true})

		if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		if n := lines(logs, levelInfo, priceAdjustedLine); n != 0 {
			t.Fatalf("claim ended on PriceAlreadyAdjusted() while the oracle is paused\n%s", logs)
		}
		if h.chain.estimateCalls <= 2 {
			t.Fatalf("%d estimates, want the claim asked again through the phase", h.chain.estimateCalls)
		}
	})
}

// failingPauseReader cannot read the oracle's pause.
type failingPauseReader struct{ claimingContract }

func (failingPauseReader) OraclePaused(context.Context) (bool, error) {
	return false, errors.New("isPaused(): connection refused")
}

// TestPriceAlreadyAdjustedPauseUnreadable: a failed read of the oracle's
// pause keeps the claim asking again (follow-up 6). Mutation caught:
// treating a failed read as not paused.
func TestPriceAlreadyAdjustedPauseUnreadable(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := estimating(t, ptClaimStart, func(string, int) error { return errPriceAlreadyAdjusted })
		claimHarness(t, h)
		h.agent.contracts = redistribution.Single(failingPauseReader{claimingContract: h.agent.contracts.ForRound(1).(claimingContract)})
		if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		if n := lines(logs, levelInfo, priceAdjustedLine); n != 0 {
			t.Fatalf("claim ended although the pause could not be read\n%s", logs)
		}
		if h.chain.estimateCalls <= 2 {
			t.Fatalf("%d estimates, want the claim asked again", h.chain.estimateCalls)
		}
	})
}
