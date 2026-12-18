// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	sio "github.com/ethersphere/go-storage-incentives-abi/abi"
)

// startChecksTimeout bounds the start checks of spec section 12 together.
// A read cut off by it counts as a failed read: the node starts.
const startChecksTimeout = 30 * time.Second

// runStartChecks runs checks 9, 12, 2 and 3 of the chain profile spec,
// section 12, against the contracts the node uses (#907). A node that runs
// the storage incentives checks all four contracts and makes all seven
// address reads; any other node with a chain checks PostageStamp and
// Staking and reads the two bzzToken() answers.
//
// With more than one Redistribution version listed (#947), the version of
// the round of the latest head, head / roundLength, is checked as before
// and can refuse the start; every other version is checked warn-only. A
// pinned contracts.bytecode-hashes.redistribution applies to version 0
// only. When the head cannot be read, version 0 is the one that can
// refuse.
func runStartChecks(ctx context.Context, logger log.Logger, backend chaincheck.Backend, chainCfg config.ChainConfig, profile chainprofile.Profile, explicitBlockTime time.Duration, explicit, lottery bool, roundLength uint64, failures *chaincheck.Failures) (chaincheck.Result, error) {
	versions := chainCfg.RedistributionVersions
	var head *types.Header
	if len(versions) > 1 {
		if h, err := backend.HeaderByNumber(ctx, nil); err == nil && h != nil {
			head = h
		}
	}
	active := activeVersion(versions, head, roundLength)
	hashes := make(map[string][32]byte, len(profile.Contracts.BytecodeHashes))
	for k, v := range profile.Contracts.BytecodeHashes {
		if k != chaincheck.ContractRedistribution || active == 0 {
			hashes[k] = v
		}
	}
	var others []chaincheck.ContractRef
	for i, v := range versions {
		if i == active {
			continue
		}
		ref := chaincheck.ContractRef{Address: v.Address, ABI: abiutil.MustParseABI(v.ABI)}
		if pin, ok := profile.Contracts.BytecodeHashes[chaincheck.ContractRedistribution]; ok && i == 0 {
			ref.BytecodeHash = &pin
		}
		others = append(others, ref)
	}
	var redistribution config.ContractVersion
	if len(versions) > 0 {
		redistribution = versions[active]
	}
	staking := stakingVersion0(chainCfg.StakingVersions)
	return chaincheck.Start(ctx, chaincheck.StartOptions{
		Backend:             backend,
		Head:                head,
		OtherRedistribution: others,
		Addresses: chaincheck.Addresses{
			PostageStamp:       chainCfg.PostageStampAddress,
			Redistribution:     redistribution.Address,
			Staking:            staking.Address,
			Token:              chainCfg.TokenContractAddress,
			StoragePriceOracle: profile.Contracts.StoragePriceOracle,
		},
		ABIs: chaincheck.ABIs{
			PostageStamp:   abiutil.MustParseABI(chainCfg.PostageStampABI),
			Redistribution: parseABIOrEmpty(redistribution.ABI),
			Staking:        parseABIOrEmpty(staking.ABI),
			// pkg/config carries no PriceOracle ABI; the v0.9.4 mainnet and
			// testnet ones are identical (spec section 5.2)
			PriceOracle: abiutil.MustParseABI(sio.MainnetPriceOracleABI),
		},
		BytecodeHashes:    hashes,
		Lottery:           lottery,
		BlockTime:         explicitBlockTime,
		BlockTimeExplicit: explicit,
		RefuseFactor:      profile.BlockTime.RefuseFactor,
		MaxHeadAge:        maxDelay,
		Logger:            logger,
		Failures:          failures,
	})
}

// refusalWaitBlockTime is the block time that bounds the reveal wait of a
// refused start: the largest of the configured one, which may be what was
// refused, the one check 12 measured (0 when it did not run) and the
// network's default (spec section 12, "The reveal wait after a refusal").
func refusalWaitBlockTime(configured, network, measured time.Duration) time.Duration {
	return max(configured, network, measured)
}

// startCheckReport collects which checks ran and passed at start, for the
// one info line (spec section 12).
type startCheckReport struct {
	passed  []string
	notRead []string
	// warnings are the disagreements of the other listed Redistribution
	// versions, which do not refuse the start (#947)
	warnings []string
}

