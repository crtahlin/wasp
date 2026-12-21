// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/prometheus/client_golang/prometheus"
)

// The round tracker holds the round length L the node plays with and
// confirms it with the contracts (spec docs/experiments/chain-profile,
// section 5; #903): at start, at the first block of every round (a pin),
// and at the start of the reveal and the claim phase (the phase split).
//
// A read that answers and disagrees makes the node not play that round: it
// sends no claim in it, and no commit in it if the commit was not sent yet.
// The commit does not wait for the round's pin, so a pin that answers after
// the commit was sent does not stop that commit; the commit's own guard is
// waitForCommitRound. A reveal owed from a commit already mined is never
// held back (section 1). A disagreement that is confirmed, by the next
// check of the same kind or by another endpoint, stops every commit and
// claim for the rest of the run. A read that fails keeps today's
// behaviour: the node plays on its length. L never changes while the node runs: a stated
// L is fixed at start, and a learned one (auto) once two pins agree.
//
// A redistribution entry with from-block starts a new epoch with its own
// stated length (#1026, the contract-set-switch spec, section 4.4). The
// tracker keeps the round schedule of all epochs: Length is epoch 0's,
// every check takes its block and its prediction from the schedule, and
// the reads go to the contracts of the epoch of the block read. A round is
// named by its epoch and its number, and the per-round state is kept by
// the round's first block, because round numbers fall when the length
// rises.

// RoundSource says where the round length comes from (spec section 5.3).
type RoundSource string

const (
	// RoundSourceUnconfirmed: no check has confirmed the length since
	// start; with auto, no length is known yet.
	RoundSourceUnconfirmed RoundSource = "unconfirmed"
	// RoundSourceStated: a preset or a setting states the length, and a
	// check has confirmed it since start.
	RoundSourceStated RoundSource = "stated"
	// RoundSourceLearned: auto, and two pins agreed on the length.
	RoundSourceLearned RoundSource = "learned"
)

// readWindow is how far below a real head the round checks read: half of
// the about 128 blocks of state that providers with limited history keep
// (spec section 5.2).
const readWindow = 64

// preconfirmRounds is how many rounds before an epoch starts the tracker
// reads that epoch's contracts (#1026, spec section 4.4).
const preconfirmRounds = 4

// ErrRoundStructure is returned by CheckAtStart when the contract's round
// disagrees with the stated length twice.
var ErrRoundStructure = errors.New("the contract's round structure disagrees with the configured round length")

// RoundTrackerOptions configure a RoundTracker.
type RoundTrackerOptions struct {
	// Length is the stated round length of epoch 0; ignored with Auto.
	Length uint64
	// Later are the epochs after epoch 0, each with its stated length
	// (#1026); empty with one round length.
	Later []config.Epoch
	// EpochReader returns a reader of the given epoch's contracts at any
	// block, for the reads before that epoch starts (#1026); nil, or a
	// nil reader, reads nothing.
	EpochReader func(epoch int) redistribution.RoundReader
	// Auto learns the length from the contracts.
	Auto bool
	// Reader reads the contracts at explicit blocks; nil turns every
	// check off, and an auto tracker then never learns a length.
	Reader redistribution.RoundReader
	// Head reads a real head from the endpoint.
	Head func(ctx context.Context) (uint64, error)
	// BlockTime is the block time in use.
	BlockTime func() time.Duration
	// PhaseCheckBlocks is storage-incentives.phase-check-blocks.
	PhaseCheckBlocks uint64
	// LearnEveryBlocks is how many blocks apart a real head is read while
	// the length is not known: min(10, block-sync-interval).
	LearnEveryBlocks uint64
	// Validate checks a learned length against the block counts inside a
	// phase; a length it refuses stops play. Nil checks nothing.
	Validate func(length uint64) error
	// OnLearned is called once with a learned length.
	OnLearned func(length uint64)
	// OnConfirmed is called with the block of each agreeing check.
	OnConfirmed func(block uint64)
	// OwedAtStart reports a reveal owed from before the start, for the
	// start refusal's error. Nil: none.
	OwedAtStart func() (round, lastBlock uint64, ok bool)
	// Failures is the chain checks' shared counter: each disagreement is
	// also counted there, as round-length or phase-split (#907). Nil
	// counts nothing.
	Failures *chaincheck.Failures
	Logger   log.Logger
}

// splitResult is the state of one phase-split read.
type splitResult int

const (
	splitPending splitResult = iota + 1
	splitAgreed
	splitDisagreed
	splitFailed
)

