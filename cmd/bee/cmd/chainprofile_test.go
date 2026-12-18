// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	chaincfg "github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// startConfig builds the start command's configuration from a config file
// body and command-line arguments, wired as a real start is.
func startConfig(t *testing.T, cfgBody string, args ...string) *viper.Viper {
	t.Helper()

	c := &command{homeDir: t.TempDir()}
	if cfgBody != "" {
		p := filepath.Join(t.TempDir(), "bee.yaml")
		if err := os.WriteFile(p, []byte(cfgBody), 0o600); err != nil {
			t.Fatal(err)
		}
		c.cfgFile = p
	}
	cmd := &cobra.Command{Use: "start"}
	c.setAllFlags(cmd)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := c.initConfig(); err != nil {
		t.Fatal(err)
	}
	if err := c.config.BindPFlags(cmd.Flags()); err != nil {
		t.Fatal(err)
	}
	c.bindBlockchainRpcConfig(cmd)
	return c.config
}

// resolvedChain is every chain value the node takes from its configuration.
// The unchanged-behaviour test compares it between origin/main's derivation
// and the chain profile's.
type resolvedChain struct {
	ExpectedChainID   int64
	BlockTime         time.Duration
	BlockTimeSet      bool
	DriftTolerance    float64
	ConfirmationDepth uint64
	LogPageMax        uint64
	LogPageMin        uint64
	BlockSyncInterval uint64
	MinimumGasTipCap  uint64
	GasLimitFallback  uint64
	Endpoints         []string
	// UsesSnapshot is whether the embedded postage snapshot can be used:
	// useEmbeddedSnapshot needs network ID 1 and no skip.
	UsesSnapshot bool

	PostageStamp      common.Address
	PostageStartBlock uint64
	NoPostageAddress  bool // the node refuses: no known postage stamp address
	Redistribution    common.Address
	Staking           common.Address
	BzzToken          common.Address
	SwapFactory       common.Address
	SwapPriceOracle   common.Address
	// the ABIs as hashes, so a difference prints readably
	StakingABI         [32]byte
	PostageStampABI    [32]byte
	RedistributionABI  [32]byte
	NativeTokenSymbol  string
	SwarmTokenSymbol   string
	ChequebookHashes   [][32]byte
	KnownChainInConfig bool
}

// mainNetworkConfig is getConfigByNetworkID as it is on origin/main at
// df11b9a8a (cmd/bee/cmd/start.go:580-600), copied verbatim apart from its
// name, as the oracle for what a node without a profile must keep doing.
func mainNetworkConfig(networkID uint64, defaultBlockTimeInSeconds uint64) (blockTime time.Duration, chainID int64) {
	blockTime = time.Duration(defaultBlockTimeInSeconds) * time.Second
	switch networkID {
	case chaincfg.Mainnet.NetworkID:
		blockTime = 5 * time.Second
		chainID = chaincfg.Mainnet.ChainID
	case 5: // Staging.
		chainID = chaincfg.Testnet.ChainID
	case chaincfg.Testnet.NetworkID:
		blockTime = 12 * time.Second
		chainID = chaincfg.Testnet.ChainID
	default: // Will use the value provided by the chain.
		chainID = -1
	}
	return blockTime, chainID
}

