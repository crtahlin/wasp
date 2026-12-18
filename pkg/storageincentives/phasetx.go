// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

var (
	// errNotMinedInPhase: a commit or claim was sent but none of its
	// transactions was mined before its phase ended.
	errNotMinedInPhase = errors.New("not mined in its phase")
	// errNotSentInPhase: a commit or claim of which no transaction was
	// broadcast before its phase ended. It is returned together with
	// transaction.ErrNotBroadcast (#847).
	errNotSentInPhase = errors.New("not sent in its phase")
	// errRoundLongRevert: a commit or claim was not sent because its gas
	// estimate answered a revert that holds for the whole round (#851).
	errRoundLongRevert = errors.New("the contract answers a revert for the whole round")
	// errClaimedByOther: a claim was not sent because the contract
	// answered AlreadyClaimed() (#851).
	errClaimedByOther = errors.New("round already claimed")
	// errPriceAdjusted: a claim was not sent because the shared
	// PriceOracle answered PriceAlreadyAdjusted(): a claim on another
	// contract took the round's price adjustment (#1001).
	errPriceAdjusted = errors.New("round's price already adjusted")
)

// phaseTxOption configures a phaseTx.
type phaseTxOption func(*phaseTx)

// withOraclePause makes a claim ask c whether the oracle is paused before
// it ends on PriceAlreadyAdjusted(), when c can tell (#1001).
func withOraclePause(c redistribution.Contract) phaseTxOption {
	return func(p *phaseTx) {
		if r, ok := c.(redistribution.OraclePauseReader); ok {
			p.oraclePaused = r.OraclePaused
		}
	}
}

// priceAdjustedLine is logged once when a claim is not sent because of
// errPriceAdjusted.
const priceAdjustedLine = "round's price already adjusted by a claim on another contract; not claiming here"

// The contract label of ClaimPriceAdjusted.
const (
	claimContractCurrent = "current"
	claimContractEarly   = "early"
)

// stepBackend is the part of the chain backend the phase steps read.
type stepBackend interface {
	BlockNumber(context.Context) (uint64, error)
	HeaderByNumber(context.Context, *big.Int) (*types.Header, error)
}

// phaseSteps runs a lottery transaction's steps within its phase, the
// blocks [start, end). Each step, receipt wait included, ends after
// revealStepBlocks or at end, whichever is first, so a pending transaction
// is looked at again, and replaced with raised fees when needed, while its
// phase is open (#793, #796). The reveal, the commit and the claim all run
// on it.
type phaseSteps struct {
	backend    stepBackend
	blockTime  func() time.Duration
	logger     log.Logger
	name       string // "reveal", "commit" or "claim", for the logs
	round      uint64
	start, end uint64
	// stop, if not nil, is checked before every step; true ends the
	// steps.
	stop func() bool
	// step takes one step at the given block; done ends the steps.
	step func(ctx context.Context, block uint64) (done bool, err error)
	// after, if not nil, is called after every step that is not done.
	after func(ctx context.Context)
	// realHead, if not nil, is asked before the steps end because the
	// block number reached end: the block number is an estimate between
	// header fetches and can run ahead of the chain, so the steps end
	// only if a real head is at or past end too (#902, spec section 12).
	realHead func(ctx context.Context) (uint64, bool)
}

// outcomeReadTimeout bounds, together, the reads made after a commit or a
// claim's phase to decide and log its outcome (#847): they use a context
// detached from the phase's, which may already be cancelled.
const outcomeReadTimeout = 5 * time.Second

