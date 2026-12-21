// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// contractsOfLength answers the round reads of a deployment with rounds
// of length blocks from block 0.
type contractsOfLength uint64

func (l contractsOfLength) RoundAt(_ context.Context, b uint64, e bool) (uint64, error) {
	if e {
		return 0, errors.New("no other endpoint")
	}
	return b / uint64(l), nil
}

func (l contractsOfLength) OracleRoundAt(ctx context.Context, b uint64, e bool) (uint64, error) {
	return l.RoundAt(ctx, b, e)
}

func (l contractsOfLength) PhaseAt(context.Context, redistribution.Phase, uint64, bool) (bool, error) {
	return true, nil
}

// TestNewRoundTrackerWiring: the tracker NewBee builds reads real heads
// from the backend, learns at least every block-sync-interval blocks (at
// most 10), gives a learned length to the revealer's commits, refuses a
// learned length the profile's block counts do not fit, and names an owed
// reveal in a start refusal.
func TestNewRoundTrackerWiring(t *testing.T) {
	t.Parallel()

	const bt = time.Second
	blockTime := func() time.Duration { return bt }
	var head atomic.Uint64
	backend := backendmock.New(backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
		return &types.Header{Number: new(big.Int).SetUint64(head.Load())}, nil
	}))
	newRevealer := func(t *testing.T, owed bool) *storageincentives.Revealer {
		t.Helper()
		state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, mock.NewStateStore(), nil, transactionmock.New())
		if err != nil {
			t.Fatal(err)
		}
		if owed {
			if err := state.SetCommitKey(9, []byte("key")); err != nil {
				t.Fatal(err)
			}
		}
		r := storageincentives.NewRevealer(state, nil, transactionmock.New(), backend, blockTime, 0, log.Noop)
		r.SetStartupRoundLength(76)
		r.SetChain(storageincentives.ChainState{ChainID: 5, RedistributionAddress: common.HexToAddress("0x01")})
		return r
	}
	learn := func(tr *storageincentives.RoundTracker) {
		for h := uint64(745); h <= 845; h += 4 {
			head.Store(h)
			tr.LearnTick(t.Context())
		}
	}

	t.Run("learns", func(t *testing.T) {
		r := newRevealer(t, false)
		si := chainprofile.StorageIncentives{Auto: true, PhaseCheckBlocks: 5, CancelAtRemainingBlocks: 10}
		tr := newRoundTracker(log.Noop, si, 0, backend, blockTime, 4, r, contractsOfLength(76), nil, nil)
		if got := tr.LearnInterval(); got != 4*bt {
			t.Fatalf("learn interval %v with block-sync-interval 4, want %v", got, 4*bt)
		}
		if got := newRoundTracker(log.Noop, si, 0, backend, blockTime, 50, r, contractsOfLength(76), nil, nil).LearnInterval(); got != 10*bt {
			t.Fatalf("learn interval %v with block-sync-interval 50, want %v", got, 10*bt)
		}
		learn(tr)
		if tr.Length() != 76 || r.CommittingWith().RoundLength != 76 {
			t.Fatalf("learned %d, commits with %d; want 76", tr.Length(), r.CommittingWith().RoundLength)
		}
		src, at := tr.Source()
		if src != storageincentives.RoundSourceLearned || at == 0 {
			t.Fatalf("source %s at %d", src, at)
		}
		// the confirming check's block reaches the revealer, which adds it
		// to the persisted chain state once a commit has written it
		if got := r.CommittingWith().ConfirmedAtBlock; got != at {
			t.Fatalf("revealer has the confirmation block %d, want %d", got, at)
		}
	})

	t.Run("a learned length the counts do not fit", func(t *testing.T) {
		r := newRevealer(t, false)
		si := chainprofile.StorageIncentives{Auto: true, PhaseCheckBlocks: 5, CancelAtRemainingBlocks: 20}
		tr := newRoundTracker(log.Noop, si, 0, backend, blockTime, 4, r, contractsOfLength(76), nil, nil)
		learn(tr)
		if tr.Length() != 0 || !tr.Stopped() {
			t.Fatalf("length %d stopped %v: 76 with cancel-at 20 was used", tr.Length(), tr.Stopped())
		}
	})

	t.Run("a start refusal names the owed reveal", func(t *testing.T) {
		r := newRevealer(t, true)
		si := chainprofile.StorageIncentives{BlocksPerRound: 152, PhaseCheckBlocks: 5, CancelAtRemainingBlocks: 20}
		tr := newRoundTracker(log.Noop, si, 152, backend, blockTime, 10, r, contractsOfLength(76), nil, nil)
		head.Store(800)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		go func() {
			time.Sleep(1200 * time.Millisecond)
			head.Store(801)
		}()
		err := tr.CheckAtStart(ctx)
		if !errors.Is(err, storageincentives.ErrRoundStructure) || !strings.Contains(err.Error(), "owed for round 9") {
			t.Fatalf("got %v, want a refusal naming the owed round", err)
		}
	})
}

// TestRoundTrackerHeadsReachBlockOrder: every real head the round tracker
// reads goes to the block order check (#912), which raises its record
// from a confirmed head.
func TestRoundTrackerHeadsReachBlockOrder(t *testing.T) {
	t.Parallel()

	blockTime := func() time.Duration { return time.Second }
	var head atomic.Uint64
	backend := backendmock.New(backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
		return &types.Header{Number: new(big.Int).SetUint64(head.Load())}, nil
	}))
	store := mock.NewStateStore()
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, nil, transactionmock.New())
	if err != nil {
		t.Fatal(err)
	}
	r := storageincentives.NewRevealer(state, nil, transactionmock.New(), backend, blockTime, 152, log.Noop)
	bo := storageincentives.NewBlockOrder(storageincentives.BlockOrderOptions{Store: store, BlockTime: blockTime})
	r.UseBlockOrder(bo)
	si := chainprofile.StorageIncentives{BlocksPerRound: 152, PhaseCheckBlocks: 5, CancelAtRemainingBlocks: 20}
	tr := newRoundTracker(log.Noop, si, 152, backend, blockTime, 10, r, contractsOfLength(152), nil, nil)

	for _, h := range []uint64{1520, 1525} {
		head.Store(h)
		if err := tr.CheckAtStart(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if rec, ok := bo.Highest(); !ok || rec != 1520 {
		t.Fatalf("record %d %v, want 1520 from the tracker's heads", rec, ok)
	}
}
