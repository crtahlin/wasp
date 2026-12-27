// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"resenje.org/singleflight"
)

const (
	// syncMaxDelay is how far the chain backend's latest block may lag
	// the wall clock for the backend to count as synced; the node's chain
	// sync wait uses the same bound (pkg/node/chain.go).
	syncMaxDelay = time.Minute

	// revealReplaceAfterBlocks is how many blocks after it was listed a
	// reveal that is still pending, or not found, is replaced with raised
	// fees instead of waited for or rebroadcast unchanged.
	revealReplaceAfterBlocks = 6

	// revealStepBlocks bounds each reveal step, receipt wait included, so
	// the reveal loop looks at a pending reveal again within the reveal
	// phase and can replace it with raised fees (#793). Before, the first
	// step waited for its receipt until the claim phase.
	revealStepBlocks = 3

	// revealFeeHeadroomBlocks is how many full blocks of rising base fee
	// a pending reveal's fee cap must still cover; below that it is
	// replaced. A full block raises the base fee by at most 1/8.
	revealFeeHeadroomBlocks = 3

	// revealLateWarnBlocks is how many blocks before the claim phase a
	// reveal that is listed but not mined is logged at warning level.
	revealLateWarnBlocks = 3

	// commitSettleBlocks is how many blocks past the start of the reveal
	// phase the backend's head must be before a "pending", "not found" or
	// "cancelled" commit counts as not mined in the commit phase. The
	// contract accepts commits only in the commit phase, so a commit that
	// a head this far into the reveal phase does not have mined never
	// landed in it; a lagging head is checked again at the next block.
	// The answer must also hold at two different settled heads, and the
	// node's nonce at the last block the contract accepts a commit in
	// must show the commit's nonce unused, because the commit's status
	// and the head come from separate calls, which can reach different
	// chain nodes.
	commitSettleBlocks = 2

	// lastCommitBlockOffset is how many blocks before the reveal phase
	// the last block is in which the contract accepts a commit:
	// Redistribution.commit reverts with PhaseLastBlock() in the commit
	// phase's last block, so a commit succeeds only up to the block
	// before it (phase block 36 of 0 to 37) (#845).
	lastCommitBlockOffset = 2

	// revealLastChanceBlocks is how many blocks before the claim phase a
	// reveal whose gas estimate keeps reverting is sent once with the
	// fallback gas limit, so that a wrong answer from an endpoint cannot
	// cause a freeze (#851).
	revealLastChanceBlocks = 4

	// stopWaitMargin is added to WaitBudget to bound the stop wait, so a
	// wait whose block number reads keep failing still ends.
	stopWaitMargin = 30 * time.Second
)

var (
	errCommitRefused    = errors.New("node is stopping, commit refused")
	errAlreadyCommitted = errors.New("already committed in this round")
	// errRoundLengthUnknown: auto has not learned the round length, so a
	// commit could not be revealed after a restart (spec section 5.3).
	errRoundLengthUnknown = errors.New("round length not known yet")
	errRevealReverted     = errors.New("reveal reverted")
)

// RevealBackend is the part of the chain backend the Revealer reads.
type RevealBackend interface {
	BlockNumber(context.Context) (uint64, error)
	HeaderByNumber(context.Context, *big.Int) (*types.Header, error)
	// NonceAt returns the account's nonce at the given block: the number
	// of its transactions mined up to and including that block.
	NonceAt(ctx context.Context, account common.Address, blockNumber *big.Int) (uint64, error)
}

// RevealGuard lets a stop wait for a pending reveal.
type RevealGuard interface {
	// Pending reports a round with a stored commit key, or a commit in
	// progress, whose reveal has not been sent and whose reveal phase
	// has not ended at the last block seen; deadlineBlock is the first
	// block of the round's claim phase.
	Pending() (round, deadlineBlock uint64, ok bool)
	// Wait sends the pending reveal as soon as the reveal phase opens,
	// retrying every block, and returns once it is mined, the claim phase
	// starts, or ctx is done.
	Wait(ctx context.Context) error
}

// Revealer owns the node's storage-lottery reveals: the agent's reveal
// phase, the stop wait and the early reveal after a restart all go through
// it, so a round is revealed once. It also gates commits, so that a stop
// either refuses a commit or sees it in Pending.
type Revealer struct {
	state *RedistributionState
	// contracts are the redistribution contract versions (#947): a commit
	// of round r goes to ForRound(r), a reveal to the contract its commit
	// went to (revealContract).
	contracts redistribution.Contracts
	txService transaction.Service
	backend   RevealBackend
	blockTime func() time.Duration
	// stepBlockTime, if not nil, is the block time the steps of a lottery
	// transaction use instead of blockTime (SetStepBlockTime). Set before
	// the revealer runs.
	stepBlockTime func() time.Duration
	// roundLength is the round length in use: fixed, or a round
	// tracker's (UseRoundTracker), 0 while auto has not learned one. With
	// more than one round length it is epoch 0's (#1026).
	roundLength func() uint64
	// schedule is the round schedule in use: one epoch of the fixed
	// length, or a round tracker's (#1026).
	schedule func() config.Schedule
	logger   log.Logger

	// cancelAtRemaining is storage-incentives.reveal-guard.cancel-at-
	// remaining-blocks. Set before the revealer runs.
	cancelAtRemaining uint64

	flight singleflight.Group[uint64, bool]
	// stepMu keeps a step that singleflight has given up on (all its
	// callers left) from overlapping the next one.
	stepMu sync.Mutex

	commitGate   sync.Mutex
	shuttingDown bool
	inProgress   map[uint64]struct{} // rounds with a commit being sent

	// rounds that had a commit key when the node started: a reveal for
	// one of them counts as a reveal after a restart
	startupRounds map[uint64]struct{}

	// startupLength is the round length the startup rounds were committed
	// with: the persisted one, or 152 for a commit by a build before the
	// persisted chain state. 0 means the length in use. Set before the
	// early reveal starts and read-only after.
	startupLength uint64

	// chain is what this node commits with. It is persisted, with a synced
	// write, before a commit whenever it differs from what is stored
	// (chainStored). chainSet: SetChain was called, so a commit needs a
	// round length. Guarded by commitGate.
	chain       ChainState
	chainStored *ChainState
	chainSet    bool

	// minWaitBlockTime is a floor on the block time WaitBudget uses, set
	// when the node stops on a refused start (spec section 12, "The reveal
	// wait after a refusal"); nanoseconds, 0 for none.
	minWaitBlockTime atomic.Int64

	// commitGoneAt is the head at which a round's commit was last seen
	// missing from a settled head; a second such answer at a later head
	// removes the key. Guarded by stepMu.
	commitGoneAt map[uint64]uint64

	// Guarded by stepMu, kept for the current round only (#845, #851):
	// rounds whose late commit a cancellation was tried for; rounds whose
	// last reveal attempt was not sent because its gas estimate reverted;
	// rounds whose last-chance reveal was listed; and the estimate
	// reverts logged per round.
	lateCancelled    map[uint64]struct{}
	estimateReverted map[uint64]struct{}
	lastChanceUsed   map[uint64]struct{}
	revealRevertLog  map[uint64]*revertLog

	earlyCancel context.CancelFunc
	wg          sync.WaitGroup

	// order is the block order check (#912); an inert one until
	// UseBlockOrder.
	order *BlockOrder
	// the reveal across a step back: at most one runs; closed refuses a
	// new one once Close has begun. stepBackCtx ends with Close.
	stepBackMu      sync.Mutex
	stepBackRunning bool
	stepBackClosed  bool
	stepBackCtx     context.Context
	stepBackCancel  context.CancelFunc

	lateMu     sync.Mutex
	lateWarned map[uint64]struct{} // rounds already warned about a late reveal

	// owedLogged: the lines already logged about a reveal owed behind a
	// blocked nonce (#819)
	owedMu     sync.Mutex
	owedLogged map[owedKey]struct{}

	metrics revealerMetrics
	// firstBlockOn is storage-incentives-first-block-reveal: send the
	// reveal at the last block of the commit phase (wasp #1060).
	firstBlockOn bool

	// revealTarget, when not nil, gives the contract a round's reveal goes
	// to: the join-early drain's routing (#1008). Set before
	// the revealer runs. Without it the main play's owed-reveal rule
	// applies (roundAddress).
	revealTarget func(round uint64) redistribution.Contract
}