// mainResolve derives the chain values as origin/main at df11b9a8a does:
// cmd/bee/cmd/start.go:247-258 and the node.Options it fills, then
// pkg/node/node.go:795-801, 915-920, 1120-1132, 1631-1637 and the swap
// factory and price oracle set-up in pkg/node/chain.go.
func mainResolve(v *viper.Viper, networkID uint64, endpointChainID int64) resolvedChain {
	blockTimeFlag := v.GetUint64(optionNameBlockTime)
	blockTime, chainID := mainNetworkConfig(networkID, blockTimeFlag)
	if v.IsSet(optionNameBlockTime) && blockTimeFlag != 0 {
		blockTime = time.Duration(blockTimeFlag) * time.Second
	}

	cfg, known := chaincfg.GetByChainID(endpointChainID)
	r := resolvedChain{
		ExpectedChainID:   chainID,
		BlockTime:         blockTime,
		BlockTimeSet:      v.IsSet(optionNameBlockTime) && blockTimeFlag != 0,
		DriftTolerance:    0.2,
		ConfirmationDepth: v.GetUint64(optionNamePostageConfirmationDepth),
		LogPageMax:        v.GetUint64(optionNamePostageSyncBlockRange),
		LogPageMin:        100,
		BlockSyncInterval: v.GetUint64(optionNameBlockSyncInterval),
		MinimumGasTipCap:  v.GetUint64(optionNameMinimumGasTipCap),
		GasLimitFallback:  v.GetUint64(optionNameGasLimitFallback),
		Endpoints:         nonEmpty(rpcEndpoints(v)),
		UsesSnapshot:      !v.GetBool(optionSkipPostageSnapshot) && networkID == 1,

		Redistribution:     cfg.RedistributionVersions[0].Address,
		Staking:            cfg.StakingVersions[0].Address,
		BzzToken:           cfg.TokenContractAddress,
		StakingABI:         sha256.Sum256([]byte(cfg.StakingVersions[0].ABI)),
		PostageStampABI:    sha256.Sum256([]byte(cfg.PostageStampABI)),
		RedistributionABI:  sha256.Sum256([]byte(cfg.RedistributionVersions[0].ABI)),
		NativeTokenSymbol:  cfg.NativeTokenSymbol,
		SwarmTokenSymbol:   cfg.SwarmTokenSymbol,
		ChequebookHashes:   cfg.AcceptedChequebookBytecodeHashes,
		KnownChainInConfig: known,
	}
	if a := v.GetString(optionNameRedistributionAddress); a != "" {
		r.Redistribution = common.HexToAddress(a)
	}
	if a := v.GetString(optionNameStakingAddress); a != "" {
		r.Staking = common.HexToAddress(a)
	}
	if a := v.GetString(optionNameBzzTokenAddress); a != "" {
		r.BzzToken = common.HexToAddress(a)
	}
	r.PostageStamp, r.PostageStartBlock = cfg.PostageStampAddress, cfg.PostageStampStartBlock
	if a := v.GetString(optionNamePostageContractAddress); a != "" {
		r.PostageStamp = common.HexToAddress(a)
		r.PostageStartBlock = v.GetUint64(optionNamePostageContractStartBlock)
	} else if !known {
		r.NoPostageAddress = true
		r.PostageStamp, r.PostageStartBlock = common.Address{}, 0
	}
	r.SwapFactory = swapEffective(v.GetString(optionNameSwapFactoryAddress), known, cfg.CurrentFactoryAddress)
	r.SwapPriceOracle = swapEffective(v.GetString(optionNamePriceOracleAddress), known, cfg.SwapPriceOracleAddress)
	return r
}

// swapEffective is the address the swap set-up ends up with for a setting:
// InitChequebookFactory and InitSwap take the setting when it is not empty,
// and otherwise the chain's known address.
func swapEffective(setting string, known bool, knownAddr common.Address) common.Address {
	if setting != "" {
		return common.HexToAddress(setting)
	}
	if known {
		return knownAddr
	}
	return common.Address{}
}

// profileResolve derives the same values through the chain profile, as
// buildBeeNode and NewBee now do: the node options applyChainProfile sets,
// and the chain configuration NewBee takes from the profile.
func profileResolve(t *testing.T, v *viper.Viper, networkID uint64, endpointChainID int64) resolvedChain {
	t.Helper()
	res := resolveChainProfile(v, log.Noop, networkID)
	if res.Pending != nil {
		t.Fatalf("pending refusal: %v", res.Pending)
	}
	var o node.Options
	applyChainProfile(&o, res)
	p := *o.ChainProfile
	cfg, known := p.ChainConfig(endpointChainID)
	_, cfgKnown := chaincfg.GetByChainID(endpointChainID)
	r := resolvedChain{
		ExpectedChainID:   o.ChainID,
		BlockTime:         o.BlockTime,
		BlockTimeSet:      o.BlockTimeSet,
		DriftTolerance:    p.BlockTime.DriftWarning,
		ConfirmationDepth: o.PostageConfirmationDepth,
		LogPageMax:        o.PostageSyncBlockRange,
		LogPageMin:        p.Postage.LogPageMin,
		BlockSyncInterval: o.BlockSyncInterval,
		MinimumGasTipCap:  o.MinimumGasTipCap,
		GasLimitFallback:  o.GasLimitFallback,
		Endpoints:         nonEmpty(o.BlockchainRpcEndpoints),
		UsesSnapshot:      !o.SkipPostageSnapshot && networkID == 1,

		PostageStamp:       cfg.PostageStampAddress,
		PostageStartBlock:  cfg.PostageStampStartBlock,
		NoPostageAddress:   cfg.PostageStampAddress == (common.Address{}),
		Redistribution:     cfg.RedistributionVersions[0].Address,
		Staking:            cfg.StakingVersions[0].Address,
		BzzToken:           cfg.TokenContractAddress,
		StakingABI:         sha256.Sum256([]byte(cfg.StakingVersions[0].ABI)),
		PostageStampABI:    sha256.Sum256([]byte(cfg.PostageStampABI)),
		RedistributionABI:  sha256.Sum256([]byte(cfg.RedistributionVersions[0].ABI)),
		NativeTokenSymbol:  cfg.NativeTokenSymbol,
		SwarmTokenSymbol:   cfg.SwarmTokenSymbol,
		ChequebookHashes:   cfg.AcceptedChequebookBytecodeHashes,
		KnownChainInConfig: known && cfgKnown,
	}
	setting := func(flag string, addr common.Address, pick func(chaincfg.ChainConfig) common.Address) common.Address {
		// the same rule as pkg/node's swapAddressSetting
		if flag != "" {
			return common.HexToAddress(flag)
		}
		known, found := chaincfg.GetByChainID(endpointChainID)
		if addr == (common.Address{}) || (found && addr == pick(known)) {
			return swapEffective("", found, pick(known))
		}
		return addr
	}
	r.SwapFactory = setting(v.GetString(optionNameSwapFactoryAddress), cfg.CurrentFactoryAddress, func(c chaincfg.ChainConfig) common.Address { return c.CurrentFactoryAddress })
	r.SwapPriceOracle = setting(v.GetString(optionNamePriceOracleAddress), cfg.SwapPriceOracleAddress, func(c chaincfg.ChainConfig) common.Address { return c.SwapPriceOracleAddress })
	return r
}

