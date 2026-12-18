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
	chaincfg "github.com/ethersphere/bee/v2/pkg/config"
	signermock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// Phases long enough for a replacement after revealReplaceAfterBlocks:
// round 1 commits in blocks 48-59, reveals in 60-71 and claims in 72-95.
const (
	ptBlocksPerRound = 48
	ptBlocksPerPhase = ptBlocksPerRound / 4
	ptCommitStart    = ptBlocksPerRound
	ptRevealStart    = ptBlocksPerRound + ptBlocksPerPhase
	ptClaimStart     = ptBlocksPerRound + 2*ptBlocksPerPhase
	ptRoundEnd       = 2 * ptBlocksPerRound
	ptClaimBlocks    = ptRoundEnd - ptClaimStart
)

// lotteryABI is version 0 of the Sepolia list, the v0.9.3-rc5 ABI. The
// lottery tests here hold for every listed version: the functions wasp
// calls are the same in all of them (TestLotteryCallsSameInEveryVersion
// in the redistribution package), and the errors these tests revert with
// are in all of them, which contractRevert checks per name (#949).
var lotteryABI = abiutil.MustParseABI(chaincfg.Testnet.RedistributionVersions[0].ABI)

// roundCtx bounds a test's commit, reveal or claim to the rest of the
// round, so a send that never returns fails the test with a message
// instead of a hang.
func roundCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ptRoundEnd*testBlockTime)
	t.Cleanup(cancel)
	return ctx
}

type signedAt struct {
	tx    *types.Transaction
	block uint64
}

// lotteryChain is the chain behind a real transaction service: the
// endpoint suggests a 1 wei tip, eth_feeHistory reports historyTip for
// every block (an error when it is nil), and a transaction is mined only
// when mineOnSign says so.
type lotteryChain struct {
	chain *fakeChain

	mu           sync.Mutex
	historyTip   *big.Int
	historyCalls int // eth_feeHistory calls
	signed       []signedAt
	mined        map[common.Hash]bool
	// mineOnSign, if set, is asked for the n-th signed transaction
	// (from 1) and mines it at once when it answers true.
	mineOnSign func(n int) bool
	// afterSign, if set, is called after the n-th signing.
	afterSign func(n int)
	// estimate, if set, answers eth_estimateGas; estimateCalls counts the
	// calls. Only a contract built with gas limit 0 estimates.
	estimate      func(msg ethereum.CallMsg) (uint64, error)
	estimateCalls int
	// revertOnSign, if set, makes a transaction mined by mineOnSign
	// revert.
	revertOnSign func(n int) bool
	reverted     map[common.Hash]bool
	// receiptCalls counts receipt lookups per hash.
	receiptCalls map[common.Hash]int
	// sendErr, if set, answers the n-th eth_sendRawTransaction (from 1).
	sendErr   func(n int) error
	sendCalls int
	// feeErr, if set, fails the fee suggestion, before any signing;
	// feeCalls counts the suggestions.
	feeErr   error
	feeCalls int
	// receiptErr, if set, fails a receipt lookup when it answers an
	// error.
	receiptErr func() error
	// receiptHang, if set, makes a receipt lookup wait until its context
	// ends or release is closed when it answers true.
	receiptHang func() bool
	release     chan struct{}
	// lost makes every transaction unknown to the endpoint.
	lost bool
	// persistentOnly, if set and answering true, fails a receipt lookup
	// with an endpoint error unless its context carries persistent
	// calls: a failover call that is persistent would have asked the
	// next endpoint, which answers.
	persistentOnly func() bool
}

// endpointErr is an error as a failover endpoint returns it, naming the
// endpoint (#847).
func endpointErr(cause string) error {
	return fmt.Errorf("Post %q: %s", "http://endpoint.test", cause)
}

func (c *lotteryChain) mine(h common.Hash) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mined[h] = true
}

// revert mines h with a failed receipt.
func (c *lotteryChain) revert(h common.Hash) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mined[h] = true
	c.reverted[h] = true
}

func (c *lotteryChain) setHistoryTip(v *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.historyTip = v
}

func (c *lotteryChain) signedTxs() []signedAt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]signedAt(nil), c.signed...)
}

