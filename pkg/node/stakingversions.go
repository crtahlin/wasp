// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
)

// msgSetNotPlayed is the error line of a contract set that is not played
// because its links disagree.
const msgSetNotPlayed = "not playing a round of a redistribution contract version whose links disagree with its contract set; an owed reveal is still sent"

// linkStatus is what the node knows about one Redistribution version's
// links in this run.
type linkStatus int

const (
	linkUnknown linkStatus = iota
	linkAgreed
	linkDisagreed
)

// contractLinks keeps the link check of each contract set (#1025, the #914
// spec, section 1): whether each Redistribution version's Stakes(),
// PostageContract() and, when contracts.storage-price-oracle is set,
// OracleContract() answer its set's contracts, and whether each staking
// version's link check passed, which the deposit target's trust condition
// reads. The start checks seed it; a version they did not settle is read
// before the first commit in its set, and on demand for a staking version.
type contractLinks struct {
	caller   chaincheck.Caller
	cfg      config.ChainConfig
	oracle   *common.Address
	logger   log.Logger
	failures *chaincheck.Failures
	abis     []abi.ABI
	// stakingABIs are the staking versions' ABIs, for the oracle read
	stakingABIs []abi.ABI

	mu sync.Mutex
	// active is the Redistribution version the start checks checked as
	// active, -1 when they did not run
	active    int
	redist    map[int]linkStatus
	stakingOK map[int]bool
	logged    map[int]bool
	// oraclesRead marks each Redistribution version whose set's two
	// OracleContract() answers were read at its first play (#1042)
	oraclesRead map[int]bool
}

func newContractLinks(caller chaincheck.Caller, cfg config.ChainConfig, oracle *common.Address, logger log.Logger, failures *chaincheck.Failures) *contractLinks {
	l := &contractLinks{
		caller:    caller,
		cfg:       cfg,
		oracle:    oracle,
		logger:    logger,
		failures:  failures,
		active:    -1,
		redist:    make(map[int]linkStatus),
		stakingOK: make(map[int]bool),
		logged:    make(map[int]bool),

		oraclesRead: make(map[int]bool),
	}
	for _, v := range cfg.RedistributionVersions {
		l.abis = append(l.abis, parseABIOrEmpty(v.ABI))
	}
	for _, v := range cfg.StakingVersions {
		l.stakingABIs = append(l.stakingABIs, parseABIOrEmpty(v.ABI))
	}
	return l
}

// redistIndex is the index of the Redistribution version at addr.
func (l *contractLinks) redistIndex(addr common.Address) (int, bool) {
	for i, v := range l.cfg.RedistributionVersions {
		if v.Address == addr {
			return i, true
		}
	}
	return 0, false
}

// seed takes what the start checks found. Its first link is the active
// version's.
func (l *contractLinks) seed(res chaincheck.Result) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for n, link := range res.Links {
		i, ok := l.redistIndex(link.Redistribution)
		if !ok {
			continue
		}
		if n == 0 {
			l.active = i
		}
		switch {
		case link.Disagreed:
			l.redist[i] = linkDisagreed
		case link.StakesAgreed:
			l.redist[i] = linkAgreed
		}
		for s, v := range l.cfg.StakingVersions {
			if link.StakesAgreed && link.Staking == v.Address && l.stakingRedistIndex(s) == i {
				l.stakingOK[s] = true
			}
		}
	}
}

// stakingRedistIndex is the Redistribution version of staking version s's
// switch point, whose Stakes() must name it: the entry from the same
// block for a from-block staking entry (#1026), otherwise the version of
// its round.
func (l *contractLinks) stakingRedistIndex(s int) int {
	v := l.cfg.StakingVersions[s]
	if v.FromBlock != 0 {
		for j, r := range l.cfg.RedistributionVersions {
			if r.FromBlock == v.FromBlock {
				return j
			}
		}
	}
	return config.VersionIndex(l.cfg.RedistributionVersions, v.FromRound)
}

