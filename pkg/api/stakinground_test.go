// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
)

// TestStakingRoundUnknown: with more than one staking version and a round
// length not learned yet, a request without a version answers 503 and
// sends nothing, a recovery out of a listed version answers 503 too, and a
// request with a version goes on. Mutation caught: answering an unknown
// round as an internal error, or as a success on a guessed version.
func TestStakingRoundUnknown(t *testing.T) {
	t.Parallel()

	b := &stakingBench{}
	b.linked[0].Store(true)
	b.linked[1].Store(true)
	v, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  versionsList,
		Contracts: []staking.Contract{b.client(0), b.client(1)},
		Compiled:  versionsList,
		Linked:    func(_ context.Context, i int) bool { return b.linked[i].Load() },
		Head:      func(context.Context) (uint64, error) { return 5, nil },
		Schedule:  func() (config.Schedule, bool) { return config.Schedule{}, false },
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := staking.NewLegacyStakeService(versionsOld, versionsOld, nil, 0, config.ProfileStakingDeployments(100, versionsList), "[]", v, nil, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts, _, _, _, _ := newTestServer(t, testServerOptions{StakingContract: b.client(0), StakingVersions: v, LegacyStake: legacy})

	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1", http.StatusServiceUnavailable)
	jsonhttptest.Request(t, ts, http.MethodGet, "/stake", http.StatusServiceUnavailable)
	jsonhttptest.Request(t, ts, http.MethodDelete, "/stake", http.StatusServiceUnavailable)
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/legacy/profile-staking-v0?mode=withdraw", http.StatusServiceUnavailable)
	if d, m := b.sent(); len(d) != 0 || len(m) != 0 {
		t.Fatalf("sent deposits %v, migrations %v", d, m)
	}
	jsonhttptest.Request(t, ts, http.MethodPost, "/stake/1?version=1", http.StatusOK)
}