var _ RevealGuard = (*Revealer)(nil)

// NewRevealer builds the node's Revealer on the shared state.
func NewRevealer(
	state *RedistributionState,
	contracts redistribution.Contracts,
	txService transaction.Service,
	backend RevealBackend,
	blockTime func() time.Duration,
	blocksPerRound uint64,
	logger log.Logger,
) *Revealer {
	fixed := blocksPerRound
	r := &Revealer{
		state:             state,
		contracts:         contracts,
		txService:         txService,
		backend:           backend,
		blockTime:         blockTime,
		roundLength:       func() uint64 { return fixed },
		schedule:          func() config.Schedule { return config.OneEpoch(fixed) },
		cancelAtRemaining: DefaultCancelAtRemainingBlocks,
		logger:            logger.WithName(loggerName).Register(),
		inProgress:        make(map[uint64]struct{}),
		startupRounds:     make(map[uint64]struct{}),
		commitGoneAt:      make(map[uint64]uint64),
		lateCancelled:     make(map[uint64]struct{}),
		estimateReverted:  make(map[uint64]struct{}),
		lastChanceUsed:    make(map[uint64]struct{}),
		revealRevertLog:   make(map[uint64]*revertLog),
		lateWarned:        make(map[uint64]struct{}),
		owedLogged:        make(map[owedKey]struct{}),
		metrics:           newRevealerMetrics(),
		earlyCancel:       func() {},
		order:             inertBlockOrder(),
	}
	r.stepBackCtx, r.stepBackCancel = context.WithCancel(context.Background())

	state.mtx.Lock()
	for round, rd := range state.status.RoundData {
		if rd.CommitKey != nil && !rd.HasRevealed {
			r.startupRounds[round] = struct{}{}
		}
	}
	state.mtx.Unlock()

	return r
}

// NewSibling builds a Revealer on another state and contract that shares
// r's transaction service, backend, block times, round length, block order,
// startup round length and cancel threshold: the join-early drain's (#1008).
// The sibling never records the chain state (SetChain is not called), so
// redistribution_chain keeps the main play's values. Call it after r is
// set up and before either runs.
func (r *Revealer) NewSibling(state *RedistributionState, contract redistribution.Contract, logger log.Logger) *Revealer {
	s := NewRevealer(state, redistribution.Single(contract), r.txService, r.backend, r.blockTime, 0, logger)
	s.roundLength = r.roundLength
	s.schedule = r.schedule
	s.stepBlockTime = r.stepBlockTime
	s.startupLength = r.startupLength
	s.cancelAtRemaining = r.cancelAtRemaining
	s.order = r.order
	return s
}

// SetRevealTarget sets the function that gives the contract a round's
// reveal goes to (#1001). Call it before the revealer runs.
func (r *Revealer) SetRevealTarget(f func(round uint64) redistribution.Contract) {
	r.revealTarget = f
}

// roundAddress is the contract a round's commit went to, which its
// reveal, winner check and claim go to: the owed-reveal rule of the #945
// spec, section 2 (#947).
//  1. The target of the round's newest stored commit transaction
//     (CommitTx), listed or not: exact for every commit by v0.1.6-rc.1 or
//     later, including one made by another build or before a restart into
//     or out of the removed redistribution-use-new-contract (#1001).
//  2. Without CommitTx and without CommitConfirmed, version 0: such a key
//     was stored either by a build before v0.1.6-rc.1, which knows only
//     version 0, or by a commit that stopped before its broadcast, whose
//     reveal can at worst revert.
//  3. When CommitTx is set but its stored transaction cannot be read, or
//     CommitConfirmed is set, the contract the persisted chain record
//     names, which recordChain writes before every commit; without a
//     record, ForRound(round) when CommitConfirmed, else version 0.
func (r *Revealer) roundAddress(round uint64) common.Address {
	confirmed := r.state.CommitConfirmed(round)
	if tx := r.state.CommitTx(round); tx != (common.Hash{}) {
		if st, err := r.txService.StoredTransaction(tx); err == nil && st.To != nil {
			return *st.To
		}
	} else if !confirmed {
		return r.contracts.Version0()
	}
	if cs, ok, err := LoadChainState(r.state.stateStore); err == nil && ok && cs.RedistributionAddress != (common.Address{}) {
		return cs.RedistributionAddress
	}
	if confirmed {
		return r.contracts.AddressForRoundIn(r.storedEpoch(round), round)
	}
	return r.contracts.Version0()
}

// storedEpoch is the epoch of a stored round: 0 without a RoundLength,
// otherwise the epoch its first block is in (#1026).
func (r *Revealer) storedEpoch(round uint64) int {
	l := r.state.roundLength(round)
	if l == 0 {
		return 0
	}
	e, _, _ := r.schedule().At(round * l)
	return e
}

// prevRound is the round before a stored round, which holds the sample its
// commit was made with: round - 1 in epoch 0, and at the first round of a
// later epoch the last round of the epoch before (#1026). With epoch 0's
// length not known, the length the node commits with in epoch 0 or the
// startup length places it.
func (r *Revealer) prevRound(round uint64) (uint64, bool) {
	e := r.storedEpoch(round)
	if e == 0 {
		if round == 0 {
			return 0, false
		}
		return round - 1, true
	}
	s := r.schedule()
	if s.Length(0) == 0 {
		s = s.WithLength0(r.length0Fallback())
	}
	_, p, ok := s.Prev(e, round)
	return p, ok
}

// length0Fallback is epoch 0's length when the schedule does not know it:
// the startup length, else the length of the chain state the node commits
// with; 0 when neither is set.
func (r *Revealer) length0Fallback() uint64 {
	if r.startupLength != 0 {
		return r.startupLength
	}
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	return r.chain.RoundLength
}

// revealContract is the contract the round's reveal goes to: the
// join-early drain's routing when set (#1008), otherwise the contract of
// the round's commit (roundAddress).
func (r *Revealer) revealContract(round uint64) redistribution.Contract {
	if r.revealTarget != nil {
		return r.revealTarget(round)
	}
	return r.contracts.ForAddress(r.roundAddress(round))
}

// State returns the shared redistribution state.
func (r *Revealer) State() *RedistributionState {
	return r.state
}

// SetStartupRoundLength sets the round length the rounds committed before
// this start were committed with (spec section 5.3): they are revealed with
// it, whatever the configured length. Call it before StartEarlyReveal.
func (r *Revealer) SetStartupRoundLength(length uint64) {
	r.startupLength = length
}

// SetChain sets the round length, chain and contract this node commits
// with; beginCommit persists them before a commit (spec section 5.3). A
// round length of 0 (auto, not learned yet) refuses every commit until
// SetChainRoundLength sets one.
func (r *Revealer) SetChain(cs ChainState) {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	r.chain = cs
	r.chainSet = true
}

