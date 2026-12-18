// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	chaincfg "github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	contractmock "github.com/ethersphere/bee/v2/pkg/postage/postagecontract/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// The part 3 tests of docs/experiments/reveal-owed/spec.md (#851): the
// real redistribution binding and the real transaction service over the
// lottery chain, with gas limit 0, so every first send estimates.

// estimateRevertError is a JSON-RPC revert answer to eth_estimateGas.
type estimateRevertError struct{ data string }

func (estimateRevertError) Error() string    { return "execution reverted" }
func (estimateRevertError) ErrorCode() int   { return 3 }
func (e estimateRevertError) ErrorData() any { return e.data }

// contractRevert is the estimate's answer for the contract error name. The
// error must have the same selector in every Redistribution ABI of the
// mainnet and Sepolia version lists, so a test that uses it holds for
// every version (#949).
func contractRevert(t *testing.T, name string) error {
	t.Helper()
	e, ok := lotteryABI.Errors[name]
	if !ok {
		t.Fatalf("no error %s in the ABI", name)
	}
	for _, list := range [][]chaincfg.ContractVersion{chaincfg.Mainnet.RedistributionVersions, chaincfg.Testnet.RedistributionVersions} {
		for i, v := range list {
			other, ok := abiutil.MustParseABI(v.ABI).Errors[name]
			if !ok || other.ID != e.ID {
				t.Fatalf("error %s differs in version %d of a list", name, i)
			}
		}
	}
	data := fmt.Sprintf("0x%x", e.ID[:4])
	if len(e.Inputs) > 0 {
		data += strings.Repeat("00", 32*len(e.Inputs))
	}
	return estimateRevertError{data}
}

// pausedRevert is the whenNotPaused answer, a revert string.
func pausedRevert(t *testing.T) error {
	t.Helper()
	str, err := abi.NewType("string", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := abi.Arguments{{Type: str}}.Pack("Pausable: paused")
	if err != nil {
		t.Fatal(err)
	}
	return estimateRevertError{fmt.Sprintf("0x08c379a0%x", packed)}
}

// isMethod reports whether msg calls the contract method.
func isMethod(msg ethereum.CallMsg, method string) bool {
	return len(msg.Data) >= 4 && bytes.Equal(msg.Data[:4], lotteryABI.Methods[method].ID)
}

// estimating builds the harness with gas limit 0; the estimate answers
// answer(method, n) for the n-th estimate (from 1) of each method.
func estimating(t *testing.T, block uint64, answer func(method string, n int) error) (*lotteryHarness, *lockedBuffer) {
	t.Helper()
	h := newLotteryHarnessGas(t, block, 0)
	counts := map[string]int{}
	h.chain.estimate = func(msg ethereum.CallMsg) (uint64, error) {
		for _, m := range []string{commit.String(), "reveal", "claim"} {
			if isMethod(msg, m) {
				counts[m]++
				if err := answer(m, counts[m]); err != nil {
					return 0, err
				}
			}
		}
		return 100_000, nil
	}
	logs := &lockedBuffer{}
	logger := log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
	h.agent.logger = logger
	h.agent.revealer.logger = logger
	h.state.SetSampleData(0, SampleData{Anchor1: make([]byte, 32), ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
	return h, logs
}

// lines counts the log lines that contain every one of parts.
func lines(logs *lockedBuffer, parts ...string) int {
	n := 0
	for _, l := range strings.Split(logs.String(), "\n") {
		all := true
		for _, p := range parts {
			if !strings.Contains(l, p) {
				all = false
				break
			}
		}
		if all && l != "" {
			n++
		}
	}
	return n
}

const (
	levelError = `"level"="error"`
	levelInfo  = `"level"="info"`
	levelDebug = `"level"="debug"`
)

// Test 16: a commit whose estimate answers NotStaked(), NotCommitPhase()
// or PhaseLastBlock(): no commit sent, one estimate, one error line naming
// the error, the key removed, ErrCommit counted, the round not played.
func TestCommitRoundLongRevert(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"NotStaked", "NotCommitPhase", "PhaseLastBlock"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				revert := contractRevert(t, name)
				h, logs := estimating(t, ptCommitStart, func(string, int) error { return revert })

				if err := h.agent.handleCommit(roundCtx(t), 1); err != nil {
					t.Fatalf("handleCommit: %v", err)
				}
				if n := len(h.chain.signedTxs()); n != 0 {
					t.Fatalf("%d transactions signed, want none", n)
				}
				if h.chain.estimateCalls != 1 {
					t.Fatalf("%d estimates, want 1", h.chain.estimateCalls)
				}
				if n := lines(logs, levelError, name+"()"); n != 1 {
					t.Fatalf("%d error lines naming %s(), want 1\n%s", n, name, logs)
				}
				if n := lines(logs, levelError, "commit not sent: the contract answers "+name+"() for the whole round"); n != 1 {
					t.Fatalf("round-long line logged %d times\n%s", n, logs)
				}
				noOutcomeLine(t, logs) // #847 test 11
				if _, ok := h.state.CommitKey(1); ok {
					t.Fatal("commit key kept")
				}
				if got := gaugeValue(t, h.agent.metrics.ErrCommit); got != 1 {
					t.Fatalf("commit_phase_errors %v, want 1", got)
				}
				if st, _ := h.state.Status(); st.LastPlayedRound == 1 {
					t.Fatal("round recorded as played")
				}
			})
		})
	}
}

