// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// The tests of docs/experiments/not-mined-log/spec.md (#847). The commit
// phase of round 1 is blocks 36-47 (end 48), the claim phase 60-71 (end
// 72); see phasetx_test.go.

const (
	commitNotMinedMsg = "commit sent but not mined by the end of the commit phase"
	commitNotSentMsg  = "commit not sent in the commit phase"
	claimNotMinedMsg  = "claim sent but not mined by the end of the claim phase"
	claimNotSentMsg   = "claim not sent in the claim phase"
	levelWarning      = `"level"="warning"`

	// failoverSendErr is the failover backend's answer when every endpoint
	// refused a send.
	failoverSendErr = "failover: all 2 endpoints failed, last was #2 http://endpoint.test: connection refused"
)

// notMinedHarness is the lottery harness with its logs captured at full
// verbosity and the round's sample stored.
func notMinedHarness(t *testing.T, block uint64) (*lotteryHarness, *lockedBuffer) {
	t.Helper()
	h := newLotteryHarness(t, block)
	logs := &lockedBuffer{}
	logger := log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
	h.agent.logger = logger
	h.agent.revealer.logger = logger
	h.state.SetSampleData(0, SampleData{Anchor1: make([]byte, 32), ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
	return h, logs
}

func (h *lotteryHarness) sample(t *testing.T) SampleData {
	t.Helper()
	s, ok := h.state.SampleData(0)
	if !ok {
		t.Fatal("no sample")
	}
	return s
}

// sendCommit sends round 1's commit through sendInPhase, as Agent.commit
// does, and returns sendInPhase's own answer.
func (h *lotteryHarness) sendCommit(ctx context.Context) (common.Hash, error) {
	r := h.agent.revealer
	return r.sendInPhase(ctx, commit.String(), 1, r.revealStart(1),
		func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
			return h.agent.contracts.ForRound(1).Commit(ctx, make([]byte, swarm.HashSize), 1, hook)
		}, nil, nil)
}

// cancelAt cancels at the given number of block times after the chain's
// start.
func cancelAt(cancel context.CancelFunc, blocks float64) {
	go func() {
		time.Sleep(time.Duration(blocks * float64(testBlockTime)))
		cancel()
	}()
}

// cancelAtEnd is the chain that cancels the phase context on the first
// block number read at or after end: the cancel comes after the loop read
// the end block, before the outcome.
type cancelAtEnd struct {
	*fakeChain
	end    uint64
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelAtEnd) BlockNumber(ctx context.Context) (uint64, error) {
	b, err := c.fakeChain.BlockNumber(ctx)
	if err == nil && b >= c.end {
		c.once.Do(c.cancel)
	}
	return b, err
}

// lineWith returns the only log line that contains msg, failing unless
// there is exactly one.
func lineWith(t *testing.T, logs *lockedBuffer, msg string) string {
	t.Helper()
	var found []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, msg) {
			found = append(found, l)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d lines with %q, want 1\n%s", len(found), msg, logs)
	}
	return found[0]
}

// checkFields fails unless line has every field as want gives it.
func checkFields(t *testing.T, line string, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if !strings.Contains(line, `"`+k+`"=`+v) {
			t.Fatalf("field %s=%s missing in\n%s", k, v, line)
		}
	}
}

// checkNoEndpoint fails when any line names the endpoint.
func checkNoEndpoint(t *testing.T, logs *lockedBuffer) {
	t.Helper()
	if s := logs.String(); strings.Contains(s, "endpoint.test") || strings.Contains(s, "Post") {
		t.Fatalf("a line names the endpoint\n%s", s)
	}
}

// noOutcomeLine fails when a line of this spec's outcome was logged.
func noOutcomeLine(t *testing.T, logs *lockedBuffer) {
	t.Helper()
	for _, msg := range []string{"sent but not mined by the end of the", "not sent in the"} {
		if n := lines(logs, msg); n != 0 {
			t.Fatalf("%d lines with %q, want none\n%s", n, msg, logs)
		}
	}
}

