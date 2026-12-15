// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package wrapped

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"sort"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	dto "github.com/prometheus/client_model/go"
)

// The tests in this file check the block time measured over five minutes
// of headers (spec docs/experiments/block-time-smoothing/spec.md, #556).
// Their numbers in comments are the spec's "Tests" section.

// testBlock is one block of a scripted chain: produced at after the chain's
// start, with its number and its header timestamp, an offset from the start
// in whole seconds.
type testBlock struct {
	at     time.Duration
	number uint64
	stamp  time.Duration
}

// slots returns a block for every slot of length slot in [from, to), except
// the missed ones, numbered on from first. Header timestamps are whole
// seconds, as on a real chain.
func slots(first uint64, from, to, slot time.Duration, missed ...time.Duration) []testBlock {
	var blocks []testBlock
	for at := from; at < to; at += slot {
		if slices.Contains(missed, at) {
			continue
		}
		blocks = append(blocks, testBlock{at: at, number: first, stamp: at.Truncate(time.Second)})
		first++
	}
	return blocks
}

// after returns the number after the last block.
func after(blocks []testBlock) uint64 { return blocks[len(blocks)-1].number + 1 }

// scriptedChain serves the newest block produced by now and records every
// header it serves. The backend only fetches a header at a refresh, so
// served is the list of refreshes.
type scriptedChain struct {
	mu     sync.Mutex
	start  time.Time
	blocks []testBlock
	served []headerMark
}

func newScriptedChain(blocks ...[]testBlock) *scriptedChain {
	return &scriptedChain{start: time.Now(), blocks: slices.Concat(blocks...)}
}

func (c *scriptedChain) header(context.Context, *big.Int) (*types.Header, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Since(c.start)
	i := sort.Search(len(c.blocks), func(i int) bool { return c.blocks[i].at > now }) - 1
	if i < 0 {
		return nil, errors.New("no block yet")
	}
	b := c.blocks[i]
	stamp := c.start.Add(b.stamp)
	c.served = append(c.served, headerMark{number: b.number, timestamp: stamp})
	return &types.Header{Number: new(big.Int).SetUint64(b.number), Time: uint64(stamp.Unix())}, nil
}

func (c *scriptedChain) refreshes() []headerMark {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.served)
}

// drive calls BlockNumber every tick until end, the chain's clock included.
// After every call that fetched a header it calls refreshed with the
// headers served so far; after every call it calls read, if not nil, with
// the time since the start and the number BlockNumber returned.
func drive(t *testing.T, b *wrappedBackend, c *scriptedChain, end, tick time.Duration,
	refreshed func(served []headerMark), read func(at time.Duration, number uint64),
) {
	t.Helper()
	seen := 0
	for at := time.Duration(0); at <= end; at += tick {
		n, err := b.BlockNumber(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if served := c.refreshes(); len(served) > seen {
			seen = len(served)
			if refreshed != nil {
				refreshed(served)
			}
		}
		if read != nil {
			read(at, n)
		}
		time.Sleep(tick)
	}
}

// windowValue is the window value of the last refresh, read from the
// metric gauge the backend sets to it at every refresh.
func windowValue(t *testing.T, b *wrappedBackend) time.Duration {
	t.Helper()
	var m dto.Metric
	if err := b.metrics.AverageBlockTimeSeconds.Write(&m); err != nil {
		t.Fatal(err)
	}
	return time.Duration(m.GetGauge().GetValue() * float64(time.Second)).Round(time.Nanosecond)
}

// wantSpan is the span value of section 2 for the newest of served,
// computed from the test's own list of refreshes, for a sequence without
// stalls or steps back: the base is the newest earlier header at least
// 300 s older, otherwise the oldest.
func wantSpan(served []headerMark) time.Duration {
	n := served[len(served)-1]
	earlier := served[:len(served)-1]
	base := earlier[0]
	for _, m := range earlier {
		if n.timestamp.Sub(m.timestamp) >= 300*time.Second {
			base = m
		}
	}
	return n.timestamp.Sub(base.timestamp) / time.Duration(n.number-base.number)
}

// sec is a whole number of seconds.
func sec(s int) time.Duration { return time.Duration(s) * time.Second }

// fiveSecondsOneMiss is test 1's chain: 5 s blocks, the slot at 425 s
// missed, so the window from 400 s to 450 s holds 9 blocks.
func fiveSecondsOneMiss() []testBlock {
	return slots(1000, 0, sec(500), 5*time.Second, sec(425))
}

// Test 1: one missed slot moves the value by less than 2 %.
func TestSpanMissedSlotMovesLittle(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := newScriptedChain(fiveSecondsOneMiss())
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		checked := false
		drive(t, b, c, sec(450), time.Second, func(served []headerMark) {
			last := served[len(served)-1]
			if last.timestamp.Sub(c.start) != sec(450) {
				return
			}
			checked = true
			want := wantSpan(served)
			if got := b.AverageBlockTime(); got != want {
				t.Fatalf("after the missed slot: %v, want %v (the span value)", got, want)
			}
			if want != sec(300)/59 {
				t.Fatalf("span value %v, want 300 s over 59 blocks", want)
			}
			if got := b.AverageBlockTime(); got > 5100*time.Millisecond {
				t.Fatalf("after the missed slot: %v, more than 2 %% above 5 s", got)
			}
		}, nil)
		if !checked {
			t.Fatal("no refresh at 450 s")
		}
	})
}

