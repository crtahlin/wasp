// Copyright 2021 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config

import (
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/go-storage-incentives-abi/abi"
	abimain "github.com/ethersphere/go-storage-incentives-abi/abi_main"
	abitest "github.com/ethersphere/go-storage-incentives-abi/abi_test"
)

// testnetRedistributionV095Round is the round at which testnet switches to the
// v0.9.5-rc1 redistribution contract. It starts at block 12315496, expected
// around 2026-12-11 11:50 UTC.
const testnetRedistributionV095Round = 81023

// mainnetRedistributionV095Round is the round at which mainnet switches to the
// v0.9.5 redistribution contract, as in Bee v2.8.4 and v2.8.5. It starts at
// block 50157416. Bee master moved it to round 327969, already past
// (ethersphere/bee#5759, not released); wasp follows when Bee releases it,
// and this constant is the only value that changes then.
const mainnetRedistributionV095Round = 329983

// ContractVersion describes a contract address and ABI that become active
// at the given redistribution round. An entry that changes the round
// length gives FromBlock and RoundLength instead of FromRound: it starts
// a new epoch of the round schedule at that block (wasp #1026).
type ContractVersion struct {
	Address   common.Address
	ABI       string
	FromRound uint64
	// FromBlock, when not 0, is the first block of the entry's epoch;
	// RoundLength is the round length from it.
	FromBlock   uint64
	RoundLength uint64
}

// ErrInvalidContractVersions is returned when a list of contract versions is malformed.
var ErrInvalidContractVersions = errors.New("config: invalid contract versions")

// ValidateContractVersions checks that the list is non-empty, starts at round 0,
// has strictly increasing FromRound values and that every version after the
// first has a non-zero address. A zero address on the first version is allowed
// (unknown chains). An entry with FromBlock starts an epoch (#1026): it
// states a RoundLength, its FromBlock is above the previous one's, and once
// one entry gives FromBlock every later entry does (rule V8), because a
// round number is ambiguous once two epochs can hold it.
func ValidateContractVersions(vs []ContractVersion) error {
	if len(vs) == 0 {
		return fmt.Errorf("%w: empty list", ErrInvalidContractVersions)
	}
	if vs[0].FromRound != 0 || vs[0].FromBlock != 0 {
		return fmt.Errorf("%w: first version must start at round 0", ErrInvalidContractVersions)
	}
	var lastBlock uint64
	for i, v := range vs {
		switch {
		case v.FromBlock != 0 && v.RoundLength == 0:
			return fmt.Errorf("%w: from_block at index %d needs a round length", ErrInvalidContractVersions, i)
		case v.FromBlock == 0 && v.RoundLength != 0:
			return fmt.Errorf("%w: a round length at index %d is given only with from_block", ErrInvalidContractVersions, i)
		case v.FromBlock != 0 && v.FromRound != 0:
			return fmt.Errorf("%w: index %d gives both from_round and from_block", ErrInvalidContractVersions, i)
		}
		if i == 0 {
			continue
		}
		if v.Address == (common.Address{}) {
			return fmt.Errorf("%w: zero address at index %d", ErrInvalidContractVersions, i)
		}
		switch {
		case v.FromBlock != 0:
			if v.FromBlock <= lastBlock {
				return fmt.Errorf("%w: from_block must be strictly increasing at index %d", ErrInvalidContractVersions, i)
			}
			lastBlock = v.FromBlock
		case lastBlock != 0:
			return fmt.Errorf("%w: from_round at index %d after an entry with from_block: a round number is ambiguous once two round lengths can hold it; use from_block", ErrInvalidContractVersions, i)
		case v.FromRound <= vs[i-1].FromRound:
			return fmt.Errorf("%w: from_round must be strictly increasing at index %d", ErrInvalidContractVersions, i)
		}
	}
	return nil
}

// ForRound returns the version of the list that a call belonging to round
// of epoch 0 plays: the last entry whose FromRound is at most round; a
// from-block entry is never chosen by a round number (VersionIndexIn). The selection is
// by round only, never by block, so it does not depend on the round length
// (wasp #945 spec, section 2). It panics on an empty list, which
// ValidateContractVersions refuses at start.
func ForRound(versions []ContractVersion, round uint64) ContractVersion {
	return versions[VersionIndex(versions, round)]
}

// VersionIndex is the index in versions of ForRound(versions, round).
func VersionIndex(versions []ContractVersion, round uint64) int {
	if len(versions) == 0 {
		panic("config: empty contract version list")
	}
	i := 0
	for j := 1; j < len(versions); j++ {
		// a from-block entry plays only its own epoch (VersionIndexIn)
		if versions[j].FromBlock == 0 && versions[j].FromRound <= round {
			i = j
		}
	}
	return i
}

type ChainConfig struct {
	// General.
	ChainID                int64
	NetworkID              uint64
	PostageStampStartBlock uint64
	NativeTokenSymbol      string
	SwarmTokenSymbol       string

	// Addresses.
	PostageStampAddress    common.Address
	SwapPriceOracleAddress common.Address // Swap swear and swindle (S3) Contracts
	CurrentFactoryAddress  common.Address
	TokenContractAddress   common.Address

	// ABIs.
	PostageStampABI string

	// Versioned contracts, as in Bee v2.8.4. Each list is ordered by
	// FromRound, starts at round 0 and holds at least one entry. The
	// redistribution contract of a round is ForRound(list, round) (#947).
	StakingVersions        []ContractVersion
	RedistributionVersions []ContractVersion

	// AcceptedChequebookBytecodeHashes is the set of Keccak256(eth_getCode)
	// hashes that the chequebook verifier accepts. One entry per factory
	// generation. Append-never-remove: removing a hash would reject
	// chequebooks deployed by that factory generation.
	// Derive: cast keccak $(cast code <any chequebook addr> --rpc-url <rpc>)
	AcceptedChequebookBytecodeHashes [][32]byte
}

