// Copyright 2026 The Wasp Authors. All rights reserved.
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
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// AgentOption configures an Agent.
type AgentOption func(*Agent)

// WithJoinEarly plays the join-early lane next to the main play (#1001).
func WithJoinEarly(l *JoinEarly) AgentOption {
	return func(a *Agent) { a.lane = l }
}

// registerJoinEarly adds the lane's phase handlers. The main play's
// handlers are unchanged; these run next to them.
func (a *Agent) registerJoinEarly(ev *events) {
	l := a.lane
	ev.On(commit, func(ctx context.Context) {
		ctx = transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout)
		round, _ := a.state.currentRoundAndPhase()
		if l.active(round) {
			a.laneCommit(ctx, round)
		}
	})
	ev.On(reveal, func(ctx context.Context) {
		ctx = transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout)
		round, _ := a.state.currentRoundAndPhase()
		a.laneReveal(ctx, round)
	})
	ev.On(claim, func(ctx context.Context) {
		ctx = transaction.WithPersistentCalls(ctx, lotteryAttemptTimeout)
		round, _ := a.state.currentRoundAndPhase()
		a.laneClaim(ctx, round)
	})
}

// sampleWithLane takes the round's samples in the order of spec section 4:
// with precedence the lane's first and the main play's only if it fits,
// otherwise the main play's first and the lane's only if it fits. It
// returns what handleSample returns for the main play.
func (a *Agent) sampleWithLane(ctx context.Context, round uint64) (bool, error) {
	l := a.lane
	r := round + 1
	l.setPending(r, true)
	defer l.setPending(r, false)

	prec := l.precedence(r)
	if prec {
		// the main sample waits for the lane's play check only for
		// lanePlayCheckBlocks block times; without an answer the order
		// falls back to the main play first (spec section 4)
		switch selected, answered := a.lanePlayCheckBounded(ctx); {
		case !answered:
			prec = false
		case !selected:
			l.skip(skipNotSelected)
			return a.mainSample(ctx, round)
		}
	}
	if prec {
		taken, dur := a.laneSample(ctx, round, prec, true)
		if !taken {
			dur = 0
		}
		if !a.secondSampleFits(r, dur) {
			a.countOldSkipped(ctx, round)
			return false, nil
		}
		return a.mainSample(ctx, round)
	}

	start := time.Now()
	played, err := a.mainSample(ctx, round)
	dur := time.Since(start)
	if !played {
		dur = 0
	}
	if !a.secondSampleFits(r, dur) {
		a.countLaneDidNotFit(ctx)
		return played, err
	}
	a.laneSample(ctx, round, prec, false)
	return played, err
}

// mainSample is handleSample, recorded so that a lane commit can wait for
// the main commit (spec section 9, J11).
func (a *Agent) mainSample(ctx context.Context, round uint64) (bool, error) {
	a.lane.setMainSampling(round+1, true)
	defer a.lane.setMainSampling(round+1, false)
	return a.handleSample(ctx, round)
}

// mainCommitSettled reports whether the main play's commit of round r can
// no longer come after a lane commit on the shared nonce sequence: the
// main play has no sample for r and is not taking one, its commit is
// listed or confirmed, or its commit handler has finished.
func (a *Agent) mainCommitSettled(r uint64) bool {
	sampling, done := a.lane.mainState(r)
	// a main commit handler that ended before the main sample was taken
	// (the call at commit start while the sample still runs) does not
	// count: the commit comes after the sample
	if sampling {
		return false
	}
	if done {
		return true
	}
	if a.state.CommitTx(r) != (common.Hash{}) || a.state.CommitConfirmed(r) {
		return true
	}
	if _, ok := a.state.SampleData(r - 1); ok {
		return false
	}
	return !sampling
}

// lanePlayCheckBlocks bounds the lane's play check that the main sample
// waits for under precedence.
const lanePlayCheckBlocks = 2

// lanePlayCheckBounded asks the new contract once whether the node is
// selected, within lanePlayCheckBlocks block times. answered is false
// when it did not answer in time or failed.
func (a *Agent) lanePlayCheckBounded(ctx context.Context) (selected, answered bool) {
	radius, _ := a.store.RadiusState()
	cctx, cancel := context.WithTimeout(ctx, lanePlayCheckBlocks*a.blockTime())
	defer cancel()
	playing, err := a.lane.contract.IsPlaying(cctx, radius+a.store.CapacityDoubling())
	if err != nil {
		return false, false
	}
	return playing, true
}