// SetChainRoundLength sets the round length this node commits with, once
// it is learned (auto, spec section 5.3).
func (r *Revealer) SetChainRoundLength(length uint64) {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	r.chain.RoundLength = length
}

// ConfirmChain records the block of a check that confirmed the round
// length. The persisted chain state gets it, with a synced write, only
// when it holds the length, chain and contract this node commits with, so
// nothing is persisted before the first commit (spec section 5.3).
func (r *Revealer) ConfirmChain(block uint64) {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	if !r.chainSet || r.chain.RoundLength == 0 || block <= r.chain.ConfirmedAtBlock {
		return
	}
	r.chain.ConfirmedAtBlock = block
	if r.chainStored == nil {
		stored, ok, err := LoadChainState(r.state.stateStore)
		if err != nil || !ok {
			return
		}
		r.chainStored = &stored
	}
	if !r.chainStored.sameCommitValues(r.chain) || r.chainStored.ConfirmedAtBlock >= block {
		return
	}
	if err := saveChainStateSync(r.state.stateStore, r.chain); err != nil {
		r.logger.Debug("recording the round length's confirmation block", "error", err)
		return
	}
	cs := r.chain
	r.chainStored = &cs
}

// CommittingWith returns the round length, chain and contract the node
// commits with, and the block that last confirmed the length.
func (r *Revealer) CommittingWith() ChainState {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	return r.chain
}

// UseRoundTracker makes the revealer take the round length and the round
// schedule from the tracker, the ones the agent plays with.
func (r *Revealer) UseRoundTracker(t *RoundTracker) {
	r.roundLength = t.Length
	r.schedule = t.Schedule
}

// UseBlockOrder makes the revealer and the agent follow the block order
// check (#912): the heads the revealer reads go to it, and a step back
// starts the reveal across it. A step back or a forward jump also makes
// every stored sample and commit key unchecked (#933). Call it before the
// revealer runs.
func (r *Revealer) UseBlockOrder(b *BlockOrder) {
	r.order = b
	b.setOnStepBack(r.startStepBackReveal)
	b.setOnStepBack(r.state.markUnchecked)
	b.setOnJump(r.state.markUnchecked)
}

// BlockOrder returns the block order check in use.
func (r *Revealer) BlockOrder() *BlockOrder {
	return r.order
}

// ObserveHead passes a real head read elsewhere, such as by the round
// tracker, to the block order check.
func (r *Revealer) ObserveHead(head uint64) {
	r.order.Observe(head)
}

// SetCancelAtRemainingBlocks sets how many blocks of the reveal phase may
// be left at most when the reveal guard cancels a blocker in front of an
// owed reveal (storage-incentives.reveal-guard.cancel-at-remaining-blocks).
// Call it before the revealer runs.
func (r *Revealer) SetCancelAtRemainingBlocks(n uint64) {
	r.cancelAtRemaining = n
}

// SetMinWaitBlockTime sets a floor on the block time the reveal wait is
// bounded with, for a node that stops on a refused start whose configured
// block time may be the refused or a too short one (spec section 12).
func (r *Revealer) SetMinWaitBlockTime(d time.Duration) {
	r.minWaitBlockTime.Store(int64(d))
}

// OwedAtStart returns the newest round that had a commit key and no
// reveal when the node started, and the last block a reveal for it can be
// mined in.
func (r *Revealer) OwedAtStart() (round, lastBlock uint64, ok bool) {
	for sr := range r.startupRounds {
		if r.state.HasRevealed(sr) {
			continue
		}
		// the newest by first block: round numbers fall when the round
		// length rises (#1026)
		if !ok || r.firstBlock(sr) > r.firstBlock(round) {
			round, ok = sr, true
		}
	}
	if !ok {
		return 0, 0, false
	}
	cs := r.claimStart(round)
	if cs == 0 {
		return 0, 0, false
	}
	return round, cs - 1, true
}

// length returns the round length of a round: the length stored with a
// round of an epoch other than 0 (#1026); for a round of epoch 0 the
// startup length when it was committed before this start, epoch 0's
// length in use otherwise, 0 when auto has not learned one.
func (r *Revealer) length(round uint64) uint64 {
	if l := r.state.roundLength(round); l != 0 {
		return l
	}
	cur := r.roundLength()
	if r.startupLength != 0 && r.startupLength != cur {
		if _, ok := r.startupRounds[round]; ok {
			return r.startupLength
		}
	}
	return cur
}

// roundAt returns the round a block is in: a startup round under its own
// length while its reveal phase can still be open, otherwise the round of
// the round schedule in use (#1026). false: no length is known for the
// block.
func (r *Revealer) roundAt(block uint64) (uint64, bool) {
	cur := r.roundLength()
	if r.startupLength != 0 && r.startupLength != cur {
		sr := block / r.startupLength
		if _, ok := r.startupRounds[sr]; ok && r.state.roundLength(sr) == 0 && block < r.claimStart(sr) {
			return sr, true
		}
	}
	_, round, ok := r.schedule().At(block)
	return round, ok
}

// firstBlock is the first block of a round, with its own length.
func (r *Revealer) firstBlock(round uint64) uint64 {
	return round * r.length(round)
}

// revealStart is the first block of a round's reveal phase.
func (r *Revealer) revealStart(round uint64) uint64 {
	l := r.length(round)
	if l == 0 {
		return 0
	}
	offset, _ := phaseOffsets(l)
	return round*l + offset
}

// claimStart is the first block of a round's claim phase.
func (r *Revealer) claimStart(round uint64) uint64 {
	l := r.length(round)
	if l == 0 {
		return 0
	}
	_, offset := phaseOffsets(l)
	return round*l + offset
}

// claimEnd is the first block after a round's claim phase.
func (r *Revealer) claimEnd(round uint64) uint64 {
	return (round + 1) * r.length(round)
}

// recordChain persists the chain state before a commit of round of the
// epoch when it differs from what is stored, with the address of the
// contract that commit goes to (#947), so the record names the newest
// commit's contract. The caller holds commitGate. Without a chain set
// (SetChain) there is nothing to record; with one and no round length
// (auto, not learned) the commit is refused. An entry that cannot be read
// counts as none and is overwritten, as the node ignored it at start. The
// record's round length stays epoch 0's: a round of a later epoch is
// stored with its own (#1026).
func (r *Revealer) recordChain(epoch int, round uint64) error {
	if !r.chainSet {
		return nil
	}
	if addr := r.contracts.AddressForRoundIn(epoch, round); addr != (common.Address{}) {
		r.chain.RedistributionAddress = addr
	}
	if r.chain.RoundLength == 0 {
		return errRoundLengthUnknown
	}
	if r.chainStored == nil {
		stored, ok, err := LoadChainState(r.state.stateStore)
		if err != nil && !errors.Is(err, ErrChainStateUnreadable) {
			return err
		}
		if ok {
			r.chainStored = &stored
		}
	}
	if r.chainStored != nil && r.chainStored.sameCommitValues(r.chain) {
		return nil
	}
	if err := saveChainStateSync(r.state.stateStore, r.chain); err != nil {
		return err
	}
	cs := r.chain
	r.chainStored = &cs
	return nil
}

// beginCommit stores the commit key, with the anchor of the sample the
// commit is made with (#933), before the commit is sent and marks the
// round's commit in progress, unless the node is stopping or the round
// already has a key. It commits a round of epoch 0.
func (r *Revealer) beginCommit(round uint64, key, anchor []byte) error {
	return r.beginCommitIn(0, round, r.roundLength(), key, anchor)
}

