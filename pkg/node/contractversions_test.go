// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// TestValidateContractVersionsAtStart: the compiled-in lists pass; a
// malformed redistribution or staking list is refused with the reason.
func TestValidateContractVersionsAtStart(t *testing.T) {
	t.Parallel()
	unknown, _ := config.GetByChainID(4242)
	for _, cfg := range []config.ChainConfig{config.Mainnet, config.Testnet, unknown} {
		if err := validateContractVersions(cfg); err != nil {
			t.Fatalf("chain %d: %v", cfg.ChainID, err)
		}
	}
	bad := config.Mainnet
	bad.RedistributionVersions = []config.ContractVersion{{Address: common.HexToAddress("0x1")}, {Address: common.HexToAddress("0x2")}}
	if err := validateContractVersions(bad); !errors.Is(err, config.ErrInvalidContractVersions) {
		t.Fatalf("redistribution: %v", err)
	}
	bad = config.Mainnet
	bad.StakingVersions = nil
	if err := validateContractVersions(bad); !errors.Is(err, config.ErrInvalidContractVersions) {
		t.Fatalf("staking: %v", err)
	}
}