// secondSampleFits reports whether a second sample for commit round r can
// start: the time to block-in-round L/4 - 4 of r, at the block time, is at
// least 1.5 times the first sample's duration (spec section 4).
func (a *Agent) secondSampleFits(r uint64, first time.Duration) bool {
	l := a.rounds.Length()
	if l == 0 || l/4 <= secondSampleMarginBlocks || a.blockTime == nil {
		return false
	}
	bt := a.blockTime()
	if bt <= 0 {
		return false
	}
	deadline := r*l + l/4 - secondSampleMarginBlocks
	block := a.estimatedBlock()
	if block >= deadline {
		return false
	}
	left := time.Duration(deadline-block) * bt
	return float64(left) >= secondSampleFactor*float64(first)
}

// estimatedBlock is the last block read plus the blocks the block time
// says have passed since.
func (a *Agent) estimatedBlock() uint64 {
	block, seen := a.state.lastBlock()
	// BlockSeenAt 0 (time.Unix(0, 0)) is a block never seen
	if a.blockTime == nil || block == 0 || seen.Unix() <= 0 {
		return block
	}
	if bt := a.blockTime(); bt > 0 {
		if since := time.Since(seen); since > 0 {
			block += uint64(since / bt)
		}
	}
	return block
}

// countOldSkipped counts a main-play sample not taken under precedence,
// when the node is selected on the main contract.
func (a *Agent) countOldSkipped(ctx context.Context, round uint64) {
	radius, _ := a.store.RadiusState()
	if playing, err := a.isPlayingOn(ctx, a.contract, radius+a.store.CapacityDoubling()); err == nil && playing {
		a.lane.metrics.OldSkipped.Inc()
		a.logger.Info("join-early: not sampling for the current contract; the early-live contract had precedence and a second sample does not fit", "round", round+1)
	}
}

// countLaneDidNotFit counts a lane sample not taken because it does not
// fit after the main play's, when the node is selected on the new
// contract.
func (a *Agent) countLaneDidNotFit(ctx context.Context) {
	radius, _ := a.store.RadiusState()
	if playing, err := a.isPlayingOn(ctx, a.lane.contract, radius+a.store.CapacityDoubling()); err == nil && playing {
		a.lane.skip(skipDidNotFit)
	}
}

// laneSample takes the lane's sample for commit round round+1 with the
// same checks as handleSample (spec section 6). selected: the play check
// already answered that the node is selected. It reports whether a sample
// was stored and how long it took.
func (a *Agent) laneSample(ctx context.Context, round uint64, prec, selected bool) (bool, time.Duration) {
	l := a.lane
	readRadius, readIncreases := a.store.RadiusState()
	depth := readRadius + a.store.CapacityDoubling()

	failed := func(why string) (bool, time.Duration) {
		l.skip(skipCheckFailed)
		a.logger.Info("join-early: not sampling", "round", round+1, "reason", why)
		return false, 0
	}

	if a.state.IsFrozen() {
		return failed("frozen")
	}
	if !a.IsEnabled() {
		return failed("redistribution disabled")
	}
	if a.rounds.Stopped() {
		return failed("round structure disagrees")
	}
	if round+1 < firstPlayableRound {
		return failed("chain too young")
	}
	if !a.order().MayPlay(round + 1) {
		return failed("block numbers out of order")
	}
	if !a.overlayMayPlay(ctx) {
		return failed("staked overlay is not the node's")
	}
	if !selected {
		playing, err := a.isPlayingOn(ctx, l.contract, depth)
		if err != nil {
			return failed("play check failed")
		}
		if !playing {
			l.skip(skipNotSelected)
			return false, 0
		}
	}
	if prec {
		l.metrics.Precedence.WithLabelValues("given").Inc()
	} else {
		l.metrics.Precedence.WithLabelValues("not_given").Inc()
	}
	if d := a.store.EvictingFor(); d >= storer.EvictingMinAge {
		return failed("evicting")
	}
	if !a.state.IsFullySynced() {
		return failed("not fully synced")
	}
	if !a.state.IsHealthy() {
		return failed("unhealthy")
	}
	if _, hasFunds, err := a.HasEnoughFundsToPlay(ctx); err != nil || !hasFunds {
		return failed("insufficient funds")
	}

	start := time.Now()
	sample, err := a.makeSampleOn(ctx, l.contract, depth)
	if err != nil {
		return failed("sample failed: " + err.Error())
	}
	dur := time.Since(start)
	if _, increases := a.store.RadiusState(); increases != readIncreases {
		return failed("storage radius increased since the depth was read")
	}
	l.state.SetSampleData(round, sample, dur)
	a.logger.Info("join-early: produced sample for the early-live contract", "round", round+1, "hash", sample.ReserveSampleHash, "radius", depth, "precedence", prec)
	return true, dur
}

