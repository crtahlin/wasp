// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func counterValue(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return -1
	}
	return m.GetCounter().GetValue()
}

// WantSelfStored reads bee_pushsync_want_self_stored_total for depth (#979).
func (ps *PushSync) WantSelfStored(depth string) float64 {
	return counterValue(ps.metrics.WantSelfStored.WithLabelValues(depth))
}

// WantSelfWidened reads bee_pushsync_want_self_widened_total (#979).
func (ps *PushSync) WantSelfWidened() float64 {
	return counterValue(ps.metrics.WantSelfWidened)
}

// WantSelfOverdraft reads bee_pushsync_want_self_overdraft_total (#979).
func (ps *PushSync) WantSelfOverdraft() float64 {
	return counterValue(ps.metrics.WantSelfOverdraft)
}

// ClosestPeer exposes the peer search a forwarder (origin false) or an
// origin (origin true) makes (#979).
func (ps *PushSync) ClosestPeer(chunk swarm.Address, origin bool, skip []swarm.Address) (swarm.Address, error) {
	return ps.closestPeer(chunk, origin, skip)
}
