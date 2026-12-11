// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"reflect"
	"strings"
	"testing"
)

func loc(shard int, slot int64) item {
	return item{shard: shard, slot: slot, length: 4104, located: true}
}

func reqsOf(items ...item) []fileReq {
	out := make([]fileReq, 0, len(items))
	for _, it := range items {
		out = append(out, readOf(it))
	}
	return out
}

func TestStrategies(t *testing.T) {
	t.Parallel()

	// chunkBin order; the third has no location.
	items := []item{loc(1, 5), loc(0, 9), {}, loc(0, 2), loc(1, 1)}

	t.Run("unsorted keeps chunkBin order and skips the unlocated", func(t *testing.T) {
		t.Parallel()
		want := reqsOf(loc(1, 5), loc(0, 9), loc(0, 2), loc(1, 1))
		if got := strategyUnsorted(items); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("capped sorts inside each window only", func(t *testing.T) {
		t.Parallel()
		// Windows of two entries: [1/5 0/9] [- 0/2] [1/1].
		want := reqsOf(loc(0, 9), loc(1, 5), loc(0, 2), loc(1, 1))
		if got := strategyCapped(items, 2); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if got := strategyCapped(items, 0); !reflect.DeepEqual(got, strategyUnsorted(items)) {
			t.Fatalf("window 0: got %v, want the unsorted order", got)
		}
		if got := strategyCapped(items, 1<<20); !reflect.DeepEqual(got, strategyWhole(items)) {
			t.Fatalf("window above the count: got %v, want the whole sort", got)
		}
	})
	t.Run("whole sorts by shard then slot", func(t *testing.T) {
		t.Parallel()
		want := reqsOf(loc(0, 2), loc(0, 9), loc(1, 1), loc(1, 5))
		if got := strategyWhole(items); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("reads are at slot times 4201", func(t *testing.T) {
		t.Parallel()
		r := readOf(loc(3, 10))
		if r.shard != 3 || r.off != 42010 || r.n != 4104 {
			t.Fatalf("got %+v", r)
		}
	})
}

func TestGroupOf(t *testing.T) {
	t.Parallel()

	addr := []byte{0xab, 0xcd, 0xef, 0x01}
	// Top 14 bits of 0xabcd = 1010 1011 1100 11|01 -> 0x2af3.
	if g := groupOf(addr, 14); g != 0x2af3 {
		t.Fatalf("14 bits: got %#x", g)
	}
	if g := groupOf(addr, 4); g != 0xa {
		t.Fatalf("4 bits: got %#x", g)
	}
}

func TestSimulatePrefix(t *testing.T) {
	t.Parallel()

	lp := layoutParams{groupBits: 2, extentSlots: 2, shards: 2}
	chunks := []storedChunk{
		{group: 0, wanted: true},
		{group: 1, wanted: true},
		{group: 0, wanted: true},
		{group: 0, wanted: true},
		{group: 1, wanted: false},
		{group: lp.miscGroup(), wanted: false},
	}
	// By hand: g0 opens extent 0 of shard 0 (slot 0); g1 opens extent 0 of
	// shard 1 (slot 0); g0 fills slot 1; g0 is full and opens extent 1 of
	// shard 0, the lower-numbered of two shards with one extent each (slot
	// 2); g1 fills slot 1 of shard 1, not wanted; misc opens extent 1 of
	// shard 1.
	got := simulatePrefix(chunks, lp)
	want := []simSlot{{0, 0}, {1, 0}, {0, 1}, {0, 2}}
	if !reflect.DeepEqual(got.wanted, want) {
		t.Fatalf("wanted slots: got %v, want %v", got.wanted, want)
	}
	if !reflect.DeepEqual(got.extents, []int64{2, 2}) || got.groups != 3 {
		t.Fatalf("extents %v groups %d, want [2 2] and 3", got.extents, got.groups)
	}
}

func TestBuildRuns(t *testing.T) {
	t.Parallel()

	const es = 4096
	const maxGap = 1 << 20 // 1 MiB
	// 249 unwanted slots are 1,046,049 bytes, below 1 MiB; 250 are 1,050,250,
	// above it.
	slots := []simSlot{
		{0, 0}, {0, 1}, {0, 251}, // gap 249 slots: one run 0..251
		{0, 502},     // gap 250 slots: new run
		{0, es - 1},  // far: new run
		{0, es},      // next extent, adjacent: new run
		{1, 0},       // other shard: new run
		{0, es + 10}, // sorted before shard 1; gap 9 slots: joins the run at es
	}
	runs := buildRuns(slots, es, maxGap)
	want := []extentRun{
		{shard: 0, first: 0, last: 251, wanted: 3},
		{shard: 0, first: 502, last: 502, wanted: 1},
		{shard: 0, first: es - 1, last: es - 1, wanted: 1},
		{shard: 0, first: es, last: es + 10, wanted: 2},
		{shard: 1, first: 0, last: 0, wanted: 1},
	}
	if !reflect.DeepEqual(runs, want) {
		t.Fatalf("got %+v\nwant %+v", runs, want)
	}

	reqs := strategyPrefix(runs)
	if reqs[0].off != 0 || reqs[0].n != 252*4201 {
		t.Fatalf("first run read: got %+v, want 252 slots from 0", reqs[0])
	}
	if reqs[3].off != es*4201 || reqs[3].n != 11*4201 {
		t.Fatalf("fourth run read: got %+v", reqs[3])
	}

	// A maxGap of 0 reads only adjacent slots together.
	if n := len(buildRuns([]simSlot{{0, 0}, {0, 1}, {0, 3}}, es, 0)); n != 2 {
		t.Fatalf("maxGap 0: got %d runs, want 2", n)
	}
	// A run never grows past one extent, even with an unlimited gap.
	if n := len(buildRuns([]simSlot{{0, 0}, {0, es - 1}, {0, es}, {0, 2*es - 1}}, es, 1<<40)); n != 2 {
		t.Fatalf("whole extents: got %d runs, want 2", n)
	}
}

func TestScale(t *testing.T) {
	t.Parallel()

	items := scaleItems([]item{loc(0, 3), loc(2, 10)}, 8)
	if items[0].slot != 24 || items[1].slot != 80 || items[1].shard != 2 {
		t.Fatalf("scaled items: %+v", items)
	}
	l := scaleSim(simLayout{wanted: []simSlot{{0, 5}, {1, 4096 + 7}}, extents: []int64{1, 2}, groups: 3}, 4, 4096)
	want := []simSlot{{0, 5}, {1, 4*4096 + 7}}
	if !reflect.DeepEqual(l.wanted, want) || !reflect.DeepEqual(l.extents, []int64{4, 8}) || l.groups != 3 {
		t.Fatalf("scaled layout: %+v", l)
	}
}

func TestDeviceReqs(t *testing.T) {
	t.Parallel()

	m := newContiguousMap([]int64{10 * slotSize, 10 * slotSize}, 1_000_000)
	// Slot 1 of shard 1: bytes 4201 to 8305 of the file, pages 4096 to 12288.
	got, unmapped := deviceReqs([]fileReq{readOf(loc(1, 1))}, m, 4096)
	want := []devReq{{pos: 1_000_000 + 10*slotSize + 4096, n: 8192}}
	if !reflect.DeepEqual(got, want) || unmapped != 0 {
		t.Fatalf("got %v unmapped %d, want %v", got, unmapped, want)
	}
	got, _ = deviceReqs([]fileReq{readOf(loc(0, 1))}, m, 0)
	if !reflect.DeepEqual(got, []devReq{{pos: 1_000_000 + 4201, n: 4104}}) {
		t.Fatalf("no alignment: got %v", got)
	}

	// Adjacent slots share a page: slot 0 is pages [0, 8192), slot 1 pages
	// [4096, 12288), of which only [8192, 12288) is not cached yet. A read of
	// another shard in between breaks that.
	got, _ = deviceReqs([]fileReq{readOf(loc(0, 0)), readOf(loc(0, 1)), readOf(loc(1, 0)), readOf(loc(0, 2))}, m, 4096)
	want = []devReq{
		{pos: 1_000_000, n: 8192},
		{pos: 1_000_000 + 8192, n: 4096},
		{pos: 1_000_000 + 10*slotSize, n: 8192},
		{pos: 1_000_000 + 8192, n: 8192},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("adjacent slots: got %v, want %v", got, want)
	}
}

func TestFioLog(t *testing.T) {
	t.Parallel()

	lines := fioLog([]fileReq{{shard: 1, off: 4201, n: 4104}}, "sharky", 2)
	want := []string{
		"fio version 2 iolog",
		"sharky/shard_000 add", "sharky/shard_001 add",
		"sharky/shard_000 open", "sharky/shard_001 open",
		"sharky/shard_001 read 4201 4104",
		"sharky/shard_000 close", "sharky/shard_001 close",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(lines, "\n"))
	}
}
