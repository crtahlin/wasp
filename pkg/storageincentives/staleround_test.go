// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// The tests of docs/experiments/stale-round-data/spec.md (#933): the
// round anchor is read before every commit, and a commit key stored before
// a restart or step back is checked against it.
//
// Round 10 of 152-block rounds: commit 1520-1557 (the read deadline is
// phase block 19, block 1539), reveal 1558-1595, claim 1596-1671.
const (
	srL        = DefaultBlocksPerRound
	srRound    = 10
	srStart    = srRound * srL
	srDeadline = srStart + srL/8
	srReveal   = srStart + srL/4
)

var (
	anchorX = bytes.Repeat([]byte{0x11}, 32)
	anchorY = bytes.Repeat([]byte{0x22}, 32)
	anchorZ = bytes.Repeat([]byte{0x33}, 32)
)

// rpcAnswerError is a JSON-RPC error answer (an rpc.Error), as an endpoint
// without the block gives; not a transport failure.
type rpcAnswerError string

func (e rpcAnswerError) Error() string { return string(e) }
func (rpcAnswerError) ErrorCode() int  { return -32000 }

// anchorCall is one RoundAnchorAt call.
type anchorCall struct {
	block     uint64
	elsewhere bool
	at        time.Time
	chainAt   uint64
}

// anchorContract is the fake contract with the round anchor, read per
// block and per call, and the commit estimate.
type anchorContract struct {
	*fakeContract

	amu sync.Mutex
	// anchor answers RoundAnchorAt on the endpoint in use, n from 1.
	anchor func(block uint64, n int) ([]byte, error)
	// elsewhere answers RoundAnchorAtElsewhere; nil gives
	// ErrNoOtherEndpoint.
	elsewhere func(block uint64, n int) ([]byte, error)
	// latest is what ReserveSalt answers.
	latest    []byte
	reads     []anchorCall
	inUse     int
	other     int
	estimate  func() error // nil passes
	estimates int
	playing   bool
}

func (c *anchorContract) RoundAnchorAt(_ context.Context, block uint64) ([]byte, error) {
	c.amu.Lock()
	c.inUse++
	n, f := c.inUse, c.anchor
	c.reads = append(c.reads, anchorCall{block: block, at: time.Now(), chainAt: c.chain.block()})
	c.amu.Unlock()
	if f == nil {
		return nil, errors.New("anchor not set")
	}
	return f(block, n)
}

func (c *anchorContract) RoundAnchorAtElsewhere(_ context.Context, block uint64) ([]byte, error) {
	c.amu.Lock()
	c.other++
	n, f := c.other, c.elsewhere
	c.reads = append(c.reads, anchorCall{block: block, elsewhere: true, at: time.Now(), chainAt: c.chain.block()})
	c.amu.Unlock()
	if f == nil {
		return nil, transaction.ErrNoOtherEndpoint
	}
	return f(block, n)
}

func (c *anchorContract) ReserveSalt(context.Context) ([]byte, error) {
	return c.latest, nil
}