// stakingLinked reports whether staking version s's link check has passed
// in this run, reading Stakes() of the Redistribution of its switch point
// when it has not yet. Only a pass is kept.
func (l *contractLinks) stakingLinked(ctx context.Context, s int) bool {
	l.mu.Lock()
	ok := l.stakingOK[s]
	l.mu.Unlock()
	if ok {
		return true
	}
	r := l.stakingRedistIndex(s)
	rv := l.cfg.RedistributionVersions[r]
	got, err := chaincheck.ReadAddress(ctx, l.caller, rv.Address, l.abis[r], "Stakes")
	if err != nil {
		l.logger.Debug("staking version link not read", "version", s, "redistribution", rv.Address, "error", err)
		return false
	}
	if got != l.cfg.StakingVersions[s].Address {
		return false
	}
	l.mu.Lock()
	l.stakingOK[s] = true
	l.mu.Unlock()
	return true
}

// setMayPlay reports whether the node may play a round of Redistribution
// version r. The active version at start is settled by the start checks,
// which refuse the start on a disagreement. Another version whose links
// disagreed is not played; one not settled is read now, and a read that
// fails lets the node play, as a failed start check read does. At the
// first play of a set other than the active one, the node warns once when
// its staking contract reads another price oracle than its
// Redistribution; that does not stop play (#1042).
func (l *contractLinks) setMayPlay(ctx context.Context, set config.ContractSet) bool {
	r := set.RedistributionIndex
	l.mu.Lock()
	status, active := l.redist[r], l.active
	l.mu.Unlock()
	switch {
	case status == linkDisagreed:
		l.logOnce(r, msgSetNotPlayed, set)
		return false
	case r == active:
		return true
	case status == linkAgreed:
		l.warnOracles(ctx, set)
		return true
	}
	status, err := l.readSet(ctx, set)
	if err != nil {
		l.logger.Error(err, "the links of a redistribution contract version could not be read; playing as before this check", "version", r, "redistribution", set.Redistribution.Address)
		l.warnOracles(ctx, set)
		return true
	}
	l.mu.Lock()
	l.redist[r] = status
	l.mu.Unlock()
	if status == linkDisagreed {
		l.failures.Fail(chaincheck.ContractLinks)
		l.logOnce(r, msgSetNotPlayed, set)
		return false
	}
	l.warnOracles(ctx, set)
	return true
}

// warnOracles reads the OracleContract() of a set's Redistribution and
// staking contracts once and warns when they differ (#1042). The chain
// allows it, so it neither stops play nor counts a failure. A read that
// fails is tried again at the next play.
func (l *contractLinks) warnOracles(ctx context.Context, set config.ContractSet) {
	r := set.RedistributionIndex
	l.mu.Lock()
	done := l.oraclesRead[r]
	l.mu.Unlock()
	if done || set.StakingIndex >= len(l.stakingABIs) {
		return
	}
	rOracle, err := chaincheck.ReadAddress(ctx, l.caller, set.Redistribution.Address, l.abis[r], "OracleContract")
	if err != nil {
		l.logger.Debug("price oracle of a redistribution contract version not read", "version", r, "redistribution", set.Redistribution.Address, "error", err)
		return
	}
	sOracle, err := chaincheck.ReadAddress(ctx, l.caller, set.Staking.Address, l.stakingABIs[set.StakingIndex], "OracleContract")
	if err != nil {
		l.logger.Debug("price oracle of a staking contract version not read", "version", set.StakingIndex, "staking", set.Staking.Address, "error", err)
		return
	}
	l.mu.Lock()
	done = l.oraclesRead[r]
	l.oraclesRead[r] = true
	l.mu.Unlock()
	if !done && rOracle != sOracle {
		chaincheck.WarnOraclesDiffer(l.logger, set.Redistribution.Address, rOracle, set.Staking.Address, sOracle)
	}
}

