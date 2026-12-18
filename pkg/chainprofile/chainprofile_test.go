// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/postage/listener"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/failover"
)

func testLogger(buf *bytes.Buffer) log.Logger {
	return log.NewLogger("test", log.WithSink(buf), log.WithVerbosity(log.VerbosityInfo))
}

// TestGnosisAndSepoliaAreTodaysValues checks that the two presets a node
// without a profile loads are, field by field, the values a node used
// before profiles: pkg/config's chain configuration and the constants
// compiled into the packages that read them.
func TestGnosisAndSepoliaAreTodaysValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		p         chainprofile.Profile
		cfg       config.ChainConfig
		blockTime time.Duration
	}{
		{"gnosis", chainprofile.Gnosis(), config.Mainnet, 5 * time.Second},
		{"sepolia", chainprofile.Sepolia(), config.Testnet, 12 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := tc.p
			if p.Name != tc.name || p.Status != chainprofile.StatusAccepted {
				t.Errorf("name %q status %q", p.Name, p.Status)
			}
			if p.ChainID != tc.cfg.ChainID {
				t.Errorf("chain id %d, want %d", p.ChainID, tc.cfg.ChainID)
			}
			if p.BlockTime.Fallback != tc.blockTime || p.BlockTime.Explicit {
				t.Errorf("block time %v explicit %v, want %v not explicit", p.BlockTime.Fallback, p.BlockTime.Explicit, tc.blockTime)
			}
			if p.BlockTime.DriftWarning != 0.2 || p.BlockTime.RefuseFactor != 0 {
				t.Errorf("drift warning %v refuse factor %v", p.BlockTime.DriftWarning, p.BlockTime.RefuseFactor)
			}
			c := p.Contracts
			if c.PostageStamp != tc.cfg.PostageStampAddress || c.PostageStampDeployBlock != tc.cfg.PostageStampStartBlock ||
				c.Redistribution != tc.cfg.RedistributionVersions[0].Address || c.Staking != tc.cfg.StakingVersions[0].Address ||
				c.SwapFactory != tc.cfg.CurrentFactoryAddress || c.SwapPriceOracle != tc.cfg.SwapPriceOracleAddress ||
				!reflect.DeepEqual(c.ChequebookBytecodeHashes, tc.cfg.AcceptedChequebookBytecodeHashes) ||
				c.ABI != chainprofile.ABIV094 || c.StoragePriceOracle != nil || len(c.BytecodeHashes) != 0 {
				t.Errorf("contracts %+v differ from %+v", c, tc.cfg)
			}
			if p.Tokens.SwarmAddress != tc.cfg.TokenContractAddress || p.Tokens.NativeSymbol != tc.cfg.NativeTokenSymbol ||
				p.Tokens.SwarmSymbol != tc.cfg.SwarmTokenSymbol || p.Tokens.SwarmDecimals != 16 {
				t.Errorf("tokens %+v", p.Tokens)
			}
			si := p.StorageIncentives
			if si.BlocksPerRound != 152 || si.Auto || si.PhaseCheckBlocks != 5 || si.CancelAtRemainingBlocks != 20 {
				t.Errorf("storage incentives %+v", si)
			}
			if p.Postage.ConfirmationDepth != listener.DefaultConfirmationDepth || p.Postage.LogPageMax != listener.DefaultBlockPage ||
				p.Postage.LogPageMin != 100 || p.Postage.BatchUsableBlocks != 10 {
				t.Errorf("postage %+v", p.Postage)
			}
			if p.RPC.MaxBlockLag != failover.DefaultMaxBlockLag || p.RPC.BlockSyncInterval != 10 || len(p.RPC.Endpoints) != 0 {
				t.Errorf("rpc %+v", p.RPC)
			}
			if p.Transactions.CancellationDepth != 12 || p.Transactions.MonitorPoll != "configured" || p.Transactions.DebugGasLimit != transaction.DefaultGasLimit {
				t.Errorf("transactions %+v", p.Transactions)
			}
			if p.Fees.MinimumTip != 0 || p.Fees.GasFallback != transaction.FallbackGasLimit {
				t.Errorf("fees %+v", p.Fees)
			}
			if p.BlockProduction != "regular" || p.BlockNumber != "own-chain" || p.Randomness != "beacon" || p.L1DataFee != "none" {
				t.Errorf("chain-bound keys %q %q %q %q", p.BlockProduction, p.BlockNumber, p.Randomness, p.L1DataFee)
			}
			// The chain configuration the node derives on its own chain is
			// exactly pkg/config's.
			got, known := p.ChainConfig(tc.cfg.ChainID)
			if !known || !reflect.DeepEqual(got, tc.cfg) {
				t.Errorf("chain config\n got %+v\nwant %+v", got, tc.cfg)
			}
		})
	}
}

