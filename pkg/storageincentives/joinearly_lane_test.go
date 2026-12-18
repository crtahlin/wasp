// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	resmock "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// The join-early lane's tests (#1001, docs/experiments/join-early-contract/
// spec.md, the Measurement section's unit tests). Rounds are 48 blocks:
// commit 0-11, reveal 12-23, claim 24-47; watch block 5, so a commit seen
// at block-in-round 5 counts from 7 and the cap is 48/4 - 3 = 9.

const (
	ljL     = ptBlocksPerRound
	ljWatch = 5
	ljRound = 10 // the commit round the tests play
)

var ljLaneAddr = common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")

// callLog records the order of contract calls across the fakes.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (c *callLog) add(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, s)
}

func (c *callLog) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *callLog) count(s string) int {
	n := 0
	for _, x := range c.list() {
		if x == s {
			n++
		}
	}
	return n
}

// laneFakeContract is a redistribution contract that records its calls.
type laneFakeContract struct {
	name     string
	log      *callLog
	chain    *fakeChain
	mu       sync.Mutex
	playing  bool
	playErr  error
	playHang bool
	winHang  chan struct{}
	// anchorErr fails RoundAnchorAt and RoundAnchorAtElsewhere.
	anchorErr error
	salt      []byte
	winner    bool
	// round answers CurrentRound; nil fails it.
	round     func() uint64
	commitAt  []uint64 // blocks the commits were sent at
	claimErr  error
	saltReads int
}

func (c *laneFakeContract) ReserveSalt(context.Context) ([]byte, error) {
	c.mu.Lock()
	c.saltReads++
	c.mu.Unlock()
	c.log.add("salt:" + c.name)
	return c.salt, nil
}

func (c *laneFakeContract) IsPlaying(ctx context.Context, _ uint8) (bool, error) {
	c.log.add("play:" + c.name)
	c.mu.Lock()
	hang := c.playHang
	c.playHang = false // only the first call hangs
	c.mu.Unlock()
	if hang {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return c.playing, c.playErr
}

func (c *laneFakeContract) IsWinner(context.Context) (bool, error) {
	c.log.add("winner:" + c.name)
	if c.winHang != nil {
		<-c.winHang
	}
	return c.winner, nil
}

func (c *laneFakeContract) Claim(context.Context, redistribution.ChunkInclusionProofs, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	c.log.add("claim:" + c.name)
	if c.claimErr != nil {
		return common.Hash{}, c.claimErr
	}
	return common.Hash{3}, nil
}

func (c *laneFakeContract) Commit(_ context.Context, _ []byte, round uint64, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
	c.log.add("commit:" + c.name)
	h := common.Hash{1, byte(round)}
	if hook != nil {
		if err := hook(h); err != nil {
			return common.Hash{}, err
		}
	}
	c.mu.Lock()
	c.commitAt = append(c.commitAt, c.chain.block())
	c.mu.Unlock()
	return h, nil
}

func (c *laneFakeContract) Reveal(context.Context, uint8, []byte, []byte, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	c.log.add("reveal:" + c.name)
	return common.Hash{2}, nil
}

func (c *laneFakeContract) CurrentRound(context.Context) (uint64, error) {
	if c.round == nil {
		return 0, errors.New("no round")
	}
	return c.round(), nil
}

func (c *laneFakeContract) RoundAnchorAt(ctx context.Context, _ uint64) ([]byte, error) {
	if c.anchorErr != nil {
		return nil, c.anchorErr
	}
	return c.ReserveSalt(ctx)
}

func (c *laneFakeContract) RoundAnchorAtElsewhere(ctx context.Context, _ uint64) ([]byte, error) {
	if c.anchorErr != nil {
		return nil, c.anchorErr
	}
	return c.ReserveSalt(ctx)
}

func (c *laneFakeContract) EstimateCommit(context.Context, uint64) error { return nil }

func (c *laneFakeContract) commits() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]uint64(nil), c.commitAt...)
}

// fakeLogs answers eth_getLogs with Committed events.
type fakeLogs struct {
	mu    sync.Mutex
	evs   []joinearly.CommitEvent
	err   error
	calls int
}

func (f *fakeLogs) add(round uint64, overlay common.Hash, block uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evs = append(f.evs, joinearly.CommitEvent{Round: round, Overlay: overlay, Block: block})
}

func (f *fakeLogs) FilterLogs(_ context.Context, q ethereum.FilterQuery) ([]types.Log, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	var out []types.Log
	for _, ev := range f.evs {
		if ev.Block < q.FromBlock.Uint64() || ev.Block > q.ToBlock.Uint64() || q.Topics[0][0] != joinearly.CommittedTopic {
			continue
		}
		data := make([]byte, 96)
		new(big.Int).SetUint64(ev.Round).FillBytes(data[:32])
		copy(data[32:64], ev.Overlay[:])
		out = append(out, types.Log{Address: q.Addresses[0], Topics: []common.Hash{joinearly.CommittedTopic}, Data: data, BlockNumber: ev.Block})
	}
	return out, nil
}

// agentChain is fakeChain with what the agent's funds check reads.
type agentChain struct {
	*fakeChain
	balance *big.Int
}

func (c agentChain) BalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	if c.balance != nil {
		return c.balance, nil
	}
	return big.NewInt(1_000_000_000_000), nil
}

func (agentChain) SuggestedFeeAndTip(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
	return big.NewInt(1), big.NewInt(1), nil
}

type laneHarness struct {
	chain  *fakeChain
	log    *callLog
	main   *laneFakeContract
	laneC  *laneFakeContract
	other  *laneFakeContract // a contract at another address
	logs   *fakeLogs
	state  *RedistributionState
	agent  *Agent
	lane   *JoinEarly
	own    common.Hash
	gate   *fakeGate
	txs    transaction.Service
	stored map[common.Hash]*transaction.StoredTransaction
}

type fakeGate struct {
	mu sync.Mutex
	ok bool
}

func (g *fakeGate) MayPlay(context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ok
}

type laneOpts struct {
	precedence uint64
	play       bool
	reserve    []resmock.Option
	watch      uint64      // the watch-blocks setting; 0 is ljWatch
	order      *BlockOrder // a real block order check on the main Revealer
	watchUnset bool        // the watch-blocks setting left unset
	balance    *big.Int    // the node's balance; nil is plenty
	noLane     bool        // the lane has no compiled-in address (Sepolia, refused)
	chain      *ChainState // set on the main Revealer before the lane is built
}

