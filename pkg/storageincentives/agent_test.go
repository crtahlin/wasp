// Copyright 2022 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives_test

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	contractMock "github.com/ethersphere/bee/v2/pkg/postage/postagecontract/mock"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	statestore "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
	"github.com/ethersphere/bee/v2/pkg/storer"
	resMock "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
	"github.com/prometheus/client_golang/prometheus"
)

func TestAgent(t *testing.T) {
	t.Parallel()

	bigBalance := big.NewInt(4_000_000_000)
	tests := []struct {
		name           string
		blocksPerRound uint64
		incrementBy    uint64
		limit          uint64
		expectedCalls  bool
		balance        *big.Int
		doubling       uint8
	}{
		{
			name:           "3 blocks per phase, same block number returns twice",
			blocksPerRound: 12,
			incrementBy:    1,
			expectedCalls:  true,
			limit:          144, // computed with blocksPerRound * (exptectedCalls + 2)
			balance:        bigBalance,
			doubling:       1,
		}, {
			name:           "3 blocks per phase, block number returns every block",
			blocksPerRound: 12,
			incrementBy:    1,
			expectedCalls:  true,
			limit:          144,
			balance:        bigBalance,
			doubling:       0,
		}, {
			// Each read moves 8 blocks in 12-block rounds (phases of 3, 3
			// and 6 blocks), so the node sees commit of round r, claim of
			// r, reveal of r+1, commit of r+2, and so on: the same order
			// as 9-block rounds read every 6 blocks before the phases
			// followed the contract.
			name:           "no expected calls - block number returns late after each phase",
			blocksPerRound: 12,
			incrementBy:    8,
			expectedCalls:  false,
			limit:          144,
			balance:        bigBalance,
			doubling:       0,
		}, {
			name:           "4 blocks per phase, block number returns every other block",
			blocksPerRound: 16,
			incrementBy:    2,
			expectedCalls:  true,
			limit:          192,
			balance:        bigBalance,
			doubling:       1,
		}, {
			// This test case is based on previous, but this time agent will not have enough
			// balance to participate in the game so no calls are going to be made.
			name:           "no expected calls - insufficient balance",
			blocksPerRound: 16,
			incrementBy:    2,
			expectedCalls:  false,
			limit:          192,
			balance:        big.NewInt(0),
			doubling:       1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wait := make(chan struct{}, 1)
				addr := swarm.RandAddress(t)

				backend := &mockchainBackend{
					limit: tc.limit,
					limitCallback: func() {
						wait <- struct{}{}
					},
					incrementBy: tc.incrementBy,
					block:       tc.blocksPerRound,
					balance:     tc.balance,
				}

				var radius uint8 = 8

				contract := &mockContract{t: t, expectedRadius: radius + tc.doubling}

				service, _ := createService(t, addr, backend, contract, tc.blocksPerRound, radius, tc.doubling, storer.ReserveProofModeClassic)
				testutil.CleanupCloser(t, service)

				<-wait

				synctest.Wait()

				calls := contract.getCalls()

				if !tc.expectedCalls {
					if len(calls) > 0 {
						t.Fatal("got unexpected calls")
					}
					return
				}

				if len(calls) == 0 {
					t.Fatal("expected calls but got none")
				}

				assertOrder := func(t *testing.T, want, got contractCall) {
					t.Helper()
					if want != got {
						t.Fatalf("expected call %s, got %s", want, got)
					}
				}

				prevCall := calls[0]

				for i := 1; i < len(calls); i++ {
					switch calls[i] {
					case isWinnerCall:
						assertOrder(t, revealCall, prevCall)
					case revealCall:
						assertOrder(t, commitCall, prevCall)
					case commitCall:
						assertOrder(t, isWinnerCall, prevCall)
					}

					prevCall = calls[i]
				}
			})
		})
	}
}

func TestAgentEnabledDefault(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		backend := &mockchainBackend{
			incrementBy: 1,
			block:       12,
			limit:       24,
			balance:     big.NewInt(4_000_000_000),
		}
		contract := &mockContract{t: t, expectedRadius: 8}
		service, err := createService(t, swarm.RandAddress(t), backend, contract, 12, 8, 0, storer.ReserveProofModeClassic)
		if err != nil {
			t.Fatal(err)
		}
		testutil.CleanupCloser(t, service)

		if !service.IsEnabled() {
			t.Fatal("expected redistribution to be enabled by default")
		}

		service.SetEnabled(false)
		if service.IsEnabled() {
			t.Fatal("expected redistribution to be disabled")
		}

		service.SetEnabled(true)
		if !service.IsEnabled() {
			t.Fatal("expected redistribution to be enabled")
		}
	})
}

