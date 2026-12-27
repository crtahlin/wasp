// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package pushsync provides the pushsync protocol
// implementation.
package pushsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/accounting"
	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/protobuf"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pricer"
	"github.com/ethersphere/bee/v2/pkg/pushsync/internal/firsthop"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/repeatwatch"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/skippeers"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/stabilization"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	lru "github.com/hashicorp/golang-lru/v2"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"
)

// loggerName is the tree path name of the logger for this package.
const loggerName = "pushsync"

const (
	protocolName    = "pushsync"
	protocolVersion = "1.3.1"
	streamName      = "pushsync"
)

const (
	defaultTTL         = 30 * time.Second // request time to live
	preemptiveInterval = 5 * time.Second  // P90 request time to live
	skiplistDur        = 5 * time.Minute
	overDraftRefresh   = time.Millisecond * 600
)

const (
	maxMultiplexForwards = 2 // number of extra peers to forward the request from the multiplex node
	maxPushErrors        = 32
	// maxOverdraftWaits caps the overdraft waits of one forwarded delivery
	// with pushsync-wait-on-overdraft on (#986). A refused credit does not
	// use the error budget, so without a cap, as in Bee v2.8.5, only the
	// context ends them.
	maxOverdraftWaits = 3
)

var (
	ErrNoPush            = errors.New("could not push chunk")
	ErrOutOfDepthStoring = errors.New("storing outside of the neighborhood")
	ErrWarmup            = errors.New("node warmup time not complete")
	ErrShallowReceipt    = errors.New("shallow receipt")
	// ErrChunkHeld answers a pushed chunk this node holds pending stamp
	// validation while its batch store is stale. No receipt is sent: the
	// chunk may turn out to be invalid (#583).
	ErrChunkHeld     = errors.New("pushsync: batch not known yet, chunk held")
	ErrFwdOut        = errors.New("chunk forwarded out")
	ErrChunkInflight = errors.New("chunk already inflight")
)

type PushSyncer interface {
	PushChunkToClosest(ctx context.Context, ch swarm.Chunk) (*Receipt, error)
}

type Receipt struct {
	Address   swarm.Address
	Signature []byte
	Nonce     []byte
}

type Storer interface {
	storage.PushReporter
	ReservePutter() storage.Putter
	// ReservePutVerified stores a chunk whose type the handler has already
	// established with cac.Valid and soc.FromChunkValidate (#810).
	ReservePutVerified(ctx context.Context, chunk swarm.Chunk, chunkType swarm.ChunkType) error
	// ReserveContains reports whether the reserve holds this address,
	// batch and stamp hash. pushsync uses it to count repeats (#967) and,
	// with pushsync-repeat-fast-path on, to find repeats it can answer
	// without repeating the work (#969).
	ReserveContains(addr swarm.Address, batchID, stampHash []byte) (bool, error)
}

type PushSync struct {
	address        swarm.Address
	networkID      uint64
	radius         func() (uint8, error)
	nonce          []byte
	streamer       p2p.StreamerDisconnecter
	store          Storer
	topologyDriver topology.Driver
	unwrap         func(swarm.Chunk)
	gsocHandler    func(*soc.SOC)
	logger         log.Logger
	accounting     accounting.Interface
	pricer         pricer.Interface
	metrics        metrics
	tracer         *tracing.Tracer
	validStamp     postage.ValidStampFn
	// holder keeps chunks of batches not seen yet while the batch store is
	// stale (#583). Nil refuses them as before.
	holder         postage.ChunkHolder
	signer         crypto.Signer
	fullNode       bool
	errSkip        *skippeers.List
	firstHops      *firsthop.Memory // receipt results of the first hops of an origin
	stabilizer     stabilization.Subscriber
	inflightChunks *inflight

	capacityDoubling        uint8
	overDraftRefreshLimiter *rate.Limiter

	// repeats counts repeated deliveries per peer, chunk and stamp. It only
	// counts; nil turns the counting off (#967).
	repeats *repeatwatch.Tracker

	// batches and signatures are the repeat fast path; nil turns it off
	// (#969).
	batches    BatchGetter
	signatures *lru.Cache[[swarm.HashSize]byte, [signatureLen]byte]

	// widenOnWantSelf selects wasp's narrower widening (#979): a forwarder
	// with no healthy peer closer than itself tries a closer reachable peer
	// that is not healthy, and never an unreachable one. Off keeps Bee
	// v2.8.5's widening, which also tries unreachable peers.
	widenOnWantSelf bool

	// waitOnOverdraft selects wasp's bounded overdraft wait (#986): a
	// forwarder whose search ends in want self while closer peers were
	// skipped for overdraft waits for the refresh at most maxOverdraftWaits
	// times per delivery, and only when no push is in flight. Off keeps Bee
	// v2.8.5's wait, which has no cap and also waits with pushes in flight.
	waitOnOverdraft bool
}

