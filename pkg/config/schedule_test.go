// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/ethersphere/bee/v2/pkg/config"
)

// The switch of the contract-set-switch spec's example: rounds of 152
// blocks up to block 50,157,720, a multiple of both 152 and 380, and
// rounds of 380 from it. The contract numbers rounds as block / L from
// block 0, so the round number falls from 329,984 to 131,994.
const (
	fallBlock = 50_157_720
	fallL0    = 152
	fallL1    = 380
)

// TestScheduleOneEpochIsToday: with one round length every function of
// the schedule is today's arithmetic, block / L, round x L, the phase
// starts at L/4 and L/2 and round + 1, for L = 152 and 76 over rounds 0 to
// 1000 (spec section 4.2). A guard: it asserts only what main computes.
func TestScheduleOneEpochIsToday(t *testing.T) {
	t.Parallel()

	for _, l := range []uint64{152, 76} {
		s := config.OneEpoch(l)
		if s.Epochs() != 1 || s.Length(0) != l {
			t.Fatalf("L=%d: %d epochs, length %d", l, s.Epochs(), s.Length(0))
		}
		for round := uint64(0); round <= 1000; round++ {
			first := round * l
			if got := s.FirstBlock(0, round); got != first {
				t.Fatalf("L=%d: FirstBlock(0, %d) = %d, want %d", l, round, got, first)
			}
			reveal, claim := s.PhaseBlocks(0, round)
			if reveal != first+l/4 || claim != first+l/2 {
				t.Fatalf("L=%d round %d: phase blocks %d, %d, want %d, %d", l, round, reveal, claim, first+l/4, first+l/2)
			}
			if e, r := s.Next(0, round); e != 0 || r != round+1 {
				t.Fatalf("L=%d: Next(0, %d) = (%d, %d)", l, round, e, r)
			}
			e, r, ok := s.Prev(0, round)
			if round == 0 {
				if ok {
					t.Fatalf("L=%d: Prev(0, 0) = (%d, %d), want none", l, e, r)
				}
			} else if !ok || e != 0 || r != round-1 {
				t.Fatalf("L=%d: Prev(0, %d) = (%d, %d, %t)", l, round, e, r, ok)
			}
			for _, b := range []uint64{first, first + l/4 - 1, first + l/4, first + l/2, first + l - 1} {
				if e, r, ok := s.At(b); !ok || e != 0 || r != b/l {
					t.Fatalf("L=%d: At(%d) = (%d, %d, %t), want (0, %d)", l, b, e, r, ok, b/l)
				}
			}
		}
	}
}

// TestScheduleFallingRounds: at a switch from 152 to 380 the round number
// falls, and the round after the last old one is the first new one, not
// round + 1 (spec section 4.1, 4.2). Mutation caught: Next = round + 1
// across an epoch end.
func TestScheduleFallingRounds(t *testing.T) {
	t.Parallel()

	s, err := config.NewSchedule(config.Epoch{Length: fallL0}, config.Epoch{FromBlock: fallBlock, Length: fallL1})
	if err != nil {
		t.Fatal(err)
	}
	if e, r, ok := s.At(fallBlock - 1); !ok || e != 0 || r != 329984 {
		t.Fatalf("At(B-1) = (%d, %d, %t), want (0, 329984)", e, r, ok)
	}
	if e, r, ok := s.At(fallBlock); !ok || e != 1 || r != 131994 {
		t.Fatalf("At(B) = (%d, %d, %t), want (1, 131994)", e, r, ok)
	}
	if e, r := s.Next(0, 329984); e != 1 || r != 131994 {
		t.Fatalf("Next(0, 329984) = (%d, %d), want (1, 131994)", e, r)
	}
	if e, r, ok := s.Prev(1, 131994); !ok || e != 0 || r != 329984 {
		t.Fatalf("Prev(1, 131994) = (%d, %d, %t), want (0, 329984)", e, r, ok)
	}
	if e, r := s.Next(1, 131994); e != 1 || r != 131995 {
		t.Fatalf("Next(1, 131994) = (%d, %d)", e, r)
	}
	if got := s.FirstBlock(1, 131994); got != fallBlock {
		t.Fatalf("FirstBlock(1, 131994) = %d, want %d", got, fallBlock)
	}
	if reveal, claim := s.PhaseBlocks(1, 131994); reveal != fallBlock+95 || claim != fallBlock+190 {
		t.Fatalf("phase blocks of the first new round %d, %d", reveal, claim)
	}

	// rising round numbers: 152 to 76
	up, err := config.NewSchedule(config.Epoch{Length: 152}, config.Epoch{FromBlock: fallBlock, Length: 76})
	if err != nil {
		t.Fatal(err)
	}
	if e, r := up.Next(0, 329984); e != 1 || r != 659970 {
		t.Fatalf("152 to 76: Next(0, 329984) = (%d, %d), want (1, 659970)", e, r)
	}
}

