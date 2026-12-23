// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
)

// A staking switch at round stakeSwitch with 152-block rounds.
const stakeSwitch = 1000

var (
	stakeOld = common.HexToAddress("0xa000000000000000000000000000000000000001")
	stakeNew = common.HexToAddress("0xb000000000000000000000000000000000000002")
)

func stakeList() []config.ContractVersion {
	a := config.Mainnet.StakingVersions[0].ABI
	return []config.ContractVersion{{Address: stakeOld, ABI: a}, {Address: stakeNew, ABI: a, FromRound: stakeSwitch}}
}

// updateRecorder is a staking client that records the start-up updates
// sent to it.
type updateRecorder struct {
	staking.Contract
	name      string
	stake     int64
	frozen    bool
	paused    bool
	updateErr error
	sent      *[]string
	mu        *sync.Mutex
}

func (u *updateRecorder) record(what string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	*u.sent = append(*u.sent, u.name+":"+what)
}

func (u *updateRecorder) GetPotentialStake(context.Context) (*big.Int, error) {
	return big.NewInt(u.stake), nil
}

func (u *updateRecorder) ChangeStakeOverlay(context.Context, common.Hash) (common.Hash, error) {
	u.record("overlay")
	return common.Hash{}, u.updateErr
}

func (u *updateRecorder) UpdateHeight(context.Context) (common.Hash, bool, error) {
	u.record("height")
	return common.Hash{}, u.updateErr == nil, u.updateErr
}

func (u *updateRecorder) Paused(context.Context) (bool, error) { return u.paused, nil }

func (u *updateRecorder) IsOverlayFrozen(context.Context, uint64) (bool, error) {
	return u.frozen, nil
}

func headAtRound(r uint64) func(context.Context) (uint64, error) {
	return func(context.Context) (uint64, error) { return r * 152, nil }
}

// sched152 is the round schedule of one 152-block epoch.
func sched152() (config.Schedule, bool) { return config.OneEpoch(152), true }

