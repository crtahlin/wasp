// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config

// ContractSet is the set of contracts that play one round together: the
// Redistribution contract of the round and the staking contract its
// Stakes() link names (wasp #1025, the #914 spec, section 1). The postage
// contract joins it with 914-C.
type ContractSet struct {
	Redistribution      ContractVersion
	RedistributionIndex int
	Staking             ContractVersion
	StakingIndex        int
}

// ContractSetIn returns the contract set of the round of the epoch under
// the round schedule s (#1026): the redistribution version of the round,
// and the staking version whose switch point is the latest one at or
// before the round's first block. Profile rule V2 puts every staking
// switch point on a redistribution switch point, in the same form, so both
// change together. No caller pairs versions itself. Both lists must pass
// ValidateContractVersions.
func (c ChainConfig) ContractSetIn(s Schedule, epoch int, round uint64) ContractSet {
	ri := VersionIndexIn(c.RedistributionVersions, epoch, round)
	si := StakingIndexIn(c.StakingVersions, s, epoch, round)
	return ContractSet{
		Redistribution:      c.RedistributionVersions[ri],
		RedistributionIndex: ri,
		Staking:             c.StakingVersions[si],
		StakingIndex:        si,
	}
}

// StakingIndexIn is the index of the staking version that plays the round
// of the epoch under s: in epoch 0 the last from-round entry at or before
// the round, as ForRound selects; in a later epoch the last from-block
// entry at or before the round's first block, and without one the last
// from-round entry, which starts before every from-block switch point.
// A staking list need not change at every epoch: it changes only where
// it has an entry.
func StakingIndexIn(versions []ContractVersion, s Schedule, epoch int, round uint64) int {
	if epoch == 0 {
		return VersionIndex(versions, round)
	}
	first := s.FirstBlock(epoch, round)
	i, lastRound := -1, 0
	for j, v := range versions {
		switch {
		case v.FromBlock == 0:
			lastRound = j
		case v.FromBlock <= first:
			i = j
		}
	}
	if i < 0 {
		return lastRound
	}
	return i
}

// StakingIndexAt is the index of the staking version that plays the round
// block is in under s, and false when that round's length is not known.
func StakingIndexAt(versions []ContractVersion, s Schedule, block uint64) (int, bool) {
	epoch, round, ok := s.At(block)
	if !ok {
		return 0, false
	}
	return StakingIndexIn(versions, s, epoch, round), true
}

// SwitchBlock is the first block of version v under s: its from-block, or
// its from-round times epoch 0's length; false when that length is not
// known.
func SwitchBlock(v ContractVersion, s Schedule) (uint64, bool) {
	if v.FromBlock != 0 {
		return v.FromBlock, true
	}
	l := s.Length(0)
	if l == 0 {
		return 0, false
	}
	return v.FromRound * l, true
}

// StakingIndexOf is the index of the staking version of the contract set
// that starts with the redistribution version v: for a from-block entry
// the last staking entry at or before its block, and for a from-round
// entry the staking version of its round. It needs no schedule, since rule
// V2 puts staking switch points on redistribution ones of the same form.
func StakingIndexOf(staking []ContractVersion, v ContractVersion) int {
	if v.FromBlock == 0 {
		return VersionIndex(staking, v.FromRound)
	}
	i, lastRound := -1, 0
	for j, s := range staking {
		switch {
		case s.FromBlock == 0:
			lastRound = j
		case s.FromBlock <= v.FromBlock:
			i = j
		}
	}
	if i < 0 {
		return lastRound
	}
	return i
}
