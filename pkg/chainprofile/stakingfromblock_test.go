// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chainprofile"
)

// stakingFromBlock is epochFile with a redistribution entry from block
// 50,157,720 with 380-block rounds, and a staking list whose second entry
// starts at the given block with the given round length.
func stakingFromBlock(block, length string) string {
	body := epochFile("152", epochEntry("from-block", 50_157_720, "380"))
	return strings.Replace(body, `  staking:
    address: "0x1000000000000000000000000000000000000003"`, `  staking:
    versions:
      - address: "0x1000000000000000000000000000000000000003"
        abi: v0.9.4
        from-round: 0
      - address: "0x1000000000000000000000000000000000000007"
        abi: v0.9.4
        from-block: `+block+`
        round-length: `+length, 1)
}

// TestStakingFromBlockAtSwitchPoint: a staking entry may start at a
// redistribution from-block switch point with the same round length (rule
// V2 in the from-block form, #1025 with #1026); at another block it is
// refused naming the nearest from-block switch point, and with another
// round length it is refused naming both. Mutation caught: V2 checking
// from-round entries only.
func TestStakingFromBlockAtSwitchPoint(t *testing.T) {
	t.Parallel()

	res, _ := load(t, writeFile(t, stakingFromBlock("50157720", "380")), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("at the switch block: refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(4242)
	if len(cfg.StakingVersions) != 2 || cfg.StakingVersions[1].FromBlock != 50_157_720 {
		t.Fatalf("staking list %+v", cfg.StakingVersions)
	}

	res, _ = load(t, writeFile(t, stakingFromBlock("50158480", "380")), 4242, chainprofile.Flags{})
	if msg := pendingText(res); !strings.Contains(msg, "contracts.staking.versions[1]") || !strings.Contains(msg, "nearest redistribution switch point is block 50157720") {
		t.Fatalf("at another block: %q", msg)
	}

	res, _ = load(t, writeFile(t, stakingFromBlock("50157720", "760")), 4242, chainprofile.Flags{})
	if msg := pendingText(res); !strings.Contains(msg, "round-length 760") || !strings.Contains(msg, "round-length 380") {
		t.Fatalf("with another round length: %q", msg)
	}
}
