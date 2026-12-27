// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package waitnext_test

import (
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology/kademlia/internal/waitnext"
)

// TestExpiredEntriesAreReclaimed guards against unbounded growth: every
// disconnected peer gets an entry, and a peer that never returns would
// otherwise keep it forever. Adapted from Bee #5753 to wasp's WaitNext,
// whose entries also carry a recorded connection and a short-lived count.
func TestExpiredEntriesAreReclaimed(t *testing.T) {
	t.Parallel()

	const peers = 100_000

	waitNext := waitnext.New(time.Minute, 15*time.Minute, time.Hour)
	now := time.Now()
	past := now.Add(-time.Hour)

	// Entries that still carry state must survive a sweep.
	failed := swarm.RandAddress(t)
	waitNext.Failed(failed, past, past, 3, 0)
	waiting := swarm.RandAddress(t)
	waitNext.Disconnected(waiting, now, time.Hour)
	connected := swarm.RandAddress(t)
	waitNext.Connected(connected, past)
	shortLived := swarm.RandAddress(t)
	waitNext.Connected(shortLived, past)
	waitNext.Disconnected(shortLived, past.Add(time.Second), 0)

	for range peers {
		// a disconnect with no recorded connection and no wait left
		waitNext.Disconnected(swarm.RandAddress(t), now, 0)
	}

	if got := waitNext.Len(); got > 4096 {
		t.Fatalf("got %d entries after %d expired inserts, want them reclaimed", got, peers)
	}
	if got := waitNext.Attempts(failed); got != 3 {
		t.Fatalf("got %d attempts, want 3", got)
	}
	if !waitNext.Waiting(waiting) {
		t.Fatal("peer that is still waiting was removed")
	}
	if got := waitNext.ShortLived(shortLived); got != 1 {
		t.Fatalf("got %d short-lived connections, want 1", got)
	}
	if counted, _, _ := waitNext.DisconnectedIfConnected(connected, now, 0); !counted {
		t.Fatal("recorded connection was removed")
	}
}
