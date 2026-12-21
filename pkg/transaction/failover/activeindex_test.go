// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package failover_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
)

// ActiveIndex is the position of the serving endpoint, from 0, and Len
// the number of endpoints; GET /chain reports them instead of a URL
// (#916).
func TestActiveIndex(t *testing.T) {
	t.Parallel()

	var primaryUp atomic.Bool
	b := newBackend(t,
		endpoint("primary", backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) {
			if !primaryUp.Load() {
				return 0, errDown
			}
			return 1000, nil
		})),
		endpoint("secondary", backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) {
			return 1000, nil
		})),
	)
	if b.Len() != 2 {
		t.Fatalf("len %d, want 2", b.Len())
	}
	if i := b.ActiveIndex(); i != 0 {
		t.Fatalf("active index %d at start, want 0", i)
	}
	if _, err := b.BlockNumber(context.Background()); err != nil {
		t.Fatal(err)
	}
	if i := b.ActiveIndex(); i != 1 {
		t.Fatalf("active index %d after the failover, want 1", i)
	}

	primaryUp.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Recover(ctx, 20*time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for b.ActiveIndex() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("active index %d after the primary recovered, want 0", b.ActiveIndex())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
