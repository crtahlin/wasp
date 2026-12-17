// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package repeatwatch_test

import (
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/repeatwatch"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// clock is a manual clock for the tracker.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Unix(1_000_000, 0)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// observed records what the tracker hands to its histogram and dropped
// counter.
type observed struct {
	mu      sync.Mutex
	repeats []uint32
	dropped int
}

func (o *observed) observe(n uint32) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.repeats = append(o.repeats, n)
}

func (o *observed) drop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dropped++
}

func (o *observed) snapshot() ([]uint32, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]uint32(nil), o.repeats...), o.dropped
}

func newTracker(c *clock, o *observed, bound int) *repeatwatch.Tracker {
	return repeatwatch.New(repeatwatch.Options{
		Bound:          bound,
		Now:            c.Now,
		ObserveRepeats: o.observe,
		Dropped:        o.drop,
	})
}

// newSingleShard returns a tracker with one shard, for the tests of the
// sweep and the bound, whose assertions count entries over the whole
// tracker. With several shards a sweep and a bound apply per shard; see
// TestShardFillsAndDropsIndependently.
func newSingleShard(c *clock, o *observed, bound int) *repeatwatch.Tracker {
	return repeatwatch.New(repeatwatch.Options{
		Bound:          bound,
		Shards:         1,
		Now:            c.Now,
		ObserveRepeats: o.observe,
		Dropped:        o.drop,
	})
}

func key(i int) (k repeatwatch.Key) {
	binary.BigEndian.PutUint64(k[:8], uint64(i))
	return k
}

func peer(i int) swarm.Address {
	b := make([]byte, swarm.HashSize)
	binary.BigEndian.PutUint64(b, uint64(i+1))
	return swarm.NewAddress(b)
}

func TestRepeatWithinWindow(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := newTracker(c, o, 0)

	if rep, _ := tr.Observe(peer(0), key(1)); rep {
		t.Fatal("first event counted as a repeat")
	}
	c.Add(repeatwatch.DefaultWindow - time.Nanosecond)
	if rep, _ := tr.Observe(peer(0), key(1)); !rep {
		t.Fatal("second event within the window not counted as a repeat")
	}
	if rep, _ := tr.Observe(peer(0), key(2)); rep {
		t.Fatal("a different key counted as a repeat")
	}
}

// TestExpiredEntryResetInPlace checks that an expired entry that the sweep
// has not removed yet counts as new, and that its old count is observed
// before the reset.
func TestExpiredEntryResetInPlace(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := newTracker(c, o, 0)

	for range 4 { // one first occurrence and three repeats
		tr.Observe(peer(0), key(1))
	}
	// Past the window. The same key needs no new entry, so no sweep runs.
	c.Add(repeatwatch.DefaultWindow)
	if rep, _ := tr.Observe(peer(0), key(1)); rep {
		t.Fatal("an event after the window counted as a repeat")
	}
	got, _ := o.snapshot()
	if len(got) != 1 || got[0] != 3 {
		t.Fatalf("observed %v at the reset, want [3]", got)
	}
	if tr.Len() != 1 {
		t.Fatalf("tracker holds %d entries, want 1", tr.Len())
	}
	// The new window starts at the reset.
	if rep, _ := tr.Observe(peer(0), key(1)); !rep {
		t.Fatal("repeat in the new window not counted")
	}
}

// TestSweepRemovesExpired checks that the sweep deletes every expired entry
// and observes each count, and that it runs at most once per sweep interval.
func TestSweepRemovesExpired(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := newSingleShard(c, o, 0)

	tr.Observe(peer(0), key(1))
	tr.Observe(peer(0), key(1))
	tr.Observe(peer(0), key(2))

	c.Add(repeatwatch.DefaultWindow)
	tr.Observe(peer(0), key(3)) // new entry, sweep due
	got, _ := o.snapshot()
	if len(got) != 2 || got[0]+got[1] != 1 {
		t.Fatalf("sweep observed %v, want one entry with 1 repeat and one with 0", got)
	}
	if tr.Len() != 1 {
		t.Fatalf("tracker holds %d entries after the sweep, want 1", tr.Len())
	}

	// key(3) expires; the next new key sweeps it.
	c.Add(repeatwatch.DefaultWindow)
	tr.Observe(peer(0), key(4))
	if tr.Len() != 1 {
		t.Fatalf("tracker holds %d entries, want 1", tr.Len())
	}
}

