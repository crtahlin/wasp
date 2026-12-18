// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"github.com/ethersphere/bee/v2/pkg/repeatwatch"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Repeat counting (wasp #967). Everything here only counts and logs; the
// one exception is the answer of countRepeatHeld, which the repeat fast path
// of #969 uses when its setting is on.

// identityAddress returns the chunk's identity address, the key a stock
// sender's skip list uses (storage.IdentityAddress): the chunk address for a
// content-addressed chunk, and the hash of the SOC address and the wrapped
// chunk's address for a single-owner chunk. addr is the delivered address,
// which soc.FromChunkValidate has already checked to be the SOC address, so
// unlike storage.IdentityAddress this does not hash the chunk again.
func identityAddress(addr swarm.Address, sch *soc.SOC) ([]byte, bool) {
	if sch == nil {
		return addr.Bytes(), true
	}
	h := swarm.NewHasher()
	if _, err := h.Write(addr.Bytes()); err != nil {
		return nil, false
	}
	if _, err := h.Write(sch.WrappedChunk().Address().Bytes()); err != nil {
		return nil, false
	}
	return h.Sum(nil), true
}

// repeatKey builds the tracker key: 8 bytes of the peer overlay, 16 bytes of
// the identity address and 8 bytes of the stamp hash.
func repeatKey(peer swarm.Address, identity, stampHash []byte) (k repeatwatch.Key) {
	copy(k[0:8], peer.Bytes())
	copy(k[8:24], identity)
	copy(k[24:32], stampHash)
	return k
}

// trackRepeat counts a delivery from peer that repeats one seen within the
// window, and logs the per-peer report when it is due.
func (ps *PushSync) trackRepeat(peer, addr swarm.Address, sch *soc.SOC, stampHash []byte) {
	t := ps.repeats
	if t == nil || stampHash == nil {
		return
	}
	identity, ok := identityAddress(addr, sch)
	if !ok {
		return
	}
	repeat, r := t.Observe(peer, repeatKey(peer, identity, stampHash))
	if repeat {
		ps.metrics.RepeatSamePeer.Inc()
	}
	if r != nil {
		ps.logRepeatReport(r)
	}
}

// countRepeatHeld counts a store-path delivery whose address, batch and
// stamp hash are already in the reserve, and reports whether it is one. An
// error from the lookup counts nothing and reports false. The repeat fast
// path (#969) uses the answer, so it makes no second lookup.
func (ps *PushSync) countRepeatHeld(peer swarm.Address, chunk swarm.Chunk, stampHash []byte) bool {
	if stampHash == nil {
		return false
	}
	has, err := ps.store.ReserveContains(chunk.Address(), chunk.Stamp().BatchID(), stampHash)
	if err != nil || !has {
		return false
	}
	ps.metrics.RepeatHeld.Inc()
	if ps.repeats != nil {
		ps.repeats.AddExtra(peer)
	}
	return true
}

// logRepeatReport writes the report of one span: a summary line, then one
// line for each of the peers with the most repeats. It is written only when
// the span had a repeat. It runs after the tracker lock is released.
func (ps *PushSync) logRepeatReport(r *repeatwatch.Report) {
	if r.MaxRepeats == 0 && len(r.Top) == 0 {
		return
	}
	ps.logger.Info("pushsync repeat window summary",
		"max_repeats_per_peer_chunk", r.MaxRepeats,
		"peers_with_repeats", r.PeersWithRepeats,
		"span", r.Span,
	)
	for i, p := range r.Top {
		ps.logger.Info("pushsync peer repeats chunks",
			"rank", i+1,
			"peer_address", p.Peer,
			"repeats_same_peer", p.Repeats,
			"repeats_in_reserve", p.Extra,
			"span", r.Span,
		)
	}
}
