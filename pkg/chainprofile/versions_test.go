// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
)

var (
	vOld = config.Mainnet.RedistributionVersions[0].Address
	vNew = config.Mainnet.RedistributionVersions[1].Address
)

func at(t *testing.T, cfg config.ChainConfig, round uint64) common.Address {
	t.Helper()
	return config.ForRound(cfg.RedistributionVersions, round).Address
}

// TestPresetSwitchRounds: the presets carry the compiled-in lists, so
// gnosis and gnosis-eez switch at 329983 and sepolia at 81023; custom
// carries none (#947). Mutation caught: copying version 0 only.
func TestPresetSwitchRounds(t *testing.T) {
	t.Parallel()
	for _, name := range []string{chainprofile.PresetGnosis, chainprofile.PresetGnosisEEZ} {
		p, ok := chainprofile.Preset(name)
		if !ok {
			t.Fatalf("no preset %s", name)
		}
		cfg, _ := p.ChainConfig(100)
		if at(t, cfg, 329982) != vOld || at(t, cfg, 329983) != vNew {
			t.Fatalf("%s: %v", name, cfg.RedistributionVersions)
		}
		if len(p.Contracts.RedistributionVersions) != 2 {
			t.Fatalf("%s carries %d versions, want 2", name, len(p.Contracts.RedistributionVersions))
		}
	}
	p, _ := chainprofile.Preset(chainprofile.PresetSepolia)
	cfg, _ := p.ChainConfig(11155111)
	if at(t, cfg, 81022) != config.Testnet.RedistributionVersions[0].Address || at(t, cfg, 81023) != config.Testnet.RedistributionVersions[1].Address {
		t.Fatalf("sepolia: %v", cfg.RedistributionVersions)
	}
	if len(p.Contracts.RedistributionVersions) != 2 {
		t.Fatal("sepolia preset does not carry its list")
	}
	custom := chainprofile.ForNetworkID(7, 0)
	if len(custom.Contracts.RedistributionVersions) != 0 || len(custom.Contracts.StakingVersions) != 0 {
		t.Fatalf("custom carries lists: %v", custom.Contracts.RedistributionVersions)
	}
}

// TestSingleAddressReplacesVersionZero: a single redistribution address,
// as the flag or a file's address gives it, replaces version 0 only on
// chain 100, and the switch round and version 1 stay; on a custom chain
// it is a one-entry list; the node is told once with a notice (#947, the
// #945 spec, section 9). Mutation caught: treating a single address as a
// one-entry list.
func TestSingleAddressReplacesVersionZero(t *testing.T) {
	t.Parallel()
	override := common.HexToAddress("0x4000000000000000000000000000000000000004")
	p := chainprofile.Gnosis()
	p.Contracts.Redistribution = override
	cfg, _ := p.ChainConfig(100)
	if at(t, cfg, 329982) != override || at(t, cfg, 329983) != vNew || len(cfg.RedistributionVersions) != 2 {
		t.Fatalf("chain 100: %v", cfg.RedistributionVersions)
	}
	if config.Mainnet.RedistributionVersions[0].Address != vOld {
		t.Fatal("the compiled-in list was changed through the profile")
	}
	notices := p.VersionNotices(100)
	if len(notices) != 1 || !strings.Contains(notices[0].Msg, "replaces version 0") {
		t.Fatalf("notices %v", notices)
	}
	// the preset's own version 0 address is no override
	if n := chainprofile.Gnosis().VersionNotices(100); len(n) != 0 {
		t.Fatalf("notices without an override: %v", n)
	}

	custom := chainprofile.ForNetworkID(7, 0)
	custom.Contracts.Redistribution = override
	cfg, _ = custom.ChainConfig(4242)
	if len(cfg.RedistributionVersions) != 1 || cfg.RedistributionVersions[0].Address != override || cfg.RedistributionVersions[0].FromRound != 0 {
		t.Fatalf("custom chain: %v", cfg.RedistributionVersions)
	}
	if n := custom.VersionNotices(4242); len(n) != 0 {
		t.Fatalf("custom chain notices %v", n)
	}
}

// TestCustomProfileKeepsCompiledLists: a custom network-ID profile gets
// the compiled-in lists of a known chain and the unknown-chain list
// elsewhere; a mixed list fills its zero entry from the compiled-in one
// (#947). Mutation caught: letting an empty profile list replace the
// compiled-in one.
func TestCustomProfileKeepsCompiledLists(t *testing.T) {
	t.Parallel()
	custom := chainprofile.ForNetworkID(7, 0)
	cfg, _ := custom.ChainConfig(100)
	if at(t, cfg, 329982) != vOld || at(t, cfg, 329983) != vNew {
		t.Fatalf("chain 100: %v", cfg.RedistributionVersions)
	}
	cfg, _ = custom.ChainConfig(11155111)
	if at(t, cfg, 81022) != config.Testnet.RedistributionVersions[0].Address || at(t, cfg, 81023) != config.Testnet.RedistributionVersions[1].Address {
		t.Fatalf("chain 11155111: %v", cfg.RedistributionVersions)
	}
	cfg, _ = custom.ChainConfig(4242)
	if len(cfg.RedistributionVersions) != 1 || cfg.RedistributionVersions[0].Address != (common.Address{}) {
		t.Fatalf("unknown chain: %v", cfg.RedistributionVersions)
	}
	if len(cfg.StakingVersions) != 1 || cfg.StakingVersions[0].Address != (common.Address{}) {
		t.Fatalf("unknown chain staking: %v", cfg.StakingVersions)
	}

	mixed := chainprofile.Gnosis()
	mixed.Contracts.Redistribution = common.Address{}
	mixed.Contracts.RedistributionVersions = []config.ContractVersion{
		{ABI: config.Mainnet.RedistributionVersions[0].ABI},
		config.Mainnet.RedistributionVersions[1],
	}
	cfg, _ = mixed.ChainConfig(100)
	if at(t, cfg, 0) != vOld || at(t, cfg, 329983) != vNew {
		t.Fatalf("mixed list: %v", cfg.RedistributionVersions)
	}
}

// TestBaseOnOtherChainDropsInheritedLists: a file with a base preset and
// its own chain-id does not inherit the preset's lists: on an unknown
// chain a single address is a one-entry list, on chain 100 the mainnet
// list applies with its switch round (#947, R17). Mutation caught:
// inheriting the base lists regardless of the chain ID.
func TestBaseOnOtherChainDropsInheritedLists(t *testing.T) {
	t.Parallel()
	own := "0x5000000000000000000000000000000000000005"
	res, _ := load(t, writeFile(t, "base: sepolia\nchain-id: 4242\ncontracts:\n  redistribution: {address: \""+own+"\"}\n"), 10, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(4242)
	if len(cfg.RedistributionVersions) != 1 || cfg.RedistributionVersions[0].Address != common.HexToAddress(own) {
		t.Fatalf("chain 4242: %v", cfg.RedistributionVersions)
	}

	res, _ = load(t, writeFile(t, "base: sepolia\nchain-id: 100\ncontracts:\n  redistribution: {address: \""+vOld.Hex()+"\"}\n"), 10, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	cfg, _ = res.Profile.ChainConfig(100)
	if len(cfg.RedistributionVersions) != 2 || at(t, cfg, 329982) != vOld || at(t, cfg, 329983) != vNew {
		t.Fatalf("chain 100: %v", cfg.RedistributionVersions)
	}
}