// laneCommit waits, within round r's commit phase, for the lane's sample
// and for condition 2: a Committed event of another overlay in round r on
// the new contract, mined by the watch block and at least joinEarlyDepth
// blocks deep. Only then it commits (spec section 1).
func (a *Agent) laneCommit(ctx context.Context, r uint64) {
	l := a.lane
	if r == 0 || !l.expectsSample(r) {
		return
	}
	if key, ok := l.state.CommitKey(r); ok {
		// a lane key from before a restart or step back with another
		// anchor is settled through the lane Revealer, as #984 does for
		// the main play; otherwise the round is skipped
		if !a.settleLaneKey(ctx, r, key) {
			return
		}
	}
	if !l.startCommit(r) {
		return
	}
	defer l.endCommit(r)

	length := a.rounds.Length()
	if length == 0 {
		return
	}
	watch, capped := l.settings.WatchBlocksFor(length)
	if capped {
		l.capLogged.Do(func() {
			a.logger.Warning("redistribution-join-early-watch-blocks is above the largest answerable block for this round length; using it", "watch_blocks", watch, "round_length", length)
		})
	}
	start := r * length
	limit := start + watch

	var (
		otherBlock uint64
		coveredTo  uint64
		readOK     bool
		late       bool
	)
	for {
		head, err := a.backend.BlockNumber(ctx)
		if err == nil && head >= start {
			if sample, ok := l.state.SampleData(r - 1); ok {
				evs, rerr := l.readCommits(ctx, start, head)
				if rerr != nil {
					l.metrics.ReadErrors.WithLabelValues("watch").Inc()
				} else {
					readOK, coveredTo = true, max(coveredTo, head)
					met := false
					for _, ev := range evs {
						if ev.Round != r || ev.Overlay == l.overlay {
							continue
						}
						if ev.Block > limit {
							late = true
							continue
						}
						if ev.Block+joinEarlyDepth <= head {
							met, otherBlock = true, ev.Block-start
							break
						}
					}
					if met {
						a.laneCommitSend(ctx, sample, r, otherBlock)
						return
					}
				}
				if head > limit+joinEarlyDepth {
					switch {
					case late:
						l.skip(skipWatchWindowOver)
					case readOK && coveredTo > limit+joinEarlyDepth-1:
						l.skip(skipNoOtherCommit)
					default:
						l.skip(skipRPCError)
					}
					a.logger.Debug("join-early: not joining", "round", r)
					return
				}
			} else if !l.expectsSample(r) {
				return
			}
		}
		select {
		case <-ctx.Done():
			if _, ok := l.state.SampleData(r - 1); !ok {
				l.skip(skipSampleLate)
			}
			return
		case <-time.After(a.blockTime()):
		}
	}
}

// settleLaneKey checks an unchecked lane commit key against the new
// contract's anchor for its round and reports whether it was removed, so
// that the round may be committed (#984's settleStaleKey, through the lane
// Revealer).
func (a *Agent) settleLaneKey(ctx context.Context, r uint64, key []byte) bool {
	l := a.lane
	keyAnchor := l.state.CommitAnchor(r)
	if keyAnchor == nil || !l.state.keyUnchecked(r) {
		return false
	}
	anchor, res := a.readRoundAnchorOn(ctx, l.contract, r)
	if res != anchorRead {
		return false
	}
	if bytes.Equal(anchor, keyAnchor) {
		l.state.trustKey(r)
		return false
	}
	return a.settleStaleKeyOn(ctx, l.revealer, r, key, keyAnchor, anchor)
}