// priceFields are the not-mined fields of a transaction priced by the
// harness with baseFeeIsBlock: the base fee of the phase's last block, the
// history tip of 2000000 without the margin, never replaced, read as
// pending.
func priceFields(sentAt, end uint64) map[string]string {
	return map[string]string{
		"nonce":                    "0",
		"base_fee":                 `"` + itoa(end-1) + `"`,
		"included_tip_p10":         `"2000000"`,
		"sent_at_phase_block":      itoa(sentAt % ptBlocksPerRound),
		"last_sent_at_phase_block": itoa(sentAt % ptBlocksPerRound),
		"replacements":             "0",
		"status":                   `"pending"`,
	}
}

func itoa(v uint64) string { return strconv.FormatUint(v, 10) }

// baseFeeIsBlock makes each block's base fee its number, so the logged
// base fee names the block it was read at.
func baseFeeIsBlock(h *lotteryHarness) {
	h.chain.chain.mu.Lock()
	defer h.chain.chain.mu.Unlock()
	h.chain.chain.baseFeeAt = func(block uint64) *big.Int { return new(big.Int).SetUint64(block) }
}

// Test 1: a commit accepted and never mined, the phase context cancelled
// as the Agent does when the reveal phase starts. a: the cancel comes
// while the first send's receipt wait runs: the send is in the phase's
// last 2 blocks, so its step lasts to the phase end, and the head reaches
// the end before the step's time bound. b: the commit is sent at the
// phase's first block, and the cancel comes after the loop read the end
// block. In both: one warning with the price fields, no endpoint, no
// error-level line.
func TestCommitNotMinedCancelled(t *testing.T) {
	t.Parallel()

	t.Run("a: during the first wait", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const start = ptRevealStart - 2
			h, logs := notMinedHarness(t, start)
			baseFeeIsBlock(h)
			ctx, cancel := context.WithCancel(roundCtx(t))
			defer cancel()
			cancelAt(cancel, 2.2) // head at 60, the step's bound at 60.5
			time.Sleep(testBlockTime / 2)

			if err := h.agent.commit(ctx, h.sample(t), 1); !errors.Is(err, errSkipCommit) {
				t.Fatalf("commit: %v, want it skipped", err)
			}
			line := lineWith(t, logs, commitNotMinedMsg)
			if !strings.Contains(line, levelWarning) {
				t.Fatalf("not a warning: %s", line)
			}
			checkFields(t, line, priceFields(start, ptRevealStart))
			for _, k := range []string{`"tip"=`, `"fee_cap"=`} {
				if !strings.Contains(line, k) || strings.Contains(line, k+`"unknown"`) {
					t.Fatalf("%s not set in %s", k, line)
				}
			}
			if strings.Contains(line, "send_error") || strings.Contains(line, "read_error") {
				t.Fatalf("an endpoint error in %s", line)
			}
			checkNoEndpoint(t, logs)
			if n := lines(logs, levelError); n != 0 {
				t.Fatalf("%d error lines, want none\n%s", n, logs)
			}
		})
	})

	t.Run("b: after the loop read the end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, logs := notMinedHarness(t, ptCommitStart)
			baseFeeIsBlock(h)
			ctx, cancel := context.WithCancel(roundCtx(t))
			defer cancel()
			h.agent.revealer.backend = &cancelAtEnd{fakeChain: h.chain.chain, end: ptRevealStart, cancel: cancel}

			if err := h.agent.commit(ctx, h.sample(t), 1); !errors.Is(err, errSkipCommit) {
				t.Fatalf("commit: %v, want it skipped", err)
			}
			if ctx.Err() == nil {
				t.Fatal("the phase context was not cancelled")
			}
			line := lineWith(t, logs, commitNotMinedMsg)
			if !strings.Contains(line, levelWarning) {
				t.Fatalf("not a warning: %s", line)
			}
			signed := h.chain.signedTxs()
			checkFields(t, line, map[string]string{
				"nonce":                    "0",
				"base_fee":                 `"` + itoa(ptRevealStart-1) + `"`,
				"included_tip_p10":         `"2000000"`,
				"sent_at_phase_block":      "0",
				"last_sent_at_phase_block": itoa(signed[len(signed)-1].block % ptBlocksPerRound),
				"replacements":             itoa(uint64(len(signed) - 1)),
				"status":                   `"pending"`,
				"tx":                       `"` + signed[len(signed)-1].tx.Hash().String() + `"`,
			})
			if strings.Contains(line, "send_error") || strings.Contains(line, "read_error") {
				t.Fatalf("an endpoint error in %s", line)
			}
			checkNoEndpoint(t, logs)
			if n := lines(logs, levelError); n != 0 {
				t.Fatalf("%d error lines, want none\n%s", n, logs)
			}
		})
	})

	t.Run("b: no fee history", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, logs := notMinedHarness(t, ptCommitStart)
			ctx, cancel := context.WithCancel(roundCtx(t))
			defer cancel()
			h.agent.revealer.backend = &cancelAtEnd{fakeChain: h.chain.chain, end: ptRevealStart, cancel: cancel}
			h.chain.setHistoryTip(nil)

			_ = h.agent.commit(ctx, h.sample(t), 1)
			checkFields(t, lineWith(t, logs, commitNotMinedMsg), map[string]string{"included_tip_p10": `"unknown"`})
		})
	})
}