func (c *lotteryChain) sign(tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
	c.mu.Lock()
	c.signed = append(c.signed, signedAt{tx: tx, block: c.chain.block()})
	n := len(c.signed)
	if c.mineOnSign != nil && c.mineOnSign(n) {
		c.mined[tx.Hash()] = true
		if c.revertOnSign != nil && c.revertOnSign(n) {
			c.reverted[tx.Hash()] = true
		}
	}
	after := c.afterSign
	c.mu.Unlock()
	if after != nil {
		after(n)
	}
	return tx, nil
}

func (c *lotteryChain) find(h common.Hash) (*types.Transaction, bool) {
	for _, s := range c.signed {
		if s.tx.Hash() == h {
			return s.tx, c.mined[h]
		}
	}
	return nil, false
}

func (c *lotteryChain) backend() transaction.Backend {
	return backendmock.New(
		backendmock.WithBlockNumberFunc(c.chain.BlockNumber),
		backendmock.WithHeaderbyNumberFunc(c.chain.HeaderByNumber),
		backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { return 0, nil }),
		backendmock.WithNonceAtFunc(func(context.Context, common.Address, *big.Int) (uint64, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.mined) > 0 {
				return 1, nil
			}
			return 0, nil
		}),
		backendmock.WithSuggestedFeeAndTipFunc(func(ctx context.Context, _ *big.Int, _ int) (*big.Int, *big.Int, error) {
			c.mu.Lock()
			c.feeCalls++
			feeErr := c.feeErr
			c.mu.Unlock()
			if feeErr != nil {
				return nil, nil, feeErr
			}
			header, _ := c.chain.HeaderByNumber(ctx, nil)
			fee := new(big.Int).Mul(header.BaseFee, big.NewInt(2))
			return fee.Add(fee, big.NewInt(1)), big.NewInt(1), nil
		}),
		backendmock.WithFeeHistoryFunc(func(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.historyCalls++
			if c.historyTip == nil {
				return nil, errors.New("method not found")
			}
			h := &ethereum.FeeHistory{OldestBlock: big.NewInt(1)}
			for range 20 {
				h.Reward = append(h.Reward, []*big.Int{new(big.Int).Set(c.historyTip)})
			}
			return h, nil
		}),
		backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.sendCalls++
			if c.sendErr != nil {
				return c.sendErr(c.sendCalls)
			}
			return nil
		}),
		backendmock.WithBalanceAt(func(context.Context, common.Address, *big.Int) (*big.Int, error) {
			return big.NewInt(1_000_000_000), nil
		}),
		backendmock.WithTransactionReceiptFunc(func(ctx context.Context, h common.Hash) (*types.Receipt, error) {
			c.mu.Lock()
			hang, release := c.receiptHang, c.release
			c.mu.Unlock()
			if hang != nil && hang() {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-release:
					return nil, errors.New("released")
				}
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.persistentOnly != nil && c.persistentOnly() {
				if _, ok := transaction.PersistentCalls(ctx); !ok {
					return nil, endpointErr("context deadline exceeded")
				}
			}
			c.receiptCalls[h]++
			if c.receiptErr != nil {
				if err := c.receiptErr(); err != nil {
					return nil, err
				}
			}
			if c.mined[h] {
				status := types.ReceiptStatusSuccessful
				if c.reverted[h] {
					status = types.ReceiptStatusFailed
				}
				return &types.Receipt{Status: status, TxHash: h, BlockNumber: big.NewInt(1)}, nil
			}
			return nil, ethereum.NotFound
		}),
		backendmock.WithEstimateGasFunc(func(_ context.Context, msg ethereum.CallMsg) (uint64, error) {
			c.mu.Lock()
			c.estimateCalls++
			estimate := c.estimate
			c.mu.Unlock()
			if estimate == nil {
				return 0, errors.New("estimate not set")
			}
			return estimate(msg)
		}),
		backendmock.WithTransactionByHashFunc(func(_ context.Context, h common.Hash) (*types.Transaction, bool, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.lost {
				return nil, false, ethereum.NotFound
			}
			if tx, mined := c.find(h); tx != nil {
				return tx, !mined, nil
			}
			return nil, false, ethereum.NotFound
		}),
		backendmock.WithCallContractFunc(func(ctx context.Context, msg ethereum.CallMsg, _ *big.Int) ([]byte, error) {
			if err := ctx.Err(); err != nil {
				// as a failover endpoint answers a call with an ended
				// context (#847)
				return nil, endpointErr(err.Error())
			}
			if isMethod(msg, "currentRoundAnchor") {
				// the zero anchor of the harness's samples (#933)
				return make([]byte, 32), nil
			}
			return nil, errors.New("no contract")
		}),
	)
}