// Test 17, the freeze case: a commit whose estimate answers
// AlreadyCommitted(): no commit sent, the key kept, CommitConfirmed
// stored, ErrCommit 0, the round played; in the reveal phase the node
// reveals with that key although its listed commit is not mined and its
// nonce reads unused at the last commit block, so only the confirmation
// makes the reveal owed.
func TestCommitAlreadyCommittedKeepsKey(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		already := contractRevert(t, "AlreadyCommitted")
		h, logs := estimating(t, ptCommitStart, func(method string, _ int) error {
			if method == commit.String() {
				return already
			}
			return nil
		})
		// the first signed transaction is the unmined commit listed
		// below; the reveal after it is mined
		h.chain.mineOnSign = func(n int) bool { return n > 1 }

		if err := h.agent.handleCommit(roundCtx(t), 1); err != nil {
			t.Fatalf("handleCommit: %v", err)
		}
		key, ok := h.state.CommitKey(1)
		if !ok || len(h.chain.signedTxs()) != 0 {
			t.Fatalf("key kept %v, signed %d; want the key kept and nothing signed", ok, len(h.chain.signedTxs()))
		}
		if !h.state.CommitConfirmed(1) {
			t.Fatal("CommitConfirmed not stored")
		}
		noOutcomeLine(t, logs) // #847 test 11
		if got := gaugeValue(t, h.agent.metrics.ErrCommit); got != 0 {
			t.Fatalf("commit_phase_errors %v, want 0", got)
		}
		if st, _ := h.state.Status(); st.LastPlayedRound != 1 {
			t.Fatalf("last played round %d, want 1", st.LastPlayedRound)
		}

		// A listed commit that no block includes, whose nonce stays
		// unused at the last commit block (the fake chain answers 0): on
		// its own, not owed.
		to := common.HexToAddress("0x1234")
		listed, err := h.agent.revealer.txService.Send(context.Background(), &transaction.TxRequest{To: &to, Value: big.NewInt(0), GasLimit: 21_000}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.state.SetCommitTx(1, listed); err != nil {
			t.Fatal(err)
		}

		time.Sleep(time.Duration(ptRevealStart+commitSettleBlocks-h.chain.chain.block()) * testBlockTime)
		if !h.agent.revealer.revealUntil(roundCtx(t), 1) {
			t.Fatal("not revealed")
		}
		signed := h.chain.signedTxs()
		if len(signed) != 2 || !bytes.Contains(signed[1].tx.Data(), key) {
			t.Fatalf("signed %d, want the listed commit and one reveal with the stored key", len(signed))
		}
	})
}