// laneCommitSend commits the lane's sample on the new contract with the
// main commit's checks (spec section 6), after the anchor check of a
// sample this process did not take (spec section 5).
func (a *Agent) laneCommitSend(ctx context.Context, sample SampleData, r, otherBlock uint64) {
	l := a.lane
	l.commitMu.Lock()
	defer l.commitMu.Unlock()

	failed := func(why string) {
		l.skip(skipCheckFailed)
		a.logger.Info("join-early: not committing", "round", r, "reason", why)
	}
	if !a.IsEnabled() {
		failed("redistribution disabled")
		return
	}
	if _, ok := l.state.CommitKey(r); ok {
		return
	}
	if !a.rounds.MayPlay(r) {
		failed("round structure disagrees")
		return
	}
	if !a.order().MayPlay(r) {
		failed("block numbers out of order")
		return
	}
	if !a.overlayMayPlay(ctx) {
		failed("staked overlay is not the node's")
		return
	}
	contractRound, send, err := a.waitForCommitRoundOn(ctx, l.contract, r)
	if !send {
		return
	}
	if err == nil && roundsDiffer(contractRound, r) {
		failed("the early-live contract's round disagrees")
		return
	}
	if a.laneSkipBehindBlockedNonce(commit, r) {
		return
	}
	plays := int64(1)
	if _, mainCommitted := a.state.CommitKey(r); mainCommitted {
		plays = 2
	}
	if _, ok, err := a.hasEnoughFundsFor(ctx, plays); err != nil || !ok {
		failed("insufficient funds for both plays")
		return
	}
	// #984's check, on the new contract: the round's anchor pinned at
	// R*L, with failover; a sample taken against another anchor is never
	// committed, and an unchecked sample whose anchor cannot be read is
	// not either (spec section 5)
	anchor, res := a.readRoundAnchorOn(ctx, l.contract, r)
	switch res {
	case anchorCancelled:
		return
	case anchorUnanswered:
		if l.state.sampleUnchecked(r - 1) {
			l.skip(skipAnchorUnverified)
			a.logger.Warning("join-early: not committing: the round anchor of a lane sample from before a restart or step back could not be read", "round", r)
			return
		}
		a.logger.Warning("join-early: committing without checking the sample's round anchor: the read failed", "round", r)
	case anchorRead:
		if !bytes.Equal(sample.Anchor1, anchor) {
			if err := l.state.clearSample(r - 1); err != nil {
				a.logger.Error(err, "join-early: removing the stale lane sample", "round", r)
			}
			l.skip(skipAnchorMismatch)
			a.logger.Warning("join-early: the stored sample's anchor differs from the early-live contract's; not committing", "round", r)
			return
		}
	}

	key := make([]byte, swarm.HashSize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		a.logger.Error(err, "join-early: commit key")
		return
	}
	obfuscated, err := a.wrapCommit(sample.StorageRadius, sample.ReserveSampleHash.Bytes(), key)
	if err != nil {
		a.logger.Error(err, "join-early: wrap commit")
		return
	}
	// The main commit goes first on the shared nonce sequence: a pending
	// lane commit, which the guard cannot cancel, must not hold it back
	// (spec section 9, J11). The wait ends at the send bound below.
	for !a.mainCommitSettled(r) {
		if l := a.rounds.Length(); l == 0 || a.estimatedBlock() > r*l+l/4-3 {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.blockTime()):
		}
	}

	// A pending lane commit cannot be cancelled by the reveal guard (it is
	// a lottery transaction), so it must not reach into the reveal phase
	// ahead of the main reveal's nonce: the first send is no later than
	// block-in-round L/4 - 3, and replacements stop at L/4 - 2, the last
	// block the contract accepts a commit in (spec section 9, J11).
	length := a.rounds.Length()
	if length == 0 || a.estimatedBlock() > r*length+length/4-3 {
		l.skip(skipSampleLate)
		a.logger.Info("join-early: not committing: too late in the commit phase", "round", r)
		return
	}
	if !a.rounds.MayPlay(r) {
		failed("round structure disagrees")
		return
	}
	rv := l.revealer
	if err := rv.beginCommit(r, key, sample.Anchor1); err != nil {
		a.logger.Info("join-early: not committing", "round", r, "reason", err)
		return
	}
	txHash, err := rv.sendInPhase(ctx, "commit", r, rv.revealStart(r)-2,
		func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
			return l.contract.Commit(ctx, obfuscated, r, hook)
		},
		func(txHash common.Hash) error { return l.state.SetCommitTx(r, txHash) },
		func() error { return l.state.SetCommitConfirmed(r) })
	rv.endCommit(r, err)
	if err != nil {
		a.logger.Info("join-early: commit not mined", "round", r, "error", err)
		return
	}
	l.metrics.Joins.Inc()
	if txHash != (common.Hash{}) {
		l.state.AddFee(ctx, txHash)
	}
	_, alsoSelected := a.state.SampleData(r - 1)
	a.logger.Info("join-early: committed on the early-live contract", "round", r, "contract", l.lane.Address, "other_commit_block_in_round", otherBlock, "also_selected_on_current", alsoSelected, "precedence", l.precedence(r))
}