// lotteryHarness is an agent on the real redistribution contract and the
// real transaction service, over lotteryChain.
type lotteryHarness struct {
	chain *lotteryChain
	agent *Agent
	state *RedistributionState
}

func newLotteryHarness(t *testing.T, block uint64) *lotteryHarness {
	t.Helper()
	return newLotteryHarnessGas(t, block, 1_000_000)
}

// newLotteryHarnessGas is newLotteryHarness with the contract's gas
// limit; 0, the default setting, makes every first send estimate.
func newLotteryHarnessGas(t *testing.T, block, gasLimit uint64) *lotteryHarness {
	t.Helper()
	c := &lotteryChain{
		chain: newFakeChain(block), historyTip: big.NewInt(2_000_000), mined: make(map[common.Hash]bool),
		reverted: make(map[common.Hash]bool), receiptCalls: make(map[common.Hash]int),
	}
	svc, err := transaction.NewService(log.Noop, common.Address{}, c.backend(), signermock.New(signermock.WithSignTxFunc(c.sign)),
		mock.NewStateStore(), big.NewInt(5),
		monitormock.New(monitormock.WithWatchTransactionFunc(func(common.Hash, uint64) (<-chan types.Receipt, <-chan error, error) {
			return nil, nil, nil
		})), 0)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CleanupCloser(t, svc)
	contract := redistribution.New(swarm.RandAddress(t), common.Address{}, log.Noop, svc, common.HexToAddress("0xffff"), lotteryABI, gasLimit)
	state, err := NewRedistributionState(log.Noop, common.Address{}, mock.NewStateStore(), erc20mock.New(), svc)
	if err != nil {
		t.Fatal(err)
	}
	revealer := NewRevealer(state, redistribution.Single(contract), svc, c.chain, func() time.Duration { return testBlockTime }, ptBlocksPerRound, log.Noop)
	return &lotteryHarness{
		chain: c,
		state: state,
		agent: &Agent{logger: log.Noop, metrics: newMetrics(), backend: c.backend(), contracts: redistribution.Single(contract), revealer: revealer, state: state, overlay: swarm.RandAddress(t), rounds: StatedRoundTracker(ptBlocksPerRound, nil)},
	}
}

// checkReplacedOnce checks that the transaction was signed twice, the
// second time revealReplaceAfterBlocks or more after the first and before
// end, with a tip priced from the fee history as it was then.
func checkReplacedOnce(t *testing.T, signed []signedAt, end uint64, wantTip *big.Int) {
	t.Helper()
	if len(signed) != 2 {
		t.Fatalf("%d transactions signed, want the first and one replacement", len(signed))
	}
	first, second := signed[0], signed[1]
	if second.tx.Nonce() != first.tx.Nonce() {
		t.Fatalf("replacement nonce %d, want %d", second.tx.Nonce(), first.tx.Nonce())
	}
	if second.block < first.block+revealReplaceAfterBlocks {
		t.Fatalf("replaced at block %d, %d blocks after the send at %d, want at least %d", second.block, second.block-first.block, first.block, revealReplaceAfterBlocks)
	}
	if second.block >= end {
		t.Fatalf("replaced at block %d, after the phase ended at %d", second.block, end)
	}
	if first.tx.GasTipCap().Cmp(big.NewInt(2_200_000)) < 0 {
		t.Fatalf("first tip %s, want the history tip of at least 2200000", first.tx.GasTipCap())
	}
	if second.tx.GasTipCap().Cmp(wantTip) < 0 {
		t.Fatalf("replacement tip %s, want the history tip at the replacement, at least %s", second.tx.GasTipCap(), wantTip)
	}
}

