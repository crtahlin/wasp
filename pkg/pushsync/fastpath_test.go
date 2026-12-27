// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/postage"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// Tests of the repeat fast path of #969 (docs/experiments/repeat-fast-path/spec.md).

// countingSigner counts receipt signatures.
type countingSigner struct {
	crypto.Signer
	n atomic.Int32
}

func (s *countingSigner) Sign(data []byte) ([]byte, error) {
	s.n.Add(1)
	return s.Signer.Sign(data)
}

// fakeBatches is a batch store the test changes between deliveries.
type fakeBatches struct {
	mu      sync.Mutex
	batches map[string]*postage.Batch
	err     error
	calls   int
}

func (f *fakeBatches) Get(id []byte) (*postage.Batch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	b, ok := f.batches[string(id)]
	if !ok {
		return nil, storage.ErrNotFound
	}
	c := *b
	return &c, nil
}

func (f *fakeBatches) set(b *postage.Batch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batches[string(b.ID)] = b
}

func (f *fakeBatches) remove(id []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.batches, string(id))
}

func (f *fakeBatches) getCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// reserveErrStorer answers every reserve lookup with an error.
type reserveErrStorer struct{ *testStorer }

func (reserveErrStorer) ReserveContains(swarm.Address, []byte, []byte) (bool, error) {
	return false, errors.New("lookup failed")
}

type fpNode struct {
	ps         *pushsync.PushSync
	storer     *testStorer
	acct       *accountingmock.Service
	signer     *countingSigner
	batches    *fakeBatches
	validCalls atomic.Int32
	gsocCalls  atomic.Int32
	radius     atomic.Uint32
}

type fpOptions struct {
	on        bool
	reserveFn func(*testStorer) pushsync.Storer
	// driver and recorder default to a node that stores every delivery as
	// want self and has no peers to push to.
	driver   topology.Driver
	recorder *streamtest.Recorder
	radius   uint32
}

// newFPNode returns a node that stores every delivery as want self, with a
// stamp check that accepts any stamp and counts its calls.
func newFPNode(t *testing.T, o fpOptions) *fpNode {
	t.Helper()
	n := &fpNode{
		storer:  &testStorer{chunksPut: make(map[string]swarm.Chunk), chunksReported: make(map[string]int)},
		acct:    accountingmock.NewAccounting(),
		signer:  &countingSigner{Signer: fixedSigner(t)},
		batches: &fakeBatches{batches: make(map[string]*postage.Batch)},
	}
	var st pushsync.Storer = n.storer
	if o.reserveFn != nil {
		st = o.reserveFn(n.storer)
	}
	validStamp := func(ch swarm.Chunk) (swarm.Chunk, error) {
		n.validCalls.Add(1)
		return ch, nil
	}
	if o.driver == nil {
		o.driver = mock.NewTopologyDriver(mock.WithClosestPeerErr(topology.ErrWantSelf))
	}
	if o.recorder == nil {
		o.recorder = streamtest.New()
	}
	n.radius.Store(o.radius)
	n.ps = pushsync.New(repeatSelf, 1, blockHash.Bytes(), streamtest.NewRecorderDisconnecter(o.recorder), st,
		func() (uint8, error) { return uint8(n.radius.Load()), nil },
		o.driver, true,
		func(swarm.Chunk) {}, func(*soc.SOC) { n.gsocCalls.Add(1) }, validStamp, log.Noop, n.acct,
		pricermock.NewMockService(defaultPrices.price, defaultPrices.peerPrice), n.signer, nil,
		stabilmock.NewSubscriber(true), 0)
	if o.on {
		n.ps.SetRepeatFastPath(n.batches)
	}
	t.Cleanup(func() { n.ps.Close() })
	return n
}

// fpBatch is a batch whose bucket depth 0 puts every chunk in bucket 0.
func fpBatch() *postage.Batch {
	return &postage.Batch{ID: postagetesting.MustNewID(), Depth: 16, BucketDepth: 0}
}

