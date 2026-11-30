// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"context"
	"testing"
	"time"

	batchstore "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/spinlock"
	"github.com/ethersphere/bee/v2/pkg/storer"
)

// Tests 13 to 17: the floor is capped by the last robust network depth,
// M_last (#877). All use d = 1, the start radius r = floorStart = 3 and a
// fill under half capacity with few chunks in bin r - 1.

// mNotRobust is a reading with N robust (5 of 5 neighbours at n) and M not
// robust (2 peers answered, at m), taken now.
func mNotRobust(n, m uint8) storer.DepthReading {
	r := robust(n, m)
	r.Peers, r.PeersAgreeing = 2, 2
	return r
}

// nNotRobust is a reading with N not robust (2 neighbours answered, at n)
// and M robust (20 of 20 peers at m), taken now.
func nNotRobust(n, m uint8) storer.DepthReading {
	r := robust(n, m)
	r.Neighbours, r.NeighboursAgreeing = 2, 2
	return r
}

// wantAfter checks a per-check record from depthStub.afterChecks against
// want, where want[k] is the value after check k, from check from on.
func wantAfter(t *testing.T, name string, got, want []float64, from int) {
	t.Helper()
	for k := from; k < len(want); k++ {
		if k >= len(got) {
			t.Fatalf("%s: no record after check %d", name, k)
		}
		if got[k] != want[k] {
			t.Fatalf("%s after check %d is %v, want %v; after each check: %v, want %v", name, k, got[k], want[k], got[:len(want)], want)
		}
	}
}

// Test 13: while M is not robust the floor uses M_last.
func TestFloorUsesLastRobustNetworkDepth(t *testing.T) {
	t.Parallel()

	// Checks 1 to 3: N = M = 4, the floor settles at 3. From check 4 M is
	// 2 from 2 peers: the floor stays 3, M_last stays 4, and every such
	// check counts as stale.
	t.Run("lower M not robust", func(t *testing.T) {
		t.Parallel()
		fn := func(call int) (storer.DepthReading, bool) {
			if call <= 3 {
				return robust(4, 4), true
			}
			return mNotRobust(4, 2), true
		}
		st, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: fn})
		stub.waitCalls(t, 6)
		deferred := st.RadiusDecreaseDeferred(storer.DeferBelowNeighbourhoodDepth)
		stub.waitCalls(t, 11)
		allAt(t, stub.timeline(), floorStart)
		if n := st.RadiusDecreaseDeferred(storer.DeferBelowNeighbourhoodDepth); n <= deferred || deferred == 0 {
			t.Fatalf("below_neighbourhood_depth %v, then %v: want it counted and still counting", deferred, n)
		}
		floors, networks, stales := stub.afterChecks()
		wantAfter(t, "radius_floor", floors, []float64{0, 0, 3, 3, 3, 3, 3, 3, 3, 3, 3}, 2)
		wantAfter(t, "radius_floor_network_depth", networks, []float64{0, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4}, 0)
		wantAfter(t, "radius_floor_network_depth_stale_total", stales, []float64{0, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7}, 0)
	})

	// Checks 1 to 3: N = 4, M = 3, the floor settles at 2. From check 4 M
	// is 4 from 2 peers: a higher M that is not robust does not raise the
	// floor.
	t.Run("higher M not robust", func(t *testing.T) {
		t.Parallel()
		fn := func(call int) (storer.DepthReading, bool) {
			if call <= 3 {
				return robust(4, 3), true
			}
			return mNotRobust(4, 4), true
		}
		_, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: fn})
		stub.waitCalls(t, 11)
		floors, networks, _ := stub.afterChecks()
		wantAfter(t, "radius_floor", floors, []float64{0, 0, 2, 2, 2, 2, 2, 2, 2, 2, 2}, 2)
		wantAfter(t, "radius_floor_network_depth", networks, []float64{0, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3}, 0)
	})

	// The stale counter counts only checks where N is robust: with M_last
	// set, checks where neither N nor M is robust give no floor and leave
	// it unchanged.
	t.Run("N not robust is not stale", func(t *testing.T) {
		t.Parallel()
		fn := func(call int) (storer.DepthReading, bool) {
			if call <= 3 {
				return robust(4, 4), true
			}
			r := mNotRobust(4, 2)
			r.Neighbours, r.NeighboursAgreeing = 2, 2
			return r, true
		}
		_, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: fn})
		stub.waitCalls(t, 9)
		_, networks, stales := stub.afterChecks()
		wantAfter(t, "radius_floor_network_depth", networks, []float64{0, 4, 4, 4, 4, 4, 4, 4, 4}, 0)
		wantAfter(t, "radius_floor_network_depth_stale_total", stales, make([]float64, 9), 0)
	})

	// A stale or missing reading gives no floor but leaves M_last as it
	// was. Checks 1 to 3: N = M = 4, the floor settles at 3. Check 4: a
	// reading 16 minutes old with a robust M of 2; check 5: no reading.
	// Together they clear the settled floor. From check 6, N = 4 is robust
	// and M is not: the floor is min(4, M_last = 4) - 1 = 3 again, settled
	// at check 7.
	t.Run("stale and missing readings keep M_last", func(t *testing.T) {
		t.Parallel()
		fn := func(call int) (storer.DepthReading, bool) {
			switch {
			case call <= 3:
				return robust(4, 4), true
			case call == 4:
				r := robust(4, 2)
				r.At = time.Now().Add(-16 * time.Minute)
				return r, true
			case call == 5:
				return storer.DepthReading{}, false
			default:
				return mNotRobust(4, 2), true
			}
		}
		_, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: fn})
		stub.waitCalls(t, 11)
		floors, networks, _ := stub.afterChecks()
		wantAfter(t, "radius_floor_network_depth", networks, []float64{0, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4}, 0)
		wantAfter(t, "radius_floor", floors, []float64{0, 0, 3, 3, 3, 0, 0, 3, 3, 3, 3}, 0)
	})
}