// A commit no block includes is replaced after revealReplaceAfterBlocks
// with a tip priced from the history at that time; the stored commit hash
// is the replacement's, and once the replacement is mined the commit
// returns without an error inside the commit phase (#796 test 5).
func TestCommitReplacedWithinPhase(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newLotteryHarness(t, ptCommitStart)
		h.chain.mineOnSign = func(n int) bool { return n == 2 }
		h.chain.afterSign = func(n int) {
			if n == 1 {
				h.chain.setHistoryTip(big.NewInt(3_000_000)) // blocks now include more
			}
		}
		const round = 1
		h.state.SetSampleData(round-1, SampleData{ReserveSampleHash: swarm.NewAddress(make([]byte, swarm.HashSize)), StorageRadius: 1}, 0)
		sample, _ := h.state.SampleData(round - 1)

		err := h.agent.commit(roundCtx(t), sample, round)
		returnedAt := h.chain.chain.block()
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		if returnedAt >= ptRevealStart {
			t.Fatalf("commit returned at block %d, after the commit phase", returnedAt)
		}
		signed := h.chain.signedTxs()
		checkReplacedOnce(t, signed, ptRevealStart, big.NewInt(3_300_000))
		if got := h.state.CommitTx(round); got != signed[1].tx.Hash() {
			t.Fatalf("stored commit %s, want the replacement %s", got, signed[1].tx.Hash())
		}
	})
}

// A claim no block includes is replaced within the claim phase as the
// commit is (#796 test 6).
func TestClaimReplacedWithinPhase(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newLotteryHarness(t, ptClaimStart)
		h.chain.mineOnSign = func(n int) bool { return n == 2 }
		h.chain.afterSign = func(n int) {
			if n == 1 {
				h.chain.setHistoryTip(big.NewInt(3_000_000))
			}
		}

		txHash, err := h.agent.claim(roundCtx(t), h.agent.contracts.ForRound(1), 1, redistribution.ChunkInclusionProofs{})
		returnedAt := h.chain.chain.block()
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if returnedAt >= ptRoundEnd {
			t.Fatalf("claim returned at block %d, after the claim phase", returnedAt)
		}
		signed := h.chain.signedTxs()
		checkReplacedOnce(t, signed, ptRoundEnd, big.NewInt(3_300_000))
		if txHash != signed[1].tx.Hash() {
			t.Fatalf("claim returned %s, want the mined replacement %s", txHash, signed[1].tx.Hash())
		}
	})
}

// ptFixture is a revealFixture with the longer phases above, at block.
func ptFixture(t *testing.T, block uint64) *revealFixture {
	t.Helper()
	chain := newFakeChain(block)
	txs := newFakeTxs()
	f := &revealFixture{
		store: mock.NewStateStore(), chain: chain, txs: txs,
		contract:       &fakeContract{txs: txs, chain: chain},
		blocksPerRound: ptBlocksPerRound,
	}
	f.restart(t)
	f.setSample(1)
	return f
}

// A base fee that rises by 12.5 % per block, the most a full block allows:
// the pending commit is replaced before the base fee passes its fee cap,
// which is before revealReplaceAfterBlocks (#796 test 7). The fee cap is
// 100 and the base fee 64 at the send, so the base fee passes it 4 blocks
// later.
func TestCommitReplacedBeforeFeeCapPassed(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := ptFixture(t, ptCommitStart)
		f.chain.baseFeeAt = func(block uint64) *big.Int {
			n := int64(block - ptCommitStart)
			v := new(big.Int).Mul(big.NewInt(64), new(big.Int).Exp(big.NewInt(9), big.NewInt(n), nil))
			return v.Div(v, new(big.Int).Exp(big.NewInt(8), big.NewInt(n), nil))
		}
		passedAt := uint64(ptCommitStart)
		for f.chain.baseFeeAt(passedAt).Cmp(big.NewInt(100)) <= 0 {
			passedAt++
		}

		f.contract.commitResult = func(ctx context.Context, h common.Hash) error {
			f.txs.set(h, transaction.TxPending)
			<-ctx.Done()
			return ctx.Err()
		}
		var mu sync.Mutex
		var replacedAt []uint64
		f.txs.onReplace = func(n common.Hash) {
			mu.Lock()
			replacedAt = append(replacedAt, f.chain.block())
			mu.Unlock()
			go func() {
				time.Sleep(testBlockTime)
				f.txs.set(n, transaction.TxMined)
			}()
		}
		sample, _ := f.state().SampleData(0)

		if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
			t.Fatalf("commit: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(replacedAt) == 0 {
			t.Fatal("the commit was not replaced")
		}
		if replacedAt[0] >= passedAt {
			t.Fatalf("first replacement at block %d, the base fee passed the fee cap at block %d", replacedAt[0], passedAt)
		}
	})
}

