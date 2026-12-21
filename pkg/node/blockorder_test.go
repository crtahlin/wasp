// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// storeContents is every key of the store with its stored value.
func storeContents(t *testing.T, store storage.StateStorer) map[string]string {
	t.Helper()
	m := make(map[string]string)
	if err := store.Iterate("", func(k, v []byte) (bool, error) {
		m[string(k)] = string(v)
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	return m
}

// --resync clears the storage lottery's highest head seen and leaves every
// round's commit key, commit transactions and reveal transactions, the
// persisted chain state and every other key as they were (spec
// docs/experiments/chain-profile/spec.md, section 7; #912). Without
// --resync nothing changes.
func TestResyncClearsOnlyTheHighestHead(t *testing.T) {
	t.Parallel()

	store := mock.NewStateStore()
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, nil, transactionmock.New())
	if err != nil {
		t.Fatal(err)
	}
	for _, round := range []uint64{40, 41} {
		if err := state.SetCommitKey(round, []byte{byte(round)}); err != nil {
			t.Fatal(err)
		}
		if err := state.SetCommitTx(round, common.Hash{byte(round), 1}); err != nil {
			t.Fatal(err)
		}
		if err := state.AddRevealTx(round, common.Hash{byte(round), 2}, round*152+40); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Put("redistribution_chain", storageincentives.ChainState{RoundLength: 152, ChainID: 100, RedistributionAddress: common.Address{1}}); err != nil {
		t.Fatal(err)
	}
	newOrder := func() *storageincentives.BlockOrder {
		return storageincentives.NewBlockOrder(storageincentives.BlockOrderOptions{Store: store, BlockTime: func() time.Duration { return time.Second }})
	}
	bo := newOrder()
	bo.Observe(10_000)
	bo.Observe(10_005)
	if _, ok := newOrder().Highest(); !ok {
		t.Fatal("no record stored")
	}
	before := storeContents(t, store)

	clearHighestHeadOnResync(log.Noop, store, false)
	if got := storeContents(t, store); len(got) != len(before) {
		t.Fatalf("without --resync %d keys, before %d", len(got), len(before))
	}

	clearHighestHeadOnResync(log.Noop, store, true)
	if _, ok := newOrder().Highest(); ok {
		t.Fatal("--resync kept the highest head seen")
	}
	after := storeContents(t, store)
	removed := 0
	for k, v := range before {
		w, ok := after[k]
		switch {
		case !ok:
			removed++
		case w != v:
			t.Errorf("--resync changed %s", k)
		}
	}
	if removed != 1 || len(after) != len(before)-1 {
		t.Fatalf("--resync removed %d keys, want only the highest head", removed)
	}
	for _, round := range []uint64{40, 41} {
		if _, ok := state.CommitKey(round); !ok {
			t.Fatalf("round %d lost its commit key", round)
		}
	}
	reloaded, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, nil, transactionmock.New())
	if err != nil {
		t.Fatal(err)
	}
	for _, round := range []uint64{40, 41} {
		if _, ok := reloaded.CommitKey(round); !ok || len(reloaded.CommitTxs(round)) != 1 {
			t.Fatalf("round %d: stored round data changed", round)
		}
		if txs, _ := reloaded.RevealTxs(round); len(txs) != 1 {
			t.Fatalf("round %d: reveal transactions changed", round)
		}
	}
}

// The start-up refusal names a renumbering of the chain next to a wrong
// endpoint, and the recovery with --resync.
func TestPostageAheadOfHeadErrorNamesRenumbering(t *testing.T) {
	t.Parallel()

	msg := postageAheadOfHeadError(100, 3, 5000).Error()
	for _, want := range []string{"block 100", "block 5000", "serving a different chain", "renumbered", "--resync", "keeps its round data"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not contain %q", msg, want)
		}
	}
}

// NewBee clears the record on --resync before the block order check loads
// it, the check is in use before the early reveal starts, and the round
// tracker's heads reach it.
func TestNewBeeWiresBlockOrder(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	s := strings.Join(strings.Fields(src.String()), " ")
	order := []string{
		"clearHighestHeadOnResync(logger, stateStore, o.Resync)",
		// kept in a variable for GET /chain (#916)
		"blockOrder = storageincentives.NewBlockOrder(",
		"revealer.UseBlockOrder(blockOrder)",
		"b.startRevealer(revealer, o.StopWaitForReveal)",
	}
	last := -1
	for _, want := range order {
		i := strings.Index(s, want)
		if i < 0 {
			t.Fatalf("NewBee does not contain %q", want)
		}
		if i < last {
			t.Fatalf("%q comes too early in NewBee", want)
		}
		last = i
	}
}
