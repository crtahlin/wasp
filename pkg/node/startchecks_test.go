// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"errors"
	"go/ast"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	stakingmock "github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/prometheus/client_golang/prometheus"
)

// codeRecorder answers headers with a base fee, no code anywhere, and
// records the addresses whose code is asked for.
type codeRecorder struct {
	mu    sync.Mutex
	asked []common.Address
	// headAge is how old the latest header is
	headAge time.Duration
}

func (c *codeRecorder) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return &types.Header{Number: big.NewInt(1000), Time: uint64(time.Now().Add(-c.headAge).Unix()), BaseFee: big.NewInt(1)}, nil
}

func (c *codeRecorder) CodeAt(_ context.Context, a common.Address, _ *big.Int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, a)
	return nil, nil
}

func (c *codeRecorder) CallContract(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
	return nil, errors.New("not called")
}

// runStartChecks checks the addresses the node uses, from its chain
// configuration: PostageStamp and Staking on a node without storage
// incentives, Redistribution as well on one with them. Each address
// without code refuses the start and names its setting.
func TestRunStartChecksAddresses(t *testing.T) {
	t.Parallel()

	cfg := config.Mainnet
	cfg.PostageStampAddress = common.HexToAddress("0xa1")
	redistAddr, stakingAddr := common.HexToAddress("0xa2"), common.HexToAddress("0xa3")
	cfg.RedistributionVersions = []config.ContractVersion{{Address: redistAddr, ABI: config.Mainnet.RedistributionVersions[0].ABI}}
	cfg.StakingVersions = []config.ContractVersion{{Address: stakingAddr, ABI: config.Mainnet.StakingVersions[0].ABI}}
	for _, tc := range []struct {
		lottery bool
		want    []common.Address
		names   []string
	}{
		{false, []common.Address{cfg.PostageStampAddress, stakingAddr}, []string{"postage-stamp-address", "staking-address"}},
		{true, []common.Address{cfg.PostageStampAddress, redistAddr, stakingAddr}, []string{"postage-stamp-address", "redistribution-address", "staking-address"}},
	} {
		b := &codeRecorder{}
		fails := chaincheck.NewFailures()
		_, err := runStartChecks(t.Context(), log.Noop, b, cfg, chainprofile.Gnosis(), 0, false, tc.lottery, 152, fails, nil)
		if len(b.asked) != len(tc.want) {
			t.Fatalf("lottery %v: code asked at %v, want %v", tc.lottery, b.asked, tc.want)
		}
		for i := range tc.want {
			if b.asked[i] != tc.want[i] {
				t.Fatalf("lottery %v: code asked at %v, want %v", tc.lottery, b.asked, tc.want)
			}
		}
		for _, n := range tc.names {
			if err == nil || !strings.Contains(err.Error(), n) {
				t.Fatalf("lottery %v: refusal %v does not name %s", tc.lottery, err, n)
			}
		}
		if got := fails.Count(chaincheck.Contracts); got != float64(len(tc.want)) {
			t.Fatalf("lottery %v: failures{check=contracts} = %v", tc.lottery, got)
		}
	}
}

