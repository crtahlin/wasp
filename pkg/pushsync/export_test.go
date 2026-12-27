// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"time"

	"github.com/ethersphere/bee/v2/pkg/pushsync/internal/firsthop"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

var (
	ProtocolName    = protocolName
	ProtocolVersion = protocolVersion
	StreamName      = streamName
)

// CheckReceipt exposes the unexported receipt verification (signature recovery,
// overlay derivation, proximity and shallow-receipt logic) for fuzzing.
func (ps *PushSync) CheckReceipt(receipt *pb.Receipt) error {
	rad, err := ps.radius()
	if err != nil {
		return err
	}
	_, err = ps.checkReceipt(receipt, swarm.ZeroAddress, rad)
	return err
}

// FirstHops returns the first-hop memory.
func (ps *PushSync) FirstHops() *firsthop.Memory { return ps.firstHops }

func (ps *PushSync) FirstHopCount(source, result string) float64 {
	return counterValue(ps.metrics.FirstHop.WithLabelValues(source, result))
}

func (ps *PushSync) FwdOutCount() float64 {
	return counterValue(ps.metrics.FwdOut)
}

func (ps *PushSync) InflightRejectedCount() float64 {
	return counterValue(ps.metrics.InflightRejected)
}

// InflightLen returns the number of keys held in the inflight map.
func (ps *PushSync) InflightLen() int {
	ps.inflightChunks.mu.Lock()
	defer ps.inflightChunks.mu.Unlock()
	return len(ps.inflightChunks.cur)
}

func counterValue(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return -1
	}
	return m.GetCounter().GetValue()
}

// SetRepeatClock replaces the repeat tracker with a new one that reads the
// given clock, so tests can move time across the window and the report
// interval (#967).
func (ps *PushSync) SetRepeatClock(now func() time.Time) {
	ps.repeats = newRepeatTracker(ps.metrics, now)
}

// DisableRepeatTracker turns the repeat tracker off, for the benchmark that
// measures what the tracker costs (#967).
func (ps *PushSync) DisableRepeatTracker() { ps.repeats = nil }

// RepeatMetrics are the repeat counters of #967, read for tests.
type RepeatMetrics struct {
	Held, SamePeer, Dropped, WantSelfOutOfRadius, ReceiptsSigned float64
	// FastPath counts repeat fast-path answers (#969).
	FastPath float64
	// PerPeerChunk is the number of observations of the histogram, and
	// PerPeerChunkSum their sum.
	PerPeerChunk, PerPeerChunkSum float64
}

// RepeatMetrics returns the repeat counters.
func (ps *PushSync) RepeatMetrics() RepeatMetrics {
	read := func(c prometheus.Metric) float64 {
		var m dto.Metric
		if err := c.Write(&m); err != nil {
			return -1
		}
		return m.GetCounter().GetValue()
	}
	var h dto.Metric
	_ = ps.metrics.RepeatsPerPeerChunk.Write(&h)
	return RepeatMetrics{
		Held:                read(ps.metrics.RepeatHeld),
		SamePeer:            read(ps.metrics.RepeatSamePeer),
		Dropped:             read(ps.metrics.RepeatTrackerDropped),
		WantSelfOutOfRadius: read(ps.metrics.WantSelfOutOfRadius),
		ReceiptsSigned:      read(ps.metrics.ReceiptsSigned),
		FastPath:            read(ps.metrics.RepeatFastPath),
		PerPeerChunk:        float64(h.GetHistogram().GetSampleCount()),
		PerPeerChunkSum:     h.GetHistogram().GetSampleSum(),
	}
}

// IdentityAddress exposes the identity address the repeat tracker keys on.
var IdentityAddress = identityAddress
