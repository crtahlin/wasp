// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck_test

import (
	"context"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	sio "github.com/ethersphere/go-storage-incentives-abi/abi"
)

var (
	abis = chaincheck.ABIs{
		PostageStamp:   abiutil.MustParseABI(sio.MainnetPostageStampABI),
		Redistribution: abiutil.MustParseABI(config.Mainnet.RedistributionVersions[0].ABI),
		Staking:        abiutil.MustParseABI(sio.MainnetStakingABI),
		PriceOracle:    abiutil.MustParseABI(sio.MainnetPriceOracleABI),
	}
	addrPS    = common.HexToAddress("0x1001")
	addrRD    = common.HexToAddress("0x1002")
	addrST    = common.HexToAddress("0x1003")
	addrPO    = common.HexToAddress("0x1004")
	addrToken = common.HexToAddress("0x1005")
	addrOther = common.HexToAddress("0x9999")
)

// v094Code is the runtime code of a v0.9.4 contract as deployed on Gnosis
// Chain, read with eth_getCode on 2026-12-14 (testdata/<name>.hex).
func v094Code(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".hex"))
	if err != nil {
		t.Fatal(err)
	}
	code, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x"))
	if err != nil {
		t.Fatal(err)
	}
	return code
}

type callKey struct {
	to     common.Address
	method string
}

// chain is a fake chain: headers, code and address getters.
type chain struct {
	mu        sync.Mutex
	head      *types.Header
	headErr   error
	headers   map[uint64]*types.Header
	code      map[common.Address][]byte
	codeErr   map[common.Address]error
	answers   map[callKey]common.Address
	callErr   map[callKey]error
	codeReads int
	calls     int
	headReads int
}

func newChain(t *testing.T) *chain {
	t.Helper()
	c := &chain{
		head:    &types.Header{Number: big.NewInt(1000), Time: 5000, BaseFee: big.NewInt(7)},
		headers: map[uint64]*types.Header{900: {Number: big.NewInt(900), Time: 4500}},
		code: map[common.Address][]byte{
			addrPS: v094Code(t, "postage-stamp"),
			addrRD: v094Code(t, "redistribution"),
			addrST: v094Code(t, "staking"),
			addrPO: v094Code(t, "storage-price-oracle"),
		},
		codeErr: map[common.Address]error{},
		answers: map[callKey]common.Address{
			{addrPS, "bzzToken"}:        addrToken,
			{addrST, "bzzToken"}:        addrToken,
			{addrRD, "PostageContract"}: addrPS,
			{addrRD, "Stakes"}:          addrST,
			{addrRD, "OracleContract"}:  addrPO,
			{addrST, "OracleContract"}:  addrPO,
			{addrPO, "postageStamp"}:    addrPS,
		},
		callErr: map[callKey]error{},
	}
	return c
}

func (c *chain) HeaderByNumber(_ context.Context, n *big.Int) (*types.Header, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.headReads++
	if n == nil {
		return c.head, c.headErr
	}
	h, ok := c.headers[n.Uint64()]
	if !ok {
		return nil, errors.New("header not found")
	}
	return h, nil
}

func (c *chain) CodeAt(_ context.Context, a common.Address, _ *big.Int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.codeReads++
	if err := c.codeErr[a]; err != nil {
		return nil, err
	}
	return c.code[a], nil
}

func methodOf(data []byte) (string, abi.ABI) {
	for _, a := range []abi.ABI{abis.PostageStamp, abis.Redistribution, abis.Staking, abis.PriceOracle} {
		if m, err := a.MethodById(data[:4]); err == nil {
			return m.Name, a
		}
	}
	return "", abi.ABI{}
}

func (c *chain) CallContract(_ context.Context, call ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	name, a := methodOf(call.Data)
	k := callKey{*call.To, name}
	if err := c.callErr[k]; err != nil {
		return nil, err
	}
	addr, ok := c.answers[k]
	if !ok {
		return nil, errors.New("execution reverted")
	}
	return a.Methods[name].Outputs.Pack(addr)
}

func options(c *chain, lottery bool) chaincheck.StartOptions {
	return chaincheck.StartOptions{
		Backend: c,
		Addresses: chaincheck.Addresses{
			PostageStamp:   addrPS,
			Redistribution: addrRD,
			Staking:        addrST,
			Token:          addrToken,
		},
		ABIs:     abis,
		Lottery:  lottery,
		Logger:   log.Noop,
		Failures: chaincheck.NewFailures(),
	}
}