// TestSweepRateLimited checks directly that a second sweep within the sweep
// interval does not run.
func TestSweepRateLimited(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := repeatwatch.New(repeatwatch.Options{
		Window:         time.Minute,
		Shards:         1,
		Now:            c.Now,
		ObserveRepeats: o.observe,
	})

	c.Add(repeatwatch.DefaultSweepInterval)
	tr.Observe(peer(0), key(1)) // sweep runs (nothing to remove)
	c.Add(time.Minute)          // key(1) expired; 60 s since the sweep
	tr.Observe(peer(0), key(2)) // sweep runs, removes key(1)
	if got, _ := o.snapshot(); len(got) != 1 {
		t.Fatalf("observed %d entries, want 1", len(got))
	}
	c.Add(time.Minute - time.Second) // key(2) not expired
	tr.Observe(peer(0), key(3))      // sweep runs, removes nothing
	c.Add(2 * time.Second)           // key(2) expired, 2 s since the sweep
	tr.Observe(peer(0), key(4))      // no sweep: key(2) stays
	if tr.Len() != 3 {
		t.Fatalf("tracker holds %d entries, want 3 (no sweep within 30 s)", tr.Len())
	}
	if got, _ := o.snapshot(); len(got) != 1 {
		t.Fatalf("observed %d entries, want 1", len(got))
	}
}

// TestBound checks that the tracker never holds more than its bound, that a
// refused event counts as dropped and that no existing entry is evicted.
func TestBound(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := newSingleShard(c, o, 4)

	for i := range 6 {
		tr.Observe(peer(0), key(i))
	}
	if tr.Len() != 4 {
		t.Fatalf("tracker holds %d entries, want the bound 4", tr.Len())
	}
	if _, dropped := o.snapshot(); dropped != 2 {
		t.Fatalf("dropped %d events, want 2", dropped)
	}
	// The first four are still tracked: their repeats count.
	for i := range 4 {
		if rep, _ := tr.Observe(peer(0), key(i)); !rep {
			t.Fatalf("entry %d was evicted to make room", i)
		}
	}
	// A dropped key is not tracked.
	if rep, _ := tr.Observe(peer(0), key(5)); rep {
		t.Fatal("a dropped event was tracked")
	}
	// Once the sweep frees room, new keys are tracked again.
	c.Add(repeatwatch.DefaultWindow)
	tr.Observe(peer(0), key(10))
	if tr.Len() != 1 {
		t.Fatalf("tracker holds %d entries after the sweep, want 1", tr.Len())
	}
}

