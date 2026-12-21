// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// fakeClock is a clock a test moves by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

const boLength = 152

// newTestBlockOrder is a block order check on store with 152-block rounds
// and 5 s blocks, on clock.
func newTestBlockOrder(store storage.StateStorer, clock *fakeClock) *BlockOrder {
	return NewBlockOrder(BlockOrderOptions{
		Store:     store,
		BlockTime: func() time.Duration { return 5 * time.Second },
		Length:    func() uint64 { return boLength },
		Now:       clock.Now,
	})
}

// newLoggedBlockOrder is newTestBlockOrder logging into logs.
func newLoggedBlockOrder(clock *fakeClock, logs *lockedBuffer) *BlockOrder {
	return NewBlockOrder(BlockOrderOptions{
		Store:     mock.NewStateStore(),
		BlockTime: func() time.Duration { return 5 * time.Second },
		Length:    func() uint64 { return boLength },
		Now:       clock.Now,
		Logger:    log.NewLogger("blockorder", log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build(),
	})
}

const (
	resumeUnconfirmed = "the step back was not confirmed: the next chain head is within 64 blocks of the highest head seen"
	resumeConfirmed   = "the chain head is back at the highest head seen"
)

// heads observes each head 5 blocks (25 s) after the last.
func observeHeads(b *BlockOrder, clock *fakeClock, heads ...uint64) {
	for _, h := range heads {
		clock.advance(25 * time.Second)
		b.Observe(h)
	}
}

func errorsCount(t *testing.T, b *BlockOrder) float64 {
	t.Helper()
	return counter(t, b.metrics.BlockOrderErrors)
}

// A head 65 blocks below the record is a step back and stops play; one 64
// below is not (spec section 7, "Tests").
func TestBlockOrderStepBackThreshold(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		step     uint64
		stepBack bool
	}{{64, false}, {65, true}} {
		clock := newFakeClock()
		b := newTestBlockOrder(mock.NewStateStore(), clock)
		observeHeads(b, clock, 10_000, 10_005) // record 10,000
		if rec, ok := b.Highest(); !ok || rec != 10_000 {
			t.Fatalf("record %d %v, want 10000", rec, ok)
		}
		observeHeads(b, clock, 10_000-tc.step)
		if b.SteppedBack() != tc.stepBack || b.MayPlay(0, 70) == tc.stepBack {
			t.Fatalf("step %d: stepped back %v, may play %v", tc.step, b.SteppedBack(), b.MayPlay(0, 70))
		}
		if want := map[bool]float64{true: 1}[tc.stepBack]; errorsCount(t, b) != want {
			t.Fatalf("step %d: %v errors counted, want %v", tc.step, errorsCount(t, b), want)
		}
	}
}

