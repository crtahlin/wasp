// Copyright 2024 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

// commitNoSyncStatusLabel is the label of CommitNoSyncDuration: success or
// failure, as the status label of MethodDuration.
const commitNoSyncStatusLabel = "status"

type metrics struct {
	MethodCalls    *prometheus.CounterVec
	MethodDuration *prometheus.HistogramVec
	// CommitNoSyncDuration times the batch commits made without waiting
	// for the WAL write. They are also in MethodDuration as batch_commit.
	// It is a metric of its own, not a label value of MethodDuration,
	// because StatusMetrics sends MethodDuration to peers (wasp #1046).
	CommitNoSyncDuration *prometheus.HistogramVec
}

// newMetrics is a convenient constructor for creating new metrics.
func newMetrics() metrics {
	const subsystem = "transaction"

	return metrics{
		MethodCalls: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "method_calls",
				Help:      "The number of method calls.",
			},
			[]string{"method", "status"},
		),
		MethodDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "method_duration",
				Help:      "The duration each method call took.",
			},
			[]string{"method", "status"},
		),
		CommitNoSyncDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: m.Namespace,
				Subsystem: subsystem,
				Name:      "commit_nosync_duration",
				Help:      "The duration of batch commits that do not wait for the WAL write.",
			},
			[]string{commitNoSyncStatusLabel},
		),
	}
}
