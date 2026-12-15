// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
)

type timedBackend struct {
	transaction.Backend
	observed time.Duration
}

func (b timedBackend) AverageBlockTime() time.Duration { return b.observed }

// windowedBackend reports a span value and a window value.
type windowedBackend struct {
	timedBackend
	window time.Duration
}

func (b windowedBackend) WindowBlockTime() time.Duration { return b.window }

// TestStepBlockTimeFunc: the steps of a lottery transaction get the window
// value, the other consumers the span value; an explicit block-time wins
// for both (#556 test 12).
func TestStepBlockTimeFunc(t *testing.T) {
	t.Parallel()

	backend := windowedBackend{
		timedBackend: timedBackend{Backend: backendmock.New(), observed: 4 * time.Second},
		window:       2 * time.Second,
	}
	if got := stepBlockTimeFunc(backend, 5*time.Second, false)(); got != 2*time.Second {
		t.Fatalf("steps: got %v, want the window value 2s", got)
	}
	if got := blockTimeFunc(backend, 5*time.Second, false)(); got != 4*time.Second {
		t.Fatalf("others: got %v, want the span value 4s", got)
	}
	if got := stepBlockTimeFunc(backend, 5*time.Second, true)(); got != 5*time.Second {
		t.Fatalf("steps, explicit setting: got %v, want 5s", got)
	}
	if got := blockTimeFunc(backend, 5*time.Second, true)(); got != 5*time.Second {
		t.Fatalf("others, explicit setting: got %v, want 5s", got)
	}
	unmeasured := windowedBackend{timedBackend: timedBackend{Backend: backendmock.New()}}
	if got := stepBlockTimeFunc(unmeasured, 5*time.Second, false)(); got != 5*time.Second {
		t.Fatalf("steps, nothing measured yet: got %v, want the 5s default", got)
	}
}

// TestBlockTimeFuncPrecedence: an explicitly set block-time is used as is;
// otherwise the observed block time is used once there is one (#540).
func TestBlockTimeFuncPrecedence(t *testing.T) {
	t.Parallel()

	backend := timedBackend{Backend: backendmock.New(), observed: 2 * time.Second}

	if got := blockTimeFunc(backend, 5*time.Second, true)(); got != 5*time.Second {
		t.Fatalf("explicit setting: got %v, want 5s", got)
	}
	if got := blockTimeFunc(backend, 5*time.Second, false)(); got != 2*time.Second {
		t.Fatalf("default: got %v, want the observed 2s", got)
	}
	unmeasured := timedBackend{Backend: backendmock.New()}
	if got := blockTimeFunc(unmeasured, 5*time.Second, false)(); got != 5*time.Second {
		t.Fatalf("nothing observed yet: got %v, want the 5s default", got)
	}
}

// TestBlockTimeDrift: the warning comes once, only after the observed block
// time has differed from the configured one by more than the tolerance for
// the whole period; a brief difference or nothing observed does not count.
func TestBlockTimeDrift(t *testing.T) {
	t.Parallel()

	start := time.Unix(1_000_000, 0)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }

	t.Run("lasting difference warns once", func(t *testing.T) {
		t.Parallel()
		d := &blockTimeDrift{configured: 5 * time.Second}
		for m := 0; m < 10; m++ {
			if d.check(at(m), 2*time.Second) {
				t.Fatalf("warned after %d minutes, before the period", m)
			}
		}
		if !d.check(at(10), 2*time.Second) {
			t.Fatal("no warning after the full period")
		}
		if d.check(at(11), 2*time.Second) {
			t.Fatal("warned a second time")
		}
	})

	t.Run("brief difference does not warn", func(t *testing.T) {
		t.Parallel()
		d := &blockTimeDrift{configured: 5 * time.Second}
		for m := 0; m < 9; m++ {
			d.check(at(m), 2*time.Second)
		}
		d.check(at(9), 5*time.Second) // back within tolerance: the clock restarts
		for m := 10; m < 19; m++ {
			if d.check(at(m), 2*time.Second) {
				t.Fatalf("warned at minute %d, less than a full period after the difference returned", m)
			}
		}
	})

	t.Run("within tolerance or unmeasured never warns", func(t *testing.T) {
		t.Parallel()
		d := &blockTimeDrift{configured: 5 * time.Second}
		for m := 0; m < 30; m++ {
			if d.check(at(m), 5500*time.Millisecond) || d.check(at(m), 0) {
				t.Fatal("warned for a 10% difference or for no measurement")
			}
		}
	})

	// The chain profile's block-time.drift-warning sets the tolerance
	// (#902): a 25% difference warns at 20% and not at 30%.
	t.Run("profile tolerance", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			tolerance float64
			warns     bool
		}{{0.2, true}, {0.3, false}, {0, true}} {
			d := &blockTimeDrift{configured: 4 * time.Second, tolerance: tc.tolerance}
			warned := false
			for m := 0; m <= 10; m++ {
				warned = warned || d.check(at(m), 5*time.Second)
			}
			if warned != tc.warns {
				t.Errorf("tolerance %v: warned %v, want %v", tc.tolerance, warned, tc.warns)
			}
		}
	})
}

// TestWatchBlockTimeUsesProfileTolerance checks that watchBlockTime warns
// with the chain profile's block-time.drift-warning, not the compiled-in
// 20% (#902).
func TestWatchBlockTimeUsesProfileTolerance(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		tolerance float64
		warns     bool
	}{{0.2, true}, {0.3, false}} {
		synctest.Test(t, func(t *testing.T) {
			var buf bytes.Buffer
			logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityWarning))
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				watchBlockTime(ctx, logger, timedBackend{backendmock.New(), 5 * time.Second}, 4*time.Second, true, tc.tolerance)
			}()
			time.Sleep(15 * time.Minute)
			synctest.Wait()
			cancel()
			<-done
			if warned := strings.Contains(buf.String(), "observed block time differs"); warned != tc.warns {
				t.Errorf("tolerance %v: warned %v, want %v", tc.tolerance, warned, tc.warns)
			}
		})
	}
}