// run takes steps until one is done, stop answers true, the phase ends or
// ctx is done. It reports whether it returned because it read a block at
// or after end.
func (p phaseSteps) run(ctx context.Context) (endSeen bool) {
	for {
		if p.stop != nil && p.stop() {
			return false
		}

		block, err := p.backend.BlockNumber(ctx)
		if err == nil && block >= p.end && p.realHead != nil {
			if head, ok := p.realHead(ctx); ok && head < p.end {
				block = head
			}
		}
		switch {
		case err != nil:
			p.logger.Debug(p.name+": reading block number", "error", err)
		case block >= p.end:
			return true
		case block >= p.start:
			until := min(p.end, block+revealStepBlocks)
			stepCtx, cancel := context.WithTimeout(ctx, time.Duration(until-block)*p.blockTime())
			done, err := p.step(stepCtx, block)
			// the step's own deadline ended it; an error of the step
			// that matches context.DeadlineExceeded while stepCtx was
			// live, such as an endpoint's dial timeout, is the
			// endpoint's and not the phase's
			stepTimedOut := errors.Is(stepCtx.Err(), context.DeadlineExceeded)
			bounded := until < p.end && ctx.Err() == nil && stepTimedOut
			cancel()
			switch {
			case err != nil && bounded && errors.Is(err, context.DeadlineExceeded):
				p.logger.Debug(p.name+" not mined within the step; checking it again", "round", p.round)
			case err != nil && (ctx.Err() != nil || (until == p.end && stepTimedOut && errors.Is(err, context.DeadlineExceeded))):
				// the phase ended the step, not a failure of the step;
				// the outcome is logged once at the phase's end (#847)
				p.logger.Debug(p.name+" step ended with the phase", "round", p.round, "error", err)
			case err != nil:
				p.logger.Error(err, p.name+" failed, retrying at the next block", "round", p.round)
			}
			if done {
				return false
			}
			if p.after != nil {
				p.after(ctx)
			}
			if bounded {
				// the step used its blocks waiting; look again at once
				continue
			}
		}

		select {
		case <-ctx.Done():
			return false
		case <-time.After(p.blockTime()):
		}
	}
}

// feeAtRisk reports whether the stored fee cap of the transaction is below
// the base fee that revealFeeHeadroomBlocks full blocks can reach from the
// latest block's: the latest base fee times (9/8)^revealFeeHeadroomBlocks,
// rounded up. Such a transaction can be overtaken by the base fee before
// the next step looks at it, so it is replaced now (#793).
func feeAtRisk(ctx context.Context, txService transaction.Service, backend stepBackend, txHash common.Hash) bool {
	stored, err := txService.StoredTransaction(txHash)
	if err != nil || stored.GasFeeCap == nil {
		return false
	}
	header, err := backend.HeaderByNumber(ctx, nil)
	if err != nil || header.BaseFee == nil {
		return false
	}
	return stored.GasFeeCap.Cmp(baseFeeAfterFullBlocks(header.BaseFee, revealFeeHeadroomBlocks)) < 0
}

// phaseTx is a commit or a claim within its phase: sent once, then
// replaced with raised fees like the reveal (#796). Its transactions are
// kept in memory only: a commit is not sent again after a restart, and a
// claim is sent again from the start.
type phaseTx struct {
	name      string
	round     uint64
	txService transaction.Service
	backend   stepBackend
	logger    log.Logger
	// send sends the transaction, calling hook before the broadcast, and
	// waits for its receipt until ctx ends.
	send func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error)
	// beforeBroadcast, if not nil, is called with the hash of the first
	// send and of every replacement before it is broadcast; an error
	// stops that broadcast.
	beforeBroadcast func(txHash common.Hash) error
	// onConfirmed, if not nil, is called when the contract answers the
	// gas estimate with AlreadyCommitted(); the commit passes it.
	onConfirmed func() error

	revertLog revertLog // the estimate reverts logged in the phase

	// priceAdjustedAt is the block of the first PriceAlreadyAdjusted()
	// answer to a claim's estimate; the claim ends on a second answer at
	// another block, which covers a short reorganisation (#1001).
	priceAdjustedAt   uint64
	priceAdjustedSeen bool
	// oraclePaused, if not nil, is asked before a claim ends on
	// PriceAlreadyAdjusted(): while the oracle is paused, or the read
	// fails, the revert is not final and the claim is asked again (#1001).
	oraclePaused func(ctx context.Context) (bool, error)

	block          uint64        // the block of the current step
	txs            []common.Hash // sent, oldest first
	sentBlock      uint64        // the block the newest was sent at
	firstSentBlock uint64        // the block the first was sent at

	// sendErr is the error the newest broadcast returned, or nil (#847).
	sendErr error
	// attempts counts the first-send attempts, and lastSendErr keeps the
	// last one's error, while nothing is listed (#847).
	attempts    int
	lastSendErr error

	done  bool
	mined common.Hash
	err   error // the outcome of a done transaction not mined
}