// TestStartupUpdatesOnlyCurrentAndTarget: at start, the overlay and height
// updates go to the current round's version and, more than 4 rounds before
// its switch, to the next version where the node has stake; closer to the
// switch the next version gets a warning instead; after the switch the old
// version gets nothing; an error or a frozen entry on the next version is
// logged and the start continues, while an error on the current version
// stops it as before (#914 spec, section 2.1). A paused next version, or
// one that is not compiled in or has no passed link check, gets a warning
// and no update. While the round is not known, nothing is sent and the
// start goes on with a warning. Mutations caught: start-up update errors on
// another version refuse the start; the paused or trust condition dropped.
func TestStartupUpdatesOnlyCurrentAndTarget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		round      uint64
		next       func(*updateRecorder)
		cur        func(*updateRecorder)
		notLinked  bool
		compiled   int
		roundKnown *bool
		want       string
		wantErr    bool
		wantLogged string
	}{
		{name: "far before the switch", round: stakeSwitch - 8, want: "old:overlay old:height new:overlay new:height"},
		{name: "4 rounds before the switch", round: stakeSwitch - 4, want: "old:overlay old:height", wantLogged: "rounds away or less"},
		{name: "after the switch", round: stakeSwitch + 2, want: "new:overlay new:height"},
		{name: "no stake on the next version", round: stakeSwitch - 8, next: func(u *updateRecorder) { u.stake = 0 }, want: "old:overlay old:height"},
		{name: "error on the next version", round: stakeSwitch - 8, next: func(u *updateRecorder) { u.updateErr = errors.New("reverted: Frozen()") }, want: "old:overlay old:height new:overlay", wantLogged: "the update failed"},
		{name: "frozen on the next version", round: stakeSwitch - 8, next: func(u *updateRecorder) { u.frozen = true }, want: "old:overlay old:height", wantLogged: "frozen"},
		{name: "error on the current version", round: stakeSwitch - 8, cur: func(u *updateRecorder) { u.updateErr = errors.New("rpc down") }, want: "old:overlay", wantErr: true},
		{name: "paused next version", round: stakeSwitch - 8, next: func(u *updateRecorder) { u.paused = true }, want: "old:overlay old:height", wantLogged: "paused"},
		{name: "next version without a passed link check", round: stakeSwitch - 8, notLinked: true, want: "old:overlay old:height", wantLogged: "passed link check"},
		{name: "next version not compiled in", round: stakeSwitch - 8, compiled: 1, want: "old:overlay old:height", wantLogged: "passed link check"},
		{name: "round not known", round: stakeSwitch - 8, roundKnown: new(bool), want: "", wantLogged: "round length is not known yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				mu   sync.Mutex
				sent []string
			)
			old := &updateRecorder{name: "old", stake: 1e17, sent: &sent, mu: &mu}
			next := &updateRecorder{name: "new", stake: 1e17, sent: &sent, mu: &mu}
			if tc.cur != nil {
				tc.cur(old)
			}
			if tc.next != nil {
				tc.next(next)
			}
			compiled := stakeList()
			if tc.compiled != 0 {
				compiled = compiled[:tc.compiled]
			}
			v, err := staking.NewVersions(staking.VersionsOptions{
				Versions:  stakeList(),
				Contracts: []staking.Contract{old, next},
				Compiled:  compiled,
				Linked:    func(_ context.Context, i int) bool { return i == 0 || !tc.notLinked },
				Head:      headAtRound(tc.round),
				Schedule: func() (config.Schedule, bool) {
					if tc.roundKnown != nil && !*tc.roundKnown {
						return config.Schedule{}, false
					}
					return sched152()
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityDebug)).Register()
			_, _, err = startupStakeUpdates(t.Context(), logger, startupStakeInputs{versions: v, changedOverlay: true})
			if (err != nil) != tc.wantErr {
				t.Fatalf("error %v, want error %v", err, tc.wantErr)
			}
			if got := strings.Join(sent, " "); got != tc.want {
				t.Fatalf("updates %q, want %q", got, tc.want)
			}
			if tc.wantLogged != "" && (!strings.Contains(buf.String(), tc.wantLogged) || !strings.Contains(buf.String(), `"level"="warning"`)) {
				t.Errorf("log does not warn %q:\n%s", tc.wantLogged, buf.String())
			}
		})
	}
}

// TestCurrentVersionFromProfileNeedsExplicitVersion (start-up part): on
// chain 100 with a profile staking entry at 329983, already past, that
// entry is the current round's version, but it comes from beyond the
// compiled-in list, so no start-up update is sent to it, and none to the
// old version either; a warning names it (#914 spec, section 2.3). The
// API part is in pkg/api.
func TestCurrentVersionFromProfileNeedsExplicitVersion(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		sent []string
	)
	list := []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromRound: 329983}}
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{&updateRecorder{name: "old", stake: 1e17, sent: &sent, mu: &mu}, &updateRecorder{name: "profile", stake: 1e17, sent: &sent, mu: &mu}},
		Compiled:  config.Mainnet.StakingVersions,
		Linked:    func(context.Context, int) bool { return true },
		Head:      headAtRound(340000),
		Schedule:  sched152,
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	logger := log.NewLogger("test", log.WithSink(&buf)).Register()
	cur, staked, err := startupStakeUpdates(t.Context(), logger, startupStakeInputs{versions: v, changedOverlay: true})
	if err != nil || !staked || cur.Index != 1 {
		t.Fatalf("current %d, staked %v, err %v", cur.Index, staked, err)
	}
	if len(sent) != 0 {
		t.Fatalf("updates sent: %v", sent)
	}
	if !strings.Contains(buf.String(), "beyond the compiled-in list") {
		t.Errorf("no warning:\n%s", buf.String())
	}
}