func (r *startCheckReport) add(res chaincheck.Result) {
	r.passed = append(r.passed, res.Passed...)
	r.notRead = append(r.notRead, res.NotRead...)
	r.warnings = append(r.warnings, res.Warnings...)
}

func (r *startCheckReport) pass(checks ...string)   { r.passed = append(r.passed, checks...) }
func (r *startCheckReport) unread(checks ...string) { r.notRead = append(r.notRead, checks...) }
func (r *startCheckReport) overlay(o chaincheck.OverlayOutcome) {
	switch o {
	case chaincheck.OverlayAgrees:
		r.pass(chaincheck.Overlay)
	case chaincheck.OverlayNotRead:
		r.unread(chaincheck.Overlay)
	}
}

// log writes the one info line that lists the checks that ran and passed,
// and those whose reads failed.
func (r *startCheckReport) log(logger log.Logger) {
	if len(r.passed) == 0 && len(r.notRead) == 0 {
		return
	}
	kv := []any{"checks", strings.Join(chaincheck.Order(r.passed), ", ")}
	if len(r.notRead) > 0 {
		kv = append(kv, "not_read", strings.Join(chaincheck.Order(r.notRead), ", "))
	}
	if len(r.warnings) > 0 {
		kv = append(kv, "other_redistribution_versions", strings.Join(r.warnings, "; "))
	}
	logger.Info("chain checks passed", kv...)
}

// overlayCheckedStaking makes the overlay check read the staked overlay
// again after each stake change this node sends (check 7, #907).
type overlayCheckedStaking struct {
	staking.Contract
	check *chaincheck.OverlayCheck
}

func (s *overlayCheckedStaking) changed(err error) {
	if err == nil {
		s.check.Invalidate()
	}
}

func (s *overlayCheckedStaking) DepositStake(ctx context.Context, amount *big.Int) (common.Hash, error) {
	h, err := s.Contract.DepositStake(ctx, amount)
	s.changed(err)
	return h, err
}

func (s *overlayCheckedStaking) ChangeStakeOverlay(ctx context.Context, nonce common.Hash) (common.Hash, error) {
	h, err := s.Contract.ChangeStakeOverlay(ctx, nonce)
	s.changed(err)
	return h, err
}

func (s *overlayCheckedStaking) WithdrawStake(ctx context.Context) (common.Hash, error) {
	h, err := s.Contract.WithdrawStake(ctx)
	s.changed(err)
	return h, err
}

// UpdateHeight sends manageStake with the node's overlay nonce when the
// height changed, so it is a stake change too.
func (s *overlayCheckedStaking) UpdateHeight(ctx context.Context) (common.Hash, bool, error) {
	h, updated, err := s.Contract.UpdateHeight(ctx)
	if updated {
		s.changed(err)
	}
	return h, updated, err
}

func (s *overlayCheckedStaking) MigrateStake(ctx context.Context) (common.Hash, error) {
	h, err := s.Contract.MigrateStake(ctx)
	s.changed(err)
	return h, err
}

// activeVersion is the index of the Redistribution version of the round
// of head, with roundLength (152 when not known); 0 without a head.
func activeVersion(versions []config.ContractVersion, head *types.Header, roundLength uint64) int {
	if head == nil || head.Number == nil || len(versions) == 0 {
		return 0
	}
	if roundLength == 0 {
		roundLength = storageincentives.DefaultBlocksPerRound
	}
	return config.VersionIndex(versions, head.Number.Uint64()/roundLength)
}

// parseABIOrEmpty parses an ABI; an empty string, as on a chain without
// compiled-in contracts, is an empty ABI, as before.
func parseABIOrEmpty(raw string) abi.ABI {
	if raw == "" {
		return abi.ABI{}
	}
	return abiutil.MustParseABI(raw)
}

// startCheckRoundLength is the round length the start checks pick the
// active Redistribution version with: the round tracker's when known,
// otherwise the startup length (persisted, or 152).
func startCheckRoundLength(t *storageincentives.RoundTracker, persisted storageincentives.ChainState, havePersisted bool) uint64 {
	if t != nil {
		if l := t.Length(); l != 0 {
			return l
		}
	}
	return startupRoundLength(persisted, havePersisted)
}
