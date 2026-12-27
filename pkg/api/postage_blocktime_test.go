// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/wrapped"
)

// TestBatchTTLFollowsBlockTime: the TTL is remaining blocks times the block
// time the node reports now, not a fixed one, and a block time that is not a
// whole number of seconds is not truncated (#540).
func TestBatchTTLFollowsBlockTime(t *testing.T) {
	t.Parallel()

	b := postagetesting.MustNewBatch()
	b.Value = big.NewInt(105)
	// (105 - 5) / 2 = 50 blocks remaining
	cs := &postage.ChainState{Block: 10, TotalAmount: big.NewInt(5), CurrentPrice: big.NewInt(2)}

	for _, tc := range []struct {
		name      string
		blockTime time.Duration
		ttl       int64
	}{
		{"5 s blocks", 5 * time.Second, 250},
		{"2 s blocks", 2 * time.Second, 100},
		{"2.5 s blocks", 2500 * time.Millisecond, 125},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bs := mock.New(mock.WithChainState(cs), mock.WithBatch(b))
			ts, _, _, _, _ := newTestServer(t, testServerOptions{
				BatchStore:    bs,
				BlockTime:     time.Hour, // must be ignored when BlockTimeFunc is set
				BlockTimeFunc: func() time.Duration { return tc.blockTime },
			})

			var got api.PostageBatchResponse
			jsonhttptest.Request(t, ts, http.MethodGet, "/batches/"+hex.EncodeToString(b.ID), http.StatusOK,
				jsonhttptest.WithUnmarshalJSONResponse(&got),
			)
			if got.BatchTTL != tc.ttl {
				t.Fatalf("got TTL %d, want %d", got.BatchTTL, tc.ttl)
			}
		})
	}
}

// TestBatchTTLAcrossMissedSlot: with the block time the node measures, one
// missed slot changes the TTL by less than 2 %, not by the 11 % of a window
// of 9 blocks in 50 s (#556 test 11). The chain has 5 s blocks, a header
// read every 10 blocks, and the slot at 425 s missed.
func TestBatchTTLAcrossMissedSlot(t *testing.T) {
	t.Parallel()

	b := postagetesting.MustNewBatch()
	b.Value = big.NewInt(100_005)
	// (100005 - 5) / 2 = 50,000 blocks remaining
	cs := &postage.ChainState{Block: 10, TotalAmount: big.NewInt(5), CurrentPrice: big.NewInt(2)}

	var observed atomic.Pointer[func() time.Duration]
	unset := func() time.Duration { return time.Hour }
	observed.Store(&unset)
	client, _, _, _, _ := newTestServer(t, testServerOptions{
		BatchStore:    mock.New(mock.WithChainState(cs), mock.WithBatch(b)),
		BlockTimeFunc: func() time.Duration { return (*observed.Load())() },
	})

	// The requests run outside the synctest bubble, which a test server's
	// network calls cannot run in; the bubble asks for a TTL and waits.
	ask, answer := make(chan struct{}), make(chan int64)
	go func() {
		for range ask {
			var got api.PostageBatchResponse
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/batches/"+hex.EncodeToString(b.ID), nil)
			var resp *http.Response
			if err == nil {
				resp, err = client.Do(req)
			}
			if err == nil {
				err = json.NewDecoder(resp.Body).Decode(&got)
				resp.Body.Close()
			}
			if err != nil {
				got.BatchTTL = -2
			}
			answer <- got.BatchTTL
		}
	}()
	defer close(ask)

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		header := func(context.Context, *big.Int) (*types.Header, error) {
			// 5 s blocks from 1000 at the start, the slot at 425 s missed
			slot := int64(time.Since(start) / (5 * time.Second))
			if slot == 85 {
				slot = 84 // no block in the missed slot: the newest is the one before
			}
			number := 1000 + slot
			if slot > 85 {
				number--
			}
			at := start.Add(time.Duration(slot) * 5 * time.Second)
			return &types.Header{Number: big.NewInt(number), Time: uint64(at.Unix())}, nil
		}
		backend := wrapped.NewBackend(backendmock.New(backendmock.WithHeaderbyNumberFunc(header)), 0, 5*time.Second, 10, wrapped.DefaultFeeHistoryBlockCount)
		f := transaction.ObservedBlockTime(backend, 5*time.Second)
		observed.Store(&f)

		ttl := map[time.Duration]int64{}
		for at := time.Duration(0); at <= 450*time.Second; at += time.Second {
			if _, err := backend.BlockNumber(context.Background()); err != nil {
				t.Fatal(err)
			}
			if at == 400*time.Second || at == 450*time.Second {
				ask <- struct{}{}
				ttl[at] = <-answer
			}
			time.Sleep(time.Second)
		}

		before, after := ttl[400*time.Second], ttl[450*time.Second]
		if before != 250_000 {
			t.Fatalf("TTL before the missed slot %d, want 250000 (50,000 blocks of 5 s)", before)
		}
		if change := float64(after-before) / float64(before); change < -0.02 || change > 0.02 {
			t.Fatalf("TTL %d before the missed-slot window and %d after it: %.1f %%, want less than 2 %%", before, after, 100*change)
		}
	})
}
