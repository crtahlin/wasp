// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package listener_test

import (
	"context"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/postage/listener"
	"github.com/ethersphere/bee/v2/pkg/util/syncutil"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// startFrom starts a listener on f that has synced up to block stored.
func startFrom(t *testing.T, f listener.BlockHeightContractFilterer, logger log.Logger, stored uint64, opts ...listener.Option) postage.Listener {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	l := listener.New(
		syncutil.NewSignaler(),
		logger,
		f,
		postageStampContractAddress,
		postageStampContractABI,
		func() time.Duration { return time.Millisecond },
		listener.DefaultConfirmationDepth,
		time.Hour,
		time.Millisecond,
		opts...,
	)
	testutil.CleanupCloser(t, l)
	synced := l.Listen(context.Background(), stored+1, quietUpdater{})
	go func() {
		select {
		case err := <-synced:
			_ = err // only the end of the wait matters
		case <-done:
		}
	}()
	return l
}

// A head more than 64 blocks below the block the batch store has synced
// to is logged once and counted once while it lasts, and again after the
// head has come back and stepped back once more; a head 64 below, or one
// just below after rounding to the batch factor, is the ordinary wait and
// says nothing (spec docs/experiments/chain-profile/spec.md, section 7;
// #912).
func TestListenerReportsStepBackOnce(t *testing.T) {
	t.Parallel()

	const stored = 10_000
	const line = "the block number the blockchain backend reports is more than 64 blocks below the block the batch store has synced to"

	buf := &syncBuffer{}
	logger := log.NewLogger("stepback-test", log.WithSink(buf), log.WithVerbosity(log.VerbosityAll))
	f := &switchFilterer{}
	f.head.Store(stored - 64)
	fails := chaincheck.NewFailures()
	l := startFrom(t, f, logger, stored, listener.WithCheckFailures(fails))

	// the ordinary wait: many passes, nothing said
	time.Sleep(30 * time.Millisecond)
	if n := buf.count(line); n != 0 || listener.BlockOrderErrors(l) != 0 {
		t.Fatalf("%d lines, %v counted at a head 64 below", n, listener.BlockOrderErrors(l))
	}

	f.head.Store(stored - 65)
	waitFor(t, "the step back to be logged", func() bool { return buf.count(line) == 1 })
	time.Sleep(30 * time.Millisecond) // many more passes
	if n := buf.count(line); n != 1 || listener.BlockOrderErrors(l) != 1 || fails.Count(chaincheck.BlockContinuity) != 1 {
		t.Fatalf("%d lines, %v counted (%v as block-continuity) while the step back lasts; want 1", n, listener.BlockOrderErrors(l), fails.Count(chaincheck.BlockContinuity))
	}

	// back at the stored block, then a new step back
	f.head.Store(stored)
	time.Sleep(30 * time.Millisecond)
	f.head.Store(stored - 200)
	waitFor(t, "the second step back to be logged", func() bool { return buf.count(line) == 2 })
	if got := listener.BlockOrderErrors(l); got != 2 || fails.Count(chaincheck.BlockContinuity) != 2 {
		t.Fatalf("%v counted (%v as block-continuity), want 2", got, fails.Count(chaincheck.BlockContinuity))
	}
}
