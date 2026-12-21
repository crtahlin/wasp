// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// TestEpochRoundCountsChecked: the block counts inside a phase must fit
// the round length of every epoch, not only of epoch 0 (rule V5), and the
// first block of a new epoch must fit the final epoch 0 length, which a
// flag may set after the profile was read (rule V4). Both refuse the
// start through the deferred refusal, so an owed reveal is still sent.
func TestEpochRoundCountsChecked(t *testing.T) {
	t.Parallel()

	withEpoch := func(l0, l1 uint64) chainprofile.Profile {
		p := chainprofile.Gnosis()
		p.ChainID = 12345
		p.StorageIncentives.BlocksPerRound = l0
		p.Contracts.RedistributionVersions = []config.ContractVersion{
			{Address: common.HexToAddress("0x8000000000000000000000000000000000000001"), ABI: config.Mainnet.RedistributionVersions[0].ABI},
			{Address: common.HexToAddress("0x8000000000000000000000000000000000000002"), ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: 50_157_720, RoundLength: l1},
		}
		return p
	}
	for _, tc := range []struct {
		name    string
		profile chainprofile.Profile
		refusal []string
	}{
		{"a later epoch whose length fits", withEpoch(152, 380), nil},
		{"a later epoch too short for the block counts", withEpoch(152, 24), []string{"epoch 1", "24-block rounds"}},
		{"epoch 0 set to a length B is not a multiple of", withEpoch(100, 380), []string{"100", "380", "50157720"}},
	} {
		p := planLottery(lotteryInputs{profile: tc.profile, chainID: 12345})
		if len(tc.refusal) == 0 {
			if p.refusal != nil {
				t.Errorf("%s: refused: %v", tc.name, p.refusal)
			}
			continue
		}
		if p.refusal == nil {
			t.Errorf("%s: not refused", tc.name)
			continue
		}
		for _, want := range tc.refusal {
			if !strings.Contains(p.refusal.Error(), want) {
				t.Errorf("%s: refusal %q does not name %q", tc.name, p.refusal, want)
			}
		}
	}
}
