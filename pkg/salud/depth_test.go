// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package salud_test

import (
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/salud"
	"github.com/ethersphere/bee/v2/pkg/spinlock"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/status"
	"github.com/ethersphere/bee/v2/pkg/storer"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	topMock "github.com/ethersphere/bee/v2/pkg/topology/mock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func depthPeer(t *testing.T, mode string, depth uint32) peer {
	t.Helper()
	return peer{swarm.RandAddress(t), &status.Snapshot{ConnectedPeers: 100, StorageRadius: depth, BeeMode: mode, BatchCommitment: 50, ReserveSize: 100, CommittedDepth: depth}, 0, true}
}

func gauge(t *testing.T, cs []prometheus.Collector, name string) float64 {
	t.Helper()
	for _, c := range cs {
		g, ok := c.(prometheus.Gauge)
		if ok && strings.Contains(g.Desc().String(), `"bee_salud_`+name+`"`) {
			var m dto.Metric
			if err := g.Write(&m); err != nil {
				t.Fatal(err)
			}
			return m.GetGauge().GetValue()
		}
	}
	t.Fatalf("gauge %s not found", name)
	return 0
}

// TestCommittedDepths checks the reading the reserve worker takes its floor
// from (wasp #822): the most common depths, the peers behind them, and the
// time of the pass.
func TestCommittedDepths(t *testing.T) {
	t.Parallel()

	// The mock reserve counts every peer as a neighbour. The light node
	// does not answer in full mode and is not counted.
	peers := []peer{
		depthPeer(t, "full", 10), depthPeer(t, "full", 10), depthPeer(t, "full", 10), depthPeer(t, "full", 10),
		depthPeer(t, "full", 9),
		depthPeer(t, "light", 9),
	}
	statusM := &statusMock{make(map[string]peer)}
	addrs := make([]swarm.Address, 0, len(peers))
	for _, p := range peers {
		addrs = append(addrs, p.addr)
		statusM.peers[p.addr.ByteString()] = p
	}
	topM := topMock.NewTopologyDriver(topMock.WithPeers(addrs...))
	reserve := mockstorer.NewReserve(mockstorer.WithRadius(9), mockstorer.WithCapacityDoubling(1))

	before := time.Now()
	service := salud.New(statusM, topM, reserve, log.Noop, stabilmock.NewSubscriber(true), "full", 0.8, 0.8)
	testutil.CleanupCloser(t, service)

	var (
		r  storer.DepthReading
		ok bool
	)
	if err := spinlock.Wait(time.Minute, func() bool { r, ok = service.CommittedDepths(); return ok }); err != nil {
		t.Fatal("no reading after the first pass")
	}
	if r.Neighbourhood != 10 || r.Network != 10 {
		t.Fatalf("depths %d and %d, want 10 and 10", r.Neighbourhood, r.Network)
	}
	if r.Neighbours != 5 || r.NeighboursAgreeing != 4 || r.Peers != 5 || r.PeersAgreeing != 4 {
		t.Fatalf("counts %+v, want 5 neighbours with 4 agreeing, 5 peers with 4 agreeing", r)
	}
	if r.At.Before(before) || r.At.After(time.Now()) {
		t.Fatalf("reading time %v outside the pass", r.At)
	}
	if g := gauge(t, service.Metrics(), "neighborhood_depth_peers"); g != 5 {
		t.Fatalf("neighborhood_depth_peers %v, want 5", g)
	}
	if g := gauge(t, service.Metrics(), "neighborhood_depth_agreeing"); g != 4 {
		t.Fatalf("neighborhood_depth_agreeing %v, want 4", g)
	}
}

func TestCommittedDepthsBeforeFirstPass(t *testing.T) {
	t.Parallel()
	topM := topMock.NewTopologyDriver(topMock.WithPeers(swarm.RandAddress(t)))
	service := salud.New(&statusMock{make(map[string]peer)}, topM, mockstorer.NewReserve(), log.Noop, stabilmock.NewSubscriber(false), "full", 0.8, 0.8)
	testutil.CleanupCloser(t, service)
	if _, ok := service.CommittedDepths(); ok {
		t.Fatal("a reading before the first pass")
	}
}

// nearReserve is the mock reserve with only the listed peers within the
// storage radius, so neighbours and all peers differ.
type nearReserve struct {
	*mockstorer.ReserveStore
	near map[string]bool
}

func (r *nearReserve) IsWithinStorageRadius(addr swarm.Address) bool {
	return r.near[addr.ByteString()]
}

