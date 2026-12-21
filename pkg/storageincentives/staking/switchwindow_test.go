// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package staking_test

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	stakingmock "github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
)

// TestUpcomingSwitchCountsEpochsOfOneRound: the warning window counts four
// rounds with the round schedule. With an epoch of a single 380-block
// round from B1 and a staking switch at B2 = B1 + 380, the switch is four
// rounds away from (0, B1/152 - 2): the two last old rounds, B1's round
// and B2's. Counting by round number in the old epoch reaches only
// B1 + 304 and misses it. Mutation caught: the window by round number.
func TestUpcomingSwitchCountsEpochsOfOneRound(t *testing.T) {
	t.Parallel()

	const b1, b2 = fbB, fbB + 380
	redist := []config.ContractVersion{{}, {Address: oldStaking, FromBlock: b1, RoundLength: 380}, {Address: newStaking, FromBlock: b2, RoundLength: 380}}
	sched, err := config.ScheduleOf(152, redist)
	if err != nil {
		t.Fatal(err)
	}
	list := []config.ContractVersion{{Address: oldStaking, ABI: "[]"}, {Address: newStaking, ABI: "[]", FromBlock: b2, RoundLength: 380}}
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{stakingmock.New(), stakingmock.New(stakingmock.WithGetStake(func(context.Context) (*big.Int, error) { return big.NewInt(0), nil }))},
		Head:      func(context.Context) (uint64, error) { return b1 - 2*152, nil },
		Schedule:  func() (config.Schedule, bool) { return sched, true },
	})
	if err != nil {
		t.Fatal(err)
	}
	n, due, err := v.UpcomingSwitch(context.Background())
	if err != nil || !due || n.SwitchEpoch != 2 || n.Version != 1 {
		t.Fatalf("notice %+v, due %v, err %v", n, due, err)
	}
}