// claimingContract wins and returns an anchor, so that handleClaim sends
// the claim through the real binding.
type claimingContract struct {
	redistribution.Contract
	anchor []byte
}

func (claimingContract) IsWinner(context.Context) (bool, error) { return true, nil }

func (c claimingContract) ReserveSalt(context.Context) ([]byte, error) { return c.anchor, nil }

// claimHarness prepares handleClaim on h: the round revealed, a sample
// with proofs, a winning contract and a batch expirer.
func claimHarness(t *testing.T, h *lotteryHarness) {
	t.Helper()
	anchor := testutil.RandBytes(t, 1)
	sample := storer.RandSample(t, anchor)
	h.state.SetSampleData(0, SampleData{Anchor1: anchor, ReserveSampleItems: sample.Items, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
	h.state.SetHasRevealed(1)
	h.agent.contracts = redistribution.Single(claimingContract{Contract: h.agent.contracts.ForRound(1), anchor: anchor})
	h.agent.batchExpirer = contractmock.New(contractmock.WithExpiresBatchesFunc(func(context.Context) error { return nil }))
}

// Test 18: a claim whose estimate answers AlreadyClaimed(): no claim sent,
// the loop ends, one info line, ErrClaim 0, no "claimed win". (The spec's
// second half, a listed claim found mined, cannot happen: only the first
// send estimates, before anything is listed.)
func TestClaimAlreadyClaimed(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		already := contractRevert(t, "AlreadyClaimed")
		h, logs := estimating(t, ptClaimStart, func(string, int) error { return already })
		claimHarness(t, h)

		if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		if n := len(h.chain.signedTxs()); n != 0 || h.chain.estimateCalls != 1 {
			t.Fatalf("signed %d, estimates %d; want none and one", n, h.chain.estimateCalls)
		}
		if n := lines(logs, levelInfo, "round already claimed; the reward goes to the winner whoever sent the claim"); n != 1 {
			t.Fatalf("claimed line logged %d times\n%s", n, logs)
		}
		noOutcomeLine(t, logs) // #847 test 11
		if n := lines(logs, "claimed win"); n != 0 {
			t.Fatal("claimed win logged")
		}
		if n := lines(logs, levelError); n != 0 {
			t.Fatalf("%d error lines, want none\n%s", n, logs)
		}
		if got := gaugeValue(t, h.agent.metrics.ErrClaim); got != 0 {
			t.Fatalf("claim_phase_errors %v, want 0", got)
		}
	})
}

// Test 19: a claim whose estimate answers BatchDoesNotExist(id): no claim
// sent, the loop ends, one error line naming it.
func TestClaimRoundLongRevert(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		revert := contractRevert(t, "BatchDoesNotExist")
		h, logs := estimating(t, ptClaimStart, func(string, int) error { return revert })
		claimHarness(t, h)

		if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		if n := len(h.chain.signedTxs()); n != 0 || h.chain.estimateCalls != 1 {
			t.Fatalf("signed %d, estimates %d; want none and one", n, h.chain.estimateCalls)
		}
		if n := lines(logs, levelError, "BatchDoesNotExist(bytes32)"); n != 1 {
			t.Fatalf("%d error lines naming BatchDoesNotExist, want 1\n%s", n, logs)
		}
		if got := gaugeValue(t, h.agent.metrics.ErrClaim); got != 1 {
			t.Fatalf("claim_phase_errors %v, want 1", got)
		}
	})
}