// TestPresetsDoNotShareSlices guards against a preset handing out
// pkg/config's slice, which a caller could then change.
func TestPresetsDoNotShareSlices(t *testing.T) {
	t.Parallel()
	p := chainprofile.Gnosis()
	p.Contracts.ChequebookBytecodeHashes[0][0] ^= 0xff
	if reflect.DeepEqual(p.Contracts.ChequebookBytecodeHashes, config.Mainnet.AcceptedChequebookBytecodeHashes) {
		t.Fatal("gnosis preset shares pkg/config's chequebook hashes")
	}
	cfg, _ := chainprofile.Gnosis().ChainConfig(100)
	cfg.AcceptedChequebookBytecodeHashes[0][0] ^= 0xff
	if reflect.DeepEqual(cfg.AcceptedChequebookBytecodeHashes, config.Mainnet.AcceptedChequebookBytecodeHashes) {
		t.Fatal("ChainConfig shares pkg/config's chequebook hashes")
	}
}

// TestOtherPresets checks the values of spec section 8.4 that differ from
// gnosis.
func TestOtherPresets(t *testing.T) {
	t.Parallel()

	eez := chainprofile.GnosisEEZ()
	g := chainprofile.Gnosis()
	if eez.Name != "gnosis-eez" || eez.Status != "proposed" || eez.ChainID != 100 ||
		eez.BlockTime.Fallback != 2*time.Second || eez.BlockTime.RefuseFactor != 2 ||
		!reflect.DeepEqual(eez.Contracts, g.Contracts) || eez.StorageIncentives.BlocksPerRound != 152 ||
		eez.StorageIncentives.PhaseCheckBlocks != 1 || eez.StorageIncentives.CancelAtRemainingBlocks != 20 ||
		eez.Postage.Snapshot != "embedded" || eez.Postage.ConfirmationDepth != 6 || eez.Postage.BatchUsableBlocks != 25 ||
		eez.RPC.MaxBlockLag != 20 || eez.Transactions.CancellationDepth != 30 || eez.Transactions.MonitorPoll != "measured" ||
		eez.Randomness != "sequencer" || !reflect.DeepEqual(eez.Tokens, g.Tokens) {
		t.Errorf("gnosis-eez %+v", eez)
	}

	eth := chainprofile.Ethereum()
	if eth.Name != "ethereum" || eth.Status != "proposed" || eth.ChainID != 1 ||
		eth.BlockTime.Fallback != 12*time.Second || eth.BlockTime.RefuseFactor != 2 ||
		eth.Contracts.PostageStamp != (common.Address{}) || eth.Contracts.Redistribution != (common.Address{}) ||
		eth.Contracts.Staking != (common.Address{}) || len(eth.Contracts.ChequebookBytecodeHashes) != 0 ||
		!eth.StorageIncentives.Auto || eth.StorageIncentives.PhaseCheckBlocks != 1 ||
		eth.Tokens.NativeSymbol != "ETH" || eth.Tokens.SwarmAddress != common.HexToAddress("0x19062190b1925b5b6689d7073fdfc8c2976ef8cb") ||
		eth.Tokens.NativeFundingHint != "" || eth.Postage.Snapshot != "off" || eth.Postage.ConfirmationDepth != 4 ||
		eth.Postage.BatchUsableBlocks != 5 || eth.RPC.MaxBlockLag != 4 || eth.Transactions.CancellationDepth != 6 ||
		eth.Transactions.MonitorPoll != "measured" || eth.Randomness != "beacon" {
		t.Errorf("ethereum %+v", eth)
	}

	sep := chainprofile.Sepolia()
	if sep.Postage.Snapshot != "off" || sep.Tokens.NativeFundingHint == "" {
		t.Errorf("sepolia %+v", sep)
	}

	for _, name := range chainprofile.Presets() {
		if _, ok := chainprofile.Preset(name); !ok {
			t.Errorf("preset %q not found", name)
		}
	}
	if _, ok := chainprofile.Preset("custom"); ok {
		t.Error("custom is not a preset")
	}
}

// TestForNetworkID checks the selection of spec section 2 when
// chain-profile is not set.
func TestForNetworkID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		networkID uint64
		name      string
		chainID   int64
		blockTime time.Duration
	}{
		{1, "gnosis", 100, 5 * time.Second},
		{10, "sepolia", 11155111, 12 * time.Second},
		{5, "sepolia", 11155111, 7 * time.Second},
		{4242, "custom", chainprofile.FromEndpoint, 7 * time.Second},
	} {
		p := chainprofile.ForNetworkID(tc.networkID, 7*time.Second)
		if p.Name != tc.name || p.ChainID != tc.chainID || p.BlockTime.Fallback != tc.blockTime || p.Source != chainprofile.SourceNetworkID {
			t.Errorf("network %d: got %s chain %d block time %v source %s", tc.networkID, p.Name, p.ChainID, p.BlockTime.Fallback, p.Source)
		}
	}
}

