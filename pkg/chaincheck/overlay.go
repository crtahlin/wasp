// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"sync"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
)

// Caller runs an eth_call.
type Caller interface {
	CallContract(ctx context.Context, call ethereum.CallMsg, blockNumber *big.Int) ([]byte, error)
}

// OverlayOutcome is the result of one overlay read.
type OverlayOutcome int

const (
	// OverlayAgrees: the staked overlay is the node's.
	OverlayAgrees OverlayOutcome = iota + 1
	// OverlayNotStaked: the contract holds no overlay for the owner.
	OverlayNotStaked
	// OverlayDisagrees: the staked overlay is another one.
	OverlayDisagrees
	// OverlayNotRead: the read failed.
	OverlayNotRead
)

// OverlayCheck is check 7 (spec section 12): for a staked node, the overlay
// Staking.overlayOfAddress(owner) holds must be the one the node computes
// from its network ID. The Staking contract has no network-ID getter, so
// this is the only link between the node's network ID and the contract. A
// disagreement makes the node not play: no new commit and no claim, while
// an owed reveal is still sent. A read that fails keeps play going, as
// before the check.
//
// The overlay is read at start, after the start-up overlay update, and
// again at the next MayPlay after Invalidate, which the node calls after
// each stake change it sends.
type OverlayCheck struct {
	caller   Caller
	staking  common.Address
	abi      abi.ABI
	owner    common.Address
	overlay  []byte
	logger   log.Logger
	failures *Failures

	mu      sync.Mutex
	stale   bool
	mayPlay bool
	// gen counts Invalidate calls; a read clears stale only when no
	// Invalidate came while it was in flight
	gen uint64
}

// NewOverlayCheck returns a check that lets the node play until it has
// read a disagreeing overlay.
func NewOverlayCheck(caller Caller, staking common.Address, stakingABI abi.ABI, owner common.Address, overlay []byte, logger log.Logger, failures *Failures) *OverlayCheck {
	if logger == nil {
		logger = log.Noop
	}
	return &OverlayCheck{
		caller:   caller,
		staking:  staking,
		abi:      stakingABI,
		owner:    owner,
		overlay:  append([]byte(nil), overlay...),
		logger:   logger,
		failures: failures,
		mayPlay:  true,
	}
}

// Check reads the staked overlay now.
func (c *OverlayCheck) Check(ctx context.Context) OverlayOutcome {
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	got, err := c.read(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	// A stake change sent while the read was in flight may not be in its
	// answer, and a read that failed says nothing: in both cases the next
	// MayPlay reads again.
	if c.gen == gen && err == nil {
		c.stale = false
	}
	switch {
	case err != nil:
		// The last answer stands until a read answers: before any
		// disagreement that means play, as before this check.
		c.logger.Error(err, "chain check could not be read; the last answer stands, and the overlay is read again at the next play", "check", Overlay)
		return OverlayNotRead
	case got == (common.Hash{}):
		c.mayPlay = true
		return OverlayNotStaked
	case bytes.Equal(got.Bytes(), c.overlay):
		c.mayPlay = true
		return OverlayAgrees
	default:
		c.mayPlay = false
		c.failures.Fail(Overlay)
		c.logger.Error(nil, "the overlay staked in the staking contract is not this node's; not playing (an owed reveal is still sent). The network ID, the overlay nonce or the key differ from what was staked; change the staked overlay or restore the node's identity",
			"check", Overlay, "staked_overlay", got, "node_overlay", common.BytesToHash(c.overlay))
		return OverlayDisagrees
	}
}

// Invalidate makes the next MayPlay read the overlay again.
func (c *OverlayCheck) Invalidate() {
	c.mu.Lock()
	c.stale = true
	c.gen++
	c.mu.Unlock()
}

// MayPlay reports whether the node may send a new commit or a claim. After
// Invalidate it reads the overlay first.
func (c *OverlayCheck) MayPlay(ctx context.Context) bool {
	c.mu.Lock()
	stale := c.stale
	c.mu.Unlock()
	if stale {
		c.Check(ctx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mayPlay
}

func (c *OverlayCheck) read(ctx context.Context) (common.Hash, error) {
	data, err := c.abi.Pack("overlayOfAddress", c.owner)
	if err != nil {
		return common.Hash{}, err
	}
	res, err := c.caller.CallContract(ctx, ethereum.CallMsg{To: &c.staking, Data: data}, nil)
	if err != nil {
		return common.Hash{}, fmt.Errorf("Staking.overlayOfAddress(): %w", err)
	}
	out, err := c.abi.Unpack("overlayOfAddress", res)
	if err != nil {
		return common.Hash{}, fmt.Errorf("Staking.overlayOfAddress(): %w", err)
	}
	if len(out) != 1 {
		return common.Hash{}, fmt.Errorf("Staking.overlayOfAddress(): unexpected result %v", out)
	}
	v, ok := out[0].([32]byte)
	if !ok {
		return common.Hash{}, fmt.Errorf("Staking.overlayOfAddress(): unexpected result %v", out[0])
	}
	return common.Hash(v), nil
}
