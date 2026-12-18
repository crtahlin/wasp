// Copyright 2023 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20"
	"github.com/ethersphere/bee/v2/pkg/storage"
	storer "github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

const loggerNameNode = "nodestatus"

const (
	redistributionStatusKey = "redistribution_state"
	// joinEarlyStatusKey holds the join-early lane's rounds (#1001). No
	// build without the lane reads or writes it, so an older build can
	// neither misread nor drop the lane's data.
	joinEarlyStatusKey      = "redistribution_join_early_state"
	purgeStaleDataThreshold = 10
)

type RedistributionState struct {
	mtx sync.Mutex

	stateStore     storage.StateStorer
	erc20Service   erc20.Service
	logger         log.Logger
	ethAddress     common.Address
	status         *Status
	currentBalance *big.Int
	txService      transaction.Service

	// The rounds whose sample, and whose commit key, are unchecked (#933):
	// loaded from the store at start, or held when the block order check
	// reported a step back or a forward jump. Data written by this run
	// after the last such report is trusted. Not persisted.
	uncheckedSamples map[uint64]struct{}
	uncheckedKeys    map[uint64]struct{}
	// key is the state-store key of the status.
	key string
	// clock, when not nil, is the state the current block, round and phase
	// are read from: the main state, for the join-early lane's state.
	clock *RedistributionState
	// commitContract, when not nil, is stored with every commit key as
	// RoundData.Contract, and commitChain as RoundData.ChainID: the lane's
	// contract and chain (#1001).
	commitContract *common.Address
	commitChain    *int64
}

// Status provide internal status of the nodes in the redistribution game
type Status struct {
	Phase             PhaseType
	IsFrozen          bool
	IsFullySynced     bool
	Round             uint64
	LastWonRound      uint64
	LastPlayedRound   uint64
	LastFrozenRound   uint64
	LastSelectedRound uint64
	Block             uint64
	Reward            *big.Int
	Fees              *big.Int
	RoundData         map[uint64]RoundData
	SampleDuration    time.Duration
	IsHealthy         bool
	// BlockSeenAt is the wall-clock time (unix seconds) at which Block was
	// read, so the phase can be estimated after a restart while the chain
	// backend is not synced yet.
	BlockSeenAt int64
	// Counts kept across restarts: /metrics is gone by the time a stop
	// knows its outcome.
	StopWaitedForReveal uint64
	RevealMissedOnStop  uint64
	RevealAfterRestart  uint64
}

type RoundData struct {
	CommitKey   []byte
	SampleData  *SampleData
	HasRevealed bool
	// CommitTx is the commit's signed transaction hash, stored before the
	// transaction is sent; zero while not known. It is the newest of
	// CommitTxs.
	CommitTx common.Hash
	// CommitTxs lists every commit transaction hash sent in the round, the
	// first send and each replacement, oldest first, each stored before its
	// broadcast (#845). Empty in data stored by an older build, which reads
	// CommitTx only.
	CommitTxs []common.Hash
	// CommitConfirmed is set when the contract answered the commit's gas
	// estimate with AlreadyCommitted(): the node's overlay has a commit in
	// the round, so a reveal is owed (#845).
	CommitConfirmed bool
	// RevealTxs lists every reveal transaction hash sent in the round, each
	// stored before its send.
	RevealTxs []common.Hash
	// RevealSentBlock is the block at which the newest of RevealTxs was
	// listed.
	RevealSentBlock uint64
	// CommitAnchor is the Anchor1 of the sample the commit was made with,
	// stored in the commit key's synced write (#933). Nil in data stored
	// by an older build.
	CommitAnchor []byte `json:",omitempty"`
	// Contract is the contract a join-early lane commit of the round went
	// to, written in the same synced write as the commit key. Never set in
	// redistribution_state, which stays byte-identical (#1001).
	Contract *common.Address `json:"Contract,omitempty"`
	// ChainID is the chain of that commit, written in the same synced
	// write; an owed lane reveal is sent only on it (#1001).
	ChainID *int64 `json:"ChainID,omitempty"`
}

