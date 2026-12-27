// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"context"
	"math/big"
)

type minTipKey struct{}

// WithMinTip returns a context with which a lottery transaction is sent
// with a tip of at least tip: the tip from history, raised to tip if it is
// below. The revealer sets it on its first-block reveal, so that the
// proposer of the first block of the reveal phase includes it (wasp
// #1060). A nil tip sets no floor.
func WithMinTip(ctx context.Context, tip *big.Int) context.Context {
	return context.WithValue(ctx, minTipKey{}, tip)
}

// MinTip returns the tip floor ctx carries (WithMinTip), or nil.
func MinTip(ctx context.Context) *big.Int {
	v, _ := ctx.Value(minTipKey{}).(*big.Int)
	return v
}