func newLaneHarness(t *testing.T, block uint64, o laneOpts) *laneHarness {
	t.Helper()
	h := &laneHarness{
		chain:  newFakeChain(block),
		log:    &callLog{},
		logs:   &fakeLogs{},
		gate:   &fakeGate{ok: true},
		stored: make(map[common.Hash]*transaction.StoredTransaction),
	}
	salt := []byte{9}
	h.main = &laneFakeContract{name: "main", log: h.log, chain: h.chain, playing: true, salt: salt}
	h.laneC = &laneFakeContract{name: "lane", log: h.log, chain: h.chain, playing: true, salt: salt}
	h.other = &laneFakeContract{name: "other", log: h.log, chain: h.chain, playing: true, salt: salt}
	var mu sync.Mutex
	h.txs = transactionmock.New(transactionmock.WithStoredTransactionFunc(func(txHash common.Hash) (*transaction.StoredTransaction, error) {
		mu.Lock()
		defer mu.Unlock()
		if st, ok := h.stored[txHash]; ok {
			return st, nil
		}
		return nil, errors.New("not stored")
	}))
	store := mock.NewStateStore()
	state, err := NewRedistributionState(log.Noop, common.Address{}, store, erc20mock.New(), h.txs)
	if err != nil {
		t.Fatal(err)
	}
	state.SetFullySynced(true)
	state.SetHealthy(true)
	h.state = state
	rv := NewRevealer(state, redistribution.Single(h.main), h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
	if o.chain != nil {
		rv.SetChain(*o.chain)
	}
	if o.order != nil {
		rv.UseBlockOrder(o.order)
	}
	overlay := swarm.RandAddress(t)
	h.own = common.BytesToHash(overlay.Bytes())
	watch := o.watch
	switch {
	case o.watchUnset:
		watch = 0
	case watch == 0:
		watch = ljWatch
	}
	settings := joinearly.Options{Enabled: true, WatchBlocks: watch, PrecedenceRounds: o.precedence}
	lane := joinearly.Lane{Address: ljLaneAddr, UntilRound: 1000}
	var contract redistribution.Contract = h.laneC
	if o.noLane {
		lane, contract = joinearly.Lane{}, nil
	}
	je, err := NewJoinEarly(JoinEarlyOptions{
		Settings: settings, Lane: lane, Play: o.play, Contract: contract,
		ForAddress: func(common.Address) redistribution.Contract { return h.other },
		Main:       rv, Logs: h.logs, Overlay: overlay, Logger: log.Noop,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.lane = je
	reserve := resmock.NewReserve(append([]resmock.Option{resmock.WithRadius(1), resmock.WithSample(storer.RandSample(t, nil))}, o.reserve...)...)
	h.agent = &Agent{
		logger: log.Noop, metrics: newMetrics(), backend: agentChain{fakeChain: h.chain, balance: o.balance},
		blockTime: func() time.Duration { return testBlockTime }, contracts: redistribution.Single(h.main),
		revealer: rv, state: state, overlay: overlay, rounds: StatedRoundTracker(ljL, nil),
		store: reserve, chainStateGetter: &postage.NoOpBatchStore{}, lane: je, quit: make(chan struct{}),
	}
	h.agent.UseOverlayCheck(h.gate)
	testutil.CleanupCloser(t, je.revealer)
	return h
}

// storeSample stores a lane sample for commit round r, marked or not.
func (h *laneHarness) storeSample(r uint64, marked bool) {
	h.lane.state.SetSampleData(r-1, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
	if !marked {
		// as a sample loaded from the store at start (#933's unchecked)
		h.lane.state.markUnchecked()
	}
}

func skips(t *testing.T, l *JoinEarly, reason string) float64 {
	t.Helper()
	return gaugeValue(t, l.metrics.Skips.WithLabelValues(reason))
}

// commitPhaseCtx ends at the round's reveal start, as the phase does.
func commitPhaseCtx(t *testing.T, h *laneHarness, r uint64) context.Context {
	t.Helper()
	end := r*ljL + ljL/4
	d := time.Duration(end-h.chain.block()) * testBlockTime
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// TestJoinNeedsOtherCommit: with a lane sample, precedence and no
// qualifying commit, the lane does not commit (spec section 1). Mutation
// caught: dropping condition 2.
func TestJoinNeedsOtherCommit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{precedence: 4, play: true})
		h.storeSample(ljRound, true)
		h.lane.recordEvidence([]joinearly.CommitEvent{{Round: ljRound - 1, Overlay: common.Hash{5}}}, ljRound-1, ljRound-1)
		if !h.lane.precedence(ljRound) {
			t.Fatal("no precedence")
		}
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 0 {
			t.Fatalf("%d lane commits without another overlay's commit", n)
		}
		if got := skips(t, h.lane, skipNoOtherCommit); got != 1 {
			t.Fatalf("no_other_commit %v, want 1", got)
		}
	})
}

// TestJoinIgnoresOwnOverlay: the node's own commit satisfies neither
// condition 2 nor precedence. Mutation caught: counting the own overlay.
func TestJoinIgnoresOwnOverlay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{precedence: 4, play: true})
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, h.own, ljRound*ljL+1)
		h.lane.recordEvidence([]joinearly.CommitEvent{{Round: ljRound - 1, Overlay: h.own}}, ljRound-1, ljRound-1)
		if h.lane.precedence(ljRound) {
			t.Fatal("own overlay gave precedence")
		}
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 0 {
			t.Fatalf("%d lane commits on the node's own commit", n)
		}
	})
}

// TestJoinWatchBlock: another overlay's commit at the watch block joins,
// once 2 blocks deep; at the watch block + 1 it does not. Mutations
// caught: < for <=; ignoring the log's block; dropping the depth rule.
func TestJoinWatchBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   uint64
		join bool
	}{
		{"at the watch block", ljWatch, true},
		{"after the watch block", ljWatch + 1, false},
		// the largest valid watch block, L/4 - 5 (7 at 48): a setting
		// above it is capped there, and the lane's commit still comes by
		// the last commit block, L/4 - 2
		{"at the largest valid watch block", 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				o := laneOpts{play: true}
				if tc.at == 7 {
					o.watch = 30
				}
				h := newLaneHarness(t, ljRound*ljL, o)
				h.storeSample(ljRound, true)
				logBlock := ljRound*ljL + tc.at
				h.logs.add(ljRound, common.Hash{7}, logBlock)
				h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
				commits := h.laneC.commits()
				if !tc.join {
					if len(commits) != 0 {
						t.Fatalf("joined on a commit after the watch block")
					}
					if got := skips(t, h.lane, skipWatchWindowOver); got != 1 {
						t.Fatalf("watch_window_over %v, want 1", got)
					}
					return
				}
				if len(commits) != 1 {
					t.Fatalf("%d lane commits, want 1", len(commits))
				}
				if commits[0] < logBlock+joinEarlyDepth {
					t.Fatalf("committed at block %d, before the other commit at %d was %d blocks deep", commits[0], logBlock, joinEarlyDepth)
				}
				if last := uint64(ljRound*ljL + ljL/4 - 2); commits[0] > last {
					t.Fatalf("committed at block %d, after the last commit block %d", commits[0], last)
				}
				if got := gaugeValue(t, h.lane.metrics.Joins); got != 1 {
					t.Fatalf("joins %v, want 1", got)
				}
			})
		})
	}
}

// TestJoinWatchBlockDefaultIsMax: an unset watch block is the largest valid
// value for the round length, L/4 - 5 (7 at 48): a commit there is
// answered, by the last commit block; a commit one block later is in the
// blind spot and is not (spec section 1). Mutation caught: a fixed default
// below the maximum.
func TestJoinWatchBlockDefaultIsMax(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at   uint64
		join bool
	}{{ljL/4 - 5, true}, {ljL/4 - 4, false}} {
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true, watchUnset: true})
			h.storeSample(ljRound, true)
			h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+tc.at)
			h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
			commits := h.laneC.commits()
			if tc.join != (len(commits) == 1) {
				t.Fatalf("commit at block-in-round %d: %d lane commits, want join %v", tc.at, len(commits), tc.join)
			}
			if tc.join && commits[0] > ljRound*ljL+ljL/4-2 {
				t.Fatalf("committed at block %d, after the last commit block", commits[0])
			}
		})
	}
}

