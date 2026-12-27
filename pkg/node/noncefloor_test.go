// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// nonceFloorKey is the transaction service's state store key of the nonce
// floor (#934).
const nonceFloorKey = "transaction_nonce_floor"

// --resync leaves the transaction nonce floor in place: the node cannot
// tell a wrong endpoint, when the floor protects it, from a renumbering.
func TestResyncLeavesNonceFloor(t *testing.T) {
	t.Parallel()

	store := mock.NewStateStore()
	if err := store.Put(nonceFloorKey, uint64(42)); err != nil {
		t.Fatal(err)
	}
	clearHighestHeadOnResync(log.Noop, store, true)
	var v uint64
	if err := store.Get(nonceFloorKey, &v); err != nil || v != 42 {
		t.Fatalf("nonce floor %d (%v) after --resync, want 42", v, err)
	}
}

// The start-up refusal for a renumbering names the setting that resets
// the nonce floor.
func TestPostageAheadOfHeadErrorNamesNonceFloorReset(t *testing.T) {
	t.Parallel()

	msg := postageAheadOfHeadError(100, 3, 5000).Error()
	if !strings.Contains(msg, "transaction-reset-nonce-floor") {
		t.Fatalf("refusal %q does not name transaction-reset-nonce-floor", msg)
	}
}

// NewBee passes the reset setting to the transaction service through
// InitChain.
func TestNewBeeWiresNonceFloorReset(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	s := strings.Join(strings.Fields(src.String()), " ")
	i := strings.Index(s, "InitChain(")
	if i < 0 {
		t.Fatal("NewBee does not call InitChain")
	}
	call := s[i:]
	if end := strings.Index(call, "if err != nil"); end >= 0 {
		call = call[:end]
	}
	if !strings.Contains(call, "transaction.WithResetNonceFloor(o.TransactionResetNonceFloor)") {
		t.Fatalf("the InitChain call does not pass the reset setting: %s", call)
	}
}

// InitChain hands its transaction options to the transaction service: with
// the reset option the floor is deleted at start.
func TestInitChainPassesTransactionOptions(t *testing.T) {
	t.Parallel()

	for _, reset := range []bool{false, true} {
		store := mock.NewStateStore()
		if err := store.Put(nonceFloorKey, uint64(50)); err != nil {
			t.Fatal(err)
		}
		key, err := crypto.GenerateSecp256k1Key()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		backend, _, _, monitor, txs, _, err := InitChain(ctx, log.Noop, store, AcceptedChains{Profile: 100},
			crypto.NewDefaultSigner(key), 5*time.Second, true, 0, 0,
			BlockchainRPCConfig{Endpoints: []string{fakeRPC(t, 100)}, DialTimeout: time.Second, TLSTimeout: time.Second, IdleTimeout: time.Second, Keepalive: time.Second}, 10, 0,
			transaction.WithResetNonceFloor(reset))
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		_ = txs.Close()
		_ = monitor.Close()
		backend.Close()

		// the fake endpoint does not serve the chain nonce, so a deleted
		// floor is not seeded again
		var v uint64
		err = store.Get(nonceFloorKey, &v)
		switch {
		case reset && !errors.Is(err, storage.ErrNotFound):
			t.Fatalf("reset: floor %d (%v), want it deleted", v, err)
		case !reset && (err != nil || v != 50):
			t.Fatalf("no reset: floor %d (%v), want 50", v, err)
		}
	}
}
