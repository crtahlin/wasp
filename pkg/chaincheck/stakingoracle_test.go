// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/log"
)

// msgOraclesDiffer is the start of the warning, as an operator reads it.
const msgOraclesDiffer = "the staking contract reads another price oracle than the redistribution contract; play continues"

// TestStartStakingOracleDiffers: a staking contract whose
// OracleContract() differs from the Redistribution's does not refuse the
// start and counts no failure; one warning names both oracles and says
// play continues (#1042). The chain allows such a set: StakeRegistry
// reads its oracle only for the stake price.
func TestStartStakingOracleDiffers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                        string
		key                         callKey
		redistOracle, stakingOracle common.Address
	}{
		{"staking oracle other", callKey{addrST, "OracleContract"}, addrPO, addrOther},
		{"redistribution oracle other", callKey{addrRD, "OracleContract"}, addrOther, addrPO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newChain(t)
			c.answers[tc.key] = addrOther
			// check 2 scans the Redistribution's oracle: give it the code
			c.code[addrOther] = c.code[addrPO]
			c.answers[callKey{addrOther, "postageStamp"}] = addrPS
			var buf bytes.Buffer
			o := options(c, true)
			o.Logger = log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityWarning)).Build()
			res, err := chaincheck.Start(t.Context(), o)
			if err != nil {
				t.Fatalf("refused a set whose staking oracle differs: %v", err)
			}
			if got := o.Failures.Count(chaincheck.ContractLinks); got != 0 {
				t.Fatalf("failures{check=contract-links} = %v, want 0", got)
			}
			if !strings.Contains(strings.Join(res.Passed, ","), chaincheck.ContractLinks) {
				t.Fatalf("passed %v, want contract-links among them", res.Passed)
			}
			if len(res.Links) != 1 || res.Links[0].Disagreed || !res.Links[0].StakesAgreed {
				t.Fatalf("links %+v, want the active set agreed", res.Links)
			}
			out := buf.String()
			if n := strings.Count(out, msgOraclesDiffer); n != 1 {
				t.Fatalf("warning logged %d times, want once; log:\n%s", n, out)
			}
			for _, a := range []common.Address{tc.redistOracle, tc.stakingOracle} {
				if !strings.Contains(strings.ToLower(out), strings.ToLower(a.Hex())) {
					t.Fatalf("warning does not name %s; log:\n%s", a, out)
				}
			}
		})
	}
}

// TestStartStakingOracleKeepsOtherLinks: with a staking oracle that
// differs, a Stakes() or PostageContract() that names another contract
// still refuses the start (#1042 keeps them), on the active version.
func TestStartStakingOracleKeepsOtherLinks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		key  callKey
		what string
	}{
		{callKey{addrRD, "Stakes"}, "Redistribution.Stakes()"},
		{callKey{addrRD, "PostageContract"}, "Redistribution.PostageContract()"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			c := newChain(t)
			c.answers[callKey{addrST, "OracleContract"}] = addrOther
			c.answers[tc.key] = addrOther
			o := options(c, true)
			_, err := chaincheck.Start(t.Context(), o)
			rs := refusals(err)
			if len(rs) != 1 || rs[0].Check != chaincheck.ContractLinks || !strings.Contains(rs[0].Msg, tc.what) {
				t.Fatalf("refusals %v, want one contract-links refusal naming %s", err, tc.what)
			}
			if got := o.Failures.Count(chaincheck.ContractLinks); got != 1 {
				t.Fatalf("failures{check=contract-links} = %v, want 1", got)
			}
		})
	}
}