// TestJoinRPCErrorSkips: a failing eth_getLogs gives no lane commit and an
// rpc_error skip, and the lane gives up right after the watch block, so it
// holds nothing of the main play. Mutation caught: treating an error as a
// commit seen.
func TestJoinRPCErrorSkips(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+2)
		h.logs.err = errors.New("eth_getLogs: limit exceeded")
		start := h.chain.block()
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 0 {
			t.Fatal("joined without a successful read")
		}
		if got := skips(t, h.lane, skipRPCError); got != 1 {
			t.Fatalf("rpc_error %v, want 1", got)
		}
		if got := gaugeValue(t, h.lane.metrics.ReadErrors.WithLabelValues("watch")); got == 0 {
			t.Fatal("no watch read error counted")
		}
		if end := h.chain.block(); end > start+ljWatch+joinEarlyDepth+2 {
			t.Fatalf("lane waited until block-in-round %d", end-start)
		}
	})
}

// TestJoinAnyOverlayAfterFreeze: overlay A commits in rounds 1 to 3, none
// in 4 and 5, a new overlay B from round 6; precedence holds through round
// 7 and the lane joins B in round 6. Mutation caught: keying the evidence
// to the first overlay seen.
func TestJoinAnyOverlayAfterFreeze(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, 6*ljL, laneOpts{precedence: 4, play: true})
		a, b := common.Hash{0xa}, common.Hash{0xb}
		h.lane.recordEvidence([]joinearly.CommitEvent{{Round: 1, Overlay: a}, {Round: 2, Overlay: a}, {Round: 3, Overlay: a}}, 1, 5)
		for r := uint64(4); r <= 7; r++ {
			if !h.lane.precedence(r) {
				t.Fatalf("no precedence for round %d", r)
			}
		}
		if h.lane.precedence(8) {
			t.Fatal("precedence for round 8 from round 3")
		}
		h.storeSample(6, true)
		h.logs.add(6, b, 6*ljL+2)
		h.agent.laneCommit(commitPhaseCtx(t, h, 6), 6)
		if n := h.log.count("commit:lane"); n != 1 {
			t.Fatalf("%d lane commits on the new overlay, want 1", n)
		}
		h.lane.recordEvidence([]joinearly.CommitEvent{{Round: 6, Overlay: b}}, 6, 6)
		if !h.lane.precedence(8) || !h.lane.precedence(10) {
			t.Fatal("the new overlay gives no precedence")
		}
		if got := gaugeValue(t, h.lane.metrics.OverlaysSeen); got != 2 {
			t.Fatalf("overlays seen %v, want 2", got)
		}
	})
}

// TestJoinSeveralOverlays: two other overlays in the round give one lane
// commit and an overlays-seen gauge of 2. Mutation caught: one commit per
// overlay seen.
func TestJoinSeveralOverlays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{1}, ljRound*ljL+1)
		h.logs.add(ljRound, common.Hash{2}, ljRound*ljL+2)
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 1 {
			t.Fatalf("%d lane commits, want 1", n)
		}
		evs, _ := h.lane.readCommits(context.Background(), ljRound*ljL, ljRound*ljL+ljL/4)
		h.lane.recordEvidence(evs, ljRound, ljRound)
		if got := gaugeValue(t, h.lane.metrics.OverlaysSeen); got != 2 {
			t.Fatalf("overlays seen %v, want 2", got)
		}
	})
}

// TestPrecedenceWindow: with N = 4 a commit in R-4 gives precedence for R
// and one in R-5 does not; N = 0 never does. Mutation caught: N off by
// one.
func TestPrecedenceWindow(t *testing.T) {
	t.Parallel()
	ov := common.Hash{3}
	for _, tc := range []struct {
		n, at uint64
		want  bool
	}{
		{4, 16, true}, {4, 15, false}, {4, 19, true}, {0, 19, false}, {1, 19, true}, {1, 18, false},
	} {
		h := newLaneHarness(t, 0, laneOpts{precedence: tc.n, play: true})
		h.lane.recordEvidence([]joinearly.CommitEvent{{Round: tc.at, Overlay: ov}}, tc.at, tc.at)
		if got := h.lane.precedence(20); got != tc.want {
			t.Errorf("N=%d, commit in %d: precedence for 20 %v, want %v", tc.n, tc.at, got, tc.want)
		}
	}
}

// sampleOrder returns the order of the two samples' anchor reads.
func sampleOrder(calls []string) []string {
	var out []string
	for _, c := range calls {
		if c == "salt:main" || c == "salt:lane" {
			out = append(out, c)
		}
	}
	return out
}

// TestSampleOrderPrecedence: selected on both, the new contract's sample
// comes first with precedence and the old contract's first without.
// Mutation caught: swapping the orders.
func TestSampleOrderPrecedence(t *testing.T) {
	t.Parallel()
	for _, prec := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, (ljRound-1)*ljL+ljL/2, laneOpts{precedence: 4, play: true})
			if prec {
				h.lane.recordEvidence([]joinearly.CommitEvent{{Round: ljRound - 1, Overlay: common.Hash{4}}}, ljRound-1, ljRound-1)
			}
			testSampleOrder(t, h, prec)
		})
	}
	// with precedence, a lane play check that does not answer in two
	// block times falls back to the main play first
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, (ljRound-1)*ljL+ljL/2, laneOpts{precedence: 4, play: true})
		h.lane.recordEvidence([]joinearly.CommitEvent{{Round: ljRound - 1, Overlay: common.Hash{4}}}, ljRound-1, ljRound-1)
		h.laneC.playHang = true
		h.state.SetCurrentBlock(h.chain.block())
		start := h.chain.block()
		if _, err := h.agent.sampleWithLane(context.Background(), ljRound-1); err != nil {
			t.Fatal(err)
		}
		got := sampleOrder(h.log.list())
		if len(got) == 0 || got[0] != "salt:main" {
			t.Fatalf("samples %v, want the main play's first", got)
		}
		if waited := h.chain.block() - start; waited > ljL {
			t.Fatalf("main sample waited %d blocks", waited)
		}
	})
}

func testSampleOrder(t *testing.T, h *laneHarness, prec bool) {
	t.Helper()
	h.state.SetCurrentBlock(h.chain.block())
	if _, err := h.agent.sampleWithLane(context.Background(), ljRound-1); err != nil {
		t.Fatal(err)
	}
	got := sampleOrder(h.log.list())
	want := []string{"salt:main", "salt:lane"}
	if prec {
		want = []string{"salt:lane", "salt:main"}
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("precedence %v: samples %v, want %v", prec, got, want)
	}
	if _, ok := h.lane.state.SampleData(ljRound - 1); !ok {
		t.Fatal("no lane sample stored")
	}
	if _, ok := h.state.SampleData(ljRound - 1); !ok {
		t.Fatal("no main sample stored")
	}
}