// TestCustomTakesTheEndpointChain checks that the custom profile takes, on
// chains 100 and 11155111, exactly what config.GetByChainID returns, and
// the v0.9.4 fallback on any other.
func TestCustomTakesTheEndpointChain(t *testing.T) {
	t.Parallel()

	p := chainprofile.ForNetworkID(4242, 5*time.Second)
	for _, chainID := range []int64{100, 11155111, 77777} {
		want, wantKnown := config.GetByChainID(chainID)
		got, known := p.ChainConfig(chainID)
		if known != wantKnown || !reflect.DeepEqual(got, want) {
			t.Errorf("chain %d:\n got %+v\nwant %+v", chainID, got, want)
		}
	}
}

func TestParseBlockTime(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in      string
		want    time.Duration
		parseOK bool
		rangeOK bool
	}{
		{"5", 5 * time.Second, true, true},
		{" 5 ", 5 * time.Second, true, true},
		{"5s", 5 * time.Second, true, true},
		{"250ms", 250 * time.Millisecond, true, true},
		{"0.25", 250 * time.Millisecond, true, true},
		{"100ms", 100 * time.Millisecond, true, true},
		{"30s", 30 * time.Second, true, true},
		{"0", 0, true, true},
		{"50ms", 50 * time.Millisecond, true, false},
		{"31s", 31 * time.Second, true, false},
		{"2m", 2 * time.Minute, true, false},
		{"-1", 0, false, false},
		{"abc", 0, false, false},
		{"", 0, true, true}, // not set, as an empty number setting was
		{"  ", 0, true, true},
		{"0s", 0, true, true},
		{"0.0ms", 0, true, true},
		{"0.0", 0, true, true},
		{"NaN", 0, false, false},
		{"nan", 0, false, false},
		{"Inf", 0, false, false},
		{"+Inf", 0, false, false},
		{"-Inf", 0, false, false},
		{"1e-12", 0, false, false},
		{"0.0000000001s", 0, false, false},
		{"1e30", 0, false, false},
		{"1e-3", time.Millisecond, true, false},
		{"99ms", 99 * time.Millisecond, true, false},
	} {
		d, err := chainprofile.ParseBlockTime(tc.in)
		if (err == nil) != tc.parseOK {
			t.Errorf("%q: parse error %v", tc.in, err)
			continue
		}
		if !tc.parseOK {
			continue
		}
		if d != tc.want {
			t.Errorf("%q: got %v want %v", tc.in, d, tc.want)
		}
		if (chainprofile.CheckBlockTimeRange(d) == nil) != tc.rangeOK {
			t.Errorf("%q: range check %v", tc.in, chainprofile.CheckBlockTimeRange(d))
		}
	}
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chain.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func load(t *testing.T, setting string, networkID uint64, f chainprofile.Flags) (chainprofile.Result, string) {
	t.Helper()
	var buf bytes.Buffer
	if f.BlockTimeValue == "" {
		f.BlockTimeValue = "5"
	}
	res := chainprofile.Load(testLogger(&buf), chainprofile.Options{Setting: setting, NetworkID: networkID, Flags: f})
	return res, buf.String()
}

const fullFile = `
name: local
chain-id: 12345
block-time:
  fallback: 250ms
randomness: beacon
contracts:
  postage-stamp: {address: "0x1000000000000000000000000000000000000001", deploy-block: 7}
  redistribution: {address: "0x1000000000000000000000000000000000000002"}
  staking: {address: "0x1000000000000000000000000000000000000003"}
  chequebook-bytecode-hashes: ["0x1111111111111111111111111111111111111111111111111111111111111111"]
tokens:
  swarm: {address: "0x1000000000000000000000000000000000000004"}
postage:
  snapshot: off
  log-page-min: 50
`

