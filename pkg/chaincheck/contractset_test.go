// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck_test

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
)

// TestContractSetLinksChecked: each listed Redistribution version's
// Stakes() is compared with the staking contract of its own contract set
// (#1025, the #914 spec, section 1). A later version whose Stakes() is its
// set's staking passes; one whose Stakes() differs from its set's staking
// warns and does not refuse; on the active version a difference refuses.
// The result records each version's Stakes() outcome, which the deposit
// target's trust condition reads. Mutation caught: comparing a later
// version with the active set's staking.
func TestContractSetLinksChecked(t *testing.T) {
	t.Parallel()

	addrRD2 := common.HexToAddress("0x2002")
	addrST2 := common.HexToAddress("0x2003")
	setUp := func(t *testing.T, stakesOfRD2 common.Address) (*chain, chaincheck.StartOptions) {
		t.Helper()
		c := newChain(t)
		c.code[addrRD2] = c.code[addrRD]
		c.code[addrST2] = c.code[addrST]
		c.answers[callKey{addrRD2, "PostageContract"}] = addrPS
		c.answers[callKey{addrRD2, "Stakes"}] = stakesOfRD2
		c.answers[callKey{addrRD2, "OracleContract"}] = addrPO
		c.answers[callKey{addrST2, "OracleContract"}] = addrPO
		o := options(c, true)
		o.OtherRedistribution = []chaincheck.ContractRef{{Address: addrRD2, ABI: abis.Redistribution, Staking: addrST2, StakingABI: abis.Staking}}
		return c, o
	}
	link := func(res chaincheck.Result, rd common.Address) (chaincheck.RedistributionLink, bool) {
		for _, l := range res.Links {
			if l.Redistribution == rd {
				return l, true
			}
		}
		return chaincheck.RedistributionLink{}, false
	}

	// the later version names the new staking: no warning
	_, o := setUp(t, addrST2)
	res, err := chaincheck.Start(t.Context(), o)
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("later version linked to its own staking: err %v, warnings %v", err, res.Warnings)
	}
	if l, ok := link(res, addrRD2); !ok || l.Staking != addrST2 || !l.StakesAgreed || l.Disagreed {
		t.Fatalf("later version link %+v (%v)", l, ok)
	}
	if l, ok := link(res, addrRD); !ok || l.Staking != addrST || !l.StakesAgreed || l.Disagreed {
		t.Fatalf("active version link %+v (%v)", l, ok)
	}

	// the later version names the old staking: a warning, no refusal
	_, o = setUp(t, addrST)
	res, err = chaincheck.Start(t.Context(), o)
	if err != nil {
		t.Fatalf("a later version refused the start: %v", err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "Redistribution.Stakes()") || !strings.Contains(res.Warnings[0], addrST2.Hex()) {
		t.Fatalf("warnings %v", res.Warnings)
	}
	if got := o.Failures.Count(chaincheck.ContractLinks); got != 1 {
		t.Errorf("failures{check=contract-links} = %v, want 1", got)
	}
	if l, ok := link(res, addrRD2); !ok || l.StakesAgreed || !l.Disagreed {
		t.Fatalf("later version link %+v (%v)", l, ok)
	}

	// the active version names another staking than its set's: refused
	_, o = setUp(t, addrST2)
	o.Addresses.Staking = addrST2
	_, err = chaincheck.Start(t.Context(), o)
	rs := refusals(err)
	if len(rs) == 0 || rs[0].Check != chaincheck.ContractLinks || !strings.Contains(err.Error(), "Redistribution.Stakes()") {
		t.Fatalf("active version: %v", err)
	}
}
