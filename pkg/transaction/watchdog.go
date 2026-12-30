// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/safe"
)

// The pending-transaction watchdog. See
// docs/experiments/send-everywhere/spec.md, part 6.
const (
	// overdueBlocks: a pending transaction signed more than this many
	// blocks ago is overdue and sent again to every endpoint.
	overdueBlocks = 12
	// checkBlocks: the watchdog checks every this many blocks.
	checkBlocks = 6
	// maxFeeRaise: a replacement's fee cap is never above this many times
	// the original's, unless the price at the latest base fee is higher
	// (#936).
	maxFeeRaise = 4
	// overdueLogRepeat and blockedLogRepeat space the repeated error lines
	// of one entry.
	overdueLogRepeat = 10 * time.Minute
	blockedLogRepeat = time.Hour
)

// BlockedReasonFeeRaiseLimit is the reason of an entry blocked because its
// next fee raise would pass maxFeeRaise.
const BlockedReasonFeeRaiseLimit = "fee raise limit reached"

var errFeeRaiseLimit = errors.New(BlockedReasonFeeRaiseLimit)

// errAboveMaxFeeCap: the price a replacement needs is above
// transaction-max-fee-cap; the entry waits for the base fee to fall
// (#936).
var errAboveMaxFeeCap = errors.New("price above transaction-max-fee-cap")

// Pending-transaction states, as GET /transactions shows them.
const (
	StatePending            = "pending"
	StateOverdue            = "overdue"
	StateBlocked            = "blocked"
	StateMined              = "mined"
	StateCancelledForReveal = "cancelled_for_reveal"
)

// PendingState is a stored transaction's state for the API.
type PendingState struct {
	State         string
	BlockedReason string
}

// BlockedTransaction is a pending entry the watchdog marked blocked.
type BlockedTransaction struct {
	Hash        common.Hash
	Nonce       uint64
	Reason      string
	Description string
}

// watchdogState is what the watchdog remembers between checks, for its log
// lines.
type watchdogState struct {
	mu            sync.Mutex
	overdueLogged map[common.Hash]time.Time
	blockedLogged map[common.Hash]time.Time
	resent        map[common.Hash]bool
	// waiting holds the nonces priced out above transaction-max-fee-cap,
	// one episode each, by nonce because a replacement changes the hash
	// (#936).
	waiting map[uint64]bool
}

func newWatchdogState() watchdogState {
	return watchdogState{
		overdueLogged: make(map[common.Hash]time.Time),
		blockedLogged: make(map[common.Hash]time.Time),
		resent:        make(map[common.Hash]bool),
		waiting:       make(map[uint64]bool),
	}
}

// startWaiting records nonce as waiting and reports whether its episode is
// new.
func (w *watchdogState) startWaiting(nonce uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waiting[nonce] {
		return false
	}
	w.waiting[nonce] = true
	return true
}

// stopWaiting ends nonce's episode and reports whether it had one.
func (w *watchdogState) stopWaiting(nonce uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.waiting[nonce] {
		return false
	}
	delete(w.waiting, nonce)
	return true
}

// forgetWaitingBelow ends the episodes of the nonces the chain used.
func (w *watchdogState) forgetWaitingBelow(chainNonce uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for n := range w.waiting {
		if n < chainNonce {
			delete(w.waiting, n)
		}
	}
}

// settled forgets an entry whose nonce the chain passed, and says so when
// the watchdog had sent it again.
func (w *watchdogState) settled(t *transactionService, txHash common.Hash) {
	w.mu.Lock()
	resent := w.resent[txHash]
	delete(w.resent, txHash)
	delete(w.overdueLogged, txHash)
	delete(w.blockedLogged, txHash)
	w.mu.Unlock()
	if resent {
		t.logger.Info("a pending transaction the watchdog sent again is settled: its nonce is used", "tx", txHash)
	}
}

// due reports whether a line for txHash in logged is due, and records it.
func (w *watchdogState) due(logged map[common.Hash]time.Time, txHash common.Hash, now time.Time, repeat time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if last, ok := logged[txHash]; ok && now.Sub(last) < repeat {
		return false
	}
	logged[txHash] = now
	return true
}

func (w *watchdogState) markResent(txHash common.Hash) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resent[txHash] = true
}