func (c *anchorContract) EstimateCommit(context.Context, uint64) error {
	c.amu.Lock()
	c.estimates++
	f := c.estimate
	c.amu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

func (c *anchorContract) IsPlaying(context.Context, uint8) (bool, error) {
	return c.playing, nil
}

func (c *anchorContract) readLog() []anchorCall {
	c.amu.Lock()
	defer c.amu.Unlock()
	return append([]anchorCall(nil), c.reads...)
}

func (c *anchorContract) estimateCount() int {
	c.amu.Lock()
	defer c.amu.Unlock()
	return c.estimates
}

// fixed answers v at block and errs elsewhere.
func fixed(at uint64, v []byte) func(uint64, int) ([]byte, error) {
	return func(block uint64, _ int) ([]byte, error) {
		if block != at {
			return nil, rpcAnswerError("unexpected block")
		}
		return v, nil
	}
}

// failing answers every read with err.
func failing(err error) func(uint64, int) ([]byte, error) {
	return func(uint64, int) ([]byte, error) { return nil, err }
}

type staleFixture struct {
	*revealFixture
	c           *anchorContract
	logs        *lockedBuffer
	evictingFor time.Duration
}

func newStaleFixture(t *testing.T, block uint64) *staleFixture {
	t.Helper()
	txs := newFakeTxs()
	chain := newFakeChain(block)
	f := &revealFixture{store: mock.NewStateStore(), chain: chain, txs: txs, contract: &fakeContract{txs: txs, chain: chain}, blocksPerRound: srL}
	s := &staleFixture{revealFixture: f, c: &anchorContract{fakeContract: f.contract}, logs: &lockedBuffer{}}
	s.restart(t)
	return s
}

// restart builds state, revealer and agent again from the same store, as a
// node start does, with this fixture's contract, logger and reserve.
func (s *staleFixture) restart(t *testing.T) {
	t.Helper()
	s.revealFixture.restart(t)
	s.agent.contracts = redistribution.Single(s.c)
	s.revealer.contracts = redistribution.Single(s.c)
	s.agent.logger = log.NewLogger(t.Name(), log.WithSink(s.logs), log.WithVerbosity(log.VerbosityAll)).Build()
	s.agent.blockTime = func() time.Duration { return testBlockTime }
	s.agent.store = mockstorer.NewReserve(mockstorer.WithEvictingFor(s.evictingFor))
}

// moveTo lets the chain reach block, as time passes.
func (s *staleFixture) moveTo(t *testing.T, block uint64) {
	t.Helper()
	now := s.chain.block()
	if block < now {
		t.Fatalf("moveTo %d: chain at %d", block, now)
	}
	time.Sleep(time.Duration(block-now) * testBlockTime)
	s.state().SetCurrentBlock(block)
}

// phaseCtx ends when the reveal phase of round starts, as the commit
// phase's context does.
func (s *staleFixture) phaseCtx(t *testing.T, round uint64) (context.Context, context.CancelFunc) {
	t.Helper()
	end := round*srL + srL/4
	return context.WithTimeout(context.Background(), time.Duration(end-s.chain.block())*testBlockTime)
}

func (s *staleFixture) commit(t *testing.T, round uint64) error {
	t.Helper()
	ctx, cancel := s.phaseCtx(t, round)
	defer cancel()
	return s.agent.handleCommit(ctx, round)
}

func (s *staleFixture) commits() int {
	n, _ := s.contract.counts()
	return n
}

func sampleWith(anchor []byte) SampleData {
	return SampleData{Anchor1: anchor, ReserveSampleHash: swarm.NewAddress(bytes.Repeat([]byte{0x5a}, swarm.HashSize)), StorageRadius: 1}
}

func (s *staleFixture) round(round uint64) RoundData {
	s.state().mtx.Lock()
	defer s.state().mtx.Unlock()
	return s.state().status.RoundData[round]
}

func (s *staleFixture) lines(msg string) int {
	return s.logs.count(`"msg"="` + msg + `"`)
}

const (
	lineStaleSample      = "not committing: the stored sample was taken against a different round anchor than the contract's; round data from before a renumbering or step back of the chain causes this"
	lineUnverified       = "not committing: the round anchor of a sample from before a restart or step back could not be read"
	lineTrustedUnchecked = "committing without checking the sample's round anchor: the read failed"
	lineKeyPending       = "a stored commit key differs from the round's anchor, but one of its commit transactions is pending or mined; keeping the key"
	lineKeyOnChain       = "a stored commit key differs from the round's anchor, but the contract reports a commit by this overlay in the round; keeping the key"
	lineKeyRemoved       = "removed a stored commit key made against a different round anchor than the contract's for this round; round data from before a renumbering or step back of the chain causes this"
)

// Tests 1 and 2: a sample loaded from the store with another round's
// anchor, and no fresh sample: (1) the node is not selected; (2) it is
// selected but evicting. No commit, the sample removed, counted.
func TestStaleSampleAfterRestart(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		playing  bool
		evicting time.Duration
	}{
		{"not selected", false, 0},
		{"selected, fresh sample skipped (evicting)", true, 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStaleFixture(t, srStart-50) // claim phase of r-1
				s.state().SetSampleData(srRound-1, sampleWith(anchorX), 0)
				s.evictingFor = tc.evicting
				s.restart(t)
				s.c.playing = tc.playing
				s.c.anchor = fixed(srStart, anchorY)

				if _, err := s.agent.handleSample(context.Background(), srRound-1); err != nil {
					t.Fatal(err)
				}
				s.moveTo(t, srStart+1)
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}

				if n := s.commits(); n != 0 {
					t.Fatalf("%d commits of a stale sample", n)
				}
				if _, ok := s.state().SampleData(srRound - 1); ok {
					t.Fatal("stale sample kept")
				}
				if v := staleCount(t, s.agent, "sample"); v != 1 {
					t.Fatalf("counter sample %v, want 1", v)
				}
				if n := s.lines(lineStaleSample); n != 1 {
					t.Fatalf("%d stale-sample lines", n)
				}
			})
		})
	}
}

// Test 3: a stale sample within one run, after a detected step back (case
// 3): the node sampled in round R's claim phase (anchor X), the heads
// step back into round R-1, are confirmed, and regain the record in R's
// claim phase. The contract's anchor of R+1 is Y: no commit.
func TestStaleSampleAfterDetectedStepBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const R = srRound
		s := newStaleFixture(t, R*srL+100)
		stepped := &steppedChain{fakeChain: s.chain}
		s.revealer.backend = stepped
		bo := NewBlockOrder(BlockOrderOptions{Store: s.store, BlockTime: func() time.Duration { return testBlockTime }, Length: s.revealer.roundLength})
		s.revealer.UseBlockOrder(bo)
		ctx := context.Background()
		s.revealer.realHead(ctx)
		time.Sleep(testBlockTime)
		s.revealer.realHead(ctx) // the record is R*L+100

		s.state().SetSampleData(R, sampleWith(anchorX), 0) // written this run

		stepped.setBack(120) // into round R-1
		s.revealer.realHead(ctx)
		time.Sleep(testBlockTime)
		s.revealer.realHead(ctx) // confirmed
		if !bo.SteppedBack() {
			t.Fatal("no step back")
		}
		stepped.setBack(0)
		time.Sleep(testBlockTime)
		s.revealer.realHead(ctx) // back at the record, still in R's claim phase
		if bo.SteppedBack() || !bo.MayPlay(0, R+1) {
			t.Fatal("step back not resolved")
		}

		s.c.anchor = fixed((R+1)*srL, anchorY)
		s.moveTo(t, (R+1)*srL+1)
		if err := s.commit(t, R+1); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits of the sample taken before the step back", n)
		}
	})
}

