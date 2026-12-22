// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package staking_test

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	statestoremock "github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	stakingmock "github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
)

// A staking switch at round switchRound with roundLength-block rounds, as
// the tests below use it.
const (
	roundLength = 152
	switchRound = 1000
)

var (
	oldStaking = common.HexToAddress("0xa000000000000000000000000000000000000001")
	newStaking = common.HexToAddress("0xb000000000000000000000000000000000000002")
	twoVersion = []config.ContractVersion{
		{Address: oldStaking, ABI: "[]"},
		{Address: newStaking, ABI: "[]", FromRound: switchRound},
	}
)

// frozenRecorder is a staking client that records the freeze reads it
// answers.
type frozenRecorder struct {
	staking.Contract
	name  string
	calls *[]string
	mu    *sync.Mutex
}

func (f frozenRecorder) IsOverlayFrozen(_ context.Context, block uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.calls = append(*f.calls, f.name)
	return false, nil
}

// sched152 is the round schedule of one 152-block epoch.
func sched152() (config.Schedule, bool) { return config.OneEpoch(roundLength), true }

// TestFreezeReadUsesRoundStaking: the freeze read before a phase asks
// IsOverlayFrozen(block+1); at the last block of round S-1 that block is
// the first of S, so the read goes to the new staking contract, and one
// block earlier to the old one. The head is the last block of S-1 in both,
// so a selection by the head's round would send both to the old one
// (#914 spec, section 2.4). The spec names pkg/storageincentives for this
// test; the selection lives in the staking client the agent is given, so
// it is tested here. Mutation caught: staking selected by the head's round
// instead of the round asked.
func TestFreezeReadUsesRoundStaking(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		calls []string
	)
	lastOfPrev := uint64(switchRound*roundLength - 1)
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions: twoVersion,
		Contracts: []staking.Contract{
			frozenRecorder{name: "old", calls: &calls, mu: &mu},
			frozenRecorder{name: "new", calls: &calls, mu: &mu},
		},
		Head:     func(context.Context) (uint64, error) { return lastOfPrev, nil },
		Schedule: sched152,
	})
	if err != nil {
		t.Fatal(err)
	}

	// the agent at the last block of S-1 asks for the next block
	if _, err := v.IsOverlayFrozen(context.Background(), lastOfPrev+1); err != nil {
		t.Fatal(err)
	}
	// and one block earlier
	if _, err := v.IsOverlayFrozen(context.Background(), lastOfPrev); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != "new" || calls[1] != "old" {
		t.Fatalf("freeze reads went to %v, want [new old]", calls)
	}

	// while the round length is not known the read is not made
	v, _ = staking.NewVersions(staking.VersionsOptions{
		Versions:  twoVersion,
		Contracts: []staking.Contract{stakingmock.New(), stakingmock.New()},
		Schedule:  func() (config.Schedule, bool) { return config.Schedule{}, false },
	})
	if _, err := v.IsOverlayFrozen(context.Background(), 5); !errors.Is(err, staking.ErrRoundUnknown) {
		t.Fatalf("unknown round length: %v", err)
	}
}

