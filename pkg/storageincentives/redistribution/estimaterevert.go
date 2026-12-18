// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"context"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
)

// RevertKind is what a revert at gas estimation means for the commit,
// reveal and claim loops (#851). See
// docs/experiments/reveal-owed/spec.md, part 3.
type RevertKind int

const (
	// RevertRetry: the revert can pass later in the phase, or its meaning
	// is unknown; ask again at the next block.
	RevertRetry RevertKind = iota
	// RevertRoundLong: the revert holds for the rest of the round; asking
	// again only repeats the answer.
	RevertRoundLong
	// RevertCommitted: AlreadyCommitted(), the node's overlay has a commit
	// in this round.
	RevertCommitted
	// RevertClaimed: AlreadyClaimed(), the round was claimed.
	RevertClaimed
	// RevertRevealed: AlreadyRevealed(), the node's reveal is on chain.
	RevertRevealed
	// RevertPriceAdjusted: the PriceOracle's PriceAlreadyAdjusted(), a
	// claim on another contract sharing the oracle adjusted the price this
	// round; a claim here reverts for the rest of the round (#1001).
	RevertPriceAdjusted
)

func (k RevertKind) String() string {
	switch k {
	case RevertRetry:
		return "retry"
	case RevertRoundLong:
		return "round-long"
	case RevertCommitted:
		return "committed"
	case RevertClaimed:
		return "claimed"
	case RevertRevealed:
		return "revealed"
	case RevertPriceAdjusted:
		return "price-adjusted"
	}
	return "unknown"
}

// revertTable classifies every error of the Redistribution contract by its
// signature. It holds the union of the errors of every Redistribution ABI
// in the compiled-in version lists (pkg/config): v0.9.4 and v0.9.3-rc5,
// and v0.9.5 and v0.9.5-rc1, which have the same errors less OutOfDepth()
// (#949). A selector is computed from the signature, not from an ABI, so
// one table serves the contract of every version, and a reveal owed to
// the old contract after the switch is classified as before it. It
// follows Redistribution.sol of each version. TestEstimateRevert fails
// when an ABI in the lists has an error this table does not list, and
// TestRevertTableNoStaleEntries when an entry is in none of them.
var revertTable = map[string]RevertKind{
	// can pass later in the phase (#838, #855)
	"CommitRoundNotStarted()": RevertRetry,
	"NotClaimPhase()":         RevertRetry,
	// reveal only: the reveal loop never ends on a revert, because a
	// missed reveal freezes the stake
	"NotRevealPhase()":          RevertRetry,
	"NoCommitsReceived()":       RevertRetry,
	"OutOfDepth()":              RevertRetry, // v0.9.4 and v0.9.3-rc5 only
	"OutOfDepthReveal(bytes32)": RevertRetry,
	"NoMatchingCommit()":        RevertRetry,
	// not raised by commit, reveal or claim
	"WrongPhase()":       RevertRetry,
	"FirstRevealDone()":  RevertRetry,
	"NotMatchingOwner()": RevertRetry,
	"NotAdmin()":         RevertRetry,
	"OnlyPauser()":       RevertRetry,
	// hold for the rest of the round
	"CommitRoundOver()":                   RevertRoundLong,
	"NotCommitPhase()":                    RevertRoundLong,
	"PhaseLastBlock()":                    RevertRoundLong,
	"NotStaked()":                         RevertRoundLong,
	"MustStake2Rounds()":                  RevertRoundLong,
	"NoReveals()":                         RevertRoundLong,
	"OutOfDepthClaim(uint8)":              RevertRoundLong,
	"InclusionProofFailed(uint8,bytes32)": RevertRoundLong,
	"BatchDoesNotExist(bytes32)":          RevertRoundLong,
	"IndexOutsideSet(bytes32)":            RevertRoundLong,
	"BucketDiffers(bytes32)":              RevertRoundLong,
	"SigRecoveryFailed(bytes32)":          RevertRoundLong,
	"InvalidSignatureLength()":            RevertRoundLong,
	"SocVerificationFailed(bytes32)":      RevertRoundLong,
	"SocCalcNotMatching(bytes32)":         RevertRoundLong,
	"RandomElementCheckFailed()":          RevertRoundLong,
	"LastElementCheckFailed()":            RevertRoundLong,
	"ReserveCheckFailed(bytes32)":         RevertRoundLong,
	// mean that the node's own transaction, or the round's claim, is on
	// chain
	"AlreadyCommitted()": RevertCommitted,
	"AlreadyClaimed()":   RevertClaimed,
	"AlreadyRevealed()":  RevertRevealed,
}

