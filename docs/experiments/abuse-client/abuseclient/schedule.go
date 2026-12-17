// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"sync"
	"time"
)

// clock is the time source of the scheduler, replaced in tests.
type clock interface {
	Now() time.Time
	// Sleep waits for d or until ctx is done, and returns ctx.Err().
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// scheduleResult counts what the scheduler did with the operations due.
type scheduleResult struct {
	Due         int `json:"due"`
	Started     int `json:"started"`
	SkippedBusy int `json:"skipped_busy"`
}

// runSchedule calls start for operation i at begin + i/rate, for every i
// due before begin + duration. start reports whether it took the
// operation; one it did not take is counted as skipped and is never
// started late, so the rate is an upper bound that is never exceeded and
// a slow operation does not shift the ones after it. It stops early when
// ctx is done.
func runSchedule(ctx context.Context, clk clock, rate float64, duration time.Duration, start func(i int) bool) scheduleResult {
	var res scheduleResult
	begin := clk.Now()
	for i := 0; ; i++ {
		offset := time.Duration(float64(i) / rate * float64(time.Second))
		if offset >= duration {
			return res
		}
		if wait := begin.Add(offset).Sub(clk.Now()); wait > 0 {
			if clk.Sleep(ctx, wait) != nil {
				return res
			}
		}
		if ctx.Err() != nil {
			return res
		}
		res.Due++
		if start(i) {
			res.Started++
		} else {
			res.SkippedBusy++
		}
	}
}

// pool runs operations on at most n goroutines at once.
type pool struct {
	sem chan struct{}
	wg  sync.WaitGroup
}

func newPool(n int) *pool {
	return &pool{sem: make(chan struct{}, n)}
}

// tryGo runs f on a free slot and reports true, or reports false at once
// when every slot is busy.
func (p *pool) tryGo(f func()) bool {
	select {
	case p.sem <- struct{}{}:
	default:
		return false
	}
	p.wg.Add(1)
	go func() {
		defer func() {
			<-p.sem
			p.wg.Done()
		}()
		f()
	}()
	return true
}

// wait returns once every started operation has returned.
func (p *pool) wait() { p.wg.Wait() }