// legacyWithVersions is a recovery service over the profile entries of
// twoVersion, with the node's clients in versions.
func legacyWithVersions(t *testing.T, versions *staking.Versions, clients map[common.Address]staking.Contract) staking.LegacyStakeService {
	t.Helper()
	svc, err := staking.NewLegacyStakeServiceWithVersions(config.ProfileStakingDeployments(100, twoVersion), "[]", factoryFor(clients), versions, statestoremock.NewStateStore(), 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// TestProfileStakingVersionsInLegacyDiscovery: after the switch, the earlier
// listed staking version appears in the recovery listing as
// profile-staking-v0, and its migrate recovers through migrateStake and
// redeposits into the deposit target, version 1, which is not listed.
// Before the switch is within reach, version 0 is the deposit target: it
// is not listed, version 1 is, and a recovery from version 0 is refused.
func TestProfileStakingVersionsInLegacyDiscovery(t *testing.T) {
	t.Parallel()

	var head atomic.Uint64
	head.Store((switchRound + 2) * roundLength)
	var migrated, deposited atomic.Int32
	oldClient := stakingmock.New(
		stakingmock.WithGetStake(func(context.Context) (*big.Int, error) { return big.NewInt(7), nil }),
		stakingmock.WithPaused(func(context.Context) (bool, error) { return true, nil }),
		stakingmock.WithMigrateStake(func(context.Context) (common.Hash, error) {
			migrated.Add(1)
			return common.HexToHash("0x01"), nil
		}),
	)
	newClient := stakingmock.New(
		stakingmock.WithGetStake(func(context.Context) (*big.Int, error) { return big.NewInt(0), nil }),
		stakingmock.WithIsFrozen(func(context.Context, uint64) (bool, error) { return false, nil }),
		stakingmock.WithDepositStake(func(_ context.Context, amount *big.Int) (common.Hash, error) {
			if amount.Cmp(big.NewInt(7)) != 0 {
				t.Errorf("redeposit %s, want 7", amount)
			}
			deposited.Add(1)
			return common.HexToHash("0x02"), nil
		}),
	)
	versions, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  twoVersion,
		Contracts: []staking.Contract{oldClient, newClient},
		Compiled:  twoVersion,
		Linked:    func(context.Context, int) bool { return true },
		Head:      func(context.Context) (uint64, error) { return head.Load(), nil },
		Schedule:  sched152,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := legacyWithVersions(t, versions, map[common.Address]staking.Contract{oldStaking: oldClient, newStaking: newClient})

	got, err := svc.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].DeploymentID != "profile-staking-v0" || got[0].Address != oldStaking || got[0].RecoverMethod != config.RecoverByMigrate || got[0].RecoverableStake.Int64() != 7 {
		t.Fatalf("discovery %+v", got)
	}
	res, err := svc.Recover(context.Background(), "profile-staking-v0", staking.RecoverModeMigrate)
	if err != nil {
		t.Fatal(err)
	}
	if res.Phase != "done" || migrated.Load() != 1 || deposited.Load() != 1 {
		t.Fatalf("result %+v, migrated %d, deposited %d", res, migrated.Load(), deposited.Load())
	}

	// far before the switch version 0 is the deposit target
	head.Store((switchRound - 10) * roundLength)
	svc = legacyWithVersions(t, versions, map[common.Address]staking.Contract{oldStaking: oldClient, newStaking: newClient})
	if got, _ := svc.Discover(context.Background()); len(got) != 1 || got[0].DeploymentID != "profile-staking-v1" {
		t.Fatalf("the deposit target is listed, or the later version is not: %+v", got)
	}
	if _, err := svc.Recover(context.Background(), "profile-staking-v0", staking.RecoverModeWithdraw); !errors.Is(err, staking.ErrRecoverFromDepositTarget) {
		t.Fatalf("recovery from the deposit target: %v", err)
	}
	if migrated.Load() != 1 {
		t.Fatal("a recovery from the deposit target was sent")
	}
}

// TestLegacyMigrateRedepositFrozen: a migrate whose redeposit target is
// frozen sends no deposit and stays "withdrawn", so a later call resumes;
// withdraw mode sends no deposit at all. Mutation caught: redeposit sent
// without the freeze read.
func TestLegacyMigrateRedepositFrozen(t *testing.T) {
	t.Parallel()

	var frozen atomic.Bool
	frozen.Store(true)
	var deposits, migrations atomic.Int32
	var frozenAsked atomic.Uint64
	head := uint64((switchRound + 2) * roundLength)
	oldClient := stakingmock.New(
		stakingmock.WithGetStake(func(context.Context) (*big.Int, error) { return big.NewInt(9), nil }),
		stakingmock.WithMigrateStake(func(context.Context) (common.Hash, error) {
			migrations.Add(1)
			return common.HexToHash("0x01"), nil
		}),
	)
	newClient := stakingmock.New(
		stakingmock.WithIsFrozen(func(_ context.Context, block uint64) (bool, error) {
			frozenAsked.Store(block)
			return frozen.Load(), nil
		}),
		stakingmock.WithDepositStake(func(context.Context, *big.Int) (common.Hash, error) {
			deposits.Add(1)
			return common.HexToHash("0x02"), nil
		}),
	)
	versions, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  twoVersion,
		Contracts: []staking.Contract{oldClient, newClient},
		Compiled:  twoVersion,
		Linked:    func(context.Context, int) bool { return true },
		Head:      func(context.Context) (uint64, error) { return head, nil },
		Schedule:  sched152,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := legacyWithVersions(t, versions, map[common.Address]staking.Contract{oldStaking: oldClient, newStaking: newClient})

	res, err := svc.Recover(context.Background(), "profile-staking-v0", staking.RecoverModeMigrate)
	if !errors.Is(err, staking.ErrRedepositFrozen) || res.Phase != "withdrawn" {
		t.Fatalf("frozen target: phase %q, err %v", res.Phase, err)
	}
	if deposits.Load() != 0 || migrations.Load() != 1 {
		t.Fatalf("deposits %d, migrations %d", deposits.Load(), migrations.Load())
	}
	if frozenAsked.Load() != head+1 {
		t.Errorf("freeze read at block %d, want %d", frozenAsked.Load(), head+1)
	}
	st, _ := svc.Status(context.Background(), "profile-staking-v0")
	if st.Phase != "withdrawn" {
		t.Fatalf("persisted phase %q", st.Phase)
	}

	// no longer frozen: a later call resumes with the redeposit only
	frozen.Store(false)
	res, err = svc.Recover(context.Background(), "profile-staking-v0", staking.RecoverModeMigrate)
	if err != nil || res.Phase != "done" || deposits.Load() != 1 || migrations.Load() != 1 {
		t.Fatalf("resume: %+v %v, deposits %d, migrations %d", res, err, deposits.Load(), migrations.Load())
	}

	// withdraw mode sends no deposit
	frozen.Store(true)
	svc = legacyWithVersions(t, versions, map[common.Address]staking.Contract{oldStaking: oldClient, newStaking: newClient})
	if res, err := svc.Recover(context.Background(), "profile-staking-v0", staking.RecoverModeWithdraw); err != nil || res.Phase != "done" {
		t.Fatalf("withdraw: %+v %v", res, err)
	}
	if deposits.Load() != 1 {
		t.Fatalf("withdraw mode deposited: %d", deposits.Load())
	}
}