// Test 2: the first send in the phase's last 2 blocks, accepted, never
// mined, no cancel: its step ends at the phase end. One not-mined line, no
// error-level step line, no endpoint.
func TestCommitLastBlocksStepEndsWithPhase(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptRevealStart-2)

		if err := h.agent.commit(roundCtx(t), h.sample(t), 1); !errors.Is(err, errSkipCommit) {
			t.Fatalf("commit: %v, want it skipped", err)
		}
		lineWith(t, logs, commitNotMinedMsg)
		if n := lines(logs, levelError); n != 0 {
			t.Fatalf("%d error lines, want none\n%s", n, logs)
		}
		if n := lines(logs, levelDebug, "commit step ended with the phase"); n != 1 {
			t.Fatalf("%d step lines at debug level, want 1\n%s", n, logs)
		}
		checkNoEndpoint(t, logs)
	})
}

// Test 3: the phase context cancelled at the end block, before the loop
// read it; the block read with the detached context is at the end. One
// not-mined line, and the error wraps errNotMinedInPhase.
func TestCommitPhaseEndedCancelFirst(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		ctx, cancel := context.WithCancel(roundCtx(t))
		defer cancel()
		// the loop reads at x.5; the cancel comes at 60.2
		cancelAt(cancel, ptBlocksPerPhase+0.2)
		time.Sleep(testBlockTime / 2)

		_, err := h.sendCommit(ctx)
		if !errors.Is(err, errNotMinedInPhase) {
			t.Fatalf("commit: %v, want %v", err, errNotMinedInPhase)
		}
		lineWith(t, logs, commitNotMinedMsg)
	})
}

// Test 4 (guard): the context cancelled at commit phase block 10, head
// below the end: the node is stopping. No outcome line; the error wraps
// context.Canceled as before.
func TestCommitStoppingWithinPhase(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		ctx, cancel := context.WithCancel(roundCtx(t))
		defer cancel()
		cancelAt(cancel, 10.2)

		_, err := h.sendCommit(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("commit: %v, want %v", err, context.Canceled)
		}
		if errors.Is(err, errNotMinedInPhase) {
			t.Fatalf("commit: %v, must not be %v", err, errNotMinedInPhase)
		}
		noOutcomeLine(t, logs)
	})
}

// Test 5: the listed commit mined in the phase's last block, the phase
// context cancelled before the final scan: the commit is found mined, with
// no not-mined line.
func TestCommitMinedLastBlockCancelFirst(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		ctx, cancel := context.WithCancel(roundCtx(t))
		defer cancel()
		go func() {
			// after the last step at 59.5
			time.Sleep(time.Duration((ptBlocksPerPhase - 0.4) * float64(testBlockTime)))
			h.chain.mine(h.chain.signedTxs()[0].tx.Hash())
		}()
		cancelAt(cancel, ptBlocksPerPhase+0.2)
		time.Sleep(testBlockTime / 2)

		if _, err := h.sendCommit(ctx); err != nil {
			t.Fatalf("commit: %v, want it mined", err)
		}
		noOutcomeLine(t, logs)
	})
}