// TestStartLaterSetStakingOracleDiffers: a later contract set whose
// staking oracle differs from its Redistribution's is not marked as
// disagreeing, so the node plays it, and counts no failure (#1042). Its
// Stakes() naming another staking contract still marks it.
func TestStartLaterSetStakingOracleDiffers(t *testing.T) {
	t.Parallel()

	addrRD2 := common.HexToAddress("0x2002")
	addrST2 := common.HexToAddress("0x2003")
	addrPO2 := common.HexToAddress("0x2004")
	setUp := func(t *testing.T, stakesOfRD2 common.Address) chaincheck.StartOptions {
		t.Helper()
		c := newChain(t)
		c.code[addrRD2] = c.code[addrRD]
		c.code[addrST2] = c.code[addrST]
		c.answers[callKey{addrRD2, "PostageContract"}] = addrPS
		c.answers[callKey{addrRD2, "Stakes"}] = stakesOfRD2
		c.answers[callKey{addrRD2, "OracleContract"}] = addrPO2
		c.answers[callKey{addrST2, "OracleContract"}] = addrPO
		o := options(c, true)
		o.OtherRedistribution = []chaincheck.ContractRef{{Address: addrRD2, ABI: abis.Redistribution, Staking: addrST2, StakingABI: abis.Staking}}
		return o
	}

	o := setUp(t, addrST2)
	res, err := chaincheck.Start(t.Context(), o)
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("later set with another staking oracle: err %v, warnings %v", err, res.Warnings)
	}
	if got := o.Failures.Count(chaincheck.ContractLinks); got != 0 {
		t.Fatalf("failures{check=contract-links} = %v, want 0", got)
	}
	if len(res.Links) != 2 || res.Links[1].Disagreed || !res.Links[1].StakesAgreed {
		t.Fatalf("later set link %+v, want agreed", res.Links)
	}

	o = setUp(t, addrST)
	res, err = chaincheck.Start(t.Context(), o)
	if err != nil {
		t.Fatalf("a later set refused the start: %v", err)
	}
	if len(res.Links) != 2 || !res.Links[1].Disagreed {
		t.Fatalf("later set whose Stakes() differs: link %+v, want disagreed", res.Links)
	}
}

// TestStartLaterSetConfiguredOracle: with contracts.storage-price-oracle
// set, a later set whose Redistribution.OracleContract() answers another
// address is marked as disagreeing, with a warning that names the setting
// and a counted failure; #1042 keeps this comparison.
func TestStartLaterSetConfiguredOracle(t *testing.T) {
	t.Parallel()

	addrRD2 := common.HexToAddress("0x2002")
	addrST2 := common.HexToAddress("0x2003")
	addrPO2 := common.HexToAddress("0x2004")
	for _, tc := range []struct {
		name      string
		oracle    common.Address
		disagreed bool
	}{
		{"answers another oracle", addrPO2, true},
		{"answers the configured oracle", addrPO, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newChain(t)
			c.code[addrRD2] = c.code[addrRD]
			c.code[addrST2] = c.code[addrST]
			c.answers[callKey{addrRD2, "PostageContract"}] = addrPS
			c.answers[callKey{addrRD2, "Stakes"}] = addrST2
			c.answers[callKey{addrRD2, "OracleContract"}] = tc.oracle
			c.answers[callKey{addrST2, "OracleContract"}] = addrPO
			o := options(c, true)
			po := addrPO
			o.Addresses.StoragePriceOracle = &po
			o.OtherRedistribution = []chaincheck.ContractRef{{Address: addrRD2, ABI: abis.Redistribution, Staking: addrST2, StakingABI: abis.Staking}}
			res, err := chaincheck.Start(t.Context(), o)
			if err != nil {
				t.Fatalf("a later set refused the start: %v", err)
			}
			if len(res.Links) != 2 || res.Links[1].Disagreed != tc.disagreed {
				t.Fatalf("later set link %+v, want disagreed %v", res.Links, tc.disagreed)
			}
			warned := len(res.Warnings) == 1 && strings.Contains(res.Warnings[0], "contracts.storage-price-oracle")
			if warned != tc.disagreed || (!tc.disagreed && len(res.Warnings) != 0) {
				t.Fatalf("warnings %v, want a warning naming contracts.storage-price-oracle: %v", res.Warnings, tc.disagreed)
			}
			want := 0
			if tc.disagreed {
				want = 1
			}
			if got := o.Failures.Count(chaincheck.ContractLinks); got != float64(want) {
				t.Fatalf("failures{check=contract-links} = %v, want %d", got, want)
			}
		})
	}
}