// Test 20: a commit whose estimate answers CommitRoundNotStarted() for two
// blocks, then passes: one commit sent within the phase, the first failure
// at error level, the second at debug; the same for a claim with
// NotClaimPhase() and for a commit with the "Pausable: paused" string.
func TestEstimateRevertAskedAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		method string
		start  uint64
		end    uint64
		revert func(t *testing.T) error
	}{
		{"commit, CommitRoundNotStarted", commit.String(), ptCommitStart, ptRevealStart, func(t *testing.T) error { t.Helper(); return contractRevert(t, "CommitRoundNotStarted") }},
		{"claim, NotClaimPhase", "claim", ptClaimStart, ptRoundEnd, func(t *testing.T) error { t.Helper(); return contractRevert(t, "NotClaimPhase") }},
		{"commit, Pausable: paused", commit.String(), ptCommitStart, ptRevealStart, pausedRevert},
		// only a claim ends on PriceAlreadyAdjusted(); a commit answered
		// with its selector is asked again (#1001)
		{"commit, PriceAlreadyAdjusted", commit.String(), ptCommitStart, ptRevealStart, func(*testing.T) error { return errPriceAlreadyAdjusted }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				revert := tc.revert(t)
				h, logs := estimating(t, tc.start, func(_ string, n int) error {
					if n <= 2 {
						return revert
					}
					return nil
				})
				h.chain.mineOnSign = func(int) bool { return true }

				var err error
				if tc.method == commit.String() {
					err = h.agent.handleCommit(roundCtx(t), 1)
				} else {
					_, err = h.agent.claim(roundCtx(t), h.agent.contracts.ForRound(1), 1, redistribution.ChunkInclusionProofs{})
				}
				if err != nil {
					t.Fatalf("%s: %v", tc.method, err)
				}
				signed := h.chain.signedTxs()
				if len(signed) != 1 || signed[0].block != tc.start+2 || signed[0].block >= tc.end {
					t.Fatalf("signed %v, want one transaction at block %d", signed, tc.start+2)
				}
				msg := tc.method + " not sent: the gas estimate reverts; asking again at the next block"
				if e, d := lines(logs, levelError, msg), lines(logs, levelDebug, msg); e != 1 || d != 1 {
					t.Fatalf("error lines %d, debug lines %d; want one of each\n%s", e, d, logs)
				}
			})
		})
	}
}

// Test 21: the reveal's estimate reverts at the first step and passes at
// the next: no reveal at the first step, one at the second, part 1 asked
// again in between, no last-chance send.
func TestRevealEstimateRevertRetried(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		noMatch := contractRevert(t, "NoMatchingCommit")
		h, _ := estimating(t, ptRevealStart, func(_ string, n int) error {
			if n == 1 {
				return noMatch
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
			t.Fatal("not revealed")
		}
		signed := h.chain.signedTxs()
		if len(signed) != 1 || signed[0].block != ptRevealStart+1 {
			t.Fatalf("signed %v, want one reveal at block %d", signed, ptRevealStart+1)
		}
		h.chain.mu.Lock()
		lookups := h.chain.receiptCalls[commit]
		h.chain.mu.Unlock()
		if lookups < 2 {
			t.Fatalf("the commit was looked up %d times, want it asked again before the second attempt", lookups)
		}
		if got := gaugeValue(t, h.agent.revealer.metrics.RevealLastChanceSends); got != 0 {
			t.Fatalf("reveal_last_chance_sends %v, want 0", got)
		}
	})
}

// Test 21b: the first reveal attempt of the round comes inside the
// last-chance window; its estimate reverts. Nothing is sent at that step,
// because the mark was not set before it; the last-chance reveal follows
// at the next step.
func TestRevealLastChanceNeedsTheMark(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		noMatch := contractRevert(t, "NoMatchingCommit")
		first := uint64(ptClaimStart - revealLastChanceBlocks)
		h, _ := estimating(t, first, func(string, int) error { return noMatch })
		h.chain.mineOnSign = func(int) bool { return true }
		if err := h.state.SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}

		h.agent.revealer.revealUntil(roundCtx(t), 1)
		signed := h.chain.signedTxs()
		if len(signed) != 1 || signed[0].block != first+1 || signed[0].tx.Gas() != 800_000 {
			t.Fatalf("signed %v, want one last-chance reveal at block %d with 800000 gas", signed, first+1)
		}
	})
}

