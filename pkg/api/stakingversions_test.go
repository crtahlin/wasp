// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	stakingmock "github.com/ethersphere/bee/v2/pkg/storageincentives/staking/mock"
)

// A staking switch at round versionsSwitch with 152-block rounds.
const (
	versionsL      = 152
	versionsSwitch = 1000
)

var (
	versionsOld  = common.HexToAddress("0xa000000000000000000000000000000000000001")
	versionsNew  = common.HexToAddress("0xb000000000000000000000000000000000000002")
	versionsList = []config.ContractVersion{
		{Address: versionsOld, ABI: "[]"},
		{Address: versionsNew, ABI: "[]", FromRound: versionsSwitch},
	}
)

// stakingBench is a node with two staking versions whose clients record
// what is sent to them.
type stakingBench struct {
	head      atomic.Uint64
	linked    [2]atomic.Bool
	paused    [2]atomic.Bool
	owedRound atomic.Uint64
	owed      atomic.Bool

	mu       sync.Mutex
	deposits []int
	migrated []int
}

func (b *stakingBench) client(i int) staking.Contract {
	return stakingmock.New(
		stakingmock.WithDepositStake(func(context.Context, *big.Int) (common.Hash, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.deposits = append(b.deposits, i)
			return common.HexToHash("0x01"), nil
		}),
		stakingmock.WithMigrateStake(func(context.Context) (common.Hash, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.migrated = append(b.migrated, i)
			return common.HexToHash("0x02"), nil
		}),
		stakingmock.WithGetStake(func(context.Context) (*big.Int, error) { return big.NewInt(int64(10 + i)), nil }),
		stakingmock.WithPaused(func(context.Context) (bool, error) { return b.paused[i].Load(), nil }),
		stakingmock.WithIsFrozen(func(context.Context, uint64) (bool, error) { return false, nil }),
	)
}

