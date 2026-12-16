// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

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

// widenSetup is an origin, a forwarder outside of the chunk's AOR and a
// storer within it. The forwarder's ClosestPeer is answered by closest.
type widenSetup struct {
	chunk        swarm.Chunk
	storer       swarm.Address
	origin       *pushsync.PushSync
	storerStore  *testStorer
	forwardStore *testStorer
}

func newWidenSetup(t *testing.T, widen bool, closest func(storer swarm.Address, wantSelf bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error)) widenSetup {
	t.Helper()

	const radius = 3

	newSigner := func() crypto.Signer {
		key, err := crypto.GenerateSecp256k1Key()
		if err != nil {
			t.Fatal(err)
		}
		return crypto.NewDefaultSigner(key)
	}
	storerSigner := newSigner()
	pubKey, err := storerSigner.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	// the chunk is within the storer's AOR; the forwarder and the origin
	// share fewer bits with it than the radius
	chunk := testingc.GenerateValidRandomChunkAt(t, storer, radius)
	flipBit := func(a swarm.Address, bit int) swarm.Address {
		b := a.Clone().Bytes()
		b[0] ^= 0x80 >> bit
		return swarm.NewAddress(b)
	}
	forwarder := flipBit(chunk.Address(), radius-1)
	origin := flipBit(chunk.Address(), 0)

	psStorer, storerStore := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, storerSigner, radius, 0, 0, mock.WithClosestPeerErr(topology.ErrWantSelf))

	forwarderRecorder := streamtest.New(streamtest.WithProtocols(psStorer.Protocol()), streamtest.WithBaseAddr(forwarder))
	psForwarder, forwardStore := createPushSyncNodeWithRadius(t, forwarder, defaultPrices, forwarderRecorder, nil, newSigner(), radius, 0, 0,
		mock.WithClosestPeerFunc(func(_ swarm.Address, wantSelf bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error) {
			if swarm.ContainsAddress(skipPeers, storer) {
				return swarm.ZeroAddress, topology.ErrWantSelf
			}
			return closest(storer, wantSelf, filter, skipPeers...)
		}),
	)
	psForwarder.SetWidenOnWantSelf(widen)

	originRecorder := streamtest.New(streamtest.WithProtocols(psForwarder.Protocol()), streamtest.WithBaseAddr(origin))
	psOrigin, _ := createPushSyncNodeWithRadius(t, origin, defaultPrices, originRecorder, nil, newSigner(), radius, 0, 0, mock.WithPeers(forwarder))

	return widenSetup{
		chunk:        chunk,
		storer:       storer,
		origin:       psOrigin,
		storerStore:  storerStore,
		forwardStore: forwardStore,
	}
}

func (s widenSetup) push(t *testing.T) error {
	t.Helper()
	_, err := s.origin.PushChunkToClosest(context.Background(), s.chunk)
	return err
}

func (s widenSetup) storedAt(t *testing.T) (storer, forwarder bool) {
	t.Helper()
	return s.storerStore.hasChunk(t, s.chunk.Address()), s.forwardStore.hasChunk(t, s.chunk.Address())
}

// TestWidenOnWantSelfUnhealthyCloserPeer: a forwarder whose only closer
// peer is unhealthy stores the chunk itself with the setting off and
// forwards it to that peer with the setting on, as Bee v2.8.4 does (#979).
func TestWidenOnWantSelfUnhealthyCloserPeer(t *testing.T) {
	t.Parallel()

	unhealthy := func(storer swarm.Address, _ bool, filter topology.Select, _ ...swarm.Address) (swarm.Address, error) {
		if filter.Healthy {
			return swarm.ZeroAddress, topology.ErrWantSelf
		}
		return storer, nil
	}

	t.Run("setting off stores locally", func(t *testing.T) {
		t.Parallel()

		s := newWidenSetup(t, false, unhealthy)
		// The forwarder's own receipt may be shallow for the origin; only
		// where the chunk landed matters here.
		if err := s.push(t); err != nil && !errors.Is(err, pushsync.ErrShallowReceipt) {
			t.Fatal(err)
		}
		storer, forwarder := s.storedAt(t)
		if !forwarder || storer {
			t.Fatalf("stored at storer %t, at forwarder %t; want only at the forwarder", storer, forwarder)
		}
	})

	t.Run("setting on forwards to the closer peer", func(t *testing.T) {
		t.Parallel()

		s := newWidenSetup(t, true, unhealthy)
		if err := s.push(t); err != nil {
			t.Fatal(err)
		}
		storer, forwarder := s.storedAt(t)
		if !storer || forwarder {
			t.Fatalf("stored at storer %t, at forwarder %t; want only at the storer", storer, forwarder)
		}
	})
}

