// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/addressbook"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	pricingpb "github.com/ethersphere/bee/v2/pkg/pricing/pb"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	pseudosettlepb "github.com/ethersphere/bee/v2/pkg/settlement/pseudosettle/pb"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology/lightnode"
	ma "github.com/multiformats/go-multiaddr"
)

// Protocol names and versions, as the node registers them
// (pkg/pushsync, pkg/pricing, pkg/settlement/pseudosettle). They are part
// of the frozen wire surface and cannot change under this tool.
const (
	pushsyncProtocol = "pushsync"
	pushsyncVersion  = "1.3.1"
	pushsyncStream   = "pushsync"

	pricingProtocol = "pricing"
	pricingVersion  = "1.0.0"
	pricingStream   = "pricing"

	pseudosettleProtocol = "pseudosettle"
	pseudosettleVersion  = "1.0.0"
	pseudosettleStream   = "pseudosettle"

	// pushTTL is the target's own time to live for a push. A push is never
	// abandoned earlier: a debit the target prepared but could not apply
	// counts towards the peer's ghost balance and its blocklist.
	pushTTL = 30 * time.Second

	// payInterval is above one second: the target refuses a second
	// pseudosettle payment within the same second.
	payInterval = 1100 * time.Millisecond
)

var errNoThreshold = errors.New("no payment threshold announced by the target")

// budget keeps one identity's estimated debt with the target under the
// payment threshold the target announced.
type budget struct {
	mu        sync.Mutex
	threshold uint64
	debt      uint64
	reserved  uint64
	announced chan struct{}
	once      sync.Once
}

func newBudget() *budget {
	return &budget{announced: make(chan struct{})}
}

// setThreshold records an announced payment threshold.
func (b *budget) setThreshold(t uint64) {
	b.mu.Lock()
	b.threshold = t
	b.mu.Unlock()
	b.once.Do(func() { close(b.announced) })
}

// reserve takes room for a push of the given price, or reports false when
// the push would take the debt past the threshold.
func (b *budget) reserve(price uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.debt+b.reserved+price > b.threshold {
		return false
	}
	b.reserved += price
	return true
}

// release ends a reservation; a receipt means the target debited it. A
// stream error is counted as not debited, and pay corrects for it.
func (b *budget) release(price uint64, debited bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reserved -= price
	if debited {
		b.debt += price
	}
}

// paid lowers the debt by an amount the target accepted.
func (b *budget) paid(amount uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.debt -= min(amount, b.debt)
}

// identity is one ultra-light peer of the target, built on the node's own
// libp2p service, so the handshake and the protocol negotiation are the
// node's code.
type identity struct {
	svc     *libp2p.Service
	overlay swarm.Address
	target  swarm.Address
	budget  *budget
}

// newIdentity creates a fresh key and libp2p service. It refuses mainnet
// on its own, whatever its caller checked.
func newIdentity(ctx context.Context, networkID uint64, listen string, logger log.Logger) (*identity, error) {
	if networkID == mainnetNetworkID {
		return nil, errMainnet
	}
	swarmKey, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		return nil, err
	}
	// The libp2p key is P-256, as the node's own libp2p_v2 key.
	libp2pKey, err := crypto.GenerateSecp256r1Key()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	overlay, err := crypto.NewOverlayAddress(swarmKey.PublicKey, networkID, nonce)
	if err != nil {
		return nil, err
	}
	store := mock.NewStateStore()
	svc, err := libp2p.New(ctx, crypto.NewDefaultSigner(swarmKey), networkID, overlay, listen,
		addressbook.New(store), store, lightnode.NewContainer(overlay), logger, nil,
		libp2p.Options{
			PrivateKey:        libp2pKey,
			FullNode:          false,
			Nonce:             nonce,
			AllowPrivateCIDRs: true,
		})
	if err != nil {
		return nil, fmt.Errorf("libp2p: %w", err)
	}
	id := &identity{svc: svc, overlay: overlay, budget: newBudget()}
	if err := svc.AddProtocol(id.pricingProtocol()); err != nil {
		_ = svc.Close()
		return nil, err
	}
	if err := svc.Ready(); err != nil {
		_ = svc.Close()
		return nil, err
	}
	return id, nil
}

