// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/failover"
)

// chainView is what GET /chain reports, read from values the node already
// holds (#916, docs/experiments/chain-state-api/spec.md, section 7). It
// makes no chain call: from the chain backend it reads only the block
// times the backend measured and the failover position. It changes
// nothing the node does.
type chainView struct {
	networkID         uint64
	chainID           int64
	profile           chainprofile.Profile
	chainCfg          config.ChainConfig
	backend           transaction.Backend
	configured        time.Duration // Options.BlockTime
	explicit          bool          // Options.BlockTimeSet
	confirmationDepth uint64
	// the storage incentives; nil on a node that does not run them
	rounds     *storageincentives.RoundTracker
	blockOrder *storageincentives.BlockOrder
	revealer   *storageincentives.Revealer
	failures   *chaincheck.Failures
	report     *startCheckReport

	// set after the view is handed to the API, so read atomically
	lottery  atomic.Pointer[lotteryStatusRef]
	snapshot atomic.Bool
}

// lotteryStatus is the agent's Status, the round GET
// /redistributionstate reports: one local state-store read.
type lotteryStatus interface {
	Status() (*storageincentives.Status, error)
}

type lotteryStatusRef struct {
	status lotteryStatus
}

// rpcPosition is the failover backend's position; the plain backend has
// none.
type rpcPosition interface {
	ActiveIndex() int
	Len() int
}

var _ rpcPosition = (*failover.Backend)(nil)

// setAgent gives the view the agent, once it is built; nil is ignored.

// Sources of the block time in use, as GET /chain reports them.
const (
	blockTimeSourceExplicit = "explicit"
	blockTimeSourceMeasured = "measured"
	blockTimeSourceFallback = "fallback"
)

func (v *chainView) setAgent(a *storageincentives.Agent) {
	if v == nil || a == nil {
		return
	}
	v.setLotteryStatus(a)
}

func (v *chainView) setLotteryStatus(s lotteryStatus) {
	v.lottery.Store(&lotteryStatusRef{status: s})
}

// setSnapshotUsed records whether batchservice.New rebuilt the batch store
// from the embedded postage snapshot.
func (v *chainView) setSnapshotUsed(loaded bool) {
	if v == nil {
		return
	}
	v.snapshot.Store(loaded)
}

func u64Ptr(v uint64) *uint64 { return &v }

func nonZero(v uint64) *uint64 {
	if v == 0 {
		return nil
	}
	return &v
}

func durPtr(d time.Duration) *time.Duration {
	if d <= 0 {
		return nil
	}
	return &d
}

// ChainInfo implements api.ChainInfoSource.
func (v *chainView) ChainInfo() api.ChainInfo {
	checks := v.report.state()
	info := api.ChainInfo{
		ChainID:   v.chainID,
		NetworkID: v.networkID,
		Profile:   api.ChainProfile{Name: v.profile.Name, Source: string(v.profile.Source), Status: v.profile.Status},
		RPC:       v.rpc(),
		BlockTime: v.blockTime(checks.measuredBlockTime),
		Contracts: v.contracts(checks.storagePriceOracle),
		Postage:   api.ChainPostage{ConfirmationDepth: v.confirmationDepth, SnapshotUsedAtStart: v.snapshot.Load()},
		Checks:    v.checks(checks),
	}
	if v.rounds != nil {
		info.Round = v.round(info.BlockTime.InUse)
		info.Lottery = v.lotteryInfo()
		if v.blockOrder != nil {
			bo := &api.ChainBlockOrder{StepBack: v.blockOrder.StepBackState()}
			if h, ok := v.blockOrder.Highest(); ok {
				bo.HighestHead = u64Ptr(h)
			}
			info.BlockOrder = bo
		}
	}
	return info
}

func (v *chainView) rpc() api.ChainRPC {
	if p, ok := v.backend.(rpcPosition); ok {
		return api.ChainRPC{Endpoints: p.Len(), Active: p.ActiveIndex() + 1}
	}
	return api.ChainRPC{Endpoints: 1, Active: 1}
}

// blockTime reads the span value once and applies the order of
// blockTimeFunc to it, so the source and the value in use always agree;
// the lottery steps follow stepBlockTimeFunc's order on the window value.
func (v *chainView) blockTime(checked time.Duration) api.ChainBlockTime {
	var span, window time.Duration
	if t, ok := v.backend.(transaction.BlockTimer); ok {
		span = t.AverageBlockTime()
	}
	if t, ok := v.backend.(transaction.WindowBlockTimer); ok {
		window = t.WindowBlockTime()
	}
	bt := api.ChainBlockTime{
		Configured:     v.configured,
		Explicit:       v.explicit,
		Span:           durPtr(span),
		Window:         durPtr(window),
		CheckedAtStart: durPtr(checked),
	}
	switch {
	case v.explicit:
		bt.InUse, bt.Source = v.configured, blockTimeSourceExplicit
	case span > 0:
		bt.InUse, bt.Source = span, blockTimeSourceMeasured
	default:
		bt.InUse, bt.Source = v.configured, blockTimeSourceFallback
	}
	switch {
	case v.explicit:
		bt.LotteryStep = v.configured
	case window > 0:
		bt.LotteryStep = window
	default:
		bt.LotteryStep = v.configured
	}
	return bt
}

