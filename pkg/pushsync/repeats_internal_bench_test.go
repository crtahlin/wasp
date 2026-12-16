// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"bytes"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// BenchmarkTrackerUpdate times exactly the work the repeat tracker adds to
// a delivery (spec #967, Design, part 5): the stamp hash, the identity
// address (hashed for a single-owner chunk), the tracker update, and on the
// store path the second lock for the "already in the reserve" count. The
// handler benchmark cannot resolve a difference this small, so the 2
// microsecond gate is read from this one.
func BenchmarkTrackerUpdate(b *testing.B) {
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		b.Fatal(err)
	}
	wrapped, err := cac.New(bytes.Repeat([]byte{1}, swarm.ChunkSize))
	if err != nil {
		b.Fatal(err)
	}
	socCh, err := soc.New(bytes.Repeat([]byte{2}, swarm.HashSize), wrapped).Sign(crypto.NewDefaultSigner(key))
	if err != nil {
		b.Fatal(err)
	}
	sch, err := soc.FromChunkValidate(socCh)
	if err != nil {
		b.Fatal(err)
	}
	stamp := postagetesting.MustNewStamp()
	peer := swarm.RandAddress(b)

	for _, tc := range []struct {
		name string
		addr swarm.Address
		sch  *soc.SOC
	}{{"cac", wrapped.Address(), nil}, {"soc", socCh.Address(), sch}} {
		newPS := func() *PushSync {
			ps := &PushSync{metrics: newMetrics()}
			now := time.Unix(1_000_000, 0)
			ps.repeats = newRepeatTracker(ps.metrics, func() time.Time { return now })
			return ps
		}
		b.Run(tc.name, func(b *testing.B) {
			ps := newPS()
			b.ReportAllocs()
			for b.Loop() {
				h, err := stamp.Hash()
				if err != nil {
					b.Fatal(err)
				}
				ps.trackRepeat(peer, tc.addr, tc.sch, h)
				ps.repeats.AddExtra(peer)
			}
		})
		b.Run(tc.name+"_parallel", func(b *testing.B) {
			ps := newPS()
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					h, err := stamp.Hash()
					if err != nil {
						b.Error(err)
						return
					}
					ps.trackRepeat(peer, tc.addr, tc.sch, h)
					ps.repeats.AddExtra(peer)
				}
			})
		})
	}
}

// BenchmarkTrackerUpdateFullMap times the same work on a tracker that holds
// its bound of 65,536 entries from 256 peers, each operation touching a
// different entry, so that map lookups miss the CPU cache as on a busy
// node. The parallel arm adds contention for the tracker mutex. Every
// operation is a repeat of an existing entry: no entry is added or swept.
func BenchmarkTrackerUpdateFullMap(b *testing.B) {
	const peers = 256
	now := time.Unix(1_000_000, 0)
	stamp := postagetesting.MustNewStamp()
	stampHash, err := stamp.Hash()
	if err != nil {
		b.Fatal(err)
	}
	peerAddrs := make([]swarm.Address, peers)
	for i := range peerAddrs {
		peerAddrs[i] = swarm.RandAddress(b)
	}
	addrs := make([]swarm.Address, 65536/peers)
	for i := range addrs {
		addrs[i] = swarm.RandAddress(b)
	}
	newFull := func() *PushSync {
		ps := &PushSync{metrics: newMetrics()}
		ps.repeats = newRepeatTracker(ps.metrics, func() time.Time { return now })
		for _, p := range peerAddrs {
			for _, a := range addrs {
				ps.trackRepeat(p, a, nil, stampHash)
			}
		}
		if n := ps.repeats.Len(); n != 65536 {
			b.Fatalf("tracker holds %d entries, want 65536", n)
		}
		return ps
	}
	op := func(ps *PushSync, i int) {
		p := peerAddrs[i%peers]
		a := addrs[(i/peers)%len(addrs)]
		h, err := stamp.Hash() // the handler hashes every delivery's stamp
		if err != nil {
			b.Error(err)
			return
		}
		ps.trackRepeat(p, a, nil, h)
		ps.repeats.AddExtra(p)
	}
	b.Run("sequential", func(b *testing.B) {
		ps := newFull()
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			op(ps, i)
			i += 7919
		}
	})
	b.Run("parallel", func(b *testing.B) {
		ps := newFull()
		b.ReportAllocs()
		var seed atomic.Int64
		b.RunParallel(func(pb *testing.PB) {
			i := int(seed.Add(1)) * 104729
			for pb.Next() {
				op(ps, i)
				i += 7919
			}
		})
	})
}