// TestSecondSampleFit: a second sample that does not fit is skipped and
// counted, for the old contract under precedence and for the lane
// without. Mutation caught: always taking the second sample.
func TestSecondSampleFit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, 0, laneOpts{play: true})
		r := uint64(ljRound)
		deadline := r*ljL + ljL/4 - secondSampleMarginBlocks
		h.state.SetCurrentBlock(deadline - 10)
		if !h.agent.secondSampleFits(r, 0) || !h.agent.secondSampleFits(r, 6*testBlockTime) {
			t.Fatal("a short first sample does not fit 10 blocks")
		}
		if h.agent.secondSampleFits(r, 7*testBlockTime) {
			t.Fatal("a 7-block first sample fits 10 blocks at factor 1.5")
		}
		h.state.SetCurrentBlock(deadline)
		if h.agent.secondSampleFits(r, 0) {
			t.Fatal("fits at the deadline")
		}
	})
	for _, prec := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			// the head is past the second sample's deadline
			h := newLaneHarness(t, ljRound*ljL+ljL/4-2, laneOpts{precedence: 4, play: true})
			if prec {
				h.lane.recordEvidence([]joinearly.CommitEvent{{Round: ljRound - 1, Overlay: common.Hash{4}}}, ljRound-1, ljRound-1)
			}
			h.state.SetCurrentBlock(h.chain.block())
			_, _ = h.agent.sampleWithLane(context.Background(), ljRound-1)
			if n := len(sampleOrder(h.log.list())); n != 1 {
				t.Fatalf("precedence %v: %d samples, want only the first", prec, n)
			}
			if prec {
				if got := gaugeValue(t, h.lane.metrics.OldSkipped); got != 1 {
					t.Fatalf("old skipped %v, want 1", got)
				}
			} else if got := skips(t, h.lane, skipDidNotFit); got != 1 {
				t.Fatalf("sample_did_not_fit %v, want 1", got)
			}
		})
	}
}

// TestCommitOnlyWithMatchingSample: the lane commits only its own key's
// sample: a main sample alone gives no lane commit. Mutation caught: the
// lane reading redistribution_state.
func TestCommitOnlyWithMatchingSample(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.state.SetSampleData(ljRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.RandAddress(t), StorageRadius: 1}, 0)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 0 {
			t.Fatal("the lane committed the main play's sample")
		}
		if _, ok := h.state.CommitKey(ljRound); ok {
			t.Fatal("commit key in the main state")
		}
	})
}

// TestLaneRunsEveryCheck: every check of spec section 6 stops a lane
// sample or a lane commit. Mutation caught: removing any one check.
func TestLaneRunsEveryCheck(t *testing.T) {
	t.Parallel()
	sampleCases := []struct {
		name  string
		opts  []resmock.Option
		setup func(h *laneHarness)
	}{
		{"frozen", nil, func(h *laneHarness) { h.state.SetFrozen(true, 1) }},
		{"disabled", nil, func(h *laneHarness) { h.agent.SetEnabled(false) }},
		{"overlay not the node's", nil, func(h *laneHarness) { h.gate.ok = false }},
		{"play check fails", nil, func(h *laneHarness) { h.laneC.playErr = errors.New("rpc down") }},
		{"evicting", []resmock.Option{resmock.WithEvictingFor(storer.EvictingMinAge)}, nil},
		{"not fully synced", nil, func(h *laneHarness) { h.state.SetFullySynced(false) }},
		{"unhealthy", nil, func(h *laneHarness) { h.state.SetHealthy(false) }},
		{"chain too young", nil, nil},
	}
	for _, tc := range sampleCases {
		t.Run("sample "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newLaneHarness(t, (ljRound-1)*ljL+ljL/2, laneOpts{play: true, reserve: tc.opts})
				h.agent.metrics.Enabled.Set(1)
				if tc.setup != nil {
					tc.setup(h)
				}
				round := uint64(ljRound - 1)
				if tc.name == "chain too young" {
					round = 0
				}
				taken, _ := h.agent.laneSample(context.Background(), round, false, false)
				if taken {
					t.Fatalf("lane sample taken although %s", tc.name)
				}
			})
		})
	}
	commitCases := []struct {
		name  string
		setup func(h *laneHarness)
	}{
		{"disabled", func(h *laneHarness) { h.agent.SetEnabled(false) }},
		{"overlay not the node's", func(h *laneHarness) { h.gate.ok = false }},
		{"contract round differs", func(h *laneHarness) { h.laneC.round = func() uint64 { return ljRound + 5 } }},
		{"blocked nonce", func(h *laneHarness) {
			h.revealerTx(transactionmock.WithBlockedNonceFunc(func() (uint64, string, bool) { return 3, "stuck", true }))
		}},
	}
	for _, tc := range commitCases {
		t.Run("commit "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
				tc.setup(h)
				h.storeSample(ljRound, true)
				h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
				h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
				if n := h.log.count("commit:lane"); n != 0 {
					t.Fatalf("lane committed although %s", tc.name)
				}
			})
		})
	}
}

// revealerTx replaces the transaction service of both revealers.
func (h *laneHarness) revealerTx(opts ...transactionmock.Option) {
	svc := transactionmock.New(opts...)
	h.agent.revealer.txService = svc
	h.lane.revealer.txService = svc
}

// TestLaneAnchorCheck: the lane runs #984's anchor check before every
// lane commit, on the new contract: another anchor drops the sample and
// sends no commit; the same anchor commits; a failed read commits a sample
// this run took, and not an unchecked one, also after a forward jump of
// the shared block order (spec section 5). Mutations caught: skipping the
// comparison; committing an unchecked sample whose anchor was not read; not
// registering the lane state on the block order.
func TestLaneAnchorCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		unchecked bool
		jump      bool
		salt      []byte
		readErr   bool
		commits   int
		reason    string
	}{
		{"other anchor", false, false, []byte{8}, false, 0, skipAnchorMismatch},
		{"same anchor", false, false, []byte{9}, false, 1, ""},
		{"read fails, sample of this run", false, false, []byte{9}, true, 1, ""},
		{"read fails, unchecked sample", true, false, []byte{9}, true, 0, skipAnchorUnverified},
		{"read fails after a forward jump", false, true, []byte{9}, true, 0, skipAnchorUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				clock := newFakeClock()
				o := laneOpts{play: true}
				if tc.jump {
					o.order = newTestBlockOrder(mock.NewStateStore(), clock)
				}
				h := newLaneHarness(t, ljRound*ljL, o)
				h.laneC.salt = tc.salt
				if tc.readErr {
					h.laneC.anchorErr = errors.New("rpc down")
				}
				h.storeSample(ljRound, !tc.unchecked)
				if tc.jump {
					o.order.Observe(1000)
					clock.advance(5 * time.Second)
					o.order.Observe(1000 + 10*boLength)
					if !h.lane.state.sampleUnchecked(ljRound - 1) {
						t.Fatal("a forward jump did not make the lane sample unchecked")
					}
				}
				h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
				h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
				if n := h.log.count("commit:lane"); n != tc.commits {
					t.Fatalf("%d lane commits, want %d", n, tc.commits)
				}
				if tc.reason != "" {
					if got := skips(t, h.lane, tc.reason); got != 1 {
						t.Fatalf("%s %v, want 1", tc.reason, got)
					}
				}
				if tc.reason == skipAnchorMismatch {
					if _, ok := h.lane.state.SampleData(ljRound - 1); ok {
						t.Fatal("the stale lane sample was kept")
					}
				}
			})
		})
	}
}