// TestStartChecksOtherVersionWarnsOnly: with two Redistribution versions,
// the version of the head's round is checked as before and refuses; the
// other is checked too, but only warns, and a pinned
// contracts.bytecode-hashes.redistribution applies to version 0 only
// (#947, the #945 spec, section 7). Mutations caught: checking only
// version 0; refusing on the other version; applying the pin to the
// active version.
func TestStartChecksOtherVersionWarnsOnly(t *testing.T) {
	t.Parallel()
	oldAddr, newAddr := common.HexToAddress("0xb1"), common.HexToAddress("0xb2")
	cfg := config.Mainnet
	ver := config.Mainnet.RedistributionVersions
	// the head is block 1000; with 1-block rounds its round is 1000
	for _, tc := range []struct {
		name        string
		from        uint64
		active      common.Address
		other       common.Address
		otherWarned bool
	}{
		{"head in version 1's rounds", 500, newAddr, oldAddr, true},
		{"head in version 0's rounds", 5000, oldAddr, newAddr, true},
	} {
		cfg.RedistributionVersions = []config.ContractVersion{{Address: oldAddr, ABI: ver[0].ABI}, {Address: newAddr, ABI: ver[1].ABI, FromRound: tc.from}}
		b := &codeRecorder{}
		res, err := runStartChecks(t.Context(), log.Noop, b, cfg, chainprofile.Gnosis(), 0, false, true, 1, chaincheck.NewFailures(), nil)
		if err == nil || !strings.Contains(err.Error(), tc.active.Hex()) {
			t.Fatalf("%s: refusal %v does not name the active version %s", tc.name, err, tc.active)
		}
		if strings.Contains(err.Error(), tc.other.Hex()) {
			t.Fatalf("%s: the other version %s refused the start: %v", tc.name, tc.other, err)
		}
		warned := false
		for _, w := range res.Warnings {
			if strings.Contains(w, tc.other.Hex()) {
				warned = true
			}
		}
		if warned != tc.otherWarned {
			t.Fatalf("%s: warnings %v, want one naming %s", tc.name, res.Warnings, tc.other)
		}
	}
}

// TestPinnedHashAppliesToVersionZero: a pin of the old contract's code
// hash keeps refusing nothing new after the switch: with the head in
// version 1's rounds, version 1 is checked without the pin (#947, R13).
// Mutation caught: applying the pinned hash to the active version.
func TestPinnedHashAppliesToVersionZero(t *testing.T) {
	t.Parallel()
	oldAddr, newAddr := common.HexToAddress("0xb1"), common.HexToAddress("0xb2")
	ver := config.Mainnet.RedistributionVersions
	cfg := config.Mainnet
	cfg.RedistributionVersions = []config.ContractVersion{{Address: oldAddr, ABI: ver[0].ABI}, {Address: newAddr, ABI: ver[1].ABI, FromRound: 500}}
	profile := chainprofile.Gnosis()
	profile.Contracts.BytecodeHashes = map[string][32]byte{chaincheck.ContractRedistribution: {1}}
	b := &codedRecorder{code: map[common.Address][]byte{newAddr: {0x60, 0x80}, oldAddr: {0x60, 0x81}}}
	res, err := runStartChecks(t.Context(), log.Noop, b, cfg, profile, 0, false, true, 1, chaincheck.NewFailures(), nil)
	if err != nil && strings.Contains(err.Error(), "bytecode-hashes.redistribution") {
		t.Fatalf("the pin refused the active version 1: %v", err)
	}
	pinWarned := false
	for _, w := range res.Warnings {
		if strings.Contains(w, oldAddr.Hex()) && strings.Contains(w, "bytecode-hashes.redistribution") {
			pinWarned = true
		}
	}
	if !pinWarned {
		t.Fatalf("version 0 was not checked against the pin: %v", res.Warnings)
	}
}

// codedRecorder answers code per address, and no call.
type codedRecorder struct {
	codeRecorder
	code map[common.Address][]byte
}

func (c *codedRecorder) CodeAt(_ context.Context, a common.Address, _ *big.Int) ([]byte, error) {
	return c.code[a], nil
}

// The reveal wait of a refused start uses the largest of the configured
// block time, the one check 12 measured and the network's default.
func TestRefusalWaitBlockTime(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ configured, network, measured, want time.Duration }{
		{100 * time.Millisecond, 5 * time.Second, 0, 5 * time.Second},
		{5 * time.Second, 5 * time.Second, 12 * time.Second, 12 * time.Second},
		{20 * time.Second, 5 * time.Second, 2 * time.Second, 20 * time.Second},
	} {
		if got := refusalWaitBlockTime(tc.configured, tc.network, tc.measured); got != tc.want {
			t.Errorf("refusalWaitBlockTime(%s, %s, %s) = %s, want %s", tc.configured, tc.network, tc.measured, got, tc.want)
		}
	}
}

