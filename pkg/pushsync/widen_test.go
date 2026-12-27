// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

const widenRadius = 3

var errOverdraft = errors.New("overdraft")

// filterLog records the filters a ClosestPeer function was asked with.
type filterLog struct {
	mu      sync.Mutex
	filters []topology.Select
}

func (l *filterLog) add(f topology.Select) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.filters = append(l.filters, f)
}

func (l *filterLog) get() []topology.Select {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]topology.Select(nil), l.filters...)
}

// unreachableDriver is the topology mock for a node that is not publicly
// reachable, so the handler never takes its direct-store path.
type unreachableDriver struct {
	topology.Driver
}

func (unreachableDriver) IsReachable() bool { return false }

// widenForwarder describes the forwarder of a widenSetup.
type widenForwarder struct {
	widen bool
	// wait turns on pushsync-wait-on-overdraft, the bounded wait.
	wait        bool
	unreachable bool
	// capacityDoubling is 1 unless set, or 0 on a node that is not
	// reachable, which never takes the direct-store path anyway.
	capacityDoubling uint8
	// po is the forwarder's proximity to the chunk; widenRadius unless
	// set. With the default doubling of 1 that is within the storage
	// radius, so Bee v2.8.5 lets the forwarder store as want self, and
	// below the committed depth, so it forwards first.
	po   int
	acct accounting.Interface
	// skippedErr is what the forwarder's search answers once the storer is
	// skipped; ErrWantSelf unless set.
	skippedErr error
}

// widenSetup is an origin, a forwarder and a storer within the chunk's AOR.
// The forwarder's ClosestPeer is answered by closest.
type widenSetup struct {
	chunk        swarm.Chunk
	storer       swarm.Address
	origin       *pushsync.PushSync
	forwarder    *pushsync.PushSync
	storerStore  *testStorer
	forwardStore *testStorer
}

func newSigner(t *testing.T) crypto.Signer {
	t.Helper()
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	return crypto.NewDefaultSigner(key)
}

func newWidenNode(t *testing.T, addr swarm.Address, recorder *streamtest.Recorder, signer crypto.Signer, capacityDoubling uint8, acct accounting.Interface, driver topology.Driver) (*pushsync.PushSync, *testStorer) {
	t.Helper()
	storer := &testStorer{
		chunksPut:      make(map[string]swarm.Chunk),
		chunksReported: make(map[string]int),
	}
	if acct == nil {
		acct = accountingmock.NewAccounting()
	}
	validStamp := func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil }
	radiusFunc := func() (uint8, error) { return widenRadius, nil }
	ps := pushsync.New(addr, 1, blockHash.Bytes(), streamtest.NewRecorderDisconnecter(recorder), storer, radiusFunc, driver, true, func(swarm.Chunk) {}, func(*soc.SOC) {}, validStamp, log.Noop, acct, pricermock.NewMockService(fixedPrice, fixedPrice), signer, nil, stabilmock.NewSubscriber(true), capacityDoubling)
	t.Cleanup(func() { ps.Close() })
	return ps, storer
}