// RoundTracker is the node's round length and its checks.
type RoundTracker struct {
	o       RoundTrackerOptions
	logger  log.Logger
	metrics roundMetrics

	mu     sync.Mutex
	length uint64
	// sched is the round schedule with epoch 0's length; rebuilt when
	// that length is learned
	sched       config.Schedule
	source      RoundSource
	confirmedAt uint64
	stopped     bool
	// lastMismatch is the round of the last disagreement, and of a learned
	// length that Validate refused; read only by LastMismatchRound (#916)
	lastMismatch     uint64
	haveLastMismatch bool
	// noPlay, logged and split are keyed by the round's first block
	noPlay map[uint64]struct{}
	// lastDisagreed: the last check of each kind disagreed, and no other
	// endpoint agreed; the next disagreement of that kind is confirmed.
	lastDisagreed map[string]bool
	logged        map[uint64]struct{}
	split         map[uint64]map[PhaseType]splitResult
	// epochStopped: a confirmed disagreement of an epoch's contracts read
	// before it started; no commit and no claim in it (#1026)
	epochStopped map[int]bool

	// learning (auto, length unknown)
	learnPrev struct {
		head, round uint64
		ok          bool
	}
	firstPin struct {
		round, boundary uint64
		ok              bool
	}
}

// NewRoundTracker returns a tracker; a stated length is in use at once.
func NewRoundTracker(o RoundTrackerOptions) *RoundTracker {
	if o.Logger == nil {
		o.Logger = log.Noop
	}
	if o.LearnEveryBlocks == 0 || o.LearnEveryBlocks > 10 {
		o.LearnEveryBlocks = 10
	}
	if o.PhaseCheckBlocks == 0 {
		o.PhaseCheckBlocks = DefaultPhaseCheckBlocks
	}
	t := &RoundTracker{
		o:             o,
		logger:        o.Logger.WithName(loggerName).Register(),
		metrics:       newRoundMetrics(),
		source:        RoundSourceUnconfirmed,
		noPlay:        make(map[uint64]struct{}),
		lastDisagreed: make(map[string]bool),
		logged:        make(map[uint64]struct{}),
		split:         make(map[uint64]map[PhaseType]splitResult),
		epochStopped:  make(map[int]bool),
	}
	if !o.Auto {
		t.length = o.Length
	}
	sched, err := t.scheduleOf(t.length)
	if err != nil {
		// the profile is checked at load (rule V4); a schedule refused
		// here means no play rather than play on a wrong one
		t.stopped = true
		t.logger.Error(err, "the round schedule is not valid; not playing")
		sched = config.OneEpoch(t.length)
	}
	t.sched = sched
	return t
}

// scheduleOf is the schedule with epoch 0's length l and the later epochs.
func (t *RoundTracker) scheduleOf(l uint64) (config.Schedule, error) {
	return config.NewSchedule(append([]config.Epoch{{Length: l}}, t.o.Later...)...)
}

// Schedule is the round schedule in use: epoch 0's length, 0 while auto
// has not learned it, and every later epoch's stated length.
func (t *RoundTracker) Schedule() config.Schedule {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sched
}

// StatedRoundTracker is a tracker of a stated length with every check off
// and the default phase-check interval, as the node played before #903.
func StatedRoundTracker(length uint64, blockTime func() time.Duration) *RoundTracker {
	return NewRoundTracker(RoundTrackerOptions{Length: length, BlockTime: blockTime})
}

// PhaseCheckBlocks is storage-incentives.phase-check-blocks.
func (t *RoundTracker) PhaseCheckBlocks() uint64 { return t.o.PhaseCheckBlocks }

// Length is epoch 0's round length, 0 while auto has not learned one. With
// one epoch it is the round length in use.
func (t *RoundTracker) Length() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.length
}

// Source is where the length comes from, and the block of the last
// agreeing read (0 while unconfirmed).
func (t *RoundTracker) Source() (RoundSource, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.source, t.confirmedAt
}

// MayPlay reports whether the node may send a new commit or a claim in the
// round of the epoch. It reflects the checks that have answered by now; it
// does not wait for one still running.
func (t *RoundTracker) MayPlay(epoch int, round uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.mayPlayLocked(epoch, round)
}

func (t *RoundTracker) mayPlayLocked(epoch int, round uint64) bool {
	if t.sched.Length(epoch) == 0 || t.stopped || t.epochStopped[epoch] {
		return false
	}
	_, skip := t.noPlay[t.sched.FirstBlock(epoch, round)]
	return !skip
}

// Stopped reports a confirmed disagreement: the node sends no commit and no
// claim for the rest of the run.
func (t *RoundTracker) Stopped() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopped
}

