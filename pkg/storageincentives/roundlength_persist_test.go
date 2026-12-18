// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
)

// TestAutoCommitsOnlyWithALearnedLength: with auto, a commit before the
// length is learned is refused and stores no key; once the length is
// learned, the commit persists it before its key (spec section 5.3).
func TestAutoCommitsOnlyWithALearnedLength(t *testing.T) {
	t.Parallel()

	store := mock.NewStateStore()
	f := newRevealFixture(t, store, newFakeChain(17), newFakeTxs())
	auto := testChain
	auto.RoundLength = 0
	f.revealer.SetChain(auto)

	err := f.revealer.beginCommit(1, []byte("key"), nil)
	if !errors.Is(err, errRoundLengthUnknown) {
		t.Fatalf("commit before the length is known: %v", err)
	}
	if _, ok := f.state().CommitKey(1); ok {
		t.Fatal("a commit key stored with no round length")
	}
	if _, ok, _ := LoadChainState(store); ok {
		t.Fatal("chain state persisted with no round length")
	}

	f.revealer.SetChainRoundLength(76)
	if err := f.revealer.beginCommit(1, []byte("key"), nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := LoadChainState(store)
	if err != nil || !ok || got.RoundLength != 76 || got.ChainID != testChain.ChainID {
		t.Fatalf("persisted %+v %v %v, want the learned 76", got, ok, err)
	}
}

// TestConfirmationBlockPersisted: a confirming check's block is written
// into the persisted chain state, with a later block only, and never
// before a commit has persisted the state (spec section 5.3).
func TestConfirmationBlockPersisted(t *testing.T) {
	t.Parallel()

	store := mock.NewStateStore()
	f := newRevealFixture(t, store, newFakeChain(17), newFakeTxs())
	f.revealer.SetChain(testChain)

	f.revealer.ConfirmChain(300)
	if _, ok, _ := LoadChainState(store); ok {
		t.Fatal("chain state persisted by a confirmation before any commit")
	}

	if err := f.revealer.beginCommit(1, []byte("key"), nil); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := LoadChainState(store); got.ConfirmedAtBlock != 300 {
		t.Fatalf("confirmed at %d after the commit, want 300", got.ConfirmedAtBlock)
	}
	f.revealer.ConfirmChain(500)
	if got, _, _ := LoadChainState(store); got.ConfirmedAtBlock != 500 {
		t.Fatalf("confirmed at %d, want 500", got.ConfirmedAtBlock)
	}
	f.revealer.ConfirmChain(400)
	if got, _, _ := LoadChainState(store); got.ConfirmedAtBlock != 500 {
		t.Fatalf("an earlier block replaced the confirmation: %d", got.ConfirmedAtBlock)
	}

	// another length than the stored one: not written
	f.restart(t)
	other := testChain
	other.RoundLength = 76
	f.revealer.SetChain(other)
	f.revealer.ConfirmChain(600)
	if got, _, _ := LoadChainState(store); got.ConfirmedAtBlock != 500 || got.RoundLength != 152 {
		t.Fatalf("a confirmation of another length was persisted: %+v", got)
	}
}

// TestAutoRestartRevealsWithThePersistedLength: a node on auto that
// committed with a learned 76 restarts in the reveal phase. The early
// reveal is sent with the persisted 76 before any new pin, while the
// tracker knows no length yet. With a commit key and no persisted length,
// 152 is used.
func TestAutoRestartRevealsWithThePersistedLength(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		startup uint64
		block   uint64 // in the reveal phase of round 10 under startup
	}{
		{76, 10*76 + 19 + 2},
		{152, 10*152 + 38 + 2},
	} {
		t.Run(fmt.Sprint(tc.startup), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newRevealFixture(t, mock.NewStateStore(), newFakeChain(tc.block), newFakeTxs())
				if err := f.state().SetCommitKey(10, []byte("key")); err != nil {
					t.Fatal(err)
				}
				f.setSample(10)
				f.state().SetCurrentBlock(tc.block)
				f.restart(t)
				f.revealer.UseRoundTracker(NewRoundTracker(RoundTrackerOptions{Auto: true}))
				f.revealer.SetStartupRoundLength(tc.startup)

				if r, last, ok := f.revealer.OwedAtStart(); !ok || r != 10 || last != 10*tc.startup+tc.startup/2-1 {
					t.Fatalf("owed at start: round %d last %d ok %v", r, last, ok)
				}
				f.revealer.StartEarlyReveal()
				time.Sleep(3 * testBlockTime)
				synctest.Wait()
				if !f.state().HasRevealed(10) {
					t.Fatal("the early reveal was not sent with the persisted length")
				}
				_ = f.revealer.Close()
			})
		})
	}
}