func TestFileWithoutBase(t *testing.T) {
	t.Parallel()

	res, _ := load(t, writeFile(t, fullFile), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("pending refusal: %v", res.Pending)
	}
	p := res.Profile
	if p.Name != "local" || p.Source != chainprofile.SourceFile || p.ChainID != 12345 ||
		p.BlockTime.Fallback != 250*time.Millisecond || p.BlockTime.Explicit ||
		p.Contracts.PostageStamp != common.HexToAddress("0x1000000000000000000000000000000000000001") ||
		p.Contracts.PostageStampDeployBlock != 7 || p.Postage.Snapshot != "off" || p.Postage.LogPageMin != 50 {
		t.Errorf("profile %+v", p)
	}
	// The defaults of spec section 2 for a file without base.
	if p.Contracts.ABI != "v0.9.4" || p.Contracts.SwapFactory != (common.Address{}) ||
		p.BlockNumber != "own-chain" || p.BlockProduction != "regular" || p.L1DataFee != "none" ||
		p.Tokens.NativeSymbol != "ETH" || p.Tokens.SwarmSymbol != "sBZZ" || p.Tokens.SwarmDecimals != 16 ||
		p.Tokens.NativeFundingHint != "" || p.StorageIncentives.BlocksPerRound != 152 || p.Postage.ConfirmationDepth != 4 {
		t.Errorf("defaults %+v", p)
	}
	cfg, _ := p.ChainConfig(12345)
	if len(cfg.AcceptedChequebookBytecodeHashes) != 1 || cfg.AcceptedChequebookBytecodeHashes[0][0] != 0x11 {
		t.Errorf("chequebook hashes on another chain: %x", cfg.AcceptedChequebookBytecodeHashes)
	}
}

// TestFileWithBasePostageAddressAndBlock checks that a file with base may
// set the postage stamp contract with its deploy block.
func TestFileWithBasePostageAddressAndBlock(t *testing.T) {
	t.Parallel()

	res, _ := load(t, writeFile(t, "base: gnosis\ncontracts:\n  postage-stamp: {address: \"0x1000000000000000000000000000000000000001\", deploy-block: 9}\n"), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("pending %v", res.Pending)
	}
	if c := res.Profile.Contracts; c.PostageStamp != common.HexToAddress("0x1000000000000000000000000000000000000001") || c.PostageStampDeployBlock != 9 {
		t.Errorf("postage stamp %s at %d", c.PostageStamp, c.PostageStampDeployBlock)
	}
}

func TestFileWithBase(t *testing.T) {
	t.Parallel()

	res, _ := load(t, writeFile(t, "base: gnosis\npostage:\n  confirmation-depth: 8\n"), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("pending refusal: %v", res.Pending)
	}
	want := chainprofile.Gnosis()
	want.Source = chainprofile.SourceFile
	want.Postage.ConfirmationDepth = 8
	if !reflect.DeepEqual(res.Profile, want) {
		t.Errorf("got %+v\nwant %+v", res.Profile, want)
	}
}

// TestFileRefusals checks that every problem in a file becomes a pending
// refusal, and that the node then runs the profile its network ID selects.
func TestFileRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body, want string
	}{
		{"unknown key", "base: gnosis\npostage:\n  confirmaton-depth: 8\n", "confirmaton-depth"},
		{"network id", "base: gnosis\nnetwork-id: 1\n", "network-id is not a profile key"},
		{"unknown base", "base: optimism\n", "unknown preset"},
		{"missing required", "chain-id: 12345\n", "contracts.postage-stamp.address"},
		{"chequebook on gnosis", "base: gnosis\ncontracts:\n  chequebook-bytecode-hashes: [\"1111111111111111111111111111111111111111111111111111111111111111\"]\n", "cannot be set on chain 100"},
		{"chequebook on sepolia", "base: sepolia\ncontracts:\n  chequebook-bytecode-hashes: []\n", "cannot be set on chain 11155111"},
		{"malformed address", "base: gnosis\ncontracts:\n  staking: {address: \"0x12\"}\n", "contracts.staking.address"},
		{"parent chain", "base: gnosis\nblock-number: parent-chain\n", "parent-chain is refused"},
		{"randomness", "base: gnosis\nrandomness: dice\n", "randomness"},
		{"block production", "base: gnosis\nblock-production: lazy\n", "block-production"},
		{"l1 data fee", "base: gnosis\nl1-data-fee: arbitrum\n", "l1-data-fee"},
		{"status", "base: gnosis\nstatus: final\n", "status"},
		{"snapshot", "base: gnosis\npostage:\n  snapshot: false\n", "postage.snapshot"},
		{"abi directory", "base: gnosis\ncontracts:\n  abi: /etc/abi\n", "#904"},
		{"confirmation depth", "base: gnosis\npostage:\n  confirmation-depth: 65\n", "confirmation-depth 65"},
		{"block time", "base: gnosis\nblock-time:\n  fallback: 50ms\n", "outside the accepted range"},
		{"not yaml", "base: [gnosis\n", "parse"},
		{"postage address without deploy block", "base: gnosis\ncontracts:\n  postage-stamp: {address: \"0x1000000000000000000000000000000000000001\"}\n", "deploy-block: required when"},
		{"drift warning zero", "base: gnosis\nblock-time:\n  drift-warning: 0%\n", "drift-warning"},
		{"refuse factor negative", "base: gnosis\nblock-time:\n  refuse-factor: -1\n", "refuse-factor -1"},
		{"refuse factor one", "base: gnosis\nblock-time:\n  refuse-factor: 1\n", "refuse-factor 1"},
		{"refuse factor half", "base: gnosis\nblock-time:\n  refuse-factor: 0.5\n", "refuse-factor 0.5"},
		{"bytecode hash name", "base: gnosis\ncontracts:\n  bytecode-hashes: {token: \"0x1111111111111111111111111111111111111111111111111111111111111111\"}\n", "contracts.bytecode-hashes.token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, _ := load(t, writeFile(t, tc.body), 1, chainprofile.Flags{})
			if res.Pending == nil || !strings.Contains(res.Pending.Error(), tc.want) {
				t.Fatalf("pending %v, want it to name %q", res.Pending, tc.want)
			}
			var re *chainprofile.RefusalError
			if !errors.As(res.Pending, &re) {
				t.Fatalf("pending %T is not a RefusalError", res.Pending)
			}
			want := chainprofile.Gnosis()
			want.Source = chainprofile.SourceNetworkID
			if !reflect.DeepEqual(res.Profile, want) {
				t.Errorf("profile after a refusal is not the network-ID one: %+v", res.Profile)
			}
		})
	}

	res, _ := load(t, filepath.Join(t.TempDir(), "missing.yaml"), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "read") {
		t.Errorf("missing file: %v", res.Pending)
	}
}

