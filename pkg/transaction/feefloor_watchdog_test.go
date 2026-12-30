// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendsimulation"
)

// The watchdog tests of docs/experiments/fee-floor-all-transactions/spec.md
// (#936), on the simulated chain of sendeverywhere_test.go.

// floorOf is multiple x baseFee + tip.
func floorOf(multiple int64, baseFee, tip *big.Int) *big.Int {
	v := new(big.Int).Mul(baseFee, big.NewInt(multiple))
	return v.Add(v, tip)
}

// alreadyKnownSends counts the sends of txHash an endpoint answered with
// "already known", which the watchdog reads as accepted.
func (h *harness) alreadyKnownSends(txHash common.Hash) int {
	n := 0
	for _, s := range h.chain.Sends() {
		if s.Tx.Hash() == txHash && s.Err != nil && s.Err.Error() == "already known" {
			n++
		}
	}
	return n
}

// Test 6: an overdue transaction whose fee cap is below the current base
// fee, which the endpoint still holds and so answers as accepted, is
// replaced at the floor of the new base fee.
func TestWatchdogReplacesAcceptedBelowBaseFee(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1})
	replacements := transaction.WatchdogMetrics(h.svc).Replacements

	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	baseFee := new(big.Int).Add(h.stored(original).GasFeeCap, big.NewInt(1))
	h.chain.SetBaseFee(baseFee)
	h.clock.advanceBlocks(transaction.OverdueBlocks + 1)
	h.check()

	if h.alreadyKnownSends(original) == 0 {
		t.Fatal("the endpoint did not answer the resend as already known; the test does not exercise the accepted case")
	}
	replacement := h.replacementOf(original)
	if replacement == (common.Hash{}) {
		t.Fatal("a transaction priced out by the base fee was not replaced because an endpoint accepted it")
	}
	repl := h.stored(replacement)
	if want := floorOf(transaction.DefaultBaseFeeMultiple, baseFee, repl.GasTipCap); repl.GasFeeCap.Cmp(want) < 0 {
		t.Fatalf("replacement fee cap %s, want at least %s", repl.GasFeeCap, want)
	}
	if got := metricValue(t, replacements.WithLabelValues("below_base_fee")); got != 1 {
		t.Fatalf("replacements{below_base_fee} = %v, want 1", got)
	}
}

// Test 7: a base fee of 60 times the original's fee cap leads to a
// replacement at the floor, not to "blocked" at four times the original's
// cap.
func TestWatchdogFollowsALargeBaseFeeRise(t *testing.T) {
	t.Parallel()

	h, _ := newRefusing(t, errors.New("connection refused"))
	blocked := transaction.WatchdogMetrics(h.svc).BlockedNonces

	original, _ := h.send(context.Background(), "withdraw", 1)
	baseFee := new(big.Int).Mul(h.stored(original).GasFeeCap, big.NewInt(60))
	h.chain.SetBaseFee(baseFee)
	h.clock.advanceBlocks(transaction.OverdueBlocks + 1)
	h.check()

	replacement := h.replacementOf(original)
	if replacement == (common.Hash{}) {
		state, _ := h.svc.PendingState(original)
		t.Fatalf("no replacement at a base fee of 60 times the fee cap; state %+v", state)
	}
	repl := h.stored(replacement)
	if want := floorOf(transaction.DefaultBaseFeeMultiple, baseFee, repl.GasTipCap); repl.GasFeeCap.Cmp(want) < 0 {
		t.Fatalf("replacement fee cap %s, want at least %s", repl.GasFeeCap, want)
	}
	if got := metricValue(t, blocked); got != 0 {
		t.Fatalf("blocked nonces %v, want 0", got)
	}
}

// overdueCheck ages every entry past overdueBlocks and runs one check.
func (h *harness) overdueCheck() {
	h.t.Helper()
	h.clock.advanceBlocks(transaction.OverdueBlocks + 1)
	h.check()
}

// Test 8: a run of underpriced refusals at a base fee that does not rise
// still stops at maxFeeRaise times the original's fee cap: the entry is
// blocked with "fee raise limit reached".
func TestWatchdogFeeTooLowStillStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	h, _ := newRefusing(t, backendsimulation.RPCError{Msg: "transaction underpriced"})
	original, _ := h.send(context.Background(), "withdraw", 1)
	limit := new(big.Int).Mul(h.stored(original).GasFeeCap, big.NewInt(transaction.MaxFeeRaise))

	newest := original
	for range 40 {
		h.overdueCheck()
		if r := h.replacementOf(newest); r != (common.Hash{}) {
			if h.stored(r).GasFeeCap.Cmp(limit) > 0 {
				t.Fatalf("replacement fee cap %s above the limit %s", h.stored(r).GasFeeCap, limit)
			}
			newest = r
			continue
		}
		break
	}
	if newest == original {
		t.Fatal("no replacement after an underpriced refusal")
	}
	state, err := h.svc.PendingState(newest)
	if err != nil {
		t.Fatal(err)
	}
	if state.State != transaction.StateBlocked || state.BlockedReason != transaction.BlockedReasonFeeRaiseLimit {
		t.Fatalf("state %+v, want blocked with %q", state, transaction.BlockedReasonFeeRaiseLimit)
	}
}

