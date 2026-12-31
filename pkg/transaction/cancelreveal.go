// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// lotteryDescriptions are the descriptions the storage incentives give their
// commit, reveal and claim; a stored transaction with one of them is a
// lottery transaction.
var lotteryDescriptions = []string{"commit transaction", "reveal transaction", "claim win transaction"}

// SetLotteryContracts implements Service.
func (t *transactionService) SetLotteryContracts(addresses ...common.Address) {
	addrs := append([]common.Address(nil), addresses...)
	t.lotteryContracts.Store(&addrs)
}

// IsLotteryTransaction implements Service. A transaction to any listed
// redistribution contract is a lottery transaction whatever its marks say,
// because a transaction stored by an earlier build carries no
// SelfReplacing flag; a transaction marked SelfReplacing, or described as a
// commit, reveal or claim, is one too. An unknown transaction counts as one,
// so that it is never cancelled automatically.
func (t *transactionService) IsLotteryTransaction(txHash common.Hash) bool {
	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return true
	}
	return t.isLottery(stored.To, stored.SelfReplacing, stored.Description)
}

// isLottery is IsLotteryTransaction's rule for a transaction to to, with
// its SelfReplacing mark and description.
func (t *transactionService) isLottery(to *common.Address, selfReplacing bool, description string) bool {
	if addrs := t.lotteryContracts.Load(); addrs != nil && to != nil {
		for _, addr := range *addrs {
			if *to == addr {
				return true
			}
		}
	}
	if selfReplacing {
		return true
	}
	for _, d := range lotteryDescriptions {
		if strings.HasPrefix(description, d) {
			return true
		}
	}
	return false
}

// exemptFromMaxFeeCap reports whether transaction-max-fee-cap leaves a
// stored transaction unlimited: a lottery transaction (isLottery, so also
// one stored by an older build without the SelfReplacing mark) and a
// cancellation that protects a reveal, because a missed reveal freezes the
// stake for days, which costs far more than any fee (#936). A late
// cancellation (CancelReasonLate), whose phase is over, is limited.
func (t *transactionService) exemptFromMaxFeeCap(stored *StoredTransaction) bool {
	return stored.CancelReason == CancelReasonReveal || t.isLottery(stored.To, stored.SelfReplacing, stored.Description)
}

// CancelForRevealGas is the gas limit of a cancellation that protects a
// reveal: a plain transfer.
const CancelForRevealGas = MinGasLimit

// CancellationFees returns the fee cap and tip of a cancellation of blocker:
// each the larger of the suggestion and the blocker's value plus
// ReplacementBumpPercent, and the fee cap never below the tip.
func CancellationFees(suggestedFeeCap, suggestedTip *big.Int, blocker *StoredTransaction) (feeCap, tip *big.Int) {
	feeCap = bigMax(suggestedFeeCap, bumped(blocker.GasFeeCap))
	tip = bigMax(suggestedTip, bumped(blocker.GasTipCap))
	return bigMax(feeCap, tip), tip
}

// CancelForReveal implements Service. The cancellation is a zero-value
// transfer to the node's own address at the blocker's nonce, its fee cap and
// tip each the larger of the current suggestion and the blocker's value
// plus ReplacementBumpPercent, so that an endpoint that still holds the
// blocker accepts it as a replacement. It is stored, with Replaces set to
// the blocker and CancelReason CancelReasonReveal, and the blocker marked
// CancelledForReveal, before it is sent (storeAndBroadcast); it is sent
// with copies to every endpoint and then watched like any other entry. The
// nonce is not released: the entry is removed only when the chain nonce
// passes it.
func (t *transactionService) CancelForReveal(ctx context.Context, txHash common.Hash, round uint64) (common.Hash, error) {
	var blockedReason string
	stored, newHash, err := t.cancelAtNonce(ctx, txHash, 0,
		func(stored *StoredTransaction) storeMeta {
			if p, err := t.getPending(txHash); err == nil {
				blockedReason = p.BlockedReason
			}
			return storeMeta{
				description:  fmt.Sprintf("cancellation to protect the reveal of round %d", round),
				replaces:     txHash,
				cancelReason: CancelReasonReveal,
			}
		},
		func(stored *StoredTransaction) error {
			stored.CancelledForReveal = true
			return t.store.Put(storedTransactionKey(txHash), *stored)
		})
	if newHash == (common.Hash{}) {
		return newHash, err
	}
	t.metrics.CancelledForReveal.Inc()
	t.logger.Error(nil, fmt.Sprintf("cancelled transaction %s at nonce %d to protect the reveal of round %d", txHash, stored.Nonce, round),
		"tx", txHash, "cancellation", newHash, "nonce", stored.Nonce, "round", round,
		"description", stored.Description, "blocked_reason", blockedReason)
	return newHash, err
}