// EpochStopped reports a confirmed disagreement of the epoch's contracts,
// read before the epoch started: the node sends no commit and no claim in
// it (#1026).
func (t *RoundTracker) EpochStopped(epoch int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.epochStopped[epoch]
}

// LastMismatchRound is the round of the last disagreement since start,
// including a learned length that the block counts refused; false when
// there was none (#916).
func (t *RoundTracker) LastMismatchRound() (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastMismatch, t.haveLastMismatch
}

// ClaimAllowed reports whether the claim of the round of the epoch may be
// sent now. A phase-split read before the claim holds it back only when it
// has answered and disagrees; one that has not answered by now counts as
// failed (spec section 5.2).
func (t *RoundTracker) ClaimAllowed(epoch int, round uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.mayPlayLocked(epoch, round) {
		return false
	}
	key := t.sched.FirstBlock(epoch, round)
	if t.split[key][claim] == splitPending {
		t.split[key][claim] = splitFailed
		t.metrics.RoundCheckFailures.Inc()
		t.logger.Debug("the phase-split read before the claim has not answered; claiming on the node's own length", "round", round)
	}
	return true
}

func (t *RoundTracker) checksOn() bool { return t.o.Reader != nil && t.o.Head != nil }

func (t *RoundTracker) blockTime() time.Duration {
	if t.o.BlockTime == nil {
		return time.Second
	}
	if bt := t.o.BlockTime(); bt > 0 {
		return bt
	}
	return time.Second
}

// interval is the time between two attempts to find a real head at or
// past a boundary: the phase-check interval.
func (t *RoundTracker) interval(length uint64) time.Duration {
	return phaseCheckInterval(length, t.o.PhaseCheckBlocks, t.blockTime())
}

// LearnInterval is the time between two reads while auto has no length.
func (t *RoundTracker) LearnInterval() time.Duration {
	return t.blockTime() * time.Duration(t.o.LearnEveryBlocks)
}

// waitHead reads real heads until one is at or past atLeast, and gives up
// when one is at or past end, or ctx ends.
func (t *RoundTracker) waitHead(ctx context.Context, atLeast, end, length uint64) (uint64, bool) {
	for {
		h, err := t.o.Head(ctx)
		if err == nil {
			if h >= end {
				return h, false
			}
			if h >= atLeast {
				return h, true
			}
		}
		timer := time.NewTimer(t.interval(length))
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, false
		case <-timer.C:
		}
	}
}

// read is one contract read and the answer the node's length predicts.
type read struct {
	what string
	want uint64
	do   func(ctx context.Context, elsewhere bool) (uint64, error)
}

type answer struct {
	read
	got uint64
	err error
}

func (t *RoundTracker) roundRead(block, want uint64) read {
	return read{
		what: fmt.Sprintf("Redistribution.currentRound() at block %d", block),
		want: want,
		do:   func(ctx context.Context, e bool) (uint64, error) { return t.o.Reader.RoundAt(ctx, block, e) },
	}
}

func (t *RoundTracker) oracleRead(block, want uint64) read {
	return read{
		what: fmt.Sprintf("PriceOracle.currentRound() at block %d", block),
		want: want,
		do:   func(ctx context.Context, e bool) (uint64, error) { return t.o.Reader.OracleRoundAt(ctx, block, e) },
	}
}

func (t *RoundTracker) phaseRead(p redistribution.Phase, block uint64) read {
	return read{
		what: fmt.Sprintf("Redistribution.%s at block %d", p, block),
		want: 1,
		do: func(ctx context.Context, e bool) (uint64, error) {
			v, err := t.o.Reader.PhaseAt(ctx, p, block, e)
			if v {
				return 1, err
			}
			return 0, err
		},
	}
}

// outcome of a set of reads.
type outcome int

const (
	outcomeAgreed outcome = iota + 1
	outcomeDisagreed
	outcomeFailed
)

// evaluate runs the reads on the endpoint in use. Any answer that differs
// from the prediction is a disagreement, even when another read failed.
func evaluate(ctx context.Context, reads []read) (outcome, []answer) {
	var (
		disagreed []answer
		failed    []answer
	)
	for _, r := range reads {
		got, err := r.do(ctx, false)
		a := answer{read: r, got: got, err: err}
		switch {
		case err != nil:
			failed = append(failed, a)
		case got != r.want:
			disagreed = append(disagreed, a)
		}
	}
	switch {
	case len(disagreed) > 0:
		return outcomeDisagreed, disagreed
	case len(failed) > 0:
		return outcomeFailed, failed
	default:
		return outcomeAgreed, nil
	}
}

