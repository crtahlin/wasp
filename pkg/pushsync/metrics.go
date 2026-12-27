// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

const statusLabel = "status"

type metrics struct {
	TotalSent               prometheus.Counter
	TotalReceived           prometheus.Counter
	TotalHandlerErrors      prometheus.Counter
	TotalRequests           prometheus.Counter
	TotalSendAttempts       prometheus.Counter
	TotalFailedSendAttempts prometheus.Counter
	TotalOutgoing           prometheus.Counter
	TotalOutgoingErrors     prometheus.Counter
	InvalidStampErrors      prometheus.Counter
	StampValidationTime     *prometheus.HistogramVec
	Forwarder               prometheus.Counter
	Storer                  prometheus.Counter
	Held                    prometheus.Counter
	TotalHandlerTime        *prometheus.HistogramVec
	PushToPeerTime          *prometheus.HistogramVec

	ReceiptDepth        *prometheus.CounterVec
	ShallowReceiptDepth *prometheus.CounterVec
	ShallowReceipt      prometheus.Counter
	OverdraftRefresh    prometheus.Counter

	// Repeat counters, measurement only (#967).
	RepeatHeld           prometheus.Counter
	RepeatSamePeer       prometheus.Counter
	RepeatsPerPeerChunk  prometheus.Histogram
	RepeatTrackerDropped prometheus.Counter
	WantSelfOutOfRadius  prometheus.Counter
	ReceiptsSigned       prometheus.Counter

	// RepeatFastPath counts deliveries answered by the repeat fast path
	// (#969).
	RepeatFastPath prometheus.Counter

	WantSelfStored    *prometheus.CounterVec
	WantSelfWidened   prometheus.Counter
	WantSelfOverdraft prometheus.Counter

	WantSelfOverdraftWait prometheus.Counter

	OutOfDepthStoring     prometheus.Counter
	InflightRejected      prometheus.Counter
	OriginNoPeersLeft     prometheus.Counter
	FirstHop              *prometheus.CounterVec
	FirstHopRecords       prometheus.GaugeFunc
	FirstHopNeighborhoods prometheus.GaugeFunc
	FwdOut                prometheus.Counter
}

// repeatBuckets are the buckets of the repeats-per-entry histograms. A flood
// measured 722 to 1,348 repeats of one chunk in 2 minutes (#966), so a
// 5-minute window can pass 2000.
var repeatBuckets = []float64{0, 1, 2, 3, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}