func newWidenSetup(t *testing.T, fw widenForwarder, closest func(storer swarm.Address, wantSelf bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error)) widenSetup {
	t.Helper()

	storerSigner := newSigner(t)
	pubKey, err := storerSigner.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	// the chunk is within the storer's AOR; the origin shares no bits with
	// it and the forwarder shares fw.po bits
	chunk := testingc.GenerateValidRandomChunkAt(t, storer, widenRadius)
	flipBit := func(a swarm.Address, bit int) swarm.Address {
		b := a.Clone().Bytes()
		b[bit/8] ^= 0x80 >> (bit % 8)
		return swarm.NewAddress(b)
	}
	po := fw.po
	if po == 0 {
		po = widenRadius
		if fw.capacityDoubling == 0 && !fw.unreachable {
			fw.capacityDoubling = 1
		}
	}
	forwarder := flipBit(chunk.Address(), po)
	origin := flipBit(chunk.Address(), 0)

	psStorer, storerStore := newWidenNode(t, storer, nil, storerSigner, 0, nil, mock.NewTopologyDriver(mock.WithClosestPeerErr(topology.ErrWantSelf)))

	var driver topology.Driver = mock.NewTopologyDriver(
		mock.WithClosestPeerFunc(func(_ swarm.Address, wantSelf bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error) {
			if swarm.ContainsAddress(skipPeers, storer) {
				if fw.skippedErr != nil {
					return swarm.ZeroAddress, fw.skippedErr
				}
				return swarm.ZeroAddress, topology.ErrWantSelf
			}
			return closest(storer, wantSelf, filter, skipPeers...)
		}),
	)
	if fw.unreachable {
		driver = unreachableDriver{driver}
	}
	forwarderRecorder := streamtest.New(streamtest.WithProtocols(psStorer.Protocol()), streamtest.WithBaseAddr(forwarder))
	psForwarder, forwardStore := newWidenNode(t, forwarder, forwarderRecorder, newSigner(t), fw.capacityDoubling, fw.acct, driver)
	psForwarder.SetWidenOnWantSelf(fw.widen)
	psForwarder.SetWaitOnOverdraft(fw.wait)

	originRecorder := streamtest.New(streamtest.WithProtocols(psForwarder.Protocol()), streamtest.WithBaseAddr(origin))
	psOrigin, _ := newWidenNode(t, origin, originRecorder, newSigner(t), 0, nil, mock.NewTopologyDriver(mock.WithPeers(forwarder)))

	return widenSetup{
		chunk:        chunk,
		storer:       storer,
		origin:       psOrigin,
		forwarder:    psForwarder,
		storerStore:  storerStore,
		forwardStore: forwardStore,
	}
}

// push sends the chunk from the origin. The forwarder's own receipt may be
// shallow for the origin; the tests check where the chunk landed.
func (s widenSetup) push(t *testing.T) {
	t.Helper()
	if _, err := s.origin.PushChunkToClosest(context.Background(), s.chunk); err != nil && !errors.Is(err, pushsync.ErrShallowReceipt) {
		t.Fatal(err)
	}
}

func (s widenSetup) wantStoredAt(t *testing.T, atStorer bool) {
	t.Helper()
	storer := s.storerStore.hasChunk(t, s.chunk.Address())
	forwarder := s.forwardStore.hasChunk(t, s.chunk.Address())
	if storer != atStorer || forwarder == atStorer {
		t.Fatalf("stored at storer %t, at forwarder %t; want only at the %s", storer, forwarder, map[bool]string{true: "storer", false: "forwarder"}[atStorer])
	}
}