func refusals(err error) []*chaincheck.RefusalError {
	var out []*chaincheck.RefusalError
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		for _, e := range joined.Unwrap() {
			var r *chaincheck.RefusalError
			if errors.As(e, &r) {
				out = append(out, r)
			}
		}
	}
	return out
}

// A correct v0.9.4 deployment passes every start check: four code reads
// and seven address reads on a node that runs the storage incentives; two
// code reads and the two bzzToken() reads on any other node.
func TestStartPassesCorrectDeployment(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		lottery      bool
		codes, calls int
	}{
		{"storage incentives", true, 4, 7},
		{"light node", false, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newChain(t)
			o := options(c, tc.lottery)
			res, err := chaincheck.Start(t.Context(), o)
			if err != nil {
				t.Fatalf("refused a correct deployment: %v", err)
			}
			want := []string{chaincheck.Contracts, chaincheck.ContractLinks, chaincheck.FeeModel}
			if strings.Join(res.Passed, ",") != strings.Join(want, ",") {
				t.Fatalf("passed %v, want %v", res.Passed, want)
			}
			if len(res.NotRead) != 0 {
				t.Fatalf("not read %v", res.NotRead)
			}
			if c.codeReads != tc.codes || c.calls != tc.calls {
				t.Fatalf("%d code reads and %d calls, want %d and %d", c.codeReads, c.calls, tc.codes, tc.calls)
			}
			for _, n := range chaincheck.Names() {
				if got := o.Failures.Count(n); got != 0 {
					t.Fatalf("failures{check=%s} = %v", n, got)
				}
			}
		})
	}
}

// Each of the seven reads of check 3 that answers another address refuses
// the start, naming the read; only check 3 is counted.
func TestStartContractLinks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		key  callKey
		what string
	}{
		{callKey{addrPS, "bzzToken"}, "PostageStamp.bzzToken()"},
		{callKey{addrST, "bzzToken"}, "Staking.bzzToken()"},
		{callKey{addrRD, "PostageContract"}, "Redistribution.PostageContract()"},
		{callKey{addrRD, "Stakes"}, "Redistribution.Stakes()"},
		{callKey{addrRD, "OracleContract"}, "Staking.OracleContract()"}, // the two oracle answers differ
		{callKey{addrST, "OracleContract"}, "Staking.OracleContract()"},
		{callKey{addrPO, "postageStamp"}, "PriceOracle.postageStamp()"},
	} {
		t.Run(tc.what+"@"+tc.key.to.Hex()[38:], func(t *testing.T) {
			t.Parallel()
			c := newChain(t)
			c.answers[tc.key] = addrOther
			if tc.key == (callKey{addrRD, "OracleContract"}) {
				// the PriceOracle check 2 then scans addrOther: give it the code
				c.code[addrOther] = c.code[addrPO]
				c.answers[callKey{addrOther, "postageStamp"}] = addrPS
			}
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

// contracts.storage-price-oracle, when set, must equal
// Redistribution.OracleContract(), and is the address check 2 scans.
func TestStartStoragePriceOracleSetting(t *testing.T) {
	t.Parallel()

	c := newChain(t)
	o := options(c, true)
	po := addrPO
	o.Addresses.StoragePriceOracle = &po
	if _, err := chaincheck.Start(t.Context(), o); err != nil {
		t.Fatalf("refused a matching storage-price-oracle: %v", err)
	}

	c = newChain(t)
	o = options(c, true)
	other := addrOther
	o.Addresses.StoragePriceOracle = &other
	c.code[addrOther] = c.code[addrPO]
	c.answers[callKey{addrOther, "postageStamp"}] = addrPS
	_, err := chaincheck.Start(t.Context(), o)
	rs := refusals(err)
	if len(rs) != 1 || !strings.Contains(rs[0].Msg, "contracts.storage-price-oracle") {
		t.Fatalf("refusals %v, want one naming contracts.storage-price-oracle", err)
	}
}

// Check 2: an address without code, code without a selector the node
// calls, and a bytecode hash that differs each refuse; a matching hash
// passes.
func TestStartContracts(t *testing.T) {
	t.Parallel()

	t.Run("no code", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		delete(c.code, addrST)
		o := options(c, false)
		_, err := chaincheck.Start(t.Context(), o)
		rs := refusals(err)
		if len(rs) != 1 || rs[0].Check != chaincheck.Contracts || !strings.Contains(rs[0].Msg, "no contract code") || !strings.Contains(rs[0].Msg, "staking-address") {
			t.Fatalf("refusals %v", err)
		}
		if c.calls != 0 {
			t.Fatalf("%d check 3 reads after check 2 refused, want 0", c.calls)
		}
		if got := o.Failures.Count(chaincheck.Contracts); got != 1 {
			t.Fatalf("failures{check=contracts} = %v, want 1", got)
		}
	})
	t.Run("wrong contract", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		c.code[addrPS] = c.code[addrST] // Staking's code at the postage address
		_, err := chaincheck.Start(t.Context(), options(c, false))
		rs := refusals(err)
		if len(rs) != 1 || !strings.Contains(rs[0].Msg, "createBatch(") {
			t.Fatalf("refusals %v, want one naming createBatch", err)
		}
	})
	t.Run("bytecode hash", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		o := options(c, true)
		o.BytecodeHashes = map[string][32]byte{chaincheck.ContractStaking: crypto.Keccak256Hash(c.code[addrST])}
		if _, err := chaincheck.Start(t.Context(), o); err != nil {
			t.Fatalf("refused a matching hash: %v", err)
		}
		o.BytecodeHashes[chaincheck.ContractStoragePriceOracle] = [32]byte{1}
		_, err := chaincheck.Start(t.Context(), o)
		rs := refusals(err)
		if len(rs) != 1 || !strings.Contains(rs[0].Msg, "contracts.bytecode-hashes.storage-price-oracle") {
			t.Fatalf("refusals %v", err)
		}
	})
}

