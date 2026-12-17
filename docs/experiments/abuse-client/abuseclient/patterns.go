// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// pushPeer is what a pattern needs from an identity.
type pushPeer interface {
	push(ctx context.Context, ch swarm.Chunk) (*pb.Receipt, error)
	targetOverlay() swarm.Address
	pushBudget() *budget
}

func (id *identity) targetOverlay() swarm.Address { return id.target }
func (id *identity) pushBudget() *budget          { return id.budget }

type outcome int

const (
	outSkipped outcome = iota
	outStreamError
	outErrorReceipt
	outReceipt
)

// pushOnce sends one push within the peer's budget and records it in st,
// when st is not nil. A receipt whose signature does not verify is
// recorded as an error receipt.
func pushOnce(ctx context.Context, p pushPeer, ch swarm.Chunk, networkID uint64, originRadius uint8, st *pushStats) (*pb.Receipt, receiptCheck, outcome) {
	pr := price(p.targetOverlay(), ch.Address())
	if !p.pushBudget().reserve(pr) {
		if st != nil {
			st.skipBudget()
		}
		return nil, receiptCheck{}, outSkipped
	}
	start := time.Now()
	rec, err := p.push(ctx, ch)
	d := time.Since(start)
	debited := err == nil && rec.Err == ""
	p.pushBudget().release(pr, debited)

	var (
		chk     receiptCheck
		errText string
		out     = outReceipt
	)
	switch {
	case err != nil:
		out = outStreamError
	case rec.Err != "":
		errText, out = rec.Err, outErrorReceipt
	default:
		var cerr error
		if chk, cerr = checkReceipt(rec, networkID, originRadius); cerr != nil {
			errText, out = "unverifiable receipt", outErrorReceipt
		}
	}
	if st != nil {
		st.record(d, errText, err, chk.Shallow)
	}
	return rec, chk, out
}

// waitPush pushes until the push is not held back by the budget, or ctx is
// done. It is used outside the timed part only.
func waitPush(ctx context.Context, p pushPeer, ch swarm.Chunk, networkID uint64) (*pb.Receipt, receiptCheck, outcome) {
	for {
		rec, chk, out := pushOnce(ctx, p, ch, networkID, 0, nil)
		if out != outSkipped {
			return rec, chk, out
		}
		select {
		case <-ctx.Done():
			return nil, receiptCheck{}, outSkipped
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// heldChunk is a chunk the target has stored and receipted.
type heldChunk struct {
	ch    swarm.Chunk
	first *pb.Receipt
}

// setupHeld pushes each chunk once and keeps those the target itself
// receipted inside its own radius, so that later pushes are repeats of
// held chunks.
func setupHeld(ctx context.Context, peers []pushPeer, chunks []swarm.Chunk, networkID uint64) ([]heldChunk, int) {
	var (
		held    []heldChunk
		dropped int
	)
	for i, ch := range chunks {
		p := peers[i%len(peers)]
		rec, chk, out := waitPush(ctx, p, ch, networkID)
		if out == outReceipt && chk.Signer.Equal(p.targetOverlay()) && !chk.Shallow {
			held = append(held, heldChunk{ch: ch, first: rec})
		} else {
			dropped++
		}
	}
	return held, dropped
}

func sameReceipt(a, b *pb.Receipt) bool {
	return bytes.Equal(a.Address, b.Address) && bytes.Equal(a.Signature, b.Signature) &&
		bytes.Equal(a.Nonce, b.Nonce) && a.StorageRadius == b.StorageRadius && a.Err == b.Err
}

// repeatHeldOp returns the operation of pattern (a): push held chunk i in
// turn, from identity i in turn, and compare the receipt with the first.
func repeatHeldOp(ctx context.Context, peers []pushPeer, held []heldChunk, networkID uint64, st *pushStats) func(i int) {
	return func(i int) {
		h := held[i%len(held)]
		rec, _, out := pushOnce(ctx, peers[i%len(peers)], h.ch, networkID, 0, st)
		if out == outReceipt {
			st.compare(sameReceipt(rec, h.first))
		}
	}
}

// originReport is what pattern (b) adds to the push counts.
type originReport struct {
	Chunks           int            `json:"chunks"`
	Deep             int            `json:"chunks_deep_receipt"`
	BudgetSpent      int            `json:"chunks_budget_spent"`
	Unfinished       int            `json:"chunks_unfinished"`
	SkippedNoChunk   int            `json:"skipped_no_chunk_ready"`
	PushesPerChunk   percentiles    `json:"pushes_per_chunk"`
	SignedByTarget   int            `json:"receipts_signed_by_target"`
	SignedByOthers   int            `json:"receipts_signed_by_others"`
	ReceiptSignerPOs map[string]int `json:"receipt_signer_po"`
}

// strictOrigin is the state of pattern (b): each chunk is pushed until it
// gets a receipt that passes Bee v2.8.4's check, or until it has used its
// retries.
type strictOrigin struct {
	peers        []pushPeer
	chunks       []swarm.Chunk
	networkID    uint64
	originRadius uint8
	retries      int
	st           *pushStats
	finished     context.CancelFunc

	ready chan int

	mu       sync.Mutex
	pushes   []int
	finals   []float64
	rep      originReport
	finishes int
}

func newStrictOrigin(peers []pushPeer, chunks []swarm.Chunk, cfg config, st *pushStats, finished context.CancelFunc) *strictOrigin {
	s := &strictOrigin{
		peers:        peers,
		chunks:       chunks,
		networkID:    cfg.NetworkID,
		originRadius: cfg.OriginRadius,
		retries:      cfg.Retries,
		st:           st,
		finished:     finished,
		ready:        make(chan int, len(chunks)),
		pushes:       make([]int, len(chunks)),
		rep:          originReport{Chunks: len(chunks), ReceiptSignerPOs: make(map[string]int)},
	}
	for i := range chunks {
		s.ready <- i
	}
	return s
}

// op is the operation of pattern (b).
func (s *strictOrigin) op(ctx context.Context) func(i int) {
	return func(i int) {
		var c int
		select {
		case c = <-s.ready:
		default:
			s.mu.Lock()
			s.rep.SkippedNoChunk++
			s.mu.Unlock()
			return
		}
		p := s.peers[i%len(s.peers)]
		_, chk, out := pushOnce(ctx, p, s.chunks[c], s.networkID, s.originRadius, s.st)
		if out == outSkipped {
			s.ready <- c
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()
		s.pushes[c]++
		if out == outReceipt {
			if chk.Signer.Equal(p.targetOverlay()) {
				s.rep.SignedByTarget++
			} else {
				s.rep.SignedByOthers++
			}
			s.rep.ReceiptSignerPOs[strconv.Itoa(int(chk.PO))]++
		}
		switch {
		case out == outReceipt && !chk.Shallow:
			s.rep.Deep++
		case s.pushes[c] >= s.retries:
			s.rep.BudgetSpent++
		default:
			s.ready <- c
			return
		}
		s.finals = append(s.finals, float64(s.pushes[c]))
		s.finishes++
		if s.finishes == len(s.chunks) {
			s.finished()
		}
	}
}

func (s *strictOrigin) report() originReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rep
	r.Unfinished = r.Chunks - s.finishes
	r.PushesPerChunk = percentilesOf(s.finals)
	return r
}
