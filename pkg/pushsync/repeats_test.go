// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	accountingmock "github.com/ethersphere/bee/v2/pkg/accounting/mock"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/postage"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	pricermock "github.com/ethersphere/bee/v2/pkg/pricer/mock"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/repeatwatch"
	"github.com/ethersphere/bee/v2/pkg/soc"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// Tests of the repeat counters of #967. They count only, so each test also
// checks that what the handler answers is unchanged where that matters.

var repeatSelf = swarm.MustParseHexAddress("6000000000000000000000000000000000000000000000000000000000000000")

// manualClock is a clock the test moves.
type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func newManualClock() *manualClock { return &manualClock{now: time.Unix(1_000_000, 0)} }

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logBuffer collects log output safely.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) lines(substr string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, substr) {
			out = append(out, line)
		}
	}
	return out
}

// notReachableDriver reports the node as not reachable, so the handler skips
// the direct store and asks pushToClosest.
type notReachableDriver struct{ topology.Driver }

func (notReachableDriver) IsReachable() bool { return false }

type repeatNodeOptions struct {
	radius     uint8
	doubling   uint8
	driver     topology.Driver
	validStamp postage.ValidStampFn
	logger     log.Logger
}

type repeatNode struct {
	ps     *pushsync.PushSync
	storer *testStorer
	acct   accounting.Interface
	clock  *manualClock
}

// fixedSigner signs with one key. secp256k1 signing is deterministic
// (RFC 6979), so the same chunk gets the same receipt signature.
func fixedSigner(t *testing.T) crypto.Signer {
	t.Helper()
	key, err := crypto.DecodeSecp256k1PrivateKey(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return crypto.NewDefaultSigner(key)
}

func newRepeatNode(t *testing.T, o repeatNodeOptions) *repeatNode {
	t.Helper()
	if o.driver == nil {
		o.driver = mock.NewTopologyDriver(mock.WithClosestPeerErr(topology.ErrWantSelf))
	}
	if o.validStamp == nil {
		o.validStamp = func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil }
	}
	if o.logger == nil {
		o.logger = log.Noop
	}
	storer := &testStorer{chunksPut: make(map[string]swarm.Chunk), chunksReported: make(map[string]int)}
	acct := accountingmock.NewAccounting()
	radius := o.radius
	ps := pushsync.New(repeatSelf, 1, blockHash.Bytes(), streamtest.NewRecorderDisconnecter(streamtest.New()), storer,
		func() (uint8, error) { return radius, nil }, o.driver, true,
		func(swarm.Chunk) {}, func(*soc.SOC) {}, o.validStamp, o.logger, acct,
		pricermock.NewMockService(defaultPrices.price, defaultPrices.peerPrice), fixedSigner(t), nil,
		stabilmock.NewSubscriber(true), o.doubling)
	t.Cleanup(func() { ps.Close() })
	clock := newManualClock()
	ps.SetRepeatClock(clock.Now)
	return &repeatNode{ps: ps, storer: storer, acct: acct, clock: clock}
}

