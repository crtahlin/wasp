// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// oneReceipt answers every receipt read with a mined receipt of gas.
type oneReceipt struct{ gas uint64 }

func (r oneReceipt) TransactionReceipt(context.Context, common.Hash) (*types.Receipt, error) {
	return &types.Receipt{Status: types.ReceiptStatusSuccessful, GasUsed: r.gas}, nil
}

// TestLotteryStateRecordsGas: the node's lottery state records gas, with
// the node's chain ID, read with the receipt reader it is given (#910).
// Mutation caught: removing UseGasRecords from newLotteryState.
func TestLotteryStateRecordsGas(t *testing.T) {
	t.Parallel()
	store := mock.NewStateStore()
	state, err := newLotteryState(log.Noop, common.Address{}, store, transactionmock.New(), 100, oneReceipt{gas: 400_000})
	if err != nil {
		t.Fatal(err)
	}
	state.RecordGas(context.Background(), storageincentives.GasCommit, 7, common.Hash{1})
	var stored struct {
		ChainID int64 `json:"chainId"`
		Commit  []struct {
			Round uint64 `json:"round"`
			Gas   uint64 `json:"gas"`
		} `json:"commit"`
	}
	if err := store.Get("redistribution_gas_used", &stored); err != nil {
		t.Fatalf("no gas records stored: %v", err)
	}
	if stored.ChainID != 100 || len(stored.Commit) != 1 || stored.Commit[0].Round != 7 || stored.Commit[0].Gas != 400_000 {
		t.Fatalf("stored %+v, want one commit of round 7 with 400000 gas on chain 100", stored)
	}
}

// TestLotteryAgentOptionsFollowProfile: with no profile the funds check
// key is off, and a profile file with fees.funds-check.gas-from-receipts:
// true turns it on (#910). Mutations caught: passing true or false
// instead of the profile's value.
func TestLotteryAgentOptionsFollowProfile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "chain.yaml")
	if err := os.WriteFile(path, []byte("base: gnosis\nfees:\n  funds-check:\n    gas-from-receipts: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, setting string
		want          bool
	}{
		{"no profile", "", false},
		{"gnosis preset", "gnosis", false},
		{"file with the key on", path, true},
	} {
		res := chainprofile.Load(log.Noop, chainprofile.Options{Setting: tc.setting, NetworkID: 1, Flags: chainprofile.Flags{BlockTimeValue: "5"}})
		if res.Pending != nil {
			t.Fatalf("%s: pending %v", tc.name, res.Pending)
		}
		a := &storageincentives.Agent{}
		for _, o := range lotteryAgentOptions(nil, res.Profile) {
			o(a)
		}
		if got := a.FundsCheckActive(); got != tc.want {
			t.Errorf("%s: funds check from receipts %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestNodeUsesLotteryHelpers: node.go builds the lottery state with
// newLotteryState and passes lotteryAgentOptions to the agent, so the two
// tests above cover what the node runs. Mutation caught: building the
// state with NewRedistributionState in node.go again.
func TestNodeUsesLotteryHelpers(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "node.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			calls[fn.Name]++
		case *ast.SelectorExpr:
			if x, ok := fn.X.(*ast.Ident); ok {
				calls[x.Name+"."+fn.Sel.Name]++
			}
		}
		return true
	})
	for name, want := range map[string]int{
		"newLotteryState":                                 1,
		"lotteryAgentOptions":                             1,
		"storageincentives.NewRedistributionState":        0,
		"storageincentives.WithFundsCheckGasFromReceipts": 0,
	} {
		if calls[name] != want {
			t.Errorf("node.go calls %s %d times, want %d", name, calls[name], want)
		}
	}
	// the agent is built with the options
	src, err := os.ReadFile("node.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "lotteryAgentOptions(joinEarlyDrain, *profile)...") {
		t.Error("storageincentives.New is not given lotteryAgentOptions(joinEarlyDrain, *profile)")
	}
}