// elsewhere repeats the disagreeing reads on another endpoint. confirmed:
// another endpoint gave the same answer; agreed: another endpoint gave the
// predicted answer to every read. Both false when there is no other
// endpoint or it did not answer.
func elsewhere(ctx context.Context, disagreed []answer) (confirmed, agreed bool) {
	agreed = true
	for _, a := range disagreed {
		got, err := a.do(ctx, true)
		switch {
		case err != nil:
			agreed = false
		case got == a.got:
			return true, false
		case got != a.want:
			agreed = false
		}
	}
	return false, agreed
}

func describe(answers []answer) string {
	parts := make([]string, 0, len(answers))
	for _, a := range answers {
		if a.err != nil {
			parts = append(parts, fmt.Sprintf("%s: %v", a.what, a.err))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s answered %d, %d expected", a.what, a.got, a.want))
	}
	return strings.Join(parts, "; ")
}

// settle runs a check of one kind for a round, records its outcome, and
// returns it.
func (t *RoundTracker) settle(ctx context.Context, kind string, epoch int, round, block uint64, reads []read) outcome {
	out, answers := evaluate(ctx, reads)
	switch out {
	case outcomeAgreed:
		t.agreed(kind, block)
	case outcomeFailed:
		t.failed(kind, round, describe(answers))
	case outcomeDisagreed:
		confirmed, agreed := elsewhere(ctx, answers)
		t.disagreed(kind, epoch, round, describe(answers), confirmed, agreed)
	}
	return out
}

func (t *RoundTracker) agreed(kind string, block uint64) {
	t.mu.Lock()
	delete(t.lastDisagreed, kind)
	changed := false
	if block > t.confirmedAt {
		t.confirmedAt = block
	}
	src := RoundSourceStated
	if t.o.Auto {
		src = RoundSourceLearned
	}
	if t.source != src {
		t.source, changed = src, true
	}
	length := t.length
	t.mu.Unlock()

	if changed {
		t.logger.Info("round length confirmed by the contracts", "length", length, "source", src, "block", block)
	} else {
		t.logger.Debug("round check agrees", "check", kind, "length", length, "block", block)
	}
	if t.o.OnConfirmed != nil {
		t.o.OnConfirmed(block)
	}
}

func (t *RoundTracker) failed(kind string, round uint64, why string) {
	t.metrics.RoundCheckFailures.Inc()
	t.logger.Debug("round check could not be read; playing on the node's own length", "check", kind, "round", round, "reason", why)
}

// disagreed records a disagreement of a check of kind for the round: no
// claim in the round, and no commit in it if it was not sent yet; a
// confirmed disagreement stops every commit and claim for the rest of the
// run.
func (t *RoundTracker) disagreed(kind string, epoch int, round uint64, why string, confirmedElsewhere, agreedElsewhere bool) {
	t.metrics.RoundStructureMismatch.Inc()
	t.o.Failures.Fail(checkName(kind))

	t.mu.Lock()
	key := t.sched.FirstBlock(epoch, round)
	t.noPlay[key] = struct{}{}
	t.lastMismatch, t.haveLastMismatch = round, true
	confirmed := confirmedElsewhere || (!agreedElsewhere && t.lastDisagreed[kind])
	if agreedElsewhere {
		delete(t.lastDisagreed, kind)
	} else {
		t.lastDisagreed[kind] = true
	}
	stopsNow := confirmed && !t.stopped
	if confirmed {
		t.stopped = true
	}
	_, logged := t.logged[key]
	t.logged[key] = struct{}{}
	length := t.sched.Length(epoch)
	t.mu.Unlock()

	if logged && !stopsNow {
		return
	}
	if stopsNow {
		t.logger.Error(nil, "the contracts' round structure disagrees with the node's, confirmed; no commit and no claim for the rest of the run (an owed reveal is still sent); restart with the correct redistribution-blocks-per-round, or auto",
			"check", kind, "round", round, "length", length, "reason", why)
		return
	}
	t.logger.Error(nil, "the contracts' round structure disagrees with the node's; no claim in this round, and no commit if it was not sent yet (an owed reveal is still sent)",
		"check", kind, "round", round, "length", length, "reason", why, "another_endpoint_agrees", agreedElsewhere)
}

// checkName is the chain check a round check of kind reports to: the
// phase-split reads are check 5; the start read, the pins and learning
// read currentRound(), which is check 4 and, in the same read, check 6
// (spec section 12).
func checkName(kind string) string {
	if strings.HasPrefix(kind, "phase-split") {
		return chaincheck.PhaseSplit
	}
	return chaincheck.RoundLength
}

// CheckAtStart confirms a stated length at start (checks 4 and 6, spec
// section 5.3): currentRound() at a real head h must equal h / L. A read
// that disagrees is read again, on another endpoint when there is one,
// otherwise at the next real head; only a second disagreement refuses the
// start. A read that fails keeps today's behaviour: the node starts.
func (t *RoundTracker) CheckAtStart(ctx context.Context) error {
	sched := t.Schedule()
	if t.Length() == 0 || !t.checksOn() {
		return nil
	}
	h, err := t.o.Head(ctx)
	if err != nil {
		t.failed("start", 0, fmt.Sprintf("real head: %v", err))
		return nil
	}
	// the head's epoch, its length and its round: block / L of that epoch
	epoch, want, _ := sched.At(h)
	l := sched.Length(epoch)
	first := t.roundRead(h, want)
	got, err := first.do(ctx, false)
	switch {
	case err != nil:
		t.failed("start", want, err.Error())
		return nil
	case got == first.want:
		t.agreed("start", h)
		return nil
	}
	t.metrics.RoundStructureMismatch.Inc()
	t.o.Failures.Fail(chaincheck.RoundLength)
	t.logger.Warning("the contract's round disagrees with the configured round length; reading again", "length", l, "head", h, "contract_round", got, "expected_round", want)

	// the second read: another endpoint, or the same at the next head
	h2, want2 := h, want
	got2, err := first.do(ctx, true)
	if err != nil {
		h2, err = t.nextHead(ctx, h)
		if err != nil {
			t.failed("start", want, fmt.Sprintf("second read: %v", err))
			return nil
		}
		_, want2, _ = sched.At(h2)
		got2, err = t.roundRead(h2, want2).do(ctx, false)
		if err != nil {
			t.failed("start", want2, fmt.Sprintf("second read: %v", err))
			return nil
		}
	}
	if got2 == want2 {
		t.logger.Warning("the second read agrees with the configured round length; starting", "length", l, "head", h2)
		t.agreed("start", h2)
		return nil
	}
	t.metrics.RoundStructureMismatch.Inc()
	t.o.Failures.Fail(chaincheck.RoundLength)
	msg := fmt.Sprintf("with %d-block rounds the head %d is in round %d, but Redistribution.currentRound() answered %d (and %d at block %d on a second read); set redistribution-blocks-per-round (storage-incentives.blocks-per-round) to the deployment's round length, or to auto",
		l, h, want, got, got2, h2)
	if t.o.OwedAtStart != nil {
		if round, last, ok := t.o.OwedAtStart(); ok {
			msg += fmt.Sprintf("; a reveal is owed for round %d and must be mined by block %d", round, last)
		}
	}
	return fmt.Errorf("%w: %s", ErrRoundStructure, msg)
}

// nextHead waits for a real head above h, for at most a few block times.
func (t *RoundTracker) nextHead(ctx context.Context, h uint64) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*t.blockTime()+time.Second)
	defer cancel()
	for {
		timer := time.NewTimer(t.blockTime())
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
		h2, err := t.o.Head(ctx)
		if err == nil && h2 > h {
			return h2, nil
		}
	}
}

