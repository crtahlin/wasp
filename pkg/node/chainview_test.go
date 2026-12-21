// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/failover"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// The view behind GET /chain (#916, spec sections 4 and 7).

// blockTimes is a backend that reports a span value and a window value
// and has no chain method; a sequence of span values is answered one per
// call, the last one repeated.
type blockTimes struct {
	transaction.Backend
	mu     sync.Mutex
	spans  []time.Duration
	window time.Duration
	reads  int
}

func (b *blockTimes) AverageBlockTime() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads++
	if len(b.spans) == 0 {
		return 0
	}
	s := b.spans[0]
	if len(b.spans) > 1 {
		b.spans = b.spans[1:]
	}
	return s
}

func (b *blockTimes) WindowBlockTime() time.Duration { return b.window }

// fakeLottery stands in for the agent's Status.
type fakeLottery struct {
	round uint64
	block uint64
	err   error
}

func (f fakeLottery) Status() (*storageincentives.Status, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &storageincentives.Status{Round: f.round, Block: f.block}, nil
}

func newTestView(backend transaction.Backend) *chainView {
	return &chainView{
		networkID:         4242,
		chainID:           12345,
		profile:           chainprofile.Gnosis(),
		chainCfg:          config.Mainnet,
		backend:           backend,
		configured:        5 * time.Second,
		confirmationDepth: 4,
		failures:          chaincheck.NewFailures(),
		report:            &startCheckReport{},
	}
}

func durOf(d *time.Duration) time.Duration {
	if d == nil {
		return -1
	}
	return *d
}

func TestChainViewBlockTimeSource(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name               string
		explicit           bool
		spans              []time.Duration
		window             time.Duration
		source             string
		inUse, step        time.Duration
		span, windowReport time.Duration // -1: null
	}{
		{"explicit, measured 2 s", true, []time.Duration{2 * time.Second}, 3 * time.Second, "explicit", 5 * time.Second, 5 * time.Second, 2 * time.Second, 3 * time.Second},
		{"measured", false, []time.Duration{2 * time.Second}, 3 * time.Second, "measured", 2 * time.Second, 3 * time.Second, 2 * time.Second, 3 * time.Second},
		{"nothing measured", false, nil, 0, "fallback", 5 * time.Second, 5 * time.Second, -1, -1},
	} {
		v := newTestView(&blockTimes{spans: tc.spans, window: tc.window})
		v.explicit = tc.explicit
		bt := v.ChainInfo().BlockTime
		if bt.Source != tc.source || bt.InUse != tc.inUse || bt.LotteryStep != tc.step || bt.Explicit != tc.explicit || bt.Configured != 5*time.Second {
			t.Errorf("%s: %+v; want source %s, in use %s, lottery step %s", tc.name, bt, tc.source, tc.inUse, tc.step)
		}
		if durOf(bt.Span) != tc.span || durOf(bt.Window) != tc.windowReport {
			t.Errorf("%s: span %s window %s, want %s %s", tc.name, durOf(bt.Span), durOf(bt.Window), tc.span, tc.windowReport)
		}
	}

	// a header read between two AverageBlockTime calls must not make the
	// source and the value disagree: one read gives both
	b := &blockTimes{spans: []time.Duration{0, 2 * time.Second}}
	bt := newTestView(b).ChainInfo().BlockTime
	switch bt.Source {
	case "fallback":
		if bt.InUse != 5*time.Second || bt.Span != nil {
			t.Fatalf("fallback with in use %s, span %s", bt.InUse, durOf(bt.Span))
		}
	case "measured":
		if bt.Span == nil || bt.InUse != *bt.Span {
			t.Fatalf("measured with in use %s, span %s", bt.InUse, durOf(bt.Span))
		}
	default:
		t.Fatalf("source %s", bt.Source)
	}
	if b.reads != 1 {
		t.Fatalf("%d AverageBlockTime reads, want 1", b.reads)
	}

	// a backend that measures nothing at all
	bt = newTestView(backendmock.New()).ChainInfo().BlockTime
	if bt.Source != "fallback" || bt.Span != nil || bt.Window != nil {
		t.Fatalf("a backend without block timers: %+v", bt)
	}
}