// TestLaneStepBackStartsBothReveals: a step back of the shared block order
// starts the main and the lane Revealer's reveal across it, and makes the
// lane's samples and keys unchecked (spec section 5). Mutation caught: the
// lane not registered on the block order.
func TestLaneStepBackStartsBothReveals(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	order := newTestBlockOrder(mock.NewStateStore(), clock)
	h := newLaneHarness(t, 0, laneOpts{play: true, order: order})
	if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := h.lane.state.SetCommitKey(ljRound, []byte{2}); err != nil {
		t.Fatal(err)
	}
	h.storeSample(ljRound, true)
	observeHeads(order, clock, 10_000, 10_005, 10_010)
	clock.advance(5 * time.Second)
	order.Observe(10_010 - stepBackBlocks - 10)
	running := func(r *Revealer) bool {
		r.stepBackMu.Lock()
		defer r.stepBackMu.Unlock()
		return r.stepBackRunning
	}
	if !running(h.agent.revealer) || !running(h.lane.revealer) {
		t.Fatalf("step-back reveals: main %v, lane %v; want both", running(h.agent.revealer), running(h.lane.revealer))
	}
	if !h.lane.state.sampleUnchecked(ljRound-1) || !h.lane.state.keyUnchecked(ljRound) {
		t.Fatal("the lane's sample and key were not made unchecked by the step back")
	}
}

// TestLaneOwedRevealTarget: a lane reveal goes to the stored commit
// transaction's target, then to the contract stored with the commit key,
// never to the main contract (spec section 5). Mutations caught: revealing
// through the main contract; skipping either step.
func TestLaneOwedRevealTarget(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{play: true})
	other := common.HexToAddress("0x1234")
	if err := h.lane.state.SetCommitKey(5, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if c := h.lane.contractFor(5); c != h.laneC {
		t.Fatalf("stored contract: %v, want the lane's", c)
	}
	tx := common.Hash{0x55}
	h.stored[tx] = &transaction.StoredTransaction{To: &other}
	if err := h.lane.state.SetCommitTx(5, tx); err != nil {
		t.Fatal(err)
	}
	if c := h.lane.contractFor(5); c != h.other {
		t.Fatalf("stored commit target %v: got %v, want the contract at it", other, c)
	}

	// no lane address (owed-only build): the stored contract decides
	g := newLaneHarness(t, 0, laneOpts{noLane: true})
	st, err := NewJoinEarlyState(g.state, other, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCommitKey(6, []byte{1}); err != nil {
		t.Fatal(err)
	}
	g2, err := NewJoinEarly(JoinEarlyOptions{Main: g.agent.revealer, Logs: g.logs, Overlay: swarm.RandAddress(t), Logger: log.Noop,
		ForAddress: func(common.Address) redistribution.Contract { return g.other }})
	if err != nil {
		t.Fatal(err)
	}
	if c := g2.contractFor(6); c != g.other || c == redistribution.Contract(g.main) {
		t.Fatalf("owed-only lane: %v, want the contract at the stored address", c)
	}
	if _, ok := g2.contractFor(99).(noLaneContract); !ok {
		t.Fatal("a round with no known contract resolves to a contract")
	}
}

// TestLaneRevealAfterRestart: an owed lane round is revealed by the lane
// Revealer built only to reveal and claim, to the round's stored contract,
// with no lane address and no play. Mutation caught: building the lane
// only when the setting is on is covered in pkg/node; here a reveal
// through the main contract fails.
func TestLaneRevealAfterRestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// the reveal phase of round 10
		h := newLaneHarness(t, ljRound*ljL+ljL/4, laneOpts{noLane: true})
		st, err := NewJoinEarlyState(h.state, common.HexToAddress("0x1234"), 100)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetCommitKey(ljRound, []byte{1}); err != nil {
			t.Fatal(err)
		}
		st.SetSampleData(ljRound-1, SampleData{ReserveSampleHash: swarm.RandAddress(t), StorageRadius: 1}, 0)
		h.state.SetCurrentBlock(h.chain.block())
		owedOnly, err := NewJoinEarly(JoinEarlyOptions{Main: h.agent.revealer, Logs: h.logs, Overlay: swarm.RandAddress(t), Logger: log.Noop,
			ForAddress: func(common.Address) redistribution.Contract { return h.other }})
		if err != nil {
			t.Fatal(err)
		}
		if owedOnly.Plays() {
			t.Fatal("an owed-only lane plays")
		}
		ctx, cancel := context.WithTimeout(context.Background(), ljL/4*testBlockTime)
		defer cancel()
		owedOnly.revealer.revealUntil(ctx, ljRound)
		if n := h.log.count("reveal:other"); n == 0 {
			t.Fatalf("the owed lane reveal was not sent to the stored contract: %v", h.log.list())
		}
		if n := h.log.count("reveal:main"); n != 0 {
			t.Fatal("the lane reveal went to the main contract")
		}
	})
}

// TestStopWaitsForBothReveals: the pair reports the lane's pending reveal
// when only the lane owes one (spec section 5). Mutation caught: a guard
// over the main Revealer only.
func TestStopWaitsForBothReveals(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{play: true})
	h.state.SetCurrentBlock(ljRound*ljL + 2)
	if err := h.lane.state.SetCommitKey(ljRound, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := h.agent.revealer.Pending(); ok {
		t.Fatal("main revealer owes a reveal")
	}
	pair := RevealerPair{Main: h.agent.revealer, Lane: h.lane.revealer}
	round, deadline, ok := pair.Pending()
	if !ok || round != ljRound || deadline != ljRound*ljL+ljL/2 {
		t.Fatalf("pair pending %d %d %v; want round %d", round, deadline, ok, ljRound)
	}
	if pair.WaitBudget() == 0 {
		t.Fatal("no wait budget for the lane's reveal")
	}
	if pending, _ := h.agent.RevealPending(); !pending {
		t.Fatal("the API reports no pending reveal")
	}
}

// TestLanePurgeKeepsOwed: the lane purge, on the main state's round, keeps
// an old owed lane round and its sample round and deletes an old revealed
// one. Mutation caught: purging on the lane's own round.
func TestLanePurgeKeepsOwed(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{play: true})
	h.state.SetCurrentEvent(reveal, 40)
	for _, r := range []uint64{5, 6} {
		if err := h.lane.state.SetCommitKey(r, []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	h.lane.state.SetSampleData(4, SampleData{}, 0)
	h.lane.state.SetHasRevealed(6)
	h.lane.state.purgeStaleRoundData(func(r uint64) bool { return r == 5 })
	if _, ok := h.lane.state.CommitKey(5); !ok {
		t.Fatal("owed lane round 5 purged")
	}
	if _, ok := h.lane.state.SampleData(4); !ok {
		t.Fatal("the owed round's sample purged")
	}
	if _, ok := h.lane.state.CommitKey(6); ok {
		t.Fatal("revealed old lane round 6 kept")
	}
}

// TestLaneDoesNotWriteChainRecord: a lane commit leaves
// redistribution_chain as it was. Mutation caught: SetChain on the lane
// Revealer.
func TestLaneDoesNotWriteChainRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cs := ChainState{RoundLength: ljL, ChainID: 100, RedistributionAddress: common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")}
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true, chain: &cs})
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 1 {
			t.Fatalf("%d lane commits, want 1", n)
		}
		if _, ok, err := LoadChainState(h.state.stateStore); ok || err != nil {
			t.Fatalf("redistribution_chain written by the lane commit (%v)", err)
		}
		if c := h.lane.state.roundContract(ljRound); c == nil || *c != ljLaneAddr {
			t.Fatalf("lane commit contract %v, want %v", c, ljLaneAddr)
		}
	})
}