type receiptResult struct {
	pushTime time.Time
	peer     swarm.Address
	receipt  *pb.Receipt
	err      error
}

// SetChunkHolder lets push-sync hold chunks of batches the node has not seen
// yet while its batch store is stale (#583).
func (ps *PushSync) SetChunkHolder(h postage.ChunkHolder) {
	ps.holder = h
}

// SetWidenOnWantSelf sets pushsync-widen-on-want-self (#979). On, a
// forwarder that finds no healthy peer closer than itself tries only a
// closer reachable peer that is not healthy before storing the chunk
// itself. Off, it widens as Bee v2.8.5 does, also to unreachable peers.
// Call it before the protocol starts serving.
func (ps *PushSync) SetWidenOnWantSelf(on bool) {
	ps.widenOnWantSelf = on
}

// SetWaitOnOverdraft sets pushsync-wait-on-overdraft (#986). On, a
// forwarder whose closer peers were skipped for overdraft waits for the
// refresh and searches again at most maxOverdraftWaits times per delivery,
// and only while no push is in flight, before storing the chunk itself.
// Off, it waits as Bee v2.8.5 does, without a cap and also with pushes in
// flight. Call it before the protocol starts serving.
func (ps *PushSync) SetWaitOnOverdraft(on bool) {
	ps.waitOnOverdraft = on
}

func New(
	address swarm.Address,
	networkID uint64,
	nonce []byte,
	streamer p2p.StreamerDisconnecter,
	store Storer,
	radius func() (uint8, error),
	topology topology.Driver,
	fullNode bool,
	unwrap func(swarm.Chunk),
	gsocHandler func(*soc.SOC),
	validStamp postage.ValidStampFn,
	logger log.Logger,
	accounting accounting.Interface,
	pricer pricer.Interface,
	signer crypto.Signer,
	tracer *tracing.Tracer,
	stabilizer stabilization.Subscriber,
	capacityDoubling uint8,
) *PushSync {
	firstHops := firsthop.New(time.Now)
	ps := &PushSync{
		address:                 address,
		radius:                  radius,
		networkID:               networkID,
		nonce:                   nonce,
		streamer:                streamer,
		store:                   store,
		topologyDriver:          topology,
		fullNode:                fullNode,
		unwrap:                  unwrap,
		gsocHandler:             gsocHandler,
		logger:                  logger.WithName(loggerName).Register(),
		accounting:              accounting,
		pricer:                  pricer,
		metrics:                 newMetrics(firstHops.Size),
		tracer:                  tracer,
		signer:                  signer,
		errSkip:                 skippeers.NewList(time.Minute),
		firstHops:               firstHops,
		stabilizer:              stabilizer,
		capacityDoubling:        capacityDoubling,
		overDraftRefreshLimiter: rate.NewLimiter(rate.Every(time.Second), 1),
		inflightChunks:          newInflight(),
	}

	ps.validStamp = ps.validStampWrapper(validStamp)
	ps.repeats = newRepeatTracker(ps.metrics, time.Now)
	return ps
}

// newRepeatTracker returns the tracker of repeated deliveries, feeding the
// given metrics (#967).
func newRepeatTracker(m metrics, now func() time.Time) *repeatwatch.Tracker {
	return repeatwatch.New(repeatwatch.Options{
		Now:            now,
		ObserveRepeats: func(n uint32) { m.RepeatsPerPeerChunk.Observe(float64(n)) },
		Dropped:        m.RepeatTrackerDropped.Inc,
	})
}

func (s *PushSync) Protocol() p2p.ProtocolSpec {
	return p2p.ProtocolSpec{
		Name:    protocolName,
		Version: protocolVersion,
		StreamSpecs: []p2p.StreamSpec{
			{
				Name:    streamName,
				Handler: s.handler,
			},
		},
	}
}

