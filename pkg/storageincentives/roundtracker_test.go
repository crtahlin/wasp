// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	dto "github.com/prometheus/client_model/go"
)

// fakeContracts answers currentRound(), the phase functions and
// PriceOracle's currentRound() per block for a deployment with a given
// round length and origin, as one endpoint. other is a second endpoint;
// nil means there is none.
type fakeContracts struct {
	mu           sync.Mutex
	length       uint64
	origin       uint64
	oracleLength uint64 // 0: the same as length
	head         uint64
	// wrongOnce: the next RoundAt on this endpoint answers this round
	wrongOnce *uint64
	// fail makes a read fail
	fail func(method string, block uint64) error
	// block makes every read wait for its context
	block bool
	// gate, when set, holds every read until it is closed
	gate  chan struct{}
	other *fakeContracts
	reads int
	heads int
}

var errReadFailed = errors.New("no answer")

func (f *fakeContracts) Head(context.Context) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heads++
	return f.head, nil
}

func (f *fakeContracts) setHead(h uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = h
}

func (f *fakeContracts) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *fakeContracts) start(ctx context.Context, method string, block uint64) error {
	f.mu.Lock()
	f.reads++
	blocking, fail, gate := f.block, f.fail, f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if blocking {
		<-ctx.Done()
		return ctx.Err()
	}
	if fail != nil {
		return fail(method, block)
	}
	return nil
}

func roundOf(block, origin, length uint64) uint64 {
	if block < origin {
		return 0
	}
	return (block - origin) / length
}

func (f *fakeContracts) RoundAt(ctx context.Context, block uint64, elsewhere bool) (uint64, error) {
	if elsewhere {
		if f.other == nil {
			return 0, transaction.ErrNoOtherEndpoint
		}
		return f.other.RoundAt(ctx, block, false)
	}
	if err := f.start(ctx, "round", block); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wrongOnce != nil {
		r := *f.wrongOnce
		f.wrongOnce = nil
		return r, nil
	}
	return roundOf(block, f.origin, f.length), nil
}

func (f *fakeContracts) OracleRoundAt(ctx context.Context, block uint64, elsewhere bool) (uint64, error) {
	if elsewhere {
		if f.other == nil {
			return 0, transaction.ErrNoOtherEndpoint
		}
		return f.other.OracleRoundAt(ctx, block, false)
	}
	if err := f.start(ctx, "oracle", block); err != nil {
		return 0, err
	}
	l := f.oracleLength
	if l == 0 {
		l = f.length
	}
	return roundOf(block, f.origin, l), nil
}

func (f *fakeContracts) PhaseAt(ctx context.Context, p redistribution.Phase, block uint64, elsewhere bool) (bool, error) {
	if elsewhere {
		if f.other == nil {
			return false, transaction.ErrNoOtherEndpoint
		}
		return f.other.PhaseAt(ctx, p, block, false)
	}
	if err := f.start(ctx, "phase", block); err != nil {
		return false, err
	}
	_, ph := phaseOf(block-f.origin, f.length)
	switch p {
	case redistribution.PhaseCommit:
		return ph == commit, nil
	case redistribution.PhaseReveal:
		return ph == reveal, nil
	default:
		return ph == claim, nil
	}
}

func newTracker(f *fakeContracts, o RoundTrackerOptions) *RoundTracker {
	o.Reader = f
	o.Head = f.Head
	if o.BlockTime == nil {
		o.BlockTime = func() time.Duration { return time.Second }
	}
	if o.PhaseCheckBlocks == 0 {
		o.PhaseCheckBlocks = 1
	}
	o.Logger = log.Noop
	return NewRoundTracker(o)
}

func counter(t *testing.T, c interface{ Write(*dto.Metric) error }) float64 {
	t.Helper()
	var d dto.Metric
	if err := c.Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetCounter().GetValue()
}

func (tr *RoundTracker) mismatches(t *testing.T) float64 {
	t.Helper()
	return counter(t, tr.metrics.RoundStructureMismatch)
}

func (tr *RoundTracker) failures(t *testing.T) float64 {
	t.Helper()
	return counter(t, tr.metrics.RoundCheckFailures)
}

