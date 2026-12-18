// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// Pending transactions from a replaced history. See
// docs/experiments/pending-after-reset/spec.md (#985).

// ErrDroppedAtReset is returned for a stored transaction that
// transaction-reset-nonce-floor marked as never to be sent, replaced or
// cancelled again (#985). Nothing is signed, stored or sent.
var ErrDroppedAtReset = errors.New("transaction: removed by transaction-reset-nonce-floor")

// CancelReasonReset is the CancelReason of the zero-value transfer that
// replaces, in the pools, a pending transaction removed by
// transaction-reset-nonce-floor (#985).
const CancelReasonReset = "reset"

// resetTransfersKey holds the nonce, fee cap and tip of each replacement
// transfer sent by transaction-reset-nonce-floor whose nonce the chain has
// not passed yet (#985).
const resetTransfersKey = "transaction_reset_transfers"

// resetTransfer is a replacement transfer the node remembers, so that a
// new transaction at its nonce is priced above it.
type resetTransfer struct {
	Nonce     uint64   `json:"nonce"`
	GasFeeCap *big.Int `json:"gasFeeCap"`
	GasTipCap *big.Int `json:"gasTipCap"`
}

// loadResetTransfers reads the remembered transfers once, at every start,
// with or without the reset setting: one store read, no chain read.
func (t *transactionService) loadResetTransfers() error {
	var list []resetTransfer
	if err := t.store.Get(resetTransfersKey, &list); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("read reset transfers: %w", err)
	}
	t.resetMu.Lock()
	defer t.resetMu.Unlock()
	t.resetTransfers = list
	return nil
}

// rememberResetTransfer adds a transfer to the list, in memory and in the
// store, replacing one at the same nonce.
func (t *transactionService) rememberResetTransfer(rt resetTransfer) error {
	t.resetMu.Lock()
	defer t.resetMu.Unlock()
	list := make([]resetTransfer, 0, len(t.resetTransfers)+1)
	for _, r := range t.resetTransfers {
		if r.Nonce != rt.Nonce {
			list = append(list, r)
		}
	}
	list = append(list, rt)
	if err := t.store.PutSync(resetTransfersKey, list); err != nil {
		return fmt.Errorf("write reset transfers: %w", err)
	}
	t.resetTransfers = list
	return nil
}

// pruneResetTransfers forgets every transfer whose nonce is below
// chainNonce, a chain nonce its caller already read; the key is deleted
// when the list is empty. Nothing is read or written while the list holds
// no such transfer.
func (t *transactionService) pruneResetTransfers(chainNonce uint64) {
	t.resetMu.Lock()
	defer t.resetMu.Unlock()
	if len(t.resetTransfers) == 0 {
		return
	}
	kept := make([]resetTransfer, 0, len(t.resetTransfers))
	for _, r := range t.resetTransfers {
		if r.Nonce >= chainNonce {
			kept = append(kept, r)
		}
	}
	if len(kept) == len(t.resetTransfers) {
		return
	}
	var err error
	if len(kept) == 0 {
		err = t.store.Delete(resetTransfersKey)
	} else {
		err = t.store.PutSync(resetTransfersKey, kept)
	}
	if err != nil {
		t.logger.Error(err, "updating the remembered reset transfers failed")
		return
	}
	t.resetTransfers = kept
}

// resetTransferAt returns the remembered transfer at nonce.
func (t *transactionService) resetTransferAt(nonce uint64) (resetTransfer, bool) {
	t.resetMu.Lock()
	defer t.resetMu.Unlock()
	for _, r := range t.resetTransfers {
		if r.Nonce == nonce {
			return r, true
		}
	}
	return resetTransfer{}, false
}

// aboveResetTransfer raises a new transaction's fee cap and tip to at least
// the remembered transfer's at its nonce plus ReplacementBumpPercent, so
// that a pool holding the transfer takes the new transaction as its
// replacement (spec section 1a). Without a transfer at nonce the fees are
// returned unchanged.
func (t *transactionService) aboveResetTransfer(nonce uint64, gasFeeCap, gasTipCap *big.Int) (*big.Int, *big.Int) {
	rt, ok := t.resetTransferAt(nonce)
	if !ok {
		return gasFeeCap, gasTipCap
	}
	gasFeeCap = bigMax(gasFeeCap, bumped(rt.GasFeeCap))
	gasTipCap = bigMax(gasTipCap, bumped(rt.GasTipCap))
	return bigMax(gasFeeCap, gasTipCap), gasTipCap
}

