// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionMock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

var (
	vOld   = common.HexToAddress("0x01")
	vNew   = common.HexToAddress("0x02")
	vOther = common.HexToAddress("0x03")
)

// builtContract is a contract the factory built, with its address and
// whether its ABI is v0.9.4's (it has OutOfDepth()).
type builtContract struct {
	redistribution.Contract
	addr common.Address
	v094 bool
}

func testVersions(t *testing.T) (*redistribution.Versioned, *int) {
	t.Helper()
	versions := []config.ContractVersion{
		{Address: vOld, ABI: config.Mainnet.RedistributionVersions[0].ABI},
		{Address: vNew, ABI: config.Mainnet.RedistributionVersions[1].ABI, FromRound: 10},
	}
	builds := 0
	v, err := redistribution.NewVersioned(versions, func(a common.Address, ab abi.ABI) redistribution.Contract {
		builds++
		_, old := ab.Errors["OutOfDepth"]
		return &builtContract{addr: a, v094: old}
	})
	if err != nil {
		t.Fatal(err)
	}
	return v, &builds
}

func addrOf(c redistribution.Contract) common.Address { return c.(*builtContract).addr }

// TestVersionedSelection: ForRound by round, ForAddress of a listed
// address gives that version's own contract, of an unlisted one a contract
// built once with version 0's ABI (#947). Mutation caught: falling back to
// ForRound for an unlisted address.
func TestVersionedSelection(t *testing.T) {
	t.Parallel()
	v, builds := testVersions(t)
	if addrOf(v.ForRound(9)) != vOld || addrOf(v.ForRound(10)) != vNew || v.AddressForRound(10) != vNew {
		t.Fatal("ForRound around the switch")
	}
	if v.ForAddress(vNew) != v.ForRound(10) || v.ForAddress(vOld) != v.ForRound(0) {
		t.Fatal("a listed address does not give its version's contract")
	}
	c := v.ForAddress(vOther)
	if addrOf(c) != vOther || !c.(*builtContract).v094 {
		t.Fatalf("unlisted: %+v, want its own address with version 0's ABI", c)
	}
	if v.ForAddress(vOther) != c || *builds != 3 {
		t.Fatalf("the unlisted contract was built %d times in all", *builds)
	}
	if got := v.Addresses(); len(got) != 2 || got[0] != vOld || got[1] != vNew || v.Version0() != vOld {
		t.Fatalf("addresses %v", got)
	}
}

// TestPlayingFrom: redistribution-use-new-contract plays the new version
// before its round and the list's selection after it; an unlisted
// address plays in every round and is listed for the watchdog (#947).
// Mutation caught: no floor.
func TestPlayingFrom(t *testing.T) {
	t.Parallel()
	v, _ := testVersions(t)
	cs := v.PlayingFrom(vNew)
	for _, r := range []uint64{0, 9, 10, 100} {
		if cs.AddressForRound(r) != vNew || addrOf(cs.ForRound(r)) != vNew {
			t.Fatalf("round %d plays %s", r, cs.AddressForRound(r))
		}
	}
	if cs.Version0() != vOld || addrOf(cs.ForAddress(vOld)) != vOld {
		t.Fatal("an owed reveal to the old contract is not reachable")
	}
	pinned := v.PlayingFrom(vOther)
	if pinned.AddressForRound(50) != vOther || addrOf(pinned.ForRound(0)) != vOther {
		t.Fatal("an unlisted address is not played")
	}
	if a := pinned.Addresses(); len(a) != 3 || a[2] != vOther {
		t.Fatalf("addresses %v", a)
	}
	if got := redistribution.RoundReaderVersionsOf(cs); len(got) != 2 || got[0].Address != vNew || got[1].Address != vNew {
		t.Fatalf("round reads with the floor: %+v", got)
	}
	if got := redistribution.RoundReaderVersionsOf(v); got[0].Address != vOld || got[1].Address != vNew || got[1].FromRound != 10 {
		t.Fatalf("round reads: %+v", got)
	}
}

// TestRoundReaderOraclePerVersion: a read at a block of a round of
// version 0 goes to version 0's contract and to the oracle it names, one
// of version 1's round to version 1's and its own oracle, whatever was
// read before (#947, the #945 spec, section 2). Mutation caught: one
// oracle cache shared by every version.
func TestRoundReaderOraclePerVersion(t *testing.T) {
	t.Parallel()
	oracleOld, oracleNew := common.HexToAddress("0xb1"), common.HexToAddress("0xb2")
	selector := func(data []byte) string {
		for name, m := range redistributionContractABI.Methods {
			if bytes.Equal(m.ID, data[:4]) {
				return name
			}
		}
		return "unknown"
	}
	var (
		mu    sync.Mutex
		calls []common.Address
	)
	tx := transactionMock.New(
		transactionMock.WithCallAtFunc(func(_ context.Context, req *transaction.TxRequest, block uint64, _ bool) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, *req.To)
			return redistributionContractABI.Methods["currentRound"].Outputs.Pack(block / 48)
		}),
		transactionMock.WithCallFunc(func(_ context.Context, req *transaction.TxRequest) ([]byte, error) {
			if selector(req.Data) != "OracleContract" {
				return nil, errors.New("unexpected call")
			}
			o := oracleOld
			if *req.To == vNew {
				o = oracleNew
			}
			return redistributionContractABI.Methods["OracleContract"].Outputs.Pack(o)
		}),
	)
	versions := []redistribution.RoundReaderVersion{
		{Address: vOld, ABI: redistributionContractABI},
		{Address: vNew, ABI: redistributionContractABI, FromRound: 10},
	}
	r := redistribution.NewVersionedRoundReader(tx, versions, func(block uint64) uint64 { return block / 48 }, nil)
	ctx := context.Background()
	for _, tc := range []struct {
		block  uint64
		oracle bool
		want   common.Address
	}{
		{9 * 48, false, vOld},
		{10 * 48, false, vNew},
		{9 * 48, true, oracleOld},
		{10 * 48, true, oracleNew},
		{9*48 + 47, true, oracleOld},
	} {
		calls = nil
		var err error
		if tc.oracle {
			_, err = r.OracleRoundAt(ctx, tc.block, false)
		} else {
			_, err = r.RoundAt(ctx, tc.block, false)
		}
		if err != nil || len(calls) != 1 || calls[0] != tc.want {
			t.Fatalf("block %d oracle %v: calls %v, want %s (%v)", tc.block, tc.oracle, calls, tc.want, err)
		}
	}
}
