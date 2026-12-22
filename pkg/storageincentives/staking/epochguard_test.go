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

// TestMigrateGuardAcrossLengthChange: a reveal owed for the last old
// round holds a migrate out of the old staking version only, and one owed
// for the first or second new round, whose numbers are lower, holds the
// new version only: the owed round's version is chosen by its first block
// (#1025 with #1026). While the schedule is not known the guard holds every
// version. Mutations caught: choosing the owed round's version by round
// number; letting a migrate through when the schedule is unknown.
func TestMigrateGuardAcrossLengthChange(t *testing.T) {
	t.Parallel()

	list := []config.ContractVersion{
		{Address: oldStaking, ABI: "[]"},
		{Address: newStaking, ABI: "[]", FromBlock: fbB, RoundLength: 380},
	}
	sched, err := config.ScheduleOf(152, []config.ContractVersion{{Address: oldStaking}, {Address: newStaking, FromBlock: fbB, RoundLength: 380}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name               string
		round, first, last uint64
		head               uint64
		known              bool
		blocked            []bool
	}{
		{"last old round", fbLast, fbLast * 152, fbLast*152 + 75, fbB - 100, true, []bool{true, false}},
		{"first new round", fbNew, fbNew * 380, fbNew*380 + 189, fbB + 100, true, []bool{false, true}},
		{"second new round", fbNew + 1, (fbNew + 1) * 380, (fbNew+1)*380 + 189, fbB + 380 + 100, true, []bool{false, true}},
		{"schedule not known", fbNew, fbNew * 380, fbNew*380 + 189, fbB + 100, false, []bool{true, true}},
	} {
		v, err := staking.NewVersions(staking.VersionsOptions{
			Versions:  list,
			Contracts: []staking.Contract{stakingmock.New(), stakingmock.New()},
			Head:      func(context.Context) (uint64, error) { return tc.head, nil },
			Schedule:  func() (config.Schedule, bool) { return sched, tc.known },
			Owed: func() (uint64, uint64, uint64, bool) {
				return tc.round, tc.first, tc.last, true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range tc.blocked {
			var owedErr *staking.OwedRevealError
			err := v.MigrateGuard(context.Background(), i)
			if got := errors.As(err, &owedErr); got != want {
				t.Errorf("%s: version %d: %v, want refused %v", tc.name, i, err, want)
			}
		}
	}
}

// TestPlayableFromFallingLength: with the round length falling from 152
// to 76 at block 1520, the first round of the new epoch plays its check
// from 1520 - 76/2 = 1482, half the shorter length before the epoch. A
// stake updated at 1329 waits 2 x 76 blocks to 1481 and plays (1, 20); one
// updated at 1330 reaches 1482, which MustStake2Rounds refuses
// (D < b - 2L, strictly), so it plays (1, 21). Mutations caught: the play
// check of a first round with the old length; the boundary taken as
// at most instead of below.
func TestPlayableFromFallingLength(t *testing.T) {
	t.Parallel()

	sched, err := config.ScheduleOf(152, []config.ContractVersion{{}, {Address: newStaking, FromBlock: 1520, RoundLength: 76}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		block uint64
		round uint64
	}{
		{1329, 20},
		{1330, 21},
	} {
		if e, r, ok := staking.PlayableFrom(sched, tc.block, 1520); !ok || e != 1 || r != tc.round {
			t.Errorf("stake updated at %d: (%d, %d) %v, want (1, %d)", tc.block, e, r, ok, tc.round)
		}
	}
}
