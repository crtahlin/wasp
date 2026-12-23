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
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
)

// msgOraclesDiffer is the start of the warning, as an operator reads it.
const msgOraclesDiffer = "the staking contract reads another price oracle than the redistribution contract; play continues"

// addrReads answers address getters by contract address and method name,
// keyed "<address hex>.<method>".
type addrReads struct {
	mu      sync.Mutex
	answers map[string]common.Address
	// failLeft makes the next reads of a key fail, that many times
	failLeft map[string]int
	// reads counts the reads of each key, failed ones included
	reads map[string]int
	// hold, when set, is a key whose reads signal arrived and then wait
	// for release to be closed
	hold    string
	arrived chan struct{}
	release chan struct{}
}

func (a *addrReads) CallContract(_ context.Context, call ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	redistributionABI := abiutil.MustParseABI(config.Mainnet.RedistributionVersions[0].ABI)
	m, err := redistributionABI.MethodById(call.Data[:4])
	if err != nil {
		// the overlay check's read: no overlay staked
		return make([]byte, 32), nil
	}
	key := call.To.Hex() + "." + m.Name
	a.mu.Lock()
	if a.reads == nil {
		a.reads = make(map[string]int)
	}
	a.reads[key]++
	if a.failLeft[key] > 0 {
		a.failLeft[key]--
		a.mu.Unlock()
		return nil, errors.New("no answer")
	}
	held := a.hold != "" && a.hold == key
	a.mu.Unlock()
	if held {
		a.arrived <- struct{}{}
		<-a.release
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return m.Outputs.Pack(a.answers[key])
}

func (a *addrReads) count(key string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads[key]
}

// TestContractSetGateStakingOracleDiffers: a later contract set whose
// staking contract reads another price oracle than its Redistribution is
// played, and the node logs one warning naming both oracles when it
// first plays the set (#1042). This holds both for a set the start
// checks settled and for one read before its first play; a set whose
// Stakes() names another staking contract is still not played.
func TestContractSetGateStakingOracleDiffers(t *testing.T) {
	t.Parallel()

	cfg := config.Mainnet
	cfg.StakingVersions = []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromRound: config.Mainnet.RedistributionVersions[1].FromRound}}
	r0, r1 := cfg.RedistributionVersions[0], cfg.RedistributionVersions[1]
	s0 := cfg.StakingVersions[0].Address
	later := r1.FromRound + 1
	oracleR := common.HexToAddress("0xc000000000000000000000000000000000000003")
	oracleS := common.HexToAddress("0xd000000000000000000000000000000000000004")

	gate := func(stakesOfR1 common.Address, seed chaincheck.Result) (*contractSetGate, *bytes.Buffer, *chaincheck.Failures) {
		reads := &addrReads{answers: map[string]common.Address{
			r1.Address.Hex() + ".Stakes":          stakesOfR1,
			r1.Address.Hex() + ".PostageContract": cfg.PostageStampAddress,
			r1.Address.Hex() + ".OracleContract":  oracleR,
			stakeNew.Hex() + ".OracleContract":    oracleS,
		}}
		var buf bytes.Buffer
		logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityWarning)).Build()
		failures := chaincheck.NewFailures()
		links := newContractLinks(reads, cfg, nil, logger, failures)
		links.seed(seed)
		overlays := []*chaincheck.OverlayCheck{
			chaincheck.NewOverlayCheck(reads, s0, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
			chaincheck.NewOverlayCheck(reads, stakeNew, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
		}
		return &contractSetGate{cfg: cfg, schedule: func() config.Schedule { return config.OneEpoch(152) }, links: links, overlays: overlays}, &buf, failures
	}
	activeOld := chaincheck.Result{Links: []chaincheck.RedistributionLink{{Redistribution: r0.Address, Staking: s0, StakesAgreed: true}}}
	settled := activeOld
	settled.Links = append(settled.Links, chaincheck.RedistributionLink{Redistribution: r1.Address, Staking: stakeNew, StakesAgreed: true})

	for _, tc := range []struct {
		name string
		seed chaincheck.Result
	}{
		{"read before first play", activeOld},
		{"settled at start", settled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, buf, failures := gate(stakeNew, tc.seed)
			for _, round := range []uint64{later, later + 1, later + 2} {
				if !g.MayPlayRound(t.Context(), 0, round) {
					t.Fatalf("round %d of a set whose staking oracle differs is not played", round)
				}
				// the warning comes at the first play, not later
				if !strings.Contains(buf.String(), msgOraclesDiffer) {
					t.Fatalf("no warning after the play of round %d", round)
				}
			}
			out := buf.String()
			if n := strings.Count(out, msgOraclesDiffer); n != 1 {
				t.Fatalf("warning logged %d times, want once; log:\n%s", n, out)
			}
			for _, a := range []common.Address{oracleR, oracleS} {
				if !strings.Contains(strings.ToLower(out), strings.ToLower(a.Hex())) {
					t.Fatalf("warning does not name %s; log:\n%s", a, out)
				}
			}
			if got := failures.Count(chaincheck.ContractLinks); got != 0 {
				t.Fatalf("failures{check=contract-links} = %v, want 0", got)
			}
			if !g.links.stakingLinked(t.Context(), 1) {
				t.Fatal("the staking version of a set whose oracles differ is not trusted for deposits")
			}
		})
	}

	t.Run("same oracle, no warning", func(t *testing.T) {
		t.Parallel()
		g, buf, _ := gate(stakeNew, activeOld)
		reads := g.links.caller.(*addrReads)
		reads.mu.Lock()
		reads.answers[stakeNew.Hex()+".OracleContract"] = oracleR
		reads.mu.Unlock()
		if !g.MayPlayRound(t.Context(), 0, later) {
			t.Fatal("a later set whose links agree is not played")
		}
		if strings.Contains(buf.String(), msgOraclesDiffer) {
			t.Fatalf("warned with equal oracles; log:\n%s", buf.String())
		}
	})

	t.Run("stakes still refused", func(t *testing.T) {
		t.Parallel()
		g, _, failures := gate(s0, activeOld)
		if g.MayPlayRound(t.Context(), 0, later) {
			t.Fatal("a later set whose Stakes() names another staking contract is played")
		}
		if got := failures.Count(chaincheck.ContractLinks); got != 1 {
			t.Fatalf("failures{check=contract-links} = %v, want 1", got)
		}
	})

	t.Run("postage still refused", func(t *testing.T) {
		t.Parallel()
		g, _, _ := gate(stakeNew, activeOld)
		reads := g.links.caller.(*addrReads)
		reads.mu.Lock()
		reads.answers[r1.Address.Hex()+".PostageContract"] = oracleS
		reads.mu.Unlock()
		if g.MayPlayRound(t.Context(), 0, later) {
			t.Fatal("a later set whose PostageContract() names another contract is played")
		}
	})
}