// TestSnapshotOffIsText guards the YAML 1.1 trap: unquoted off must reach
// the loader as the word, not as false.
func TestSnapshotOffIsText(t *testing.T) {
	t.Parallel()
	res, _ := load(t, writeFile(t, "base: gnosis\npostage:\n  snapshot: off\n"), 1, chainprofile.Flags{})
	if res.Pending != nil || !res.Profile.SkipSnapshot() {
		t.Fatalf("pending %v snapshot %q", res.Pending, res.Profile.Postage.Snapshot)
	}
}

func u64(v uint64) *uint64 { return &v }
func str(v string) *string { return &v }

// TestFlagsOverrideProfile checks preset, then file, then flag, and the
// info line for each override.
func TestFlagsOverrideProfile(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "base: gnosis\npostage:\n  confirmation-depth: 8\nrpc:\n  block-sync-interval: 20\n")
	res, logs := load(t, path, 1, chainprofile.Flags{
		BlockTime:                str("6"),
		PostageConfirmationDepth: u64(9),
		BlockSyncInterval:        u64(20), // equal: no line
		MinimumGasTipCap:         u64(3),
		RPCEndpoints:             []string{"https://user:secret@rpc.example/key123"},
		RedistributionAddress:    "0x2000000000000000000000000000000000000002",
	})
	if res.Pending != nil {
		t.Fatalf("pending %v", res.Pending)
	}
	p := res.Profile
	if p.Postage.ConfirmationDepth != 9 || p.RPC.BlockSyncInterval != 20 || p.Fees.MinimumTip != 3 ||
		p.BlockTime.Fallback != 6*time.Second || !p.BlockTime.Explicit ||
		p.Contracts.Redistribution != common.HexToAddress("0x2000000000000000000000000000000000000002") ||
		len(p.RPC.Endpoints) != 1 {
		t.Errorf("profile %+v", p)
	}
	for _, key := range []string{"postage.confirmation-depth", "block-time.fallback", "fees.minimum-tip", "rpc.endpoints", "contracts.redistribution"} {
		if strings.Count(logs, `"key"="`+key+`"`) != 1 {
			t.Errorf("want one override line for %s in:\n%s", key, logs)
		}
	}
	if strings.Contains(logs, "rpc.block-sync-interval") {
		t.Errorf("an equal flag value logged an override:\n%s", logs)
	}
	if strings.Contains(logs, "secret") || strings.Contains(logs, "key123") || strings.Contains(logs, "rpc.example") {
		t.Errorf("an endpoint URL reached the log:\n%s", logs)
	}
}

func TestFlagRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		networkID uint64
		flags     chainprofile.Flags
		want      string
		check     func(chainprofile.Profile) bool
	}{
		{
			"block time too short", 1,
			chainprofile.Flags{BlockTime: str("50ms")},
			"outside the accepted range",
			func(p chainprofile.Profile) bool {
				return p.BlockTime.Fallback == 5*time.Second && !p.BlockTime.Explicit
			},
		},
		{
			"block time too long on testnet", 10,
			chainprofile.Flags{BlockTime: str("31")},
			"outside the accepted range",
			func(p chainprofile.Profile) bool {
				return p.BlockTime.Fallback == 12*time.Second && !p.BlockTime.Explicit
			},
		},
		{
			"block time not a number", 4242,
			chainprofile.Flags{BlockTime: str("abc"), BlockTimeValue: "abc"},
			"block-time",
			func(p chainprofile.Profile) bool {
				return p.BlockTime.Fallback == 5*time.Second && !p.BlockTime.Explicit
			},
		},
		{
			"malformed staking", 1,
			chainprofile.Flags{StakingAddress: "zz"},
			"malformed staking contract address",
			func(p chainprofile.Profile) bool {
				return p.Contracts.Staking == config.Mainnet.StakingVersions[0].Address
			},
		},
		{
			"malformed bzz token", 1,
			chainprofile.Flags{BzzTokenAddress: "zz"},
			"malformed bzz token address",
			func(p chainprofile.Profile) bool { return p.Tokens.SwarmAddress == config.Mainnet.TokenContractAddress },
		},
		{
			"malformed postage", 1,
			chainprofile.Flags{PostageStampAddress: "zz", PostageStampStartBlock: 3},
			"malformed postage stamp address",
			func(p chainprofile.Profile) bool {
				return p.Contracts.PostageStamp == config.Mainnet.PostageStampAddress
			},
		},
		{
			"postage without start block", 1,
			chainprofile.Flags{PostageStampAddress: "0x3000000000000000000000000000000000000003"},
			"postage contract start block option not provided",
			func(p chainprofile.Profile) bool {
				return p.Contracts.PostageStamp == config.Mainnet.PostageStampAddress
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, _ := load(t, "", tc.networkID, tc.flags)
			if res.Pending == nil || !strings.Contains(res.Pending.Error(), tc.want) {
				t.Fatalf("pending %v, want %q", res.Pending, tc.want)
			}
			if !tc.check(res.Profile) {
				t.Errorf("refused value not replaced by today's: %+v", res.Profile)
			}
		})
	}
}

// TestBlockTimeZero checks that 0 keeps its meaning: not set on network
// IDs 1 and 10, and a configured 0 s that is not explicit on others.
// TestBlockTimeNotFinite checks that NaN and infinities are refused as
// such: converted to a duration they give 0 or a negative value, depending
// on the CPU.
func TestBlockTimeNotFinite(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf"} {
		if _, err := chainprofile.ParseBlockTime(v); err == nil || !strings.Contains(err.Error(), "not a finite number") {
			t.Errorf("%q: %v, want it refused as not a finite number", v, err)
		}
	}
}

// TestBlockTimeNotSetOrRefused checks that only 0 and an empty value mean
// not set, and that a value that only looks like a number is refused
// instead of passing as not set.
func TestBlockTimeNotSetOrRefused(t *testing.T) {
	t.Parallel()

	for _, v := range []string{"", "0"} {
		res, _ := load(t, "gnosis-eez", 1, chainprofile.Flags{BlockTime: str(v)})
		if res.Pending != nil || res.Profile.BlockTime.Fallback != 2*time.Second || res.Profile.BlockTime.Explicit {
			t.Errorf("%q: %v %+v, want not set", v, res.Pending, res.Profile.BlockTime)
		}
	}
	for _, v := range []string{"NaN", "Inf", "1e-12", "0.0000000001s", "1ns", "50ms"} {
		res, _ := load(t, "gnosis-eez", 1, chainprofile.Flags{BlockTime: str(v)})
		if res.Pending == nil || !strings.Contains(res.Pending.Error(), "block-time") {
			t.Errorf("%q: pending %v, want a block-time refusal", v, res.Pending)
		}
		if bt := res.Profile.BlockTime; bt.Fallback != 5*time.Second || bt.Explicit {
			t.Errorf("%q: block time %+v, want the network default, not explicit", v, bt)
		}
	}
}

func TestBlockTimeZero(t *testing.T) {
	t.Parallel()

	res, _ := load(t, "", 1, chainprofile.Flags{BlockTime: str("0"), BlockTimeValue: "0"})
	if res.Pending != nil || res.Profile.BlockTime.Fallback != 5*time.Second || res.Profile.BlockTime.Explicit {
		t.Errorf("network 1: %v %+v", res.Pending, res.Profile.BlockTime)
	}
	res, _ = load(t, "", 4242, chainprofile.Flags{BlockTime: str("0"), BlockTimeValue: "0"})
	if res.Pending != nil || res.Profile.BlockTime.Fallback != 0 || res.Profile.BlockTime.Explicit {
		t.Errorf("network 4242: %v %+v", res.Pending, res.Profile.BlockTime)
	}
}