// firstFreeNonce is the lowest nonce at or above start that no nonce in
// covered uses.
func firstFreeNonce(start uint64, covered map[uint64]bool) uint64 {
	g := start
	for covered[g] {
		g++
	}
	return g
}

// resetPendingAboveGap is the step transaction-reset-nonce-floor runs at
// start, after the floor is seeded and before any receipt wait or watchdog
// check (spec section 1). It reads the chain nonce and the pending nonce
// once, finds the first free nonce, marks every stored transaction at or
// above it, removes the pending entries above it, and replaces each
// removed transaction in the pools with a zero-value transfer to the
// node's own address, sent once.
func (t *transactionService) resetPendingAboveGap(ctx context.Context) error {
	chainNonce, err := t.backend.NonceAt(ctx, t.sender, nil)
	var pendingNonce uint64
	if err == nil {
		pendingNonce, err = t.backend.PendingNonceAt(ctx, t.sender)
	}
	if err != nil {
		t.logger.Warning("transaction-reset-nonce-floor: the chain nonce could not be read; no pending transaction was removed", "error", err)
		return nil
	}

	entries, err := t.pendingEntries()
	if err != nil {
		return fmt.Errorf("list pending transactions: %w", err)
	}
	covered := make(map[uint64]bool, len(entries))
	for _, e := range entries {
		covered[e.stored.Nonce] = true
	}
	g := firstFreeNonce(max(chainNonce, pendingNonce), covered)
	var removed []pendingEntry
	for _, e := range entries {
		if e.stored.Nonce > g {
			removed = append(removed, e)
		}
	}

	// Mark before the entries go: a crash in between leaves an entry whose
	// record is marked, never an unmarked record without its entry.
	marked, err := t.markFrom(g)
	if err != nil {
		return err
	}

	// A failed delete fails the start, as a failed mark does: the entry
	// would keep counting for the next nonce, and its replacement and log
	// line would be wrong. The next start with the setting removes it.
	for _, e := range removed {
		if err := t.deletePending(e.hash); err != nil {
			return fmt.Errorf("transaction-reset-nonce-floor: remove pending transaction %s: %w", e.hash, err)
		}
		t.watchdog.settled(t, e.hash)
	}

	replacements := make(map[uint64]common.Hash)
	for _, e := range newestPerNonce(removed) {
		h, err := t.sendResetTransfer(ctx, e)
		if err != nil {
			t.logger.Error(err, "transaction-reset-nonce-floor: signing or storing the replacement transfer failed", "tx", e.hash, "nonce", e.stored.Nonce)
			continue
		}
		replacements[e.stored.Nonce] = h
	}

	for _, e := range removed {
		t.logger.Warning("transaction-reset-nonce-floor: removed a pending transaction that cannot be mined on this chain: a nonce below it is used by no stored transaction",
			"tx", e.hash, "nonce", e.stored.Nonce, "description", e.stored.Description,
			"chain_nonce", chainNonce, "pending_nonce", pendingNonce, "first_free_nonce", g,
			"replacement", replacements[e.stored.Nonce])
	}
	t.logger.Info("transaction-reset-nonce-floor: looked for pending transactions above the first free nonce",
		"removed", len(removed), "marked", marked, "first_free_nonce", g,
		"chain_nonce", chainNonce, "pending_nonce", pendingNonce)
	return nil
}

// markFrom sets DroppedAtReset on every stored transaction at or above
// nonce that is not marked yet, with synced writes, and returns how many
// it marked. The records are listed in one pass and written after it.
func (t *transactionService) markFrom(nonce uint64) (int, error) {
	type record struct {
		key    string
		stored StoredTransaction
	}
	var records []record
	err := t.store.Iterate(storedTransactionPrefix, func(key, value []byte) (bool, error) {
		// a record that cannot be read is left alone, as everywhere else
		var st StoredTransaction
		if err := json.Unmarshal(value, &st); err == nil && st.Nonce >= nonce && !st.DroppedAtReset {
			records = append(records, record{key: string(key), stored: st})
		}
		return false, nil
	})
	if err != nil {
		return 0, fmt.Errorf("list stored transactions: %w", err)
	}
	for _, r := range records {
		r.stored.DroppedAtReset = true
		if err := t.store.PutSync(r.key, r.stored); err != nil {
			return 0, fmt.Errorf("mark stored transaction %s: %w", r.key, err)
		}
	}
	return len(records), nil
}

