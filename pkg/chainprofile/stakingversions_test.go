// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// The compiled-in values of today, written out, so that a change of a
// preset is a change of this test too (#1025, the #914 spec, section 1).
var (
	gnosisStaking   = common.HexToAddress("0xda2a16EE889E7F04980A8d597b48c8D51B9518F4")
	gnosisRedistV0  = common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")
	gnosisRedistV1  = common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")
	sepoliaStaking  = common.HexToAddress("0xEEF13Ef9eD9cDD169701eeF3cd832df298dD1bB4")
	sepoliaRedistV0 = common.HexToAddress("0x5b718E36F5Ce2F2F7e25A397040436Ce6af3e89e")
	sepoliaRedistV1 = common.HexToAddress("0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea")
	profileStaking  = common.HexToAddress("0x6000000000000000000000000000000000000006")
)

type point struct {
	addr  common.Address
	round uint64
}

func points(vs []config.ContractVersion) []point {
	out := make([]point, 0, len(vs))
	for _, v := range vs {
		out = append(out, point{v.Address, v.FromRound})
	}
	return out
}

func samePoints(a, b []point) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPresetsUnchanged: every preset's redistribution and staking lists
// equal a literal copy of today's (guard). The postage list is 914-C's.
func TestPresetsUnchanged(t *testing.T) {
	t.Parallel()

	want := map[string]struct{ redist, staking []point }{
		chainprofile.PresetGnosis: {
			redist:  []point{{gnosisRedistV0, 0}, {gnosisRedistV1, 329983}},
			staking: []point{{gnosisStaking, 0}},
		},
		chainprofile.PresetGnosisEEZ: {
			redist:  []point{{gnosisRedistV0, 0}, {gnosisRedistV1, 329983}},
			staking: []point{{gnosisStaking, 0}},
		},
		chainprofile.PresetSepolia: {
			redist:  []point{{sepoliaRedistV0, 0}, {sepoliaRedistV1, 81023}},
			staking: []point{{sepoliaStaking, 0}},
		},
		chainprofile.PresetEthereum: {},
	}
	for _, name := range chainprofile.Presets() {
		p, ok := chainprofile.Preset(name)
		w, known := want[name]
		if !ok || !known {
			t.Errorf("preset %s: not in this test", name)
			continue
		}
		if got := points(p.Contracts.RedistributionVersions); !samePoints(got, w.redist) {
			t.Errorf("%s redistribution list %v, want %v", name, got, w.redist)
		}
		if got := points(p.Contracts.StakingVersions); !samePoints(got, w.staking) {
			t.Errorf("%s staking list %v, want %v", name, got, w.staking)
		}
	}

	// custom: a network ID without a fixed chain keeps empty lists
	res, _ := load(t, "", 4242, chainprofile.Flags{})
	if c := res.Profile.Contracts; len(c.RedistributionVersions) != 0 || len(c.StakingVersions) != 0 {
		t.Errorf("custom lists %v %v", c.RedistributionVersions, c.StakingVersions)
	}
}