// TestNoAutomaticStakeMove: across a simulated staking switch, the
// start-up updates on real staking clients over a recording transaction
// service send only manageStake with amount 0: no deposit, no approve, no
// migrateStake and no withdrawFromStake (guard). Mutation caught: a
// start-up update sends manageStake with the staked amount on the new
// version.
func TestNoAutomaticStakeMove(t *testing.T) {
	t.Parallel()

	stakingABI := abiutil.MustParseABI(config.Mainnet.StakingVersions[0].ABI)
	var (
		mu    sync.Mutex
		sends []string
	)
	method := func(data []byte) (*abi.Method, error) { return stakingABI.MethodById(data[:4]) }
	otherABIs := abiutil.MustParseABI(`[{"inputs":[{"name":"account","type":"address"}],"name":"balanceOf","outputs":[{"name":"","type":"uint256"}],"stateMutability":"view","type":"function"},{"inputs":[],"name":"currentPrice","outputs":[{"name":"","type":"uint32"}],"stateMutability":"view","type":"function"}]`)
	tx := transactionmock.New(
		transactionmock.WithCallFunc(func(_ context.Context, req *transaction.TxRequest) ([]byte, error) {
			// the reads a deposit would make too, so that a deposit is
			// sent rather than stopped by a missing answer
			if m, err := otherABIs.MethodById(req.Data[:4]); err == nil {
				switch m.Name {
				case "balanceOf":
					return m.Outputs.Pack(big.NewInt(1e18))
				case "currentPrice":
					return m.Outputs.Pack(uint32(1))
				}
			}
			m, err := method(req.Data)
			if err != nil {
				return nil, err
			}
			switch m.Name {
			case "OracleContract":
				return m.Outputs.Pack(common.HexToAddress("0x0e"))
			case "stakes":
				return m.Outputs.Pack([32]byte{1}, big.NewInt(1e17), big.NewInt(1e17), big.NewInt(1), uint8(0))
			case "heightOfAddress":
				return m.Outputs.Pack(uint8(0))
			case "paused":
				return m.Outputs.Pack(false)
			case "lastUpdatedBlockNumberOfAddress":
				return m.Outputs.Pack(big.NewInt(1))
			}
			return nil, errors.New("unexpected call " + m.Name)
		}),
		transactionmock.WithSendFunc(func(_ context.Context, req *transaction.TxRequest, _ int) (common.Hash, error) {
			mu.Lock()
			defer mu.Unlock()
			m, err := method(req.Data)
			if err != nil {
				sends = append(sends, "not a staking call")
				return common.Hash{1}, nil
			}
			args, err := m.Inputs.Unpack(req.Data[4:])
			if err != nil {
				return common.Hash{}, err
			}
			if m.Name == "manageStake" && args[1].(*big.Int).Sign() == 0 {
				sends = append(sends, "manageStake(0)")
			} else {
				sends = append(sends, m.Name+" with value")
			}
			return common.Hash{1}, nil
		}),
		transactionmock.WithWaitForReceiptFunc(func(context.Context, common.Hash) (*types.Receipt, error) {
			return &types.Receipt{Status: 1}, nil
		}),
	)
	list := stakeList()
	for round := uint64(stakeSwitch - 8); round <= stakeSwitch+2; round++ {
		clients := make([]staking.Contract, len(list))
		for i, ver := range list {
			clients[i] = staking.New(common.HexToAddress("0x0c"), ver.Address, stakingABI, common.HexToAddress("0x0d"), tx, common.Hash{2}, 0, 1)
		}
		v, err := staking.NewVersions(staking.VersionsOptions{
			Versions:  list,
			Contracts: clients,
			Compiled:  list,
			Linked:    func(context.Context, int) bool { return true },
			Head:      headAtRound(round),
			Schedule:  sched152,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := startupStakeUpdates(t.Context(), log.Noop, startupStakeInputs{versions: v, changedOverlay: true, doubling: 1}); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sends) == 0 {
		t.Fatal("no update was sent, the test does not exercise the updates")
	}
	for _, s := range sends {
		if s != "manageStake(0)" {
			t.Fatalf("sent %q; all sends: %v", s, sends)
		}
	}
}

// TestContractSetGate: a round of a Redistribution version other than the
// active one is played only when its links agree with its contract set; a
// version the start checks found disagreeing is not played, one they did
// not settle is read before its first play, and the overlay check of the
// round's own staking version is asked (#1025, the #914 spec, section 1).
func TestContractSetGate(t *testing.T) {
	t.Parallel()

	cfg := config.Mainnet
	cfg.StakingVersions = []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromRound: config.Mainnet.RedistributionVersions[1].FromRound}}
	r0, r1 := cfg.RedistributionVersions[0], cfg.RedistributionVersions[1]
	s0 := cfg.StakingVersions[0].Address
	later := r1.FromRound + 1

	gate := func(stakesOfR1 common.Address, seed chaincheck.Result) (*contractSetGate, *linkReads) {
		reads := &linkReads{answers: map[string]common.Address{
			"Stakes":          stakesOfR1,
			"PostageContract": cfg.PostageStampAddress,
		}}
		links := newContractLinks(reads, cfg, nil, log.Noop, chaincheck.NewFailures())
		links.seed(seed)
		overlays := []*chaincheck.OverlayCheck{
			chaincheck.NewOverlayCheck(reads, s0, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
			chaincheck.NewOverlayCheck(reads, stakeNew, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
		}
		return &contractSetGate{cfg: cfg, schedule: func() config.Schedule { return config.OneEpoch(152) }, links: links, overlays: overlays}, reads
	}
	activeOld := chaincheck.Result{Links: []chaincheck.RedistributionLink{{Redistribution: r0.Address, Staking: s0, StakesAgreed: true}}}

	// not settled at start: read once, agrees, played
	g, reads := gate(stakeNew, activeOld)
	if !g.MayPlayRound(t.Context(), 0, later) || !g.MayPlayRound(t.Context(), 0, later+1) {
		t.Fatal("a later set whose links agree is not played")
	}
	if reads.count() != 4 {
		t.Fatalf("%d link reads, want 4 (Stakes, PostageContract and the two OracleContract reads of #1042, once)", reads.count())
	}
	if !g.links.stakingLinked(t.Context(), 1) {
		t.Fatal("a passed set read does not count as staking version 1's link check")
	}

	// not settled at start: read, disagrees, not played
	g, _ = gate(s0, activeOld)
	if g.MayPlayRound(t.Context(), 0, later) {
		t.Fatal("a later set whose Stakes() names another staking contract is played")
	}
	if !g.MayPlayRound(t.Context(), 0, r1.FromRound-1) {
		t.Fatal("the active set is not played")
	}

	// found disagreeing at start: not played, nothing read
	seed := activeOld
	seed.Links = append(seed.Links, chaincheck.RedistributionLink{Redistribution: r1.Address, Staking: stakeNew, Disagreed: true})
	g, reads = gate(stakeNew, seed)
	if g.MayPlayRound(t.Context(), 0, later) || reads.count() != 0 {
		t.Fatalf("a set found disagreeing at start: played, or read %d times", reads.count())
	}
}

// linkReads answers address getters by method name and counts the reads.
type linkReads struct {
	mu      sync.Mutex
	answers map[string]common.Address
	n       int
}

func (l *linkReads) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

func (l *linkReads) CallContract(_ context.Context, call ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	redistributionABI := abiutil.MustParseABI(config.Mainnet.RedistributionVersions[0].ABI)
	m, err := redistributionABI.MethodById(call.Data[:4])
	if err != nil {
		// the overlay check's read: no overlay staked
		return make([]byte, 32), nil
	}
	l.n++
	return m.Outputs.Pack(l.answers[m.Name])
}
