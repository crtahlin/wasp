// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package staking

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// DepositLeadRounds is how many rounds ahead the automatic deposit target
// looks: a deposit mined in round c can first play round c+3 or c+4, so the
// version of round c+4 is the first one in which a deposit made now is
// sure to count (#914 spec, section 2.2). It is a contract fact, not a
// tuning value.
const DepositLeadRounds = 4

var (
	// ErrUnknownVersion is a version index that the staking list does not
	// hold.
	ErrUnknownVersion = errors.New("unknown staking version")
	// ErrTargetPaused refuses a deposit to a paused staking contract before
	// it is sent: manageStake is whenNotPaused and would revert.
	ErrTargetPaused = errors.New("the staking contract of this version is paused")
	// ErrRoundUnknown is returned while the round length is not known, so
	// the round of a block, and with it the staking version, is not either.
	ErrRoundUnknown = errors.New("the round of the block is not known yet")
	// ErrRecoverFromDepositTarget refuses a stake recovery from the version
	// a deposit goes to now.
	ErrRecoverFromDepositTarget = errors.New("this staking version is the deposit target; recovering from it is refused")
	// ErrRedepositFrozen keeps a migrate recovery at "withdrawn": the node
	// is frozen on the redeposit target, where manageStake reverts.
	ErrRedepositFrozen = errors.New("the node is frozen on the redeposit target; the recovered stake stays in the wallet until a later call")
)

// ExplicitVersionError refuses a request without a version whose automatic
// target is not trusted (#914 spec, section 2.3). It names the version and
// asks for an explicit one.
type ExplicitVersionError struct {
	Index   int
	Address common.Address
	Reason  string
}

func (e *ExplicitVersionError) Error() string {
	return fmt.Sprintf("staking version %d (%s) %s; give the version explicitly with the version parameter", e.Index, e.Address, e.Reason)
}

// NotLinkedError refuses a request for a version whose link check has not
// passed in this run: no listed Redistribution contract answered Stakes()
// with its address, so no game reads that contract.
type NotLinkedError struct {
	Index   int
	Address common.Address
}

func (e *NotLinkedError) Error() string {
	return fmt.Sprintf("staking version %d (%s): its link check has not passed in this run, no listed redistribution contract answered Stakes() with this address", e.Index, e.Address)
}

// OwedRevealError refuses a migrate while a reveal is owed on a
// Redistribution contract linked to that staking contract: migrateStake
// deletes the entry, and the owed reveal would then lose the round's
// reward (#914 spec, section 2.3).
type OwedRevealError struct {
	Round      uint64
	AfterBlock uint64
}

func (e *OwedRevealError) Error() string {
	return fmt.Sprintf("a reveal is owed for round %d on a redistribution contract that reads this staking contract; the migrate is allowed after block %d", e.Round, e.AfterBlock)
}

// Target is one staking version a request goes to.
type Target struct {
	Index    int
	Address  common.Address
	Contract Contract
}

// VersionsOptions configure Versions.
type VersionsOptions struct {
	// Versions is the staking list and Contracts its clients, one per
	// version.
	Versions  []config.ContractVersion
	Contracts []Contract
	// Compiled is the compiled-in staking list of the chain; nil on a chain
	// config.GetByChainID does not know.
	Compiled []config.ContractVersion
	// Linked reports whether version i's link check has passed in this
	// run: the Redistribution of its switch point answered Stakes() with
	// its address. It may read the chain. Nil means never passed.
	Linked func(ctx context.Context, i int) bool
	// Head reads the latest block number.
	Head func(ctx context.Context) (uint64, error)
	// Schedule is the round schedule (#1026) with epoch 0's length known;
	// false while that length is not known (auto, not learned yet).
	Schedule func() (config.Schedule, bool)
	// Owed reports the reveal the node owes: its round, the round's first
	// block and the last block of its reveal phase. Nil, or false, when
	// none is owed.
	Owed func() (round, firstBlock, lastRevealBlock uint64, ok bool)
}

// Versions selects the staking contract of a round and of a stake request
// (wasp #1025, the #914 spec, section 2). With one version every selection
// is version 0, and no selection reads the chain, as before.
type Versions struct {
	o VersionsOptions
}

