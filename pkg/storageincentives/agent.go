// Copyright 2022 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/postage/postagecontract"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"resenje.org/singleflight"
)

const loggerName = "storageincentives"

// errSkipCommit: the round is not committed (stopping, or committed before).
var errSkipCommit = errors.New("commit skipped")

// errBlockOrder: the stored postage block is past the next round's start,
// so the batch-balance cut-off cannot be computed and the round is not
// played (#912).
var errBlockOrder = errors.New("the postage chain state is ahead of the next round's start")

// firstPlayableRound is the first round a commit can succeed in on a new
// chain: the contract's MustStake2Rounds check subtracts two round lengths
// from the block number with checked arithmetic (spec section 7).
const firstPlayableRound = 2

const (
	DefaultBlocksPerRound = 152
	DefaultBlocksPerPhase = DefaultBlocksPerRound / 4

	// min # of transactions our wallet should be able to cover
	minTxCountToCover = 15

	// average tx gas used by transactions issued from agent
	avgTxGas = 250_000

	// playCheckAttempts is how many times handleSample asks the contract
	// whether the node plays the coming round when the answer is an error
	// that may pass a block later (#773).
	playCheckAttempts = 6

	// commitRoundAttempts is how many times handleCommit reads the
	// contract's round while the contract still reports the previous one
	// (#838).
	commitRoundAttempts = 6

	// winnerCheckAttempts is how many times handleClaim asks the contract
	// whether the node won when the answer is an error that may pass a block
	// later (#855).
	winnerCheckAttempts = 6
)

type ChainBackend interface {
	BlockNumber(context.Context) (uint64, error)
	HeaderByNumber(context.Context, *big.Int) (*types.Header, error)
	BalanceAt(ctx context.Context, address common.Address, block *big.Int) (*big.Int, error)
	SuggestedFeeAndTip(ctx context.Context, gasPrice *big.Int, boostPercent int) (*big.Int, *big.Int, error)
}

type Health interface {
	IsHealthy() bool
}

type Agent struct {
	logger    log.Logger
	metrics   metrics
	backend   ChainBackend
	blockTime func() time.Duration
	rounds    *RoundTracker
	// contracts are the redistribution contract versions (#947): each
	// call goes to the contract of the round it belongs to.
	contracts              redistribution.Contracts
	batchExpirer           postagecontract.PostageBatchExpirer
	redistributionStatuser staking.RedistributionStatuser
	store                  storer.Reserve
	reserveProofMode       string
	fullSyncedFunc         func() bool
	overlay                swarm.Address
	quit                   chan struct{}
	wg                     sync.WaitGroup
	state                  *RedistributionState
	revealer               *Revealer
	chainStateGetter       postage.ChainStateGetter
	commitLock             sync.Mutex
	health                 Health
	sampleFlight           singleflight.Group[string, sampleResult]
	disabled               atomic.Bool

	// blockedSkipLogged is the last round whose skip because of a blocked
	// nonce was logged, by phase.
	blockedSkipMu     sync.Mutex
	blockedSkipLogged map[PhaseType]uint64

	// staleLogged is the last round whose stale round data line was
	// logged, by kind (#933).
	staleMu     sync.Mutex
	staleLogged map[string]uint64

	// tooYoungLogged: the chain-too-young line was logged (#912).
	tooYoungLogged sync.Once

	// overlayGate is the overlay check (check 7, #907), nil until set.
	overlayGate atomic.Pointer[OverlayGate]
	// sampleBudgetShare is storage-incentives.sample-budget-warning as
	// float64 bits; 0 is off (#907).
	sampleBudgetShare atomic.Uint64

	// drain is the Revealer of a reveal owed in the join-early lane's
	// state left by v0.1.6-rc.2 (#1008); nil when there is none.
	drain *Revealer

	// gasFromReceipts is fees.funds-check.gas-from-receipts (#910).
	gasFromReceipts atomic.Bool

	// pos is the current round of the round schedule (#1026).
	pos position

	// firstBlockRound is one more than the last round a first-block
	// reveal was started for, 0 for none (wasp #1060).
	firstBlockRound atomic.Uint64
}

// AgentOption configures an Agent.
type AgentOption func(*Agent)

// WithDrainRevealer makes RevealPending report the reveal of the
// join-early drain too (#1008).
func WithDrainRevealer(rv *Revealer) AgentOption {
	return func(a *Agent) { a.drain = rv }
}

// OverlayGate reports whether the overlay staked for the node's address is
// the node's own (check 7 of the chain profile spec, section 12).
type OverlayGate interface {
	MayPlay(ctx context.Context) bool
}

// UseOverlayCheck makes the agent ask g before a sample, a commit and a
// claim. A reveal never asks: a missed reveal freezes the stake.
func (a *Agent) UseOverlayCheck(g OverlayGate) {
	a.overlayGate.Store(&g)
}

// RoundGate is an OverlayGate that answers per round: with staking
// versions the overlay is read on the staking contract of the round
// played, and a contract set whose links disagree is not played (#1025,
// the #914 spec, sections 1 and 2.1).
type RoundGate interface {
	MayPlayRound(ctx context.Context, epoch int, round uint64) bool
}

// overlayMayPlay asks the gate about the round of the epoch that the
// sample, commit or claim is for (#1026).
func (a *Agent) overlayMayPlay(ctx context.Context, epoch int, round uint64) bool {
	g := a.overlayGate.Load()
	if g == nil {
		return true
	}
	if rg, ok := (*g).(RoundGate); ok {
		return rg.MayPlayRound(ctx, epoch, round)
	}
	return (*g).MayPlay(ctx)
}

// SetSampleBudgetWarning sets the share of the sampling budget above which
// a sample's duration is warned about; 0 turns the warning off (#907).
func (a *Agent) SetSampleBudgetWarning(share float64) {
	a.sampleBudgetShare.Store(math.Float64bits(share))
}

// samplingBudgetBlocks is the sampling budget of spec section 12 in
// blocks: from the claim start to the next reveal start, L - L/2 + L/4,
// less 2 blocks for getting the commit mined and the last commit block;
// 112 at 152.
func samplingBudgetBlocks(l uint64) uint64 {
	revealStart, claimStart := phaseOffsets(l)
	window := l - claimStart + revealStart
	if window <= 2 {
		return 0
	}
	return window - 2
}

// SamplingBudgetBlocks is samplingBudgetBlocks for readers outside the
// package (#916).
func SamplingBudgetBlocks(l uint64) uint64 {
	return samplingBudgetBlocks(l)
}

// overSampleBudget reports the sampling budget in time and whether a
// sample that took dur took more than share of it. share 0 is off.
func overSampleBudget(dur time.Duration, l uint64, blockTime time.Duration, share float64) (time.Duration, bool) {
	if l == 0 {
		return 0, false
	}
	return overSampleBudgetBlocks(dur, samplingBudgetBlocks(l), blockTime, share)
}

// overSampleBudgetBlocks is overSampleBudget with a budget in blocks.
func overSampleBudgetBlocks(dur time.Duration, budgetBlocks uint64, blockTime time.Duration, share float64) (time.Duration, bool) {
	if share <= 0 || budgetBlocks == 0 || blockTime <= 0 {
		return 0, false
	}
	budget := time.Duration(budgetBlocks) * blockTime
	return budget, float64(dur) > share*float64(budget)
}

// warnSampleBudget warns, once per round since it runs once per sample,
// when the round's sample took more than the configured share of the
// sampling budget (spec section 12, proposal W3). Warning only. The budget
// is the round's epoch's, and the shorter one of the first round of a new
// epoch from 4 rounds before it (#1026).
func (a *Agent) warnSampleBudget(round uint64, dur time.Duration) {
	share := math.Float64frombits(a.sampleBudgetShare.Load())
	if share <= 0 || a.blockTime == nil {
		return
	}
	s := a.schedule()
	budget, over := overSampleBudgetBlocks(dur, sampleBudgetBlocksFor(s, a.epochOf(round), round), a.blockTime(), share)
	if !over {
		return
	}
	a.logger.Warning("the reserve sample took more than storage-incentives.sample-budget-warning of the sampling window; a slower sample would miss the commit",
		"round", round, "sample_duration", dur.Round(time.Millisecond), "budget", budget, "share", share)
}