// newMetrics takes the function that returns the number of neighborhoods and
// the number of records of the first-hop memory.
func newMetrics(firstHopSize func() (neighborhoods, records int)) metrics {
	subsystem := "pushsync"

	return metrics{
		TotalSent: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_sent",
			Help:      "Total chunks sent.",
		}),
		TotalReceived: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_received",
			Help:      "Total chunks received.",
		}),
		TotalHandlerErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_handler_errors",
			Help:      "Total no of error occurred while handling an incoming delivery (either while storing or forwarding).",
		}),
		TotalRequests: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_requests",
			Help:      "Total no of requests to push a chunk into the network (from origin nodes or not).",
		}),
		TotalSendAttempts: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_send_attempts",
			Help:      "Total no of attempts to push chunk.",
		}),
		TotalFailedSendAttempts: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_failed_send_attempts",
			Help:      "Total no of failed attempts to push chunk.",
		}),
		TotalOutgoing: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_outgoing",
			Help:      "Total no of chunks requested to be synced (calls on exported PushChunkToClosest)",
		}),
		TotalOutgoingErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "total_outgoing_errors",
			Help:      "Total no of errors of entire operation to sync a chunk (multiple attempts included)",
		}),
		InvalidStampErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "invalid_stamps",
			Help:      "No of invalid stamp errors.",
		}),
		StampValidationTime: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "stamp_validation_time",
			Help:      "Time taken to validate stamps.",
		}, []string{statusLabel}),
		Forwarder: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "forwarder",
			Help:      "No of times the peer is a forwarder node.",
		}),
		Held: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunks_held",
			Help:      "Pushed chunks held without a receipt because their stamp names a batch not seen yet while the batch store is stale (#583).",
		}),
		Storer: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "storer",
			Help:      "No of times the peer is a storer node.",
		}),
		TotalHandlerTime: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "total_handler_time",
				Help:      "Histogram for time taken for the handler.",
			}, []string{statusLabel},
		),
		PushToPeerTime: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "push_peer_time",
				Help:      "Histogram for time taken to push a chunk to a peer.",
			}, []string{statusLabel},
		),
		ShallowReceiptDepth: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "shallow_receipt_depth",
				Help:      "Counter of shallow receipts received at different depths.",
			},
			[]string{"depth"}, //nolint:goconst // the literal reads better than a shared constant
		),
		ShallowReceipt: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "shallow_receipt",
			Help:      "Total shallow receipts.",
		}),
		ReceiptDepth: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "receipt_depth",
				Help:      "Counter of receipts received at different depths.",
			},
			[]string{"depth"},
		),
		OverdraftRefresh: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "overdraft_refresh",
			Help:      "Total number of times peers were skipped due to overdraft, requiring a wait to refresh balance.",
		}),
		RepeatHeld: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "repeat_held_total",
			Help:      "Store-path deliveries whose address, batch and stamp hash are already in the reserve, checked before stamp validation. Unrelated to chunks_held (#583). Counting only (#967).",
		}),
		RepeatSamePeer: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "repeat_same_peer_total",
			Help:      "Deliveries from a peer that delivered a chunk with the same identity address and the same stamp within the last 5 minutes, on every path. Counting only (#967).",
		}),
		RepeatsPerPeerChunk: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "repeats_per_peer_chunk",
			Help:      "Repeats of one (peer, chunk, stamp) entry within its 5-minute window, observed when the entry leaves the tracker or is reset after its window; zero included (#967).",
			Buckets:   repeatBuckets,
		}),
		RepeatTrackerDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "repeat_tracker_dropped_total",
			Help:      "Deliveries not tracked for repeats because the tracker was full; the repeat histogram undercounts while this grows (#967).",
		}),
		WantSelfOutOfRadius: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "want_self_out_of_radius_total",
			Help:      "Attempts to store a chunk on the want-self path at a proximity below the storage radius, counted before the store, so including stores whose stamp then fails (#967).",
		}),
		ReceiptsSigned: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "receipts_signed_total",
			Help:      "Receipt signatures made for stored chunks; the receipt write can still fail afterwards (#967).",
		}),
		RepeatFastPath: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "repeat_fast_path_total",
			Help:      "Store-path deliveries already in the reserve answered without stamp validation or a reserve put, with a cached receipt signature when there is one (pushsync-repeat-fast-path, #969).",
		}),
		WantSelfStored: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "want_self_stored_total",
				Help:      "Pushed chunks this node stored and receipted because no closer peer was found (want self), by depth: outside means below the committed depth, so the receipt is shallow for an uploader at the network radius.",
			},
			[]string{"depth"},
		),
		WantSelfWidened: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "want_self_widened_total",
			Help:      "Peer searches where no healthy peer was closer than this node and the widened search found a closer peer: reachable only with pushsync-widen-on-want-self on, any peer with it off (Bee v2.8.5).",
		}),
		WantSelfOverdraft: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "want_self_overdraft_total",
			Help:      "Forwarded pushes that ended in want self while closer peers were skipped for overdraft, once the bounded wait of pushsync-wait-on-overdraft was used up.",
		}),
		WantSelfOverdraftWait: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "want_self_overdraft_wait_total",
			Help:      "Overdraft refresh waits a forwarder took instead of storing as want self: bounded with pushsync-wait-on-overdraft on, uncapped with it off (Bee v2.8.5).",
		}),
		OutOfDepthStoring: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "out_of_depth_storing",
			Help:      "Total number of times a chunk was refused because it was outside the neighborhood (ErrWantSelf with proximity < radius).",
		}),
		InflightRejected: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "inflight_rejected",
			Help:      "Total number of deliveries refused because the same chunk and stamp was already being forwarded by this node: forwarding loops, and copies arriving by another route at the same time.",
		}),
		OriginNoPeersLeft: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "origin_no_peers_left",
			Help:      "Total number of pushes given up by an origin outside the chunk's neighborhood because every peer was already tried or skipped.",
		}),
		FirstHop: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "first_hop_total",
				Help:      "Results of origin pushes by the reason the first hop was picked (probe, known_valid, unknown, paused) and the result (valid, shallow, error).",
			},
			[]string{"source", "result"},
		),
		FirstHopRecords: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "first_hop_records",
			Help:      "Number of records in the first-hop memory of an origin.",
		}, func() float64 {
			_, records := firstHopSize()
			return float64(records)
		}),
		FirstHopNeighborhoods: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "first_hop_neighborhoods",
			Help:      "Number of neighborhoods in the first-hop memory of an origin.",
		}, func() float64 {
			neighborhoods, _ := firstHopSize()
			return float64(neighborhoods)
		}),
		FwdOut: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "chunk_forward_out",
			Help:      "Total number of times a chunk was attempted to be forwarded out and away from a closer peer",
		}),
	}
}

func (s *PushSync) Metrics() []prometheus.Collector {
	return m.PrometheusCollectorsFromFields(s.metrics)
}