// Test 4: a stale sample within one run, no step-back report (case 2): the
// sample written this run has anchor X, the contract's is Y: no commit.
func TestStaleSampleUndetectedStepBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart+1)
		s.state().SetSampleData(srRound-1, sampleWith(anchorX), 0)
		s.c.anchor = fixed(srStart, anchorY)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits", n)
		}
		if v := staleCount(t, s.agent, "sample"); v != 1 {
			t.Fatalf("counter sample %v, want 1", v)
		}
	})
}

// Test 5: equal anchors, for a loaded sample and one written this run: the
// commit is sent with the sample's depth and hash, as on main, and its key
// stores the anchor.
func TestAnchorEqualCommits(t *testing.T) {
	t.Parallel()

	for _, loaded := range []bool{true, false} {
		name := map[bool]string{true: "loaded", false: "written this run"}[loaded]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStaleFixture(t, srStart+1)
				s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
				if loaded {
					s.restart(t)
				}
				rec := &obfusRecorder{anchorContract: s.c}
				s.agent.contracts = redistribution.Single(rec)
				s.c.anchor = fixed(srStart, anchorY)
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}
				if n := s.commits(); n != 1 {
					t.Fatalf("%d commits, want 1", n)
				}
				obfus := rec.last()
				key, ok := s.state().CommitKey(srRound)
				if !ok {
					t.Fatal("no key")
				}
				sample := sampleWith(anchorY)
				want, err := s.agent.wrapCommit(sample.StorageRadius, sample.ReserveSampleHash.Bytes(), key)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(obfus, want) {
					t.Fatal("the commit does not carry the sample's depth and hash")
				}
				if got := commitAnchor(s.state(), srRound); !bytes.Equal(got, anchorY) {
					t.Fatalf("CommitAnchor %x, want %x", got, anchorY)
				}
			})
		})
	}
}

// obfusRecorder records the obfuscated hash of each commit.
type obfusRecorder struct {
	*anchorContract
	mu     sync.Mutex
	hashes [][]byte
}

func (c *obfusRecorder) Commit(ctx context.Context, obfus []byte, round uint64, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
	c.mu.Lock()
	c.hashes = append(c.hashes, append([]byte(nil), obfus...))
	c.mu.Unlock()
	return c.anchorContract.Commit(ctx, obfus, round, hook)
}

func (c *obfusRecorder) last() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.hashes) == 0 {
		return nil
	}
	return c.hashes[len(c.hashes)-1]
}

// Test 6: the read is pinned to r x L: the contract answers Y there and Z
// at the latest block; a sample with anchor Y is committed.
func TestAnchorReadPinned(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart+1)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		s.restart(t)
		s.c.anchor = func(block uint64, _ int) ([]byte, error) {
			if block == srStart {
				return anchorY, nil
			}
			return anchorZ, nil
		}
		s.c.latest = anchorZ
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 1 {
			t.Fatalf("%d commits, want 1", n)
		}
		for _, r := range s.c.readLog() {
			if r.block != srStart {
				t.Fatalf("read at block %d, want %d", r.block, srStart)
			}
		}
	})
}

// Test 7: two JSON-RPC error answers, then an answer; the reads are one
// block time apart, and the loaded sample is committed.
func TestAnchorReadRetriesErrorAnswers(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		s.restart(t)
		s.c.anchor = func(_ uint64, n int) ([]byte, error) {
			if n <= 2 {
				return nil, rpcAnswerError("header not found")
			}
			return anchorY, nil
		}
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 1 {
			t.Fatalf("%d commits, want 1", n)
		}
		var inUse []anchorCall
		for _, r := range s.c.readLog() {
			if !r.elsewhere {
				inUse = append(inUse, r)
			}
		}
		if len(inUse) != 3 {
			t.Fatalf("%d reads, want 3", len(inUse))
		}
		for i := 1; i < len(inUse); i++ {
			if d := inUse[i].at.Sub(inUse[i-1].at); d != testBlockTime {
				t.Fatalf("read %d came %v after the one before, want one block time", i+1, d)
			}
		}
	})
}

