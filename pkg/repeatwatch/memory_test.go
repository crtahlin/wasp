// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package repeatwatch

import (
	"encoding/binary"
	"runtime"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// maxTrackerBytes is the gate of the spec for one tracker: the two trackers
// and the two per-peer maps together must stay within 16 MB (spec, Design,
// part 4), and the per-peer maps take about 0.23 MB of that.
const maxTrackerBytes = 7_800_000

func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func fillKey(cycle, i int) (k Key) {
	binary.BigEndian.PutUint32(k[0:4], uint32(cycle))
	binary.BigEndian.PutUint32(k[4:8], uint32(i))
	return k
}

// TestMemoryFillAndChurn fills a tracker to its bound, then runs ten cycles
// in which every entry expires, is swept, and the tracker is refilled with
// new keys. It reports the heap the tracker keeps after each cycle and fails
// when one tracker keeps more than its share of the 16 MB gate, or when the
// heap keeps growing from cycle to cycle.
func TestMemoryFillAndChurn(t *testing.T) {
	if testing.Short() {
		t.Skip("fills a 65,536-entry map eleven times")
	}
	now := time.Unix(1_000_000, 0)
	peer := swarm.NewAddress(make([]byte, swarm.HashSize))

	base := heapInUse()
	tr := New(Options{Now: func() time.Time { return now }})

	// With 16 shards, keys spread unevenly, so filling every shard takes
	// more than 65,536 keys; the extra ones are dropped.
	fill := func(cycle int) { fillAll(t, tr, peer, cycle) }

	fill(0)
	if n := tr.Len(); n != DefaultBound {
		t.Fatalf("filled %d entries, want %d", n, DefaultBound)
	}
	first := heapInUse() - base
	t.Logf("fill: %d entries keep %.2f MB", DefaultBound, float64(first)/1e6)
	if first > maxTrackerBytes {
		t.Fatalf("a full tracker keeps %d bytes, gate %d", first, maxTrackerBytes)
	}

	var sizes []uint64
	for cycle := 1; cycle <= 10; cycle++ {
		now = now.Add(DefaultWindow + DefaultSweepInterval)
		fill(cycle) // the first new key sweeps every expired entry
		if n := tr.Len(); n != DefaultBound {
			t.Fatalf("cycle %d: %d entries, want %d", cycle, n, DefaultBound)
		}
		size := heapInUse() - base
		sizes = append(sizes, size)
		t.Logf("cycle %d: %.2f MB", cycle, float64(size)/1e6)
		if size > maxTrackerBytes {
			t.Fatalf("cycle %d: the tracker keeps %d bytes, gate %d", cycle, size, maxTrackerBytes)
		}
	}
	// Steady state: the last cycles must not keep growing. Allow 10 % for
	// garbage collector noise.
	if last, mid := sizes[len(sizes)-1], sizes[4]; float64(last) > 1.1*float64(mid) {
		t.Fatalf("heap keeps growing under churn: cycle 5 %d bytes, cycle 10 %d bytes", mid, last)
	}
	runtime.KeepAlive(tr)
}

// TestMemoryPeerMap reports the heap a full per-peer report map keeps. The
// spec estimates about 115 KB at half load. The gate allows 0.25 MB for one
// map: two such maps and two full trackers (maxTrackerBytes each) stay
// within the 16 MB total.
func TestMemoryPeerMap(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	base := heapInUse()
	tr := New(Options{Now: func() time.Time { return now }, Bound: 1})
	for i := range DefaultPeerBound {
		b := make([]byte, swarm.HashSize)
		binary.BigEndian.PutUint32(b, uint32(i+1))
		tr.AddExtra(swarm.NewAddress(b))
	}
	size := heapInUse() - base
	t.Logf("per-peer map with %d peers keeps %.0f KB", DefaultPeerBound, float64(size)/1e3)
	if size > 250_000 {
		t.Fatalf("a full per-peer map keeps %d bytes, gate 250000", size)
	}
	runtime.KeepAlive(tr)
}
