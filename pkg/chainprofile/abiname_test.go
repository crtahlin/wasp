// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	sio "github.com/ethersphere/go-storage-incentives-abi/abi"
	abimain "github.com/ethersphere/go-storage-incentives-abi/abi_main"
	abitest "github.com/ethersphere/go-storage-incentives-abi/abi_test"
)

// The ABI names GET /chain reports: each compiled-in ABI gives the name
// of profile.go's ABI constants, on mainnet and on Sepolia, and any other
// ABI gives "unnamed" (#916).
func TestABINames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		abi, want string
	}{
		{abimain.RedistributionABIv0_9_4, chainprofile.ABIV094},
		{abimain.RedistributionABIv0_9_5, chainprofile.ABIV095},
		{abitest.RedistributionABIv0_9_3_rc5, chainprofile.ABIV094},
		{abitest.RedistributionABIv0_9_5_rc1, chainprofile.ABIV095},
		{config.Mainnet.RedistributionVersions[0].ABI, chainprofile.ABIV094},
		{config.Mainnet.RedistributionVersions[1].ABI, chainprofile.ABIV095},
		{config.Testnet.RedistributionVersions[0].ABI, chainprofile.ABIV094},
		{config.Testnet.RedistributionVersions[1].ABI, chainprofile.ABIV095},
		{sio.MainnetPostageStampABI, "unnamed"},
		{"", "unnamed"},
	} {
		if got := chainprofile.RedistributionABIName(tc.abi); got != tc.want {
			t.Errorf("redistribution ABI of %.40q: name %q, want %q", tc.abi, got, tc.want)
		}
	}

	// both names stand for the one staking ABI (profile.go), so it reports
	// the first of them
	for _, a := range []string{abimain.StakingABIv0_9_4, abimain.StakingABIv0_9_5, config.Mainnet.StakingVersions[0].ABI, config.Testnet.StakingVersions[0].ABI} {
		if got := chainprofile.StakingABIName(a); got != chainprofile.ABIV094 {
			t.Errorf("staking ABI of %.40q: name %q, want %q", a, got, chainprofile.ABIV094)
		}
	}
	if got := chainprofile.StakingABIName(sio.MainnetPostageStampABI); got != "unnamed" {
		t.Errorf("another ABI: staking name %q, want unnamed", got)
	}
}