type SampleData struct {
	Anchor1            []byte
	ReserveSampleItems []storer.SampleItem
	ReserveSampleHash  swarm.Address
	StorageRadius      uint8
}

func NewStatus() *Status {
	return &Status{
		Reward:    big.NewInt(0),
		Fees:      big.NewInt(0),
		RoundData: make(map[uint64]RoundData),
	}
}

func NewRedistributionState(logger log.Logger, ethAddress common.Address, stateStore storage.StateStorer, erc20Service erc20.Service, contract transaction.Service) (*RedistributionState, error) {
	s := &RedistributionState{
		ethAddress:     ethAddress,
		stateStore:     stateStore,
		erc20Service:   erc20Service,
		logger:         logger.WithName(loggerNameNode).Register(),
		currentBalance: big.NewInt(0),
		txService:      contract,
		status:         NewStatus(),
		key:            redistributionStatusKey,
	}

	status, err := s.Status()
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		status = NewStatus()
	}

	s.status = status
	s.uncheckedSamples = make(map[uint64]struct{})
	s.uncheckedKeys = make(map[uint64]struct{})
	s.markUncheckedLocked()
	return s, nil
}

// markUnchecked adds every round that holds a sample or a commit key to the
// unchecked sets (#933): the block order check reported a step back or a
// forward jump, so data written before it may belong to another history.
func (r *RedistributionState) markUnchecked() {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.markUncheckedLocked()
}

func (r *RedistributionState) markUncheckedLocked() {
	for round, rd := range r.status.RoundData {
		if rd.SampleData != nil {
			r.uncheckedSamples[round] = struct{}{}
		}
		if rd.CommitKey != nil {
			r.uncheckedKeys[round] = struct{}{}
		}
	}
}

// sampleUnchecked reports whether the round's sample is unchecked.
func (r *RedistributionState) sampleUnchecked(round uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	_, ok := r.uncheckedSamples[round]
	return ok
}

// keyUnchecked reports whether the round's commit key is unchecked.
func (r *RedistributionState) keyUnchecked(round uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	_, ok := r.uncheckedKeys[round]
	return ok
}

// trustKey marks the round's commit key as checked: its anchor matched
// the contract's, or the contract reported a commit by this overlay in
// the round (#933).
func (r *RedistributionState) trustKey(round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	delete(r.uncheckedKeys, round)
}

// CommitAnchor returns the anchor stored with the round's commit key; nil
// when there is none.
func (r *RedistributionState) CommitAnchor(round uint64) []byte {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.status.RoundData[round].CommitAnchor
}

// clearSample removes the round's sample, and nothing else of the round,
// with a synced write (#933).
func (r *RedistributionState) clearSample(round uint64) error {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	rd, ok := r.status.RoundData[round]
	if !ok || rd.SampleData == nil {
		return nil
	}
	prev := rd
	rd.SampleData = nil
	r.status.RoundData[round] = rd
	if err := r.saveSync(); err != nil {
		r.status.RoundData[round] = prev
		return err
	}
	delete(r.uncheckedSamples, round)
	return nil
}

// deleteRound removes the round's whole entry with a synced write (#933).
func (r *RedistributionState) deleteRound(round uint64) error {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	prev, ok := r.status.RoundData[round]
	if !ok {
		return nil
	}
	delete(r.status.RoundData, round)
	if err := r.saveSync(); err != nil {
		r.status.RoundData[round] = prev
		return err
	}
	delete(r.uncheckedSamples, round)
	delete(r.uncheckedKeys, round)
	return nil
}

