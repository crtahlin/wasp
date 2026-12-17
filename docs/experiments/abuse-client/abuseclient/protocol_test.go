// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"testing"

	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/pricing"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/settlement/pseudosettle"
)

// The tool's protocol names, versions and stream names must be the ones
// the node registers. The packages keep their constants unexported, so
// the test reads them from each package's exported Protocol() spec, which
// uses only those constants and method values.
func TestProtocolsMatchNode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		node                  p2p.ProtocolSpec
		name, version, stream string
	}{
		{node: new(pushsync.PushSync).Protocol(), name: pushsyncProtocol, version: pushsyncVersion, stream: pushsyncStream},
		{node: new(pricing.Service).Protocol(), name: pricingProtocol, version: pricingVersion, stream: pricingStream},
		{node: new(pseudosettle.Service).Protocol(), name: pseudosettleProtocol, version: pseudosettleVersion, stream: pseudosettleStream},
	} {
		if tc.node.Name != tc.name || tc.node.Version != tc.version {
			t.Fatalf("tool speaks %s/%s, the node registers %s/%s", tc.name, tc.version, tc.node.Name, tc.node.Version)
		}
		if len(tc.node.StreamSpecs) != 1 || tc.node.StreamSpecs[0].Name != tc.stream {
			t.Fatalf("%s: tool uses stream %q, the node registers %+v", tc.name, tc.stream, tc.node.StreamSpecs)
		}
	}
}