// Test 8: no answer by the read deadline, for a loaded sample: no commit,
// counted as sample_unverified, the sample kept, no read at or after
// phase block 19.
func TestAnchorUnansweredUncheckedSample(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		s.restart(t)
		// every read before phase block 19 fails; a read after would
		// answer
		s.c.anchor = func(uint64, int) ([]byte, error) {
			if s.chain.block() < srDeadline {
				return nil, rpcAnswerError("missing trie node")
			}
			return anchorY, nil
		}
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits of an unchecked sample whose anchor was not read", n)
		}
		if v := staleCount(t, s.agent, "sample_unverified"); v != 1 {
			t.Fatalf("counter sample_unverified %v, want 1", v)
		}
		if _, ok := s.state().SampleData(srRound - 1); !ok {
			t.Fatal("sample removed")
		}
		reads := s.c.readLog()
		if len(reads) < 2 {
			t.Fatalf("%d reads", len(reads))
		}
		for _, r := range reads {
			if r.chainAt >= srDeadline {
				t.Fatalf("read at block %d, at or past the deadline %d", r.chainAt, srDeadline)
			}
		}
	})
}

// Test 9: no answer by the read deadline, for a sample written this run:
// committed, with one warning.
func TestAnchorUnansweredTrustedSample(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		s.c.anchor = failing(rpcAnswerError("missing trie node"))
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 1 {
			t.Fatalf("%d commits, want 1", n)
		}
		if n := s.lines(lineTrustedUnchecked); n != 1 {
			t.Fatalf("%d warnings, want 1", n)
		}
	})
}

// Test 9a: an error answer on the endpoint in use and a value elsewhere:
// committed at once. With no other endpoint, the read is made again a
// block time later.
func TestAnchorReadElsewhere(t *testing.T) {
	t.Parallel()

	t.Run("answer elsewhere", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStaleFixture(t, srStart)
			s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
			s.restart(t)
			s.c.anchor = failing(rpcAnswerError("header not found"))
			s.c.elsewhere = fixed(srStart, anchorY)
			start := time.Now()
			if err := s.commit(t, srRound); err != nil {
				t.Fatal(err)
			}
			if n := s.commits(); n != 1 {
				t.Fatalf("%d commits, want 1", n)
			}
			reads := s.c.readLog()
			if len(reads) != 2 || !reads[1].elsewhere || reads[1].at != start {
				t.Fatalf("reads %+v: want one in use, then one elsewhere at once", reads)
			}
		})
	})

	t.Run("no other endpoint", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStaleFixture(t, srStart)
			s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
			s.restart(t)
			s.c.anchor = func(_ uint64, n int) ([]byte, error) {
				if n == 1 {
					return nil, rpcAnswerError("header not found")
				}
				return anchorY, nil
			}
			start := time.Now()
			if err := s.commit(t, srRound); err != nil {
				t.Fatal(err)
			}
			if n := s.commits(); n != 1 {
				t.Fatalf("%d commits, want 1", n)
			}
			var inUse []anchorCall
			for _, r := range s.c.readLog() {
				if !r.elsewhere {
					inUse = append(inUse, r)
				}
			}
			if len(inUse) != 2 || inUse[1].at.Sub(start) != testBlockTime {
				t.Fatalf("reads %+v: want the second a block time later", inUse)
			}
		})
	})
}

// Test 9b: every read fails and the handler's context ends before the
// deadline: the loop returns at once, no further read, no commit.
func TestAnchorReadEndsWithContext(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0) // trusted
		s.c.anchor = failing(rpcAnswerError("header not found"))
		ctx, cancel := context.WithTimeout(context.Background(), 3*testBlockTime+testBlockTime/2)
		defer cancel()
		start := time.Now()
		if err := s.agent.handleCommit(ctx, srRound); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if d := time.Since(start); d != 3*testBlockTime+testBlockTime/2 {
			t.Fatalf("returned after %v, want at the context's end", d)
		}
		n := len(s.c.readLog())
		time.Sleep(30 * testBlockTime)
		if len(s.c.readLog()) != n {
			t.Fatal("read after the context ended")
		}
		if c := s.commits(); c != 0 {
			t.Fatalf("%d commits after the context ended", c)
		}
	})
}

// Test 10: a step-back report makes data written this run unchecked: a
// sample written, an unconfirmed step back reported and resolved, reads
// failing until the deadline: no commit.
func TestStepBackReportMakesSampleUnchecked(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart-50)
		stepped := &steppedChain{fakeChain: s.chain}
		s.revealer.backend = stepped
		bo := NewBlockOrder(BlockOrderOptions{Store: s.store, BlockTime: func() time.Duration { return testBlockTime }, Length: s.revealer.roundLength})
		s.revealer.UseBlockOrder(bo)
		ctx := context.Background()
		s.revealer.realHead(ctx)
		time.Sleep(testBlockTime)
		s.revealer.realHead(ctx)

		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)

		stepped.setBack(70)
		s.revealer.realHead(ctx) // reported, unconfirmed
		stepped.setBack(0)
		time.Sleep(testBlockTime)
		s.revealer.realHead(ctx) // resolved in round r-1
		if bo.SteppedBack() || !bo.MayPlay(0, srRound) {
			t.Fatal("step back not resolved")
		}

		s.c.anchor = failing(rpcAnswerError("missing trie node"))
		s.moveTo(t, srStart)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits of a sample written before a step-back report", n)
		}
	})
}

