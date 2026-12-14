// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ethersphere/bee/v2/pkg/storage"
)

// nonceFloorKey holds the nonce floor: the lowest nonce the node may still
// sign a new transaction with, one above the highest nonce it knows is used
// by its own transactions. It only rises, except through
// WithResetNonceFloor. See docs/experiments/nonce-floor/spec.md (#934).
const nonceFloorKey = "transaction_nonce_floor"

// nonceFloorWarnRepeat is how often the warning about an endpoint whose
// pending nonce is below the floor is repeated while the gap lasts.
const nonceFloorWarnRepeat = 10 * time.Minute

// ActiveEndpointNamer names the endpoint a backend currently serves from,
// without what a configured URL can carry as a secret. The failover
// backend implements it.
type ActiveEndpointNamer interface {
	ActivePublicName() string
}

// WithResetNonceFloor deletes the nonce floor once when the service starts
// (the start setting transaction-reset-nonce-floor). The floor is then
// seeded again from the chain nonce, as at a first start.
func WithResetNonceFloor(reset bool) Option {
	return func(t *transactionService) { t.resetNonceFloor = reset }
}

// readFloor returns the nonce floor and whether it is set. A single store
// read needs no lock: raiseFloor's write replaces the value whole.
func (t *transactionService) readFloor() (uint64, bool, error) {
	var floor uint64
	if err := t.store.Get(nonceFloorKey, &floor); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return floor, true, nil
}

// raiseFloor raises the nonce floor to next when it is below it, with a
// synced write. Callers run concurrently: the read, the maximum and the
// write are one step under floorMu, so a lower value never overwrites a
// higher one.
func (t *transactionService) raiseFloor(next uint64) error {
	t.floorMu.Lock()
	defer t.floorMu.Unlock()
	floor, ok, err := t.readFloor()
	if err != nil {
		return fmt.Errorf("read nonce floor: %w", err)
	}
	if ok && floor >= next {
		return nil
	}
	if err := t.store.PutSync(nonceFloorKey, next); err != nil {
		return fmt.Errorf("write nonce floor: %w", err)
	}
	return nil
}

// prepareFloor runs at start, before the pending transactions are looked
// at: it deletes the floor when the reset setting asks for it, and seeds an
// absent floor from the chain nonce. Seeding trusts the endpoint as the
// removal of a settled pending entry does; when the chain nonce cannot be
// read the floor stays absent, and the first raise creates it. Nothing
// else runs yet, so holding floorMu across the chain read blocks no one.
func (t *transactionService) prepareFloor(ctx context.Context) error {
	t.floorMu.Lock()
	defer t.floorMu.Unlock()
	floor, ok, err := t.readFloor()
	if err != nil {
		return fmt.Errorf("read nonce floor: %w", err)
	}
	if t.resetNonceFloor && ok {
		if err := t.store.Delete(nonceFloorKey); err != nil {
			return fmt.Errorf("delete nonce floor: %w", err)
		}
		t.logger.Info("deleted the transaction nonce floor (transaction-reset-nonce-floor); remove the setting before the next start", "deleted_floor", floor)
		ok = false
	} else if t.resetNonceFloor {
		t.logger.Info("transaction-reset-nonce-floor is set, but there is no transaction nonce floor to delete; remove the setting before the next start")
	}
	if ok {
		return nil
	}
	chainNonce, err := t.backend.NonceAt(ctx, t.sender, nil)
	if err != nil {
		t.logger.Debug("chain nonce unavailable; the nonce floor is not seeded", "error", err)
		return nil
	}
	if err := t.store.PutSync(nonceFloorKey, chainNonce); err != nil {
		return fmt.Errorf("seed nonce floor: %w", err)
	}
	t.logger.Debug("seeded the transaction nonce floor from the chain nonce", "floor", chainNonce)
	return nil
}

// activeEndpointName names the endpoint the nonce was read from.
func (t *transactionService) activeEndpointName() string {
	if n, ok := t.backend.(ActiveEndpointNamer); ok {
		return n.ActivePublicName()
	}
	return "#1"
}

// noteBelowFloor reports an endpoint pending nonce below the floor: a
// warning when the gap starts and at most every nonceFloorWarnRepeat while
// it lasts, and the counter for every nonce chosen in that state. It is
// called with t.lock held.
func (t *transactionService) noteBelowFloor(pendingNonce, floor uint64, below bool) {
	if !below {
		t.floorGap = false
		return
	}
	t.metrics.NonceBelowFloor.Inc()
	now := t.now()
	if t.floorGap && now.Sub(t.floorWarnedAt) < nonceFloorWarnRepeat {
		return
	}
	t.floorGap = true
	t.floorWarnedAt = now
	t.logger.Warning("the active endpoint's pending nonce is below a nonce this node knows is used: the endpoint is behind the node's latest transaction, or, if this lasts, the chain was reset; see transaction-reset-nonce-floor",
		"endpoint", t.activeEndpointName(), "pending_nonce", pendingNonce, "floor", floor)
}
