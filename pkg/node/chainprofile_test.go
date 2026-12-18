// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
)

// TestSwapAddressSetting checks the swap factory and price oracle setting
// the node derives from the flag and the chain profile: the flag as before
// profiles, the profile's address only where it differs from the chain's
// known one, and otherwise empty, so the set-up keeps its default and its
// log line.
func TestSwapAddressSetting(t *testing.T) {
	t.Parallel()

	factory := func(c config.ChainConfig) common.Address { return c.CurrentFactoryAddress }
	other := common.HexToAddress("0x5000000000000000000000000000000000000001")

	for _, tc := range []struct {
		name    string
		flag    string
		profile common.Address
		chainID int64
		want    string
	}{
		{"flag wins", "zz", other, 100, "zz"},
		{"known address on its chain", "", config.Mainnet.CurrentFactoryAddress, 100, ""},
		{"unset on an unknown chain", "", common.Address{}, 77777, ""},
		{"profile address on an unknown chain", "", other, 77777, other.Hex()},
		{"profile address on gnosis", "", other, 100, other.Hex()},
	} {
		if got := swapAddressSetting(tc.flag, tc.profile, tc.chainID, factory); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// newBeeBody returns NewBee's top-level statements and a printer for them.
func newBeeBody(t *testing.T) ([]ast.Stmt, func(ast.Node) string) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "node.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	render := func(n ast.Node) string {
		var b strings.Builder
		if err := printer.Fprint(&b, fset, n); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "NewBee" {
			return fn.Body.List, render
		}
	}
	t.Fatal("NewBee not found")
	return nil, nil
}

// TestChainRefusalsRaisedAfterEarlyReveal is a source-order check of
// spec section 12, "Where the start checks run": every refusal of the
// chain configuration is collected, none is returned before the early
// reveal starts, and the collected refusal is returned by the statement
// right after the block that starts the early reveal. A node build needs
// a chain endpoint and is not run in unit tests.
func TestChainRefusalsRaisedAfterEarlyReveal(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	revealerBlock := -1
	for i, st := range body {
		if ifs, ok := st.(*ast.IfStmt); ok && render(ifs.Cond) == "runsLottery" && strings.Contains(render(ifs.Body), "b.startRevealer") {
			revealerBlock = i
			break
		}
	}
	if revealerBlock < 0 || revealerBlock+1 >= len(body) {
		t.Fatal("the block that starts the early reveal was not found")
	}
	raise, ok := body[revealerBlock+1].(*ast.IfStmt)
	if !ok || render(raise.Cond) != "pending != nil" || !strings.Contains(render(raise.Body), "return nil, pending") {
		t.Fatalf("the statement after the early reveal block is not the raise of the pending refusal:\n%s", render(body[revealerBlock+1]))
	}

	// Before the raise, no chain refusal is returned.
	for _, st := range body[:revealerBlock+1] {
		ast.Inspect(st, func(n ast.Node) bool {
			ifs, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			cond := render(ifs.Cond)
			init := ""
			if ifs.Init != nil {
				init = render(ifs.Init)
			}
			for _, refusal := range []string{"validatePostageConfirmationDepth", "chainRefusal != nil", "ValidateRoundCounts", "CheckAtStart", "o.ChainProfileRefusal"} {
				if strings.Contains(cond+init, refusal) && strings.Contains(render(ifs.Body), "return") {
					t.Errorf("a chain refusal is returned before the early reveal starts: %s", cond+init)
				}
			}
			return true
		})
	}
}

