// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/storer"
)

// TestLocalstoreErrorWrapsRefusal is wasp #892: a refusal of the storer's
// start-up check stops the node with status 78, so the packaged unit does
// not restart it into the same refusal every five seconds. Any other error
// from opening the store keeps exiting 1 and restarting.
func TestLocalstoreErrorWrapsRefusal(t *testing.T) {
	t.Parallel()

	refused := fmt.Errorf("%w: sharky is missing", storer.ErrChunkStoreRefused)
	err := node.LocalstoreError(errors.Join(refused, errors.New("close index store")))
	if !errors.Is(err, node.ErrConfig) {
		t.Fatalf("refusal %v is not node.ErrConfig", err)
	}
	if !errors.Is(err, storer.ErrChunkStoreRefused) {
		t.Fatalf("refusal %v lost the storer's sentinel", err)
	}

	err = node.LocalstoreError(errors.New("open index store: resource temporarily unavailable"))
	if errors.Is(err, node.ErrConfig) {
		t.Fatalf("an ordinary store error %v became a configuration error", err)
	}
}
