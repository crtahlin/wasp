// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	signermock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	storemock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// Test 15 of the reveal-owed spec: every error of the bound Redistribution
// ABI is classified as the spec's table says, by its name and selector,
// with arguments or without; the table covers the whole ABI, so a new
// contract version fails here until its errors are classified; an unknown
// selector, short data, no data and a revert string are RevertRetry.
func TestEstimateRevert(t *testing.T) {
	t.Parallel()

	r, rl := redistribution.RevertRetry, redistribution.RevertRoundLong
	want := map[string]redistribution.RevertKind{
		"CommitRoundNotStarted": r, "NotClaimPhase": r,
		"NotRevealPhase": r, "NoCommitsReceived": r, "OutOfDepth": r, "OutOfDepthReveal": r, "NoMatchingCommit": r,
		"WrongPhase": r, "FirstRevealDone": r, "NotMatchingOwner": r, "NotAdmin": r, "OnlyPauser": r,
		"CommitRoundOver": rl, "NotCommitPhase": rl, "PhaseLastBlock": rl, "NotStaked": rl, "MustStake2Rounds": rl,
		"NoReveals": rl, "OutOfDepthClaim": rl, "InclusionProofFailed": rl, "BatchDoesNotExist": rl,
		"IndexOutsideSet": rl, "BucketDiffers": rl, "SigRecoveryFailed": rl, "InvalidSignatureLength": rl,
		"SocVerificationFailed": rl, "SocCalcNotMatching": rl, "RandomElementCheckFailed": rl,
		"LastElementCheckFailed": rl, "ReserveCheckFailed": rl,
		"AlreadyCommitted": redistribution.RevertCommitted,
		"AlreadyClaimed":   redistribution.RevertClaimed,
		"AlreadyRevealed":  redistribution.RevertRevealed,
	}
	if len(redistributionContractABI.Errors) != len(want) {
		t.Fatalf("the ABI has %d errors, the table %d: classify the new ones", len(redistributionContractABI.Errors), len(want))
	}
	for name, abiErr := range redistributionContractABI.Errors {
		wantKind, ok := want[name]
		if !ok {
			t.Errorf("%s: not classified", abiErr.Sig)
			continue
		}
		selector := fmt.Sprintf("0x%x", abiErr.ID[:4])
		for _, data := range []string{selector, selector + "00000000000000000000000000000000000000000000000000000000000000ff"} {
			kind, gotName := redistribution.EstimateRevert(fmt.Errorf("commit: %w", revertError{data}))
			if kind != wantKind || gotName != abiErr.Sig {
				t.Errorf("%s (%s): %v %q, want %v %q", abiErr.Sig, data, kind, gotName, wantKind, abiErr.Sig)
			}
		}
	}

	paused, err := abi.NewType("string", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := abi.Arguments{{Type: paused}}.Pack("Pausable: paused")
	if err != nil {
		t.Fatal(err)
	}
	pausedData := fmt.Sprintf("0x08c379a0%x", packed)
	for _, tc := range []struct {
		name     string
		err      error
		wantName string
	}{
		{"unknown selector", revertError{"0xdeadbeef"}, "0xdeadbeef"},
		{"short data", revertError{"0x039f"}, ""},
		{"no data", revertError{"0x"}, ""},
		{"non-string data", revertError{42}, ""},
		{"no revert data at all", errors.New("execution reverted"), ""},
		{"revert string", revertError{pausedData}, "Pausable: paused"},
	} {
		if kind, name := redistribution.EstimateRevert(tc.err); kind != redistribution.RevertRetry || name != tc.wantName {
			t.Errorf("%s: %v %q, want retry %q", tc.name, kind, name, tc.wantName)
		}
	}
}

// lotteryService is a real transaction service whose gas estimate answers
// estimateErr; it returns the gas limit of every signed transaction.
func lotteryService(t *testing.T, estimateErr error) (transaction.Service, func() []uint64) {
	t.Helper()
	var (
		mu     sync.Mutex
		signed []uint64
	)
	sender := common.HexToAddress("0xddff")
	svc, err := transaction.NewService(log.Noop, sender,
		backendmock.New(
			backendmock.WithEstimateGasFunc(func(context.Context, ethereum.CallMsg) (uint64, error) { return 0, estimateErr }),
			backendmock.WithCallContractFunc(func(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) { return nil, estimateErr }),
			backendmock.WithPendingNonceAtFunc(func(context.Context, common.Address) (uint64, error) { return 0, nil }),
			backendmock.WithSuggestedFeeAndTipFunc(func(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
				return big.NewInt(3), big.NewInt(1), nil
			}),
			backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
				return &types.Header{Number: big.NewInt(1), BaseFee: big.NewInt(1)}, nil
			}),
			backendmock.WithFeeHistoryFunc(func(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
				return nil, errors.New("method not found")
			}),
			backendmock.WithSendTransactionFunc(func(context.Context, *types.Transaction) error { return nil }),
			backendmock.WithTransactionReceiptFunc(func(_ context.Context, h common.Hash) (*types.Receipt, error) {
				return &types.Receipt{Status: 1, TxHash: h, BlockNumber: big.NewInt(1)}, nil
			}),
		),
		signermock.New(
			signermock.WithSignTxFunc(func(tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
				mu.Lock()
				defer mu.Unlock()
				signed = append(signed, tx.Gas())
				return tx, nil
			}),
			signermock.WithEthereumAddressFunc(func() (common.Address, error) { return sender, nil }),
		),
		storemock.NewStateStore(),
		big.NewInt(5),
		monitormock.New(monitormock.WithWatchTransactionFunc(func(h common.Hash, _ uint64) (<-chan types.Receipt, <-chan error, error) {
			receipts := make(chan types.Receipt, 1)
			receipts <- types.Receipt{Status: 1, TxHash: h, BlockNumber: big.NewInt(1)}
			return receipts, nil, nil
		})),
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CleanupCloser(t, svc)
	return svc, func() []uint64 {
		mu.Lock()
		defer mu.Unlock()
		return append([]uint64(nil), signed...)
	}
}