func TestWarnings(t *testing.T) {
	t.Parallel()

	_, logs := load(t, "", 1, chainprofile.Flags{})
	if strings.Contains(logs, "not applied") || strings.Contains(logs, "proposals") || strings.Contains(logs, "another chain") {
		t.Errorf("gnosis with no profile warned:\n%s", logs)
	}
	_, logs = load(t, "", 10, chainprofile.Flags{})
	if strings.Contains(logs, "not applied") {
		t.Errorf("sepolia warned:\n%s", logs)
	}

	_, logs = load(t, "gnosis-eez", 1, chainprofile.Flags{})
	for _, want := range []string{"proposals", "transactions.cancellation-depth=30 (#904)", "randomness=sequencer (#906)"} {
		if !strings.Contains(logs, want) {
			t.Errorf("gnosis-eez: want %q in:\n%s", want, logs)
		}
	}
	// applied since #903: the round keys and the storage PriceOracle;
	// since #907: the block-time refusal factor
	for _, applied := range []string{"postage.confirmation-depth", "phase-check-blocks", "cancel-at-remaining-blocks", "storage-price-oracle", "refuse-factor"} {
		if strings.Contains(logs, applied) {
			t.Errorf("an applied key %s was listed as not applied:\n%s", applied, logs)
		}
	}

	_, logs = load(t, "ethereum", 1, chainprofile.Flags{})
	if !strings.Contains(logs, "another chain") {
		t.Errorf("ethereum on network 1 did not warn about the chain:\n%s", logs)
	}
}

