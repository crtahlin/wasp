// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package joinearly holds the values of the join-early lane (wasp #1001):
// the address and ABI of the new mainnet Redistribution contract and the
// round from which the lane stops, all read from version 1 of the mainnet
// redistribution list in pkg/config (#946), and the decode of the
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
	"github.com/ethersphere/bee/v2/pkg/config"
)

const (
	// MainnetChainID is the only chain with compiled-in lane values.
	MainnetChainID = 100
	// SepoliaChainID: the lane does not apply there, its switch is past.
	SepoliaChainID = 11155111
	// ABIHash is the sha256 of the v0.9.5 Redistribution ABI of
	// go-storage-incentives-abi, the ABI of RedistributionABIv095.
	ABIHash = "89456e5b5276592a1fe12742cf3cb9c6f869dc133f85b0e7513a78202d98abcb"
)

// The lane plays version 1 of the mainnet redistribution list, the one
// contract that list adds (wasp #946).
var (
	mainnetNew = config.Mainnet.RedistributionVersions[1]
	// MainnetAddress is the new mainnet Redistribution contract (ABI v0.9.5).
	MainnetAddress = mainnetNew.Address
	// MainnetUntilRound is the first round the lane does not play: the
	// round from which the main play plays the new contract
	// (MainPlaySwitchRound).
	MainnetUntilRound = MainPlaySwitchRound()
	// RedistributionABIv095 is the new contract's ABI, v0.9.5.
	RedistributionABIv095 = mainnetNew.ABI
)

// legacyMainnetUntilRound is the round the lane stopped at before #946:
// the switch round of Bee v2.8.4 and v2.8.5.
const legacyMainnetUntilRound = 329983

// MainPlaySwitchRound is the first mainnet round in which the main play
// sends to the new contract. The lane plays until that round and no
// longer, so the two never leave a round in which the node plays neither
// contract. With #946 alone the main play keeps version 0 of the list in
// every round, so it never switches by itself, and the lane keeps the end
// round it had before #946, 329983, whatever the list's version 1 round.
// #947, which makes the main play select by round, returns the list's
// switch round here.
func MainPlaySwitchRound() uint64 {
	return legacyMainnetUntilRound
}

// CommittedTopic is the topic of Committed(uint256,bytes32,uint8).
var CommittedTopic = crypto.Keccak256Hash([]byte("Committed(uint256,bytes32,uint8)"))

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

// Defaults of the settings. The watch block has no fixed default: unset
// (0) is the largest valid value for the round length in use, L/4 - 5
// (WatchBlocksFor), because the lane's sample is taken ahead of the
// commit phase and waiting costs the main play nothing.
const (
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
// a cap. An unset watch block (0) is that largest valid value, computed
// for the round length, not a fixed number.
func (o Options) WatchBlocksFor(roundLength uint64) (watch uint64, capped bool) {
	limit := uint64(1)
	if roundLength/4 > 6 {
		limit = roundLength/4 - 5
	}
	if o.WatchBlocks == 0 {
		return limit, false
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
