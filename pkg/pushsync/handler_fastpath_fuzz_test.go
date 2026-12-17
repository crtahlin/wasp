// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// anyBatch answers every batch lookup with a batch whose bucket depth 0 and
// depth 31 accept a stamp in bucket 0 with an index below 2^31.
type anyBatch struct{}

func (anyBatch) Get(id []byte) (*postage.Batch, error) {
	return &postage.Batch{ID: id, Depth: 31, BucketDepth: 0}, nil
}

// FuzzHandlerDeliveryFastPath is FuzzHandlerDelivery with the repeat fast
// path on (#969). Each input is delivered twice, so the second delivery of
// an accepted chunk can take the fast path. Beyond the properties of
// FuzzHandlerDelivery, two success receipts for the same input must be
// byte-identical.
func FuzzHandlerDeliveryFastPath(f *testing.F) {
	cacChunk, err := cac.New([]byte("fuzz push payload"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(cacChunk.Address().Bytes(), cacChunk.Data(), make([]byte, postage.StampSize))
	socChunk, err := soc.New(make([]byte, swarm.HashSize), cacChunk).Sign(fuzzSigner)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(socChunk.Address().Bytes(), socChunk.Data(), make([]byte, postage.StampSize))
	f.Add(make([]byte, swarm.HashSize), []byte("not a real chunk"), []byte{})
	f.Add([]byte{}, []byte{}, []byte{})

	f.Fuzz(func(t *testing.T, addr, data, stamp []byte) {
		ps, _ := createPushSyncNodeWithRadius(
			t, fuzzHandlerSelf, defaultPrices, nil, nil, fuzzSigner, 0, 0, 0,
			mock.WithClosestPeerErr(topology.ErrWantSelf),
		)
		ps.SetRepeatFastPath(anyBatch{})

		recorder := streamtest.New(
			streamtest.WithProtocols(ps.Protocol()),
			streamtest.WithBaseAddr(fuzzHandlerPeer),
		)

		var receipts []*pb.Receipt
		for range 2 {
			rec, ok := fuzzDeliver(t, recorder, addr, data, stamp)
			if !ok {
				return
			}
			if rec.Err == "" && len(rec.Address) > 0 {
				if !bytes.Equal(rec.Address, swarm.NewAddress(addr).Bytes()) {
					t.Fatalf("success receipt address %x does not match delivered address %x", rec.Address, addr)
				}
				receipts = append(receipts, rec)
			}
		}
		if len(receipts) == 2 {
			a, err := receipts[0].Marshal()
			if err != nil {
				t.Fatal(err)
			}
			b, err := receipts[1].Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a, b) {
				t.Fatalf("receipts for the same delivery differ:\n%x\n%x", a, b)
			}
			// A stamp that fits anyBatch makes the second delivery a
			// fast-path answer.
			st := new(postage.Stamp)
			if st.UnmarshalBinary(stamp) == nil && postage.CheckBucketIndex(st, swarm.NewAddress(addr), 31, 0) == nil {
				if got := ps.RepeatMetrics().FastPath; got != 1 {
					t.Fatalf("fast-path answers: got %v, want 1", got)
				}
			}
		}
	})
}

// fuzzDeliver sends one delivery and reads the answer. It reports false
// when the handler closed the stream before an answer could be read, which
// is a valid outcome for hostile input.
func fuzzDeliver(t *testing.T, recorder *streamtest.Recorder, addr, data, stamp []byte) (*pb.Receipt, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	stream, err := recorder.NewStream(ctx, fuzzHandlerSelf, nil, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
	if err != nil {
		t.Fatalf("new stream: %v", err)
	}
	defer stream.Close()

	w, r := protobuf.NewWriterAndReader(stream)
	if err := w.WriteMsgWithContext(ctx, &pb.Delivery{Address: addr, Data: data, Stamp: stamp}); err != nil {
		return nil, false
	}
	var rec pb.Receipt
	if err := r.ReadMsgWithContext(ctx, &rec); err != nil {
		return nil, false
	}
	return &rec, true
}
