// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"context"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// WantSelfOverdraftWait reads bee_pushsync_want_self_overdraft_wait_total
// (#986).
func (ps *PushSync) WantSelfOverdraftWait() float64 {
	return counterValue(ps.metrics.WantSelfOverdraftWait)
}

// ForwardToClosest runs the forwarder's push, as the handler does for a
// chunk outside its committed depth (#986).
func (ps *PushSync) ForwardToClosest(ctx context.Context, ch swarm.Chunk) error {
	_, err := ps.pushToClosest(ctx, ch, false, "")
	return err
}

// MaxOverdraftWaits is the cap on overdraft waits per delivery (#986).
const MaxOverdraftWaits = maxOverdraftWaits