// Test 14: M_last follows each robust M, also at a check where N is not
// robust, and is kept through checks without one.
func TestLastNetworkDepthUpdatesOnEachRobustReading(t *testing.T) {
	t.Parallel()

	fn := func(call int) (storer.DepthReading, bool) {
		switch {
		case call <= 3: // phase 1: N = 5, M = 4, floor 3
			return robust(5, 4), true
		case call == 4: // phase 2: M not robust
			return mNotRobust(5, 1), true
		case call == 5: // phase 2: N not robust, robust M = 3
			return nNotRobust(5, 3), true
		case call <= 8: // phase 3: floor min(5, 3) - 1 = 2
			return mNotRobust(5, 1), true
		case call == 9: // phase 4: robust M = 4, floor 3
			return robust(5, 4), true
		default: // phase 4: M not robust, floor min(5, 4) - 1 = 3
			return mNotRobust(5, 1), true
		}
	}
	_, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: fn})
	stub.waitCalls(t, 11)
	floors, networks, _ := stub.afterChecks()
	wantAfter(t, "radius_floor", floors, []float64{0, 0, 3, 3, 3, 3, 3, 2, 2, 2, 3}, 0)
	wantAfter(t, "radius_floor_network_depth", networks, []float64{0, 4, 4, 4, 4, 3, 3, 3, 3, 4, 4}, 0)
}

// Test 15: before the first robust M since the start there is no floor.
func TestNoFloorBeforeARobustNetworkDepth(t *testing.T) {
	t.Parallel()

	noFloor := func(t *testing.T, st *storer.DB, stub *depthStub) {
		t.Helper()
		if err := spinlock.Wait(10*time.Second, func() bool { return st.StorageRadius() < floorStart }); err != nil {
			t.Fatalf("radius timeline %v: no decrease, want one with no floor", stub.timeline())
		}
		stub.waitCalls(t, 8)
		if n := st.RadiusDecreaseDeferred(storer.DeferBelowNeighbourhoodDepth); n != 0 {
			t.Fatalf("below_neighbourhood_depth counted %v times with no floor", n)
		}
		floors, networks, _ := stub.afterChecks()
		wantAfter(t, "radius_floor", floors, make([]float64, 8), 0)
		wantAfter(t, "radius_floor_network_depth", networks, make([]float64, 8), 0)
	}

	t.Run("decrease", func(t *testing.T) {
		t.Parallel()
		st, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: constant(mNotRobust(4, 2), true)})
		noFloor(t, st, stub)
	})

	// The node starts at r - 1, held there by the minimum radius. No lift
	// while M is not robust; once M is robust at 4 (from check 6) the floor
	// settles at 3 at check 7 and the lift raises the radius to it.
	t.Run("lift waits for a robust M", func(t *testing.T) {
		t.Parallel()
		fn := func(call int) (storer.DepthReading, bool) {
			if call <= 5 {
				return mNotRobust(4, 2), true
			}
			return robust(4, 4), true
		}
		st, stub, _ := startFloorCase(t, floorCase{
			doubling: 1, start: floorStart - 1, fill: underHalf(), fn: fn,
			opts: func(o *storer.Options) { o.MinimumStorageRadius = floorStart - 1 },
		})
		stub.waitCalls(t, 10)
		tl := stub.timeline()
		allAt(t, tl[:7], floorStart-1)
		allAt(t, tl[7:], floorStart)
		if st.RadiusLiftTotal() != 1 {
			t.Fatalf("radius_lift_total %v, want 1", st.RadiusLiftTotal())
		}
		floors, _, _ := stub.afterChecks()
		wantAfter(t, "radius_floor", floors, []float64{0, 0, 0, 0, 0, 0, 0, 3, 3}, 0)
	})

	// A robust M in readings older than 15 minutes does not set M_last.
	t.Run("old robust M", func(t *testing.T) {
		t.Parallel()
		fn := func(call int) (storer.DepthReading, bool) {
			if call <= 3 {
				r := robust(4, 4)
				r.At = time.Now().Add(-16 * time.Minute)
				return r, true
			}
			return mNotRobust(4, 2), true
		}
		st, stub, _ := startFloorCase(t, floorCase{doubling: 1, fill: underHalf(), fn: fn})
		noFloor(t, st, stub)
	})
}

