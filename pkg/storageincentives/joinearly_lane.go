// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/prometheus/client_golang/prometheus"
)

// The join-early lane (wasp #1001, docs/experiments/join-early-contract/
// spec.md): before the switch round, the node also plays the new
// Redistribution contract in a round where it is selected there and
// another overlay has committed there by the watch block, never otherwise.

// joinEarlyDepth is how many blocks deep a Committed log must be before it
// counts for condition 2: a short reorganisation must not leave the node
// the only player on the new contract (spec section 1).
const joinEarlyDepth = 2

// joinEarlyEvidenceRounds is how many rounds of commit evidence are kept,
// and the window of the overlays-seen gauge.
const joinEarlyEvidenceRounds = 64

// secondSampleFactor: a second sample starts only if the time left is at
// least this many times the first sample's duration (spec section 4).
const secondSampleFactor = 1.5

// secondSampleMarginBlocks: the second sample must end this many blocks
// before the reveal phase.
const secondSampleMarginBlocks = 4

// Skip reasons of early_contract_skips_total.
const (
	skipNotSelected      = "not_selected"
	skipNoOtherCommit    = "no_other_commit"
	skipWatchWindowOver  = "watch_window_over"
	skipRPCError         = "rpc_error"
	skipDidNotFit        = "sample_did_not_fit"
	skipSampleLate       = "sample_late"
	skipCheckFailed      = "check_failed"
	skipAnchorMismatch   = "anchor_mismatch"
	skipAnchorUnverified = "anchor_unverified"
	// skipClaimBlocking: a lane claim still pending holds the nonce a
	// later commit or claim would need, so that one is skipped (#1001)
	skipClaimBlocking = "claim_blocking"
	// skipBlockedNonce: a lane commit or claim not signed behind a blocked
	// nonce
	skipBlockedNonce = "blocked_nonce"
)

// LogFilterer reads chain logs.
type LogFilterer interface {
	FilterLogs(ctx context.Context, q ethereum.FilterQuery) ([]types.Log, error)
}

// JoinEarlyOptions build the lane.
type JoinEarlyOptions struct {
	Settings joinearly.Options
	// Lane is where the lane plays; zero when it only reveals and claims
	// rounds already committed.
	Lane joinearly.Lane
	// Play: sample and commit. Off, the lane only reveals and claims the
	// rounds its key already holds.
	Play bool
	// Contract is the contract at Lane.Address; nil when Lane is zero.
	Contract redistribution.Contract
	// ForAddress gives a contract for another address, with the lane's
	// ABI: a stored commit target that is not Lane.Address.
	ForAddress func(common.Address) redistribution.Contract
	// ChainID is the endpoint's chain, stored with every lane commit.
	ChainID int64
	// Main is the main play's Revealer, set up and not yet running.
	Main    *Revealer
	Logs    LogFilterer
	Overlay swarm.Address
	Logger  log.Logger
}

// JoinEarly is the join-early lane.
type JoinEarly struct {
	settings   joinearly.Options
	lane       joinearly.Lane
	play       bool
	contract   redistribution.Contract
	forAddress func(common.Address) redistribution.Contract
	state      *RedistributionState
	revealer   *Revealer
	logs       LogFilterer
	overlay    common.Hash
	logger     log.Logger
	metrics    joinEarlyMetrics

	commitMu sync.Mutex

	mu         sync.Mutex
	evidence   map[uint64]map[common.Hash]struct{} // round: other overlays seen
	backfilled bool
	pending    map[uint64]struct{} // commit rounds whose lane sample may come
	committing map[uint64]struct{} // commit rounds with a lane commit loop
	// mainSampling: commit rounds whose main sample is being taken;
	// mainDone: commit rounds whose main commit handler has finished
	mainSampling map[uint64]struct{}
	mainDone     map[uint64]struct{}
	// blockedLogged: the last round whose lane skip behind a blocked nonce
	// was logged, by phase, apart from the main play's
	blockedLogged map[PhaseType]uint64
	chainID       int64
	switchLogged  sync.Once
	capLogged     sync.Once
	claims        map[uint64]*laneClaim
	others        map[common.Address]redistribution.Contract
}

// laneClaim is the outcome of a round's lane claim, for the main claim's
// order (spec section 7): decided closes once the lane's winner check has
// answered (or there is nothing to check), done once the claim has ended.
type laneClaim struct {
	decided     chan struct{}
	done        chan struct{}
	onceDecided sync.Once
	once        sync.Once
	won         bool
	mined       bool
}