// Test 10, for a forward jump: a jump report makes a sample written this
// run unchecked, so a read failing until the deadline refuses it.
func TestForwardJumpMakesSampleUnchecked(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart-500)
		bo := NewBlockOrder(BlockOrderOptions{Store: s.store, BlockTime: func() time.Duration { return testBlockTime }, Length: s.revealer.roundLength})
		s.revealer.UseBlockOrder(bo)
		ctx := context.Background()
		s.revealer.realHead(ctx)
		time.Sleep(testBlockTime)
		s.revealer.realHead(ctx)

		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)

		// 420 blocks in one block time: more than max(2 rounds, 4 x 1)
		s.chain.mu.Lock()
		s.chain.baseBlock += 420
		s.chain.mu.Unlock()
		jumps := gaugeValue(t, bo.metrics.BlockForwardJumps)
		s.revealer.realHead(ctx)
		if gaugeValue(t, bo.metrics.BlockForwardJumps) != jumps+1 {
			t.Fatal("no forward jump reported")
		}
		if bo.SteppedBack() || !bo.MayPlay(0, srRound) {
			t.Fatal("the jump stopped play")
		}

		s.c.anchor = failing(rpcAnswerError("missing trie node"))
		s.moveTo(t, srStart)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits of a sample written before a forward-jump report", n)
		}
		if v := staleCount(t, s.agent, "sample_unverified"); v != 1 {
			t.Fatalf("counter sample_unverified %v, want 1", v)
		}
	})
}

// staleKeyFixture stores, before a restart, a commit key for round r with
// CommitAnchor X and one commit hash (looked up as commitStatus, or not
// listed when listed is false); revealed adds HasRevealed and two reveal
// hashes. After the restart a sample for r-1 with anchor Y is written, and
// the contract's anchor is Y.
func staleKeyFixture(t *testing.T, listed bool, commitStatus transaction.TxState, revealed bool) (*staleFixture, common.Hash) {
	t.Helper()
	s := newStaleFixture(t, srStart+1)
	setKeyWithAnchor(t, s.state(), srRound, []byte("old key"), anchorX)
	var h common.Hash
	if listed {
		h = s.txs.newHash()
		s.txs.set(h, commitStatus)
		if err := s.state().SetCommitTx(srRound, h); err != nil {
			t.Fatal(err)
		}
	}
	if revealed {
		for range 2 {
			if err := s.state().AddRevealTx(srRound, s.txs.newHash(), srReveal); err != nil {
				t.Fatal(err)
			}
		}
		s.state().SetHasRevealed(srRound)
	}
	s.state().SetSampleData(srRound, sampleWith(anchorX), 0) // a stale sample of round r too
	s.restart(t)
	s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
	s.c.anchor = fixed(srStart, anchorY)
	return s, h
}

// Test 11: a stale key, no commit on chain: the entry of round r is
// deleted and a commit is sent with a new key whose CommitAnchor is Y.
func TestStaleKeyRemovedAndCommitted(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s, _ := staleKeyFixture(t, true, transaction.TxNotFound, true)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 1 {
			t.Fatalf("%d commits, want 1", n)
		}
		if n := s.c.estimateCount(); n != 1 {
			t.Fatalf("%d commit estimates, want 1", n)
		}
		key, ok := s.state().CommitKey(srRound)
		if !ok || bytes.Equal(key, []byte("old key")) {
			t.Fatal("the stale key was not replaced")
		}
		if got := commitAnchor(s.state(), srRound); !bytes.Equal(got, anchorY) {
			t.Fatalf("CommitAnchor %x, want %x", got, anchorY)
		}
		rd := s.round(srRound)
		if rd.HasRevealed || len(rd.RevealTxs) != 0 || rd.SampleData != nil {
			t.Fatalf("stale entry kept: %+v", rd)
		}
		if v := staleCount(t, s.agent, "commit_key"); v != 1 {
			t.Fatalf("counter commit_key %v, want 1", v)
		}
		if n := s.lines(lineKeyRemoved); n != 1 {
			t.Fatalf("%d removal lines", n)
		}

		// the reveal phase reveals with the new key
		s.moveTo(t, srReveal+1)
		if !s.revealer.revealUntil(context.Background(), srRound) {
			t.Fatal("not revealed")
		}
		if _, reveals := s.contract.counts(); reveals != 1 || !bytes.Equal(s.contract.revealKeys[0], key) {
			t.Fatalf("%d reveals, or revealed with another key", reveals)
		}
	})
}

// The rechecks under commitGate in checkStaleKey (nit M8, M9): a commit of
// the round in progress, or a key that is no longer the one checked, keeps
// the round's entry. handleCommit holds commitLock, so neither can happen
// through it; the rechecks guard any other caller.
func TestCheckStaleKeyRechecks(t *testing.T) {
	t.Parallel()

	for _, tc := range []string{"commit in progress", "key replaced"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, _ := staleKeyFixture(t, true, transaction.TxNotFound, false)
				key := []byte("old key")
				switch tc {
				case "commit in progress":
					s.revealer.commitGate.Lock()
					s.revealer.inProgress[srRound] = struct{}{}
					s.revealer.commitGate.Unlock()
				case "key replaced":
					key = []byte("another key")
				}
				outcome, err := s.revealer.checkStaleKey(context.Background(), srRound, key)
				if err != nil || outcome != staleKeyKept {
					t.Fatalf("outcome %v, error %v; want kept", outcome, err)
				}
				if got, ok := s.state().CommitKey(srRound); !ok || !bytes.Equal(got, []byte("old key")) {
					t.Fatal("entry deleted")
				}
			})
		})
	}
}

