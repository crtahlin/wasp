// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build replay

package main

import "testing"

// TestReplayABIPerRound: the replay encodes a round's calls with the ABI
// of the contract version of that round (#946): v0.9.4, which has
// OutOfDepth(), up to round 329982 and v0.9.5 from 329983.
func TestReplayABIPerRound(t *testing.T) {
	for round, old := range map[uint64]bool{0: true, 329982: true, 329983: false, 400000: false} {
		_, has := redistABIFor(round).Errors["OutOfDepth"]
		if has != old {
			t.Errorf("round %d: ABI has OutOfDepth() %v, want %v", round, has, old)
		}
	}
}
