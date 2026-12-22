// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
)

// TestStakeSwitchWarningOncePerRoundOfEachEpoch: the warning is limited to
// one per round, a round named by its epoch and number. With rounds of 2
// blocks to block 6 and of 3 blocks from it, the last old round and the
// first new round are both number 2, (0, 2) and (1, 2); a staking switch at
// block 12 is within the window in both, so each gets its warning.
// Mutation caught: the once-per-round limit comparing round numbers only.
func TestStakeSwitchWarningOncePerRoundOfEachEpoch(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		sent []string
		head lockedHead
	)
	redist := []config.ContractVersion{
		{},
		{Address: stakeOld, FromBlock: 6, RoundLength: 3},
		{Address: stakeNew, FromBlock: 12, RoundLength: 3},
	}
	list := []config.ContractVersion{
		{Address: stakeOld, ABI: config.Mainnet.StakingVersions[0].ABI},
		{Address: stakeNew, ABI: config.Mainnet.StakingVersions[0].ABI, FromBlock: 12, RoundLength: 3},
	}
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{&updateRecorder{name: "old", stake: 1, sent: &sent, mu: &mu}, &updateRecorder{name: "new", sent: &sent, mu: &mu}},
		Head:      head.get,
		Schedule:  stakingSchedule(chainprofile.StorageIncentives{BlocksPerRound: 2}, redist, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := &stakeSwitchWarner{versions: v, logger: log.NewLogger("test", log.WithSink(&buf)).Register()}
	head.set(4)
	w.check(t.Context())
	head.set(6)
	w.check(t.Context())
	if n := strings.Count(buf.String(), "staking switch coming"); n != 2 {
		t.Fatalf("%d warnings, want one in (0, 2) and one in (1, 2):\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), `"epoch"=1 "round"=2`) {
		t.Fatalf("no warning in (1, 2):\n%s", buf.String())
	}
}
