// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/prometheus/client_golang/prometheus"
)

// The block order check follows the real heads the node reads and keeps
// the highest one it has confirmed, in the state store (spec
// docs/experiments/chain-profile, section 7, check 8; #912).
//
// A real head more than stepBackBlocks below that record is a step back:
// the node does not play (no new commit, no claim; a reveal owed from a
// commit already mined is still sent, see the Revealer). The next real
// head also that far below confirms it; play then stays off until a real
// head is at or above the record again, and resumes at the next round.
// A step back that the next head does not confirm costs the current round
// only. A forward jump is logged and counted and changes nothing.
//
// The record is raised only from a confirmed head: a head is confirmed
// when a later read gives the same head or a higher one, so one read that
// reports a head far ahead cannot raise it.

// highestHeadKey is the state-store key of the highest confirmed head. It
// is its own key, so that --resync can clear it and nothing else.
const highestHeadKey = "redistribution_highest_head"

// stepBackBlocks is how far below the record a real head may be before it
// is a step back: the read window of the round checks, deeper than any
// reorganisation the chains in scope have (spec section 7).
const stepBackBlocks = readWindow

// HighestHead is the highest confirmed real head and when it was read.
type HighestHead struct {
	Block uint64 `json:"block"`
	// SeenAt is the wall-clock time the head was read, in unix seconds.
	SeenAt int64 `json:"seenAt"`
}

// ClearHighestHead removes the record of the highest head seen. --resync
// calls it, so that the step-back check starts again from a new numbering
// of the chain; it removes nothing else (spec section 7, "Recovery after
// a confirmed renumbering").
func ClearHighestHead(store storage.StateStorer) error {
	if err := store.Delete(highestHeadKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("clear the highest head seen: %w", err)
	}
	return nil
}

// stepState is where the node is in a step back.
type stepState int

const (
	stepNone stepState = iota
	stepUnconfirmed
	stepConfirmed
)

// BlockOrderOptions configure a BlockOrder.
type BlockOrderOptions struct {
	// Store keeps the record across restarts.
	Store storage.StateStorer
	// BlockTime is the block time in use.
	BlockTime func() time.Duration
	// Length is the round length in use, 0 while unknown; used when
	// Schedule is nil.
	Length func() uint64
	// Schedule is the round schedule in use (#1026); nil is one epoch of
	// Length.
	Schedule func() config.Schedule
	Logger   log.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Failures is the chain checks' shared counter: a step back, a
	// forward jump and a postage block past the next round's start are
	// also counted there as block-continuity (check 8, #907). Nil counts
	// nothing.
	Failures *chaincheck.Failures
}

// BlockOrder is the block order check. A BlockOrder without a store
// (inertBlockOrder) checks nothing and lets the node play, as before #912.
type BlockOrder struct {
	o       BlockOrderOptions
	active  bool
	logger  log.Logger
	metrics blockOrderMetrics

	mu         sync.Mutex
	record     HighestHead
	haveRecord bool
	candidate  struct {
		block uint64
		at    time.Time
		ok    bool
	}
	last struct {
		block uint64
		at    time.Time
		ok    bool
	}
	state stepState
	// skipFrom: no play in rounds whose first block is below it, the first
	// block of the round after the one in which a step back ended. A block,
	// not a round number, because round numbers fall when the round length
	// rises (#1026).
	skipFrom   uint64
	haveSkip   bool
	onStepBack []func()
	onJump     []func()
}

func inertBlockOrder() *BlockOrder {
	return &BlockOrder{logger: log.Noop, metrics: newBlockOrderMetrics()}
}

