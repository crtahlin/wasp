// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package failover_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/failover"
)

// timedBackend is a backend that reports an observed block time.
type timedBackend struct {
	transaction.Backend
	observed time.Duration
}

func (b timedBackend) AverageBlockTime() time.Duration { return b.observed }

// TestAverageBlockTimeFromActiveEndpoint: the failover backend reports the
// block time its active endpoint observed, and 0 when that endpoint observes
// none, so transaction.ObservedBlockTime falls back to the configured value
// (#540).
func TestAverageBlockTimeFromActiveEndpoint(t *testing.T) {
	t.Parallel()

	answers := backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) { return 100, nil })

	timed := newBackend(t,
		failover.Endpoint{Name: "a", Backend: timedBackend{Backend: backendmock.New(answers), observed: 2 * time.Second}},
		endpoint("b", answers),
	)
	if got := timed.AverageBlockTime(); got != 2*time.Second {
		t.Fatalf("got %v, want the active endpoint's 2s", got)
	}

	untimed := newBackend(t, endpoint("a", answers), endpoint("b", answers))
	if got := untimed.AverageBlockTime(); got != 0 {
		t.Fatalf("got %v from an endpoint that observes nothing, want 0", got)
	}
	if got := transaction.ObservedBlockTime(untimed, 5*time.Second)(); got != 5*time.Second {
		t.Fatalf("got %v, want the 5s fallback", got)
	}
}

// windowedBackend reports a span value and a window value.
type windowedBackend struct {
	timedBackend
	window time.Duration
}

func (b windowedBackend) WindowBlockTime() time.Duration { return b.window }

// TestWindowBlockTimeFromActiveEndpoint: the failover backend reports the
// window value of its active endpoint, and 0 when that endpoint reports
// none, so transaction.WindowBlockTime falls back to the configured value
// (#556 test 13).
func TestWindowBlockTimeFromActiveEndpoint(t *testing.T) {
	t.Parallel()

	answers := backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) { return 100, nil })

	windowed := newBackend(t,
		failover.Endpoint{Name: "a", Backend: windowedBackend{
			timedBackend: timedBackend{Backend: backendmock.New(answers), observed: 4 * time.Second},
			window:       2 * time.Second,
		}},
		endpoint("b", answers),
	)
	if got := windowed.WindowBlockTime(); got != 2*time.Second {
		t.Fatalf("got %v, want the active endpoint's 2s", got)
	}
	if got := transaction.WindowBlockTime(windowed, 5*time.Second)(); got != 2*time.Second {
		t.Fatalf("got %v through transaction.WindowBlockTime, want 2s", got)
	}

	// after a failover, the values come from the endpoint now in use
	var down atomic.Bool
	first := backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) {
		if down.Load() {
			return 0, errDown
		}
		return 100, nil
	})
	switched := newBackend(t,
		failover.Endpoint{Name: "a", Backend: windowedBackend{
			timedBackend: timedBackend{Backend: backendmock.New(first), observed: 4 * time.Second},
			window:       2 * time.Second,
		}},
		failover.Endpoint{Name: "b", Backend: windowedBackend{
			timedBackend: timedBackend{Backend: backendmock.New(answers), observed: 6 * time.Second},
			window:       3 * time.Second,
		}},
	)
	if got := switched.WindowBlockTime(); got != 2*time.Second {
		t.Fatalf("before the failover: got %v, want endpoint a's 2s", got)
	}
	down.Store(true)
	if _, err := switched.BlockNumber(context.Background()); err != nil {
		t.Fatal(err)
	}
	if active := switched.Active(); active != "b" {
		t.Fatalf("active endpoint %q, want b after a failover", active)
	}
	if got := switched.WindowBlockTime(); got != 3*time.Second {
		t.Fatalf("after the failover: window %v, want endpoint b's 3s", got)
	}
	if got := switched.AverageBlockTime(); got != 6*time.Second {
		t.Fatalf("after the failover: average %v, want endpoint b's 6s", got)
	}

	plain := newBackend(t, endpoint("a", answers), endpoint("b", answers))
	if got := plain.WindowBlockTime(); got != 0 {
		t.Fatalf("got %v from an endpoint that reports none, want 0", got)
	}
	if got := transaction.WindowBlockTime(plain, 5*time.Second)(); got != 5*time.Second {
		t.Fatalf("got %v, want the 5s fallback", got)
	}
}