// TestNewBeeReadsProfileKeys checks that NewBee passes the chain profile's
// keys #902 wires to their readers.
func TestNewBeeReadsProfileKeys(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	for _, want := range []string{
		"listener.WithMinBlockPage(profile.Postage.LogPageMin)",
		"o.BlockTimeSet, profile.BlockTime.DriftWarning)",
		"profile.ChainConfig(chainID)",
		// #946: the version lists are validated at start
		"pending = errors.Join(pending, validateContractVersions(chainCfg))",
		// #947: the single-address notices, logged once
		"for _, n := range profile.VersionNotices(chainID) { logger.Info(n.Msg, n.KeysAndValues...) }",
		"runsLottery := o.FullNodeMode && !o.BootnodeMode && o.EnableStorageIncentives",
		"pending = withLotteryRefusal(pending, o.ChainProfileLotteryRefusal, runsLottery)",
		"revealer.SetStartupRoundLength(plan.startupLength)",
		"revealer.SetChain(plan.persist)",
		"pending = plan.refusal",
		// #947: one contract per listed version, every address recognised
		// as a lottery transaction
		"versionedContracts, err := redistribution.NewVersioned(plan.versions,",
		"redistributionContracts = playedContracts(logger, versionedContracts, plan.useNew, redistributionState.LastBlock, plan.startupLength)",
		"transactionService.SetLotteryContracts(redistributionContracts.Addresses()...)",
		"if plan.startEarlyReveal { b.startRevealer(revealer, o.StopWaitForReveal)",
		// #1001: the lane starts after the main Revealer, and its refusal
		// joins the pending ones raised after both early reveals
		"lane, laneRefusal, laneErr := b.startJoinEarly(joinEarlyInputs{",
		"pending = errors.Join(pending, laneRefusal, laneErr) } else { revealer = nil }",
		"pending: pending,",
		"chainID: chainID,",
		"persisted: persistedChain,",
		"havePersisted: havePersistedChain,",
		"owedRound: owedRound,",
		"owedRound, owed := redistributionState.OwedRound()",
		"persistedChain, havePersistedChain, err := loadPersistedChain(logger, stateStore)",
		"owed: owed,",
		"profile: *profile,",
		"fallback: o.ChainProfileFallback,",
		"Persisted:     persistedChain.ChainID",
		"setMinWaitBlockTime(revealer, joinEarlyLane, max(o.BlockTime, chainprofile.NetworkBlockTime(networkID)))",
		// #903: the round tracker and its keys
		"storageincentives.NewRevealer(redistributionState, redistributionContracts, transactionService, chainBackend, blockTime, plan.roundLength, logger)",
		"revealer.SetCancelAtRemainingBlocks(profile.StorageIncentives.CancelAtRemainingBlocks)",
		"roundTracker = newRoundTracker(logger, profile.StorageIncentives, plan.roundLength, chainBackend, blockTime, o.BlockSyncInterval, revealer,",
		"redistribution.NewVersionedRoundReader(transactionService, redistribution.RoundReaderVersionsOf(redistributionContracts), roundOf, profile.Contracts.StoragePriceOracle)",
		// #1001: redistribution-use-new-contract, its refusal raised with
		// the others
		"useNewAddr, useNewRefusal := useNewContract(o.JoinEarly, chainID)",
		"useNew: useNewAddr,",
		"pending = errors.Join(pending, useNewRefusal)",
		"revealer.UseRoundTracker(roundTracker)",
		"if pending == nil && !profile.StorageIncentives.Auto {",
		"pending = roundTracker.CheckAtStart(cctx)",
		"roundTracker,",
	} {
		if !strings.Contains(strings.Join(strings.Fields(src.String()), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("NewBee does not contain %q", want)
		}
	}
}

// TestLotteryVersions checks which version list the lottery plays with:
// the profile's, or on a refused start the network-ID profile's; the owed
// reveal then follows its commit's own target (#947, spec section 12).
// The persisted record starts from the persisted address, else version 0.
func TestLotteryVersions(t *testing.T) {
	t.Parallel()

	profileAddr := common.HexToAddress("0x7000000000000000000000000000000000000001")
	persistedAddr := common.HexToAddress("0x7000000000000000000000000000000000000002")
	cfg := config.ChainConfig{RedistributionVersions: []config.ContractVersion{{Address: profileAddr}}}
	fallback := chainprofile.Gnosis()
	persisted := storageincentives.ChainState{RoundLength: 152, ChainID: 12345, RedistributionAddress: persistedAddr}

	if got := lotteryVersions(false, cfg, &fallback, 100); got[0].Address != profileAddr {
		t.Errorf("not refused: %s, want the profile's", got[0].Address)
	}
	got := lotteryVersions(true, cfg, &fallback, 100)
	if len(got) != 2 || got[0].Address != config.Mainnet.RedistributionVersions[0].Address || got[1].Address != config.Mainnet.RedistributionVersions[1].Address {
		t.Errorf("refused: %v, want the network-ID profile's list", got)
	}
	if s := recordSeed(cfg.RedistributionVersions, common.Address{}, persisted, true); s != persistedAddr {
		t.Errorf("seed with a record: %s", s)
	}
	if s := recordSeed(cfg.RedistributionVersions, common.Address{}, storageincentives.ChainState{}, false); s != profileAddr {
		t.Errorf("seed without a record: %s", s)
	}
	newAddr := common.HexToAddress("0x09")
	if s := recordSeed(cfg.RedistributionVersions, newAddr, storageincentives.ChainState{}, false); s != newAddr {
		t.Errorf("seed with use-new-contract: %s", s)
	}
}

func TestStartupRoundLengthFromPersistedState(t *testing.T) {
	t.Parallel()

	if got := startupRoundLength(storageincentives.ChainState{RoundLength: 76}, true); got != 76 {
		t.Errorf("persisted 76: got %d", got)
	}
	if got := startupRoundLength(storageincentives.ChainState{}, false); got != 152 {
		t.Errorf("nothing persisted (a commit by an older build): got %d, want 152", got)
	}
}

// TestPlanLottery checks the storage lottery's set-up on every path that
// decides where an owed reveal goes (spec sections 5.3 and 12).
func TestPlanLottery(t *testing.T) {
	t.Parallel()

	local := chainprofile.Gnosis()
	local.ChainID = 12345
	local.Contracts.Redistribution = common.HexToAddress("0x8000000000000000000000000000000000000001")
	auto := local
	auto.StorageIncentives.BlocksPerRound, auto.StorageIncentives.Auto = 0, true
	short := local
	short.StorageIncentives.BlocksPerRound = 76
	shortFits := short
	shortFits.StorageIncentives.CancelAtRemainingBlocks = 10
	shortSlowCheck := shortFits
	shortSlowCheck.StorageIncentives.PhaseCheckBlocks = 13
	autoNoMargin := auto
	autoNoMargin.StorageIncentives.CancelAtRemainingBlocks = 4
	autoNoCheck := auto
	autoNoCheck.StorageIncentives.PhaseCheckBlocks = 0
	autoLargeCounts := auto
	autoLargeCounts.StorageIncentives.CancelAtRemainingBlocks = 30
	autoLargeCounts.StorageIncentives.PhaseCheckBlocks = 40
	fallback := chainprofile.ForNetworkID(1, 0)
	persistedAddr := common.HexToAddress("0x8000000000000000000000000000000000000002")
	persisted := storageincentives.ChainState{RoundLength: 76, ChainID: 777, RedistributionAddress: persistedAddr}
	refusal := errors.New("chain profile: bogus key")

	for _, tc := range []struct {
		name          string
		in            lotteryInputs
		contract      common.Address
		startupLength uint64
		start         bool
		refusal       []string // substrings; empty means no refusal
	}{
		{
			name:          "no refusal: the profile's contract, the persisted length",
			in:            lotteryInputs{profile: local, fallback: &fallback, chainID: 12345, persisted: persisted, havePersisted: true, owedRound: 9, owed: true},
			contract:      local.Contracts.Redistribution,
			startupLength: 76,
			start:         true,
		},
		{
			name:          "refused: the network-ID profile's list; the owed reveal follows its commit",
			in:            lotteryInputs{pending: refusal, profile: local, fallback: &fallback, chainID: 777, persisted: persisted, havePersisted: true, owedRound: 9, owed: true},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 76,
			start:         true,
			refusal:       []string{"bogus key"},
		},
		{
			name:          "refused, nothing persisted: the network-ID profile's contract and 152",
			in:            lotteryInputs{pending: refusal, profile: local, fallback: &fallback, chainID: 100},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 152,
			start:         true,
			refusal:       []string{"bogus key"},
		},
		{
			name:          "auto: no refusal, no length to persist until it is learned",
			in:            lotteryInputs{profile: auto, fallback: &fallback, chainID: 12345, persisted: persisted, havePersisted: true},
			contract:      local.Contracts.Redistribution,
			startupLength: 76,
			start:         true,
		},
		{
			name:          "auto with cancel-at 4 refuses: a bound that does not depend on the length",
			in:            lotteryInputs{profile: autoNoMargin, fallback: &fallback, chainID: 12345},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 152,
			start:         true,
			refusal:       []string{"cancel-at-remaining-blocks 4 must be above 4"},
		},
		{
			name:          "auto with a phase check of 0 blocks refuses",
			in:            lotteryInputs{profile: autoNoCheck, fallback: &fallback, chainID: 12345},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 152,
			start:         true,
			refusal:       []string{"phase-check-blocks must be at least 1"},
		},
		{
			name:          "auto with counts only a short round would refuse starts: they are checked when the length is learned",
			in:            lotteryInputs{profile: autoLargeCounts, fallback: &fallback, chainID: 12345},
			contract:      local.Contracts.Redistribution,
			startupLength: 152,
			start:         true,
		},
		{
			name:          "a stated 76 with the default cancel-at refuses, naming the count, the length and the owed reveal",
			in:            lotteryInputs{profile: short, fallback: &fallback, chainID: 777, persisted: persisted, havePersisted: true, owedRound: 9, owed: true},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 76,
			start:         true,
			refusal:       []string{"cancel-at-remaining-blocks 20", "76-block rounds", "owed for round 9", "by block 721"},
		},
		{
			name:          "a stated 76 with cancel-at 10 starts",
			in:            lotteryInputs{profile: shortFits, fallback: &fallback, chainID: 12345},
			contract:      local.Contracts.Redistribution,
			startupLength: 152,
			start:         true,
		},
		{
			name:          "a stated 76 with a phase check of 13 blocks refuses",
			in:            lotteryInputs{profile: shortSlowCheck, fallback: &fallback, chainID: 12345},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 152,
			start:         true,
			refusal:       []string{"phase-check-blocks 13", "at most L/4-7 (12)"},
		},
		{
			name:          "refused, owed on another chain: no early reveal",
			in:            lotteryInputs{pending: refusal, profile: local, fallback: &fallback, chainID: 12345, persisted: persisted, havePersisted: true, owedRound: 9, owed: true},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 76,
			start:         false,
			refusal:       []string{"bogus key", "owed on chain 777 for round 9", "block 721", "endpoint is on chain 12345"},
		},
		{
			name:          "refused, another chain, nothing owed: early reveal starts",
			in:            lotteryInputs{pending: refusal, profile: local, fallback: &fallback, chainID: 12345, persisted: persisted, havePersisted: true},
			contract:      config.Mainnet.RedistributionVersions[0].Address,
			startupLength: 76,
			start:         true,
			refusal:       []string{"bogus key"},
		},
		{
			name:          "not refused, another chain than persisted: early reveal starts",
			in:            lotteryInputs{profile: local, fallback: &fallback, chainID: 12345, persisted: persisted, havePersisted: true, owedRound: 9, owed: true},
			contract:      local.Contracts.Redistribution,
			startupLength: 76,
			start:         true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := planLottery(tc.in)
			if len(p.versions) == 0 || p.versions[0].Address != tc.contract {
				t.Errorf("version 0 %v, want %s", p.versions, tc.contract)
			}
			if p.startupLength != tc.startupLength {
				t.Errorf("startup length %d, want %d", p.startupLength, tc.startupLength)
			}
			if p.startEarlyReveal != tc.start {
				t.Errorf("early reveal starts %v, want %v", p.startEarlyReveal, tc.start)
			}
			// what the node persists before a commit is the endpoint's
			// chain, the contract it sends to and the length it plays; the
			// address starts from the persisted record, or version 0, and
			// each commit sets its round's contract (#947)
			length := tc.in.profile.StorageIncentives.BlocksPerRound // 0 with auto
			seed := tc.contract
			if tc.in.havePersisted {
				seed = tc.in.persisted.RedistributionAddress
			}
			want := storageincentives.ChainState{RoundLength: length, ChainID: tc.in.chainID, RedistributionAddress: seed}
			if p.roundLength != length {
				t.Errorf("round length %d, want %d", p.roundLength, length)
			}
			if p.persist != want {
				t.Errorf("persists %+v, want %+v", p.persist, want)
			}
			switch {
			case len(tc.refusal) == 0 && p.refusal != nil:
				t.Errorf("refusal %v, want none", p.refusal)
			case len(tc.refusal) > 0 && p.refusal == nil:
				t.Errorf("no refusal, want one naming %v", tc.refusal)
			}
			for _, w := range tc.refusal {
				if p.refusal != nil && !strings.Contains(p.refusal.Error(), w) {
					t.Errorf("refusal %q does not name %q", p.refusal, w)
				}
			}
		})
	}
}

