// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package repeatwatch

import (
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// BenchmarkSweep times one full sweep of a tracker at its bound, the pass
// that holds the tracker mutex. The spec gates it at 5 ms (Design, part 4).
//
//   - all_expired: every entry is deleted and observed;
//   - none_expired: every entry is read and kept.
func BenchmarkSweep(b *testing.B) {
	peer := swarm.NewAddress(make([]byte, swarm.HashSize))
	observed := 0
	newFull := func(now time.Time) *Tracker {
		tr := New(Options{
			Now:            func() time.Time { return now },
			ObserveRepeats: func(uint32) { observed++ },
		})
		for i := range DefaultBound {
			tr.Observe(peer, fillKey(0, i))
		}
		return tr
	}
	start := time.Unix(1_000_000, 0)

	b.Run("all_expired", func(b *testing.B) {
		later := start.Add(DefaultWindow).UnixNano()
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			tr := newFull(start)
			b.StartTimer()
			tr.mu.Lock()
			tr.sweep(later)
			tr.mu.Unlock()
		}
	})
	b.Run("none_expired", func(b *testing.B) {
		tr := newFull(start)
		now := start.UnixNano()
		b.ReportAllocs()
		for b.Loop() {
			tr.mu.Lock()
			tr.sweep(now)
			tr.mu.Unlock()
		}
	})
	_ = observed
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