// Test 9: a SelfReplacing transaction below the base fee, which an
// endpoint answers as accepted, is sent again and never replaced.
func TestWatchdogNeverReplacesASelfReplacingTransaction(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1})
	replacements := transaction.WatchdogMetrics(h.svc).Replacements
	recipient := common.HexToAddress("0x1234")
	reveal, err := h.svc.Send(context.Background(), &transaction.TxRequest{
		To: &recipient, Value: big.NewInt(0), GasLimit: 21_000, Description: "reveal transaction",
		MinBaseFeeMultiple: 4, TipFromHistory: true, SelfReplacing: true,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.chain.SetBaseFee(new(big.Int).Mul(h.stored(reveal).GasFeeCap, big.NewInt(2)))
	for range 3 {
		h.overdueCheck()
	}
	if r := h.replacementOf(reveal); r != (common.Hash{}) {
		t.Fatalf("the watchdog replaced a SelfReplacing transaction with %s", r)
	}
	if n := h.alreadyKnownSends(reveal); n != 3 {
		t.Fatalf("%d resends answered as accepted, want 3", n)
	}
	if got := metricValue(t, replacements.WithLabelValues("below_base_fee")); got != 0 {
		t.Fatalf("replacements{below_base_fee} = %v, want 0", got)
	}
}

// Test 10: a watchdog replacement keeps the history tip, the multiple and
// the description of the transaction it replaces.
func TestWatchdogReplacementKeepsThePricing(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1})
	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	h.chain.SetBaseFee(new(big.Int).Add(h.stored(original).GasFeeCap, big.NewInt(1)))
	h.overdueCheck()
	replacement := h.replacementOf(original)
	if replacement == (common.Hash{}) {
		t.Fatal("no replacement")
	}
	repl := h.stored(replacement)
	if !repl.TipFromHistory || repl.MinBaseFeeMultiple != transaction.DefaultBaseFeeMultiple {
		t.Fatalf("replacement stores history tip %v and multiple %d, want true and %d", repl.TipFromHistory, repl.MinBaseFeeMultiple, transaction.DefaultBaseFeeMultiple)
	}
}

// Test 11: an entry stored without a multiple, here one sent with a fixed
// gas price, is replaced by the watchdog as before: the suggestion and the
// stored values plus 12 %, no floor.
func TestWatchdogReplacesAnEntryWithoutAMultipleAsBefore(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1, opts: []transaction.Option{transaction.WithFeeCapBounds(gwei(100).Uint64(), 0)}})
	recipient := common.HexToAddress("0x1234")
	original, err := h.svc.Send(context.Background(), &transaction.TxRequest{
		To: &recipient, Value: big.NewInt(1), GasLimit: 21_000, GasPrice: gwei(3), Description: "withdraw",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st := h.stored(original); st.MinBaseFeeMultiple != 0 || st.GasFeeCap.Cmp(gwei(3)) != 0 {
		t.Fatalf("fixed-price send stored multiple %d and fee cap %s, want 0 and 3 gwei", st.MinBaseFeeMultiple, st.GasFeeCap)
	}
	baseFee := new(big.Int).Add(gwei(3), big.NewInt(1))
	h.chain.SetBaseFee(baseFee)
	h.overdueCheck()
	replacement := h.replacementOf(original)
	if replacement == (common.Hash{}) {
		t.Fatal("no replacement")
	}
	// the suggestion: 2 x base fee + 1 gwei
	want := new(big.Int).Add(new(big.Int).Mul(baseFee, big.NewInt(2)), gwei(1))
	if got := h.stored(replacement).GasFeeCap; got.Cmp(want) != 0 {
		t.Fatalf("replacement fee cap %s, want the suggestion %s", got, want)
	}
}

// Test 12: the overdue log line carries the fee cap and the base fee.
func TestOverdueLogLineCarriesTheFees(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1})
	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	st := h.stored(original)
	h.chain.SetBaseFee(gwei(2))
	h.overdueCheck()
	for _, want := range []string{
		`"gas_fee_cap"="` + st.GasFeeCap.String() + `"`,
		`"gas_tip_cap"="` + st.GasTipCap.String() + `"`,
		`"base_fee"="` + gwei(2).String() + `"`,
	} {
		if h.logs.count(want) == 0 {
			t.Fatalf("no %s in the log:\n%s", want, h.logs.String())
		}
	}
}