// oracleGateSetup is a contract set gate over config.Mainnet with a second
// staking version from the second Redistribution version's round, whose
// staking contract reads oracleS while the Redistribution reads oracleR.
type oracleGateSetup struct {
	gate     *contractSetGate
	reads    *addrReads
	buf      *syncBuffer
	failures *chaincheck.Failures
	r1       common.Address
	later    uint64
}

// syncBuffer is a log sink that concurrent plays can write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var (
	oracleR = common.HexToAddress("0xc000000000000000000000000000000000000003")
	oracleS = common.HexToAddress("0xd000000000000000000000000000000000000004")
)

// newOracleGate builds the gate; settled seeds the later set as agreed at
// start, storageOracle is contracts.storage-price-oracle.
func newOracleGate(t *testing.T, settled bool, storageOracle *common.Address, reads *addrReads) oracleGateSetup {
	t.Helper()
	cfg := config.Mainnet
	cfg.StakingVersions = []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromRound: config.Mainnet.RedistributionVersions[1].FromRound}}
	r0, r1 := cfg.RedistributionVersions[0], cfg.RedistributionVersions[1]
	s0 := cfg.StakingVersions[0].Address
	if reads == nil {
		reads = &addrReads{}
	}
	reads.answers = map[string]common.Address{
		r1.Address.Hex() + ".Stakes":          stakeNew,
		r1.Address.Hex() + ".PostageContract": cfg.PostageStampAddress,
		r1.Address.Hex() + ".OracleContract":  oracleR,
		stakeNew.Hex() + ".OracleContract":    oracleS,
	}
	if reads.failLeft == nil {
		reads.failLeft = make(map[string]int)
	}
	seed := chaincheck.Result{Links: []chaincheck.RedistributionLink{{Redistribution: r0.Address, Staking: s0, StakesAgreed: true}}}
	if settled {
		seed.Links = append(seed.Links, chaincheck.RedistributionLink{Redistribution: r1.Address, Staking: stakeNew, StakesAgreed: true})
	}
	var buf syncBuffer
	logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityWarning)).Build()
	failures := chaincheck.NewFailures()
	links := newContractLinks(reads, cfg, storageOracle, logger, failures)
	links.seed(seed)
	overlays := []*chaincheck.OverlayCheck{
		chaincheck.NewOverlayCheck(reads, s0, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
		chaincheck.NewOverlayCheck(reads, stakeNew, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
	}
	g := &contractSetGate{cfg: cfg, schedule: func() config.Schedule { return config.OneEpoch(152) }, links: links, overlays: overlays}
	return oracleGateSetup{gate: g, reads: reads, buf: &buf, failures: failures, r1: r1.Address, later: r1.FromRound + 1}
}

// TestContractSetGateOracleReadRetried: while the staking contract's
// OracleContract() read fails, the set is played without a warning and
// the read is tried again at the next play; once it answers, one warning
// is logged and the oracles are not read again (#1042).
func TestContractSetGateOracleReadRetried(t *testing.T) {
	t.Parallel()

	s := newOracleGate(t, true, nil, nil)
	stakingKey := stakeNew.Hex() + ".OracleContract"
	redistKey := s.r1.Hex() + ".OracleContract"
	s.reads.mu.Lock()
	s.reads.failLeft[stakingKey] = 3
	s.reads.mu.Unlock()
	for i := range uint64(3) {
		if !s.gate.MayPlayRound(t.Context(), 0, s.later+i) {
			t.Fatalf("play %d with a failing oracle read is not played", i)
		}
		if strings.Contains(s.buf.String(), msgOraclesDiffer) {
			t.Fatalf("warned at play %d before the staking oracle was read", i)
		}
	}
	if got := s.reads.count(stakingKey); got != 3 {
		t.Fatalf("%d staking oracle reads after three failing plays, want 3", got)
	}
	if !s.gate.MayPlayRound(t.Context(), 0, s.later+3) {
		t.Fatal("the play after the read recovered is not played")
	}
	if n := strings.Count(s.buf.String(), msgOraclesDiffer); n != 1 {
		t.Fatalf("warning logged %d times after the read recovered, want once; log:\n%s", n, s.buf.String())
	}
	rReads, sReads := s.reads.count(redistKey), s.reads.count(stakingKey)
	for i := uint64(4); i < 7; i++ {
		if !s.gate.MayPlayRound(t.Context(), 0, s.later+i) {
			t.Fatalf("play %d is not played", i)
		}
	}
	if s.reads.count(redistKey) != rReads || s.reads.count(stakingKey) != sReads {
		t.Fatalf("oracles read again after the warning: redistribution %d to %d, staking %d to %d", rReads, s.reads.count(redistKey), sReads, s.reads.count(stakingKey))
	}
	if n := strings.Count(s.buf.String(), msgOraclesDiffer); n != 1 {
		t.Fatalf("warning logged %d times, want once", n)
	}
}

// TestContractSetGateOracleWarningConcurrent: 32 plays of the same set
// that all reach the oracle reads before any of them finishes log one
// warning (#1042).
func TestContractSetGateOracleWarningConcurrent(t *testing.T) {
	t.Parallel()

	const n = 32
	reads := &addrReads{arrived: make(chan struct{}, n), release: make(chan struct{})}
	s := newOracleGate(t, true, nil, reads)
	reads.mu.Lock()
	reads.hold = stakeNew.Hex() + ".OracleContract"
	reads.mu.Unlock()

	var wg sync.WaitGroup
	played := make(chan bool, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			played <- s.gate.MayPlayRound(context.Background(), 0, s.later)
		}()
	}
	// every play is inside the staking oracle read before any returns
	for i := range n {
		select {
		case <-reads.arrived:
		case <-time.After(10 * time.Second):
			close(reads.release)
			wg.Wait()
			t.Fatalf("only %d of %d plays reached the oracle read", i, n)
		}
	}
	close(reads.release)
	wg.Wait()
	close(played)
	for p := range played {
		if !p {
			t.Fatal("a concurrent play was not played")
		}
	}
	if got := strings.Count(s.buf.String(), msgOraclesDiffer); got != 1 {
		t.Fatalf("warning logged %d times by %d concurrent plays, want once", got, n)
	}
}

