// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/addressbook"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/postage"
	pricingpb "github.com/ethersphere/bee/v2/pkg/pricing/pb"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	pseudosettlepb "github.com/ethersphere/bee/v2/pkg/settlement/pseudosettle/pb"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology/lightnode"
	ma "github.com/multiformats/go-multiaddr"
)

// testTargetNode is an in-process libp2p node that speaks the receiving
// side of the protocols the tool uses: it announces a payment threshold on
// connect, as the node's pricing protocol does, answers push-sync
// deliveries with a receipt signed by its own key, and acknowledges
// pseudosettle payments.
type testTargetNode struct {
	svc        *libp2p.Service
	overlay    swarm.Address
	addr       ma.Multiaddr
	deliveries atomic.Int64
	payments   atomic.Int64
	// silent makes the target read deliveries and never answer them.
	silent atomic.Bool
}

func newTestTarget(t *testing.T, networkID uint64, receiptRadius uint32) *testTargetNode {
	t.Helper()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	libp2pKey, err := crypto.GenerateSecp256r1Key()
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytes.Repeat([]byte{3}, 32)
	overlay, err := crypto.NewOverlayAddress(key.PublicKey, networkID, nonce)
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)
	store := mock.NewStateStore()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc, err := libp2p.New(ctx, signer, networkID, overlay, "127.0.0.1:0", addressbook.New(store), store,
		lightnode.NewContainer(overlay), log.Noop, nil, libp2p.Options{
			PrivateKey:        libp2pKey,
			FullNode:          true,
			Nonce:             nonce,
			AllowPrivateCIDRs: true,
			LightNodeLimit:    10,
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	tt := &testTargetNode{svc: svc, overlay: overlay}

	add := func(spec p2p.ProtocolSpec) {
		t.Helper()
		if err := svc.AddProtocol(spec); err != nil {
			t.Fatal(err)
		}
	}
	add(p2p.ProtocolSpec{
		Name:    pricingProtocol,
		Version: pricingVersion,
		StreamSpecs: []p2p.StreamSpec{{Name: pricingStream, Handler: func(context.Context, p2p.Peer, p2p.Stream) error {
			return nil
		}}},
		ConnectIn: func(ctx context.Context, p p2p.Peer) error {
			s, err := svc.NewStream(ctx, p.Address, nil, pricingProtocol, pricingVersion, pricingStream)
			if err != nil {
				return err
			}
			defer s.FullClose()
			return protobuf.NewWriter(s).WriteMsgWithContext(ctx, &pricingpb.AnnouncePaymentThreshold{
				PaymentThreshold: big.NewInt(1_350_000_000).Bytes(),
			})
		},
	})
	add(p2p.ProtocolSpec{
		Name:    pushsyncProtocol,
		Version: pushsyncVersion,
		StreamSpecs: []p2p.StreamSpec{{Name: pushsyncStream, Handler: func(ctx context.Context, _ p2p.Peer, s p2p.Stream) error {
			defer s.FullClose()
			w, r := protobuf.NewWriterAndReader(s)
			var d pb.Delivery
			if err := r.ReadMsgWithContext(ctx, &d); err != nil {
				return err
			}
			tt.deliveries.Add(1)
			if tt.silent.Load() {
				<-ctx.Done()
				return ctx.Err()
			}
			if len(d.Stamp) != postage.StampSize {
				return w.WriteMsgWithContext(ctx, &pb.Receipt{Err: "bad stamp"})
			}
			sig, err := signer.Sign(d.Address)
			if err != nil {
				return err
			}
			return w.WriteMsgWithContext(ctx, &pb.Receipt{Address: d.Address, Signature: sig, Nonce: nonce, StorageRadius: receiptRadius})
		}}},
	})
	add(p2p.ProtocolSpec{
		Name:    pseudosettleProtocol,
		Version: pseudosettleVersion,
		StreamSpecs: []p2p.StreamSpec{{Name: pseudosettleStream, Handler: func(ctx context.Context, _ p2p.Peer, s p2p.Stream) error {
			defer s.FullClose()
			w, r := protobuf.NewWriterAndReader(s)
			var pay pseudosettlepb.Payment
			if err := r.ReadMsgWithContext(ctx, &pay); err != nil {
				return err
			}
			tt.payments.Add(1)
			return w.WriteMsgWithContext(ctx, &pseudosettlepb.PaymentAck{Amount: pay.Amount, Timestamp: time.Now().Unix()})
		}}},
	})
	if err := svc.Ready(); err != nil {
		t.Fatal(err)
	}

	addrs, err := svc.Addresses()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if strings.HasPrefix(a.String(), "/ip4/127.0.0.1/tcp/") {
			tt.addr = a
		}
	}
	if tt.addr == nil {
		t.Fatalf("no loopback address in %v", addrs)
	}
	return tt
}

// The handshake refuses a target on another network before any protocol
// stream is opened.
func TestConnectRefusesOtherNetwork(t *testing.T) {
	t.Parallel()

	target := newTestTarget(t, testNetworkID, 0)
	id, err := newIdentity(context.Background(), 10, "127.0.0.1:0", log.Noop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = id.close() })

	err = id.connect(context.Background(), target.addr)
	if err == nil || !strings.Contains(err.Error(), "incompatible network ID") {
		t.Fatalf("got %v, want incompatible network ID", err)
	}
	if n := target.deliveries.Load(); n != 0 {
		t.Fatalf("target received %d deliveries", n)
	}
}