// handler handles chunk delivery from other node and forwards to its destination node.
// If the current node is the destination, it stores in the local store and sends a receipt.
func (ps *PushSync) handler(ctx context.Context, p p2p.Peer, stream p2p.Stream) (err error) {
	now := time.Now()

	w, r := protobuf.NewWriterAndReader(stream)
	var attemptedWrite bool

	ctx, cancel := context.WithTimeout(ctx, defaultTTL)
	defer cancel()

	defer func() {
		if err != nil {
			ps.metrics.TotalHandlerTime.WithLabelValues("failure").Observe(time.Since(now).Seconds())
			ps.metrics.TotalHandlerErrors.Inc()
			if !attemptedWrite {
				if writeErr := w.WriteMsgWithContext(ctx, &pb.Receipt{Err: err.Error()}); writeErr == nil {
					_ = stream.FullClose()
					return
				}
			}
			_ = stream.Reset()
		} else {
			ps.metrics.TotalHandlerTime.WithLabelValues("success").Observe(time.Since(now).Seconds())
			_ = stream.FullClose()
		}
	}()

	var ch pb.Delivery
	if err = r.ReadMsgWithContext(ctx, &ch); err != nil {
		return fmt.Errorf("pushsync read delivery: %w", err)
	}

	ps.metrics.TotalReceived.Inc()

	chunk := swarm.NewChunk(swarm.NewAddress(ch.Address), ch.Data)
	chunkAddress := chunk.Address()

	span, _, ctx := ps.tracer.StartSpanFromContext(ctx, "pushsync-handler", ps.logger, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("swarm.chunk.address", chunkAddress.String()),
		attribute.Int64("swarm.tag.id", int64(chunk.TagID())),
		attribute.String("swarm.peer.address", p.Address.String()),
	))

	var (
		stored bool
		reason string
	)

	defer func() {
		if err != nil {
			tracing.RecordError(span, err)
		} else {
			attrs := []attribute.KeyValue{attribute.Bool("swarm.operation.success", true)}
			if stored {
				attrs = append(attrs,
					attribute.Bool("swarm.chunk.stored", true),
					attribute.String("swarm.chunk.store_reason", reason),
				)
			}
			span.SetAttributes(attrs...)
		}
		span.End()
	}()

	stamp := new(postage.Stamp)
	err = stamp.UnmarshalBinary(ch.Stamp)
	if err != nil {
		return fmt.Errorf("pushsync stamp unmarshall: %w", err)
	}
	chunk.WithStamp(stamp)

	var (
		chunkType swarm.ChunkType
		sch       *soc.SOC
	)
	if cac.Valid(chunk) {
		chunkType = swarm.ChunkTypeContentAddressed
	} else if s, socErr := soc.FromChunkValidate(chunk); socErr == nil {
		sch = s
		chunkType = swarm.ChunkTypeSingleOwner
	} else {
		return swarm.ErrInvalidChunk
	}

	// Counting only (#967): neither the stamp hash nor the tracker decides
	// anything below. A stamp that unmarshalled always hashes; on an error
	// the delivery is simply not counted.
	stampHash, hashErr := stamp.Hash()
	if hashErr != nil {
		stampHash = nil
	}
	ps.trackRepeat(p.Address, chunkAddress, sch, stampHash)

	price := ps.pricer.Price(chunkAddress)

	rad, err := ps.radius()
	if err != nil {
		return fmt.Errorf("pushsync: storage radius: %w", err)
	}

	// writeReceipt debits the peer and sends the receipt for a stored chunk,
	// on the full path and on the repeat fast path alike.
	writeReceipt := func(ctx context.Context, addr swarm.Address, signature []byte) error {
		// return back receipt
		debit, err := ps.accounting.PrepareDebit(ctx, p.Address, price)
		if err != nil {
			return fmt.Errorf("prepare debit to peer %s before writeback: %w", p.Address.String(), err)
		}
		defer debit.Cleanup()

		attemptedWrite = true

		receipt := pb.Receipt{Address: addr.Bytes(), Signature: signature, Nonce: ps.nonce, StorageRadius: uint32(rad)}
		if err := w.WriteMsgWithContext(ctx, &receipt); err != nil {
			return fmt.Errorf("send receipt to peer %s: %w", p.Address.String(), err)
		}

		return debit.Apply()
	}

	store := func(ctx context.Context) error {
		ps.metrics.Storer.Inc()

		held := ps.countRepeatHeld(p.Address, chunk, stampHash)

		// The repeat fast path (#969): the chunk, its batch and this
		// exact stamp are in the reserve, so skip stamp validation and
		// the put, and answer with the cached receipt signature.
		if held && ps.batches != nil && ps.repeatFastPath(chunk) {
			signature, ok := ps.cachedSignature(chunkAddress)
			if !ok {
				sig, signErr := ps.signer.Sign(chunkAddress.Bytes())
				if signErr != nil {
					return fmt.Errorf("receipt signature: %w", signErr)
				}
				ps.metrics.ReceiptsSigned.Inc()
				ps.cacheSignature(chunkAddress, sig)
				signature = sig
			}
			ps.metrics.RepeatFastPath.Inc()
			// The same chunk with this exact stamp passed stamp validation
			// when it entered the reserve, and its batch is still known.
			ps.dispatch(p.Address, chunk, sch)
			return writeReceipt(ctx, chunkAddress, signature)
		}

		chunkToPut, err := ps.validStamp(chunk)
		if err != nil {
			// While the batch store is stale, a chunk of a batch this node
			// has not seen yet is held and served, but never receipted: a
			// receipt promises storage and the chunk may be invalid. The
			// error sends the uploader on to another storer (#583).
			if ps.holder != nil && postage.HoldsUnvalidated(err) {
				res, herr := ps.holder.HoldUnvalidated(ctx, chunk, err)
				if res.Held() {
					ps.metrics.Held.Inc()
					return ErrChunkHeld
				}
				if herr != nil {
					err = errors.Join(err, herr)
				}
			}
			return fmt.Errorf("invalid stamp: %w", err)
		}

		err = ps.store.ReservePutVerified(ctx, chunkToPut, chunkType)
		if err != nil {
			return fmt.Errorf("reserve put: %w", err)
		}

		// PSS and GSOC see a chunk only after its stamp is validated and
		// it is stored (Bee #5737). A held chunk is never handed to them.
		ps.dispatch(p.Address, chunkToPut, sch)

		signature, err := ps.signer.Sign(chunkToPut.Address().Bytes())
		if err != nil {
			return fmt.Errorf("receipt signature: %w", err)
		}
		ps.metrics.ReceiptsSigned.Inc()
		ps.cacheSignature(chunkToPut.Address(), signature) // no-op while the fast path is off

		return writeReceipt(ctx, chunkToPut.Address(), signature)
	}

	// Gate the direct-store decision on committed depth, not the lowered storage
	// radius. A node using reserve capacity doubling stores down to radius
	// r_net - doubling, but committedDepth == radius + doubling == r_net, so it
	// only accepts and issues a receipt for a chunk at or below the network
	// radius. That keeps every receipt it returns acceptable to a stock uploader
	// at any doubling factor. For a node with doubling 0 this is unchanged, since
	// committedDepth == radius. The extended reserve still fills, by pullsync,
	// which has no receipts. See issue #62.
	committedDepth := rad + ps.capacityDoubling
	if ps.topologyDriver.IsReachable() && swarm.Proximity(ps.address.Bytes(), chunkAddress.Bytes()) >= committedDepth {
		stored, reason = true, "is within AOR"
		return store(ctx)
	}

	if p.FullNode {
		closer, err := p.Address.Closer(chunk.Address(), ps.address)
		if err != nil {
			return fmt.Errorf("closer: %w", err)
		}
		// peer is closer to the chunk than us, it tried to forward away.
		if closer {
			ps.metrics.FwdOut.Inc()
			return ErrFwdOut
		}
	}

	// A node that forwards the chunk holds its key until the handler and every
	// forward it started are done; a copy that arrives meanwhile is rejected,
	// which breaks forwarding loops. A node with no peer closer to the chunk
	// will store it and never forward, so it cannot be in a loop and takes no
	// key: a copy arriving by another route is stored as usual. ClosestPeer
	// without filters or skipped peers is the widest search pushToClosest can
	// make, so ErrWantSelf here means pushToClosest finds no peer either.
	//
	// The key is the identity address and the raw stamp, which are forwarded
	// unchanged, so a looping copy matches, while different SOC payloads or
	// the same chunk under another stamp do not.
	var inflightKey string
	if _, errClosest := ps.topologyDriver.ClosestPeer(chunkAddress, ps.fullNode, topology.Select{}); !errors.Is(errClosest, topology.ErrWantSelf) {
		idAddress := chunkAddress
		if sch != nil {
			if idAddress, err = storage.IdentityAddress(chunk); err != nil {
				return fmt.Errorf("pushsync identity address: %w", err)
			}
		}
		inflightKey = idAddress.ByteString() + string(ch.Stamp)

		if ps.inflightChunks.add(inflightKey) {
			ps.metrics.InflightRejected.Inc()
			return ErrChunkInflight
		}
		defer ps.inflightChunks.del(inflightKey)
	}

	switch receipt, err := ps.pushToClosest(ctx, chunk, false, inflightKey); {
	case errors.Is(err, topology.ErrWantSelf):
		// Out-of-AOR chunks are unreachable via retrieval even when not
		// evicted; let the origin try the next peer instead (Bee #5390).
		// The storage radius, not committedDepth: a store below it is what
		// #958 is about, and wasp still counts the attempt (#967).
		if swarm.Proximity(ps.address.Bytes(), chunkAddress.Bytes()) < rad {
			ps.metrics.WantSelfOutOfRadius.Inc()
			ps.metrics.OutOfDepthStoring.Inc()
			return ErrOutOfDepthStoring
		}
		stored, reason = true, "want self"
		if err := store(ctx); err != nil {
			return err
		}
		// Below the committed depth, the direct-store gate, the receipt is
		// shallow for an uploader whose radius is the network radius.
		depth := "inside"
		if swarm.Proximity(ps.address.Bytes(), chunkAddress.Bytes()) < committedDepth {
			depth = "outside"
		}
		ps.metrics.WantSelfStored.WithLabelValues(depth).Inc()
		return nil
	case err == nil:
		ps.metrics.Forwarder.Inc()

		debit, err := ps.accounting.PrepareDebit(ctx, p.Address, price)
		if err != nil {
			return fmt.Errorf("prepare debit to peer %s before writeback: %w", p.Address.String(), err)
		}
		defer debit.Cleanup()

		attemptedWrite = true

		// pass back the receipt
		if err := w.WriteMsgWithContext(ctx, receipt); err != nil {
			return fmt.Errorf("send receipt to peer %s: %w", p.Address.String(), err)
		}

		return debit.Apply()
	default:
		ps.metrics.Forwarder.Inc()
		return fmt.Errorf("handler: push to closest chunk %s: %w", chunkAddress, err)

	}
}