// listSent records a hash before its broadcast.
func (p *phaseTx) listSent(txHash common.Hash) error {
	if p.beforeBroadcast != nil {
		if err := p.beforeBroadcast(txHash); err != nil {
			return err
		}
	}
	if len(p.txs) == 0 {
		p.firstSentBlock = p.block
	}
	p.txs = append(p.txs, txHash)
	p.sentBlock = p.block
	return nil
}

// finish ends the transaction: mined as txHash when err is nil.
func (p *phaseTx) finish(txHash common.Hash, err error) {
	p.done = true
	p.err = err
	if err == nil {
		p.mined = txHash
	}
}

// step takes one step at block: the first send, or a look at the sent
// transactions with a replacement or a rebroadcast when needed. An error
// with done false is retried at the next step; a definite outcome is kept
// for result.
func (p *phaseTx) step(ctx context.Context, block uint64) (bool, error) {
	p.block = block

	if len(p.txs) == 0 {
		p.attempts++
		txHash, err := p.send(ctx, p.listSent)
		if len(p.txs) == 0 {
			p.lastSendErr = err
		} else {
			// listed by this send: keep its send error, not the
			// receipt wait's
			p.sendErr = nil
			var se *redistribution.SendError
			if errors.As(err, &se) {
				p.sendErr = se.Err
			}
		}
		switch {
		case err == nil:
			p.finish(txHash, nil)
			return true, nil
		case errors.Is(err, transaction.ErrTransactionReverted):
			p.finish(txHash, err)
			return true, nil
		case len(p.txs) == 0 && errors.Is(err, transaction.ErrEstimateReverted):
			return p.estimateReverted(ctx, err)
		case len(p.txs) == 0:
			// nothing was broadcast, for example because the reads
			// before the signing outlasted the step: send again at the
			// next step while the phase is open, as the reveal does
			return false, err
		case errors.Is(err, transaction.ErrNotBroadcast):
			p.finish(txHash, err)
			return true, nil
		}
		// sent, and not mined within the step, or the send's answer was
		// ambiguous: the next step looks at it
		return false, err
	}

	// any sent transaction mined: done, whichever it is
	if mined, _, _ := scanSent(ctx, p.txService, p.txs); mined != (common.Hash{}) {
		p.finish(mined, nil)
		return true, nil
	}

	newest := p.txs[len(p.txs)-1]
	st, err := p.txService.TransactionStatus(ctx, newest)
	if err != nil {
		return false, err
	}
	aged := block >= p.sentBlock+revealReplaceAfterBlocks
	switch st {
	case transaction.TxMined:
		p.finish(newest, nil)
		return true, nil
	case transaction.TxReverted:
		p.finish(newest, fmt.Errorf("%w: %s", transaction.ErrTransactionReverted, newest))
		return true, nil
	case transaction.TxPending:
		if !aged && !feeAtRisk(ctx, p.txService, p.backend, newest) {
			return false, nil
		}
		p.logger.Info(p.name+": replacing a pending transaction with raised fees", "tx", newest)
		return false, p.replace(ctx, newest)
	case transaction.TxNotFound:
		if !p.synced(ctx) {
			return false, nil
		}
		if aged || feeAtRisk(ctx, p.txService, p.backend, newest) {
			p.logger.Info(p.name+": replacing a lost transaction with raised fees", "tx", newest)
			return false, p.replace(ctx, newest)
		}
		p.logger.Info(p.name+": rebroadcasting a lost transaction", "tx", newest)
		err = p.txService.RebroadcastTransaction(ctx, newest)
		p.sendErr = err
		return false, err
	case transaction.TxCancelled:
		if !p.synced(ctx) {
			return false, nil
		}
		// every send shares one nonce: look at the others again, as one
		// can have been mined since the scan above, and decide only when
		// every lookup answered
		mined, reverted, failed := scanSent(ctx, p.txService, p.txs)
		switch {
		case mined != (common.Hash{}):
			p.finish(mined, nil)
			return true, nil
		case failed:
			return false, nil
		}
		// a reverted one of them used the nonce
		if reverted != (common.Hash{}) {
			p.finish(reverted, fmt.Errorf("%w: %s", transaction.ErrTransactionReverted, reverted))
			return true, nil
		}
		p.finish(newest, fmt.Errorf("%w: %s", transaction.ErrTransactionCancelled, newest))
		return true, nil
	}
	return false, nil
}

