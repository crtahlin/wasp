// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"context"
	"fmt"
	"sync"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	sio "github.com/ethersphere/go-storage-incentives-abi/abi"
)

// Phase names one of the Redistribution contract's phase functions.
type Phase int

const (
	// PhaseCommit is currentPhaseCommit().
	PhaseCommit Phase = iota + 1
	// PhaseReveal is currentPhaseReveal().
	PhaseReveal
	// PhaseClaim is currentPhaseClaim().
	PhaseClaim
)

func (p Phase) method() string {
	switch p {
	case PhaseCommit:
		return "currentPhaseCommit"
	case PhaseReveal:
		return "currentPhaseReveal"
	case PhaseClaim:
		return "currentPhaseClaim"
	default:
		return "unknown"
	}
}

// String returns the contract function's name.
func (p Phase) String() string { return p.method() + "()" }

// RoundReader reads the round structure from the storage-incentive
// contracts at explicit blocks (spec docs/experiments/chain-profile,
// section 5.2; #903). With elsewhere set, a read goes to an endpoint other
// than the one in use and returns transaction.ErrNoOtherEndpoint when
// there is none.
type RoundReader interface {
	// RoundAt is Redistribution.currentRound() at block.
	RoundAt(ctx context.Context, block uint64, elsewhere bool) (uint64, error)
	// OracleRoundAt is the storage-incentive PriceOracle's currentRound()
	// at block.
	OracleRoundAt(ctx context.Context, block uint64, elsewhere bool) (uint64, error)
	// PhaseAt is the Redistribution phase function at block.
	PhaseAt(ctx context.Context, phase Phase, block uint64, elsewhere bool) (bool, error)
}

// priceOracleABI is the storage-incentive PriceOracle's ABI. pkg/config
// carries none; the v0.9.4 mainnet and testnet ABIs of this contract are
// identical (spec section 5.2).
var priceOracleABI = abiutil.MustParseABI(sio.MainnetPriceOracleABI)

// RoundReaderVersion is one version of the Redistribution contract the
// round reads go to (#947).
type RoundReaderVersion struct {
	Address   common.Address
	ABI       abi.ABI
	FromRound uint64
}

type roundReader struct {
	txService transaction.Service
	versions  []RoundReaderVersion
	// roundOf is the round of a block: block / L with the round length in
	// use; nil with one version.
	roundOf func(block uint64) uint64
	// configured is contracts.storage-price-oracle, nil when not set.
	configured *common.Address

	mu sync.Mutex
	// oracles caches each version's OracleContract() answer, by version
	// index, so a read of a round of version i goes to version i's own
	// oracle (#947).
	oracles map[int]common.Address
}

// NewRoundReader reads from the Redistribution contract at address, with
// its ABI. oracle is the storage-incentive PriceOracle's address; nil
// reads it once from Redistribution.OracleContract() when it is first
// needed, and again after a failed read.
func NewRoundReader(txService transaction.Service, address common.Address, redistributionABI abi.ABI, oracle *common.Address) RoundReader {
	return NewVersionedRoundReader(txService, []RoundReaderVersion{{Address: address, ABI: redistributionABI}}, nil, oracle)
}

// NewVersionedRoundReader reads, at a block, from the version of the
// round roundOf gives for that block (#947, the #945 spec, section 2,
// "Round-structure reads"). versions are ordered by FromRound, starting
// at 0. The PriceOracle is the configured oracle, or the one the
// version's OracleContract() names, cached per version.
func NewVersionedRoundReader(txService transaction.Service, versions []RoundReaderVersion, roundOf func(block uint64) uint64, oracle *common.Address) RoundReader {
	return &roundReader{txService: txService, versions: versions, roundOf: roundOf, configured: oracle, oracles: make(map[int]common.Address)}
}