// TestRevealGuardSparesLaneTransactions: the lane's commit, reveal and
// claim are sent with the lottery descriptions and SelfReplacing, which
// IsLotteryTransaction recognises whatever the target (spec section 5).
// Mutation caught: a lane transaction without them.
func TestRevealGuardSparesLaneTransactions(t *testing.T) {
	t.Parallel()
	var (
		mu   sync.Mutex
		reqs []*transaction.TxRequest
	)
	svc := transactionmock.New(transactionmock.WithSendWithHookFunc(func(_ context.Context, r *transaction.TxRequest, _ int, _ transaction.BeforeBroadcastFunc) (common.Hash, error) {
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, r)
		return common.Hash{1}, nil
	}), transactionmock.WithWaitForReceiptFunc(func(context.Context, common.Hash) (*types.Receipt, error) {
		return &types.Receipt{Status: types.ReceiptStatusSuccessful}, nil
	}))
	c := redistribution.New(swarm.RandAddress(t), common.Address{}, log.Noop, svc, ljLaneAddr, joinearly.MustParseABI(), 1_000_000)
	ctx := context.Background()
	if _, err := c.Commit(ctx, make([]byte, 32), 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reveal(ctx, 1, make([]byte, 32), make([]byte, 32), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Claim(ctx, redistribution.ChunkInclusionProofs{}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"commit transaction", "reveal transaction", "claim win transaction"}
	if len(reqs) != 3 {
		t.Fatalf("%d sends, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.Description != want[i] || !r.SelfReplacing || r.To == nil || *r.To != ljLaneAddr {
			t.Errorf("send %d: %q self-replacing %v to %v", i, r.Description, r.SelfReplacing, r.To)
		}
	}
}

// TestClaimOrderBothWon: when both plays won, the lane claim goes first;
// a mined lane claim stops the main claim; a lane claim answered with
// PriceAlreadyAdjusted() lets it go; a main play that won alone is not
// held (spec section 7). Mutations caught: main claim first; main claim
// after a mined lane claim; holding a main claim the lane has no part in.
func TestClaimOrderBothWon(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *laneHarness {
		t.Helper()
		h := newLaneHarness(t, ljRound*ljL+ljL/2, laneOpts{play: true})
		h.state.SetCurrentBlock(h.chain.block())
		h.agent.batchExpirer = noExpire{}
		if err := h.lane.state.SetCommitKey(ljRound, []byte{1}); err != nil {
			t.Fatal(err)
		}
		h.lane.state.SetHasRevealed(ljRound)
		sample := storer.RandSample(t, []byte{9})
		h.lane.state.SetSampleData(ljRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleItems: sample.Items, StorageRadius: 1}, 0)
		h.laneC.winner = true
		return h
	}
	t.Run("lane claim mined", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			done := make(chan bool)
			go func() {
				<-h.lane.claimFor(ljRound).decided
				done <- h.agent.beforeMainClaim(context.Background(), ljRound)
			}()
			h.agent.laneClaim(context.Background(), ljRound)
			if !<-done {
				t.Fatal("main claim sent after a mined lane claim")
			}
			calls := h.log.list()
			if h.log.count("claim:lane") != 1 || h.log.count("claim:main") != 0 {
				t.Fatalf("calls %v", calls)
			}
		})
	})
	t.Run("lane claim price adjusted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			// the oracle's answer at the claim's gas estimate, as the
			// redistribution binding returns it
			h.laneC.claimErr = fmt.Errorf("%w: %w", transaction.ErrEstimateReverted, errPriceAlreadyAdjusted)
			done := make(chan bool)
			go func() {
				<-h.lane.claimFor(ljRound).decided
				done <- h.agent.beforeMainClaim(context.Background(), ljRound)
			}()
			h.agent.laneClaim(context.Background(), ljRound)
			if <-done {
				t.Fatal("main claim held after the lane claim failed")
			}
			// the lane's claim ended on the revert at two heads, so the
			// main claim went on well before the block-114 bound
			if b, limit := h.chain.block(), uint64(ljRound*ljL+ljL/2+ljL/4); b >= limit-4 {
				t.Fatalf("main claim released at block %d, near the bound %d", b, limit)
			}
			if got := gaugeValue(t, h.agent.metrics.ClaimPriceAdjusted.WithLabelValues(claimContractEarly)); got != 1 {
				t.Fatalf("claim_price_adjusted_total{early} %v, want 1", got)
			}
		})
	})
	t.Run("lane winner check not answered", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			h.laneC.winHang = make(chan struct{})
			go h.agent.laneClaim(context.Background(), ljRound)
			start := h.chain.block()
			if h.agent.beforeMainClaim(context.Background(), ljRound) {
				t.Fatal("main claim held before the lane's winner check answered")
			}
			if b := h.chain.block(); b != start {
				t.Fatalf("main claim waited %d blocks for the lane's winner check", b-start)
			}
			close(h.laneC.winHang)
		})
	})
	t.Run("lane claim never ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			c := h.lane.claimFor(ljRound)
			c.won = true
			c.decide()
			ctx, cancel := context.WithTimeout(context.Background(), ljL*testBlockTime)
			defer cancel()
			if h.agent.beforeMainClaim(ctx, ljRound) {
				t.Fatal("main claim held without a lane outcome")
			}
			limit := uint64(ljRound*ljL + ljL/2 + ljL/4)
			if b := h.chain.block(); b < limit || b > limit+1 {
				t.Fatalf("main claim waited until block %d, want the bound %d", b, limit)
			}
		})
	})
	t.Run("lane not committed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, ljRound*ljL+ljL/2, laneOpts{play: true})
			h.state.SetCurrentBlock(h.chain.block())
			ctx, cancel := context.WithTimeout(context.Background(), ljL*testBlockTime)
			defer cancel()
			if h.agent.beforeMainClaim(ctx, ljRound) {
				t.Fatal("main claim held without a lane commit")
			}
			if b := h.chain.block(); b != ljRound*ljL+ljL/2 {
				t.Fatalf("main claim waited until block %d", b)
			}
		})
	})
}

type noExpire struct{}

func (noExpire) ExpireBatches(context.Context) error { return nil }

// TestLaneStopsAtSwitch: the lane plays round until-1 and not until.
// Mutation caught: <= for <.
func TestLaneStopsAtSwitch(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{play: true})
	if !h.lane.active(999) || h.lane.active(1000) || h.lane.active(1001) {
		t.Fatal("lane rounds around its until round 1000 wrong")
	}
	mainnet := joinearly.Lane{Address: joinearly.MainnetAddress, UntilRound: joinearly.MainnetUntilRound}
	l := &JoinEarly{play: true, lane: mainnet}
	// the lane ends where the main play switches, version 1's round
	// 329983 (#947)
	if !l.active(329982) || l.active(329983) {
		t.Fatal("mainnet lane must play 329982 and not 329983")
	}
}

// TestLaneFundsForBothPlays: right before a lane commit, the balance must
// cover two plays when the main play committed in the round, one
// otherwise (spec section 6). Mutation caught: checking one play always.
func TestLaneFundsForBothPlays(t *testing.T) {
	t.Parallel()
	// the minimum for one play at a fee of 1, plus one
	oneplay := big.NewInt(avgTxGas*minTxCountToCover + 1)
	for _, mainCommitted := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true, balance: oneplay})
			if mainCommitted {
				if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
					t.Fatal(err)
				}
			}
			h.storeSample(ljRound, true)
			h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
			h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
			want := 1
			if mainCommitted {
				want = 0
			}
			if n := h.log.count("commit:lane"); n != want {
				t.Fatalf("main committed %v: %d lane commits, want %d", mainCommitted, n, want)
			}
		})
	}
}