func TestChainViewActiveVersion(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		versions []config.ContractVersion
		round    uint64
		active   int
		next     uint64 // 0: null
	}{
		{config.Mainnet.RedistributionVersions, 329982, 0, 329983},
		{config.Mainnet.RedistributionVersions, 329983, 1, 0},
		{config.Mainnet.RedistributionVersions[:1], 400000, 0, 0},
	} {
		v := newTestView(&blockTimes{})
		v.chainCfg.RedistributionVersions = tc.versions
		v.rounds = storageincentives.StatedRoundTracker(152, func() time.Duration { return 5 * time.Second })
		v.setLotteryStatus(fakeLottery{round: tc.round})
		l := v.ChainInfo().Lottery
		if l == nil || l.Round == nil || *l.Round != tc.round {
			t.Fatalf("round %d: lottery %+v", tc.round, l)
		}
		if l.ActiveRedistributionVersion == nil || *l.ActiveRedistributionVersion != tc.active {
			t.Errorf("round %d: active version %v, want %d", tc.round, l.ActiveRedistributionVersion, tc.active)
		}
		switch {
		case tc.next == 0 && l.NextSwitchRound != nil:
			t.Errorf("round %d: next switch %d, want null", tc.round, *l.NextSwitchRound)
		case tc.next != 0 && (l.NextSwitchRound == nil || *l.NextSwitchRound != tc.next):
			t.Errorf("round %d: next switch %v, want %d", tc.round, l.NextSwitchRound, tc.next)
		}
	}

	// a version that starts a new round length (#1026): before its block
	// the next switch is a block, not a round; after it the version is
	// chosen by the round's epoch, though the round number fell, and the
	// round length reported is the new one
	versions := []config.ContractVersion{
		config.Mainnet.RedistributionVersions[0],
		{Address: common.HexToAddress("0x7000000000000000000000000000000000000007"), ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: 50_157_720, RoundLength: 380},
	}
	for _, tc := range []struct {
		block, round uint64
		active       int
		nextBlock    uint64
		length       uint64
	}{
		{50_157_719, 329984, 0, 50_157_720, 152},
		{50_157_720, 131994, 1, 0, 380},
	} {
		v := newTestView(&blockTimes{})
		v.chainCfg.RedistributionVersions = versions
		v.rounds = storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{Length: 152, Later: config.LaterEpochs(versions)})
		v.setLotteryStatus(fakeLottery{round: tc.round, block: tc.block})
		info := v.ChainInfo()
		l := info.Lottery
		if l.ActiveRedistributionVersion == nil || *l.ActiveRedistributionVersion != tc.active {
			t.Errorf("block %d: active version %v, want %d", tc.block, l.ActiveRedistributionVersion, tc.active)
		}
		if l.NextSwitchRound != nil {
			t.Errorf("block %d: next switch round %d, want null", tc.block, *l.NextSwitchRound)
		}
		if (tc.nextBlock == 0) != (l.NextSwitchBlock == nil) || (l.NextSwitchBlock != nil && *l.NextSwitchBlock != tc.nextBlock) {
			t.Errorf("block %d: next switch block %v, want %d", tc.block, l.NextSwitchBlock, tc.nextBlock)
		}
		if info.Round.Length == nil || *info.Round.Length != tc.length {
			t.Errorf("block %d: round length %v, want %d", tc.block, info.Round.Length, tc.length)
		}
		c := info.Contracts.Redistribution
		if c[0].FromBlock != nil || c[1].FromBlock == nil || *c[1].FromBlock != 50_157_720 || c[1].RoundLength == nil || *c[1].RoundLength != 380 {
			t.Errorf("contract versions %+v", c)
		}
	}

	// before the agent is built, and when its state cannot be read
	v := newTestView(&blockTimes{})
	v.rounds = storageincentives.StatedRoundTracker(152, nil)
	if l := v.ChainInfo().Lottery; l == nil || l.Round != nil || l.ActiveRedistributionVersion != nil || l.NextSwitchRound != nil {
		t.Fatalf("before the agent: %+v", l)
	}
	v.setLotteryStatus(fakeLottery{err: errors.New("not found")})
	if l := v.ChainInfo().Lottery; l.Round != nil {
		t.Fatalf("a failed state read gives round %d", *l.Round)
	}
	// a node without the storage incentives has no lottery and no round
	info := newTestView(&blockTimes{}).ChainInfo()
	if info.Lottery != nil || info.Round != nil || info.BlockOrder != nil {
		t.Fatalf("no storage incentives: %+v %+v %+v", info.Lottery, info.Round, info.BlockOrder)
	}
}

