// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock advances only when the scheduler sleeps, so the tests are
// exact and do not depend on the machine's speed.
type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return ctx.Err()
}

func TestScheduleRespectsRate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		rate     float64
		duration time.Duration
	}{
		{rate: 10, duration: time.Second},
		{rate: 100, duration: 10 * time.Second},
		{rate: 7, duration: 1500 * time.Millisecond},
		{rate: 0.5, duration: 5 * time.Second},
	} {
		clk := &fakeClock{now: time.Unix(1000, 0)}
		begin := clk.now
		var starts []time.Time
		res := runSchedule(context.Background(), clk, tc.rate, tc.duration, func(int) bool {
			starts = append(starts, clk.now)
			return true
		})

		want := int(math.Ceil(tc.rate * tc.duration.Seconds()))
		if res.Started != want || res.Due != want || res.SkippedBusy != 0 {
			t.Fatalf("rate %v for %v: got %+v, want %d started", tc.rate, tc.duration, res, want)
		}
		// Never more than rate x duration, plus the one due at the start.
		if float64(res.Started) > tc.rate*tc.duration.Seconds()+1 {
			t.Fatalf("rate %v: %d started is above the rate", tc.rate, res.Started)
		}
		// Each operation starts at begin + i/rate, and none at or after the end.
		for i, s := range starts {
			at := begin.Add(time.Duration(float64(i) / tc.rate * float64(time.Second)))
			if !s.Equal(at) {
				t.Fatalf("rate %v: operation %d started at %v, want %v", tc.rate, i, s.Sub(begin), at.Sub(begin))
			}
			if s.Sub(begin) >= tc.duration {
				t.Fatalf("rate %v: operation %d started after the end", tc.rate, i)
			}
		}
	}
}

// A busy worker turns due operations into skips; they are not queued and
// do not delay the operations after them.
func TestScheduleSkipsWhenBusy(t *testing.T) {
	t.Parallel()

	clk := &fakeClock{now: time.Unix(1000, 0)}
	begin := clk.now
	var last time.Time
	res := runSchedule(context.Background(), clk, 10, 2*time.Second, func(i int) bool {
		last = clk.now
		return i%2 == 0
	})
	if res.Due != 20 || res.Started != 10 || res.SkippedBusy != 10 {
		t.Fatalf("got %+v, want 20 due, 10 started, 10 skipped", res)
	}
	if want := begin.Add(1900 * time.Millisecond); !last.Equal(want) {
		t.Fatalf("last operation due at %v, want %v", last.Sub(begin), want.Sub(begin))
	}
}

func TestScheduleStopsOnCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	clk := &fakeClock{now: time.Unix(1000, 0)}
	res := runSchedule(ctx, clk, 10, time.Hour, func(i int) bool {
		if i == 4 {
			cancel()
		}
		return true
	})
	if res.Started != 5 {
		t.Fatalf("got %+v, want 5 started before the cancel took effect", res)
	}
}

// The pool runs at most n operations at once and refuses the next one
// without waiting.
func TestPoolBound(t *testing.T) {
	t.Parallel()

	p := newPool(2)
	release := make(chan struct{})
	var running atomic.Int32
	for i := 0; i < 2; i++ {
		if !p.tryGo(func() { running.Add(1); <-release }) {
			t.Fatalf("operation %d refused with a free slot", i)
		}
	}
	if p.tryGo(func() {}) {
		t.Fatal("third operation accepted with both slots busy")
	}
	close(release)
	p.wait()
	if running.Load() != 2 {
		t.Fatalf("ran %d operations, want 2", running.Load())
	}
	if !p.tryGo(func() {}) {
		t.Fatal("operation refused after the slots were freed")
	}
	p.wait()
}

// With the real clock, a short run starts about rate x duration operations
// and never more than that plus one.
func TestScheduleRealClock(t *testing.T) {
	t.Parallel()

	var n atomic.Int32
	res := runSchedule(context.Background(), realClock{}, 200, 250*time.Millisecond, func(int) bool {
		n.Add(1)
		return true
	})
	if res.Started != 50 || n.Load() != 50 {
		t.Fatalf("got %+v, want 50 started", res)
	}
}
