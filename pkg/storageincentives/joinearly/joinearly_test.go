// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package joinearly_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/joinearly"
)

// TestCopiedABIHash pins the copied v0.9.5 ABI (spec section 5).
func TestCopiedABIHash(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte(joinearly.RedistributionABIv095))
	if got := hex.EncodeToString(sum[:]); got != joinearly.ABIHash {
		t.Fatalf("copied ABI hash %s, want %s", got, joinearly.ABIHash)
	}
	if got := hex.EncodeToString(sum[:]); got != "89456e5b5276592a1fe12742cf3cb9c6f869dc133f85b0e7513a78202d98abcb" {
		t.Fatalf("copied ABI hash %s differs from the module's v0.9.5 ABI", got)
	}
}

// TestCopiedABIEncodesLikeMain: every function the lottery calls has the
// same selector and inputs in the copied v0.9.5 ABI as in the v0.9.4 ABI
// the main play uses (spec section 5).
func TestCopiedABIEncodesLikeMain(t *testing.T) {
	t.Parallel()
	lane := joinearly.MustParseABI()
	main, err := abi.JSON(strings.NewReader(config.Mainnet.RedistributionABI))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"commit", "reveal", "claim", "isWinner", "isParticipatingInUpcomingRound", "currentRoundAnchor", "currentRound"} {
		lm, ok := lane.Methods[name]
		if !ok {
			t.Errorf("%s: missing from the copied ABI", name)
			continue
		}
		mm, ok := main.Methods[name]
		if !ok {
			t.Fatalf("%s: missing from the main ABI", name)
		}
		if lm.Sig != mm.Sig || string(lm.ID) != string(mm.ID) {
			t.Errorf("%s: %s %x, main %s %x", name, lm.Sig, lm.ID, mm.Sig, mm.ID)
		}
	}
	ev, ok := lane.Events["Committed"]
	if !ok || ev.ID != joinearly.CommittedTopic {
		t.Fatalf("Committed topic %v, want %v", ev.ID, joinearly.CommittedTopic)
	}
	if want := common.HexToHash("0xaadc88121471799d39ee2bbe1dd30a4ab57510e2a33bd6e537de5fafd2daa886"); joinearly.CommittedTopic != want {
		t.Fatalf("Committed topic %v, want %v", joinearly.CommittedTopic, want)
	}
}

func committedLog(t *testing.T, round uint64, overlay common.Hash, height uint8, block uint64) types.Log {
	t.Helper()
	data := make([]byte, 96)
	new(big.Int).SetUint64(round).FillBytes(data[0:32])
	copy(data[32:64], overlay[:])
	data[95] = height
	return types.Log{Topics: []common.Hash{joinearly.CommittedTopic}, Data: data, BlockNumber: block}
}

func TestDecodeCommitted(t *testing.T) {
	t.Parallel()
	ov := common.HexToHash("0x01")
	ev, err := joinearly.DecodeCommitted(committedLog(t, 327900, ov, 1, 49840802))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Round != 327900 || ev.Overlay != ov || ev.Height != 1 || ev.Block != 49840802 {
		t.Fatalf("decoded %+v", ev)
	}
	// the same data packed by the ABI decodes the same
	lane := joinearly.MustParseABI()
	packed, err := lane.Events["Committed"].Inputs.Pack(big.NewInt(327900), [32]byte(ov), uint8(1))
	if err != nil {
		t.Fatal(err)
	}
	ev2, err := joinearly.DecodeCommitted(types.Log{Topics: []common.Hash{joinearly.CommittedTopic}, Data: packed})
	if err != nil || ev2.Round != 327900 || ev2.Overlay != ov || ev2.Height != 1 {
		t.Fatalf("ABI-packed: %+v %v", ev2, err)
	}
	if _, err := joinearly.DecodeCommitted(types.Log{Topics: []common.Hash{{1}}, Data: packed}); !errors.Is(err, joinearly.ErrNotCommitted) {
		t.Fatalf("other topic: %v", err)
	}
	if _, err := joinearly.DecodeCommitted(types.Log{Topics: []common.Hash{joinearly.CommittedTopic}, Data: packed[:64]}); err == nil {
		t.Fatal("short data decoded")
	}
}

func FuzzDecodeCommitted(f *testing.F) {
	f.Add(make([]byte, 96))
	f.Add(make([]byte, 0))
	f.Add(make([]byte, 95))
	f.Add(make([]byte, 97))
	full := make([]byte, 96)
	for i := range full {
		full[i] = 0xff
	}
	f.Add(full)
	f.Fuzz(func(t *testing.T, data []byte) {
		ev, err := joinearly.DecodeCommitted(types.Log{Topics: []common.Hash{joinearly.CommittedTopic}, Data: data})
		if err != nil {
			return
		}
		if len(data) != 96 {
			t.Fatalf("decoded %d bytes", len(data))
		}
		if common.BytesToHash(data[32:64]) != ev.Overlay {
			t.Fatal("overlay differs from the data")
		}
	})
}