func TestAgentParticipationToggle(t *testing.T) {
	t.Parallel()

	const (
		blocksPerRound = uint64(12)
		limit          = 12 * blocksPerRound
	)
	bigBalance := big.NewInt(4_000_000_000)

	// wasp: a disabled node does not sample, unlike Bee v2.8.3, where it
	// samples and only skips the commit.
	t.Run("disabled before sample does not sample or commit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{t: t, expectedRadius: 8}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, 8, 0, storer.ReserveProofModeClassic)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			service.SetEnabled(false)

			<-wait
			synctest.Wait()

			if got := contract.playingCount(); got != 0 {
				t.Fatalf("expected no sampling while disabled, isPlaying called %d times", got)
			}
			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("expected no commit calls, got %d", got)
			}
			if got := contract.countCalls(revealCall); got != 0 {
				t.Fatalf("expected no reveal calls, got %d", got)
			}
		})
	})

	t.Run("disable after sample skips commit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			started := make(chan struct{})
			unblock := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeIsPlaying: func() {
					once.Do(func() { close(started) })
					<-unblock
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, 8, 0, storer.ReserveProofModeClassic)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-started
			service.SetEnabled(false)
			close(unblock)

			<-wait
			synctest.Wait()

			if got := contract.playingCount(); got == 0 {
				t.Fatal("expected isPlaying to run before disable")
			}
			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("expected no commit calls, got %d", got)
			}
		})
	})

	t.Run("disable after commit still reveals", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			committed := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			// The node wins, so the claim phase must claim although the
			// node was switched off after its commit.
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				isWinner:       true,
				salt:           testutil.RandBytes(t, swarm.HashSize),
				beforeCommit: func() {
					once.Do(func() { close(committed) })
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, 8, 0, storer.ReserveProofModeClassic)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-committed
			service.SetEnabled(false)

			<-wait
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 1 {
				t.Fatalf("expected exactly one commit, got %d", got)
			}
			if got := contract.countCalls(revealCall); got != 1 {
				t.Fatalf("expected reveal after commit, got %d", got)
			}
			if got := contract.countCalls(isWinnerCall); got != 1 {
				t.Fatalf("expected claim-phase winner check, got %d", got)
			}
			if got := contract.countCalls(claimCall); got != 1 {
				t.Fatalf("expected the won round to be claimed while disabled, got %d claims", got)
			}
		})
	})

	t.Run("disable during commit still reveals", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			started := make(chan struct{})
			unblock := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeCommit: func() {
					once.Do(func() { close(started) })
					<-unblock
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, 8, 0, storer.ReserveProofModeClassic)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-started
			service.SetEnabled(false)
			close(unblock)

			<-wait
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 1 {
				t.Fatalf("expected in-flight commit to finish, got %d", got)
			}
			if got := contract.countCalls(revealCall); got != 1 {
				t.Fatalf("expected reveal after in-flight commit, got %d", got)
			}
		})
	})

	t.Run("re-enable in same commit phase does not retry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			wait := make(chan struct{}, 1)
			started := make(chan struct{})
			unblock := make(chan struct{})
			var once sync.Once
			backend := &mockchainBackend{
				limit: limit,
				limitCallback: func() {
					wait <- struct{}{}
				},
				incrementBy: 1,
				block:       blocksPerRound,
				balance:     bigBalance,
			}
			contract := &mockContract{
				t:              t,
				expectedRadius: 8,
				beforeIsPlaying: func() {
					once.Do(func() { close(started) })
					<-unblock
				},
			}
			service, err := createService(t, swarm.RandAddress(t), backend, contract, blocksPerRound, 8, 0, storer.ReserveProofModeClassic)
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, service)

			<-started
			service.SetEnabled(false)
			close(unblock)

			waitUntilStatus(t, service, func(status *storageincentives.Status) bool {
				return status.Phase.String() == "commit" && status.Round >= 2
			})
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("expected skipped commit, got %d", got)
			}

			service.SetEnabled(true)
			time.Sleep(200 * time.Millisecond)
			synctest.Wait()

			if got := contract.countCalls(commitCall); got != 0 {
				t.Fatalf("re-enable in the same commit phase should not commit, got %d", got)
			}

			<-wait
			synctest.Wait()

			if got := contract.countCalls(commitCall); got == 0 {
				t.Fatal("expected commit after the next sample cycle")
			}
		})
	})
}

