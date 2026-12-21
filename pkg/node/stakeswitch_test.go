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
// could play: c+3 when the next block is in the first half of round c,
// c+4 otherwise (#914 spec, sections 2.1 and 2.2). Before that window,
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
	none := func() uint64 { return 0 }
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:     stakeList(),
		Contracts:    []staking.Contract{&updateRecorder{name: "old", stake: 1e17, sent: &sent, mu: &mu}, next},
		Head:         head.get,
		RoundOf:      stakingRoundOf(si, none),
		PlayableFrom: stakingPlayableFrom(si, none),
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
	if len(ws) != 1 || !strings.Contains(ws[0], `"switch_round"=1000`) || !strings.Contains(ws[0], `"earliest_round"=999`) || !strings.Contains(ws[0], `"level"="warning"`) {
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

// TestStakingRoundOf: the staking selection uses the round tracker's
// length once known, a stated length before that, and no round at all
// with auto before the length is learned, never a guessed 152. Mutation
// caught: falling back to a default length with auto.
func TestStakingRoundOf(t *testing.T) {
	t.Parallel()

	var l uint64
	tracker := func() uint64 { return l }
	auto := stakingRoundOf(chainprofile.StorageIncentives{Auto: true}, tracker)
	if _, ok := auto(380 * 10); ok {
		t.Fatal("auto with no learned length gives a round")
	}
	l = 380
	if r, ok := auto(380*10 + 5); !ok || r != 10 {
		t.Fatalf("auto with a learned length: %d %v", r, ok)
	}
	l = 0
	if r, ok := stakingRoundOf(chainprofile.StorageIncentives{BlocksPerRound: 76}, tracker)(76 * 7); !ok || r != 7 {
		t.Fatalf("stated length: %d %v", r, ok)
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
