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

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionMock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	sio "github.com/ethersphere/go-storage-incentives-abi/abi"
)

var oracleABI = abiutil.MustParseABI(sio.MainnetPriceOracleABI)

type callAtRecord struct {
	to        common.Address
	method    string
	block     uint64
	elsewhere bool
}

// TestRoundReader: each read is an eth_call at the requested block to the
// right contract, on another endpoint when asked; the PriceOracle address
// is read once from Redistribution.OracleContract() unless configured.
func TestRoundReader(t *testing.T) {
	t.Parallel()

	redist := common.HexToAddress("0xaa")
	oracle := common.HexToAddress("0xbb")
	selector := func(data []byte) string {
		for name, m := range redistributionContractABI.Methods {
			if bytes.Equal(m.ID, data[:4]) {
				return name
			}
		}
		return "unknown"
	}

	var (
		mu            sync.Mutex
		calls         []callAtRecord
		oracleLookups int
	)
	tx := transactionMock.New(
		transactionMock.WithCallAtFunc(func(_ context.Context, req *transaction.TxRequest, block uint64, elsewhere bool) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			name := selector(req.Data)
			if *req.To != redist {
				name = "oracle." + name
			}
			calls = append(calls, callAtRecord{*req.To, name, block, elsewhere})
			switch name {
			case "currentRound":
				return redistributionContractABI.Methods["currentRound"].Outputs.Pack(block / 152)
			case "oracle.currentRound":
				return oracleABI.Methods["currentRound"].Outputs.Pack(block/152 + 1)
			case "currentPhaseReveal":
				return redistributionContractABI.Methods["currentPhaseReveal"].Outputs.Pack(true)
			}
			return nil, errors.New("unexpected call " + name)
		}),
		transactionMock.WithCallFunc(func(_ context.Context, req *transaction.TxRequest) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			if selector(req.Data) != "OracleContract" || *req.To != redist {
				return nil, errors.New("unexpected latest-block call")
			}
			oracleLookups++
			return redistributionContractABI.Methods["OracleContract"].Outputs.Pack(oracle)
		}),
	)
	r := redistribution.NewRoundReader(tx, redist, redistributionContractABI, nil)
	ctx := context.Background()

	if got, err := r.RoundAt(ctx, 1520, false); err != nil || got != 10 {
		t.Fatalf("round %d %v", got, err)
	}
	if got, err := r.OracleRoundAt(ctx, 1519, true); err != nil || got != 10 {
		t.Fatalf("oracle round %d %v", got, err)
	}
	if got, err := r.OracleRoundAt(ctx, 1520, false); err != nil || got != 11 {
		t.Fatalf("oracle round %d %v", got, err)
	}
	if got, err := r.PhaseAt(ctx, redistribution.PhaseReveal, 1558, false); err != nil || !got {
		t.Fatalf("phase %v %v", got, err)
	}
	want := []callAtRecord{
		{redist, "currentRound", 1520, false},
		{oracle, "oracle.currentRound", 1519, true},
		{oracle, "oracle.currentRound", 1520, false},
		{redist, "currentPhaseReveal", 1558, false},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d: %+v, want %+v", i, calls[i], want[i])
		}
	}
	if oracleLookups != 1 {
		t.Fatalf("OracleContract() read %d times, want once", oracleLookups)
	}

	configured := common.HexToAddress("0xcc")
	calls = nil
	r2 := redistribution.NewRoundReader(tx, redist, redistributionContractABI, &configured)
	if _, err := r2.OracleRoundAt(ctx, 5, false); err != nil {
		t.Fatal(err)
	}
	if oracleLookups != 1 || calls[0].to != configured {
		t.Fatalf("configured oracle not used: lookups %d, call to %s", oracleLookups, calls[0].to)
	}
}