// lateCancelBaseFeeMultiple is the fee cap of a late cancellation in
// multiples of the latest base fee (plus the tip), as for a lottery
// transaction: the nonce it frees holds back the node's next commit. The
// fee paid is still the base fee plus the tip (#845).
const lateCancelBaseFeeMultiple = 4

// CancelLateLottery implements Service. The cancellation is priced as
// CancelForReveal's, with the fee cap raised to at least
// lateCancelBaseFeeMultiple times the latest base fee plus the tip, and
// stored, with Replaces set and CancelReason CancelReasonLate, before it is
// sent. It is neither SelfReplacing nor a lottery transaction, so the
// watchdog sends it again and raises its fee as for any pending
// transaction (#819).
func (t *transactionService) CancelLateLottery(ctx context.Context, txHash common.Hash, round uint64, phase string) (common.Hash, error) {
	_, newHash, err := t.cancelAtNonce(ctx, txHash, lateCancelBaseFeeMultiple,
		func(*StoredTransaction) storeMeta {
			return storeMeta{
				description:  fmt.Sprintf("cancellation of the %s of round %d, not mined in its phase", phase, round),
				replaces:     txHash,
				cancelReason: CancelReasonLate,
			}
		}, nil)
	return newHash, err
}

// cancelAtNonce signs a zero-value transfer to the node's own address at
// the stored transaction's nonce, its fee cap and tip from
// CancellationFees, the fee cap raised to baseFeeMultiple times the latest
// base fee plus the tip when baseFeeMultiple is above 0. It stores it with
// the meta built from the stored transaction, calls markBlocker (if not
// nil) before the broadcast, and sends it (storeAndBroadcast). It returns
// the stored transaction, the cancellation's hash and the send's error.
func (t *transactionService) cancelAtNonce(ctx context.Context, txHash common.Hash, baseFeeMultiple uint64,
	meta func(*StoredTransaction) storeMeta, markBlocker func(*StoredTransaction) error,
) (*StoredTransaction, common.Hash, error) {
	t.lock.Lock()
	defer t.lock.Unlock()

	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return nil, common.Hash{}, notBroadcast(err)
	}
	if stored.DroppedAtReset {
		return stored, common.Hash{}, notBroadcast(ErrDroppedAtReset)
	}
	m := meta(stored)

	gasFeeCap, gasTipCap, err := t.backend.SuggestedFeeAndTip(ctx, nil, 0)
	if err != nil {
		return stored, common.Hash{}, notBroadcast(err)
	}
	gasFeeCap, gasTipCap = CancellationFees(gasFeeCap, gasTipCap, stored)
	if baseFeeMultiple > 0 {
		gasFeeCap = t.raiseFeeCap(ctx, gasFeeCap, gasTipCap, baseFeeMultiple)
	}

	signedTx, err := t.signer.SignTx(types.NewTx(&types.DynamicFeeTx{
		Nonce:     stored.Nonce,
		ChainID:   t.chainID,
		To:        &t.sender,
		Value:     big.NewInt(0),
		Gas:       MinGasLimit,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Data:      []byte{},
	}), t.chainID)
	if err != nil {
		return stored, common.Hash{}, notBroadcast(err)
	}

	var hook BeforeBroadcastFunc
	if markBlocker != nil {
		hook = func(common.Hash) error { return markBlocker(stored) }
	}
	newHash, err := t.storeAndBroadcast(ctx, signedTx, m, hook)
	return stored, newHash, err
}