// Test 6: every send fails at every endpoint; the transaction is stored
// and listed. The not-mined line carries the failover backend's error as
// send_error, exactly, not joined with the receipt wait's.
func TestCommitSendFailedEverywhere(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		start uint64
	}{
		{"first send only", ptRevealStart - 3},
		{"first send and replacements", ptCommitStart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h, logs := notMinedHarness(t, tc.start)
				h.chain.sendErr = func(int) error { return errors.New(failoverSendErr) }

				_ = h.agent.commit(roundCtx(t), h.sample(t), 1)
				line := lineWith(t, logs, commitNotMinedMsg)
				if !strings.Contains(line, `"send_error"="`+failoverSendErr+`"`) {
					t.Fatalf("send_error is not the send's error:\n%s", line)
				}
				if tc.start == ptCommitStart && len(h.chain.signedTxs()) < 2 {
					t.Fatal("not replaced")
				}
			})
		})
	}
}

// Test 7: the first send fails, the replacement is accepted: no
// send_error.
func TestCommitReplacementClearsSendError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		h.chain.sendErr = func(n int) error {
			if n == 1 {
				return errors.New(failoverSendErr)
			}
			return nil
		}

		_ = h.agent.commit(roundCtx(t), h.sample(t), 1)
		if len(h.chain.signedTxs()) < 2 {
			t.Fatal("not replaced")
		}
		if line := lineWith(t, logs, commitNotMinedMsg); strings.Contains(line, "send_error") {
			t.Fatalf("send_error after an accepted replacement:\n%s", line)
		}
	})
}

// Test 8: no endpoint answers the status read at the outcome:
// status=unknown, and read_error names the endpoint.
func TestCommitStatusReadFails(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		ctx, cancel := context.WithCancel(roundCtx(t))
		defer cancel()
		h.agent.revealer.backend = &cancelAtEnd{fakeChain: h.chain.chain, end: ptRevealStart, cancel: cancel}
		h.chain.receiptErr = func() error {
			if h.chain.chain.block() >= ptRevealStart {
				return endpointErr("connection refused")
			}
			return nil
		}

		_ = h.agent.commit(ctx, h.sample(t), 1)
		line := lineWith(t, logs, commitNotMinedMsg)
		checkFields(t, line, map[string]string{"status": `"unknown"`})
		if !strings.Contains(line, `"read_error"=`) || !strings.Contains(line, "endpoint.test") {
			t.Fatalf("no read_error naming the endpoint:\n%s", line)
		}
	})
}

// Test 9: every first send fails before its broadcast with an endpoint
// error: one error line "commit not sent in the commit phase" with the
// attempts and the last error; handleCommit returns nil; the key removed;
// ErrCommit 1.
func TestCommitNeverSent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		h.chain.feeErr = endpointErr("connection refused")

		if err := h.agent.handleCommit(roundCtx(t), 1); err != nil {
			t.Fatalf("handleCommit: %v, want nil", err)
		}
		line := lineWith(t, logs, commitNotSentMsg)
		if !strings.Contains(line, levelError) || !strings.Contains(line, "endpoint.test") {
			t.Fatalf("not an error line naming the endpoint:\n%s", line)
		}
		h.chain.mu.Lock()
		attempts := h.chain.feeCalls
		h.chain.mu.Unlock()
		if attempts < 2 {
			t.Fatalf("%d attempts, want one per block", attempts)
		}
		checkFields(t, line, map[string]string{"attempts": itoa(uint64(attempts)), "round": "1"})
		if _, ok := h.state.CommitKey(1); ok {
			t.Fatal("commit key kept")
		}
		if got := gaugeValue(t, h.agent.metrics.ErrCommit); got != 1 {
			t.Fatalf("commit_phase_errors %v, want 1", got)
		}
		if st, err := h.state.Status(); err != nil || st.LastPlayedRound == 1 {
			t.Fatal("round recorded as played")
		}
	})
}

// The phase ended before any attempt: "not sent" with attempts=0 and no
// error.
func TestCommitPhaseOverBeforeFirstSend(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptRevealStart)

		if _, err := h.sendCommit(roundCtx(t)); !errors.Is(err, errNotSentInPhase) || !errors.Is(err, transaction.ErrNotBroadcast) {
			t.Fatalf("commit: %v, want not sent", err)
		}
		checkFields(t, lineWith(t, logs, commitNotSentMsg), map[string]string{"attempts": "0"})
	})
}