// TestWidenOnWantSelfUnreachableCloserPeer: a closer peer that is only
// found without any filter is used as the last resort, after the healthy
// and the reachable searches, in Bee v2.8.4's order (#979).
func TestWidenOnWantSelfUnreachableCloserPeer(t *testing.T) {
	t.Parallel()

	var log filterLog
	s := newWidenSetup(t, true, func(storer swarm.Address, _ bool, filter topology.Select, _ ...swarm.Address) (swarm.Address, error) {
		log.add(filter)
		if filter.Reachable || filter.Healthy {
			return swarm.ZeroAddress, topology.ErrWantSelf
		}
		return storer, nil
	})
	if err := s.push(t); err != nil {
		t.Fatal(err)
	}
	storer, forwarder := s.storedAt(t)
	if !storer || forwarder {
		t.Fatalf("stored at storer %t, at forwarder %t; want only at the storer", storer, forwarder)
	}

	want := []topology.Select{{Reachable: true, Healthy: true}, {Reachable: true}, {}}
	got := log.get()
	if len(got) < len(want) {
		t.Fatalf("got filters %+v, want them to start with %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got filters %+v, want them to start with %+v", got, want)
		}
	}
}

// TestWidenOnWantSelfNoCloserPeer: with no peer closer than the forwarder,
// the forwarder stores the chunk itself with either setting (#979).
func TestWidenOnWantSelfNoCloserPeer(t *testing.T) {
	t.Parallel()

	for _, widen := range []bool{false, true} {
		t.Run(map[bool]string{false: "setting off", true: "setting on"}[widen], func(t *testing.T) {
			t.Parallel()

			s := newWidenSetup(t, widen, func(swarm.Address, bool, topology.Select, ...swarm.Address) (swarm.Address, error) {
				return swarm.ZeroAddress, topology.ErrWantSelf
			})
			if err := s.push(t); err != nil && !errors.Is(err, pushsync.ErrShallowReceipt) {
				t.Fatal(err)
			}
			storer, forwarder := s.storedAt(t)
			if !forwarder || storer {
				t.Fatalf("stored at storer %t, at forwarder %t; want only at the forwarder", storer, forwarder)
			}
		})
	}
}

// TestWidenOnWantSelfOrigin: an origin never includes itself in the
// search, so the setting does not change which peer it pushes to or which
// filters it asks with (#979).
func TestWidenOnWantSelfOrigin(t *testing.T) {
	t.Parallel()

	for _, widen := range []bool{false, true} {
		t.Run(map[bool]string{false: "setting off", true: "setting on"}[widen], func(t *testing.T) {
			t.Parallel()

			key, err := crypto.GenerateSecp256k1Key()
			if err != nil {
				t.Fatal(err)
			}
			signer := crypto.NewDefaultSigner(key)
			pubKey, err := signer.PublicKey()
			if err != nil {
				t.Fatal(err)
			}
			storer, err := crypto.NewOverlayAddress(*pubKey, 1, blockHash.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			chunk := testingc.GenerateValidRandomChunkAt(t, storer, 3)

			psStorer, storerStore := createPushSyncNodeWithRadius(t, storer, defaultPrices, nil, nil, signer, 3, 0, 0, mock.WithClosestPeerErr(topology.ErrWantSelf))

			var (
				log      filterLog
				mu       sync.Mutex
				selfSeen bool
			)
			originRecorder := streamtest.New(streamtest.WithProtocols(psStorer.Protocol()))
			psOrigin, originStore := createPushSyncNodeWithRadius(t, swarm.RandAddress(t), defaultPrices, originRecorder, nil, nil, 0, 0, 0,
				mock.WithClosestPeerFunc(func(_ swarm.Address, wantSelf bool, filter topology.Select, skipPeers ...swarm.Address) (swarm.Address, error) {
					log.add(filter)
					mu.Lock()
					selfSeen = selfSeen || wantSelf
					mu.Unlock()
					if swarm.ContainsAddress(skipPeers, storer) {
						return swarm.ZeroAddress, topology.ErrNotFound
					}
					if filter.Healthy {
						return swarm.ZeroAddress, topology.ErrNotFound
					}
					return storer, nil
				}),
			)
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
			if got := log.get(); len(got) < len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("got filters %+v, want them to start with %+v", got, want)
			}
		})
	}
}