func (b *stakingBench) versions(t *testing.T, list, compiled []config.ContractVersion) *staking.Versions {
	t.Helper()
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  list,
		Contracts: []staking.Contract{b.client(0), b.client(1)},
		Compiled:  compiled,
		Linked:    func(_ context.Context, i int) bool { return b.linked[i].Load() },
		Head:      func(context.Context) (uint64, error) { return b.head.Load(), nil },
		Schedule:  func() (config.Schedule, bool) { return config.OneEpoch(versionsL), true },
		Owed: func() (uint64, uint64, uint64, bool) {
			r := b.owedRound.Load()
			return r, r * versionsL, r*versionsL + versionsL/2 - 1, b.owed.Load()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (b *stakingBench) atRound(r uint64) { b.head.Store(r * versionsL) }

func (b *stakingBench) sent() ([]int, []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int(nil), b.deposits...), append([]int(nil), b.migrated...)
}

func (b *stakingBench) server(t *testing.T, v *staking.Versions) *http.Client {
	t.Helper()
	ts, _, _, _, _ := newTestServer(t, testServerOptions{StakingContract: b.client(0), StakingVersions: v})
	return ts
}

// TestDepositTargetRule: on a chain whose compiled-in staking list has a
// second entry, so the trust condition holds, a deposit without version at
// round S-5 goes to version 0 and at S-4 to version 1, the version of round
// c+4 (#914 spec, section 2.3); with version it goes where asked; a paused
// target is refused before anything is sent. The response names the
// version and its address. Mutation caught: deposit target = the current
// round's version.
func TestDepositTargetRule(t *testing.T) {
	t.Parallel()

	b := &stakingBench{}
	b.linked[0].Store(true)
	b.linked[1].Store(true)
	ts := b.server(t, b.versions(t, versionsList, versionsList))

	b.atRound(versionsSwitch - 5)
	var resp api.StakeTransactionReponse
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1", http.StatusOK, jsonhttptest.WithUnmarshalJSONResponse(&resp))
	if resp.Version == nil || *resp.Version != 0 || resp.StakingAddress != versionsOld.Hex() {
		t.Fatalf("at S-5: response %+v", resp)
	}
	b.atRound(versionsSwitch - 4)
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1", http.StatusOK, jsonhttptest.WithUnmarshalJSONResponse(&resp))
	if resp.Version == nil || *resp.Version != 1 || resp.StakingAddress != versionsNew.Hex() {
		t.Fatalf("at S-4: response %+v", resp)
	}
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1?version=0", http.StatusOK)
	if deposits, _ := b.sent(); len(deposits) != 3 || deposits[0] != 0 || deposits[1] != 1 || deposits[2] != 0 {
		t.Fatalf("deposits went to versions %v, want [0 1 0]", deposits)
	}

	b.paused[1].Store(true)
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1", http.StatusBadRequest)
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1?version=2", http.StatusBadRequest)
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1?version=x", http.StatusBadRequest)
	if deposits, _ := b.sent(); len(deposits) != 3 {
		t.Fatalf("a refused deposit was sent: %v", deposits)
	}
}

// TestDepositTargetNeedsTrust: without version, a later target that is not
// compiled in, or compiled in but with no passed link check, is refused
// with a message that names the version and asks for an explicit one; with
// version, a target whose link check has not passed is refused, and one
// whose check passed is sent even when not compiled in, the operator's
// decision. Mutation caught: automatic deposit target without the
// compiled-in or link-check condition.
func TestDepositTargetNeedsTrust(t *testing.T) {
	t.Parallel()

	refused := func(t *testing.T, ts *http.Client, url, want string) {
		t.Helper()
		var resp jsonhttp.StatusResponse
		jsonhttptest.Request(t, ts, http.MethodPost, url, http.StatusBadRequest, jsonhttptest.WithUnmarshalJSONResponse(&resp))
		if !strings.Contains(resp.Message, want) {
			t.Errorf("%s: message %q, want it to contain %q", url, resp.Message, want)
		}
	}

	// not compiled in, link passed
	b := &stakingBench{}
	b.linked[1].Store(true)
	ts := b.server(t, b.versions(t, versionsList, versionsList[:1]))
	b.atRound(versionsSwitch - 4)
	refused(t, ts, "/stake/1", "staking version 1")
	refused(t, ts, "/stake/1", "version parameter")
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1?version=1", http.StatusOK)

	// compiled in, link not passed
	b2 := &stakingBench{}
	ts2 := b2.server(t, b2.versions(t, versionsList, versionsList))
	b2.atRound(versionsSwitch - 4)
	refused(t, ts2, "/stake/1", "link check has not passed")
	refused(t, ts2, "/stake/1?version=1", "link check has not passed")

	if d, _ := b.sent(); len(d) != 1 || d[0] != 1 {
		t.Fatalf("first node deposits %v, want [1]", d)
	}
	if d, _ := b2.sent(); len(d) != 0 {
		t.Fatalf("second node deposits %v, want none", d)
	}
}

// TestCurrentVersionFromProfileNeedsExplicitVersion: on chain 100 with a
// profile staking entry at 329983, which is already past, that entry is
// the current round's version; a deposit without version is refused, and
// one with version and a passed link check is sent (#914 spec, section
// 2.3). The start-up part of this test is in pkg/node.
func TestCurrentVersionFromProfileNeedsExplicitVersion(t *testing.T) {
	t.Parallel()

	profileEntry := common.HexToAddress("0x6000000000000000000000000000000000000006")
	list := []config.ContractVersion{config.Mainnet.StakingVersions[0], {Address: profileEntry, ABI: config.Mainnet.StakingVersions[0].ABI, FromRound: 329983}}
	b := &stakingBench{}
	b.linked[0].Store(true)
	b.linked[1].Store(true)
	ts := b.server(t, b.versions(t, list, config.Mainnet.StakingVersions))
	b.atRound(340000)

	var resp jsonhttp.StatusResponse
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1", http.StatusBadRequest, jsonhttptest.WithUnmarshalJSONResponse(&resp))
	if !strings.Contains(resp.Message, "beyond the compiled-in list") {
		t.Errorf("message %q", resp.Message)
	}
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1?version=1", http.StatusOK)
	if d, _ := b.sent(); len(d) != 1 || d[0] != 1 {
		t.Fatalf("deposits %v, want [1]", d)
	}
}

// TestMigrateRefusedWhileRevealOwed: DELETE /stake and the legacy migrate
// are refused while a reveal is owed on a Redistribution contract linked to
// that staking contract, naming the round and the block after which the
// migrate is allowed, and allowed after the round's reveal phase (#914
// spec, section 2.3). A migrate out of another version is not held up.
// Mutation caught: dropping the owed-reveal refusal on migrate.
func TestMigrateRefusedWhileRevealOwed(t *testing.T) {
	t.Parallel()

	b := &stakingBench{}
	b.linked[0].Store(true)
	b.linked[1].Store(true)
	v := b.versions(t, versionsList, versionsList)
	ts := b.server(t, v)

	owed := uint64(versionsSwitch + 2)
	last := owed*versionsL + versionsL/2 - 1
	b.owedRound.Store(owed)
	b.owed.Store(true)
	b.head.Store(owed*versionsL + 50)

	for _, url := range []string{"/stake", "/stake?version=1"} {
		var resp jsonhttp.StatusResponse
		jsonhttptest.Request(t, ts, http.MethodDelete, url, http.StatusConflict, jsonhttptest.WithUnmarshalJSONResponse(&resp))
		if !strings.Contains(resp.Message, "round 1002") || !strings.Contains(resp.Message, "after block 152379") {
			t.Errorf("%s: message %q", url, resp.Message)
		}
	}
	if last != 152379 {
		t.Fatalf("test arithmetic: last reveal block %d", last)
	}
	jsonhttptest.Request(t, ts, http.MethodDelete, "/stake?version=0", http.StatusOK)
	b.head.Store(last + 1)
	jsonhttptest.Request(t, ts, http.MethodDelete, "/stake", http.StatusOK)
	if _, m := b.sent(); len(m) != 2 || m[0] != 0 || m[1] != 1 {
		t.Fatalf("migrations %v, want [0 1]", m)
	}

	// the legacy migrate out of version 0, owed in round S-1
	b2 := &stakingBench{}
	b2.linked[1].Store(true)
	v2 := b2.versions(t, versionsList, versionsList)
	legacy, err := staking.NewLegacyStakeService(common.Address{}, common.Address{}, nil, 0, config.ProfileStakingDeployments(100, versionsList), "[]", v2, nil, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts2, _, _, _, _ := newTestServer(t, testServerOptions{StakingContract: b2.client(0), StakingVersions: v2, LegacyStake: legacy})
	owed = versionsSwitch - 1
	b2.owedRound.Store(owed)
	b2.owed.Store(true)
	b2.head.Store(owed*versionsL + 40)
	var resp jsonhttp.StatusResponse
	jsonhttptest.Request(t, ts2, http.MethodPost, "/stake/legacy/profile-staking-v0?mode=migrate", http.StatusConflict, jsonhttptest.WithUnmarshalJSONResponse(&resp))
	if !strings.Contains(resp.Message, "round 999") {
		t.Errorf("legacy migrate: message %q", resp.Message)
	}
}
