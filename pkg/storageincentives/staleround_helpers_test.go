// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import "testing"

// The helpers below stand in for what the change adds (#933), so that the
// tests build and run, and fail, against the code before it.

func staleCount(*testing.T, *Agent, string) float64 { return 0 }

func setKeyWithAnchor(t *testing.T, s *RedistributionState, round uint64, key, _ []byte) {
	t.Helper()
	if err := s.SetCommitKey(round, key); err != nil {
		t.Fatal(err)
	}
}

func commitAnchor(*RedistributionState, uint64) []byte { return nil }

func commitAnchorOf(RoundData) []byte { return nil }

func keyUnchecked(*RedistributionState, uint64) bool { return false }