func TestChainViewRound(t *testing.T) {
	t.Parallel()

	const b = 50_143_280
	head := uint64(b)
	tr := storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{
		Length:    152,
		Reader:    contractsOfLength(152),
		Head:      func(context.Context) (uint64, error) { return head, nil },
		BlockTime: func() time.Duration { return 5 * time.Second },
	})
	// in use 2 s (measured), configured 5 s, window 3 s: three different
	// values, so the budget shows which one it is multiplied by
	v := newTestView(&blockTimes{spans: []time.Duration{2 * time.Second}, window: 3 * time.Second})
	v.rounds = tr
	v.profile.StorageIncentives.SampleBudgetWarning = 0.8
	r := v.ChainInfo().Round
	if r == nil || r.Source != "unconfirmed" || r.ConfirmedAtBlock != nil {
		t.Fatalf("unconfirmed: %+v", r)
	}
	if err := tr.CheckAtStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	r = v.ChainInfo().Round
	if r.Source != "stated" || r.ConfirmedAtBlock == nil || *r.ConfirmedAtBlock != b {
		t.Fatalf("after an agreeing check: %+v", r)
	}
	if r.Length == nil || *r.Length != 152 || r.Auto || r.ConfiguredLength == nil || *r.ConfiguredLength != 152 || r.Stopped || r.LastMismatchRound != nil {
		t.Fatalf("stated 152: %+v", r)
	}
	if *r.RevealStartOffset != 38 || *r.ClaimStartOffset != 76 || *r.SamplingBudgetBlocks != 112 {
		t.Fatalf("offsets %d %d budget %d", *r.RevealStartOffset, *r.ClaimStartOffset, *r.SamplingBudgetBlocks)
	}
	// 112 blocks at the block time in use, 2 s, not the 3 s window value
	// nor the 5 s configured one
	if r.SamplingBudget == nil || *r.SamplingBudget != 224*time.Second {
		t.Fatalf("sampling budget %s, want 224s", durOf(r.SamplingBudget))
	}
	if r.PhaseCheckBlocks != storageincentives.DefaultPhaseCheckBlocks || r.SampleBudgetWarningShare != 0.8 {
		t.Fatalf("phase check blocks %d, share %v", r.PhaseCheckBlocks, r.SampleBudgetWarningShare)
	}

	// auto before learning: no length, so no offsets and no budget
	a := newTestView(&blockTimes{})
	a.profile.StorageIncentives = chainprofile.StorageIncentives{Auto: true}
	a.rounds = storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{Auto: true})
	r = a.ChainInfo().Round
	if r == nil || !r.Auto || r.Length != nil || r.ConfiguredLength != nil || r.RevealStartOffset != nil || r.ClaimStartOffset != nil || r.SamplingBudgetBlocks != nil || r.SamplingBudget != nil {
		t.Fatalf("auto before learning: %+v", r)
	}
}

func TestChainViewChecks(t *testing.T) {
	t.Parallel()

	v := newTestView(&blockTimes{})
	v.report.add(chaincheck.Result{Passed: []string{chaincheck.Contracts, chaincheck.FeeModel}, NotRead: []string{chaincheck.ContractLinks}})
	v.report.pass(chaincheck.ChainID)
	v.failures.Fail(chaincheck.BlockContinuity)
	c := v.ChainInfo().Checks
	want := map[string]string{chaincheck.ChainID: "passed", chaincheck.Contracts: "passed", chaincheck.FeeModel: "passed", chaincheck.ContractLinks: "not-read"}
	if len(c.AtStart) != len(chaincheck.Names()) || len(c.Failures) != len(chaincheck.Names()) {
		t.Fatalf("%d outcomes, %d counts, want %d each", len(c.AtStart), len(c.Failures), len(chaincheck.Names()))
	}
	for _, n := range chaincheck.Names() {
		w, ok := want[n]
		if !ok {
			w = "not-run"
		}
		if c.AtStart[n] != w {
			t.Errorf("%s: %q, want %q", n, c.AtStart[n], w)
		}
		wc := uint64(0)
		if n == chaincheck.BlockContinuity {
			wc = 1
		}
		if c.Failures[n] != wc {
			t.Errorf("failures %s: %d, want %d", n, c.Failures[n], wc)
		}
	}
	if c.StartComplete {
		t.Error("start complete before the report was logged")
	}
}

