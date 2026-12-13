// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package failover_test

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/failover"
)

// methodLog records which endpoint was asked what.
type methodLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *methodLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, s)
}

func (l *methodLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

func (l *methodLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = nil
}

// recordingEndpoint answers every method a read or a send could use and
// records it under the endpoint's name; CallContract gives answer or err
// and records the block it was asked at.
func recordingEndpoint(name string, l *methodLog, head uint64, answer []byte, err error) failover.Endpoint {
	rec := func(m string) { l.add(name + " " + m) }
	return failover.Endpoint{
		Name: name,
		Backend: backendmock.New(
			backendmock.WithCallContractFunc(func(_ context.Context, _ ethereum.CallMsg, n *big.Int) ([]byte, error) {
				at := "latest"
				if n != nil {
					at = n.String()
				}
				rec("CallContract@" + at)
				return answer, err
			}),
			backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) { rec("BlockNumber"); return head, nil }),
			backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
				rec("HeaderByNumber")
				return &types.Header{Number: new(big.Int).SetUint64(head)}, nil
			}),
			backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error { rec("SendTransaction"); return nil }),
			backendmock.WithEstimateGasFunc(func(context.Context, ethereum.CallMsg) (uint64, error) { rec("EstimateGas"); return 1, nil }),
			backendmock.WithNonceAtFunc(func(context.Context, common.Address, *big.Int) (uint64, error) { rec("NonceAt"); return 0, nil }),
			backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { rec("PendingNonceAt"); return 0, nil }),
			backendmock.WithBalanceAt(func(context.Context, common.Address, *big.Int) (*big.Int, error) {
				rec("BalanceAt")
				return big.NewInt(0), nil
			}),
			backendmock.WithCodeAtFunc(func(context.Context, common.Address, *big.Int) ([]byte, error) { rec("CodeAt"); return nil, nil }),
		),
		Dial: func(context.Context) (transaction.Backend, error) {
			rec("Dial")
			return nil, errDown
		},
	}
}

// TestCallContractElsewhereLeavesTheBackendAlone: the read goes to the
// first other connected endpoint at the requested block, is an eth_call
// and nothing else, and leaves the active endpoint, the highest block
// seen and every connection as they were (#903).
func TestCallContractElsewhereLeavesTheBackendAlone(t *testing.T) {
	t.Parallel()

	l := &methodLog{}
	b := newBackend(t,
		recordingEndpoint("a", l, 100, []byte{0xa}, nil),
		recordingEndpoint("b", l, 90, []byte{0xb}, nil),
		recordingEndpoint("c", l, 80, []byte{0xc}, nil),
	)
	ctx := context.Background()
	if _, err := b.BlockNumber(ctx); err != nil {
		t.Fatal(err)
	}
	highest := failover.Highest(b)
	conns := []any{failover.Connected(b, 0), failover.Connected(b, 1), failover.Connected(b, 2)}
	l.reset()

	v, err := b.CallContractElsewhere(ctx, ethereum.CallMsg{}, big.NewInt(77))
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0] != 0xb {
		t.Fatalf("answer %x, want endpoint b's", v)
	}
	if got := l.list(); !slices.Equal(got, []string{"b CallContract@77"}) {
		t.Fatalf("calls %v, want one eth_call on b at block 77", got)
	}
	if got := failover.ActiveIndex(b); got != 0 {
		t.Fatalf("active endpoint moved to %d", got)
	}
	if got := failover.Highest(b); got != highest {
		t.Fatalf("highest block seen moved from %d to %d", highest, got)
	}
	for i, c := range conns {
		if failover.Connected(b, i) != c {
			t.Fatalf("connection of endpoint %d replaced", i)
		}
	}
}

// TestCallContractElsewherePassesOverAnEndpointThatDoesNotAnswer: an
// endpoint that does not answer is passed over, without the active
// endpoint moving; an endpoint that answers with an error is the answer.
func TestCallContractElsewherePassesOverAnEndpointThatDoesNotAnswer(t *testing.T) {
	t.Parallel()

	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		l := &methodLog{}
		b := newBackend(t,
			recordingEndpoint("a", l, 100, []byte{0xa}, nil),
			recordingEndpoint("b", l, 100, nil, errDown),
			recordingEndpoint("c", l, 100, []byte{0xc}, nil),
		)
		v, err := b.CallContractElsewhere(context.Background(), ethereum.CallMsg{}, big.NewInt(5))
		if err != nil || len(v) != 1 || v[0] != 0xc {
			t.Fatalf("got %x %v, want endpoint c's answer", v, err)
		}
		if got := l.list(); !slices.Equal(got, []string{"b CallContract@5", "c CallContract@5"}) {
			t.Fatalf("calls %v", got)
		}
		if got := failover.ActiveIndex(b); got != 0 {
			t.Fatalf("active endpoint moved to %d", got)
		}
	})

	t.Run("an answer", func(t *testing.T) {
		t.Parallel()
		l := &methodLog{}
		b := newBackend(t,
			recordingEndpoint("a", l, 100, []byte{0xa}, nil),
			recordingEndpoint("b", l, 100, nil, errReverted),
			recordingEndpoint("c", l, 100, []byte{0xc}, nil),
		)
		if _, err := b.CallContractElsewhere(context.Background(), ethereum.CallMsg{}, big.NewInt(5)); !errors.Is(err, errReverted) {
			t.Fatalf("got %v, want the revert", err)
		}
		if got := l.list(); !slices.Equal(got, []string{"b CallContract@5"}) {
			t.Fatalf("calls %v, want only b asked", got)
		}
	})

	t.Run("none answers", func(t *testing.T) {
		t.Parallel()
		l := &methodLog{}
		b := newBackend(t,
			recordingEndpoint("a", l, 100, []byte{0xa}, nil),
			recordingEndpoint("b", l, 100, nil, errDown),
		)
		_, err := b.CallContractElsewhere(context.Background(), ethereum.CallMsg{}, big.NewInt(5))
		if !errors.Is(err, transaction.ErrEndpointUnreachable) || !errors.Is(err, errDown) {
			t.Fatalf("got %v, want unreachable wrapping the cause", err)
		}
		if got := failover.ActiveIndex(b); got != 0 {
			t.Fatalf("active endpoint moved to %d", got)
		}
		if slices.Contains(l.list(), "b Dial") {
			t.Fatal("dialled an endpoint")
		}
	})
}

// TestCallContractElsewhereWithNoOtherEndpoint: an endpoint without a
// connection is not dialled, and with no other connected endpoint the
// answer is ErrNoOtherEndpoint with no call made.
func TestCallContractElsewhereWithNoOtherEndpoint(t *testing.T) {
	t.Parallel()

	l := &methodLog{}
	down := recordingEndpoint("b", l, 0, nil, nil)
	down.Backend = nil
	b := newBackend(t, recordingEndpoint("a", l, 100, []byte{0xa}, nil), down)
	if _, err := b.CallContractElsewhere(context.Background(), ethereum.CallMsg{}, big.NewInt(5)); !errors.Is(err, transaction.ErrNoOtherEndpoint) {
		t.Fatalf("got %v, want ErrNoOtherEndpoint", err)
	}
	if got := l.list(); len(got) != 0 {
		t.Fatalf("calls %v, want none", got)
	}
}
