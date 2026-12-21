// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	erc20mock "github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20/mock"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storer"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// The funds check from recorded gas (#910, the funds-check-observed-gas
// spec, section 8). The price P is fcPrice in every test. In the funds
// fixture the backend suggests fcPrice - fcHistoryRaise and the fee
// history raises the tip by fcHistoryRaise, so P differs from the
// suggested fee cap and a requirement at the suggested one shows; in the
// gas harness P is the suggested fee cap.

const (
	fcPrice = 7
	// fcHistoryRaise is how much the fee history raises the tip in the
	// funds fixture
	fcHistoryRaise = 2
	fcChainID      = 100
	fcFloor        = minTxCountToCover * avgTxGas // 3,750,000
)

// fakeReceipts answers receipt reads from a table of gas used.
type fakeReceipts struct {
	mu     sync.Mutex
	gas    map[common.Hash]uint64
	status map[common.Hash]uint64 // default 1
	err    error
	// hang, when not nil, makes every read wait for its context or for
	// hang to close
	hang  chan struct{}
	reads []common.Hash
}

func newFakeReceipts() *fakeReceipts {
	return &fakeReceipts{gas: make(map[common.Hash]uint64), status: make(map[common.Hash]uint64)}
}

func (f *fakeReceipts) set(h common.Hash, gas uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gas[h] = gas
}

func (f *fakeReceipts) TransactionReceipt(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	f.mu.Lock()
	f.reads = append(f.reads, h)
	hang, err := f.hang, f.err
	gas, ok := f.gas[h]
	status, set := f.status[h]
	f.mu.Unlock()
	if hang != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-hang:
			return nil, errors.New("released")
		}
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("not found")
	}
	if !set {
		status = types.ReceiptStatusSuccessful
	}
	return &types.Receipt{Status: status, GasUsed: gas, TxHash: h}, nil
}

func (f *fakeReceipts) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

// fundsChain answers the funds check's balance and price reads.
type fundsChain struct {
	*fakeChain
	mu      sync.Mutex
	balance *big.Int
	// fee is the suggested fee cap; 0 is fcPrice
	fee int64
}

func (c *fundsChain) BalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return new(big.Int).Set(c.balance), nil
}

func (c *fundsChain) setBalance(b *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.balance = b
}

func (c *fundsChain) SuggestedFeeAndTip(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
	fee := c.fee
	if fee == 0 {
		fee = fcPrice
	}
	return big.NewInt(fee), big.NewInt(1), nil
}

type fundsFixture struct {
	store    storage.StateStorer
	state    *RedistributionState
	agent    *Agent
	chain    *fundsChain
	receipts *fakeReceipts
	logs     *bytes.Buffer
	next     byte
}

// newFundsFixture is an agent with only what the funds check reads, on
// store, with gas records of chain fcChainID.
func newFundsFixture(t *testing.T, store storage.StateStorer, keyOn bool) *fundsFixture {
	t.Helper()
	f := &fundsFixture{store: store, receipts: newFakeReceipts(), logs: &bytes.Buffer{}}
	logger := log.NewLogger(t.Name(), log.WithSink(f.logs), log.WithVerbosity(log.VerbosityAll)).Build()
	// the fee history raises the tip, so P is not the suggested fee cap
	txs := transactionmock.New(transactionmock.WithRaiseTipFromHistoryFunc(func(_ context.Context, tip *big.Int) *big.Int {
		return new(big.Int).Add(tip, big.NewInt(fcHistoryRaise))
	}))
	state, err := NewRedistributionState(logger, common.Address{}, store, erc20mock.New(), txs)
	if err != nil {
		t.Fatal(err)
	}
	state.UseGasRecords(fcChainID, f.receipts)
	f.state = state
	f.chain = &fundsChain{fakeChain: newFakeChain(0), balance: big.NewInt(1_000_000_000_000), fee: fcPrice - fcHistoryRaise}
	rv := NewRevealer(state, nil, txs, f.chain, func() time.Duration { return testBlockTime }, testBlocksPerRound, log.Noop)
	testutil.CleanupCloser(t, rv)
	opts := []AgentOption{}
	if keyOn {
		opts = append(opts, WithFundsCheckGasFromReceipts(true))
	}
	f.agent = &Agent{logger: log.Noop, metrics: newMetrics(), backend: f.chain, state: state, revealer: rv}
	for _, o := range opts {
		o(f.agent)
	}
	return f
}