// Test 2: the window value is kept for the estimate.
func TestSpanWindowValueKeptForEstimate(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := newScriptedChain(fiveSecondsOneMiss())
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		var anchor uint64
		drive(t, b, c, sec(500), time.Second, func(served []headerMark) {
			last := served[len(served)-1]
			if last.timestamp.Sub(c.start) != sec(450) {
				return
			}
			anchor = last.number
			if got, want := windowValue(t, b), sec(50)/9; got != want {
				t.Fatalf("window value %v, want %v", got, want)
			}
		}, func(at time.Duration, n uint64) {
			if at == sec(500) && n != anchor+9 {
				t.Fatalf("block number 50 s after the missed-slot window: %d, want %d", n, anchor+9)
			}
		})
		if anchor == 0 {
			t.Fatal("no refresh at 450 s")
		}
	})
}

// Test 3: the header calls and the block numbers returned are those of
// origin/main for a fixed sequence over 30 minutes, with missed slots and
// a stall of 120 s. The numbers were taken from origin/main at 0035efe1a.
func TestSpanHeaderCallsUnchanged(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		first := slots(1000, 0, sec(900), 5*time.Second, sec(95), sec(300), sec(305), sec(610))
		second := slots(after(first), sec(1020), sec(1800), 5*time.Second, sec(1200), sec(1500))
		c := newScriptedChain(first, second)
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		var sum uint64
		drive(t, b, c, sec(1800), time.Second, nil, func(_ time.Duration, n uint64) { sum += n })
		if got := len(c.refreshes()); got != headerCallsOnMain {
			t.Fatalf("%d header calls, origin/main makes %d", got, headerCallsOnMain)
		}
		if sum != blockNumberSumOnMain {
			t.Fatalf("block numbers returned sum to %d, on origin/main to %d", sum, blockNumberSumOnMain)
		}
	})
}

const (
	headerCallsOnMain    = 105
	blockNumberSumOnMain = 2091493
)

// Test 4: a switch from 5 s to 2 s blocks right after a refresh is
// followed as section 4 calculates.
func TestSpanFollowsSwitch(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		five := slots(1000, 0, sec(601), 5*time.Second)
		two := slots(after(five), sec(602), sec(1400), 2*time.Second)
		c := newScriptedChain(five, two)
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		checked := 0
		drive(t, b, c, sec(1400), time.Second, func(served []headerMark) {
			tau := served[len(served)-1].timestamp.Sub(c.start) - sec(600)
			if tau <= 0 {
				return
			}
			got := b.AverageBlockTime()
			if tau == sec(50) && got != 4*time.Second {
				t.Fatalf("at the first refresh after the switch: %v, want 4 s (300 s over 75 blocks)", got)
			}
			if want := wantSpan(served); got != want {
				t.Fatalf("%v after the switch: %v, want %v", tau, got, want)
			}
			if tau >= sec(350) && got != 2*time.Second {
				t.Fatalf("%v after the switch: %v, want 2 s", tau, got)
			}
			checked++
		}, nil)
		if checked < 30 {
			t.Fatalf("only %d refreshes after the switch", checked)
		}
	})
}

// Test 5: the first measurement is the first window.
func TestSpanFirstMeasurementIsFirstWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const configured = 5 * time.Second
		c := newScriptedChain(slots(1000, 0, sec(60), 4*time.Second))
		b := newTestWrappedBackendWithConfig(t, configured, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		drive(t, b, c, sec(50), time.Second, nil, nil)
		if n := len(c.refreshes()); n != 2 {
			t.Fatalf("%d refreshes, want 2", n)
		}
		got := b.AverageBlockTime()
		if got == 0 || got == configured {
			t.Fatalf("got %v, want a measurement", got)
		}
		if want := windowValue(t, b); got != want {
			t.Fatalf("got %v, want the first window's %v", got, want)
		}
	})
}

