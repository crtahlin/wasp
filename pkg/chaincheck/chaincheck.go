// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package chaincheck holds the start-up and runtime checks that confirm the
// chain profile with the chain and the contracts, and their common
// reporting: one counter, bee_chain_check_failures_total{check}, shared by
// every check (spec docs/experiments/chain-profile/spec.md, section 12;
// #907).
package chaincheck

import (
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// The names of the 12 checks of spec section 12, in their order. A name is
// the value of the counter's check label and appears in the log lines.
const (
	ChainID         = "chain-id"         // check 1
	Contracts       = "contracts"        // check 2
	ContractLinks   = "contract-links"   // check 3
	RoundLength     = "round-length"     // check 4
	PhaseSplit      = "phase-split"      // check 5
	BlockNumber     = "block-number"     // check 6
	Overlay         = "overlay"          // check 7
	BlockContinuity = "block-continuity" // check 8
	FeeModel        = "fee-model"        // check 9
	Randomness      = "randomness"       // check 10, #906
	Snapshot        = "snapshot"         // check 11, #904
	BlockTime       = "block-time"       // check 12
)

// Names returns the names of the 12 checks in the order of spec section 12.
func Names() []string {
	return []string{ChainID, Contracts, ContractLinks, RoundLength, PhaseSplit, BlockNumber, Overlay, BlockContinuity, FeeModel, Randomness, Snapshot, BlockTime}
}

// Order sorts check names into the order of spec section 12; names that
// are not checks keep their place after them.
func Order(names []string) []string {
	rank := make(map[string]bool, 12)
	for _, n := range Names() {
		rank[n] = true
	}
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range Names() {
		for _, x := range names {
			if x == n && !seen[n] {
				out = append(out, n)
				seen[n] = true
			}
		}
	}
	for _, x := range names {
		if !rank[x] {
			out = append(out, x)
		}
	}
	return out
}

// Failures is the counter every check reports a disagreement to. One is
// built per node and registered once. A nil *Failures counts nothing, so a
// component built without one (in tests, or by a caller that has none)
// still works.
type Failures struct {
	vec *prometheus.CounterVec
}

// NewFailures returns the counter with every check's label present at 0.
func NewFailures() *Failures {
	vec := prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: m.Namespace,
		Subsystem: "chain",
		Name:      "check_failures_total",
		Help:      "Chain checks that answered and disagreed with the node's chain profile, by check; a read that fails is not counted (wasp #907).",
	}, []string{"check"})
	for _, n := range Names() {
		vec.WithLabelValues(n)
	}
	return &Failures{vec: vec}
}

// Fail counts one disagreement of the named check.
func (f *Failures) Fail(check string) {
	if f == nil {
		return
	}
	f.vec.WithLabelValues(check).Inc()
}

// Metrics returns the counter's collector.
func (f *Failures) Metrics() []prometheus.Collector {
	if f == nil {
		return nil
	}
	return []prometheus.Collector{f.vec}
}

// Count returns the count of the named check; for tests and the API.
func (f *Failures) Count(check string) float64 {
	if f == nil {
		return 0
	}
	c, err := f.vec.GetMetricWithLabelValues(check)
	if err != nil {
		return 0
	}
	var d dto.Metric
	if err := c.Write(&d); err != nil {
		return 0
	}
	return d.GetCounter().GetValue()
}