// The first commit is mined after its replacement was sent: the commit
// returns done soon after, with no further replacement, the stored commit
// is the replacement, which then reads as cancelled with its nonce used,
// and the revealer reveals (#796 test 8).
func TestOlderCommitMined(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := ptFixture(t, ptCommitStart)
		var mu sync.Mutex
		var first, replacement common.Hash
		var minedAt uint64
		f.contract.commitResult = func(ctx context.Context, h common.Hash) error {
			mu.Lock()
			first = h
			mu.Unlock()
			f.txs.set(h, transaction.TxPending)
			<-ctx.Done()
			return ctx.Err()
		}
		f.txs.onReplace = func(n common.Hash) {
			mu.Lock()
			replacement = n
			h := first
			mu.Unlock()
			go func() {
				time.Sleep(testBlockTime)
				mu.Lock()
				minedAt = f.chain.block()
				mu.Unlock()
				f.txs.set(h, transaction.TxMined)
			}()
		}
		sample, _ := f.state().SampleData(0)

		if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
			t.Fatalf("commit: %v", err)
		}
		returnedAt := f.chain.block()
		mu.Lock()
		repl, mined := replacement, minedAt
		mu.Unlock()
		if returnedAt > mined+1 {
			t.Fatalf("commit returned at block %d, the older commit was mined at block %d", returnedAt, mined)
		}
		f.txs.mu.Lock()
		replacements := len(f.txs.replaced)
		f.txs.mu.Unlock()
		if replacements != 1 {
			t.Fatalf("%d replacements, want 1: none after the older commit was mined", replacements)
		}
		if repl == (common.Hash{}) {
			t.Fatal("no replacement sent")
		}
		if got := f.state().CommitTx(1); got != repl {
			t.Fatalf("stored commit %s, want the replacement %s", got, repl)
		}

		f.txs.set(repl, transaction.TxCancelled)
		f.chain.setNonceAt(func(uint64) (uint64, error) { return 1, nil })
		if !f.revealer.revealUntil(roundCtx(t), 1) {
			t.Fatal("not revealed after the older commit was mined")
		}
		if _, reveals := f.contract.counts(); reveals != 1 {
			t.Fatalf("%d reveals, want 1", reveals)
		}
	})
}

// A first send that does not reach its broadcast within its step, here
// because the reads before the signing outlast the step, is sent again at
// the next step, and the round is still committed in its phase.
func TestCommitFirstSendRetried(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := ptFixture(t, ptCommitStart)
		f.contract.commitPre = func(ctx context.Context, n int) error {
			if n == 1 {
				<-ctx.Done() // a silent endpoint
				return ctx.Err()
			}
			return nil
		}
		sample, _ := f.state().SampleData(0)

		if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if returnedAt := f.chain.block(); returnedAt >= ptRevealStart {
			t.Fatalf("commit returned at block %d, after the commit phase", returnedAt)
		}
		if commits, _ := f.contract.counts(); commits != 1 {
			t.Fatalf("%d commits sent, want 1", commits)
		}
		if _, ok := f.state().CommitKey(1); !ok {
			t.Fatal("commit key removed")
		}
	})
}

// The balance check prices with the history tip: a balance that covers 15
// transactions at a 1 wei tip but not at the history tip does not play
// (#796 test 9). Without a history it plays, as before.
func TestFundsCheckUsesHistoryTip(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		historyTip *big.Int
		play       bool
	}{
		// 15 x 250,000 gas x (2 x 1 wei + 2,200,000 wei) is above the
		// balance of 1,000,000,000 wei
		{"history tip", big.NewInt(2_000_000), false},
		// without a history the tip is the suggested 1 wei: 15 x
		// 250,000 x (2 + 1) is below the balance
		{"no history", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newLotteryHarness(t, ptCommitStart)
				h.chain.setHistoryTip(tc.historyTip)

				minBalance, play, err := h.agent.HasEnoughFundsToPlay(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if play != tc.play {
					t.Fatalf("plays %v with a balance of 1000000000 against a minimum of %s, want %v", play, minBalance, tc.play)
				}
			})
		})
	}
}

