// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile

import (
	"sort"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// Preset names.
const (
	PresetGnosis    = "gnosis"
	PresetGnosisEEZ = "gnosis-eez"
	PresetEthereum  = "ethereum"
	PresetSepolia   = "sepolia"
	// NameCustom is the profile a network ID without a fixed chain selects.
	NameCustom = "custom"
)

// Values compiled into wasp before profiles; the gnosis preset uses them.
const (
	defaultDriftWarning            = 0.2       // pkg/node/blocktime.go
	defaultPhaseCheckBlocks        = 5         // pkg/storageincentives/agent.go
	defaultCancelAtRemainingBlocks = 20        // pkg/storageincentives/revealguard.go
	defaultSampleBudgetWarning     = 0.8       // new, warning only (#907)
	defaultSwarmDecimals           = 16        // xBZZ and sBZZ
	defaultConfirmationDepth       = 4         // pkg/postage/listener DefaultConfirmationDepth
	defaultBatchUsableBlocks       = 10        // pkg/postage/service.go
	defaultLogPageMax              = 5000      // pkg/postage/listener DefaultBlockPage
	defaultLogPageMin              = 100       // pkg/postage/listener minBlockPage
	defaultMaxBlockLag             = 8         // pkg/transaction/failover DefaultMaxBlockLag
	defaultBlockSyncInterval       = 10        // block-sync-interval flag default
	defaultCancellationDepth       = 12        // pkg/node/chain.go
	defaultDebugGasLimit           = 1_000_000 // pkg/transaction DefaultGasLimit
	defaultGasFallback             = 900_000   // gas-limit-fallback flag default

	monitorPollConfigured = "configured"
	monitorPollMeasured   = "measured"

	mainnetFundingHint = "https://fund.ethswarm.org/?destination={address}&intent=initial-funding"
	testnetFundingHint = "https://docs.ethswarm.org/docs/installation/fund-your-node"

	// ethereumBzzAddress is the public BZZ token on Ethereum mainnet.
	ethereumBzzAddress = "0x19062190b1925b5b6689d7073fdfc8c2976ef8cb"
)

// Presets lists the preset names, sorted.
func Presets() []string {
	names := []string{PresetGnosis, PresetGnosisEEZ, PresetEthereum, PresetSepolia}
	sort.Strings(names)
	return names
}

// Preset returns the named preset.
func Preset(name string) (Profile, bool) {
	switch name {
	case PresetGnosis:
		return Gnosis(), true
	case PresetGnosisEEZ:
		return GnosisEEZ(), true
	case PresetEthereum:
		return Ethereum(), true
	case PresetSepolia:
		return Sepolia(), true
	default:
		return Profile{}, false
	}
}

// fromChainConfig builds a profile whose chain values are the given chain
// configuration's, and whose other keys are today's compiled-in values.
func fromChainConfig(name string, c config.ChainConfig, blockTime time.Duration) Profile {
	return Profile{
		Name:            name,
		Status:          StatusAccepted,
		ChainID:         c.ChainID,
		BlockTime:       BlockTime{Fallback: blockTime, DriftWarning: defaultDriftWarning},
		BlockProduction: "regular",
		BlockNumber:     "own-chain",
		Randomness:      "beacon",
		L1DataFee:       "none",
		Contracts: Contracts{
			ABI:                      ABIV094,
			PostageStamp:             c.PostageStampAddress,
			PostageStampDeployBlock:  c.PostageStampStartBlock,
			Redistribution:           version0(c.RedistributionVersions),
			Staking:                  version0(c.StakingVersions),
			RedistributionVersions:   append([]config.ContractVersion(nil), c.RedistributionVersions...),
			StakingVersions:          append([]config.ContractVersion(nil), c.StakingVersions...),
			SwapFactory:              c.CurrentFactoryAddress,
			SwapPriceOracle:          c.SwapPriceOracleAddress,
			ChequebookBytecodeHashes: append([][32]byte(nil), c.AcceptedChequebookBytecodeHashes...),
		},
		StorageIncentives: StorageIncentives{
			BlocksPerRound:          DefaultBlocksPerRound,
			PhaseCheckBlocks:        defaultPhaseCheckBlocks,
			CancelAtRemainingBlocks: defaultCancelAtRemainingBlocks,
			SampleBudgetWarning:     defaultSampleBudgetWarning,
		},
		Tokens: Tokens{
			NativeSymbol:  c.NativeTokenSymbol,
			SwarmAddress:  c.TokenContractAddress,
			SwarmSymbol:   c.SwarmTokenSymbol,
			SwarmDecimals: defaultSwarmDecimals,
		},
		Postage: Postage{
			Snapshot:          SnapshotEmbedded,
			ConfirmationDepth: defaultConfirmationDepth,
			BatchUsableBlocks: defaultBatchUsableBlocks,
			LogPageMax:        defaultLogPageMax,
			LogPageMin:        defaultLogPageMin,
		},
		RPC: RPC{
			MaxBlockLag:       defaultMaxBlockLag,
			BlockSyncInterval: defaultBlockSyncInterval,
		},
		Transactions: Transactions{
			CancellationDepth: defaultCancellationDepth,
			MonitorPoll:       monitorPollConfigured,
			DebugGasLimit:     defaultDebugGasLimit,
		},
		Fees: Fees{GasFallback: defaultGasFallback},
	}
}

// Gnosis is the gnosis preset: Gnosis Chain as it runs today, built from
// config.Mainnet.
func Gnosis() Profile {
	p := fromChainConfig(PresetGnosis, config.Mainnet, 5*time.Second)
	p.Tokens.NativeFundingHint = mainnetFundingHint
	return p
}

// GnosisEEZ is the gnosis-eez preset: Gnosis Chain with 2 s blocks
// (GIP-153), the same chain ID, addresses and contract state. Its values are
// proposals until #908 measures them.
func GnosisEEZ() Profile {
	p := Gnosis()
	p.Name = PresetGnosisEEZ
	p.Status = StatusProposed
	p.BlockTime.Fallback = 2 * time.Second
	p.BlockTime.RefuseFactor = 2
	p.Randomness = "sequencer"
	p.StorageIncentives.PhaseCheckBlocks = 1
	p.Postage.ConfirmationDepth = 6
	p.Postage.BatchUsableBlocks = 25
	p.RPC.MaxBlockLag = 20
	p.Transactions.CancellationDepth = 30
	p.Transactions.MonitorPoll = monitorPollMeasured
	return p
}

// Ethereum is the ethereum preset. No storage-incentive deployment exists
// on Ethereum mainnet, so it carries no contract addresses.
func Ethereum() Profile {
	p := Gnosis()
	p.Name = PresetEthereum
	p.Status = StatusProposed
	p.ChainID = 1
	p.BlockTime.Fallback = 12 * time.Second
	p.BlockTime.RefuseFactor = 2
	p.Contracts = Contracts{ABI: ABIV094}
	p.StorageIncentives.BlocksPerRound = 0
	p.StorageIncentives.Auto = true
	p.StorageIncentives.PhaseCheckBlocks = 1
	p.Tokens = Tokens{
		NativeSymbol:  "ETH",
		SwarmAddress:  common.HexToAddress(ethereumBzzAddress),
		SwarmSymbol:   "BZZ",
		SwarmDecimals: defaultSwarmDecimals,
	}
	p.Postage.Snapshot = SnapshotOff
	p.Postage.BatchUsableBlocks = 5
	p.RPC.MaxBlockLag = 4
	p.Transactions.CancellationDepth = 6
	p.Transactions.MonitorPoll = monitorPollMeasured
	return p
}

// Sepolia is the sepolia preset: the Swarm testnet chain as it runs today,
// built from config.Testnet.
func Sepolia() Profile {
	p := fromChainConfig(PresetSepolia, config.Testnet, 12*time.Second)
	p.Tokens.NativeFundingHint = testnetFundingHint
	p.Postage.Snapshot = SnapshotOff
	return p
}

// custom is the profile a network ID without a fixed chain selects: the
// chain ID, contracts, ABIs, token symbols and chequebook hashes come from
// the endpoint's chain (Profile.ChainConfig), and every other key keeps
// today's compiled-in value.
func custom(blockTime time.Duration) Profile {
	p := fromChainConfig(NameCustom, config.ChainConfig{ChainID: FromEndpoint}, blockTime)
	p.Tokens.SwarmDecimals = defaultSwarmDecimals
	return p
}

// version0 is the address of a list's version 0, zero for an empty list.
func version0(vs []config.ContractVersion) common.Address {
	if len(vs) == 0 {
		return common.Address{}
	}
	return vs[0].Address
}