// replace sends a replacement of newest with raised fees. A replacement
// that was listed becomes the newest, and its send error, or nil, is kept.
func (p *phaseTx) replace(ctx context.Context, newest common.Hash) error {
	listed := len(p.txs)
	_, err := p.txService.ReplaceTransaction(ctx, newest, p.listSent)
	if len(p.txs) > listed {
		p.sendErr = err
	}
	return err
}

// estimateReverted ends or continues the transaction after its first send
// was not sent because the gas estimate reverted (#851): a revert that
// holds for the whole round ends it with the error, which wraps
// transaction.ErrNotBroadcast; AlreadyCommitted() ends a commit as
// committed; AlreadyClaimed() ends a claim with errClaimedByOther; any
// other revert is asked again at the next block.
func (p *phaseTx) estimateReverted(ctx context.Context, err error) (bool, error) {
	kind, revert := redistribution.EstimateRevert(err)
	switch {
	case kind == redistribution.RevertRoundLong:
		p.logger.Error(err, fmt.Sprintf("%s not sent: the contract answers %s for the whole round", p.name, revert), "round", p.round)
		p.finish(common.Hash{}, fmt.Errorf("%w: %w", errRoundLongRevert, err))
		return true, nil
	case kind == redistribution.RevertCommitted && p.name == commit.String():
		// The node's overlay has a commit in this round. Removing the key
		// would skip a reveal the commit may be owed, and a commit
		// without a reveal freezes the stake, so the commit ends as
		// committed and the reveal phase reveals with the stored key.
		// Nothing of this round was listed, because only the first send
		// estimates; so the commit on chain was sent with another key
		// (state lost or restored, or a second node instance on the same
		// wallet), and that reveal is expected to revert. Keeping the key
		// costs at most that revert and the last-chance send.
		if p.onConfirmed != nil {
			if cErr := p.onConfirmed(); cErr != nil {
				p.logger.Error(cErr, "storing the contract's commit confirmation", "round", p.round)
			}
		}
		p.logger.Info("commit not sent: the contract answers AlreadyCommitted(); revealing in the reveal phase", "round", p.round)
		p.finish(p.newest(), nil)
		return true, nil
	case kind == redistribution.RevertClaimed && p.name == claim.String():
		p.finish(common.Hash{}, fmt.Errorf("%w: %w", errClaimedByOther, err))
		return true, nil
	case kind == redistribution.RevertPriceAdjusted && p.name == claim.String():
		if p.oraclePaused != nil {
			if paused, perr := p.oraclePaused(ctx); perr != nil || paused {
				p.logger.Debug("claim estimate answers PriceAlreadyAdjusted() while the oracle's pause cannot be ruled out; asking again", "round", p.round, "paused", paused, "error", perr)
				return false, nil
			}
		}
		if !p.priceAdjustedSeen || p.priceAdjustedAt == p.block {
			p.priceAdjustedSeen, p.priceAdjustedAt = true, p.block
			p.logger.Debug("claim estimate answers PriceAlreadyAdjusted(); asking again at the next block", "round", p.round, "block", p.block)
			return false, nil
		}
		p.finish(common.Hash{}, fmt.Errorf("%w: %w", errPriceAdjusted, err))
		return true, nil
	}
	p.revertLog.log(p.logger, p.name, p.round, err)
	return false, nil
}

// revertLog logs a gas estimate revert that is asked again at the next
// block: the first one of the phase at error level, repeats of the same
// text at debug level, so a revert at a phase boundary costs one error
// line, not one per block (#851).
type revertLog struct {
	last string
}

func (l *revertLog) log(logger log.Logger, name string, round uint64, err error) {
	msg := name + " not sent: the gas estimate reverts; asking again at the next block"
	if text := err.Error(); text != l.last {
		l.last = text
		logger.Error(err, msg, "round", round)
		return
	}
	logger.Debug(msg, "round", round, "error", err)
}