// Pin confirms the length at the first block B of the round of the epoch
// (spec section 5.2): currentRound() at a real head h equals the round of
// h (check 6), and both contracts answer the round of B - 1 at B - 1 and
// round at B (check 4). The round of a block is the schedule's: at the
// first round of an epoch, B - 1 is the last round of the epoch before,
// read on that epoch's contracts (#1026). It waits for a real head at or
// past B while B - 1 is still inside the read window, or until ctx ends.
func (t *RoundTracker) Pin(ctx context.Context, epoch int, round uint64) {
	sched := t.Schedule()
	l := sched.Length(epoch)
	b := sched.FirstBlock(epoch, round)
	if l == 0 || b == 0 || !t.checksOn() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, t.blockTime()*time.Duration(l))
	defer cancel()
	// a head at b + readWindow or later has b - 1 outside the read window
	h, ok := t.waitHead(ctx, b, b+readWindow, l)
	if !ok {
		t.failed("pin", round, fmt.Sprintf("no real head from block %d to %d, where block %d is within %d blocks", b, b+readWindow-1, b-1, readWindow))
		return
	}
	_, atHead, _ := sched.At(h)
	_, before, _ := sched.At(b - 1)
	t.settle(ctx, "pin", epoch, round, h, []read{
		t.roundRead(h, atHead),
		t.roundRead(b-1, before),
		t.roundRead(b, round),
		t.oracleRead(b-1, before),
		t.oracleRead(b, round),
	})
}