// TestPinAgrees: with the contract's own length the pin agrees, confirms
// the length at the head it read, and the node plays. It reads one head
// and five values: the round at the head, both contracts at B - 1 and B.
func TestPinAgrees(t *testing.T) {
	t.Parallel()

	f := &fakeContracts{length: 152, head: 10*152 + 3}
	var confirmed uint64
	tr := newTracker(f, RoundTrackerOptions{Length: 152, OnConfirmed: func(b uint64) { confirmed = b }})
	if src, _ := tr.Source(); src != RoundSourceUnconfirmed {
		t.Fatalf("source before any check %s", src)
	}
	tr.Pin(t.Context(), 0, 10)
	if !tr.MayPlay(0, 10) || tr.mismatches(t) != 0 || tr.failures(t) != 0 {
		t.Fatalf("may play %v, mismatches %v, failures %v", tr.MayPlay(0, 10), tr.mismatches(t), tr.failures(t))
	}
	if src, at := tr.Source(); src != RoundSourceStated || at != f.head || confirmed != f.head {
		t.Fatalf("source %s at %d, confirmed %d; want stated at %d", src, at, confirmed, f.head)
	}
	if n := f.readCount(); n != 5 {
		t.Fatalf("%d reads, want 5", n)
	}
}

// TestPinWindow: the boundary must be within 64 blocks of the real head;
// further below, the pin counts as a failed read, not a disagreement, and
// the node plays on.
func TestPinWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		offset uint64 // head - B
		failed bool
	}{
		{63, false}, // B - 1 is 64 below the head
		{64, true},
	} {
		f := &fakeContracts{length: 152, head: 10*152 + tc.offset}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 10)
		if got := tr.failures(t) == 1; got != tc.failed {
			t.Errorf("head B+%d: failed %v, want %v", tc.offset, got, tc.failed)
		}
		if tr.mismatches(t) != 0 || !tr.MayPlay(0, 10) {
			t.Errorf("head B+%d: a window miss stopped play", tc.offset)
		}
		if tc.failed && f.readCount() != 0 {
			t.Errorf("head B+%d: %d reads outside the window", tc.offset, f.readCount())
		}
	}
}

// TestPinAgainstOtherDeployments: a stated 152 against contracts of 76
// and 380 blocks, of 152 blocks starting at block 5, and a PriceOracle
// that changes round elsewhere: each pin disagrees, the round is not
// played, and the next one is (one disagreement, one endpoint).
func TestPinAgainstOtherDeployments(t *testing.T) {
	t.Parallel()

	for _, f := range []*fakeContracts{
		{length: 76},
		{length: 380},
		{length: 152, origin: 5},
		{length: 152, oracleLength: 151},
	} {
		name := fmt.Sprintf("length %d origin %d oracle %d", f.length, f.origin, f.oracleLength)
		f.head = 1000*152 + 2
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 1000)
		if tr.MayPlay(0, 1000) || tr.mismatches(t) != 1 {
			t.Errorf("%s: may play %v, mismatches %v; want a disagreement", name, tr.MayPlay(0, 1000), tr.mismatches(t))
		}
		if !tr.MayPlay(0, 1001) || tr.Stopped() {
			t.Errorf("%s: one unconfirmed disagreement stopped play", name)
		}
	}
}

// TestFailedReadKeepsPlay: a read that does not answer keeps today's
// behaviour (spec section 5.4): the node plays on its length.
func TestFailedReadKeepsPlay(t *testing.T) {
	t.Parallel()

	f := &fakeContracts{length: 152, head: 10*152 + 1, fail: func(string, uint64) error { return errReadFailed }}
	tr := newTracker(f, RoundTrackerOptions{Length: 152})
	tr.Pin(t.Context(), 0, 10)
	tr.Pin(t.Context(), 0, 10)
	if !tr.MayPlay(0, 10) || tr.Stopped() || tr.mismatches(t) != 0 || tr.failures(t) != 2 {
		t.Fatalf("may play %v stopped %v mismatches %v failures %v", tr.MayPlay(0, 10), tr.Stopped(), tr.mismatches(t), tr.failures(t))
	}
	if err := tr.CheckAtStart(t.Context()); err != nil {
		t.Fatalf("a failed read refused the start: %v", err)
	}
}