// NewVersions returns the staking contracts of a list. The list must pass
// config.ValidateContractVersions and have one client per entry.
func NewVersions(o VersionsOptions) (*Versions, error) {
	if err := config.ValidateContractVersions(o.Versions); err != nil {
		return nil, fmt.Errorf("staking versions: %w", err)
	}
	if len(o.Contracts) != len(o.Versions) {
		return nil, fmt.Errorf("staking versions: %d clients for %d versions", len(o.Contracts), len(o.Versions))
	}
	o.Versions = slices.Clone(o.Versions)
	o.Contracts = slices.Clone(o.Contracts)
	return &Versions{o: o}, nil
}

// SingleVersions is the one-version form around c, with a zero address:
// every request goes to c, as before staking versions.
func SingleVersions(c Contract) *Versions {
	return &Versions{o: VersionsOptions{
		Versions:  []config.ContractVersion{{}},
		Contracts: []Contract{c},
	}}
}

// Len is the number of versions.
func (v *Versions) Len() int { return len(v.o.Versions) }

// Version returns version i.
func (v *Versions) Version(i int) Target {
	return Target{Index: i, Address: v.o.Versions[i].Address, Contract: v.o.Contracts[i]}
}

// All returns every version, version 0 first.
func (v *Versions) All() []Target {
	out := make([]Target, v.Len())
	for i := range out {
		out[i] = v.Version(i)
	}
	return out
}

// Index returns the index of the version at addr.
func (v *Versions) Index(addr common.Address) (int, bool) {
	for i, ver := range v.o.Versions {
		if ver.Address == addr {
			return i, true
		}
	}
	return 0, false
}

// schedule is the round schedule, or ErrRoundUnknown.
func (v *Versions) schedule() (config.Schedule, error) {
	if v.o.Schedule == nil {
		return config.Schedule{}, ErrRoundUnknown
	}
	sched, ok := v.o.Schedule()
	if !ok {
		return config.Schedule{}, ErrRoundUnknown
	}
	return sched, nil
}

// ForBlock returns the staking version that plays the round block is in.
func (v *Versions) ForBlock(block uint64) (Target, error) {
	sched, err := v.schedule()
	if err != nil {
		return Target{}, err
	}
	i, ok := config.StakingIndexAt(v.o.Versions, sched, block)
	if !ok {
		return Target{}, ErrRoundUnknown
	}
	return v.Version(i), nil
}

// position is the latest block, its epoch and round, and the schedule.
type position struct {
	head  uint64
	epoch int
	round uint64
	sched config.Schedule
}

func (v *Versions) position(ctx context.Context) (position, error) {
	sched, err := v.schedule()
	if err != nil {
		return position{}, err
	}
	if v.o.Head == nil {
		return position{}, ErrRoundUnknown
	}
	head, err := v.o.Head(ctx)
	if err != nil {
		return position{}, fmt.Errorf("read the latest block: %w", err)
	}
	epoch, round, ok := sched.At(head)
	if !ok {
		return position{}, ErrRoundUnknown
	}
	return position{head: head, epoch: epoch, round: round, sched: sched}, nil
}

// ahead is the round DepositLeadRounds rounds after p's, counted with the
// schedule, so across an epoch's end too.
func (p position) ahead() (int, uint64) {
	e, r := p.epoch, p.round
	for range DepositLeadRounds {
		e, r = p.sched.Next(e, r)
	}
	return e, r
}

// Current returns the staking version of the current round. With one
// version it reads nothing.
func (v *Versions) Current(ctx context.Context) (Target, error) {
	if v.Len() == 1 {
		return v.Version(0), nil
	}
	p, err := v.position(ctx)
	if err != nil {
		return Target{}, err
	}
	return v.Version(config.StakingIndexIn(v.o.Versions, p.sched, p.epoch, p.round)), nil
}

// IsOverlayFrozen implements RedistributionStatuser: it asks the staking
// version of the round of block under the round schedule, so the freeze
// read before a phase, at block+1, goes to the contract the next step
// reads (#914 spec, section 2.4).
func (v *Versions) IsOverlayFrozen(ctx context.Context, block uint64) (bool, error) {
	if v.Len() == 1 {
		return v.o.Contracts[0].IsOverlayFrozen(ctx, block)
	}
	t, err := v.ForBlock(block)
	if err != nil {
		return false, err
	}
	return t.Contract.IsOverlayFrozen(ctx, block)
}

