// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// alwaysStorer answers every unskipped search with the storer, a closer
// peer that is healthy and reachable.
func alwaysStorer(storer swarm.Address, _ bool, _ topology.Select, _ ...swarm.Address) (swarm.Address, error) {
	return storer, nil
}

// refuseCredit refuses the forwarder's credit with every peer for the
// first n calls, or always when n is negative.
func refuseCredit(n int32) accounting.Interface {
	var calls atomic.Int32
	return accountingmock.NewAccounting(accountingmock.WithPrepareCreditFunc(func(peer swarm.Address, price uint64, originated bool) (accounting.Action, error) {
		if n < 0 || calls.Add(1) <= n {
			return nil, errOverdraft
		}
		return accountingmock.NewAccounting().MakeCreditAction(peer, price), nil
	}))
}

// waitFor polls a counter for up to 2 s.
func waitFor(t *testing.T, name string, read func() float64, want float64) {
	t.Helper()
	var got float64
	for deadline := time.Now().Add(2 * time.Second); ; {
		if got = read(); got == want || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got != want {
		t.Fatalf("%s: got %v, want %v", name, got, want)
	}
}

// TestWaitOnOverdraftRefusedOnce: a closer peer whose credit is refused
// once, then accepted. With either setting the forwarder waits once and
// forwards: off is Bee v2.8.5's wait, on is wasp's bounded one (#986).
func TestWaitOnOverdraftRefusedOnce(t *testing.T) {
	t.Parallel()

	for _, wait := range []bool{false, true} {
		t.Run(onOff(wait), func(t *testing.T) {
			t.Parallel()

			s := newWidenSetup(t, widenForwarder{acct: refuseCredit(1)}, alwaysStorer)
			s.forwarder.SetWaitOnOverdraft(wait)
			s.push(t)
			s.wantStoredAt(t, true)
			waitFor(t, "overdraft waits", s.forwarder.WantSelfOverdraftWait, 1)
			waitFor(t, "overdraft want self", s.forwarder.WantSelfOverdraft, 0)
		})
	}
}

// TestWaitOnOverdraftContext: the wait ends when the context ends (#986).
func TestWaitOnOverdraftContext(t *testing.T) {
	t.Parallel()

	s := newWidenSetup(t, widenForwarder{acct: refuseCredit(-1)}, alwaysStorer)
	s.forwarder.SetWaitOnOverdraft(true)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := s.forwarder.ForwardToClosest(ctx, s.chunk)
	if took := time.Since(start); took > 400*time.Millisecond {
		t.Fatalf("returned after %v, want the wait to end with the context at 100 ms", took)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want %v", err, context.DeadlineExceeded)
	}
	if got := s.forwarder.WantSelfOverdraftWait(); got != 1 {
		t.Fatalf("overdraft waits: got %v, want 1", got)
	}
}

// TestWaitOnOverdraftBounded: with credit always refused, a delivery waits
// exactly MaxOverdraftWaits times, then returns want self as before (#986).
func TestWaitOnOverdraftBounded(t *testing.T) {
	t.Parallel()

	s := newWidenSetup(t, widenForwarder{acct: refuseCredit(-1)}, alwaysStorer)
	s.forwarder.SetWaitOnOverdraft(true)

	// enough for the capped waits, far short of an uncapped loop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := s.forwarder.ForwardToClosest(ctx, s.chunk)
	if !errors.Is(err, topology.ErrWantSelf) {
		t.Fatalf("got %v, want %v", err, topology.ErrWantSelf)
	}
	if got, want := s.forwarder.WantSelfOverdraftWait(), float64(pushsync.MaxOverdraftWaits); got != want {
		t.Fatalf("overdraft waits: got %v, want %v", got, want)
	}
	if got := s.forwarder.WantSelfOverdraft(); got != 1 {
		t.Fatalf("overdraft want self: got %v, want 1", got)
	}
}

// TestWaitOnOverdraftOffUncapped: with the setting off, a forwarder whose
// closer peer is always refused credit keeps waiting, as Bee v2.8.5 does,
// past MaxOverdraftWaits, until its context ends (#986).
func TestWaitOnOverdraftOffUncapped(t *testing.T) {
	t.Parallel()

	s := newWidenSetup(t, widenForwarder{acct: refuseCredit(-1)}, alwaysStorer)

	ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer cancel()
	err := s.forwarder.ForwardToClosest(ctx, s.chunk)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want %v", err, context.DeadlineExceeded)
	}
	if got := s.forwarder.WantSelfOverdraftWait(); got <= float64(pushsync.MaxOverdraftWaits) {
		t.Fatalf("overdraft waits: got %v, want more than %d", got, pushsync.MaxOverdraftWaits)
	}
	if got := s.forwarder.WantSelfOverdraft(); got != 0 {
		t.Fatalf("overdraft want self: got %v, want 0", got)
	}
}