// New starts the agent on the node's shared Revealer and its state. The
// caller sets rounds on the revealer (Revealer.UseRoundTracker) before the
// revealer starts, so both play with the same round length; New does not
// touch it, because the early reveal may already be reading it.
func New(overlay swarm.Address,
	backend ChainBackend,
	contracts redistribution.Contracts,
	batchExpirer postagecontract.PostageBatchExpirer,
	redistributionStatuser staking.RedistributionStatuser,
	store storer.Reserve,
	fullSyncedFunc func() bool,
	blockTime func() time.Duration,
	rounds *RoundTracker,
	revealer *Revealer,
	chainStateGetter postage.ChainStateGetter,
	health Health,
	logger log.Logger,
	reserveProofMode string,
	opts ...AgentOption,
) (*Agent, error) {
	a := &Agent{
		overlay:                overlay,
		metrics:                newMetrics(),
		backend:                backend,
		blockTime:              blockTime,
		logger:                 logger.WithName(loggerName).Register(),
		contracts:              contracts,
		batchExpirer:           batchExpirer,
		store:                  store,
		reserveProofMode:       reserveProofMode,
		fullSyncedFunc:         fullSyncedFunc,
		rounds:                 rounds,
		quit:                   make(chan struct{}),
		redistributionStatuser: redistributionStatuser,
		health:                 health,
		chainStateGetter:       chainStateGetter,
		revealer:               revealer,
		state:                  revealer.State(),
	}
	for _, o := range opts {
		o(a)
	}
	a.setStopCounts()
	a.metrics.Enabled.Set(1)

	a.wg.Add(1)
	go a.start(blockTime)

	return a, nil
}

// start polls the current block number, calculates, and publishes only once the current phase.
// Each round is the round tracker's length long and is divided into three phases, commit, reveal and claim, where
// the contract divides it (phaseOf). While the length is not known (auto), the agent only helps the tracker learn
// it and publishes no phase.
// The sample phase is triggered upon entering the claim phase and may run until the end of the commit phase.
// If our neighborhood is selected to participate, a sample is created during the sample phase. In the commit phase,
// the sample is submitted, and in the reveal phase, the obfuscation key from the commit phase is submitted.
// Next, in the claim phase, we check if we've won, and the cycle repeats. The cycle must occur in the length of one round.
// blockTime is read each time it is needed, so a change in the chain's block
// time is followed without a restart (#540).
// lotteryAttemptTimeout bounds each RPC endpoint attempt of a commit, reveal or
// claim call. Those calls are marked persistent (#783): an endpoint that
// accepts a request and never answers is left after this long and the next
// one is asked, going round the endpoints until the phase ends, and a sent
// transaction is copied to every endpoint. The sample phase is not marked; its
// context also bounds the reserve sample. 10 s matches the failover backend's
// floor for a shared deadline.
const lotteryAttemptTimeout = 10 * time.Second

func (a *Agent) start(blockTime func() time.Duration) {
	defer a.wg.Done()

	phaseEvents := newEvents()
	defer phaseEvents.Close()

	logErr := func(phase PhaseType, round uint64, err error) {
		if err != nil {
			a.logger.Error(err, "phase failed", "phase", phase, "round", round)
		}
	}

	phaseEvents.On(commit, func(ctx context.Context) {
		ctx = transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout)
		phaseEvents.Cancel(claim)

		round, _ := a.state.currentRoundAndPhase()
		err := a.handleCommit(ctx, round)
		logErr(commit, round, err)
		a.startFirstBlockReveal(round)
	})

	phaseEvents.On(reveal, func(ctx context.Context) {
		ctx = transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout)
		phaseEvents.Cancel(commit, sample)
		round, _ := a.state.currentRoundAndPhase()
		logErr(reveal, round, a.handleReveal(ctx, round))
	})

	phaseEvents.On(claim, func(ctx context.Context) {
		ctx = transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout)
		phaseEvents.Cancel(reveal)
		phaseEvents.Publish(sample)

		round, _ := a.state.currentRoundAndPhase()
		logErr(claim, round, a.handleClaim(ctx, round))
	})

	phaseEvents.On(sample, func(ctx context.Context) {
		round, _ := a.state.currentRoundAndPhase()
		var (
			isPhasePlayed bool
			err           error
		)
		isPhasePlayed, err = a.handleSample(ctx, round)
		logErr(sample, round, err)

		// Sample handled could potentially take long time, therefore it could overlap with commit
		// phase of next round. When that case happens commit event needs to be triggered once more
		// in order to handle commit phase with delay.
		currentRound, currentPhase := a.state.currentRoundAndPhase()
		ne, nr := a.schedule().Next(a.epochOf(round), round)
		cur, _ := a.pos.load()
		if isPhasePlayed &&
			currentPhase == commit &&
			currentRound == nr && cur.epoch == ne {
			phaseEvents.Publish(commit)
		}
	})

	var (
		prevPhase    PhaseType = -1
		currentPhase PhaseType
		prevRound    uint64
		prevEpoch    int
		haveRound    bool
	)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-a.quit
		cancel()
	}()

	// check runs a round check next to the phases, never in front of them;
	// it ends with the agent and within its own phase.
	check := func(f func(ctx context.Context)) {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			f(ctx)
		}()
	}

	learn := func(ctx context.Context) {
		// auto, not learned yet: no phase can be computed
		lctx, cancel := context.WithTimeout(ctx, 10*a.rounds.LearnInterval())
		defer cancel()
		a.rounds.LearnTick(lctx)
	}

	phaseCheck := func(ctx context.Context) {
		// the round schedule: the length of the epoch of the last block
		// seen bounds the check; with no length known at all, learn
		sched := a.rounds.Schedule()
		timeoutLength := a.timeoutLength(sched)
		if timeoutLength == 0 {
			learn(ctx)
			return
		}
		outer := ctx
		ctx, cancel := context.WithTimeout(ctx, blockTime()*time.Duration(timeoutLength))
		defer cancel()

		a.metrics.BackendCalls.Inc()
		block, err := a.backend.BlockNumber(ctx)
		if err != nil {
			a.metrics.BackendErrors.Inc()
			a.logger.Error(err, "getting block number")
			return
		}

		// The estimate is far below the highest head seen, or a step back
		// is unresolved: a real head decides (#912). Never read while
		// block numbers only grow.
		if a.order().suspect(block) {
			a.metrics.BackendCalls.Inc()
			if _, ok := a.revealer.realHead(ctx); !ok {
				a.metrics.BackendErrors.Inc()
			}
		}

		a.state.SetCurrentBlock(block)

		// the epoch of the block, and the round and phase in it with that
		// epoch's length (#1026); for 152-block rounds: commit [0, 37],
		// reveal [38, 75], claim [76, 151]
		epoch, _, known := sched.At(block)
		if !known {
			// auto, epoch 0's length not learned yet
			learn(outer)
			return
		}
		var round uint64
		round, currentPhase = phaseOf(block, sched.Length(epoch))

		a.metrics.Round.Set(float64(round))

		newRound := !haveRound || round != prevRound || epoch != prevEpoch
		// a new round: pin its first block (spec section 5.2); not at
		// start, where the boundary can be far behind
		if haveRound && newRound {
			check(func(ctx context.Context) { a.rounds.Pin(ctx, epoch, round) })
		}
		// once per round, from 4 rounds before a new round length, read
		// its contracts (#1026)
		if newRound && sched.Epochs() > 1 {
			check(func(ctx context.Context) { a.rounds.PreconfirmNext(ctx, epoch, round) })
		}
		prevRound, prevEpoch, haveRound = round, epoch, true
		a.pos.store(roundPos{epoch: epoch, round: round})

		// write the current phase only once
		if currentPhase == prevPhase {
			return
		}

		first := prevPhase == -1
		prevPhase = currentPhase
		a.metrics.CurrentPhase.Set(float64(currentPhase))

		// the phase split of a reveal or claim phase the node saw start
		if !first && (currentPhase == reveal || currentPhase == claim) {
			phase := currentPhase
			check(func(ctx context.Context) { a.rounds.PhaseSplit(ctx, epoch, round, phase) })
		}

		a.logger.Info("entered new phase", "phase", currentPhase.String(), "round", round, "block", block)

		a.state.SetCurrentEvent(currentPhase, round)
		a.setStopCounts()
		a.state.SetFullySynced(a.fullSyncedFunc())
		a.state.SetHealthy(a.health.IsHealthy())
		safe.Go(a.logger, "storageincentives-purge-stale-round-data", func() {
			a.state.purgeStaleRoundData(sched, a.revealer.stillOwed)
		})

		// check if node is frozen starting from the next block
		isFrozen, err := a.redistributionStatuser.IsOverlayFrozen(ctx, block+1)
		if err != nil {
			a.logger.Error(err, "error checking if stake is frozen")
		} else {
			a.state.SetFrozen(isFrozen, round)
		}

		phaseEvents.Publish(currentPhase)
	}

	// manually invoke phaseCheck initially in order to set initial data asap
	phaseCheck(ctx)

	for {
		// optimization, we do not need to check the phase change at every new block
		interval := a.rounds.LearnInterval()
		if l := a.currentLength(); l != 0 {
			interval = phaseCheckInterval(l, a.rounds.PhaseCheckBlocks(), blockTime())
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
			phaseCheck(ctx)
		}
	}
}