// Test 6: a stall restarts the span. 5 s blocks read every 3 blocks, a
// stall of 300 s that ends with one block, then 4 s blocks. The block time
// after the stall differs from the one before it, so the first value after
// the stall shows that it was measured from the stall's header: 4 s, not
// the 5 s kept from before (a restart after the header was added leaves
// no base and keeps 5 s).
func TestSpanStallRestarts(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		before := slots(1000, 0, sec(101), 5*time.Second)
		stall := slots(after(before), sec(400), sec(401), 5*time.Second)
		resumed := slots(after(stall), sec(404), sec(1000), 4*time.Second)
		c := newScriptedChain(before, stall, resumed)
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 3, backendmock.WithHeaderbyNumberFunc(c.header))
		var afterStall int
		drive(t, b, c, sec(1000), time.Second, func(served []headerMark) {
			last := served[len(served)-1]
			got := b.AverageBlockTime()
			if got > 6*time.Second {
				t.Fatalf("at %v: %v, above 6 s", last.timestamp.Sub(c.start), got)
			}
			switch at := last.timestamp.Sub(c.start); {
			case at == sec(400) && afterStall == 0:
				// the stall's own refresh: the last real measurement
				if got != 5*time.Second {
					t.Fatalf("at the stall's refresh: %v, want the last real 5 s", got)
				}
				afterStall = 1
			case at > sec(400) && afterStall == 1:
				if want := windowValue(t, b); got != want || got != 4*time.Second {
					t.Fatalf("first window after the stall: %v, want that window's %v, 4 s", got, want)
				}
				afterStall = 2
			}
		}, nil)
		if afterStall != 2 {
			t.Fatal("no refresh after the stall")
		}
	})
}

// Test 7: a step back restarts the span. The endpoint serves block 1100 at
// 600 s, below the 1110 it served at 550 s, and blocks of 4 s from there:
// no later value is measured against a header from before the step back,
// and the first one after it is measured from the step back's header
// (4 s, not the 5 s kept from before).
func TestSpanStepBackRestarts(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		before := slots(1000, 0, sec(600), 5*time.Second)
		back := slots(1100, sec(600), sec(1200), 4*time.Second)
		c := newScriptedChain(before, back)
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		checked := 0
		drive(t, b, c, sec(1200), time.Second, func(served []headerMark) {
			last := served[len(served)-1]
			if last.timestamp.Sub(c.start) <= sec(600) {
				return
			}
			if got := b.AverageBlockTime(); got != 4*time.Second {
				t.Fatalf("%v after the step back: %v, want 4 s from headers after it", last.timestamp.Sub(c.start)-sec(600), got)
			}
			checked++
		}, nil)
		if checked < 10 {
			t.Fatalf("only %d refreshes after the step back", checked)
		}
	})
}

// Test 8, first part: 1 s blocks read at every block, one missed slot 200 s
// before the read. The value 400 s in is 300 s over 299 blocks, from the
// header exactly 300 s back.
func TestSpanCoversFiveMinutes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := newScriptedChain(slots(1000, 0, sec(500), time.Second, sec(200)))
		b := newTestWrappedBackendWithConfig(t, time.Second, 1, backendmock.WithHeaderbyNumberFunc(c.header))
		drive(t, b, c, sec(400), time.Second, nil, nil)
		served := c.refreshes()
		if last := served[len(served)-1]; last.timestamp.Sub(c.start) != sec(400) {
			t.Fatalf("last refresh at %v, want 400 s", last.timestamp.Sub(c.start))
		}
		if got, want := b.AverageBlockTime(), sec(300)/299; got != want {
			t.Fatalf("got %v, want %v (300 s over 299 blocks)", got, want)
		}
	})
}

// Test 9: on a sub-second chain the window value at every refresh is the
// one origin/main gives, through a stall above 30 s and a step back: the
// span's restart does not touch the list of 32 headers the window value's
// sub-2-second rule reads. The values were taken from origin/main at
// 0035efe1a.
func TestSpanSubSecondWindowUnchanged(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		normal := slots(1000, 0, sec(10), 250*time.Millisecond)
		resumed := slots(after(normal), sec(45), sec(100), 250*time.Millisecond)
		back := slots(after(normal)+20, sec(100), sec(130), 250*time.Millisecond)
		c := newScriptedChain(normal, resumed, back)
		b := newTestWrappedBackendWithConfig(t, time.Second, 1, backendmock.WithHeaderbyNumberFunc(c.header))
		var got []time.Duration
		drive(t, b, c, sec(130), time.Second, func([]headerMark) {
			got = append(got, windowValue(t, b))
		}, nil)
		if !slices.Equal(got, subSecondWindowsOnMain) {
			t.Fatalf("window values\n%v\nwant origin/main's\n%v", got, subSecondWindowsOnMain)
		}
	})
}

