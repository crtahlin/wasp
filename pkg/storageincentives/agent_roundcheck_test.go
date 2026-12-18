// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives_test

import (
	"context"
	"errors"
	"math/big"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	contractMock "github.com/ethersphere/bee/v2/pkg/postage/postagecontract/mock"
	statestore "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
	"github.com/ethersphere/bee/v2/pkg/storer"
	resMock "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// deployment answers the contracts' round reads for rounds of length
// blocks from block 0. With block set, every read waits for its context.
type deployment struct {
	length uint64
	block  bool
	fail   bool
	reads  atomic.Int64
}

var errNoAnswer = errors.New("no answer")

func (d *deployment) wait(ctx context.Context) error {
	d.reads.Add(1)
	if d.block {
		<-ctx.Done()
		return ctx.Err()
	}
	if d.fail {
		return errNoAnswer
	}
	return nil
}

func (d *deployment) RoundAt(ctx context.Context, b uint64, _ bool) (uint64, error) {
	if err := d.wait(ctx); err != nil {
		return 0, err
	}
	return b / d.length, nil
}

func (d *deployment) OracleRoundAt(ctx context.Context, b uint64, e bool) (uint64, error) {
	return d.RoundAt(ctx, b, e)
}

func (d *deployment) PhaseAt(ctx context.Context, p redistribution.Phase, b uint64, _ bool) (bool, error) {
	if err := d.wait(ctx); err != nil {
		return false, err
	}
	o := b % d.length
	switch p {
	case redistribution.PhaseCommit:
		return o < d.length/4, nil
	case redistribution.PhaseReveal:
		return o >= d.length/4 && o < d.length/2, nil
	default:
		return o >= d.length/2, nil
	}
}

// TestAgentCloseWithReadsInFlight: round checks whose reads never answer
// end with the agent; Close returns at once.
func TestAgentCloseWithReadsInFlight(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		backend := &mockchainBackend{incrementBy: 1, block: 12, balance: big.NewInt(4_000_000_000)}
		d := &deployment{length: 12, block: true}
		blockTime := func() time.Duration { return 100 * time.Millisecond }
		rounds := storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{
			Length: 12, Reader: d, Head: backend.head, BlockTime: blockTime, Logger: log.Noop,
		})
		agent, err := createServiceWithTracker(t, swarm.RandAddress(t), backend, &mockContract{t: t, expectedRadius: 8}, blockTime, rounds, 8, 0, storer.ReserveProofModeClassic)
		if err != nil {
			t.Fatal(err)
		}
		// several round changes and phase starts, each with its check stuck
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if d.reads.Load() < 3 {
			t.Fatalf("only %d reads in flight", d.reads.Load())
		}
		start := time.Now()
		if err := agent.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("close took %v with reads in flight", d)
		}
	})
}

// TestAgentAutoPlaysAfterLearning: with auto the agent plays nothing until
// the tracker has learned the length from two round changes, then plays;
// with reads that never answer it never plays.
func TestAgentAutoPlaysAfterLearning(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		reader bool
	}{
		{"learns", true},
		{"reads fail", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				wait := make(chan struct{}, 1)
				backend := &mockchainBackend{incrementBy: 1, block: 12, limit: 12 * 14, balance: big.NewInt(4_000_000_000), limitCallback: func() {
					select {
					case wait <- struct{}{}:
					default:
					}
				}}
				blockTime := func() time.Duration { return 100 * time.Millisecond }
				o := storageincentives.RoundTrackerOptions{Auto: true, Head: backend.BlockNumber, BlockTime: blockTime, LearnEveryBlocks: 1, Logger: log.Noop}
				o.Reader = &deployment{length: 12, fail: !tc.reader}
				rounds := storageincentives.NewRoundTracker(o)
				contract := &mockContract{t: t, expectedRadius: 8}
				agent, err := createServiceWithTracker(t, swarm.RandAddress(t), backend, contract, blockTime, rounds, 8, 0, storer.ReserveProofModeClassic)
				if err != nil {
					t.Fatal(err)
				}
				defer agent.Close()
				<-wait
				synctest.Wait()

				commits := contract.countCalls(commitCall)
				if !tc.reader {
					if commits != 0 || contract.playingCount() != 0 || rounds.Length() != 0 {
						t.Fatalf("played without a length: %d commits, %d play checks", commits, contract.playingCount())
					}
					return
				}
				if rounds.Length() != 12 {
					t.Fatalf("learned %d, want 12", rounds.Length())
				}
				if src, _ := rounds.Source(); src != storageincentives.RoundSourceLearned {
					t.Fatalf("source %s", src)
				}
				if commits == 0 {
					t.Fatal("no commit after the length was learned")
				}
			})
		})
	}
}

