// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package joinearly holds the compiled-in values of the join-early lane
// (wasp #1001): the address and ABI of the new mainnet Redistribution
// contract, the round from which the lane stops, and the decode of the
// contract's Committed event. See docs/experiments/join-early-contract/spec.md.
package joinearly

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

const (
	// MainnetChainID is the only chain with compiled-in lane values.
	MainnetChainID = 100
	// SepoliaChainID: the lane does not apply there, its switch is past.
	SepoliaChainID = 11155111
	// MainnetUntilRound is the first round the lane does not play: from
	// it on, the new contract is the contract of the round (Bee v2.8.4).
	MainnetUntilRound = 329983
	// ABIHash is the sha256 of RedistributionABIv095.
	ABIHash = "89456e5b5276592a1fe12742cf3cb9c6f869dc133f85b0e7513a78202d98abcb"
)

// MainnetAddress is the new mainnet Redistribution contract (ABI v0.9.5).
var MainnetAddress = common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")

// CommittedTopic is the topic of Committed(uint256,bytes32,uint8).
var CommittedTopic = crypto.Keccak256Hash([]byte("Committed(uint256,bytes32,uint8)"))

// RevealedTopic is the topic of
// Revealed(uint256,bytes32,uint256,uint256,bytes32,uint8).
var RevealedTopic = crypto.Keccak256Hash([]byte("Revealed(uint256,bytes32,uint256,uint256,bytes32,uint8)"))

// ErrOverrideOnMainnet refuses a test override on chain 100, so the
// compiled-in mainnet address cannot be replaced by mistake, and on
// Sepolia, where the lane does not apply.
var ErrOverrideOnMainnet = errors.New("redistribution-join-early-contract-address and redistribution-join-early-until-round are for test chains and are refused on chains 100 and 11155111")

// ParseAddress parses the address override; empty is unset.
func ParseAddress(raw string) (common.Address, error) {
	if raw == "" {
		return common.Address{}, nil
	}
	if !common.IsHexAddress(raw) {
		return common.Address{}, fmt.Errorf("redistribution-join-early-contract-address %q is not an address", raw)
	}
	return common.HexToAddress(raw), nil
}

// Options are the operator's settings.
type Options struct {
	Enabled          bool
	WatchBlocks      uint64
	PrecedenceRounds uint64
	// OverrideAddress and OverrideUntilRound are the test overrides; zero
	// is unset.
	OverrideAddress    common.Address
	OverrideUntilRound uint64
}

// Defaults of the settings.
const (
	DefaultWatchBlocks      = 20
	DefaultPrecedenceRounds = 4
	MaxPrecedenceRounds     = 64
)

// Lane is where the lane plays on a chain.
type Lane struct {
	Address    common.Address
	UntilRound uint64
}

// Validate checks the settings that do not depend on the chain.
func (o Options) Validate() error {
	if o.WatchBlocks == 0 {
		return errors.New("redistribution-join-early-watch-blocks must be at least 1")
	}
	if o.PrecedenceRounds > MaxPrecedenceRounds {
		return fmt.Errorf("redistribution-join-early-precedence-rounds must be at most %d", MaxPrecedenceRounds)
	}
	if (o.OverrideAddress == common.Address{}) != (o.OverrideUntilRound == 0) {
		return errors.New("redistribution-join-early-contract-address and redistribution-join-early-until-round must be set together")
	}
	return nil
}

// ForChain returns the lane for a chain: the compiled-in values on chain
// 100, the overrides on a test chain when both are set. ok is false when
// the lane has nothing to play on the chain. An override on chain 100 or
// on Sepolia is an error.
func (o Options) ForChain(chainID int64) (lane Lane, ok bool, err error) {
	overridden := o.OverrideAddress != (common.Address{})
	if chainID == MainnetChainID || chainID == SepoliaChainID {
		if overridden || o.OverrideUntilRound != 0 {
			return Lane{}, false, ErrOverrideOnMainnet
		}
		if chainID == SepoliaChainID {
			return Lane{}, false, nil
		}
		return Lane{Address: MainnetAddress, UntilRound: MainnetUntilRound}, true, nil
	}
	if overridden && o.OverrideUntilRound != 0 {
		return Lane{Address: o.OverrideAddress, UntilRound: o.OverrideUntilRound}, true, nil
	}
	return Lane{}, false, nil
}

// WatchBlocksFor caps the watch block for a round length at L/4 - 5 (33 at
// 152): a commit seen at the watch block W counts 2 blocks deep, at W + 2,
// and the lane's own commit, mined at W + 3 at the earliest, must still be
// mined by L/4 - 2, the last block before PhaseLastBlock(). capped reports
// a cap.
func (o Options) WatchBlocksFor(roundLength uint64) (watch uint64, capped bool) {
	limit := uint64(1)
	if roundLength/4 > 6 {
		limit = roundLength/4 - 5
	}
	if o.WatchBlocks > limit {
		return limit, true
	}
	return o.WatchBlocks, false
}

// MustParseABI parses RedistributionABIv095.
func MustParseABI() abi.ABI {
	a, err := abi.JSON(strings.NewReader(RedistributionABIv095))
	if err != nil {
		panic(err)
	}
	return a
}

// CommitEvent is one decoded Committed event.
type CommitEvent struct {
	Round   uint64
	Overlay common.Hash
	Height  uint8
	Block   uint64
}

// ErrNotCommitted: the log is not a Committed event.
var ErrNotCommitted = errors.New("not a Committed event")

// DecodeCommitted decodes a Committed log. Its fields are not indexed, so
// they are all in the data: roundNumber, overlay, height.
func DecodeCommitted(l types.Log) (CommitEvent, error) {
	if len(l.Topics) == 0 || l.Topics[0] != CommittedTopic {
		return CommitEvent{}, ErrNotCommitted
	}
	if len(l.Data) != 96 {
		return CommitEvent{}, fmt.Errorf("committed event: %d bytes of data, want 96", len(l.Data))
	}
	round := new(big.Int).SetBytes(l.Data[0:32])
	if !round.IsUint64() {
		return CommitEvent{}, fmt.Errorf("committed event: round %s out of range", round)
	}
	height := new(big.Int).SetBytes(l.Data[64:96])
	if !height.IsUint64() || height.Uint64() > 255 {
		return CommitEvent{}, fmt.Errorf("committed event: height %s out of range", height)
	}
	return CommitEvent{
		Round:   round.Uint64(),
		Overlay: common.BytesToHash(l.Data[32:64]),
		Height:  uint8(height.Uint64()),
		Block:   l.BlockNumber,
	}, nil
}

// ErrNotRevealed: the log is not a Revealed event.
var ErrNotRevealed = errors.New("not a Revealed event")

// DecodeRevealed decodes the round and overlay of a Revealed log. Its
// fields are not indexed: roundNumber, overlay, stake, stakeDensity,
// reserveCommitment, depth.
func DecodeRevealed(l types.Log) (CommitEvent, error) {
	if len(l.Topics) == 0 || l.Topics[0] != RevealedTopic {
		return CommitEvent{}, ErrNotRevealed
	}
	if len(l.Data) != 192 {
		return CommitEvent{}, fmt.Errorf("revealed event: %d bytes of data, want 192", len(l.Data))
	}
	round := new(big.Int).SetBytes(l.Data[0:32])
	if !round.IsUint64() {
		return CommitEvent{}, fmt.Errorf("revealed event: round %s out of range", round)
	}
	return CommitEvent{Round: round.Uint64(), Overlay: common.BytesToHash(l.Data[32:64]), Block: l.BlockNumber}, nil
}
