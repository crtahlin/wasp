// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"math"
	"testing"
)

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9*math.Max(1, math.Abs(want)) {
		t.Fatalf("%s: got %.12g, want %.12g", what, got, want)
	}
}

// testDrive has round numbers so that the expected values can be worked out
// by hand: 7,200 rpm, 1 TB, 1 ms / 6 ms / 12 ms seeks, 200 to 100 MB/s.
func testDrive() driveParams {
	return driveParams{
		name:         "test",
		rpm:          7200,
		capacity:     1_000_000_000_000,
		trackToTrack: 0.001,
		avgSeek:      0.006,
		fullStroke:   0.012,
		outerRate:    200e6,
		innerRate:    100e6,
	}
}

func TestDriveArithmetic(t *testing.T) {
	t.Parallel()

	p := testDrive()
	// 60 / 7200 = 8.333 ms per rotation.
	near(t, "rotation", p.rotation(), 60.0/7200)
	near(t, "rate at outer edge", p.rate(0), 200e6)
	near(t, "rate at inner edge", p.rate(p.capacity), 100e6)
	near(t, "rate halfway", p.rate(p.capacity/2), 150e6)
	near(t, "rate past the end is clamped", p.rate(2*p.capacity), 100e6)
	// One track at the outer edge: 200 MB/s x 8.333 ms = 1,666,666.67 bytes.
	near(t, "track bytes", p.trackBytes(0), 200e6*60/7200)
	// 1 MB at the outer edge: 5 ms.
	near(t, "transfer", p.transfer(0, 1_000_000), 0.005)
}

func TestSeekCurve(t *testing.T) {
	t.Parallel()

	p := testDrive()
	track := int64(p.trackBytes(0))
	near(t, "zero distance", p.seek(0), 0)
	near(t, "less than a track", p.seek(1000), p.trackToTrack)
	// The square-root part passes through the track-to-track time at one track.
	near(t, "one track", p.seek(track), p.trackToTrack)
	near(t, "one third of the stroke", p.seek(p.capacity/3), p.avgSeek)
	near(t, "full stroke", p.seek(p.capacity), p.fullStroke)
	// Halfway along the linear part: (6 + 12) / 2 = 9 ms.
	near(t, "two thirds of the stroke", p.seek(2*p.capacity/3), 0.009)

	// The square-root part by hand at one twelfth of the stroke:
	// b = (avg - t2t) / (sqrt(1/3) - sqrt(ft)), a = t2t - b sqrt(ft).
	ft := p.trackBytes(0) / float64(p.capacity)
	b := (0.006 - 0.001) / (math.Sqrt(1.0/3) - math.Sqrt(ft))
	a := 0.001 - b*math.Sqrt(ft)
	near(t, "one twelfth", p.seek(p.capacity/12), a+b*math.Sqrt(1.0/12))

	// Monotonic over the whole stroke.
	prev := 0.0
	for i := int64(1); i <= 1000; i++ {
		s := p.seek(p.capacity * i / 1000)
		if s < prev {
			t.Fatalf("seek not monotonic at %d/1000: %v < %v", i, s, prev)
		}
		prev = s
	}
}

func TestPosition(t *testing.T) {
	t.Parallel()

	p := testDrive()
	half := p.rotation() / 2
	// Forward by 1 MB within the track: the gap rotates past in 5 ms.
	near(t, "forward within a track", p.position(0, 1_000_000), 0.005)
	near(t, "sequential", p.position(4096, 4096), 0)
	// Backward by one byte: a seek and half a rotation.
	near(t, "backward", p.position(10_000, 9_999), p.trackToTrack+half)
	// Forward beyond one track: a seek and half a rotation.
	d := p.capacity / 3
	near(t, "far forward", p.position(0, d), p.avgSeek+half)
}

func TestServiceQD1(t *testing.T) {
	t.Parallel()

	p := testDrive()
	p.innerRate = p.outerRate // constant 200 MB/s for hand arithmetic
	half := p.rotation() / 2

	// Two sequential 1 MB reads: 5 ms each, no positioning.
	near(t, "sequential", serviceQD1(p, []devReq{{0, 1_000_000}, {1_000_000, 1_000_000}}), 0.010)

	// 1 MB, then 1 MB one third of the stroke past its end: 5 + (6 + 4.1667) + 5 ms.
	far := int64(1_000_000) + p.capacity/3
	near(t, "one long seek", serviceQD1(p, []devReq{{0, 1_000_000}, {far, 1_000_000}}), 0.010+p.avgSeek+half)

	near(t, "empty", serviceQD1(p, nil), 0)
}

func TestServiceQueued(t *testing.T) {
	t.Parallel()

	p := testDrive()
	a := devReq{0, 4096}
	b := devReq{p.capacity / 2, 4096}
	c := devReq{10_000, 4096}

	// Depth 1 is the issue order.
	near(t, "depth 1", serviceQueued(p, []devReq{a, b, c}, 1), serviceQD1(p, []devReq{a, b, c}))
	// With all three queued, the drive serves c (just ahead of the head)
	// before b (half the drive away).
	near(t, "depth 3", serviceQueued(p, []devReq{a, b, c}, 3), serviceQD1(p, []devReq{a, c, b}))
	// With depth 2, c joins only after a, but b is still the farther, so the
	// order is the same.
	near(t, "depth 2", serviceQueued(p, []devReq{a, b, c}, 2), serviceQD1(p, []devReq{a, c, b}))
	// Queueing never makes a sequence slower than reading it in the best order.
	if q, s := serviceQueued(p, []devReq{a, b, c}, 3), serviceQD1(p, []devReq{a, b, c}); q > s {
		t.Fatalf("queued %v slower than in order %v", q, s)
	}
}

func TestDefaultDrivesRange(t *testing.T) {
	t.Parallel()

	d := defaultDrives(8e12)
	if len(d) != 2 || d[0].name != "fast" || d[1].name != "slow" {
		t.Fatalf("want fast and slow, got %+v", d)
	}
	// The spec's 150 to 250 MB/s at the outer edge, and 4 to 8 ms average seek.
	near(t, "fast outer rate", d[0].outerRate, 250e6)
	near(t, "slow outer rate", d[1].outerRate, 150e6)
	near(t, "fast average seek", d[0].avgSeek, 0.004)
	near(t, "slow average seek", d[1].avgSeek, 0.008)
	// 7,200 rpm: 8.33 ms per rotation, 4.17 ms on average.
	near(t, "half rotation", d[0].rotation()/2, 60.0/7200/2)
}
