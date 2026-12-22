// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
)

// TestStakeSwitchWarning: from 4 rounds before a staking switch, while the
// node has no stake in the version that plays from it, one warning per
// round names the switch round and the earliest round a deposit made now
// could play on the new contract: c+3 when the next block is in the first
// half of round c, c+4 otherwise, and never before the switch round (#914
// spec, sections 2.1 and 2.2). Before that window,
// from the switch round on, and with stake there, nothing is logged.
// Mutations caught: no once-per-round limit; the window or the stake
// condition dropped.
func TestStakeSwitchWarning(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		sent []string
		head lockedHead
	)
	next := &updateRecorder{name: "new", sent: &sent, mu: &mu}
	si := chainprofile.StorageIncentives{BlocksPerRound: 152}
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  stakeList(),
		Contracts: []staking.Contract{&updateRecorder{name: "old", stake: 1e17, sent: &sent, mu: &mu}, next},
		Head:      head.get,
		Schedule:  stakingSchedule(si, []config.ContractVersion{{}}, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := &stakeSwitchWarner{versions: v, logger: log.NewLogger("test", log.WithSink(&buf)).Register()}
	warnings := func() []string {
		var out []string
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.Contains(l, "staking switch coming") {
				out = append(out, l)
			}
		}
		return out
	}

	head.set((stakeSwitch - 5) * 152)
	w.check(t.Context())
	if n := len(warnings()); n != 0 {
		t.Fatalf("S-5: %d warnings", n)
	}
	head.set((stakeSwitch - 4) * 152)
	w.check(t.Context())
	w.check(t.Context())
	ws := warnings()
	if len(ws) != 1 || !strings.Contains(ws[0], `"switch_round"=1000`) || !strings.Contains(ws[0], `"earliest_round"=1000`) || !strings.Contains(ws[0], `"level"="warning"`) {
		t.Fatalf("S-4: %v", ws)
	}
	head.set((stakeSwitch-3)*152 + 100)
	w.check(t.Context())
	if ws = warnings(); len(ws) != 2 || !strings.Contains(ws[1], `"earliest_round"=1001`) {
		t.Fatalf("S-3, second half: %v", ws)
	}
	head.set(stakeSwitch * 152)
	w.check(t.Context())
	if n := len(warnings()); n != 2 {
		t.Fatalf("from S: %d warnings", n)
	}
	mu.Lock()
	next.stake = 1
	mu.Unlock()
	head.set((stakeSwitch - 2) * 152)
	w.check(t.Context())
	if n := len(warnings()); n != 2 {
		t.Fatalf("with stake on the new version: %d warnings", n)
	}
}

type lockedHead struct {
	mu sync.Mutex
	b  uint64
}

func (h *lockedHead) set(b uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.b = b
}

func (h *lockedHead) get(context.Context) (uint64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b, nil
}

// TestStakeSwitchWarningAcrossLengthChange: with a staking switch at a
// from-block switch point where the round length rises from 152 to 380,
// the new contract's wait of 2 x 380 blocks needs more than four rounds of
// notice. The warning starts in the last round in which a deposit is sure
// to reach the switch round, (0, 329978), seven rounds before B, naming
// the switch as (1, 131994) and that round as the earliest; four rounds
// before B, at (0, 329981), a deposit can first play (1, 131995) (#1025
// with #1026 and the review of #1033). Mutations caught: the window of
// four rounds only; counting the wait with the old length.
func TestStakeSwitchWarningAcrossLengthChange(t *testing.T) {
	t.Parallel()

	const b = 50_157_720
	var (
		mu   sync.Mutex
		sent []string
		head lockedHead
	)
	redist := []config.ContractVersion{{}, {Address: stakeNew, FromBlock: b, RoundLength: 380}}
	list := []config.ContractVersion{
		{Address: stakeOld, ABI: config.Mainnet.StakingVersions[0].ABI},
		{Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromBlock: b, RoundLength: 380},
	}
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{&updateRecorder{name: "old", stake: 1e17, sent: &sent, mu: &mu}, &updateRecorder{name: "new", sent: &sent, mu: &mu}},
		Head:      head.get,
		Schedule:  stakingSchedule(chainprofile.StorageIncentives{BlocksPerRound: 152}, redist, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := &stakeSwitchWarner{versions: v, logger: log.NewLogger("test", log.WithSink(&buf)).Register()}

	head.set(329_977 * 152)
	w.check(t.Context())
	if strings.Contains(buf.String(), "staking switch coming") {
		t.Fatalf("eight rounds before B: %s", buf.String())
	}
	head.set(329_978 * 152)
	w.check(t.Context())
	for _, want := range []string{`"switch_epoch"=1`, `"switch_round"=131994`, `"earliest_epoch"=1`, `"earliest_round"=131994`, `"epoch"=0`, `"round"=329978`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("seven rounds before B: warning lacks %s:\n%s", want, buf.String())
		}
	}
	buf.Reset()
	head.set(329_981 * 152)
	w.check(t.Context())
	if !strings.Contains(buf.String(), `"earliest_round"=131995`) {
		t.Errorf("four rounds before B:\n%s", buf.String())
	}
}

// TestStakingSchedule: the staking selection uses the round tracker's
// schedule once it knows epoch 0's length, a stated length's schedule
// before that, and none with auto before the length is learned, never a
// guessed 152. Mutation caught: falling back to a default length with
// auto.
func TestStakingSchedule(t *testing.T) {
	t.Parallel()

	var l uint64
	tracker := func() (config.Schedule, bool) { return config.OneEpoch(l), true }
	auto := stakingSchedule(chainprofile.StorageIncentives{Auto: true}, []config.ContractVersion{{}}, tracker)
	if _, ok := auto(); ok {
		t.Fatal("auto with no learned length gives a schedule")
	}
	l = 380
	if s, ok := auto(); !ok || s.Length(0) != 380 {
		t.Fatalf("auto with a learned length: %d %v", s.Length(0), ok)
	}
	l = 0
	redist := []config.ContractVersion{{}, {Address: stakeNew, FromBlock: 76 * 380, RoundLength: 380}}
	s, ok := stakingSchedule(chainprofile.StorageIncentives{BlocksPerRound: 76}, redist, tracker)()
	if !ok || s.Length(0) != 76 || s.Epochs() != 2 || s.Length(1) != 380 {
		t.Fatalf("stated length: %v, %d epochs", ok, s.Epochs())
	}
}

// TestStakingLinkedComparesAddress: a staking version's link check passes
// only when the Redistribution of its switch point answers Stakes() with
// that version's address. Mutation caught: dropping the comparison.
func TestStakingLinkedComparesAddress(t *testing.T) {
	t.Parallel()

	cfg := config.Mainnet
	cfg.StakingVersions = []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromRound: config.Mainnet.RedistributionVersions[1].FromRound}}
	for _, tc := range []struct {
		answer common.Address
		want   bool
	}{
		{stakeNew, true},
		{config.Mainnet.StakingVersions[0].Address, false},
	} {
		reads := &linkReads{answers: map[string]common.Address{"Stakes": tc.answer}}
		links := newContractLinks(reads, cfg, nil, log.Noop, chaincheck.NewFailures())
		if got := links.stakingLinked(t.Context(), 1); got != tc.want {
			t.Errorf("Stakes() answered %s: linked %v, want %v", tc.answer, got, tc.want)
		}
	}
}