// shiftedPhases answers the phase functions as if each phase started one
// block later than L puts it, and the rounds correctly.
type shiftedPhases struct{ *deployment }

func (s shiftedPhases) PhaseAt(ctx context.Context, p redistribution.Phase, b uint64, e bool) (bool, error) {
	return s.deployment.PhaseAt(ctx, p, b-1, e)
}

// shiftedRounds answers currentRound() one round ahead on both contracts,
// and the phase functions correctly.
type shiftedRounds struct{ *deployment }

func (s shiftedRounds) RoundAt(ctx context.Context, b uint64, e bool) (uint64, error) {
	r, err := s.deployment.RoundAt(ctx, b, e)
	return r + 1, err
}

func (s shiftedRounds) OracleRoundAt(ctx context.Context, b uint64, e bool) (uint64, error) {
	return s.RoundAt(ctx, b, e)
}

// TestAgentRunsTheRoundChecks: the agent pins every round it sees start
// and reads the phase split of every reveal and claim phase it sees start.
// A deployment whose rounds, or only whose phases, differ from the
// node's length is noticed, confirmed at the next check, and stops play:
// no commit is sent after that.
func TestAgentRunsTheRoundChecks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		reader redistribution.RoundReader
	}{
		{"length differs", &deployment{length: 16}},
		{"only rounds differ", shiftedRounds{&deployment{length: 12}}},
		{"only phases differ", shiftedPhases{&deployment{length: 12}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				wait := make(chan struct{}, 1)
				backend := &mockchainBackend{incrementBy: 1, block: 12, limit: 12 * 12, balance: big.NewInt(4_000_000_000), limitCallback: func() {
					select {
					case wait <- struct{}{}:
					default:
					}
				}}
				blockTime := func() time.Duration { return 100 * time.Millisecond }
				rounds := storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{
					Length: 12, Reader: tc.reader, Head: backend.head, BlockTime: blockTime, Logger: log.Noop,
				})
				var afterStop atomic.Int64
				contract := &mockContract{t: t, expectedRadius: 8, beforeCommit: func() {
					if rounds.Stopped() {
						afterStop.Add(1)
					}
				}}
				agent, err := createServiceWithTracker(t, swarm.RandAddress(t), backend, contract, blockTime, rounds, 8, 0, storer.ReserveProofModeClassic)
				if err != nil {
					t.Fatal(err)
				}
				defer agent.Close()
				<-wait
				synctest.Wait()

				if !rounds.Stopped() {
					t.Fatal("a deployment that differs did not stop play")
				}
				if n := afterStop.Load(); n != 0 {
					t.Fatalf("%d commits after play stopped", n)
				}
			})
		})
	}
}

// TestAgentConstructionLeavesTheRevealerAlone: the node sets the round
// tracker on the revealer before the early reveal starts; building the
// agent while the early reveal reads the revealer's round length must not
// write it again (a data race, seen with -race in review of #929).
func TestAgentConstructionLeavesTheRevealerAlone(t *testing.T) {
	t.Parallel()

	backend := &mockchainBackend{incrementBy: 0, block: 12, balance: big.NewInt(0)}
	blockTime := func() time.Duration { return time.Hour }
	rounds := storageincentives.StatedRoundTracker(12, blockTime)
	contract := &mockContract{t: t, expectedRadius: 8}
	revealer, err := newRevealer(statestore.NewStateStore(), contract, transactionmock.New(), revealBackend{backend}, blockTime, 12)
	if err != nil {
		t.Fatal(err)
	}
	revealer.UseRoundTracker(rounds) // as the node does, before the early reveal

	done := make(chan struct{})
	reads := make(chan struct{})
	go func() {
		defer close(reads)
		for {
			select {
			case <-done:
				return
			default:
			}
			// the round length reads of the early reveal and the stop wait
			revealer.Pending()
			revealer.WaitBudget()
		}
	}()

	agent, err := storageincentives.New(swarm.RandAddress(t), backend, redistribution.Single(contract),
		contractMock.New(contractMock.WithExpiresBatchesFunc(func(context.Context) error { return nil })),
		mock.New(mock.WithIsFrozen(func(context.Context, uint64) (bool, error) { return false, nil })),
		resMock.NewReserve(resMock.WithSample(storer.RandSample(t, nil))),
		func() bool { return true }, blockTime, rounds, revealer, &postage.NoOpBatchStore{}, &mockHealth{}, log.Noop, storer.ReserveProofModeClassic)
	if err != nil {
		t.Fatal(err)
	}
	close(done)
	<-reads
	if err := agent.Close(); err != nil {
		t.Fatal(err)
	}
}
