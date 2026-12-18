// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// rc1RoundData is RoundData as rc.1 and main before #1001 define it: the
// format redistribution_state must keep.
type rc1RoundData struct {
	CommitKey       []byte
	SampleData      *SampleData
	HasRevealed     bool
	CommitTx        common.Hash
	CommitTxs       []common.Hash
	CommitConfirmed bool
	RevealTxs       []common.Hash
	RevealSentBlock uint64
}

// TestMainStateBytesUnchanged: the main state's round data is written in
// exactly the format before #1001, with no Contract field (spec section
// 5). Mutation caught: a non-pointer Contract, which writes
// "Contract":"0x000...".
func TestMainStateBytesUnchanged(t *testing.T) {
	t.Parallel()
	state := createRedistribution(t, nil, nil)
	key := bytes.Repeat([]byte{7}, 32)
	if err := state.SetCommitKey(5, key); err != nil {
		t.Fatal(err)
	}
	tx := common.HexToHash("0x0a")
	if err := state.SetCommitTx(5, tx); err != nil {
		t.Fatal(err)
	}
	if err := state.AddRevealTx(5, common.HexToHash("0x0b"), 40); err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	if err := state.stateStore.Get(redistributionStatusKey, &raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("Contract")) {
		t.Fatalf("redistribution_state carries a Contract field: %s", raw)
	}
	var stored struct {
		RoundData map[uint64]json.RawMessage
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(rc1RoundData{CommitKey: key, CommitTx: tx, CommitTxs: []common.Hash{tx}, RevealTxs: []common.Hash{common.HexToHash("0x0b")}, RevealSentBlock: 40})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored.RoundData[5], want) {
		t.Fatalf("round data\n%s\nwant\n%s", stored.RoundData[5], want)
	}
}

// TestJoinEarlyStateSeparateKey: the lane's state stores its rounds, with
// the lane's contract next to each commit key, under its own key; the main
// key is untouched; block, round and phase come from the main state; and
// the purge runs on the main state's round (spec section 5). Mutations
// caught: the lane writing redistribution_state; the purge on the lane's
// own round, which is never set.
func TestJoinEarlyStateSeparateKey(t *testing.T) {
	t.Parallel()
	main := createRedistribution(t, nil, nil)
	laneAddr := common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06")
	lane, err := NewJoinEarlyState(main, laneAddr, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := lane.SetCommitKey(30, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if c := lane.roundContract(30); c == nil || *c != laneAddr {
		t.Fatalf("lane round contract %v, want %v", c, laneAddr)
	}
	if live, err := JoinEarlyLiveRounds(main.stateStore, 0, 152); err != nil || len(live) != 1 || live[0].ChainID == nil || *live[0].ChainID != 100 {
		t.Fatalf("live rounds %+v %v; want round 30 on chain 100", live, err)
	}
	if _, ok := main.CommitKey(30); ok {
		t.Fatal("the lane's commit key is in the main state")
	}
	var mainRaw json.RawMessage
	if err := main.stateStore.Get(redistributionStatusKey, &mainRaw); err == nil && bytes.Contains(mainRaw, []byte("Contract")) {
		t.Fatalf("main key written by the lane: %s", mainRaw)
	}
	if live, err := JoinEarlyLiveRounds(main.stateStore, 0, 0); err != nil || len(live) != 1 || live[0].Revealed {
		t.Fatalf("live lane rounds %+v, %v; want round 30 owed", live, err)
	}
	reopened, err := NewJoinEarlyState(main, laneAddr, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.CommitKey(30); !ok {
		t.Fatal("lane commit key not persisted under the lane key")
	}

	// round 30's reveal phase ends at block 30*152+76: owed before it,
	// not after (the deadline OwedAtStart uses)
	if live, _ := JoinEarlyLiveRounds(main.stateStore, 30*152+75, 152); len(live) != 1 {
		t.Fatalf("round 30 not owed at its last reveal block: %+v", live)
	}
	if live, _ := JoinEarlyLiveRounds(main.stateStore, 30*152+76, 152); len(live) != 0 {
		t.Fatalf("round 30 still owed after its reveal phase: %+v", live)
	}

	main.SetCurrentEvent(reveal, 33)
	main.SetCurrentBlock(33*152 + 40)
	if r, p := lane.currentRoundAndPhase(); r != 33 || p != reveal {
		t.Fatalf("lane round and phase %d %v, want main's 33 reveal", r, p)
	}
	if b := lane.currentBlock(); b != 33*152+40 {
		t.Fatalf("lane block %d", b)
	}

	// an old round no longer owed is purged on the main state's round
	if err := lane.SetCommitKey(2, []byte{2}); err != nil {
		t.Fatal(err)
	}
	lane.SetHasRevealed(2)
	lane.purgeStaleRoundData(func(uint64) bool { return true })
	if _, ok := lane.CommitKey(2); ok {
		t.Fatal("round 2 not purged at main round 33")
	}
	if _, ok := lane.CommitKey(30); !ok {
		t.Fatal("round 30 purged")
	}
	lane.SetHasRevealed(30)
	// revealed: live only until its claim phase ends, at block 31*152
	if live, _ := JoinEarlyLiveRounds(main.stateStore, 30*152+100, 152); len(live) != 1 || !live[0].Revealed {
		t.Fatalf("revealed round 30 not claimable in its claim phase: %+v", live)
	}
	if live, _ := JoinEarlyLiveRounds(main.stateStore, 31*152, 152); len(live) != 0 {
		t.Fatalf("revealed round 30 still live after its claim phase: %+v", live)
	}
}