// NewJoinEarlyState is the join-early lane's state (#1001): its rounds
// under their own key, its current block, round and phase read from main,
// and contract stored with every commit key.
func NewJoinEarlyState(main *RedistributionState, contract common.Address, chainID int64) (*RedistributionState, error) {
	var cp *common.Address
	if contract != (common.Address{}) {
		c := contract
		cp = &c
	}
	s := &RedistributionState{
		ethAddress:     main.ethAddress,
		stateStore:     main.stateStore,
		erc20Service:   main.erc20Service,
		logger:         main.logger,
		currentBalance: big.NewInt(0),
		txService:      main.txService,
		status:         NewStatus(),
		key:            joinEarlyStatusKey,
		clock:          main,
		commitContract: cp,
		commitChain:    &chainID,
	}
	status, err := s.Status()
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		status = NewStatus()
	}
	s.status = status
	// a lane sample or key from before this start is unchecked (#933)
	s.uncheckedSamples = make(map[uint64]struct{})
	s.uncheckedKeys = make(map[uint64]struct{})
	s.markUncheckedLocked()
	return s, nil
}

// JoinEarlyRound is a lane round that still needs the lane at a start: a
// reveal still owed, or a revealed round whose claim phase is still open.
type JoinEarlyRound struct {
	Round    uint64
	Revealed bool
	// ChainID is the chain the commit was made on; nil when not stored.
	ChainID *int64
}

// JoinEarlyLiveRounds returns the lane rounds that still need the lane at
// block, with rounds of length l (#1001): a round with a commit key and no
// reveal whose reveal phase has not ended (the deadline OwedAtStart and
// stillOwed use), and a revealed round whose claim phase has not ended.
// With block 0 (not known) or l 0 every round with a commit key counts.
func JoinEarlyLiveRounds(store storage.StateStorer, block, l uint64) ([]JoinEarlyRound, error) {
	status := NewStatus()
	if err := store.Get(joinEarlyStatusKey, status); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var out []JoinEarlyRound
	for round, rd := range status.RoundData {
		if rd.CommitKey == nil {
			continue
		}
		if block != 0 && l != 0 {
			_, claimStart := phaseOffsets(l)
			end := round*l + claimStart
			if rd.HasRevealed {
				end = (round + 1) * l
			}
			if block >= end {
				continue
			}
		}
		out = append(out, JoinEarlyRound{Round: round, Revealed: rd.HasRevealed, ChainID: rd.ChainID})
	}
	slices.SortFunc(out, func(a, b JoinEarlyRound) int {
		switch {
		case a.Round < b.Round:
			return -1
		case a.Round > b.Round:
			return 1
		}
		return 0
	})
	return out, nil
}

// HasJoinEarlyRounds reports whether the join-early lane's key holds a
// round with a commit key, revealed or not (#1001).
func HasJoinEarlyRounds(store storage.StateStorer) (bool, error) {
	rounds, err := JoinEarlyLiveRounds(store, 0, 0)
	return len(rounds) > 0, err
}

// HasJoinEarlyOwed reports whether the join-early lane's key holds a round
// with a commit key and no reveal, whatever its deadline (#1001).
func HasJoinEarlyOwed(store storage.StateStorer) (bool, error) {
	status := NewStatus()
	if err := store.Get(joinEarlyStatusKey, status); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	for _, rd := range status.RoundData {
		if rd.CommitKey != nil && !rd.HasRevealed {
			return true, nil
		}
	}
	return false, nil
}

// LastBlock returns the last block read and when it was read.
func (r *RedistributionState) LastBlock() (uint64, time.Time) {
	return r.lastBlock()
}

// Status returns the node status
func (r *RedistributionState) Status() (*Status, error) {
	status := NewStatus()
	if err := r.stateStore.Get(r.key, status); err != nil {
		return nil, err
	}
	return status, nil
}

func (r *RedistributionState) save() {
	err := r.stateStore.Put(r.key, r.status)
	if err != nil {
		r.logger.Error(err, "saving redistribution status")
	}
}

// saveSync writes the status with a synced write and returns its error.
func (r *RedistributionState) saveSync() error {
	return r.stateStore.PutSync(r.key, r.status)
}

// SetERC20Service sets the token service, which the node creates after the
// state (it needs the chain sync wait).
func (r *RedistributionState) SetERC20Service(erc20Service erc20.Service) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.erc20Service = erc20Service
}