// wantCounters checks the forwarder's want-self counters. The origin can
// return before the forwarder's handler has counted its store, so it polls
// for up to 2 s.
func (s widenSetup) wantCounters(t *testing.T, outside, inside, widened, overdraft float64) {
	t.Helper()
	want := [4]float64{outside, inside, widened, overdraft}
	var got [4]float64
	for deadline := time.Now().Add(2 * time.Second); ; {
		got = [4]float64{s.forwarder.WantSelfStored("outside"), s.forwarder.WantSelfStored("inside"), s.forwarder.WantSelfWidened(), s.forwarder.WantSelfOverdraft()}
		if got == want || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got != want {
		t.Fatalf("want_self stored outside, stored inside, widened, overdraft: got %v, want %v", got, want)
	}
}

func onOff(on bool) string { return map[bool]string{false: "setting off", true: "setting on"}[on] }

// unhealthyCloser answers like Kademlia when the only closer peer is
// reachable but not healthy.
func unhealthyCloser(storer swarm.Address, _ bool, filter topology.Select, _ ...swarm.Address) (swarm.Address, error) {
	if filter.Healthy {
		return swarm.ZeroAddress, topology.ErrWantSelf
	}
	return storer, nil
}

// TestWidenOnWantSelfUnhealthyCloserPeer: a forwarder whose only closer
// peer is reachable but unhealthy forwards the chunk to that peer with
// either setting: off is Bee v2.8.5's widening, on is wasp's (#979).
func TestWidenOnWantSelfUnhealthyCloserPeer(t *testing.T) {
	t.Parallel()

	t.Run("setting off forwards to the closer peer", func(t *testing.T) {
		t.Parallel()

		s := newWidenSetup(t, widenForwarder{}, unhealthyCloser)
		s.push(t)
		s.wantStoredAt(t, true)
		s.wantCounters(t, 0, 0, 1, 0)
	})

	t.Run("setting on forwards to the closer peer", func(t *testing.T) {
		t.Parallel()

		var (
			mu          sync.Mutex
			widenedSelf []bool
		)
		s := newWidenSetup(t, widenForwarder{widen: true}, func(storer swarm.Address, wantSelf bool, filter topology.Select, skip ...swarm.Address) (swarm.Address, error) {
			if filter.Reachable && !filter.Healthy {
				mu.Lock()
				widenedSelf = append(widenedSelf, wantSelf)
				mu.Unlock()
			}
			return unhealthyCloser(storer, wantSelf, filter, skip...)
		})
		s.push(t)
		s.wantStoredAt(t, true)
		s.wantCounters(t, 0, 0, 1, 0)

		// the widened search must still include the forwarder itself, so
		// it only returns a peer closer than the forwarder
		mu.Lock()
		defer mu.Unlock()
		if len(widenedSelf) == 0 {
			t.Fatal("no widened search")
		}
		for _, self := range widenedSelf {
			if !self {
				t.Fatal("widened search left the forwarder itself out")
			}
		}
	})
}

// TestWidenOnWantSelfUnreachableCloserPeer: a closer peer that is not
// reachable is never used on want self, because it may leave itself out
// of its own search and send the chunk back. The forwarder stores the chunk
// and never asks without the reachable filter (#979).
func TestWidenOnWantSelfUnreachableCloserPeer(t *testing.T) {
	t.Parallel()

	var filters filterLog
	s := newWidenSetup(t, widenForwarder{widen: true}, func(storer swarm.Address, _ bool, filter topology.Select, _ ...swarm.Address) (swarm.Address, error) {
		filters.add(filter)
		if filter.Reachable || filter.Healthy {
			return swarm.ZeroAddress, topology.ErrWantSelf
		}
		return storer, nil
	})
	s.push(t)
	s.wantStoredAt(t, false)
	s.wantCounters(t, 1, 0, 0, 0)

	want := []topology.Select{{Reachable: true, Healthy: true}, {Reachable: true}}
	got := filters.get()
	// The handler first asks once without filters, only to decide whether
	// to take the inflight key of Bee v2.8.5; that search sends nothing.
	if len(got) > 0 && got[0] == (topology.Select{}) {
		got = got[1:]
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got filters %+v, want exactly %+v", got, want)
	}
}

// TestWidenOffUnreachableCloserPeer: with the setting off, the forwarder
// widens as Bee v2.8.5 does, down to a closer peer that is not reachable.
// A copy sent back by that peer would be refused by the inflight key.
func TestWidenOffUnreachableCloserPeer(t *testing.T) {
	t.Parallel()

	s := newWidenSetup(t, widenForwarder{}, func(storer swarm.Address, _ bool, filter topology.Select, _ ...swarm.Address) (swarm.Address, error) {
		if filter.Reachable || filter.Healthy {
			return swarm.ZeroAddress, topology.ErrWantSelf
		}
		return storer, nil
	})
	s.push(t)
	s.wantStoredAt(t, true)
	s.wantCounters(t, 0, 0, 1, 0)
}

// TestWidenOnWantSelfPeersGone: when the reachable search finds no peer at
// all, because peers left between the two searches, the original want self
// is kept and the forwarder stores the chunk (#979).
func TestWidenOnWantSelfPeersGone(t *testing.T) {
	t.Parallel()

	s := newWidenSetup(t, widenForwarder{widen: true}, func(_ swarm.Address, _ bool, filter topology.Select, _ ...swarm.Address) (swarm.Address, error) {
		if filter.Healthy {
			return swarm.ZeroAddress, topology.ErrWantSelf
		}
		return swarm.ZeroAddress, topology.ErrNotFound
	})
	s.push(t)
	s.wantStoredAt(t, false)
	s.wantCounters(t, 1, 0, 0, 0)

	// The handler path above would also store on ErrNotFound, because
	// pushToClosest turns a full node's ErrNotFound into ErrWantSelf; the
	// search itself must keep the original error.
	if _, err := s.forwarder.ClosestPeer(s.chunk.Address(), false, nil); !errors.Is(err, topology.ErrWantSelf) {
		t.Fatalf("closest peer: got %v, want %v", err, topology.ErrWantSelf)
	}
}

// TestWidenOnWantSelfNoCloserPeer: with no peer closer than the forwarder,
// the forwarder stores the chunk itself with either setting (#979).
func TestWidenOnWantSelfNoCloserPeer(t *testing.T) {
	t.Parallel()

	for _, widen := range []bool{false, true} {
		t.Run(onOff(widen), func(t *testing.T) {
			t.Parallel()

			s := newWidenSetup(t, widenForwarder{widen: widen}, func(swarm.Address, bool, topology.Select, ...swarm.Address) (swarm.Address, error) {
				return swarm.ZeroAddress, topology.ErrWantSelf
			})
			s.push(t)
			s.wantStoredAt(t, false)
			s.wantCounters(t, 1, 0, 0, 0)
		})
	}
}

// TestWantSelfStoredDepth: the depth label is taken against the committed
// depth, the direct-store gate (#979).
func TestWantSelfStoredDepth(t *testing.T) {
	t.Parallel()

	noCloser := func(swarm.Address, bool, topology.Select, ...swarm.Address) (swarm.Address, error) {
		return swarm.ZeroAddress, topology.ErrWantSelf
	}

	t.Run("within the radius on a node that is not reachable is inside", func(t *testing.T) {
		t.Parallel()

		s := newWidenSetup(t, widenForwarder{unreachable: true, po: widenRadius + 2}, noCloser)
		s.push(t)
		s.wantStoredAt(t, false)
		s.wantCounters(t, 0, 1, 0, 0)
	})

	t.Run("exactly at the committed depth on a node that is not reachable is inside", func(t *testing.T) {
		t.Parallel()

		s := newWidenSetup(t, widenForwarder{unreachable: true, po: widenRadius}, noCloser)
		s.push(t)
		s.wantStoredAt(t, false)
		s.wantCounters(t, 0, 1, 0, 0)
	})

	t.Run("within the radius but below the committed depth is outside", func(t *testing.T) {
		t.Parallel()

		// with doubling 1 the committed depth is widenRadius+1
		s := newWidenSetup(t, widenForwarder{capacityDoubling: 1, po: widenRadius}, noCloser)
		s.push(t)
		s.wantStoredAt(t, false)
		s.wantCounters(t, 1, 0, 0, 0)
	})
}

// TestWantSelfOverdraft: a want self reached because the closer peer was
// skipped for overdraft is counted, with either widen setting, once the
// bounded wait of pushsync-wait-on-overdraft is used up (#979, #986).
// With that setting off the forwarder waits until its context ends.
func TestWantSelfOverdraft(t *testing.T) {
	t.Parallel()

	for _, widen := range []bool{false, true} {
		t.Run(onOff(widen), func(t *testing.T) {
			t.Parallel()

			acct := accountingmock.NewAccounting(accountingmock.WithPrepareCreditFunc(func(swarm.Address, uint64, bool) (accounting.Action, error) {
				return nil, errOverdraft
			}))
			s := newWidenSetup(t, widenForwarder{widen: widen, wait: true, acct: acct}, func(storer swarm.Address, _ bool, _ topology.Select, _ ...swarm.Address) (swarm.Address, error) {
				return storer, nil
			})
			s.push(t)
			s.wantStoredAt(t, false)
			s.wantCounters(t, 1, 0, 0, 1)
		})
	}
}

// TestWidenOnWantSelfOrigin: an origin never includes itself in the
// search, so the setting does not change which peer it pushes to or which
// filters it asks with (#979).
func TestWidenOnWantSelfOrigin(t *testing.T) {
	t.Parallel()

	for _, widen := range []bool{false, true} {
		t.Run(onOff(widen), func(t *testing.T) {
			t.Parallel()

			signer := newSigner(t)
			pubKey, err := signer.PublicKey()
			if err != nil {
				t.Fatal(err)
			}
			storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			chunk := testingc.GenerateValidRandomChunkAt(t, storer, widenRadius)

			psStorer, storerStore := newWidenNode(t, storer, nil, signer, 0, nil, mock.NewTopologyDriver(mock.WithClosestPeerErr(topology.ErrWantSelf)))

			var (
				filters  filterLog
				mu       sync.Mutex
				selfSeen bool
			)
			originRecorder := streamtest.New(streamtest.WithProtocols(psStorer.Protocol()))
			psOrigin, originStore := newWidenNode(t, swarm.RandAddress(t), originRecorder, nil, 0, nil, mock.NewTopologyDriver(
				mock.WithClosestPeerFunc(func(_ swarm.Address, wantSelf bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error) {
					filters.add(filter)
					mu.Lock()
					selfSeen = selfSeen || wantSelf
					mu.Unlock()
					if swarm.ContainsAddress(skipPeers, storer) || filter.Healthy {
						return swarm.ZeroAddress, topology.ErrNotFound
					}
					return storer, nil
				}),
			))
			psOrigin.SetWidenOnWantSelf(widen)

			if _, err := psOrigin.PushChunkToClosest(context.Background(), chunk); err != nil {
				t.Fatal(err)
			}
			if !storerStore.hasChunk(t, chunk.Address()) || originStore.hasChunk(t, chunk.Address()) {
				t.Fatal("want the chunk at the storer only")
			}
			mu.Lock()
			defer mu.Unlock()
			if selfSeen {
				t.Fatal("origin included itself in the peer search")
			}
			want := []topology.Select{{Reachable: true, Healthy: true}, {Reachable: true}}
			if got := filters.get(); len(got) < len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("got filters %+v, want them to start with %+v", got, want)
			}
			if got := psOrigin.WantSelfWidened(); got != 0 {
				t.Fatalf("origin widened %v times, want 0", got)
			}
		})
	}
}

