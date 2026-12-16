// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package repeatwatch

import (
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// keysInShard returns n keys that hash to shard i of tr.
func keysInShard(t *testing.T, tr *Tracker, i, n int) []Key {
	t.Helper()
	var out []Key
	for j := 0; len(out) < n; j++ {
		if j > 100_000 {
			t.Fatalf("found only %d of %d keys for shard %d: keys do not spread over the shards", len(out), n, i)
		}
		k := fillKey(i, j)
		if tr.entryShard(&k) == &tr.entries[i] {
			out = append(out, k)
		}
	}
	return out
}

// TestShardFillsAndDropsIndependently checks that each shard has its own
// bound and sweep: a full shard drops new keys while other shards still take
// them, and a sweep frees only its own shard.
func TestShardFillsAndDropsIndependently(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	dropped, observed := 0, 0
	tr := New(Options{
		Bound:          64,
		Shards:         4,
		Now:            func() time.Time { return now },
		Dropped:        func() { dropped++ },
		ObserveRepeats: func(uint32) { observed++ },
	})
	if tr.ShardBound() != 16 {
		t.Fatalf("shard bound %d, want 16", tr.ShardBound())
	}
	peer := swarm.NewAddress(make([]byte, swarm.HashSize))

	full := keysInShard(t, tr, 0, 17)
	for _, k := range full[:16] {
		tr.Observe(peer, k)
	}
	tr.Observe(peer, full[16])
	if dropped != 1 {
		t.Fatalf("dropped %d keys in the full shard, want 1", dropped)
	}
	other := keysInShard(t, tr, 1, 1)[0]
	tr.Observe(peer, other)
	if dropped != 1 || tr.Len() != 17 {
		t.Fatalf("a key of another shard: dropped %d, %d entries; want 1 and 17", dropped, tr.Len())
	}
	// The entries of the full shard are still tracked: no eviction.
	if rep, _ := tr.Observe(peer, full[0]); !rep {
		t.Fatal("an entry of the full shard was evicted")
	}

	// Everything expires. A new key in shard 0 sweeps shard 0 only.
	now = now.Add(DefaultWindow)
	tr.Observe(peer, keysInShard(t, tr, 0, 18)[17])
	if observed != 16 {
		t.Fatalf("observed %d entries, want the 16 of shard 0", observed)
	}
	if got := len(tr.entries[1].entries); got != 1 {
		t.Fatalf("shard 1 holds %d entries after a sweep of shard 0, want 1", got)
	}
	if got := len(tr.entries[0].entries); got != 1 {
		t.Fatalf("shard 0 holds %d entries after its sweep, want 1", got)
	}
}