// TestWaitOnOverdraftNoEntries: with the setting on, a want self with no
// peer skipped for overdraft returns at once, without a wait (#986).
func TestWaitOnOverdraftNoEntries(t *testing.T) {
	t.Parallel()

	s := newWidenSetup(t, widenForwarder{}, func(swarm.Address, bool, topology.Select, ...swarm.Address) (swarm.Address, error) {
		return swarm.ZeroAddress, topology.ErrWantSelf
	})
	s.forwarder.SetWaitOnOverdraft(true)

	start := time.Now()
	err := s.forwarder.ForwardToClosest(context.Background(), s.chunk)
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("returned after %v, want at once", took)
	}
	if !errors.Is(err, topology.ErrWantSelf) {
		t.Fatalf("got %v, want %v", err, topology.ErrWantSelf)
	}
	if got := s.forwarder.WantSelfOverdraftWait(); got != 0 {
		t.Fatalf("overdraft waits: got %v, want 0", got)
	}
}

// TestWaitOnOverdraftNotWhileInFlight: while a push is in flight, a want
// self with a peer skipped for overdraft does not wait; the forwarder waits
// for the push's result as before (#986).
func TestWaitOnOverdraftNotWhileInFlight(t *testing.T) {
	t.Parallel()

	const slowPush = 1500 * time.Millisecond

	chunk := testingc.GenerateTestRandomChunk()
	flipBit := func(a swarm.Address, bit int) swarm.Address {
		b := a.Clone().Bytes()
		b[bit/8] ^= 0x80 >> (bit % 8)
		return swarm.NewAddress(b)
	}
	forwarder := flipBit(chunk.Address(), widenRadius-1)
	// slow is within the radius, so the forwarder also tries a second peer
	// while its push to slow is in flight; overdrawn refuses credit
	slow := flipBit(chunk.Address(), widenRadius+1)
	overdrawn := flipBit(chunk.Address(), widenRadius+2)

	// the slow peer answers no push before slowPush, then fails it
	slowSpec := p2p.ProtocolSpec{
		Name:    pushsync.ProtocolName,
		Version: pushsync.ProtocolVersion,
		StreamSpecs: []p2p.StreamSpec{{
			Name: pushsync.StreamName,
			Handler: func(ctx context.Context, _ p2p.Peer, stream p2p.Stream) error {
				select {
				case <-time.After(slowPush):
				case <-ctx.Done():
				}
				_ = stream.Reset()
				return errors.New("slow peer failed")
			},
		}},
	}
	acct := accountingmock.NewAccounting(accountingmock.WithPrepareCreditFunc(func(peer swarm.Address, price uint64, _ bool) (accounting.Action, error) {
		if peer.Equal(overdrawn) {
			return nil, errOverdraft
		}
		return accountingmock.NewAccounting().MakeCreditAction(peer, price), nil
	}))
	driver := mock.NewTopologyDriver(mock.WithClosestPeerFunc(func(_ swarm.Address, _ bool, _ topology.Select, skipPeers ...swarm.Address) (swarm.Address, error) {
		for _, p := range []swarm.Address{slow, overdrawn} {
			if !swarm.ContainsAddress(skipPeers, p) {
				return p, nil
			}
		}
		return swarm.ZeroAddress, topology.ErrWantSelf
	}))
	recorder := streamtest.New(streamtest.WithProtocols(slowSpec), streamtest.WithBaseAddr(forwarder))
	ps, _ := newWidenNode(t, forwarder, recorder, newSigner(t), 0, acct, driver)
	ps.SetWaitOnOverdraft(true)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ps.ForwardToClosest(ctx, chunk) }()

	// the overdraft skip of the second peer happens right away, while the
	// push to the slow peer is still in flight
	time.Sleep(slowPush * 2 / 3)
	if got := ps.WantSelfOverdraftWait(); got != 0 {
		t.Fatalf("overdraft waits while a push was in flight: got %v, want 0", got)
	}

	select {
	case err := <-done:
		_ = err // only the end of the wait matters
	case <-ctx.Done():
		t.Fatal("push did not end")
	}
}
