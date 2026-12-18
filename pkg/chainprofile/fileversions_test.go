// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	abimain "github.com/ethersphere/go-storage-incentives-abi/abi_main"
)

// TestOverrideEqualToLaterVersionWarns: a single redistribution address
// that is a later version's address would play that contract from round
// 0, before the switch (risk R1 of the #945 spec), so it gives a warning
// notice, from a profile file's address and from the flag alike; the old
// address and an unrelated one give none (#948). Mutation caught:
// comparing the override with version 0 only.
func TestOverrideEqualToLaterVersionWarns(t *testing.T) {
	t.Parallel()

	warnings := func(ns []chainprofile.VersionNotice) []chainprofile.VersionNotice {
		var out []chainprofile.VersionNotice
		for _, n := range ns {
			if n.Warning {
				out = append(out, n)
			}
		}
		return out
	}
	kv := func(n chainprofile.VersionNotice, key string) any {
		for i := 0; i+1 < len(n.KeysAndValues); i += 2 {
			if n.KeysAndValues[i] == key {
				return n.KeysAndValues[i+1]
			}
		}
		return nil
	}

	// from a profile file
	res, _ := load(t, writeFile(t, "base: gnosis\ncontracts:\n  redistribution: {address: \""+vNew.Hex()+"\"}\n"), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	ws := warnings(res.Profile.VersionNotices(100))
	if len(ws) != 1 || kv(ws[0], "version") != 1 || kv(ws[0], "from_round") != uint64(329983) || kv(ws[0], "address") != vNew {
		t.Fatalf("file override with version 1's address: warnings %+v", ws)
	}
	if !strings.Contains(ws[0].Msg, "before the network switches") {
		t.Errorf("warning text %q", ws[0].Msg)
	}

	// from the flag, on the network-ID profile
	res, _ = load(t, "", 1, chainprofile.Flags{RedistributionAddress: vNew.Hex()})
	if ws := warnings(res.Profile.VersionNotices(100)); len(ws) != 1 {
		t.Fatalf("flag override with version 1's address: warnings %+v", ws)
	}

	// the node logs it as a warning
	var buf bytes.Buffer
	for _, n := range res.Profile.VersionNotices(100) {
		n.Log(testLogger(&buf))
	}
	if !strings.Contains(buf.String(), `"level"="warning"`) || !strings.Contains(buf.String(), "before the network switches") {
		t.Errorf("logged:\n%s", buf.String())
	}

	for name, addr := range map[string]common.Address{
		"old address":       vOld,
		"unrelated address": common.HexToAddress("0x4000000000000000000000000000000000000004"),
	} {
		p := chainprofile.Gnosis()
		p.Contracts.Redistribution = addr
		if ws := warnings(p.VersionNotices(100)); len(ws) != 0 {
			t.Errorf("%s: warnings %+v", name, ws)
		}
	}
}

// TestFileVersionsForm: a file without base may give the redistribution
// and staking contracts as versions lists; each entry's abi names its ABI,
// and the node selects the contract by round (#948). Mutations caught:
// keeping the inherited single address (it would replace version 0), and
// dropping the entry ABI.
func TestFileVersionsForm(t *testing.T) {
	t.Parallel()

	res, _ := load(t, filepath.Join("testdata", "versions-local.yaml"), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	cfg, known := res.Profile.ChainConfig(12345)
	if known {
		t.Fatal("chain 12345 is not a compiled-in chain")
	}
	old := common.HexToAddress("0x1000000000000000000000000000000000000002")
	next := common.HexToAddress("0x1000000000000000000000000000000000000005")
	v25, v26 := config.ForRound(cfg.RedistributionVersions, 25), config.ForRound(cfg.RedistributionVersions, 26)
	if v25.Address != old || v25.ABI != abimain.RedistributionABIv0_9_4 || v26.Address != next || v26.ABI != abimain.RedistributionABIv0_9_5 {
		t.Fatalf("redistribution list %v", cfg.RedistributionVersions)
	}
	if len(cfg.StakingVersions) != 1 || cfg.StakingVersions[0].Address != common.HexToAddress("0x1000000000000000000000000000000000000003") || cfg.StakingVersions[0].ABI != abimain.StakingABIv0_9_4 {
		t.Fatalf("staking list %v", cfg.StakingVersions)
	}
	if res.Profile.Contracts.ABI != "" {
		t.Errorf("a file with its own versions keeps the template ABI %q", res.Profile.Contracts.ABI)
	}

	// a base preset's own list is replaced by the file's, and the base's
	// single address does not replace the file's version 0
	own := common.HexToAddress("0x6000000000000000000000000000000000000006")
	res, _ = load(t, writeFile(t, `base: gnosis
contracts:
  redistribution:
    versions:
      - {address: "`+own.Hex()+`", abi: v0.9.4, from-round: 0}
      - {address: "`+vNew.Hex()+`", abi: v0.9.5, from-round: 400000}
`), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	cfg, _ = res.Profile.ChainConfig(100)
	if at(t, cfg, 399999) != own || at(t, cfg, 400000) != vNew || at(t, cfg, 329983) != own {
		t.Fatalf("base gnosis with its own list: %v", cfg.RedistributionVersions)
	}
}

// TestSingleAddressInFileReplacesVersionZero: a file's single address
// replaces version 0 only; the switch round and version 1 stay. A file
// that the profile accepted before #948 loads unchanged. Mutation caught:
// reading a single address as a one-entry list.
func TestSingleAddressInFileReplacesVersionZero(t *testing.T) {
	t.Parallel()

	override := common.HexToAddress("0x4000000000000000000000000000000000000004")
	res, _ := load(t, writeFile(t, "base: gnosis\ncontracts:\n  abi: v0.9.4\n  redistribution: {address: \""+override.Hex()+"\"}\n"), 1, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(100)
	if len(cfg.RedistributionVersions) != 2 || at(t, cfg, 329982) != override || at(t, cfg, 329983) != vNew ||
		config.ForRound(cfg.RedistributionVersions, 329983).FromRound != 329983 {
		t.Fatalf("list %v", cfg.RedistributionVersions)
	}
	if config.ForRound(cfg.RedistributionVersions, 0).ABI != config.Mainnet.RedistributionVersions[0].ABI ||
		config.ForRound(cfg.RedistributionVersions, 329983).ABI != config.Mainnet.RedistributionVersions[1].ABI {
		t.Error("the ABIs of the compiled-in list changed")
	}
}

// TestProfileABINameSetsEntryABI: contracts.abi names the ABI of a
// one-entry list: v0.9.5 on a custom chain gives the v0.9.5
// Redistribution ABI in the entry. On a list with later versions it
// changes nothing (#948). Mutation caught: validating the name without
// using it.
func TestProfileABINameSetsEntryABI(t *testing.T) {
	t.Parallel()

	body := strings.Replace(fullFile, "contracts:\n", "contracts:\n  abi: v0.9.5\n", 1)
	res, _ := load(t, writeFile(t, body), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(12345)
	if len(cfg.RedistributionVersions) != 1 || cfg.RedistributionVersions[0].ABI != abimain.RedistributionABIv0_9_5 {
		t.Fatalf("one-entry list: %d entries, v0.9.5 ABI %v", len(cfg.RedistributionVersions), cfg.RedistributionVersions[0].ABI == abimain.RedistributionABIv0_9_5)
	}
	// v0.9.4 is the ABI the unknown-chain list had before (byte-identical)
	res, _ = load(t, writeFile(t, fullFile), 4242, chainprofile.Flags{})
	cfg, _ = res.Profile.ChainConfig(12345)
	unknown, _ := config.GetByChainID(12345)
	if cfg.RedistributionVersions[0].ABI != unknown.RedistributionVersions[0].ABI {
		t.Error("v0.9.4 changed the ABI of the unknown-chain list")
	}

	// the gnosis preset keeps both entries' own ABIs
	cfg, _ = chainprofile.Gnosis().ChainConfig(100)
	if cfg.RedistributionVersions[1].ABI != abimain.RedistributionABIv0_9_5 || cfg.RedistributionVersions[0].ABI != abimain.RedistributionABIv0_9_4 {
		t.Error("the top-level ABI changed a list with later versions")
	}
}

// TestStakingTwoEntriesRefused: staking does not switch in this build, so
// a two-entry staking list is refused with the #914 message, before the
// list-length check, which would refuse it on chain 100 too but with
// another message (#948, the #945 spec, section 5). The refusal is a
// pending one, raised after the early reveal. Mutation caught: dropping
// the staking-entry check.
func TestStakingTwoEntriesRefused(t *testing.T) {
	t.Parallel()

	staking := config.Mainnet.StakingVersions[0].Address.Hex()
	res, _ := load(t, writeFile(t, `base: gnosis
contracts:
  staking:
    versions:
      - {address: "`+staking+`", abi: v0.9.4, from-round: 0}
      - {address: "0x6000000000000000000000000000000000000006", abi: v0.9.5, from-round: 400000}
`), 1, chainprofile.Flags{})
	if res.Pending == nil || !errors.Is(res.Pending, chainprofile.ErrStakingVersions) || !strings.Contains(res.Pending.Error(), "#914") {
		t.Fatalf("pending %v, want the #914 refusal", res.Pending)
	}
	if strings.Contains(res.Pending.Error(), "same length") {
		t.Errorf("the length check ran on the staking list too: %v", res.Pending)
	}
	if res.Profile.Source != chainprofile.SourceNetworkID {
		t.Errorf("the refused file was used: %s", res.Profile.Source)
	}

	// also on a chain without a compiled-in list
	body := strings.Replace(fullFile, `  staking: {address: "0x1000000000000000000000000000000000000003"}`,
		"  staking:\n    versions:\n      - {address: \"0x1000000000000000000000000000000000000003\", abi: v0.9.4, from-round: 0}\n      - {address: \"0x1000000000000000000000000000000000000007\", abi: v0.9.4, from-round: 9}", 1)
	res, _ = load(t, writeFile(t, body), 4242, chainprofile.Flags{})
	if !errors.Is(res.Pending, chainprofile.ErrStakingVersions) {
		t.Fatalf("custom chain: pending %v", res.Pending)
	}
}

// TestFileVersionRefusals: every problem with a versions list or an ABI
// name refuses the file, with the reason, as a pending refusal (#948).
// Mutations caught: dropping v0.9.5 from the accepted names; skipping
// ValidateContractVersions; leaving the length check out; asking for
// address only in a file without base.
func TestFileVersionRefusals(t *testing.T) {
	t.Parallel()

	entries := func(lines ...string) string {
		return "base: gnosis\ncontracts:\n  redistribution:\n    versions:\n" + strings.Join(lines, "\n") + "\n"
	}
	e0 := `      - {address: "` + vOld.Hex() + `", abi: v0.9.4, from-round: 0}`
	for _, tc := range []struct {
		name, body, want string
	}{
		{"from-round not increasing", entries(e0, `      - {address: "`+vNew.Hex()+`", abi: v0.9.5, from-round: 0}`), "strictly increasing at index 1"},
		{"version 0 not from round 0", entries(`      - {address: "`+vOld.Hex()+`", abi: v0.9.4, from-round: 5}`, `      - {address: "`+vNew.Hex()+`", abi: v0.9.5, from-round: 9}`), "first version must start at round 0"},
		{"zero address at index 1", entries(e0, `      - {address: "0x0000000000000000000000000000000000000000", abi: v0.9.5, from-round: 9}`), "zero address at index 1"},
		{"empty list", "base: gnosis\ncontracts:\n  redistribution:\n    versions: []\n", "empty list"},
		{"missing from-round", entries(e0, `      - {address: "`+vNew.Hex()+`", abi: v0.9.5}`), "versions[1]: must set from-round"},
		{"unknown entry abi", entries(e0, `      - {address: "`+vNew.Hex()+`", abi: v0.9.6, from-round: 9}`), `versions[1].abi: "v0.9.6" is not supported by this build; accepted: v0.9.4, v0.9.5`},
		{"malformed entry address", entries(e0, `      - {address: "0x12", abi: v0.9.5, from-round: 9}`), "versions[1].address"},
		{"address and versions", "base: gnosis\ncontracts:\n  redistribution:\n    address: \"" + vOld.Hex() + "\"\n    versions:\n" + e0 + "\n", "give address or versions, not both"},
		{"list length on chain 100", entries(e0), "1 entries, but chain 100 has 2 compiled-in versions"},
		{"abi next to versions", "base: gnosis\ncontracts:\n  abi: v0.9.4\n  redistribution:\n    versions:\n" + e0 + "\n" + `      - {address: "` + vNew.Hex() + `", abi: v0.9.5, from-round: 329983}` + "\n", "not allowed in a file with a versions list"},
		{"unknown abi", "base: gnosis\ncontracts:\n  abi: v0.9.6\n", `"v0.9.6" is not supported by this build; accepted: v0.9.4, v0.9.5`},
		{"abi of a later version", "base: gnosis\ncontracts:\n  abi: v0.9.5\n", "its version 0 uses v0.9.4"},
		{"abi of a later version on sepolia", "base: sepolia\ncontracts:\n  abi: v0.9.5\n", "its version 0 uses v0.9.4"},
		{"no base, neither form", strings.Replace(fullFile, `  redistribution: {address: "0x1000000000000000000000000000000000000002"}`+"\n", "", 1), "contracts.redistribution.address or contracts.redistribution.versions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, _ := load(t, writeFile(t, tc.body), 1, chainprofile.Flags{})
			if res.Pending == nil || !strings.Contains(res.Pending.Error(), tc.want) {
				t.Fatalf("pending %v, want it to name %q", res.Pending, tc.want)
			}
			var re *chainprofile.RefusalError
			if !errors.As(res.Pending, &re) {
				t.Fatalf("pending %T is not a RefusalError", res.Pending)
			}
			if res.Profile.Source != chainprofile.SourceNetworkID {
				t.Errorf("the refused file was used: %s", res.Profile.Source)
			}
		})
	}
}

// TestFileABINamesLoad: abi v0.9.5 loads where it names version 0's ABI
// (a one-entry list), and v0.9.4 on a base with later versions loads as
// before #948.
func TestFileABINamesLoad(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"v0.9.5 on a custom chain":  strings.Replace(fullFile, "contracts:\n", "contracts:\n  abi: v0.9.5\n", 1),
		"v0.9.4 on gnosis":          "base: gnosis\ncontracts:\n  abi: v0.9.4\n",
		"v0.9.4 on sepolia":         "base: sepolia\ncontracts:\n  abi: v0.9.4\n",
		"v0.9.5 on another chain":   "base: gnosis\nchain-id: 4242\ncontracts:\n  abi: v0.9.5\n",
		"staking one-entry list":    "base: gnosis\ncontracts:\n  staking:\n    versions:\n      - {address: \"" + config.Mainnet.StakingVersions[0].Address.Hex() + "\", abi: v0.9.5, from-round: 0}\n",
		"versions without base abi": "base: sepolia\ncontracts:\n  redistribution:\n    versions:\n      - {address: \"" + config.Testnet.RedistributionVersions[0].Address.Hex() + "\", abi: v0.9.4, from-round: 0}\n      - {address: \"" + config.Testnet.RedistributionVersions[1].Address.Hex() + "\", abi: v0.9.5, from-round: 81023}\n",
	} {
		res, _ := load(t, writeFile(t, body), 1, chainprofile.Flags{})
		if res.Pending != nil {
			t.Errorf("%s: refused: %v", name, res.Pending)
		}
	}
}

// TestTestdataProfilesLoad loads every profile file in testdata, which
// holds the examples the documentation shows, and checks the switch round
// each one gives (#948).
func TestTestdataProfilesLoad(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob(filepath.Join("testdata", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	switchAt := map[string]struct {
		chain int64
		round uint64
	}{
		"versions-local.yaml":        {12345, 26},
		"versions-gnosis.yaml":       {100, 329983},
		"single-address-gnosis.yaml": {100, 329983},
		"other-chain.yaml":           {4242, 0},
		// written by scripts/localchain's profile_yaml; its unit test
		// compares the output with this file
		"localchain-switch.yaml": {12345, 26},
	}
	for _, f := range files {
		res, _ := load(t, f, 1, chainprofile.Flags{})
		if res.Pending != nil {
			t.Errorf("%s: refused: %v", f, res.Pending)
			continue
		}
		want, ok := switchAt[filepath.Base(f)]
		if !ok {
			t.Errorf("%s: no expected switch round in this test", f)
			continue
		}
		cfg, _ := res.Profile.ChainConfig(want.chain)
		last := cfg.RedistributionVersions[len(cfg.RedistributionVersions)-1]
		if last.FromRound != want.round {
			t.Errorf("%s: last version from round %d, want %d", f, last.FromRound, want.round)
		}
	}
	if _, err := os.Stat(filepath.Join("testdata", "versions-gnosis.yaml")); err == nil {
		res, _ := load(t, filepath.Join("testdata", "versions-gnosis.yaml"), 1, chainprofile.Flags{})
		got, _ := res.Profile.ChainConfig(100)
		want, _ := chainprofile.Gnosis().ChainConfig(100)
		for i := range want.RedistributionVersions {
			if got.RedistributionVersions[i] != want.RedistributionVersions[i] {
				t.Errorf("versions-gnosis.yaml entry %d differs from the gnosis preset", i)
			}
		}
	}
}