// beginCommitIn is beginCommit for round of the epoch, of length l, whose
// length is stored with its key for an epoch other than 0 (#1026). A
// round number held by a round of another epoch with a key is refused
// (errRoundCollision).
func (r *Revealer) beginCommitIn(epoch int, round, l uint64, key, anchor []byte) error {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()

	if r.shuttingDown {
		return errCommitRefused
	}
	if r.state.collides(epoch, round, l) {
		return errRoundCollision
	}
	if _, exists := r.state.CommitKey(round); exists {
		return errAlreadyCommitted
	}
	// The round length, chain and contract are persisted before the commit
	// key: a commit is made only when the early reveal after a restart will
	// know what it was made with (spec section 5.3).
	if err := r.recordChain(epoch, round); err != nil {
		return fmt.Errorf("not committing: %w", err)
	}
	if err := r.state.setCommitKeyIn(epoch, round, l, key, anchor); err != nil {
		return fmt.Errorf("storing commit key: %w", err)
	}
	r.inProgress[round] = struct{}{}
	return nil
}

// staleKeyOutcome is what checkStaleKey found for a commit key whose
// stored anchor differs from the contract's for its round (#933).
type staleKeyOutcome int

const (
	// staleKeyKept: the key stays and stays unchecked; the round is
	// skipped as before.
	staleKeyKept staleKeyOutcome = iota
	// staleKeyPending: one of the key's commit transactions is pending or
	// mined, or a lookup failed; the key stays.
	staleKeyPending
	// staleKeyOnChain: the contract reports a commit by this overlay in
	// the round; the key stays and is trusted.
	staleKeyOnChain
	// staleKeyRemoved: no commit of this overlay is on chain in the
	// round; the round's entry was deleted.
	staleKeyRemoved
)

// checkStaleKey settles a commit key whose stored anchor differs from the
// contract's anchor for its round, read in the round's commit phase
// (spec docs/experiments/stale-round-data, section 2). Every listed
// commit transaction is looked up first: pending, mined or a failed lookup
// keeps the key. Then the contract is asked, with a commit estimate,
// whether the overlay has committed in the round: AlreadyCommitted() keeps
// the key and trusts it; a passing estimate deletes the round's whole
// entry, under commitGate, so that no commit of the round is in progress
// then; any other answer keeps the key. The reveal path never calls it.
func (r *Revealer) checkStaleKey(ctx context.Context, round uint64, key []byte) (staleKeyOutcome, error) {
	for _, txHash := range r.state.CommitTxs(round) {
		st, err := r.txService.TransactionStatus(ctx, txHash)
		if err != nil {
			return staleKeyPending, fmt.Errorf("commit %s: %w", txHash, err)
		}
		if st == transaction.TxPending || st == transaction.TxMined {
			return staleKeyPending, nil
		}
	}

	// the contract the round's commit went to is asked (#947, #1001)
	err := r.revealContract(round).EstimateCommit(ctx, round)
	if err != nil {
		if kind, _ := redistribution.EstimateRevert(err); kind == redistribution.RevertCommitted {
			r.state.trustKey(round)
			return staleKeyOnChain, nil
		}
		return staleKeyKept, err
	}

	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	// handleCommit holds commitLock across this call, so through it no
	// commit of the round can start and the key cannot change meanwhile;
	// these rechecks guard any other caller (TestCheckStaleKeyRechecks).
	if _, inProgress := r.inProgress[round]; inProgress {
		return staleKeyKept, nil
	}
	if current, ok := r.state.CommitKey(round); !ok || !bytes.Equal(current, key) {
		return staleKeyKept, nil
	}
	if err := r.state.deleteRound(round); err != nil {
		return staleKeyKept, fmt.Errorf("removing the stale round data: %w", err)
	}
	return staleKeyRemoved, nil
}

// endCommit settles the commit key after the commit's send and receipt
// wait: removed when the commit cannot have been broadcast or reverted,
// kept otherwise.
func (r *Revealer) endCommit(round uint64, err error) {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()

	if err != nil && (errors.Is(err, transaction.ErrNotBroadcast) || errors.Is(err, transaction.ErrTransactionReverted)) {
		if rmErr := r.state.RemoveCommitKey(round); rmErr != nil {
			r.logger.Error(rmErr, "removing commit key", "round", round)
		}
	}
	delete(r.inProgress, round)
}

// BeginShutdown refuses commits from now on.
func (r *Revealer) BeginShutdown() {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	r.shuttingDown = true
}

// Pending implements RevealGuard.
func (r *Revealer) Pending() (round, deadlineBlock uint64, ok bool) {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()

	// across a step back the round is not taken from the stepped-back
	// head (spec section 7)
	if r.order.SteppedBack() {
		return r.owedAcrossStep()
	}

	block, _ := r.state.lastBlock()
	round, known := r.roundAt(block)
	if !known {
		return 0, 0, false
	}
	deadlineBlock = r.claimStart(round)
	if block >= deadlineBlock {
		return 0, 0, false
	}
	_, inProgress := r.inProgress[round]
	_, hasKey := r.state.CommitKey(round)
	if (hasKey || inProgress) && !r.state.HasRevealed(round) {
		return round, deadlineBlock, true
	}
	return 0, 0, false
}

// WaitBudget is how long a pending reveal can still take, from the last
// block seen to the end of its reveal phase; 0 when none is pending.
func (r *Revealer) WaitBudget() time.Duration {
	_, deadline, ok := r.Pending()
	if !ok {
		return 0
	}
	block, _ := r.state.lastBlock()
	if est, ok := r.order.EstimatedBlock(); ok && r.order.SteppedBack() {
		block = est
	}
	bt := r.blockTime()
	if floor := time.Duration(r.minWaitBlockTime.Load()); floor > bt {
		bt = floor
	}
	if block > deadline {
		return bt
	}
	return time.Duration(deadline-block+1) * bt
}

// Wait implements RevealGuard.
func (r *Revealer) Wait(ctx context.Context) error {
	round, deadline, ok := r.Pending()
	if !ok {
		return nil
	}

	// One signal never cancels ctx, so the wait is bounded by the time
	// left in the reveal phase: it ends even if block reads keep failing.
	limit := r.WaitBudget() + stopWaitMargin
	waitCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	// A wait counts only when a block read confirms that the reveal
	// phase has not ended; a failed read still waits, uncounted.
	var waited uint64
	if block, err := r.blockNumber(waitCtx); err == nil {
		if block >= deadline {
			// The estimate says the phase is over. It can run ahead of the
			// chain, so give up only if a real head agrees (spec section
			// 12, "The early reveal checks a real head before giving up").
			head, ok := r.realHead(waitCtx)
			if !ok || head >= deadline {
				return nil
			}
		}
		waited = 1
	}

	r.logger.Warning("stop waits for the storage-lottery reveal", "round", round, "up_to_block", deadline, "at_most", limit)

	revealed := r.revealUntil(waitCtx, round)
	if !revealed && ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		r.logger.Warning("stop: the storage-lottery reveal wait reached its time limit", "round", round, "limit", limit)
	}
	switch {
	case revealed:
		r.logger.Info("stop: storage-lottery reveal mined, stopping", "round", round)
		r.state.countStop(waited, 0, 0)
	case !r.hasCommit(round):
		// the commit was not broadcast, reverted or never landed: no
		// reveal is owed, so none is missed
		r.logger.Info("stop: no storage-lottery commit to reveal, stopping", "round", round)
		r.state.countStop(waited, 0, 0)
	default:
		r.logger.Info("stop: storage-lottery reveal missed, stopping", "round", round)
		r.state.countStop(waited, 1, 0)
	}
	return ctx.Err()
}