// explicit returns version *version, or ErrUnknownVersion.
func (v *Versions) explicit(version int) (Target, error) {
	if version < 0 || version >= v.Len() {
		return Target{}, fmt.Errorf("%w: %d, the staking list has %d versions", ErrUnknownVersion, version, v.Len())
	}
	return v.Version(version), nil
}

// linked reports whether version i's link check passed in this run.
func (v *Versions) linked(ctx context.Context, i int) bool {
	return v.o.Linked != nil && v.o.Linked(ctx, i)
}

// FromCompiledList reports whether version i, as the current round's
// version, is one the node uses without asking: version 0, which the
// single-address override replaces as before, or an index inside the
// compiled-in list.
func (v *Versions) FromCompiledList(i int) bool {
	return i == 0 || i < len(v.o.Compiled)
}

// compiledAddress reports whether addr is a compiled-in staking entry of
// the chain.
func (v *Versions) compiledAddress(addr common.Address) bool {
	for _, c := range v.o.Compiled {
		if c.Address == addr && addr != (common.Address{}) {
			return true
		}
	}
	return false
}

// Trusted reports whether a version other than the current round's may
// receive a deposit or a start-up update without asking: its address is a
// compiled-in staking entry of the chain and its link check has passed in
// this run.
func (v *Versions) Trusted(ctx context.Context, i int) bool {
	return v.compiledAddress(v.o.Versions[i].Address) && v.linked(ctx, i)
}

// WithinLead reports whether a stake update on version i now could cost
// its first round: version i starts at or before the round
// DepositLeadRounds rounds after the current one, counted with the round
// schedule (the #914 spec's four rounds), or an update mined in the next
// block could first play a round after version i's first round. The
// second test is the one that holds when the round length rises at the
// switch: the new contract's two-round wait is longer there, so four rounds
// are too few (#1025 review).
func (v *Versions) WithinLead(ctx context.Context, i int) (bool, error) {
	p, err := v.position(ctx)
	if err != nil {
		return false, err
	}
	switchBlock, ok := config.SwitchBlock(v.o.Versions[i], p.sched)
	if !ok {
		return false, ErrRoundUnknown
	}
	if e, r := p.ahead(); switchBlock <= p.sched.FirstBlock(e, r) {
		return true, nil
	}
	return missesSwitch(p.sched, p.head+1, switchBlock), nil
}

// missesSwitch reports whether a stake update mined at block can first
// play a round after the round that starts at switchBlock; a wait that
// cannot be computed counts as a miss.
func missesSwitch(s config.Schedule, block, switchBlock uint64) bool {
	e, r, ok := PlayableFrom(s, block, switchBlock)
	return !ok || s.FirstBlock(e, r) > switchBlock
}

// Read returns the version a read or a surplus withdrawal goes to: the
// given one, or the current round's.
func (v *Versions) Read(ctx context.Context, version *int) (Target, error) {
	if version != nil {
		return v.explicit(*version)
	}
	return v.Current(ctx)
}

// TargetIndex is the version of the round DepositLeadRounds rounds after
// the current one, counted with the round schedule, so across an epoch's
// end too, without the trust conditions of Deposit.
func (v *Versions) TargetIndex(ctx context.Context) (int, error) {
	if v.Len() == 1 {
		return 0, nil
	}
	p, err := v.position(ctx)
	if err != nil {
		return 0, err
	}
	e, r := p.ahead()
	return config.StakingIndexIn(v.o.Versions, p.sched, e, r), nil
}

