// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
	transactionmock "github.com/ethersphere/bee/v2/pkg/transaction/mock"
)

// TestEpochRoundCountsChecked: the block counts inside a phase must fit
// the round length of every epoch, not only of epoch 0 (rule V5), and the
// first block of a new epoch must fit the final epoch 0 length, which a
// flag may set after the profile was read (rule V4). Both refuse the
// start through the deferred refusal, so an owed reveal is still sent.
func TestEpochRoundCountsChecked(t *testing.T) {
	t.Parallel()

	withEpoch := func(l0, l1 uint64) chainprofile.Profile {
		p := chainprofile.Gnosis()
		p.ChainID = 12345
		p.StorageIncentives.BlocksPerRound = l0
		p.Contracts.RedistributionVersions = []config.ContractVersion{
			{Address: common.HexToAddress("0x8000000000000000000000000000000000000001"), ABI: config.Mainnet.RedistributionVersions[0].ABI},
			{Address: common.HexToAddress("0x8000000000000000000000000000000000000002"), ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: 50_157_720, RoundLength: l1},
		}
		return p
	}
	autoWithEpoch := func() chainprofile.Profile {
		p := withEpoch(0, 380)
		p.StorageIncentives.Auto = true
		return p
	}
	for _, tc := range []struct {
		name    string
		profile chainprofile.Profile
		refusal []string
	}{
		{"a later epoch whose length fits", withEpoch(152, 380), nil},
		{"a later epoch too short for the block counts", withEpoch(152, 24), []string{"epoch 1", "24-block rounds"}},
		{"epoch 0 set to a length B is not a multiple of", withEpoch(100, 380), []string{"100", "380", "50157720"}},
		{"auto set by flag next to a later epoch", autoWithEpoch(), []string{"auto is refused"}},
	} {
		p := planLottery(lotteryInputs{profile: tc.profile, chainID: 12345})
		if len(tc.refusal) == 0 {
			if p.refusal != nil {
				t.Errorf("%s: refused: %v", tc.name, p.refusal)
			}
			continue
		}
		if p.refusal == nil {
			t.Errorf("%s: not refused", tc.name)
			continue
		}
		for _, want := range tc.refusal {
			if !strings.Contains(p.refusal.Error(), want) {
				t.Errorf("%s: refusal %q does not name %q", tc.name, p.refusal, want)
			}
		}
	}
}

// TestNextEpochReaderWiring: the tracker NewBee builds reads, before a new
// round length starts, the Redistribution of that length's entry, not the
// one in use (#1026). Mutation caught: the reader of the current epoch.
func TestNextEpochReaderWiring(t *testing.T) {
	t.Parallel()

	const (
		l0, l1 = 48, 96
		b      = 960
	)
	v0 := common.HexToAddress("0x9000000000000000000000000000000000000001")
	v1 := common.HexToAddress("0x9000000000000000000000000000000000000002")
	oracle := common.HexToAddress("0x9000000000000000000000000000000000000003")
	versions := []config.ContractVersion{
		{Address: v0, ABI: config.Mainnet.RedistributionVersions[0].ABI},
		{Address: v1, ABI: config.Mainnet.RedistributionVersions[1].ABI, FromBlock: b, RoundLength: l1},
	}
	cs, err := redistribution.NewVersioned(versions, func(common.Address, abi.ABI) redistribution.Contract { return nil })
	if err != nil {
		t.Fatal(err)
	}
	redistABI := cs.ABI(1)
	var (
		mu    sync.Mutex
		reads []common.Address
	)
	txs := transactionmock.New(transactionmock.WithCallAtFunc(func(_ context.Context, req *transaction.TxRequest, block uint64, _ bool) ([]byte, error) {
		mu.Lock()
		reads = append(reads, *req.To)
		mu.Unlock()
		l := uint64(l0)
		if *req.To != v0 {
			l = l1
		}
		return redistABI.Methods["currentRound"].Outputs.Pack(block / l)
	}))
	sched, err := config.ScheduleOf(l0, versions)
	if err != nil {
		t.Fatal(err)
	}
	reader := redistribution.NewVersionedRoundReader(txs, redistribution.RoundReaderVersionsOf(cs), func(block uint64) int {
		return config.VersionIndexAt(versions, sched, block)
	}, &oracle)

	head := uint64(b - 4*l0 + 3)
	backend := backendmock.New(backendmock.WithHeaderbyNumberFunc(func(context.Context, *big.Int) (*types.Header, error) {
		return &types.Header{Number: new(big.Int).SetUint64(head)}, nil
	}))
	state, err := storageincentives.NewRedistributionState(log.Noop, common.Address{}, mock.NewStateStore(), nil, transactionmock.New())
	if err != nil {
		t.Fatal(err)
	}
	blockTime := func() time.Duration { return time.Second }
	r := storageincentives.NewRevealer(state, nil, transactionmock.New(), backend, blockTime, l0, log.Noop)
	si := chainprofile.StorageIncentives{BlocksPerRound: l0, PhaseCheckBlocks: 5, CancelAtRemainingBlocks: 10}
	tr := newRoundTracker(log.Noop, si, l0, backend, blockTime, 10, r, reader, nil, versions)

	tr.PreconfirmNext(t.Context(), 0, head/l0)
	mu.Lock()
	defer mu.Unlock()
	var redist []common.Address
	for _, a := range reads {
		if a != oracle {
			redist = append(redist, a)
		}
	}
	if len(redist) != 1 || redist[0] != v1 {
		t.Fatalf("Redistribution reads went to %v, want one to the next version %s", redist, v1)
	}
	if !tr.MayPlay(1, b/l1) || tr.EpochStopped(1) {
		t.Fatal("agreeing contracts of the next round length stopped play")
	}
}