func TestChainViewChecksFillAsTheyRun(t *testing.T) {
	t.Parallel()

	v := newTestView(&blockTimes{})
	outcomes := func() map[string]string { return v.ChainInfo().Checks.AtStart }
	for n, o := range outcomes() {
		if o != "not-run" {
			t.Fatalf("before any check: %s %s", n, o)
		}
	}
	if v.ChainInfo().Checks.StartComplete {
		t.Fatal("start complete before any check")
	}
	v.report.record(chaincheck.ChainID, chaincheck.OutcomePassed)
	for n, o := range outcomes() {
		if (n == chaincheck.ChainID) != (o == "passed") || (n != chaincheck.ChainID && o != "not-run") {
			t.Fatalf("after chain-id passed: %s %s", n, o)
		}
	}
	v.report.record(chaincheck.Contracts, chaincheck.OutcomeRefused)
	if o := outcomes()[chaincheck.Contracts]; o != "refused" {
		t.Fatalf("contracts %s after a refusal", o)
	}
	// an outcome never moves down
	v.report.record(chaincheck.Contracts, chaincheck.OutcomePassed)
	v.report.pass(chaincheck.Contracts)
	if o := outcomes()[chaincheck.Contracts]; o != "refused" {
		t.Fatalf("contracts %s after passed following refused", o)
	}
	v.report.overlay(chaincheck.OverlayDisagrees)
	if o := outcomes()[chaincheck.Overlay]; o != "disagreed" {
		t.Fatalf("overlay %s after OverlayDisagrees", o)
	}
	v.report.log(log.Noop)
	if !v.ChainInfo().Checks.StartComplete {
		t.Fatal("start not complete after the report was logged")
	}
}

// A refusal of the start checks is in the report when runStartChecks
// returns its error, so GET /chain shows it before the node shuts down.
func TestStartChecksRecordRefusal(t *testing.T) {
	t.Parallel()

	var report startCheckReport
	_, err := runStartChecks(t.Context(), log.Noop, &codeRecorder{}, config.Mainnet, chainprofile.Gnosis(), 0, false, false, 152, chaincheck.NewFailures(), &report)
	if err == nil {
		t.Fatal("no code anywhere did not refuse the start")
	}
	if o := report.outcomes()[chaincheck.Contracts]; o != chaincheck.OutcomeRefused {
		t.Fatalf("contracts %q, want refused", o)
	}
	if o := report.outcomes()[chaincheck.FeeModel]; o != chaincheck.OutcomePassed {
		t.Fatalf("fee-model %q, want passed", o)
	}
}

func TestChainViewStoragePriceOracle(t *testing.T) {
	t.Parallel()

	configured := common.HexToAddress("0xc1")
	read := common.HexToAddress("0xc2")

	v := newTestView(&blockTimes{})
	v.profile.Contracts.StoragePriceOracle = &configured
	v.report.add(chaincheck.Result{StoragePriceOracle: &read})
	c := v.ChainInfo().Contracts
	if c.StoragePriceOracle == nil || *c.StoragePriceOracle != configured || c.StoragePriceOracleSource != "configured" {
		t.Fatalf("configured: %v %q", c.StoragePriceOracle, c.StoragePriceOracleSource)
	}

	v = newTestView(&blockTimes{})
	v.report.add(chaincheck.Result{StoragePriceOracle: &read})
	c = v.ChainInfo().Contracts
	if c.StoragePriceOracle == nil || *c.StoragePriceOracle != read || c.StoragePriceOracleSource != "read-at-start" {
		t.Fatalf("read at start: %v %q", c.StoragePriceOracle, c.StoragePriceOracleSource)
	}

	v = newTestView(&blockTimes{})
	c = v.ChainInfo().Contracts
	if c.StoragePriceOracle != nil || c.StoragePriceOracleSource != "" {
		t.Fatalf("neither: %v %q", c.StoragePriceOracle, c.StoragePriceOracleSource)
	}

	// the other contract fields come from the chain configuration
	if len(c.Redistribution) != 2 || c.Redistribution[1].FromRound != 329983 || c.Redistribution[1].ABI != chainprofile.ABIV095 || c.Redistribution[0].ABI != chainprofile.ABIV094 || c.Redistribution[1].Version != 1 {
		t.Fatalf("redistribution versions %+v", c.Redistribution)
	}
	if len(c.Staking) != 1 || c.PostageStamp != config.Mainnet.PostageStampAddress || c.Token != config.Mainnet.TokenContractAddress || c.PostageStampStartBlock != config.Mainnet.PostageStampStartBlock {
		t.Fatalf("contracts %+v", c)
	}
}

