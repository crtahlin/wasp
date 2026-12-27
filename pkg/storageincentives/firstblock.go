// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

// The first-block reveal (wasp #1060, docs/experiments/first-block-reveal).
//
// The first reveal of a round sets the round's seed from the prevrandao of
// the block it lands in, and that value is public about one slot before
// the block. A revealer that waits while no reveal has landed picks, block
// by block, the seed that makes it win. A reveal in the first block of the
// reveal phase fixes the seed for everyone. So the node sends its reveal
// as soon as the header of the last commit-phase block is seen: that block
// is sealed, so the reveal cannot land in it, and the earliest block it can
// land in is the first reveal block.
const (
	// firstBlockPollInterval is how often the head is read while waiting
	// for the last commit-phase block.
	firstBlockPollInterval = 250 * time.Millisecond
	// firstBlockPollStartBlocks is how many blocks before the last
	// commit-phase block the polling starts; before that the wait goes by
	// the block time.
	firstBlockPollStartBlocks = 3
	// firstBlockMaxSleepBlocks caps one wait by the block time, so a
	// single head read far behind is read again within that many blocks.
	firstBlockMaxSleepBlocks = 5
	// revealGasLimit is the gas limit of the first-block reveal. A set
	// limit keeps the transaction service from estimating, and the
	// estimate reverts with NotRevealPhase before the reveal phase. It is
	// the floor every reveal already uses (MinEstimatedGasLimit); reveals
	// on mainnet used 110,000 to 210,000 gas.
	revealGasLimit = 800_000
)

// firstBlockTipFloor is the lowest tip of the first-block reveal, 0.1 gwei,
// above the 0.01 gwei most nodes pay, so that the proposer of the first
// reveal block includes it.
var firstBlockTipFloor = big.NewInt(100_000_000)

// firstBlockResult is how a first-block reveal attempt ended, the label of
// the first_block_reveal metric.
type firstBlockResult string

const (
	firstBlockSent firstBlockResult = "sent"
	// firstBlockHeadMissed: the head was past the last commit-phase block
	// before it was seen, for example after a slow start or a lagging
	// endpoint; the reveal loop reveals as before.
	firstBlockHeadMissed firstBlockResult = "head_missed"
	// firstBlockNotOwed: no mined commit, or a reveal already listed.
	firstBlockNotOwed firstBlockResult = "not_owed"
	firstBlockError   firstBlockResult = "error"
	firstBlockStopped firstBlockResult = "stopped"
)

// SetFirstBlockReveal turns the first-block reveal on or off
// (storage-incentives-first-block-reveal). Set before the agent runs.
func (r *Revealer) SetFirstBlockReveal(enabled bool) {
	r.firstBlockOn = enabled
}

// FirstBlockRevealEnabled reports SetFirstBlockReveal's setting.
func (r *Revealer) FirstBlockRevealEnabled() bool {
	return r.firstBlockOn
}

// FirstBlockReveal waits for the header of the last block of the round's
// commit phase and then sends the round's reveal at once, with a fixed gas
// limit and a tip of at least firstBlockTipFloor. It returns once the
// reveal is sent and its first wait is over, or when it cannot be sent
// from the last commit-phase block. The reveal loop takes the round over
// in the reveal phase either way: it finds a sent reveal in the round's
// list and never sends a second one on a new nonce for it.
func (r *Revealer) FirstBlockReveal(ctx context.Context, round uint64) firstBlockResult {
	res := r.firstBlockReveal(ctx, round)
	r.metrics.FirstBlockReveals.WithLabelValues(string(res)).Inc()
	r.logger.Debug("first-block reveal", "round", round, "result", res)
	return res
}

func (r *Revealer) firstBlockReveal(ctx context.Context, round uint64) firstBlockResult {
	revealStart := r.revealStart(round)
	if revealStart == 0 {
		return firstBlockNotOwed
	}
	trigger := revealStart - 1
	// one round length of block times at most: a head that keeps
	// reading far behind, or never moves, does not hold the goroutine
	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(r.length(round), 1))*r.blockTime())
	defer cancel()
	for {
		if ctx.Err() != nil {
			return firstBlockStopped
		}
		// Across a step back no head decides the trigger; the reveal loop
		// handles the round (spec section 7 of the step-back spec).
		if r.order.SteppedBack() {
			return firstBlockHeadMissed
		}
		// The real head, never the block number estimate: the estimate
		// can run ahead of the chain, and a reveal sent before the last
		// commit-phase block is sealed can land in it and revert.
		head, ok := r.realHead(ctx)
		wait := firstBlockPollInterval
		switch {
		case !ok:
		case head > trigger:
			return firstBlockHeadMissed
		case head == trigger:
			return r.sendFirstBlockReveal(ctx, round, head)
		case trigger-head > firstBlockPollStartBlocks:
			// capped, so one head read far behind is checked again soon
			wait = time.Duration(min(trigger-head-firstBlockPollStartBlocks, firstBlockMaxSleepBlocks)) * r.blockTime()
		}
		select {
		case <-ctx.Done():
			return firstBlockStopped
		case <-time.After(wait):
		}
	}
}

