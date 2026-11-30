// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/postage"
	batchstore "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	chunk "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// floorWakeup is the reserve worker check interval in the #822 tests.
const floorWakeup = 50 * time.Millisecond

// followSyncer is a syncer with a sync rate of 0 whose acted-on radius is
// always the store's current radius, an hour ago, so the #696 settle window
// never defers. rate and fresh, when set, override the rate and make the
// acted-on time now. On a tree without #696 ActedOnRadius is never called.
type followSyncer struct {
	st    atomic.Pointer[storer.DB]
	rate  func() float64
	fresh func() bool
}

func (s *followSyncer) SyncRate() float64 {
	if s.rate != nil {
		return s.rate()
	}
	return 0
}

func (s *followSyncer) Start(context.Context) {}

func (s *followSyncer) ActedOnRadius() (uint8, time.Time, bool) {
	st := s.st.Load()
	if st == nil {
		return 0, time.Time{}, false
	}
	since := time.Now().Add(-time.Hour)
	if s.fresh != nil && s.fresh() {
		since = time.Now()
	}
	return st.StorageRadius(), since, true
}

// floorBase is the overlay address of every store the #822 tests open, so
// that the chunks they put are mined once per bin and shared (floorChunks).
var floorBase = swarm.MustParseHexAddress("8c3b5e9a1f0d42c7b6e8a3d5f9120c4b7e6a8d3f5b2c9e1a0d4f7b3c6e8a2d51")

// chunkPool holds chunks mined at each proximity order to floorBase. Mining
// a chunk for bin b takes about 2^(b+1) hashes, so the tests share one pool
// instead of mining their own for every store.
type chunkPool struct {
	mu   sync.Mutex
	bins map[uint8][]swarm.Chunk
}

var floorChunks = &chunkPool{bins: make(map[uint8][]swarm.Chunk)}

// take returns chunks from..from+n-1 of the bin, mining any not yet mined.
func (p *chunkPool) take(tb testing.TB, bin uint8, from, n int) []swarm.Chunk {
	tb.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.bins[bin]) < from+n {
		p.bins[bin] = append(p.bins[bin], chunk.GenerateTestRandomChunkAt(tb, floorBase, int(bin)))
	}
	return p.bins[bin][from : from+n]
}

// reserveFill puts chunks into the reserve at a chosen proximity order to the
// store's address, floorBase, all under one batch. Each store gets distinct
// chunks from the shared pool, each with its own stamp.
type reserveFill struct {
	tb    testing.TB
	st    *storer.DB
	batch *postage.Batch
	next  map[uint8]int // the pool index of the next chunk per bin
}

func newReserveFill(tb testing.TB, st *storer.DB, batch *postage.Batch) reserveFill {
	tb.Helper()
	return reserveFill{tb: tb, st: st, batch: batch, next: make(map[uint8]int)}
}

func (f reserveFill) put(bin uint8, n int) {
	f.tb.Helper()
	putter := f.st.ReservePutter()
	for _, pooled := range floorChunks.take(f.tb, bin, f.next[bin], n) {
		ch := swarm.NewChunk(pooled.Address(), pooled.Data()).WithStamp(postagetesting.MustNewBatchStamp(f.batch.ID))
		if err := putter.Put(context.Background(), ch); err != nil {
			f.tb.Fatal(err)
		}
	}
	f.next[bin] += n
}

// newFloorStorer opens an in-memory store of the given capacity and capacity
// doubling, with eviction of at least one chunk at a time.
func newFloorStorer(tb testing.TB, capacity, doubling int, configure func(*storer.Options)) (*storer.DB, reserveFill) {
	tb.Helper()
	bs := batchstore.New()
	batch := postagetesting.MustNewBatch()
	if err := bs.Save(batch); err != nil {
		tb.Fatal(err)
	}
	opts := dbTestOps(floorBase, capacity, bs, nil, floorWakeup)
	opts.ReserveMinEvictCount = 1
	opts.ReserveCapacityDoubling = doubling
	if configure != nil {
		configure(opts)
	}
	st, err := memStorer(tb, opts)()
	if err != nil {
		tb.Fatal(err)
	}
	return st, newReserveFill(tb, st, batch)
}

func startFloorWorker(tb testing.TB, st *storer.DB, s storer.Syncer, radius uint8) {
	tb.Helper()
	readyC := make(chan struct{})
	st.StartReserveWorker(context.Background(), s, networkRadiusFunc(radius), readyC)
	select {
	case <-readyC:
	case <-time.After(30 * time.Second):
		tb.Fatal("start reserve worker timeout")
	}
}

// TestRadiusDoesNotFlapIntoAFullLowerRadius reproduces the flap in #822.
// The reserve is full at radius 3: under half the capacity at or above bin
// 3, the rest in bin 2, left from an earlier stay at radius 2. The decrease
// condition holds, so the worker lowers the radius to 2; the puller then
// fetches a few missing bin 2 chunks, the reserve goes over capacity, and
// the unreserve loop, finding nothing below bin 2, raises the radius back
// to 3. Without the fit check this repeats at every check.
func TestRadiusDoesNotFlapIntoAFullLowerRadius(t *testing.T) {
	t.Parallel()

	const (
		capacity = 1024
		start    = 3
	)
	st, fill := newFloorStorer(t, capacity, 0, nil)
	fill.put(3, 200)
	fill.put(4, 200)
	fill.put(2, capacity-400)

	syncer := &followSyncer{}
	syncer.st.Store(st)
	startFloorWorker(t, st, syncer, start)

	// The test plays the puller: whenever the radius drops, it fetches 20
	// more chunks of the bin that came into the radius. It watches until the
	// worker has counted wantDeferrals lower_radius_full deferrals, each a
	// check at which the decrease condition held, or until the deadline.
	const wantDeferrals = 6
	timeline := []uint8{start}
	decreases := 0
	last := uint8(start)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline) && st.RadiusDecreaseDeferred("lower_radius_full") < wantDeferrals; {
		if r := st.StorageRadius(); r != last {
			timeline = append(timeline, r)
			if r < last {
				decreases++
				fill.put(r, 20)
			}
			last = r
		}
		time.Sleep(time.Millisecond)
	}
	if decreases > 0 {
		t.Fatalf("radius timeline %v: %d decreases into a lower radius that is already full, want none", timeline, decreases)
	}
	if n := st.RadiusDecreaseDeferred("lower_radius_full"); n < wantDeferrals {
		t.Fatalf("lower_radius_full counted %v times before the deadline, want at least %d", n, wantDeferrals)
	}
}
