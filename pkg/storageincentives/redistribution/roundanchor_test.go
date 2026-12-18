// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	transactionMock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// revertAnswerError is a JSON-RPC revert answer with data.
type revertAnswerError struct{ data string }

func (revertAnswerError) Error() string    { return "execution reverted" }
func (revertAnswerError) ErrorCode() int   { return 3 }
func (e revertAnswerError) ErrorData() any { return e.data }

// TestRoundAnchorAt: the anchor is currentRoundAnchor() at the given
// block, on the endpoint in use or elsewhere (#933).
func TestRoundAnchorAt(t *testing.T) {
	t.Parallel()

	contractAddr := common.HexToAddress("ffff")
	anchor := bytes.Repeat([]byte{0x42}, 32)
	type call struct {
		block     uint64
		elsewhere bool
	}
	var calls []call
	tx := transactionMock.New(
		transactionMock.WithCallAtFunc(func(_ context.Context, req *transaction.TxRequest, block uint64, elsewhere bool) ([]byte, error) {
			if *req.To != contractAddr || !bytes.Equal(req.Data[:4], redistributionContractABI.Methods["currentRoundAnchor"].ID) {
				return nil, errors.New("unexpected call")
			}
			calls = append(calls, call{block, elsewhere})
			if block == 99 {
				return nil, errors.New("header not found")
			}
			return anchor, nil
		}),
	)
	c := redistribution.New(swarm.RandAddress(t), common.Address{}, log.Noop, tx, contractAddr, redistributionContractABI, 0)

	got, err := c.RoundAnchorAt(context.Background(), 1520)
	if err != nil || !bytes.Equal(got, anchor) {
		t.Fatalf("RoundAnchorAt = %x, %v", got, err)
	}
	got, err = c.RoundAnchorAtElsewhere(context.Background(), 1672)
	if err != nil || !bytes.Equal(got, anchor) {
		t.Fatalf("RoundAnchorAtElsewhere = %x, %v", got, err)
	}
	if _, err := c.RoundAnchorAt(context.Background(), 99); err == nil {
		t.Fatal("want the call's error")
	}
	want := []call{{1520, false}, {1672, true}, {99, false}}
	if len(calls) != len(want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls %v, want %v", calls, want)
		}
	}
}

// TestEstimateCommit: commit(0x00..00, round) is simulated from the node's
// address at the latest block; its revert is returned for EstimateRevert
// to classify, and nothing is sent (#933).
func TestEstimateCommit(t *testing.T) {
	t.Parallel()

	contractAddr := common.HexToAddress("ffff")
	already := redistributionContractABI.Errors["AlreadyCommitted"].ID
	var answer error
	var sent bool
	tx := transactionMock.New(
		transactionMock.WithCallFunc(func(_ context.Context, req *transaction.TxRequest) ([]byte, error) {
			want, err := redistributionContractABI.Pack("commit", common.Hash{}, uint64(10))
			if err != nil {
				t.Fatal(err)
			}
			if *req.To != contractAddr || !bytes.Equal(req.Data, want) {
				return nil, errors.New("unexpected call")
			}
			return nil, answer
		}),
		transactionMock.WithSendFunc(func(context.Context, *transaction.TxRequest, int) (common.Hash, error) {
			sent = true
			return common.Hash{}, nil
		}),
	)
	c := redistribution.New(swarm.RandAddress(t), common.Address{}, log.Noop, tx, contractAddr, redistributionContractABI, 0)

	if err := c.EstimateCommit(context.Background(), 10); err != nil {
		t.Fatalf("passing estimate: %v", err)
	}
	answer = revertAnswerError{data: common.Bytes2Hex(already[:4])}
	err := c.EstimateCommit(context.Background(), 10)
	if kind, _ := redistribution.EstimateRevert(err); kind != redistribution.RevertCommitted {
		t.Fatalf("kind %v for %v, want committed", kind, err)
	}
	if sent {
		t.Fatal("a transaction was sent")
	}
}