// Test 10: the claim: sent and not mined, at error level, and never
// sent; handleClaim returns nil, ErrClaim 1, no "claimed win".
func TestClaimNotMinedAndNeverSent(t *testing.T) {
	t.Parallel()

	t.Run("not mined, cancelled during the first wait", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, logs := notMinedHarness(t, ptRoundEnd-2)
			claimHarness(t, h)
			baseFeeIsBlock(h)
			ctx, cancel := context.WithCancel(roundCtx(t))
			defer cancel()
			cancelAt(cancel, 2.2)
			time.Sleep(testBlockTime / 2)

			if err := h.agent.handleClaim(ctx, 1); err != nil {
				t.Fatalf("handleClaim: %v, want nil", err)
			}
			line := lineWith(t, logs, claimNotMinedMsg)
			if !strings.Contains(line, levelError) {
				t.Fatalf("not an error line: %s", line)
			}
			checkFields(t, line, priceFields(ptRoundEnd-2, ptRoundEnd))
			checkNoEndpoint(t, logs)
			if n := lines(logs, levelError); n != 1 {
				t.Fatalf("%d error lines, want only the outcome\n%s", n, logs)
			}
			if n := lines(logs, "claimed win"); n != 0 {
				t.Fatal("claimed win logged")
			}
			if got := gaugeValue(t, h.agent.metrics.ErrClaim); got != 1 {
				t.Fatalf("claim_phase_errors %v, want 1", got)
			}
		})
	})

	t.Run("never sent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, logs := notMinedHarness(t, ptClaimStart)
			claimHarness(t, h)
			h.chain.feeErr = endpointErr("connection refused")

			if err := h.agent.handleClaim(roundCtx(t), 1); err != nil {
				t.Fatalf("handleClaim: %v, want nil", err)
			}
			line := lineWith(t, logs, claimNotSentMsg)
			if !strings.Contains(line, levelError) || !strings.Contains(line, "endpoint.test") {
				t.Fatalf("not an error line naming the endpoint:\n%s", line)
			}
			if n := lines(logs, "claimed win"); n != 0 {
				t.Fatal("claimed win logged")
			}
			if got := gaugeValue(t, h.agent.metrics.ErrClaim); got != 1 {
				t.Fatalf("claim_phase_errors %v, want 1", got)
			}
		})
	})
}

// Test 14: the level of a step error. The phase context cancelled during
// the step: debug. A step that is not the last, context live: error, as
// before (guard). The reveal's last step cut by its phase end: debug.
func TestPhaseStepsLevels(t *testing.T) {
	t.Parallel()

	const stepLine = " step ended with the phase"
	for _, tc := range []struct {
		name      string
		stepName  string
		block     uint64
		step      func(cancel context.CancelFunc) func(ctx context.Context, block uint64) (bool, error)
		wantDebug bool
		wantEnd   bool
	}{
		{
			name: "cancelled during the step", stepName: "commit", block: 0,
			step: func(cancel context.CancelFunc) func(context.Context, uint64) (bool, error) {
				return func(ctx context.Context, _ uint64) (bool, error) {
					cancel()
					return false, ctx.Err()
				}
			},
			wantDebug: true,
		},
		{
			name: "not the last step, context live", stepName: "commit", block: 0,
			step: func(context.CancelFunc) func(context.Context, uint64) (bool, error) {
				n := 0
				return func(context.Context, uint64) (bool, error) {
					n++
					if n > 1 {
						return true, nil
					}
					return false, errors.New("boom")
				}
			},
		},
		{
			// a single endpoint's dial timeout matches
			// context.DeadlineExceeded; the step's own context is live,
			// so it is the endpoint's failure, not the phase's
			name: "endpoint timeout in the last step, step context live", stepName: "commit", block: 8,
			step: func(context.CancelFunc) func(context.Context, uint64) (bool, error) {
				n := 0
				return func(context.Context, uint64) (bool, error) {
					n++
					if n > 1 {
						return true, nil
					}
					return false, fmt.Errorf("dial tcp 10.0.0.1:8545: %w", context.DeadlineExceeded)
				}
			},
		},
		{
			name: "the reveal's last step cut by its phase end", stepName: "reveal", block: 8,
			step: func(context.CancelFunc) func(context.Context, uint64) (bool, error) {
				return func(ctx context.Context, _ uint64) (bool, error) {
					<-ctx.Done()
					return false, ctx.Err()
				}
			},
			wantDebug: true, wantEnd: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logs := &lockedBuffer{}
				logger := log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				endSeen := phaseSteps{
					backend:   newFakeChain(tc.block),
					blockTime: func() time.Duration { return testBlockTime },
					logger:    logger,
					name:      tc.stepName,
					round:     1,
					end:       10,
					step:      tc.step(cancel),
				}.run(ctx)
				if endSeen != tc.wantEnd {
					t.Fatalf("end seen %v, want %v", endSeen, tc.wantEnd)
				}
				debug := lines(logs, levelDebug, tc.stepName+stepLine)
				errs := lines(logs, levelError, tc.stepName+" failed, retrying at the next block")
				if tc.wantDebug && (debug != 1 || errs != 0) {
					t.Fatalf("debug %d, error %d; want the debug line only\n%s", debug, errs, logs)
				}
				if !tc.wantDebug && (debug != 0 || errs != 1) {
					t.Fatalf("debug %d, error %d; want the error line only\n%s", debug, errs, logs)
				}
			})
		})
	}
}

