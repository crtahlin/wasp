// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"fmt"
	"sort"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// slotSize is the size of a sharky slot: slot n of a shard file starts at byte
// n * slotSize (pkg/sharky/shard.go, the storer opens sharky with
// swarm.SocMaxChunkSize).
const slotSize = int64(swarm.SocMaxChunkSize)

// item is one chunkBin entry of the sampled neighbourhood, in the order the
// sampler walks it, with the chunk's sharky location.
type item struct {
	shard   int
	slot    int64
	length  int64
	located bool
}

// fileReq is one read of a shard file.
type fileReq struct {
	shard int
	off   int64
	n     int64
}

func readOf(it item) fileReq {
	return fileReq{shard: it.shard, off: it.slot * slotSize, n: it.length}
}

func lessLoc(a, b item) bool {
	if a.shard != b.shard {
		return a.shard < b.shard
	}
	return a.slot < b.slot
}

// strategyUnsorted is today's order with sampler-sort-window 0: one read per
// chunkBin entry, in chunkBin order (bin, then bin ID). An entry whose
// location is unknown issues no read; the sampler's read would fail.
func strategyUnsorted(items []item) []fileReq {
	out := make([]fileReq, 0, len(items))
	for _, it := range items {
		if it.located {
			out = append(out, readOf(it))
		}
	}
	return out
}

// strategyCapped is sampler-sort-window at window: the entries are taken in
// chunkBin order in windows of window entries, and each window is sorted by
// (shard, slot) before it is read (orderSampleReads in pkg/storer/sample.go).
func strategyCapped(items []item, window int) []fileReq {
	if window <= 0 {
		return strategyUnsorted(items)
	}
	out := make([]fileReq, 0, len(items))
	buf := make([]item, 0, min(window, len(items)))
	flush := func() {
		sort.SliceStable(buf, func(i, j int) bool { return lessLoc(buf[i], buf[j]) })
		out = append(out, strategyUnsorted(buf)...)
		buf = buf[:0]
	}
	for _, it := range items {
		buf = append(buf, it)
		if len(buf) >= window {
			flush()
		}
	}
	flush()
	return out
}

// strategyWhole is the proposed whole-neighbourhood sort: every entry sorted
// by (shard, slot), read as one stream of slot-sized reads.
func strategyWhole(items []item) []fileReq {
	located := make([]item, 0, len(items))
	for _, it := range items {
		if it.located {
			located = append(located, it)
		}
	}
	sort.SliceStable(located, func(i, j int) bool { return lessLoc(located[i], located[j]) })
	return strategyUnsorted(located)
}

// layoutParams are the prefix-extent layout constants of the spec ("Layout
// parameters").
type layoutParams struct {
	groupBits   uint  // L, the group prefix length in bits
	extentSlots int64 // slots per extent
	shards      int
}

// miscGroup returns the group number used for chunks outside the storage
// radius, which go to the shared misc group.
func (lp layoutParams) miscGroup() uint32 { return 1 << lp.groupBits }

// storedChunk is one chunk in sharky, as the allocator would see it on a fill.
type storedChunk struct {
	ts     uint64 // arrival time from retrievalIdx, seconds
	group  uint32 // prefix group, or the misc group
	wanted bool   // in the sampled neighbourhood
}

// groupOf returns the top bits bits of addr.
func groupOf(addr []byte, bits uint) uint32 {
	var v uint32
	for i := 0; i < 4 && i < len(addr); i++ {
		v = v<<8 | uint32(addr[i])
	}
	return v >> (32 - bits)
}

// simSlot is a slot in the simulated layout.
type simSlot struct {
	shard int
	slot  int64
}

// simLayout is the result of simulating a fill in prefix mode.
type simLayout struct {
	wanted  []simSlot // slots of the sampled neighbourhood's chunks
	extents []int64   // extents per shard
	groups  int       // groups that received at least one chunk
}

// simulatePrefix places chunks, already in arrival order, as the prefix-extent
// allocator would on a fill: each group fills its open extent slot by slot,
// and a full or missing extent is replaced by a new extent appended to the
// shard with the fewest extents (the lowest-numbered such shard). A fill frees
// nothing, so no extent is reused.
func simulatePrefix(chunks []storedChunk, lp layoutParams) simLayout {
	type open struct {
		shard  int
		extent int64
		used   int64
	}
	opened := map[uint32]*open{}
	extents := make([]int64, lp.shards)
	var wanted []simSlot
	for _, c := range chunks {
		o := opened[c.group]
		if o == nil || o.used == lp.extentSlots {
			s := 0
			for i := 1; i < lp.shards; i++ {
				if extents[i] < extents[s] {
					s = i
				}
			}
			o = &open{shard: s, extent: extents[s]}
			extents[s]++
			opened[c.group] = o
		}
		if c.wanted {
			wanted = append(wanted, simSlot{shard: o.shard, slot: o.extent*lp.extentSlots + o.used})
		}
		o.used++
	}
	return simLayout{wanted: wanted, extents: extents, groups: len(opened)}
}

// extentRun is a stretch of one extent read with one request: from the first to the
// last wanted slot, including the unwanted slots in between.
type extentRun struct {
	shard       int
	first, last int64 // slots
	wanted      int
}