func (a *Agent) handleCommit(ctx context.Context, round uint64) error {
	// commit event handler has to be guarded with lock to avoid
	// race conditions when handler is triggered again from sample phase
	a.commitLock.Lock()
	defer a.commitLock.Unlock()

	if !a.IsEnabled() {
		a.logger.Info("skipping commit because redistribution is disabled", "round", round)
		return nil
	}

	// the round's epoch and length, and the round before it, which holds
	// the sample (#1026)
	sched := a.schedule()
	epoch := a.epochOf(round)
	if a.state.collides(epoch, round, sched.Length(epoch)) {
		a.roundCollision(round, "a stored round of another round length has a commit key")
		return nil
	}
	prevEpoch, prevRound, hasPrev := sched.Prev(epoch, round)
	if hasPrev && prevRound == round && prevEpoch != epoch {
		a.roundCollision(round, "the round before it has the same number")
		return nil
	}

	// contractAnchor is the round's anchor, once read (anchored); for a
	// stored key it is read first, and the sample is compared with the
	// same answer (#933).
	var (
		contractAnchor []byte
		anchored       bool
	)
	if key, exists := a.state.CommitKey(round); exists {
		// Already committed on this round, phase is skipped; a key stored
		// before a restart or step back with its anchor is checked first
		// (#933).
		keyAnchor := a.state.CommitAnchor(round)
		if keyAnchor == nil || !a.state.keyUnchecked(round) {
			return nil
		}
		if !a.mayCommit(ctx, round) {
			return nil
		}
		// read on the contract the key's commit went to, which for a key
		// from another build may differ from the round's (#947)
		anchor, res := a.readRoundAnchorOn(ctx, a.revealer.revealContract(round), round)
		if res != anchorRead {
			return nil
		}
		if bytes.Equal(anchor, keyAnchor) {
			a.state.trustKey(round)
			a.logger.Debug("the round anchor matches the stored commit key's", "round", round)
			return nil
		}
		if !a.settleStaleKey(ctx, round, key, keyAnchor, anchor) {
			return nil
		}
		contractAnchor, anchored = anchor, true
	}

	// no sample is taken for rounds 0 and 1 (handleSample); round 0 has no
	// previous round
	if !hasPrev {
		return nil
	}

	// the sample has to come from previous round to be able to commit it
	sample, exists := a.state.SampleData(prevRound)
	if !exists {
		// In absence of sample, phase is skipped
		return nil
	}

	if !anchored {
		if !a.mayCommit(ctx, round) {
			return nil
		}
		// The sample is committed only if it was taken against the
		// contract's anchor for the round (#933).
		anchor, res := a.readRoundAnchor(ctx, round)
		switch res {
		case anchorCancelled:
			return nil
		case anchorUnanswered:
			if a.state.sampleUnchecked(prevRound) {
				a.staleRoundData("sample_unverified", round, func() {
					a.logger.Warning("not committing: the round anchor of a sample from before a restart or step back could not be read", "round", round)
				})
				return nil
			}
			a.logger.Warning("committing without checking the sample's round anchor: the read failed", "round", round)
		case anchorRead:
			contractAnchor, anchored = anchor, true
		}
	}
	if anchored && !bytes.Equal(sample.Anchor1, contractAnchor) {
		if err := a.state.clearSample(prevRound); err != nil {
			a.logger.Error(err, "removing the stale sample", "round", round)
		}
		a.staleRoundData("sample", round, func() {
			a.logger.Error(nil, "not committing: the stored sample was taken against a different round anchor than the contract's; round data from before a renumbering or step back of the chain causes this",
				"round", round, "stored_anchor", fmt.Sprintf("%x", sample.Anchor1), "contract_anchor", fmt.Sprintf("%x", contractAnchor))
		})
		return nil
	}
	if anchored {
		a.logger.Debug("the round anchor matches the sample's", "round", round)
	}

	if a.skipBehindBlockedNonce(commit, round) {
		return nil
	}

	err := a.commit(ctx, sample, round)
	if errors.Is(err, errSkipCommit) {
		return nil
	}
	if err != nil {
		return err
	}

	a.state.SetLastPlayedRound(round)

	return nil
}

// mayCommit runs the checks before a commit: the round structure, the
// block order, the overlay and the contract's round, with the wait of
// waitForCommitRound. It reports whether the commit may go ahead.
func (a *Agent) mayCommit(ctx context.Context, round uint64) bool {
	// A round check that has answered and disagreed (#903) stops the
	// commit of that round, or every commit once confirmed; the tracker
	// logs why. The commit does not wait for the round's pin, which runs
	// next to it: a pin that answers after the commit is sent stops only
	// the round's claim. The commit's own guard is waitForCommitRound
	// below.
	epoch := a.epochOf(round)
	if !a.rounds.MayPlay(epoch, round) {
		a.logger.Debug("not committing: the round structure check disagrees", "round", round)
		return false
	}
	// block numbers stepped back (#912); the check logs why
	if !a.order().MayPlay(epoch, round) {
		a.logger.Debug("not committing: block numbers are out of order", "round", round)
		return false
	}
	if !a.overlayMayPlay(ctx, epoch, round) {
		a.logger.Debug("not committing: the staked overlay is not this node's", "round", round)
		return false
	}

	// The node computes the round from its compiled-in round length. If the
	// contract disagrees, the round length has changed under it (a redeployed
	// contract, #540) and a commit would land in the wrong phase and waste
	// gas; not committing costs nothing. A failed call is not a disagreement:
	// the node plays as it always has.
	//
	// A difference of one round is not a disagreement. The node's block
	// number is an estimate that can run a block ahead of the chain, so at
	// the first block of a round the contract, asked at the latest block,
	// still reports the previous round. A commit sent then can be mined in
	// the last block of that round and revert with CommitRoundNotStarted(),
	// so waitForCommitRound waits until the contract reports the node's
	// round (#838). A changed round length makes the two differ by far more
	// than one.
	//
	// The wait holds commitLock, for at most commitRoundAttempts-1 block
	// times. A commit published again from the sample phase waits behind
	// it, as it does behind a commit being sent.
	contractRound, send, err := a.waitForCommitRound(ctx, round)
	if !send {
		return false
	}
	switch {
	case err != nil:
		a.logger.Debug("could not read the contract's round, committing on the node's own", "round", round, "error", err)
	case roundsDiffer(contractRound, round):
		a.metrics.RoundMismatch.Inc()
		a.logger.Error(nil, "the node's round disagrees with the redistribution contract's; not committing in this round", "node_round", round, "contract_round", contractRound)
		return false
	}
	return true
}