// PreconfirmNext reads, from preconfirmRounds rounds before the next epoch
// starts, currentRound() of that epoch's Redistribution and PriceOracle at
// a real head h and compares it with h / L1 (#1026, spec section 4.4): the
// contracts are deployed before the epoch and already count rounds with
// their own length. The agent calls it once per round. A disagreement is
// logged and counted and does not stop play before the epoch; confirmed,
// by the next read or by another endpoint, the node sends no commit and no
// claim in that epoch. A reveal owed is still sent.
func (t *RoundTracker) PreconfirmNext(ctx context.Context, epoch int, round uint64) {
	sched := t.Schedule()
	next := epoch + 1
	if t.o.EpochReader == nil || t.o.Head == nil || next >= sched.Epochs() || sched.Length(epoch) == 0 {
		return
	}
	start, l1 := sched.Epoch(next).FromBlock, sched.Epoch(next).Length
	first := sched.FirstBlock(epoch, round)
	if first >= start || start-first > preconfirmRounds*sched.Length(epoch) {
		return
	}
	reader := t.o.EpochReader(next)
	if reader == nil {
		return
	}
	h, err := t.o.Head(ctx)
	if err != nil {
		t.failed(kindNextEpoch, round, fmt.Sprintf("real head: %v", err))
		return
	}
	if h >= start {
		// the epoch has started; its pins check it now
		return
	}
	reads := []read{
		{
			what: fmt.Sprintf("Redistribution.currentRound() of the contracts from block %d, at block %d", start, h),
			want: h / l1,
			do:   func(ctx context.Context, e bool) (uint64, error) { return reader.RoundAt(ctx, h, e) },
		},
		{
			what: fmt.Sprintf("PriceOracle.currentRound() of the contracts from block %d, at block %d", start, h),
			want: h / l1,
			do:   func(ctx context.Context, e bool) (uint64, error) { return reader.OracleRoundAt(ctx, h, e) },
		},
	}
	out, answers := evaluate(ctx, reads)
	switch out {
	case outcomeAgreed:
		t.mu.Lock()
		delete(t.lastDisagreed, nextEpochKind(next))
		t.mu.Unlock()
		t.logger.Debug("the next round length's contracts agree", "from_block", start, "length", l1, "block", h)
	case outcomeFailed:
		t.failed(kindNextEpoch, round, describe(answers))
	case outcomeDisagreed:
		confirmed, agreed := elsewhere(ctx, answers)
		t.nextEpochDisagreed(next, start, l1, describe(answers), confirmed, agreed)
	}
}

// kindNextEpoch is the check kind of the reads of PreconfirmNext.
const kindNextEpoch = "next-epoch"

func nextEpochKind(epoch int) string { return fmt.Sprintf("%s-%d", kindNextEpoch, epoch) }

// nextEpochDisagreed records a disagreement of the next epoch's contracts:
// confirmed, no commit and no claim in that epoch.
func (t *RoundTracker) nextEpochDisagreed(epoch int, start, l1 uint64, why string, confirmedElsewhere, agreedElsewhere bool) {
	t.metrics.RoundStructureMismatch.Inc()
	t.o.Failures.Fail(chaincheck.RoundLength)

	kind := nextEpochKind(epoch)
	t.mu.Lock()
	confirmed := confirmedElsewhere || (!agreedElsewhere && t.lastDisagreed[kind])
	if agreedElsewhere {
		delete(t.lastDisagreed, kind)
	} else {
		t.lastDisagreed[kind] = true
	}
	if confirmed {
		t.epochStopped[epoch] = true
	}
	t.mu.Unlock()

	if confirmed {
		t.logger.Error(nil, "the contracts of the next round length disagree with it, confirmed; no commit and no claim from its first block on (an owed reveal is still sent); check the from-block and round-length of the profile's redistribution entry",
			"from_block", start, "length", l1, "reason", why)
		return
	}
	t.logger.Error(nil, "the contracts of the next round length disagree with it; play continues until its first block, and stops from it if the next read disagrees too",
		"from_block", start, "length", l1, "reason", why, "another_endpoint_agrees", agreedElsewhere)
}