// TestChainViewIdentity: the chain and network ID, the profile as it
// was resolved, the staking ABI's name, and what the revealer commits with.
func TestChainViewIdentity(t *testing.T) {
	t.Parallel()

	v := newTestView(&blockTimes{})
	v.profile.Name, v.profile.Source, v.profile.Status = "localchain", chainprofile.SourceFile, chainprofile.StatusProposed
	info := v.ChainInfo()
	if info.ChainID != 12345 || info.NetworkID != 4242 {
		t.Fatalf("chain ID %d, network ID %d; want 12345 and 4242", info.ChainID, info.NetworkID)
	}
	if info.Profile != (api.ChainProfile{Name: "localchain", Source: "file", Status: "proposed"}) {
		t.Fatalf("profile %+v", info.Profile)
	}
	if len(info.Contracts.Staking) != 1 || info.Contracts.Staking[0].ABI != chainprofile.ABIV094 {
		t.Fatalf("staking versions %+v, want the v0.9.4 staking ABI named", info.Contracts.Staking)
	}

	store := mock.NewStateStore()
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, store, nil, transactionmock.New())
	if err != nil {
		t.Fatal(err)
	}
	rv := storageincentives.NewRevealer(state, nil, transactionmock.New(), backendmock.New(), func() time.Duration { return time.Second }, 152, log.Noop)
	redist := common.HexToAddress("0xd1")
	rv.SetChain(storageincentives.ChainState{RoundLength: 152, ChainID: 12345, RedistributionAddress: redist})
	v.rounds = storageincentives.StatedRoundTracker(152, nil)
	v.revealer = rv
	cw := v.ChainInfo().Lottery.CommittingWith
	if cw == nil || cw.RoundLength != 152 || cw.ChainID != 12345 || cw.Redistribution != redist || cw.ConfirmedAtBlock != nil {
		t.Fatalf("committing with %+v, want 152, 12345, %s and no confirmation block", cw, redist)
	}
	rv.SetChain(storageincentives.ChainState{RoundLength: 152, ChainID: 12345, RedistributionAddress: redist, ConfirmedAtBlock: 777})
	if cw = v.ChainInfo().Lottery.CommittingWith; cw.ConfirmedAtBlock == nil || *cw.ConfirmedAtBlock != 777 {
		t.Fatalf("committing with confirmed at %v, want 777", cw.ConfirmedAtBlock)
	}
}

// TestChainViewNoRPC: the view makes no chain call.
func TestChainViewNoRPC(t *testing.T) {
	t.Parallel()

	b := &noChainCalls{t: t, blockTimes: blockTimes{spans: []time.Duration{2 * time.Second}, window: 2 * time.Second}}
	v := newTestView(b)
	v.rounds = storageincentives.StatedRoundTracker(152, nil)
	v.blockOrder = storageincentives.NewBlockOrder(storageincentives.BlockOrderOptions{Store: mock.NewStateStore()})
	v.setLotteryStatus(fakeLottery{round: 10})
	info := v.ChainInfo()
	if info.RPC.Endpoints != 2 || info.RPC.Active != 2 {
		t.Fatalf("rpc %+v, want 2 endpoints, the second active", info.RPC)
	}
	if info.BlockOrder == nil || info.BlockOrder.StepBack != "none" || info.BlockOrder.HighestHead != nil {
		t.Fatalf("block order %+v", info.BlockOrder)
	}
}

// noChainCalls fails the test on every chain call; it reports block
// times and a failover position.
type noChainCalls struct {
	blockTimes
	t *testing.T
}