// fpStamp returns a stamp of batch id with bucket 0, the given index within
// the bucket and timestamp. The handler's stamp check in these tests
// accepts any signature.
func fpStamp(id []byte, index uint32, ts uint64) *postage.Stamp {
	idx := make([]byte, 8)
	binary.BigEndian.PutUint64(idx, uint64(index))
	tsb := make([]byte, 8)
	binary.BigEndian.PutUint64(tsb, ts)
	return postage.NewStamp(id, idx, tsb, postagetesting.MustNewSignature())
}

func fpChunk(t *testing.T) swarm.Chunk {
	t.Helper()
	data := make([]byte, swarm.ChunkSize)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	ch, err := cac.New(data)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func receiptBytes(t *testing.T, r *pb.Receipt) []byte {
	t.Helper()
	if r.Err != "" {
		t.Fatalf("receipt error: %s", r.Err)
	}
	b, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (n *fpNode) balance(t *testing.T, peer swarm.Address) int64 {
	t.Helper()
	b, err := n.acct.Balance(peer)
	if err != nil {
		t.Fatal(err)
	}
	return b.Int64()
}

// waitBalance waits until the peer's balance is want. The handler applies
// the debit after it writes the receipt, so the test can read the receipt
// before the debit lands.
func (n *fpNode) waitBalance(t *testing.T, peer swarm.Address, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := n.balance(t, peer)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("balance: got %d, want %d", got, want)
		}
		time.Sleep(time.Millisecond)
	}
}

type fpCounts struct {
	valid, signs, puts int
	fastPath           float64
}

func (n *fpNode) counts() fpCounts {
	return fpCounts{
		valid:    int(n.validCalls.Load()),
		signs:    int(n.signer.n.Load()),
		puts:     n.storer.putVerifiedCalls(),
		fastPath: n.ps.RepeatMetrics().FastPath,
	}
}