// rawValue stores the given bytes as they are.
type rawValue []byte

func (r rawValue) MarshalBinary() ([]byte, error) { return r, nil }

// TestCorruptPersistedChainState checks that a persisted chain state that
// cannot be decoded counts as none, with one error logged, instead of
// stopping the start before an owed reveal is sent.
func TestCorruptPersistedChainState(t *testing.T) {
	t.Parallel()

	for _, body := range []string{`{"roundLength":`, `{"roundLength":"x"}`, `null`, `{}`} {
		store := mock.NewStateStore()
		if err := store.Put("redistribution_chain", rawValue(body)); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityError))
		cs, ok, err := loadPersistedChain(logger, store)
		if err != nil || ok || cs != (storageincentives.ChainState{}) {
			t.Errorf("%s: got %+v %v %v, want none and no error", body, cs, ok, err)
		}
		if n := strings.Count(buf.String(), "ignoring the persisted chain state"); n != 1 {
			t.Errorf("%s: %d error lines, want 1:\n%s", body, n, buf.String())
		}
	}

	// a stored, readable state is returned as it is
	store := mock.NewStateStore()
	want := storageincentives.ChainState{RoundLength: 152, ChainID: 100, RedistributionAddress: config.Mainnet.RedistributionVersions[0].Address}
	if err := store.Put("redistribution_chain", want); err != nil {
		t.Fatal(err)
	}
	if cs, ok, err := loadPersistedChain(log.Noop, store); err != nil || !ok || cs != want {
		t.Errorf("readable state: got %+v %v %v", cs, ok, err)
	}
}

