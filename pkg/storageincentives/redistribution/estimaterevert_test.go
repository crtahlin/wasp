// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	abimain "github.com/ethersphere/go-storage-incentives-abi/abi_main"
	abitest "github.com/ethersphere/go-storage-incentives-abi/abi_test"

	"github.com/ethersphere/bee/v2/pkg/config"
	signermock "github.com/ethersphere/bee/v2/pkg/crypto/mock"
	"github.com/ethersphere/bee/v2/pkg/log"
	storemock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	"github.com/ethersphere/bee/v2/pkg/transaction/monitormock"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
)

// listedABI is one entry of a compiled-in Redistribution version list.
type listedABI struct {
	chain   string
	index   int
	version string
	abi     abi.ABI
}

// unknownChainID is a chain ID that pkg/config does not know.
const unknownChainID = 424242

// listedABIs returns every entry of the Redistribution version lists of
// mainnet, Sepolia and an unknown chain, each with the name of its ABI
// version. It fails when an entry is not the version this test expects at
// that place, so a new or reordered entry is noticed here and classified.
func listedABIs(t *testing.T) []listedABI {
	t.Helper()
	unknown, ok := config.GetByChainID(unknownChainID)
	if ok {
		t.Fatalf("chain %d is known", unknownChainID)
	}
	type want struct {
		version string
		raw     string
	}
	expected := map[string][]want{
		"mainnet": {{"v0.9.4", abimain.RedistributionABIv0_9_4}, {"v0.9.5", abimain.RedistributionABIv0_9_5}},
		"sepolia": {{"v0.9.3-rc5", abitest.RedistributionABIv0_9_3_rc5}, {"v0.9.5-rc1", abitest.RedistributionABIv0_9_5_rc1}},
		"unknown": {{"v0.9.3-rc5", abitest.RedistributionABIv0_9_3_rc5}},
	}
	var out []listedABI
	for _, c := range []struct {
		name     string
		versions []config.ContractVersion
	}{
		{"mainnet", config.Mainnet.RedistributionVersions},
		{"sepolia", config.Testnet.RedistributionVersions},
		{"unknown", unknown.RedistributionVersions},
	} {
		if len(c.versions) != len(expected[c.name]) {
			t.Fatalf("%s: %d versions, want %d: add the new ones to this test", c.name, len(c.versions), len(expected[c.name]))
		}
		for i, v := range c.versions {
			w := expected[c.name][i]
			if v.ABI != w.raw {
				t.Fatalf("%s version %d: the ABI is not %s", c.name, i, w.version)
			}
			out = append(out, listedABI{chain: c.name, index: i, version: w.version, abi: abiutil.MustParseABI(v.ABI)})
		}
	}
	return out
}