// PhaseSplit confirms that the reveal or the claim phase of the round of
// the epoch starts where the length puts it (check 5, spec section 5.2).
// It never holds back a send: the reveal does not ask, and the claim asks
// ClaimAllowed, which waits for nothing.
func (t *RoundTracker) PhaseSplit(ctx context.Context, epoch int, round uint64, phase PhaseType) {
	sched := t.Schedule()
	l := sched.Length(epoch)
	if l == 0 || !t.checksOn() {
		return
	}
	revealStart, claimStart := sched.PhaseBlocks(epoch, round)
	var (
		b, end      uint64
		before, now redistribution.Phase
	)
	switch phase {
	case reveal:
		b, end = revealStart, claimStart
		before, now = redistribution.PhaseCommit, redistribution.PhaseReveal
	case claim:
		ne, nr := sched.Next(epoch, round)
		b, end = claimStart, sched.FirstBlock(ne, nr)
		before, now = redistribution.PhaseReveal, redistribution.PhaseClaim
	default:
		return
	}
	setSplit := func(r splitResult) bool { return t.setSplit(epoch, round, phase, r) }
	setSplit(splitPending)
	ctx, cancel := context.WithTimeout(ctx, t.blockTime()*time.Duration(l))
	defer cancel()

	kind := "phase-split-" + phase.String()
	h, ok := t.waitHead(ctx, b, end, l)
	if !ok {
		if setSplit(splitFailed) {
			t.failed(kind, round, "no real head at or past the phase start before the phase ended")
		}
		return
	}
	if h-(b-1) > readWindow {
		if setSplit(splitFailed) {
			t.failed(kind, round, fmt.Sprintf("block %d is more than %d blocks below the head %d", b-1, readWindow, h))
		}
		return
	}
	reads := []read{t.phaseRead(before, b-1), t.phaseRead(now, b)}
	out, answers := evaluate(ctx, reads)
	switch out {
	case outcomeAgreed:
		setSplit(splitAgreed)
		t.agreed(kind, h)
	case outcomeFailed:
		if setSplit(splitFailed) {
			t.failed(kind, round, describe(answers))
		}
	case outcomeDisagreed:
		setSplit(splitDisagreed)
		confirmed, agreed := elsewhere(ctx, answers)
		t.disagreed(kind, epoch, round, describe(answers), confirmed, agreed)
	}
}

// setSplit records a phase-split result. A failure is recorded only while
// the read is pending, so ClaimAllowed and the read count it once; the
// result reports whether it was recorded. Rounds whose first block is more
// than 2 rounds back are dropped, and their no-play marks more than 8.
func (t *RoundTracker) setSplit(epoch int, round uint64, phase PhaseType, r splitResult) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	key, l := t.sched.FirstBlock(epoch, round), t.sched.Length(epoch)
	for old := range t.split {
		if old+2*l < key {
			delete(t.split, old)
		}
	}
	for old := range t.noPlay {
		if old+8*l < key {
			delete(t.noPlay, old)
			delete(t.logged, old)
		}
	}
	m, ok := t.split[key]
	if !ok {
		m = make(map[PhaseType]splitResult)
		t.split[key] = m
	}
	if r == splitFailed && m[phase] != splitPending {
		return false
	}
	m[phase] = r
	return true
}