// commitInProgress reports whether a commit of the round is being sent.
func (r *Revealer) commitInProgress(round uint64) bool {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	_, inProgress := r.inProgress[round]
	return inProgress
}

// hasCommit reports whether the round has a stored commit key or a commit
// in progress.
func (r *Revealer) hasCommit(round uint64) bool {
	r.commitGate.Lock()
	defer r.commitGate.Unlock()
	_, inProgress := r.inProgress[round]
	_, hasKey := r.state.CommitKey(round)
	return hasKey || inProgress
}

// SetStepBlockTime sets the block time the steps of a reveal, a commit and
// a claim use: each step's deadline and the wait between steps (#556).
// Without it they use the revealer's block time. Call it before the
// revealer runs.
func (r *Revealer) SetStepBlockTime(blockTime func() time.Duration) {
	r.stepBlockTime = blockTime
}

// stepTime is the block time of the lottery transactions' steps.
func (r *Revealer) stepTime() func() time.Duration {
	if r.stepBlockTime != nil {
		return r.stepBlockTime
	}
	return r.blockTime
}

// Close stops the early reveal and waits for it, and for a reveal step
// that singleflight gave up on: its context is cancelled once its last
// caller leaves, so it ends soon, and the transaction service and the
// state store, which close after the Revealer, are not used after Close.
func (r *Revealer) Close() error {
	r.earlyCancel()
	r.stepBackMu.Lock()
	r.stepBackClosed = true
	r.stepBackMu.Unlock()
	r.stepBackCancel()
	r.wg.Wait()
	r.stepMu.Lock()
	defer r.stepMu.Unlock()
	return nil
}

// revealUntil sends the round's reveal once its reveal phase opens and
// retries every block until it is mined, the claim phase starts or ctx is
// done. It reports whether the round is revealed.
func (r *Revealer) revealUntil(ctx context.Context, round uint64) bool {
	// the reveal is mined, the claim phase started or the wait ended:
	// nothing is owed behind a blocked nonce any more (#819)
	defer r.clearOwed()
	phaseSteps{
		backend:   revealBlocks{r},
		blockTime: r.stepTime(),
		logger:    r.logger,
		name:      "reveal",
		round:     round,
		start:     r.revealStart(round),
		end:       r.claimStart(round),
		// the commit's key is gone (not broadcast, reverted, never
		// landed) and no commit is in progress: nothing to reveal
		stop: func() bool { return r.state.HasRevealed(round) || !r.hasCommit(round) },
		step: func(ctx context.Context, _ uint64) (bool, error) { return r.Reveal(ctx, round) },
		after: func(ctx context.Context) {
			r.guardOwedReveal(ctx, round)
			r.warnIfLate(ctx, round)
		},
		realHead: r.stepRealHead,
	}.run(ctx)
	return r.state.HasRevealed(round)
}

// Reveal takes one step towards the round's reveal, at most one at a time
// per round. done is true when nothing more is to be done in the round:
// revealed, nothing to reveal, or a definite failure.
func (r *Revealer) Reveal(ctx context.Context, round uint64) (done bool, err error) {
	done, _, err = r.flight.Do(ctx, round, func(ctx context.Context) (bool, error) {
		return r.revealStep(ctx, round)
	})
	return done, err
}

func (r *Revealer) revealStep(ctx context.Context, round uint64) (bool, error) {
	r.stepMu.Lock()
	defer r.stepMu.Unlock()

	r.forgetRoundsBefore(round)

	if r.state.HasRevealed(round) {
		return true, nil
	}
	key, ok := r.state.CommitKey(round)
	if !ok {
		return true, nil
	}
	// the sample of the round before, by the schedule: at the first round
	// of a new epoch, the last round of the epoch before (#1026)
	prev, hasPrev := r.prevRound(round)
	sample, ok := r.state.SampleData(prev)
	if !hasPrev || !ok {
		return true, errors.New("sample not found in reveal phase")
	}

	block, err := r.blockNumber(ctx)
	if err != nil {
		return false, err
	}

	txs, sentBlock := r.state.RevealTxs(round)

	// any listed reveal mined: done, whichever it is
	if r.listedRevealMined(ctx, round) {
		return true, nil
	}

	listRevealTx := func(txHash common.Hash) error {
		return r.state.AddRevealTx(round, txHash, block)
	}

	if len(txs) > 0 {
		newest := txs[len(txs)-1]
		st, err := r.txService.TransactionStatus(ctx, newest)
		if err != nil {
			return false, err
		}
		aged := block >= sentBlock+revealReplaceAfterBlocks
		switch st {
		case transaction.TxMined:
			r.revealed(ctx, round, newest)
			return true, nil
		case transaction.TxReverted:
			// an older listed reveal can have been mined after the check
			// above; the newest then reverts because the round is revealed
			if r.listedRevealMined(ctx, round) {
				return true, nil
			}
			switch r.revertedWhere(ctx, round, newest) {
			case revertInPhase:
				return true, fmt.Errorf("%w: %s", errRevealReverted, newest)
			case revertUnknown:
				return false, nil
			}
			// a first-block reveal that a reorganisation put into the
			// last commit-phase block: its nonce is used, the round is
			// not over (wasp #1060)
			r.logger.Warning("reveal: a reveal reverted before the reveal phase, sending a new one", "round", round, "tx", newest)
		case transaction.TxPending:
			if !aged && !r.feeAtRisk(ctx, newest) {
				return false, nil
			}
			r.logger.Info("reveal: replacing a pending reveal with raised fees", "round", round, "tx", newest)
			_, err := r.txService.ReplaceTransaction(ctx, newest, listRevealTx)
			return false, err
		case transaction.TxNotFound:
			if !r.synced(ctx) {
				return false, nil
			}
			if aged || r.feeAtRisk(ctx, newest) {
				r.logger.Info("reveal: replacing a lost reveal with raised fees", "round", round, "tx", newest)
				_, err := r.txService.ReplaceTransaction(ctx, newest, listRevealTx)
				return false, err
			}
			r.logger.Info("reveal: rebroadcasting a lost reveal", "round", round, "tx", newest)
			return false, r.txService.RebroadcastTransaction(ctx, newest)
		case transaction.TxCancelled:
			if !r.synced(ctx) {
				return false, nil
			}
			// every listed reveal shares one nonce, apart from one that
			// reverted before the reveal phase, which is skipped: look
			// at all of them before a new reveal, and decide only when
			// every lookup answered (#845, part 4; wasp #1060)
			mined, reverted, failed := r.scanSentReveals(ctx, round, txs)
			switch {
			case mined != (common.Hash{}):
				r.revealed(ctx, round, mined)
				return true, nil
			case failed:
				return false, nil
			case reverted != (common.Hash{}):
				// a reverted listed reveal used the nonce
				return true, fmt.Errorf("%w: %s", errRevealReverted, reverted)
			}
			r.logger.Info("reveal: the reveal's nonce was used by another transaction, sending a new one", "round", round, "tx", newest)
		}
	} else {
		switch check, commitTx, st := r.commitOnChain(ctx, round); check {
		case commitGone:
			r.notOwed(ctx, round, commitTx, st)
			return true, nil
		case commitRecheck:
			r.logger.Debug("reveal: commit not seen by a head close to the reveal phase start; checking again at the next block", "round", round)
			return false, nil
		}
	}

	revealCtx, hook := ctx, transaction.BeforeBroadcastFunc(listRevealTx)
	if r.lastChanceDue(round, block, len(txs) == 0) {
		r.logger.Warning("reveal estimate keeps reverting; sending it once with the fallback gas limit", "round", round, "blocks_left", r.claimStart(round)-block)
		revealCtx = redistribution.WithEstimateRevertFallback(ctx)
		hook = func(txHash common.Hash) error {
			if err := listRevealTx(txHash); err != nil {
				return err
			}
			// listed: the round's one last-chance send is used
			r.lastChanceUsed[round] = struct{}{}
			r.metrics.RevealLastChanceSends.Inc()
			return nil
		}
	}

	txHash, err := r.revealContract(round).Reveal(revealCtx, sample.StorageRadius, sample.ReserveSampleHash.Bytes(), key, hook)
	if errors.Is(err, transaction.ErrEstimateReverted) {
		return r.revealEstimateReverted(ctx, round, err)
	}
	delete(r.estimateReverted, round)
	if err != nil {
		if errors.Is(err, transaction.ErrTransactionReverted) {
			// An earlier listed reveal can have been mined after its
			// status was read; the fresh reveal then reverts because the
			// round is revealed already.
			if r.listedRevealMined(ctx, round) {
				return true, nil
			}
			// reverted before the reveal phase: the next step sends a
			// new reveal; with the receipt unreadable, the next step
			// reads it again (wasp #1060)
			if r.revertedWhere(ctx, round, txHash) != revertInPhase {
				return false, err
			}
			return true, err
		}
		return false, err
	}
	r.revealed(ctx, round, txHash)
	return true, nil
}