// TestReport checks the report: its span, the maximum over all peers, the
// ranking of the five named peers, and that it starts a new span.
func TestReport(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := newTracker(c, o, 0)

	// Peers 0 to 5 each repeat six different keys once: 6 repeats each,
	// the largest single entry 1.
	for p := range 6 {
		for k := range 6 {
			tr.Observe(peer(p), key(100*p+k))
			tr.Observe(peer(p), key(100*p+k))
		}
	}
	// Peer 6 repeats one key three times: 3 repeats, outside the top five,
	// but it holds the largest single entry.
	for range 4 {
		tr.Observe(peer(6), key(999))
	}
	// Peer 7 has events and no repeat, and an extra count.
	tr.Observe(peer(7), key(5000))
	tr.AddExtra(peer(7))
	// Peer 8 has events only.
	tr.Observe(peer(8), key(6000))
	// Peer 0 gets an extra count, so it ranks first among equals.
	tr.AddExtra(peer(0))

	c.Add(repeatwatch.DefaultReportInterval - time.Second)
	if _, r := tr.Observe(peer(8), key(6001)); r != nil {
		t.Fatal("report before the interval")
	}
	c.Add(2 * time.Second)
	_, r := tr.Observe(peer(8), key(6002))
	if r == nil {
		t.Fatal("no report after the interval")
	}
	if r.Span != repeatwatch.DefaultReportInterval+time.Second {
		t.Fatalf("span %s, want %s", r.Span, repeatwatch.DefaultReportInterval+time.Second)
	}
	if r.MaxRepeats != 3 {
		t.Fatalf("max repeats %d, want 3 (held by a peer outside the top five)", r.MaxRepeats)
	}
	if r.PeersWithRepeats != 7 {
		t.Fatalf("peers with repeats %d, want 7", r.PeersWithRepeats)
	}
	if r.Events != 6*12+4+1+3 {
		t.Fatalf("events %d, want %d", r.Events, 6*12+4+1+3)
	}
	if r.PeersWithEvents != 9 {
		t.Fatalf("peers with events %d, want 9", r.PeersWithEvents)
	}
	if r.MaxEventsPerPeer != 12 {
		t.Fatalf("max events per peer %d, want 12", r.MaxEventsPerPeer)
	}
	if len(r.Top) != repeatwatch.TopPeers {
		t.Fatalf("%d peers named, want %d", len(r.Top), repeatwatch.TopPeers)
	}
	if !r.Top[0].Peer.Equal(peer(0)) || r.Top[0].Repeats != 6 || r.Top[0].Extra != 1 {
		t.Fatalf("rank 1 is %+v, want peer 0 with 6 repeats and 1 extra", r.Top[0])
	}
	for i, p := range r.Top {
		if p.Repeats != 6 {
			t.Fatalf("rank %d has %d repeats, want 6", i+1, p.Repeats)
		}
		if p.Peer.Equal(peer(6)) || p.Peer.Equal(peer(7)) || p.Peer.Equal(peer(8)) {
			t.Fatalf("rank %d is peer %s, which ranks below the top five", i+1, p.Peer)
		}
	}

	// No report within the interval after a report.
	if _, r := tr.Observe(peer(9), key(6999)); r != nil {
		t.Fatal("a report right after a report")
	}

	// A new span: nothing carried over.
	c.Add(repeatwatch.DefaultReportInterval)
	_, r = tr.Observe(peer(9), key(7000))
	if r == nil {
		t.Fatal("no second report")
	}
	if r.Span != repeatwatch.DefaultReportInterval {
		t.Fatalf("second span %s, want %s", r.Span, repeatwatch.DefaultReportInterval)
	}
	if r.MaxRepeats != 0 || r.PeersWithRepeats != 0 || len(r.Top) != 0 || r.Events != 2 || r.PeersWithEvents != 1 {
		t.Fatalf("second report carries counts over: %+v", r)
	}
}

// TestReportNamesExtraOnly checks that a peer with only an extra count is
// named, below the peers with repeats.
func TestReportNamesExtraOnly(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := newTracker(c, o, 0)
	tr.Observe(peer(0), key(1))
	tr.AddExtra(peer(0))
	tr.Observe(peer(1), key(2))
	tr.Observe(peer(1), key(2))
	c.Add(repeatwatch.DefaultReportInterval)
	_, r := tr.Observe(peer(2), key(3))
	if r == nil || len(r.Top) != 2 {
		t.Fatalf("report %+v, want two named peers", r)
	}
	if !r.Top[0].Peer.Equal(peer(1)) || !r.Top[1].Peer.Equal(peer(0)) {
		t.Fatalf("ranking %+v, want peer 1 then peer 0", r.Top)
	}
	if r.MaxRepeats != 1 || r.PeersWithRepeats != 1 {
		t.Fatalf("max %d, peers with repeats %d, want 1 and 1", r.MaxRepeats, r.PeersWithRepeats)
	}
}

