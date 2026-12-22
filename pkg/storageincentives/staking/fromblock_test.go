// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package staking_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
)

// A staking and redistribution switch with a change from 152 to 380
// blocks per round at block fbB (#1026): the last old round is
// (0, fbLast), the first new one (1, fbNew).
const (
	fbB    = 50_157_720
	fbLast = 329_984
	fbNew  = 131_994
)

func fromBlockVersions(t *testing.T, head *atomic.Uint64, contracts []staking.Contract) *staking.Versions {
	t.Helper()
	list := []config.ContractVersion{
		{Address: oldStaking, ABI: "[]"},
		{Address: newStaking, ABI: "[]", FromBlock: fbB, RoundLength: 380},
	}
	sched, err := config.ScheduleOf(152, []config.ContractVersion{{Address: oldStaking}, {Address: newStaking, FromBlock: fbB, RoundLength: 380}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: contracts,
		Compiled:  list,
		Linked:    func(context.Context, int) bool { return true },
		Head:      func(context.Context) (uint64, error) { return head.Load(), nil },
		Schedule:  func() (config.Schedule, bool) { return sched, true },
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestStakingSelectionAcrossFromBlockSwitch: with a staking switch at a
// from-block switch point where the round length rises, the freeze read
// asks the version of the round of the block asked, the current version
// changes at block B, and the deposit target is the new version from four
// rounds before B counted with the schedule, (0, fbLast-3), not before.
// The round numbers fall at B, so a selection by round number would pick
// the old version for every new round. Mutation caught: staking selected
// by round number without the schedule's epoch.
func TestStakingSelectionAcrossFromBlockSwitch(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		calls []string
		head  atomic.Uint64
	)
	v := fromBlockVersions(t, &head, []staking.Contract{
		frozenRecorder{name: "old", calls: &calls, mu: &mu},
		frozenRecorder{name: "new", calls: &calls, mu: &mu},
	})
	ctx := context.Background()

	for _, b := range []uint64{fbB - 1, fbB, fbB + 380*5} {
		if _, err := v.IsOverlayFrozen(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 3 || calls[0] != "old" || calls[1] != "new" || calls[2] != "new" {
		t.Fatalf("freeze reads went to %v, want [old new new]", calls)
	}

	head.Store(fbB - 1)
	if cur, err := v.Current(ctx); err != nil || cur.Index != 0 {
		t.Fatalf("current at B-1: %d %v", cur.Index, err)
	}
	head.Store(fbB)
	if cur, err := v.Current(ctx); err != nil || cur.Index != 1 {
		t.Fatalf("current at B: %d %v", cur.Index, err)
	}

	for _, tc := range []struct {
		round uint64
		want  int
	}{
		{fbLast - 4, 0},
		{fbLast - 3, 1},
	} {
		head.Store(tc.round * 152)
		if i, err := v.TargetIndex(ctx); err != nil || i != tc.want {
			t.Errorf("deposit target at round %d: %d %v, want %d", tc.round, i, err, tc.want)
		}
	}
}

// TestWithinLeadOnRisingLength: four rounds are too few when the round
// length rises at the switch. At the first block of (0, S-5), five rounds
// before B, an update mined in the next block first plays (1, fbNew+1),
// one round after the switch round, because the new contract waits
// 2 x 380 blocks; so a start-up update is held back from there. At the
// first block of (0, S-6) it still reaches the switch round, but not from
// the second half of that round. With 152-block rounds only, the window is
// the spec's four rounds. Mutation caught: WithinLead counting four rounds
// only (#1025 review).
func TestWithinLeadOnRisingLength(t *testing.T) {
	t.Parallel()

	var head atomic.Uint64
	v := fromBlockVersions(t, &head, []staking.Contract{frozenRecorder{}, frozenRecorder{}})
	sched, err := config.ScheduleOf(152, []config.ContractVersion{{}, {Address: newStaking, FromBlock: fbB, RoundLength: 380}})
	if err != nil {
		t.Fatal(err)
	}
	const s = fbLast + 1
	for _, tc := range []struct {
		block  uint64
		within bool
	}{
		{(s - 6) * 152, false},
		{(s-6)*152 + 100, true},
		{(s - 5) * 152, true},
	} {
		head.Store(tc.block)
		within, err := v.WithinLead(context.Background(), 1)
		if err != nil || within != tc.within {
			e, r, _ := staking.PlayableFrom(sched, tc.block+1, fbB)
			t.Errorf("block %d: WithinLead %v %v, want %v; an update then first plays (%d, %d)", tc.block, within, err, tc.within, e, r)
		}
	}
	if e, r, ok := staking.PlayableFrom(sched, (s-5)*152+1, fbB); !ok || e != 1 || r != fbNew+1 {
		t.Fatalf("an update at (0, S-5) first plays (%d, %d), want (1, %d)", e, r, fbNew+1)
	}

	// one length: the spec's four rounds
	list := []config.ContractVersion{{Address: oldStaking, ABI: "[]"}, {Address: newStaking, ABI: "[]", FromRound: switchRound}}
	one, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{frozenRecorder{}, frozenRecorder{}},
		Head:      func(context.Context) (uint64, error) { return head.Load(), nil },
		Schedule:  sched152,
	})
	if err != nil {
		t.Fatal(err)
	}
	for r, want := range map[uint64]bool{switchRound - 5: false, switchRound - 4: true} {
		head.Store(r*roundLength + 100)
		if within, err := one.WithinLead(context.Background(), 1); err != nil || within != want {
			t.Errorf("one length, round %d: %v %v, want %v", r, within, err, want)
		}
	}
}

// TestPlayableFromAcrossLengthChange: a deposit made in the first block of
// round (0, fbLast-3), four rounds before B, can first play (1, fbNew+1)
// on the new contract: MustStake2Rounds counts 2 x 380 blocks there, which
// rules out (1, fbNew), whose play check starts 76 blocks before B. With
// one epoch the first playable round is c+3 in the first half of round c
// and c+4 in the second. Mutation caught: counting the wait with the old
// length.
func TestPlayableFromAcrossLengthChange(t *testing.T) {
	t.Parallel()

	sched, err := config.ScheduleOf(152, []config.ContractVersion{{}, {Address: newStaking, FromBlock: fbB, RoundLength: 380}})
	if err != nil {
		t.Fatal(err)
	}
	d := uint64((fbLast-3)*152 + 1)
	if e, r, ok := staking.PlayableFrom(sched, d, fbB); !ok || e != 1 || r != fbNew+1 {
		t.Fatalf("across the length change: (%d, %d) %v, want (1, %d)", e, r, ok, fbNew+1)
	}
	one := config.OneEpoch(152)
	if e, r, ok := staking.PlayableFrom(one, 100*152+10, 0); !ok || e != 0 || r != 103 {
		t.Fatalf("first half: (%d, %d) %v, want (0, 103)", e, r, ok)
	}
	if e, r, ok := staking.PlayableFrom(one, 100*152+100, 0); !ok || e != 0 || r != 104 {
		t.Fatalf("second half: (%d, %d) %v, want (0, 104)", e, r, ok)
	}
	if _, r, _ := staking.PlayableFrom(one, 100*152+10, 104*152); r != 104 {
		t.Fatalf("not before the switch: %d, want 104", r)
	}
}