// TestLaneOnlyOnMainnetOrOverride: chain 100 gives the compiled-in lane;
// Sepolia and other chains give none without both overrides; an override
// on chain 100 is refused (spec sections 1 and Configuration).
func TestLaneOnlyOnMainnetOrOverride(t *testing.T) {
	t.Parallel()
	o := joinearly.Options{Enabled: true, WatchBlocks: 20, PrecedenceRounds: 4}
	lane, ok, err := o.ForChain(100)
	if err != nil || !ok || lane.Address != joinearly.MainnetAddress || lane.UntilRound != 329983 {
		t.Fatalf("chain 100: %+v %v %v", lane, ok, err)
	}
	if joinearly.MainnetAddress != common.HexToAddress("0xf33A7b949C077b5c88534180B84876E07F8A4d06") {
		t.Fatal("mainnet address changed")
	}
	if _, ok, err := o.ForChain(11155111); ok || err != nil {
		t.Fatalf("sepolia: %v %v", ok, err)
	}
	ov := o
	ov.OverrideAddress = common.HexToAddress("0x1234")
	ov.OverrideUntilRound = 500
	if err := ov.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ov.ForChain(100); !errors.Is(err, joinearly.ErrOverrideOnMainnet) {
		t.Fatalf("override on chain 100: %v", err)
	}
	if _, _, err := ov.ForChain(11155111); !errors.Is(err, joinearly.ErrOverrideOnMainnet) {
		t.Fatalf("override on Sepolia: %v", err)
	}
	if _, err := joinearly.ParseAddress("0xnothex"); err == nil {
		t.Fatal("bad address parsed")
	}
	lane, ok, err = ov.ForChain(4242)
	if err != nil || !ok || lane.Address != ov.OverrideAddress || lane.UntilRound != 500 {
		t.Fatalf("override on 4242: %+v %v %v", lane, ok, err)
	}
	half := o
	half.OverrideAddress = ov.OverrideAddress
	if err := half.Validate(); err == nil {
		t.Fatal("address override without until round accepted")
	}
	zero := o
	zero.WatchBlocks = 0
	if err := zero.Validate(); err == nil {
		t.Fatal("watch blocks 0 accepted")
	}
	big := o
	big.PrecedenceRounds = 65
	if err := big.Validate(); err == nil {
		t.Fatal("precedence 65 accepted")
	}
	if w, capped := (joinearly.Options{WatchBlocks: 40}).WatchBlocksFor(152); w != 33 || !capped {
		t.Fatalf("watch cap at 152: %d %v", w, capped)
	}
	if w, capped := (joinearly.Options{WatchBlocks: 20}).WatchBlocksFor(152); w != 20 || capped {
		t.Fatalf("watch 20 at 152: %d %v", w, capped)
	}
}

// TestDecodeRevealed: a Revealed log packed by the copied ABI decodes to
// its round and overlay.
func TestDecodeRevealed(t *testing.T) {
	t.Parallel()
	lane := joinearly.MustParseABI()
	ev, ok := lane.Events["Revealed"]
	if !ok || ev.ID != joinearly.RevealedTopic {
		t.Fatalf("Revealed topic %v, want %v", ev.ID, joinearly.RevealedTopic)
	}
	ov := common.HexToHash("0x0b")
	packed, err := ev.Inputs.Pack(big.NewInt(327900), [32]byte(ov), big.NewInt(10), big.NewInt(20), [32]byte{1}, uint8(11))
	if err != nil {
		t.Fatal(err)
	}
	got, err := joinearly.DecodeRevealed(types.Log{Topics: []common.Hash{joinearly.RevealedTopic}, Data: packed, BlockNumber: 7})
	if err != nil || got.Round != 327900 || got.Overlay != ov || got.Block != 7 {
		t.Fatalf("decoded %+v %v", got, err)
	}
	if _, err := joinearly.DecodeRevealed(types.Log{Topics: []common.Hash{joinearly.CommittedTopic}, Data: packed}); !errors.Is(err, joinearly.ErrNotRevealed) {
		t.Fatalf("committed topic: %v", err)
	}
}

func FuzzDecodeRevealed(f *testing.F) {
	f.Add(make([]byte, 192))
	f.Add(make([]byte, 0))
	f.Add(make([]byte, 191))
	f.Fuzz(func(t *testing.T, data []byte) {
		ev, err := joinearly.DecodeRevealed(types.Log{Topics: []common.Hash{joinearly.RevealedTopic}, Data: data})
		if err != nil {
			return
		}
		if len(data) != 192 || common.BytesToHash(data[32:64]) != ev.Overlay {
			t.Fatal("decoded inconsistent data")
		}
	})
}
