// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"fmt"

	"github.com/ethersphere/bee/v2/pkg/config"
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