// settleStaleKey handles a commit key, stored before a restart or step
// back, whose anchor differs from the contract's for the round (#933). It
// reports whether the key was removed, so that the round may be committed
// with the sample; otherwise the round is skipped as before.
func (a *Agent) settleStaleKey(ctx context.Context, round uint64, key, keyAnchor, contractAnchor []byte) bool {
	return a.settleStaleKeyOn(ctx, a.revealer, round, key, keyAnchor, contractAnchor)
}

// settleStaleKeyOn is settleStaleKey through Revealer rv and its contract.
func (a *Agent) settleStaleKeyOn(ctx context.Context, rv *Revealer, round uint64, key, keyAnchor, contractAnchor []byte) bool {
	outcome, err := rv.checkStaleKey(ctx, round, key)
	switch outcome {
	case staleKeyPending:
		a.staleRoundData("commit_key_kept", round, func() {
			a.logger.Warning("a stored commit key differs from the round's anchor, but one of its commit transactions is pending or mined; keeping the key",
				"round", round, "error", err)
		})
		return false
	case staleKeyOnChain:
		a.staleRoundData("commit_key_kept", round, func() {
			a.logger.Warning("a stored commit key differs from the round's anchor, but the contract reports a commit by this overlay in the round; keeping the key", "round", round)
		})
		return false
	case staleKeyRemoved:
		a.staleRoundData("commit_key", round, func() {
			a.logger.Warning("removed a stored commit key made against a different round anchor than the contract's for this round; round data from before a renumbering or step back of the chain causes this",
				"round", round, "stored_anchor", fmt.Sprintf("%x", keyAnchor), "contract_anchor", fmt.Sprintf("%x", contractAnchor))
		})
		return true
	}
	a.logger.Debug("a stored commit key differs from the round's anchor; keeping it, the commit check did not answer", "round", round, "error", err)
	return false
}

// anchorResult is how a read of the round anchor ended.
type anchorResult int

const (
	anchorRead       anchorResult = iota // answered
	anchorUnanswered                     // no answer by the read deadline
	anchorCancelled                      // the handler's context ended
)

// readRoundAnchor reads the contract's anchor of the round at its first
// block, round x L (#933). The read is pinned to that block, so an endpoint
// that lags into the previous round answers with an error rather than
// another anchor. A failed read on the endpoint in use, whatever the
// error, is made again at once on another endpoint (a JSON-RPC error
// answer never moves the failover backend), and the pair is repeated once
// per block time until the node's estimated block reaches the middle of
// the commit phase (L/8 into the round) or ctx ends.
//
// The deadline is checked between reads, not during one. Under
// transaction.WithPersistentCalls a single CallAt goes round the endpoints
// while each fails with a transport error, so it can return after phase
// block L/8. A late answer is still compared with the sample, so it is
// never committed unchecked; when every endpoint stays down, the read ends
// with ctx at the reveal phase as anchorCancelled, and no commit is sent,
// as main's commit could not be sent through those endpoints either.
func (a *Agent) readRoundAnchor(ctx context.Context, round uint64) ([]byte, anchorResult) {
	return a.readRoundAnchorOn(ctx, a.contracts.ForRoundIn(a.epochOf(round), round), round)
}

// readRoundAnchorOn is readRoundAnchor on contract c. The round's first
// block and the deadline come from its epoch's length (#1026).
func (a *Agent) readRoundAnchorOn(ctx context.Context, c redistribution.Contract, round uint64) ([]byte, anchorResult) {
	sched := a.schedule()
	epoch := a.epochOf(round)
	l := sched.Length(epoch)
	if l == 0 {
		return nil, anchorUnanswered
	}
	block := sched.FirstBlock(epoch, round)
	deadline := block + l/8
	for attempt := 1; ; attempt++ {
		anchor, err := c.RoundAnchorAt(ctx, block)
		if err == nil {
			return anchor, anchorRead
		}
		anchor, errElsewhere := c.RoundAnchorAtElsewhere(ctx, block)
		if errElsewhere == nil {
			return anchor, anchorRead
		}
		a.logger.Debug("reading the round anchor failed", "round", round, "block", block, "attempt", attempt, "error", err, "error_elsewhere", errElsewhere)
		if ctx.Err() != nil {
			return nil, anchorCancelled
		}
		if a.pastAnchorDeadline(ctx, deadline) {
			return nil, anchorUnanswered
		}
		timer := time.NewTimer(a.anchorRetryTime())
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, anchorCancelled
		case <-timer.C:
		}
		if a.pastAnchorDeadline(ctx, deadline) {
			return nil, anchorUnanswered
		}
	}
}

// pastAnchorDeadline reports whether the node's estimated block has
// reached the read deadline; the last block seen when the estimate cannot
// be read.
func (a *Agent) pastAnchorDeadline(ctx context.Context, deadline uint64) bool {
	b, err := a.revealer.blockNumber(ctx)
	if err != nil {
		b = a.state.currentBlock()
	}
	return b >= deadline
}

// anchorRetryTime is the time between two anchor reads: one block time.
func (a *Agent) anchorRetryTime() time.Duration {
	if a.blockTime != nil {
		if bt := a.blockTime(); bt > 0 {
			return bt
		}
	}
	return a.revealer.blockTime()
}

// staleRoundData counts and logs, once per round and kind, what the
// stale round data checks found (#933).
func (a *Agent) staleRoundData(kind string, round uint64, log func()) {
	a.staleMu.Lock()
	if a.staleLogged == nil {
		a.staleLogged = make(map[string]uint64)
	}
	last, logged := a.staleLogged[kind]
	first := !logged || last != round
	a.staleLogged[kind] = round
	a.staleMu.Unlock()
	if !first {
		return
	}
	a.metrics.StaleRoundData.WithLabelValues(kind).Inc()
	log()
}

// skipBehindBlockedNonce reports whether a commit or claim must not be
// signed because a nonce of the node is blocked (#819). Such a transaction
// could only be mined after the blocked nonce is freed, past its phase, and
// would revert and still cost gas. A skipped phase is logged once per round
// and counted. The reveal never asks: a missed reveal freezes the stake.
func (a *Agent) skipBehindBlockedNonce(phase PhaseType, round uint64) bool {
	txService := a.transactionService()
	if txService == nil {
		return false
	}
	nonce, reason, blocked := txService.BlockedNonce()
	if !blocked {
		return false
	}
	a.blockedSkipMu.Lock()
	if a.blockedSkipLogged == nil {
		a.blockedSkipLogged = make(map[PhaseType]uint64)
	}
	last, logged := a.blockedSkipLogged[phase]
	first := !logged || last != round
	a.blockedSkipLogged[phase] = round
	a.blockedSkipMu.Unlock()
	if first {
		a.metrics.SkippedBlockedNonce.WithLabelValues(phase.String()).Inc()
		a.logger.Error(nil, fmt.Sprintf("skipping round %d: nonce %d blocked (%s)", round, nonce, reason),
			"phase", phase.String(), "round", round, "nonce", nonce, "reason", reason)
	}
	return true
}

// transactionService is the Revealer's transaction service, the one the
// node signs its lottery transactions with.
func (a *Agent) transactionService() transaction.Service {
	if a.revealer == nil {
		return nil
	}
	return a.revealer.txService
}

// waitForCommitRound reads the contract's round before a commit. While the
// contract reports exactly the round before the node's, the node is a block
// ahead of the chain and a commit sent now could be mined in that round and
// revert (#838), so it reads again after one block time, up to
// commitRoundAttempts reads. It returns the last read's answer, and send
// false when ctx ends during the wait, in which case no commit is sent. A
// read error, a contract on the node's round, a contract ahead of it or a
// contract more than one round away is returned at once. When every read
// still reports the previous round, it returns that answer with one
// warning: an endpoint lagging that long, not an early node, is the likely
// cause, and the commit can still be mined in the right round.
func (a *Agent) waitForCommitRound(ctx context.Context, round uint64) (contractRound uint64, send bool, err error) {
	return a.waitForCommitRoundOn(ctx, a.contracts.ForRoundIn(a.epochOf(round), round), round)
}

