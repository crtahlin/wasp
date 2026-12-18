// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
)

// Round 0 and the batch-balance cut-off (spec
// docs/experiments/chain-profile/spec.md, section 7; #912).

// headerRecorder is an agent chain backend that records the blocks whose
// headers are asked for, and has funds to play.
type headerRecorder struct {
	mu    sync.Mutex
	asked []*big.Int
}

func (h *headerRecorder) BlockNumber(context.Context) (uint64, error) { return 0, nil }

func (h *headerRecorder) HeaderByNumber(_ context.Context, n *big.Int) (*types.Header, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, n)
	if n != nil && !n.IsUint64() {
		return nil, errors.New("no such block")
	}
	return &types.Header{Number: n, Time: 1_700_000_000}, nil
}

func (h *headerRecorder) BalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	return big.NewInt(1_000_000_000_000), nil
}

func (h *headerRecorder) SuggestedFeeAndTip(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
	return big.NewInt(1), big.NewInt(1), nil
}

func (h *headerRecorder) lastAsked() *big.Int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.asked) == 0 {
		return nil
	}
	return h.asked[len(h.asked)-1]
}

// chainStateAt is a postage chain state at a block.
type chainStateAt struct {
	postage.NoOpBatchStore
	block uint64
}

func (c *chainStateAt) GetChainState() *postage.ChainState {
	return &postage.ChainState{Block: c.block, TotalAmount: big.NewInt(1000), CurrentPrice: big.NewInt(3)}
}

// playingContract answers the play check true and counts it.
type playingContract struct {
	*fakeContract
	mu         sync.Mutex
	playChecks int
}

func (c *playingContract) IsPlaying(context.Context, uint8) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.playChecks++
	return true, nil
}

func (c *playingContract) ReserveSalt(context.Context) ([]byte, error) {
	return make([]byte, 32), nil
}

// RoundAnchorAt answers the anchor ReserveSalt gives (#933).
func (c *playingContract) RoundAnchorAt(context.Context, uint64) ([]byte, error) {
	return make([]byte, 32), nil
}

func (c *playingContract) checks() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.playChecks
}

// sampleFixture is a reveal fixture whose agent can take a sample: it has
// funds, a reserve, is synced and healthy, and the contract plays.
func sampleFixture(t *testing.T, postageBlock uint64) (*revealFixture, *headerRecorder, *playingContract, *lockedBuffer) {
	t.Helper()
	f := newRevealFixture(t, mock.NewStateStore(), newFakeChain(0), newFakeTxs())
	backend := &headerRecorder{}
	contract := &playingContract{fakeContract: f.contract}
	logs := &lockedBuffer{}
	f.agent.logger = log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
	f.agent.backend = backend
	f.agent.contracts = redistribution.Single(contract)
	f.agent.store = mockstorer.NewReserve(mockstorer.WithSample(storer.RandSample(t, nil)))
	f.agent.chainStateGetter = &chainStateAt{block: postageBlock}
	f.agent.reserveProofMode = storer.ReserveProofModeClassic
	f.state().SetFullySynced(true)
	f.state().SetHealthy(true)
	return f, backend, contract, logs
}

// getPreviousRoundTime asks for the first block of the previous round, and
// for block 0 in round 0, where the subtraction wrapped before.
func TestPreviousRoundTimeInRoundZero(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		block, want uint64
	}{
		{5, 0},                      // round 0
		{testBlocksPerRound + 3, 0}, // round 1
		{2*testBlocksPerRound + 3, testBlocksPerRound}, // round 2
	} {
		f, backend, _, _ := sampleFixture(t, 0)
		f.state().SetCurrentBlock(tc.block)
		if _, err := f.agent.getPreviousRoundTime(context.Background()); err != nil {
			t.Fatalf("block %d: %v", tc.block, err)
		}
		if got := backend.lastAsked(); got == nil || !got.IsUint64() || got.Uint64() != tc.want {
			t.Fatalf("block %d: header asked for %v, want %d", tc.block, got, tc.want)
		}
	}
}

