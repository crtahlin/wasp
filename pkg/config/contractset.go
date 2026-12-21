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

// ContractSet returns the contract set of round: the redistribution
// version of the round, and the staking version whose switch point is the
// latest one at or before the start of the round. Profile rule V2 puts
// every staking switch point on a redistribution switch point, so both
// change together. No caller pairs versions itself. Both lists must pass
// ValidateContractVersions.
func (c ChainConfig) ContractSet(round uint64) ContractSet {
	ri := VersionIndex(c.RedistributionVersions, round)
	si := StakingIndex(c.StakingVersions, round)
	return ContractSet{
		Redistribution:      c.RedistributionVersions[ri],
		RedistributionIndex: ri,
		Staking:             c.StakingVersions[si],
		StakingIndex:        si,
	}
}

// StakingIndex is the index of the staking version that plays round: the
// last entry whose switch point is at or before the round. It is the
// selection ContractSet makes, for a caller that holds only the staking
// list.
func StakingIndex(versions []ContractVersion, round uint64) int {
	return VersionIndex(versions, round)
}