// TestNoProfileKeepsTodaysChainConfiguration is the unchanged-behaviour
// test of spec section "Tests": with no chain profile, every network ID
// against every endpoint chain resolves to the configuration origin/main
// derives, with and without the settings that override profile keys.
func TestNoProfileKeepsTodaysChainConfiguration(t *testing.T) {
	t.Parallel()

	overrides := []string{
		"--postage-confirmation-depth=9",
		"--postage-sync-block-range=700",
		"--block-sync-interval=3",
		"--minimum-gas-tip-cap=11",
		"--gas-limit-fallback=600000",
		"--skip-postage-snapshot=true",
		"--blockchain-rpc-endpoint=http://198.51.100.7:8545",
		"--blockchain-rpc-endpoint=http://198.51.100.8:8545",
		"--redistribution-address=0x4000000000000000000000000000000000000001",
		"--staking-address=0x4000000000000000000000000000000000000002",
		"--bzz-token-address=0x4000000000000000000000000000000000000003",
		"--postage-stamp-address=0x4000000000000000000000000000000000000004",
		"--postage-stamp-start-block=1234",
		"--swap-factory-address=0x4000000000000000000000000000000000000005",
		"--price-oracle-address=0x4000000000000000000000000000000000000006",
	}

	type network struct {
		id     uint64
		chains []int64
	}
	networks := []network{
		{1, []int64{100}},
		{10, []int64{11155111}},
		{5, []int64{11155111}},
		{4242, []int64{11155111, 100, 77777}},
	}
	blockTimes := [][]string{nil, {"--block-time=0"}, {"--block-time="}, {"--block-time=5"}, {"--block-time=3"}}

	for _, n := range networks {
		for _, chain := range n.chains {
			for _, bt := range blockTimes {
				for _, withOverrides := range []bool{false, true} {
					args := append([]string{fmt.Sprintf("--network-id=%d", n.id)}, bt...)
					if withOverrides {
						args = append(args, overrides...)
					}
					name := fmt.Sprintf("network %d chain %d %s overrides %v", n.id, chain, strings.Join(bt, ""), withOverrides)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						v := startConfig(t, "", args...)
						want := mainResolve(v, n.id, chain)
						got := profileResolve(t, v, n.id, chain)
						reportDiff(t, got, want)
					})
				}
			}
		}
	}

	// network ID 4242 with no block-time keeps the flag's 5 s fallback
	v := startConfig(t, "", "--network-id=4242")
	if got := profileResolve(t, v, 4242, 77777); got.BlockTime != 5*time.Second || got.BlockTimeSet {
		t.Errorf("network 4242 fallback %v explicit %v, want 5s not explicit", got.BlockTime, got.BlockTimeSet)
	}
}

// TestBlockTimeSettingForms checks that the forms existing configurations
// use keep working, in the config file, the environment and the flag.
func TestBlockTimeSettingForms(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, env string
		args           []string
		want           time.Duration
		explicit       bool
	}{
		{"yaml number", "block-time: 3\n", "", nil, 3 * time.Second, true},
		{"yaml quoted", "block-time: \"3\"\n", "", nil, 3 * time.Second, true},
		{"yaml duration", "block-time: 250ms\n", "", nil, 250 * time.Millisecond, true},
		{"environment", "", "3", nil, 3 * time.Second, true},
		{"flag duration", "", "", []string{"--block-time=2s"}, 2 * time.Second, true},
		{"unset", "", "", nil, 5 * time.Second, false},
		{"yaml empty", "block-time: \"\"\n", "", nil, 5 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv("BEE_BLOCK_TIME", tc.env)
			}
			v := startConfig(t, tc.cfg, append([]string{"--network-id=1"}, tc.args...)...)
			res := resolveChainProfile(v, log.Noop, 1)
			if res.Pending != nil {
				t.Fatalf("pending: %v", res.Pending)
			}
			if bt := res.Profile.BlockTime; bt.Fallback != tc.want || bt.Explicit != tc.explicit {
				t.Errorf("block time %v explicit %v, want %v %v", bt.Fallback, bt.Explicit, tc.want, tc.explicit)
			}
		})
	}
}