// pricingProtocol receives the target's payment threshold announcement.
// The target disconnects a peer that cannot receive it.
func (id *identity) pricingProtocol() p2p.ProtocolSpec {
	return p2p.ProtocolSpec{
		Name:    pricingProtocol,
		Version: pricingVersion,
		StreamSpecs: []p2p.StreamSpec{{
			Name: pricingStream,
			Handler: func(ctx context.Context, _ p2p.Peer, stream p2p.Stream) error {
				var msg pricingpb.AnnouncePaymentThreshold
				if err := protobuf.NewReader(stream).ReadMsgWithContext(ctx, &msg); err != nil {
					_ = stream.Reset()
					return err
				}
				t := new(big.Int).SetBytes(msg.PaymentThreshold)
				if t.IsUint64() {
					id.budget.setThreshold(t.Uint64())
				}
				return stream.FullClose()
			},
		}},
	}
}

// connect dials the target and runs the handshake, which fails with
// "incompatible network ID" when the target is on another network.
func (id *identity) connect(ctx context.Context, target ma.Multiaddr) error {
	addr, err := id.svc.Connect(ctx, []ma.Multiaddr{target})
	if err != nil {
		return err
	}
	id.target = addr.Overlay
	return nil
}

// waitThreshold waits for the target's payment threshold announcement.
func (id *identity) waitThreshold(ctx context.Context, timeout time.Duration) error {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-id.budget.announced:
		return nil
	case <-t.C:
		return errNoThreshold
	case <-ctx.Done():
		return ctx.Err()
	}
}

// push sends one delivery and reads the reply. A reply with Err set is an
// error receipt; an error return is a stream failure.
func (id *identity) push(ctx context.Context, ch swarm.Chunk) (*pb.Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, pushTTL)
	defer cancel()

	stamp, err := ch.Stamp().MarshalBinary()
	if err != nil {
		return nil, err
	}
	stream, err := id.svc.NewStream(ctx, id.target, nil, pushsyncProtocol, pushsyncVersion, pushsyncStream)
	if err != nil {
		return nil, fmt.Errorf("new stream: %w", err)
	}
	w, r := protobuf.NewWriterAndReader(stream)
	if err := w.WriteMsgWithContext(ctx, &pb.Delivery{
		Address: ch.Address().Bytes(),
		Data:    ch.Data(),
		Stamp:   stamp,
	}); err != nil {
		_ = stream.Reset()
		return nil, fmt.Errorf("write delivery: %w", err)
	}
	var rec pb.Receipt
	if err := r.ReadMsgWithContext(ctx, &rec); err != nil {
		_ = stream.Reset()
		return nil, fmt.Errorf("read receipt: %w", err)
	}
	_ = stream.FullClose()
	return &rec, nil
}

// pay sends one pseudosettle payment and records what the target
// accepted. It asks for the estimated debt plus a quarter of the
// threshold: the target accepts at most its real debt and its time
// allowance, so asking for more never over-pays, and it also pays down a
// debit the estimate missed, such as one for a receipt lost to a stream
// error.
func (id *identity) pay(ctx context.Context) error {
	id.budget.mu.Lock()
	ask := id.budget.debt + id.budget.threshold/4
	id.budget.mu.Unlock()
	if ask == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stream, err := id.svc.NewStream(ctx, id.target, nil, pseudosettleProtocol, pseudosettleVersion, pseudosettleStream)
	if err != nil {
		return err
	}
	w, r := protobuf.NewWriterAndReader(stream)
	if err := w.WriteMsgWithContext(ctx, &pseudosettlepb.Payment{Amount: new(big.Int).SetUint64(ask).Bytes()}); err != nil {
		_ = stream.Reset()
		return err
	}
	var ack pseudosettlepb.PaymentAck
	if err := r.ReadMsgWithContext(ctx, &ack); err != nil {
		_ = stream.Reset()
		return err
	}
	_ = stream.FullClose()
	if a := new(big.Int).SetBytes(ack.Amount); a.IsUint64() {
		id.budget.paid(a.Uint64())
	}
	return nil
}

// payLoop pays every payInterval until ctx is done. A refused payment, for
// example one within the same second as the last, is tried again next time.
func (id *identity) payLoop(ctx context.Context, failures *counter) {
	t := time.NewTicker(payInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := id.pay(ctx); err != nil && ctx.Err() == nil {
				failures.inc()
			}
		}
	}
}

func (id *identity) close() error { return id.svc.Close() }