// scanSent looks every listed transaction up and returns one that is mined
// and one that reverted, each zero when there is none, and whether a
// lookup failed. The commit, the claim and the reveal share it.
func scanSent(ctx context.Context, txService transaction.Service, hashes []common.Hash) (mined, reverted common.Hash, failed bool) {
	for _, txHash := range hashes {
		st, err := txService.TransactionStatus(ctx, txHash)
		if err != nil {
			failed = true
			continue
		}
		switch st {
		case transaction.TxMined:
			return txHash, reverted, failed
		case transaction.TxReverted:
			reverted = txHash
		}
	}
	return common.Hash{}, reverted, failed
}

func (p *phaseTx) synced(ctx context.Context) bool {
	header, err := p.backend.HeaderByNumber(ctx, nil)
	if err != nil {
		return false
	}
	return headerFresh(header)
}

// result is the mined hash, or the newest sent hash with the reason none
// was mined; an error wrapping transaction.ErrNotBroadcast when nothing was
// sent. phaseEnded is true when the outcome was logged at the phase's end:
// the error then wraps errNotMinedInPhase, or errNotSentInPhase, also when
// ctx was cancelled.
func (p *phaseTx) result(ctx context.Context, phaseEnded bool) (common.Hash, error) {
	if p.done {
		if p.err == nil {
			return p.mined, nil
		}
		return p.newest(), p.err
	}
	if phaseEnded {
		if len(p.txs) == 0 {
			return common.Hash{}, fmt.Errorf("%s: %w: %w", p.name, errNotSentInPhase, transaction.ErrNotBroadcast)
		}
		return p.newest(), fmt.Errorf("%s: %w", p.name, errNotMinedInPhase)
	}
	cause := errNotMinedInPhase
	if err := ctx.Err(); err != nil {
		cause = err
	}
	if len(p.txs) == 0 {
		// the phase or ctx ended before the first send
		return common.Hash{}, fmt.Errorf("%s: %w: %w", p.name, transaction.ErrNotBroadcast, cause)
	}
	return p.newest(), fmt.Errorf("%s: %w", p.name, cause)
}

func (p *phaseTx) newest() common.Hash {
	if len(p.txs) == 0 {
		return common.Hash{}
	}
	return p.txs[len(p.txs)-1]
}

// sendInPhase sends a commit or a claim of round at once, as before, and
// replaces it until one of its transactions is mined or block end, where
// its phase ends (#796). It returns the mined hash, or the newest sent hash
// and why none was mined. onConfirmed, if not nil, is called when the
// contract answers the commit's estimate with AlreadyCommitted() (#851).
func (r *Revealer) sendInPhase(ctx context.Context, name string, round, end uint64,
	send func(ctx context.Context, hook transaction.BeforeBroadcastFunc) (common.Hash, error),
	beforeBroadcast func(txHash common.Hash) error,
	onConfirmed func() error,
	opts ...phaseTxOption,
) (common.Hash, error) {
	tx := &phaseTx{
		name:            name,
		round:           round,
		txService:       r.txService,
		backend:         r.backend,
		logger:          r.logger,
		send:            send,
		beforeBroadcast: beforeBroadcast,
		onConfirmed:     onConfirmed,
	}
	for _, o := range opts {
		o(tx)
	}
	endSeen := phaseSteps{
		backend:   r.backend,
		blockTime: r.stepTime(),
		logger:    r.logger,
		name:      name,
		round:     round,
		end:       end,
		step:      tx.step,
	}.run(ctx)
	if tx.done {
		return tx.result(ctx, false)
	}

	// The phase context may be cancelled already: the outcome is then
	// read with a detached one, not persistent, bounded by
	// outcomeReadTimeout. The line's own reads always use it, so a hung
	// endpoint delays the line by at most that.
	octx, cancel := context.WithTimeout(transaction.WithPersistentCalls(context.WithoutCancel(ctx), 0), outcomeReadTimeout)
	defer cancel()

	var newest newestStatus
	if len(tx.txs) > 0 {
		// mined in the phase's last blocks, after the last step looked.
		// While the phase context is live the scan uses it, with its
		// persistent calls, as the steps do; a scan it cut short is
		// made again with the detached context.
		var mined common.Hash
		if ctx.Err() == nil {
			mined, newest = tx.finalScan(ctx)
		}
		if mined == (common.Hash{}) && ctx.Err() != nil {
			mined, newest = tx.finalScan(octx)
		}
		if mined != (common.Hash{}) {
			tx.finish(mined, nil)
			return tx.result(ctx, false)
		}
		if newest.err == nil && newest.state == transaction.TxReverted {
			// reverted after the last step looked: a definite outcome,
			// as at a step
			txHash := tx.newest()
			tx.finish(txHash, fmt.Errorf("%w: %s", transaction.ErrTransactionReverted, txHash))
			return tx.result(ctx, false)
		}
	}

	ended := endSeen
	if !ended {
		block, err := r.backend.BlockNumber(octx)
		ended = err == nil && block >= end
	}
	if !ended {
		// stopping within the phase, or the end could not be read
		return tx.result(ctx, false)
	}
	tx.logOutcome(octx, end, r.length(round), newest)
	return tx.result(ctx, true)
}

