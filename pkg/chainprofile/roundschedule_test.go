// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/chainprofile"
)

// epochFile is a file without base on chain 4242, which has no
// compiled-in list, whose redistribution list has the entries given.
func epochFile(blocksPerRound, entries string) string {
	return fmt.Sprintf(`name: local-epochs
chain-id: 4242
block-time:
  fallback: 1s
randomness: beacon
contracts:
  postage-stamp:
    address: "0x1000000000000000000000000000000000000001"
    deploy-block: 7
  redistribution:
    versions:
      - address: "0x1000000000000000000000000000000000000002"
        abi: v0.9.4
        from-round: 0
%s
  staking:
    address: "0x1000000000000000000000000000000000000003"
tokens:
  swarm:
    address: "0x1000000000000000000000000000000000000004"
storage-incentives:
  blocks-per-round: %s
postage:
  snapshot: off
`, entries, blocksPerRound)
}

func epochEntry(fromKey string, from uint64, length string) string {
	s := fmt.Sprintf("      - address: \"0x1000000000000000000000000000000000000005\"\n        abi: v0.9.5\n        %s: %d\n", fromKey, from)
	if length != "" {
		s += fmt.Sprintf("        round-length: %s\n", length)
	}
	return s
}

func pendingText(res chainprofile.Result) string {
	if res.Pending == nil {
		return ""
	}
	return res.Pending.Error()
}

// TestFromBlockMustFitBothLengths: an entry that changes the round length
// must start at a first block of a round under both lengths (rule V4):
// 50,157,416 is a multiple of 152 but not of 380, and the refusal names
// both lengths and 50,157,720, the nearest block that fits. A block that
// fits loads, with its epoch in the list.
func TestFromBlockMustFitBothLengths(t *testing.T) {
	t.Parallel()

	res, _ := load(t, writeFile(t, epochFile("152", epochEntry("from-block", 50_157_416, "380"))), 4242, chainprofile.Flags{})
	msg := pendingText(res)
	if msg == "" {
		t.Fatal("a from-block that is not a multiple of the new length loads")
	}
	for _, want := range []string{"152", "380", "50157720"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not name %s", msg, want)
		}
	}

	res, _ = load(t, writeFile(t, epochFile("152", epochEntry("from-block", 50_157_720, "380"))), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("a from-block that fits both lengths is refused: %v", res.Pending)
	}
	cfg, _ := res.Profile.ChainConfig(4242)
	vs := cfg.RedistributionVersions
	if got := fmt.Sprintf("%+v", vs); len(vs) != 2 || !strings.Contains(got, "FromRound:0 FromBlock:50157720 RoundLength:380") {
		t.Fatalf("list %s", got)
	}
}

// TestFromRoundAfterFromBlockRefused: after an entry with from-block, an
// entry with from-round is refused, because a round number is ambiguous
// once two epochs can hold it (rule V8).
func TestFromRoundAfterFromBlockRefused(t *testing.T) {
	t.Parallel()

	entries := epochEntry("from-block", 50_157_720, "380") + epochEntry("from-round", 200_000, "")
	res, _ := load(t, writeFile(t, epochFile("152", entries)), 4242, chainprofile.Flags{})
	if msg := pendingText(res); !strings.Contains(msg, "ambiguous") {
		t.Fatalf("refusal %q", msg)
	}
}

// TestLaterEpochStatesLength: blocks-per-round auto applies to epoch 0
// only; a later epoch always states its length (rule V7), and an entry
// with from-block and no round-length, or round-length with from-round,
// is refused.
func TestLaterEpochStatesLength(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		perRound, entries, want string
	}{
		"auto later epoch":          {"152", epochEntry("from-block", 50_157_720, "auto"), "epoch 0 only"},
		"from-block without length": {"152", epochEntry("from-block", 50_157_720, ""), "needs round-length"},
		"length with from-round":    {"152", epochEntry("from-round", 5, "380"), "only with from-block"},
	} {
		res, _ := load(t, writeFile(t, epochFile(tc.perRound, tc.entries)), 4242, chainprofile.Flags{})
		if msg := pendingText(res); !strings.Contains(msg, tc.want) {
			t.Errorf("%s: refusal %q, want it to name %q", name, msg, tc.want)
		}
	}

	// auto for epoch 0 with a stated later epoch loads
	// auto for epoch 0 next to a later epoch is refused: a node started
	// after its block could not learn epoch 0's length (ErrAutoWithEpochs)
	res, _ := load(t, writeFile(t, epochFile("auto", epochEntry("from-block", 50_157_720, "380"))), 4242, chainprofile.Flags{})
	if !errors.Is(res.Pending, chainprofile.ErrAutoWithEpochs) {
		t.Fatalf("auto epoch 0 with a later epoch: refusal %v", res.Pending)
	}
	// auto with a from-round list only still loads
	res, _ = load(t, writeFile(t, epochFile("auto", epochEntry("from-round", 26, ""))), 4242, chainprofile.Flags{})
	if res.Pending != nil {
		t.Fatalf("auto with a from-round list is refused: %v", res.Pending)
	}
	// from-block 0 names the problem
	res, _ = load(t, writeFile(t, epochFile("152", epochEntry("from-block", 0, "380"))), 4242, chainprofile.Flags{})
	if msg := pendingText(res); !strings.Contains(msg, "from-block must be above 0") {
		t.Fatalf("from-block 0: refusal %q", msg)
	}
}