// Deposit returns the version a deposit goes to (#914 spec, section 2.3).
// With version, it is that one, refused while its link check has not
// passed. Without it, it is the version of round c+DepositLeadRounds. That
// target is used without asking only when it is trusted: a later version
// than the current round's needs an address that is a compiled-in staking
// entry of the chain and a passed link check; the current round's version
// needs to come from the compiled-in list. Otherwise the request is
// refused with an ExplicitVersionError. A paused target is refused before
// anything is sent.
func (v *Versions) Deposit(ctx context.Context, version *int) (Target, error) {
	var t Target
	if version != nil {
		var err error
		if t, err = v.explicit(*version); err != nil {
			return Target{}, err
		}
		if !v.linked(ctx, t.Index) {
			return Target{}, &NotLinkedError{Index: t.Index, Address: t.Address}
		}
	} else {
		current, err := v.Current(ctx)
		if err != nil {
			return Target{}, err
		}
		i, err := v.TargetIndex(ctx)
		if err != nil {
			return Target{}, err
		}
		t = v.Version(i)
		switch {
		case i == current.Index && !v.FromCompiledList(i):
			return Target{}, &ExplicitVersionError{Index: i, Address: t.Address, Reason: "is the current round's version but comes from a profile entry beyond the compiled-in list, so no deposit goes to it without asking"}
		case i != current.Index && !v.compiledAddress(t.Address):
			return Target{}, &ExplicitVersionError{Index: i, Address: t.Address, Reason: "is the deposit target for the next rounds, but its address is not a compiled-in staking contract of this chain"}
		case i != current.Index && !v.linked(ctx, i):
			return Target{}, &ExplicitVersionError{Index: i, Address: t.Address, Reason: "is the deposit target for the next rounds, but its link check has not passed in this run"}
		}
	}
	paused, err := t.Contract.Paused(ctx)
	if err != nil {
		return Target{}, fmt.Errorf("read paused of staking version %d: %w", t.Index, err)
	}
	if paused {
		return Target{}, fmt.Errorf("%w: version %d (%s)", ErrTargetPaused, t.Index, t.Address)
	}
	return t, nil
}

// Migrate returns the version DELETE /stake migrates out of: the given
// one, or the current round's. It is refused while a reveal is owed on a
// Redistribution contract linked to it (MigrateGuard).
func (v *Versions) Migrate(ctx context.Context, version *int) (Target, error) {
	t, err := v.Read(ctx, version)
	if err != nil {
		return Target{}, err
	}
	if err := v.MigrateGuard(ctx, t.Index); err != nil {
		return Target{}, err
	}
	return t, nil
}

// MigrateGuard refuses a migrate out of version i while a reveal is owed
// for a round played on the same staking contract as version i, until the
// last block of that round's reveal phase has passed. The contracts are
// compared by address, so a list that names one contract twice is guarded
// on both entries. Without an owed reveal it reads nothing.
func (v *Versions) MigrateGuard(ctx context.Context, i int) error {
	if v.o.Owed == nil {
		return nil
	}
	round, first, last, ok := v.o.Owed()
	if !ok {
		return nil
	}
	// the owed round's staking version; while the schedule is not known
	// the migrate waits, as if the owed round were played on version i
	if t, err := v.ForBlock(first); err == nil && t.Address != v.o.Versions[i].Address {
		return nil
	}
	if v.o.Head == nil {
		return &OwedRevealError{Round: round, AfterBlock: last}
	}
	head, err := v.o.Head(ctx)
	if err != nil {
		return fmt.Errorf("read the latest block for the owed reveal check: %w", err)
	}
	if head <= last {
		return &OwedRevealError{Round: round, AfterBlock: last}
	}
	return nil
}

// FrozenNow reports whether the node is frozen on t from the next block,
// the block a transaction sent now can first be in. The single form,
// which has no chain to read the block from, reads nothing and reports
// not frozen, as before staking versions.
func (v *Versions) FrozenNow(ctx context.Context, t Target) (bool, error) {
	if v.o.Head == nil {
		return false, nil
	}
	head, err := v.o.Head(ctx)
	if err != nil {
		return false, fmt.Errorf("read the latest block: %w", err)
	}
	return t.Contract.IsOverlayFrozen(ctx, head+1)
}

var _ RedistributionStatuser = (*Versions)(nil)

// SwitchNotice is what the node warns about before a staking switch it has
// no stake for (#914 spec, section 2.1). A round is named by its epoch and
// its number (#1026).
type SwitchNotice struct {
	// Epoch and Round are the current round.
	Epoch int
	Round uint64
	// SwitchEpoch and SwitchRound are the first round of the next staking
	// version, and Version and Address name that version.
	SwitchEpoch int
	SwitchRound uint64
	Version     int
	Address     common.Address
	// EarliestEpoch and EarliestRound are the first round a deposit made
	// now could play.
	EarliestEpoch int
	EarliestRound uint64
}

