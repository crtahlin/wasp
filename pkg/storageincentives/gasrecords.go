// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// The gas records of the funds check (#910, the funds-check-observed-gas
// spec): the gas used of the node's last commits, reveals and claims, read
// from their receipts.

const (
	// gasRecordsKey is the state-store key of the gas records. It is its own
	// key, not a field of the redistribution status, for the reason
	// chainStateKey gives: an older release saves the status without the
	// fields it does not know.
	gasRecordsKey = "redistribution_gas_used"

	// gasRecordsPerKind is how many records of each kind are kept; the
	// funds check uses the highest of them.
	gasRecordsPerKind = 5

	// gasRecordTimeout bounds the receipt read of one record, so that a slow
	// endpoint does not delay the work after the record call; the same value
	// as the history tip read.
	gasRecordTimeout = 5 * time.Second
)

// GasKind is the kind of a lottery transaction.
type GasKind string

const (
	GasCommit GasKind = "commit"
	GasReveal GasKind = "reveal"
	GasClaim  GasKind = "claim"
)

// ReceiptReader reads a transaction's receipt; the chain backend is one.
type ReceiptReader interface {
	TransactionReceipt(ctx context.Context, txHash common.Hash) (*types.Receipt, error)
}

// gasRecord is the gas used by one mined lottery transaction of a round.
type gasRecord struct {
	Round uint64 `json:"round"`
	Gas   uint64 `json:"gas"`
}

// gasRecords is what gasRecordsKey holds: at most gasRecordsPerKind records
// of each kind, newest last, of the chain ChainID.
type gasRecords struct {
	ChainID int64       `json:"chainId"`
	Commit  []gasRecord `json:"commit"`
	Reveal  []gasRecord `json:"reveal"`
	Claim   []gasRecord `json:"claim"`
}

func (g *gasRecords) list(kind GasKind) *[]gasRecord {
	switch kind {
	case GasCommit:
		return &g.Commit
	case GasReveal:
		return &g.Reveal
	case GasClaim:
		return &g.Claim
	}
	return nil
}

// highest returns the highest gas of the kind's records, 0 with none.
func (g *gasRecords) highest(kind GasKind) uint64 {
	var h uint64
	if l := g.list(kind); l != nil {
		for _, e := range *l {
			h = max(h, e.Gas)
		}
	}
	return h
}

// UseGasRecords turns the gas records on: it reads them once from the store
// and records later receipts read with rr. Records of another chain are
// ignored and replaced by the first new one. Call it before the state is
// used by the agent or a revealer.
func (r *RedistributionState) UseGasRecords(chainID int64, rr ReceiptReader) {
	recs := gasRecords{ChainID: chainID}
	var stored gasRecords
	err := r.stateStore.Get(gasRecordsKey, &stored)
	switch {
	case errors.Is(err, storage.ErrNotFound):
	case err != nil:
		r.logger.Warning("funds check: gas records cannot be read; the check uses the fixed figure until new ones are recorded", "error", err)
	case stored.ChainID != chainID:
		r.logger.Info("funds check: gas records from another chain ignored", "stored_chain_id", stored.ChainID, "chain_id", chainID)
	default:
		recs = stored
	}

	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.gas = recs
	r.gasReader = rr
	if r.gasTimeout == 0 {
		r.gasTimeout = gasRecordTimeout
	}
}

// RecordGas records the gas used by the mined lottery transaction txHash of
// the kind and round, from its receipt. A zero hash, a receipt with status
// other than 1, a round already held for the kind, and a read error or
// timeout record nothing. It never affects the round.
func (r *RedistributionState) RecordGas(ctx context.Context, kind GasKind, round uint64, txHash common.Hash) {
	if txHash == (common.Hash{}) {
		return
	}
	r.mtx.Lock()
	rr, timeout := r.gasReader, r.gasTimeout
	held := false
	if l := r.gas.list(kind); l != nil {
		for _, e := range *l {
			if e.Round == round {
				held = true
				break
			}
		}
	}
	r.mtx.Unlock()
	if rr == nil || held {
		return
	}

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	receipt, err := rr.TransactionReceipt(rctx, txHash)
	if err != nil || receipt == nil {
		r.logger.Debug("funds check: gas not recorded, the receipt read failed", "kind", kind, "round", round, "tx", txHash, "error", err)
		return
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return
	}

	r.mtx.Lock()
	defer r.mtx.Unlock()
	l := r.gas.list(kind)
	if l == nil {
		return
	}
	for _, e := range *l {
		if e.Round == round {
			return
		}
	}
	*l = append(*l, gasRecord{Round: round, Gas: receipt.GasUsed})
	if n := len(*l); n > gasRecordsPerKind {
		*l = append([]gasRecord(nil), (*l)[n-gasRecordsPerKind:]...)
	}
	if err := r.stateStore.Put(gasRecordsKey, r.gas); err != nil {
		r.logger.Debug("funds check: saving gas records", "error", err)
	}
}

// highestGas returns the highest recorded gas used of each kind, 0 for a
// kind with no record.
func (r *RedistributionState) highestGas() (commit, reveal, claim uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.gas.highest(GasCommit), r.gas.highest(GasReveal), r.gas.highest(GasClaim)
}

// FundsCheckGas is what the funds check reads from the gas records:
// the highest recorded gas used of each kind (0 with none), their sum per
// round with avgTxGas for a kind with none, and the number of rounds the
// requirement covers. Active is fees.funds-check.gas-from-receipts.
type FundsCheckGas struct {
	Active   bool
	Commit   uint64
	Reveal   uint64
	Claim    uint64
	PerRound uint64
	Rounds   uint64
}

// fundsCheckRounds is the number of rounds the requirement covers, whole
// rounds of commit, reveal and claim.
const fundsCheckRounds = minTxCountToCover / 3

// fundsCheckGas returns the gas figures of the funds check.
func (a *Agent) fundsCheckGas() FundsCheckGas {
	commit, reveal, claim := a.state.highestGas()
	perRound := uint64(0)
	for _, g := range []uint64{commit, reveal, claim} {
		if g == 0 {
			g = avgTxGas
		}
		perRound += g
	}
	return FundsCheckGas{
		Active:   a.FundsCheckActive(),
		Commit:   commit,
		Reveal:   reveal,
		Claim:    claim,
		PerRound: perRound,
		Rounds:   fundsCheckRounds,
	}
}

// FundsCheckActive reports whether fees.funds-check.gas-from-receipts is
// on, so that the funds check uses the recorded gas.
func (a *Agent) FundsCheckActive() bool {
	return a.gasFromReceipts.Load()
}

// FundsCheckGas returns the gas figures of the funds check, shown with the
// key off too.
func (a *Agent) FundsCheckGas() FundsCheckGas {
	return a.fundsCheckGas()
}

// WithFundsCheckGasFromReceipts sets fees.funds-check.gas-from-receipts:
// with it on, the funds check requires the larger of today's figure and
// fundsCheckRounds rounds of the recorded gas.
func WithFundsCheckGasFromReceipts(on bool) AgentOption {
	return func(a *Agent) { a.gasFromReceipts.Store(on) }
}