// The outcome reads are bounded by outcomeReadTimeout together: with a
// status read that never answers, the final scan waits with the phase
// context until the Agent cancels it, one block into the reveal phase,
// and the commit then returns within outcomeReadTimeout and releases the
// commit lock (#847, review).
func TestOutcomeReadsBounded(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		h, logs := notMinedHarness(t, ptCommitStart)
		release := make(chan struct{})
		defer close(release)
		h.chain.mu.Lock()
		h.chain.release = release
		h.chain.receiptHang = func() bool { return h.chain.chain.block() >= ptRevealStart }
		h.chain.mu.Unlock()

		ctx, cancel := context.WithCancel(roundCtx(t))
		defer cancel()
		cancelAt(cancel, ptBlocksPerPhase+1)
		done := make(chan error, 1)
		go func() { done <- h.agent.handleCommit(ctx, 1) }()
		limit := time.Duration(ptBlocksPerPhase+3)*testBlockTime + outcomeReadTimeout
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("handleCommit: %v", err)
			}
		case <-time.After(limit - time.Since(start)):
			t.Fatalf("handleCommit still running %s after the commit phase started; the outcome reads are not bounded by %s", limit, outcomeReadTimeout)
		}
		if !h.agent.commitLock.TryLock() {
			t.Fatal("commit lock held")
		}
		h.agent.commitLock.Unlock()
		line := lineWith(t, logs, commitNotMinedMsg)
		checkFields(t, line, map[string]string{"status": `"unknown"`})
		if !strings.Contains(line, "read_error") {
			t.Fatalf("no read_error:\n%s", line)
		}
	})
}

// A lost commit's rebroadcast, the newest broadcast, returns an endpoint
// error: the outcome line carries it as send_error (#847, review).
func TestCommitRebroadcastSendError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// sent at block 42, waited for to 45, then lost and rebroadcast
		// at 45, 46 and 47, before revealReplaceAfterBlocks
		h, logs := notMinedHarness(t, ptRevealStart-6)
		h.chain.sendErr = func(n int) error {
			if n == 1 {
				return nil
			}
			return endpointErr("connection refused")
		}
		h.chain.afterSign = func(int) {
			h.chain.mu.Lock()
			h.chain.lost = true
			h.chain.mu.Unlock()
		}

		_ = h.agent.commit(roundCtx(t), h.sample(t), 1)
		if n := len(h.chain.signedTxs()); n != 1 {
			t.Fatalf("%d transactions signed, want the first only", n)
		}
		h.chain.mu.Lock()
		sends := h.chain.sendCalls
		h.chain.mu.Unlock()
		if sends < 2 {
			t.Fatalf("%d sends, want rebroadcasts", sends)
		}
		line := lineWith(t, logs, commitNotMinedMsg)
		checkFields(t, line, map[string]string{"status": `"not_found"`})
		if !strings.Contains(line, `"send_error"="Post \"http://endpoint.test\": connection refused"`) {
			t.Fatalf("send_error is not the rebroadcast's error:\n%s", line)
		}
	})
}

