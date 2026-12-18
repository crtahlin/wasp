// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/ethersphere/bee/v2/pkg/config"
)

var (
	mainnetV094 = common.HexToAddress("0x5069cdfB3D9E56d23B1cAeE83CE6109A7E4fd62d")
	mainnetV095 = common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")
	testnetRC5  = common.HexToAddress("0x5b718E36F5Ce2F2F7e25A397040436Ce6af3e89e")
	testnetRC1  = common.HexToAddress("0x2a6A4940ceAc3c3ebeae13a819AAcE7EBEC256Ea")
)

// hasOutOfDepth tells the v0.9.4 Redistribution ABI (and v0.9.3-rc5) from
// v0.9.5 (and v0.9.5-rc1): only the older one has the error OutOfDepth().
func hasOutOfDepth(t *testing.T, raw string) bool {
	t.Helper()
	a, err := abi.JSON(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, ok := a.Errors["OutOfDepth"]
	return ok
}

// TestMainnetBeforeSwitchIsRC1: below round 329983 the mainnet list gives
// the contract and ABI v0.1.6-rc.1 plays, from 329983 on the new one; the
// same at 81022 and 81023 on testnet (wasp #945 spec, section 6). The
// addresses are literals, not module constants.
func TestMainnetBeforeSwitchIsRC1(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		versions []config.ContractVersion
		round    uint64
		addr     common.Address
		old      bool
	}{
		{"mainnet 0", config.Mainnet.RedistributionVersions, 0, mainnetV094, true},
		{"mainnet 1", config.Mainnet.RedistributionVersions, 1, mainnetV094, true},
		{"mainnet 327969, Bee master's unreleased round", config.Mainnet.RedistributionVersions, 327969, mainnetV094, true},
		{"mainnet 329982", config.Mainnet.RedistributionVersions, 329982, mainnetV094, true},
		{"mainnet 329983", config.Mainnet.RedistributionVersions, 329983, mainnetV095, false},
		{"mainnet 329984", config.Mainnet.RedistributionVersions, 329984, mainnetV095, false},
		{"mainnet 2^32", config.Mainnet.RedistributionVersions, 1 << 32, mainnetV095, false},
		{"testnet 0", config.Testnet.RedistributionVersions, 0, testnetRC5, true},
		{"testnet 81022", config.Testnet.RedistributionVersions, 81022, testnetRC5, true},
		{"testnet 81023", config.Testnet.RedistributionVersions, 81023, testnetRC1, false},
		{"testnet 2^32", config.Testnet.RedistributionVersions, 1 << 32, testnetRC1, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := config.ForRound(tc.versions, tc.round)
			if v.Address != tc.addr {
				t.Fatalf("round %d: address %s, want %s", tc.round, v.Address, tc.addr)
			}
			if got := hasOutOfDepth(t, v.ABI); got != tc.old {
				t.Fatalf("round %d: ABI has OutOfDepth() %v, want %v", tc.round, got, tc.old)
			}
		})
	}

	// the single fields #946 keeps are version 0, what rc.1 plays
	if config.Mainnet.RedistributionAddress != mainnetV094 || !hasOutOfDepth(t, config.Mainnet.RedistributionABI) {
		t.Fatalf("mainnet single field %s, want version 0", config.Mainnet.RedistributionAddress)
	}
	if config.Testnet.RedistributionAddress != testnetRC5 || !hasOutOfDepth(t, config.Testnet.RedistributionABI) {
		t.Fatalf("testnet single field %s, want version 0", config.Testnet.RedistributionAddress)
	}
	if config.Mainnet.StakingAddress != config.Mainnet.StakingVersions[0].Address || config.Mainnet.StakingABI != config.Mainnet.StakingVersions[0].ABI {
		t.Fatal("mainnet staking single fields differ from version 0")
	}
	if config.Testnet.StakingAddress != config.Testnet.StakingVersions[0].Address || config.Testnet.StakingABI != config.Testnet.StakingVersions[0].ABI {
		t.Fatal("testnet staking single fields differ from version 0")
	}
	if len(config.Mainnet.StakingVersions) != 1 || len(config.Testnet.StakingVersions) != 1 {
		t.Fatal("staking does not switch: one entry per network")
	}
}