// TestWantSelfStoredOnlyOnSuccess: a want-self store that fails before
// its receipt is sent is not counted (#979).
func TestWantSelfStoredOnlyOnSuccess(t *testing.T) {
	t.Parallel()

	acct := accountingmock.NewAccounting(accountingmock.WithPrepareDebitFunc(func(swarm.Address, uint64) (accounting.Action, error) {
		return nil, errOverdraft
	}))
	s := newWidenSetup(t, widenForwarder{acct: acct}, func(swarm.Address, bool, topology.Select, ...swarm.Address) (swarm.Address, error) {
		return swarm.ZeroAddress, topology.ErrWantSelf
	})
	if _, err := s.origin.PushChunkToClosest(context.Background(), s.chunk); err == nil {
		t.Fatal("got no error, want the forwarder's store to fail")
	}
	s.wantCounters(t, 0, 0, 0, 0)
}

// TestWantSelfOverdraftOtherError: a search that fails with an error other
// than ErrWantSelf while closer peers are skipped for overdraft is not
// counted as an overdraft want self (#979).
func TestWantSelfOverdraftOtherError(t *testing.T) {
	t.Parallel()

	acct := accountingmock.NewAccounting(accountingmock.WithPrepareCreditFunc(func(swarm.Address, uint64, bool) (accounting.Action, error) {
		return nil, errOverdraft
	}))
	s := newWidenSetup(t, widenForwarder{acct: acct, skippedErr: errors.New("search failed")}, func(storer swarm.Address, _ bool, _ topology.Select, _ ...swarm.Address) (swarm.Address, error) {
		return storer, nil
	})
	if _, err := s.origin.PushChunkToClosest(context.Background(), s.chunk); err == nil {
		t.Fatal("got no error, want the forwarder's search error")
	}
	s.wantCounters(t, 0, 0, 0, 0)
}