// NewBlockOrder returns a block order check with the record loaded from
// the store. A stored record that cannot be read counts as none.
func NewBlockOrder(o BlockOrderOptions) *BlockOrder {
	if o.Logger == nil {
		o.Logger = log.Noop
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	b := &BlockOrder{
		o:       o,
		active:  o.Store != nil,
		logger:  o.Logger.WithName(loggerName).Register(),
		metrics: newBlockOrderMetrics(),
	}
	if !b.active {
		return b
	}
	var rec HighestHead
	switch err := o.Store.Get(highestHeadKey, &rec); {
	case err == nil:
		b.record, b.haveRecord = rec, true
		// a forward jump after a restart is measured from the record
		b.last.block, b.last.at, b.last.ok = rec.Block, time.Unix(rec.SeenAt, 0), true
	case !errors.Is(err, storage.ErrNotFound):
		b.logger.Error(err, "ignoring the stored highest head seen")
	}
	return b
}

func (b *BlockOrder) blockTime() time.Duration {
	if b.o.BlockTime != nil {
		if bt := b.o.BlockTime(); bt > 0 {
			return bt
		}
	}
	return time.Second
}

// schedule is the round schedule in use.
func (b *BlockOrder) schedule() config.Schedule {
	if b.o.Schedule != nil {
		return b.o.Schedule()
	}
	var l uint64
	if b.o.Length != nil {
		l = b.o.Length()
	}
	return config.OneEpoch(l)
}

// lengthAt is the round length at block, 0 while unknown.
func lengthAt(s config.Schedule, block uint64) uint64 {
	e, _, ok := s.At(block)
	if !ok {
		return 0
	}
	return s.Length(e)
}

// setOnStepBack adds what is called, outside the lock, when a step back
// starts; the callbacks run in the order they were added.
func (b *BlockOrder) setOnStepBack(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onStepBack = append(b.onStepBack, f)
}

// setOnJump adds what is called, outside the lock, when a forward jump is
// logged (#933).
func (b *BlockOrder) setOnJump(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onJump = append(b.onJump, f)
}

// Observe compares a real head the node has read with the record. It
// makes no call of its own.
func (b *BlockOrder) Observe(head uint64) {
	if !b.active {
		return
	}
	now := b.o.Now()
	sched := b.schedule()

	b.mu.Lock()
	var (
		jumpFrom, jumpThreshold uint64
		jumped                  bool
	)
	// measured from the last head, or from the record when the last head
	// was below it, so that heads coming back after a step back are not a
	// jump
	ref, refAt, haveRef := b.last.block, b.last.at, b.last.ok
	if b.haveRecord && (!haveRef || b.record.Block > ref) {
		ref, refAt, haveRef = b.record.Block, time.Unix(b.record.SeenAt, 0), true
	}
	if haveRef && head > ref {
		expected := uint64(0)
		if elapsed := now.Sub(refAt); elapsed > 0 {
			expected = uint64(elapsed / b.blockTime())
		}
		// at least 4 blocks while the round length is unknown, so two
		// reads within one block time are not a jump; across a change of
		// the round length, two rounds of the larger length (#1026)
		l := max(lengthAt(sched, ref), lengthAt(sched, head))
		jumpThreshold = max(2*l, 4*max(expected, 1))
		if head-ref > jumpThreshold {
			jumped, jumpFrom = true, ref
		}
	}
	b.last.block, b.last.at, b.last.ok = head, now, true

	if b.haveRecord && head+stepBackBlocks < b.record.Block {
		started := b.state == stepNone
		confirmedNow := b.state == stepUnconfirmed
		if started {
			b.state = stepUnconfirmed
		} else {
			b.state = stepConfirmed
		}
		b.candidate.ok = false
		record := b.record.Block
		onStepBack := b.onStepBack
		onJump := b.onJump
		b.mu.Unlock()

		b.logJump(jumped, jumpFrom, head, jumpThreshold, onJump)
		switch {
		case started:
			b.metrics.BlockOrderErrors.Inc()
			b.o.Failures.Fail(chaincheck.BlockContinuity)
			b.logger.Error(nil, "the chain head is more than 64 blocks below the highest head seen; not playing until it is back (an owed reveal is still sent). A lagging blockchain rpc endpoint, or a renumbering of the chain, causes this; after a renumbering, restart with --resync",
				"head", head, "highest_seen", record)
			for _, f := range onStepBack {
				f()
			}
		case confirmedNow:
			b.logger.Debug("step back confirmed by the next head", "head", head, "highest_seen", record)
		}
		return
	}

	// An unconfirmed step back ends at the first head within 64 blocks of
	// the record; a confirmed one only at a head at or above it.
	var resumed, wasConfirmed bool
	if b.state != stepNone && (b.state == stepUnconfirmed || head >= b.record.Block) {
		resumed, wasConfirmed = true, b.state == stepConfirmed
		b.state = stepNone
		if e, r, ok := sched.At(head); ok {
			ne, nr := sched.Next(e, r)
			b.skipFrom, b.haveSkip = sched.FirstBlock(ne, nr), true
		}
	}

	// raise the record from a confirmed head
	var save *HighestHead
	if b.candidate.ok && head >= b.candidate.block && (!b.haveRecord || b.candidate.block > b.record.Block) {
		b.record = HighestHead{Block: b.candidate.block, SeenAt: b.candidate.at.Unix()}
		b.haveRecord = true
		rec := b.record
		save = &rec
	}
	if !b.haveRecord || head > b.record.Block {
		b.candidate.block, b.candidate.at, b.candidate.ok = head, now, true
	} else {
		b.candidate.ok = false
	}
	onJump := b.onJump
	b.mu.Unlock()

	b.logJump(jumped, jumpFrom, head, jumpThreshold, onJump)
	switch {
	case resumed && wasConfirmed:
		b.logger.Info("the chain head is back at the highest head seen; playing again from the next round", "head", head)
	case resumed:
		b.logger.Info("the step back was not confirmed: the next chain head is within 64 blocks of the highest head seen; playing again from the next round", "head", head)
	}
	if save != nil {
		if err := b.o.Store.Put(highestHeadKey, save); err != nil {
			b.logger.Debug("recording the highest head seen", "error", err)
		}
	}
}

func (b *BlockOrder) logJump(jumped bool, from, head, threshold uint64, onJump []func()) {
	if !jumped {
		return
	}
	b.metrics.BlockForwardJumps.Inc()
	b.o.Failures.Fail(chaincheck.BlockContinuity)
	b.logger.Warning("the chain head jumped forward by more than expected; rounds in between are not played", "from", from, "head", head, "blocks", head-from, "threshold", threshold)
	for _, f := range onJump {
		f()
	}
}

// MayPlay reports whether the node may send a new commit or a claim in the
// round of the epoch: no step back is unresolved and the round starts
// after the one in which the last step back ended.
func (b *BlockOrder) MayPlay(epoch int, round uint64) bool {
	if !b.active {
		return true
	}
	first := b.schedule().FirstBlock(epoch, round)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != stepNone {
		return false
	}
	return !b.haveSkip || first >= b.skipFrom
}

// SteppedBack reports an unresolved step back.
func (b *BlockOrder) SteppedBack() bool {
	if !b.active {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state != stepNone
}

// StepBackState names the step-back state: "none", "unconfirmed" or
// "confirmed"; "none" for an inert block order (#916).
func (b *BlockOrder) StepBackState() string {
	if !b.active {
		return "none"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case stepUnconfirmed:
		return "unconfirmed"
	case stepConfirmed:
		return "confirmed"
	default:
		return "none"
	}
}

// suspect reports whether the block the node estimates, or an unresolved
// step back, calls for a real head to be read.
func (b *BlockOrder) suspect(estimate uint64) bool {
	if !b.active {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state != stepNone || (b.haveRecord && estimate+stepBackBlocks < b.record.Block)
}

// Highest returns the highest confirmed head; false when none is known.
func (b *BlockOrder) Highest() (uint64, bool) {
	if !b.active {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.record.Block, b.haveRecord
}

// EstimatedBlock is the record plus the time since it was read divided by
// the block time, as estimatedPending estimates (spec section 7, "The owed
// reveal across a step back"); false when no record is known.
func (b *BlockOrder) EstimatedBlock() (uint64, bool) {
	if !b.active {
		return 0, false
	}
	b.mu.Lock()
	rec, ok := b.record, b.haveRecord
	b.mu.Unlock()
	if !ok {
		return 0, false
	}
	elapsed := b.o.Now().Sub(time.Unix(rec.SeenAt, 0))
	if elapsed < 0 {
		elapsed = 0
	}
	return rec.Block + uint64(elapsed/b.blockTime()), true
}

// countBlockOrderError counts a round not played because block numbers
// are out of order, outside the step-back check (the batch-balance
// cut-off).
func (b *BlockOrder) countBlockOrderError() {
	b.metrics.BlockOrderErrors.Inc()
	b.o.Failures.Fail(chaincheck.BlockContinuity)
}

type blockOrderMetrics struct {
	// BlockOrderErrors counts rounds not played because block numbers are
	// out of order: a step back, or a postage block past the next round's
	// start (#912).
	BlockOrderErrors prometheus.Counter
	// BlockForwardJumps counts heads that jumped forward by more than
	// expected (#912).
	BlockForwardJumps prometheus.Counter
}

func newBlockOrderMetrics() blockOrderMetrics {
	return blockOrderMetrics{
		BlockOrderErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: "storageincentives",
			Name:      "block_order_errors_total",
			Help:      "Times block numbers were out of order: a real head more than 64 blocks below the highest head seen, or, for a lottery sample, a postage block past the next round's start (an /rchash call in that state is refused and not counted); the node does not play then, an owed reveal is still sent (wasp #912).",
		}),
		BlockForwardJumps: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: "storageincentives",
			Name:      "block_forward_jumps_total",
			Help:      "Real heads that jumped forward by more than max(2 rounds, 4 times the blocks expected from the time since the last head); play is not changed (wasp #912).",
		}),
	}
}

// Metrics returns the check's collectors.
func (b *BlockOrder) Metrics() []prometheus.Collector {
	return m.PrometheusCollectorsFromFields(b.metrics)
}