// at is the index of the version that plays the round of block.
func (r *roundReader) at(block uint64) int {
	if len(r.versions) == 1 || r.roundOf == nil {
		return 0
	}
	round := r.roundOf(block)
	i := 0
	for j := 1; j < len(r.versions); j++ {
		if r.versions[j].FromRound <= round {
			i = j
		}
	}
	return i
}

func (r *roundReader) call(ctx context.Context, to common.Address, data []byte, block uint64, elsewhere bool) ([]byte, error) {
	req := &transaction.TxRequest{To: &to, Data: data}
	if elsewhere {
		return r.txService.CallAtElsewhere(ctx, req, block)
	}
	return r.txService.CallAt(ctx, req, block)
}

func (r *roundReader) RoundAt(ctx context.Context, block uint64, elsewhere bool) (uint64, error) {
	v := r.versions[r.at(block)]
	return roundAt(ctx, r, v.ABI, v.Address, block, elsewhere)
}

func (r *roundReader) OracleRoundAt(ctx context.Context, block uint64, elsewhere bool) (uint64, error) {
	oracle, err := r.oracleAddress(ctx, r.at(block))
	if err != nil {
		return 0, err
	}
	return roundAt(ctx, r, priceOracleABI, oracle, block, elsewhere)
}

func roundAt(ctx context.Context, r *roundReader, a abi.ABI, to common.Address, block uint64, elsewhere bool) (uint64, error) {
	data, err := a.Pack("currentRound")
	if err != nil {
		return 0, err
	}
	res, err := r.call(ctx, to, data, block, elsewhere)
	if err != nil {
		return 0, fmt.Errorf("currentRound() at block %d: %w", block, err)
	}
	out, err := a.Unpack("currentRound", res)
	if err != nil {
		return 0, fmt.Errorf("currentRound() at block %d: %w", block, err)
	}
	round, ok := out[0].(uint64)
	if !ok {
		return 0, fmt.Errorf("currentRound() at block %d: unexpected result type %T", block, out[0])
	}
	return round, nil
}

func (r *roundReader) PhaseAt(ctx context.Context, phase Phase, block uint64, elsewhere bool) (bool, error) {
	v := r.versions[r.at(block)]
	redistABI := v.ABI
	data, err := redistABI.Pack(phase.method())
	if err != nil {
		return false, err
	}
	res, err := r.call(ctx, v.Address, data, block, elsewhere)
	if err != nil {
		return false, fmt.Errorf("%s at block %d: %w", phase, block, err)
	}
	out, err := redistABI.Unpack(phase.method(), res)
	if err != nil {
		return false, fmt.Errorf("%s at block %d: %w", phase, block, err)
	}
	answer, ok := out[0].(bool)
	if !ok {
		return false, fmt.Errorf("%s at block %d: unexpected result type %T", phase, block, out[0])
	}
	return answer, nil
}

// oracleAddress is the configured PriceOracle address, or the one
// version i's Redistribution.OracleContract() names, read at the latest
// block and cached for that version.
func (r *roundReader) oracleAddress(ctx context.Context, i int) (common.Address, error) {
	if r.configured != nil {
		return *r.configured, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if addr, ok := r.oracles[i]; ok {
		return addr, nil
	}
	v := r.versions[i]
	redistABI := v.ABI
	data, err := redistABI.Pack("OracleContract")
	if err != nil {
		return common.Address{}, err
	}
	res, err := r.txService.Call(ctx, &transaction.TxRequest{To: &v.Address, Data: data})
	if err != nil {
		return common.Address{}, fmt.Errorf("OracleContract(): %w", err)
	}
	out, err := redistABI.Unpack("OracleContract", res)
	if err != nil {
		return common.Address{}, fmt.Errorf("OracleContract(): %w", err)
	}
	addr, ok := out[0].(common.Address)
	if !ok || addr == (common.Address{}) {
		return common.Address{}, fmt.Errorf("OracleContract(): unexpected result %v", out[0])
	}
	r.oracles[i] = addr
	return addr, nil
}