// revealEstimateReverted handles a reveal not sent because its gas
// estimate reverted (#851). AlreadyRevealed() means the node's reveal is
// on chain: the round is marked revealed. Any other revert is asked again
// at the next block, with part 1's commit check first; the reveal loop
// never ends on a revert, because a missed reveal freezes the stake. The
// round is marked for the last-chance send.
func (r *Revealer) revealEstimateReverted(ctx context.Context, round uint64, err error) (bool, error) {
	if kind, _ := redistribution.EstimateRevert(err); kind == redistribution.RevertRevealed {
		if !r.listedRevealMined(ctx, round) {
			r.revealed(ctx, round, common.Hash{})
		}
		r.logger.Info("reveal not sent: the contract answers AlreadyRevealed(); the round is revealed", "round", round)
		return true, nil
	}
	r.estimateReverted[round] = struct{}{}
	l, ok := r.revealRevertLog[round]
	if !ok {
		l = &revertLog{}
		r.revealRevertLog[round] = l
	}
	l.log(r.logger, "reveal", round, err)
	return false, nil
}

// lastChanceDue reports whether the reveal is sent now with the fallback
// gas limit: at most revealLastChanceBlocks before the claim phase, with
// no reveal listed, the last attempt's estimate reverted, and no
// last-chance reveal listed yet in the round (#851).
func (r *Revealer) lastChanceDue(round, block uint64, noneListed bool) bool {
	if !noneListed || block+revealLastChanceBlocks < r.claimStart(round) {
		return false
	}
	_, reverted := r.estimateReverted[round]
	_, used := r.lastChanceUsed[round]
	return reverted && !used
}

// forgetRoundsBefore drops the per-round marks of rounds that start
// before round, compared by first block, since round numbers fall when the
// round length rises (#1026).
func (r *Revealer) forgetRoundsBefore(round uint64) {
	first := r.firstBlock(round)
	earlier := func(old uint64) bool { return r.firstBlock(old) < first }
	for old := range r.lateCancelled {
		if earlier(old) {
			delete(r.lateCancelled, old)
		}
	}
	for old := range r.estimateReverted {
		if earlier(old) {
			delete(r.estimateReverted, old)
		}
	}
	for old := range r.lastChanceUsed {
		if earlier(old) {
			delete(r.lastChanceUsed, old)
		}
	}
	for old := range r.revealRevertLog {
		if earlier(old) {
			delete(r.revealRevertLog, old)
		}
	}
}

// notOwed settles a round whose commit was not mined in the commit phase
// (#845): the key is removed, the round counted, and a commit still
// pending or lost is cancelled, as it can only revert. A reverted commit
// needs no cancellation.
func (r *Revealer) notOwed(ctx context.Context, round uint64, commitTx common.Hash, st transaction.TxState) {
	if err := r.state.RemoveCommitKey(round); err != nil {
		r.logger.Error(err, "removing commit key", "round", round)
	}
	r.metrics.RevealNotOwed.Inc()
	if st == transaction.TxReverted {
		r.logger.Info("reveal: the round's commit reverted or never landed; not revealing", "round", round)
		return
	}
	var nonce any
	var feeCap, tip, baseFee *big.Int
	if stored, err := r.txService.StoredTransaction(commitTx); err == nil {
		nonce, feeCap, tip = stored.Nonce, stored.GasFeeCap, stored.GasTipCap
	}
	if header, err := r.backend.HeaderByNumber(ctx, nil); err == nil && header != nil {
		baseFee = header.BaseFee
	}
	r.logger.Warning("commit not mined in the commit phase; not revealing", "round", round, "tx", commitTx, "nonce", nonce, "fee_cap", feeCap, "tip", tip, "base_fee", baseFee)
	if st == transaction.TxPending || st == transaction.TxNotFound {
		r.cancelLateCommit(ctx, round, commitTx)
	}
}

// cancelLateCommit replaces the round's newest commit, whose phase is over
// and whose nonce was unused at the last block the contract accepts a
// commit in, with a zero-value transfer to the node's own address at its
// nonce, instead of a commit that can only revert and holds the nonce
// meanwhile (#845, part 2). One attempt per round; a failure is logged
// and not retried, and the commit then reverts if mined.
func (r *Revealer) cancelLateCommit(ctx context.Context, round uint64, commitTx common.Hash) {
	if _, tried := r.lateCancelled[round]; tried {
		return
	}
	r.lateCancelled[round] = struct{}{}
	cancellation, err := r.txService.CancelLateLottery(ctx, commitTx, round, commit.String())
	if cancellation == (common.Hash{}) {
		r.logger.Error(err, "cancelling the late commit failed; it reverts if it is mined", "round", round, "tx", commitTx)
		return
	}
	if err != nil {
		// stored, but the send was refused or failed, for example nonce
		// too low because the commit was mined late: not counted as a
		// cancellation; the watchdog still sends the stored bytes again
		r.logger.Warning("the late commit's cancellation was not accepted", "round", round, "tx", commitTx, "cancellation", cancellation, "error", err)
		return
	}
	r.metrics.LateLotteryCancellations.WithLabelValues(commit.String()).Inc()
	r.logger.Info("cancelled the late commit", "round", round, "tx", commitTx, "cancellation", cancellation)
}

// listedRevealMined marks the round revealed when any of its listed reveal
// hashes is mined, and reports whether one is.
func (r *Revealer) listedRevealMined(ctx context.Context, round uint64) bool {
	txs, _ := r.state.RevealTxs(round)
	for _, txHash := range txs {
		if st, err := r.txService.TransactionStatus(ctx, txHash); err == nil && st == transaction.TxMined {
			r.revealed(ctx, round, txHash)
			return true
		}
	}
	return false
}

func (r *Revealer) revealed(ctx context.Context, round uint64, txHash common.Hash) {
	r.state.SetHasRevealed(round)
	if txHash != (common.Hash{}) {
		// zero for a reveal the contract reports as done (AlreadyRevealed)
		r.state.AddFee(ctx, txHash)
		r.state.RecordGas(ctx, GasReveal, round, txHash)
		r.observeRevealMined(ctx, round, txHash)
	}
	if _, ok := r.startupRounds[round]; ok {
		r.state.countStop(0, 0, 1)
	}
}

