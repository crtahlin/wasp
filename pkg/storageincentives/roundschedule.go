// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/config"
)

// The agent's side of the round schedule (#1026, the contract-set-switch
// spec, section 4). A round is named by its epoch and its number. The
// agent's main loop computes the current round from the schedule and
// keeps it here; a handler works on the current round, the round before
// it (the sample of a commit and of a claim) or the round after it (the
// play check and the sample for the next commit), so the epoch of a round
// it is given is taken from the current round and the schedule's Prev and
// Next. With one epoch every round is in epoch 0, today's arithmetic.

// roundPos is a round of the round schedule.
type roundPos struct {
	epoch int
	round uint64
}

// position is the agent's current round, set by the main loop.
type position struct {
	mu  sync.Mutex
	cur roundPos
	set bool
}

func (p *position) store(cur roundPos) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cur, p.set = cur, true
}

func (p *position) load() (roundPos, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cur, p.set
}

// schedule is the round schedule the agent plays with: its round
// tracker's, or the revealer's for an agent without one.
func (a *Agent) schedule() config.Schedule {
	if a.rounds != nil {
		return a.rounds.Schedule()
	}
	if a.revealer != nil {
		return a.revealer.schedule()
	}
	return config.OneEpoch(0)
}

// current is the agent's current round: the main loop's, or before it has
// run, the round of the last block seen. false when no length is known.
func (a *Agent) current(s config.Schedule) (roundPos, bool) {
	if cur, ok := a.pos.load(); ok {
		return cur, true
	}
	if a.state == nil {
		return roundPos{}, false
	}
	e, r, ok := s.At(a.state.currentBlock())
	return roundPos{epoch: e, round: r}, ok
}

// epochOf is the epoch of a round the agent handles: the current round's,
// or that of the round before or after it with that number. With one epoch
// it is 0.
func (a *Agent) epochOf(round uint64) int {
	s := a.schedule()
	if s.Epochs() < 2 {
		return 0
	}
	cur, ok := a.current(s)
	if !ok {
		return 0
	}
	if round == cur.round {
		return cur.epoch
	}
	if ne, nr := s.Next(cur.epoch, cur.round); nr == round {
		return ne
	}
	if pe, pr, ok := s.Prev(cur.epoch, cur.round); ok && pr == round {
		return pe
	}
	return cur.epoch
}

// sampleWindowStart is the first block at which the play check and the
// sample for the round after round may run: the claim start of round, and
// for the first round of a new epoch B - min(L0, L1)/2 (spec section 4.5).
// The new contract answers the next anchor only in its own claim phase,
// [B - L1/2, B), and the old claim phase is [B - L0/2, B).
func sampleWindowStart(s config.Schedule, epoch int, round uint64) uint64 {
	_, claimStart := s.PhaseBlocks(epoch, round)
	ne, nr := s.Next(epoch, round)
	if ne == epoch {
		return claimStart
	}
	b := s.FirstBlock(ne, nr)
	_, half := config.PhaseOffsets(min(s.Length(epoch), s.Length(ne)))
	return max(claimStart, b-half)
}

// samplingBudgetIn is the sampling budget of the sample taken for the
// round after round: from sampleWindowStart to that round's reveal start,
// less 2 blocks for getting the commit mined and the last commit block
// (samplingBudgetBlocks with one round length).
func samplingBudgetIn(s config.Schedule, epoch int, round uint64) uint64 {
	ne, nr := s.Next(epoch, round)
	revealStart, _ := s.PhaseBlocks(ne, nr)
	start := sampleWindowStart(s, epoch, round)
	if revealStart <= start+2 {
		return 0
	}
	return revealStart - start - 2
}

// sampleBudgetBlocksFor is the sampling budget the sample-budget warning
// checks the sample of round against: from preconfirmRounds rounds before
// a new epoch, the shorter one of the first round of that epoch, so that
// an operator sees a sample too slow for it in advance (spec section 4.5).
func sampleBudgetBlocksFor(s config.Schedule, epoch int, round uint64) uint64 {
	budget := samplingBudgetIn(s, epoch, round)
	n, l := epoch+1, s.Length(epoch)
	if n >= s.Epochs() || l == 0 {
		return budget
	}
	start, first := s.Epoch(n).FromBlock, s.FirstBlock(epoch, round)
	if first < start && start-first <= preconfirmRounds*l {
		budget = min(budget, samplingBudgetIn(s, epoch, start/l-1))
	}
	return budget
}

// waitForSampleWindow waits, before the play check and the sample for the
// first round of a new epoch, until the node's block reaches the sample
// window (sampleWindowStart). It returns false when ctx ends first. Inside
// an epoch it returns at once and reads nothing.
func (a *Agent) waitForSampleWindow(ctx context.Context, s config.Schedule, epoch int, round uint64) bool {
	if ne, _ := s.Next(epoch, round); ne == epoch {
		return true
	}
	start := sampleWindowStart(s, epoch, round)
	logged := false
	for {
		b, err := a.revealer.blockNumber(ctx)
		if err == nil && b >= start {
			return true
		}
		if !logged {
			logged = true
			a.logger.Info("the next round starts a new round length; the play check and the sample wait for its contract's claim phase", "round", round, "from_block", start)
		}
		timer := time.NewTimer(a.anchorRetryTime())
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

// roundCollision logs, once per round, a round the node does not play
// because its number is held by a round of another round length: a stored
// round with a commit key, or, when the two lengths make it so, the round
// next to it (#1026, spec section 4.3).
func (a *Agent) roundCollision(round uint64, why string) {
	a.staleRoundData("round_collision", round, func() {
		a.logger.Error(nil, "not playing the round: its number is also a round of the other round length, and the node does not overwrite that round's data", "round", round, "reason", why)
	})
}