func (b *noChainCalls) ActiveIndex() int { return 1 }
func (b *noChainCalls) Len() int         { return 2 }

func (b *noChainCalls) called(name string) error {
	b.t.Errorf("the chain view called %s", name)
	return errors.New("no chain call expected")
}

func (b *noChainCalls) BalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	return nil, b.called("BalanceAt")
}

func (b *noChainCalls) BlockNumber(context.Context) (uint64, error) {
	return 0, b.called("BlockNumber")
}

func (b *noChainCalls) CallContract(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
	return nil, b.called("CallContract")
}

func (b *noChainCalls) ChainID(context.Context) (*big.Int, error) {
	return nil, b.called("ChainID")
}
func (b *noChainCalls) Close() {}
func (b *noChainCalls) CodeAt(context.Context, common.Address, *big.Int) ([]byte, error) {
	return nil, b.called("CodeAt")
}

func (b *noChainCalls) EstimateGas(context.Context, ethereum.CallMsg) (uint64, error) {
	return 0, b.called("EstimateGas")
}

func (b *noChainCalls) FeeHistory(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
	return nil, b.called("FeeHistory")
}

func (b *noChainCalls) FilterLogs(context.Context, ethereum.FilterQuery) ([]types.Log, error) {
	return nil, b.called("FilterLogs")
}

func (b *noChainCalls) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return nil, b.called("HeaderByNumber")
}

func (b *noChainCalls) NonceAt(context.Context, common.Address, *big.Int) (uint64, error) {
	return 0, b.called("NonceAt")
}

func (b *noChainCalls) PendingNonceAt(context.Context, common.Address) (uint64, error) {
	return 0, b.called("PendingNonceAt")
}

func (b *noChainCalls) SendTransaction(context.Context, *types.Transaction) error {
	return b.called("SendTransaction")
}

func (b *noChainCalls) SuggestGasTipCap(context.Context) (*big.Int, error) {
	return nil, b.called("SuggestGasTipCap")
}

func (b *noChainCalls) TransactionByHash(context.Context, common.Hash) (*types.Transaction, bool, error) {
	return nil, false, b.called("TransactionByHash")
}

func (b *noChainCalls) TransactionReceipt(context.Context, common.Hash) (*types.Receipt, error) {
	return nil, b.called("TransactionReceipt")
}

func (b *noChainCalls) SuggestedFeeAndTip(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
	return nil, nil, b.called("SuggestedFeeAndTip")
}