// The newest commit reverts in the phase's last block, after the last
// step looked: the final scan ends it as the step would, with
// ErrTransactionReverted and the key removed, and no not-mined line
// (#847, review).
func TestCommitRevertedAfterLastStep(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		go func() {
			// after the last step at 59.5
			time.Sleep(time.Duration((ptBlocksPerPhase - 0.4) * float64(testBlockTime)))
			signed := h.chain.signedTxs()
			h.chain.revert(signed[len(signed)-1].tx.Hash())
		}()
		time.Sleep(testBlockTime / 2)

		err := h.agent.commit(roundCtx(t), h.sample(t), 1)
		if !errors.Is(err, transaction.ErrTransactionReverted) {
			t.Fatalf("commit: %v, want %v", err, transaction.ErrTransactionReverted)
		}
		noOutcomeLine(t, logs)
		if _, ok := h.state.CommitKey(1); ok {
			t.Fatal("commit key kept")
		}
	})
}

// A claim mined in the phase's last block, after the last step looked,
// with the phase context still live at the final scan: the scan uses the
// phase context's persistent calls, as the steps do, so an active
// endpoint that does not answer is passed over and the claim is found
// mined: "claimed win", no outcome line (#847, review).
func TestClaimMinedLastBlockPersistentScan(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptClaimStart)
		claimHarness(t, h)
		h.chain.mu.Lock()
		h.chain.persistentOnly = func() bool { return h.chain.chain.block() >= ptRoundEnd }
		h.chain.mu.Unlock()
		go func() {
			// after the last step at 95.5
			time.Sleep(time.Duration((ptClaimBlocks - 0.4) * float64(testBlockTime)))
			h.chain.mine(h.chain.signedTxs()[0].tx.Hash())
		}()
		time.Sleep(testBlockTime / 2)

		ctx := transaction.WithPersistentCalls(roundCtx(t), lotteryAttemptTimeout)
		if err := h.agent.handleClaim(ctx, 1); err != nil {
			t.Fatalf("handleClaim: %v", err)
		}
		noOutcomeLine(t, logs)
		if n := lines(logs, "claimed win"); n != 1 {
			t.Fatalf("claimed win logged %d times\n%s", n, logs)
		}
		if got := gaugeValue(t, h.agent.metrics.ErrClaim); got != 0 {
			t.Fatalf("claim_phase_errors %v, want 0", got)
		}
	})
}

// A replacement that fails before its broadcast, at its price read, after
// a listed send that was accepted: the newest broadcast is still the
// accepted one, so the line has no send_error (#847, review).
func TestCommitReplacementNotBroadcast(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		h.chain.afterSign = func(int) {
			h.chain.mu.Lock()
			h.chain.feeErr = endpointErr("connection refused")
			h.chain.mu.Unlock()
		}

		_ = h.agent.commit(roundCtx(t), h.sample(t), 1)
		h.chain.mu.Lock()
		fees := h.chain.feeCalls
		h.chain.mu.Unlock()
		if n := len(h.chain.signedTxs()); n != 1 || fees < 2 {
			t.Fatalf("signed %d, price reads %d; want one signed and failed replacements", n, fees)
		}
		line := lineWith(t, logs, commitNotMinedMsg)
		checkFields(t, line, map[string]string{"replacements": "0"})
		if strings.Contains(line, "send_error") {
			t.Fatalf("send_error from a replacement that was not broadcast:\n%s", line)
		}
	})
}

// The newest commit reads as cancelled at the final scan, its nonce used
// by another transaction after the last step looked. At a step a cancel
// is decided only on a synced backend after a second scan; the final
// scan ends only on mined or reverted, so it reaches the line as
// status=cancelled (#847, review).
func TestCommitCancelledAfterLastStep(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, logs := notMinedHarness(t, ptCommitStart)
		go func() {
			// after the last step at 59.5: another transaction uses the
			// nonce, and the endpoint no longer knows the commits
			time.Sleep(time.Duration((ptBlocksPerPhase - 0.4) * float64(testBlockTime)))
			h.chain.mine(common.Hash{0x01})
			h.chain.mu.Lock()
			h.chain.lost = true
			h.chain.mu.Unlock()
		}()
		time.Sleep(testBlockTime / 2)

		_ = h.agent.commit(roundCtx(t), h.sample(t), 1)
		checkFields(t, lineWith(t, logs, commitNotMinedMsg), map[string]string{"status": `"cancelled"`})
	})
}
