// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"math"
)

// driveParams describes a mechanical drive for the service-time model. All
// times are in seconds, rates in bytes per second, positions in bytes from
// the outer edge of the drive.
type driveParams struct {
	name string
	// rpm is the spindle speed. One rotation takes 60/rpm seconds.
	rpm float64
	// capacity is the drive size in bytes. Seek distances are taken as a
	// fraction of it.
	capacity int64
	// trackToTrack, avgSeek and fullStroke are the seek times for a one-track
	// move, a move of one third of the stroke, and a full-stroke move.
	trackToTrack, avgSeek, fullStroke float64
	// outerRate and innerRate are the sustained transfer rates at the outer
	// and the inner edge. The rate falls linearly in between.
	outerRate, innerRate float64
}

// rotation is the time of one full rotation.
func (p driveParams) rotation() float64 { return 60 / p.rpm }

// rate is the sustained transfer rate at device position x.
func (p driveParams) rate(x int64) float64 {
	f := float64(x) / float64(p.capacity)
	f = math.Min(math.Max(f, 0), 1)
	return p.outerRate - (p.outerRate-p.innerRate)*f
}

// trackBytes is the amount of data on one track at position x: what passes
// under the head in one rotation.
func (p driveParams) trackBytes(x int64) float64 { return p.rate(x) * p.rotation() }

// seek is the seek time for a move of d bytes. It is square-root shaped up to
// one third of the stroke and linear beyond, the usual two-part model from the
// disk-modelling literature, with the square-root part through the
// track-to-track time at a one-track distance and the average seek time at one
// third of the stroke, and the linear part from there to the full-stroke time
// at the whole stroke. A move of less than one track costs the track-to-track
// time.
func (p driveParams) seek(d int64) float64 {
	if d <= 0 {
		return 0
	}
	f := float64(d) / float64(p.capacity)
	ft := p.trackBytes(0) / float64(p.capacity)
	const third = 1.0 / 3
	if f <= third {
		b := (p.avgSeek - p.trackToTrack) / (math.Sqrt(third) - math.Sqrt(ft))
		a := p.trackToTrack - b*math.Sqrt(ft)
		return math.Max(p.trackToTrack, a+b*math.Sqrt(f))
	}
	f = math.Min(f, 1)
	return p.avgSeek + (p.fullStroke-p.avgSeek)*(f-third)/(1-third)
}

// position is the time from the end of the previous transfer, with the head
// at position head, to the start of a transfer at position x.
//
// A request that starts ahead of the head within one track waits only for the
// gap to rotate past. Anything else is a seek plus, on average, half a
// rotation.
func (p driveParams) position(head, x int64) float64 {
	delta := x - head
	if delta >= 0 && float64(delta) <= p.trackBytes(head) {
		return float64(delta) / p.rate(head)
	}
	if delta < 0 {
		delta = -delta
	}
	return p.seek(delta) + p.rotation()/2
}

// transfer is the time to transfer n bytes starting at position x.
func (p driveParams) transfer(x, n int64) float64 { return float64(n) / p.rate(x) }

// devReq is one request as the drive sees it: a device position and a length.
type devReq struct {
	pos int64
	n   int64
}

// serviceQD1 returns the total service time of reqs issued one at a time in
// the given order, with the head starting at the first request.
func serviceQD1(p driveParams, reqs []devReq) float64 {
	if len(reqs) == 0 {
		return 0
	}
	var t float64
	head := reqs[0].pos
	for _, r := range reqs {
		t += p.position(head, r.pos) + p.transfer(r.pos, r.n)
		head = r.pos + r.n
	}
	return t
}

// serviceQueued returns the total service time of reqs issued in order with up
// to depth requests outstanding. Each time the drive finishes a request, it
// serves the queued request with the shortest positioning time from where the
// head is, and the next request in issue order joins the queue. Depth 1 is
// serviceQD1.
func serviceQueued(p driveParams, reqs []devReq, depth int) float64 {
	if depth <= 1 {
		return serviceQD1(p, reqs)
	}
	if len(reqs) == 0 {
		return 0
	}
	queue := make([]devReq, 0, depth)
	next := 0
	for next < len(reqs) && len(queue) < depth {
		queue = append(queue, reqs[next])
		next++
	}
	var t float64
	head := reqs[0].pos
	for len(queue) > 0 {
		best, bestT := 0, math.Inf(1)
		for i, r := range queue {
			if pt := p.position(head, r.pos); pt < bestT {
				best, bestT = i, pt
			}
		}
		r := queue[best]
		t += bestT + p.transfer(r.pos, r.n)
		head = r.pos + r.n
		// Keep the issue order of the rest; the order only matters for ties.
		copy(queue[best:], queue[best+1:])
		queue = queue[:len(queue)-1]
		if next < len(reqs) {
			queue = append(queue, reqs[next])
			next++
		}
	}
	return t
}

// defaultDrives returns the fast and the slow end of the parameter range.
//
// These are assumptions taken from the spec's device table ("7200 rpm
// mechanical, CMR: 150-250 MB/s") and its seek estimate ("typical average seek
// of 4 to 8 ms"). The track-to-track and full-stroke values, and an inner-edge
// rate of half the outer rate, are typical values for current 3.5 inch 7,200
// rpm drives, not datasheet figures. The flags of the command replace them with
// the datasheet values of the drive being modelled.
func defaultDrives(capacity int64) []driveParams {
	return []driveParams{
		{
			name:         "fast",
			rpm:          7200,
			capacity:     capacity,
			trackToTrack: 0.0005,
			avgSeek:      0.004,
			fullStroke:   0.008,
			outerRate:    250e6,
			innerRate:    125e6,
		},
		{
			name:         "slow",
			rpm:          7200,
			capacity:     capacity,
			trackToTrack: 0.001,
			avgSeek:      0.008,
			fullStroke:   0.016,
			outerRate:    150e6,
			innerRate:    75e6,
		},
	}
}