// readSet reads the links of a contract set's Redistribution.
func (l *contractLinks) readSet(ctx context.Context, set config.ContractSet) (linkStatus, error) {
	a := l.abis[set.RedistributionIndex]
	addr := set.Redistribution.Address
	want := []struct {
		method string
		addr   common.Address
	}{
		{"Stakes", set.Staking.Address},
		{"PostageContract", l.cfg.PostageStampAddress},
	}
	if l.oracle != nil {
		want = append(want, struct {
			method string
			addr   common.Address
		}{"OracleContract", *l.oracle})
	}
	status := linkAgreed
	for _, w := range want {
		got, err := chaincheck.ReadAddress(ctx, l.caller, addr, a, w.method)
		if err != nil {
			return linkUnknown, fmt.Errorf("Redistribution.%s() at %s: %w", w.method, addr, err)
		}
		if got != w.addr {
			l.logger.Error(nil, "a link of a redistribution contract version disagrees with its contract set", "redistribution", addr, "read", w.method, "answered", got, "configured", w.addr)
			status = linkDisagreed
		}
	}
	if status == linkAgreed {
		l.mu.Lock()
		l.stakingOK[set.StakingIndex] = true
		l.mu.Unlock()
	}
	return status, nil
}

func (l *contractLinks) logOnce(r int, msg string, set config.ContractSet) {
	l.mu.Lock()
	done := l.logged[r]
	l.logged[r] = true
	l.mu.Unlock()
	if !done {
		l.logger.Error(nil, msg, "version", r, "redistribution", set.Redistribution.Address, "staking", set.Staking.Address)
	}
}

// contractSetGate is the agent's gate before a sample, a commit and a
// claim (#1025): the round's contract set must have links that agree, and
// the overlay staked in the round's staking contract must be the node's
// (check 7). It implements storageincentives.RoundGate.
type contractSetGate struct {
	cfg      config.ChainConfig
	schedule func() config.Schedule
	links    *contractLinks
	overlays []*chaincheck.OverlayCheck
}

// MayPlay is the gate without a round: the overlay check of version 0. The
// agent always asks MayPlayRound.
func (g *contractSetGate) MayPlay(ctx context.Context) bool {
	return g.overlays[0].MayPlay(ctx)
}

// MayPlayRound implements storageincentives.RoundGate.
func (g *contractSetGate) MayPlayRound(ctx context.Context, epoch int, round uint64) bool {
	set := g.cfg.ContractSetIn(g.schedule(), epoch, round)
	if len(g.cfg.RedistributionVersions) > 1 && !g.links.setMayPlay(ctx, set) {
		return false
	}
	return g.overlays[set.StakingIndex].MayPlay(ctx)
}

// stakingClients builds one staking client per listed version, as Bee
// v2.8.5 does (node.go 1332-1341), each wrapped so that the overlay check
// of its version reads again after a stake change the node sends. checks
// is empty on a node that does not play.
func stakingClients(versions []config.ContractVersion, build func(config.ContractVersion) staking.Contract, check func(config.ContractVersion) *chaincheck.OverlayCheck) ([]staking.Contract, []*chaincheck.OverlayCheck) {
	clients := make([]staking.Contract, len(versions))
	var checks []*chaincheck.OverlayCheck
	for i, v := range versions {
		clients[i] = build(v)
		if check != nil {
			c := check(v)
			checks = append(checks, c)
			clients[i] = &overlayCheckedStaking{Contract: clients[i], check: c}
		}
	}
	return clients, checks
}

// startupStakeInputs is what the start-up stake updates need.
type startupStakeInputs struct {
	versions       *staking.Versions
	nonce          common.Hash
	changedOverlay bool
	doubling       uint8
}

