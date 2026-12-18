// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"testing"

	batchstoremock "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
)

// TestRepeatFastPathBatches: NewBee passes pushsync a batch store, which
// turns the repeat fast path on, only when the setting is on (#969).
func TestRepeatFastPathBatches(t *testing.T) {
	t.Parallel()

	bs := batchstoremock.New()
	if got := repeatFastPathBatches(false, bs); got != nil {
		t.Fatalf("setting off: got %v, want nil", got)
	}
	if got := repeatFastPathBatches(true, bs); got == nil {
		t.Fatal("setting on: got nil, want the batch store")
	}
	if got := repeatFastPathBatches(true, nil); got != nil {
		t.Fatalf("no batch store: got %v, want nil", got)
	}
}