// The fee history is read at most once per block: twenty balance checks
// and two lottery sends in one block, all at once, make one eth_feeHistory
// call, and the first read after a new block makes a new one (#796 test
// 10). Running them at once lets the race detector see the shared read.
func TestFeeHistoryReadOncePerBlock(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newLotteryHarness(t, ptCommitStart)
		svc := h.agent.revealer.txService
		calls := func() int {
			h.chain.mu.Lock()
			defer h.chain.mu.Unlock()
			return h.chain.historyCalls
		}
		to := common.HexToAddress("0xffff")
		send := func() {
			if _, err := svc.Send(context.Background(), &transaction.TxRequest{
				To: &to, GasLimit: 100_000, Value: big.NewInt(0), TipFromHistory: true,
			}, 0); err != nil {
				t.Error(err)
			}
		}

		block := h.chain.chain.block()
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if _, _, err := h.agent.HasEnoughFundsToPlay(context.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Go(send)
		wg.Go(send)
		wg.Wait()
		if now := h.chain.chain.block(); now != block {
			t.Fatalf("the checks and sends ran from block %d to %d, want one block", block, now)
		}
		if n := calls(); n != 1 {
			t.Fatalf("%d eth_feeHistory calls for 20 balance checks and 2 sends in one block, want 1", n)
		}
		for _, s := range h.chain.signedTxs() {
			if s.tx.GasTipCap().Cmp(big.NewInt(2_200_000)) < 0 {
				t.Fatalf("send tip %s, want the history tip of at least 2200000", s.tx.GasTipCap())
			}
		}

		time.Sleep(testBlockTime)
		if _, _, err := h.agent.HasEnoughFundsToPlay(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := calls(); n != 2 {
			t.Fatalf("%d eth_feeHistory calls after a new block, want 2", n)
		}
	})
}

// pendingCommit makes the fake contract's commit pending on chain until
// the step's context ends, and records its hash.
func pendingCommit(f *revealFixture, first *common.Hash, mu *sync.Mutex) {
	f.contract.commitResult = func(ctx context.Context, h common.Hash) error {
		mu.Lock()
		*first = h
		mu.Unlock()
		f.txs.set(h, transaction.TxPending)
		<-ctx.Done()
		return ctx.Err()
	}
}

// The end paths of a commit's loop, with the error each returns and whether
// the commit key is kept. A cancelled newest transaction keeps the key:
// another transaction of the round may be the one mined, and the revealer
// decides. A revert removes it, as does a phase that ends before anything
// was sent.
func TestCommitLoopEnds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// at runs after the given number of blocks from the send
		at      uint64
		set     func(f *revealFixture, first common.Hash)
		pre     bool // every send fails before its broadcast
		want    error
		notWant error
		keepKey bool
	}{
		{
			name: "newest cancelled", at: 1,
			set:  func(f *revealFixture, first common.Hash) { f.txs.set(first, transaction.TxCancelled) },
			want: transaction.ErrTransactionCancelled, notWant: transaction.ErrTransactionReverted, keepKey: true,
		},
		{
			name: "older reverted, newest cancelled", at: revealReplaceAfterBlocks + 1,
			set: func(f *revealFixture, first common.Hash) {
				f.txs.set(first, transaction.TxReverted)
				f.txs.mu.Lock()
				repl := f.txs.replaced[0]
				f.txs.mu.Unlock()
				f.txs.set(repl, transaction.TxCancelled)
			},
			want: transaction.ErrTransactionReverted, keepKey: false,
		},
		{
			name: "newest reverted at a later step", at: 4,
			set:  func(f *revealFixture, first common.Hash) { f.txs.set(first, transaction.TxReverted) },
			want: transaction.ErrTransactionReverted, keepKey: false,
		},
		{
			name: "nothing sent in the phase", pre: true,
			// logged at the phase's end, so the round is skipped (#847)
			want: errSkipCommit, keepKey: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := ptFixture(t, ptCommitStart)
				logs := &lockedBuffer{}
				f.revealer.logger = log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
				var mu sync.Mutex
				var first common.Hash
				pendingCommit(f, &first, &mu)
				if tc.pre {
					f.contract.commitPre = func(ctx context.Context, _ int) error {
						<-ctx.Done()
						return ctx.Err()
					}
				} else {
					go func() {
						time.Sleep(time.Duration(tc.at)*testBlockTime + testBlockTime/2)
						mu.Lock()
						h := first
						mu.Unlock()
						tc.set(f, h)
					}()
				}
				sample, _ := f.state().SampleData(0)

				err := f.agent.commit(roundCtx(t), sample, 1)
				if !errors.Is(err, tc.want) {
					t.Fatalf("commit: %v, want %v", err, tc.want)
				}
				if tc.notWant != nil && errors.Is(err, tc.notWant) {
					t.Fatalf("commit: %v, must not be %v", err, tc.notWant)
				}
				if _, ok := f.state().CommitKey(1); ok != tc.keepKey {
					t.Fatalf("commit key kept %v, want %v", ok, tc.keepKey)
				}
				if commits, _ := f.contract.counts(); tc.pre && commits != 0 {
					t.Fatalf("%d commits sent", commits)
				}
				// #847 test 12: a definite outcome logs no outcome line;
				// nothing sent logs the one "not sent" line
				if tc.pre {
					lineWith(t, logs, commitNotSentMsg)
				} else {
					noOutcomeLine(t, logs)
				}
			})
		})
	}
}

