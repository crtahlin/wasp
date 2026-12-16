// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pullsync

import (
	"encoding/binary"
	"time"

	"github.com/ethersphere/bee/v2/pkg/repeatwatch"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Range repeat counting (wasp #967). It only counts and logs: no result is
// used to decide what the handler answers.

// newRangeTracker returns the tracker of repeated range requests, feeding
// the given metrics.
func newRangeTracker(m metrics, now func() time.Time) *repeatwatch.Tracker {
	return repeatwatch.New(repeatwatch.Options{
		Now:            now,
		ObserveRepeats: func(n uint32) { m.RangeRepeatsPerRange.Observe(float64(n)) },
		Dropped:        m.RangeTrackerDropped.Inc,
	})
}

// rangeKey builds the tracker key: 16 bytes of the peer overlay, the start
// and the bin.
func rangeKey(peer swarm.Address, bin uint8, start uint64) (k repeatwatch.Key) {
	copy(k[0:16], peer.Bytes())
	binary.BigEndian.PutUint64(k[16:24], start)
	k[24] = bin
	return k
}

// trackRange counts a request that repeats one of the same peer for the same
// bin and start within the window, and logs the report when it is due.
func (s *Syncer) trackRange(peer swarm.Address, bin uint8, start uint64) {
	t := s.ranges
	if t == nil {
		return
	}
	repeat, r := t.Observe(peer, rangeKey(peer, bin, start))
	if repeat {
		s.metrics.RequestsSameRange.Inc()
	}
	if r != nil {
		s.logRangeReport(r)
	}
}

// logRangeReport writes the report of one span: a summary line whenever the
// span had a request, then one line for each of the peers with the most
// same-range repeats. It runs after the tracker lock is released.
func (s *Syncer) logRangeReport(r *repeatwatch.Report) {
	// The request that triggers a report is counted in the span that ends,
	// so Events is at least 1 here and this guard is not reached today. It
	// keeps "a span with no requests writes nothing" true should the report
	// ever be triggered another way.
	if r.Events == 0 {
		return
	}
	s.logger.Info("pullsync range repeat window summary",
		"max_repeats_per_peer_range", r.MaxRepeats,
		"peers_with_repeats", r.PeersWithRepeats,
		"max_requests_per_peer", r.MaxEventsPerPeer,
		"requests", r.Events,
		"peers_with_requests", r.PeersWithEvents,
		"span", r.Span,
	)
	for i, p := range r.Top {
		s.logger.Info("pullsync peer repeats range requests",
			"rank", i+1,
			"peer_address", p.Peer,
			"range_repeats", p.Repeats,
			"requests", p.Events,
			"span", r.Span,
		)
	}
}