// TestProfileListExtendsCompiled: on chain 100 a list equal to the
// compiled-in one plus a third entry loads; a longer one that drops the
// 329983 entry is refused naming it (rule V3). A shorter list is refused as
// before. Mutation caught: V3 back to the length rule.
func TestProfileListExtendsCompiled(t *testing.T) {
	t.Parallel()

	third := common.HexToAddress("0x7000000000000000000000000000000000000007")
	entry := func(a common.Address, abi string, round int) string {
		return "      - {address: \"" + a.Hex() + "\", abi: " + abi + ", from-round: " + strconv.Itoa(round) + "}\n"
	}
	head := "base: gnosis\ncontracts:\n  redistribution:\n    versions:\n"

	res, _ := load(t, writeFile(t, head+entry(gnosisRedistV0, "v0.9.4", 0)+entry(gnosisRedistV1, "v0.9.5", 329983)+entry(third, "v0.9.5", 400000)), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("compiled-in list plus a third entry: refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(100)
	if got := points(cfg.RedistributionVersions); !samePoints(got, []point{{gnosisRedistV0, 0}, {gnosisRedistV1, 329983}, {third, 400000}}) {
		t.Fatalf("list %v", got)
	}

	// a zero address inside the compiled-in part is filled from it
	res, _ = load(t, writeFile(t, head+entry(common.Address{}, "v0.9.4", 0)+entry(gnosisRedistV1, "v0.9.5", 329983)+entry(third, "v0.9.5", 400000)), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("zero address in the compiled-in part: refused: %v", res.Pending)
	}
	cfg, _ = res.Profile.ChainConfig(100)
	if cfg.RedistributionVersions[0].Address != gnosisRedistV0 {
		t.Fatalf("version 0 not filled: %v", points(cfg.RedistributionVersions))
	}

	res, _ = load(t, writeFile(t, head+entry(gnosisRedistV0, "v0.9.4", 0)+entry(third, "v0.9.5", 400000)+entry(gnosisRedistV1, "v0.9.5", 500000)), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "329983") || !strings.Contains(res.Pending.Error(), "must start with the compiled-in list") {
		t.Fatalf("longer list without the 329983 entry: pending %v", res.Pending)
	}

	res, _ = load(t, writeFile(t, head+entry(gnosisRedistV0, "v0.9.4", 0)), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "1 entries, but chain 100 has 2 compiled-in versions") {
		t.Fatalf("shorter list: pending %v", res.Pending)
	}
}

// TestStakingTwoEntriesAccepted: a two-entry staking list at a
// redistribution switch point loads; at another point it is refused with
// the entry and the nearest switch point named (rule V2). Replaces
// TestStakingTwoEntriesRefused (#948): staking switches with 914-A.
// Mutation caught: V2 removed.
func TestStakingTwoEntriesAccepted(t *testing.T) {
	t.Parallel()

	file := func(round string) string {
		return `base: gnosis
contracts:
  staking:
    versions:
      - {address: "` + gnosisStaking.Hex() + `", abi: v0.9.4, from-round: 0}
      - {address: "` + profileStaking.Hex() + `", abi: v0.9.4, from-round: ` + round + `}
`
	}
	res, _ := load(t, writeFile(t, file("329983")), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("at the switch point 329983: refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(100)
	if got := points(cfg.StakingVersions); !samePoints(got, []point{{gnosisStaking, 0}, {profileStaking, 329983}}) {
		t.Fatalf("staking list %v", got)
	}

	res, _ = load(t, writeFile(t, file("400000")), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "contracts.staking.versions[1]") || !strings.Contains(res.Pending.Error(), "nearest redistribution switch point is round 329983") {
		t.Fatalf("at round 400000: pending %v", res.Pending)
	}
	if res.Profile.Source != chainprofile.SourceNetworkID {
		t.Errorf("the refused file was used: %s", res.Profile.Source)
	}

	// a longer staking list must keep the compiled-in version 0 (V3)
	other := `base: gnosis
contracts:
  staking:
    versions:
      - {address: "` + profileStaking.Hex() + `", abi: v0.9.4, from-round: 0}
      - {address: "` + gnosisStaking.Hex() + `", abi: v0.9.4, from-round: 329983}
`
	res, _ = load(t, writeFile(t, other), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "contracts.staking.versions[0]") {
		t.Fatalf("longer staking list with another version 0: pending %v", res.Pending)
	}

	// a chain without a compiled-in list: the switch point comes from the
	// file's own redistribution list (26 in versions-local.yaml)
	local := filepath.Join("testdata", "versions-local.yaml")
	// CRLF on a Windows checkout
	body := strings.ReplaceAll(readFile(t, local), "\r\n", "\n")
	stakingAt := func(round string) string {
		return strings.Replace(body, "        from-round: 0\ntokens:", "        from-round: 0\n      - address: \"0x1000000000000000000000000000000000000007\"\n        abi: v0.9.4\n        from-round: "+round+"\ntokens:", 1)
	}
	res, _ = load(t, writeFile(t, stakingAt("26")), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("custom chain at 26: refused: %v", res.Pending)
	}
	cfg, _ = res.Profile.ChainConfig(12345)
	if len(cfg.StakingVersions) != 2 || cfg.StakingVersions[1].FromRound != 26 {
		t.Fatalf("custom chain staking list %v", points(cfg.StakingVersions))
	}
	res, _ = load(t, writeFile(t, stakingAt("9")), 4242, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "nearest redistribution switch point is round 26") {
		t.Fatalf("custom chain at 9: pending %v", res.Pending)
	}
}

// TestProfilesLoadingTodayStillLoad: every profile file in testdata, the
// test fixtures, a same-length list with other addresses and the
// single-address overrides load with the lists main gives (guard).
// Mutation caught: V3 applied to lists of the compiled-in length.
func TestProfilesLoadingTodayStillLoad(t *testing.T) {
	t.Parallel()

	own := common.HexToAddress("0x6000000000000000000000000000000000000006")
	later := common.HexToAddress("0x6100000000000000000000000000000000000061")
	override := common.HexToAddress("0x4000000000000000000000000000000000000004")
	local := []point{{common.HexToAddress("0x1000000000000000000000000000000000000002"), 0}, {common.HexToAddress("0x1000000000000000000000000000000000000005"), 26}}
	localStaking := []point{{common.HexToAddress("0x1000000000000000000000000000000000000003"), 0}}
	gnosis := []point{{gnosisRedistV0, 0}, {gnosisRedistV1, 329983}}

	for _, tc := range []struct {
		name           string
		setting        string
		chain          int64
		redist, stakes []point
	}{
		{"versions-local.yaml", filepath.Join("testdata", "versions-local.yaml"), 12345, local, localStaking},
		{"localchain-switch.yaml", filepath.Join("testdata", "localchain-switch.yaml"), 12345, nil, nil},
		{"versions-gnosis.yaml", filepath.Join("testdata", "versions-gnosis.yaml"), 100, gnosis, []point{{gnosisStaking, 0}}},
		{"single-address-gnosis.yaml", filepath.Join("testdata", "single-address-gnosis.yaml"), 100, nil, []point{{gnosisStaking, 0}}},
		{"other-chain.yaml", filepath.Join("testdata", "other-chain.yaml"), 4242, nil, nil},
		{"fullFile", writeFile(t, fullFile), 12345, []point{{common.HexToAddress("0x1000000000000000000000000000000000000002"), 0}}, []point{{common.HexToAddress("0x1000000000000000000000000000000000000003"), 0}}},
		{"same-length list, other addresses", writeFile(t, "base: gnosis\ncontracts:\n  redistribution:\n    versions:\n      - {address: \""+own.Hex()+"\", abi: v0.9.4, from-round: 0}\n      - {address: \""+later.Hex()+"\", abi: v0.9.5, from-round: 400000}\n"), 100, []point{{own, 0}, {later, 400000}}, []point{{gnosisStaking, 0}}},
		{"same-length staking list, another address", writeFile(t, "base: gnosis\ncontracts:\n  staking:\n    versions:\n      - {address: \""+own.Hex()+"\", abi: v0.9.4, from-round: 0}\n"), 100, gnosis, []point{{own, 0}}},
		{"single redistribution address", writeFile(t, "base: gnosis\ncontracts:\n  redistribution: {address: \""+override.Hex()+"\"}\n"), 100, []point{{override, 0}, {gnosisRedistV1, 329983}}, []point{{gnosisStaking, 0}}},
		{"single staking address", writeFile(t, "base: gnosis\ncontracts:\n  staking: {address: \""+override.Hex()+"\"}\n"), 100, gnosis, []point{{override, 0}}},
		{"sepolia preset", chainprofile.PresetSepolia, 11155111, []point{{sepoliaRedistV0, 0}, {sepoliaRedistV1, 81023}}, []point{{sepoliaStaking, 0}}},
	} {
		res, _ := load(t, tc.setting, 1, chainprofile.Flags{})
		if res.Pending != nil {
			t.Errorf("%s: refused: %v", tc.name, res.Pending)
			continue
		}
		cfg, _ := res.Profile.ChainConfig(tc.chain)
		if tc.redist != nil && !samePoints(points(cfg.RedistributionVersions), tc.redist) {
			t.Errorf("%s: redistribution list %v, want %v", tc.name, points(cfg.RedistributionVersions), tc.redist)
		}
		if tc.stakes != nil && !samePoints(points(cfg.StakingVersions), tc.stakes) {
			t.Errorf("%s: staking list %v, want %v", tc.name, points(cfg.StakingVersions), tc.stakes)
		}
	}

	// the staking-address flag replaces version 0, as before
	res, _ := load(t, "", 1, chainprofile.Flags{StakingAddress: override.Hex()})
	if res.Pending != nil {
		t.Fatalf("staking-address flag: refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(100)
	if !samePoints(points(cfg.StakingVersions), []point{{override, 0}}) {
		t.Errorf("staking-address flag: %v", points(cfg.StakingVersions))
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