func (r *RedistributionState) SetCurrentBlock(block uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.Block = block
	r.status.BlockSeenAt = time.Now().Unix()
	r.save()
}

// lastBlock returns the last block read and when it was read.
func (r *RedistributionState) lastBlock() (uint64, time.Time) {
	if r.clock != nil {
		return r.clock.lastBlock()
	}
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.status.Block, time.Unix(r.status.BlockSeenAt, 0)
}

func (r *RedistributionState) SetCurrentEvent(phase PhaseType, round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.Phase = phase
	r.status.Round = round
	r.save()
}

func (r *RedistributionState) IsFrozen() bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	return r.status.IsFrozen
}

func (r *RedistributionState) SetFrozen(isFrozen bool, round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if isFrozen && !r.status.IsFrozen { // record fronzen round if not set already
		r.status.LastFrozenRound = round
	}
	r.status.IsFrozen = isFrozen
	r.save()
}

func (r *RedistributionState) SetLastWonRound(round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.LastWonRound = round
	r.save()
}

func (r *RedistributionState) IsFullySynced() bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	return r.status.IsFullySynced
}

func (r *RedistributionState) SetFullySynced(isSynced bool) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.IsFullySynced = isSynced
	r.save()
}

func (r *RedistributionState) SetLastPlayedRound(round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.LastPlayedRound = round
	r.save()
}

func (r *RedistributionState) SetLastSelectedRound(round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.LastSelectedRound = round
	r.save()
}

// AddFee sets the internal node status
func (r *RedistributionState) AddFee(ctx context.Context, txHash common.Hash) {
	fee, err := r.txService.TransactionFee(ctx, txHash)
	if err != nil {
		return
	}

	r.mtx.Lock()
	defer r.mtx.Unlock()

	r.status.Fees.Add(r.status.Fees, fee)
	r.save()
}

// CalculateWinnerReward calculates the reward for the winner
func (r *RedistributionState) CalculateWinnerReward(ctx context.Context) error {
	currentBalance, err := r.erc20Service.BalanceOf(ctx, r.ethAddress)
	if err != nil {
		r.logger.Debug("error getting balance", "error", err)
		return err
	}

	r.mtx.Lock()
	defer r.mtx.Unlock()

	r.status.Reward.Add(r.status.Reward, currentBalance.Sub(currentBalance, r.currentBalance))
	r.save()

	return nil
}

func (r *RedistributionState) SetBalance(ctx context.Context) error {
	// get current balance
	currentBalance, err := r.erc20Service.BalanceOf(ctx, r.ethAddress)
	if err != nil {
		r.logger.Debug("error getting balance", "error", err)
		return err
	}

	r.mtx.Lock()
	defer r.mtx.Unlock()

	r.currentBalance.Set(currentBalance)
	r.save()

	return nil
}

func (r *RedistributionState) SampleData(round uint64) (SampleData, bool) {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	rd, ok := r.status.RoundData[round]
	if !ok || rd.SampleData == nil {
		return SampleData{}, false
	}

	return *rd.SampleData, true
}

func (r *RedistributionState) SetSampleData(round uint64, sd SampleData, dur time.Duration) {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	rd := r.status.RoundData[round]
	rd.SampleData = &sd
	r.status.RoundData[round] = rd
	r.status.SampleDuration = dur
	delete(r.uncheckedSamples, round)

	r.save()
}

func (r *RedistributionState) CommitKey(round uint64) ([]byte, bool) {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	rd, ok := r.status.RoundData[round]
	if !ok || rd.CommitKey == nil {
		return nil, false
	}

	return rd.CommitKey, true
}

// SetCommitKey stores the round's commit key with a synced write. On error
// nothing is changed and the commit must not be sent.
func (r *RedistributionState) SetCommitKey(round uint64, commitKey []byte) error {
	return r.setCommitKey(round, commitKey, nil)
}