// waitForCommitRoundOn is waitForCommitRound on contract c.
func (a *Agent) waitForCommitRoundOn(ctx context.Context, c redistribution.Contract, round uint64) (contractRound uint64, send bool, err error) {
	for attempt := 1; ; attempt++ {
		contractRound, err = c.CurrentRound(ctx)
		if err != nil || contractRound+1 != round {
			if err == nil && contractRound == round && attempt > 1 {
				a.metrics.CommitRoundCaughtUp.Inc()
			}
			return contractRound, true, err
		}
		if attempt >= commitRoundAttempts {
			a.logger.Warning("commit round wait ran out, committing", "round", round, "contract_round", contractRound, "attempts", attempt)
			return contractRound, true, nil
		}
		a.metrics.CommitRoundWaits.Inc()
		a.logger.Debug("contract still reports the previous round, reading again after one block", "round", round, "attempt", attempt)
		timer := time.NewTimer(a.blockTime())
		select {
		case <-ctx.Done():
			timer.Stop()
			return contractRound, false, nil
		case <-timer.C:
		}
	}
}

// roundsDiffer reports whether the contract's round and the node's differ by
// more than the one round an estimated block number can account for.
func roundsDiffer(contractRound, nodeRound uint64) bool {
	if contractRound > nodeRound {
		return contractRound-nodeRound > 1
	}
	return nodeRound-contractRound > 1
}

// startFirstBlockReveal starts, once per round, the wait for the last
// block of the round's commit phase, at which the reveal is sent so that it
// lands in the first block of the reveal phase (wasp #1060). It runs on
// the agent's own context: the commit phase's context ends when the agent
// sees the reveal phase, which can be before the reveal is mined.
func (a *Agent) startFirstBlockReveal(round uint64) {
	if !a.revealer.FirstBlockRevealEnabled() {
		return
	}
	if _, ok := a.state.CommitKey(round); !ok {
		return
	}
	select {
	case <-a.quit:
		return
	default:
	}
	old := a.firstBlockRound.Load()
	if old == round+1 || !a.firstBlockRound.CompareAndSwap(old, round+1) {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			select {
			case <-a.quit:
				cancel()
			case <-ctx.Done():
			}
		}()
		a.revealer.FirstBlockReveal(transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout), round)
	}()
}

// handleReveal reveals through the shared Revealer, retrying every block
// until the reveal is mined or ctx ends at the claim phase.
func (a *Agent) handleReveal(ctx context.Context, round uint64) error {
	// Across a step back the round is not taken from the stepped-back
	// head; the revealer reveals any owed round on the block estimated
	// from the highest head seen (spec section 7).
	if a.order().SteppedBack() {
		a.revealer.startStepBackReveal()
		a.logger.Debug("reveal phase of a stepped-back head; an owed reveal is sent by the step-back path", "round", round)
		return nil
	}

	if _, exists := a.state.CommitKey(round); !exists {
		// In absence of commitKey, phase is skipped
		return nil
	}

	a.metrics.RevealPhase.Inc()

	if !a.revealer.revealUntil(ctx, round) {
		// a round whose key the reveal steps removed owed no reveal
		// (#845): not a reveal-phase error
		if _, exists := a.state.CommitKey(round); exists {
			a.metrics.ErrReveal.Inc()
			return fmt.Errorf("reveal of round %d not mined", round)
		}
	}

	return nil
}

func (a *Agent) handleClaim(ctx context.Context, round uint64) error {
	// A listed reveal mined after the reveal phase's last status read
	// still counts, so a won claim is not skipped (#730).
	hasRevealed := a.state.HasRevealed(round) || a.revealer.listedRevealMined(ctx, round)
	if !hasRevealed {
		// When there was no reveal in same round, phase is skipped
		return nil
	}

	// the winner check, the claim salt and the claim go to the contract
	// the round's commit went to, as its reveal does: ForRound(round) for
	// a commit of this build, the stored commit's target for one made
	// before a restart (#947, #1001)
	c := a.contracts.ForAddress(a.revealer.roundAddress(round))

	// not played after a round check disagreed (#903); the reveal was
	// already sent, which is what protects the stake
	sched := a.schedule()
	epoch := a.epochOf(round)
	if !a.rounds.MayPlay(epoch, round) {
		a.logger.Debug("not claiming: the round structure check disagrees", "round", round)
		return nil
	}
	if !a.order().MayPlay(epoch, round) {
		a.logger.Debug("not claiming: block numbers are out of order", "round", round)
		return nil
	}
	if !a.overlayMayPlay(ctx, epoch, round) {
		a.logger.Debug("not claiming: the staked overlay is not this node's", "round", round)
		return nil
	}

	a.metrics.ClaimPhase.Inc()

	isWinner, err := a.isWinnerOn(ctx, c)
	if err != nil {
		a.metrics.ErrWinner.Inc()
		return err
	}

	if !isWinner {
		a.logger.Info("not a winner")
		// When there is nothing to claim (node is not a winner), phase is played
		return nil
	}

	a.state.SetLastWonRound(round)
	a.metrics.Winner.Inc()

	// before the batch expiry, which signs transactions too
	if a.skipBehindBlockedNonce(claim, round) {
		return nil
	}

	// In case when there are too many expired batches, Claim trx could runs out of gas.
	// To prevent this, node should first expire batches before Claiming a reward.
	err = a.batchExpirer.ExpireBatches(ctx)
	if err != nil {
		a.logger.Info("expire batches failed", "err", err)
		// Even when error happens, proceed with claim handler
		// because this should not prevent node from claiming a reward
	}

	errBalance := a.state.SetBalance(ctx)
	if errBalance != nil {
		a.logger.Info("could not set balance", "err", err)
	}

	_, prevRound, hasPrev := sched.Prev(epoch, round)
	sampleData, exists := a.state.SampleData(prevRound)
	if !hasPrev || !exists {
		return fmt.Errorf("sample not found")
	}

	anchor2, err := c.ReserveSalt(ctx)
	if err != nil {
		a.logger.Info("failed getting anchor after second reveal", "err", err)
	}

	proofs, err := makeInclusionProofs(sampleData.ReserveSampleItems, sampleData.Anchor1, anchor2)
	if err != nil {
		return fmt.Errorf("making inclusion proofs: %w", err)
	}

	// The phase-split read before the claim runs next to the preparation
	// above; it holds the claim back only if it has answered and disagrees
	// (spec section 5.2).
	if !a.rounds.ClaimAllowed(epoch, round) {
		a.logger.Debug("not claiming: the round structure check disagrees", "round", round)
		return nil
	}

	txHash, err := a.claim(ctx, c, round, proofs)
	switch {
	case errors.Is(err, errClaimedByOther):
		// claim() pays winner.owner whoever sends it (#851); after a
		// restart in the claim phase the node's own mined claim answers
		// the same
		a.logger.Info("round already claimed; the reward goes to the winner whoever sent the claim", "round", round)
		return nil
	case errors.Is(err, errPriceAdjusted):
		// a claim on another contract sharing the PriceOracle took the
		// round; a claim here reverts for the rest of it (#1001)
		a.metrics.ClaimPriceAdjusted.WithLabelValues(claimContractCurrent).Inc()
		a.logger.Info(priceAdjustedLine, "round", round)
		return nil
	case errors.Is(err, errRoundLongRevert), errors.Is(err, errNotMinedInPhase), errors.Is(err, errNotSentInPhase):
		// logged once by the claim loop (#851, #847)
		a.metrics.ErrClaim.Inc()
		return nil
	case err != nil:
		a.metrics.ErrClaim.Inc()
		return fmt.Errorf("claiming win: %w", err)
	}

	a.logger.Info("claimed win")

	if errBalance == nil {
		errReward := a.state.CalculateWinnerReward(ctx)
		if errReward != nil {
			a.logger.Info("calculate winner reward", "err", err)
		}
	}

	a.state.AddFee(ctx, txHash)
	a.state.RecordGas(ctx, GasClaim, round, txHash)

	return nil
}

