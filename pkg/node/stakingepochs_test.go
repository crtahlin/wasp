// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
)

// Tests of the staking versions across a change of the round length
// (#1025 with #1026), several from the review of #1033.

// byAddrReads answers Stakes() per Redistribution address and the other
// address getters with mainnet's PostageStamp; an overlay read finds no
// overlay staked.
type byAddrReads struct {
	stakes map[common.Address]common.Address
}

func (b *byAddrReads) CallContract(_ context.Context, call ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	a := abiutil.MustParseABI(config.Mainnet.RedistributionVersions[0].ABI)
	if m, err := a.MethodById(call.Data[:4]); err == nil {
		if m.Name != "Stakes" {
			return m.Outputs.Pack(config.Mainnet.PostageStampAddress)
		}
		return m.Outputs.Pack(b.stakes[*call.To])
	}
	// not a Redistribution getter: the overlay read, no overlay staked
	return make([]byte, 32), nil
}

const epochsB = 50_157_720

// epochsCfg is mainnet's two redistribution versions plus a third from
// epochsB with 380-block rounds, and a staking switch at the same block.
func epochsCfg() (config.ChainConfig, common.Address) {
	r2 := common.HexToAddress("0xc000000000000000000000000000000000000003")
	cfg := config.Mainnet
	cfg.RedistributionVersions = append(append([]config.ContractVersion(nil), config.Mainnet.RedistributionVersions...),
		config.ContractVersion{Address: r2, ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: epochsB, RoundLength: 380})
	cfg.StakingVersions = []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromBlock: epochsB, RoundLength: 380}}
	return cfg, r2
}

// TestStakingLinkedFromBlock: a staking version from a from-block switch
// point is linked by the Redistribution from the same block, on the read
// path and on the seed path; another Redistribution that names it does
// not count. Mutation caught: the from-block branch of stakingRedistIndex.
func TestStakingLinkedFromBlock(t *testing.T) {
	t.Parallel()

	cfg, r2 := epochsCfg()
	old := cfg.StakingVersions[0].Address
	reads := &byAddrReads{stakes: map[common.Address]common.Address{
		cfg.RedistributionVersions[0].Address: old,
		cfg.RedistributionVersions[1].Address: old,
		r2:                                    stakeNew,
	}}
	links := newContractLinks(reads, cfg, nil, log.Noop, chaincheck.NewFailures())
	if !links.stakingLinked(t.Context(), 1) {
		t.Fatal("the from-block staking version is not linked although its Redistribution names it")
	}

	reads.stakes[r2] = old
	reads.stakes[cfg.RedistributionVersions[1].Address] = stakeNew
	reads.stakes[cfg.RedistributionVersions[0].Address] = stakeNew
	links = newContractLinks(reads, cfg, nil, log.Noop, chaincheck.NewFailures())
	if links.stakingLinked(t.Context(), 1) {
		t.Fatal("linked through another Redistribution version")
	}

	links = newContractLinks(reads, cfg, nil, log.Noop, chaincheck.NewFailures())
	links.seed(chaincheck.Result{Links: []chaincheck.RedistributionLink{
		{Redistribution: cfg.RedistributionVersions[1].Address, Staking: old, StakesAgreed: true},
		{Redistribution: r2, Staking: stakeNew, StakesAgreed: true},
	}})
	links.mu.Lock()
	ok := links.stakingOK[1]
	links.mu.Unlock()
	if !ok {
		t.Fatal("the start checks' link did not settle the from-block staking version")
	}
}