// revertWant is the class of every error of every listed Redistribution
// ABI, by name.
func revertWant() map[string]redistribution.RevertKind {
	r, rl := redistribution.RevertRetry, redistribution.RevertRoundLong
	return map[string]redistribution.RevertKind{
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
}

// Test 15 of the reveal-owed spec, once per entry of the Redistribution
// version lists of mainnet, Sepolia and an unknown chain (#949): every
// error of the entry's ABI is classified as the spec's table says, by its
// name and selector, with arguments or without; each ABI has exactly its
// version's errors (33 in v0.9.4 and v0.9.3-rc5, 32 without OutOfDepth()
// in v0.9.5 and v0.9.5-rc1), so a new contract version fails here until
// its errors are classified. Every listed version must be run. An unknown
// selector, short data, no data and a revert string are RevertRetry.
func TestEstimateRevert(t *testing.T) {
	t.Parallel()

	want := revertWant()
	errorCount := map[string]int{"v0.9.4": 33, "v0.9.3-rc5": 33, "v0.9.5": 32, "v0.9.5-rc1": 32}
	ran := make(map[string]bool)
	for _, l := range listedABIs(t) {
		ran[l.version] = true
		t.Run(fmt.Sprintf("%s/%d/%s", l.chain, l.index, l.version), func(t *testing.T) {
			t.Parallel()
			if len(l.abi.Errors) != errorCount[l.version] {
				t.Fatalf("the ABI has %d errors, want %d: classify the new ones", len(l.abi.Errors), errorCount[l.version])
			}
			_, hasOutOfDepth := l.abi.Errors["OutOfDepth"]
			if wantOOD := errorCount[l.version] == 33; hasOutOfDepth != wantOOD {
				t.Fatalf("OutOfDepth() in the ABI: %v, want %v", hasOutOfDepth, wantOOD)
			}
			for name, abiErr := range l.abi.Errors {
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
		})
	}
	for v := range errorCount {
		if !ran[v] {
			t.Errorf("ABI %s was not checked", v)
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

// TestRevertTableNoStaleEntries: every entry of the revert table is an
// error of at least one Redistribution ABI in the version lists, so an
// entry that only an old version had is noticed when that version leaves
// the lists, and is then removed or kept on purpose (#949).
func TestRevertTableNoStaleEntries(t *testing.T) {
	t.Parallel()

	inSome := make(map[string]bool)
	for _, l := range listedABIs(t) {
		for _, e := range l.abi.Errors {
			inSome[e.Sig] = true
		}
	}
	for sig := range redistribution.RevertTable {
		if !inSome[sig] {
			t.Errorf("%s is in the revert table but in no listed Redistribution ABI", sig)
		}
	}
}

// TestRevertTableAsInRC1: every class of the revert table is the one
// v0.1.6-rc.1 gave, and the table has no other entry, so the contract
// switch changes how no revert of the old contract is read (#949, risk
// R9 of the contract switch spec). The literal is a copy of the
// v0.1.6-rc.1 table.
func TestRevertTableAsInRC1(t *testing.T) {
	t.Parallel()

	r, rl := redistribution.RevertRetry, redistribution.RevertRoundLong
	rc1 := map[string]redistribution.RevertKind{
		"CommitRoundNotStarted()":             r,
		"NotClaimPhase()":                     r,
		"NotRevealPhase()":                    r,
		"NoCommitsReceived()":                 r,
		"OutOfDepth()":                        r,
		"OutOfDepthReveal(bytes32)":           r,
		"NoMatchingCommit()":                  r,
		"WrongPhase()":                        r,
		"FirstRevealDone()":                   r,
		"NotMatchingOwner()":                  r,
		"NotAdmin()":                          r,
		"OnlyPauser()":                        r,
		"CommitRoundOver()":                   rl,
		"NotCommitPhase()":                    rl,
		"PhaseLastBlock()":                    rl,
		"NotStaked()":                         rl,
		"MustStake2Rounds()":                  rl,
		"NoReveals()":                         rl,
		"OutOfDepthClaim(uint8)":              rl,
		"InclusionProofFailed(uint8,bytes32)": rl,
		"BatchDoesNotExist(bytes32)":          rl,
		"IndexOutsideSet(bytes32)":            rl,
		"BucketDiffers(bytes32)":              rl,
		"SigRecoveryFailed(bytes32)":          rl,
		"InvalidSignatureLength()":            rl,
		"SocVerificationFailed(bytes32)":      rl,
		"SocCalcNotMatching(bytes32)":         rl,
		"RandomElementCheckFailed()":          rl,
		"LastElementCheckFailed()":            rl,
		"ReserveCheckFailed(bytes32)":         rl,
		"AlreadyCommitted()":                  redistribution.RevertCommitted,
		"AlreadyClaimed()":                    redistribution.RevertClaimed,
		"AlreadyRevealed()":                   redistribution.RevertRevealed,
	}
	if len(redistribution.RevertTable) != len(rc1) {
		t.Errorf("the table has %d entries, v0.1.6-rc.1 had %d", len(redistribution.RevertTable), len(rc1))
	}
	for sig, want := range rc1 {
		got, ok := redistribution.RevertTable[sig]
		if !ok {
			t.Errorf("%s: missing, v0.1.6-rc.1 had %v", sig, want)
			continue
		}
		if got != want {
			t.Errorf("%s: %v, v0.1.6-rc.1 had %v", sig, got, want)
		}
	}
}

// TestLotteryCallsSameInEveryVersion: every Redistribution function wasp
// calls has the same selector, inputs and outputs in every ABI of the
// version lists. So the tests that bind one listed ABI (version 0 of the
// Sepolia list, redistributionContractABI here and lotteryABI in
// storageincentives) cover how every version's calls are encoded and
// decoded (#949).
func TestLotteryCallsSameInEveryVersion(t *testing.T) {
	t.Parallel()

	methods := []string{
		// redistribution.go, the lottery's sends and reads
		"commit", "reveal", "claim", "isParticipatingInUpcomingRound", "isWinner", "currentRound", "currentRoundAnchor",
		// roundreads.go and oraclepaused.go
		"currentPhaseCommit", "currentPhaseReveal", "currentPhaseClaim", "OracleContract",
		// pkg/chaincheck, the start checks
		"PostageContract", "Stakes",
	}
	listed := listedABIs(t)
	ref := listed[0]
	for _, l := range listed[1:] {
		for _, name := range methods {
			want, ok := ref.abi.Methods[name]
			if !ok {
				t.Fatalf("%s: not in %s", name, ref.version)
			}
			got, ok := l.abi.Methods[name]
			if !ok {
				t.Errorf("%s/%d %s: no %s", l.chain, l.index, l.version, name)
				continue
			}
			if got.Sig != want.Sig || !bytes.Equal(got.ID, want.ID) || outputTypes(got.Outputs) != outputTypes(want.Outputs) {
				t.Errorf("%s/%d %s: %s differs from %s", l.chain, l.index, l.version, name, ref.version)
			}
		}
	}
}

// outputTypes lists the types of a method's outputs.
func outputTypes(args abi.Arguments) string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		out = append(out, a.Type.String())
	}
	return strings.Join(out, ",")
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