// TestScheduleRefusesMisplacedEpoch: an epoch must start at a first block
// of a round under both lengths (rule V4); the error names both lengths
// and the nearest valid block.
func TestScheduleRefusesMisplacedEpoch(t *testing.T) {
	t.Parallel()

	_, err := config.NewSchedule(config.Epoch{Length: fallL0}, config.Epoch{FromBlock: 50_157_416, Length: fallL1})
	if !errors.Is(err, config.ErrInvalidSchedule) {
		t.Fatalf("error %v", err)
	}
	for _, want := range []string{"152", "380", "50157720"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	if _, err := config.NewSchedule(config.Epoch{Length: fallL0}, config.Epoch{FromBlock: 100, Length: 0}); err == nil {
		t.Error("an epoch of length 0 is accepted")
	}
	if _, err := config.NewSchedule(config.Epoch{FromBlock: 1, Length: fallL0}); err == nil {
		t.Error("an epoch 0 that does not start at block 0 is accepted")
	}
}

// TestVersionOfEpochRound: a from-block entry is the version of every
// round of its epoch, and never of a round of epoch 0, whatever the round
// number (section 4.2: a round number alone is ambiguous once numbers
// fall).
func TestVersionOfEpochRound(t *testing.T) {
	t.Parallel()

	v0 := common.HexToAddress("0x1000000000000000000000000000000000000001")
	v1 := common.HexToAddress("0x1000000000000000000000000000000000000002")
	v2 := common.HexToAddress("0x1000000000000000000000000000000000000003")
	versions := []config.ContractVersion{
		{Address: v0},
		{Address: v1, FromRound: 329983},
		{Address: v2, FromBlock: fallBlock, RoundLength: fallL1},
	}
	if err := config.ValidateContractVersions(versions); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		epoch int
		round uint64
		want  common.Address
	}{
		{0, 0, v0},
		{0, 329982, v0},
		{0, 329983, v1},
		{0, 329984, v1},
		{1, 131994, v2},
		{1, 329983, v2},
		{1, 1 << 32, v2},
	} {
		if got := versions[config.VersionIndexIn(versions, tc.epoch, tc.round)].Address; got != tc.want {
			t.Errorf("(%d, %d): %s, want %s", tc.epoch, tc.round, got, tc.want)
		}
	}
	// ForRound of #945 keeps its meaning in epoch 0: a from-block entry
	// is never selected by a round number
	if got := config.ForRound(versions, 1<<32).Address; got != v1 {
		t.Errorf("ForRound(2^32) = %s, want %s", got, v1)
	}
	s, err := config.ScheduleOf(fallL0, versions)
	if err != nil {
		t.Fatal(err)
	}
	if s.Epochs() != 2 || s.Length(1) != fallL1 {
		t.Fatalf("schedule of the list: %d epochs", s.Epochs())
	}
	if got := config.VersionIndexAt(versions, s, fallBlock-1); got != 1 {
		t.Errorf("version at B-1: %d", got)
	}
	if got := config.VersionIndexAt(versions, s, fallBlock); got != 2 {
		t.Errorf("version at B: %d", got)
	}
}

// TestFromRoundAfterFromBlockInvalid: once an entry gives from-block, a
// later entry with from-round is ambiguous and the list is refused (rule
// V8); a from-block entry needs a round length.
func TestFromRoundAfterFromBlockInvalid(t *testing.T) {
	t.Parallel()

	a := common.HexToAddress("0x1000000000000000000000000000000000000001")
	for name, vs := range map[string][]config.ContractVersion{
		"from-round after from-block": {{Address: a}, {Address: a, FromBlock: fallBlock, RoundLength: fallL1}, {Address: a, FromRound: 200000}},
		"from-block without length":   {{Address: a}, {Address: a, FromBlock: fallBlock}},
		"falling from-block":          {{Address: a}, {Address: a, FromBlock: fallBlock, RoundLength: fallL1}, {Address: a, FromBlock: fallBlock - 760, RoundLength: fallL1}},
		"length without from-block":   {{Address: a}, {Address: a, FromRound: 5, RoundLength: fallL1}},
	} {
		if err := config.ValidateContractVersions(vs); !errors.Is(err, config.ErrInvalidContractVersions) {
			t.Errorf("%s: error %v", name, err)
		}
	}
}