// TestDisagreementOneFailedReadStillDisagrees: a disagreeing answer counts
// even when another read of the same check fails.
func TestDisagreementOneFailedReadStillDisagrees(t *testing.T) {
	t.Parallel()

	f := &fakeContracts{length: 76, head: 1000*152 + 2, fail: func(m string, _ uint64) error {
		if m == "oracle" {
			return errReadFailed
		}
		return nil
	}}
	tr := newTracker(f, RoundTrackerOptions{Length: 152})
	tr.Pin(t.Context(), 0, 1000)
	if tr.MayPlay(0, 1000) {
		t.Fatal("played a round whose pin disagreed")
	}
}

// TestConfirmation (spec section 1, "confirmed"): one disagreement from
// one endpoint stops only that round; the same disagreement at the next
// pin, or the same answer from a second endpoint, stops play for the run;
// a second endpoint that agrees keeps play going.
func TestConfirmation(t *testing.T) {
	t.Parallel()

	t.Run("at the next check", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, head: 1000*152 + 2}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 1000)
		if tr.Stopped() {
			t.Fatal("stopped on the first disagreement")
		}
		f.setHead(1001*152 + 2)
		tr.Pin(t.Context(), 0, 1001)
		if !tr.Stopped() || tr.MayPlay(0, 1002) {
			t.Fatal("the same disagreement at the next pin did not stop play")
		}
	})

	t.Run("an agreeing check between", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 152, head: 1000*152 + 2}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		wrong := uint64(7)
		f.wrongOnce = &wrong
		tr.Pin(t.Context(), 0, 1000)
		f.setHead(1001*152 + 2)
		tr.Pin(t.Context(), 0, 1001)
		wrong2 := uint64(7)
		f.wrongOnce = &wrong2
		f.setHead(1002*152 + 2)
		tr.Pin(t.Context(), 0, 1002)
		if tr.Stopped() || !tr.MayPlay(0, 1003) || tr.MayPlay(0, 1002) || !tr.MayPlay(0, 1001) {
			t.Fatal("two disagreements with an agreement between were taken as confirmed")
		}
	})

	t.Run("by a second endpoint", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, head: 1000*152 + 2, other: &fakeContracts{length: 76}}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 1000)
		if !tr.Stopped() {
			t.Fatal("the same answer from a second endpoint did not stop play")
		}
	})

	t.Run("a second endpoint agrees", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, head: 1000*152 + 2, other: &fakeContracts{length: 152}}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 1000)
		f.setHead(1001*152 + 2)
		tr.Pin(t.Context(), 0, 1001)
		if tr.Stopped() || !tr.MayPlay(0, 1002) {
			t.Fatal("play stopped although a second endpoint agreed with the length")
		}
		if tr.MayPlay(0, 1000) {
			t.Fatal("the round of the disagreement was played")
		}
	})

	t.Run("a second endpoint could not be asked, then agrees", func(t *testing.T) {
		t.Parallel()
		other := &fakeContracts{length: 152, fail: func(string, uint64) error { return errReadFailed }}
		f := &fakeContracts{length: 76, head: 1000*152 + 2, other: other}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 1000)
		other.mu.Lock()
		other.fail = nil
		other.mu.Unlock()
		f.setHead(1001*152 + 2)
		tr.Pin(t.Context(), 0, 1001)
		if tr.Stopped() || !tr.MayPlay(0, 1002) {
			t.Fatal("play stopped for the run although the second endpoint agreed at the second disagreement")
		}
	})

	t.Run("a second endpoint agreed, then cannot be asked", func(t *testing.T) {
		t.Parallel()
		other := &fakeContracts{length: 152}
		f := &fakeContracts{length: 76, head: 1000*152 + 2, other: other}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.Pin(t.Context(), 0, 1000)
		other.fail = func(string, uint64) error { return errReadFailed }
		f.setHead(1001*152 + 2)
		tr.Pin(t.Context(), 0, 1001)
		if tr.Stopped() {
			t.Fatal("the active endpoint alone confirmed a disagreement the second endpoint had contradicted")
		}
	})
}