// setCommitKey is SetCommitKey with the anchor of the sample the commit is
// made with, stored in the same synced write (#933).
func (r *RedistributionState) setCommitKey(round uint64, commitKey, anchor []byte) error {
	if err := r.updateRoundSync(round, func(rd *RoundData) {
		rd.CommitKey = commitKey
		rd.CommitTx = common.Hash{}
		rd.CommitTxs = nil
		rd.CommitConfirmed = false
		rd.CommitAnchor = anchor
		if r.commitContract != nil {
			c := *r.commitContract
			rd.Contract = &c
		}
		if r.commitChain != nil {
			id := *r.commitChain
			rd.ChainID = &id
		}
	}); err != nil {
		return err
	}
	r.trustKey(round)
	return nil
}

// roundContract returns the contract stored with the round's commit key
// by the join-early lane; nil when none was stored.
func (r *RedistributionState) roundContract(round uint64) *common.Address {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	c := r.status.RoundData[round].Contract
	if c == nil {
		return nil
	}
	cc := *c
	return &cc
}

// SetCommitTx lists the commit's signed hash with a synced write, before
// its broadcast: CommitTx becomes it, and it is appended to CommitTxs.
func (r *RedistributionState) SetCommitTx(round uint64, txHash common.Hash) error {
	return r.updateRoundSync(round, func(rd *RoundData) {
		rd.CommitTx = txHash
		rd.CommitTxs = append(append([]common.Hash(nil), rd.CommitTxs...), txHash)
	})
}

// SetCommitConfirmed records with a synced write that the contract
// answered the round's commit with AlreadyCommitted().
func (r *RedistributionState) SetCommitConfirmed(round uint64) error {
	return r.updateRoundSync(round, func(rd *RoundData) {
		rd.CommitConfirmed = true
	})
}

// CommitConfirmed reports whether the contract confirmed the round's
// commit (SetCommitConfirmed).
func (r *RedistributionState) CommitConfirmed(round uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.status.RoundData[round].CommitConfirmed
}

// RemoveCommitKey removes the round's commit key and commit hashes: the
// commit was not broadcast, or it reverted, or it was not mined in its
// phase.
func (r *RedistributionState) RemoveCommitKey(round uint64) error {
	if err := r.updateRoundSync(round, func(rd *RoundData) {
		rd.CommitKey = nil
		rd.CommitTx = common.Hash{}
		rd.CommitTxs = nil
		rd.CommitConfirmed = false
		rd.CommitAnchor = nil
	}); err != nil {
		return err
	}
	r.trustKey(round)
	return nil
}

// AddRevealTx lists a reveal hash with a synced write, before its send.
func (r *RedistributionState) AddRevealTx(round uint64, txHash common.Hash, block uint64) error {
	return r.updateRoundSync(round, func(rd *RoundData) {
		rd.RevealTxs = append(append([]common.Hash(nil), rd.RevealTxs...), txHash)
		rd.RevealSentBlock = block
	})
}

// CommitTx returns the commit's signed hash; zero when not known.
func (r *RedistributionState) CommitTx(round uint64) common.Hash {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.status.RoundData[round].CommitTx
}

// CommitTxs returns the round's listed commit hashes, oldest first; for
// data stored by an older build, which kept only the newest, CommitTx
// alone.
func (r *RedistributionState) CommitTxs(round uint64) []common.Hash {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	rd := r.status.RoundData[round]
	if len(rd.CommitTxs) == 0 {
		if rd.CommitTx == (common.Hash{}) {
			return nil
		}
		return []common.Hash{rd.CommitTx}
	}
	return append([]common.Hash(nil), rd.CommitTxs...)
}

// RevealTxs returns the listed reveal hashes, oldest first, and the block
// at which the newest was listed.
func (r *RedistributionState) RevealTxs(round uint64) ([]common.Hash, uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	rd := r.status.RoundData[round]
	return append([]common.Hash(nil), rd.RevealTxs...), rd.RevealSentBlock
}

