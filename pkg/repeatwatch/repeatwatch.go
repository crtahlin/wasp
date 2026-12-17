// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package repeatwatch counts repeats of the same event from the same peer
// within a fixed window, in maps with a hard bound, and collects per-peer
// counts for a rate-limited report. It only counts: nothing it returns is
// meant to change what a protocol handler answers (wasp #967).
//
// The entries are split into shards by key, each with its own lock, map,
// bound and sweep, so that concurrent handlers rarely wait for each other.
// The per-peer counts are split into shards by peer, with one bound over
// all of them.
package repeatwatch

import (
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// DefaultWindow is how long after its first occurrence an event counts
	// as a repeat. It matches pushsync's skiplistDur.
	DefaultWindow = 5 * time.Minute
	// DefaultSweepInterval is the shortest time between two sweeps of one
	// shard.
	DefaultSweepInterval = 30 * time.Second
	// DefaultBound is the most entries a tracker holds, over all shards.
	DefaultBound = 65536
	// DefaultShards is the number of shards. Each holds Bound / Shards
	// entries.
	DefaultShards = 16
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
	// Bound is the most entries over all shards; each shard holds
	// Bound / Shards (at least one).
	Bound     int
	Shards    int
	PeerBound int
	// Now is the clock. Tests inject one; nil means time.Now.
	Now func() time.Time
	// ObserveRepeats receives the repeat count of every entry when it
	// leaves the tracker, or is reset in place after its window.
	ObserveRepeats func(repeats uint32)
	// Dropped is called for an event that could not be tracked because
	// its shard was full.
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

// entryShard holds the entries of the keys that hash to it.
type entryShard struct {
	mu         sync.Mutex
	entries    map[Key]entry
	lastSweep  int64
	maxRepeats uint32
}

// peerShard holds the per-peer counts of the peers that hash to it.
type peerShard struct {
	mu    sync.Mutex
	peers map[[swarm.HashSize]byte]peerCounts
}

// Tracker counts repeats. It is safe for concurrent use.
type Tracker struct {
	o          Options
	shardBound int
	seed       maphash.Seed

	entries []entryShard
	peers   []peerShard

	// peerCount is the number of peers over all peer shards, held at or
	// below PeerBound.
	peerCount  atomic.Int64
	events     atomic.Uint64
	lastReport atomic.Int64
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
	if o.Shards <= 0 {
		o.Shards = DefaultShards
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
	t := &Tracker{
		o:          o,
		shardBound: max(1, o.Bound/o.Shards),
		seed:       maphash.MakeSeed(),
		entries:    make([]entryShard, o.Shards),
		peers:      make([]peerShard, o.Shards),
	}
	for i := range t.entries {
		t.entries[i].entries = make(map[Key]entry)
		t.entries[i].lastSweep = now
		t.peers[i].peers = make(map[[swarm.HashSize]byte]peerCounts)
	}
	t.lastReport.Store(now)
	return t
}

func peerKey(peer swarm.Address) (k [swarm.HashSize]byte) {
	copy(k[:], peer.Bytes())
	return k
}

func (t *Tracker) entryShard(k *Key) *entryShard {
	return &t.entries[maphash.Bytes(t.seed, k[:])%uint64(len(t.entries))]
}

func (t *Tracker) peerShard(pk *[swarm.HashSize]byte) *peerShard {
	return &t.peers[maphash.Bytes(t.seed, pk[:])%uint64(len(t.peers))]
}

// Observe records one event with key k from peer. It reports whether the
// event repeats one seen within the window. When the report interval has
// passed since the previous report, one caller also gets a report of the
// span, built under the shard locks and returned after they are released,
// so that the caller can log it without blocking other callers; every
// other call returns nil.
func (t *Tracker) Observe(peer swarm.Address, k Key) (repeat bool, r *Report) {
	now := t.o.Now().UnixNano()
	repeat = t.observeEntry(&k, now)

	t.events.Add(1)
	pk := peerKey(peer)
	ps := t.peerShard(&pk)
	ps.mu.Lock()
	pc, ok := ps.peers[pk]
	if ok || t.reservePeer() {
		pc.events++
		if repeat {
			pc.repeats++
		}
		ps.peers[pk] = pc
	}
	ps.mu.Unlock()

	last := t.lastReport.Load()
	if now-last >= t.o.ReportInterval.Nanoseconds() && t.lastReport.CompareAndSwap(last, now) {
		r = t.report(now, last)
	}
	return repeat, r
}

// observeEntry applies the rule per event to the entry of k in its shard.
func (t *Tracker) observeEntry(k *Key, now int64) (repeat bool) {
	s := t.entryShard(k)
	window := t.o.Window.Nanoseconds()

	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[*k]
	switch {
	case ok && now-e.first < window:
		if e.repeats < ^uint32(0) {
			e.repeats++
		}
		s.entries[*k] = e
		if e.repeats > s.maxRepeats {
			s.maxRepeats = e.repeats
		}
		return true
	case ok:
		// Expired but not swept yet: observe the old count before the
		// reset, so a peer that keeps repeating is still seen.
		t.o.ObserveRepeats(e.repeats)
		s.entries[*k] = entry{first: now}
	default:
		if now-s.lastSweep >= t.o.SweepInterval.Nanoseconds() {
			t.sweep(s, now)
		}
		if len(s.entries) >= t.shardBound {
			t.o.Dropped()
		} else {
			s.entries[*k] = entry{first: now}
		}
	}
	return false
}

// reservePeer takes a place for a new peer under the peer bound. It must be
// called with the peer's shard lock held.
func (t *Tracker) reservePeer() bool {
	if t.peerCount.Add(1) > int64(t.o.PeerBound) {
		t.peerCount.Add(-1)
		return false
	}
	return true
}

// AddExtra adds one to the peer's second count in the current report span.
// pushsync uses it for deliveries already in the reserve.
func (t *Tracker) AddExtra(peer swarm.Address) {
	pk := peerKey(peer)
	ps := t.peerShard(&pk)
	ps.mu.Lock()
	defer ps.mu.Unlock()

	pc, ok := ps.peers[pk]
	if !ok && !t.reservePeer() {
		return
	}
	pc.extra++
	ps.peers[pk] = pc
}

// Len returns the number of tracked entries over all shards.
func (t *Tracker) Len() int {
	n := 0
	for i := range t.entries {
		s := &t.entries[i]
		s.mu.Lock()
		n += len(s.entries)
		s.mu.Unlock()
	}
	return n
}

// ShardBound returns the most entries one shard holds.
func (t *Tracker) ShardBound() int { return t.shardBound }

// sweep deletes every entry of the shard older than the window and
// observes its count. It must be called with the shard lock held.
func (t *Tracker) sweep(s *entryShard, now int64) {
	window := t.o.Window.Nanoseconds()
	for k, e := range s.entries {
		if now-e.first >= window {
			t.o.ObserveRepeats(e.repeats)
			delete(s.entries, k)
		}
	}
	s.lastSweep = now
}

// report builds the report of the span from last to now and starts a new
// span. Each shard is read and cleared under its own lock, one at a time;
// an event that lands in a shard already read counts in the next span.
func (t *Tracker) report(now, last int64) *Report {
	r := &Report{
		Span:   time.Duration(now - last),
		Events: t.events.Swap(0),
	}
	for i := range t.entries {
		s := &t.entries[i]
		s.mu.Lock()
		r.MaxRepeats = max(r.MaxRepeats, s.maxRepeats)
		s.maxRepeats = 0
		s.mu.Unlock()
	}
	top := make([]PeerReport, 0, TopPeers)
	for i := range t.peers {
		ps := &t.peers[i]
		ps.mu.Lock()
		for pk, pc := range ps.peers {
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
		t.peerCount.Add(-int64(len(ps.peers)))
		clear(ps.peers)
		ps.mu.Unlock()
	}
	r.Top = top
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