// TestCheckAtStart: the start is refused only after a second disagreeing
// read, and the error names the length, the head, the contract's round,
// auto, and an owed reveal.
func TestCheckAtStart(t *testing.T) {
	t.Parallel()

	owed := func() (uint64, uint64, bool) { return 999, 999*152 + 75, true }

	t.Run("agrees", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 152, head: 1000*152 + 40}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		if err := tr.CheckAtStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		if src, at := tr.Source(); src != RoundSourceStated || at != f.head {
			t.Fatalf("source %s at %d", src, at)
		}
	})

	t.Run("disagrees twice, one endpoint", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 76, head: 1000*152 + 40}
			tr := newTracker(f, RoundTrackerOptions{Length: 152, OwedAtStart: owed})
			go func() {
				time.Sleep(1500 * time.Millisecond)
				f.setHead(1000*152 + 41)
			}()
			err := tr.CheckAtStart(t.Context())
			if !errors.Is(err, ErrRoundStructure) {
				t.Fatalf("got %v, want a refusal", err)
			}
			for _, want := range []string{"152-block rounds", fmt.Sprint(1000*152 + 40), "answered 2000", "auto", "owed for round 999", fmt.Sprint(999*152 + 75)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	})

	t.Run("disagrees once, then agrees at the next head", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 152, head: 1000*152 + 40}
			wrong := uint64(5)
			f.wrongOnce = &wrong
			tr := newTracker(f, RoundTrackerOptions{Length: 152})
			go func() {
				time.Sleep(1500 * time.Millisecond)
				f.setHead(1000*152 + 41)
			}()
			if err := tr.CheckAtStart(t.Context()); err != nil {
				t.Fatalf("one bad answer refused the start: %v", err)
			}
		})
	})

	t.Run("the second endpoint agrees", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, head: 1000*152 + 40, other: &fakeContracts{length: 152}}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		if err := tr.CheckAtStart(t.Context()); err != nil {
			t.Fatalf("refused although the second endpoint agrees: %v", err)
		}
	})

	t.Run("the second endpoint disagrees too", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 76, head: 1000*152 + 40, other: &fakeContracts{length: 76}}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		if err := tr.CheckAtStart(t.Context()); !errors.Is(err, ErrRoundStructure) {
			t.Fatalf("got %v, want a refusal", err)
		}
	})

	t.Run("no second head", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 76, head: 1000*152 + 40}
			tr := newTracker(f, RoundTrackerOptions{Length: 152})
			if err := tr.CheckAtStart(t.Context()); err != nil {
				t.Fatalf("a second read that could not be made refused the start: %v", err)
			}
		})
	})
}

// learn feeds the tracker real heads every 10 blocks from block from to
// block to, one LearnTick each.
func learn(t *testing.T, tr *RoundTracker, f *fakeContracts, from, to uint64) {
	t.Helper()
	for h := from; h <= to; h += 10 {
		f.setHead(h)
		tr.LearnTick(t.Context())
	}
}

// TestAutoLearnsAfterTwoPins: with auto the node does not play until two
// pins of consecutive rounds agree; then the length is learned and in use.
func TestAutoLearnsAfterTwoPins(t *testing.T) {
	t.Parallel()

	f := &fakeContracts{length: 76}
	var learned uint64
	tr := newTracker(f, RoundTrackerOptions{Auto: true, OnLearned: func(l uint64) { learned = l }})
	if tr.Length() != 0 || tr.MayPlay(0, 10) {
		t.Fatal("auto plays before it knows the length")
	}
	// the first change, round 9 to 10 at block 760
	learn(t, tr, f, 745, 765)
	if tr.Length() != 0 || tr.MayPlay(0, 10) {
		t.Fatal("learned from one pin")
	}
	before := f.readCount()
	learn(t, tr, f, 775, 845) // the second, round 10 to 11 at block 836
	if tr.Length() != 76 || learned != 76 {
		t.Fatalf("length %d, learned %d, want 76", tr.Length(), learned)
	}
	if src, _ := tr.Source(); src != RoundSourceLearned || !tr.MayPlay(0, 11) {
		t.Fatalf("source %s, may play %v", src, tr.MayPlay(0, 11))
	}
	// 8 heads, a halving of a 10-block interval (at most 4 reads) and 2
	// PriceOracle reads
	if n := f.readCount() - before; n > 8+4+2 {
		t.Fatalf("%d reads for the second pin", n)
	}
}