// oracleRevertTable classifies the errors of the PriceOracle that reach a
// claim's gas estimate unchanged: claim() calls adjustPrice() in
// winnerSelection(), and PriceAlreadyAdjusted() (0x08a5cb4c) reverts the
// whole claim once a claim on any contract sharing the oracle adjusted the
// price in the round (PriceOracle.sol v0.9.5 102-151; wasp #1001). It is
// kept apart from revertTable, whose test covers the Redistribution ABI.
var oracleRevertTable = map[string]RevertKind{
	"PriceAlreadyAdjusted()": RevertPriceAdjusted,
}

type revertEntry struct {
	kind RevertKind
	name string
}

// revertSelectors is revertTable by 4-byte selector.
var revertSelectors = func() map[[4]byte]revertEntry {
	m := make(map[[4]byte]revertEntry, len(revertTable)+len(oracleRevertTable))
	for _, table := range []map[string]RevertKind{revertTable, oracleRevertTable} {
		for sig, kind := range table {
			var id [4]byte
			copy(id[:], crypto.Keccak256([]byte(sig))[:4])
			m[id] = revertEntry{kind: kind, name: sig}
		}
	}
	return m
}()

// errorStringSelector is the selector of Error(string), a revert string
// such as "Pausable: paused".
var errorStringSelector = [4]byte{0x08, 0xc3, 0x79, 0xa0}

// EstimateRevert reads the revert selector of err, as PlayCheckRetryable
// does (rpc.DataError, first 4 bytes), and returns what the revert means
// with the error's name for the log. A revert without data, with a selector
// not in the table, or with a revert string (whenNotPaused answers
// "Pausable: paused", and a pause can be lifted within the phase) is
// RevertRetry; the name is then the revert string, the selector in hex, or
// empty.
func EstimateRevert(err error) (kind RevertKind, name string) {
	data, ok := estimateRevertData(err)
	if !ok || len(data) < 4 {
		return RevertRetry, ""
	}
	var id [4]byte
	copy(id[:], data[:4])
	if e, ok := revertSelectors[id]; ok {
		return e.kind, e.name
	}
	if id == errorStringSelector {
		if reason, uErr := abi.UnpackRevert(data); uErr == nil {
			return RevertRetry, reason
		}
	}
	return RevertRetry, fmt.Sprintf("0x%x", id)
}

// estimateRevertData returns the revert data an rpc.DataError in err's
// chain carries, and false when there is none or it is not a hex string.
// It is the same read as PlayCheckRetryable's; fold the two into one
// helper once the winner check retry (#855) has merged.
func estimateRevertData(err error) ([]byte, bool) {
	var derr rpc.DataError
	if !errors.As(err, &derr) {
		return nil, false
	}
	hexData, ok := derr.ErrorData().(string)
	if !ok {
		return nil, false
	}
	return common.FromHex(hexData), true
}

type estimateRevertFallbackKey struct{}

// WithEstimateRevertFallback marks ctx so that a commit, reveal or claim
// sent with it is sent with the fallback gas limit even when its estimate
// reverts, as before #851. The revealer uses it once per round, for its
// last-chance reveal: a wrong answer from an endpoint must never cause a
// freeze.
func WithEstimateRevertFallback(ctx context.Context) context.Context {
	return context.WithValue(ctx, estimateRevertFallbackKey{}, true)
}

// EstimateRevertFallback reports whether ctx carries
// WithEstimateRevertFallback.
func EstimateRevertFallback(ctx context.Context) bool {
	v, _ := ctx.Value(estimateRevertFallbackKey{}).(bool)
	return v
}
