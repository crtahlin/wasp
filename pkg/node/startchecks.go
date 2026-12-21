// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"math/big"
	"strings"
	"sync"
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
// refuse. Each Redistribution version's links are checked against its own
// contract set's staking contract, and the staking contract checked as the
// node's is the active set's (#1025); a pinned
// contracts.bytecode-hashes.staking applies to staking version 0 only.
func runStartChecks(ctx context.Context, logger log.Logger, backend chaincheck.Backend, chainCfg config.ChainConfig, profile chainprofile.Profile, explicitBlockTime time.Duration, explicit, lottery bool, roundLength uint64, failures *chaincheck.Failures, report *startCheckReport) (chaincheck.Result, error) {
	versions := chainCfg.RedistributionVersions
	var head *types.Header
	if len(versions) > 1 {
		if h, err := backend.HeaderByNumber(ctx, nil); err == nil && h != nil {
			head = h
		}
	}
	active := activeVersion(versions, head, roundLength)
	activeStaking := 0
	if len(versions) > 0 && len(chainCfg.StakingVersions) > 0 {
		activeStaking = config.StakingIndexOf(chainCfg.StakingVersions, versions[active])
	}
	hashes := make(map[string][32]byte, len(profile.Contracts.BytecodeHashes))
	for k, v := range profile.Contracts.BytecodeHashes {
		if (k != chaincheck.ContractRedistribution || active == 0) && (k != chaincheck.ContractStaking || activeStaking == 0) {
			hashes[k] = v
		}
	}
	var others []chaincheck.ContractRef
	for i, v := range versions {
		if i == active {
			continue
		}
		// each version is checked against the staking contract of its
		// own contract set (#1025)
		st := setStaking(chainCfg, v)
		ref := chaincheck.ContractRef{Address: v.Address, ABI: abiutil.MustParseABI(v.ABI), Staking: st.Address, StakingABI: parseABIOrEmpty(st.ABI)}
		if pin, ok := profile.Contracts.BytecodeHashes[chaincheck.ContractRedistribution]; ok && i == 0 {
			ref.BytecodeHash = &pin
		}
		others = append(others, ref)
	}
	var redistribution, staking config.ContractVersion
	if len(versions) > 0 {
		redistribution = versions[active]
		staking = setStaking(chainCfg, redistribution)
	} else if len(chainCfg.StakingVersions) > 0 {
		staking = chainCfg.StakingVersions[0]
	}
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
		// each outcome as it happens, for GET /chain (#916)
		OnOutcome: report.record,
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
// one info line (spec section 12), and each check's outcome as it runs,
// for GET /chain (#916). The node writes it while NewBee runs and the API
// reads it at the same time, so every access holds mu.
type startCheckReport struct {
	mu      sync.Mutex
	passed  []string
	notRead []string
	// warnings are the disagreements of the other listed Redistribution
	// versions, which do not refuse the start (#947)
	warnings []string
	// byCheck is each check's outcome so far; it only moves up, in the
	// order of outcomeRank
	byCheck map[string]string
	// measuredBlockTime is what check 12 measured, 0 when it did not
	measuredBlockTime time.Duration
	// storagePriceOracle is what Redistribution.OracleContract() answered
	// in check 3; nil when it was not read
	storagePriceOracle *common.Address
	// complete is set when the report is logged, at the end of the start
	complete bool
}

// outcomeRank orders the outcomes; an outcome only moves up, as the start
// checks order theirs (pkg/chaincheck, run.set).
var outcomeRank = map[string]int{
	chaincheck.OutcomePassed:    1,
	chaincheck.OutcomeNotRead:   2,
	chaincheck.OutcomeDisagreed: 3,
	chaincheck.OutcomeRefused:   4,
}

// setLocked records an outcome; r.mu is held.
func (r *startCheckReport) setLocked(check, outcome string) {
	if r.byCheck == nil {
		r.byCheck = make(map[string]string)
	}
	if outcomeRank[outcome] > outcomeRank[r.byCheck[check]] {
		r.byCheck[check] = outcome
	}
}

// record records one check's outcome as it happens; the start checks call
// it through chaincheck.StartOptions.OnOutcome. A nil report records
// nothing.
func (r *startCheckReport) record(check, outcome string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setLocked(check, outcome)
}

func (r *startCheckReport) add(res chaincheck.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passed = append(r.passed, res.Passed...)
	r.notRead = append(r.notRead, res.NotRead...)
	r.warnings = append(r.warnings, res.Warnings...)
	for _, c := range res.Passed {
		r.setLocked(c, chaincheck.OutcomePassed)
	}
	for _, c := range res.NotRead {
		r.setLocked(c, chaincheck.OutcomeNotRead)
	}
	if res.MeasuredBlockTime > 0 {
		r.measuredBlockTime = res.MeasuredBlockTime
	}
	if res.StoragePriceOracle != nil {
		a := *res.StoragePriceOracle
		r.storagePriceOracle = &a
	}
}

func (r *startCheckReport) pass(checks ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passed = append(r.passed, checks...)
	for _, c := range checks {
		r.setLocked(c, chaincheck.OutcomePassed)
	}
}

func (r *startCheckReport) unread(checks ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notRead = append(r.notRead, checks...)
	for _, c := range checks {
		r.setLocked(c, chaincheck.OutcomeNotRead)
	}
}

// refuse records a check that answered, disagreed and refused the start;
// the refusal itself is raised by the caller, as before.
func (r *startCheckReport) refuse(checks ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range checks {
		r.setLocked(c, chaincheck.OutcomeRefused)
	}
}

func (r *startCheckReport) overlay(o chaincheck.OverlayOutcome) {
	switch o {
	case chaincheck.OverlayAgrees:
		r.pass(chaincheck.Overlay)
	case chaincheck.OverlayNotRead:
		r.unread(chaincheck.Overlay)
	case chaincheck.OverlayDisagrees:
		// the overlay check disagrees without refusing the start; the info
		// line does not list it, GET /chain does
		r.record(chaincheck.Overlay, chaincheck.OutcomeDisagreed)
	}
}

// outcomes returns a copy of the outcomes so far.
func (r *startCheckReport) outcomes() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.byCheck))
	for k, v := range r.byCheck {
		out[k] = v
	}
	return out
}