// claim sends the round's claim and replaces it with raised fees within the
// claim phase, like the reveal, until one of its transactions is mined
// (#796).
func (a *Agent) claim(ctx context.Context, c redistribution.Contract, round uint64, proofs redistribution.ChunkInclusionProofs) (common.Hash, error) {
	r := a.revealer
	return r.sendInPhase(ctx, "claim", round, r.claimEnd(round),
		func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
			return c.Claim(ctx, proofs, hook)
		}, nil, nil, withOraclePause(c))
}

// isWinnerOn asks contract c whether the node won the round. An error that
// may pass a block later (redistribution.WinnerCheckRetryable), such as the
// NotClaimPhase() revert of a call that lands on the last reveal block, is
// asked again after one block time, up to winnerCheckAttempts calls, instead
// of losing the claim on the first failure (#855). A true or false answer is
// returned at once. Any other error is returned at once. When every attempt
// fails, or the phase ends first, the last error is returned with one
// warning; the caller counts it once.
func (a *Agent) isWinnerOn(ctx context.Context, c redistribution.Contract) (bool, error) {
	for attempt := 1; ; attempt++ {
		won, err := c.IsWinner(ctx)
		if err == nil {
			if attempt > 1 {
				a.metrics.WinnerCheckRecovered.Inc()
			}
			return won, nil
		}
		if !redistribution.WinnerCheckRetryable(err) {
			return false, err
		}
		giveUp := attempt >= winnerCheckAttempts
		if !giveUp {
			a.metrics.WinnerCheckRetries.Inc()
			a.logger.Debug("winner check failed, asking again after one block", "attempt", attempt, "error", err)
			timer := time.NewTimer(a.blockTime())
			select {
			case <-ctx.Done():
				timer.Stop()
				giveUp = true
			case <-timer.C:
			}
		}
		if giveUp {
			a.logger.Warning("winner check failed after retries", "attempts", attempt, "error", err)
			return false, err
		}
	}
}

// isPlaying asks the contract whether the node plays the coming round. An
// error that may pass a block later (redistribution.PlayCheckRetryable) is
// asked again after one block time, up to playCheckAttempts calls, instead of
// skipping the round on the first failure (#773). When every attempt fails,
// or the phase ends first, the round is skipped with one warning and counted
// as a play check error. A false answer is the contract's answer and is never
// asked again; any other error is returned as before.
//
// round is the round whose claim phase the check runs in: it prepares the
// commit of the round after it, so it asks that round's contract,
// ForRound(round+1) as in Bee v2.8.4 (#947), and at the end of an epoch the
// contract of the next epoch's first round (#1026).
func (a *Agent) isPlaying(ctx context.Context, round uint64, depth uint8) (bool, error) {
	return a.isPlayingOn(ctx, a.nextContract(round), depth)
}

// nextContract is the contract of the round after round.
func (a *Agent) nextContract(round uint64) redistribution.Contract {
	ne, nr := a.schedule().Next(a.epochOf(round), round)
	return a.contracts.ForRoundIn(ne, nr)
}

// timeoutLength is the round length that bounds a phase check: that of
// the epoch of the last block seen, or the largest stated one while epoch
// 0's is not known; 0 when none is known.
func (a *Agent) timeoutLength(s config.Schedule) uint64 {
	if e, _, ok := s.At(a.state.currentBlock()); ok {
		return s.Length(e)
	}
	var l uint64
	for i := 0; i < s.Epochs(); i++ {
		l = max(l, s.Length(i))
	}
	return l
}

// currentLength is the round length of the current round: its epoch's, or
// epoch 0's before the main loop has placed it.
func (a *Agent) currentLength() uint64 {
	s := a.schedule()
	if cur, ok := a.pos.load(); ok {
		return s.Length(cur.epoch)
	}
	return s.Length(0)
}

// isPlayingOn is isPlaying on contract c.
func (a *Agent) isPlayingOn(ctx context.Context, c redistribution.Contract, depth uint8) (bool, error) {
	for attempt := 1; ; attempt++ {
		playing, err := c.IsPlaying(ctx, depth)
		if err == nil {
			if attempt > 1 {
				a.metrics.PlayCheckRecovered.Inc()
			}
			return playing, nil
		}
		if !redistribution.PlayCheckRetryable(err) {
			return false, err
		}
		giveUp := attempt >= playCheckAttempts
		if !giveUp {
			a.metrics.PlayCheckRetries.Inc()
			a.logger.Debug("play check failed, asking again after one block", "attempt", attempt, "error", err)
			timer := time.NewTimer(a.blockTime())
			select {
			case <-ctx.Done():
				timer.Stop()
				giveUp = true
			case <-timer.C:
			}
		}
		if giveUp {
			a.metrics.ErrCheckIsPlaying.Inc()
			a.logger.Warning("play check failed after retries, skipping the round", "attempts", attempt, "error", err)
			return false, nil
		}
	}
}

