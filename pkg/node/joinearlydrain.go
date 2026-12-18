// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"time"

	"github.com/ethersphere/bee/v2/pkg/storageincentives"
)

// startJoinEarlyDrain handles the join-early state a node upgrading from
// v0.1.6-rc.2 may hold (#1008), after the main Revealer has started: an
// owed lane reveal is sent to the contract its commit went to and the key
// is deleted after it; with nothing owed the key is deleted now. It
// returns the drain's Revealer, nil when nothing is owed, and a refusal
// for a reveal owed on another chain, raised with the other pending
// refusals. With a drain, b.revealGuard becomes the pair over both
// Revealers, so a stop waits for its reveal too.
func (b *Bee) startJoinEarlyDrain(in storageincentives.JoinEarlyDrainInputs, blockTime func() time.Duration) (*storageincentives.Revealer, error, error) {
	// the lane's deadlines from the last block seen, estimated forward
	block, seen := in.Main.State().LastBlock()
	if block != 0 && seen.Unix() > 0 && blockTime != nil {
		if bt := blockTime(); bt > 0 {
			if since := time.Since(seen); since > 0 {
				block += uint64(since / bt)
			}
		}
	}
	in.Block = block
	rv, refusal, err := storageincentives.StartJoinEarlyDrain(in)
	if err != nil || rv == nil {
		return nil, refusal, err
	}
	b.revealGuard = storageincentives.RevealerPair{Main: in.Main, Lane: rv}
	return rv, refusal, nil
}

// setMinWaitBlockTime sets the refused start's floor on the main Revealer
// and on the drain's, when there is one.
func setMinWaitBlockTime(main, drain *storageincentives.Revealer, d time.Duration) {
	if drain == nil {
		main.SetMinWaitBlockTime(d)
		return
	}
	storageincentives.RevealerPair{Main: main, Lane: drain}.SetMinWaitBlockTime(d)
}

// drainAgentOptions makes the agent report the drain's pending reveal.
func drainAgentOptions(drain *storageincentives.Revealer) []storageincentives.AgentOption {
	if drain == nil {
		return nil
	}
	return []storageincentives.AgentOption{storageincentives.WithDrainRevealer(drain)}
}