// TestRoundFlags: redistribution-blocks-per-round and
// storage-incentives-phase-check-blocks override the profile, with the
// override line; a round length that is neither a number nor auto is
// refused; not set, the profile's values stay (#903).
func TestRoundFlags(t *testing.T) {
	t.Parallel()

	str := func(s string) *string { return &s }
	u64 := func(v uint64) *uint64 { return &v }

	res, logs := load(t, "", 1, chainprofile.Flags{})
	if si := res.Profile.StorageIncentives; si.BlocksPerRound != 152 || si.Auto || si.PhaseCheckBlocks != 5 || res.Pending != nil {
		t.Fatalf("no flags: %+v %v", si, res.Pending)
	}
	if strings.Contains(logs, "overridden") {
		t.Fatalf("no flags, override logged:\n%s", logs)
	}

	res, logs = load(t, "", 1, chainprofile.Flags{BlocksPerRound: str("76"), PhaseCheckBlocks: u64(1)})
	if si := res.Profile.StorageIncentives; si.BlocksPerRound != 76 || si.Auto || si.PhaseCheckBlocks != 1 || res.Pending != nil {
		t.Fatalf("76 and 1: %+v %v", si, res.Pending)
	}
	for _, want := range []string{`"key"="storage-incentives.blocks-per-round" "profile_value"="152" "flag_value"="76"`, `"key"="storage-incentives.phase-check-blocks"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("want %q in:\n%s", want, logs)
		}
	}

	res, _ = load(t, "", 1, chainprofile.Flags{BlocksPerRound: str("auto")})
	if si := res.Profile.StorageIncentives; si.BlocksPerRound != 0 || !si.Auto || res.Pending != nil {
		t.Fatalf("auto: %+v %v", si, res.Pending)
	}

	res, _ = load(t, "", 1, chainprofile.Flags{BlocksPerRound: str("152x")})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "redistribution-blocks-per-round") {
		t.Fatalf("152x: %v, want a refusal naming the setting", res.Pending)
	}
	if res.Profile.StorageIncentives.BlocksPerRound != 152 {
		t.Fatal("a refused round length replaced the profile's")
	}
}

// TestRefusedBlockTimeTakesTheNetworkDefault checks that a refused
// block-time is replaced by the network's default block time, not by the
// profile's fallback (spec section 12).
func TestRefusedBlockTimeTakesTheNetworkDefault(t *testing.T) {
	t.Parallel()

	for _, bt := range []string{"50ms", "abc"} {
		res, _ := load(t, "gnosis-eez", 1, chainprofile.Flags{BlockTime: str(bt)})
		if res.Pending == nil {
			t.Fatalf("%s: no pending refusal", bt)
		}
		if got := res.Profile.BlockTime; got.Fallback != 5*time.Second || got.Explicit {
			t.Errorf("%s: block time %+v, want the network default of 5s, not explicit", bt, got)
		}
	}
}

// TestChequebookHashesAreFixedOnGnosisAndSepolia checks that no profile
// value changes the chequebook hashes a node accepts on chains 100 and
// 11155111 (spec section "Protocol impact").
func TestChequebookHashesAreFixedOnGnosisAndSepolia(t *testing.T) {
	t.Parallel()

	other := [][32]byte{{0x22}}
	for _, chainID := range []int64{100, 11155111} {
		p := chainprofile.Gnosis()
		p.ChainID = chainID
		p.Contracts.ChequebookBytecodeHashes = other
		want, _ := config.GetByChainID(chainID)
		got, _ := p.ChainConfig(chainID)
		if !reflect.DeepEqual(got.AcceptedChequebookBytecodeHashes, want.AcceptedChequebookBytecodeHashes) {
			t.Errorf("chain %d: hashes %x, want %x", chainID, got.AcceptedChequebookBytecodeHashes, want.AcceptedChequebookBytecodeHashes)
		}
	}
}

// TestMalformedRedistributionAddressOnlyForTheLottery checks that a
// malformed redistribution-address is kept apart from the other refusals:
// before profiles it refused only a node that runs the storage incentives.
func TestMalformedRedistributionAddressOnlyForTheLottery(t *testing.T) {
	t.Parallel()

	res, _ := load(t, "", 1, chainprofile.Flags{RedistributionAddress: "0x12"})
	if res.Pending != nil {
		t.Errorf("pending %v, want none for every node", res.Pending)
	}
	if res.LotteryPending == nil || !strings.Contains(res.LotteryPending.Error(), "malformed redistribution contract address") {
		t.Errorf("lottery pending %v, want the malformed address", res.LotteryPending)
	}
	if res.Profile.Contracts.Redistribution != config.Mainnet.RedistributionVersions[0].Address {
		t.Errorf("redistribution %s, want today's", res.Profile.Contracts.Redistribution)
	}

	// the staking address still refuses every node
	res, _ = load(t, "", 1, chainprofile.Flags{StakingAddress: "0x12"})
	if res.Pending == nil || res.LotteryPending != nil {
		t.Errorf("staking: pending %v lottery %v", res.Pending, res.LotteryPending)
	}
}

// TestPercentagesNeedTheirSign checks that the percentage keys take only a
// number with a % sign from 0% to 100%: a plain 20 read as a fraction
// would be 2000% and switch the drift warning off without a word.
func TestPercentagesNeedTheirSign(t *testing.T) {
	t.Parallel()

	for _, key := range []struct{ yaml, name string }{
		{"block-time:\n  drift-warning: %s\n", "block-time.drift-warning"},
		{"storage-incentives:\n  sample-budget-warning: %s\n", "storage-incentives.sample-budget-warning"},
	} {
		for _, tc := range []struct {
			value string
			want  float64 // -1: refused
		}{
			{"20%", 0.2},
			{"12.5%", 0.125},
			{"100%", 1},
			{"20", -1},
			{"0.2", -1},
			{"150%", -1},
			{"-5%", -1},
			{"NaN%", -1},
			{"x%", -1},
		} {
			res, _ := load(t, writeFile(t, "base: gnosis\n"+fmt.Sprintf(key.yaml, tc.value)), 1, chainprofile.Flags{})
			if tc.want < 0 {
				if res.Pending == nil || !strings.Contains(res.Pending.Error(), key.name) {
					t.Errorf("%s %q: pending %v, want a refusal naming the key", key.name, tc.value, res.Pending)
				}
				continue
			}
			if res.Pending != nil {
				t.Errorf("%s %q: pending %v", key.name, tc.value, res.Pending)
				continue
			}
			got := res.Profile.BlockTime.DriftWarning
			if key.name != "block-time.drift-warning" {
				got = res.Profile.StorageIncentives.SampleBudgetWarning
			}
			if got != tc.want {
				t.Errorf("%s %q: got %v, want %v", key.name, tc.value, got, tc.want)
			}
		}
	}
	res, _ := load(t, writeFile(t, "base: gnosis\nblock-time:\n  drift-warning: 20\n"), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "with a % sign") {
		t.Errorf("plain number: pending %v, want it to say to write it with %%", res.Pending)
	}
}

// The keys #907 applies are accepted in their range and no longer listed
// as not applied: block-time.refuse-factor 0 or above 1, a bytecode hash
// of a scanned contract, and the sample budget share.
func TestStartCheckKeysApplied(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		"base: gnosis\nblock-time:\n  refuse-factor: 0\n",
		"base: gnosis\nblock-time:\n  refuse-factor: 1.25\n",
		"base: gnosis\ncontracts:\n  bytecode-hashes: {staking: \"0x1111111111111111111111111111111111111111111111111111111111111111\", storage-price-oracle: \"0x2222222222222222222222222222222222222222222222222222222222222222\"}\n",
		"base: gnosis\nstorage-incentives:\n  sample-budget-warning: 50%\n",
	} {
		res, logs := load(t, writeFile(t, body), 1, chainprofile.Flags{})
		if res.Pending != nil {
			t.Errorf("%q refused: %v", body, res.Pending)
		}
		if strings.Contains(logs, "not applied") {
			t.Errorf("%q listed as not applied:\n%s", body, logs)
		}
	}
}