// A step back that the next head does not confirm costs only the round in
// which it ended; a confirmed one stops play until a head is at or above
// the record again, and play resumes at the next round. One error is
// counted per step back, and the step-back hook runs once.
func TestBlockOrderStepBackConfirmation(t *testing.T) {
	t.Parallel()

	t.Run("unconfirmed", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		b := newTestBlockOrder(mock.NewStateStore(), clock)
		hooks := 0
		b.setOnStepBack(func() { hooks++ })
		observeHeads(b, clock, 15_200, 15_205)
		observeHeads(b, clock, 15_100) // step back
		observeHeads(b, clock, 15_210) // back: round 100
		if b.SteppedBack() {
			t.Fatal("still stepped back after a head within the record")
		}
		if b.MayPlay(0, 100) || !b.MayPlay(0, 101) {
			t.Fatalf("may play round 100 %v, round 101 %v; want only the next round", b.MayPlay(0, 100), b.MayPlay(0, 101))
		}
		if errorsCount(t, b) != 1 || hooks != 1 {
			t.Fatalf("%v errors, %d hooks", errorsCount(t, b), hooks)
		}
	})

	// resolved by a head within 64 blocks of the record but below it: only
	// the round of that head is skipped
	t.Run("unconfirmed, next head below the record", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		logs := &lockedBuffer{}
		b := newLoggedBlockOrder(clock, logs)
		observeHeads(b, clock, 15_200, 15_205) // record 15,200
		observeHeads(b, clock, 15_100)         // step back
		observeHeads(b, clock, 15_180)         // 20 below the record: round 99
		if logs.count(resumeUnconfirmed) != 1 || logs.count(resumeConfirmed) != 0 {
			t.Fatal("the line logged when the step back ended does not say it was not confirmed")
		}
		if b.SteppedBack() {
			t.Fatal("an unconfirmed step back did not end at a head within 64 blocks of the record")
		}
		if b.MayPlay(0, 99) || !b.MayPlay(0, 100) {
			t.Fatalf("may play round 99 %v, round 100 %v; want only round 99 skipped", b.MayPlay(0, 99), b.MayPlay(0, 100))
		}
	})

	t.Run("confirmed", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		logs := &lockedBuffer{}
		b := newLoggedBlockOrder(clock, logs)
		hooks := 0
		b.setOnStepBack(func() { hooks++ })
		defer func() {
			if logs.count(resumeConfirmed) != 1 || logs.count(resumeUnconfirmed) != 0 {
				t.Error("the line logged when a confirmed step back ended does not say the head is back at the record")
			}
		}()
		observeHeads(b, clock, 15_200, 15_205) // record 15,200
		observeHeads(b, clock, 15_100, 15_110) // step back, confirmed
		observeHeads(b, clock, 15_190)         // within 64, below the record
		if !b.SteppedBack() || b.MayPlay(0, 200) {
			t.Fatal("a confirmed step back ended before a head reached the record")
		}
		observeHeads(b, clock, 15_200) // at the record: round 100
		if b.SteppedBack() || b.MayPlay(0, 100) || !b.MayPlay(0, 101) {
			t.Fatalf("stepped back %v, round 100 %v, round 101 %v", b.SteppedBack(), b.MayPlay(0, 100), b.MayPlay(0, 101))
		}
		if errorsCount(t, b) != 1 || hooks != 1 {
			t.Fatalf("%v errors, %d hooks", errorsCount(t, b), hooks)
		}
	})
}

// One head far ahead does not raise the record, and later correct heads
// are not a step back (#903 test, case d); a head is confirmed by a later
// one that is the same or higher.
func TestBlockOrderRecordOnlyFromConfirmedHead(t *testing.T) {
	t.Parallel()

	clock := newFakeClock()
	b := newTestBlockOrder(mock.NewStateStore(), clock)
	observeHeads(b, clock, 10_000, 10_005)
	observeHeads(b, clock, 10_110) // one endpoint, 100 ahead, once
	observeHeads(b, clock, 10_015)
	if rec, _ := b.Highest(); rec != 10_005 {
		t.Fatalf("record %d after a single far-ahead head, want 10005", rec)
	}
	observeHeads(b, clock, 10_020, 10_025)
	if b.SteppedBack() || !b.MayPlay(0, 66) || errorsCount(t, b) != 0 {
		t.Fatal("correct heads after a far-ahead one count as a step back")
	}
	if rec, _ := b.Highest(); rec != 10_020 {
		t.Fatalf("record %d, want 10020", rec)
	}
}

// The record survives a restart through the store, with the time it was
// read; the estimated block grows from it with the clock.
func TestBlockOrderRecordPersisted(t *testing.T) {
	t.Parallel()

	store := mock.NewStateStore()
	clock := newFakeClock()
	b := newTestBlockOrder(store, clock)
	observeHeads(b, clock, 20_000, 20_010)

	clock.advance(50 * time.Second)
	b2 := newTestBlockOrder(store, clock)
	rec, ok := b2.Highest()
	if !ok || rec != 20_000 {
		t.Fatalf("loaded record %d %v, want 20000", rec, ok)
	}
	// read 75 s ago at 5 s blocks
	if est, _ := b2.EstimatedBlock(); est != 20_015 {
		t.Fatalf("estimated block %d, want 20015", est)
	}
	// a head 66 below the loaded record is a step back at once
	b2.Observe(19_934)
	if !b2.SteppedBack() {
		t.Fatal("a step back below a loaded record is not seen")
	}
}