func waitUntilStatus(t *testing.T, agent *storageincentives.Agent, pred func(*storageincentives.Status) bool) {
	t.Helper()

	deadline := time.Now().Add(time.Second)
	for {
		status, err := agent.Status()
		if err == nil && pred(status) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout waiting for redistribution status")
		}
		time.Sleep(time.Millisecond)
	}
}

func createService(
	t *testing.T,
	addr swarm.Address,
	backend storageincentives.ChainBackend,
	contract redistribution.Contract,
	blocksPerRound uint64,
	radius uint8,
	doubling uint8,
	reserveProofMode string,
	reserveOpts ...resMock.Option,
) (*storageincentives.Agent, error) {
	t.Helper()
	return createServiceWithBlockTime(t, addr, backend, contract, func() time.Duration { return time.Millisecond * 100 },
		blocksPerRound, radius, doubling, reserveProofMode, reserveOpts...)
}

func createServiceWithBlockTime(
	t *testing.T,
	addr swarm.Address,
	backend storageincentives.ChainBackend,
	contract redistribution.Contract,
	blockTime func() time.Duration,
	blocksPerRound uint64,
	radius uint8,
	doubling uint8,
	reserveProofMode string,
	reserveOpts ...resMock.Option,
) (*storageincentives.Agent, error) {
	t.Helper()
	return createServiceWithTracker(t, addr, backend, contract, blockTime, storageincentives.StatedRoundTracker(blocksPerRound, blockTime),
		radius, doubling, reserveProofMode, reserveOpts...)
}

// createServiceWithTracker is createServiceWithBlockTime with the given
// round tracker.
func createServiceWithTracker(
	t *testing.T,
	addr swarm.Address,
	backend storageincentives.ChainBackend,
	contract redistribution.Contract,
	blockTime func() time.Duration,
	rounds *storageincentives.RoundTracker,
	radius uint8,
	doubling uint8,
	reserveProofMode string,
	reserveOpts ...resMock.Option,
) (*storageincentives.Agent, error) {
	t.Helper()

	postageContract := contractMock.New(contractMock.WithExpiresBatchesFunc(func(context.Context) error {
		return nil
	}),
	)
	stakingContract := mock.New(mock.WithIsFrozen(func(context.Context, uint64) (bool, error) {
		return false, nil
	}))

	reserveOpts = append([]resMock.Option{
		resMock.WithRadius(radius),
		resMock.WithSample(storer.RandSample(t, nil)),
		resMock.WithCapacityDoubling(int(doubling)),
	}, reserveOpts...)
	reserve := resMock.NewReserve(reserveOpts...)

	revealer, err := newRevealer(statestore.NewStateStore(), contract, transactionmock.New(), revealBackend{backend}, blockTime, rounds.Length())
	if err != nil {
		return nil, err
	}
	revealer.UseRoundTracker(rounds)

	return storageincentives.New(
		addr,
		backend,
		redistribution.Single(contract),
		postageContract,
		stakingContract,
		reserve,
		func() bool { return true },
		blockTime,
		rounds,
		revealer,
		&postage.NoOpBatchStore{},
		&mockHealth{},
		log.Noop,
		reserveProofMode,
	)
}

// newRevealer builds the shared state and Revealer an agent runs on.
func newRevealer(store storage.StateStorer, contract redistribution.Contract, txService transaction.Service, backend storageincentives.RevealBackend, blockTime func() time.Duration, blocksPerRound uint64) (*storageincentives.Revealer, error) {
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, erc20mock.New(), txService)
	if err != nil {
		return nil, err
	}
	return storageincentives.NewRevealer(state, redistribution.Single(contract), txService, backend, blockTime, blocksPerRound, log.Noop), nil
}

// revealBackend gives an agent test's chain backend the nonce read the
// Revealer needs; no test here reaches the missing-commit check.
type revealBackend struct {
	storageincentives.ChainBackend
}

func (revealBackend) NonceAt(context.Context, common.Address, *big.Int) (uint64, error) {
	return 0, nil
}

type mockchainBackend struct {
	mu            sync.Mutex
	incrementBy   uint64
	block         uint64
	limit         uint64
	limitCallback func()
	balance       *big.Int
}

