// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config

import (
	"errors"
	"fmt"
)

// The round schedule (wasp #1026, the contract-set-switch spec, section
// 4). The Redistribution contract numbers rounds as block / L from block
// 0, with L its compiled-in round length. A redistribution entry with
// from-block and a round length starts a new epoch: from that block the
// new contract's L applies, and the round number jumps, forward when L
// falls and backward when it rises. A round is therefore named by its
// epoch and its number; its number alone is ambiguous once numbers fall.
// With one epoch every function below is today's arithmetic.

// ErrInvalidSchedule is returned when epochs do not form a round schedule.
var ErrInvalidSchedule = errors.New("config: invalid round schedule")

// Epoch is a stretch of blocks with one round length. Epoch 0 starts at
// block 0; a Length of 0 means not known yet (auto, not learned).
type Epoch struct {
	FromBlock uint64
	Length    uint64
}

// Schedule maps blocks to rounds over every epoch. The zero value has no
// epoch; NewSchedule, OneEpoch and ScheduleOf build one.
type Schedule struct {
	epochs []Epoch
}

// PhaseOffsets returns how many blocks into a round of length l the
// reveal phase and the claim phase start: L/4 and L/2, with integer
// division, as the contract divides a round.
func PhaseOffsets(l uint64) (revealStart, claimStart uint64) {
	return l / 4, l / 2
}

// OneEpoch is the schedule of a single round length l, today's.
func OneEpoch(l uint64) Schedule {
	return Schedule{epochs: []Epoch{{Length: l}}}
}

// NewSchedule checks and returns the schedule of epochs. Epoch 0 starts
// at block 0. Every later epoch states its length, starts after the one
// before it, and starts at a first block of a round under both its own
// length and the previous one (rule V4), so that the last old round and
// the first new round are both complete. A previous length of 0 (not
// known yet) is not checked.
func NewSchedule(epochs ...Epoch) (Schedule, error) {
	if len(epochs) == 0 {
		return Schedule{}, fmt.Errorf("%w: no epoch", ErrInvalidSchedule)
	}
	if epochs[0].FromBlock != 0 {
		return Schedule{}, fmt.Errorf("%w: epoch 0 starts at block %d, not 0", ErrInvalidSchedule, epochs[0].FromBlock)
	}
	for i := 1; i < len(epochs); i++ {
		prev, e := epochs[i-1], epochs[i]
		if e.Length == 0 {
			return Schedule{}, fmt.Errorf("%w: epoch %d from block %d states no round length", ErrInvalidSchedule, i, e.FromBlock)
		}
		if e.FromBlock <= prev.FromBlock {
			return Schedule{}, fmt.Errorf("%w: epoch %d starts at block %d, not after epoch %d's start %d", ErrInvalidSchedule, i, e.FromBlock, i-1, prev.FromBlock)
		}
		if e.FromBlock%e.Length != 0 || (prev.Length != 0 && e.FromBlock%prev.Length != 0) {
			return Schedule{}, fmt.Errorf("%w: epoch %d: block %d is not a first block of a round under both %d and %d blocks per round; the nearest block that is: %d",
				ErrInvalidSchedule, i, e.FromBlock, prev.Length, e.Length, nearestCommonStart(e.FromBlock, prev.Length, e.Length))
		}
	}
	return Schedule{epochs: append([]Epoch(nil), epochs...)}, nil
}

// nearestCommonStart is the multiple of both a and b nearest to block,
// the later one on a tie; a of 0 counts as 1.
func nearestCommonStart(block, a, b uint64) uint64 {
	if a == 0 {
		a = 1
	}
	m := a / gcd(a, b) * b
	below := block / m * m
	if block-below < below+m-block {
		return below
	}
	return below + m
}

func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// LaterEpochs returns the epochs the from-block entries of a version list
// start, in order: every entry with FromBlock starts one.
func LaterEpochs(versions []ContractVersion) []Epoch {
	var out []Epoch
	for _, v := range versions {
		if v.FromBlock != 0 {
			out = append(out, Epoch{FromBlock: v.FromBlock, Length: v.RoundLength})
		}
	}
	return out
}

