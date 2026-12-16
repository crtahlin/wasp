// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package repeatwatch counts repeats of the same event from the same peer
// within a fixed window, in a map with a hard bound, and collects per-peer
// counts for a rate-limited report. It only counts: nothing it returns is
// meant to change what a protocol handler answers (wasp #967).
package repeatwatch

import (
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// DefaultWindow is how long after its first occurrence an event counts
	// as a repeat. It matches pushsync's skiplistDur.
	DefaultWindow = 5 * time.Minute
	// DefaultSweepInterval is the shortest time between two sweeps of
	// expired entries.
	DefaultSweepInterval = 30 * time.Second
	// DefaultBound is the most entries a tracker holds.
	DefaultBound = 65536
	// DefaultReportInterval is the shortest time between two reports.
	DefaultReportInterval = 10 * time.Minute
	// DefaultPeerBound is the most peers one report counts.
	DefaultPeerBound = 1024
	// TopPeers is how many peers a report names.
	TopPeers = 5
)

// Key identifies one event. Callers build it from prefixes of the peer
// overlay and of what the peer sent; unused bytes stay zero.
type Key [32]byte

// Options configures a Tracker. Zero values take the defaults above.
type Options struct {
	Window         time.Duration
	SweepInterval  time.Duration
	ReportInterval time.Duration
	Bound          int
	PeerBound      int
	// Now is the clock. Tests inject one; nil means time.Now.
	Now func() time.Time
	// ObserveRepeats receives the repeat count of every entry when it
	// leaves the tracker, or is reset in place after its window.
	ObserveRepeats func(repeats uint32)
	// Dropped is called for an event that could not be tracked because
	// the tracker was full.
	Dropped func()
}

type entry struct {
	first   int64 // Unix nanoseconds
	repeats uint32
}

type peerCounts struct {
	repeats uint64
	extra   uint64
	events  uint64
}

// PeerReport is one named peer in a Report.
type PeerReport struct {
	Peer    swarm.Address
	Repeats uint64 // repeats from this peer in the span
	Extra   uint64 // the caller's second count, see Tracker.AddExtra
	Events  uint64 // events from this peer in the span
}

// Report summarises one report span.
type Report struct {
	// Span is the time since the previous report.
	Span time.Duration
	// MaxRepeats is the highest repeat count any single entry reached in
	// the span, over all peers. It is the entry's whole count since its
	// first occurrence.
	MaxRepeats uint32
	// PeersWithRepeats is the number of counted peers with a repeat.
	PeersWithRepeats int
	// Events is the number of events in the span, from all peers.
	Events uint64
	// PeersWithEvents is the number of counted peers with an event.
	PeersWithEvents int
	// MaxEventsPerPeer is the highest event count of one counted peer.
	MaxEventsPerPeer uint64
	// Top names up to TopPeers peers with a repeat or an extra count,
	// ranked by repeats, then by the extra count.
	Top []PeerReport
}

// Tracker counts repeats. It is safe for concurrent use.
type Tracker struct {
	o Options

	mu         sync.Mutex
	entries    map[Key]entry
	lastSweep  int64
	peers      map[[swarm.HashSize]byte]peerCounts
	lastReport int64
	maxRepeats uint32
	events     uint64
}