// Test 22: the reveal's estimate answers AlreadyRevealed(): no reveal
// sent, the round marked revealed, no last-chance send.
func TestRevealAlreadyRevealed(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		already := contractRevert(t, "AlreadyRevealed")
		h, logs := estimating(t, ptRevealStart, func(string, int) error { return already })
		if err := h.state.SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}

		if !h.agent.revealer.revealUntil(roundCtx(t), 1) {
			t.Fatal("round not marked revealed")
		}
		if n := len(h.chain.signedTxs()); n != 0 {
			t.Fatalf("%d signed, want none", n)
		}
		if n := lines(logs, levelInfo, "AlreadyRevealed"); n != 1 {
			t.Fatalf("revealed line logged %d times\n%s", n, logs)
		}
		if got := gaugeValue(t, h.agent.revealer.metrics.RevealLastChanceSends); got != 0 {
			t.Fatalf("reveal_last_chance_sends %v, want 0", got)
		}
	})
}

// Test 23: the reveal's estimate answers NoMatchingCommit() at every step:
// no reveal until the step at claim start - revealLastChanceBlocks, then
// exactly one reveal with 800,000 gas, listed; no second last-chance send
// when that reveal reverts; the revert is logged at error level once.
func TestRevealLastChance(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		noMatch := contractRevert(t, "NoMatchingCommit")
		h, logs := estimating(t, ptRevealStart, func(string, int) error { return noMatch })
		h.chain.mineOnSign = func(int) bool { return true }
		h.chain.revertOnSign = func(int) bool { return true }
		if err := h.state.SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}

		if h.agent.revealer.revealUntil(roundCtx(t), 1) {
			t.Fatal("revealed, want the last-chance reveal reverted")
		}
		signed := h.chain.signedTxs()
		if len(signed) != 1 {
			t.Fatalf("%d signed, want exactly one last-chance reveal", len(signed))
		}
		if b := signed[0].block; b != ptClaimStart-revealLastChanceBlocks {
			t.Fatalf("last-chance reveal at block %d, want %d", b, ptClaimStart-revealLastChanceBlocks)
		}
		if g := signed[0].tx.Gas(); g != 800_000 {
			t.Fatalf("gas %d, want 800000", g)
		}
		if txs, _ := h.state.RevealTxs(1); len(txs) != 1 || txs[0] != signed[0].tx.Hash() {
			t.Fatalf("listed %v, want the last-chance reveal", txs)
		}
		if got := gaugeValue(t, h.agent.revealer.metrics.RevealLastChanceSends); got != 1 {
			t.Fatalf("reveal_last_chance_sends %v, want 1", got)
		}
		msg := "reveal not sent: the gas estimate reverts; asking again at the next block"
		if e := lines(logs, levelError, msg); e != 1 {
			t.Fatalf("revert logged %d times at error level, want 1\n%s", e, logs)
		}
	})
}

// Test 24: the reveal's estimate fails with a transport error at every
// step: the reveal is sent at the first step with 800,000 gas, as today,
// and the last-chance mark is never set.
func TestRevealTransportErrorSendsAtOnce(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, _ := estimating(t, ptRevealStart, func(string, int) error { return errors.New("connection reset") })
		h.chain.mineOnSign = func(int) bool { return true }
		if err := h.state.SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}

		if !h.agent.revealer.revealUntil(roundCtx(t), 1) {
			t.Fatal("not revealed")
		}
		signed := h.chain.signedTxs()
		if len(signed) != 1 || signed[0].block != ptRevealStart || signed[0].tx.Gas() != 800_000 {
			t.Fatalf("signed %v, want one reveal at block %d with 800000 gas", signed, ptRevealStart)
		}
		h.agent.revealer.stepMu.Lock()
		marked := len(h.agent.revealer.estimateReverted)
		h.agent.revealer.stepMu.Unlock()
		if marked != 0 {
			t.Fatal("the last-chance mark was set for a transport error")
		}
	})
}
