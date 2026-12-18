// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package chainprofile describes the chain a node runs its postage and storage
// incentives on: chain ID, block time, contracts, tokens, postage and RPC
// settings. A node selects a profile with the chain-profile setting, either a
// built-in preset or a YAML file; without the setting the network ID selects
// one, built from the same values a node used before profiles existed.
//
// See docs/experiments/chain-profile/spec.md, sections 2 to 4.
package chainprofile

import (
	"fmt"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// Source says how the profile was selected.
type Source string

const (
	// SourcePreset is a profile named by chain-profile.
	SourcePreset Source = "preset"
	// SourceFile is a profile read from the file chain-profile names.
	SourceFile Source = "file"
	// SourceNetworkID is the profile the network ID selects when
	// chain-profile is not set.
	SourceNetworkID Source = "network-id"
)

// Status values.
const (
	StatusAccepted = "accepted"
	StatusProposed = "proposed"
)

// ABIV094 is the only built-in ABI set.
const ABIV094 = "v0.9.4"

// DefaultBlocksPerRound is the round length of the v0.9.4 contracts.
const DefaultBlocksPerRound = 152

// FromEndpoint as a chain ID means the node takes the chain ID from its RPC
// endpoint.
const FromEndpoint = -1

// Profile is a resolved chain profile: every key has a value.
type Profile struct {
	Name   string
	Source Source
	Status string
	// ChainID is the chain the node expects; FromEndpoint means any.
	ChainID int64

	BlockTime       BlockTime
	BlockProduction string
	BlockNumber     string
	Randomness      string
	L1DataFee       string

	Contracts         Contracts
	StorageIncentives StorageIncentives
	Tokens            Tokens
	Postage           Postage
	RPC               RPC
	Transactions      Transactions
	Fees              Fees
}

// BlockTime is the block-time part of a profile.
type BlockTime struct {
	// Fallback is the block time used until the node has measured the
	// chain, or always when Explicit is set.
	Fallback time.Duration
	// Explicit is set when the operator set block-time: the value then
	// wins over the measured one, as before profiles.
	Explicit bool
	// DriftWarning is the fraction by which the measured block time may
	// differ from the configured one before the node warns.
	DriftWarning float64
	// RefuseFactor is block-time.refuse-factor (check 12, #907): an
	// explicit block time more than this many times off the chain's mean
	// refuses the start; 0 is off.
	RefuseFactor float64
}

// Contracts lists the chain's contracts. A zero address means not set.
type Contracts struct {
	ABI                      string
	PostageStamp             common.Address
	PostageStampDeployBlock  uint64
	Redistribution           common.Address
	Staking                  common.Address
	StoragePriceOracle       *common.Address
	SwapFactory              common.Address
	SwapPriceOracle          common.Address
	ChequebookBytecodeHashes [][32]byte
	BytecodeHashes           map[string][32]byte
	// RedistributionVersions and StakingVersions are the contract version
	// lists (#947). Empty means the lists config.GetByChainID gives for the
	// endpoint's chain. Redistribution and Staking, when set, replace the
	// address of version 0 only, as in Bee.
	RedistributionVersions []config.ContractVersion
	StakingVersions        []config.ContractVersion
}

// StorageIncentives holds the round settings (#903). BlocksPerRound is a
// stated round length, which the node confirms with the contracts; with
// Auto it is 0 and the node learns the length.
type StorageIncentives struct {
	BlocksPerRound          uint64
	Auto                    bool
	PhaseCheckBlocks        uint64
	CancelAtRemainingBlocks uint64
	SampleBudgetWarning     float64
}

// Tokens names the native token and the Swarm token.
type Tokens struct {
	NativeSymbol      string
	NativeFundingHint string
	SwarmAddress      common.Address
	SwarmSymbol       string
	SwarmDecimals     uint64
}

// Postage holds the postage listener's settings.
type Postage struct {
	// Snapshot is "embedded" or "off".
	Snapshot          string
	ConfirmationDepth uint64
	BatchUsableBlocks uint64
	LogPageMax        uint64
	LogPageMin        uint64
}

// RPC holds the RPC client's settings.
type RPC struct {
	Endpoints         []string
	MaxBlockLag       uint64
	BlockSyncInterval uint64
}

// Transactions holds the transaction service's settings.
type Transactions struct {
	CancellationDepth uint64
	MonitorPoll       string
	DebugGasLimit     uint64
}

// Fees holds the two fee settings that are flags today. #905 adds the rest.
type Fees struct {
	MinimumTip  uint64
	GasFallback uint64
}

// SnapshotEmbedded and SnapshotOff are the values of postage.snapshot.
const (
	SnapshotEmbedded = "embedded"
	SnapshotOff      = "off"
)

// SkipSnapshot reports whether the embedded postage snapshot is off.
func (p Profile) SkipSnapshot() bool {
	return p.Postage.Snapshot == SnapshotOff
}

// ChainConfig returns the chain configuration the node uses on the chain
// with the given ID, which is the endpoint's. It starts from what
// config.GetByChainID returns for that chain (ABIs and, on chains 100 and
// 11155111, the chequebook hashes, which no profile can change there) and
// takes every address, start block and token symbol the profile sets. The
// second result reports a chain config.GetByChainID knows.
func (p Profile) ChainConfig(chainID int64) (config.ChainConfig, bool) {
	cfg, known := config.GetByChainID(chainID)

	c := p.Contracts
	setAddr := func(dst *common.Address, v common.Address) {
		if v != (common.Address{}) {
			*dst = v
		}
	}
	setAddr(&cfg.PostageStampAddress, c.PostageStamp)
	if c.PostageStamp != (common.Address{}) {
		cfg.PostageStampStartBlock = c.PostageStampDeployBlock
	}
	cfg.RedistributionVersions = resolveVersions(cfg.RedistributionVersions, known, c.RedistributionVersions, c.Redistribution)
	cfg.StakingVersions = resolveVersions(cfg.StakingVersions, known, c.StakingVersions, c.Staking)
	setAddr(&cfg.CurrentFactoryAddress, c.SwapFactory)
	setAddr(&cfg.SwapPriceOracleAddress, c.SwapPriceOracle)
	setAddr(&cfg.TokenContractAddress, p.Tokens.SwarmAddress)
	if p.Tokens.NativeSymbol != "" {
		cfg.NativeTokenSymbol = p.Tokens.NativeSymbol
	}
	if p.Tokens.SwarmSymbol != "" {
		cfg.SwarmTokenSymbol = p.Tokens.SwarmSymbol
	}
	hashes := cfg.AcceptedChequebookBytecodeHashes
	if !protectedChain(chainID) && len(c.ChequebookBytecodeHashes) > 0 {
		hashes = c.ChequebookBytecodeHashes
	}
	// a copy, so that no caller can change pkg/config's or the profile's list
	cfg.AcceptedChequebookBytecodeHashes = append([][32]byte(nil), hashes...)
	return cfg, known
}

// protectedChain reports the chains whose chequebook hashes come from
// pkg/config only (spec section "Protocol impact").
func protectedChain(chainID int64) bool {
	return chainID == config.Mainnet.ChainID || chainID == config.Testnet.ChainID
}

// NetworkChainID is the chain ID the network ID fixes, as before profiles:
// 100 on network ID 1, 11155111 on 10 and on 5 (staging), and FromEndpoint
// on any other.
func NetworkChainID(networkID uint64) int64 {
	switch networkID {
	case config.Mainnet.NetworkID:
		return config.Mainnet.ChainID
	case config.Testnet.NetworkID, stagingNetworkID:
		return config.Testnet.ChainID
	default:
		return FromEndpoint
	}
}

// NetworkBlockTime is the block time the network ID fixes: 5 s on network
// ID 1, 12 s on 10, and the block-time flag's default of 5 s on any other.
func NetworkBlockTime(networkID uint64) time.Duration {
	switch networkID {
	case config.Mainnet.NetworkID:
		return 5 * time.Second
	case config.Testnet.NetworkID:
		return 12 * time.Second
	default:
		return DefaultFlagBlockTime
	}
}

// DefaultFlagBlockTime is the default of the block-time flag.
const DefaultFlagBlockTime = 5 * time.Second

const stagingNetworkID = 5

// resolveVersions is the version list the node plays with (#947, the
// #945 spec, section 9): the compiled-in list of the endpoint's chain,
// unless the profile carries a list with a non-zero address. On a chain
// config.GetByChainID knows, a profile list of the compiled-in length has
// each zero address filled from the compiled-in entry at the same index.
// Then a single address, from a flag or a profile file, replaces the
// address of version 0 only; later versions stay. The result is a copy.
func resolveVersions(compiled []config.ContractVersion, known bool, profile []config.ContractVersion, single common.Address) []config.ContractVersion {
	out := append([]config.ContractVersion(nil), compiled...)
	if hasAddress(profile) {
		out = append([]config.ContractVersion(nil), profile...)
		if known && len(profile) == len(compiled) {
			for i := range out {
				if out[i].Address == (common.Address{}) {
					out[i].Address = compiled[i].Address
				}
			}
		}
	}
	if single != (common.Address{}) {
		if len(out) == 0 {
			out = append(out, config.ContractVersion{})
		}
		out[0].Address = single
	}
	return out
}

func hasAddress(vs []config.ContractVersion) bool {
	for _, v := range vs {
		if v.Address != (common.Address{}) {
			return true
		}
	}
	return false
}

// VersionNotice is a line the node logs once at start about the contract
// version lists.
type VersionNotice struct {
	Msg           string
	KeysAndValues []any
}

// VersionNotices lists what the node logs once at start about how the
// profile's single redistribution address applies to the version list
// (#947): it replaces version 0 only, and later versions stay. It is
// separate from ChainConfig, which runs several times per start.
func (p Profile) VersionNotices(chainID int64) []VersionNotice {
	compiled, known := config.GetByChainID(chainID)
	base := resolveVersions(compiled.RedistributionVersions, known, p.Contracts.RedistributionVersions, common.Address{})
	single := p.Contracts.Redistribution
	if single == (common.Address{}) || len(base) < 2 || base[0].Address == single {
		return nil
	}
	later := make([]string, 0, len(base)-1)
	for _, v := range base[1:] {
		later = append(later, fmt.Sprintf("%s from round %d", v.Address, v.FromRound))
	}
	return []VersionNotice{{
		Msg:           "redistribution-address replaces version 0 of the redistribution contract list; later versions stay",
		KeysAndValues: []any{"old", base[0].Address, "new", single, "later", strings.Join(later, ", ")},
	}}
}