// UpcomingSwitch reports the next staking switch from DepositLeadRounds
// rounds before it until it starts, rounds counted with the round
// schedule, while the node has no stake in the version that plays from
// it. A deposit made now is taken to be mined in the next block. It reads
// nothing with one version.
func (v *Versions) UpcomingSwitch(ctx context.Context) (SwitchNotice, bool, error) {
	if v.Len() == 1 {
		return SwitchNotice{}, false, nil
	}
	p, err := v.position(ctx)
	if errors.Is(err, ErrRoundUnknown) {
		return SwitchNotice{}, false, nil
	}
	if err != nil {
		return SwitchNotice{}, false, err
	}
	next, switchBlock := -1, uint64(0)
	for i, ver := range v.o.Versions {
		if b, ok := config.SwitchBlock(ver, p.sched); ok && b > p.head {
			next, switchBlock = i, b
			break
		}
	}
	if next < 0 || !v.warnWindow(p, switchBlock) {
		return SwitchNotice{}, false, nil
	}
	t := v.Version(next)
	stake, err := t.Contract.GetPotentialStake(ctx)
	if err != nil {
		return SwitchNotice{}, false, fmt.Errorf("read the stake in staking version %d: %w", next, err)
	}
	if stake.Sign() > 0 {
		return SwitchNotice{}, false, nil
	}
	se, sr, _ := p.sched.At(switchBlock)
	ee, er, ok := PlayableFrom(p.sched, p.head+1, switchBlock)
	if !ok {
		return SwitchNotice{}, false, nil
	}
	return SwitchNotice{
		Epoch: p.epoch, Round: p.round,
		SwitchEpoch: se, SwitchRound: sr, Version: next, Address: t.Address,
		EarliestEpoch: ee, EarliestRound: er,
	}, true, nil
}

// warnWindow reports whether the switch at switchBlock is close enough to
// warn: at most DepositLeadRounds rounds ahead, counted with the round
// schedule (the #914 spec's window), or close enough that a deposit mined
// at the last block of the next round would miss the switch round. With
// one round length the second test starts at the same round as the first;
// when the length rises at the switch it starts earlier, while a deposit
// can still reach the switch round (#1025 review).
func (v *Versions) warnWindow(p position, switchBlock uint64) bool {
	if ae, ar := p.ahead(); switchBlock <= p.sched.FirstBlock(ae, ar) {
		return true
	}
	ne, nr := p.sched.Next(p.epoch, p.round)
	ae, ar := p.sched.Next(ne, nr)
	return missesSwitch(p.sched, p.sched.FirstBlock(ae, ar)-1, switchBlock)
}

// PlayableFrom is the first round a stake updated at block can play under
// the round schedule (#914 spec, section 2.2). MustStake2Rounds() refuses
// a stake updated at D unless D < b - 2L, with b the block of the call and
// L the round length of the contract called, which is the contract of the
// round played. The play check for round r runs in the claim phase of the
// round before r, from its first block (for the first round of an epoch,
// from min(L0, L1)/2 blocks before it, as the agent samples), and the
// commit at r's first block, so the first round r with D + 2L(r) below
// that play-check block is the answer. In one epoch that is round c+3 when
// D is in the first half of its round c, and c+4 otherwise. Only rounds
// from the block from on count: a deposit on a new staking contract plays
// no round before that contract's switch. False when a length is not
// known.
func PlayableFrom(s config.Schedule, block, from uint64) (int, uint64, bool) {
	e, r, ok := s.At(block)
	if !ok {
		return 0, 0, false
	}
	for range 3*DepositLeadRounds + 2 {
		e, r = s.Next(e, r)
		if s.FirstBlock(e, r) < from {
			continue
		}
		l := s.Length(e)
		pe, pr, ok := s.Prev(e, r)
		if !ok || l == 0 {
			return 0, 0, false
		}
		_, playCheck := s.PhaseBlocks(pe, pr)
		if pe != e {
			// the first round of an epoch: its play check starts
			// min(L0, L1)/2 blocks before the epoch (#1026, section 4.5)
			playCheck = s.FirstBlock(e, r) - min(s.Length(pe), l)/2
		}
		if block+2*l < playCheck {
			return e, r, true
		}
	}
	return 0, 0, false
}