// A read that fails refuses nothing: the node starts as before the checks,
// and the check is reported as not read.
func TestStartFailedReadsStart(t *testing.T) {
	t.Parallel()

	t.Run("code", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		c.codeErr[addrRD] = errors.New("timeout")
		res, err := chaincheck.Start(t.Context(), options(c, true))
		if err != nil {
			t.Fatal(err)
		}
		// check 3 did not run, so it is not read either
		if strings.Join(res.NotRead, ",") != chaincheck.Contracts+","+chaincheck.ContractLinks || c.calls != 0 {
			t.Fatalf("not read %v", res.NotRead)
		}
	})
	t.Run("call", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		for k := range c.answers {
			c.callErr[k] = errors.New("no answer")
		}
		o := options(c, true)
		res, err := chaincheck.Start(t.Context(), o)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(res.NotRead, ",") != chaincheck.Contracts+","+chaincheck.ContractLinks {
			t.Fatalf("not read %v", res.NotRead)
		}
		if got := o.Failures.Count(chaincheck.ContractLinks); got != 0 {
			t.Fatalf("a failed read was counted: %v", got)
		}
	})
	t.Run("header", func(t *testing.T) {
		t.Parallel()
		c := newChain(t)
		c.headErr = errors.New("no answer")
		res, err := chaincheck.Start(t.Context(), options(c, false))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(res.NotRead, ",") != chaincheck.FeeModel {
			t.Fatalf("not read %v", res.NotRead)
		}
	})
}

// Check 9: a latest header without a base fee refuses.
func TestStartFeeModel(t *testing.T) {
	t.Parallel()

	c := newChain(t)
	c.head.BaseFee = nil
	o := options(c, false)
	_, err := chaincheck.Start(t.Context(), o)
	rs := refusals(err)
	if len(rs) != 1 || rs[0].Check != chaincheck.FeeModel || !strings.Contains(rs[0].Msg, "no base fee") {
		t.Fatalf("refusals %v", err)
	}
	if got := o.Failures.Count(chaincheck.FeeModel); got != 1 {
		t.Fatalf("failures{check=fee-model} = %v, want 1", got)
	}
}