func (a *Agent) handleSample(ctx context.Context, round uint64) (bool, error) {
	// minimum proximity between the anchor and the stored chunks. The depth
	// is derived from the same read as the radius increase count, so the
	// check after the sample compares against exactly this state (#658).
	readRadius, readIncreases := a.store.RadiusState()
	committedDepth := readRadius + a.store.CapacityDoubling()

	if a.state.IsFrozen() {
		a.logger.Info("skipping round because node is frozen")
		return false, nil
	}

	// A node switched off with PATCH /redistributionstate does not enter new
	// rounds, so it does not sample either: a sample it could never commit
	// would only cost reads and pause eviction for nothing. A round already
	// committed still reveals and claims.
	if !a.IsEnabled() {
		a.logger.Info("skipping sample because redistribution is disabled", "round", round)
		return false, nil
	}

	// the round's epoch and the next round, which the sample is for; at
	// the end of an epoch the first round of the next one (#1026)
	sched := a.schedule()
	epoch := a.epochOf(round)
	nextEpoch, nextRound := sched.Next(epoch, round)

	// a confirmed round-structure disagreement stops play for the run
	// (#903), and one of the next epoch's contracts stops play in it
	// (#1026): a sample it could never commit is not taken
	if a.rounds.Stopped() || a.rounds.EpochStopped(nextEpoch) {
		a.logger.Info("skipping sample: the contracts' round structure disagrees with the node's", "round", round)
		return false, nil
	}

	// The sample is for the commit of the next round. No commit can
	// succeed before round 2 (spec section 7), so none is prepared: the
	// gate is on the round the node would commit to.
	if nextEpoch == 0 && nextRound < firstPlayableRound {
		a.tooYoungLogged.Do(func() {
			a.logger.Info("the chain is too young to play: no commit can succeed before round 2", "round", nextRound)
		})
		return false, nil
	}
	if nextRound == round && nextEpoch != epoch {
		a.roundCollision(nextRound, "the round before it has the same number")
		return false, nil
	}

	// block numbers stepped back (#912); the check logs why
	if !a.order().MayPlay(nextEpoch, nextRound) {
		a.logger.Info("skipping sample: block numbers are out of order", "round", round)
		return false, nil
	}

	// the staked overlay is not the node's (check 7, #907); the check logs
	// why
	if !a.overlayMayPlay(ctx, nextEpoch, nextRound) {
		a.logger.Info("skipping sample: the overlay staked for this node's address is not its own", "round", round)
		return false, nil
	}

	// the first round of a new epoch: its contract answers the next
	// anchor only in its own claim phase (spec section 4.5)
	if !a.waitForSampleWindow(ctx, sched, epoch, round) {
		return false, nil
	}

	isPlaying, err := a.isPlaying(ctx, round, committedDepth)
	if err != nil {
		a.metrics.ErrCheckIsPlaying.Inc()
		return false, err
	}
	if !isPlaying {
		a.logger.Info("not playing in this round")
		return false, nil
	}
	a.state.SetLastSelectedRound(nextRound)
	a.metrics.NeighborhoodSelected.Inc()
	a.logger.Info("neighbourhood chosen", "round", round)

	// A node that has been evicting for a while sits out the round: a
	// sample would compete with the eviction and miss its deadline, and
	// during a network-wide event neighbours evict at different paces
	// (#649). Read live, not cached per phase: one atomic read.
	if d := a.store.EvictingFor(); d >= storer.EvictingMinAge {
		a.logger.Info("skipping round because node is evicting", "round", round, "evicting_for", d.Round(time.Second))
		a.metrics.SkippedWhileEvicting.Inc()
		return false, nil
	}

	if !a.state.IsFullySynced() {
		a.logger.Info("skipping round because node is not fully synced")
		return false, nil
	}

	if !a.state.IsHealthy() {
		a.logger.Info("skipping round because node is unhealthy", "round", round)
		return false, nil
	}

	_, hasFunds, err := a.HasEnoughFundsToPlay(ctx)
	if err != nil {
		return false, fmt.Errorf("has enough funds to play: %w", err)
	} else if !hasFunds {
		a.logger.Info("insufficient funds to play in next round", "round", round)
		a.metrics.InsufficientFundsToPlay.Inc()
		return false, nil
	}

	now := time.Now()
	sample, err := a.makeSample(ctx, round, committedDepth)
	if errors.Is(err, errBlockOrder) {
		// logged and counted once by minBatchBalance
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dur := time.Since(now)
	a.metrics.SampleDuration.Set(dur.Seconds())
	a.warnSampleBudget(round, dur)

	// A radius increase since the depth was read can change the sampled
	// content (unreserve deletes in the bin the range starts at, or the
	// range is clipped away), so the round is not played. The count, not
	// the radius, is compared, so an increase followed by a decrease is
	// caught. A decrease cannot reach the sampled range, so the round is
	// played (#658).
	if radius, increases := a.store.RadiusState(); increases != readIncreases {
		a.logger.Info("skipping round because the storage radius increased since the round's depth was read", "round", round, "sample_depth", committedDepth, "committed_depth", radius+a.store.CapacityDoubling())
		a.metrics.SkippedRadiusIncrease.Inc()
		return false, nil
	} else if radius < readRadius {
		a.logger.Info("radius decreased since the round's depth was read; playing at the depth read", "round", round, "sample_depth", committedDepth, "committed_depth", radius+a.store.CapacityDoubling())
		a.metrics.PlayedAfterDecrease.Inc()
	}

	a.logger.Info("produced sample", "hash", sample.ReserveSampleHash, "radius", committedDepth, "round", round)

	if err := a.state.setSampleDataIn(epoch, round, sched.Length(epoch), sample, dur); err != nil {
		a.roundCollision(round, err.Error())
		return false, nil
	}

	return true, nil
}

// sampleFlightKey keys the sample singleflight by anchor, depth and kind:
// a lottery sample and an /rchash call with the round's salt must not
// merge, because they pause eviction differently (wasp #659).
func sampleFlightKey(ctx context.Context, anchor []byte, depth uint8) string {
	return fmt.Sprintf("%x_%d_%t", anchor, depth, storer.IsLotterySample(ctx))
}

type sampleResult struct {
	Items []storer.SampleItem
	Hash  swarm.Address
}

// reserveSampleAndHash runs getPreviousRoundTime, ReserveSample, and sampleHash
// as a singleflight keyed by anchor, depth and kind to deduplicate concurrent
// calls. The kind keeps a lottery sample from merging with an /rchash call
// that uses the round's salt: they pause eviction differently (wasp #659).
func (a *Agent) reserveSampleAndHash(ctx context.Context, anchor []byte, depth uint8) (sampleResult, error) {
	key := sampleFlightKey(ctx, anchor, depth)

	res, _, err := a.sampleFlight.Do(ctx, key, func(ctx context.Context) (sampleResult, error) {
		timeLimiter, err := a.getPreviousRoundTime(ctx)
		if err != nil {
			return sampleResult{}, err
		}
		minBalance, err := a.minBatchBalance(storer.IsLotterySample(ctx))
		if err != nil {
			return sampleResult{}, err
		}

		// Windowed proof (#273): when the operator has opted into windowed
		// mode, take the windowed sample. The commitment and proofs downstream
		// are built in the identical format, so a windowed-aware contract would
		// accept them; the live contract does not, which is why windowed is
		// experimental and off by default.
		var rSample storer.Sample
		if a.reserveProofMode == storer.ReserveProofModeWindowed {
			rSample, err = a.store.WindowedSample(ctx, anchor, depth, uint64(timeLimiter), minBalance)
		} else {
			rSample, err = a.store.ReserveSample(ctx, anchor, depth, uint64(timeLimiter), minBalance)
		}
		if err != nil {
			return sampleResult{}, err
		}

		hash, err := sampleHash(rSample.Items)
		if err != nil {
			return sampleResult{}, err
		}

		return sampleResult{Items: rSample.Items, Hash: hash}, nil
	})

	return res, err
}

func (a *Agent) makeSample(ctx context.Context, round uint64, committedDepth uint8) (SampleData, error) {
	return a.makeSampleOn(ctx, a.nextContract(round), committedDepth)
}

// makeSampleOn is makeSample with the anchor of contract c.
func (a *Agent) makeSampleOn(ctx context.Context, c redistribution.Contract, committedDepth uint8) (SampleData, error) {
	salt, err := c.ReserveSalt(ctx)
	if err != nil {
		return SampleData{}, err
	}

	// The lottery's sample pauses eviction for its whole duration; other
	// samples, such as /rchash, share a bounded budget (wasp #659).
	res, err := a.reserveSampleAndHash(storer.WithLotterySample(ctx), salt, committedDepth)
	if err != nil {
		return SampleData{}, err
	}

	return SampleData{
		Anchor1:            salt,
		ReserveSampleItems: res.Items,
		ReserveSampleHash:  res.Hash,
		StorageRadius:      committedDepth,
	}, nil
}

// minBatchBalance is the batch-balance cut-off of the sample: a batch
// must still have a balance at the start of the round after next. When
// the stored postage block is past that start, as after a step back in
// block numbers, the cut-off cannot be computed and errBlockOrder is
// returned. For the lottery's sample (lottery) one error is logged and
// counted, and the round is not played (spec section 7); an /rchash call
// gets the error only, as it plays no round.
func (a *Agent) minBatchBalance(lottery bool) (*big.Int, error) {
	cs := a.chainStateGetter.GetChainState()
	// the first block of the round after next, from the schedule, so it
	// is right across a change of the round length (#1026)
	sched := a.schedule()
	e, r, ok := sched.At(a.state.currentBlock())
	if !ok {
		return nil, errRoundLengthUnknown
	}
	e, r = sched.Next(e, r)
	e, r = sched.Next(e, r)
	nextRoundBlockNumber := sched.FirstBlock(e, r)
	if cs.Block > nextRoundBlockNumber && !lottery {
		return nil, fmt.Errorf("%w: postage block %d, next round start %d", errBlockOrder, cs.Block, nextRoundBlockNumber)
	}
	if cs.Block > nextRoundBlockNumber {
		a.order().countBlockOrderError()
		a.logger.Error(nil, "the postage chain state is ahead of the next round's start; not playing this round. A lagging blockchain rpc endpoint, or a renumbering of the chain, causes this",
			"postage_block", cs.Block, "next_round_start", nextRoundBlockNumber)
		return nil, fmt.Errorf("%w: postage block %d, next round start %d", errBlockOrder, cs.Block, nextRoundBlockNumber)
	}
	difference := nextRoundBlockNumber - cs.Block
	minBalance := new(big.Int).Add(cs.TotalAmount, new(big.Int).Mul(cs.CurrentPrice, new(big.Int).SetUint64(difference)))

	return minBalance, nil
}

// getPreviousRoundTime is the stamp time cut-off of the sample: the time
// of the first block of the previous round, or of block 0 in round 0,
// where there is no previous round (spec section 7).
func (a *Agent) getPreviousRoundTime(ctx context.Context) (time.Duration, error) {
	// the previous round from the schedule, so it is right across a
	// change of the round length (#1026)
	sched := a.schedule()
	e, r, ok := sched.At(a.state.currentBlock())
	if !ok {
		return 0, errRoundLengthUnknown
	}
	var previousRoundBlockNumber uint64
	if pe, pr, ok := sched.Prev(e, r); ok {
		previousRoundBlockNumber = sched.FirstBlock(pe, pr)
	} else if e != 0 || r != 0 {
		// the previous epoch's length is not known
		return 0, errRoundLengthUnknown
	}

	a.metrics.BackendCalls.Inc()
	timeLimiterBlock, err := a.backend.HeaderByNumber(ctx, new(big.Int).SetUint64(previousRoundBlockNumber))
	if err != nil {
		a.metrics.BackendErrors.Inc()
		return 0, err
	}

	return time.Duration(timeLimiterBlock.Time) * time.Second / time.Nanosecond, nil
}

func (a *Agent) commit(ctx context.Context, sample SampleData, round uint64) error {
	a.metrics.CommitPhase.Inc()

	key := make([]byte, swarm.HashSize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return err
	}

	rsh := sample.ReserveSampleHash.Bytes()
	obfuscatedHash, err := a.wrapCommit(sample.StorageRadius, rsh, key)
	if err != nil {
		return err
	}

	// The key is stored, with a synced write, before the commit is sent:
	// a mined commit without its key can never be revealed. A round of an
	// epoch other than 0 is stored with its length (#1026).
	epoch := a.epochOf(round)
	if err := a.revealer.beginCommitIn(epoch, round, a.schedule().Length(epoch), key, sample.Anchor1); err != nil {
		if errors.Is(err, errCommitRefused) || errors.Is(err, errAlreadyCommitted) || errors.Is(err, errRoundLengthUnknown) || errors.Is(err, errRoundCollision) {
			a.logger.Info("not committing", "round", round, "reason", err)
			return errSkipCommit
		}
		return err
	}

	// The commit is replaced with raised fees within the commit phase,
	// like the reveal (#796). The hash of the first send and of every
	// replacement is stored before it is broadcast, so the revealer looks
	// at the newest commit.
	r := a.revealer
	txHash, err := r.sendInPhase(ctx, "commit", round, r.revealStart(round),
		func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
			return a.contracts.ForRoundIn(epoch, round).Commit(ctx, obfuscatedHash, round, hook)
		},
		func(txHash common.Hash) error {
			return a.state.SetCommitTx(round, txHash)
		},
		func() error {
			return a.state.SetCommitConfirmed(round)
		})
	a.revealer.endCommit(round, err)
	if errors.Is(err, errRoundLongRevert) || errors.Is(err, errNotMinedInPhase) || errors.Is(err, errNotSentInPhase) {
		// logged once by the commit loop (#851, #847); the round is not
		// played
		a.metrics.ErrCommit.Inc()
		return errSkipCommit
	}
	if err != nil {
		a.metrics.ErrCommit.Inc()
		return err
	}
	if txHash != (common.Hash{}) {
		// zero for a commit the contract confirmed at its gas estimate
		a.state.AddFee(ctx, txHash)
		a.state.RecordGas(ctx, GasCommit, round, txHash)
	}

	return nil
}