// updateRoundSync applies f to the round's data and writes the status with
// a synced write; on a write error the change is undone.
func (r *RedistributionState) updateRoundSync(round uint64, f func(*RoundData)) error {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	prev, existed := r.status.RoundData[round]
	rd := prev
	f(&rd)
	r.status.RoundData[round] = rd

	if err := r.saveSync(); err != nil {
		if existed {
			r.status.RoundData[round] = prev
		} else {
			delete(r.status.RoundData, round)
		}
		return err
	}
	return nil
}

// countStop adds to the persisted stop counts.
func (r *RedistributionState) countStop(waited, missed, afterRestart uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.StopWaitedForReveal += waited
	r.status.RevealMissedOnStop += missed
	r.status.RevealAfterRestart += afterRestart
	if err := r.saveSync(); err != nil {
		r.logger.Error(err, "saving redistribution status")
	}
}

// OwedRound returns the newest round with a commit key and no reveal: the
// round a reveal is owed for, if any.
func (r *RedistributionState) OwedRound() (uint64, bool) {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	var (
		owed  uint64
		found bool
	)
	for round, rd := range r.status.RoundData {
		if rd.CommitKey == nil || rd.HasRevealed {
			continue
		}
		if !found || round > owed {
			owed, found = round, true
		}
	}
	return owed, found
}

// roundsOwing returns, oldest first, every round with a commit key and no
// reveal.
func (r *RedistributionState) roundsOwing() []uint64 {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	var rounds []uint64
	for round, rd := range r.status.RoundData {
		if rd.CommitKey != nil && !rd.HasRevealed {
			rounds = append(rounds, round)
		}
	}
	slices.Sort(rounds)
	return rounds
}

func (r *RedistributionState) HasRevealed(round uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	rd := r.status.RoundData[round]
	return rd.HasRevealed
}

func (r *RedistributionState) SetHealthy(isHealthy bool) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.status.IsHealthy = isHealthy
	r.save()
}

func (r *RedistributionState) IsHealthy() bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.status.IsHealthy
}

func (r *RedistributionState) SetHasRevealed(round uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	rd := r.status.RoundData[round]
	rd.HasRevealed = true
	r.status.RoundData[round] = rd

	r.save()
}

func (r *RedistributionState) currentRoundAndPhase() (uint64, PhaseType) {
	if r.clock != nil {
		return r.clock.currentRoundAndPhase()
	}
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.status.Round, r.status.Phase
}

func (r *RedistributionState) currentBlock() uint64 {
	if r.clock != nil {
		return r.clock.currentBlock()
	}
	r.mtx.Lock()
	defer r.mtx.Unlock()

	return r.status.Block
}

// purgeStaleRoundData deletes the data of every round more than
// purgeStaleDataThreshold rounds below the current one. A round that still
// owes a reveal (a commit key and no reveal), and the round before it,
// which holds the sample the reveal needs, are kept while stillOwed
// reports it, so that a forward jump in the round does not delete an owed
// reveal's key (spec section 7, "The purge keeps an owed round"). A nil
// stillOwed keeps nothing.
func (r *RedistributionState) purgeStaleRoundData(stillOwed func(round uint64) bool) {
	var clockRound uint64
	if r.clock != nil {
		clockRound, _ = r.clock.currentRoundAndPhase()
	}

	r.mtx.Lock()
	defer r.mtx.Unlock()

	currentRound := r.status.Round
	if r.clock != nil {
		currentRound = clockRound
	}

	if currentRound <= purgeStaleDataThreshold {
		return
	}

	thresholdRound := currentRound - purgeStaleDataThreshold
	hasChanged := false

	keep := make(map[uint64]struct{})
	if stillOwed != nil {
		for round, rd := range r.status.RoundData {
			if round < thresholdRound && rd.CommitKey != nil && !rd.HasRevealed && stillOwed(round) {
				keep[round] = struct{}{}
				if round > 0 {
					keep[round-1] = struct{}{}
				}
			}
		}
	}

	for round := range r.status.RoundData {
		if _, kept := keep[round]; kept {
			continue
		}
		if round < thresholdRound {
			delete(r.status.RoundData, round)
			hasChanged = true
		}
	}

	if hasChanged {
		r.save()
	}
}