func TestPushRoundTrip(t *testing.T) {
	t.Parallel()

	const networkID = testNetworkID
	target := newTestTarget(t, networkID, 0)
	ctx := context.Background()
	id, err := newIdentity(ctx, networkID, "127.0.0.1:0", log.Noop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = id.close() })
	if err := id.connect(ctx, target.addr); err != nil {
		t.Fatal(err)
	}
	if !id.target.Equal(target.overlay) {
		t.Fatalf("connected to %s, want %s", id.target, target.overlay)
	}
	if err := id.waitThreshold(ctx, 10*time.Second); err != nil {
		t.Fatal(err)
	}

	ch, err := mineChunk(target.overlay, 0, swarm.MaxPO, 1)
	if err != nil {
		t.Fatal(err)
	}
	ch = ch.WithStamp(postage.NewStamp(make([]byte, 32), make([]byte, 8), make([]byte, 8), make([]byte, 65)))
	rec, chk, out := pushOnce(ctx, id, ch, networkID, 0, nil)
	if out != outReceipt || rec.Err != "" {
		t.Fatalf("outcome %d, receipt %+v", out, rec)
	}
	if !chk.Signer.Equal(target.overlay) || chk.Shallow {
		t.Fatalf("check %+v, want a deep receipt signed by the target", chk)
	}
	if want := price(target.overlay, ch.Address()); id.budget.debt != want {
		t.Fatalf("debt %d, want %d", id.budget.debt, want)
	}
	if err := id.pay(ctx); err != nil {
		t.Fatal(err)
	}
	if id.budget.debt != 0 || target.payments.Load() != 1 {
		t.Fatalf("debt %d after a payment, %d payments", id.budget.debt, target.payments.Load())
	}
}

func runTool(t *testing.T, target *testTargetNode, extra ...string) report {
	t.Helper()
	rep, err := runToolErr(t, target, extra...)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func runToolErr(t *testing.T, target *testTargetNode, extra ...string) (report, error) {
	t.Helper()
	batch := bytes.Repeat([]byte{4}, 32)
	srv := stamperServer(t, batch, testChainID)
	args := append([]string{
		"-target=" + target.addr.String(),
		"-network-id=" + strconv.Itoa(testNetworkID),
		"-stamper-api=" + srv.URL,
		"-batch-id=" + hex.EncodeToString(batch),
		"-identities=2",
	}, extra...)
	var out, errOut bytes.Buffer
	if err := run(context.Background(), args, &out, &errOut); err != nil {
		return report{}, err
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), srv.URL) || strings.Contains(out.String(), hex.EncodeToString(batch)) {
		t.Fatal("the report names the stamper API or the batch")
	}
	return rep, nil
}

// A target that never answers cannot hold the repeat-held setup longer
// than -duration.
func TestRunSetupBounded(t *testing.T) {
	t.Parallel()

	target := newTestTarget(t, testNetworkID, 0)
	target.silent.Store(true)
	start := time.Now()
	_, err := runToolErr(t, target, "-pattern=repeat-held", "-rate=10", "-duration=1s", "-chunks=3")
	if err == nil || !strings.Contains(err.Error(), "no chunk was receipted") {
		t.Fatalf("got %v, want the setup to end with no chunk held", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("setup took %v with -duration 1s", d)
	}
}

func TestRunRepeatHeld(t *testing.T) {
	t.Parallel()

	target := newTestTarget(t, testNetworkID, 0)
	rep := runTool(t, target, "-pattern=repeat-held", "-rate=40", "-duration=500ms", "-chunks=3")

	if rep.Identities != 2 || rep.Schedule.Due != 20 || rep.Schedule.Started+rep.Schedule.SkippedBusy != 20 {
		t.Fatalf("unexpected run %+v", rep)
	}
	if rep.Pushes.Sent != rep.Schedule.Started-rep.Pushes.SkippedBudget || rep.Pushes.Receipts != rep.Pushes.Sent {
		t.Fatalf("unexpected pushes %+v for schedule %+v", rep.Pushes, rep.Schedule)
	}
	if rep.Pushes.RepeatsIdentical != rep.Pushes.Receipts || rep.Pushes.RepeatsDiffering != 0 {
		t.Fatalf("repeat receipts: %+v", rep.Pushes)
	}
	if want := float64(rep.Pushes.Sent) / 0.5; rep.Pushes.AchievedScheduled != want {
		t.Fatalf("achieved over the scheduled duration %v, want %v", rep.Pushes.AchievedScheduled, want)
	}
	// Three setup pushes, then one delivery per push sent.
	if got, want := target.deliveries.Load(), int64(3+rep.Pushes.Sent); got != want {
		t.Fatalf("target received %d deliveries, the tool reports %d", got, want)
	}
}

// With every receipt shallow, each chunk is pushed exactly -retries times
// and the run ends once every chunk has used its budget.
func TestRunStrictOrigin(t *testing.T) {
	t.Parallel()

	target := newTestTarget(t, testNetworkID, uint32(swarm.MaxPO)+1)
	rep := runTool(t, target, "-pattern=strict-origin", "-rate=100", "-duration=10s", "-chunks=2", "-retries=3")

	o := rep.Origin
	if o == nil {
		t.Fatal("no strict-origin report")
	}
	if o.BudgetSpent != 2 || o.Deep != 0 || o.Unfinished != 0 || o.PushesPerChunk.Max != 3 || o.PushesPerChunk.P50 != 3 {
		t.Fatalf("unexpected origin report %+v", o)
	}
	if rep.Pushes.Sent != 6 || rep.Pushes.ShallowReceipts != 6 || o.SignedByTarget != 6 {
		t.Fatalf("unexpected pushes %+v", rep.Pushes)
	}
	if got := target.deliveries.Load(); got != 6 {
		t.Fatalf("target received %d deliveries, want 6", got)
	}
	if d := rep.End.Sub(rep.Start); d > 5*time.Second {
		t.Fatalf("run took %v, want it to end once every chunk is finished", d)
	}
}