func (c *laneClaim) decide() { c.onceDecided.Do(func() { close(c.decided) }) }

func (c *laneClaim) finish() {
	c.decide()
	c.once.Do(func() { close(c.done) })
}

// NewJoinEarly builds the lane on its own state key and a sibling of the
// main Revealer. Its early reveal is not started.
func NewJoinEarly(o JoinEarlyOptions) (*JoinEarly, error) {
	if o.Main == nil {
		return nil, errors.New("join-early lane: no main revealer")
	}
	state, err := NewJoinEarlyState(o.Main.State(), o.Lane.Address, o.ChainID)
	if err != nil {
		return nil, fmt.Errorf("join-early state: %w", err)
	}
	l := &JoinEarly{
		settings:      o.Settings,
		lane:          o.Lane,
		play:          o.Play && o.Contract != nil && o.Lane.Address != (common.Address{}),
		contract:      o.Contract,
		forAddress:    o.ForAddress,
		state:         state,
		logs:          o.Logs,
		overlay:       common.BytesToHash(o.Overlay.Bytes()),
		logger:        o.Logger.WithName("joinearly").Register(),
		metrics:       newJoinEarlyMetrics(),
		evidence:      make(map[uint64]map[common.Hash]struct{}),
		pending:       make(map[uint64]struct{}),
		committing:    make(map[uint64]struct{}),
		mainSampling:  make(map[uint64]struct{}),
		mainDone:      make(map[uint64]struct{}),
		blockedLogged: make(map[PhaseType]uint64),
		chainID:       o.ChainID,
		claims:        make(map[uint64]*laneClaim),
		others:        make(map[common.Address]redistribution.Contract),
	}
	l.revealer = o.Main.NewSibling(state, o.Contract, l.logger)
	l.revealer.SetRevealTarget(l.contractFor)
	// the shared block order: a step back starts the lane's reveal across
	// it too, and a step back or forward jump makes the lane's samples and
	// keys unchecked, as #984 does for the main state (spec section 5)
	l.revealer.order.setOnStepBack(l.revealer.startStepBackReveal)
	l.revealer.order.setOnStepBack(state.markUnchecked)
	l.revealer.order.setOnJump(state.markUnchecked)
	// leftover rounds no longer owed go now, so they do not build the lane
	// again at the next start (spec section 5)
	state.purgeStaleRoundData(l.revealer.stillOwed)
	return l, nil
}

// Revealer is the lane's Revealer.
func (l *JoinEarly) Revealer() *Revealer { return l.revealer }

// Plays reports whether the lane samples and commits.
func (l *JoinEarly) Plays() bool { return l.play }

// active reports whether the lane samples and commits for commit round R.
func (l *JoinEarly) active(r uint64) bool {
	return l.play && r < l.lane.UntilRound
}

