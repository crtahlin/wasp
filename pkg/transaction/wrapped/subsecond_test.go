// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package wrapped

import (
	"context"
	"math/big"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
)

var t0 = time.Unix(1_700_000_000, 0).UTC()

func at(seconds int) time.Time { return t0.Add(time.Duration(seconds) * time.Second) }

// TestMeasureSpanAtLeastTwoSeconds checks section 4 of the chain profile
// spec, "Sub-second chains" (#902): two headers whose whole-second
// timestamps differ by less than 2 s are measured over the span since the
// newest earlier header that is at least 2 s older.
func TestMeasureSpanAtLeastTwoSeconds(t *testing.T) {
	t.Parallel()

	const configured = time.Second

	t.Run("two or more seconds apart: measured from prev, as before", func(t *testing.T) {
		t.Parallel()
		b := newTestWrappedBackendWithConfig(t, configured, 10)
		// an older header at a different rate must not be used; prev is
		// used directly, not looked up among the kept headers
		b.addMark(headerMark{number: 100, timestamp: at(0)})
		prev := blockNumberAnchor{number: 200, timestamp: at(100)}
		got, measured := b.computeAverageBlockTime(prev, 201, at(102))
		if !measured || got != 2*time.Second {
			t.Fatalf("got %v measured %v, want 2s from prev", got, measured)
		}
	})

	t.Run("less than two seconds apart: measured from an older header", func(t *testing.T) {
		t.Parallel()
		b := newTestWrappedBackendWithConfig(t, configured, 4)
		// 0.25 s blocks with whole-second timestamps; the newest header
		// at least 2 s older is block 100, not block 96
		b.addMark(headerMark{number: 96, timestamp: at(-1)})
		b.addMark(headerMark{number: 100, timestamp: at(0)})
		b.addMark(headerMark{number: 104, timestamp: at(1)})
		prev := blockNumberAnchor{number: 106, timestamp: at(1)}
		b.addMark(headerMark{number: prev.number, timestamp: prev.timestamp})
		// prev is 1 s before: today's code would say 1 s / 4 blocks
		got, measured := b.computeAverageBlockTime(prev, 110, at(2))
		if !measured || got != 200*time.Millisecond {
			t.Fatalf("got %v measured %v, want 2 s over 10 blocks from block 100", got, measured)
		}
	})

	t.Run("less than two seconds and no older header: not measured", func(t *testing.T) {
		t.Parallel()
		b := newTestWrappedBackendWithConfig(t, configured, 4)
		prev := blockNumberAnchor{number: 104, timestamp: at(1)}
		b.addMark(headerMark{number: prev.number, timestamp: prev.timestamp})
		got, measured := b.computeAverageBlockTime(prev, 108, at(2))
		if measured || got != configured {
			t.Fatalf("got %v measured %v, want the configured %v, not measured", got, measured, configured)
		}
	})

	t.Run("same timestamp: not measured, as before", func(t *testing.T) {
		t.Parallel()
		b := newTestWrappedBackendWithConfig(t, configured, 4)
		b.addMark(headerMark{number: 100, timestamp: at(0)})
		prev := blockNumberAnchor{number: 104, timestamp: at(2)}
		got, measured := b.computeAverageBlockTime(prev, 106, at(2))
		if measured || got != configured {
			t.Fatalf("got %v measured %v, want the configured %v, not measured", got, measured, configured)
		}
	})

	t.Run("a header at or above the new block is not a base", func(t *testing.T) {
		t.Parallel()
		b := newTestWrappedBackendWithConfig(t, configured, 4)
		b.addMark(headerMark{number: 500, timestamp: at(0)}) // before a step back
		prev := blockNumberAnchor{number: 104, timestamp: at(1)}
		got, measured := b.computeAverageBlockTime(prev, 108, at(2))
		if measured || got != configured {
			t.Fatalf("got %v measured %v, want not measured", got, measured)
		}
	})

	t.Run("only the newest headers are kept", func(t *testing.T) {
		t.Parallel()
		b := newTestWrappedBackendWithConfig(t, configured, 4)
		for i := range measureMarks + 5 {
			b.addMark(headerMark{number: uint64(i), timestamp: at(i)})
		}
		if len(b.marks) != measureMarks || b.marks[0].number != 5 {
			t.Fatalf("kept %d headers from %d, want %d from 5", len(b.marks), b.marks[0].number, measureMarks)
		}
	})
}