// TestPeerBound checks that a peer beyond the peer bound is not counted per
// peer, while its events still count in the total.
func TestPeerBound(t *testing.T) {
	t.Parallel()

	c, o := newClock(), &observed{}
	tr := repeatwatch.New(repeatwatch.Options{PeerBound: 2, Now: c.Now, ObserveRepeats: o.observe})
	tr.Observe(peer(0), key(1))
	tr.Observe(peer(1), key(2))
	tr.Observe(peer(2), key(3))
	tr.Observe(peer(2), key(3))
	tr.AddExtra(peer(2))
	c.Add(repeatwatch.DefaultReportInterval)
	_, r := tr.Observe(peer(0), key(4))
	if r == nil {
		t.Fatal("no report")
	}
	if r.Events != 5 || r.PeersWithEvents != 2 || len(r.Top) != 0 || r.PeersWithRepeats != 0 {
		t.Fatalf("report %+v, want 5 events from 2 counted peers and nobody named", r)
	}
	if r.MaxRepeats != 1 {
		t.Fatalf("max repeats %d, want 1: the entry is tracked even when the peer is not counted", r.MaxRepeats)
	}

	// The report frees the peer places: the next span counts two new peers.
	tr.Observe(peer(3), key(5))
	tr.Observe(peer(4), key(6))
	c.Add(repeatwatch.DefaultReportInterval)
	_, r = tr.Observe(peer(3), key(7))
	if r == nil || r.PeersWithEvents != 2 {
		t.Fatalf("next report %+v, want 2 counted peers", r)
	}
}

// TestReportTieBrokenByExtra checks that of two peers with the same number
// of repeats the one with the larger extra count ranks first, whatever the
// order the map is read in. Twenty trials make a pass by chance unlikely.
func TestReportTieBrokenByExtra(t *testing.T) {
	t.Parallel()

	for trial := range 20 {
		c, o := newClock(), &observed{}
		tr := newTracker(c, o, 0)
		for p := range 2 {
			tr.Observe(peer(p), key(p))
			tr.Observe(peer(p), key(p))
		}
		tr.AddExtra(peer(trial % 2))
		c.Add(repeatwatch.DefaultReportInterval)
		_, r := tr.Observe(peer(3), key(99))
		if r == nil || len(r.Top) != 2 {
			t.Fatalf("trial %d: report %+v, want two named peers", trial, r)
		}
		if !r.Top[0].Peer.Equal(peer(trial % 2)) {
			t.Fatalf("trial %d: rank 1 is %s, want the peer with the extra count %s", trial, r.Top[0].Peer, peer(trial%2))
		}
	}
}

// TestConcurrentObserve runs many goroutines against one tracker, with
// reports taken concurrently, under -race. Each goroutine sends its own keys
// twice, so every second event is a repeat, and every event is counted in
// exactly one report.
func TestConcurrentObserve(t *testing.T) {
	t.Parallel()

	const (
		workers = 16
		keys    = 500
	)
	c, o := newClock(), &observed{}
	// A long window keeps every second event a repeat; a short report
	// interval makes reports happen while the workers run.
	tr := repeatwatch.New(repeatwatch.Options{
		Window:         time.Hour,
		ReportInterval: time.Second,
		Now:            c.Now,
		ObserveRepeats: o.observe,
		Dropped:        o.drop,
	})

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		repeats int
		events  uint64
		reports int
	)
	collect := func(r *repeatwatch.Report) {
		if r == nil {
			return
		}
		mu.Lock()
		events += r.Events
		reports++
		mu.Unlock()
	}
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := 0
			for i := range keys {
				k := key(w*keys + i)
				for range 2 {
					rep, r := tr.Observe(peer(w), k)
					if rep {
						n++
					}
					collect(r)
					tr.AddExtra(peer(w))
				}
				if i%100 == 0 {
					c.Add(time.Second)
				}
			}
			mu.Lock()
			repeats += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	c.Add(time.Second)
	_, r := tr.Observe(peer(workers), key(1<<30))
	collect(r)

	if repeats != workers*keys {
		t.Fatalf("%d repeats, want %d", repeats, workers*keys)
	}
	if reports < 2 {
		t.Fatalf("%d reports, want several taken while the workers ran", reports)
	}
	if want := uint64(workers*keys*2 + 1); events != want {
		t.Fatalf("reports counted %d events, want %d (each exactly once)", events, want)
	}
}
