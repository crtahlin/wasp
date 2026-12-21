// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storer"
	resmock "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// A harness of an agent and its Revealer on fake contracts that record
// their calls, with 48-block rounds: commit 0-11, reveal 12-23, claim
// 24-47. It began as the join-early lane's (#1001), which #1008 removed.

const (
	ljL     = ptBlocksPerRound
	ljRound = 10 // the commit round the tests play
)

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

// fakeLotteryContract is a redistribution contract that records its calls.
type fakeLotteryContract struct {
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
	playAt    []uint64 // blocks the play checks were made at
	claimErr  error
	saltReads int
}

func (c *fakeLotteryContract) ReserveSalt(context.Context) ([]byte, error) {
	c.mu.Lock()
	c.saltReads++
	c.mu.Unlock()
	c.log.add("salt:" + c.name)
	return c.salt, nil
}

func (c *fakeLotteryContract) IsPlaying(ctx context.Context, _ uint8) (bool, error) {
	c.log.add("play:" + c.name)
	c.mu.Lock()
	c.playAt = append(c.playAt, c.chain.block())
	hang := c.playHang
	c.playHang = false // only the first call hangs
	c.mu.Unlock()
	if hang {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return c.playing, c.playErr
}

func (c *fakeLotteryContract) IsWinner(context.Context) (bool, error) {
	c.log.add("winner:" + c.name)
	if c.winHang != nil {
		<-c.winHang
	}
	return c.winner, nil
}

func (c *fakeLotteryContract) Claim(context.Context, redistribution.ChunkInclusionProofs, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	c.log.add("claim:" + c.name)
	if c.claimErr != nil {
		return common.Hash{}, c.claimErr
	}
	return common.Hash{3}, nil
}

func (c *fakeLotteryContract) Commit(_ context.Context, _ []byte, round uint64, hook transaction.BeforeBroadcastFunc) (common.Hash, error) {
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

func (c *fakeLotteryContract) Reveal(context.Context, uint8, []byte, []byte, transaction.BeforeBroadcastFunc) (common.Hash, error) {
	c.log.add("reveal:" + c.name)
	return common.Hash{2}, nil
}

func (c *fakeLotteryContract) CurrentRound(context.Context) (uint64, error) {
	if c.round == nil {
		return 0, errors.New("no round")
	}
	return c.round(), nil
}

func (c *fakeLotteryContract) RoundAnchorAt(ctx context.Context, _ uint64) ([]byte, error) {
	if c.anchorErr != nil {
		return nil, c.anchorErr
	}
	return c.ReserveSalt(ctx)
}

func (c *fakeLotteryContract) RoundAnchorAtElsewhere(ctx context.Context, _ uint64) ([]byte, error) {
	if c.anchorErr != nil {
		return nil, c.anchorErr
	}
	return c.ReserveSalt(ctx)
}

func (c *fakeLotteryContract) EstimateCommit(context.Context, uint64) error { return nil }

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

type agentHarness struct {
	chain  *fakeChain
	log    *callLog
	main   *fakeLotteryContract
	other  *fakeLotteryContract // a contract at another address
	state  *RedistributionState
	agent  *Agent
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

type agentOpts struct {
	reserve []resmock.Option
	order   *BlockOrder // a real block order check on the main Revealer
	balance *big.Int    // the node's balance; nil is plenty
	chain   *ChainState // set on the Revealer
}

func newAgentHarness(t *testing.T, block uint64, o agentOpts) *agentHarness {
	t.Helper()
	h := &agentHarness{
		chain:  newFakeChain(block),
		log:    &callLog{},
		gate:   &fakeGate{ok: true},
		stored: make(map[common.Hash]*transaction.StoredTransaction),
	}
	salt := []byte{9}
	h.main = &fakeLotteryContract{name: "main", log: h.log, chain: h.chain, playing: true, salt: salt}
	h.other = &fakeLotteryContract{name: "other", log: h.log, chain: h.chain, playing: true, salt: salt}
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
	reserve := resmock.NewReserve(append([]resmock.Option{resmock.WithRadius(1), resmock.WithSample(storer.RandSample(t, nil))}, o.reserve...)...)
	h.agent = &Agent{
		logger: log.Noop, metrics: newMetrics(), backend: agentChain{fakeChain: h.chain, balance: o.balance},
		blockTime: func() time.Duration { return testBlockTime }, contracts: redistribution.Single(h.main),
		revealer: rv, state: state, overlay: overlay, rounds: StatedRoundTracker(ljL, nil),
		store: reserve, chainStateGetter: &postage.NoOpBatchStore{}, quit: make(chan struct{}),
	}
	h.agent.UseOverlayCheck(h.gate)
	testutil.CleanupCloser(t, rv)
	return h
}

// commitPhaseCtx ends at the round's reveal start, as the phase does.
func commitPhaseCtx(t *testing.T, h *agentHarness, r uint64) context.Context {
	t.Helper()
	end := r*ljL + ljL/4
	d := time.Duration(end-h.chain.block()) * testBlockTime
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// noExpire expires no batches.
type noExpire struct{}

func (noExpire) ExpireBatches(context.Context) error { return nil }