// --resync's clear removes the record only.
func TestClearHighestHeadClearsOnlyTheRecord(t *testing.T) {
	t.Parallel()

	store := mock.NewStateStore()
	clock := newFakeClock()
	b := newTestBlockOrder(store, clock)
	observeHeads(b, clock, 20_000, 20_010)
	if err := store.Put("other", "kept"); err != nil {
		t.Fatal(err)
	}
	if err := ClearHighestHead(store); err != nil {
		t.Fatal(err)
	}
	if _, ok := newTestBlockOrder(store, clock).Highest(); ok {
		t.Fatal("the record survived the clear")
	}
	var v string
	if err := store.Get("other", &v); err != nil || v != "kept" {
		t.Fatalf("another key: %q %v", v, err)
	}
	// clearing twice is not an error
	if err := ClearHighestHead(store); err != nil {
		t.Fatal(err)
	}
}

// A forward jump larger than max(2L, 4 x expected blocks) warns and counts
// and changes nothing; heads coming back after a step back are not a jump.
func TestBlockOrderForwardJump(t *testing.T) {
	t.Parallel()

	jumps := func(b *BlockOrder) float64 { return counter(t, b.metrics.BlockForwardJumps) }

	clock := newFakeClock()
	b := newTestBlockOrder(mock.NewStateStore(), clock)
	observeHeads(b, clock, 10_000, 10_005)
	observeHeads(b, clock, 10_005+2*boLength) // 25 s: 2L = 304 is the limit
	if jumps(b) != 0 {
		t.Fatal("a step of exactly 2L counted as a jump")
	}
	observeHeads(b, clock, 10_005+4*boLength+1)
	if jumps(b) != 1 {
		t.Fatalf("%v jumps, want 1", jumps(b))
	}
	if b.SteppedBack() || !b.MayPlay(0, 1_000) {
		t.Fatal("a forward jump changed play")
	}

	// after 10,000 s, 2,000 blocks are expected: 4 x 2000 is the limit
	clock.advance(10_000 * time.Second)
	b.Observe(10_005 + 4*boLength + 1 + 8_000)
	if jumps(b) != 1 {
		t.Fatal("a step within 4 x the expected blocks counted as a jump")
	}

	// a step back, then the head returns: no jump
	c2 := newFakeClock()
	b2 := newTestBlockOrder(mock.NewStateStore(), c2)
	observeHeads(b2, c2, 30_000, 30_005, 29_000, 29_010, 30_010)
	if jumps(b2) != 0 {
		t.Fatalf("%v jumps when the head came back after a step back", jumps(b2))
	}
}

// An inert check (no store) never stops play.
func TestInertBlockOrder(t *testing.T) {
	t.Parallel()

	b := inertBlockOrder()
	b.Observe(10_000)
	b.Observe(10_005)
	b.Observe(1)
	if b.SteppedBack() || !b.MayPlay(0, 0) {
		t.Fatal("an inert check stopped play")
	}
	if _, ok := b.Highest(); ok {
		t.Fatal("an inert check has a record")
	}
}

// The agent reads a real head only when its estimate is more than 64
// blocks below the record or a step back is unresolved; with block
// numbers that only grow it never does.
func TestBlockOrderSuspect(t *testing.T) {
	t.Parallel()

	clock := newFakeClock()
	b := newTestBlockOrder(mock.NewStateStore(), clock)
	if b.suspect(0) {
		t.Fatal("suspect without a record")
	}
	observeHeads(b, clock, 10_000, 10_005)
	for _, est := range []uint64{9_936, 10_000, 10_300} {
		if b.suspect(est) {
			t.Fatalf("estimate %d is suspect", est)
		}
	}
	if !b.suspect(9_935) {
		t.Fatal("an estimate 65 below the record is not suspect")
	}
	observeHeads(b, clock, 9_000) // step back
	if !b.suspect(10_010) {
		t.Fatal("an unresolved step back is not suspect")
	}
	if inertBlockOrder().suspect(0) {
		t.Fatal("an inert check is suspect")
	}
}