// Test 11a: a stale-looking key whose commit transaction is pending or
// mined, or whose lookup fails: the key kept, no commit estimate, no new key.
func TestStaleKeyCommitStillPending(t *testing.T) {
	t.Parallel()

	for _, tc := range []string{"pending", "mined", "lookup error"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, h := staleKeyFixture(t, true, transaction.TxPending, false)
				if tc == "mined" {
					s.txs.set(h, transaction.TxMined)
				}
				if tc == "lookup error" {
					s.txs.set(h, transaction.TxNotFound)
					s.txs.mu.Lock()
					s.txs.lookupErrs = map[common.Hash]error{h: errors.New("connection refused")}
					s.txs.mu.Unlock()
				}
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}
				if n := s.commits(); n != 0 {
					t.Fatalf("%d commits", n)
				}
				if n := s.c.estimateCount(); n != 0 {
					t.Fatalf("%d commit estimates", n)
				}
				if key, _ := s.state().CommitKey(srRound); !bytes.Equal(key, []byte("old key")) {
					t.Fatal("key not kept")
				}
				if v := staleCount(t, s.agent, "commit_key_kept"); v != 1 {
					t.Fatalf("counter commit_key_kept %v, want 1", v)
				}
				if n := s.lines(lineKeyPending); n != 1 {
					t.Fatalf("%d lines", n)
				}
			})
		})
	}
}

// Test 12: a stale-looking key whose commit the contract reports
// (AlreadyCommitted): no new key, no commit, the key kept and trusted, and
// the reveal phase reveals with it as on main.
func TestStaleKeyCommitOnChain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s, _ := staleKeyFixture(t, false, 0, false)
		already := contractRevert(t, "AlreadyCommitted")
		s.c.estimate = func() error { return already }
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits", n)
		}
		if key, _ := s.state().CommitKey(srRound); !bytes.Equal(key, []byte("old key")) {
			t.Fatal("key not kept")
		}
		if keyUnchecked(s.state(), srRound) {
			t.Fatal("key still unchecked")
		}
		if v := staleCount(t, s.agent, "commit_key_kept"); v != 1 {
			t.Fatalf("counter commit_key_kept %v, want 1", v)
		}
		if n := s.lines(lineKeyOnChain); n != 1 {
			t.Fatalf("%d lines", n)
		}
		s.moveTo(t, srReveal+1)
		if !s.revealer.revealUntil(context.Background(), srRound) {
			t.Fatal("not revealed")
		}
		if !bytes.Equal(s.contract.revealKeys[0], []byte("old key")) {
			t.Fatal("revealed with another key")
		}
	})
}

// Test 13: the commit estimate errs or reverts otherwise: the key kept,
// the round skipped.
func TestStaleKeyEstimateError(t *testing.T) {
	t.Parallel()

	for _, tc := range []string{"error", "other revert"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, _ := staleKeyFixture(t, true, transaction.TxNotFound, false)
				err := errors.New("connection refused")
				if tc == "other revert" {
					err = contractRevert(t, "CommitRoundNotStarted")
				}
				s.c.estimate = func() error { return err }
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}
				if n := s.commits(); n != 0 {
					t.Fatalf("%d commits", n)
				}
				if key, _ := s.state().CommitKey(srRound); !bytes.Equal(key, []byte("old key")) {
					t.Fatal("key not kept")
				}
			})
		})
	}
}

// Test 14: an unchecked key whose anchor matches: no commit, the entry
// unchanged, the key trusted (a commit published again in the round makes
// no second read), and the reveal as on main.
func TestUncheckedKeyAnchorEqual(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart+1)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		setKeyWithAnchor(t, s.state(), srRound, []byte("key"), anchorY)
		s.restart(t)
		before := s.round(srRound)
		s.c.anchor = fixed(srStart, anchorY)

		for range 2 {
			if err := s.commit(t, srRound); err != nil {
				t.Fatal(err)
			}
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits", n)
		}
		if n := len(s.c.readLog()); n != 1 {
			t.Fatalf("%d reads, want 1", n)
		}
		if keyUnchecked(s.state(), srRound) {
			t.Fatal("key still unchecked")
		}
		after := s.round(srRound)
		bb, _ := json.Marshal(before)
		ab, _ := json.Marshal(after)
		if !bytes.Equal(bb, ab) {
			t.Fatalf("entry changed:\n%s\n%s", bb, ab)
		}
		s.moveTo(t, srReveal+1)
		if !s.revealer.revealUntil(context.Background(), srRound) || !bytes.Equal(s.contract.revealKeys[0], []byte("key")) {
			t.Fatal("not revealed with the key")
		}
	})
}

