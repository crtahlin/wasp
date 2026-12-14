// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
)

// The selector scan matches PUSH1 to PUSH4 operands, including a selector
// whose leading bytes are zero pushed with a shorter push, and never the
// same bytes inside a longer push's data or outside any push.
func TestMissingSelectors(t *testing.T) {
	t.Parallel()

	sel := map[string][4]byte{"f()": {0xaa, 0xbb, 0xcc, 0xdd}}
	zero := map[string][4]byte{"g()": {0x00, 0x00, 0xbb, 0xcc}}
	for _, tc := range []struct {
		name  string
		code  []byte
		want  map[string][4]byte
		found bool
	}{
		{"PUSH4", []byte{0x60, 0x80, 0x63, 0xaa, 0xbb, 0xcc, 0xdd, 0x14}, sel, true},
		{"PUSH2 of a selector with two zero bytes", []byte{0x61, 0xbb, 0xcc, 0x14}, zero, true},
		{"PUSH4 of a selector with two zero bytes", []byte{0x63, 0x00, 0x00, 0xbb, 0xcc}, zero, true},
		{"inside PUSH32 data", append(append([]byte{0x7f}, bytes.Repeat([]byte{0}, 27)...), 0xaa, 0xbb, 0xcc, 0xdd, 0x00), sel, false},
		{"a PUSH4 opcode inside PUSH8 data", []byte{0x67, 0x63, 0xaa, 0xbb, 0xcc, 0xdd, 0, 0, 0, 0x00}, sel, false},
		{"plain bytes", []byte{0xaa, 0xbb, 0xcc, 0xdd}, sel, false},
		{"truncated PUSH4", []byte{0x63, 0xaa, 0xbb, 0xcc}, sel, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			missing := chaincheck.MissingSelectors(tc.code, tc.want)
			if found := len(missing) == 0; found != tc.found {
				t.Fatalf("found %v, want %v (missing %v)", found, tc.found, missing)
			}
		})
	}
}

func selectors(t *testing.T, a abi.ABI, names []string) map[string][4]byte {
	t.Helper()
	out := map[string][4]byte{}
	for _, n := range names {
		m, ok := a.Methods[n]
		if !ok {
			t.Fatalf("the v0.9.4 ABI has no function %s", n)
		}
		var s [4]byte
		copy(s[:], m.ID)
		out[m.Sig] = s
	}
	return out
}

// The v0.9.4 contracts as deployed on Gnosis Chain carry the selector of
// every function the node calls on them. A contract's code does not pass
// for another's, and code with one selector changed names that function.
func TestV094BytecodeHasEverySelector(t *testing.T) {
	t.Parallel()

	byName := map[string]abi.ABI{
		chaincheck.ContractPostageStamp:       abis.PostageStamp,
		chaincheck.ContractRedistribution:     abis.Redistribution,
		chaincheck.ContractStaking:            abis.Staking,
		chaincheck.ContractStoragePriceOracle: abis.PriceOracle,
	}
	for _, name := range chaincheck.ScannedContracts() {
		want := selectors(t, byName[name], chaincheck.CalledFunctions(name))
		if missing := chaincheck.MissingSelectors(v094Code(t, name), want); len(missing) != 0 {
			t.Fatalf("%s: missing %v", name, missing)
		}
	}

	// sensitivity: Staking's code against Redistribution's functions
	want := selectors(t, abis.Redistribution, chaincheck.CalledFunctions(chaincheck.ContractRedistribution))
	if missing := chaincheck.MissingSelectors(v094Code(t, chaincheck.ContractStaking), want); len(missing) == 0 {
		t.Fatal("Staking's code passed as Redistribution")
	}

	// one selector changed in the dispatch code
	code := v094Code(t, chaincheck.ContractStaking)
	m := abis.Staking.Methods["stakes"]
	push := append([]byte{0x63}, m.ID...)
	if bytes.Count(code, push) == 0 {
		t.Fatal("stakes() is not pushed with PUSH4 in the Staking code")
	}
	changed := bytes.ReplaceAll(code, push, []byte{0x63, 0xff, 0xff, 0xff, 0xfe})
	missing := chaincheck.MissingSelectors(changed, selectors(t, abis.Staking, chaincheck.CalledFunctions(chaincheck.ContractStaking)))
	if len(missing) != 1 || !strings.HasPrefix(missing[0], "stakes(address)") {
		t.Fatalf("missing %v, want stakes(address) only", missing)
	}
}