func (a *Agent) Close() error {
	close(a.quit)

	stopped := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(stopped)
	}()

	select {
	case <-stopped:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("stopping incentives with ongoing worker goroutine")
	}
}

func (a *Agent) wrapCommit(storageRadius uint8, sample []byte, key []byte) ([]byte, error) {
	storageRadiusByte := []byte{storageRadius}

	data := append(a.overlay.Bytes(), storageRadiusByte...)
	data = append(data, sample...)
	data = append(data, key...)

	return crypto.LegacyKeccak256(data)
}

// Status returns the node status
func (a *Agent) Status() (*Status, error) {
	return a.state.Status()
}

// RevealPending reports whether a storage-lottery reveal is pending, and if
// so the last block of its reveal phase: a restart after that block cannot
// miss it.
func (a *Agent) RevealPending() (pending bool, safeToRestartAfterBlock uint64) {
	_, deadline, ok := a.revealer.Pending()
	if a.drain != nil {
		if _, d, drainOK := a.drain.Pending(); drainOK && (!ok || d > deadline) {
			deadline, ok = d, true
		}
	}
	if !ok {
		return false, 0
	}
	return true, deadline - 1
}

// order is the block order check the node plays with (#912).
func (a *Agent) order() *BlockOrder {
	return a.revealer.order
}

// setStopCounts sets the gauges of the persisted stop counts.
func (a *Agent) setStopCounts() {
	status, err := a.state.Status()
	if err != nil {
		return
	}
	a.metrics.StopWaitedForReveal.Set(float64(status.StopWaitedForReveal))
	a.metrics.RevealMissedOnStop.Set(float64(status.RevealMissedOnStop))
	a.metrics.RevealAfterRestart.Set(float64(status.RevealAfterRestart))
}

// SetEnabled controls whether the node may enter new redistribution rounds.
// Disabling does not abort an in-flight commit or skip reveal/claim of a round
// that already has a commit key.
func (a *Agent) SetEnabled(enabled bool) {
	a.disabled.Store(!enabled)
	if enabled {
		a.metrics.Enabled.Set(1)
	} else {
		a.metrics.Enabled.Set(0)
	}
}

func (a *Agent) IsEnabled() bool {
	return !a.disabled.Load()
}

type SampleWithProofs struct {
	Hash     swarm.Address                       `json:"hash"`
	Proofs   redistribution.ChunkInclusionProofs `json:"proofs"`
	Duration time.Duration                       `json:"duration"`
}

// SampleWithProofs is called only by rchash API
func (a *Agent) SampleWithProofs(
	ctx context.Context,
	anchor1 []byte,
	anchor2 []byte,
	storageRadius uint8,
) (SampleWithProofs, error) {
	sampleStartTime := time.Now()

	res, err := a.reserveSampleAndHash(ctx, anchor1, storageRadius)
	if err != nil {
		return SampleWithProofs{}, err
	}

	proofs, err := makeInclusionProofs(res.Items, anchor1, anchor2)
	if err != nil {
		return SampleWithProofs{}, fmt.Errorf("make proofs: %w", err)
	}

	return SampleWithProofs{
		Hash:     res.Hash,
		Proofs:   proofs,
		Duration: time.Since(sampleStartTime),
	}, nil
}

func (a *Agent) HasEnoughFundsToPlay(ctx context.Context) (*big.Int, bool, error) {
	balance, err := a.backend.BalanceAt(ctx, a.state.ethAddress, nil)
	if err != nil {
		return nil, false, err
	}

	price, tip, err := a.backend.SuggestedFeeAndTip(ctx, nil, redistribution.BoostTipPercent)
	if err != nil {
		return nil, false, err
	}
	// priced as the lottery transactions are, with the tip from recent
	// blocks, so a node that can commit can also afford its reveal; the
	// transaction service reads the fee history once per block for this
	// check and its sends (#796)
	if raised := a.revealer.txService.RaiseTipFromHistory(ctx, tip); raised.Cmp(tip) > 0 {
		price = new(big.Int).Add(price, new(big.Int).Sub(raised, tip))
	}

	avgTxFee := new(big.Int).Mul(big.NewInt(avgTxGas), price)
	minBalance := new(big.Int).Mul(avgTxFee, big.NewInt(minTxCountToCover))

	// with fees.funds-check.gas-from-receipts on, the larger of today's
	// figure and fundsCheckRounds rounds of the recorded gas (#910); off,
	// today's figure
	if a.FundsCheckActive() {
		g := a.fundsCheckGas()
		if gas := g.Rounds * g.PerRound; gas > minTxCountToCover*avgTxGas {
			minBalance = new(big.Int).Mul(new(big.Int).SetUint64(gas), price)
		}
	}

	return minBalance, balance.Cmp(minBalance) >= 1, nil
}