// minBatchBalance with the postage block behind, at and ahead of the next
// round's start. Ahead, it logs one error, counts it and refuses, where
// the subtraction wrapped before.
func TestMinBatchBalanceBlockOrder(t *testing.T) {
	t.Parallel()

	// block 20 is in round 1 of 16-block rounds; the round after next
	// starts at 48
	const next = 3 * testBlocksPerRound
	for _, tc := range []struct {
		name    string
		postage uint64
		want    int64 // -1: refused
	}{
		{"behind", next - 8, 1000 + 3*8},
		{"at", next, 1000},
		{"ahead", next + 1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, _, logs := sampleFixture(t, tc.postage)
			f.state().SetCurrentBlock(testBlocksPerRound + 4)
			got, err := f.agent.minBatchBalance(true)
			errs := counter(t, f.revealer.order.metrics.BlockOrderErrors)
			if tc.want < 0 {
				if !errors.Is(err, errBlockOrder) || errs != 1 || logs.count("postage chain state is ahead") != 1 {
					t.Fatalf("got %v, %v, %v errors counted, %d lines", got, err, errs, logs.count("postage chain state is ahead"))
				}
				return
			}
			if err != nil || got.Int64() != tc.want || errs != 0 {
				t.Fatalf("got %v, %v, %v errors counted; want %d", got, err, errs, tc.want)
			}
		})
	}
}

// With the postage block ahead, the sample is not taken and the round is
// not played; the phase reports no error (one line, logged by the cut-off).
func TestSampleNotTakenWhenPostageAhead(t *testing.T) {
	t.Parallel()

	f, _, _, logs := sampleFixture(t, 1000)
	f.state().SetCurrentBlock(2*testBlocksPerRound + 9) // round 2, claim
	played, err := f.agent.handleSample(context.Background(), 2)
	if played || err != nil {
		t.Fatalf("handleSample = %v, %v; want false, nil", played, err)
	}
	if _, ok := f.state().SampleData(2); ok {
		t.Fatal("a sample was stored")
	}
	if n := logs.count("postage chain state is ahead"); n != 1 {
		t.Fatalf("%d error lines, want 1", n)
	}
	if n := counter(t, f.revealer.order.metrics.BlockOrderErrors); n != 1 {
		t.Fatalf("%v block order errors counted, want 1", n)
	}
}

// An /rchash call with the postage block ahead is refused, and neither
// logged nor counted as a round not played: it plays no round.
func TestRchashWhenPostageAheadNotCounted(t *testing.T) {
	t.Parallel()

	f, _, _, logs := sampleFixture(t, 1000)
	f.state().SetCurrentBlock(2*testBlocksPerRound + 9)
	anchor := make([]byte, 32)
	if _, err := f.agent.SampleWithProofs(context.Background(), anchor, anchor, 0); !errors.Is(err, errBlockOrder) {
		t.Fatalf("SampleWithProofs: %v, want the block order error", err)
	}
	if n := counter(t, f.revealer.order.metrics.BlockOrderErrors); n != 0 {
		t.Fatalf("%v block order errors counted for /rchash", n)
	}
	if n := logs.count("postage chain state is ahead"); n != 0 {
		t.Fatalf("%d error lines for /rchash", n)
	}
}

// No sample, and so no play check and no commit, for rounds 0 and 1: the
// gate is on the round the node would commit to. The sample taken in
// round 1 is for round 2 and is taken. The chain-too-young line is logged
// once.
func TestRoundsZeroAndOneNotPlayed(t *testing.T) {
	t.Parallel()

	f, _, contract, logs := sampleFixture(t, 0)
	ctx := context.Background()

	f.state().SetCurrentBlock(9) // round 0, claim: the sample for round 1
	for range 2 {
		if played, err := f.agent.handleSample(ctx, 0); played || err != nil {
			t.Fatalf("round 0: handleSample = %v, %v", played, err)
		}
	}
	if n := contract.checks(); n != 0 {
		t.Fatalf("%d play checks for round 1", n)
	}
	if _, ok := f.state().SampleData(0); ok {
		t.Fatal("a sample for round 1 was stored")
	}
	if n := logs.count("the chain is too young to play"); n != 1 {
		t.Fatalf("%d too-young lines, want 1", n)
	}
	// round 0 has no previous round: no commit, and no lookup of round
	// 2^64 - 1
	if err := f.agent.handleCommit(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if commits, _ := f.contract.counts(); commits != 0 {
		t.Fatalf("%d commits in round 0", commits)
	}

	f.state().SetCurrentBlock(testBlocksPerRound + 9) // round 1, claim: for round 2
	played, err := f.agent.handleSample(ctx, 1)
	if !played || err != nil {
		t.Fatalf("round 1: handleSample = %v, %v; want the sample for round 2", played, err)
	}
	if n := contract.checks(); n != 1 {
		t.Fatalf("%d play checks for round 2, want 1", n)
	}
	if _, ok := f.state().SampleData(1); !ok {
		t.Fatal("no sample for round 2")
	}
}
