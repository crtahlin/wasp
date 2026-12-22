// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package staking_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	stakingmock "github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
)

// TestMigrateGuardComparesAddresses: a list that names one staking contract
// at two indexes guards a migrate out of either while a reveal is owed for
// a round played on that contract; another contract is not held up.
// Mutation caught: comparing indexes instead of addresses.
func TestMigrateGuardComparesAddresses(t *testing.T) {
	t.Parallel()

	list := []config.ContractVersion{
		{Address: oldStaking, ABI: "[]"},
		{Address: newStaking, ABI: "[]", FromRound: switchRound},
		{Address: oldStaking, ABI: "[]", FromRound: 2 * switchRound},
	}
	owed := uint64(2*switchRound + 1)
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{stakingmock.New(), stakingmock.New(), stakingmock.New()},
		Head:      func(context.Context) (uint64, error) { return owed*roundLength + 10, nil },
		Schedule:  sched152,
		Owed: func() (uint64, uint64, uint64, bool) {
			return owed, owed * roundLength, owed*roundLength + roundLength/2 - 1, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var owedErr *staking.OwedRevealError
	for _, i := range []int{0, 2} {
		if err := v.MigrateGuard(context.Background(), i); !errors.As(err, &owedErr) {
			t.Errorf("version %d: %v, want an owed-reveal refusal", i, err)
		}
	}
	if err := v.MigrateGuard(context.Background(), 1); err != nil {
		t.Errorf("version 1: %v", err)
	}
}