// checkInterval is checkBlocks at the measured block time.
func (t *transactionService) checkInterval() time.Duration {
	return checkBlocks * t.blockTime()
}

// overdueAge is overdueBlocks at the measured block time.
func (t *transactionService) overdueAge() time.Duration {
	return overdueBlocks * t.blockTime()
}

// startWatchdog runs the watchdog until the service closes. It never holds
// t.lock while it sends.
func (t *transactionService) startWatchdog() {
	t.wg.Go(func() {
		safe.Run(t.logger, "transaction-watchdog", func() {
			for {
				interval := t.checkInterval()
				timer := time.NewTimer(interval)
				select {
				case <-t.ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				case <-t.watchdogKick:
					timer.Stop()
				}
				ctx, cancel := context.WithTimeout(t.ctx, interval)
				t.checkPending(ctx)
				cancel()
			}
		})
	})
}

// checkPending is one watchdog check.
func (t *transactionService) checkPending(ctx context.Context) {
	chainNonce, err := t.backend.NonceAt(ctx, t.sender, nil)
	if err != nil {
		t.logger.Debug("watchdog: chain nonce unavailable", "error", err)
		return
	}
	t.pruneResetTransfers(chainNonce)
	t.watchdog.forgetWaitingBelow(chainNonce)
	entries, err := t.pendingEntries()
	if err != nil {
		t.logger.Debug("watchdog: pending transactions unavailable", "error", err)
		return
	}

	// Settled nonces: part 3's rule removes them.
	live := entries[:0:0]
	for _, e := range entries {
		if e.stored.Nonce < chainNonce {
			// The floor keeps the used nonce before the entry goes; an
			// entry whose floor write failed stays until the next check
			// (#934).
			if err := t.raiseFloor(e.stored.Nonce + 1); err != nil {
				t.logger.Error(err, "watchdog: raising the nonce floor failed; keeping the pending transaction", "tx", e.hash)
				continue
			}
			if err := t.deletePending(e.hash); err != nil {
				t.logger.Error(err, "error while unregistering transaction as pending", "tx", e.hash)
			}
			t.watchdog.settled(t, e.hash)
			continue
		}
		live = append(live, e)
	}

	now := t.now()
	blocked := 0
	for _, e := range live {
		if e.pending.Blocked {
			blocked++
		}
	}
	t.metrics.BlockedNonces.Set(float64(blocked))
	if len(live) > 0 {
		t.metrics.OldestPendingAge.Set(now.Sub(time.Unix(live[0].stored.Created, 0)).Seconds())
	} else {
		t.metrics.OldestPendingAge.Set(0)
	}

	var baseFee *big.Int
	baseFeeRead := false
	for _, e := range newestPerNonce(live) {
		if e.pending.Blocked {
			t.logBlocked(e, now)
			continue
		}
		age := now.Sub(time.Unix(e.stored.Created, 0))
		if age <= t.overdueAge() {
			continue
		}
		if !baseFeeRead {
			baseFeeRead = true
			if header, err := t.backend.HeaderByNumber(ctx, nil); err == nil && header != nil {
				baseFee = header.BaseFee
			}
		}
		t.resendOverdue(ctx, e, age, baseFee)
		if ctx.Err() != nil {
			break
		}
	}
	// entries marked in this check count at once
	t.metrics.BlockedNonces.Set(float64(t.blockedCount()))
}

// blockedCount is the number of pending entries marked blocked.
func (t *transactionService) blockedCount() int {
	entries, err := t.pendingEntries()
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.pending.Blocked {
			n++
		}
	}
	return n
}

