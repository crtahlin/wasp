// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/log"
)

// TestRemovedJoinEarlyKeysWarn: each of the six keys removed with the
// join-early lane is still accepted, and when set logs one warning that
// names it; unset keys log nothing (#1008). Mutation caught: dropping a
// key from the list.
func TestRemovedJoinEarlyKeysWarn(t *testing.T) {
	t.Parallel()
	want := []string{
		"redistribution-join-early-contract", "redistribution-join-early-watch-blocks",
		"redistribution-join-early-precedence-rounds", "redistribution-join-early-contract-address",
		"redistribution-join-early-until-round", "redistribution-use-new-contract",
	}
	var buf bytes.Buffer
	logger := log.NewLogger("test", log.WithSink(&buf), log.WithVerbosity(log.VerbosityAll)).Build()
	warnRemovedJoinEarlyKeys(logger, func(string) bool { return true })
	out := buf.String()
	for _, k := range want {
		if strings.Count(out, "\""+k+" has no effect") != 1 {
			t.Errorf("no single warning for %s: %s", k, out)
		}
	}
	buf.Reset()
	warnRemovedJoinEarlyKeys(logger, func(string) bool { return false })
	if buf.Len() != 0 {
		t.Fatalf("warnings for unset keys: %s", buf.String())
	}
	// the keys are still registered flags, so a bee.yaml naming them loads
	c, err := newCommand()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range want {
		found := false
		for _, sub := range c.root.Commands() {
			if sub.Flags().Lookup(k) != nil {
				found = true
			}
		}
		if !found {
			t.Errorf("flag %s is no longer accepted", k)
		}
	}
}