// TestRepeatFastPathRepeatIsCheap: the same chunk pushed twice with the
// setting on gives identical receipts, one stamp check, one put and one
// signature, and the same accounting as the full path.
func TestRepeatFastPathRepeatIsCheap(t *testing.T) {
	t.Parallel()

	n := newFPNode(t, fpOptions{on: true})
	b := fpBatch()
	n.batches.set(b)
	ch := withStamp(fpChunk(t), fpStamp(b.ID, 0, 1))
	from := repeatPeer(0)

	first := receiptBytes(t, deliver(t, n.ps, from, ch))
	second := receiptBytes(t, deliver(t, n.ps, from, ch))
	if !bytes.Equal(first, second) {
		t.Fatalf("receipts differ:\n%x\n%x", first, second)
	}
	want := fpCounts{valid: 1, signs: 1, puts: 1, fastPath: 1}
	if got := n.counts(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := n.ps.RepeatMetrics().ReceiptsSigned; got != 1 {
		t.Fatalf("receipts signed: got %v, want 1", got)
	}
	n.waitBalance(t, from, int64(2*defaultPrices.price))

	// A third delivery is a cache hit too.
	third := receiptBytes(t, deliver(t, n.ps, from, ch))
	if !bytes.Equal(first, third) {
		t.Fatal("third receipt differs")
	}
	want = fpCounts{valid: 1, signs: 1, puts: 1, fastPath: 2}
	if got := n.counts(); got != want {
		t.Fatalf("after the third delivery: got %+v, want %+v", got, want)
	}
}

// TestRepeatFastPathOff: with the setting off every delivery takes the full
// path, as before #969, and the batch store is never asked.
func TestRepeatFastPathOff(t *testing.T) {
	t.Parallel()

	n := newFPNode(t, fpOptions{})
	b := fpBatch()
	n.batches.set(b)
	ch := withStamp(fpChunk(t), fpStamp(b.ID, 0, 1))
	from := repeatPeer(0)

	first := receiptBytes(t, deliver(t, n.ps, from, ch))
	second := receiptBytes(t, deliver(t, n.ps, from, ch))
	if !bytes.Equal(first, second) {
		t.Fatal("receipts differ")
	}
	want := fpCounts{valid: 2, signs: 2, puts: 2, fastPath: 0}
	if got := n.counts(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := n.batches.getCalls(); got != 0 {
		t.Fatalf("batch lookups: got %d, want 0", got)
	}
	m := n.ps.RepeatMetrics()
	if m.Held != 1 || m.ReceiptsSigned != 2 {
		t.Fatalf("counters: %+v, want held 1 and 2 receipts signed", m)
	}
	n.waitBalance(t, from, int64(2*defaultPrices.price))

	// Turning it on and off again leaves it off.
	n.ps.SetRepeatFastPath(n.batches)
	n.ps.SetRepeatFastPath(nil)
	_ = deliver(t, n.ps, from, ch)
	if got := n.counts(); got.fastPath != 0 || got.valid != 3 {
		t.Fatalf("after turning it off again: %+v", got)
	}
}

// TestRepeatFastPathSameBytesAsFullPath is the protocol-impact test: two
// nodes with the same key, the setting off and on, send byte-identical
// receipts for the first delivery and the repeat, also after the storage
// radius changes, and charge the same.
func TestRepeatFastPathSameBytesAsFullPath(t *testing.T) {
	t.Parallel()

	off := newFPNode(t, fpOptions{})
	on := newFPNode(t, fpOptions{on: true})
	b := fpBatch()
	off.batches.set(b)
	on.batches.set(b)
	// within both radii, so every delivery takes the direct-store path:
	// Bee v2.8.5 refuses a want-self store below the radius
	ch := withStamp(testingc.GenerateValidRandomChunkAt(t, repeatSelf, 5), fpStamp(b.ID, 0, 1))
	from := repeatPeer(0)

	all := make([][]byte, 0, 4)
	for _, radius := range []uint32{3, 3, 5, 5} {
		off.radius.Store(radius)
		on.radius.Store(radius)
		a := deliver(t, off.ps, from, ch)
		c := deliver(t, on.ps, from, ch)
		if a.StorageRadius != radius || c.StorageRadius != radius {
			t.Fatalf("radius %d: receipts carry %d and %d", radius, a.StorageRadius, c.StorageRadius)
		}
		ab, cb := receiptBytes(t, a), receiptBytes(t, c)
		if !bytes.Equal(ab, cb) {
			t.Fatalf("radius %d: off and on receipts differ:\n%x\n%x", radius, ab, cb)
		}
		all = append(all, cb)
	}
	if bytes.Equal(all[0], all[2]) {
		t.Fatal("receipts at radius 3 and 5 are equal; the radius is not in the bytes")
	}
	if got := on.counts().fastPath; got != 3 {
		t.Fatalf("fast-path answers: got %v, want 3", got)
	}
	off.waitBalance(t, from, int64(4*defaultPrices.price))
	on.waitBalance(t, from, int64(4*defaultPrices.price))
}

// TestRepeatFastPathRadiusChange: a cached signature is never served with an
// old storage radius.
func TestRepeatFastPathRadiusChange(t *testing.T) {
	t.Parallel()

	n := newFPNode(t, fpOptions{on: true})
	b := fpBatch()
	n.batches.set(b)
	// within both radii, so both deliveries take the direct-store path:
	// Bee v2.8.5 refuses a want-self store below the radius
	ch := withStamp(testingc.GenerateValidRandomChunkAt(t, repeatSelf, 7), fpStamp(b.ID, 0, 1))
	from := repeatPeer(0)

	n.radius.Store(3)
	first := deliver(t, n.ps, from, ch)
	n.radius.Store(7)
	second := deliver(t, n.ps, from, ch)
	if second.Err != "" || first.Err != "" {
		t.Fatalf("errors: %q %q", first.Err, second.Err)
	}
	if second.StorageRadius != 7 {
		t.Fatalf("radius: got %d, want 7", second.StorageRadius)
	}
	if !bytes.Equal(first.Signature, second.Signature) || !bytes.Equal(first.Nonce, second.Nonce) || !bytes.Equal(first.Address, second.Address) {
		t.Fatal("signature, nonce or address changed with the radius")
	}
	if got := n.counts(); got.fastPath != 1 || got.signs != 1 {
		t.Fatalf("got %+v, want one fast-path answer and one signature", got)
	}
}

// TestRepeatFastPathFallsBack: a repeat whose batch is gone or can not be
// read, whose stamp is another one, whose stamp no longer fits the batch, or
// whose reserve lookup fails takes the full path.
func TestRepeatFastPathFallsBack(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		opts fpOptions
		// index is the stamp index of the delivered chunk.
		index uint32
		// between changes the node after the first delivery and returns
		// the chunk to deliver second.
		between func(t *testing.T, n *fpNode, b *postage.Batch, ch swarm.Chunk) swarm.Chunk
	}{
		{
			name: "batch gone",
			between: func(_ *testing.T, n *fpNode, b *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				n.batches.remove(b.ID)
				return ch
			},
		},
		{
			name: "batch lookup error",
			between: func(_ *testing.T, n *fpNode, _ *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				n.batches.mu.Lock()
				n.batches.err = errors.New("read failed")
				n.batches.mu.Unlock()
				return ch
			},
		},
		{
			name: "same address, another stamp",
			between: func(_ *testing.T, _ *fpNode, b *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				return withStamp(ch, fpStamp(b.ID, 0, 2))
			},
		},
		{
			name: "same address and batch, same index and timestamp, another signature",
			between: func(_ *testing.T, _ *fpNode, b *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				return withStamp(ch, fpStamp(b.ID, 0, 1))
			},
		},
		{
			name:  "index no longer fits the batch",
			index: 5,
			between: func(_ *testing.T, n *fpNode, b *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				c := *b
				c.Depth = 2 // 4 places per bucket, index 5 is out
				n.batches.set(&c)
				return ch
			},
		},
		{
			name: "bucket no longer fits the batch",
			between: func(t *testing.T, n *fpNode, b *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				t.Helper()
				if ch.Address().Bytes()[0] == 0 {
					t.Skip("chunk address in bucket 0 at bucket depth 8")
				}
				c := *b
				c.BucketDepth = 8
				n.batches.set(&c)
				return ch
			},
		},
		{
			name: "reserve lookup error",
			opts: fpOptions{reserveFn: func(s *testStorer) pushsync.Storer { return reserveErrStorer{s} }},
			between: func(_ *testing.T, _ *fpNode, _ *postage.Batch, ch swarm.Chunk) swarm.Chunk {
				return ch
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := tc.opts
			o.on = true
			n := newFPNode(t, o)
			b := fpBatch()
			n.batches.set(b)
			ch := withStamp(fpChunk(t), fpStamp(b.ID, tc.index, 1))
			from := repeatPeer(0)

			if r := deliver(t, n.ps, from, ch); r.Err != "" {
				t.Fatalf("first delivery: %s", r.Err)
			}
			second := tc.between(t, n, b, ch)
			if r := deliver(t, n.ps, from, second); r.Err != "" {
				t.Fatalf("second delivery: %s", r.Err)
			}
			got := n.counts()
			if got.fastPath != 0 || got.valid != 2 || got.puts != 2 {
				t.Fatalf("got %+v, want the full path twice", got)
			}
		})
	}
}

// TestRepeatFastPathSOC: a single-owner chunk repeated takes the fast path,
// and the GSOC handler still runs for every delivery.
func TestRepeatFastPathSOC(t *testing.T) {
	t.Parallel()

	n := newFPNode(t, fpOptions{on: true})
	b := fpBatch()
	n.batches.set(b)
	sch, err := soc.New(bytes.Repeat([]byte{3}, swarm.HashSize), fpChunk(t)).Sign(fixedSigner(t))
	if err != nil {
		t.Fatal(err)
	}
	ch := withStamp(sch, fpStamp(b.ID, 0, 1))
	from := repeatPeer(0)

	first := receiptBytes(t, deliver(t, n.ps, from, ch))
	second := receiptBytes(t, deliver(t, n.ps, from, ch))
	if !bytes.Equal(first, second) {
		t.Fatal("receipts differ")
	}
	want := fpCounts{valid: 1, signs: 1, puts: 1, fastPath: 1}
	if got := n.counts(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := n.gsocCalls.Load(); got != 2 {
		t.Fatalf("gsoc handler calls: got %d, want 2", got)
	}
}

// TestRepeatFastPathForwardedRepeat: a delivery of a chunk that this node
// has in its reserve, but would forward, is still forwarded; the fast path
// only replaces work on the store path.
func TestRepeatFastPathForwardedRepeat(t *testing.T) {
	t.Parallel()

	b := fpBatch()
	storerAddr := swarm.MustParseHexAddress("7000000000000000000000000000000000000000000000000000000000000000")
	next := newFPNode(t, fpOptions{on: true})
	next.batches.set(b)

	// The forwarder's radius puts every chunk outside its committed depth,
	// so it asks for the closest peer and gets the storer.
	fwd := newFPNode(t, fpOptions{
		on:       true,
		radius:   uint32(swarm.MaxPO),
		driver:   mock.NewTopologyDriver(mock.WithClosestPeer(storerAddr)),
		recorder: streamtest.New(streamtest.WithProtocols(next.ps.Protocol()), streamtest.WithBaseAddr(repeatSelf)),
	})
	fwd.batches.set(b)
	// The sender must not be closer to the chunk than the forwarder: Bee
	// v2.8.5 refuses a forwarded chunk from a closer full peer (ErrFwdOut).
	raw := fpChunk(t)
	for closer, _ := repeatPeer(0).Closer(raw.Address(), repeatSelf); closer; closer, _ = repeatPeer(0).Closer(raw.Address(), repeatSelf) {
		raw = fpChunk(t)
	}
	ch := withStamp(raw, fpStamp(b.ID, 0, 1))
	if swarm.Proximity(repeatSelf.Bytes(), ch.Address().Bytes()) >= swarm.MaxPO {
		t.Skip("chunk address too close to the forwarder")
	}
	if err := fwd.storer.ReservePutter().Put(t.Context(), ch); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if r := deliver(t, fwd.ps, repeatPeer(0), ch); r.Err != "" {
			t.Fatalf("delivery: %s", r.Err)
		}
	}
	if got := fwd.counts(); got != (fpCounts{}) {
		t.Fatalf("forwarder: got %+v, want no store-path work", got)
	}
	if got := next.counts(); got.valid != 1 || got.fastPath != 1 {
		t.Fatalf("storer: got %+v, want one full path and one fast-path answer", got)
	}
}

// TestRepeatFastPathRealReserve runs the fast path against a real in-memory
// storer.DB with real stamp validation, as the benchmark does. A repeat with
// the stored stamp takes the fast path; a stamp that differs from the stored
// one only in its signature does not match the reserve's stamp hash, takes
// the full path and is refused there for its signature. This is what keeps
// the fast path from receipting a stamp whose signature nobody checked
// (#969 review).
func TestRepeatFastPathRealReserve(t *testing.T) {
	t.Parallel()

	for _, kind := range []struct {
		name   string
		single bool
	}{{"cac", false}, {"soc", true}} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()

			hb := newHandlerBench(t, kind.single)
			defer hb.finish()
			hb.ps.SetRepeatFastPath(hb.batches)
			recorder := streamtest.New(streamtest.WithProtocols(hb.ps.Protocol()), streamtest.WithBaseAddr(hb.peer))

			if r := hb.deliver(t, recorder); r.Err != "" {
				t.Fatalf("repeat with the stored stamp: %s", r.Err)
			}
			if got := hb.ps.RepeatMetrics(); got.FastPath != 1 || got.Held != 1 {
				t.Fatalf("after the repeat: %+v, want one fast-path answer", got)
			}

			stored := hb.chunk.Stamp()
			resigned := postage.NewStamp(stored.BatchID(), stored.Index(), stored.Timestamp(), postagetesting.MustNewSignature())
			b, err := resigned.MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}
			other := *hb
			other.stamp = b
			r := other.deliver(t, recorder)
			if r.Err == "" {
				t.Fatal("stamp with another signature got a receipt")
			}
			if !strings.Contains(r.Err, "invalid stamp") {
				t.Fatalf("error %q, want the full path's stamp refusal", r.Err)
			}
			if got := hb.ps.RepeatMetrics(); got.FastPath != 1 || got.Held != 1 {
				t.Fatalf("after the resigned stamp: %+v, want no new fast-path answer and no reserve match", got)
			}
		})
	}
}