// Test 13 (#864): a cancellation that protects a reveal, replaced by the
// watchdog, keeps its cancel reason, so the original's caller learns that
// it was cancelled for the reveal.
func TestWatchdogReplacementKeepsTheCancelReason(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{healthy: 1})
	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	cancellation, err := h.svc.CancelForReveal(context.Background(), original, 7)
	if err != nil {
		t.Fatal(err)
	}
	h.chain.SetBaseFee(new(big.Int).Add(h.stored(cancellation).GasFeeCap, big.NewInt(1)))
	h.overdueCheck()
	replacement := h.replacementOf(cancellation)
	if replacement == (common.Hash{}) {
		t.Fatal("the watchdog did not replace the priced-out cancellation")
	}
	if r := h.stored(replacement).CancelReason; r != transaction.CancelReasonReveal {
		t.Fatalf("replacement cancel reason %q, want %q", r, transaction.CancelReasonReveal)
	}
	if _, err := h.waitReceipt(original); !errors.Is(err, transaction.ErrCancelledForReveal) {
		t.Fatalf("the original's caller got %v, want ErrCancelledForReveal", err)
	}
}

const waitingLine = "pending transaction priced out above transaction-max-fee-cap; waiting for the base fee to fall below its fee cap"

const fellLine = "the base fee fell below the fee cap of a pending transaction that waited above transaction-max-fee-cap"

// withMaxFeeCap is a harness with one healthy endpoint, which holds what it
// is sent and so answers a resend as accepted, and the given
// transaction-max-fee-cap.
func withMaxFeeCap(t *testing.T, maxFeeCap *big.Int) *harness {
	t.Helper()
	return newHarness(t, harnessConfig{healthy: 1, opts: []transaction.Option{transaction.WithFeeCapBounds(0, maxFeeCap.Uint64())}})
}

// notBlocked fails the test when txHash is marked blocked or a blocked
// nonce is counted.
func (h *harness) notBlocked(txHash common.Hash) {
	h.t.Helper()
	state, err := h.svc.PendingState(txHash)
	if err != nil {
		h.t.Fatal(err)
	}
	if state.State == transaction.StateBlocked {
		h.t.Fatalf("state %+v, want not blocked", state)
	}
	if got := metricValue(h.t, transaction.WatchdogMetrics(h.svc).BlockedNonces); got != 0 {
		h.t.Fatalf("blocked nonces %v, want 0", got)
	}
}

// Test 16: with transaction-max-fee-cap set and the base fee above it, a
// transaction priced out by the base fee is replaced once with a fee cap of
// exactly the maximum, then waits: never blocked, sent again at every
// check, one waiting line for the whole episode.
func TestMaxFeeCapReplacesUpToTheMaximumAndWaits(t *testing.T) {
	t.Parallel()

	maxFeeCap := gwei(10)
	h := withMaxFeeCap(t, maxFeeCap)
	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	h.chain.SetBaseFee(gwei(20))
	h.overdueCheck()
	first := h.replacementOf(original)
	if first == (common.Hash{}) {
		t.Fatal("no replacement up to the maximum")
	}
	if got := h.stored(first).GasFeeCap; got.Cmp(maxFeeCap) != 0 {
		t.Fatalf("replacement fee cap %s, want the maximum %s", got, maxFeeCap)
	}
	for range 4 {
		h.overdueCheck()
	}
	if r := h.replacementOf(first); r != (common.Hash{}) {
		t.Fatalf("a second replacement %s, above the maximum", r)
	}
	h.notBlocked(first)
	if n := h.alreadyKnownSends(first); n < 4 {
		t.Fatalf("the waiting replacement was sent again %d times in 4 checks, want 4", n)
	}
	if n := h.logs.count(waitingLine); n != 1 {
		t.Fatalf("%d waiting lines, want 1 per episode", n)
	}
}

// Test 17: with the stored fee cap already within 12 % of the maximum, no
// replacement is signed; the entry waits as in test 16.
func TestMaxFeeCapWaitsWithoutAReplacement(t *testing.T) {
	t.Parallel()

	h := withMaxFeeCap(t, big.NewInt(5_500_000_000))
	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.stored(original).GasFeeCap; got.Cmp(gwei(5)) != 0 {
		t.Fatalf("send fee cap %s, want 5 gwei", got)
	}
	h.chain.SetBaseFee(gwei(20))
	for range 3 {
		h.overdueCheck()
	}
	if r := h.replacementOf(original); r != (common.Hash{}) {
		t.Fatalf("replacement %s signed, though the maximum allows no valid one", r)
	}
	h.notBlocked(original)
	if n := h.alreadyKnownSends(original); n != 3 {
		t.Fatalf("sent again %d times in 3 checks, want 3", n)
	}
	if n := h.logs.count(waitingLine); n != 1 {
		t.Fatalf("%d waiting lines, want 1", n)
	}
}

