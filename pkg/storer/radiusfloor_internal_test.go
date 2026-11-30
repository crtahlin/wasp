// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
)

// Test 11: an unreserve increase to a radius the worker decreased from 10
// minutes earlier is a flap; 61 minutes later it is not (#822).
func TestRadiusFlapWindow(t *testing.T) {
	t.Parallel()

	t0 := time.Unix(1_000_000, 0)
	cases := []struct {
		after time.Duration
		want  float64
	}{
		{10 * time.Minute, 1},
		{61 * time.Minute, 0},
	}
	for _, c := range cases {
		t.Run(c.after.String(), func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			db := &DB{metrics: newMetrics(), logger: log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityInfo))}
			db.noteRadiusDecrease(9, t0)
			db.noteRadiusIncrease(8, t0.Add(c.after)) // another radius: never a flap
			db.noteRadiusIncrease(9, t0.Add(c.after))
			if got := metricValue(db.metrics.RadiusFlap); got != c.want {
				t.Fatalf("radius_flap_total %v, want %v", got, c.want)
			}
			warned := strings.Contains(buf.String(), "reserve radius increased again within an hour of a decrease from it")
			if warned != (c.want == 1) {
				t.Fatalf("warning logged %v, want %v; log:\n%s", warned, c.want == 1, buf.String())
			}
		})
	}
}

// A depth is robust from floorMinPeers answers on, so three
// agreeing neighbours give a floor and two do not (#822).
func TestDepthRobustBoundary(t *testing.T) {
	t.Parallel()

	cases := []struct {
		answered, agreeing int
		want               bool
	}{
		{3, 3, true},
		{3, 2, true},
		{2, 2, false},
		{4, 2, false},
	}
	for _, c := range cases {
		if got := depthRobust(c.answered, c.agreeing); got != c.want {
			t.Fatalf("depthRobust(%d answered, %d agreeing) = %v, want %v", c.answered, c.agreeing, got, c.want)
		}
	}

	now := time.Unix(1_000_000, 0)
	db := &DB{reserveOptions: reserveOpts{capacityDoubling: 1}}
	reading := DepthReading{Neighbourhood: 4, Network: 4, Neighbours: 3, NeighboursAgreeing: 3, Peers: 3, PeersAgreeing: 3, At: now}
	if f := db.computeFloor(reading, true, now); !f.ok || f.floor != 3 {
		t.Fatalf("floor %+v from 3 of 3 neighbours, want floor 3", f)
	}
	reading.Neighbours, reading.NeighboursAgreeing = 2, 2
	if f := db.computeFloor(reading, true, now); f.ok {
		t.Fatalf("floor %+v from 2 of 2 neighbours, want no floor", f)
	}
}

// Where N - d is below the minimum radius, N < d
// included, the floor is the minimum radius, and the lift does not raise a
// radius that already sits at it (#822).
func TestRadiusFloorClampedToMinimumRadius(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	cases := []struct {
		name       string
		doubling   int
		minimum, n uint8
		wantFloor  uint8
	}{
		{"N - d below the minimum", 2, 4, 5, 4},
		{"N below d", 2, 4, 1, 4},
		{"N below d, no minimum", 2, 0, 1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := &DB{reserveOptions: reserveOpts{capacityDoubling: c.doubling, minimumRadius: c.minimum}}
			reading := DepthReading{Neighbourhood: c.n, Network: c.n, Neighbours: 5, NeighboursAgreeing: 5, Peers: 20, PeersAgreeing: 20, At: now}
			f := db.computeFloor(reading, true, now)
			if !f.ok || f.floor != c.wantFloor {
				t.Fatalf("floor %+v for N %d, d %d, minimum radius %d, want floor %d: N - d is not clamped to the minimum radius",
					f, c.n, c.doubling, c.minimum, c.wantFloor)
			}
			if db.liftToFloor(c.minimum, f) {
				t.Fatalf("lift from radius %d with floor %d, want none at the minimum radius", c.minimum, f.floor)
			}
		})
	}
}