type commitCheck int

const (
	commitPossible commitCheck = iota // reveal
	commitGone                        // definitely not on chain
	commitRecheck                     // not seen yet; check at the next block
)

// commitOnChain checks the round's commit before its first reveal, and
// returns the newest commit's hash and status with the answer (#845).
//
// A reveal is owed when the contract confirmed the commit
// (CommitConfirmed), when any listed commit is mined, or when the answer
// is unknown. Otherwise, while a commit of the round is in progress, it is
// checked again at the next block. The commit is gone when its newest
// receipt reverted, or when a synced backend whose head is
// commitSettleBlocks into the reveal phase has it pending, does not know
// it, or reports its nonce used by another transaction, at two different
// heads, and the node's nonce at the last block the contract accepts a
// commit in shows the commit's nonce unused. The same answer from a head
// closer to the phase start, or the first such answer, is checked again
// at the next block. A lookup error, an unsynced backend, no listed
// commit, a commit whose stored transaction cannot be read, a failed
// nonce read, or a commit nonce used by that block all mean "possibly
// committed", and clear an earlier "missing" answer.
func (r *Revealer) commitOnChain(ctx context.Context, round uint64) (commitCheck, common.Hash, transaction.TxState) {
	if r.state.CommitConfirmed(round) {
		delete(r.commitGoneAt, round)
		return commitPossible, common.Hash{}, 0
	}
	txs := r.state.CommitTxs(round)
	if len(txs) == 0 {
		return commitPossible, common.Hash{}, 0
	}
	commitTx := txs[len(txs)-1]
	// Across a step back no view of the chain decides that a commit is
	// gone: the key of an owed reveal is never removed then (spec
	// section 7).
	if r.order.SteppedBack() {
		delete(r.commitGoneAt, round)
		return commitPossible, commitTx, 0
	}
	// any listed commit mined: owed, whichever it is, without a nonce read
	mined, _, failed := scanSent(ctx, r.txService, txs)
	if mined != (common.Hash{}) {
		delete(r.commitGoneAt, round)
		return commitPossible, mined, transaction.TxMined
	}
	if r.commitInProgress(round) {
		return commitRecheck, commitTx, 0
	}
	// Deliberately before the newest commit's status: a listed commit
	// that cannot be looked up may be the mined one, so a failed lookup
	// wins over a reverted newest status, erring toward a reveal.
	if failed {
		delete(r.commitGoneAt, round)
		return commitPossible, commitTx, 0
	}
	st, err := r.txService.TransactionStatus(ctx, commitTx)
	if err != nil {
		delete(r.commitGoneAt, round)
		return commitPossible, commitTx, 0
	}
	switch st {
	case transaction.TxReverted:
		delete(r.commitGoneAt, round)
		return commitGone, commitTx, st
	case transaction.TxPending, transaction.TxNotFound, transaction.TxCancelled:
		header, err := r.latestHeader(ctx)
		if err != nil || !headerFresh(header) {
			delete(r.commitGoneAt, round)
			return commitPossible, commitTx, st
		}
		if header.Number == nil || header.Number.Uint64() < r.revealStart(round)+commitSettleBlocks {
			return commitRecheck, commitTx, st
		}
		switch r.commitNonceUsed(ctx, round, commitTx) {
		case nonceUsed:
			// the commit can have been mined in time; a "pending", "not
			// found" or "cancelled" answer then comes from a view that
			// does not have its receipt, or the nonce went to another
			// transaction: reveal, and let the contract decide
			delete(r.commitGoneAt, round)
			return commitPossible, commitTx, st
		case nonceUnknown:
			// a read that keeps failing, for example from a lagging
			// node without the block, must not hold the reveal back
			// until the phase ends: reveal, as for an unknown status
			delete(r.commitGoneAt, round)
			return commitPossible, commitTx, st
		}
		head := header.Number.Uint64()
		if first, ok := r.commitGoneAt[round]; ok && head > first {
			delete(r.commitGoneAt, round)
			return commitGone, commitTx, st
		}
		if _, ok := r.commitGoneAt[round]; !ok {
			r.commitGoneAt[round] = head
		}
		return commitRecheck, commitTx, st
	}
	delete(r.commitGoneAt, round)
	return commitPossible, commitTx, st
}

type nonceCheck int

const (
	nonceUnused  nonceCheck = iota // the commit was not mined in the commit phase
	nonceUsed                      // the commit's nonce was used by the last commit block
	nonceUnknown                   // the read failed: possibly committed
)

// commitNonceUsed compares the commit's stored nonce with the node's nonce
// at the last block in which the contract accepts a commit, the block
// before the commit phase's last (lastCommitBlockOffset). The answer is
// pinned to that block, so a chain node that lags behind cannot give it: a
// node that does not have the block yet returns an error. A commit mined
// later reverts, so a nonce still unused at that block means the commit
// was not mined in the commit phase.
func (r *Revealer) commitNonceUsed(ctx context.Context, round uint64, commitTx common.Hash) nonceCheck {
	stored, err := r.txService.StoredTransaction(commitTx)
	if err != nil {
		// no nonce to compare with: possibly committed
		return nonceUsed
	}
	lastCommitBlock := r.revealStart(round) - lastCommitBlockOffset
	nonce, err := r.backend.NonceAt(ctx, r.state.ethAddress, new(big.Int).SetUint64(lastCommitBlock))
	if err != nil {
		r.logger.Debug("reveal: nonce at the last commit block unavailable; revealing", "round", round, "block", lastCommitBlock, "error", err)
		return nonceUnknown
	}
	if nonce > stored.Nonce {
		return nonceUsed
	}
	return nonceUnused
}

// feeAtRisk reports whether the stored fee cap of the reveal is below the
// base fee that revealFeeHeadroomBlocks full blocks can reach (#793).
func (r *Revealer) feeAtRisk(ctx context.Context, txHash common.Hash) bool {
	return feeAtRisk(ctx, r.txService, r.backend, txHash)
}

// baseFeeAfterFullBlocks is the highest base fee n full blocks can reach
// from baseFee: baseFee times (9/8)^n, rounded up.
func baseFeeAfterFullBlocks(baseFee *big.Int, n int) *big.Int {
	num := new(big.Int).Exp(big.NewInt(9), big.NewInt(int64(n)), nil)
	den := new(big.Int).Exp(big.NewInt(8), big.NewInt(int64(n)), nil)
	v := new(big.Int).Mul(baseFee, num)
	v.Add(v, new(big.Int).Sub(den, big.NewInt(1)))
	return v.Div(v, den)
}

// warnIfLate logs, once per round, a reveal that is listed but not mined
// within revealLateWarnBlocks of the claim phase, with its fee cap and the
// latest base fee, so a reveal close to missing its phase is seen before
// a miss freezes the stake (#793).
func (r *Revealer) warnIfLate(ctx context.Context, round uint64) {
	if r.state.HasRevealed(round) {
		return
	}
	txs, _ := r.state.RevealTxs(round)
	if len(txs) == 0 {
		return
	}
	block, err := r.blockNumber(ctx)
	if err != nil || block+revealLateWarnBlocks < r.claimStart(round) || block >= r.claimStart(round) {
		return
	}
	r.lateMu.Lock()
	_, warned := r.lateWarned[round]
	for old := range r.lateWarned {
		if old < round {
			delete(r.lateWarned, old) // only the current round can still warn
		}
	}
	r.lateWarned[round] = struct{}{}
	r.lateMu.Unlock()
	if warned {
		return
	}
	newest := txs[len(txs)-1]
	var feeCap, baseFee *big.Int
	if stored, err := r.txService.StoredTransaction(newest); err == nil {
		feeCap = stored.GasFeeCap
	}
	if header, err := r.backend.HeaderByNumber(ctx, nil); err == nil && header != nil {
		baseFee = header.BaseFee
	}
	r.logger.Warning("reveal still pending close to the claim phase", "round", round, "tx", newest, "fee_cap", feeCap, "base_fee", baseFee, "blocks_left", r.claimStart(round)-block)
}