// TestAutoPinWithinTheWindow: two heads more than 64 blocks apart: the
// search starts 64 below the newer head and takes at most 6 halvings; a
// change further below is not pinned.
func TestAutoPinWithinTheWindow(t *testing.T) {
	t.Parallel()

	f := &fakeContracts{length: 76}
	tr := newTracker(f, RoundTrackerOptions{Auto: true})
	f.setHead(700)
	tr.LearnTick(t.Context())
	f.setHead(800) // round 10 starts at 760, within 64 of 800
	before := f.readCount()
	tr.LearnTick(t.Context())
	if n := f.readCount() - before; n > 1+1+6+2 {
		t.Fatalf("%d reads to pin within the window, want at most 10", n)
	}
	tr.mu.Lock()
	pinned := tr.firstPin
	tr.mu.Unlock()
	if !pinned.ok || pinned.boundary != 760 {
		t.Fatalf("pinned %+v, want block 760", pinned)
	}

	g := &fakeContracts{length: 76}
	tr2 := newTracker(g, RoundTrackerOptions{Auto: true})
	g.setHead(700)
	tr2.LearnTick(t.Context())
	g.setHead(830) // 760 is 70 below
	tr2.LearnTick(t.Context())
	tr2.mu.Lock()
	pinned = tr2.firstPin
	tr2.mu.Unlock()
	if pinned.ok || tr2.failures(t) != 1 {
		t.Fatalf("pinned %+v, failures %v; want no pin and one failed read", pinned, tr2.failures(t))
	}
}

// TestAutoDoesNotLearn: rounds that do not start at block 0, and a
// PriceOracle that changes round elsewhere, are not learned; a learned
// length that a block count does not fit stops play.
func TestAutoDoesNotLearn(t *testing.T) {
	t.Parallel()

	for _, f := range []*fakeContracts{{length: 76, origin: 5}, {length: 76, oracleLength: 77}} {
		tr := newTracker(f, RoundTrackerOptions{Auto: true})
		learn(t, tr, f, 745, 1000)
		if tr.Length() != 0 || tr.mismatches(t) == 0 {
			t.Errorf("origin %d oracle %d: length %d mismatches %v", f.origin, f.oracleLength, tr.Length(), tr.mismatches(t))
		}
	}

	// rounds of 76 blocks from block 2: round 1 starts at 78 and round 2
	// at 154. Each boundary is a multiple of its round (78 / 1, 154 / 2),
	// so only the distance between the two pins, 76 against 77, shows
	// that rounds do not start at block 0
	{
		f := &fakeContracts{length: 76, origin: 2}
		tr := newTracker(f, RoundTrackerOptions{Auto: true})
		learn(t, tr, f, 60, 170)
		if tr.Length() != 0 || tr.mismatches(t) != 1 {
			t.Errorf("origin 2, rounds 1 and 2: length %d mismatches %v, want none learned and one mismatch", tr.Length(), tr.mismatches(t))
		}
	}

	f := &fakeContracts{length: 76}
	tr := newTracker(f, RoundTrackerOptions{Auto: true, Validate: func(l uint64) error { return ValidateRoundCounts(l, 5, 20) }})
	learn(t, tr, f, 745, 845)
	if tr.Length() != 0 || !tr.Stopped() || tr.MayPlay(0, 11) {
		t.Fatalf("length %d stopped %v: a learned length that a count does not fit was used", tr.Length(), tr.Stopped())
	}
}