func (m *mockchainBackend) BlockNumber(context.Context) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ret := m.block
	lim := m.limit
	inc := m.incrementBy

	if lim == 0 || ret+inc < lim {
		m.block += inc
	} else if m.limitCallback != nil {
		m.limitCallback()
		return 0, errors.New("reached limit")
	}

	return ret, nil
}

// head is the block the next BlockNumber returns, without moving it.
func (m *mockchainBackend) head(context.Context) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.block, nil
}

func (m *mockchainBackend) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return &types.Header{
		Time: uint64(time.Now().Unix()),
	}, nil
}

func (m *mockchainBackend) NonceAt(context.Context, common.Address, *big.Int) (uint64, error) {
	return 0, nil
}

func (m *mockchainBackend) BalanceAt(ctx context.Context, address common.Address, block *big.Int) (*big.Int, error) {
	return m.balance, nil
}

func (m *mockchainBackend) SuggestedFeeAndTip(ctx context.Context, gasPrice *big.Int, boostPercent int) (*big.Int, *big.Int, error) {
	return big.NewInt(4), big.NewInt(5), nil
}

type contractCall int

func (c contractCall) String() string {
	switch c {
	case isWinnerCall:
		return "isWinnerCall"
	case revealCall:
		return "revealCall"
	case commitCall:
		return "commitCall"
	case claimCall:
		return "claimCall"
	}
	return "unknown"
}

const (
	isWinnerCall contractCall = iota
	revealCall
	commitCall
	claimCall
)

type mockContract struct {
	callsList       []contractCall
	mtx             sync.Mutex
	expectedRadius  uint8
	t               *testing.T
	isPlayingCount  int
	beforeIsPlaying func()
	beforeCommit    func()
	// isWinner is what IsWinner answers.
	isWinner bool
	// salt is what ReserveSalt answers; a claim needs one to build its
	// inclusion proofs.
	salt []byte
	// currentRound answers CurrentRound. When nil the call fails, and the
	// agent commits on its own round, as it did before the round check.
	currentRound func(ctx context.Context) (uint64, error)
}

func (m *mockContract) CurrentRound(ctx context.Context) (uint64, error) {
	if m.currentRound == nil {
		return 0, errors.New("mock: currentRound not set")
	}
	return m.currentRound(ctx)
}

// getCalls returns a snapshot of the calls list
// even after synctest.Wait() all goroutines are blocked, we still should use locking
// for defensive programming.
func (m *mockContract) getCalls() []contractCall {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	// return a copy to avoid external modifications
	calls := make([]contractCall, len(m.callsList))
	copy(calls, m.callsList)
	return calls
}

func (m *mockContract) countCalls(call contractCall) int {
	n := 0
	for _, c := range m.getCalls() {
		if c == call {
			n++
		}
	}
	return n
}

func (m *mockContract) playingCount() int {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return m.isPlayingCount
}

func (m *mockContract) ReserveSalt(context.Context) ([]byte, error) {
	return m.salt, nil
}

// RoundAnchorAt answers the anchor ReserveSalt gives: one chain history
// (#933).
func (m *mockContract) RoundAnchorAt(context.Context, uint64) ([]byte, error) {
	return m.salt, nil
}

func (m *mockContract) RoundAnchorAtElsewhere(context.Context, uint64) ([]byte, error) {
	return m.salt, nil
}

// EstimateCommit passes: no commit of the overlay on chain (#933).
func (m *mockContract) EstimateCommit(context.Context, uint64) error { return nil }

func (m *mockContract) IsPlaying(_ context.Context, r uint8) (bool, error) {
	if m.beforeIsPlaying != nil {
		m.beforeIsPlaying()
	}
	if r != m.expectedRadius {
		m.t.Fatalf("isPlaying: expected radius %d, got %d", m.expectedRadius, r)
	}
	m.mtx.Lock()
	m.isPlayingCount++
	m.mtx.Unlock()
	return true, nil
}

func (m *mockContract) IsWinner(context.Context) (bool, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.callsList = append(m.callsList, isWinnerCall)
	return m.isWinner, nil
}

func (m *mockContract) Claim(context.Context, redistribution.ChunkInclusionProofs, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.callsList = append(m.callsList, claimCall)
	return common.Hash{}, nil
}

func (m *mockContract) Commit(context.Context, []byte, uint64, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	if m.beforeCommit != nil {
		m.beforeCommit()
	}
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.callsList = append(m.callsList, commitCall)
	return common.Hash{}, nil
}