// TestGnosisMeasurementUnchanged checks that on a chain like Gnosis today,
// 5 s blocks read every 10 blocks, every measurement between two header
// reads (the window value, the estimate's block time and the metric) is
// the one the code made before: the span between two consecutive headers.
// The value AverageBlockTime reports is measured over a longer span since
// #556 (span_test.go).
func TestGnosisMeasurementUnchanged(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const blockTime = 5 * time.Second
		var (
			mu     sync.Mutex
			number = uint64(1000)
			stamp  = time.Now()
		)
		header := func(context.Context, *big.Int) (*types.Header, error) {
			mu.Lock()
			defer mu.Unlock()
			return &types.Header{Number: new(big.Int).SetUint64(number), Time: uint64(stamp.Unix())}, nil
		}
		b := newTestWrappedBackendWithConfig(t, blockTime, 10, backendmock.WithHeaderbyNumberFunc(header))
		if _, err := b.BlockNumber(context.Background()); err != nil {
			t.Fatal(err)
		}
		// irregular intervals, each long enough for the cached estimate to
		// reach the sync interval, so every read fetches a header
		for i, seconds := range []int{50, 55, 60, 62, 63} {
			span := time.Duration(seconds) * time.Second
			time.Sleep(span)
			mu.Lock()
			number += 10
			stamp = stamp.Add(span)
			mu.Unlock()
			if _, err := b.BlockNumber(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := span / 10
			if got := b.WindowBlockTime(); got != want {
				t.Fatalf("measurement %d: %v, want %v from the two last headers", i, got, want)
			}
			if got := windowValue(t, b); got != want {
				t.Fatalf("metric %d: %v, want %v from the two last headers", i, got, want)
			}
		}
	})
}

// TestSubSecondMeasurementThroughBlockNumber checks the sub-second case
// through BlockNumber: a header only 1 s after the last one is measured
// over the 2 s since an earlier header.
func TestSubSecondMeasurementThroughBlockNumber(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var (
			mu     sync.Mutex
			number = uint64(100)
			stamp  = time.Unix(time.Now().Unix(), 0)
		)
		header := func(context.Context, *big.Int) (*types.Header, error) {
			mu.Lock()
			defer mu.Unlock()
			return &types.Header{Number: new(big.Int).SetUint64(number), Time: uint64(stamp.Unix())}, nil
		}
		step := func() {
			time.Sleep(time.Second)
			mu.Lock()
			number += 4 // 0.25 s blocks
			stamp = stamp.Add(time.Second)
			mu.Unlock()
		}
		b := newTestWrappedBackendWithConfig(t, time.Second, 1, backendmock.WithHeaderbyNumberFunc(header))
		for range 3 {
			if _, err := b.BlockNumber(context.Background()); err != nil {
				t.Fatal(err)
			}
			step()
		}
		// the third header, 2 s after the first and 8 blocks on
		if got := b.AverageBlockTime(); got != 250*time.Millisecond {
			t.Fatalf("measured %v, want 250ms over the 2 s since the first header", got)
		}
	})
}

// TestFiveSecondBlocksEveryBlockMatchesMain checks, at block-sync-interval
// 1 with 5 s blocks and irregular gaps of 5, 10 and 15 s, that every
// measurement between two header reads is origin/main's: the time between
// the two last headers divided by the blocks between them.
func TestFiveSecondBlocksEveryBlockMatchesMain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var (
			mu     sync.Mutex
			number = uint64(1000)
			stamp  = time.Unix(time.Now().Unix(), 0)
		)
		header := func(context.Context, *big.Int) (*types.Header, error) {
			mu.Lock()
			defer mu.Unlock()
			return &types.Header{Number: new(big.Int).SetUint64(number), Time: uint64(stamp.Unix())}, nil
		}
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 1, backendmock.WithHeaderbyNumberFunc(header))
		if _, err := b.BlockNumber(context.Background()); err != nil {
			t.Fatal(err)
		}
		// each gap is at least the block time in use, so every read
		// fetches a header
		for i, g := range []struct {
			seconds int
			blocks  uint64
		}{{5, 1}, {10, 1}, {15, 2}, {10, 2}, {5, 1}} {
			gap := time.Duration(g.seconds) * time.Second
			time.Sleep(gap)
			mu.Lock()
			number += g.blocks
			stamp = stamp.Add(gap)
			mu.Unlock()
			if _, err := b.BlockNumber(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := gap / time.Duration(g.blocks) // origin/main's formula
			if got := b.WindowBlockTime(); got != want {
				t.Fatalf("gap %d: measured %v, want %v", i, got, want)
			}
			if got := windowValue(t, b); got != want {
				t.Fatalf("gap %d: metric %v, want %v", i, got, want)
			}
		}
	})
}
