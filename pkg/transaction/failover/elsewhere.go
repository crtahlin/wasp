// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package failover

import (
	"context"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// CallContractElsewhere runs an eth_call on a connected endpoint other than
// the active one, in the configured order, and returns the first answer. It
// is for repeating a read whose answer looked wrong, so that one bad
// endpoint cannot decide alone (spec docs/experiments/chain-profile,
// section 1, "confirmed"; #903).
//
// It is read-only and leaves the backend as it found it: it never changes
// the active endpoint, never moves the highest block seen, never dials or
// replaces a connection, and calls nothing but CallContract. An answer,
// including an error answer such as a revert, is returned as it is; an
// endpoint that does not answer is passed over. With no other connected
// endpoint it returns transaction.ErrNoOtherEndpoint.
func (b *Backend) CallContractElsewhere(ctx context.Context, m ethereum.CallMsg, n *big.Int) ([]byte, error) {
	active := int(b.active.Load())
	var (
		asked   int
		lastErr error
	)
	for i, ep := range b.endpoints {
		if i == active {
			continue
		}
		c := ep.live.Load()
		if c == nil {
			continue
		}
		asked++
		actx, cancel := context.WithTimeout(ctx, minAttemptTimeout)
		v, err := c.CallContract(actx, m, n)
		cancel()
		if err == nil {
			return v, nil
		}
		if !isTransportFailure(err) {
			return nil, redact(err, i, ep.name)
		}
		lastErr = redact(err, i, ep.name)
		if ctx.Err() != nil {
			break
		}
	}
	if asked == 0 {
		return nil, transaction.ErrNoOtherEndpoint
	}
	return nil, fmt.Errorf("%w: %w", transaction.ErrEndpointUnreachable, lastErr)
}

var _ transaction.ElsewhereCaller = (*Backend)(nil)
