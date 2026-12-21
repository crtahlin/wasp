// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
)

// outcomeRecorder records each OnOutcome call with the number of code
// reads the chain had answered at that moment.
type outcomeRecorder struct {
	c   *chain
	got []string
	at  []int
}

func (r *outcomeRecorder) record(check, outcome string) {
	r.c.mu.Lock()
	n := r.c.codeReads
	r.c.mu.Unlock()
	r.got = append(r.got, check+" "+outcome)
	r.at = append(r.at, n)
}

// OnOutcome is called from the run as each check's outcome moves up, in
// the order the checks run, before Start returns; never from the
// warn-only runs of the other Redistribution versions (#916, spec
// section 7).
func TestStartOnOutcome(t *testing.T) {
	t.Parallel()

	t.Run("as the checks run", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		// check 3 disagrees: PostageStamp.bzzToken() answers another token
		c.answers[callKey{addrPS, "bzzToken"}] = addrOther
		// the check-2 read of the storage PriceOracle fails
		c.codeErr[addrPO] = errors.New("timeout")
		rec := &outcomeRecorder{c: c}
		o := options(c, true)
		o.OnOutcome = rec.record
		_, err := chaincheck.Start(t.Context(), o)
		if err == nil {
			t.Fatal("check 3 disagreed but the start was not refused")
		}
		want := []string{
			"fee-model passed",
			"contracts passed",
			"contract-links refused",
			"contracts not-read",
		}
		if strings.Join(rec.got, "; ") != strings.Join(want, "; ") {
			t.Fatalf("outcomes %q, want %q", rec.got, want)
		}
		// check 9 is recorded before any code is read: as it runs, not at
		// the end of Start
		if rec.at[0] != 0 {
			t.Fatalf("fee-model recorded after %d code reads, want 0", rec.at[0])
		}
	})

	t.Run("not from warn-only runs", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		addrRD2, addrRD3 := common.HexToAddress("0x2002"), common.HexToAddress("0x2003")
		// one other version whose code read fails, one whose code passes
		// and whose reads all fail
		c.codeErr[addrRD2] = errors.New("timeout")
		c.code[addrRD3] = c.code[addrRD]
		rec := &outcomeRecorder{c: c}
		o := options(c, true)
		o.OnOutcome = rec.record
		o.OtherRedistribution = []chaincheck.ContractRef{
			{Address: addrRD2, ABI: abis.Redistribution},
			{Address: addrRD3, ABI: abis.Redistribution},
		}
		if _, err := chaincheck.Start(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		want := []string{"fee-model passed", "contracts passed", "contract-links passed"}
		if strings.Join(rec.got, "; ") != strings.Join(want, "; ") {
			t.Fatalf("outcomes %q, want %q", rec.got, want)
		}
	})

	t.Run("nil calls nothing", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		if _, err := chaincheck.Start(t.Context(), options(c, true)); err != nil {
			t.Fatal(err)
		}
	})
}

// Result.StoragePriceOracle is the address Redistribution.OracleContract()
// answered in check 3 of the active version: nil when the read failed,
// the address read when the configured one differs, and not taken from a
// warn-only run (#916, spec section 7).
func TestStartKeepsStoragePriceOracle(t *testing.T) {
	t.Parallel()

	show := func(a *common.Address) string {
		if a == nil {
			return "nil"
		}
		return a.Hex()
	}

	c := newChain(t)
	addrRD3 := common.HexToAddress("0x2003")
	c.code[addrRD3] = c.code[addrRD]
	c.answers[callKey{addrRD3, "OracleContract"}] = addrOther
	o := options(c, true)
	o.OtherRedistribution = []chaincheck.ContractRef{{Address: addrRD3, ABI: abis.Redistribution}}
	res, err := chaincheck.Start(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.StoragePriceOracle == nil || *res.StoragePriceOracle != addrPO {
		t.Fatalf("storage price oracle %s, want %s", show(res.StoragePriceOracle), addrPO)
	}

	c = newChain(t)
	c.callErr[callKey{addrRD, "OracleContract"}] = errors.New("no answer")
	res, err = chaincheck.Start(t.Context(), options(c, true))
	if err != nil {
		t.Fatal(err)
	}
	if res.StoragePriceOracle != nil {
		t.Fatalf("storage price oracle %s after a failed read, want nil", show(res.StoragePriceOracle))
	}

	c = newChain(t)
	o = options(c, true)
	other := addrOther
	o.Addresses.StoragePriceOracle = &other
	c.code[addrOther] = c.code[addrPO]
	c.answers[callKey{addrOther, "postageStamp"}] = addrPS
	res, err = chaincheck.Start(t.Context(), o)
	if rs := refusals(err); len(rs) != 1 || rs[0].Check != chaincheck.ContractLinks {
		t.Fatalf("refusals %v, want one contract-links refusal", err)
	}
	if res.StoragePriceOracle == nil || *res.StoragePriceOracle != addrPO {
		t.Fatalf("storage price oracle %s, want the address read, %s", show(res.StoragePriceOracle), addrPO)
	}

	// a light node does not make the read
	c = newChain(t)
	res, err = chaincheck.Start(t.Context(), options(c, false))
	if err != nil {
		t.Fatal(err)
	}
	if res.StoragePriceOracle != nil {
		t.Fatalf("light node: storage price oracle %s, want nil", show(res.StoragePriceOracle))
	}
}