// synced reports whether the chain backend's latest block is recent, as
// transaction.IsSynced does.
func (r *Revealer) synced(ctx context.Context) bool {
	header, err := r.latestHeader(ctx)
	if err != nil {
		return false
	}
	return headerFresh(header)
}

func headerFresh(header *types.Header) bool {
	return header != nil && time.Unix(int64(header.Time), 0).After(time.Now().Add(-syncMaxDelay))
}

// StartEarlyReveal sends, in the background, a reveal that is pending from
// before a restart, before the rest of the node is up. It never commits.
// Close stops it.
func (r *Revealer) StartEarlyReveal() {
	ctx, cancel := context.WithCancel(context.Background())
	r.earlyCancel = cancel
	r.wg.Go(func() {
		r.earlyReveal(ctx)
	})
}

func (r *Revealer) earlyReveal(ctx context.Context) {
	for {
		if r.synced(ctx) {
			block, err := r.backend.BlockNumber(ctx)
			if err == nil {
				round, owed := r.owedAt(block)
				if !owed {
					// The block number is an estimate between header
					// fetches and can run ahead of the chain, so give up
					// only if a real head agrees (spec section 12).
					head, ok := r.realHead(ctx)
					if !ok {
						return
					}
					if round, owed = r.owedAt(head); !owed {
						return
					}
				}
				r.logger.Info("revealing early after a restart", "round", round)
				r.revealUntil(ctx, round)
				return
			}
		} else if !r.estimatedPending() {
			r.logger.Debug("early reveal: chain backend not synced and no reveal can be pending; giving up")
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(r.blockTime()):
		}
	}
}

// estimatedPending estimates, from the last block seen and when it was
// seen, whether the reveal phase of the round with a stored key can still
// be open.
func (r *Revealer) estimatedPending() bool {
	block, seenAt := r.state.lastBlock()
	if seenAt.Unix() <= 0 {
		return false
	}
	round, known := r.roundAt(block)
	if !known {
		return false
	}
	if _, ok := r.state.CommitKey(round); !ok || r.state.HasRevealed(round) {
		return false
	}
	bt := r.blockTime()
	if bt <= 0 {
		return false
	}
	estimate := block + uint64(time.Since(seenAt)/bt)
	return estimate < r.claimStart(round)
}

// owedAt reports the round a block is in and whether a reveal is owed for
// it at that block: a commit key stored, no reveal mined and the claim
// phase not started.
func (r *Revealer) owedAt(block uint64) (uint64, bool) {
	round, known := r.roundAt(block)
	if !known {
		return round, false
	}
	if _, ok := r.state.CommitKey(round); !ok || r.state.HasRevealed(round) || block >= r.claimStart(round) {
		return round, false
	}
	return round, true
}

// realHead reads the newest block header from the endpoint, rather than
// the block number the wrapped backend estimates between header fetches.
func (r *Revealer) realHead(ctx context.Context) (uint64, bool) {
	h, err := r.latestHeader(ctx)
	if err != nil || h == nil || h.Number == nil {
		return 0, false
	}
	return h.Number.Uint64(), true
}

// latestHeader reads the newest block header and passes its number to the
// block order check.
func (r *Revealer) latestHeader(ctx context.Context) (*types.Header, error) {
	h, err := r.backend.HeaderByNumber(ctx, nil)
	if err == nil && h != nil && h.Number != nil {
		r.order.Observe(h.Number.Uint64())
	}
	return h, err
}

// blockNumber is the block the reveal steps go by: across an unresolved
// step back, the highest head seen plus the time since (spec section 7);
// otherwise the backend's block number, as before.
func (r *Revealer) blockNumber(ctx context.Context) (uint64, error) {
	if r.order.SteppedBack() {
		if est, ok := r.order.EstimatedBlock(); ok {
			return est, nil
		}
	}
	return r.backend.BlockNumber(ctx)
}

// stepRealHead is the real head the reveal steps check before they end;
// across a step back the stepped-back head does not count.
func (r *Revealer) stepRealHead(ctx context.Context) (uint64, bool) {
	h, ok := r.realHead(ctx)
	if !ok || r.order.SteppedBack() {
		return 0, false
	}
	return h, true
}

// revealBlocks is the backend the reveal steps read, with the block number
// of blockNumber.
type revealBlocks struct{ r *Revealer }

func (b revealBlocks) BlockNumber(ctx context.Context) (uint64, error) {
	return b.r.blockNumber(ctx)
}

func (b revealBlocks) HeaderByNumber(ctx context.Context, n *big.Int) (*types.Header, error) {
	return b.r.backend.HeaderByNumber(ctx, n)
}

// owedAcrossStep returns the round a reveal is owed for across a step
// back: from the stored rounds, the oldest with a commit key and no mined
// reveal whose claim phase,
// under the length it was committed with, has not started at the
// estimated block. deadlineBlock is that claim start. A commit being sent
// has its key stored already (beginCommit), so it is among them.
func (r *Revealer) owedAcrossStep() (round, deadlineBlock uint64, ok bool) {
	est, known := r.order.EstimatedBlock()
	if !known {
		return 0, 0, false
	}
	for _, rd := range r.state.roundsOwing() {
		cs := r.claimStart(rd)
		if cs == 0 || est >= cs {
			continue
		}
		return rd, cs, true
	}
	return 0, 0, false
}

// stillOwed reports whether a round with a commit key and no reveal may
// still owe its reveal: until the highest confirmed head is at or past its
// claim start (spec section 7, "The purge keeps an owed round"). Without a
// length or a confirmed head it may.
func (r *Revealer) stillOwed(round uint64) bool {
	cs := r.claimStart(round)
	highest, ok := r.order.Highest()
	return cs == 0 || !ok || highest < cs
}

// startStepBackReveal starts the reveal across a step back, unless it
// runs already or the revealer is closing.
func (r *Revealer) startStepBackReveal() {
	r.stepBackMu.Lock()
	defer r.stepBackMu.Unlock()
	if r.stepBackRunning || r.stepBackClosed {
		return
	}
	r.stepBackRunning = true
	r.wg.Go(func() {
		defer func() {
			r.stepBackMu.Lock()
			r.stepBackRunning = false
			r.stepBackMu.Unlock()
		}()
		r.revealAcrossStepBack(r.stepBackCtx)
	})
}

// revealAcrossStepBack sends each reveal owed across a step back, timed by
// the estimated block, through the same reveal steps as the agent's reveal
// phase, so a round is still revealed once. It ends when no owed round's
// claim phase is still ahead.
func (r *Revealer) revealAcrossStepBack(ctx context.Context) {
	tried := make(map[uint64]struct{})
	for ctx.Err() == nil {
		round, deadline, ok := r.owedAcrossStep()
		if !ok {
			return
		}
		if _, done := tried[round]; done {
			return
		}
		tried[round] = struct{}{}
		r.logger.Warning("block numbers stepped back; revealing the owed round on the block estimated from the highest head seen", "round", round, "up_to_block", deadline)
		r.revealUntil(ctx, round)
	}
}