// dispatch hands a stored chunk to GSOC when it is a single-owner chunk and
// to PSS otherwise.
func (ps *PushSync) dispatch(peer swarm.Address, chunk swarm.Chunk, sch *soc.SOC) {
	if sch != nil {
		ps.logger.Debug("handle gsoc", "peer_address", peer, "chunk_address", chunk.Address(), "wrapped_chunk_address", sch.WrappedChunk().Address())
		ps.gsocHandler(sch)
		return
	}
	safe.Go(ps.logger, "pushsync-unwrap-chunk", func() {
		ps.unwrap(chunk)
	})
}

// PushChunkToClosest sends chunk to the closest peer by opening a stream. It then waits for
// a receipt from that peer and returns error or nil based on the receiving and
// the validity of the receipt.
func (ps *PushSync) PushChunkToClosest(ctx context.Context, ch swarm.Chunk) (*Receipt, error) {
	ps.metrics.TotalOutgoing.Inc()
	r, err := ps.pushToClosest(ctx, ch, true, "")
	if errors.Is(err, ErrShallowReceipt) {
		return &Receipt{
			Address:   swarm.NewAddress(r.Address),
			Signature: r.Signature,
			Nonce:     r.Nonce,
		}, err
	}
	if err != nil {
		return nil, err
	}

	return &Receipt{
		Address:   swarm.NewAddress(r.Address),
		Signature: r.Signature,
		Nonce:     r.Nonce,
	}, nil
}

