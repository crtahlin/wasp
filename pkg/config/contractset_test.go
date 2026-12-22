// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config_test

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// A switch from 152 to 380 blocks per round at block 50,157,720, a
// multiple of both: the last old round is (0, 329984), the first new one
// (1, 131994).
const (
	csB    = 50_157_720
	csLast = 329_984
	csNew  = 131_994
)

// TestContractSetAcrossFromBlockSwitch: the staking version of a round is
// chosen with the round schedule (#1025 with #1026): a staking entry from
// block B plays from the first round of B's epoch, and not in the old
// epoch's last round, although that round's number is higher; a staking
// list without an entry at an epoch keeps its last from-round version
// there; the redistribution and staking versions of a set change
// together. Mutations caught: choosing the staking version by round number
// alone; choosing version 0 in an epoch without its own staking entry.
func TestContractSetAcrossFromBlockSwitch(t *testing.T) {
	t.Parallel()

	a := func(n byte) common.Address { return common.BytesToAddress([]byte{n}) }
	cfg := config.ChainConfig{
		RedistributionVersions: []config.ContractVersion{
			{Address: a(1)},
			{Address: a(2), FromRound: 300_000},
			{Address: a(3), FromBlock: csB, RoundLength: 380},
		},
		StakingVersions: []config.ContractVersion{
			{Address: a(11)},
			{Address: a(12), FromBlock: csB, RoundLength: 380},
		},
	}
	s, err := config.ScheduleOf(152, cfg.RedistributionVersions)
	if err != nil {
		t.Fatal(err)
	}
	if e, r, _ := s.At(csB - 1); e != 0 || r != csLast {
		t.Fatalf("test arithmetic: %d %d", e, r)
	}

	set := cfg.ContractSetIn(s, 0, csLast)
	if set.Staking.Address != a(11) || set.Redistribution.Address != a(2) {
		t.Fatalf("last old round: %+v", set)
	}
	set = cfg.ContractSetIn(s, 1, csNew)
	if set.Staking.Address != a(12) || set.StakingIndex != 1 || set.Redistribution.Address != a(3) {
		t.Fatalf("first new round: %+v", set)
	}
	if i, ok := config.StakingIndexAt(cfg.StakingVersions, s, csB-1); !ok || i != 0 {
		t.Fatalf("block B-1: %d %v", i, ok)
	}
	if i, ok := config.StakingIndexAt(cfg.StakingVersions, s, csB); !ok || i != 1 {
		t.Fatalf("block B: %d %v", i, ok)
	}

	// a staking list that switched at a from-round point keeps that
	// version in the new epoch
	cfg.StakingVersions = []config.ContractVersion{{Address: a(11)}, {Address: a(13), FromRound: 300_000}}
	if set := cfg.ContractSetIn(s, 1, csNew); set.Staking.Address != a(13) {
		t.Fatalf("epoch without its own staking entry: %+v", set)
	}
	if i := config.StakingIndexOf(cfg.StakingVersions, cfg.RedistributionVersions[2]); i != 1 {
		t.Fatalf("StakingIndexOf of the from-block redistribution entry: %d", i)
	}
}