// mustHash decodes a 64-character hex string (no 0x prefix) into a [32]byte.
// Panics on malformed input so misconfigured hashes are caught at startup.
func mustHash(hexStr string) [32]byte {
	b, err := hex.DecodeString(hexStr)
	if err != nil || len(b) != 32 {
		panic("config: invalid 32-byte hex hash: " + hexStr)
	}
	return [32]byte(b)
}

// The compiled-in version lists. They name each contract with the module's
// per-version constants, never with abi.MainnetRedistribution* or
// abi.TestnetRedistribution*, whose meaning moves with the module version:
// in v0.9.5 they are already the new contracts (wasp #945, "the ABI module
// trap"). TestNoUnversionedRedistributionConstants enforces it.
var (
	testnetRedistributionVersions = []ContractVersion{
		{Address: common.HexToAddress(abitest.RedistributionAddressv0_9_3_rc5), ABI: abitest.RedistributionABIv0_9_3_rc5},
		{Address: common.HexToAddress(abitest.RedistributionAddressv0_9_5_rc1), ABI: abitest.RedistributionABIv0_9_5_rc1, FromRound: testnetRedistributionV095Round},
	}
	mainnetRedistributionVersions = []ContractVersion{
		{Address: common.HexToAddress(abimain.RedistributionAddressv0_9_4), ABI: abimain.RedistributionABIv0_9_4},
		{Address: common.HexToAddress(abimain.RedistributionAddressv0_9_5), ABI: abimain.RedistributionABIv0_9_5, FromRound: mainnetRedistributionV095Round},
	}
	// The staking address and ABI are the same in modules v0.9.4 and
	// v0.9.5, so the unversioned staking constants are safe.
	testnetStakingVersions = []ContractVersion{{Address: common.HexToAddress(abi.TestnetStakingAddress), ABI: abi.TestnetStakingABI}}
	mainnetStakingVersions = []ContractVersion{{Address: common.HexToAddress(abi.MainnetStakingAddress), ABI: abi.MainnetStakingABI}}
)

var (
	Testnet = ChainConfig{
		ChainID:                abi.TestnetChainID,
		NetworkID:              abi.TestnetNetworkID,
		PostageStampStartBlock: abi.TestnetPostageStampBlockNumber,
		NativeTokenSymbol:      "ETH",
		SwarmTokenSymbol:       "sBZZ",

		PostageStampAddress:    common.HexToAddress(abi.TestnetPostageStampAddress),
		SwapPriceOracleAddress: common.HexToAddress("0x1814e9b3951Df0CB8e12b2bB99c5594514588936"),
		CurrentFactoryAddress:  common.HexToAddress("0x0fF044F6bB4F684a5A149B46D7eC03ea659F98A1"),
		TokenContractAddress:   common.HexToAddress(abi.TestnetBzzTokenAddress),

		PostageStampABI: abi.TestnetPostageStampABI,

		StakingVersions:        testnetStakingVersions,
		RedistributionVersions: testnetRedistributionVersions,

		AcceptedChequebookBytecodeHashes: [][32]byte{
			mustHash("ba50aa67c6e6f135a8ca57947c015c24192531d47e47a9ec212c0090e0486d46"),
		},
	}

	Mainnet = ChainConfig{
		ChainID:                abi.MainnetChainID,
		NetworkID:              abi.MainnetNetworkID,
		PostageStampStartBlock: abi.MainnetPostageStampBlockNumber,
		NativeTokenSymbol:      "xDAI",
		SwarmTokenSymbol:       "xBZZ",

		PostageStampAddress:    common.HexToAddress(abi.MainnetPostageStampAddress),
		SwapPriceOracleAddress: common.HexToAddress("0xA57A50a831B31c904A770edBCb706E03afCdbd94"),
		CurrentFactoryAddress:  common.HexToAddress("0xc2d5a532cf69aa9a1378737d8ccdef884b6e7420"),
		TokenContractAddress:   common.HexToAddress(abi.MainnetBzzTokenAddress),

		PostageStampABI: abi.MainnetPostageStampABI,

		StakingVersions:        mainnetStakingVersions,
		RedistributionVersions: mainnetRedistributionVersions,

		AcceptedChequebookBytecodeHashes: [][32]byte{
			mustHash("81d3de06cadb0970fc653f24cef4689243f9a3d702236370ecf4613673048145"),
		},
	}
)

func GetByChainID(chainID int64) (ChainConfig, bool) {
	switch chainID {
	case Testnet.ChainID:
		return Testnet, true
	case Mainnet.ChainID:
		return Mainnet, true
	default:
		// one entry each, with a zero address, as in Bee; the v0.9.3-rc5
		// ABI is byte-identical to the v0.9.4 one used here before
		return ChainConfig{
			NativeTokenSymbol:      Testnet.NativeTokenSymbol,
			SwarmTokenSymbol:       Testnet.SwarmTokenSymbol,
			PostageStampABI:        abi.TestnetPostageStampABI,
			StakingVersions:        []ContractVersion{{ABI: abi.TestnetStakingABI}},
			RedistributionVersions: []ContractVersion{{ABI: abitest.RedistributionABIv0_9_3_rc5}},
		}, false
	}
}
