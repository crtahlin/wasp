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
	"github.com/ethersphere/bee/v2/pkg/transaction"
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
	// The estimate of the head runs ahead of the chain when blocks came
	// slower than the block time during the downtime. A round it counts
	// as past its reveal phase is dropped only when a real head confirms
	// that; otherwise it is treated as owed, and the drain sends its
	// reveal if it still can and settles the key by laneSettled.
	past, otherChain := unconfirmedPast(store, in, live)
	owed = append(owed, past...)
	if len(owed) == 0 && otherChain {
		in.Logger.Warning("join-early state: kept; a lane round committed on another chain may still be in its reveal phase")
		return nil, nil, nil
	}
	if len(owed) == 0 {
		return nil, nil, deleteJoinEarlyState(store, in.Logger)
	}

	state, err := NewJoinEarlyState(in.Main.State())
	if err != nil {
		return nil, nil, fmt.Errorf("join-early state: %w", err)
	}
	// every owed round needs a known target; a lane commit always went to
	// the new contract, version 1 of the list, which is the fallback when
	// neither the stored transaction nor the key names it
	targets := make(map[uint64]common.Address, len(owed))
	for _, r := range owed {
		addr := laneTarget(in.Main.txService, state, r.Round)
		if addr == (common.Address{}) {
			addr = laneFallback(in.Contracts)
		}
		if addr == (common.Address{}) {
			in.Logger.Error(nil, "join-early state: a lane reveal is owed but its contract is not known; the state is kept and the reveal is not sent", "round", r.Round)
			return nil, nil, nil
		}
		targets[r.Round] = addr
	}
	rv = in.Main.NewSibling(state, nil, in.Logger)
	rv.SetRevealTarget(func(round uint64) redistribution.Contract {
		if addr, ok := targets[round]; ok {
			return in.Contracts.ForAddress(addr)
		}
		return in.Contracts.ForAddress(laneFallback(in.Contracts))
	})
	in.Logger.Info("join-early state: sending a reveal owed from v0.1.6-rc.2, then deleting the state", "round", owed[0].Round)
	ctx, cancel := context.WithCancel(context.Background())
	rv.earlyCancel = cancel
	rv.wg.Go(func() {
		rv.earlyReveal(ctx)
		// the early reveal returns on a stop, and also when it only
		// estimates that nothing is owed; the key goes only once every
		// owed round is revealed or a real head shows its claim phase has
		// started, so a stop before the reveal keeps it for the next start
		if !laneSettled(ctx, rv, state, owed) {
			in.Logger.Warning("join-early state: kept; a lane reveal may still be owed and is tried again at the next start", "round", owed[0].Round)
			return
		}
		if err := deleteJoinEarlyState(store, in.Logger); err != nil {
			in.Logger.Error(err, "join-early state: deleting it after the owed reveal")
		}
	})
	return rv, nil, nil
}

// laneSettled reports whether every owed lane round is revealed, or past
// its reveal phase by a real head.
func laneSettled(ctx context.Context, rv *Revealer, state *RedistributionState, owed []JoinEarlyRound) bool {
	var (
		head    uint64
		headOK  bool
		headSet bool
	)
	for _, r := range owed {
		if state.HasRevealed(r.Round) {
			continue
		}
		if !headSet {
			head, headOK = rv.realHead(ctx)
			headSet = true
		}
		if !headOK || head < rv.claimStart(r.Round) {
			return false
		}
	}
	return true
}

// laneTarget is the contract a lane round's commit went to: the target of
// its stored commit transaction, else the contract stored with its key;
// zero when neither is known.
func laneTarget(tx transaction.Service, state *RedistributionState, round uint64) common.Address {
	if h := state.CommitTx(round); h != (common.Hash{}) {
		if st, err := tx.StoredTransaction(h); err == nil && st.To != nil {
			return *st.To
		}
	}
	if c := state.roundContract(round); c != nil {
		return *c
	}
	return common.Address{}
}

// laneFallback is version 1 of the list, the new contract every lane
// commit went to; zero when the list has none.
func laneFallback(cs redistribution.Contracts) common.Address {
	if a := cs.Addresses(); len(a) > 1 {
		return a[1]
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

// realHeadTimeout bounds the real head read that confirms the estimate.
const realHeadTimeout = 10 * time.Second

// unconfirmedPast returns the unrevealed lane rounds with a key on the
// endpoint's chain that the estimated block in.Block counts as past
// their reveal phase and that no real head confirms as past it, and
// whether such a round exists on another chain, whose key must then stay.
// A failed read of the state counts as unconfirmed on another chain, so
// the key stays.
func unconfirmedPast(store storage.StateStorer, in JoinEarlyDrainInputs, live []JoinEarlyRound) ([]JoinEarlyRound, bool) {
	if in.Block == 0 || in.RoundLength == 0 {
		return nil, false
	}
	all, err := JoinEarlyLiveRounds(store, 0, in.RoundLength)
	if err != nil {
		return nil, true
	}
	kept := make(map[uint64]struct{}, len(live))
	for _, r := range live {
		kept[r.Round] = struct{}{}
	}
	var dropped []JoinEarlyRound
	for _, r := range all {
		if _, ok := kept[r.Round]; ok || r.Revealed {
			continue
		}
		dropped = append(dropped, r)
	}
	if len(dropped) == 0 {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), realHeadTimeout)
	defer cancel()
	head, ok := in.Main.realHead(ctx)
	var (
		out        []JoinEarlyRound
		otherChain bool
	)
	for _, r := range dropped {
		if ok && head > LastRevealBlock(r.Round, in.RoundLength) {
			continue
		}
		if r.ChainID != nil && *r.ChainID != in.ChainID {
			otherChain = true
			continue
		}
		out = append(out, r)
	}
	return out, otherChain
}