// newestStatus is what the final scan read for the newest listed hash.
type newestStatus struct {
	state transaction.TxState
	err   error
}

// finalScan looks every listed transaction up once and returns one that
// is mined, or zero, with what the lookup of the newest answered.
func (p *phaseTx) finalScan(ctx context.Context) (mined common.Hash, newest newestStatus) {
	last := len(p.txs) - 1
	for i, txHash := range p.txs {
		st, err := p.txService.TransactionStatus(ctx, txHash)
		if i == last {
			newest = newestStatus{state: st, err: err}
		}
		if err == nil && st == transaction.TxMined {
			return txHash, newest
		}
	}
	return common.Hash{}, newest
}

// unknownValue is logged for a value of the outcome line that could not
// be read.
const unknownValue = "unknown"

// logOutcome logs, once, a commit or claim whose phase ended with none of
// its transactions mined (#847): one sent and not mined, with its price
// against the chain's, or one never sent, with the last attempt's error.
// A commit not mined is a warning: the round is lost, and no reveal is
// sent for it. A claim not mined, and a transaction never sent, are
// errors.
func (p *phaseTx) logOutcome(ctx context.Context, end, blocksPerRound uint64, newest newestStatus) {
	if len(p.txs) == 0 {
		p.logger.Error(p.lastSendErr, fmt.Sprintf("%s not sent in the %s phase", p.name, p.name), "round", p.round, "attempts", p.attempts)
		return
	}

	txHash := p.newest()
	var nonce, tip, feeCap, baseFee, included any = unknownValue, unknownValue, unknownValue, unknownValue, unknownValue
	if stored, err := p.txService.StoredTransaction(txHash); err == nil {
		nonce = stored.Nonce
		if stored.GasTipCap != nil {
			tip = stored.GasTipCap
		}
		if stored.GasFeeCap != nil {
			feeCap = stored.GasFeeCap
		}
	}
	if end > 0 {
		if header, err := p.backend.HeaderByNumber(ctx, new(big.Int).SetUint64(end-1)); err == nil && header != nil && header.BaseFee != nil {
			baseFee = header.BaseFee
		}
	}
	if v, err := p.txService.IncludedTip(ctx); err == nil && v != nil {
		included = v
	}
	status := unknownValue
	if newest.err == nil {
		status = statusName(newest.state)
	}
	if blocksPerRound == 0 {
		blocksPerRound = 1
	}

	kv := []any{
		"round", p.round,
		"tx", txHash,
		"nonce", nonce,
		"tip", tip,
		"fee_cap", feeCap,
		"base_fee", baseFee,
		"included_tip_p10", included,
		"sent_at_phase_block", p.firstSentBlock % blocksPerRound,
		"last_sent_at_phase_block", p.sentBlock % blocksPerRound,
		"replacements", len(p.txs) - 1,
		"status", status,
	}
	if p.sendErr != nil {
		kv = append(kv, "send_error", p.sendErr)
	}
	if newest.err != nil {
		kv = append(kv, "read_error", newest.err)
	}
	msg := fmt.Sprintf("%s sent but not mined by the end of the %s phase", p.name, p.name)
	if p.name == commit.String() {
		p.logger.Warning(msg, kv...)
		return
	}
	p.logger.Error(nil, msg, kv...)
}

// statusName is the outcome line's name for the newest transaction's
// state.
func statusName(st transaction.TxState) string {
	switch st {
	case transaction.TxPending:
		return "pending"
	case transaction.TxNotFound:
		return "not_found"
	case transaction.TxCancelled:
		return "cancelled"
	}
	return unknownValue
}