// Test 15: an unchecked key without CommitAnchor (stored by an earlier
// build): no read, the round skipped as on main.
func TestUncheckedKeyWithoutAnchor(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart+1)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		if err := s.state().SetCommitKey(srRound, []byte("key")); err != nil {
			t.Fatal(err)
		}
		s.restart(t)
		s.c.anchor = fixed(srStart, anchorY)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := len(s.c.readLog()); n != 0 {
			t.Fatalf("%d reads", n)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits", n)
		}
	})
}

// Test 16: an unchecked key whose anchor cannot be read by the deadline:
// the key kept, the round skipped, still unchecked.
func TestUncheckedKeyUnanswered(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s, _ := staleKeyFixture(t, true, transaction.TxNotFound, false)
		s.c.anchor = failing(rpcAnswerError("missing trie node"))
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if n := s.commits(); n != 0 {
			t.Fatalf("%d commits", n)
		}
		if n := s.c.estimateCount(); n != 0 {
			t.Fatalf("%d estimates", n)
		}
		if key, _ := s.state().CommitKey(srRound); !bytes.Equal(key, []byte("old key")) {
			t.Fatal("key not kept")
		}
		if !keyUnchecked(s.state(), srRound) {
			t.Fatal("key no longer unchecked")
		}
	})
}

// Test 17: the reveal path is not checked: an unchecked key with a
// mismatching CommitAnchor, the node started in the round's reveal phase,
// reveals with it; no anchor read and no commit estimate.
func TestRevealPathNotChecked(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srReveal+2)
		s.state().SetSampleData(srRound-1, sampleWith(anchorX), 0)
		setKeyWithAnchor(t, s.state(), srRound, []byte("key"), anchorX)
		s.restart(t)
		s.c.anchor = fixed(srStart, anchorY)

		ctx, cancel := context.WithTimeout(context.Background(), 30*testBlockTime)
		defer cancel()
		if err := s.agent.handleReveal(ctx, srRound); err != nil {
			t.Fatal(err)
		}
		if _, reveals := s.contract.counts(); reveals != 1 || !bytes.Equal(s.contract.revealKeys[0], []byte("key")) {
			t.Fatalf("%d reveals", reveals)
		}
		if n := len(s.c.readLog()); n != 0 {
			t.Fatalf("%d anchor reads on the reveal path", n)
		}
		if n := s.c.estimateCount(); n != 0 {
			t.Fatalf("%d estimates on the reveal path", n)
		}
	})
}

// Test 18: a restart with --resync in the commit phase after a commit: the
// anchor matches, the key is kept and the reveal is mined.
func TestResyncRestartAfterCommit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart+1)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		s.c.anchor = fixed(srStart, anchorY)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		key, ok := s.state().CommitKey(srRound)
		if !ok || s.commits() != 1 {
			t.Fatal("no commit")
		}

		s.moveTo(t, srStart+5)
		s.restart(t)
		if err := ClearHighestHead(s.store); err != nil {
			t.Fatal(err)
		}
		s.revealer.UseBlockOrder(NewBlockOrder(BlockOrderOptions{Store: s.store, BlockTime: func() time.Duration { return testBlockTime }, Length: s.revealer.roundLength}))
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.state().CommitKey(srRound); !bytes.Equal(got, key) {
			t.Fatal("key not kept")
		}
		if s.commits() != 1 {
			t.Fatal("a second commit")
		}
		s.moveTo(t, srReveal+1)
		if !s.revealer.revealUntil(context.Background(), srRound) || !bytes.Equal(s.contract.revealKeys[0], key) {
			t.Fatal("not revealed with the key")
		}
	})
}

// statusSyncStore records the stored status at each synced write.
type statusSyncStore struct {
	storage.StateStorer
	mu    sync.Mutex
	syncs [][]byte
}

func (s *statusSyncStore) PutSync(key string, obj any) error {
	if key == redistributionStatusKey {
		b, err := json.Marshal(obj)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.syncs = append(s.syncs, b)
		s.mu.Unlock()
	}
	return s.StateStorer.PutSync(key, obj)
}

