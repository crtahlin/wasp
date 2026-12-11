// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestSequenceStats(t *testing.T) {
	t.Parallel()

	reqs := []fileReq{
		readOf(loc(0, 0)),
		readOf(loc(0, 1)),                         // adjacent: gap 0
		readOf(loc(0, 4)),                         // 2 slots between: gap 8,402 B
		readOf(loc(0, 2)),                         // backward
		readOf(loc(1, 0)),                         // shard switch
		{shard: 1, off: 4201 + 300*4201, n: 4201}, // gap 300 slots, 1,260,300 B
	}
	st := sequenceStats(reqs)
	if st.requests != 6 || st.bytes != 5*4104+4201 {
		t.Fatalf("requests %d bytes %d", st.requests, st.bytes)
	}
	if st.backward != 1 || st.shardSwitch != 1 {
		t.Fatalf("backward %d switches %d, want 1 and 1", st.backward, st.shardSwitch)
	}
	if st.gaps.n != 3 || st.gaps.min != 0 || st.gaps.max != 300*4201 || st.gaps.p50 != 2*4201 {
		t.Fatalf("gaps %+v", st.gaps)
	}
	// Buckets: 0 | 1 B-4 KiB | 4-64 KiB | 64 KiB-1 MiB | 1-2 MiB | ...
	want := []int{1, 0, 1, 0, 1, 0, 0, 0}
	for i := range want {
		if st.gapHist[i] != want[i] {
			t.Fatalf("histogram %v, want %v", st.gapHist, want)
		}
	}
}

func TestNewDist(t *testing.T) {
	t.Parallel()

	d := newDist([]int64{5, 1, 4, 2, 3, 6, 7, 8, 9, 10})
	if d.n != 10 || d.min != 1 || d.max != 10 || d.p50 != 5 || d.p90 != 9 || d.p99 != 10 || d.mean != 5.5 {
		t.Fatalf("%+v", d)
	}
	if (newDist(nil) != dist{}) {
		t.Fatal("empty: want zero")
	}
}

func TestIndication(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		w, p   [2]float64
		budget float64
		prefix string
	}{
		{[2]float64{100, 200}, [2]float64{50, 80}, 520, "No-go: the whole sort fits"},
		{[2]float64{400, 600}, [2]float64{50, 80}, 520, "Go, uncertain: the whole sort"},
		{[2]float64{600, 900}, [2]float64{50, 80}, 520, "Go: "},
		{[2]float64{600, 900}, [2]float64{500, 550}, 520, "Go, uncertain: the prefix"},
		{[2]float64{600, 900}, [2]float64{530, 550}, 520, "No-go: the prefix"},
	} {
		got := indication(tc.w[0], tc.w[1], tc.p[0], tc.p[1], tc.budget)
		if !strings.HasPrefix(got, tc.prefix) {
			t.Errorf("w %v p %v: got %q, want prefix %q", tc.w, tc.p, got, tc.prefix)
		}
	}
}

// syntheticDataset is a store of 32 shards of 1,000 slots each, filled in
// order, with a neighbourhood of every fourth chunk in 64 groups of its own.
// The neighbourhood's chunkBin order is unrelated to position.
func syntheticDataset() *dataset {
	const chunks = 32_000
	ds := &dataset{engine: "test", shardSlots: make([]int64, 32)}
	for s := range 32 {
		ds.shardSlots[s] = chunks / 32
	}
	for i := range chunks {
		wanted := i%4 == 0
		g := uint32(i % 64)
		if !wanted {
			g = 64 + uint32(i%1000)
		}
		ds.stored = append(ds.stored, storedChunk{ts: uint64(i), group: g, wanted: wanted})
	}
	n := chunks / 4
	ds.items = make([]item, n)
	for k := range n {
		// 7919 is prime and does not divide n, so this visits every chunk once.
		i := (k * 7919) % n * 4
		ds.items[k] = item{shard: i % 32, slot: int64(i / 32), length: 4104, located: true}
	}
	return ds
}

func testConfig() config {
	return config{
		window:     1000,
		maxRunGap:  1 << 20,
		page:       4096,
		queueDepth: 8,
		lp:         layoutParams{groupBits: 14, extentSlots: 4096, shards: 32},
		drives:     defaultDrives(8e12),
		doubling:   0,
		targets:    []int{3},
		allowance: map[string][2]float64{
			nameUnsorted: {0, 0}, nameCapped: {5, 20}, nameWhole: {5, 20}, namePrefix: {5, 10},
		},
		budgets: []float64{520, 210},
	}
}