// laneSkipBehindBlockedNonce is skipBehindBlockedNonce for a lane commit
// or claim: logged and counted once per phase and round on its own, so a
// lane skip in the same round as a main skip shows too.
func (a *Agent) laneSkipBehindBlockedNonce(phase PhaseType, round uint64) bool {
	txService := a.transactionService()
	if txService == nil {
		return false
	}
	nonce, reason, blocked := txService.BlockedNonce()
	if !blocked {
		return false
	}
	l := a.lane
	if l.firstBlockedSkip(phase, round) {
		l.skip(skipBlockedNonce)
		l.countClaimBlocking(txService, nonce)
		a.logger.Warning("join-early: skipping behind a blocked nonce", "phase", phase.String(), "round", round, "nonce", nonce, "reason", reason)
	}
	return true
}

// laneReveal reads the round's commit evidence when the lane plays, and
// reveals a lane round with a commit key, whatever the setting.
func (a *Agent) laneReveal(ctx context.Context, round uint64) {
	l := a.lane
	if l.play && round >= l.lane.UntilRound {
		l.switchLogged.Do(func() {
			a.logger.Info(fmt.Sprintf("join-early has nothing to do after round %d", l.lane.UntilRound-1), "round", round)
		})
	}
	if l.active(round) {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			a.laneRoundLog(ctx, round)
		}()
	}
	defer l.state.purgeStaleRoundData(l.revealer.stillOwed)
	if a.order().SteppedBack() {
		l.revealer.startStepBackReveal()
		return
	}
	if _, ok := l.state.CommitKey(round); !ok {
		return
	}
	if !l.revealer.revealUntil(ctx, round) {
		if _, ok := l.state.CommitKey(round); ok {
			a.logger.Error(nil, "join-early: reveal not mined", "round", round)
		}
	}
}

// laneRoundLog reads the round's Committed events on the new contract, for
// precedence; the first read also backfills the last N rounds (spec
// section 1).
func (a *Agent) laneRoundLog(ctx context.Context, round uint64) {
	l := a.lane
	length := a.rounds.Length()
	if length == 0 {
		return
	}
	l.mu.Lock()
	backfilled := l.backfilled
	l.mu.Unlock()
	from, read := round, "round"
	if !backfilled {
		n := max(l.settings.PrecedenceRounds, 1)
		if round > n {
			from = round - n
		} else {
			from = 0
		}
		read = "backfill"
	}
	evs, err := l.readCommits(ctx, from*length, round*length+length/4-1)
	if err != nil {
		l.metrics.ReadErrors.WithLabelValues(read).Inc()
		a.logger.Debug("join-early: commit log read failed", "read", read, "round", round, "error", err)
		return
	}
	l.recordEvidence(evs, from, round)
	if !backfilled {
		l.mu.Lock()
		l.backfilled = true
		l.mu.Unlock()
	}
}