// record records gas for kind and round through a receipt.
func (f *fundsFixture) record(t *testing.T, kind GasKind, round, gas uint64) {
	t.Helper()
	f.next++
	h := common.Hash{0xfc, f.next}
	f.receipts.set(h, gas)
	f.state.RecordGas(context.Background(), kind, round, h)
}

func (f *fundsFixture) recordRound(t *testing.T, round, commit, reveal, claim uint64) {
	t.Helper()
	f.record(t, GasCommit, round, commit)
	f.record(t, GasReveal, round, reveal)
	f.record(t, GasClaim, round, claim)
}

// required runs the funds check and returns the requirement in gas
// (the requirement divided by P) and whether the node may play.
func (f *fundsFixture) required(t *testing.T) (uint64, bool) {
	t.Helper()
	req, ok, err := f.agent.HasEnoughFundsToPlay(context.Background())
	if err != nil {
		t.Fatalf("HasEnoughFundsToPlay: %v", err)
	}
	q, r := new(big.Int).QuoRem(req, big.NewInt(fcPrice), new(big.Int))
	if r.Sign() != 0 {
		t.Fatalf("requirement %s is not a multiple of the price %d", req, fcPrice)
	}
	return q.Uint64(), ok
}

func (f *fundsFixture) wantRequired(t *testing.T, want uint64) {
	t.Helper()
	if got, _ := f.required(t); got != want {
		t.Fatalf("requirement %d gas x P, want %d gas x P", got, want)
	}
}

// T0: with the key off the requirement is today's whatever is recorded,
// and the records are shown. Mutation caught: ignoring the key.
func TestFundsCheckKeyOff(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), false)
	f.recordRound(t, 1, 400_000, 500_000, 900_000)
	f.wantRequired(t, fcFloor)
	want := FundsCheckGas{Active: false, Commit: 400_000, Reveal: 500_000, Claim: 900_000, PerRound: 1_800_000, Rounds: 5}
	if got := f.agent.FundsCheckGas(); got != want {
		t.Fatalf("fundsCheckGas %+v, want %+v", got, want)
	}
}

// T1: key on, nothing recorded: today's requirement.
func TestFundsCheckNoRecords(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	f.wantRequired(t, fcFloor)
}

// T2: records below the floor leave today's requirement. Mutation caught:
// removing the max with the floor.
func TestFundsCheckBelowFloor(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	f.recordRound(t, 1, 160_000, 200_000, 300_000)
	f.wantRequired(t, fcFloor)
}

// T3: records above the floor: five rounds of them. Mutation caught:
// rounds = 1.
func TestFundsCheckAboveFloor(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	f.recordRound(t, 1, 400_000, 500_000, 900_000)
	f.wantRequired(t, 9_000_000)
}

// T3b: a kind with no record counts as 250,000. Mutation caught: a
// fallback of 0.
func TestFundsCheckFallbackPerKind(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	f.record(t, GasCommit, 1, 700_000)
	f.wantRequired(t, 6_000_000)
}

// T4: the highest of the last five counts, and a sixth record drops the
// oldest. Mutations caught: the last record instead of the highest;
// never dropping records beyond five.
func TestFundsCheckHighestOfFive(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	f.record(t, GasClaim, 1, 900_000)
	for r := uint64(2); r <= 5; r++ {
		f.record(t, GasClaim, r, 300_000)
	}
	f.wantRequired(t, 7_000_000)
	f.record(t, GasClaim, 6, 300_000)
	f.wantRequired(t, 4_000_000)
}

// T5: a reverted receipt is not recorded. Mutation caught: recording it.
func TestFundsCheckRevertedNotRecorded(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	h := common.Hash{0xee}
	f.receipts.set(h, 2_000_000)
	f.receipts.status[h] = types.ReceiptStatusFailed
	f.state.RecordGas(context.Background(), GasClaim, 1, h)
	if g := f.agent.FundsCheckGas(); g.Claim != 0 {
		t.Fatalf("claim record %d, want none", g.Claim)
	}
	f.wantRequired(t, fcFloor)
}