// TestChainProfileSetting checks that chain-profile selects a preset or a
// file, and that a broken file becomes a pending refusal, not an error.
func TestChainProfileSetting(t *testing.T) {
	t.Parallel()

	v := startConfig(t, "chain-profile: gnosis-eez\n", "--network-id=1")
	res := resolveChainProfile(v, log.Noop, 1)
	if res.Pending != nil || res.Profile.Name != chainprofile.PresetGnosisEEZ || res.Profile.Source != chainprofile.SourcePreset {
		t.Errorf("preset: %v %s %s", res.Pending, res.Profile.Name, res.Profile.Source)
	}

	p := filepath.Join(t.TempDir(), "profile.yaml")
	if err := os.WriteFile(p, []byte("base: gnosis\nbogus: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v = startConfig(t, "", "--network-id=1", "--chain-profile="+p)
	res = resolveChainProfile(v, log.Noop, 1)
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "bogus") {
		t.Errorf("broken file: pending %v", res.Pending)
	}
	if res.Profile.Name != chainprofile.PresetGnosis || res.Profile.Source != chainprofile.SourceNetworkID {
		t.Errorf("broken file: profile %s %s, want the network-ID gnosis", res.Profile.Name, res.Profile.Source)
	}
}

// reportDiff fails the test for each field in which got differs from want.
func reportDiff(t *testing.T, got, want resolvedChain) {
	t.Helper()
	gv, wv := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := 0; i < gv.NumField(); i++ {
		if !reflect.DeepEqual(gv.Field(i).Interface(), wv.Field(i).Interface()) {
			t.Errorf("%s differs from origin/main: got %v, want %v", gv.Type().Field(i).Name, gv.Field(i).Interface(), wv.Field(i).Interface())
		}
	}
}

// nonEmpty treats an empty list as no list: the node only reads its length.
func nonEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// TestRedistributionAddressRefusalReachesTheNode checks that a malformed
// redistribution-address reaches the node options as a refusal for the
// storage incentives only.
func TestRedistributionAddressRefusalReachesTheNode(t *testing.T) {
	t.Parallel()

	v := startConfig(t, "", "--network-id=1", "--redistribution-address=0x12")
	var o node.Options
	applyChainProfile(&o, resolveChainProfile(v, log.Noop, 1))
	if o.ChainProfileRefusal != nil {
		t.Errorf("refusal for every node: %v", o.ChainProfileRefusal)
	}
	if o.ChainProfileLotteryRefusal == nil || !strings.Contains(o.ChainProfileLotteryRefusal.Error(), "malformed redistribution contract address") {
		t.Errorf("lottery refusal %v", o.ChainProfileLotteryRefusal)
	}
}

// TestRoundSettings: redistribution-blocks-per-round and
// storage-incentives-phase-check-blocks reach the chain profile from a
// flag and from a config file, and leave the profile's values when not set
// (#903).
func TestRoundSettings(t *testing.T) {
	t.Parallel()

	resolve := func(t *testing.T, cfg string, args ...string) chainprofile.StorageIncentives {
		t.Helper()
		res := resolveChainProfile(startConfig(t, cfg, args...), log.Noop, 1)
		if res.Pending != nil {
			t.Fatalf("refused: %v", res.Pending)
		}
		return res.Profile.StorageIncentives
	}

	if si := resolve(t, ""); si.BlocksPerRound != 152 || si.Auto || si.PhaseCheckBlocks != 5 {
		t.Errorf("not set: %+v", si)
	}
	if si := resolve(t, "", "--redistribution-blocks-per-round", "76", "--storage-incentives-phase-check-blocks", "1"); si.BlocksPerRound != 76 || si.PhaseCheckBlocks != 1 {
		t.Errorf("flags: %+v", si)
	}
	if si := resolve(t, "redistribution-blocks-per-round: auto\nstorage-incentives-phase-check-blocks: 3\n"); !si.Auto || si.PhaseCheckBlocks != 3 {
		t.Errorf("config file: %+v", si)
	}
	if si := resolve(t, "redistribution-blocks-per-round: 380\n"); si.BlocksPerRound != 380 || si.Auto {
		t.Errorf("a number in the config file: %+v", si)
	}
}