// New returns a Tracker.
func New(o Options) *Tracker {
	if o.Window <= 0 {
		o.Window = DefaultWindow
	}
	if o.SweepInterval <= 0 {
		o.SweepInterval = DefaultSweepInterval
	}
	if o.ReportInterval <= 0 {
		o.ReportInterval = DefaultReportInterval
	}
	if o.Bound <= 0 {
		o.Bound = DefaultBound
	}
	if o.PeerBound <= 0 {
		o.PeerBound = DefaultPeerBound
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ObserveRepeats == nil {
		o.ObserveRepeats = func(uint32) {}
	}
	if o.Dropped == nil {
		o.Dropped = func() {}
	}
	now := o.Now().UnixNano()
	return &Tracker{
		o:          o,
		entries:    make(map[Key]entry),
		lastSweep:  now,
		peers:      make(map[[swarm.HashSize]byte]peerCounts),
		lastReport: now,
	}
}

func peerKey(peer swarm.Address) (k [swarm.HashSize]byte) {
	copy(k[:], peer.Bytes())
	return k
}

// Observe records one event with key k from peer. It reports whether the
// event repeats one seen within the window. When the report interval has
// passed since the previous report, it also returns a report of the span,
// built under the lock and returned after it is released, so that the
// caller can log it without blocking other callers; otherwise it returns
// nil.
func (t *Tracker) Observe(peer swarm.Address, k Key) (repeat bool, r *Report) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.o.Now().UnixNano()
	window := t.o.Window.Nanoseconds()

	t.events++
	pk := peerKey(peer)
	pc, counted := t.peers[pk]
	if !counted && len(t.peers) < t.o.PeerBound {
		counted = true
	}
	if counted {
		pc.events++
	}

	e, ok := t.entries[k]
	switch {
	case ok && now-e.first < window:
		if e.repeats < ^uint32(0) {
			e.repeats++
		}
		t.entries[k] = e
		if e.repeats > t.maxRepeats {
			t.maxRepeats = e.repeats
		}
		if counted {
			pc.repeats++
		}
		repeat = true
	case ok:
		// Expired but not swept yet: observe the old count before the
		// reset, so a peer that keeps repeating is still seen.
		t.o.ObserveRepeats(e.repeats)
		t.entries[k] = entry{first: now}
	default:
		if now-t.lastSweep >= t.o.SweepInterval.Nanoseconds() {
			t.sweep(now)
		}
		if len(t.entries) >= t.o.Bound {
			t.o.Dropped()
		} else {
			t.entries[k] = entry{first: now}
		}
	}
	if counted {
		t.peers[pk] = pc
	}

	if now-t.lastReport >= t.o.ReportInterval.Nanoseconds() {
		r = t.report(now)
	}
	return repeat, r
}

// AddExtra adds one to the peer's second count in the current report span.
// pushsync uses it for deliveries already in the reserve.
func (t *Tracker) AddExtra(peer swarm.Address) {
	t.mu.Lock()
	defer t.mu.Unlock()

	pk := peerKey(peer)
	pc, ok := t.peers[pk]
	if !ok && len(t.peers) >= t.o.PeerBound {
		return
	}
	pc.extra++
	t.peers[pk] = pc
}

// Len returns the number of tracked entries.
func (t *Tracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// sweep deletes every entry older than the window and observes its count.
// It must be called with the lock held.
func (t *Tracker) sweep(now int64) {
	window := t.o.Window.Nanoseconds()
	for k, e := range t.entries {
		if now-e.first >= window {
			t.o.ObserveRepeats(e.repeats)
			delete(t.entries, k)
		}
	}
	t.lastSweep = now
}

// report builds the report of the span ending now and starts a new span.
// It must be called with the lock held.
func (t *Tracker) report(now int64) *Report {
	r := &Report{
		Span:       time.Duration(now - t.lastReport),
		MaxRepeats: t.maxRepeats,
		Events:     t.events,
	}
	top := make([]PeerReport, 0, TopPeers)
	for pk, pc := range t.peers {
		if pc.events > 0 {
			r.PeersWithEvents++
			r.MaxEventsPerPeer = max(r.MaxEventsPerPeer, pc.events)
		}
		if pc.repeats > 0 {
			r.PeersWithRepeats++
		}
		if pc.repeats == 0 && pc.extra == 0 {
			continue
		}
		top = insertTop(top, PeerReport{Repeats: pc.repeats, Extra: pc.extra, Events: pc.events}, pk)
	}
	r.Top = top

	clear(t.peers)
	t.maxRepeats = 0
	t.events = 0
	t.lastReport = now
	return r
}

// ranksAbove reports whether a ranks above b: more repeats, then a larger
// extra count.
func ranksAbove(a, b PeerReport) bool {
	if a.Repeats != b.Repeats {
		return a.Repeats > b.Repeats
	}
	return a.Extra > b.Extra
}

// insertTop inserts p into top, kept sorted and at most TopPeers long. The
// peer address is copied only when p is kept.
func insertTop(top []PeerReport, p PeerReport, pk [swarm.HashSize]byte) []PeerReport {
	i := len(top)
	for i > 0 && ranksAbove(p, top[i-1]) {
		i--
	}
	if i >= TopPeers {
		return top
	}
	p.Peer = swarm.NewAddress(append([]byte(nil), pk[:]...))
	if len(top) < TopPeers {
		top = append(top, PeerReport{})
	}
	copy(top[i+1:], top[i:len(top)-1])
	top[i] = p
	return top
}
