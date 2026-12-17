// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type counter struct{ n atomic.Int64 }

func (c *counter) inc()         { c.n.Add(1) }
func (c *counter) value() int64 { return c.n.Load() }

// percentiles of a sample, at the 50th, 90th and 99th percentile.
type percentiles struct {
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

func percentilesOf(v []float64) percentiles {
	if len(v) == 0 {
		return percentiles{}
	}
	s := slices.Clone(v)
	slices.Sort(s)
	at := func(q float64) float64 { return s[int(q*float64(len(s)-1))] }
	return percentiles{P50: at(0.50), P90: at(0.90), P99: at(0.99), Max: s[len(s)-1]}
}

// pushStats counts the pushes of the timed part of a run.
type pushStats struct {
	mu            sync.Mutex
	sent          int
	receipts      int
	shallow       int
	errorReceipts map[string]int
	streamErrors  int
	skippedBudget int
	identical     int
	differing     int
	receiptSecs   []float64
}

func newPushStats() *pushStats {
	return &pushStats{errorReceipts: make(map[string]int)}
}

func (s *pushStats) record(d time.Duration, errText string, streamErr error, shallow bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent++
	switch {
	case streamErr != nil:
		s.streamErrors++
	case errText != "":
		s.errorReceipts[errText]++
	default:
		s.receipts++
		if shallow {
			s.shallow++
		}
		s.receiptSecs = append(s.receiptSecs, d.Seconds())
	}
}

func (s *pushStats) skipBudget() {
	s.mu.Lock()
	s.skippedBudget++
	s.mu.Unlock()
}

func (s *pushStats) compare(identical bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if identical {
		s.identical++
	} else {
		s.differing++
	}
}

// pushReport is the JSON form of pushStats.
type pushReport struct {
	Sent              int            `json:"sent"`
	Receipts          int            `json:"receipts"`
	ShallowReceipts   int            `json:"shallow_receipts"`
	ErrorReceipts     map[string]int `json:"error_receipts"`
	StreamErrors      int            `json:"stream_errors"`
	SkippedBudget     int            `json:"skipped_budget"`
	RepeatsIdentical  int            `json:"repeat_receipts_identical,omitempty"`
	RepeatsDiffering  int            `json:"repeat_receipts_differing,omitempty"`
	ReceiptSeconds    percentiles    `json:"receipt_seconds"`
	AchievedPerSecond float64        `json:"achieved_per_second"`
	// AchievedScheduled is the pushes sent per second of the scheduled
	// -duration, which is comparable with -rate; AchievedPerSecond
	// divides by the wall-clock run, which includes waiting for the last
	// receipts and ends early when strict-origin finishes.
	AchievedScheduled float64 `json:"achieved_per_second_scheduled"`
}

func (s *pushStats) report(elapsed, scheduled time.Duration) pushReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := pushReport{
		Sent:             s.sent,
		Receipts:         s.receipts,
		ShallowReceipts:  s.shallow,
		ErrorReceipts:    s.errorReceipts,
		StreamErrors:     s.streamErrors,
		SkippedBudget:    s.skippedBudget,
		RepeatsIdentical: s.identical,
		RepeatsDiffering: s.differing,
		ReceiptSeconds:   percentilesOf(s.receiptSecs),
	}
	if elapsed > 0 {
		r.AchievedPerSecond = float64(s.sent) / elapsed.Seconds()
	}
	if scheduled > 0 {
		r.AchievedScheduled = float64(s.sent) / scheduled.Seconds()
	}
	return r
}

func (s *pushStats) progress() (sent, receipts, errs int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.errorReceipts {
		n += v
	}
	return s.sent, s.receipts, n + s.streamErrors
}