// TestCompiledListsValidate: every compiled-in list, and the unknown
// chain's, passes ValidateContractVersions, which the node runs at start.
func TestCompiledListsValidate(t *testing.T) {
	t.Parallel()
	unknown, _ := config.GetByChainID(4242)
	for name, cfg := range map[string]config.ChainConfig{"mainnet": config.Mainnet, "testnet": config.Testnet, "unknown": unknown} {
		if err := config.ValidateContractVersions(cfg.RedistributionVersions); err != nil {
			t.Errorf("%s redistribution: %v", name, err)
		}
		if err := config.ValidateContractVersions(cfg.StakingVersions); err != nil {
			t.Errorf("%s staking: %v", name, err)
		}
	}
	if len(unknown.RedistributionVersions) != 1 || unknown.RedistributionVersions[0].Address != (common.Address{}) {
		t.Fatalf("unknown chain list %+v", unknown.RedistributionVersions)
	}
	if !hasOutOfDepth(t, unknown.RedistributionVersions[0].ABI) || unknown.RedistributionABI != unknown.RedistributionVersions[0].ABI {
		t.Fatal("unknown chain: want the v0.9.3-rc5 (v0.9.4) ABI, as before the module bump")
	}
}

func TestValidateContractVersions(t *testing.T) {
	t.Parallel()
	a := common.HexToAddress("0x1")
	b := common.HexToAddress("0x2")
	tests := []struct {
		name string
		vs   []config.ContractVersion
		ok   bool
	}{
		{"empty", nil, false},
		{"one zero entry", []config.ContractVersion{{}}, true},
		{"first not at 0", []config.ContractVersion{{Address: a, FromRound: 1}}, false},
		{"equal rounds", []config.ContractVersion{{Address: a}, {Address: b, FromRound: 0}}, false},
		{"decreasing", []config.ContractVersion{{Address: a}, {Address: b, FromRound: 5}, {Address: a, FromRound: 4}}, false},
		{"zero later address", []config.ContractVersion{{Address: a}, {FromRound: 5}}, false},
		{"two", []config.ContractVersion{{Address: a}, {Address: b, FromRound: 5}}, true},
	}
	for _, tc := range tests {
		err := config.ValidateContractVersions(tc.vs)
		if tc.ok != (err == nil) {
			t.Errorf("%s: err %v", tc.name, err)
		}
		if err != nil && !errors.Is(err, config.ErrInvalidContractVersions) {
			t.Errorf("%s: %v is not ErrInvalidContractVersions", tc.name, err)
		}
	}
}

// TestForRoundSmallList: selection is by round only, also for a list
// whose rounds are short (the local chain's 76-block rounds): the switch
// is at round 10, whatever the round length.
func TestForRoundSmallList(t *testing.T) {
	t.Parallel()
	a := common.HexToAddress("0xa")
	b := common.HexToAddress("0xb")
	c := common.HexToAddress("0xc")
	vs := []config.ContractVersion{{Address: a}, {Address: b, FromRound: 10}, {Address: c, FromRound: 20}}
	for round, want := range map[uint64]common.Address{0: a, 9: a, 10: b, 19: b, 20: c, 1000: c} {
		if got := config.ForRound(vs, round).Address; got != want {
			t.Errorf("round %d: %s, want %s", round, got, want)
		}
	}
	if i := config.VersionIndex(vs, 15); i != 1 {
		t.Errorf("index at 15: %d, want 1", i)
	}
}

// unversionedPrefixes are the module constants whose meaning moved with
// the module version: in v0.9.5 they name the new contracts.
var unversionedPrefixes = []string{"MainnetRedistribution", "TestnetRedistribution"}

const moduleABIPath = "github.com/ethersphere/go-storage-incentives-abi/abi"

// TestNoUnversionedRedistributionConstants: no Go file of the repository
// reads abi.MainnetRedistribution* or abi.TestnetRedistribution*, under any
// import name; the version lists name each contract explicitly (wasp #945
// spec, section 6).
func TestNoUnversionedRedistributionConstants(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root not found at %s: %v", root, err)
	}
	self, err := filepath.Abs("versions_test.go")
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || path == self {
			return nil
		}
		files++
		for _, hit := range unversionedReads(t, path) {
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s:%s reads the unversioned module constant %s; use a version list", rel, hit.pos, hit.name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("only %d Go files scanned under %s", files, root)
	}
}

type constRead struct {
	pos  string
	name string
}

// unversionedReads lists the selectors of the module's abi package, under
// its local import name, whose name starts with an unversioned prefix.
func unversionedReads(t *testing.T, path string) []constRead {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		// a file that does not parse is not ours to check (testdata)
		return nil
	}
	names := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != moduleABIPath {
			continue
		}
		name := "abi"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == "_" {
			continue
		}
		if name == "." {
			t.Errorf("%s: dot import of %s hides its constants from this check", path, moduleABIPath)
			continue
		}
		names[name] = true
	}
	if len(names) == 0 {
		return nil
	}
	var hits []constRead
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || !names[id.Name] {
			return true
		}
		for _, p := range unversionedPrefixes {
			if strings.HasPrefix(sel.Sel.Name, p) {
				p := fset.Position(sel.Pos())
				hits = append(hits, constRead{pos: strconv.Itoa(p.Line), name: id.Name + "." + sel.Sel.Name})
			}
		}
		return true
	})
	return hits
}
