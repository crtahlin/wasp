// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// Declarations of the gas records of the funds check (#910), so that its
// tests compile against today's behaviour. Nothing here records, reads or
// uses a record yet.

const (
	gasRecordsKey     = "redistribution_gas_used"
	gasRecordsPerKind = 5
	gasRecordTimeout  = 5 * time.Second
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

type gasRecord struct {
	Round uint64 `json:"round"`
	Gas   uint64 `json:"gas"`
}

type gasRecords struct {
	ChainID int64       `json:"chainId"`
	Commit  []gasRecord `json:"commit"`
	Reveal  []gasRecord `json:"reveal"`
	Claim   []gasRecord `json:"claim"`
}

// UseGasRecords does nothing yet.
func (r *RedistributionState) UseGasRecords(int64, ReceiptReader) {}

// RecordGas does nothing yet.
func (r *RedistributionState) RecordGas(context.Context, GasKind, uint64, common.Hash) {}

// FundsCheckGas is what the funds check reads from the gas records.
type FundsCheckGas struct {
	Active   bool
	Commit   uint64
	Reveal   uint64
	Claim    uint64
	PerRound uint64
	Rounds   uint64
}

// FundsCheckGas returns nothing yet.
func (a *Agent) FundsCheckGas() FundsCheckGas { return FundsCheckGas{} }

// WithFundsCheckGasFromReceipts does nothing yet.
func WithFundsCheckGasFromReceipts(bool) AgentOption { return func(*Agent) {} }