// subSecondWindowsOnMain is origin/main's window value at each refresh of
// TestSpanSubSecondWindowUnchanged, as runs of equal values. The 1 s ones
// are the configured fallback (not measured), 30 s is the stall's capped
// window, and 2.333333333 s is the first measurement after the step back.
var subSecondWindowsOnMain = slices.Concat(
	repeat(time.Second, 2), repeat(250*time.Millisecond, 8),
	repeat(time.Second, 35), repeat(30*time.Second, 1),
	repeat(250*time.Millisecond, 25), repeat(time.Second, 1),
	repeat(2333333333*time.Nanosecond, 1), repeat(250*time.Millisecond, 26),
	repeat(time.Second, 1),
)

func repeat(d time.Duration, n int) []time.Duration { return slices.Repeat([]time.Duration{d}, n) }

// Test 7, the base rule on its own: a span mark at or above the new
// header's number is never a base. Through BlockNumber the restart on a
// step back already removes such marks, so this checks the rule directly.
func TestSpanBaseBelowNewNumber(t *testing.T) {
	t.Parallel()

	b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10)
	b.spanMarks = []headerMark{
		{number: 1000, timestamp: at(0)},
		{number: 1200, timestamp: at(100)}, // from before a step back
	}
	got, ok := b.spanValue(headerMark{number: 1060, timestamp: at(300)})
	if !ok || got != 5*time.Second {
		t.Fatalf("got %v %v, want 5 s from block 1000, not from block 1200", got, ok)
	}
	if _, ok := b.spanValue(headerMark{number: 1000, timestamp: at(300)}); ok {
		t.Fatal("measured against a span mark at the same number")
	}
}

// Test 8, second part: 1,100 refreshes within 300 s, each with a new head,
// keep exactly maxSpanMarks span marks, the newest ones. The spec says
// 0.25 s blocks; with whole-second header timestamps the backend then
// refreshes at only about 3 of 4 blocks (827 refreshes in 275 s), so 1,100
// refreshes take longer than 300 s and the span rule drops marks before
// the cap is reached. 0.1 s blocks reach 1,100 refreshes well within it.
func TestSpanMarksCapped(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const tick = 100 * time.Millisecond
		c := newScriptedChain(slots(1000, 0, sec(300), tick))
		b := newTestWrappedBackendWithConfig(t, tick, 1, backendmock.WithHeaderbyNumberFunc(c.header))
		for len(c.refreshes()) < 1100 {
			if _, err := b.BlockNumber(context.Background()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(tick)
		}
		served := c.refreshes()
		if span := served[1099].timestamp.Sub(served[0].timestamp); span >= measureSpan {
			t.Fatalf("1,100 refreshes took %v, not less than %v", span, measureSpan)
		}
		for i := 1; i < len(served); i++ {
			if served[i].number == served[i-1].number {
				t.Fatalf("refresh %d served the same head as the one before", i)
			}
		}
		b.marksMu.Lock()
		defer b.marksMu.Unlock()
		if len(b.spanMarks) != maxSpanMarks {
			t.Fatalf("%d span marks, want %d", len(b.spanMarks), maxSpanMarks)
		}
		if b.spanMarks[0].number != served[1100-maxSpanMarks].number || b.spanMarks[maxSpanMarks-1].number != served[1099].number {
			t.Fatal("the span marks kept are not the newest")
		}
	})
}

// Test 10: during a stall of 600 s, 2,000 reads of the block number add no
// span mark, while the list of 32 headers fills with the stalled head, as
// on origin/main.
func TestSpanStallAddsNoMark(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		blocks := slots(1000, 0, sec(101), 5*time.Second)
		c := newScriptedChain(blocks)
		b := newTestWrappedBackendWithConfig(t, 5*time.Second, 10, backendmock.WithHeaderbyNumberFunc(c.header))
		drive(t, b, c, sec(100), time.Second, nil, nil)
		b.marksMu.Lock()
		before := len(b.spanMarks)
		b.marksMu.Unlock()

		drive(t, b, c, 1999*300*time.Millisecond, 300*time.Millisecond, nil, nil)
		if n := len(c.refreshes()); n < 1500 {
			t.Fatalf("only %d refreshes during the stall", n)
		}
		b.marksMu.Lock()
		defer b.marksMu.Unlock()
		if len(b.spanMarks) != before {
			t.Fatalf("%d span marks after the stall, %d before", len(b.spanMarks), before)
		}
		stalled := blocks[len(blocks)-1].number
		if len(b.marks) != measureMarks {
			t.Fatalf("%d headers kept, want %d", len(b.marks), measureMarks)
		}
		for _, m := range b.marks {
			if m.number != stalled {
				t.Fatalf("kept header %d, want only the stalled head %d", m.number, stalled)
			}
		}
	})
}