// resendOverdue broadcasts an overdue entry's stored bytes and acts on the
// answers, in this order: any nonce used, nothing; a fee cap below the base
// fee, a replacement, whatever the endpoints answered (#936); any accepted,
// nothing more; a fee answer, a replacement; a definite answer and none
// accepted, blocked; anything else, try again at the next check. A
// SelfReplacing entry is never replaced.
func (t *transactionService) resendOverdue(ctx context.Context, e pendingEntry, age time.Duration, baseFee *big.Int) {
	if e.stored.DroppedAtReset {
		// marked by transaction-reset-nonce-floor, its entry left by a
		// stop between the mark and the delete: never sent again (#985)
		t.logger.Debug("watchdog: not sending a transaction removed by transaction-reset-nonce-floor", "tx", e.hash)
		return
	}
	tx, err := t.signedTransaction(e.hash, e.stored)
	if err != nil {
		t.logger.Debug("watchdog: no signed bytes to send again", "tx", e.hash, "error", err)
		return
	}
	answers := t.broadcast(ctx, tx)
	t.watchdog.markResent(e.hash)

	var accepted, nonceUsed, feeTooLow, definite bool
	var definiteReason string
	for _, a := range answers {
		kind := a.Kind()
		label := kind.String()
		if kind == AnswerHeldOther {
			label = AnswerOther.String()
		}
		t.metrics.PendingResent.WithLabelValues(label).Inc()
		switch kind {
		case AnswerAccepted:
			accepted = true
		case AnswerNonceUsed:
			nonceUsed = true
		case AnswerFeeTooLow:
			feeTooLow = true
		case AnswerDefinite:
			if !definite {
				definiteReason = a.Err.Error()
			}
			definite = true
		}
	}
	belowBaseFee := baseFee != nil && e.stored.GasFeeCap != nil && e.stored.GasFeeCap.Cmp(baseFee) < 0

	if t.watchdog.due(t.watchdog.overdueLogged, e.hash, t.now(), overdueLogRepeat) {
		t.logger.Error(nil, "pending transaction not mined; sending it to every endpoint again",
			"tx", e.hash, "nonce", e.stored.Nonce, "description", e.stored.Description,
			"age_blocks", int64(age/t.blockTime()), "gas_fee_cap", e.stored.GasFeeCap,
			"gas_tip_cap", e.stored.GasTipCap, "base_fee", baseFee, "answers", answerSummary(answers))
	}
	if baseFee != nil && !belowBaseFee && t.watchdog.stopWaiting(e.stored.Nonce) {
		t.logger.Info("the base fee fell below the fee cap of a pending transaction that waited above transaction-max-fee-cap",
			"tx", e.hash, "nonce", e.stored.Nonce, "gas_fee_cap", e.stored.GasFeeCap, "base_fee", baseFee)
	}

	// the storage incentives replace their own commits, reveals and
	// claims (#793, #796)
	self := e.stored.SelfReplacing
	switch {
	case nonceUsed:
		return
	case belowBaseFee && !self:
		// an endpoint that still holds a transaction priced out by the
		// base fee answers accepted; it can only be mined after a
		// replacement (#936)
		t.raiseFee(ctx, e, "below_base_fee", baseFee)
	case accepted:
		return
	case feeTooLow || belowBaseFee:
		if self {
			return
		}
		t.raiseFee(ctx, e, "fee_too_low", baseFee)
	case definite:
		t.markBlocked(e, definiteReason)
	}
}