// pushToClosest attempts to push the chunk into the network. A non-empty
// inflightKey must already be held by the caller; every forward spawned here
// holds it too, so the key outlives the caller while forwards are running.
func (ps *PushSync) pushToClosest(ctx context.Context, ch swarm.Chunk, origin bool, inflightKey string) (*pb.Receipt, error) {
	if !ps.stabilizer.IsStabilized() {
		return nil, ErrWarmup
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ps.metrics.TotalRequests.Inc()

	var (
		sentErrorsLeft       = 1
		preemptiveTicker     <-chan time.Time
		inflight             int
		parallelForwards     = maxMultiplexForwards
		shallowReceiptResult *pb.Receipt
		shallowReceiptPO     uint8
		op                   *originPush // first hops of an origin
	)

	if origin {
		op = ps.newOriginPush(ch.Address())
		ticker := time.NewTicker(preemptiveInterval)
		defer ticker.Stop()
		preemptiveTicker = ticker.C
		sentErrorsLeft = maxPushErrors
	}

	idAddress, err := storage.IdentityAddress(ch)
	if err != nil {
		return nil, err
	}

	resultChan := make(chan receiptResult)

	retryC := make(chan struct{}, max(1, parallelForwards))

	retry := func() {
		select {
		case retryC <- struct{}{}:
		case <-ctx.Done():
		default:
		}
	}

	retry()

	// rad is read before each attempt and, for an origin, at each result.
	var rad uint8

	skip := skippeers.NewList(0)
	defer skip.Close()

	overdraftWaits := 0

	// An origin whose budget is spent still waits for the pushes in flight:
	// they run on their own timeout and are paid for when their receipt
	// arrives, so dropping their result would waste a valid receipt.
	for sentErrorsLeft > 0 || (origin && inflight > 0) {
		select {
		case <-ctx.Done():
			return nil, ErrNoPush
		case <-preemptiveTicker:
			if sentErrorsLeft > 0 {
				retry()
			}
		case <-retryC:
			if sentErrorsLeft <= 0 {
				continue
			}

			// The radius can change between two attempts of one push.
			if rad, err = ps.radius(); err != nil {
				return nil, fmt.Errorf("pushsync: storage radius: %w", err)
			}

			// Origin peers should not store the chunk initially so that the chunk is always forwarded into the network.
			// If no peer can be found from an origin peer, the origin peer may store the chunk.
			// Non-origin peers store the chunk if the chunk is within depth.
			// For non-origin peers, if the chunk is not within depth, they may store the chunk if they are the closest peer to the chunk.
			fullSkip := append(skip.ChunkPeers(idAddress), ps.errSkip.ChunkPeers(idAddress)...)

			var (
				peer swarm.Address
				err  error
			)
			if origin {
				peer, err = op.next(rad, fullSkip)
			} else {
				peer, err = ps.closestPeer(ch.Address(), origin, fullSkip)
			}

			// ErrWantSelf on a forwarder can mean closer peers exist but are
			// overdraft-skipped; wait for refresh before falling back to self.
			// With pushsync-wait-on-overdraft on, a want self waits only
			// while no push is in flight, at most maxOverdraftWaits times
			// per delivery (#986); off, it waits as Bee v2.8.5 does.
			wantSelf := errors.Is(err, topology.ErrWantSelf)
			boundedOut := wantSelf && ps.waitOnOverdraft && (inflight > 0 || overdraftWaits >= maxOverdraftWaits)
			if !boundedOut && (errors.Is(err, topology.ErrNotFound) || wantSelf) {
				if skip.PruneExpiresAfter(idAddress, overDraftRefresh) > 0 {
					if wantSelf {
						overdraftWaits++
						ps.metrics.WantSelfOverdraftWait.Inc()
					}
					ps.metrics.OverdraftRefresh.Inc()
					if ps.overDraftRefreshLimiter.Allow() {
						ps.logger.Debug("sleeping to refresh overdraft balance")
					}

					select {
					case <-time.After(overDraftRefresh):
						retry()
						continue
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			}

			if errors.Is(err, topology.ErrNotFound) {
				if inflight == 0 {
					if ps.fullNode {
						// prefer a shallow peer over self-store when one exists
						if shallowReceiptResult != nil {
							return shallowReceiptResult, ErrShallowReceipt
						}
						// An origin stores the chunk itself only within its AOR;
						// outside of it the chunk would be as good as lost.
						if !origin || swarm.Proximity(ps.address.Bytes(), ch.Address().Bytes()) >= rad {
							return nil, topology.ErrWantSelf
						}
						// Peers were tried and none of them took the chunk,
						// or they are all skipped for now: retrying right away
						// cannot succeed, unlike the case of a node that has
						// no peers at all.
						if len(fullSkip) > 0 {
							ps.metrics.OriginNoPeersLeft.Inc()
							return nil, ErrOutOfDepthStoring
						}
					}
					if shallowReceiptResult != nil {
						return shallowReceiptResult, ErrShallowReceipt
					}
					ps.logger.Debug("no peers left", "chunk_address", ch.Address(), "error", err)
					return nil, err
				}
				continue // there is still an inflight request, wait for it's result
			}

			if err != nil {
				if inflight == 0 {
					// Closer peers skipped for overdraft also end in want
					// self (#979): reached only when the bounded wait of
					// pushsync-wait-on-overdraft is used up. The skip list
					// is dropped on return, so pruning it here changes
					// nothing else.
					if errors.Is(err, topology.ErrWantSelf) && skip.PruneExpiresAfter(idAddress, overDraftRefresh) > 0 {
						ps.metrics.WantSelfOverdraft.Inc()
					}
					return nil, err
				}
				// inflight request in progress, wait for it's result
				ps.logger.Debug("next peer", "chunk_address", ch.Address(), "error", err)
				continue
			}

			// since we can reach into the neighborhood of the chunk
			// act as the multiplexer and push the chunk in parallel to multiple peers
			if swarm.Proximity(peer.Bytes(), ch.Address().Bytes()) >= rad {
				for ; parallelForwards > 0; parallelForwards-- {
					retry()
					sentErrorsLeft++
				}
			}

			action, err := ps.prepareCredit(ctx, peer, ch, origin)
			if err != nil {
				retry()
				skip.Add(idAddress, peer, overDraftRefresh)
				continue
			}
			skip.Forever(idAddress, peer)

			ps.metrics.TotalSendAttempts.Inc()
			inflight++

			if inflightKey != "" {
				ps.inflightChunks.inc(inflightKey)
			}

			safe.Go(ps.logger, "pushsync-push", func() {
				if inflightKey != "" {
					defer ps.inflightChunks.del(inflightKey)
				}
				ps.push(ctx, resultChan, peer, ch, action)
			})

		case result := <-resultChan:
			inflight--

			ps.measurePushPeer(result.pushTime, result.err)

			// The receipt is checked and recorded at the same radius.
			if origin {
				if rad, err = ps.radius(); err != nil {
					return nil, fmt.Errorf("pushsync: storage radius: %w", err)
				}
			}

			if result.err == nil {

				if !origin { // forwarder nodes do not need to check the receipt
					return result.receipt, nil
				}

				// Cache the best (highest-PO) shallow receipt and exhaust the
				// budget; surface ErrShallowReceipt only when nothing better lands.
				switch po, err := ps.checkReceipt(result.receipt, result.peer, rad); {
				case err == nil:
					op.record(rad, result.peer, nil)
					return result.receipt, nil
				case errors.Is(err, ErrShallowReceipt):
					if shallowReceiptResult == nil || po > shallowReceiptPO {
						shallowReceiptResult = result.receipt
						shallowReceiptPO = po
					}
					fallthrough
				default:
					result.err = err
				}
			}

			// A shallow receipt starts a pause of the first hop. An error
			// does too, or only removes its valid record.
			if origin {
				op.record(rad, result.peer, result.err)
			}

			ps.metrics.TotalFailedSendAttempts.Inc()
			ps.logger.Debug("could not push to peer", "chunk_address", ch.Address(), "id_address", idAddress, "peer_address", result.peer, "error", result.err)

			sentErrorsLeft--
			ps.errSkip.Add(idAddress, result.peer, skiplistDur)

			retry()
		}
	}

	if shallowReceiptResult != nil {
		return shallowReceiptResult, ErrShallowReceipt
	}
	return nil, ErrNoPush
}

func (ps *PushSync) closestPeer(chunkAddress swarm.Address, origin bool, skipList []swarm.Address) (swarm.Address, error) {
	includeSelf := ps.fullNode && !origin

	if ps.widenOnWantSelf {
		return ps.closestPeerReachable(chunkAddress, includeSelf, skipList)
	}

	// With self included, ErrWantSelf only says that no peer passing the
	// filter is closer than this node. A closer peer that is merely unhealthy
	// or unreachable is still a better destination than this node, so the
	// search is widened in that case as well (Bee v2.8.5).
	widen := func(err error) bool {
		return errors.Is(err, topology.ErrNotFound) || errors.Is(err, topology.ErrWantSelf)
	}

	peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true, Healthy: true}, skipList...)
	if widen(err) {
		wantSelf := errors.Is(err, topology.ErrWantSelf)
		peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true}, skipList...)
		if widen(err) {
			peer, err = ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{}, skipList...)
		}
		if wantSelf && err == nil {
			ps.metrics.WantSelfWidened.Inc()
		}
		return peer, err
	}

	return peer, err
}

