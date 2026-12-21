// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
)

// The round checks report each disagreement to the chain checks' shared
// counter as well (#907): the phase split as phase-split, the start read
// and the pin as round-length. A failed read is not counted there. The
// tracker's own counters are unchanged.
func TestRoundChecksReportToSharedCounter(t *testing.T) {
	t.Parallel()

	t.Run("phase split", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 20, head: 21}
			fails := chaincheck.NewFailures()
			tr := newTracker(f, RoundTrackerOptions{Length: testBlocksPerRound, Failures: fails})
			tr.PhaseSplit(t.Context(), 0, 1, reveal)
			if fails.Count(chaincheck.PhaseSplit) != 1 || fails.Count(chaincheck.RoundLength) != 0 || tr.mismatches(t) != 1 {
				t.Fatalf("phase-split %v round-length %v mismatches %v", fails.Count(chaincheck.PhaseSplit), fails.Count(chaincheck.RoundLength), tr.mismatches(t))
			}
		})
	})
	t.Run("pin", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 20, head: testBlocksPerRound + 3}
			fails := chaincheck.NewFailures()
			tr := newTracker(f, RoundTrackerOptions{Length: testBlocksPerRound, Failures: fails})
			tr.Pin(t.Context(), 0, 1)
			if fails.Count(chaincheck.RoundLength) != 1 || fails.Count(chaincheck.PhaseSplit) != 0 {
				t.Fatalf("round-length %v phase-split %v", fails.Count(chaincheck.RoundLength), fails.Count(chaincheck.PhaseSplit))
			}
		})
	})
	t.Run("start, refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 76, head: 1000*152 + 40}
			fails := chaincheck.NewFailures()
			tr := newTracker(f, RoundTrackerOptions{Length: 152, Failures: fails})
			go func() {
				time.Sleep(1500 * time.Millisecond)
				f.setHead(1000*152 + 41)
			}()
			if err := tr.CheckAtStart(t.Context()); !errors.Is(err, ErrRoundStructure) {
				t.Fatalf("got %v", err)
			}
			// two disagreeing reads, each logged
			if fails.Count(chaincheck.RoundLength) != 2 {
				t.Fatalf("round-length %v, want 2", fails.Count(chaincheck.RoundLength))
			}
		})
	})
	t.Run("failed read", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 152, head: 1000*152 + 40, fail: func(string, uint64) error { return errReadFailed }}
		fails := chaincheck.NewFailures()
		tr := newTracker(f, RoundTrackerOptions{Length: 152, Failures: fails})
		if err := tr.CheckAtStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		if fails.Count(chaincheck.RoundLength) != 0 || tr.failures(t) != 1 {
			t.Fatalf("a failed read: round-length %v, failures %v", fails.Count(chaincheck.RoundLength), tr.failures(t))
		}
	})
}

// The block order check reports a step back, a forward jump and a postage
// block past the next round's start as block-continuity (check 8, #907),
// next to its own counters.
func TestBlockOrderReportsToSharedCounter(t *testing.T) {
	t.Parallel()

	clock := newFakeClock()
	fails := chaincheck.NewFailures()
	b := NewBlockOrder(BlockOrderOptions{
		Store:     mock.NewStateStore(),
		BlockTime: func() time.Duration { return 5 * time.Second },
		Length:    func() uint64 { return boLength },
		Now:       clock.Now,
		Failures:  fails,
	})
	observeHeads(b, clock, 10_000, 10_005) // record 10,000
	if fails.Count(chaincheck.BlockContinuity) != 0 {
		t.Fatal("counted with block numbers in order")
	}
	observeHeads(b, clock, 10_000-65) // a step back
	if fails.Count(chaincheck.BlockContinuity) != 1 || errorsCount(t, b) != 1 {
		t.Fatalf("step back: block-continuity %v, block order errors %v", fails.Count(chaincheck.BlockContinuity), errorsCount(t, b))
	}
	observeHeads(b, clock, 10_000, 10_000+10*boLength) // back, then a jump of 10 rounds
	if got := fails.Count(chaincheck.BlockContinuity); got != 2 || counter(t, b.metrics.BlockForwardJumps) != 1 {
		t.Fatalf("forward jump: block-continuity %v", got)
	}
	b.countBlockOrderError()
	if got := fails.Count(chaincheck.BlockContinuity); got != 3 {
		t.Fatalf("postage ahead: block-continuity %v", got)
	}
}