// ScheduleOf is the schedule of a redistribution version list with epoch
// 0's length l0 (0 when not known). A from-block entry must also start
// after the switch block of the last from-round entry, FromRound x l0,
// or that version would never play.
func ScheduleOf(l0 uint64, versions []ContractVersion) (Schedule, error) {
	later := LaterEpochs(versions)
	if len(later) > 0 && l0 != 0 {
		for _, v := range versions {
			if v.FromBlock == 0 && v.FromRound*l0 >= later[0].FromBlock {
				return Schedule{}, fmt.Errorf("%w: the entry from round %d starts at block %d, at or after the first from-block entry's block %d", ErrInvalidSchedule, v.FromRound, v.FromRound*l0, later[0].FromBlock)
			}
		}
	}
	return NewSchedule(append([]Epoch{{Length: l0}}, later...)...)
}

// Epochs is the number of epochs.
func (s Schedule) Epochs() int { return len(s.epochs) }

// Epoch returns epoch i.
func (s Schedule) Epoch(i int) Epoch { return s.epochs[i] }

// Length is the round length of epoch i, 0 when it is not known or there
// is no such epoch.
func (s Schedule) Length(i int) uint64 {
	if i < 0 || i >= len(s.epochs) {
		return 0
	}
	return s.epochs[i].Length
}

// WithLength0 returns the schedule with epoch 0's length set to l.
func (s Schedule) WithLength0(l uint64) Schedule {
	if len(s.epochs) == 0 {
		return OneEpoch(l)
	}
	out := Schedule{epochs: append([]Epoch(nil), s.epochs...)}
	out.epochs[0].Length = l
	return out
}

// epochAt is the epoch whose FromBlock is the largest at or below block.
func (s Schedule) epochAt(block uint64) int {
	i := 0
	for j := 1; j < len(s.epochs); j++ {
		if s.epochs[j].FromBlock <= block {
			i = j
		}
	}
	return i
}

// At returns the epoch block is in and its round there, block / L of that
// epoch. ok is false when that epoch's length is not known.
func (s Schedule) At(block uint64) (epoch int, round uint64, ok bool) {
	if len(s.epochs) == 0 {
		return 0, 0, false
	}
	epoch = s.epochAt(block)
	l := s.epochs[epoch].Length
	if l == 0 {
		return epoch, 0, false
	}
	return epoch, block / l, true
}

// FirstBlock is the first block of the round, round x L of its epoch; 0
// when that length is not known.
func (s Schedule) FirstBlock(epoch int, round uint64) uint64 {
	return round * s.Length(epoch)
}

// PhaseBlocks returns the first block of the round's reveal phase and of
// its claim phase.
func (s Schedule) PhaseBlocks(epoch int, round uint64) (revealStart, claimStart uint64) {
	l := s.Length(epoch)
	r, c := PhaseOffsets(l)
	return round*l + r, round*l + c
}

// Next returns the round after the round in time: round + 1 inside an
// epoch, and the first round of the next epoch, B / L1, at an epoch's end.
func (s Schedule) Next(epoch int, round uint64) (int, uint64) {
	end := (round + 1) * s.Length(epoch)
	if n := epoch + 1; n < len(s.epochs) && end >= s.epochs[n].FromBlock {
		return n, s.epochs[n].FromBlock / s.epochs[n].Length
	}
	return epoch, round + 1
}

// Prev returns the round before the round in time: round - 1 inside an
// epoch, and the last round of the previous epoch at an epoch's first
// round. ok is false for round 0 of epoch 0, and when the previous
// epoch's length is not known.
func (s Schedule) Prev(epoch int, round uint64) (int, uint64, bool) {
	if epoch > 0 && epoch < len(s.epochs) && round*s.epochs[epoch].Length <= s.epochs[epoch].FromBlock {
		p := s.epochs[epoch-1]
		if p.Length == 0 {
			return 0, 0, false
		}
		return epoch - 1, s.epochs[epoch].FromBlock/p.Length - 1, true
	}
	if round == 0 {
		return 0, 0, false
	}
	return epoch, round - 1, true
}

// VersionIndexIn is the index in versions of the version that plays the
// round of the epoch: in epoch 0 ForRound's choice among the from-round
// entries, in epoch e the e-th from-block entry.
func VersionIndexIn(versions []ContractVersion, epoch int, round uint64) int {
	if epoch == 0 {
		return VersionIndex(versions, round)
	}
	n := 0
	for i, v := range versions {
		if v.FromBlock == 0 {
			continue
		}
		n++
		if n == epoch {
			return i
		}
	}
	return VersionIndex(versions, round)
}

// VersionIndexAt is the index of the version that plays the round block
// is in under s; with the round's length not known, version 0.
func VersionIndexAt(versions []ContractVersion, s Schedule, block uint64) int {
	epoch, round, ok := s.At(block)
	if !ok {
		return 0
	}
	return VersionIndexIn(versions, epoch, round)
}