func TestAnalyze(t *testing.T) {
	t.Parallel()

	ds := syntheticDataset()
	cfg := testConfig()
	scs := analyze(ds, cfg)
	if len(scs) != 2 || scs[0].extrapolated || !scs[1].extrapolated {
		t.Fatalf("want a measured and an extrapolated scenario, got %d", len(scs))
	}
	if scs[1].storeBytes != 8*scs[0].storeBytes {
		t.Fatalf("doubling 3 store: got %d, want 8 x %d", scs[1].storeBytes, scs[0].storeBytes)
	}
	for _, sc := range scs {
		byName := map[string]*strategyResult{}
		for _, r := range sc.results {
			byName[r.name] = r
			if len(r.preds) != 4 {
				t.Fatalf("%s: want 4 predictions (2 drives x 2 queue variants), got %d", r.name, len(r.preds))
			}
			for _, p := range r.preds {
				if p.seconds <= 0 {
					t.Fatalf("%s: non-positive prediction %+v", r.name, p)
				}
			}
		}
		u, c, w, p := byName[nameUnsorted], byName[nameCapped], byName[nameWhole], byName[namePrefix]
		if u.stats.requests != len(ds.items) || w.stats.requests != len(ds.items) || c.stats.requests != len(ds.items) {
			t.Fatalf("%s: every located item is one read in strategies 1-3", sc.title)
		}
		// Sorting cannot make the sequence slower at queue depth 1, and the
		// whole sort is at least as good as the capped one.
		if !(w.preds[0].seconds <= c.preds[0].seconds && c.preds[0].seconds <= u.preds[0].seconds) {
			t.Fatalf("%s: want whole <= capped <= unsorted, got %v %v %v", sc.title,
				w.preds[0].seconds, c.preds[0].seconds, u.preds[0].seconds)
		}
		// The prefix layout reads every wanted slot exactly once, in few runs.
		if p.stats.requests >= len(ds.items)/10 {
			t.Fatalf("%s: prefix layout issued %d requests for %d chunks", sc.title, p.stats.requests, len(ds.items))
		}
		// The prefix queued variant equals the one-outstanding variant.
		if p.preds[0].seconds != p.preds[1].seconds {
			t.Fatalf("%s: prefix layout queued %v != one outstanding %v", sc.title, p.preds[1].seconds, p.preds[0].seconds)
		}
	}
	// Extrapolation keeps the request count and spreads the reads.
	if scs[1].results[2].stats.requests != scs[0].results[2].stats.requests {
		t.Fatal("extrapolation changed the whole sort's request count")
	}
	if scs[1].results[2].preds[0].seconds <= scs[0].results[2].preds[0].seconds {
		t.Fatal("whole sort on an 8 times larger store is not slower")
	}

	var buf bytes.Buffer
	for _, sc := range scs {
		writeScenario(&buf, sc, cfg.budgets)
	}
	out := buf.String()
	for _, want := range []string{"EXTRAPOLATED", "calculated from the index copy", "| whole sort |", "Step A indication", "Fits 520 s", "gap histogram"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestAnalyzeOverCapacity(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.targets = nil
	cfg.drives = defaultDrives(1 << 20) // 1 MiB drive
	scs := analyze(syntheticDataset(), cfg)
	if len(scs[0].overCapacity) != 2 {
		t.Fatalf("want both layouts over capacity, got %v", scs[0].overCapacity)
	}
	var buf bytes.Buffer
	writeScenario(&buf, scs[0], cfg.budgets)
	if !strings.Contains(buf.String(), "WARNING: the arrival layout does not fit") {
		t.Fatalf("no warning:\n%s", buf.String())
	}
}

func TestAnalyzeWithFiemap(t *testing.T) {
	t.Parallel()

	ds := syntheticDataset()
	cfg := testConfig()
	cfg.targets = nil
	// Every shard file as one extent, shard s at s GB. The filesystem
	// allocates whole 4 KiB blocks, so an extent covers the last partial page.
	var b strings.Builder
	for s := range 32 {
		size := ds.shardSlots[s] * slotSize
		fmt.Fprintf(&b, "file shard_%03d size %d\n", s, size)
		fmt.Fprintf(&b, "extent shard_%03d 0 %d %d 1\n", s, int64(s)*1_000_000_000, (size+4095)/4096*4096)
	}
	files, err := parseFiemap(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	cfg.fiemap = files
	scs := analyze(ds, cfg)
	if len(scs) != 2 || scs[1].mapping != "FIEMAP" {
		t.Fatalf("want contiguous and FIEMAP scenarios, got %d", len(scs))
	}
	for _, r := range scs[1].results {
		if r.unmapped != 0 {
			t.Fatalf("%s: %d unmapped bytes", r.name, r.unmapped)
		}
	}
}