// Test 13 of the reveal-owed spec, the lottery side: a commit, reveal or
// claim whose gas estimate reverts is not signed, and the error wraps
// transaction.ErrEstimateReverted and the revert data; a reveal sent with
// WithEstimateRevertFallback is sent with the fallback gas of 800,000.
func TestLotteryRequestsNotSentOnEstimateRevert(t *testing.T) {
	t.Parallel()

	notStaked := revertError{"0x039f2e18"}
	calls := []struct {
		name string
		call func(context.Context, redistribution.Contract) error
	}{
		{"commit", func(ctx context.Context, c redistribution.Contract) error {
			_, err := c.Commit(ctx, common.Hex2Bytes("hash"), 1, nil)
			return err
		}},
		{"reveal", func(ctx context.Context, c redistribution.Contract) error {
			_, err := c.Reveal(ctx, 8, common.Hex2Bytes("hash"), common.Hex2Bytes("nonce"), nil)
			return err
		}},
		{"claim", func(ctx context.Context, c redistribution.Contract) error {
			_, err := c.Claim(ctx, redistribution.ChunkInclusionProofs{}, nil)
			return err
		}},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, signed := lotteryService(t, notStaked)
			c := redistribution.New(swarm.NewAddress(common.HexToHash("cbd").Bytes()), common.HexToAddress("abcd"), log.Noop, svc, common.HexToAddress("ffff"), redistributionContractABI, 0)
			err := tc.call(context.Background(), c)
			if len(signed()) != 0 {
				t.Fatalf("signed %v, want nothing", signed())
			}
			if !errors.Is(err, transaction.ErrEstimateReverted) || !errors.Is(err, transaction.ErrNotBroadcast) {
				t.Fatalf("error %v, want ErrEstimateReverted and ErrNotBroadcast", err)
			}
			if kind, name := redistribution.EstimateRevert(err); kind != redistribution.RevertRoundLong || name != "NotStaked()" {
				t.Fatalf("revert read as %v %q, want round-long NotStaked()", kind, name)
			}
		})
	}

	t.Run("reveal with the fallback marker", func(t *testing.T) {
		t.Parallel()
		svc, signed := lotteryService(t, notStaked)
		c := redistribution.New(swarm.NewAddress(common.HexToHash("cbd").Bytes()), common.HexToAddress("abcd"), log.Noop, svc, common.HexToAddress("ffff"), redistributionContractABI, 0)
		ctx := redistribution.WithEstimateRevertFallback(context.Background())
		if _, err := c.Reveal(ctx, 8, common.Hex2Bytes("hash"), common.Hex2Bytes("nonce"), nil); err != nil {
			t.Fatal(err)
		}
		if got := signed(); len(got) != 1 || got[0] != 800_000 {
			t.Fatalf("signed %v, want one reveal with 800000 gas", got)
		}
	})
}

// TestEstimateRevertPriceAlreadyAdjusted: the PriceOracle's
// PriceAlreadyAdjusted() (0x08a5cb4c), which reaches a claim's estimate
// unchanged, is RevertPriceAdjusted with its name (#1001).
func TestEstimateRevertPriceAlreadyAdjusted(t *testing.T) {
	t.Parallel()
	kind, name := redistribution.EstimateRevert(fmt.Errorf("claim: %w", revertError{"0x08a5cb4c"}))
	if kind != redistribution.RevertPriceAdjusted || name != "PriceAlreadyAdjusted()" {
		t.Fatalf("%v %q, want price-adjusted PriceAlreadyAdjusted()", kind, name)
	}
	if redistribution.RevertPriceAdjusted.String() != "price-adjusted" {
		t.Fatal(redistribution.RevertPriceAdjusted.String())
	}
}