// T6: a zero hash (AlreadyCommitted, AlreadyRevealed) records nothing and
// reads no receipt. Mutation caught: reading the receipt for it.
func TestFundsCheckZeroHash(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	for _, k := range []GasKind{GasCommit, GasReveal, GasClaim} {
		f.state.RecordGas(context.Background(), k, 1, common.Hash{})
	}
	if n := f.receipts.readCount(); n != 0 {
		t.Fatalf("%d receipt reads for a zero hash, want none", n)
	}
	if g := f.agent.FundsCheckGas(); g.Commit != 0 || g.Reveal != 0 || g.Claim != 0 {
		t.Fatalf("records %+v, want none", g)
	}
}

// T7: the records survive a restart. Mutation caught: keeping them in
// memory only.
func TestFundsCheckRecordsPersist(t *testing.T) {
	t.Parallel()
	store := mock.NewStateStore()
	f := newFundsFixture(t, store, true)
	f.recordRound(t, 1, 400_000, 500_000, 900_000)
	f.wantRequired(t, 9_000_000)
	before := f.agent.FundsCheckGas()

	g := newFundsFixture(t, store, true)
	g.wantRequired(t, 9_000_000)
	if after := g.agent.FundsCheckGas(); after != before {
		t.Fatalf("after a restart %+v, before %+v", after, before)
	}
}