// Every contract function the node calls through Pack (or the postage
// contract's getProperty) is in the table check 2 scans for, so a new call
// cannot be added without it. A source check.
func TestCalledFunctionsCoverTheCode(t *testing.T) {
	t.Parallel()

	// the test runs in pkg/chaincheck
	root := ".."
	// the ABI each receiver expression stands for
	receivers := map[string][]string{
		"postageStampContractABI": {chaincheck.ContractPostageStamp},
		"incentivesContractABI":   {chaincheck.ContractRedistribution},
		"redistABI":               {chaincheck.ContractRedistribution},
		"stakingContractABI":      {chaincheck.ContractStaking},
		"priceOracleABI":          {chaincheck.ContractStoragePriceOracle},
		// roundAt reads currentRound() on Redistribution or the PriceOracle
		"a": {chaincheck.ContractRedistribution, chaincheck.ContractStoragePriceOracle},
	}
	// calls on the BZZ token, which is not scanned (a proxy on Gnosis)
	tokenCalls := map[string]bool{"approve": true, "balanceOf": true}

	files := []string{
		"postage/postagecontract/contract.go",
		"storageincentives/redistribution/redistribution.go",
		"storageincentives/redistribution/roundreads.go",
		"storageincentives/staking/contract.go",
	}
	seen := 0
	for _, f := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(root, f), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			var name string
			var contracts []string
			switch sel.Sel.Name {
			case "Pack":
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				name, _ = strconv.Unquote(lit.Value)
				recv := ""
				switch x := sel.X.(type) {
				case *ast.Ident:
					recv = x.Name
				case *ast.SelectorExpr:
					recv = x.Sel.Name
				}
				if tokenCalls[name] && (recv == "erc20ABI" || recv == "ABI") {
					return true
				}
				var known bool
				contracts, known = receivers[recv]
				if !known {
					t.Errorf("%s: Pack(%q) on an unknown ABI %q; add it to this test and to the scanned functions", fset.Position(call.Pos()), name, recv)
					return true
				}
			case "getProperty":
				if len(call.Args) < 2 {
					return true
				}
				lit, ok := call.Args[1].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				name, _ = strconv.Unquote(lit.Value)
				contracts = []string{chaincheck.ContractPostageStamp}
			default:
				return true
			}
			seen++
			for _, c := range contracts {
				if slices.Contains(chaincheck.CalledFunctions(c), name) {
					return true
				}
			}
			t.Errorf("%s: %s is called on %v but is not among the functions check 2 scans for", fset.Position(call.Pos()), name, contracts)
			return true
		})
	}
	if seen < 20 {
		t.Fatalf("found only %d contract calls; the source check no longer sees them", seen)
	}
}

// The counter has a label for each of the 12 checks, at 0, and Order
// sorts names into the spec's order.
func TestNamesAndCounter(t *testing.T) {
	t.Parallel()

	names := chaincheck.Names()
	if len(names) != 12 || len(slices.Compact(slices.Sorted(slices.Values(names)))) != 12 {
		t.Fatalf("names %v, want 12 distinct", names)
	}
	f := chaincheck.NewFailures()
	f.Fail(chaincheck.Overlay)
	if f.Count(chaincheck.Overlay) != 1 || f.Count(chaincheck.ChainID) != 0 {
		t.Fatal("counts")
	}
	var none *chaincheck.Failures
	none.Fail(chaincheck.Overlay) // a nil counter counts nothing and does not panic
	got := chaincheck.Order([]string{chaincheck.BlockTime, "x", chaincheck.ChainID})
	if strings.Join(got, ",") != "chain-id,block-time,x" {
		t.Fatalf("order %v", got)
	}
}

// The names contracts.bytecode-hashes accepts are the contracts check 2
// scans.
func TestBytecodeHashNamesAreScanned(t *testing.T) {
	t.Parallel()

	if !slices.Equal(chainprofile.BytecodeHashNames(), chaincheck.ScannedContracts()) {
		t.Fatalf("chainprofile accepts %v, chaincheck scans %v", chainprofile.BytecodeHashNames(), chaincheck.ScannedContracts())
	}
}