// startupStakeUpdates sends the start-up stake updates, ChangeStakeOverlay
// and UpdateHeight, which are manageStake with amount 0: no BZZ moves, but
// lastUpdatedBlockNumber is reset (#914 spec, section 2.1). They run on the
// staking version of the current round with today's error handling, unless
// that version comes from a profile entry beyond the compiled-in list,
// where they are left to the operator with a warning. On the next listed
// version they run only while its switch point is more than
// staking.DepositLeadRounds rounds away, the node has stake there and that
// version is trusted; otherwise a warning names the update. No other
// version is updated, and nothing on a version other than the current one
// refuses the start. It returns the current version and whether the node
// has stake in it.
func startupStakeUpdates(ctx context.Context, logger log.Logger, in startupStakeInputs) (staking.Target, bool, error) {
	cur, err := in.versions.Current(ctx)
	if errors.Is(err, staking.ErrRoundUnknown) {
		// auto round length not learned yet, with more than one staking
		// version: which one is current is not known, so nothing is sent
		logger.Warning("start-up stake updates not sent: the round length is not known yet, so neither is the staking version of the current round; send them yourself if they are needed", "versions", in.versions.Len())
		return cur, false, nil
	}
	if err != nil {
		return cur, false, fmt.Errorf("staking version of the current round: %w", err)
	}
	stake, err := cur.Contract.GetPotentialStake(ctx)
	if err != nil {
		return cur, false, fmt.Errorf("get potential stake: %w", err)
	}
	staked := stake.Sign() > 0
	switch {
	case !staked:
	case in.versions.FromCompiledList(cur.Index):
		if err := updateStake(ctx, logger, cur, stake, in); err != nil {
			return cur, staked, err
		}
	default:
		logger.Warning("start-up stake updates are not sent to the current staking version: it comes from a profile entry beyond the compiled-in list; send them yourself if they are needed", "version", cur.Index, "address", cur.Address)
	}

	next := cur.Index + 1
	if next >= in.versions.Len() {
		return cur, staked, nil
	}
	t := in.versions.Version(next)
	warn := func(why string, kv ...any) {
		logger.Warning("start-up stake update on the next staking version not sent: "+why, append([]any{"version", t.Index, "address", t.Address}, kv...)...)
	}
	nextStake, err := t.Contract.GetPotentialStake(ctx)
	if err != nil {
		warn("its stake could not be read", "error", err)
		return cur, staked, nil
	}
	if nextStake.Sign() <= 0 {
		return cur, staked, nil
	}
	within, err := in.versions.WithinLead(ctx, t.Index)
	if err != nil {
		warn("the current round is not known", "error", err)
		return cur, staked, nil
	}
	if within {
		warn(fmt.Sprintf("its switch point is %d rounds away or less, and an update now would delay the first play on it; send the update yourself if it is needed", staking.DepositLeadRounds))
		return cur, staked, nil
	}
	if !in.versions.Trusted(ctx, t.Index) {
		warn("it is not a compiled-in staking contract with a passed link check; send the update yourself if it is needed")
		return cur, staked, nil
	}
	if paused, err := t.Contract.Paused(ctx); err != nil || paused {
		warn("the contract is paused or its state could not be read", "paused", paused, "error", err)
		return cur, staked, nil
	}
	if frozen, err := in.versions.FrozenNow(ctx, t); err != nil || frozen {
		warn("the node is frozen there or the freeze could not be read", "frozen", frozen, "error", err)
		return cur, staked, nil
	}
	if err := updateStake(ctx, logger, t, nextStake, in); err != nil {
		warn("the update failed", "error", err)
	}
	return cur, staked, nil
}

// updateStake is the start-up update of one version, as before staking
// versions: the overlay when it changed, then the height when the stake
// covers it.
func updateStake(ctx context.Context, logger log.Logger, t staking.Target, stake *big.Int, in startupStakeInputs) error {
	if in.changedOverlay {
		logger.Debug("changing overlay address in staking contract", "version", t.Index)
		tx, err := t.Contract.ChangeStakeOverlay(ctx, in.nonce)
		if err != nil {
			return fmt.Errorf("cannot change staking overlay address: %v", err.Error())
		}
		logger.Info("overlay address changed in staking contract", "transaction", tx)
	}

	// Check if the staked amount is sufficient to cover the additional neighborhoods.
	// The staked amount must be at least 2^h * MinimumStake.
	minStake := big.NewInt(0).Mul(big.NewInt(1<<in.doubling), staking.MinimumStakeAmount)
	if in.doubling > 0 && stake.Cmp(minStake) < 0 {
		logger.Warning("staked amount does not sufficiently cover the additional reserve capacity. On-chain height update will be skipped. Node will start, but storage incentives may not function for this capacity.", "missing_stake", new(big.Int).Sub(minStake, stake))
		return nil
	}
	// make sure that the staking contract has the up to date height
	tx, updated, err := t.Contract.UpdateHeight(ctx)
	if err != nil {
		return fmt.Errorf("update height in staking contract: %w", err)
	}
	if updated {
		logger.Info("updated new reserve capacity doubling height in the staking contract", "transaction", tx, "new_height", in.doubling)
	}
	return nil
}