// startCheckState is what GET /chain reads from the report.
type startCheckState struct {
	outcomes           map[string]string
	measuredBlockTime  time.Duration
	storagePriceOracle *common.Address
	complete           bool
}

func (r *startCheckReport) state() startCheckState {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := startCheckState{
		outcomes:          make(map[string]string, len(r.byCheck)),
		measuredBlockTime: r.measuredBlockTime,
		complete:          r.complete,
	}
	for k, v := range r.byCheck {
		s.outcomes[k] = v
	}
	if r.storagePriceOracle != nil {
		a := *r.storagePriceOracle
		s.storagePriceOracle = &a
	}
	return s
}

// log writes the one info line that lists the checks that ran and passed,
// and those whose reads failed, and marks the start checks complete.
func (r *startCheckReport) log(logger log.Logger) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.complete = true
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
// of head under the list's round schedule, with epoch 0's length
// roundLength (152 when not known); 0 without a head (#1026).
func activeVersion(versions []config.ContractVersion, head *types.Header, roundLength uint64) int {
	if head == nil || head.Number == nil || len(versions) == 0 {
		return 0
	}
	if roundLength == 0 {
		roundLength = storageincentives.DefaultBlocksPerRound
	}
	sched, err := config.ScheduleOf(roundLength, versions)
	if err != nil {
		// refused at load (rule V4); epoch 0 alone, as before
		return config.VersionIndex(versions, head.Number.Uint64()/roundLength)
	}
	return config.VersionIndexAt(versions, sched, head.Number.Uint64())
}

// setStaking is the staking version of the contract set that starts with
// the Redistribution version v: the one of v's switch point, which profile
// rule V2 makes a staking switch point too (#1025). It is version 0 of an
// empty list's zero entry.
func setStaking(cfg config.ChainConfig, v config.ContractVersion) config.ContractVersion {
	if len(cfg.StakingVersions) == 0 {
		return config.ContractVersion{}
	}
	return cfg.StakingVersions[config.StakingIndexOf(cfg.StakingVersions, v)]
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