// Check 12: an explicit block time more than refuse-factor times off the
// mean of the last 100 blocks refuses, naming both; within it passes;
// with the factor 0 or a block time that is not explicit, nothing more is
// read; a short chain or an unreadable header skips the check.
func TestStartBlockTime(t *testing.T) {
	t.Parallel()

	// head 1000 at 5000 s, block 900 at 4800 s: a 2 s mean
	mk := func(t *testing.T) *chain {
		t.Helper()
		c := newChain(t)
		c.headers[900] = &types.Header{Number: big.NewInt(900), Time: 4800}
		return c
	}
	for _, tc := range []struct {
		name      string
		bt        time.Duration
		explicit  bool
		factor    float64
		refuse    bool
		passed    bool
		headReads int
	}{
		{"5s on 2s blocks", 5 * time.Second, true, 2, true, false, 2},
		{"0.9s on 2s blocks", 900 * time.Millisecond, true, 2, true, false, 2},
		{"3s on 2s blocks", 3 * time.Second, true, 2, false, true, 2},
		{"1s on 2s blocks", time.Second, true, 2, false, true, 2},
		{"factor 0", 5 * time.Second, true, 0, false, false, 1},
		{"not explicit", 5 * time.Second, false, 2, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mk(t)
			o := options(c, false)
			o.BlockTime, o.BlockTimeExplicit, o.RefuseFactor = tc.bt, tc.explicit, tc.factor
			res, err := chaincheck.Start(t.Context(), o)
			rs := refusals(err)
			if tc.refuse {
				if len(rs) != 1 || rs[0].Check != chaincheck.BlockTime || !strings.Contains(rs[0].Msg, tc.bt.String()) || !strings.Contains(rs[0].Msg, "is 2s") {
					t.Fatalf("refusals %v", err)
				}
				if got := o.Failures.Count(chaincheck.BlockTime); got != 1 {
					t.Fatalf("failures{check=block-time} = %v", got)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			passed := strings.Contains(strings.Join(res.Passed, ","), chaincheck.BlockTime)
			if passed != tc.passed {
				t.Fatalf("passed %v", res.Passed)
			}
			if c.headReads != tc.headReads {
				t.Fatalf("%d header reads, want %d", c.headReads, tc.headReads)
			}
			if tc.headReads == 2 && res.MeasuredBlockTime != 2*time.Second {
				t.Fatalf("measured %s, want 2s", res.MeasuredBlockTime)
			}
		})
	}

	t.Run("short chain", func(t *testing.T) {
		t.Parallel()
		c := mk(t)
		c.head.Number = big.NewInt(99)
		o := options(c, false)
		o.BlockTime, o.BlockTimeExplicit, o.RefuseFactor = 5*time.Second, true, 2
		if _, err := chaincheck.Start(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if c.headReads != 1 {
			t.Fatalf("%d header reads on a chain of 99 blocks, want 1", c.headReads)
		}
	})
	t.Run("old header missing", func(t *testing.T) {
		t.Parallel()
		c := mk(t)
		delete(c.headers, 900)
		o := options(c, false)
		o.BlockTime, o.BlockTimeExplicit, o.RefuseFactor = 5*time.Second, true, 2
		if _, err := chaincheck.Start(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	})
}

// A zero token address is not compared: the node refuses it later with
// its own message, as before the checks.
func TestStartZeroTokenNotCompared(t *testing.T) {
	t.Parallel()

	c := newChain(t)
	o := options(c, false)
	o.Addresses.Token = common.Address{}
	if _, err := chaincheck.Start(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if c.calls != 0 {
		t.Fatalf("%d calls, want 0", c.calls)
	}
}

// With MaxHeadAge set, a latest header older than it means the endpoint
// is still syncing: a head below the fork and the deployment (no base
// fee, no code) refuses nothing, every check that would run is not read,
// and nothing more is read. A header within the bound is checked.
func TestStartOnSyncingEndpoint(t *testing.T) {
	t.Parallel()

	now := time.Unix(10_000, 0)
	for _, tc := range []struct {
		name   string
		age    time.Duration
		refuse bool
	}{
		{"syncing", 2 * time.Minute, false},
		{"synced", 30 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newChain(t)
			c.head.Time = uint64(now.Add(-tc.age).Unix())
			c.head.BaseFee = nil
			c.code = map[common.Address][]byte{}
			o := options(c, true)
			o.MaxHeadAge, o.Now = time.Minute, func() time.Time { return now }
			o.BlockTime, o.BlockTimeExplicit, o.RefuseFactor = 5*time.Second, true, 2
			res, err := chaincheck.Start(t.Context(), o)
			if tc.refuse {
				if err == nil {
					t.Fatal("a synced endpoint without base fee and code was not refused")
				}
				return
			}
			if err != nil {
				t.Fatalf("refused on a syncing endpoint: %v", err)
			}
			if strings.Join(res.NotRead, ",") != "contracts,contract-links,fee-model,block-time" || len(res.Passed) != 0 {
				t.Fatalf("passed %v, not read %v", res.Passed, res.NotRead)
			}
			if c.codeReads != 0 || c.calls != 0 || c.headReads != 1 {
				t.Fatalf("%d code reads, %d calls, %d header reads on a syncing endpoint", c.codeReads, c.calls, c.headReads)
			}
		})
	}
}