// TestWithLotteryRefusal checks that a malformed redistribution-address
// refuses only a node that runs the storage incentives, raised with the
// other refusals after the early reveal has started, and leaves a light,
// ultra-light or boot node, or one with the storage incentives off,
// starting as before profiles.
func TestWithLotteryRefusal(t *testing.T) {
	t.Parallel()

	lottery := errors.New("chain profile: malformed redistribution contract address")
	other := errors.New("chain profile: other")

	if got := withLotteryRefusal(nil, lottery, false); got != nil {
		t.Errorf("node without the storage incentives: refused with %v", got)
	}
	if got := withLotteryRefusal(other, lottery, false); !errors.Is(got, other) || errors.Is(got, lottery) {
		t.Errorf("node without the storage incentives: %v, want only the other refusal", got)
	}
	if got := withLotteryRefusal(nil, lottery, true); !errors.Is(got, lottery) {
		t.Errorf("node with the storage incentives: %v, want the malformed address", got)
	}
	if got := withLotteryRefusal(other, lottery, true); !errors.Is(got, lottery) || !errors.Is(got, other) {
		t.Errorf("node with the storage incentives: %v, want both", got)
	}
	if got := withLotteryRefusal(other, nil, true); !errors.Is(got, other) {
		t.Errorf("nothing to add: %v", got)
	}
}