func (v *chainView) round(inUse time.Duration) *api.ChainRound {
	si := v.profile.StorageIncentives
	src, at := v.rounds.Source()
	r := &api.ChainRound{
		Auto:                     si.Auto,
		Source:                   string(src),
		ConfirmedAtBlock:         nonZero(at),
		Stopped:                  v.rounds.Stopped(),
		PhaseCheckBlocks:         v.rounds.PhaseCheckBlocks(),
		SampleBudgetWarningShare: si.SampleBudgetWarning,
	}
	if !si.Auto {
		r.ConfiguredLength = u64Ptr(si.BlocksPerRound)
	}
	if m, ok := v.rounds.LastMismatchRound(); ok {
		r.LastMismatchRound = u64Ptr(m)
	}
	if l := v.lengthInUse(); l != 0 {
		r.Length = u64Ptr(l)
		revealStart, claimStart := storageincentives.PhaseOffsets(l)
		r.RevealStartOffset, r.ClaimStartOffset = u64Ptr(revealStart), u64Ptr(claimStart)
		budget := storageincentives.SamplingBudgetBlocks(l)
		r.SamplingBudgetBlocks = u64Ptr(budget)
		d := time.Duration(budget) * inUse
		r.SamplingBudget = &d
	}
	return r
}

// lengthInUse is the round length of the epoch of the lottery's last
// block (#1026); epoch 0's, 0 while not known, before the lottery has a
// block.
func (v *chainView) lengthInUse() uint64 {
	sched := v.rounds.Schedule()
	if ref := v.lottery.Load(); ref != nil {
		if st, err := ref.status.Status(); err == nil && st != nil {
			if e, _, ok := sched.At(st.Block); ok {
				return sched.Length(e)
			}
		}
	}
	return sched.Length(0)
}

func (v *chainView) lotteryInfo() *api.ChainLottery {
	l := &api.ChainLottery{}
	var block uint64
	if ref := v.lottery.Load(); ref != nil {
		if st, err := ref.status.Status(); err == nil && st != nil {
			l.Round = u64Ptr(st.Round)
			block = st.Block
		}
	}
	if versions := v.chainCfg.RedistributionVersions; l.Round != nil && len(versions) > 0 {
		// the version of the round of the last block, under the round
		// schedule; a round number alone is ambiguous once it falls
		// (#1026)
		i := config.VersionIndex(versions, *l.Round)
		if sched := v.rounds.Schedule(); sched.Epochs() > 1 {
			if e, r, ok := sched.At(block); ok {
				i = config.VersionIndexIn(versions, e, r)
			}
		}
		l.ActiveRedistributionVersion = &i
		// a version that starts a new round length has a switch block
		// instead of a switch round
		if i+1 < len(versions) {
			if next := versions[i+1]; next.FromBlock != 0 {
				l.NextSwitchBlock = u64Ptr(next.FromBlock)
			} else {
				l.NextSwitchRound = u64Ptr(next.FromRound)
			}
		}
	}
	if v.revealer != nil {
		// takes the revealer's commitGate only, no other lock (spec
		// section 7)
		cw := v.revealer.CommittingWith()
		l.CommittingWith = &api.ChainCommittingWith{
			RoundLength:      cw.RoundLength,
			ChainID:          cw.ChainID,
			Redistribution:   cw.RedistributionAddress,
			ConfirmedAtBlock: nonZero(cw.ConfirmedAtBlock),
		}
	}
	return l
}

func contractVersionsOf(vs []config.ContractVersion, name func(string) string) []api.ChainContractVersion {
	out := make([]api.ChainContractVersion, 0, len(vs))
	for i, c := range vs {
		v := api.ChainContractVersion{Version: i, Address: c.Address, ABI: name(c.ABI), FromRound: c.FromRound}
		if c.FromBlock != 0 {
			v.FromBlock, v.RoundLength = u64Ptr(c.FromBlock), u64Ptr(c.RoundLength)
		}
		out = append(out, v)
	}
	return out
}

func (v *chainView) contracts(readAtStart *common.Address) api.ChainContracts {
	c := api.ChainContracts{
		Redistribution:         contractVersionsOf(v.chainCfg.RedistributionVersions, chainprofile.RedistributionABIName),
		Staking:                contractVersionsOf(v.chainCfg.StakingVersions, chainprofile.StakingABIName),
		PostageStamp:           v.chainCfg.PostageStampAddress,
		PostageStampStartBlock: v.chainCfg.PostageStampStartBlock,
		Token:                  v.chainCfg.TokenContractAddress,
	}
	switch {
	case v.profile.Contracts.StoragePriceOracle != nil:
		a := *v.profile.Contracts.StoragePriceOracle
		c.StoragePriceOracle, c.StoragePriceOracleSource = &a, "configured"
	case readAtStart != nil:
		c.StoragePriceOracle, c.StoragePriceOracleSource = readAtStart, "read-at-start"
	}
	return c
}

func (v *chainView) checks(s startCheckState) api.ChainChecks {
	c := api.ChainChecks{
		StartComplete: s.complete,
		AtStart:       make(map[string]string, len(chaincheck.Names())),
		Failures:      make(map[string]uint64, len(chaincheck.Names())),
	}
	for _, n := range chaincheck.Names() {
		o, ok := s.outcomes[n]
		if !ok {
			o = chaincheck.OutcomeNotRun
		}
		c.AtStart[n] = o
		c.Failures[n] = uint64(v.failures.Count(n))
	}
	return c
}
