// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

// The join-early lane of v0.1.6-rc.2 (#1001) kept its rounds under
// redistribution_join_early_state. #1008 removed the lane. A node that
// upgrades from rc.2 may still owe a lane reveal; the drain below sends
// it, to the contract its commit went to, and then deletes the key. A
// claimable lane round is not claimed: that is a reward, not a stake
// risk. With nothing owed, the key is deleted at start.

// JoinEarlyDrainInputs is what StartJoinEarlyDrain needs.
type JoinEarlyDrainInputs struct {
	// Main is the main play's Revealer, which the drain's shares its
	// transaction service, backend, block times, round length, block
	// order and cancel threshold with.
	Main *Revealer
	// Contracts resolves the stored target of a lane commit.
	Contracts redistribution.Contracts
	ChainID   int64
	// Block is the estimated head, 0 when not known; RoundLength the
	// length the lane's rounds were committed with.
	Block       uint64
	RoundLength uint64
	Logger      log.Logger
}

// StartJoinEarlyDrain handles the join-early state left by rc.2 at start.
// It returns the Revealer that sends an owed lane reveal, nil when none is
// owed; the caller adds it to the stop guard. refusal is set when a reveal
// is owed on another chain than the endpoint's, as for the main play: the
// caller raises it with the other pending refusals.
func StartJoinEarlyDrain(in JoinEarlyDrainInputs) (rv *Revealer, refusal, err error) {
	store := in.Main.State().stateStore
	live, err := JoinEarlyLiveRounds(store, in.Block, in.RoundLength)
	if err != nil {
		return nil, nil, fmt.Errorf("join-early state: %w", err)
	}
	var owed []JoinEarlyRound
	for _, r := range live {
		if r.Revealed {
			in.Logger.Info("join-early state: a revealed lane round is not claimed; the join-early lane was removed (#1008)", "round", r.Round)
			continue
		}
		if r.ChainID != nil && *r.ChainID != in.ChainID {
			last := LastRevealBlock(r.Round, in.RoundLength)
			return nil, fmt.Errorf("join-early: a reveal is owed on chain %d for round %d and must be mined by block %d, but the blockchain rpc endpoint is on chain %d; point the node at chain %d before then",
				*r.ChainID, r.Round, last, in.ChainID, *r.ChainID), nil
		}
		owed = append(owed, r)
	}
	if len(owed) == 0 {
		return nil, nil, deleteJoinEarlyState(store, in.Logger)
	}

	state, err := NewJoinEarlyState(in.Main.State())
	if err != nil {
		return nil, nil, fmt.Errorf("join-early state: %w", err)
	}
	rv = in.Main.NewSibling(state, nil, in.Logger)
	rv.SetRevealTarget(func(round uint64) redistribution.Contract {
		return in.Contracts.ForAddress(laneTarget(rv, state, round))
	})
	in.Logger.Info("join-early state: sending a reveal owed from v0.1.6-rc.2, then deleting the state", "round", owed[0].Round)
	ctx, cancel := context.WithCancel(context.Background())
	rv.earlyCancel = cancel
	rv.wg.Go(func() {
		rv.earlyReveal(ctx)
		// a stop during the reveal keeps the key, so the next start
		// sends it again
		if ctx.Err() != nil {
			return
		}
		if err := deleteJoinEarlyState(store, in.Logger); err != nil {
			in.Logger.Error(err, "join-early state: deleting it after the owed reveal")
		}
	})
	return rv, nil, nil
}

// laneTarget is the contract a lane round's commit went to: the target of
// its stored commit transaction, else the contract stored with its key.
func laneTarget(rv *Revealer, state *RedistributionState, round uint64) common.Address {
	if tx := state.CommitTx(round); tx != (common.Hash{}) {
		if st, err := rv.txService.StoredTransaction(tx); err == nil && st.To != nil {
			return *st.To
		}
	}
	if c := state.roundContract(round); c != nil {
		return *c
	}
	return common.Address{}
}

// deleteJoinEarlyState deletes the key once, with one info line.
func deleteJoinEarlyState(store storage.StateStorer, logger log.Logger) error {
	var status Status
	if err := store.Get(joinEarlyStatusKey, &status); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
	}
	if err := store.Delete(joinEarlyStatusKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("deleting the join-early state: %w", err)
	}
	logger.Info("join-early state deleted: the join-early lane was removed (#1008)")
	return nil
}

// RevealerPair is the stop guard over the main Revealer and the drain's
// (#1008): a stop waits for both reveals.
type RevealerPair struct {
	Main, Lane *Revealer
}

// Pending reports the pending reveal with the later deadline.
func (p RevealerPair) Pending() (round, deadlineBlock uint64, ok bool) {
	round, deadlineBlock, ok = p.Main.Pending()
	if r2, d2, ok2 := p.Lane.Pending(); ok2 && (!ok || d2 > deadlineBlock) {
		return r2, d2, true
	}
	return round, deadlineBlock, ok
}

// Wait waits for both pending reveals at the same time.
func (p RevealerPair) Wait(ctx context.Context) error {
	var (
		wg         sync.WaitGroup
		errM, errL error
	)
	wg.Go(func() { errM = p.Main.Wait(ctx) })
	wg.Go(func() { errL = p.Lane.Wait(ctx) })
	wg.Wait()
	return errors.Join(errM, errL)
}

// BeginShutdown refuses commits on both.
func (p RevealerPair) BeginShutdown() {
	p.Main.BeginShutdown()
	p.Lane.BeginShutdown()
}

// WaitBudget is the larger of the two budgets.
func (p RevealerPair) WaitBudget() time.Duration {
	return max(p.Main.WaitBudget(), p.Lane.WaitBudget())
}

// SetMinWaitBlockTime sets the floor on both.
func (p RevealerPair) SetMinWaitBlockTime(d time.Duration) {
	p.Main.SetMinWaitBlockTime(d)
	p.Lane.SetMinWaitBlockTime(d)
}

// Close closes both.
func (p RevealerPair) Close() error {
	return errors.Join(p.Main.Close(), p.Lane.Close())
}