// TestLanePurgeAtBuild: building the lane purges leftover rounds at once,
// so an old round does not build the lane again at the next start (spec
// section 5). Mutation caught: no purge at build.
func TestLanePurgeAtBuild(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{play: true})
	h.state.SetCurrentEvent(reveal, 40)
	st, err := NewJoinEarlyState(h.state, ljLaneAddr, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCommitKey(5, []byte{1}); err != nil {
		t.Fatal(err)
	}
	st.SetHasRevealed(5)
	l, err := NewJoinEarly(JoinEarlyOptions{Main: h.agent.revealer, Logs: h.logs, Overlay: swarm.RandAddress(t), Logger: log.Noop,
		ForAddress: func(common.Address) redistribution.Contract { return h.other }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.state.CommitKey(5); ok {
		t.Fatal("old revealed lane round 5 kept at build")
	}
	if rounds, err := JoinEarlyLiveRounds(h.state.stateStore, 0, 0); err != nil || len(rounds) != 0 {
		t.Fatalf("stored lane rounds after the build's purge: %+v %v", rounds, err)
	}
}

// TestLaneSendWindow: no lane commit is first sent after block-in-round
// L/4 - 3, so a pending lane commit cannot reach into the reveal phase
// ahead of the main reveal's nonce (spec section 9, J11). Mutation caught:
// no send bound.
func TestLaneSendWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		// the node's last block seen is past L/4 - 3
		h.state.SetCurrentBlock(ljRound*ljL + ljL/4 - 2)
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 0 {
			t.Fatalf("%d lane commits sent after block-in-round L/4 - 3", n)
		}
		if got := skips(t, h.lane, skipSampleLate); got != 1 {
			t.Fatalf("sample_late %v, want 1", got)
		}
	})
}

// TestLaneCommitWaitsForMainCommit: with a main sample for the round, the
// lane commit is signed only after the main commit is listed, so a pending
// lane commit cannot hold the main commit back on the shared nonce; when
// the main commit never settles, the lane sends nothing after the send
// bound (spec section 9, J11). Mutation caught: no wait for the main
// commit.
func TestLaneCommitWaitsForMainCommit(t *testing.T) {
	t.Parallel()
	for _, settles := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
			h.state.SetCurrentBlock(h.chain.block())
			h.state.SetSampleData(ljRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
			h.storeSample(ljRound, true)
			h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
			mainListedAt := uint64(ljRound*ljL + 6)
			if settles {
				go func() {
					time.Sleep(6 * testBlockTime)
					if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
						t.Error(err)
					}
					if err := h.state.SetCommitTx(ljRound, common.Hash{0xaa}); err != nil {
						t.Error(err)
					}
				}()
			}
			h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
			commits := h.laneC.commits()
			if !settles {
				if len(commits) != 0 {
					t.Fatalf("lane committed at %v while the main commit never settled", commits)
				}
				return
			}
			if len(commits) != 1 || commits[0] < mainListedAt {
				t.Fatalf("lane commits %v, want one at or after block %d, when the main commit was listed", commits, mainListedAt)
			}
		})
	}
}

// TestLaneCommitWaitsForMainSample: while the main sample of the round is
// still being taken, the lane commit waits for the main commit too.
// Mutation caught: not tracking the main sample.
func TestLaneCommitWaitsForMainSample(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.state.SetCurrentBlock(h.chain.block())
		h.lane.setMainSampling(ljRound, true)
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		go func() {
			time.Sleep(6 * testBlockTime)
			h.lane.setMainSampling(ljRound, false)
			h.lane.markMainCommitDone(ljRound)
		}()
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if commits := h.laneC.commits(); len(commits) != 1 || commits[0] < ljRound*ljL+6 {
			t.Fatalf("lane commits %v, want one after the main sample and commit", commits)
		}
	})
}

// TestLaneCommitAfterMainSkips: a main commit handler that ends without a
// commit (here the main contract's round disagrees) lets the lane commit
// at once. Mutation caught: the main handler not recording that it ended.
func TestLaneCommitAfterMainSkips(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.state.SetCurrentBlock(h.chain.block())
		h.state.SetSampleData(ljRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
		h.main.round = func() uint64 { return ljRound + 5 }
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		ctx := commitPhaseCtx(t, h, ljRound)
		go func() { _ = h.agent.handleCommit(ctx, ljRound) }()
		h.agent.laneCommit(ctx, ljRound)
		if n := h.log.count("commit:main"); n != 0 {
			t.Fatalf("%d main commits; the main round check should have stopped it", n)
		}
		if commits := h.laneC.commits(); len(commits) != 1 {
			t.Fatalf("lane commits %v, want one once the main handler ended", commits)
		}
	})
}

// TestClaimBlockingCounted: a lane claim still pending that blocks the
// nonce a later main commit needs makes that commit skip, counted with
// reason claim_blocking; a blocker that is not a lane claim is not
// counted there. Mutation caught: no count.
func TestClaimBlockingCounted(t *testing.T) {
	t.Parallel()
	for _, laneClaim := range []bool{true, false} {
		h := newLaneHarness(t, 0, laneOpts{play: true})
		to, desc := ljLaneAddr, "claim win transaction"
		if !laneClaim {
			to, desc = common.HexToAddress("0x1234"), "withdraw"
		}
		blocker := common.Hash{0xb1}
		h.revealerTx(
			transactionmock.WithBlockedNonceFunc(func() (uint64, string, bool) { return 4, "pending past its phase", true }),
			transactionmock.WithBlockedBeforeFunc(func(uint64) []transaction.BlockedTransaction {
				return []transaction.BlockedTransaction{{Hash: blocker, Nonce: 4}}
			}),
			transactionmock.WithStoredTransactionFunc(func(common.Hash) (*transaction.StoredTransaction, error) {
				return &transaction.StoredTransaction{To: &to, Description: desc}, nil
			}),
		)
		if !h.agent.skipBehindBlockedNonce(commit, ljRound) {
			t.Fatal("commit not skipped behind the blocked nonce")
		}
		want := 0.0
		if laneClaim {
			want = 1
		}
		if got := skips(t, h.lane, skipClaimBlocking); got != want {
			t.Fatalf("lane claim %v: claim_blocking %v, want %v", laneClaim, got, want)
		}
	}
}

// TestLaneWaitsAfterEarlyMainHandler: the main commit handler ran at the
// commit phase start with no sample yet and ended, while the main sample
// still runs (precedence, main second); the lane waits for the main
// sample and the main commit after it (code review round 1, W1). Mutation
// caught: counting the early handler's end as settled.
func TestLaneWaitsAfterEarlyMainHandler(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.state.SetCurrentBlock(h.chain.block())
		h.lane.setMainSampling(ljRound, true)
		h.lane.markMainCommitDone(ljRound) // handleCommit at phase start, no sample yet
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		go func() {
			time.Sleep(6 * testBlockTime)
			h.lane.setMainSampling(ljRound, false)
			if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
				t.Error(err)
			}
			if err := h.state.SetCommitTx(ljRound, common.Hash{0xab}); err != nil {
				t.Error(err)
			}
		}()
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if c := h.laneC.commits(); len(c) != 1 || c[0] < ljRound*ljL+6 {
			t.Fatalf("lane commits %v; want one after the main sample ended at block %d", c, ljRound*ljL+6)
		}
	})
}