// overlayReads counts Staking.overlayOfAddress() reads and answers the
// node's own overlay.
type overlayReads struct {
	mu    sync.Mutex
	n     int
	value [32]byte
}

func (o *overlayReads) CallContract(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.n++
	return abiutil.MustParseABI(config.Mainnet.StakingVersions[0].ABI).Methods["overlayOfAddress"].Outputs.Pack(o.value)
}

func (o *overlayReads) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n
}

// A stake change the node sends makes the overlay check read the staked
// overlay again at its next question; a stake change that failed does
// not.
func TestOverlayCheckedStaking(t *testing.T) {
	t.Parallel()

	overlay := common.HexToHash("0xabc")
	failDeposit := false
	var (
		heightUpdated bool
		heightErr     error
	)
	inner := stakingmock.New(
		stakingmock.WithDepositStake(func(context.Context, *big.Int) (common.Hash, error) {
			if failDeposit {
				return common.Hash{}, errors.New("reverted")
			}
			return common.Hash{1}, nil
		}),
		stakingmock.WithWithdrawStake(func(context.Context) (common.Hash, error) { return common.Hash{2}, nil }),
		stakingmock.WithMigrateStake(func(context.Context) (common.Hash, error) { return common.Hash{3}, nil }),
		stakingmock.WithUpdateHeight(func(context.Context) (common.Hash, bool, error) {
			return common.Hash{4}, heightUpdated, heightErr
		}),
	)
	reads := &overlayReads{value: overlay}
	check := chaincheck.NewOverlayCheck(reads, common.HexToAddress("0x5"), abiutil.MustParseABI(config.Mainnet.StakingVersions[0].ABI), common.HexToAddress("0x6"), overlay.Bytes(), log.Noop, nil)
	s := &overlayCheckedStaking{Contract: inner, check: check}
	ctx := t.Context()

	steps := []struct {
		name string
		do   func() error
		read bool
	}{
		{"deposit", func() error { _, err := s.DepositStake(ctx, big.NewInt(1)); return err }, true},
		{"failed deposit", func() error {
			failDeposit = true
			_, err := s.DepositStake(ctx, big.NewInt(1))
			failDeposit = false
			if err == nil {
				return errors.New("the deposit did not fail")
			}
			return nil
		}, false},
		{"overlay change", func() error { _, err := s.ChangeStakeOverlay(ctx, common.Hash{9}); return err }, true},
		{"withdraw", func() error { _, err := s.WithdrawStake(ctx); return err }, true},
		{"migrate", func() error { _, err := s.MigrateStake(ctx); return err }, true},
		{"height unchanged", func() error {
			heightUpdated, heightErr = false, nil
			_, _, err := s.UpdateHeight(ctx)
			return err
		}, false},
		{"height update failed", func() error {
			heightUpdated, heightErr = true, errors.New("reverted")
			if _, _, err := s.UpdateHeight(ctx); err == nil {
				return errors.New("the height update did not fail")
			}
			return nil
		}, false},
		{"height updated", func() error {
			heightUpdated, heightErr = true, nil
			_, _, err := s.UpdateHeight(ctx)
			return err
		}, true},
	}
	for _, st := range steps {
		before := reads.count()
		if err := st.do(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if !check.MayPlay(ctx) {
			t.Fatalf("%s: does not play on its own overlay", st.name)
		}
		if read := reads.count() > before; read != st.read {
			t.Fatalf("%s: overlay read again %v, want %v", st.name, read, st.read)
		}
	}
}

// The one info line at start lists the checks that passed in the spec's
// order, and those not read; nothing is logged when no check ran.
func TestStartCheckReportLine(t *testing.T) {
	t.Parallel()

	var buf strings.Builder
	logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityInfo)).Build()
	var r startCheckReport
	r.log(logger)
	if buf.Len() != 0 {
		t.Fatalf("a line with no check: %s", buf.String())
	}
	r.add(chaincheck.Result{Passed: []string{chaincheck.Contracts, chaincheck.FeeModel}, NotRead: []string{chaincheck.ContractLinks}})
	r.pass(chaincheck.ChainID)
	r.overlay(chaincheck.OverlayAgrees)
	r.overlay(chaincheck.OverlayNotStaked)
	r.log(logger)
	line := buf.String()
	if strings.Count(line, "chain checks passed") != 1 || !strings.Contains(line, `"checks"="chain-id, contracts, overlay, fee-model"`) || !strings.Contains(line, `"not_read"="contract-links"`) {
		t.Fatalf("line %s", line)
	}

	// a node without stake ran no overlay check
	buf.Reset()
	var unstaked startCheckReport
	unstaked.pass(chaincheck.ChainID)
	unstaked.overlay(chaincheck.OverlayNotStaked)
	unstaked.overlay(chaincheck.OverlayDisagrees)
	unstaked.log(logger)
	if strings.Contains(buf.String(), "overlay") {
		t.Fatalf("overlay listed without passing: %s", buf.String())
	}
}

