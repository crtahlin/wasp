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
	// RoundOf is the round of a block; false while the round length is not
	// known.
	RoundOf func(block uint64) (uint64, bool)
	// PlayableFrom is the first round a stake updated at block can play:
	// a stake waits two rounds (MustStake2Rounds), so round c+3 when block
	// is in the first half of its round c, and c+4 otherwise (#914 spec,
	// section 2.2). False while the round length is not known.
	PlayableFrom func(block uint64) (uint64, bool)
	// Owed reports the reveal the node owes: its round and the last block
	// of its reveal phase. Nil, or false, when none is owed.
	Owed func() (round, lastRevealBlock uint64, ok bool)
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

// ForRound returns the staking version that plays round.
func (v *Versions) ForRound(round uint64) Target {
	return v.Version(config.StakingIndex(v.o.Versions, round))
}

// currentRound is the round of the latest block.
func (v *Versions) currentRound(ctx context.Context) (uint64, error) {
	if v.o.Head == nil || v.o.RoundOf == nil {
		return 0, ErrRoundUnknown
	}
	head, err := v.o.Head(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the latest block: %w", err)
	}
	round, ok := v.o.RoundOf(head)
	if !ok {
		return 0, ErrRoundUnknown
	}
	return round, nil
}

// Current returns the staking version of the current round. With one
// version it reads nothing.
func (v *Versions) Current(ctx context.Context) (Target, error) {
	if v.Len() == 1 {
		return v.Version(0), nil
	}
	round, err := v.currentRound(ctx)
	if err != nil {
		return Target{}, err
	}
	return v.ForRound(round), nil
}

// IsOverlayFrozen implements RedistributionStatuser: it asks the staking
// version of the round of block, so the freeze read before a phase, at
// block+1, goes to the contract the next step reads (#914 spec, section
// 2.4).
func (v *Versions) IsOverlayFrozen(ctx context.Context, block uint64) (bool, error) {
	if v.Len() == 1 {
		return v.o.Contracts[0].IsOverlayFrozen(ctx, block)
	}
	if v.o.RoundOf == nil {
		return false, ErrRoundUnknown
	}
	round, ok := v.o.RoundOf(block)
	if !ok {
		return false, ErrRoundUnknown
	}
	return v.ForRound(round).Contract.IsOverlayFrozen(ctx, block)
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

// FromRound is version i's switch point.
func (v *Versions) FromRound(i int) uint64 { return v.o.Versions[i].FromRound }

// CurrentRound is the round of the latest block.
func (v *Versions) CurrentRound(ctx context.Context) (uint64, error) {
	return v.currentRound(ctx)
}

// Read returns the version a read or a surplus withdrawal goes to: the
// given one, or the current round's.
func (v *Versions) Read(ctx context.Context, version *int) (Target, error) {
	if version != nil {
		return v.explicit(*version)
	}
	return v.Current(ctx)
}

// TargetIndex is the version of round c+DepositLeadRounds, c the current
// round, without the trust conditions of Deposit.
func (v *Versions) TargetIndex(ctx context.Context) (int, error) {
	if v.Len() == 1 {
		return 0, nil
	}
	round, err := v.currentRound(ctx)
	if err != nil {
		return 0, err
	}
	return config.StakingIndex(v.o.Versions, round+DepositLeadRounds), nil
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
	round, last, ok := v.o.Owed()
	if !ok || v.ForRound(round).Address != v.o.Versions[i].Address {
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
// no stake for (#914 spec, section 2.1).
type SwitchNotice struct {
	// Round is the current round.
	Round uint64
	// SwitchRound is the first round of the next staking version, and
	// Version and Address name that version.
	SwitchRound uint64
	Version     int
	Address     common.Address
	// EarliestRound is the first round a deposit made now could play.
	EarliestRound uint64
}

// UpcomingSwitch reports the next staking switch from DepositLeadRounds
// rounds before it until it starts, while the node has no stake in the
// version that plays from it. A deposit made now is taken to be mined in
// the next block. It reads nothing with one version.
func (v *Versions) UpcomingSwitch(ctx context.Context) (SwitchNotice, bool, error) {
	if v.Len() == 1 || v.o.Head == nil || v.o.RoundOf == nil || v.o.PlayableFrom == nil {
		return SwitchNotice{}, false, nil
	}
	head, err := v.o.Head(ctx)
	if err != nil {
		return SwitchNotice{}, false, fmt.Errorf("read the latest block: %w", err)
	}
	round, ok := v.o.RoundOf(head)
	if !ok {
		return SwitchNotice{}, false, nil
	}
	next := -1
	for i, ver := range v.o.Versions {
		if ver.FromRound > round {
			next = i
			break
		}
	}
	if next < 0 || v.o.Versions[next].FromRound > round+DepositLeadRounds {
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
	earliest, ok := v.o.PlayableFrom(head + 1)
	if !ok {
		return SwitchNotice{}, false, nil
	}
	return SwitchNotice{Round: round, SwitchRound: v.o.Versions[next].FromRound, Version: next, Address: t.Address, EarliestRound: earliest}, true, nil
}