// sendResetTransfer signs a zero-value transfer to the node's own address
// at e's nonce, priced with CancellationFees against e, stores it marked
// and without a pending entry, remembers it, and sends it once to every
// endpoint. A send error is logged and not repeated: with no pending entry
// the transfer does not count for the next nonce, no receipt wait starts
// and the watchdog never sends it again.
func (t *transactionService) sendResetTransfer(ctx context.Context, e pendingEntry) (common.Hash, error) {
	suggestedFeeCap, suggestedTip, err := t.backend.SuggestedFeeAndTip(ctx, nil, 0)
	if err != nil {
		t.logger.Debug("suggested fee unavailable; pricing the reset transfer from the removed transaction alone", "error", err)
		suggestedFeeCap, suggestedTip = nil, nil
	}
	gasFeeCap, gasTipCap := CancellationFees(suggestedFeeCap, suggestedTip, e.stored)

	signedTx, err := t.signer.SignTx(types.NewTx(&types.DynamicFeeTx{
		Nonce:     e.stored.Nonce,
		ChainID:   t.chainID,
		To:        &t.sender,
		Value:     big.NewInt(0),
		Gas:       MinGasLimit,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Data:      []byte{},
	}), t.chainID)
	if err != nil {
		return common.Hash{}, err
	}
	if err := t.storeRecord(signedTx, storeMeta{
		description:    fmt.Sprintf("replacement of a transaction removed by transaction-reset-nonce-floor (%s)", e.stored.Description),
		replaces:       e.hash,
		cancelReason:   CancelReasonReset,
		droppedAtReset: true,
	}); err != nil {
		return common.Hash{}, err
	}
	// remembered before the send, so a new transaction at the nonce is
	// priced above it even if the node stops right after the send
	if err := t.rememberResetTransfer(resetTransfer{Nonce: e.stored.Nonce, GasFeeCap: gasFeeCap, GasTipCap: gasTipCap}); err != nil {
		return common.Hash{}, err
	}

	answers := t.broadcast(ctx, signedTx)
	for _, a := range answers {
		if a.Kind() != AnswerAccepted {
			t.logger.Warning("transaction-reset-nonce-floor: an endpoint did not take the replacement transfer; it is not sent again",
				"replacement", signedTx.Hash(), "nonce", e.stored.Nonce, "answers", answerSummary(answers))
			break
		}
	}
	return signedTx.Hash(), nil
}

// noteGap warns when a kept pending entry sits above the first free nonce
// counted from max(pendingNonce, floor), once when the state starts and
// then at most every nonceFloorWarnRepeat while it lasts (spec section 3).
// It never changes the chosen nonce. It is called with t.lock held.
func (t *transactionService) noteGap(pendingNonce, floor uint64, kept map[common.Hash]uint64) {
	covered := make(map[uint64]bool, len(kept))
	for _, n := range kept {
		covered[n] = true
	}
	g := firstFreeNonce(max(pendingNonce, floor), covered)
	var lowest common.Hash
	var lowestNonce uint64
	found := false
	for h, n := range kept {
		if n <= g {
			continue
		}
		if !found || n < lowestNonce || (n == lowestNonce && bytes.Compare(h[:], lowest[:]) < 0) {
			lowest, lowestNonce, found = h, n, true
		}
	}
	if !found {
		t.gapWarned = false
		return
	}
	now := t.now()
	if t.gapWarned && now.Sub(t.gapWarnedAt) < nonceFloorWarnRepeat {
		return
	}
	t.gapWarned = true
	t.gapWarnedAt = now
	var description string
	if st, err := t.StoredTransaction(lowest); err == nil {
		description = st.Description
	}
	t.logger.Warning("a pending transaction sits above a nonce no stored transaction uses, so it cannot be mined until that nonce is used: if the chain was reset or replaced under the same chain ID, start once with transaction-reset-nonce-floor",
		"first_free_nonce", g, "pending_nonce", pendingNonce, "floor", floor,
		"tx", lowest, "nonce", lowestNonce, "description", description)
}