// laneClaim claims a won lane round on its contract, with the main
// claim's checks, and records the outcome for the main claim's order
// (spec section 7).
func (a *Agent) laneClaim(ctx context.Context, round uint64) {
	l := a.lane
	c := l.claimFor(round)
	defer c.finish()

	if _, ok := l.state.CommitKey(round); !ok {
		return
	}
	if other, mismatch := l.roundOnOtherChain(round); mismatch {
		a.logger.Warning("join-early: not claiming a lane round committed on another chain", "round", round, "committed_on_chain", other, "chain", l.chainID)
		return
	}
	if !l.state.HasRevealed(round) && !l.revealer.listedRevealMined(ctx, round) {
		return
	}
	if !a.rounds.MayPlay(round) || !a.order().MayPlay(round) || !a.overlayMayPlay(ctx) {
		return
	}
	contract := l.contractFor(round)
	won, err := a.isWinnerOn(ctx, contract)
	if err != nil {
		a.logger.Error(err, "join-early: winner check", "round", round)
		return
	}
	if !won {
		a.logger.Info("join-early: not a winner on the early-live contract", "round", round)
		return
	}
	c.won = true
	c.decide()
	if a.laneSkipBehindBlockedNonce(claim, round) {
		return
	}
	if err := a.batchExpirer.ExpireBatches(ctx); err != nil {
		a.logger.Info("expire batches failed", "err", err)
	}
	sample, ok := l.state.SampleData(round - 1)
	if !ok {
		a.logger.Error(nil, "join-early: sample not found for a won round", "round", round)
		return
	}
	anchor2, err := contract.ReserveSalt(ctx)
	if err != nil {
		a.logger.Info("join-early: failed getting anchor after second reveal", "err", err)
	}
	proofs, err := makeInclusionProofs(sample.ReserveSampleItems, sample.Anchor1, anchor2)
	if err != nil {
		a.logger.Error(err, "join-early: making inclusion proofs", "round", round)
		return
	}
	if !a.rounds.ClaimAllowed(round) {
		return
	}
	rv := l.revealer
	txHash, err := rv.sendInPhase(ctx, "claim", round, rv.claimEnd(round),
		func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
			return contract.Claim(ctx, proofs, hook)
		}, nil, nil, withOraclePause(contract))
	switch {
	case errors.Is(err, errClaimedByOther):
		a.logger.Info("join-early: round already claimed on the early-live contract; the reward goes to the winner whoever sent the claim", "round", round)
		return
	case errors.Is(err, errPriceAdjusted):
		a.metrics.ClaimPriceAdjusted.WithLabelValues(claimContractEarly).Inc()
		a.logger.Info(priceAdjustedLine, "round", round, "contract", "early")
		return
	case err != nil:
		a.logger.Info("join-early: claim not mined", "round", round, "error", err)
		return
	}
	c.mined = true
	a.logger.Info("join-early: claimed win on the early-live contract", "round", round)
	l.state.AddFee(ctx, txHash)
}

// beforeMainClaim is asked by the main claim just before it is sent. When
// the lane committed in the round, it waits for the lane's claim outcome,
// at most until block-in-round L/2 + L/4, and reports true when the lane's
// claim was mined, so the main claim, which would revert, is not sent
// (spec section 7).
func (a *Agent) beforeMainClaim(ctx context.Context, round uint64) bool {
	l := a.lane
	if l == nil {
		return false
	}
	if _, ok := l.state.CommitKey(round); !ok {
		return false
	}
	c := l.claimFor(round)
	// the lane's winner answer is read without blocking: before it has
	// answered, the main claim goes ahead as today (spec section 7)
	select {
	case <-c.decided:
	default:
		return false
	}
	if !c.won {
		return false
	}
	length := a.rounds.Length()
	limit := round*length + length/2 + length/4
	for {
		select {
		case <-c.done:
			if c.won && c.mined {
				a.logger.Info("not sending the claim on the current contract: the round was claimed on the early-live contract", "round", round)
				return true
			}
			return false
		default:
		}
		if length == 0 || a.estimatedBlock() >= limit {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-c.done:
		case <-time.After(a.blockTime()):
		}
	}
}

// laneRevealPending is the lane's pending reveal deadline, if any.
func (a *Agent) laneRevealPending() (uint64, bool) {
	if a.lane == nil {
		return 0, false
	}
	_, deadline, ok := a.lane.revealer.Pending()
	return deadline, ok
}

var _ redistribution.Contract = noLaneContract{}
