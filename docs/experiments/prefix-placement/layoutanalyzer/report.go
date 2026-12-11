// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

// dist summarises a set of byte counts.
type dist struct {
	n                       int
	min, p50, p90, p99, max int64
	mean                    float64
}

func newDist(v []int64) dist {
	if len(v) == 0 {
		return dist{}
	}
	s := append([]int64(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var sum float64
	for _, x := range s {
		sum += float64(x)
	}
	q := func(p float64) int64 {
		i := int(math.Ceil(p*float64(len(s)))) - 1
		return s[max(0, min(i, len(s)-1))]
	}
	return dist{
		n: len(s), min: s[0], max: s[len(s)-1],
		p50: q(0.50), p90: q(0.90), p99: q(0.99),
		mean: sum / float64(len(s)),
	}
}

// gapBuckets are the upper bounds of the gap histogram. They bracket the
// numbers the spec reasons with: one 4 KiB page, a 64 KiB read, maxRunGap (1
// MiB), about one track (2 MiB), one extent (about 16 MiB).
var gapBuckets = []struct {
	label string
	upper int64
}{
	{"0", 0},
	{"1 B-4 KiB", 4 << 10},
	{"4-64 KiB", 64 << 10},
	{"64 KiB-1 MiB", 1 << 20},
	{"1-2 MiB", 2 << 20},
	{"2-16 MiB", 16 << 20},
	{"16-128 MiB", 128 << 20},
	{"over 128 MiB", math.MaxInt64},
}

// seqStats describes a read sequence before it reaches the device.
type seqStats struct {
	requests    int
	bytes       int64
	sizes       dist
	gaps        dist     // forward gaps between consecutive reads of one shard
	gapHist     []int    // per gapBuckets
	backward    int      // reads that start before the previous read of the same shard ended
	shardSwitch int      // consecutive reads in different shards
	extra       []string // strategy-specific notes
}

// gapEnd is where a read ends for the purpose of gaps: the end of its last
// whole slot, so that two reads of adjacent slots have a gap of 0.
func gapEnd(r fileReq) int64 {
	return r.off + (r.n+slotSize-1)/slotSize*slotSize
}

func sequenceStats(reqs []fileReq) seqStats {
	st := seqStats{requests: len(reqs), gapHist: make([]int, len(gapBuckets))}
	sizes := make([]int64, 0, len(reqs))
	var gaps []int64
	for i, r := range reqs {
		st.bytes += r.n
		sizes = append(sizes, r.n)
		if i == 0 {
			continue
		}
		p := reqs[i-1]
		if p.shard != r.shard {
			st.shardSwitch++
			continue
		}
		g := r.off - gapEnd(p)
		if g < 0 {
			st.backward++
			continue
		}
		gaps = append(gaps, g)
		for b, bk := range gapBuckets {
			if g <= bk.upper {
				st.gapHist[b]++
				break
			}
		}
	}
	st.sizes = newDist(sizes)
	st.gaps = newDist(gaps)
	return st
}

// prediction is one modelled time.
type prediction struct {
	drive   string
	queue   string
	seconds float64
}

// strategyResult is everything reported for one strategy at one store size
// and one mapping.
type strategyResult struct {
	name      string
	stats     seqStats
	devReqs   int
	devSizes  dist  // sizes of the device requests, after page alignment and the page cache
	unmapped  int64 // bytes served without device I/O: holes and unwritten extents
	cached    int   // reads served wholly from pages read earlier in the sequence
	trimmed   int   // reads of which some pages were already read
	preds     []prediction
	minS      float64
	maxS      float64
	allowance [2]float64 // index-step time added for the budget check, low and high
}

func (r *strategyResult) finish() {
	r.minS, r.maxS = math.Inf(1), math.Inf(-1)
	for _, p := range r.preds {
		r.minS = math.Min(r.minS, p.seconds)
		r.maxS = math.Max(r.maxS, p.seconds)
	}
}

// totalRange is the modelled I/O time plus the index-step allowance.
func (r *strategyResult) totalRange() (float64, float64) {
	return r.minS + r.allowance[0], r.maxS + r.allowance[1]
}

// decisionDoubling is the store size at which the spec takes the Phase 0
// decision ("decided at doubling 3").
const decisionDoubling = 3

// Outcomes of the spec's "Go and no-go for Phase 0" rules, step A part.
const (
	callGo             = "Go"
	callGoUncertain    = "Go, uncertain"
	callNoGoWholeFits  = "No-go: the whole sort fits both budgets even at the slow end"
	callNoGoPrefixMiss = "No-go: the prefix layout misses the budget the whole sort misses"
)

// budgetOutcome is the result of the rules for one budget.
type budgetOutcome int

const (
	outcomeWholeFits    budgetOutcome = iota + 1 // the whole sort fits at every parameter
	outcomeGo                                    // whole misses at every parameter, prefix fits at every parameter
	outcomeStraddles                             // the whole sort, or the prefix where the whole misses, straddles the budget
	outcomePrefixMisses                          // both miss at every parameter
)

func budgetResult(wMin, wMax, pMin, pMax, b float64) budgetOutcome {
	switch {
	case wMax <= b:
		return outcomeWholeFits
	case wMin <= b:
		return outcomeStraddles
	case pMax <= b:
		return outcomeGo
	case pMin <= b:
		return outcomeStraddles
	default:
		return outcomePrefixMisses
	}
}

func (o budgetOutcome) String() string {
	switch o {
	case outcomeWholeFits:
		return "the whole sort fits at every parameter"
	case outcomeGo:
		return "the whole sort misses at every parameter and the prefix layout fits at every parameter"
	case outcomeStraddles:
		return "the result straddles the budget across the parameter range"
	case outcomePrefixMisses:
		return "the whole sort and the prefix layout both miss at every parameter"
	}
	return "unknown"
}

// decision applies the spec's "Go and no-go for Phase 0" rules once, to the
// whole-neighbourhood sort (w) and prefix layout (p) total time ranges of the
// doubling-3 store, over all budgets:
//
//   - No-go if the whole sort fits every budget even at the slow end.
//   - Go if, for some budget, the whole sort misses it and the prefix layout
//     fits it, across the whole parameter range.
//   - Go, uncertain if a budget is straddled across the parameter range.
//   - No-go if the prefix layout misses the budget the whole sort misses.
//
// The rules are applied in that order. The spec does not say which wins when
// the budgets disagree; this order lets a clear Go on one budget stand, and
// lets an uncertain budget send the question to Phase 0 rather than end it.
// The spec's step B condition (trace and model agree within about 20%) is not
// part of step A and is not checked here.
func decision(wMin, wMax, pMin, pMax float64, budgets []float64) (string, []budgetOutcome) {
	outcomes := make([]budgetOutcome, len(budgets))
	has := map[budgetOutcome]bool{}
	for i, b := range budgets {
		outcomes[i] = budgetResult(wMin, wMax, pMin, pMax, b)
		has[outcomes[i]] = true
	}
	switch {
	case len(budgets) == 0:
		return "no budgets given", outcomes
	case !has[outcomeGo] && !has[outcomeStraddles] && !has[outcomePrefixMisses]:
		return callNoGoWholeFits, outcomes
	case has[outcomeGo]:
		return callGo, outcomes
	case has[outcomeStraddles]:
		return callGoUncertain, outcomes
	default:
		return callNoGoPrefixMiss, outcomes
	}
}

func fmtBytes(b int64) string {
	const unit = 1024
	switch {
	case b < unit:
		return fmt.Sprintf("%d B", b)
	case b < unit*unit:
		return fmt.Sprintf("%.1f KiB", float64(b)/unit)
	case b < unit*unit*unit:
		return fmt.Sprintf("%.1f MiB", float64(b)/(unit*unit))
	default:
		return fmt.Sprintf("%.2f GiB", float64(b)/(unit*unit*unit))
	}
}

func fmtDist(d dist) string {
	if d.n == 0 {
		return "none"
	}
	return fmt.Sprintf("min %s, median %s, p90 %s, p99 %s, max %s, mean %s",
		fmtBytes(d.min), fmtBytes(d.p50), fmtBytes(d.p90), fmtBytes(d.p99), fmtBytes(d.max), fmtBytes(int64(d.mean)))
}

func fmtSeconds(s float64) string {
	switch {
	case s < 10:
		return fmt.Sprintf("%.2f s", s)
	case s < 600:
		return fmt.Sprintf("%.0f s", s)
	case s < 7200:
		return fmt.Sprintf("%.1f min", s/60)
	default:
		return fmt.Sprintf("%.1f h", s/3600)
	}
}

// scenario is one store size and one mapping.
type scenario struct {
	title        string
	extrapolated bool
	mapping      string
	storeBytes   int64
	// overCapacity names the layouts that do not fit on the modelled drive;
	// their positions past the end are clamped, so their times are not
	// meaningful.
	overCapacity []string
	// decides marks the scenario the spec's decision is taken on: the
	// doubling-3 store. Every other scenario is informational.
	decides bool
	results []*strategyResult
}

func writeScenario(w io.Writer, sc scenario, budgets []float64) {
	label := "calculated from the index copy"
	if sc.extrapolated {
		label = "EXTRAPOLATED, offsets scaled from the measured store"
	}
	fmt.Fprintf(w, "\n## %s, %s mapping (%s)\n\n", sc.title, sc.mapping, label)
	fmt.Fprintf(w, "Store size: %s (calculated).\n\n", fmtBytes(sc.storeBytes))
	for _, l := range sc.overCapacity {
		fmt.Fprintf(w, "WARNING: the %s does not fit on the modelled drive (-capacity); its times are not meaningful.\n\n", l)
	}

	fmt.Fprintf(w, "Table: read sequences, %s, %s mapping\n\n", sc.title, sc.mapping)
	fmt.Fprintln(w, "| Strategy | Requests | Total bytes | Cached reads | Partly cached reads | Device requests | Shard switches | Backward | Bytes with no I/O (holes, unwritten) |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|")
	// No total row: the rows are alternative ways to read the same chunks,
	// so a sum across them means nothing.
	for _, r := range sc.results {
		fmt.Fprintf(w, "| %s | %d | %s | %d | %d | %d | %d | %d | %s |\n", r.name, r.stats.requests, fmtBytes(r.stats.bytes),
			r.cached, r.trimmed, r.devReqs, r.stats.shardSwitch, r.stats.backward, fmtBytes(r.unmapped))
	}
	fmt.Fprintln(w, "\nCached reads are served from pages read earlier in the same sequence (a chunk with several stamps is read once per stamp; adjacent slots share a page) and cost no device time.")
	fmt.Fprintln(w)

	for _, r := range sc.results {
		fmt.Fprintf(w, "%s:\n", r.name)
		fmt.Fprintf(w, "- request sizes: %s\n", fmtDist(r.stats.sizes))
		fmt.Fprintf(w, "- device request sizes: %s; device bytes %s\n", fmtDist(r.devSizes), fmtBytes(int64(r.devSizes.mean*float64(r.devSizes.n))))
		fmt.Fprintf(w, "- forward gaps in one shard: %s\n", fmtDist(r.stats.gaps))
		hist := make([]string, 0, len(gapBuckets))
		for i, b := range gapBuckets {
			hist = append(hist, fmt.Sprintf("%s: %d", b.label, r.stats.gapHist[i]))
		}
		fmt.Fprintf(w, "- gap histogram: %s\n", strings.Join(hist, ", "))
		for _, e := range r.stats.extra {
			fmt.Fprintf(w, "- %s\n", e)
		}
	}

	fmt.Fprintf(w, "\nTable: modelled I/O time, %s, %s mapping (estimate from the drive model)\n\n", sc.title, sc.mapping)
	header := "| Strategy |"
	sep := "|---|"
	if len(sc.results) > 0 {
		for _, p := range sc.results[0].preds {
			header += fmt.Sprintf(" %s, %s |", p.drive, p.queue)
			sep += "---|"
		}
	}
	header += " I/O range | Index allowance | Total range |"
	sep += "---|---|---|"
	for _, b := range budgets {
		header += fmt.Sprintf(" Fits %.0f s |", b)
		sep += "---|"
	}
	fmt.Fprintln(w, header)
	fmt.Fprintln(w, sep)
	for _, r := range sc.results {
		line := "| " + r.name + " |"
		for _, p := range r.preds {
			line += " " + fmtSeconds(p.seconds) + " |"
		}
		lo, hi := r.totalRange()
		line += fmt.Sprintf(" %s to %s | %.0f to %.0f s | %s to %s |", fmtSeconds(r.minS), fmtSeconds(r.maxS),
			r.allowance[0], r.allowance[1], fmtSeconds(lo), fmtSeconds(hi))
		for _, b := range budgets {
			switch {
			case hi <= b:
				line += " yes |"
			case lo <= b:
				line += " straddles |"
			default:
				line += " no |"
			}
		}
		fmt.Fprintln(w, line)
	}

	var whole, prefix *strategyResult
	for _, r := range sc.results {
		switch r.name {
		case nameWhole:
			whole = r
		case namePrefix:
			prefix = r
		}
	}
	if !sc.decides {
		fmt.Fprintf(w, "\nDecision: informational, no decision (the spec decides at doubling %d).\n", decisionDoubling)
		return
	}
	if whole != nil && prefix != nil {
		wl, wh := whole.totalRange()
		pl, ph := prefix.totalRange()
		call, outcomes := decision(wl, wh, pl, ph, budgets)
		fmt.Fprintf(w, "\nDecision, step A part (the spec's Go also needs step B to agree within about 20%%): %s.\n\n", call)
		for i, b := range budgets {
			fmt.Fprintf(w, "- %.0f s budget: %s.\n", b, outcomes[i])
		}
	}
}