// TestGateEpoch: the contract set gate selects the set by epoch and
// round. The first new round (1, 131994) belongs to the from-block set,
// whose Stakes() disagrees, so it is not played; the last old round
// (0, 329984) is. Mutation caught: the gate selecting with epoch 0.
func TestGateEpoch(t *testing.T) {
	t.Parallel()

	cfg, r2 := epochsCfg()
	sched, err := config.ScheduleOf(152, cfg.RedistributionVersions)
	if err != nil {
		t.Fatal(err)
	}
	old := cfg.StakingVersions[0].Address
	reads := &byAddrReads{stakes: map[common.Address]common.Address{r2: old, cfg.RedistributionVersions[0].Address: old}}
	links := newContractLinks(reads, cfg, nil, log.Noop, chaincheck.NewFailures())
	links.seed(chaincheck.Result{Links: []chaincheck.RedistributionLink{{Redistribution: cfg.RedistributionVersions[1].Address, Staking: old, StakesAgreed: true}}})
	overlays := []*chaincheck.OverlayCheck{
		chaincheck.NewOverlayCheck(reads, old, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
		chaincheck.NewOverlayCheck(reads, stakeNew, abi.ABI{}, common.Address{}, nil, log.Noop, nil),
	}
	g := &contractSetGate{cfg: cfg, schedule: func() config.Schedule { return sched }, links: links, overlays: overlays}
	if !g.MayPlayRound(t.Context(), 0, 329_984) {
		t.Fatal("the last old round is not played")
	}
	if g.MayPlayRound(t.Context(), 1, 131_994) {
		t.Fatal("the first new round is played although its set's Stakes() disagrees")
	}
}

// TestOwedRevealOf: the owed reveal's first block and last reveal block
// use the length stored with a round of a later epoch, and epoch 0's
// length for a round without one: the last old round, the first and the
// second new round of a change from 152 to 380. Mutation caught: ignoring
// the stored length.
func TestOwedRevealOf(t *testing.T) {
	t.Parallel()

	stored := map[uint64]uint64{131_994: 380, 131_995: 380}
	for _, tc := range []struct {
		round, first, last uint64
	}{
		{329_984, 329_984 * 152, 329_984*152 + 75},
		{131_994, epochsB, epochsB + 189},
		{131_995, epochsB + 380, epochsB + 380 + 189},
	} {
		owed := owedRevealOf(func() (uint64, bool) { return tc.round, true }, func(r uint64) uint64 { return stored[r] }, func() uint64 { return 152 })
		r, first, last, ok := owed()
		if !ok || r != tc.round || first != tc.first || last != tc.last {
			t.Errorf("round %d: %d %d %d %v, want first %d last %d", tc.round, r, first, last, ok, tc.first, tc.last)
		}
	}
	none := owedRevealOf(func() (uint64, bool) { return 0, false }, func(uint64) uint64 { return 0 }, func() uint64 { return 152 })
	if _, _, _, ok := none(); ok {
		t.Fatal("owed without an owed round")
	}
}

// headAt is a codedRecorder whose latest header is at a chosen block.
type headAt struct {
	codedRecorder
	block int64
}

func (h *headAt) HeaderByNumber(ctx context.Context, n *big.Int) (*types.Header, error) {
	hd, err := h.codedRecorder.HeaderByNumber(ctx, n)
	if hd != nil {
		hd.Number = big.NewInt(h.block)
	}
	return hd, err
}

// TestPinnedStakingHashAfterFromBlockSwitch: a pin of the old staking
// contract's code hash applies to staking version 0 only. A node started
// after a staking switch at a from-block point checks the new staking
// contract without the pin. Mutation caught: selecting the active staking
// version by round number, which gives version 0 for a from-block entry.
func TestPinnedStakingHashAfterFromBlockSwitch(t *testing.T) {
	t.Parallel()

	const b = 760
	oldR, newR := common.HexToAddress("0xb1"), common.HexToAddress("0xb2")
	oldS, newS := common.HexToAddress("0xd1"), common.HexToAddress("0xd2")
	ver := config.Mainnet.RedistributionVersions
	sABI := config.Mainnet.StakingVersions[0].ABI
	cfg := config.Mainnet
	cfg.RedistributionVersions = []config.ContractVersion{{Address: oldR, ABI: ver[0].ABI}, {Address: newR, ABI: ver[1].ABI, FromBlock: b, RoundLength: 380}}
	cfg.StakingVersions = []config.ContractVersion{{Address: oldS, ABI: sABI}, {Address: newS, ABI: sABI, FromBlock: b, RoundLength: 380}}
	profile := chainprofile.Gnosis()
	profile.Contracts.BytecodeHashes = map[string][32]byte{chaincheck.ContractStaking: {1}}
	bk := &headAt{codedRecorder: codedRecorder{code: map[common.Address][]byte{newR: {0x60, 0x80}, oldR: {0x60, 0x81}, newS: {0x60, 0x82}, oldS: {0x60, 0x83}}}, block: 1000}
	_, err := runStartChecks(t.Context(), log.Noop, bk, cfg, profile, 0, false, true, 152, chaincheck.NewFailures(), nil)
	if err != nil && strings.Contains(err.Error(), "bytecode-hashes.staking") {
		t.Fatalf("the pin of staking version 0 refused the new staking contract: %v", err)
	}
}
