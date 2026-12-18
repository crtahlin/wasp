// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

var (
	ecPlayed  = common.HexToAddress("0xaaaa") // the contract the main play uses from this start
	ecEarlier = common.HexToAddress("0xbbbb") // the contract a round before the start went to
)

// restartedRevealer builds the main Revealer as a start does, after the
// round's commit key was stored: the round is a startup round. Its
// contract is h.main, at ecPlayed; any other address is h.other.
func restartedRevealer(h *laneHarness, record common.Address) *Revealer {
	rv := NewRevealer(h.state, h.main, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
	rv.SetEarlierContract(ecPlayed, record, func(common.Address) redistribution.Contract { return h.other })
	return rv
}

// TestEarlierContractOwedReveal: after a restart that changes the main
// play's contract (redistribution-use-new-contract, either direction), a
// reveal owed from before the start goes to the contract its commit went
// to: the stored commit transaction's target, else the persisted chain
// state's contract (#1001). Mutations caught: revealing through the main
// contract; ignoring the stored commit transaction; ignoring the record.
func TestEarlierContractOwedReveal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		commitTo *common.Address // stored commit transaction's target, nil for none
		record   common.Address
	}{
		// setting turned on: the round went to the old contract
		{name: "on_with_commit_tx", commitTo: &ecEarlier, record: ecEarlier},
		{name: "on_without_commit_tx", record: ecEarlier},
		// the commit transaction decides over a record that names the
		// played contract
		{name: "commit_tx_over_record", commitTo: &ecEarlier, record: ecPlayed},
		// setting turned off again: the round went to the new contract,
		// which the record names; same routing in reverse
		{name: "off_with_commit_tx", commitTo: &ecEarlier, record: ecEarlier},
		{name: "off_without_commit_tx", record: ecEarlier},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newLaneHarness(t, ljRound*ljL+ljL/4, laneOpts{noLane: true})
				if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
					t.Fatal(err)
				}
				if tc.commitTo != nil {
					tx := common.Hash{0x77}
					h.stored[tx] = &transaction.StoredTransaction{To: tc.commitTo}
					if err := h.state.SetCommitTx(ljRound, tx); err != nil {
						t.Fatal(err)
					}
				}
				h.state.SetSampleData(ljRound-1, SampleData{ReserveSampleHash: swarm.RandAddress(t), StorageRadius: 1}, 0)
				h.state.SetCurrentBlock(h.chain.block())
				rv := restartedRevealer(h, tc.record)
				defer rv.Close()

				ctx, cancel := context.WithTimeout(context.Background(), ljL/4*testBlockTime)
				defer cancel()
				rv.revealUntil(ctx, ljRound)
				if n := h.log.count("reveal:other"); n == 0 {
					t.Fatalf("the owed reveal was not sent to the earlier contract: %v", h.log.list())
				}
				if n := h.log.count("reveal:main"); n != 0 {
					t.Fatal("the owed reveal went to the contract played now")
				}
			})
		})
	}
}

// TestEarlierContractRoundsOfThisRun: a round committed after the start
// goes to the main play's contract, whatever the record says; a startup
// round whose commit transaction went to the played contract does too
// (#1001). Mutation caught: routing every round to the record.
func TestEarlierContractRoundsOfThisRun(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, 0, laneOpts{noLane: true})
	if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
		t.Fatal(err)
	}
	tx := common.Hash{0x78}
	h.stored[tx] = &transaction.StoredTransaction{To: &ecPlayed}
	if err := h.state.SetCommitTx(ljRound, tx); err != nil {
		t.Fatal(err)
	}
	rv := restartedRevealer(h, ecEarlier)
	defer rv.Close()
	if c := rv.revealContract(ljRound); c != redistribution.Contract(h.main) {
		t.Fatalf("startup round committed to the played contract: %v", c)
	}
	if _, elsewhere := rv.Elsewhere(ljRound); elsewhere {
		t.Fatal("startup round committed to the played contract counts as elsewhere")
	}
	if err := h.state.SetCommitKey(ljRound+1, []byte{2}); err != nil {
		t.Fatal(err)
	}
	if c := rv.revealContract(ljRound + 1); c != redistribution.Contract(h.main) {
		t.Fatalf("a round of this run: %v, want the played contract", c)
	}
	// without SetEarlierContract nothing is elsewhere
	plain := NewRevealer(h.state, h.main, h.txs, h.chain, func() time.Duration { return testBlockTime }, ljL, log.Noop)
	defer plain.Close()
	if _, elsewhere := plain.Elsewhere(ljRound); elsewhere {
		t.Fatal("a plain revealer routes elsewhere")
	}
}

// TestEarlierContractClaimSkipped: the claim of a round revealed to the
// earlier contract is skipped without asking either contract (#1001).
// Mutation caught: claiming through the played contract.
func TestEarlierContractClaimSkipped(t *testing.T) {
	t.Parallel()
	h := newLaneHarness(t, ljRound*ljL+ljL/2, laneOpts{noLane: true})
	if err := h.state.SetCommitKey(ljRound, []byte{1}); err != nil {
		t.Fatal(err)
	}
	h.state.SetHasRevealed(ljRound)
	h.main.winner = true
	rv := restartedRevealer(h, ecEarlier)
	defer rv.Close()
	h.agent.revealer = rv
	h.agent.lane = nil
	if err := h.agent.handleClaim(context.Background(), ljRound); err != nil {
		t.Fatal(err)
	}
	if n := h.log.count("winner:main") + h.log.count("claim:main") + h.log.count("winner:other") + h.log.count("claim:other"); n != 0 {
		t.Fatalf("the earlier round's claim asked a contract: %v", h.log.list())
	}
}