// TestPhaseSplit: the reveal and the claim phase start where the length
// puts them; a contract with another length disagrees and the round is
// not played; the read waits for a real head at or past the boundary.
func TestPhaseSplit(t *testing.T) {
	t.Parallel()

	t.Run("agrees", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 152, head: 10*152 + 38}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.PhaseSplit(t.Context(), 0, 10, reveal)
		f.setHead(10*152 + 76)
		tr.PhaseSplit(t.Context(), 0, 10, claim)
		if !tr.MayPlay(0, 10) || !tr.ClaimAllowed(0, 10) || tr.mismatches(t) != 0 || tr.failures(t) != 0 {
			t.Fatalf("may play %v mismatches %v failures %v", tr.MayPlay(0, 10), tr.mismatches(t), tr.failures(t))
		}
	})

	t.Run("a length not divisible by 4", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 150, head: 10*150 + 75}
		tr := newTracker(f, RoundTrackerOptions{Length: 150})
		tr.PhaseSplit(t.Context(), 0, 10, claim)
		if tr.mismatches(t) != 0 || !tr.ClaimAllowed(0, 10) {
			t.Fatal("the claim phase of 150-block rounds is not at block 75")
		}
	})

	t.Run("disagrees", func(t *testing.T) {
		t.Parallel()
		f := &fakeContracts{length: 160, head: 10*152 + 38}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		tr.PhaseSplit(t.Context(), 0, 10, reveal)
		if tr.MayPlay(0, 10) || tr.ClaimAllowed(0, 10) || tr.mismatches(t) != 1 {
			t.Fatal("a disagreeing phase split before the reveal did not stop the claim")
		}
	})

	t.Run("waits for a head at the boundary", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeContracts{length: 152, head: 10*152 + 36}
			tr := newTracker(f, RoundTrackerOptions{Length: 152})
			done := make(chan struct{})
			go func() {
				tr.PhaseSplit(t.Context(), 0, 10, reveal)
				close(done)
			}()
			time.Sleep(3 * time.Second)
			synctest.Wait()
			if f.readCount() != 0 {
				t.Fatal("read below the boundary")
			}
			f.setHead(10*152 + 38)
			<-done
			if src, at := tr.Source(); src != RoundSourceStated || at != 10*152+38 {
				t.Fatalf("source %s at %d", src, at)
			}
		})
	})
}

// TestClaimNotHeldBackByAPendingRead: a phase-split read that has not
// answered when the claim is ready does not hold it back, and counts as
// failed once.
func TestClaimNotHeldBackByAPendingRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := &fakeContracts{length: 152, head: 10*152 + 80, block: true}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			tr.PhaseSplit(ctx, 0, 10, claim)
			close(done)
		}()
		synctest.Wait()
		if !tr.ClaimAllowed(0, 10) {
			t.Fatal("a pending read held back the claim")
		}
		cancel()
		<-done
		if tr.failures(t) != 1 {
			t.Fatalf("failures %v, want 1", tr.failures(t))
		}
	})
}

// TestChecksEndWithTheirContext: a pin and a phase split whose reads do
// not answer, or that wait for a real head at the boundary, return as soon
// as their context ends.
func TestChecksEndWithTheirContext(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		head  uint64
		block bool
	}{
		{"reads that do not answer", 10*152 + 40, true},
		{"waiting for a head", 10*152 - 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeContracts{length: 152, head: tc.head, block: tc.block}
				tr := newTracker(f, RoundTrackerOptions{Length: 152})
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					var wg sync.WaitGroup
					wg.Go(func() { tr.Pin(ctx, 0, 10) })
					wg.Go(func() { tr.PhaseSplit(ctx, 0, 10, reveal) })
					wg.Wait()
					close(done)
				}()
				time.Sleep(2 * time.Second)
				synctest.Wait()
				cancel()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatal("the checks did not end with their context")
				}
			})
		})
	}
}

// TestPhaseSplitEndsWithItsPhase: a phase split that finds no real head
// between the phase start and its end counts as failed and reads nothing.
func TestPhaseSplitEndsWithItsPhase(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := &fakeContracts{length: 152, head: 10*152 + 30}
		tr := newTracker(f, RoundTrackerOptions{Length: 152})
		done := make(chan struct{})
		go func() {
			tr.PhaseSplit(t.Context(), 0, 10, reveal)
			close(done)
		}()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		f.setHead(10*152 + 76) // the claim phase: the reveal phase ended unseen
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the phase split outlived its phase")
		}
		if f.readCount() != 0 || tr.failures(t) != 1 || !tr.ClaimAllowed(0, 10) {
			t.Fatalf("reads %d failures %v", f.readCount(), tr.failures(t))
		}
	})
}

// TestTrackerWithoutChecks: a tracker with no reader plays its stated
// length as before #903.
func TestTrackerWithoutChecks(t *testing.T) {
	t.Parallel()

	tr := StatedRoundTracker(152, nil)
	tr.Pin(t.Context(), 0, 5)
	tr.PhaseSplit(t.Context(), 0, 5, claim)
	if err := tr.CheckAtStart(t.Context()); err != nil || tr.Length() != 152 || !tr.MayPlay(0, 5) || !tr.ClaimAllowed(0, 5) {
		t.Fatal("a tracker without checks does not play its length")
	}
}