// contractFor is the contract a lane round's reveal and claim go to: the
// target of the stored commit transaction, else the contract stored with
// the commit key, else the lane's (spec section 5). Never the main play's.
func (l *JoinEarly) contractFor(round uint64) redistribution.Contract {
	var addr common.Address
	if tx := l.state.CommitTx(round); tx != (common.Hash{}) {
		if st, err := l.revealer.txService.StoredTransaction(tx); err == nil && st.To != nil {
			addr = *st.To
		}
	}
	if addr == (common.Address{}) {
		if c := l.state.roundContract(round); c != nil {
			addr = *c
		}
	}
	if addr == (common.Address{}) {
		addr = l.lane.Address
	}
	if addr == (common.Address{}) {
		return noLaneContract{}
	}
	if addr == l.lane.Address && l.contract != nil {
		return l.contract
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.others[addr]; ok {
		return c
	}
	c := l.forAddress(addr)
	l.others[addr] = c
	return c
}

func (l *JoinEarly) setPending(r uint64, on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if on {
		l.pending[r] = struct{}{}
	} else {
		delete(l.pending, r)
	}
}

// expectsSample reports whether a lane sample for commit round r exists or
// may still come.
func (l *JoinEarly) expectsSample(r uint64) bool {
	if r > 0 {
		if _, ok := l.state.SampleData(r - 1); ok {
			return true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.pending[r]
	return ok
}

// setMainSampling records that the main sample for commit round r is
// being taken (on) or has ended.
func (l *JoinEarly) setMainSampling(r uint64, on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if on {
		l.mainSampling[r] = struct{}{}
		// a commit handler that ended before this sample does not count
		delete(l.mainDone, r)
	} else {
		delete(l.mainSampling, r)
	}
}

// markMainCommitDone records that the main commit handler of round r has
// finished, with or without a commit.
func (l *JoinEarly) markMainCommitDone(r uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mainDone[r] = struct{}{}
	for d := range l.mainDone {
		if d+purgeStaleDataThreshold < r {
			delete(l.mainDone, d)
		}
	}
}

func (l *JoinEarly) mainState(r uint64) (sampling, done bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, sampling = l.mainSampling[r]
	_, done = l.mainDone[r]
	return sampling, done
}

// startCommit claims the round's commit loop; false when one runs.
func (l *JoinEarly) startCommit(r uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.committing[r]; ok {
		return false
	}
	l.committing[r] = struct{}{}
	return true
}

func (l *JoinEarly) endCommit(r uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.committing, r)
}

// claimFor returns the round's claim outcome.
func (l *JoinEarly) claimFor(round uint64) *laneClaim {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.claims[round]
	if !ok {
		c = &laneClaim{decided: make(chan struct{}), done: make(chan struct{})}
		l.claims[round] = c
		for r := range l.claims {
			if r+purgeStaleDataThreshold < round {
				delete(l.claims, r)
			}
		}
	}
	return c
}

func (l *JoinEarly) skip(reason string) {
	l.metrics.Skips.WithLabelValues(reason).Inc()
}

// readCommits reads the new contract's Committed events in [from, to].
func (l *JoinEarly) readCommits(ctx context.Context, from, to uint64) ([]joinearly.CommitEvent, error) {
	logs, err := l.logs.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(from),
		ToBlock:   new(big.Int).SetUint64(to),
		Addresses: []common.Address{l.lane.Address},
		Topics:    [][]common.Hash{{joinearly.CommittedTopic}},
	})
	if err != nil {
		return nil, err
	}
	evs := make([]joinearly.CommitEvent, 0, len(logs))
	for _, lg := range logs {
		if lg.Removed {
			continue
		}
		ev, err := joinearly.DecodeCommitted(lg)
		if err != nil {
			l.logger.Debug("ignoring a log that is not a Committed event", "block", lg.BlockNumber, "error", err)
			continue
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

// recordEvidence stores, for each round of [fromRound, toRound], the other
// overlays that committed in it, and updates the overlays-seen gauge.
func (l *JoinEarly) recordEvidence(evs []joinearly.CommitEvent, fromRound, toRound uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for r := fromRound; r <= toRound; r++ {
		if l.evidence[r] == nil {
			l.evidence[r] = make(map[common.Hash]struct{})
		}
	}
	for _, ev := range evs {
		if ev.Overlay == l.overlay || ev.Round < fromRound || ev.Round > toRound {
			continue
		}
		l.evidence[ev.Round][ev.Overlay] = struct{}{}
		l.logger.Debug("commit by another overlay on the join-early contract", "round", ev.Round, "overlay", ev.Overlay, "block", ev.Block)
	}
	var latest uint64
	for r := range l.evidence {
		latest = max(latest, r)
	}
	seen := make(map[common.Hash]struct{})
	for r, ovs := range l.evidence {
		if r+joinEarlyEvidenceRounds <= latest {
			delete(l.evidence, r)
			continue
		}
		for ov := range ovs {
			seen[ov] = struct{}{}
		}
	}
	l.metrics.OverlaysSeen.Set(float64(len(seen)))
}

// precedence reports whether the new contract comes first for commit
// round r: another overlay committed on it in one of the rounds r-N to
// r-1 (spec section 4).
func (l *JoinEarly) precedence(r uint64) bool {
	n := l.settings.PrecedenceRounds
	l.mu.Lock()
	defer l.mu.Unlock()
	for k := uint64(1); k <= n && k <= r; k++ {
		if len(l.evidence[r-k]) > 0 {
			return true
		}
	}
	return false
}

// joinEarlyMetrics are the lane's collectors.
type joinEarlyMetrics struct {
	Joins        prometheus.Counter
	Skips        *prometheus.CounterVec
	Precedence   *prometheus.CounterVec
	OldSkipped   prometheus.Counter
	OverlaysSeen prometheus.Gauge
	ReadErrors   *prometheus.CounterVec
}

func newJoinEarlyMetrics() joinEarlyMetrics {
	subsystem := "storageincentives"
	return joinEarlyMetrics{
		Joins: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "early_contract_joins_total",
			Help:      "Rounds in which the join-early lane committed on the early-live contract (wasp #1001).",
		}),
		Skips: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "early_contract_skips_total",
			Help:      "Rounds the join-early lane did not join, by reason (wasp #1001).",
		}, []string{"reason"}),
		Precedence: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "early_contract_precedence_total",
			Help:      "Rounds selected on the early-live contract, by whether it had precedence for the sample order (wasp #1001).",
		}, []string{"result"}),
		OldSkipped: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "early_contract_old_skipped_total",
			Help:      "Rounds selected on the current contract whose sample was not taken because the early-live contract had precedence and the second sample did not fit (wasp #1001).",
		}),
		OverlaysSeen: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "early_contract_overlays_seen",
			Help:      "Distinct overlays other than the node's own that committed on the early-live contract in the last 64 rounds read (wasp #1001).",
		}),
		ReadErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "early_contract_read_errors_total",
			Help:      "Failed reads of the early-live contract's Committed events, by read (round, watch, backfill; wasp #1001).",
		}, []string{"read"}),
	}
}