// TestCommittedDepthsNeighboursAndPeers checks that the neighbour counts
// come from the peers within the storage radius only, and the peer counts
// from all peers (wasp #822): four neighbours, three of them at 11, and
// four peers further away at 10, so the network agrees on 10 with five.
func TestCommittedDepthsNeighboursAndPeers(t *testing.T) {
	t.Parallel()

	neighbours := []peer{
		depthPeer(t, "full", 11), depthPeer(t, "full", 11), depthPeer(t, "full", 11),
		depthPeer(t, "full", 10),
	}
	others := []peer{
		depthPeer(t, "full", 10), depthPeer(t, "full", 10), depthPeer(t, "full", 10), depthPeer(t, "full", 10),
	}
	statusM := &statusMock{make(map[string]peer)}
	reserve := &nearReserve{
		ReserveStore: mockstorer.NewReserve(mockstorer.WithRadius(10), mockstorer.WithCapacityDoubling(1)),
		near:         make(map[string]bool),
	}
	addrs := make([]swarm.Address, 0, len(neighbours)+len(others))
	for _, p := range neighbours {
		reserve.near[p.addr.ByteString()] = true
	}
	for _, p := range append(neighbours, others...) {
		addrs = append(addrs, p.addr)
		statusM.peers[p.addr.ByteString()] = p
	}
	topM := topMock.NewTopologyDriver(topMock.WithPeers(addrs...))

	service := salud.New(statusM, topM, reserve, log.Noop, stabilmock.NewSubscriber(true), "full", 0.8, 0.8)
	testutil.CleanupCloser(t, service)

	var (
		r  storer.DepthReading
		ok bool
	)
	if err := spinlock.Wait(time.Minute, func() bool { r, ok = service.CommittedDepths(); return ok }); err != nil {
		t.Fatal("no reading after the first pass")
	}
	if r.Neighbourhood != 11 || r.Network != 10 {
		t.Fatalf("depths %d and %d, want neighbourhood 11 and network 10", r.Neighbourhood, r.Network)
	}
	if r.Neighbours != 4 || r.Peers != 8 {
		t.Fatalf("counts %+v: %d neighbours and %d peers, want 4 neighbours (within the radius) and 8 peers (all)", r, r.Neighbours, r.Peers)
	}
	if r.NeighboursAgreeing != 3 || r.PeersAgreeing != 5 {
		t.Fatalf("counts %+v: %d neighbours and %d peers agreeing, want 3 neighbours at 11 and 5 peers at 10", r, r.NeighboursAgreeing, r.PeersAgreeing)
	}
	if g := gauge(t, service.Metrics(), "neighborhood_depth_peers"); g != 4 {
		t.Fatalf("neighborhood_depth_peers %v, want 4", g)
	}
	if g := gauge(t, service.Metrics(), "neighborhood_depth_agreeing"); g != 3 {
		t.Fatalf("neighborhood_depth_agreeing %v, want 3", g)
	}
}

// TestCommittedDepthsOutOfRangeDepth checks that a peer whose committed
// depth is not a valid bin (at or above swarm.MaxBins) counts as a peer, and
// as a neighbour when it is one, but agrees with no depth (wasp #822).
func TestCommittedDepthsOutOfRangeDepth(t *testing.T) {
	t.Parallel()

	outOfRange := func() peer {
		p := depthPeer(t, "full", 10)
		p.status.CommittedDepth = uint32(swarm.MaxBins) + 8
		return p
	}
	neighbours := []peer{
		depthPeer(t, "full", 11), depthPeer(t, "full", 11), depthPeer(t, "full", 11),
		outOfRange(),
	}
	others := []peer{
		depthPeer(t, "full", 10), depthPeer(t, "full", 10), depthPeer(t, "full", 10), depthPeer(t, "full", 10),
		outOfRange(), outOfRange(),
	}
	statusM := &statusMock{make(map[string]peer)}
	reserve := &nearReserve{
		ReserveStore: mockstorer.NewReserve(mockstorer.WithRadius(10), mockstorer.WithCapacityDoubling(1)),
		near:         make(map[string]bool),
	}
	addrs := make([]swarm.Address, 0, len(neighbours)+len(others))
	for _, p := range neighbours {
		reserve.near[p.addr.ByteString()] = true
	}
	for _, p := range append(neighbours, others...) {
		addrs = append(addrs, p.addr)
		statusM.peers[p.addr.ByteString()] = p
	}
	topM := topMock.NewTopologyDriver(topMock.WithPeers(addrs...))

	service := salud.New(statusM, topM, reserve, log.Noop, stabilmock.NewSubscriber(true), "full", 0.8, 0.8)
	testutil.CleanupCloser(t, service)

	var (
		r  storer.DepthReading
		ok bool
	)
	if err := spinlock.Wait(time.Minute, func() bool { r, ok = service.CommittedDepths(); return ok }); err != nil {
		t.Fatal("no reading after the first pass")
	}
	if r.Neighbourhood != 11 || r.Network != 10 {
		t.Fatalf("depths %d and %d, want neighbourhood 11 and network 10", r.Neighbourhood, r.Network)
	}
	if r.Neighbours != 4 || r.Peers != 10 {
		t.Fatalf("counts %+v: %d neighbours and %d peers, want 4 and 10: peers with an out-of-range depth still answered", r, r.Neighbours, r.Peers)
	}
	if r.NeighboursAgreeing != 3 || r.PeersAgreeing != 4 {
		t.Fatalf("counts %+v: %d neighbours and %d peers agreeing, want 3 and 4", r, r.NeighboursAgreeing, r.PeersAgreeing)
	}
}