// closestPeerReachable is closestPeer with pushsync-widen-on-want-self on
// (#979): when no healthy peer is closer than this node, it tries a closer
// reachable peer that is not healthy, and never an unreachable one, unlike
// Bee v2.8.5. A peer that is not publicly reachable and runs Bee v2.8.3 or
// an older wasp may leave itself out of its own search and send the chunk
// back, a forwarding cycle. When no peer passes the healthy filter at all,
// the search widens as in Bee v2.8.3.
func (ps *PushSync) closestPeerReachable(chunkAddress swarm.Address, includeSelf bool, skipList []swarm.Address) (swarm.Address, error) {
	peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true, Healthy: true}, skipList...)
	if errors.Is(err, topology.ErrNotFound) {
		peer, err := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true}, skipList...)
		if errors.Is(err, topology.ErrNotFound) {
			return ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{}, skipList...)
		}
		return peer, err
	}

	if errors.Is(err, topology.ErrWantSelf) {
		wider, werr := ps.topologyDriver.ClosestPeer(chunkAddress, includeSelf, topology.Select{Reachable: true}, skipList...)
		switch {
		case werr == nil:
			ps.metrics.WantSelfWidened.Inc()
			return wider, nil
		case errors.Is(werr, topology.ErrNotFound):
			// peers left between the two searches; this node is still
			// the closest candidate
			return swarm.Address{}, err
		default:
			return wider, werr
		}
	}

	return peer, err
}

