// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"testing"
	"testing/synctest"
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
