// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/postage"
	batchstore "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// Benchmarks of the repeat path of the pushsync handler (spec #967, Design,
// part 5). Each drives the real handler through streamtest with a repeat of
// a chunk already in a real in-memory storer.DB, with real stamp validation
// (a mock batch store holding the batch) and a real signer.
//
// Run each arm in its own process, as the test-bench playbook asks:
//
//	go test -run '^$' -bench 'BenchmarkHandlerRepeat/cac/tracker_on$' ./pkg/pushsync/
//
// The gates compare these with BenchmarkReserveContains in pkg/storer.

const benchBatchDepth, benchBucketDepth = 17, 16

// validBenchStamp returns a stamp for addr in batch id that passes
// postage.ValidStamp for a batch owned by owner.
func validBenchStamp(tb testing.TB, owner crypto.Signer, id []byte, addr swarm.Address) *postage.Stamp {
	tb.Helper()
	bucket := binary.BigEndian.Uint32(addr.Bytes()[:4]) >> (32 - benchBucketDepth)
	index := make([]byte, 8)
	binary.BigEndian.PutUint64(index, uint64(bucket)<<32)
	ts := make([]byte, 8)
	binary.BigEndian.PutUint64(ts, 1)
	sig := postagetesting.MustNewValidSignature(owner, addr, id, index, ts)
	return postage.NewStamp(id, index, ts, sig)
}

type handlerBench struct {
	ps      *pushsync.PushSync
	batches *batchstore.BatchStore
	chunk   swarm.Chunk
	stamp   []byte
	self    swarm.Address
	peer    swarm.Address
	finish  func()
}

func newHandlerBench(tb testing.TB, single bool) *handlerBench {
	tb.Helper()

	ownerKey, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		tb.Fatal(err)
	}
	owner := crypto.NewDefaultSigner(ownerKey)
	ownerAddr, err := crypto.NewEthereumAddress(ownerKey.PublicKey)
	if err != nil {
		tb.Fatal(err)
	}
	batch := &postage.Batch{ID: postagetesting.MustNewID(), Owner: ownerAddr, Depth: benchBatchDepth, BucketDepth: benchBucketDepth}
	bs := batchstore.New(batchstore.WithBatch(batch))

	payload := bytes.Repeat([]byte{0x5a}, swarm.ChunkSize)
	ch, err := cac.New(payload)
	if err != nil {
		tb.Fatal(err)
	}
	if single {
		ch, err = soc.New(bytes.Repeat([]byte{3}, swarm.HashSize), ch).Sign(owner)
		if err != nil {
			tb.Fatal(err)
		}
	}
	st := validBenchStamp(tb, owner, batch.ID, ch.Address())
	ch = ch.WithStamp(st)
	stampBytes, err := st.MarshalBinary()
	if err != nil {
		tb.Fatal(err)
	}

	self := swarm.RandAddress(tb)
	opts := &storer.Options{
		Logger:                log.Noop,
		Address:               self,
		CacheCapacity:         1 << 10,
		ReserveCapacity:       1 << 16,
		Batchstore:            bs,
		RadiusSetter:          mock.NewTopologyDriver(),
		StartupStabilizer:     stabilmock.NewSubscriber(true),
		ReserveWakeUpDuration: time.Hour,
		ShutdownTimeout:       time.Minute,
	}
	db, err := storer.New(context.Background(), "", opts)
	if err != nil {
		tb.Fatal(err)
	}

	nodeKey, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		tb.Fatal(err)
	}
	ps := pushsync.New(self, 1, blockHash.Bytes(), streamtest.NewRecorderDisconnecter(streamtest.New()), db,
		func() (uint8, error) { return 0, nil }, mock.NewTopologyDriver(mock.WithClosestPeerErr(topology.ErrWantSelf)), true,
		func(swarm.Chunk) {}, func(*soc.SOC) {}, postage.ValidStamp(bs), log.Noop, accountingmock.NewAccounting(),
		pricermock.NewMockService(defaultPrices.price, defaultPrices.peerPrice), crypto.NewDefaultSigner(nodeKey), nil,
		stabilmock.NewSubscriber(true), 0, 0)

	hb := &handlerBench{ps: ps, batches: bs, chunk: ch, stamp: stampBytes, self: self, peer: swarm.RandAddress(tb)}
	hb.finish = func() {
		_ = ps.Close()
		_ = db.Close()
	}
	// The first delivery stores the chunk; every benchmarked one repeats it.
	if r := hb.deliver(tb, streamtest.New(streamtest.WithProtocols(ps.Protocol()), streamtest.WithBaseAddr(hb.peer))); r.Err != "" {
		tb.Fatalf("first delivery: %s", r.Err)
	}
	stampHash, err := st.Hash()
	if err != nil {
		tb.Fatal(err)
	}
	if has, err := db.ReserveContains(ch.Address(), batch.ID, stampHash); err != nil || !has {
		tb.Fatalf("chunk not in the reserve after the first delivery: %v %v", has, err)
	}
	return hb
}

func (hb *handlerBench) deliver(tb testing.TB, recorder *streamtest.Recorder) *pb.Receipt {
	tb.Helper()
	ctx := context.Background()
	stream, err := recorder.NewStream(ctx, hb.self, nil, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
	if err != nil {
		tb.Fatal(err)
	}
	defer stream.Close()
	w, r := protobuf.NewWriterAndReader(stream)
	if err := w.WriteMsgWithContext(ctx, &pb.Delivery{Address: hb.chunk.Address().Bytes(), Data: hb.chunk.Data(), Stamp: hb.stamp}); err != nil {
		tb.Fatal(err)
	}
	var receipt pb.Receipt
	if err := r.ReadMsgWithContext(ctx, &receipt); err != nil {
		tb.Fatal(err)
	}
	return &receipt
}

// BenchmarkHandlerRepeat times one repeat delivery through the handler.
//
//   - cac and soc: a content-addressed and a single-owner chunk; the
//     single-owner chunk is the worst case for the tracker update, which
//     hashes its identity address;
//   - tracker_on and tracker_off: with and without the repeat tracker, the
//     tracker gate (at most 1 % and 2 microseconds);
//   - _parallel: the same with b.RunParallel, so waiting for the tracker
//     mutex is included.
func BenchmarkHandlerRepeat(b *testing.B) {
	for _, kind := range []struct {
		name   string
		single bool
	}{{"cac", false}, {"soc", true}} {
		for _, tracker := range []string{"tracker_on", "tracker_off"} {
			b.Run(kind.name+"/"+tracker, func(b *testing.B) {
				hb := newHandlerBench(b, kind.single)
				defer hb.finish()
				if tracker == "tracker_off" {
					hb.ps.DisableRepeatTracker()
				}
				recorder := streamtest.New(streamtest.WithProtocols(hb.ps.Protocol()), streamtest.WithBaseAddr(hb.peer))
				b.ReportAllocs()
				for b.Loop() {
					if r := hb.deliver(b, recorder); r.Err != "" {
						b.Fatal(r.Err)
					}
				}
			})
			b.Run(kind.name+"/"+tracker+"_parallel", func(b *testing.B) {
				hb := newHandlerBench(b, kind.single)
				defer hb.finish()
				if tracker == "tracker_off" {
					hb.ps.DisableRepeatTracker()
				}
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					recorder := streamtest.New(streamtest.WithProtocols(hb.ps.Protocol()), streamtest.WithBaseAddr(hb.peer))
					for pb.Next() {
						if r := hb.deliver(b, recorder); r.Err != "" {
							b.Error(r.Err)
							return
						}
					}
				})
			})
		}
	}
}
