// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chainprofile"
)

// TestFundsCheckGasFromReceiptsDefault is T0b of the funds-check spec
// (#910): fees.funds-check.gas-from-receipts is false in every preset and
// with no profile, and a file can set it. Mutation caught: defaulting it
// to true in the gnosis preset or with no profile.
func TestFundsCheckGasFromReceiptsDefault(t *testing.T) {
	t.Parallel()

	for _, name := range chainprofile.Presets() {
		p, ok := chainprofile.Preset(name)
		if !ok {
			t.Fatalf("preset %s not found", name)
		}
		if p.Fees.FundsCheckGasFromReceipts {
			t.Errorf("preset %s: gas-from-receipts is true, want false", name)
		}
	}
	if chainprofile.Gnosis().Fees.FundsCheckGasFromReceipts {
		t.Error("gnosis: gas-from-receipts is true, want false")
	}

	// no profile: the profile the network ID selects
	for _, networkID := range []uint64{1, 10, 4242} {
		res, _ := load(t, "", networkID, chainprofile.Flags{})
		if res.Pending != nil {
			t.Fatalf("network %d: pending %v", networkID, res.Pending)
		}
		if res.Profile.Fees.FundsCheckGasFromReceipts {
			t.Errorf("network %d without a profile: gas-from-receipts is true, want false", networkID)
		}
	}

	for _, tc := range []struct {
		body string
		want bool
	}{
		{"base: gnosis\nfees:\n  funds-check:\n    gas-from-receipts: true\n", true},
		{"base: gnosis\nfees:\n  funds-check:\n    gas-from-receipts: false\n", false},
		{"base: gnosis\nfees:\n  funds-check: {}\n", false},
		{"base: gnosis\nfees:\n  minimum-tip: 1\n", false},
	} {
		res, logs := load(t, writeFile(t, tc.body), 1, chainprofile.Flags{})
		if res.Pending != nil {
			t.Fatalf("%q: pending %v", tc.body, res.Pending)
		}
		if got := res.Profile.Fees.FundsCheckGasFromReceipts; got != tc.want {
			t.Errorf("%q: gas-from-receipts %v, want %v", tc.body, got, tc.want)
		}
		if strings.Contains(logs, "funds-check") {
			t.Errorf("%q: the key is reported as not applied: %s", tc.body, logs)
		}
	}

	// strict parsing: a misspelt key in the block is refused
	res, _ := load(t, writeFile(t, "base: gnosis\nfees:\n  funds-check:\n    gas-from-receipt: true\n"), 1, chainprofile.Flags{})
	if res.Pending == nil || !strings.Contains(res.Pending.Error(), "gas-from-receipt") {
		t.Errorf("misspelt key: pending %v, want a refusal naming it", res.Pending)
	}
}
