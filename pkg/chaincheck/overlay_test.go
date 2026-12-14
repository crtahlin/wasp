// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck_test

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/log"
)

// stakedOverlay answers Staking.overlayOfAddress().
type stakedOverlay struct {
	mu      sync.Mutex
	overlay [32]byte
	err     error
	reads   int
}

func (s *stakedOverlay) set(o [32]byte, err error) {
	s.mu.Lock()
	s.overlay, s.err = o, err
	s.mu.Unlock()
}

func (s *stakedOverlay) CallContract(_ context.Context, call ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	if *call.To != addrST {
		return nil, errors.New("wrong contract")
	}
	return abis.Staking.Methods["overlayOfAddress"].Outputs.Pack(s.overlay)
}

// Check 7: a staked overlay that is not the node's stops play and is
// counted; the node's own overlay, no stake, and a failed read let it
// play. The overlay is read again only after Invalidate.
func TestOverlayCheck(t *testing.T) {
	t.Parallel()

	mine := common.HexToHash("0xabc")
	other := common.HexToHash("0xdef")
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		staked  [32]byte
		err     error
		outcome chaincheck.OverlayOutcome
		play    bool
	}{
		{"agrees", mine, nil, chaincheck.OverlayAgrees, true},
		{"not staked", [32]byte{}, nil, chaincheck.OverlayNotStaked, true},
		{"disagrees", other, nil, chaincheck.OverlayDisagrees, false},
		{"read fails", [32]byte{}, errors.New("timeout"), chaincheck.OverlayNotRead, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &stakedOverlay{}
			s.set(tc.staked, tc.err)
			f := chaincheck.NewFailures()
			c := chaincheck.NewOverlayCheck(s, addrST, abis.Staking, common.HexToAddress("0x77"), mine.Bytes(), log.Noop, f)
			if got := c.Check(ctx); got != tc.outcome {
				t.Fatalf("outcome %v, want %v", got, tc.outcome)
			}
			if got := c.MayPlay(ctx); got != tc.play {
				t.Fatalf("may play %v, want %v", got, tc.play)
			}
			want := 0.0
			if tc.outcome == chaincheck.OverlayDisagrees {
				want = 1
			}
			if got := f.Count(chaincheck.Overlay); got != want {
				t.Fatalf("failures{check=overlay} = %v, want %v", got, want)
			}
		})
	}

	t.Run("invalidate", func(t *testing.T) {
		t.Parallel()
		s := &stakedOverlay{}
		s.set(mine, nil)
		c := chaincheck.NewOverlayCheck(s, addrST, abis.Staking, common.HexToAddress("0x77"), mine.Bytes(), log.Noop, nil)
		c.Check(ctx)
		s.set(other, nil) // the stake changed elsewhere
		if !c.MayPlay(ctx) || s.reads != 1 {
			t.Fatalf("read again without Invalidate (%d reads)", s.reads)
		}
		c.Invalidate()
		if c.MayPlay(ctx) {
			t.Fatal("plays on a changed overlay after Invalidate")
		}
		if c.MayPlay(ctx); s.reads != 2 {
			t.Fatalf("%d reads, want 2: read once after Invalidate", s.reads)
		}
		s.set(mine, nil)
		c.Invalidate()
		if !c.MayPlay(ctx) {
			t.Fatal("does not play after the overlay was changed back")
		}
	})
}

// heldOverlay holds each read until released, so a test can act while a
// read is in flight.
type heldOverlay struct {
	stakedOverlay
	started chan struct{}
	release chan struct{}
}

func (h *heldOverlay) CallContract(ctx context.Context, call ethereum.CallMsg, n *big.Int) ([]byte, error) {
	// the answer is read first: it is what the chain said when the read
	// was made
	res, err := h.stakedOverlay.CallContract(ctx, call, n)
	h.started <- struct{}{}
	<-h.release
	return res, err
}

// An Invalidate that comes while a read is in flight is not lost: that
// read's answer may predate the stake change, so the next MayPlay reads
// again.
func TestOverlayInvalidateDuringRead(t *testing.T) {
	t.Parallel()

	mine := common.HexToHash("0xabc")
	h := &heldOverlay{started: make(chan struct{}, 2), release: make(chan struct{}, 2)}
	h.set(mine, nil)
	c := chaincheck.NewOverlayCheck(h, addrST, abis.Staking, common.HexToAddress("0x77"), mine.Bytes(), log.Noop, nil)
	ctx := context.Background()

	done := make(chan chaincheck.OverlayOutcome)
	go func() { done <- c.Check(ctx) }()
	<-h.started
	c.Invalidate() // a stake change lands while the read is in flight
	h.set(common.HexToHash("0xdef"), nil)
	h.release <- struct{}{}
	if got := <-done; got != chaincheck.OverlayAgrees {
		t.Fatalf("the in-flight read answered %v", got)
	}

	h.release <- struct{}{} // let the next read through
	if c.MayPlay(ctx) {
		t.Fatal("plays on the changed overlay: the Invalidate during the read was lost")
	}
	if h.reads != 2 {
		t.Fatalf("%d reads, want 2", h.reads)
	}
}

// A read that fails after a stake change keeps the check stale: after a
// disagreement, an Invalidate and a failed read, the next MayPlay reads
// again, and a healthy answer with the node's overlay lets it play.
func TestOverlayFailedReadStaysStale(t *testing.T) {
	t.Parallel()

	mine := common.HexToHash("0xabc")
	ctx := context.Background()
	s := &stakedOverlay{}
	s.set(common.HexToHash("0xdef"), nil)
	c := chaincheck.NewOverlayCheck(s, addrST, abis.Staking, common.HexToAddress("0x77"), mine.Bytes(), log.Noop, nil)
	if c.Check(ctx) != chaincheck.OverlayDisagrees || c.MayPlay(ctx) {
		t.Fatal("plays on a staked overlay that is not its own")
	}

	c.Invalidate() // the operator changes the staked overlay back
	s.set(mine, errors.New("timeout"))
	if c.MayPlay(ctx) {
		t.Fatal("a failed read let the node play after a disagreement")
	}
	s.set(mine, nil) // the endpoint answers again
	if !c.MayPlay(ctx) {
		t.Fatal("does not play on its own overlay: the failed read cleared the staleness")
	}
	if s.reads != 3 {
		t.Fatalf("%d reads, want 3", s.reads)
	}
}