// TestContractSetGateConfiguredOracleDisagrees: with
// contracts.storage-price-oracle set, a later set whose
// Redistribution.OracleContract() answers another address is still not
// played, and counts a failure (#1042 keeps this comparison).
func TestContractSetGateConfiguredOracleDisagrees(t *testing.T) {
	t.Parallel()

	configured := oracleS // the Redistribution answers oracleR
	s := newOracleGate(t, false, &configured, nil)
	if s.gate.MayPlayRound(t.Context(), 0, s.later) {
		t.Fatal("a later set whose OracleContract() differs from contracts.storage-price-oracle is played")
	}
	if got := s.failures.Count(chaincheck.ContractLinks); got != 1 {
		t.Fatalf("failures{check=contract-links} = %v, want 1", got)
	}

	configured = oracleR
	s = newOracleGate(t, false, &configured, nil)
	if !s.gate.MayPlayRound(t.Context(), 0, s.later) {
		t.Fatal("a later set whose OracleContract() equals contracts.storage-price-oracle is not played")
	}
}

// TestContractSetGateLinkReadFails: a later set whose link read fails is
// played, with an error line, and read again at the next play.
func TestContractSetGateLinkReadFails(t *testing.T) {
	t.Parallel()

	s := newOracleGate(t, false, nil, nil)
	key := s.r1.Hex() + ".Stakes"
	s.reads.mu.Lock()
	s.reads.failLeft[key] = 1
	s.reads.mu.Unlock()
	if !s.gate.MayPlayRound(t.Context(), 0, s.later) {
		t.Fatal("a set whose link read failed is not played")
	}
	if !strings.Contains(s.buf.String(), "the links of a redistribution contract version could not be read") {
		t.Fatalf("no error line for the failed read; log:\n%s", s.buf.String())
	}
	if !s.gate.MayPlayRound(t.Context(), 0, s.later+1) {
		t.Fatal("the next play is not played")
	}
	if got := s.reads.count(key); got != 2 {
		t.Fatalf("%d Stakes() reads, want 2: the failed read is tried again", got)
	}
}
