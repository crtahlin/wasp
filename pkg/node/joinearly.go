// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// JoinEarlyOptions are the join-early settings as the command line gives
// them (#1001). They are checked only here, after the early reveals have
// started, so a bad value is a pending refusal and never stops the node
// before an owed reveal is sent.
type JoinEarlyOptions struct {
	Enabled          bool
	WatchBlocks      uint64
	PrecedenceRounds uint64
	OverrideAddress  string
	OverrideUntil    uint64
	// UseNewContract is redistribution-use-new-contract: the main play
	// plays the new contract from this start.
	UseNewContract bool
}

// joinEarlyInputs is what startJoinEarly needs from NewBee.
type joinEarlyInputs struct {
	opts      JoinEarlyOptions
	chainID   int64
	mainAddr  common.Address
	main      *storageincentives.Revealer
	txService transaction.Service
	logs      storageincentives.LogFilterer
	store     storage.StateStorer
	overlay   swarm.Address
	owner     common.Address
	gasLimit  uint64
	logger    log.Logger
	// roundLength is the length the lane's rounds were committed with: the
	// startup length (persisted, or 152); blockTime estimates the head
	// from the last block seen.
	roundLength uint64
	blockTime   func() time.Duration
}

// startJoinEarly builds the join-early lane after the main Revealer has
// started (spec section 5). It returns the lane, nil when there is none,
// and the settings' refusal, which the caller raises with the other
// pending refusals once both early reveals have started. The lane is
// built to play only when the settings are valid, the chain has a lane
// and its address is not the main play's; it is built to reveal and claim
// only, whatever the settings, when its key holds a committed round. When
// it is built, its early reveal is started and b.revealGuard becomes the
// pair over both Revealers.
func (b *Bee) startJoinEarly(in joinEarlyInputs) (*storageincentives.JoinEarly, error, error) {
	o := in.opts
	settings := joinearly.Options{
		Enabled:            o.Enabled,
		WatchBlocks:        o.WatchBlocks,
		PrecedenceRounds:   o.PrecedenceRounds,
		OverrideUntilRound: o.OverrideUntil,
	}
	addr, refusal := joinearly.ParseAddress(o.OverrideAddress)
	settings.OverrideAddress = addr
	if refusal == nil {
		refusal = settings.Validate()
	}
	var (
		lane    joinearly.Lane
		chainOK bool
	)
	if refusal == nil {
		var err error
		lane, chainOK, err = settings.ForChain(in.chainID)
		if err != nil {
			refusal = err
		}
	}
	if refusal != nil {
		refusal = fmt.Errorf("join-early: %w", refusal)
	}

	play := o.Enabled && refusal == nil && chainOK
	switch {
	case play && lane.Address == in.mainAddr && o.UseNewContract:
		in.logger.Info("join-early: the main play plays the new contract (redistribution-use-new-contract); the lane stays off", "address", lane.Address)
		play = false
	case play && lane.Address == in.mainAddr:
		in.logger.Warning("join-early: the main play's redistribution contract is the early-live contract; the lane stays off", "address", lane.Address)
		play = false
	case o.Enabled && refusal == nil && !chainOK:
		in.logger.Info("join-early has nothing to do on this chain", "chain_id", in.chainID)
	}

	// lane rounds that still need the lane: owed by the main play's
	// deadline, or revealed with the claim phase open, by the last block
	// seen (spec sections 1 and 5)
	block, seen := in.main.State().LastBlock()
	if block != 0 && seen.Unix() > 0 && in.blockTime != nil {
		if bt := in.blockTime(); bt > 0 {
			if since := time.Since(seen); since > 0 {
				block += uint64(since / bt)
			}
		}
	}
	// the switch round is past: from it on the new contract is the
	// contract of every round, so there is nothing to join (#946); an
	// owed or claimable lane round is still revealed and claimed below
	if play && switchPast(block, in.roundLength, lane.UntilRound) {
		in.logger.Info(fmt.Sprintf("join-early has nothing to do after round %d; the switch round is past", lane.UntilRound-1), "until_round", lane.UntilRound)
		play = false
	}
	live, err := storageincentives.JoinEarlyLiveRounds(in.store, block, in.roundLength)
	if err != nil {
		return nil, refusal, fmt.Errorf("join-early state: %w", err)
	}
	// an owed lane reveal is sent only on the chain of its commit, as the
	// main play's (planLottery)
	kept := live[:0]
	for _, r := range live {
		if r.ChainID != nil && *r.ChainID != in.chainID && r.Revealed {
			// a revealed round committed on another chain: its claim is
			// skipped, without a refusal
			in.logger.Warning("join-early: not claiming a lane round committed on another chain", "round", r.Round, "committed_on_chain", *r.ChainID, "chain", in.chainID)
			continue
		}
		kept = append(kept, r)
	}
	live = kept
	for _, r := range live {
		if r.Revealed || r.ChainID == nil || *r.ChainID == in.chainID {
			continue
		}
		last := storageincentives.LastRevealBlock(r.Round, in.roundLength)
		mismatch := fmt.Errorf("join-early: a reveal is owed on chain %d for round %d and must be mined by block %d, but the blockchain rpc endpoint is on chain %d; point the node at chain %d before then",
			*r.ChainID, r.Round, last, in.chainID, *r.ChainID)
		return nil, errors.Join(refusal, mismatch), nil
	}
	if !play && len(live) == 0 {
		return nil, refusal, nil
	}
	if !play {
		lane.UntilRound = 0
	}

	laneABI := joinearly.MustParseABI()
	var (
		mu     sync.Mutex
		others = make(map[common.Address]redistribution.Contract)
	)
	forAddress := func(a common.Address) redistribution.Contract {
		mu.Lock()
		defer mu.Unlock()
		if c, ok := others[a]; ok {
			return c
		}
		c := redistribution.New(in.overlay, in.owner, in.logger, in.txService, a, laneABI, in.gasLimit)
		others[a] = c
		return c
	}
	var contract redistribution.Contract
	if lane.Address != (common.Address{}) {
		contract = forAddress(lane.Address)
	}
	je, err := storageincentives.NewJoinEarly(storageincentives.JoinEarlyOptions{
		Settings:   settings,
		Lane:       lane,
		Play:       play,
		Contract:   contract,
		ForAddress: forAddress,
		ChainID:    in.chainID,
		Main:       in.main,
		Logs:       in.logs,
		Overlay:    in.overlay,
		Logger:     in.logger,
	})
	if err != nil {
		return nil, refusal, err
	}
	b.revealGuard = storageincentives.RevealerPair{Main: in.main, Lane: je.Revealer()}
	je.Revealer().StartEarlyReveal()
	if play {
		in.logger.Info("join-early: playing the early-live contract next to the current one until its switch round", "contract", lane.Address, "until_round", lane.UntilRound, "watch_blocks", settings.WatchBlocks, "precedence_rounds", settings.PrecedenceRounds)
	} else {
		in.logger.Info("join-early: revealing and claiming the lane's committed rounds only")
	}
	return je, refusal, nil
}

// setMinWaitBlockTime sets the refused start's floor on the main Revealer
// and on the lane's, when there is one: the pair's SetMinWaitBlockTime.
func setMinWaitBlockTime(main *storageincentives.Revealer, lane *storageincentives.JoinEarly, d time.Duration) {
	if lane == nil {
		main.SetMinWaitBlockTime(d)
		return
	}
	storageincentives.RevealerPair{Main: main, Lane: lane.Revealer()}.SetMinWaitBlockTime(d)
}

// joinEarlyAgentOptions plays the lane in the agent when there is one.
func joinEarlyAgentOptions(lane *storageincentives.JoinEarly) []storageincentives.AgentOption {
	if lane == nil {
		return nil
	}
	return []storageincentives.AgentOption{storageincentives.WithJoinEarly(lane)}
}

// switchPast reports whether the round of the estimated block is at or
// past untilRound, the switch round; false while no block was seen.
func switchPast(block, roundLength, untilRound uint64) bool {
	return block != 0 && roundLength != 0 && block/roundLength >= untilRound
}