// stakingSchedule is the round schedule of the staking selection (#1025,
// #1026): the round tracker's once it knows epoch 0's length, otherwise
// the schedule of a stated blocks-per-round over the redistribution list.
// With auto and no learned length there is none, so no version is picked
// on a guessed length: a request without a version answers that the round
// is not known yet, and the start-up updates are left to the operator.
// Profiles refuse auto next to a from-block entry (ErrAutoWithEpochs), so
// an auto schedule has one epoch.
func stakingSchedule(si chainprofile.StorageIncentives, redistribution []config.ContractVersion, tracker func() (config.Schedule, bool)) func() (config.Schedule, bool) {
	var stated config.Schedule
	statedOK := false
	if !si.Auto && si.BlocksPerRound != 0 {
		if s, err := config.ScheduleOf(si.BlocksPerRound, redistribution); err == nil {
			stated, statedOK = s, true
		}
	}
	return func() (config.Schedule, bool) {
		if tracker != nil {
			if s, ok := tracker(); ok && s.Length(0) != 0 {
				return s, true
			}
		}
		return stated, statedOK
	}
}

// stakeSwitchWarner logs, once per round from DepositLeadRounds rounds
// before a staking switch, that the node has no stake in the version that
// plays from it (#914 spec, section 2.1).
type stakeSwitchWarner struct {
	versions *staking.Versions
	logger   log.Logger

	warned     bool
	lastEpoch  int
	lastWarned uint64
}

// check logs the warning when it is due and has not been logged in this
// round yet.
func (w *stakeSwitchWarner) check(ctx context.Context) {
	n, due, err := w.versions.UpcomingSwitch(ctx)
	if err != nil {
		w.logger.Debug("staking switch warning not checked", "error", err)
		return
	}
	if !due || (w.warned && w.lastEpoch == n.Epoch && w.lastWarned == n.Round) {
		return
	}
	w.warned, w.lastEpoch, w.lastWarned = true, n.Epoch, n.Round
	w.logger.Warning("staking switch coming: this node has no stake in the staking contract that plays from the switch round, so it will not play from then on; a deposit made now can first play in earliest_round",
		"epoch", n.Epoch, "round", n.Round, "switch_epoch", n.SwitchEpoch, "switch_round", n.SwitchRound, "version", n.Version, "address", n.Address, "earliest_epoch", n.EarliestEpoch, "earliest_round", n.EarliestRound)
}

// watchStakeSwitch runs the warner until ctx ends, checking about once a
// block. With one staking version there is nothing to watch.
func watchStakeSwitch(ctx context.Context, w *stakeSwitchWarner, blockTime func() time.Duration) {
	if w.versions.Len() < 2 {
		return
	}
	for {
		w.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(blockTime(), time.Second)):
		}
	}
}

// owedRevealOf is the reveal the lottery owes, for the staking migrate
// guard: its round, the round's first block and the last block of its
// reveal phase (#1025 with #1026). A round of a later epoch is stored with
// its own length; a round of epoch 0 has epoch 0's length, length0.
func owedRevealOf(owed func() (uint64, bool), stored func(uint64) uint64, length0 func() uint64) func() (round, firstBlock, lastRevealBlock uint64, ok bool) {
	return func() (uint64, uint64, uint64, bool) {
		r, ok := owed()
		if !ok {
			return 0, 0, 0, false
		}
		l := stored(r)
		if l == 0 {
			l = length0()
		}
		return r, r * l, storageincentives.LastRevealBlock(r, l), true
	}
}
