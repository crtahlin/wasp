// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// stepDeadline records how long the first step's context had left when the
// step began.
type stepDeadline struct {
	mu   sync.Mutex
	left time.Duration
	set  bool
}

func (s *stepDeadline) record(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.set {
		return
	}
	if d, ok := ctx.Deadline(); ok {
		s.left, s.set = time.Until(d), true
	}
}

func (s *stepDeadline) get() (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.left, s.set
}

// The steps of a reveal and of a commit end after revealStepBlocks of the
// step block time (SetStepBlockTime), not of the revealer's block time,
// which the other waits keep using (#556 test 12).
func TestStepsUseStepBlockTime(t *testing.T) {
	t.Parallel()

	const (
		blockTime = 4 * testBlockTime // what the other consumers read
		stepTime  = testBlockTime     // the window value
		want      = revealStepBlocks * stepTime
	)

	t.Run("reveal", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := revealFixtureAt(t, 20) // the first block of round 1's reveal phase
			f.revealer.blockTime = func() time.Duration { return blockTime }
			f.revealer.SetStepBlockTime(func() time.Duration { return stepTime })
			// The reveal runs under singleflight, whose context has no
			// deadline of its own and ends once the step's caller leaves
			// at the step's deadline: the step's length is how long a
			// reveal that is never mined waits.
			var d stepDeadline
			f.contract.revealResult = func(ctx context.Context, _ common.Hash) error {
				start := time.Now()
				<-ctx.Done()
				d.mu.Lock()
				if !d.set {
					d.left, d.set = time.Since(start), true
				}
				d.mu.Unlock()
				return ctx.Err()
			}
			f.revealer.revealUntil(context.Background(), 1)
			if left, ok := d.get(); !ok || left != want {
				t.Fatalf("first reveal step lasted %v (set %v), want %v", left, ok, want)
			}
		})
	})

	t.Run("commit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := ptFixture(t, ptCommitStart)
			f.revealer.blockTime = func() time.Duration { return blockTime }
			f.revealer.SetStepBlockTime(func() time.Duration { return stepTime })
			var d stepDeadline
			f.contract.commitResult = func(ctx context.Context, _ common.Hash) error {
				d.record(ctx)
				return nil
			}
			sample, _ := f.state().SampleData(0)
			if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if left, ok := d.get(); !ok || left != want {
				t.Fatalf("commit step deadline %v (set %v), want %v", left, ok, want)
			}
		})
	})
}