// T8: records of another chain are ignored, logged once at Info, and
// replaced by the first new receipt. Mutation caught: skipping the chain
// ID comparison.
func TestFundsCheckOtherChain(t *testing.T) {
	t.Parallel()
	store := mock.NewStateStore()
	if err := store.Put(gasRecordsKey, gasRecords{ChainID: 11155111, Claim: []gasRecord{{Round: 3, Gas: 2_000_000}}}); err != nil {
		t.Fatal(err)
	}
	f := newFundsFixture(t, store, true)
	f.wantRequired(t, fcFloor)
	if n := strings.Count(f.logs.String(), "gas records from another chain ignored"); n != 1 {
		t.Fatalf("%d lines about another chain, want 1: %s", n, f.logs.String())
	}
	if !strings.Contains(f.logs.String(), `"level"="info"`) {
		t.Fatalf("the line is not at Info: %s", f.logs.String())
	}
	f.record(t, GasCommit, 4, 400_000)
	var stored gasRecords
	if err := store.Get(gasRecordsKey, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.ChainID != fcChainID || len(stored.Claim) != 0 || len(stored.Commit) != 1 || stored.Commit[0].Gas != 400_000 {
		t.Fatalf("stored %+v, want only the new commit on chain %d", stored, fcChainID)
	}
}

// undecodable is stored as bytes that are not JSON of the records.
type undecodable struct{}

func (undecodable) MarshalBinary() ([]byte, error) { return []byte("{not json"), nil }

// T9: a key that does not decode gives no records and one Warning; the
// check does not fail. Mutation caught: returning the decode error from
// the check.
func TestFundsCheckUndecodable(t *testing.T) {
	t.Parallel()
	store := mock.NewStateStore()
	if err := store.Put(gasRecordsKey, undecodable{}); err != nil {
		t.Fatal(err)
	}
	f := newFundsFixture(t, store, true)
	f.wantRequired(t, fcFloor)
	f.wantRequired(t, fcFloor)
	if n := strings.Count(f.logs.String(), `"level"="warning"`); n != 1 {
		t.Fatalf("%d warnings, want 1: %s", n, f.logs.String())
	}
}

// T11: a balance equal to the requirement is not enough. Mutation caught:
// >= instead of >.
func TestFundsCheckBalanceEqual(t *testing.T) {
	t.Parallel()
	f := newFundsFixture(t, mock.NewStateStore(), true)
	f.chain.setBalance(big.NewInt(fcFloor * fcPrice))
	if _, ok := f.required(t); ok {
		t.Fatal("a balance equal to the requirement passes")
	}
	f.chain.setBalance(big.NewInt(fcFloor*fcPrice + 1))
	if _, ok := f.required(t); !ok {
		t.Fatal("a balance above the requirement fails")
	}
}

// gasHarness is the switch harness, playing rounds on its old contract,
// with gas records read from receipts.
type gasHarness struct {
	*switchHarness
	receipts *fakeReceipts
	balance  *fundsChain
}

func newGasHarness(t *testing.T, block uint64, keyOn bool) *gasHarness {
	t.Helper()
	h := newSwitchHarness(t, block)
	fr := newFakeReceipts()
	h.state.UseGasRecords(fcChainID, fr)
	fc := &fundsChain{fakeChain: h.chain, balance: big.NewInt(1_000_000_000_000)}
	h.agent.backend = fc
	h.agent.gasFromReceipts.Store(keyOn)
	return &gasHarness{switchHarness: h, receipts: fr, balance: fc}
}

// the hashes the harness's fake contract answers
func gasCommitHash(round uint64) common.Hash { return common.Hash{1, byte(round)} }

var (
	gasRevealHash = common.Hash{2}
	gasClaimHash  = common.Hash{3}
)

const gasRound = swS - 1 // played on the old contract

// commitPath runs the agent's commit of gasRound.
func (h *gasHarness) commitPath(t *testing.T) {
	t.Helper()
	h.commitRound(t, gasRound, []byte{9}, false)
	h.only(t, "commit", "old")
}

// revealPath runs the reveal of gasRound after a commit stored for it.
func (h *gasHarness) revealPath(t *testing.T) {
	t.Helper()
	h.revealRound(t, gasRound)
	h.only(t, "reveal", "old")
	if !h.state.HasRevealed(gasRound) {
		t.Fatal("not revealed")
	}
}

// claimPath runs the claim of gasRound, which the node won.
func (h *gasHarness) claimPath(t *testing.T) {
	t.Helper()
	h.state.SetCurrentBlock(h.chain.block())
	h.committed(t, gasRound, swOld)
	h.state.SetHasRevealed(gasRound)
	sample := storer.RandSample(t, []byte{9})
	h.state.SetSampleData(gasRound-1, SampleData{Anchor1: []byte{9}, ReserveSampleItems: sample.Items, StorageRadius: 1}, 0)
	h.main.winner = true
	if err := h.agent.handleClaim(context.Background(), gasRound); err != nil {
		t.Fatalf("handleClaim: %v", err)
	}
	h.only(t, "claim", "old")
}

// T12a/b/c: each path records its receipt's gas with the key off.
// Mutations caught: collecting records only when the key is on; removing
// the record call at the commit, reveal or claim site.
func TestFundsCheckRecordedOnEachPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind GasKind
		hash common.Hash
		run  func(*testing.T, *gasHarness)
		at   func() uint64 // the block the path starts at
	}{
		{"commit", GasCommit, gasCommitHash(gasRound), func(t *testing.T, h *gasHarness) { t.Helper(); h.commitPath(t) }, func() uint64 { return gasRound * ljL }},
		{"reveal", GasReveal, gasRevealHash, func(t *testing.T, h *gasHarness) {
			t.Helper()
			h.commitPath(t)
			h.revealPath(t)
		}, func() uint64 { return gasRound * ljL }},
		{"claim", GasClaim, gasClaimHash, func(t *testing.T, h *gasHarness) { t.Helper(); h.claimPath(t) }, func() uint64 { return gasRound*ljL + ljL/2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newGasHarness(t, tc.at(), false)
				h.receipts.set(gasCommitHash(gasRound), 400_000)
				h.receipts.set(gasRevealHash, 400_000)
				h.receipts.set(gasClaimHash, 400_000)
				tc.run(t, h)
				g := h.agent.FundsCheckGas()
				got := map[GasKind]uint64{GasCommit: g.Commit, GasReveal: g.Reveal, GasClaim: g.Claim}[tc.kind]
				if got != 400_000 {
					t.Fatalf("%s record %d after the path, want 400000 (%+v)", tc.kind, got, g)
				}
				// the record is of the round the path played
				h.state.mtx.Lock()
				recs := append([]gasRecord(nil), *h.state.gas.list(tc.kind)...)
				h.state.mtx.Unlock()
				if len(recs) != 1 || recs[0].Round != gasRound {
					t.Fatalf("%s records %+v, want one of round %d", tc.kind, recs, gasRound)
				}
				if g.Active {
					t.Fatal("key reported on")
				}
			})
		})
	}
}

