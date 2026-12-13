// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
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

// newBeeBody returns NewBee's top-level statements and a printer for them.
func newBeeBody(t *testing.T) ([]ast.Stmt, func(ast.Node) string) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "node.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	render := func(n ast.Node) string {
		var b strings.Builder
		if err := printer.Fprint(&b, fset, n); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "NewBee" {
			return fn.Body.List, render
		}
	}
	t.Fatal("NewBee not found")
	return nil, nil
}

// TestChainRefusalsRaisedAfterEarlyReveal is a source-order check of
// spec section 12, "Where the start checks run": every refusal of the
// chain configuration is collected, none is returned before the early
// reveal starts, and the collected refusal is returned by the statement
// right after the block that starts the early reveal. A node build needs
// a chain endpoint and is not run in unit tests.
func TestChainRefusalsRaisedAfterEarlyReveal(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	revealerBlock := -1
	for i, st := range body {
		if ifs, ok := st.(*ast.IfStmt); ok && strings.Contains(render(ifs.Cond), "o.EnableStorageIncentives") && strings.Contains(render(ifs.Body), "b.startRevealer") {
			revealerBlock = i
			break
		}
	}
	if revealerBlock < 0 || revealerBlock+1 >= len(body) {
		t.Fatal("the block that starts the early reveal was not found")
	}
	raise, ok := body[revealerBlock+1].(*ast.IfStmt)
	if !ok || render(raise.Cond) != "pending != nil" || !strings.Contains(render(raise.Body), "return nil, pending") {
		t.Fatalf("the statement after the early reveal block is not the raise of the pending refusal:\n%s", render(body[revealerBlock+1]))
	}

	// Before the raise, no chain refusal is returned.
	for _, st := range body[:revealerBlock+1] {
		ast.Inspect(st, func(n ast.Node) bool {
			ifs, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			cond := render(ifs.Cond)
			init := ""
			if ifs.Init != nil {
				init = render(ifs.Init)
			}
			for _, refusal := range []string{"validatePostageConfirmationDepth", "chainRefusal != nil", "RoundLengthSupported", "o.ChainProfileRefusal"} {
				if strings.Contains(cond+init, refusal) && strings.Contains(render(ifs.Body), "return") {
					t.Errorf("a chain refusal is returned before the early reveal starts: %s", cond+init)
				}
			}
			return true
		})
	}
}

// TestNewBeeReadsProfileKeys checks that NewBee passes the chain profile's
// keys #902 wires to their readers.
func TestNewBeeReadsProfileKeys(t *testing.T) {
	t.Parallel()

	body, render := newBeeBody(t)
	var src strings.Builder
	for _, st := range body {
		src.WriteString(render(st))
		src.WriteString("\n")
	}
	for _, want := range []string{
		"listener.WithMinBlockPage(profile.Postage.LogPageMin)",
		"o.BlockTimeSet, profile.BlockTime.DriftWarning)",
		"profile.ChainConfig(chainID)",
		"revealer.SetStartupRoundLength(startupRoundLength(persistedChain, havePersistedChain))",
		"Persisted:     persistedChain.ChainID",
		"revealer.SetMinWaitBlockTime(max(o.BlockTime, chainprofile.NetworkBlockTime(networkID)))",
		"RedistributionAddress: redistributionContractAddress",
		"owedOnAnotherChain(pending != nil, revealer, chainID, persistedChain, havePersistedChain)",
	} {
		if !strings.Contains(strings.Join(strings.Fields(src.String()), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("NewBee does not contain %q", want)
		}
	}
}

// TestRevealerContractAddress checks where a refused start sends an owed
// reveal: to the contract the node last committed to, or, with nothing
// persisted, the network-ID profile's (spec section 12).
func TestRevealerContractAddress(t *testing.T) {
	t.Parallel()

	profileAddr := common.HexToAddress("0x7000000000000000000000000000000000000001")
	persistedAddr := common.HexToAddress("0x7000000000000000000000000000000000000002")
	cfg := config.ChainConfig{RedistributionAddress: profileAddr}
	fallback := chainprofile.Gnosis()
	persisted := storageincentives.ChainState{RoundLength: 152, ChainID: 12345, RedistributionAddress: persistedAddr}

	if got := revealerContractAddress(false, cfg, &fallback, 100, persisted, true); got != profileAddr {
		t.Errorf("not refused: %s, want the profile's", got)
	}
	if got := revealerContractAddress(true, cfg, &fallback, 100, persisted, true); got != persistedAddr {
		t.Errorf("refused, persisted: %s, want the persisted one", got)
	}
	if got := revealerContractAddress(true, cfg, &fallback, 100, storageincentives.ChainState{}, false); got != config.Mainnet.RedistributionAddress {
		t.Errorf("refused, nothing persisted: %s, want the network-ID profile's", got)
	}
}

func TestStartupRoundLengthFromPersistedState(t *testing.T) {
	t.Parallel()

	if got := startupRoundLength(storageincentives.ChainState{RoundLength: 76}, true); got != 76 {
		t.Errorf("persisted 76: got %d", got)
	}
	if got := startupRoundLength(storageincentives.ChainState{}, false); got != 152 {
		t.Errorf("nothing persisted (a commit by an older build): got %d, want 152", got)
	}
}

type owed struct {
	round, last uint64
	ok          bool
}

func (o owed) OwedAtStart() (uint64, uint64, bool) { return o.round, o.last, o.ok }

// TestOwedOnAnotherChain checks the refusal that names a reveal owed on the
// persisted chain when the endpoint serves another (spec section 12).
func TestOwedOnAnotherChain(t *testing.T) {
	t.Parallel()

	persisted := storageincentives.ChainState{RoundLength: 152, ChainID: 12345}
	err := owedOnAnotherChain(true, owed{7, 1101, true}, 100, persisted, true)
	if err == nil || !strings.Contains(err.Error(), "chain 12345 for round 7") || !strings.Contains(err.Error(), "block 1101") {
		t.Fatalf("error %v", err)
	}
	for _, tc := range []struct {
		name          string
		refused       bool
		r             owed
		chainID       int64
		havePersisted bool
	}{
		{"not refused", false, owed{7, 1101, true}, 100, true},
		{"same chain", true, owed{7, 1101, true}, 12345, true},
		{"nothing persisted", true, owed{7, 1101, true}, 100, false},
		{"nothing owed", true, owed{}, 100, true},
	} {
		if err := owedOnAnotherChain(tc.refused, tc.r, tc.chainID, persisted, tc.havePersisted); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
