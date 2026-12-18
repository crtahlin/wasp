// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
)

// validateContractVersions checks the redistribution and staking version
// lists the node plays with, as Bee does at start (wasp #946). A failure
// is a start refusal, raised with the others after the early reveal.
func validateContractVersions(cfg config.ChainConfig) error {
	if err := config.ValidateContractVersions(cfg.RedistributionVersions); err != nil {
		return fmt.Errorf("redistribution contract versions: %w", err)
	}
	if err := config.ValidateContractVersions(cfg.StakingVersions); err != nil {
		return fmt.Errorf("staking contract versions: %w", err)
	}
	return nil
}

// stakingVersion0 is the staking contract the node uses: version 0 of
// its list. Staking does not switch; every compiled-in staking list has
// one entry (#947, the #945 spec, section 5).
func stakingVersion0(versions []config.ContractVersion) config.ContractVersion {
	if len(versions) == 0 {
		return config.ContractVersion{}
	}
	return versions[0]
}

// playedContracts is the set the main play sends to: the list's selection
// by round, or with redistribution-use-new-contract (#1001) the new
// contract from this start on. When the new contract is a listed version
// whose switch round the last block seen has reached, the list already
// plays it and the setting changes nothing; one info line says so.
func playedContracts(logger log.Logger, v *redistribution.Versioned, useNew common.Address, lastBlock func() (uint64, time.Time), roundLength uint64) redistribution.Contracts {
	if useNew == (common.Address{}) {
		return v
	}
	if i, listed := v.Listed(useNew); listed {
		from := v.Versions()[i].FromRound
		if block, _ := lastBlock(); block != 0 && roundLength != 0 && block/roundLength >= from {
			logger.Info("redistribution-use-new-contract has nothing to do: the switch round is past, and the version list plays the new contract by itself", "contract", useNew, "switch_round", from)
			return v
		}
		logger.Info("redistribution-use-new-contract: the storage lottery plays the new redistribution contract from this start; from the switch round on the setting changes nothing", "contract", useNew, "switch_round", from)
		return v.PlayingFrom(useNew)
	}
	logger.Info("redistribution-use-new-contract: the storage lottery plays the new redistribution contract from this start", "contract", useNew)
	return v.PlayingFrom(useNew)
}
