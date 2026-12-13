// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/spf13/viper"
)

// chainProfileFlags reads the existing settings that override a chain
// profile key (spec section 2, "Precedence"). A numeric setting counts only
// when it is set; an address setting, as before profiles, when it is not
// empty.
func chainProfileFlags(config *viper.Viper) chainprofile.Flags {
	setU64 := func(name string) *uint64 {
		if !config.IsSet(name) {
			return nil
		}
		v := config.GetUint64(name)
		return &v
	}

	f := chainprofile.Flags{
		BlockTimeValue:           config.GetString(optionNameBlockTime),
		BlockSyncInterval:        setU64(optionNameBlockSyncInterval),
		PostageConfirmationDepth: setU64(optionNamePostageConfirmationDepth),
		PostageSyncBlockRange:    setU64(optionNamePostageSyncBlockRange),
		PostageStampAddress:      config.GetString(optionNamePostageContractAddress),
		PostageStampStartBlock:   config.GetUint64(optionNamePostageContractStartBlock),
		RedistributionAddress:    config.GetString(optionNameRedistributionAddress),
		StakingAddress:           config.GetString(optionNameStakingAddress),
		BzzTokenAddress:          config.GetString(optionNameBzzTokenAddress),
		SwapFactoryAddress:       config.GetString(optionNameSwapFactoryAddress),
		SwapPriceOracleAddress:   config.GetString(optionNamePriceOracleAddress),
		MinimumGasTipCap:         setU64(optionNameMinimumGasTipCap),
		GasLimitFallback:         setU64(optionNameGasLimitFallback),
		RPCEndpoints:             rpcEndpoints(config),
	}
	if config.IsSet(optionNameBlockTime) {
		v := config.GetString(optionNameBlockTime)
		f.BlockTime = &v
	}
	if config.IsSet(optionNameBlocksPerRound) && config.GetString(optionNameBlocksPerRound) != "" {
		v := config.GetString(optionNameBlocksPerRound)
		f.BlocksPerRound = &v
	}
	f.PhaseCheckBlocks = setU64(optionNamePhaseCheckBlocks)
	if config.IsSet(optionSkipPostageSnapshot) {
		v := config.GetBool(optionSkipPostageSnapshot)
		f.SkipPostageSnapshot = &v
	}
	return f
}

// resolveChainProfile selects and resolves the chain profile. It never
// fails; a refusal is returned in the result for the node to raise after
// its early reveal has started.
func resolveChainProfile(config *viper.Viper, logger log.Logger, networkID uint64) chainprofile.Result {
	res := chainprofile.Load(logger, chainprofile.Options{
		Setting:   config.GetString(optionNameChainProfile),
		NetworkID: networkID,
		Flags:     chainProfileFlags(config),
	})
	logger.Info("using chain profile", "profile", res.Profile.Name, "source", res.Profile.Source, "status", res.Profile.Status, "chain_id", res.Profile.ChainID)
	return res
}

// applyChainProfile sets the node options the chain profile decides.
func applyChainProfile(o *node.Options, res chainprofile.Result) {
	p := res.Profile
	o.ChainID = p.ChainID
	o.BlockTime = p.BlockTime.Fallback
	o.BlockTimeSet = p.BlockTime.Explicit
	o.BlockchainRpcEndpoints = p.RPC.Endpoints
	o.BlockSyncInterval = p.RPC.BlockSyncInterval
	o.PostageConfirmationDepth = p.Postage.ConfirmationDepth
	o.PostageSyncBlockRange = p.Postage.LogPageMax
	o.SkipPostageSnapshot = p.SkipSnapshot()
	o.MinimumGasTipCap = p.Fees.MinimumTip
	o.GasLimitFallback = p.Fees.GasFallback
	o.ChainProfile = &res.Profile
	o.ChainProfileFallback = &res.Fallback
	o.ChainProfileRefusal = res.Pending
	o.ChainProfileLotteryRefusal = res.LotteryPending
}