func (ps *PushSync) push(parentCtx context.Context, resultChan chan<- receiptResult, peer swarm.Address, ch swarm.Chunk, action accounting.Action) {
	// here we use a background timeout context because we do not want another push attempt to cancel this one
	ctx, cancel := context.WithTimeout(context.Background(), defaultTTL)
	defer cancel()

	var (
		err     error
		receipt *pb.Receipt
	)

	now := time.Now()

	spanInner, _, _ := ps.tracer.FollowSpanFromContext(context.WithoutCancel(parentCtx), "push-chunk-async", ps.logger, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("swarm.chunk.address", ch.Address().String()),
	))

	defer func() {
		if err != nil {
			tracing.RecordError(spanInner, err)
		} else {
			spanInner.SetAttributes(attribute.Bool("swarm.operation.success", true))
		}
		spanInner.End()
		select {
		case resultChan <- receiptResult{pushTime: now, peer: peer, err: err, receipt: receipt}:
		case <-parentCtx.Done():
		}
	}()

	defer action.Cleanup()

	spanInner.SetAttributes(attribute.String("swarm.peer.address", peer.String()))

	receipt, err = ps.pushChunkToPeer(tracing.WithContext(ctx, spanInner.SpanContext()), peer, ch)
	if err != nil {
		return
	}

	ps.metrics.TotalSent.Inc()

	err = action.Apply()
}