// TestChainViewNoSecrets: RPC endpoint URLs carry users, passwords, hosts,
// paths and queries; the view reports a count and a position only.
func TestChainViewNoSecrets(t *testing.T) {
	t.Parallel()

	fb, err := failover.New(log.Noop, failover.DefaultMaxBlockLag,
		failover.Endpoint{Name: "https://alice:s3cret@rpc-one.example.org/v3/pathkey?apikey=querykey", Backend: backendmock.New()},
		failover.Endpoint{Name: "wss://rpc-two.example.net/ws/otherkey", Backend: backendmock.New()},
	)
	if err != nil {
		t.Fatal(err)
	}
	v := newTestView(fb)
	info := v.ChainInfo()
	if info.RPC.Endpoints != 2 || info.RPC.Active != 1 {
		t.Fatalf("rpc %+v", info.RPC)
	}
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	// and the response GET /chain sends
	s := api.New(ecdsa.PublicKey{}, ecdsa.PublicKey{}, common.Address{}, nil, log.Noop, transactionmock.New(), nil, api.FullMode, false, false, fb, nil, nil)
	s.Mount()
	s.SetChainInfo(v)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/chain", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rpc":{"endpoints":2,"active":1}`) {
		t.Fatalf("GET /chain: %d %s", rec.Code, rec.Body.String())
	}
	raw = append(raw, rec.Body.Bytes()...)
	for _, secret := range []string{"alice", "s3cret", "rpc-one", "example.org", "pathkey", "querykey", "rpc-two", "example.net", "otherkey", "https", "wss"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the chain information shows %q: %s", secret, raw)
		}
	}
	// a single endpoint is position 1 of 1
	if r := newTestView(&blockTimes{}).ChainInfo().RPC; r.Endpoints != 1 || r.Active != 1 {
		t.Fatalf("plain backend: %+v", r)
	}
}

// TestStartCheckReportConcurrent: the view is read while the report gets
// outcomes and the node stores the agent and the snapshot flag; run with
// -race.
func TestStartCheckReportConcurrent(t *testing.T) {
	t.Parallel()

	v := newTestView(&blockTimes{spans: []time.Duration{2 * time.Second}})
	v.rounds = storageincentives.StatedRoundTracker(152, nil)
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Go(func() {
		for !stop.Load() {
			_ = v.ChainInfo()
		}
	})
	addr := common.HexToAddress("0xc2")
	for i := range 200 {
		n := chaincheck.Names()[i%len(chaincheck.Names())]
		v.report.record(n, chaincheck.OutcomePassed)
		v.report.add(chaincheck.Result{NotRead: []string{n}, MeasuredBlockTime: time.Second, StoragePriceOracle: &addr, Warnings: []string{"w"}})
		v.report.overlay(chaincheck.OverlayAgrees)
		v.setLotteryStatus(fakeLottery{round: uint64(i)})
		v.setSnapshotUsed(i%2 == 0)
	}
	v.report.log(log.Noop)
	stop.Store(true)
	wg.Wait()
}

func TestChainViewSnapshot(t *testing.T) {
	t.Parallel()

	v := newTestView(&blockTimes{})
	if v.ChainInfo().Postage.SnapshotUsedAtStart {
		t.Fatal("snapshot used before the batch service was built")
	}
	v.setSnapshotUsed(true)
	if !v.ChainInfo().Postage.SnapshotUsedAtStart {
		t.Fatal("snapshot not reported after it loaded")
	}
	v = newTestView(&blockTimes{})
	v.setSnapshotUsed(false)
	if p := v.ChainInfo().Postage; p.SnapshotUsedAtStart || p.ConfirmationDepth != 4 {
		t.Fatalf("postage %+v", p)
	}

	// NewBee stores what batchservice.New reports, not the decision to try
	// the embedded snapshot, which is true also when snapshot.New fails
	// and the store is rebuilt from the chain
	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	s := strings.Join(strings.Fields(src.String()), " ")
	order := []string{
		"batchSvc, snapshotLoaded, err = batchservice.New(",
		"chainInfo.setSnapshotUsed(snapshotLoaded)",
		"if snapshotLoaded {",
	}
	last := -1
	for _, want := range order {
		i := strings.Index(s, want)
		if i < 0 || i < last {
			t.Fatalf("NewBee: %q missing or out of order", want)
		}
		last = i
	}
	if strings.Count(s, "chainInfo.setSnapshotUsed(") != 1 {
		t.Fatal("NewBee stores the snapshot flag more than once")
	}
}

// TestSetChainInfoBeforeStartChecks: NewBee hands the view to the API
// after the API server starts and before the chain sync wait and the
// start checks, and gives it the agent when the API gets it.
func TestSetChainInfoBeforeStartChecks(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	s := strings.Join(strings.Fields(src.String()), " ")
	for _, order := range [][]string{
		{"b.apiServer = apiServer", "apiService.SetChainInfo(chainInfo)", "transaction.IsSynced(ctx, chainBackend, maxDelay)", "runStartChecks("},
		{"apiService.SetRedistributionAgent(agent)", "chainInfo.setAgent(agent)"},
		{"startChecks.overlay(overlayChecks[current.Index].Check(ctx))", "startChecks.log(logger)"},
	} {
		last := -1
		for _, want := range order {
			i := strings.Index(s, want)
			if i < 0 {
				t.Fatalf("NewBee does not contain %q", want)
			}
			if i < last {
				t.Fatalf("%q comes too early in NewBee", want)
			}
			last = i
		}
	}
	if n := strings.Count(s, "SetChainInfo("); n != 1 {
		t.Fatalf("SetChainInfo called %d times in NewBee, want 1", n)
	}
	// the refusals NewBee raises itself are recorded too
	for _, want := range []string{
		"startChecks.refuse(chaincheck.ChainID)",
		"startChecks.refuse(chaincheck.RoundLength)",
		"startChecks.refuse(chaincheck.BlockContinuity)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("NewBee does not contain %q", want)
		}
	}
}

var _ api.ChainInfoSource = (*chainView)(nil)