// deliver sends one delivery of ch from peer to the node and returns the
// receipt the handler writes back.
func deliver(t *testing.T, ps *pushsync.PushSync, from swarm.Address, ch swarm.Chunk) *pb.Receipt {
	t.Helper()
	recorder := streamtest.New(streamtest.WithProtocols(ps.Protocol()), streamtest.WithBaseAddr(from))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := recorder.NewStream(ctx, repeatSelf, nil, pushsync.ProtocolName, pushsync.ProtocolVersion, pushsync.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	stamp, err := ch.Stamp().MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	w, r := protobuf.NewWriterAndReader(stream)
	if err := w.WriteMsgWithContext(ctx, &pb.Delivery{Address: ch.Address().Bytes(), Data: ch.Data(), Stamp: stamp}); err != nil {
		t.Fatal(err)
	}
	var receipt pb.Receipt
	if err := r.ReadMsgWithContext(ctx, &receipt); err != nil {
		t.Fatal(err)
	}
	return &receipt
}

// repeatPeer returns a peer overlay. The tracker keys on the first 8 bytes,
// which differ here as they do between real overlays (hashes).
func repeatPeer(i int) swarm.Address {
	b := make([]byte, swarm.HashSize)
	binary.BigEndian.PutUint64(b, uint64(i+1))
	return swarm.NewAddress(b)
}

func withStamp(ch swarm.Chunk, st *postage.Stamp) swarm.Chunk {
	return swarm.NewChunk(ch.Address(), ch.Data()).WithStamp(st)
}

// TestRepeatHeldCountsOnlyTheRepeat is test 1 of the spec: the same chunk
// with the same stamp twice from one peer.
func TestRepeatHeldCountsOnlyTheRepeat(t *testing.T) {
	t.Parallel()

	n := newRepeatNode(t, repeatNodeOptions{})
	ch := testingc.GenerateTestRandomChunk()
	from := repeatPeer(0)

	first := deliver(t, n.ps, from, ch)
	if first.Err != "" {
		t.Fatalf("first delivery: %s", first.Err)
	}
	if got := n.ps.RepeatMetrics(); got.Held != 0 || got.SamePeer != 0 {
		t.Fatalf("after the first delivery: %+v, want no repeat counted", got)
	}

	second := deliver(t, n.ps, from, ch)
	m := n.ps.RepeatMetrics()
	if m.Held != 1 {
		t.Fatalf("repeat_held_total %v after the repeat, want 1", m.Held)
	}
	// The repeat comes from the same peer, so the same-peer counter
	// counts it too; nothing else moves.
	if m.SamePeer != 1 || m.Dropped != 0 || m.WantSelfOutOfRadius != 0 || m.ReceiptsSigned != 2 {
		t.Fatalf("other counters %+v, want same-peer 1, dropped 0, want-self 0, signed 2", m)
	}

	// The answer is unchanged: byte-identical receipts, two puts, two
	// debits.
	a, err := first.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	b, err := second.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("receipts differ:\nfirst  %+v\nsecond %+v", first, second)
	}
	if got := n.storer.putVerifiedCalls(); got != 2 {
		t.Fatalf("ReservePutVerified called %d times, want 2", got)
	}
	// The handler applies the debit after it writes the receipt, so wait
	// for it rather than read the balance once.
	want := int64(2 * fixedPrice)
	deadline := time.Now().Add(5 * time.Second)
	for {
		balance, err := n.acct.Balance(from)
		if err != nil {
			t.Fatal(err)
		}
		if balance.Int64() == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("balance %d, want %d (two debits)", balance, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestRepeatHeldNeedsTheSameStamp checks that the reserve check keys on the
// stamp: the same chunk under another stamp is new data.
func TestRepeatHeldNeedsTheSameStamp(t *testing.T) {
	t.Parallel()

	n := newRepeatNode(t, repeatNodeOptions{})
	ch := testingc.GenerateTestRandomChunk()
	deliver(t, n.ps, repeatPeer(0), ch)
	deliver(t, n.ps, repeatPeer(1), withStamp(ch, postagetesting.MustNewStamp()))
	if got := n.ps.RepeatMetrics().Held; got != 0 {
		t.Fatalf("repeat_held_total %v for a chunk under a new stamp, want 0", got)
	}
	deliver(t, n.ps, repeatPeer(1), ch)
	if got := n.ps.RepeatMetrics().Held; got != 1 {
		t.Fatalf("repeat_held_total %v for the stored stamp from another peer, want 1", got)
	}
}

// socChunk returns a single-owner chunk with the given id wrapping payload,
// signed by signer, with a fresh stamp.
func socChunk(t *testing.T, signer crypto.Signer, id []byte, payload string) swarm.Chunk {
	t.Helper()
	wrapped, err := cac.New([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	ch, err := soc.New(id, wrapped).Sign(signer)
	if err != nil {
		t.Fatal(err)
	}
	return ch.WithStamp(postagetesting.MustNewStamp())
}

// TestRepeatSamePeer is test 2 of the spec.
func TestRepeatSamePeer(t *testing.T) {
	t.Parallel()

	t.Run("same peer within the window", func(t *testing.T) {
		t.Parallel()
		n := newRepeatNode(t, repeatNodeOptions{})
		ch := testingc.GenerateTestRandomChunk()
		deliver(t, n.ps, repeatPeer(0), ch)
		deliver(t, n.ps, repeatPeer(0), ch)
		if got := n.ps.RepeatMetrics().SamePeer; got != 1 {
			t.Fatalf("repeat_same_peer_total %v, want 1", got)
		}
	})
	t.Run("two peers", func(t *testing.T) {
		t.Parallel()
		n := newRepeatNode(t, repeatNodeOptions{})
		ch := testingc.GenerateTestRandomChunk()
		deliver(t, n.ps, repeatPeer(0), ch)
		deliver(t, n.ps, repeatPeer(1), ch)
		if got := n.ps.RepeatMetrics().SamePeer; got != 0 {
			t.Fatalf("repeat_same_peer_total %v, want 0", got)
		}
	})
	t.Run("past the window", func(t *testing.T) {
		t.Parallel()
		n := newRepeatNode(t, repeatNodeOptions{})
		ch := testingc.GenerateTestRandomChunk()
		deliver(t, n.ps, repeatPeer(0), ch)
		n.clock.Add(repeatwatch.DefaultWindow)
		deliver(t, n.ps, repeatPeer(0), ch)
		m := n.ps.RepeatMetrics()
		if m.SamePeer != 0 {
			t.Fatalf("repeat_same_peer_total %v, want 0", m.SamePeer)
		}
		if m.PerPeerChunk != 1 || m.PerPeerChunkSum != 0 {
			t.Fatalf("histogram has %v observations summing to %v, want one 0 at the reset", m.PerPeerChunk, m.PerPeerChunkSum)
		}
	})
	t.Run("one SOC address, different payloads", func(t *testing.T) {
		t.Parallel()
		n := newRepeatNode(t, repeatNodeOptions{})
		signer := fixedSigner(t)
		id := bytes.Repeat([]byte{1}, swarm.HashSize)
		stamp := postagetesting.MustNewStamp()
		a := withStamp(socChunk(t, signer, id, "first message"), stamp)
		b := withStamp(socChunk(t, signer, id, "second message"), stamp)
		if !a.Address().Equal(b.Address()) {
			t.Fatal("test setup: the two single-owner chunks have different addresses")
		}
		deliver(t, n.ps, repeatPeer(0), a)
		deliver(t, n.ps, repeatPeer(0), b)
		if got := n.ps.RepeatMetrics().SamePeer; got != 0 {
			t.Fatalf("repeat_same_peer_total %v for two messages under one SOC address, want 0", got)
		}
		deliver(t, n.ps, repeatPeer(0), b)
		if got := n.ps.RepeatMetrics().SamePeer; got != 1 {
			t.Fatalf("repeat_same_peer_total %v for the same single-owner chunk twice, want 1", got)
		}
	})
	t.Run("different stamp", func(t *testing.T) {
		t.Parallel()
		n := newRepeatNode(t, repeatNodeOptions{})
		ch := testingc.GenerateTestRandomChunk()
		deliver(t, n.ps, repeatPeer(0), ch)
		deliver(t, n.ps, repeatPeer(0), withStamp(ch, postagetesting.MustNewStamp()))
		if got := n.ps.RepeatMetrics().SamePeer; got != 0 {
			t.Fatalf("repeat_same_peer_total %v for a new stamp, want 0", got)
		}
		deliver(t, n.ps, repeatPeer(0), ch)
		if got := n.ps.RepeatMetrics().SamePeer; got != 1 {
			t.Fatalf("repeat_same_peer_total %v for the same stamp again, want 1", got)
		}
	})
}

// TestIdentityAddressMatchesStorage checks that the handler's identity
// address equals storage.IdentityAddress for both chunk types.
func TestIdentityAddressMatchesStorage(t *testing.T) {
	t.Parallel()

	cacCh := testingc.GenerateTestRandomChunk()
	socCh := socChunk(t, fixedSigner(t), bytes.Repeat([]byte{2}, swarm.HashSize), "payload")
	for _, ch := range []swarm.Chunk{cacCh, socCh} {
		want, err := storage.IdentityAddress(ch)
		if err != nil {
			t.Fatal(err)
		}
		var sch *soc.SOC
		if !cac.Valid(ch) {
			if sch, err = soc.FromChunkValidate(ch); err != nil {
				t.Fatal(err)
			}
		}
		got, ok := pushsync.IdentityAddress(ch.Address(), sch)
		if !ok || !bytes.Equal(got, want.Bytes()) {
			t.Fatalf("identity address %x, want %x", got, want.Bytes())
		}
	}
}

// TestWantSelfOutOfRadius is test 3 of the spec.
func TestWantSelfOutOfRadius(t *testing.T) {
	t.Parallel()

	// The sender must not be closer to the chunk than the node: Bee v2.8.5
	// refuses a forwarded chunk from a closer full peer (ErrFwdOut).
	ch := testingc.GenerateTestRandomChunk()
	for closer, _ := repeatPeer(0).Closer(ch.Address(), repeatSelf); closer; closer, _ = repeatPeer(0).Closer(ch.Address(), repeatSelf) {
		ch = testingc.GenerateTestRandomChunk()
	}
	po := swarm.Proximity(repeatSelf.Bytes(), ch.Address().Bytes())
	if po+1 > swarm.MaxPO {
		t.Skip("random chunk too close to the node")
	}

	for _, tc := range []struct {
		name     string
		radius   uint8
		doubling uint8
		driver   topology.Driver
		want     float64
		// refused: Bee v2.8.5 refuses a want-self store below the storage
		// radius (ErrOutOfDepthStoring); wasp still counts the attempt.
		refused bool
	}{
		{name: "below the radius", radius: po + 1, want: 1, refused: true},
		// committedDepth is po+1, so the chunk reaches want self, but it is
		// at the storage radius.
		{name: "between radius and committed depth", radius: po, doubling: 1, want: 0},
		{
			name: "unreachable, inside the area of responsibility", radius: po,
			driver: notReachableDriver{mock.NewTopologyDriver(mock.WithClosestPeerErr(topology.ErrWantSelf))}, want: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := newRepeatNode(t, repeatNodeOptions{radius: tc.radius, doubling: tc.doubling, driver: tc.driver})
			r := deliver(t, n.ps, repeatPeer(0), ch)
			if tc.refused {
				if !strings.Contains(r.Err, pushsync.ErrOutOfDepthStoring.Error()) {
					t.Fatalf("delivery: got %q, want %q", r.Err, pushsync.ErrOutOfDepthStoring)
				}
			} else if r.Err != "" {
				t.Fatalf("delivery: %s", r.Err)
			}
			if got := n.ps.RepeatMetrics().WantSelfOutOfRadius; got != tc.want {
				t.Fatalf("want_self_out_of_radius_total %v, want %v", got, tc.want)
			}
			wantStored := 1
			if tc.refused {
				wantStored = 0
			}
			if got := n.storer.putVerifiedCalls(); got != wantStored {
				t.Fatalf("stored %d times, want %d", got, wantStored)
			}
		})
	}
}

// TestReceiptsSigned is test 4 of the spec.
func TestReceiptsSigned(t *testing.T) {
	t.Parallel()

	badBatch := postagetesting.MustNewID()
	n := newRepeatNode(t, repeatNodeOptions{validStamp: func(ch swarm.Chunk) (swarm.Chunk, error) {
		if bytes.Equal(ch.Stamp().BatchID(), badBatch) {
			return nil, errors.New("invalid stamp")
		}
		return ch, nil
	}})

	deliver(t, n.ps, repeatPeer(0), testingc.GenerateTestRandomChunk())
	if got := n.ps.RepeatMetrics().ReceiptsSigned; got != 1 {
		t.Fatalf("receipts_signed_total %v after a stored delivery, want 1", got)
	}
	r := deliver(t, n.ps, repeatPeer(0), withStamp(testingc.GenerateTestRandomChunk(), postagetesting.MustNewBatchStamp(badBatch)))
	if r.Err == "" {
		t.Fatal("a delivery with an invalid stamp got a receipt")
	}
	if got := n.ps.RepeatMetrics().ReceiptsSigned; got != 1 {
		t.Fatalf("receipts_signed_total %v after an invalid stamp, want still 1", got)
	}
}

// TestRepeatReportLines is test 6 of the spec for pushsync: seven peers with
// different counts give one summary line and five peer lines in rank order;
// no line within the next 10 minutes; a span without repeats writes nothing.
func TestRepeatReportLines(t *testing.T) {
	t.Parallel()

	logs := &logBuffer{}
	logger := log.NewLogger("test", log.WithSink(logs), log.WithSynchronousSink(), log.WithVerbosity(log.VerbosityInfo)).Build()
	n := newRepeatNode(t, repeatNodeOptions{logger: logger})

	// Peer i delivers one chunk i+2 times: i+1 repeats.
	for i := range 7 {
		ch := testingc.GenerateTestRandomChunk()
		for range i + 2 {
			deliver(t, n.ps, repeatPeer(i), ch)
		}
	}
	if got := len(logs.lines("pushsync repeat window summary")); got != 0 {
		t.Fatalf("%d summary lines before the report interval, want 0", got)
	}

	n.clock.Add(repeatwatch.DefaultReportInterval)
	deliver(t, n.ps, repeatPeer(9), testingc.GenerateTestRandomChunk())

	summary := logs.lines("pushsync repeat window summary")
	if len(summary) != 1 {
		t.Fatalf("%d summary lines, want 1", len(summary))
	}
	if !strings.Contains(summary[0], `"max_repeats_per_peer_chunk"=7`) || !strings.Contains(summary[0], `"peers_with_repeats"=7`) {
		t.Fatalf("summary %q, want max 7 over 7 peers", summary[0])
	}
	peers := logs.lines("pushsync peer repeats chunks")
	if len(peers) != repeatwatch.TopPeers {
		t.Fatalf("%d peer lines, want %d", len(peers), repeatwatch.TopPeers)
	}
	for rank, line := range peers {
		want := repeatPeer(6 - rank).String()
		if !strings.Contains(line, want) || !strings.Contains(line, `"rank"=`+string(rune('1'+rank))) {
			t.Fatalf("rank %d line %q, want peer %s", rank+1, line, want)
		}
		// Peer 6-rank repeated its stored chunk 7-rank times; each repeat
		// was already in the reserve.
		repeats := `"repeats_same_peer"=` + string(rune('7'-rank))
		inReserve := `"repeats_in_reserve"=` + string(rune('7'-rank))
		if !strings.Contains(line, repeats) || !strings.Contains(line, inReserve) {
			t.Fatalf("rank %d line %q, want %s and %s", rank+1, line, repeats, inReserve)
		}
	}

	// Within the next 10 minutes nothing more is written; after them a span
	// without a repeat writes nothing either.
	deliver(t, n.ps, repeatPeer(0), testingc.GenerateTestRandomChunk())
	n.clock.Add(repeatwatch.DefaultReportInterval)
	deliver(t, n.ps, repeatPeer(0), testingc.GenerateTestRandomChunk())
	if got := len(logs.lines("pushsync repeat window summary")); got != 1 {
		t.Fatalf("%d summary lines in total, want still 1", got)
	}
}

// TestRepeatHeldCountedBeforeStampValidation checks that the reserve check
// runs before stamp validation: a chunk already in the reserve, delivered
// again with the same stamp, counts as held even when the stamp now fails
// validation, and the answer is the same error receipt as without the
// counters.
func TestRepeatHeldCountedBeforeStampValidation(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		calls int
	)
	stampErr := errors.New("stamp no longer valid")
	n := newRepeatNode(t, repeatNodeOptions{validStamp: func(ch swarm.Chunk) (swarm.Chunk, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls > 1 {
			return nil, stampErr
		}
		return ch, nil
	}})
	ch := testingc.GenerateTestRandomChunk()

	if r := deliver(t, n.ps, repeatPeer(0), ch); r.Err != "" {
		t.Fatalf("first delivery: %s", r.Err)
	}
	r := deliver(t, n.ps, repeatPeer(1), ch)

	if want := "invalid stamp: " + stampErr.Error(); r.Err != want || len(r.Signature) != 0 || len(r.Address) != 0 {
		t.Fatalf("receipt %+v, want only the error %q", r, want)
	}
	m := n.ps.RepeatMetrics()
	if m.Held != 1 {
		t.Fatalf("repeat_held_total %v, want 1: the reserve check runs before stamp validation", m.Held)
	}
	if m.ReceiptsSigned != 1 {
		t.Fatalf("receipts_signed_total %v, want 1 (the first delivery only)", m.ReceiptsSigned)
	}
	if got := n.storer.putVerifiedCalls(); got != 1 {
		t.Fatalf("ReservePutVerified called %d times, want 1", got)
	}
}