// Test 16: M_last is kept in memory only, so a restart clears it.
func TestLastNetworkDepthNotPersisted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	bs := batchstore.New()
	batch := postagetesting.MustNewBatch()
	if err := bs.Save(batch); err != nil {
		t.Fatal(err)
	}
	opts := dbTestOps(floorBase, floorCapacity, bs, nil, floorWakeup)
	opts.ReserveMinEvictCount = 1
	opts.ReserveCapacityDoubling = 1

	start := func(fn func(int) (storer.DepthReading, bool), fill map[uint8]int) (*storer.DB, *depthStub) {
		t.Helper()
		st, err := storer.New(context.Background(), dir, opts)
		if err != nil {
			t.Fatal(err)
		}
		f := newReserveFill(t, st, batch)
		for bin, n := range fill {
			f.put(bin, n)
		}
		stub := &depthStub{st: st, fn: fn}
		st.SetDepthReporter(stub)
		syncer := &followSyncer{rate: func() float64 {
			if stub.count() <= warmupChecks {
				return 1
			}
			return 0
		}}
		syncer.st.Store(st)
		startFloorWorker(t, st, syncer, floorStart)
		return st, stub
	}

	first, _ := start(constant(robust(4, 4), true), underHalf())
	if err := spinlock.Wait(10*time.Second, func() bool { return first.RadiusFloorGauge() == floorStart }); err != nil {
		t.Fatalf("radius_floor %v before the restart, want %d", first.RadiusFloorGauge(), floorStart)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, stub := start(constant(mNotRobust(4, 2), true), nil)
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	stub.waitCalls(t, warmupChecks+5)
	if n := second.RadiusDecreaseDeferred(storer.DeferBelowNeighbourhoodDepth); n != 0 {
		t.Fatalf("below_neighbourhood_depth counted %v times after the restart, want 0: M_last survived it", n)
	}
	floors, networks, _ := stub.afterChecks()
	wantAfter(t, "radius_floor", floors, make([]float64, warmupChecks+5), 0)
	wantAfter(t, "radius_floor_network_depth", networks, make([]float64, warmupChecks+5), 0)
}

// Test 17: neighbours that misreport a high depth while M is not robust
// cannot lift the radius above M_last - d, unless they are a majority of all
// peers that answered.
func TestMisreportingNeighboursCappedByLastNetworkDepth(t *testing.T) {
	t.Parallel()

	// From check 4, 4 of 5 neighbours report 7 (r + 4). peers is how many
	// peers answered in all, 8 of them at 7.
	misreport := func(peers, agreeing int) func(int) (storer.DepthReading, bool) {
		return func(call int) (storer.DepthReading, bool) {
			if call <= 3 {
				return robust(4, 4), true
			}
			return storer.DepthReading{
				Neighbourhood: 7, Network: 7,
				Neighbours: 5, NeighboursAgreeing: 4,
				Peers: peers, PeersAgreeing: agreeing,
				At: time.Now(),
			}, true
		}
	}

	// 20 peers answered and 8 are at 7: M is not robust, the floor stays
	// min(7, 4) - 1 = 3.
	t.Run("capped", func(t *testing.T) {
		t.Parallel()
		st, stub, _ := startFloorCase(t, floorCase{doubling: 1, start: floorStart - 1, fill: underHalf(), fn: misreport(20, 8)})
		stub.waitCalls(t, 12)
		tl := stub.timeline()
		// Check 2 settles floor 3 and lifts.
		allAt(t, tl[:2], floorStart-1)
		allAt(t, tl[2:], floorStart)
		if st.RadiusLiftTotal() != 1 {
			t.Fatalf("radius_lift_total %v, want 1", st.RadiusLiftTotal())
		}
		floors, _, _ := stub.afterChecks()
		for k, f := range floors {
			if f > floorStart {
				t.Fatalf("radius_floor %v after check %d, want at most %d: the floor was not capped by M_last", f, k, floorStart)
			}
		}
	})

	// The same 4 neighbours are 4 of the 5 peers that answered: M is robust
	// at 7, and the radius is lifted to 6. The cap does not hold here.
	t.Run("majority of all peers", func(t *testing.T) {
		t.Parallel()
		st, stub, _ := startFloorCase(t, floorCase{doubling: 1, start: floorStart - 1, fill: underHalf(), fn: misreport(5, 4)})
		if err := spinlock.Wait(10*time.Second, func() bool { return st.StorageRadius() == floorStart+3 }); err != nil {
			t.Fatalf("radius timeline %v, want a lift to %d", stub.timeline(), floorStart+3)
		}
		// The lift sets the radius before it counts itself.
		stub.waitCalls(t, stub.count()+1)
		if st.RadiusLiftTotal() != 4 {
			t.Fatalf("radius_lift_total %v, want 4", st.RadiusLiftTotal())
		}
	})
}
