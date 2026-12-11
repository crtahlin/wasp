// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"fmt"
	"sort"

	"github.com/ethersphere/bee/v2/pkg/storer/layoutscan"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// loadOpts selects the neighbourhood and how chunks are classified.
type loadOpts struct {
	indexDir string
	engine   string
	// prefix and depth select the neighbourhood: the chunks whose first depth
	// bits equal prefix's.
	prefix []byte
	depth  uint8
	// minBin skips chunkBin entries below the storage radius, as the sampler
	// does (sampleBins in pkg/storer/sample.go).
	minBin uint8
	// overlay and radius decide which stored chunks the simulated allocator
	// gives a prefix group (within the radius) and which go to misc. A nil
	// overlay treats every chunk as within the radius.
	overlay []byte
	radius  uint8
	lp      layoutParams
}

// dataset is what the analysis needs from one index store.
type dataset struct {
	engine string
	dirty  bool // goleveldb's record of an unclean shutdown
	// items is the neighbourhood, in chunkBin order, after the chunk-type
	// filter, with locations.
	items []item
	// shardSlots is the length of each shard file in slots, from the highest
	// slot in use.
	shardSlots []int64
	// stored is every chunk in retrievalIdx, in arrival order.
	stored []storedChunk

	chunkBinScanned int // all chunkBin entries walked
	inNeighbourhood int // entries in the neighbourhood, before the type filter
	rogue           int // entries dropped by the type filter
	unlocated       int // entries with no retrievalIdx entry
	distinctChunks  int // distinct addresses among the items
	batches         int // distinct batches among the items
	storedTotal     int // retrievalIdx entries
	storedInRadius  int // of which within the radius
}

// inNeighbourhood reports whether addr's first depth bits equal prefix's.
func inNeighbourhood(addr, prefix []byte, depth uint8) bool {
	return swarm.Proximity(addr, prefix) >= depth
}

func load(o loadOpts) (*dataset, error) {
	st, err := layoutscan.Open(o.indexDir, o.engine)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	ds := &dataset{engine: st.Engine(), dirty: st.Dirty()}
	var addrs [][swarm.HashSize]byte
	batches := map[string]struct{}{}

	err = st.WalkChunkBin(o.minBin, func(e layoutscan.BinEntry) (bool, error) {
		ds.chunkBinScanned++
		if !inNeighbourhood(e.Address.Bytes(), o.prefix, o.depth) {
			return false, nil
		}
		ds.inNeighbourhood++
		if e.ChunkType != swarm.ChunkTypeContentAddressed && e.ChunkType != swarm.ChunkTypeSingleOwner {
			ds.rogue++
			return false, nil
		}
		var a [swarm.HashSize]byte
		copy(a[:], e.Address.Bytes())
		addrs = append(addrs, a)
		ds.items = append(ds.items, item{})
		batches[string(e.BatchID)] = struct{}{}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk chunkBin: %w", err)
	}
	ds.batches = len(batches)

	// Join with retrievalIdx. Both sides in address order, one pass.
	order := make([]int, len(addrs))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return bytes.Compare(addrs[order[i]][:], addrs[order[j]][:]) < 0 })
	for i := range order {
		if i == 0 || addrs[order[i]] != addrs[order[i-1]] {
			ds.distinctChunks++
		}
	}

	next := 0
	err = st.WalkRetrieval(func(e layoutscan.RetrievalEntry) error {
		a := e.Address.Bytes()
		for next < len(order) && bytes.Compare(addrs[order[next]][:], a) < 0 {
			next++
		}
		wanted := false
		for next < len(order) && bytes.Equal(addrs[order[next]][:], a) {
			it := &ds.items[order[next]]
			it.shard = int(e.Location.Shard)
			it.slot = int64(e.Location.Slot)
			it.length = int64(e.Location.Length)
			it.located = true
			wanted = true
			next++
		}

		shard := int(e.Location.Shard)
		for len(ds.shardSlots) <= shard {
			ds.shardSlots = append(ds.shardSlots, 0)
		}
		ds.shardSlots[shard] = max(ds.shardSlots[shard], int64(e.Location.Slot)+1)

		g := o.lp.miscGroup()
		if o.overlay == nil || swarm.Proximity(a, o.overlay) >= o.radius {
			g = groupOf(a, o.lp.groupBits)
			ds.storedInRadius++
		}
		ds.stored = append(ds.stored, storedChunk{ts: e.Timestamp, group: g, wanted: wanted})
		ds.storedTotal++
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk retrievalIdx: %w", err)
	}
	for _, it := range ds.items {
		if !it.located {
			ds.unlocated++
		}
	}

	// Arrival order. retrievalIdx timestamps are in whole seconds, so many
	// chunks share one; the stable sort keeps those in address order, which
	// is as good as random because addresses are hashes.
	sort.SliceStable(ds.stored, func(i, j int) bool { return ds.stored[i].ts < ds.stored[j].ts })
	return ds, nil
}
