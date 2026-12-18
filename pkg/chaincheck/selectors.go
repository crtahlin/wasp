// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck

import (
	"encoding/binary"
	"fmt"
	"sort"

	"github.com/ethereum/go-ethereum/accounts/abi"
)

// The contracts check 2 scans, by the name contracts.bytecode-hashes uses
// for each.
const (
	ContractPostageStamp       = "postage-stamp"
	ContractRedistribution     = "redistribution"
	ContractStaking            = "staking"
	ContractStoragePriceOracle = "storage-price-oracle"
)

// ScannedContracts returns the names of the contracts check 2 scans.
func ScannedContracts() []string {
	return []string{ContractPostageStamp, ContractRedistribution, ContractStaking, ContractStoragePriceOracle}
}

// calledFunctions lists, per contract, every ABI function the node calls on
// it: each Pack in pkg/postage/postagecontract, pkg/storageincentives/
// redistribution and pkg/storageincentives/staking, the phase functions of
// the round reads (#903), and the getters checks 3 and 7 read. A test
// parses those packages and fails when a call is missing here.
var calledFunctions = map[string][]string{
	ContractPostageStamp: {
		"createBatch", "topUp", "increaseDepth", "expiredBatchesExist", "expireLimited", "paused",
		"lastPrice", "minimumValidityBlocks",
		"bzzToken", // check 3
	},
	ContractRedistribution: {
		"commit", "reveal", "claim", "isParticipatingInUpcomingRound", "isWinner", "currentRound", "currentRoundAnchor",
		"currentPhaseCommit", "currentPhaseReveal", "currentPhaseClaim", "OracleContract",
		"PostageContract", "Stakes", // check 3
	},
	ContractStaking: {
		"manageStake", "stakes", "withdrawableStake", "migrateStake", "withdrawFromStake", "paused",
		"heightOfAddress", "lastUpdatedBlockNumberOfAddress", "OracleContract",
		"bzzToken",         // check 3
		"overlayOfAddress", // check 7
	},
	ContractStoragePriceOracle: {
		"currentPrice", "currentRound",
		"postageStamp", // check 3
		"isPaused",     // a claim's PriceAlreadyAdjusted() while paused (#1001)
	},
}

// CalledFunctions returns the functions the node calls on the named
// contract.
func CalledFunctions(contract string) []string {
	return append([]string(nil), calledFunctions[contract]...)
}

// selectorsOf returns the 4-byte selector of each named function of a. A
// name the ABI lacks is an error: the node could not call it either.
func selectorsOf(a abi.ABI, names []string) (map[string][4]byte, error) {
	out := make(map[string][4]byte, len(names))
	for _, n := range names {
		meth, ok := a.Methods[n]
		if !ok {
			return nil, fmt.Errorf("the ABI has no function %s", n)
		}
		var sel [4]byte
		copy(sel[:], meth.ID)
		out[meth.Sig] = sel
	}
	return out, nil
}

// pushOperands returns the value of every PUSH1 to PUSH4 operand in code,
// walking the instructions so that the data of a longer push is skipped. A
// function selector appears in a compiled contract's dispatch code as such
// an operand: PUSH4, or a shorter push when its leading bytes are zero
// (spec section 12, check 2).
func pushOperands(code []byte) map[uint32]struct{} {
	const push1, push32 = 0x60, 0x7f
	out := make(map[uint32]struct{})
	for i := 0; i < len(code); i++ {
		op := code[i]
		if op < push1 || op > push32 {
			continue
		}
		n := int(op-push1) + 1
		if n <= 4 && i+n < len(code) {
			var b [4]byte
			copy(b[4-n:], code[i+1:i+1+n])
			out[binary.BigEndian.Uint32(b[:])] = struct{}{}
		}
		i += n
	}
	return out
}

// MissingSelectors returns, sorted by signature, the functions among want
// (signature to selector) whose selector is no push operand in code.
func MissingSelectors(code []byte, want map[string][4]byte) []string {
	ops := pushOperands(code)
	var missing []string
	for sig, sel := range want {
		if _, ok := ops[binary.BigEndian.Uint32(sel[:])]; !ok {
			missing = append(missing, fmt.Sprintf("%s (0x%x)", sig, sel))
		}
	}
	sort.Strings(missing)
	return missing
}