// The chain checks' counter is built once in NewBee, registered once, and
// is not among the round tracker's or the block order check's own
// collectors, which reach the registry through the agent; registering all
// of them together does not collide.
func TestCheckFailuresRegisteredOnce(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	s := src.String()
	if n := strings.Count(s, "chaincheck.NewFailures()"); n != 1 {
		t.Fatalf("chaincheck.NewFailures() %d times in NewBee, want 1", n)
	}
	if n := strings.Count(s, "MustRegisterMetrics(checkFailures.Metrics()...)"); n != 1 {
		t.Fatalf("the chain checks' counter is registered %d times in NewBee, want 1", n)
	}

	fails := chaincheck.NewFailures()
	tr := storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{Length: 152, Failures: fails})
	bo := storageincentives.NewBlockOrder(storageincentives.BlockOrderOptions{Store: mock.NewStateStore(), Failures: fails})
	reg := prometheus.NewRegistry()
	for _, c := range append(append(fails.Metrics(), tr.Metrics()...), bo.Metrics()...) {
		if err := reg.Register(c); err != nil {
			t.Fatalf("register: %v", err)
		}
	}
	fails.Fail(chaincheck.RoundLength)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range families {
		if f.GetName() == "bee_chain_check_failures_total" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("bee_chain_check_failures_total gathered %d times, want 1", n)
	}
	// sanity: the registry refuses the same collector twice
	if err := reg.Register(fails.Metrics()[0]); err == nil {
		t.Fatal("registered the counter twice without an error")
	}
}

// NewBee wires the checks of #907: the shared counter to the round
// tracker, the block order check and the postage listener; the overlay
// check to the staking contract and the agent after the start-up overlay
// update; the sample budget share to the agent; one info line after the
// overlay check; and a refused chain ID counted.
func TestNewBeeWiresChainChecks(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	s := strings.Join(strings.Fields(src.String()), " ")
	for _, want := range []string{
		"roundReader, checkFailures, plan.versions)",
		"Failures: checkFailures,",
		"listener.WithCheckFailures(checkFailures)",
		"runStartChecks(cctx, logger, chainBackend, chainCfg, *profile, o.BlockTime, o.BlockTimeSet, runsLottery, startCheckRoundLength(roundTracker, persistedChain, havePersistedChain), checkFailures, &startChecks)",
		"if errors.Is(err, ErrWrongNetwork) || chainRefusal != nil { checkFailures.Fail(chaincheck.ChainID) startChecks.refuse(chaincheck.ChainID) }",
		"agent.SetSampleBudgetWarning(profile.StorageIncentives.SampleBudgetWarning)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("NewBee does not contain %q", want)
		}
	}
	order := []string{
		"startLinks = res",
		"contractSetLinks.seed(startLinks)",
		"stakingContracts, overlayChecks := stakingClients(",
		"current, staked, err := startupStakeUpdates(ctx, logger,",
		"startChecks.overlay(overlayChecks[current.Index].Check(ctx))",
		"startChecks.log(logger)",
		"agent.UseOverlayCheck(&contractSetGate{cfg: chainCfg, schedule: roundTracker.Schedule, links: contractSetLinks, overlays: overlayChecks})",
		"Staking: stakingContract, StakingVersions: stakingVersions,",
	}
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

	// the postage-store part of check 8 counts its refusal
	found := false
	for _, st := range body {
		ast.Inspect(st, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if ok && len(cc.List) == 1 && render(cc.List[0]) == "cs.Block > blockHeight" {
				found = strings.Contains(render(cc), "checkFailures.Fail(chaincheck.BlockContinuity)")
			}
			return true
		})
	}
	if !found {
		t.Error("the postage-store refusal is not counted as block-continuity")
	}
}