// TestHandleClaimBothWon drives the main play's handleClaim with both
// plays won: a mined lane claim stops the main claim; a lane claim that
// ends on PriceAlreadyAdjusted() lets the main claim go. Mutations caught:
// no beforeMainClaim call in handleClaim; c.won alone for c.won && c.mined.
func TestHandleClaimBothWon(t *testing.T) {
	t.Parallel()
	for _, laneMined := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, ljRound*ljL+ljL/2, laneOpts{play: true})
			h.state.SetCurrentBlock(h.chain.block())
			h.agent.batchExpirer = noExpire{}
			sample := storer.RandSample(t, []byte{9})
			for _, st := range []*RedistributionState{h.state, h.lane.state} {
				if err := st.SetCommitKey(ljRound, []byte{1}); err != nil {
					t.Fatal(err)
				}
				st.SetHasRevealed(ljRound)
				st.SetSampleData(ljRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleItems: sample.Items, StorageRadius: 1}, 0)
			}
			h.main.winner, h.laneC.winner = true, true
			if !laneMined {
				h.laneC.claimErr = fmt.Errorf("%w: %w", transaction.ErrEstimateReverted, errPriceAlreadyAdjusted)
			}
			ctx := context.Background()
			laneDone := make(chan struct{})
			go func() {
				defer close(laneDone)
				h.agent.laneClaim(ctx, ljRound)
			}()
			<-h.lane.claimFor(ljRound).decided
			if err := h.agent.handleClaim(ctx, ljRound); err != nil {
				t.Fatalf("handleClaim: %v", err)
			}
			<-laneDone
			mains := h.log.count("claim:main")
			if laneMined && mains != 0 {
				t.Fatalf("main claim sent after a mined lane claim: %v", h.log.list())
			}
			if !laneMined && mains == 0 {
				t.Fatalf("main claim not sent after the lane claim failed: %v", h.log.list())
			}
		})
	}
}

// claimReady makes round ljRound a revealed, won lane round with a sample.
func claimReady(t *testing.T, h *laneHarness, st *RedistributionState) {
	t.Helper()
	h.state.SetCurrentBlock(h.chain.block())
	h.agent.batchExpirer = noExpire{}
	if err := st.SetCommitKey(ljRound, []byte{1}); err != nil {
		t.Fatal(err)
	}
	st.SetHasRevealed(ljRound)
	sample := storer.RandSample(t, []byte{9})
	st.SetSampleData(ljRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleItems: sample.Items, StorageRadius: 1}, 0)
}

// TestClaimOnlyLaneClaims: a lane built for a claim only (setting off, no
// lane address) claims a revealed, won round on the round's stored
// contract; a round stored with another chain is not claimed (code
// review round 1, W3 and follow-up 3). Mutation caught: no chain check.
func TestClaimOnlyLaneClaims(t *testing.T) {
	t.Parallel()
	for _, chain := range []int64{100, 11155111} {
		synctest.Test(t, func(t *testing.T) {
			h := newLaneHarness(t, ljRound*ljL+ljL/2, laneOpts{noLane: true})
			st, err := NewJoinEarlyState(h.state, common.HexToAddress("0x1234"), chain)
			if err != nil {
				t.Fatal(err)
			}
			claimReady(t, h, st)
			l, err := NewJoinEarly(JoinEarlyOptions{Main: h.agent.revealer, Logs: h.logs, Overlay: swarm.RandAddress(t), Logger: log.Noop, ChainID: 100,
				ForAddress: func(common.Address) redistribution.Contract { return h.other }})
			if err != nil {
				t.Fatal(err)
			}
			h.other.winner = true
			h.agent.lane = l
			h.agent.laneClaim(context.Background(), ljRound)
			want := 1
			if chain != 100 {
				want = 0
			}
			if n := h.log.count("claim:other"); n != want {
				t.Fatalf("committed on chain %d: %d claims, want %d", chain, n, want)
			}
		})
	}
}

// TestLaneBlockedSkipSeparate: a lane skip behind a blocked nonce in the
// same round as a main skip is counted for the lane too (follow-up 5).
// Mutation caught: the lane sharing the main play's dedup.
func TestLaneBlockedSkipSeparate(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{play: true})
	h.revealerTx(transactionmock.WithBlockedNonceFunc(func() (uint64, string, bool) { return 4, "stuck", true }))
	if !h.agent.skipBehindBlockedNonce(commit, ljRound) || !h.agent.laneSkipBehindBlockedNonce(commit, ljRound) {
		t.Fatal("not skipped")
	}
	if got := gaugeValue(t, h.agent.metrics.SkippedBlockedNonce.WithLabelValues(commit.String())); got != 1 {
		t.Fatalf("main skips %v, want 1", got)
	}
	if got := skips(t, h.lane, skipBlockedNonce); got != 1 {
		t.Fatalf("lane blocked_nonce %v, want 1", got)
	}
	h.agent.laneSkipBehindBlockedNonce(commit, ljRound)
	if got := skips(t, h.lane, skipBlockedNonce); got != 1 {
		t.Fatalf("lane blocked_nonce %v after a second skip in the round, want 1", got)
	}
}

// TestLaneSwitchAndCapLines: the lane logs once that it has nothing to do
// from its until round on, and warns once when the watch block is capped
// (follow-ups 1 and 2).
func TestLaneSwitchAndCapLines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		h := newLaneHarness(t, 1000*ljL+ljL/4, laneOpts{play: true, watch: 40})
		h.agent.logger = log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
		ctx, cancel := context.WithTimeout(context.Background(), 2*testBlockTime)
		defer cancel()
		h.agent.laneReveal(ctx, 1000)
		h.agent.laneReveal(ctx, 1001)
		if n := lines(logs, "join-early has nothing to do after round 999"); n != 1 {
			t.Fatalf("switch line logged %d times\n%s", n, logs)
		}
		h2 := newLaneHarness(t, ljRound*ljL, laneOpts{play: true, watch: 40})
		h2.agent.logger = h.agent.logger
		h2.storeSample(ljRound, true)
		h2.agent.laneCommit(commitPhaseCtx(t, h2, ljRound), ljRound)
		if n := lines(logs, "redistribution-join-early-watch-blocks is above the largest answerable block"); n != 1 {
			t.Fatalf("cap warning logged %d times\n%s", n, logs)
		}
	})
}

// TestLaneCommitBlockedSkipCounted: a lane commit skipped behind a blocked
// nonce in a round where the main commit was already skipped is counted
// for the lane (follow-up 5). Mutation caught: the lane commit using the
// main play's skip.
func TestLaneCommitBlockedSkipCounted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newLaneHarness(t, ljRound*ljL, laneOpts{play: true})
		h.revealerTx(transactionmock.WithBlockedNonceFunc(func() (uint64, string, bool) { return 4, "stuck", true }))
		h.agent.skipBehindBlockedNonce(commit, ljRound)
		h.storeSample(ljRound, true)
		h.logs.add(ljRound, common.Hash{7}, ljRound*ljL+1)
		h.agent.laneCommit(commitPhaseCtx(t, h, ljRound), ljRound)
		if n := h.log.count("commit:lane"); n != 0 {
			t.Fatalf("lane committed behind a blocked nonce")
		}
		if got := skips(t, h.lane, skipBlockedNonce); got != 1 {
			t.Fatalf("lane blocked_nonce %v, want 1", got)
		}
	})
}