// answerSummary is a short form of every endpoint's answer for a log line.
func answerSummary(answers []SendAnswer) string {
	parts := make([]string, 0, len(answers))
	for _, a := range answers {
		s := a.Endpoint + ": " + a.Kind().String()
		if a.Err != nil && a.Kind() != AnswerAccepted {
			s += " (" + a.Err.Error() + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// raiseFee replaces an entry with raised fees. The fee cap is limited to
// the larger of maxFeeRaise times its original's fee cap and the price at
// the latest base fee, so a rise of the base fee never blocks it (#936);
// past the limit, the entry is blocked. With transaction-max-fee-cap set,
// the limit is never above it, and an entry priced out by the base fee
// above it is replaced at most up to it and waits, never blocked.
func (t *transactionService) raiseFee(ctx context.Context, e pendingEntry, reason string, baseFee *big.Int) {
	_, orig, err := t.original(e.hash)
	if err != nil || orig.GasFeeCap == nil {
		return
	}
	r, err := t.replaceWithin(ctx, e.hash, orig.GasFeeCap, reason == "below_base_fee")
	switch {
	case errors.Is(err, errAboveMaxFeeCap):
		if r.hash != (common.Hash{}) {
			t.metrics.Replacements.WithLabelValues(reason).Inc()
			t.logReplaced(e, r, reason, baseFee)
		}
		if t.watchdog.startWaiting(e.stored.Nonce) {
			feeCap := e.stored.GasFeeCap
			if r.hash != (common.Hash{}) {
				feeCap = r.feeCap
			}
			t.logger.Warning("pending transaction priced out above transaction-max-fee-cap; waiting for the base fee to fall below its fee cap",
				"tx", e.hash, "nonce", e.stored.Nonce, "gas_fee_cap", feeCap, "max_fee_cap", t.maxFeeCap, "base_fee", baseFee)
		}
		return
	case errors.Is(err, errFeeRaiseLimit):
		t.markBlocked(e, BlockedReasonFeeRaiseLimit)
		return
	case err != nil && r.hash == (common.Hash{}):
		t.logger.Error(err, "watchdog: replacing a pending transaction with raised fees failed", "tx", e.hash)
		return
	}
	t.metrics.Replacements.WithLabelValues(reason).Inc()
	t.logReplaced(e, r, reason, baseFee)
}

func (t *transactionService) logReplaced(e pendingEntry, r replaced, reason string, baseFee *big.Int) {
	t.logger.Warning("watchdog: replaced a pending transaction with raised fees", "tx", e.hash, "replacement", r.hash,
		"nonce", e.stored.Nonce, "reason", reason, "old_fee_cap", e.stored.GasFeeCap, "new_fee_cap", r.feeCap,
		"new_tip_cap", r.tipCap, "base_fee", baseFee)
}

// replaced is a replacement replaceWithin signed.
type replaced struct {
	hash           common.Hash
	feeCap, tipCap *big.Int
}

// replaceWithin signs a replacement of txHash with the same recipient,
// value, data and gas limit at the same nonce, priced by priceReplacement
// without a fixed gas price. Its fee cap is limited to the larger of
// maxFeeRaise times origFeeCap and the price at the latest base fee, and
// to transaction-max-fee-cap when set; above the limit it returns
// errFeeRaiseLimit. For an entry priced out by the base fee
// (belowBaseFee) with transaction-max-fee-cap set, a price above the
// maximum is signed at the maximum when that still raises the fee cap and
// the tip by ReplacementBumpPercent, and errAboveMaxFeeCap is returned,
// with or without a replacement. The replacement is stored, with Replaces
// set, under t.lock before it is sent; it is sent to every endpoint
// outside the lock.
func (t *transactionService) replaceWithin(ctx context.Context, txHash common.Hash, origFeeCap *big.Int, belowBaseFee bool) (replaced, error) {
	t.lock.Lock()
	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		t.lock.Unlock()
		return replaced{}, err
	}
	price, err := t.priceReplacement(ctx, stored, nil)
	if err != nil {
		t.lock.Unlock()
		return replaced{}, err
	}
	gasFeeCap, gasTipCap := price.feeCap, price.tipCap
	var aboveMax error
	limit := bigMax(new(big.Int).Mul(origFeeCap, big.NewInt(maxFeeRaise)), price.atBaseFee)
	maxFeeCap := t.maxFeeCap
	if t.exemptFromMaxFeeCap(stored) {
		maxFeeCap = nil
	}
	if maxFeeCap != nil && gasFeeCap.Cmp(maxFeeCap) > 0 && belowBaseFee {
		// wait for the base fee to fall; replace once up to the maximum
		// when that is still a valid replacement
		aboveMax = errAboveMaxFeeCap
		// the tip test is implied by the fee cap test while the stored tip
		// is at most the stored fee cap, as for every transaction the
		// node signs; it is kept for a record that breaks that
		if maxFeeCap.Cmp(bumped(stored.GasFeeCap)) < 0 || maxFeeCap.Cmp(bumped(stored.GasTipCap)) < 0 {
			t.lock.Unlock()
			return replaced{}, aboveMax
		}
		gasFeeCap = new(big.Int).Set(maxFeeCap)
		if gasTipCap.Cmp(gasFeeCap) > 0 {
			gasTipCap = new(big.Int).Set(gasFeeCap)
		}
	} else {
		if maxFeeCap != nil && limit.Cmp(maxFeeCap) > 0 {
			limit = new(big.Int).Set(maxFeeCap)
		}
		if gasFeeCap.Cmp(limit) > 0 {
			t.lock.Unlock()
			return replaced{}, errFeeRaiseLimit
		}
	}
	signedTx, err := t.signer.SignTx(types.NewTx(&types.DynamicFeeTx{
		Nonce:     stored.Nonce,
		ChainID:   t.chainID,
		To:        stored.To,
		Value:     stored.Value,
		Gas:       stored.GasLimit,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Data:      stored.Data,
	}), t.chainID)
	if err != nil {
		t.lock.Unlock()
		return replaced{}, err
	}
	err = t.storeTransaction(signedTx, storeMeta{
		boost:          stored.GasTipBoost,
		description:    replacementDescription(stored.Description),
		replaces:       txHash,
		selfReplacing:  stored.SelfReplacing,
		tipFromHistory: stored.TipFromHistory,
		cancelReason:   stored.CancelReason,
		// a replacement of a replacement keeps it too (#936)
		minBaseFeeMultiple: stored.MinBaseFeeMultiple,
	}, pendingTransaction{})
	t.lock.Unlock()
	if err != nil {
		return replaced{}, err
	}
	newHash := signedTx.Hash()
	t.waitForPendingTx(newHash)
	t.broadcast(ctx, signedTx)
	return replaced{hash: newHash, feeCap: gasFeeCap, tipCap: gasTipCap}, aboveMax
}

// markBlocked marks an entry blocked with the endpoint's answer.
func (t *transactionService) markBlocked(e pendingEntry, reason string) {
	err := t.updatePending(e.hash, func(p *pendingTransaction) { p.Blocked, p.BlockedReason = true, reason })
	if err != nil {
		if !isNotFound(err) {
			t.logger.Error(err, "watchdog: marking a pending transaction blocked failed", "tx", e.hash)
		}
		return
	}
	e.pending.Blocked, e.pending.BlockedReason = true, reason
	t.logBlocked(e, t.now())
}

// logBlocked logs a blocked entry once when it is blocked and then once an
// hour.
func (t *transactionService) logBlocked(e pendingEntry, now time.Time) {
	if !t.watchdog.due(t.watchdog.blockedLogged, e.hash, now, blockedLogRepeat) {
		return
	}
	t.logger.Error(nil, "pending transaction cannot be mined; free its nonce with DELETE /transactions/{hash}",
		"tx", e.hash, "nonce", e.stored.Nonce, "description", e.stored.Description, "reason", e.pending.BlockedReason)
}

// PendingState implements Service.
func (t *transactionService) PendingState(txHash common.Hash) (PendingState, error) {
	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return PendingState{}, err
	}
	p, err := t.getPending(txHash)
	if err != nil {
		if !isNotFound(err) {
			return PendingState{}, err
		}
		if stored.CancelledForReveal {
			return PendingState{State: StateCancelledForReveal}, nil
		}
		return PendingState{}, nil
	}
	switch {
	case stored.CancelledForReveal:
		return PendingState{State: StateCancelledForReveal}, nil
	case p.Mined:
		return PendingState{State: StateMined}, nil
	case p.Blocked:
		return PendingState{State: StateBlocked, BlockedReason: p.BlockedReason}, nil
	case t.now().Sub(time.Unix(stored.Created, 0)) > t.overdueAge():
		return PendingState{State: StateOverdue}, nil
	}
	return PendingState{State: StatePending}, nil
}

// BlockedNonce implements Service.
func (t *transactionService) BlockedNonce() (uint64, string, bool) {
	entries, err := t.pendingEntries()
	if err != nil {
		return 0, "", false
	}
	for _, e := range entries {
		if e.pending.Blocked {
			return e.stored.Nonce, e.pending.BlockedReason, true
		}
	}
	return 0, "", false
}

// BlockedBefore implements Service.
func (t *transactionService) BlockedBefore(nonce uint64) []BlockedTransaction {
	entries, err := t.pendingEntries()
	if err != nil {
		return nil
	}
	var out []BlockedTransaction
	for _, e := range entries {
		if e.pending.Blocked && e.stored.Nonce < nonce {
			out = append(out, BlockedTransaction{Hash: e.hash, Nonce: e.stored.Nonce, Reason: e.pending.BlockedReason, Description: e.stored.Description})
		}
	}
	return out
}