// The chain-ID refusal of InitChain is ErrWrongNetwork, with today's text.
func TestWrongNetworkError(t *testing.T) {
	t.Parallel()

	_, err := AcceptedChains{Profile: 100, NetworkPreset: 100}.classify(5)
	if !errors.Is(err, ErrWrongNetwork) || err.Error() != "connected to wrong network: expected chain id 100, got 5" {
		t.Fatalf("got %v", err)
	}
}

// The start checks run after the early reveal has started and after the
// wait for a syncing endpoint, so that a head below the EIP-1559 fork or
// the contracts' deployment is not refused as a wrong profile; a refusal
// is returned from their own block, with the reveal wait bounded by the
// measured block time too. A source-order check: a node build needs a
// chain endpoint and is not run in unit tests.
func TestStartChecksAfterSyncWait(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	index := func(pred func(ast.Stmt) bool) int {
		for i, st := range body {
			if pred(st) {
				return i
			}
		}
		return -1
	}
	reveal := index(func(st ast.Stmt) bool {
		ifs, ok := st.(*ast.IfStmt)
		return ok && render(ifs.Cond) == "runsLottery" && strings.Contains(render(ifs.Body), "b.startRevealer")
	})
	synced := index(func(st ast.Stmt) bool {
		return strings.Contains(render(st), "transaction.WaitSynced(")
	})
	checks := index(func(st ast.Stmt) bool {
		return strings.Contains(render(st), "runStartChecks(")
	})
	if reveal < 0 || synced < 0 || checks < 0 {
		t.Fatalf("statements not found: reveal %d, sync wait %d, start checks %d", reveal, synced, checks)
	}
	if reveal >= synced || synced >= checks {
		t.Fatalf("order: early reveal %d, sync wait %d, start checks %d; want the start checks after both", reveal, synced, checks)
	}
	b := strings.Join(strings.Fields(render(body[checks])), " ")
	for _, want := range []string{
		"setMinWaitBlockTime(revealer, joinEarlyDrain, refusalWaitBlockTime(o.BlockTime, chainprofile.NetworkBlockTime(networkID), res.MeasuredBlockTime))",
		"return nil, err",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("the start checks block does not contain %q:\n%s", want, render(body[checks]))
		}
	}
}

// An endpoint whose head is older than the sync bound (maxDelay) is still
// syncing: its head can be below the contracts' deployment, so the
// missing code there refuses nothing, and every check is not read.
func TestRunStartChecksOnSyncingEndpoint(t *testing.T) {
	t.Parallel()

	b := &codeRecorder{headAge: 2 * maxDelay}
	res, err := runStartChecks(t.Context(), log.Noop, b, config.Mainnet, chainprofile.Gnosis(), 0, false, true, 152, chaincheck.NewFailures(), nil)
	if err != nil {
		t.Fatalf("a syncing endpoint refused the start: %v", err)
	}
	if len(res.Passed) != 0 || strings.Join(res.NotRead, ",") != "contracts,contract-links,fee-model" {
		t.Fatalf("passed %v, not read %v", res.Passed, res.NotRead)
	}
	if len(b.asked) != 0 {
		t.Fatalf("code read at %v on a syncing endpoint", b.asked)
	}
}
