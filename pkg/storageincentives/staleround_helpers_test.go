// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import "testing"

// staleCount is the stale round data counter of kind.
func staleCount(t *testing.T, a *Agent, kind string) float64 {
	t.Helper()
	return gaugeValue(t, a.metrics.StaleRoundData.WithLabelValues(kind))
}

// setKeyWithAnchor stores a commit key with its anchor, as beginCommit
// does.
func setKeyWithAnchor(t *testing.T, s *RedistributionState, round uint64, key, anchor []byte) {
	t.Helper()
	if err := s.setCommitKey(round, key, anchor); err != nil {
		t.Fatal(err)
	}
}

func commitAnchor(s *RedistributionState, round uint64) []byte { return s.CommitAnchor(round) }

func commitAnchorOf(rd RoundData) []byte { return rd.CommitAnchor }

func keyUnchecked(s *RedistributionState, round uint64) bool { return s.keyUnchecked(round) }