func (m *mockContract) Reveal(_ context.Context, r uint8, _ []byte, _ []byte, _ transaction.BeforeBroadcastFunc) (common.Hash, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()

	if r != m.expectedRadius {
		m.t.Fatalf("reveal: expected radius %d, got %d", m.expectedRadius, r)
	}

	m.callsList = append(m.callsList, revealCall)
	return common.Hash{}, nil
}

type mockHealth struct{}

func (m *mockHealth) IsHealthy() bool { return true }

// TestAgentReserveProofModeRouting checks that the agent takes the windowed
// sample in windowed mode and the classic sample otherwise. The reserve mock is
// given a different sample for each path, so the two modes must yield different
// sample hashes through the shared, format-identical proof pipeline (#273).
func TestAgentReserveProofModeRouting(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		addr := swarm.RandAddress(t)
		anchor1 := testutil.RandBytes(t, 32)
		anchor2 := testutil.RandBytes(t, 32)
		var radius uint8 = 8

		classicSample := storer.RandSample(t, anchor1)
		windowedSample := storer.RandSample(t, anchor1)

		newAgent := func(mode string) *storageincentives.Agent {
			backend := &mockchainBackend{
				limit:       1_000_000,
				block:       12,
				balance:     big.NewInt(0), // cannot play, so the round loop stays quiet
				incrementBy: 1,
			}
			contract := &mockContract{t: t, expectedRadius: radius}
			svc, err := createService(t, addr, backend, contract, 16, radius, 0, mode,
				resMock.WithSample(classicSample), resMock.WithWindowedSample(windowedSample))
			if err != nil {
				t.Fatal(err)
			}
			testutil.CleanupCloser(t, svc)
			return svc
		}

		classicRes, err := newAgent(storer.ReserveProofModeClassic).SampleWithProofs(context.Background(), anchor1, anchor2, radius)
		if err != nil {
			t.Fatalf("classic sample with proofs: %v", err)
		}
		windowedRes, err := newAgent(storer.ReserveProofModeWindowed).SampleWithProofs(context.Background(), anchor1, anchor2, radius)
		if err != nil {
			t.Fatalf("windowed sample with proofs: %v", err)
		}

		if classicRes.Hash.Equal(windowedRes.Hash) {
			t.Fatal("classic and windowed produced the same sample hash; the agent did not route by reserve-proof-mode")
		}
	})
}

// TestSettingOffNoLane: with the join-early setting off and no lane round
// in the state, the node builds no lane (pkg/node TestSettingOffNoLane),
// and the agent built without one plays full rounds as main does: the
// commit, reveal and claim order of TestAgent, every contract call on the
// one contract, and no join-early metric (#1001, spec section 11).
// Mutation caught: registering the lane's handlers or metrics without a
// lane.
func TestSettingOffNoLane(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		wait := make(chan struct{}, 1)
		backend := &mockchainBackend{limit: 144, limitCallback: func() {
			select {
			case wait <- struct{}{}:
			default:
			}
		}, incrementBy: 1, block: 12, balance: big.NewInt(4_000_000_000)}
		contract := &mockContract{t: t, expectedRadius: 9, isWinner: true, salt: []byte{1}}
		service, err := createService(t, swarm.RandAddress(t), backend, contract, 12, 8, 1, storer.ReserveProofModeClassic)
		if err != nil {
			t.Fatal(err)
		}
		testutil.CleanupCloser(t, service)
		<-wait
		synctest.Wait()

		calls := contract.getCalls()
		if contract.countCalls(commitCall) == 0 || contract.countCalls(revealCall) == 0 {
			t.Fatalf("no full round played: %v", calls)
		}
		prev := calls[0]
		for _, c := range calls[1:] {
			switch c {
			case revealCall:
				if prev != commitCall {
					t.Fatalf("reveal after %s, want after commit: %v", prev, calls)
				}
			case isWinnerCall:
				if prev != revealCall {
					t.Fatalf("winner check after %s, want after reveal: %v", prev, calls)
				}
			}
			prev = c
		}
		for _, m := range service.Metrics() {
			desc := make(chan *prometheus.Desc, 16)
			m.Describe(desc)
			close(desc)
			for d := range desc {
				if strings.Contains(d.String(), "early_contract") {
					t.Fatalf("join-early metric registered without a lane: %s", d)
				}
			}
		}
	})
}