// A commit mined after the last step of the phase looked at it is still
// found when the phase ends.
func TestCommitMinedInLastBlock(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := ptFixture(t, ptCommitStart)
		logs := &lockedBuffer{}
		f.revealer.logger = log.NewLogger(t.Name(), log.WithSink(logs), log.WithVerbosity(log.VerbosityAll)).Build()
		var mu sync.Mutex
		var first common.Hash
		pendingCommit(f, &first, &mu)
		go func() {
			// half a block after the step at the phase's last block
			time.Sleep(time.Duration(ptRevealStart-1-ptCommitStart)*testBlockTime + testBlockTime/2)
			mu.Lock()
			h := first
			mu.Unlock()
			f.txs.set(h, transaction.TxMined)
		}()
		sample, _ := f.state().SampleData(0)

		if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
			t.Fatalf("commit: %v", err)
		}
		noOutcomeLine(t, logs) // #847 test 12
	})
}

// A sent commit that a synced backend does not know is sent again
// unchanged at the next step, not replaced, while it is younger than
// revealReplaceAfterBlocks and its fee cap is not at risk.
func TestLostCommitRebroadcast(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := ptFixture(t, ptCommitStart)
		var mu sync.Mutex
		var first common.Hash
		f.contract.commitResult = func(ctx context.Context, h common.Hash) error {
			mu.Lock()
			first = h
			mu.Unlock()
			<-ctx.Done() // the endpoint dropped it: the chain does not know it
			return ctx.Err()
		}
		go func() {
			time.Sleep(revealStepBlocks*testBlockTime + testBlockTime/2)
			mu.Lock()
			h := first
			mu.Unlock()
			f.txs.set(h, transaction.TxMined)
		}()
		sample, _ := f.state().SampleData(0)

		if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
			t.Fatalf("commit: %v", err)
		}
		f.txs.mu.Lock()
		defer f.txs.mu.Unlock()
		if len(f.txs.rebroadcast) == 0 || f.txs.rebroadcast[0] != first {
			t.Fatalf("rebroadcasts %v, want the lost commit %s", f.txs.rebroadcast, first)
		}
		if len(f.txs.replaced) != 0 {
			t.Fatalf("%d replacements of a commit younger than %d blocks", len(f.txs.replaced), revealReplaceAfterBlocks)
		}
	})
}

// The newest commit reads as cancelled while the lookup of the older one
// fails: the loop does not end as cancelled but looks again, and finds the
// older commit mined once its lookup answers.
func TestCancelledCommitRechecksOlder(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := ptFixture(t, ptCommitStart)
		var mu sync.Mutex
		var first common.Hash
		pendingCommit(f, &first, &mu)
		f.txs.onReplace = func(n common.Hash) {
			mu.Lock()
			h := first
			mu.Unlock()
			go func() {
				time.Sleep(testBlockTime / 2)
				f.txs.mu.Lock()
				f.txs.lookupErrs = map[common.Hash]error{h: errors.New("lookup failed")}
				f.txs.states[n] = transaction.TxCancelled
				f.txs.states[h] = transaction.TxMined
				f.txs.mu.Unlock()
				time.Sleep(3 * testBlockTime) // the lookup answers again
				f.txs.mu.Lock()
				f.txs.lookupErrs = nil
				f.txs.mu.Unlock()
			}()
		}
		sample, _ := f.state().SampleData(0)

		if err := f.agent.commit(roundCtx(t), sample, 1); err != nil {
			t.Fatalf("commit: %v, want the older commit found mined", err)
		}
	})
}
