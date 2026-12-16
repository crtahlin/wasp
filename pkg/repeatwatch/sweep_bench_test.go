// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package repeatwatch

import (
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// fillAll inserts new keys until every shard of tr is full and returns the
// number of keys tried.
func fillAll(tb testing.TB, tr *Tracker, peer swarm.Address, cycle int) int {
	tb.Helper()
	bound := tr.shardBound * len(tr.entries)
	i := 0
	for tr.Len() < bound {
		for range bound {
			tr.Observe(peer, fillKey(cycle, i))
			i++
		}
		if i > 64*bound {
			tb.Fatalf("tracker still holds %d entries after %d keys, want %d", tr.Len(), i, bound)
		}
	}
	return i
}

// BenchmarkSweep times one sweep pass of one full shard (4,096 entries),
// the pass that holds that shard's lock. The spec gates a pass at 5 ms
// (Design, part 4).
//
//   - all_expired: every entry is deleted and observed;
//   - none_expired: every entry is read and kept.
func BenchmarkSweep(b *testing.B) {
	peer := swarm.NewAddress(make([]byte, swarm.HashSize))
	start := time.Unix(1_000_000, 0)
	newFull := func() *Tracker {
		tr := New(Options{Now: func() time.Time { return start }})
		fillAll(b, tr, peer, 0)
		return tr
	}

	b.Run("all_expired", func(b *testing.B) {
		later := start.Add(DefaultWindow).UnixNano()
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			tr := newFull()
			s := &tr.entries[0]
			b.StartTimer()
			s.mu.Lock()
			tr.sweep(s, later)
			s.mu.Unlock()
		}
	})
	b.Run("none_expired", func(b *testing.B) {
		tr := newFull()
		s := &tr.entries[0]
		now := start.UnixNano()
		b.ReportAllocs()
		for b.Loop() {
			s.mu.Lock()
			tr.sweep(s, now)
			s.mu.Unlock()
		}
	})
}

// BenchmarkObserve times one tracker update for a key that is already
// tracked (a repeat) and for a new key, with and without contention.
func BenchmarkObserve(b *testing.B) {
	peer := swarm.NewAddress(make([]byte, swarm.HashSize))
	now := time.Unix(1_000_000, 0)
	b.Run("repeat", func(b *testing.B) {
		tr := New(Options{Now: func() time.Time { return now }})
		k := fillKey(0, 1)
		b.ReportAllocs()
		for b.Loop() {
			tr.Observe(peer, k)
		}
	})
	b.Run("repeat_parallel", func(b *testing.B) {
		tr := New(Options{Now: func() time.Time { return now }})
		k := fillKey(0, 1)
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				tr.Observe(peer, k)
			}
		})
	})
}