// checkReceipt validates the receipt and returns the storer-to-chunk PO so
// callers can rank shallow receipts; PO is zero on signature errors. Strict
// po >= r: a chunk is not synced until it lands within the AOR.
func (ps *PushSync) checkReceipt(receipt *pb.Receipt, firstHop swarm.Address, r uint8) (uint8, error) {
	addr := swarm.NewAddress(receipt.Address)

	publicKey, err := crypto.Recover(receipt.Signature, addr.Bytes())
	if err != nil {
		return 0, fmt.Errorf("pushsync: receipt recover: %w", err)
	}

	peer, err := crypto.NewOverlayAddress(*publicKey, ps.networkID, receipt.Nonce)
	if err != nil {
		return 0, fmt.Errorf("pushsync: receipt storer address: %w", err)
	}

	po := swarm.Proximity(addr.Bytes(), peer.Bytes())

	if po < r || uint32(po) < receipt.StorageRadius {
		ps.metrics.ShallowReceiptDepth.WithLabelValues(strconv.Itoa(int(po))).Inc()
		ps.metrics.ShallowReceipt.Inc()
		ps.logger.Debug("shallow receipt", "chunk_address", addr, "peer_address", peer, "proximity_order", po, "peer_radius", receipt.StorageRadius, "self_radius", r, "first_hop", firstHop)
		return po, ErrShallowReceipt
	}

	ps.metrics.ReceiptDepth.WithLabelValues(strconv.Itoa(int(po))).Inc()
	ps.logger.Debug("chunk pushed", "chunk_address", addr, "peer_address", peer, "proximity_order", po, "first_hop", firstHop)

	return po, nil
}

func (ps *PushSync) pushChunkToPeer(ctx context.Context, peer swarm.Address, ch swarm.Chunk) (receipt *pb.Receipt, err error) {
	streamer, err := ps.streamer.NewStream(ctx, peer, nil, protocolName, protocolVersion, streamName)
	if err != nil {
		return nil, fmt.Errorf("new stream for peer %s: %w", peer.String(), err)
	}

	defer func() {
		if err != nil {
			_ = streamer.Reset()
		} else {
			_ = streamer.FullClose()
		}
	}()

	w, r := protobuf.NewWriterAndReader(streamer)
	stamp, err := ch.Stamp().MarshalBinary()
	if err != nil {
		return nil, err
	}
	err = w.WriteMsgWithContext(ctx, &pb.Delivery{
		Address: ch.Address().Bytes(),
		Data:    ch.Data(),
		Stamp:   stamp,
	})
	if err != nil {
		return nil, err
	}

	// if the chunk has a tag, then it's from a local deferred upload
	if ch.TagID() != 0 {
		err = ps.store.Report(ctx, ch, storage.ChunkSent)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			err = fmt.Errorf("tag %d increment: %w", ch.TagID(), err)
			return
		}
	}

	var rec pb.Receipt
	if err = r.ReadMsgWithContext(ctx, &rec); err != nil {
		return nil, err
	}
	if rec.Err != "" {
		return nil, p2p.NewChunkDeliveryError(rec.Err)
	}

	if !ch.Address().Equal(swarm.NewAddress(rec.Address)) {
		return nil, fmt.Errorf("invalid receipt. chunk %s, peer %s", ch.Address(), peer)
	}

	return &rec, nil
}

func (ps *PushSync) prepareCredit(ctx context.Context, peer swarm.Address, ch swarm.Chunk, origin bool) (accounting.Action, error) {
	creditAction, err := ps.accounting.PrepareCredit(ctx, peer, ps.pricer.PeerPrice(peer, ch.Address()), origin)
	if err != nil {
		return nil, err
	}

	return creditAction, nil
}

func (ps *PushSync) measurePushPeer(t time.Time, err error) {
	var status string
	if err != nil {
		status = "failure"
	} else {
		status = "success"
	}
	ps.metrics.PushToPeerTime.WithLabelValues(status).Observe(time.Since(t).Seconds())
}

func (ps *PushSync) validStampWrapper(f postage.ValidStampFn) postage.ValidStampFn {
	return func(c swarm.Chunk) (swarm.Chunk, error) {
		t := time.Now()
		chunk, err := f(c)
		if err != nil {
			ps.metrics.InvalidStampErrors.Inc()
			ps.metrics.StampValidationTime.WithLabelValues("failure").Observe(time.Since(t).Seconds())
		} else {
			ps.metrics.StampValidationTime.WithLabelValues("success").Observe(time.Since(t).Seconds())
		}
		return chunk, err
	}
}

func (s *PushSync) Close() error {
	return s.errSkip.Close()
}

// inflight counts, per key, the holders of a chunk being forwarded: the
// handler that received it and each push it spawned. Pushes run on their own
// timeout and can outlive the handler, so the key is released only when the
// last holder is done.
type inflight struct {
	mu  sync.Mutex
	cur map[string]int
}

func newInflight() *inflight {
	return &inflight{
		cur: make(map[string]int),
	}
}

// add takes the key if it is free and reports whether it was already held.
func (s *inflight) add(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur[id] > 0 {
		return true
	}
	s.cur[id] = 1
	return false
}

// inc adds a holder to a key that the caller already holds.
func (s *inflight) inc(id string) {
	s.mu.Lock()
	s.cur[id]++
	s.mu.Unlock()
}

// del releases one holder and removes the key when none is left.
func (s *inflight) del(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur[id] <= 1 {
		delete(s.cur, id)
		return
	}
	s.cur[id]--
}