func (r *Revealer) sendFirstBlockReveal(ctx context.Context, round, head uint64) firstBlockResult {
	if r.state.HasRevealed(round) || !r.hasCommit(round) {
		return firstBlockNotOwed
	}
	if txs, _ := r.state.RevealTxs(round); len(txs) > 0 {
		return firstBlockNotOwed
	}
	if !r.commitMined(ctx, round) {
		return firstBlockNotOwed
	}

	sendCtx := redistribution.WithMinTip(sctx.SetGasLimit(ctx, revealGasLimit), firstBlockTipFloor)
	// bounded like a reveal step: the reveal loop looks at the reveal
	// again in the reveal phase
	sendCtx, cancel := context.WithTimeout(sendCtx, time.Duration(revealStepBlocks+1)*r.blockTime())
	defer cancel()

	r.logger.Info("sending the reveal at the last block of the commit phase", "round", round, "block", head)
	if _, err := r.Reveal(sendCtx, round); err != nil && ctx.Err() == nil && sendCtx.Err() == nil {
		r.logger.Warning("first-block reveal failed; the reveal phase retries it", "round", round, "error", err)
		if txs, _ := r.state.RevealTxs(round); len(txs) == 0 {
			return firstBlockError
		}
	}
	return firstBlockSent
}

// commitMined reports whether the round's commit is known to be on chain:
// confirmed by the contract, or a listed commit mined. Unlike the reveal
// step's commit check, an unknown answer is no: the first-block reveal is
// only an earlier send, and the reveal loop decides the unclear cases.
func (r *Revealer) commitMined(ctx context.Context, round uint64) bool {
	if r.state.CommitConfirmed(round) {
		return true
	}
	mined, _, _ := scanSent(ctx, r.txService, r.state.CommitTxs(round))
	return mined != (common.Hash{})
}

// revertPlace is where a reverted reveal was mined, from its receipt.
type revertPlace int

const (
	// revertInPhase: in the reveal phase or later; the round is over.
	revertInPhase revertPlace = iota
	// revertBeforePhase: in a block before the round's reveal phase.
	// Only a reveal sent at the last commit-phase block can be, and only
	// when a reorganisation replaced that block. It used its nonce but
	// does not end the round (wasp #1060).
	revertBeforePhase
	// revertUnknown: the receipt could not be read. The round is not
	// ended on it; the next step reads it again, and the claim phase
	// still ends the steps.
	revertUnknown
)

// revertedWhere reads the receipt of txHash, a reverted reveal of the
// round, and reports where it was mined.
func (r *Revealer) revertedWhere(ctx context.Context, round uint64, txHash common.Hash) revertPlace {
	rctx, cancel := context.WithTimeout(ctx, outcomeReadTimeout)
	defer cancel()
	receipt, err := r.txService.WaitForReceipt(rctx, txHash)
	if err != nil || receipt == nil || receipt.BlockNumber == nil {
		return revertUnknown
	}
	if receipt.Status == 0 && receipt.BlockNumber.Uint64() < r.revealStart(round) {
		return revertBeforePhase
	}
	return revertInPhase
}

// scanSentReveals is scanSent for the round's listed reveals, except that
// a reveal that reverted before the reveal phase is skipped: after one,
// the list holds reveals on two nonces, and the old revert says nothing
// about the newer nonce. A reverted reveal whose receipt cannot be read
// counts as a failed lookup (wasp #1060).
func (r *Revealer) scanSentReveals(ctx context.Context, round uint64, txs []common.Hash) (mined, reverted common.Hash, failed bool) {
	for len(txs) > 0 {
		mined, reverted, failed = scanSent(ctx, r.txService, txs)
		if mined != (common.Hash{}) || reverted == (common.Hash{}) {
			return mined, reverted, failed
		}
		switch r.revertedWhere(ctx, round, reverted) {
		case revertInPhase:
			return mined, reverted, failed
		case revertUnknown:
			return common.Hash{}, common.Hash{}, true
		}
		rest := make([]common.Hash, 0, len(txs)-1)
		for _, h := range txs {
			if h != reverted {
				rest = append(rest, h)
			}
		}
		txs = rest
	}
	return common.Hash{}, common.Hash{}, failed
}

// receiptReader is the part of a chain backend that reads a receipt by
// hash without waiting. The node's backend has it; a backend without it
// records no offset.
type receiptReader interface {
	TransactionReceipt(ctx context.Context, txHash common.Hash) (*types.Receipt, error)
}

// observeRevealMined records the block offset in the round at which the
// node's reveal was mined, and logs it (wasp #1060). It reads the receipt
// once and never waits for it: a receipt not readable now records nothing.
func (r *Revealer) observeRevealMined(ctx context.Context, round uint64, txHash common.Hash) {
	rr, ok := r.backend.(receiptReader)
	if !ok {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, outcomeReadTimeout)
	defer cancel()
	receipt, err := rr.TransactionReceipt(rctx, txHash)
	if err != nil || receipt == nil || receipt.BlockNumber == nil {
		return
	}
	first := r.firstBlock(round)
	block := receipt.BlockNumber.Uint64()
	if block < first {
		return
	}
	offset := block - first
	r.metrics.RevealMinedOffset.Observe(float64(offset))
	r.logger.Info("reveal mined", "round", round, "tx", txHash, "block", block, "offset", offset, "first_reveal_block", block == r.revealStart(round))
}
