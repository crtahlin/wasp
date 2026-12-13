// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// TestSwapAddressSetting checks the swap factory and price oracle setting
// the node derives from the flag and the chain profile: the flag as before
// profiles, the profile's address only where it differs from the chain's
// known one, and otherwise empty, so the set-up keeps its default and its
// log line.
func TestSwapAddressSetting(t *testing.T) {
	t.Parallel()

	factory := func(c config.ChainConfig) common.Address { return c.CurrentFactoryAddress }
	other := common.HexToAddress("0x5000000000000000000000000000000000000001")

	for _, tc := range []struct {
		name    string
		flag    string
		profile common.Address
		chainID int64
		want    string
	}{
		{"flag wins", "zz", other, 100, "zz"},
		{"known address on its chain", "", config.Mainnet.CurrentFactoryAddress, 100, ""},
		{"unset on an unknown chain", "", common.Address{}, 77777, ""},
		{"profile address on an unknown chain", "", other, 77777, other.Hex()},
		{"profile address on gnosis", "", other, 100, other.Hex()},
	} {
		if got := swapAddressSetting(tc.flag, tc.profile, tc.chainID, factory); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