// T10: a receipt read error records nothing, and each path returns as
// today.
func TestFundsCheckReceiptError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *gasHarness)
		at   uint64
	}{
		{"commit", func(t *testing.T, h *gasHarness) { t.Helper(); h.commitPath(t) }, gasRound * ljL},
		{"reveal", func(t *testing.T, h *gasHarness) {
			t.Helper()
			h.commitPath(t)
			h.revealPath(t)
		}, gasRound * ljL},
		{"claim", func(t *testing.T, h *gasHarness) { t.Helper(); h.claimPath(t) }, gasRound*ljL + ljL/2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newGasHarness(t, tc.at, true)
				h.receipts.err = errors.New("endpoint down")
				tc.run(t, h)
				if g := h.agent.FundsCheckGas(); g.Commit != 0 || g.Reveal != 0 || g.Claim != 0 {
					t.Fatalf("records %+v after read errors, want none", g)
				}
				if h.receipts.readCount() == 0 {
					t.Fatal("no receipt read")
				}
			})
		})
	}
}

// T14: with the key on, a commit whose record raises the requirement above
// the balance is still revealed: no funds check runs on the reveal path.
// Mutation caught: a funds check in the reveal step that skips the reveal.
func TestFundsCheckNeverHoldsBackAReveal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newGasHarness(t, gasRound*ljL, true)
		h.receipts.set(gasCommitHash(gasRound), 2_000_000)
		h.receipts.set(gasRevealHash, 400_000)
		// just above the floor: the node passes today's check
		h.balance.setBalance(big.NewInt(fcFloor*fcPrice + 1))
		if _, ok, err := h.agent.HasEnoughFundsToPlay(context.Background()); err != nil || !ok {
			t.Fatalf("before the commit: has funds %v, %v", ok, err)
		}
		h.commitPath(t)
		if _, ok, err := h.agent.HasEnoughFundsToPlay(context.Background()); err != nil || ok {
			t.Fatalf("after the commit's record: has funds %v, %v; want false", ok, err)
		}
		h.revealPath(t)
		if g := h.agent.FundsCheckGas(); g.Reveal != 400_000 {
			t.Fatalf("reveal record %d, want 400000", g.Reveal)
		}
	})
}

// T15: a reveal reported twice for one round (two revealed() paths) is
// recorded once, and the four older records stay. Mutation caught:
// recording a round already held.
func TestFundsCheckRoundRecordedOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newGasHarness(t, gasRound*ljL, true)
		for r := uint64(1); r <= 4; r++ {
			hash := common.Hash{0x50, byte(r)}
			h.receipts.set(hash, 100_000*r)
			h.state.RecordGas(context.Background(), GasReveal, r, hash)
		}
		a, b := common.Hash{0x51}, common.Hash{0x52}
		h.receipts.set(a, 300_000)
		h.receipts.set(b, 300_000)
		h.agent.revealer.revealed(context.Background(), 5, a)
		h.agent.revealer.revealed(context.Background(), 5, b)

		h.state.mtx.Lock()
		rounds := make([]uint64, 0, len(h.state.gas.Reveal))
		for _, e := range h.state.gas.Reveal {
			rounds = append(rounds, e.Round)
		}
		h.state.mtx.Unlock()
		if want := []uint64{1, 2, 3, 4, 5}; !slices.Equal(rounds, want) {
			t.Fatalf("reveal records of rounds %v, want %v", rounds, want)
		}
	})
}

// T16: a receipt read that does not answer is given up after
// gasRecordTimeout; nothing is recorded and the reveal step returns.
// Mutation caught: reading with the caller's context, without the
// timeout.
func TestFundsCheckReceiptTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newGasHarness(t, gasRound*ljL, true)
		h.receipts.hang = make(chan struct{})
		defer close(h.receipts.hang)

		// the caller's context lasts the rest of the reveal phase, as the
		// step's does
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		start := time.Now()
		h.agent.revealer.revealed(ctx, gasRound, gasRevealHash)
		// the spec's 5 s, written out so that a longer gasRecordTimeout fails
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("the record call took %v, want at most 5s", took)
		}
		if !h.state.HasRevealed(gasRound) {
			t.Fatal("the reveal was not marked")
		}
		if g := h.agent.FundsCheckGas(); g.Reveal != 0 {
			t.Fatalf("reveal record %d, want none", g.Reveal)
		}
	})
}