// Metrics returns the lane's collectors.
func (l *JoinEarly) Metrics() []prometheus.Collector {
	return m.PrometheusCollectorsFromFields(l.metrics)
}

// RevealerPair is the stop guard over the main and the lane Revealer
// (spec section 5): a stop waits for both reveals.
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

// errNoLaneContract: a lane round with no known contract, which a round
// committed by the lane cannot have (its contract is stored with its key).
var errNoLaneContract = errors.New("join-early: no contract known for the round")

// noLaneContract answers every call with errNoLaneContract.
type noLaneContract struct{}

func (noLaneContract) ReserveSalt(context.Context) ([]byte, error) { return nil, errNoLaneContract }
func (noLaneContract) IsPlaying(context.Context, uint8) (bool, error) {
	return false, errNoLaneContract
}
func (noLaneContract) IsWinner(context.Context) (bool, error) { return false, errNoLaneContract }
func (noLaneContract) Claim(context.Context, redistribution.ChunkInclusionProofs, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	return common.Hash{}, errNoLaneContract
}
func (noLaneContract) Commit(context.Context, []byte, uint64, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	return common.Hash{}, errNoLaneContract
}
func (noLaneContract) Reveal(context.Context, uint8, []byte, []byte, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	return common.Hash{}, errNoLaneContract
}
func (noLaneContract) CurrentRound(context.Context) (uint64, error) { return 0, errNoLaneContract }
func (noLaneContract) RoundAnchorAt(context.Context, uint64) ([]byte, error) {
	return nil, errNoLaneContract
}
func (noLaneContract) RoundAnchorAtElsewhere(context.Context, uint64) ([]byte, error) {
	return nil, errNoLaneContract
}
func (noLaneContract) EstimateCommit(context.Context, uint64) error { return errNoLaneContract }

// countClaimBlocking counts a skip behind a blocked nonce whose blocking
// transaction is a lane claim, still pending after its claim phase.
func (l *JoinEarly) countClaimBlocking(tx transaction.Service, nonce uint64) {
	for _, b := range tx.BlockedBefore(nonce + 1) {
		if b.Nonce != nonce {
			continue
		}
		st, err := tx.StoredTransaction(b.Hash)
		if err != nil || st.To == nil || *st.To != l.lane.Address || !strings.HasPrefix(st.Description, "claim win transaction") {
			return
		}
		l.skip(skipClaimBlocking)
		return
	}
}

// firstBlockedSkip reports whether a lane skip behind a blocked nonce in
// this phase and round is the first, for its own log line and count,
// apart from the main play's.
func (l *JoinEarly) firstBlockedSkip(phase PhaseType, round uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	last, ok := l.blockedLogged[phase]
	l.blockedLogged[phase] = round
	return !ok || last != round
}

// roundOnOtherChain reports whether a lane round was committed on a chain
// other than the lane's: its claim is not sent there.
func (l *JoinEarly) roundOnOtherChain(round uint64) (int64, bool) {
	l.state.mtx.Lock()
	defer l.state.mtx.Unlock()
	c := l.state.status.RoundData[round].ChainID
	if c == nil || l.chainID == 0 || *c == l.chainID {
		return 0, false
	}
	return *c, true
}