// Test 19: beginCommit stores CommitAnchor in the key's synced write,
// before the send; the status round-trips through JSON; stored status
// without the field loads with nil; RemoveCommitKey clears it.
func TestCommitAnchorFormat(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := &statusSyncStore{StateStorer: mock.NewStateStore()}
		txs := newFakeTxs()
		chain := newFakeChain(srStart + 1)
		f := &revealFixture{store: store, chain: chain, txs: txs, contract: &fakeContract{txs: txs, chain: chain}, blocksPerRound: srL}
		s := &staleFixture{revealFixture: f, c: &anchorContract{fakeContract: f.contract}, logs: &lockedBuffer{}}
		s.restart(t)
		s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
		s.c.anchor = fixed(srStart, anchorY)
		var atSend int
		s.contract.commitPre = func(context.Context, int) error {
			store.mu.Lock()
			atSend = len(store.syncs)
			store.mu.Unlock()
			return nil
		}
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		first := store.syncs[0]
		store.mu.Unlock()
		if atSend < 1 {
			t.Fatal("no synced write before the send")
		}
		var st Status
		if err := json.Unmarshal(first, &st); err != nil {
			t.Fatal(err)
		}
		rd := st.RoundData[srRound]
		if rd.CommitKey == nil || !bytes.Equal(commitAnchorOf(rd), anchorY) {
			t.Fatalf("the key's synced write holds key %x anchor %x", rd.CommitKey, commitAnchorOf(rd))
		}

		// round trip
		s.restart(t)
		if got := commitAnchor(s.state(), srRound); !bytes.Equal(got, anchorY) {
			t.Fatalf("after a restart CommitAnchor %x", got)
		}
		// a status without the field
		plain := NewStatus()
		plain.RoundData[3] = RoundData{CommitKey: []byte("k")}
		b, _ := json.Marshal(plain)
		var back Status
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if commitAnchorOf(back.RoundData[3]) != nil {
			t.Fatal("CommitAnchor not nil")
		}
		if err := s.state().RemoveCommitKey(srRound); err != nil {
			t.Fatal(err)
		}
		if commitAnchor(s.state(), srRound) != nil {
			t.Fatal("RemoveCommitKey kept CommitAnchor")
		}
	})
}

// Test 20: only the sample field is cleared: round r-1 holds a key and a
// mined reveal of the current history next to the stale sample.
func TestStaleSampleClearsOnlySample(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := newStaleFixture(t, srStart+1)
		s.state().SetSampleData(srRound-1, sampleWith(anchorX), 0)
		if err := s.state().SetCommitKey(srRound-1, []byte("prev key")); err != nil {
			t.Fatal(err)
		}
		reveal := s.txs.newHash()
		if err := s.state().AddRevealTx(srRound-1, reveal, srStart-100); err != nil {
			t.Fatal(err)
		}
		s.state().SetHasRevealed(srRound - 1)
		s.c.anchor = fixed(srStart, anchorY)
		if err := s.commit(t, srRound); err != nil {
			t.Fatal(err)
		}
		rd := s.round(srRound - 1)
		if rd.SampleData != nil {
			t.Fatal("stale sample kept")
		}
		if !bytes.Equal(rd.CommitKey, []byte("prev key")) || !rd.HasRevealed || len(rd.RevealTxs) != 1 || rd.RevealTxs[0] != reveal {
			t.Fatalf("more than the sample cleared: %+v", rd)
		}
	})
}

// Test 21: no anchor read before the round and block order checks: during
// an unresolved step back, for a sample and for a key.
func TestNoAnchorReadWhileSteppedBack(t *testing.T) {
	t.Parallel()

	for _, withKey := range []bool{false, true} {
		t.Run(map[bool]string{false: "sample", true: "key"}[withKey], func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStaleFixture(t, srStart+1)
				s.state().SetSampleData(srRound-1, sampleWith(anchorX), 0)
				if withKey {
					setKeyWithAnchor(t, s.state(), srRound, []byte("key"), anchorX)
				}
				s.restart(t)
				stepped := &steppedChain{fakeChain: s.chain}
				s.revealer.backend = stepped
				bo := NewBlockOrder(BlockOrderOptions{Store: s.store, BlockTime: func() time.Duration { return testBlockTime }, Length: s.revealer.roundLength})
				s.revealer.UseBlockOrder(bo)
				ctx := context.Background()
				s.revealer.realHead(ctx)
				time.Sleep(testBlockTime)
				s.revealer.realHead(ctx)
				stepped.setBack(100)
				s.revealer.realHead(ctx)
				if bo.MayPlay(0, srRound) {
					t.Fatal("no step back")
				}
				s.c.anchor = fixed(srStart, anchorY)
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}
				if n := len(s.c.readLog()); n != 0 {
					t.Fatalf("%d anchor reads during a step back", n)
				}
				if err := s.revealer.Close(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// Test 22: one line per round and kind, whatever the number of commit
// handler calls in the round.
func TestStaleLinesOncePerRound(t *testing.T) {
	t.Parallel()

	t.Run("sample_unverified", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStaleFixture(t, srStart)
			s.state().SetSampleData(srRound-1, sampleWith(anchorY), 0)
			s.restart(t)
			s.c.anchor = failing(rpcAnswerError("missing trie node"))
			for range 3 {
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}
			}
			if n := s.lines(lineUnverified); n != 1 {
				t.Fatalf("%d lines, want 1", n)
			}
			if v := staleCount(t, s.agent, "sample_unverified"); v != 1 {
				t.Fatalf("counter %v, want 1", v)
			}
		})
	})

	t.Run("commit_key_kept", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s, _ := staleKeyFixture(t, true, transaction.TxPending, false)
			for range 3 {
				if err := s.commit(t, srRound); err != nil {
					t.Fatal(err)
				}
			}
			if n := s.lines(lineKeyPending); n != 1 {
				t.Fatalf("%d lines, want 1", n)
			}
			if v := staleCount(t, s.agent, "commit_key_kept"); v != 1 {
				t.Fatalf("counter %v, want 1", v)
			}
		})
	})
}