// buildRuns groups wanted slots into runs (spec, "Sampling in prefix mode",
// step 3): the slots are sorted by (shard, slot), and a run continues to the
// next wanted slot if it is in the same extent and the gap of unwanted slots
// in between is smaller than maxGap bytes (adjacent slots always continue a
// run). A gap of maxGap or more ends the run.
func buildRuns(slots []simSlot, extentSlots, maxGap int64) []extentRun {
	s := append([]simSlot(nil), slots...)
	sort.Slice(s, func(i, j int) bool {
		if s[i].shard != s[j].shard {
			return s[i].shard < s[j].shard
		}
		return s[i].slot < s[j].slot
	})
	var runs []extentRun
	for _, x := range s {
		if k := len(runs); k > 0 {
			r := &runs[k-1]
			gap := (x.slot - r.last - 1) * slotSize
			if r.shard == x.shard && r.first/extentSlots == x.slot/extentSlots && (gap <= 0 || gap < maxGap) {
				if x.slot != r.last {
					r.wanted++
				}
				r.last = x.slot
				continue
			}
		}
		runs = append(runs, extentRun{shard: x.shard, first: x.slot, last: x.slot, wanted: 1})
	}
	return runs
}

// strategyPrefix turns runs into reads.
func strategyPrefix(runs []extentRun) []fileReq {
	out := make([]fileReq, 0, len(runs))
	for _, r := range runs {
		out = append(out, fileReq{shard: r.shard, off: r.first * slotSize, n: (r.last - r.first + 1) * slotSize})
	}
	return out
}

// scaleItems spreads the locations of a measured store over a store k times
// larger: slot n becomes slot n*k. The wanted chunks stay the same in number
// and in relative order, and the store around them grows k times. This is the
// extrapolation to higher doublings; its results are labelled extrapolated.
func scaleItems(items []item, k int64) []item {
	out := make([]item, len(items))
	for i, it := range items {
		it.slot *= k
		out[i] = it
	}
	return out
}

// scaleSim spreads a simulated layout over a store k times larger: extent e
// becomes extent e*k, and positions inside an extent are kept.
func scaleSim(l simLayout, k, extentSlots int64) simLayout {
	out := simLayout{
		wanted:  make([]simSlot, len(l.wanted)),
		extents: make([]int64, len(l.extents)),
		groups:  l.groups,
	}
	for i, w := range l.wanted {
		e, in := w.slot/extentSlots, w.slot%extentSlots
		out.wanted[i] = simSlot{shard: w.shard, slot: e*k*extentSlots + in}
	}
	for i, e := range l.extents {
		out.extents[i] = e * k
	}
	return out
}

// pageSet records which pages of each shard file have been read.
type pageSet map[int][]uint64

func (ps pageSet) has(shard int, p int64) bool {
	b := ps[shard]
	i := p / 64
	return i < int64(len(b)) && b[i]&(1<<(p%64)) != 0
}

func (ps pageSet) add(shard int, from, to int64) {
	b := ps[shard]
	if need := (to + 63) / 64; int64(len(b)) < need {
		b = append(b, make([]uint64, need-int64(len(b)))...)
	}
	for p := from; p < to; p++ {
		b[p/64] |= 1 << (p % 64)
	}
	ps[shard] = b
}

// devResult is what a read sequence asks of the device.
type devResult struct {
	reqs     []devReq
	noIO     int64 // bytes in holes or unwritten extents, served without device I/O
	cached   int   // reads served wholly from pages read earlier in the sequence
	trimmed  int   // reads that needed only part of their pages from the device
	fileReqs int   // reads in the sequence
}

// deviceReqs aligns each read to whole pages, as the page cache reads them,
// and maps the pages not read before to device requests. page 0 disables the
// alignment and the page cache model.
//
// The page cache is modelled as keeping every page read earlier in the same
// sequence. That covers the two cases that matter:
//
//   - a slot of 4,201 bytes is not page aligned, so reads of adjacent slots
//     share a page, and the second read needs only the rest;
//   - a chunk stored under several stamps has one chunkBin entry per stamp,
//     so the sampler reads it several times, and every read after the first
//     is served from memory.
//
// Leading and trailing pages already read are trimmed from a read; a read
// whose pages were all read before issues no device request. Pages read
// earlier in the middle of a read are read again, as one request does.
func deviceReqs(reqs []fileReq, m mapper, page int64) devResult {
	res := devResult{reqs: make([]devReq, 0, len(reqs)), fileReqs: len(reqs)}
	read := pageSet{}
	for _, r := range reqs {
		off, end := r.off, r.off+r.n
		if page > 0 {
			p0, p1 := off/page, (end+page-1)/page
			q0, q1 := p0, p1
			for q0 < q1 && read.has(r.shard, q0) {
				q0++
			}
			for q1 > q0 && read.has(r.shard, q1-1) {
				q1--
			}
			if q0 == q1 {
				res.cached++
				continue
			}
			if q0 != p0 || q1 != p1 {
				res.trimmed++
			}
			read.add(r.shard, q0, q1)
			off, end = q0*page, q1*page
		}
		var u int64
		res.reqs, u = m.mapRead(r.shard, off, end-off, res.reqs)
		res.noIO += u
	}
	return res
}

// fioLog writes reqs as a fio version 2 I/O log over the shard files in dir,
// for replay with fio's read_iolog on a real device.
func fioLog(reqs []fileReq, dir string, shards int) []string {
	name := func(s int) string { return fmt.Sprintf("%s/shard_%03d", dir, s) }
	lines := make([]string, 0, len(reqs)+2*shards+1)
	lines = append(lines, "fio version 2 iolog")
	for s := range shards {
		lines = append(lines, name(s)+" add")
	}
	for s := range shards {
		lines = append(lines, name(s)+" open")
	}
	for _, r := range reqs {
		lines = append(lines, fmt.Sprintf("%s read %d %d", name(r.shard), r.off, r.n))
	}
	for s := range shards {
		lines = append(lines, name(s)+" close")
	}
	return lines
}
