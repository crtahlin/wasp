// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pullsync

import (
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	Offered              prometheus.Counter     // number of chunks offered
	Wanted               prometheus.Counter     // number of chunks wanted
	MissingChunks        prometheus.Counter     // number of reserve get errs
	ReceivedZeroAddress  prometheus.Counter     // number of delivered chunks with invalid address
	ReceivedInvalidChunk prometheus.Counter     // number of delivered chunks with invalid address
	Delivered            prometheus.Counter     // number of chunk deliveries
	SentOffered          prometheus.Counter     // number of chunks offered
	SentWanted           prometheus.Counter     // number of chunks wanted
	Sent                 prometheus.Counter     // number of chunks sent
	DuplicateRuid        prometheus.Counter     // number of duplicate RUID requests we got
	LastReceived         *prometheus.CounterVec // last timestamp of the received chunks per bin
	Held                 prometheus.Counter     // chunks held while the batch store is stale (#583)
	RequestsReplaced     *prometheus.CounterVec // waiting requests ended because the peer asked again (#640)
	WaitingRequests      prometheus.Gauge       // requests waiting for their first chunk (#640)
	RequestsAbandoned    *prometheus.CounterVec // waiting requests ended because the requester went away (#641)
	RequestsRefused      *prometheus.CounterVec // requests refused before they were served (#643)
	RequestsUnwatched    prometheus.Counter     // requests that waited without a watcher (#641)
	StreamLimitExceeded  prometheus.Counter     // number of peers disconnected for exceeding the concurrent stream limit

	// Measurement only (#967).
	OfferedPerRequest    prometheus.Histogram // chunks offered per request, server side
	WantedPerRequest     prometheus.Histogram // chunks wanted per request, server side
	OfferBuildSeconds    prometheus.Histogram // time a request is held before its offer
	RequestsSameRange    prometheus.Counter   // requests repeating a bin and start of the same peer within the window
	RangeRepeatsPerRange prometheus.Histogram // repeats of one (peer, bin, start) entry
	RangeTrackerDropped  prometheus.Counter   // requests not tracked because the tracker was full
}

// perRequestBuckets are the buckets of the per-request chunk histograms; an
// offer holds at most a page of 250 chunks by default.
var perRequestBuckets = []float64{0, 1, 2, 5, 10, 25, 50, 100, 150, 200, 250}

// offerBuildBuckets are the buckets of offer_build_seconds. A request in a
// quiet bin waits without limit for a new chunk, which can take hours, so
// the buckets go up to a day (#967).
var offerBuildBuckets = []float64{0.001, 0.01, 0.1, 0.25, 0.5, 1, 5, 30, 60, 300, 1800, 3600, 14400, 86400}

// rangeRepeatBuckets are the buckets of the repeats-per-entry histogram,
// the same as pushsync's.
var rangeRepeatBuckets = []float64{0, 1, 2, 3, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}

func newMetrics() metrics {
	subsystem := "pullsync"

	return metrics{
		Offered: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_offered",
			Help:      "Total chunks offered.",
		}),
		Wanted: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_wanted",
			Help:      "Total chunks wanted.",
		}),
		MissingChunks: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "missing_chunks",
			Help:      "Total reserve get errors.",
		}),
		ReceivedZeroAddress: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "received_zero_address",
			Help:      "Total chunks delivered with zero address and no chunk data.",
		}),
		Held: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_held",
			Help:      "Delivered chunks held, not dropped, because their stamp names a batch not seen yet while the batch store is stale (#583).",
		}),
		ReceivedInvalidChunk: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "received_invalid_chunks",
			Help:      "Total invalid chunks delivered.",
		}),
		Delivered: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_delivered",
			Help:      "Total chunks delivered.",
		}),
		SentOffered: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_sent_offered",
			Help:      "Total chunks offered to peers.",
		}),
		SentWanted: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_sent_wanted",
			Help:      "Total chunks wanted by peers.",
		}),
		Sent: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_sent",
			Help:      "Total chunks sent.",
		}),
		DuplicateRuid: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "duplicate_ruids",
			Help:      "Total duplicate RUIDs.",
		}),
		LastReceived: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "last_received",
				Help:      `The last timestamp of the received chunks per bin.`,
			}, []string{"bin"}),
		RequestsReplaced: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "requests_replaced_total",
				Help:      "Inbound requests still waiting for their first chunk that were ended because the same peer asked again for the same bin: reason same_start (same start) or over_cap (more than two waiting for the bin). Counted by the new request. A request ended just as its offer was ready still completes, and is counted (#640).",
			}, []string{"reason"}), //nolint:goconst // the literal reads better than a shared constant
		WaitingRequests: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "waiting_requests",
			Help:      "Inbound requests currently waiting for their first chunk (#640).",
		}),
		RequestsAbandoned: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "requests_abandoned_total",
				Help:      "Inbound requests still waiting for their first chunk that were ended because the requester went away: reason reset (the requester reset the stream), disconnect (the connection ended, including connections this node closed itself by a disconnect or blocklist, and requests on streams without a read deadline, which have no watcher), eof (the requester closed its write side), error (another read error), or unexpected_data (the requester sent data before the offer, which a correct requester never does) (#641, #672).",
			}, []string{"reason"}),
		RequestsRefused: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "requests_refused_total",
				Help:      "Inbound requests refused before they were served: reason bin_out_of_range (the requested bin is negative or not below the number of bins, which a correct requester never sends) (#643).",
			}, []string{"reason"}),
		RequestsUnwatched: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "requests_unwatched_total",
			Help:      "Inbound requests that waited for their first chunk without a watcher, because the stream has no read deadline; such a request is not ended when its requester goes away (#641).",
		}),
		StreamLimitExceeded: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "stream_limit_exceeded",
			Help:      "Total peers disconnected for exceeding the concurrent stream limit.",
		}),
		OfferedPerRequest: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "offered_per_request",
			Help:      "Chunks offered per inbound request, zero included, observed when the offer is written (#967).",
			Buckets:   perRequestBuckets,
		}),
		WantedPerRequest: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "wanted_per_request",
			Help:      "Chunks the requester wanted per inbound request, including chunks no longer found; not observed for an empty offer (#967).",
			Buckets:   perRequestBuckets,
		}),
		OfferBuildSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "offer_build_seconds",
			Help:      "Wall time of building an offer, observed when it succeeds. Mostly the wait for the first chunk of the range, not CPU time: the time a request is held before its offer (#967).",
			Buckets:   offerBuildBuckets,
		}),
		RequestsSameRange: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "requests_same_range_total",
			Help:      "Inbound requests from a peer for a bin and start the same peer asked for within the last 5 minutes, finished or not; overlaps requests_replaced_total{reason=same_start} (#967).",
		}),
		RangeRepeatsPerRange: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "range_repeats_per_peer_range",
			Help:      "Repeats of one (peer, bin, start) entry within its 5-minute window, observed when the entry leaves the tracker or is reset after its window; zero included (#967).",
			Buckets:   rangeRepeatBuckets,
		}),
		RangeTrackerDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "range_tracker_dropped_total",
			Help:      "Inbound requests not tracked for repeats because the tracker was full; the range repeat histogram undercounts while this grows (#967).",
		}),
	}
}

func (s *Syncer) Metrics() []prometheus.Collector {
	return m.PrometheusCollectorsFromFields(s.metrics)
}