// Test 18: when the base fee falls below the waiting transaction's fee cap,
// the episode ends with one line and the transaction is mined at its cap; a
// later rise above the maximum starts a new episode.
func TestMaxFeeCapEpisodeEndsWhenTheBaseFeeFalls(t *testing.T) {
	t.Parallel()

	maxFeeCap := gwei(10)
	h := withMaxFeeCap(t, maxFeeCap)
	original, err := h.send(context.Background(), "withdraw", 1)
	if err != nil {
		t.Fatal(err)
	}
	h.chain.SetBaseFee(gwei(20))
	h.overdueCheck()
	first := h.replacementOf(original)
	if first == (common.Hash{}) {
		t.Fatal("no replacement up to the maximum")
	}

	h.chain.SetBaseFee(gwei(2))
	h.overdueCheck()
	if n := h.logs.count(fellLine); n != 1 {
		t.Fatalf("%d lines for the base fee falling, want 1", n)
	}
	r, err := h.waitReceipt(original)
	if err != nil {
		t.Fatal(err)
	}
	if r.TxHash != first {
		t.Fatalf("mined %s, want the replacement at the maximum %s", r.TxHash, first)
	}

	second, err := h.send(context.Background(), "withdraw", 2)
	if err != nil {
		t.Fatal(err)
	}
	h.chain.SetBaseFee(gwei(20))
	h.overdueCheck()
	h.notBlocked(second)
	if n := h.logs.count(waitingLine); n != 2 {
		t.Fatalf("%d waiting lines after a second episode, want 2", n)
	}
}

// Test 19: with transaction-max-fee-cap set, a run of underpriced refusals
// at a base fee that does not rise stops at the maximum, and the entry is
// blocked as without one.
func TestMaxFeeCapFeeTooLowIsBlockedAtTheMaximum(t *testing.T) {
	t.Parallel()

	maxFeeCap := gwei(8)
	h, _ := newRefusing(t, backendsimulation.RPCError{Msg: "transaction underpriced"}, transaction.WithFeeCapBounds(0, maxFeeCap.Uint64()))
	original, _ := h.send(context.Background(), "withdraw", 1)

	newest := original
	for range 40 {
		h.overdueCheck()
		r := h.replacementOf(newest)
		if r == (common.Hash{}) {
			break
		}
		if h.stored(r).GasFeeCap.Cmp(maxFeeCap) > 0 {
			t.Fatalf("replacement fee cap %s above the maximum %s", h.stored(r).GasFeeCap, maxFeeCap)
		}
		newest = r
	}
	if newest == original {
		t.Fatal("no replacement after an underpriced refusal")
	}
	state, err := h.svc.PendingState(newest)
	if err != nil {
		t.Fatal(err)
	}
	if state.State != transaction.StateBlocked || state.BlockedReason != transaction.BlockedReasonFeeRaiseLimit {
		t.Fatalf("state %+v, want blocked with %q", state, transaction.BlockedReasonFeeRaiseLimit)
	}
	if n := h.logs.count(waitingLine); n != 0 {
		t.Fatalf("%d waiting lines for an underpriced refusal, want 0", n)
	}
}

// Test 20: transaction-max-fee-cap does not limit a SelfReplacing
// transaction, at its send or in ReplaceTransaction.
func TestMaxFeeCapDoesNotLimitALotteryTransaction(t *testing.T) {
	t.Parallel()

	maxFeeCap := gwei(2)
	h := withMaxFeeCap(t, maxFeeCap)
	recipient := common.HexToAddress("0x1234")
	reveal, err := h.svc.Send(context.Background(), &transaction.TxRequest{
		To: &recipient, Value: big.NewInt(0), GasLimit: 21_000, Description: "reveal transaction",
		MinBaseFeeMultiple: 4, TipFromHistory: true, SelfReplacing: true,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.stored(reveal).GasFeeCap; got.Cmp(gwei(5)) != 0 {
		t.Fatalf("lottery send fee cap %s, want 5 gwei, not limited to the maximum", got)
	}
	h.chain.SetBaseFee(gwei(20))
	replacement, err := h.svc.ReplaceTransaction(context.Background(), reveal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := h.stored(replacement).GasFeeCap, floorOf(4, gwei(20), h.stored(replacement).GasTipCap); got.Cmp(want) < 0 {
		t.Fatalf("lottery replacement fee cap %s, want at least %s, not limited to the maximum", got, want)
	}
}
