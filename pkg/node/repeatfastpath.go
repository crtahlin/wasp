// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
)

// repeatFastPathBatches returns the batch store pushsync's repeat fast path
// checks repeats against, or nil, which leaves the fast path off, when the
// pushsync-repeat-fast-path setting is off (#969).
func repeatFastPathBatches(on bool, batchStore postage.Storer) pushsync.BatchGetter {
	if !on || batchStore == nil {
		return nil
	}
	return batchStore
}