// LearnTick is one step of learning the length (auto, spec section 5.3):
// it reads currentRound() at a real head; when the answer moved from
// r - 1 to r since the last head, it pins the boundary B between them by
// halving, checks PriceOracle at B - 1 and B, and takes L = B / r. Two
// pins of consecutive rounds that agree (B2 - B = L) set the length.
func (t *RoundTracker) LearnTick(ctx context.Context) {
	if t.Length() != 0 || t.Stopped() || !t.checksOn() {
		return
	}
	h, err := t.o.Head(ctx)
	if err != nil {
		t.failed("learn", 0, fmt.Sprintf("real head: %v", err))
		return
	}
	// epoch 0's length is learned in epoch 0 only: at a later epoch's
	// blocks the contracts count with that epoch's stated length (#1026)
	if len(t.o.Later) > 0 && h >= t.o.Later[0].FromBlock {
		t.failed("learn", 0, fmt.Sprintf("the head %d is past block %d, where a stated round length starts; epoch 0's length can no longer be learned", h, t.o.Later[0].FromBlock))
		return
	}
	c, err := t.o.Reader.RoundAt(ctx, h, false)
	if err != nil {
		t.failed("learn", 0, err.Error())
		return
	}
	t.mu.Lock()
	prev := t.learnPrev
	t.learnPrev.head, t.learnPrev.round, t.learnPrev.ok = h, c, true
	t.mu.Unlock()
	if !prev.ok || h <= prev.head || c != prev.round+1 {
		return
	}

	lo, hi := prev.head, h
	if hi-lo > readWindow {
		lo = hi - readWindow
		r, err := t.o.Reader.RoundAt(ctx, lo, false)
		switch {
		case err != nil:
			t.failed("learn", c, err.Error())
			return
		case r != c-1:
			t.failed("learn", c, fmt.Sprintf("the round change is more than %d blocks below the head %d", readWindow, h))
			return
		}
	}
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		r, err := t.o.Reader.RoundAt(ctx, mid, false)
		switch {
		case err != nil:
			t.failed("learn", c, err.Error())
			return
		case r == c:
			hi = mid
		case r == c-1:
			lo = mid
		default:
			t.learnDisagreed(c, fmt.Sprintf("Redistribution.currentRound() at block %d answered %d, between rounds %d and %d", mid, r, c-1, c))
			return
		}
	}
	b := hi
	o1, err1 := t.o.Reader.OracleRoundAt(ctx, b-1, false)
	o2, err2 := t.o.Reader.OracleRoundAt(ctx, b, false)
	if err := errors.Join(err1, err2); err != nil {
		t.failed("learn", c, err.Error())
		return
	}
	if o1 != c-1 || o2 != c {
		t.learnDisagreed(c, fmt.Sprintf("Redistribution changes to round %d at block %d, but PriceOracle.currentRound() answered %d at block %d and %d at block %d", c, b, o1, b-1, o2, b))
		return
	}
	if b%c != 0 {
		t.learnDisagreed(c, fmt.Sprintf("round %d starts at block %d, which is not a multiple of %d: rounds do not start at block 0", c, b, c))
		return
	}
	l := b / c

	t.mu.Lock()
	first := t.firstPin
	t.firstPin.round, t.firstPin.boundary, t.firstPin.ok = c, b, true
	t.mu.Unlock()
	if !first.ok || first.round+1 != c {
		t.logger.Debug("round change pinned; waiting for the next one", "round", c, "block", b, "length", l)
		return
	}
	if b-first.boundary != l {
		t.learnDisagreed(c, fmt.Sprintf("rounds %d and %d start at blocks %d and %d, %d blocks apart, but %d / %d gives %d", first.round, c, first.boundary, b, b-first.boundary, b, c, l))
		return
	}
	sched, schedErr := t.scheduleOf(l)
	if schedErr != nil {
		t.metrics.RoundStructureMismatch.Inc()
		t.o.Failures.Fail(chaincheck.RoundLength)
		t.mu.Lock()
		t.stopped = true
		t.lastMismatch, t.haveLastMismatch = c, true
		t.mu.Unlock()
		t.logger.Error(schedErr, "the round length learned from the contracts does not fit the profile's later round lengths; not playing for the rest of the run", "length", l)
		return
	}
	if t.o.Validate != nil {
		if err := t.o.Validate(l); err != nil {
			t.metrics.RoundStructureMismatch.Inc()
			t.o.Failures.Fail(chaincheck.RoundLength)
			t.mu.Lock()
			t.stopped = true
			t.lastMismatch, t.haveLastMismatch = c, true
			t.mu.Unlock()
			t.logger.Error(err, "the round length learned from the contracts does not fit the configured block counts; not playing for the rest of the run", "length", l)
			return
		}
	}

	t.mu.Lock()
	t.length = l
	t.sched = sched
	t.mu.Unlock()
	t.logger.Info("round length learned from the contracts", "length", l, "rounds", fmt.Sprintf("%d, %d", first.round, c), "boundaries", fmt.Sprintf("%d, %d", first.boundary, b))
	if t.o.OnLearned != nil {
		t.o.OnLearned(l)
	}
	t.agreed("learn", h)
}

func (t *RoundTracker) learnDisagreed(round uint64, why string) {
	t.metrics.RoundStructureMismatch.Inc()
	t.o.Failures.Fail(chaincheck.RoundLength)
	t.mu.Lock()
	t.firstPin.ok = false
	t.lastMismatch, t.haveLastMismatch = round, true
	t.mu.Unlock()
	t.logger.Error(nil, "the contracts' round structure is not one this node can learn; still not playing", "round", round, "reason", why)
}

type roundMetrics struct {
	// RoundStructureMismatch counts round checks that answered and
	// disagreed with the node's round length (#903).
	RoundStructureMismatch prometheus.Counter
	// RoundCheckFailures counts round checks that could not be read; the
	// node then plays on its length, as before (#903).
	RoundCheckFailures prometheus.Counter
}

func newRoundMetrics() roundMetrics {
	return roundMetrics{
		RoundStructureMismatch: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: "storageincentives",
			Name:      "round_structure_mismatch_total",
			Help:      "Round checks whose contract answer disagreed with the node's round length; no claim in that round, and no commit if it was not sent yet (wasp #903).",
		}),
		RoundCheckFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: "storageincentives",
			Name:      "round_check_failures_total",
			Help:      "Round checks that could not be read; the node plays on its round length as before (wasp #903).",
		}),
	}
}

// Metrics returns the tracker's collectors.
func (t *RoundTracker) Metrics() []prometheus.Collector {
	return m.PrometheusCollectorsFromFields(t.metrics)
}
