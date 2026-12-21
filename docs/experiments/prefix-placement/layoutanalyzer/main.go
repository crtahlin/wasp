// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command layoutanalyzer is Phase -1 step A of the prefix placement experiment
// (docs/experiments/prefix-placement/spec.md, issue #889). It reads a copy of a
// stopped node's index store, read-only, and for one neighbourhood computes
// the reads that four sampler strategies would issue:
//
//   - unsorted: today's order with sampler-sort-window 0 (chunkBin order);
//   - capped sort: sampler-sort-window at its cap of 1,048,576;
//   - whole sort: the whole neighbourhood sorted by (shard, slot);
//   - prefix layout: the store's chunks placed in a simulated prefix-extent
//     layout (14-bit groups, 4,096-slot extents, filled in arrival order) and
//     read run by run, reading through gaps smaller than 1 MiB.
//
// It reports request counts, request and gap sizes and total bytes, and feeds
// each sequence through a mechanical-drive service-time model to predict the
// sample's I/O time over a parameter range, with one request outstanding and
// with a simple command queue. Offsets inside shard files map to device
// positions through a FIEMAP capture of the real shard files (from the
// fiemapdump helper) or, without one, through contiguous files. Larger stores
// are extrapolated by scaling the offsets, and labelled so.
//
// Usage is in docs/experiments/prefix-placement/measurement.md.
package main

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Strategy names, as reported.
const (
	nameUnsorted = "unsorted"
	nameCapped   = "capped sort"
	nameWhole    = "whole sort"
	namePrefix   = "prefix layout"
)

// config is everything the analysis needs besides the dataset.
type config struct {
	window      int
	maxRunGap   int64
	page        int64
	queueDepth  int
	lp          layoutParams
	drives      []driveParams
	storeBase   int64
	fiemap      map[int]*fileMap
	fiemapBase  int64
	doubling    int
	targets     []int
	allowance   map[string][2]float64
	budgets     []float64
	fioDir      string
	fioShardDir string
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "layoutanalyzer:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("layoutanalyzer", flag.ContinueOnError)
	var (
		indexDir   = fs.String("index", "", "copy of the node's localstore/indexstore directory (required; opened read-only)")
		engine     = fs.String("engine", "", "index engine, pebble or leveldb (default: detect from the .storage-engine marker)")
		prefixHex  = fs.String("prefix", "", "hex address or prefix of the neighbourhood, for example the round anchor (required)")
		depth      = fs.Uint("depth", 0, "committed depth: the neighbourhood is the chunks sharing this many leading bits with -prefix (required)")
		minBin     = fs.Uint("min-bin", 0, "skip chunkBin entries below this bin, as the sampler skips bins below the storage radius")
		overlayHex = fs.String("overlay", "", "node overlay address in hex; with -radius, decides which chunks the simulated allocator puts in prefix groups")
		radius     = fs.Uint("radius", 0, "storage radius, used with -overlay")
		doubling   = fs.Int("doubling", 0, "reserve-capacity-doubling of the measured store, for labelling and extrapolation")
		targets    = fs.String("extrapolate", "3", "comma-separated doublings to extrapolate to (only those above -doubling are used)")
		fiemapPath = fs.String("fiemap", "", "mapping file from fiemapdump, captured on the live shard files when the index was copied")
		fiemapBase = fs.Int64("fiemap-base", 0, "bytes added to every FIEMAP physical offset (the partition's start on the drive)")
		storeBase  = fs.Int64("store-base", 0, "device position where contiguous shard files start, in bytes from the outer edge")
		capacity   = fs.Int64("capacity", 8_000_000_000_000, "drive capacity in bytes")
		window     = fs.Int("window", 1<<20, "sampler-sort-window for the capped sort")
		maxRunGap  = fs.Int64("max-run-gap", 1<<20, "maxRunGap in bytes: a gap smaller than this is read through in the prefix layout")
		page       = fs.Int64("page", 4096, "page size each read is aligned to, and the unit of the page cache model (0: neither)")
		queueDepth = fs.Int("queue-depth", 8, "requests outstanding in the queued variant (the sampler's reader count)")
		groupBits  = fs.Uint("group-bits", 14, "prefix group length L in bits")
		extentSlot = fs.Int64("extent-slots", 4096, "slots per extent")
		shards     = fs.Int("shards", 32, "number of shard files")
		rpm        = fs.Float64("rpm", 7200, "spindle speed")
		t2t        = fs.String("seek-track", "0.5,1.0", "track-to-track seek in ms, fast and slow end")
		avg        = fs.String("seek-avg", "4,8", "average seek in ms, fast and slow end")
		full       = fs.String("seek-full", "8,16", "full-stroke seek in ms, fast and slow end")
		outer      = fs.String("rate-outer", "250,150", "sustained transfer rate at the outer edge in MB/s, fast and slow end")
		inner      = fs.String("rate-inner", "125,75", "sustained transfer rate at the inner edge in MB/s, fast and slow end")
		allowU     = fs.String("allow-unsorted", "0,0", "index-step seconds added to the unsorted strategy, low and high")
		allowC     = fs.String("allow-capped", "5,20", "index-step seconds added to the capped sort, low and high")
		allowW     = fs.String("allow-whole", "5,20", "index-step seconds added to the whole sort, low and high")
		allowP     = fs.String("allow-prefix", "5,10", "index-step seconds added to the prefix layout, low and high")
		budgets    = fs.String("budgets", "520,210", "time budgets in seconds to check against")
		fioDir     = fs.String("fio-dir", "", "if set, write fio iolog files of the measured sequences here")
		fioShards  = fs.String("fio-shard-dir", "sharky", "shard file directory named in the fio iolog files")
		hidePrefix = fs.Bool("hide-prefix", false, "do not print the neighbourhood prefix, so the report can go into the repository (rule 10)")
		tracePath  = fs.String("trace", "", "replay a block trace instead: a file of device requests, one \"<position> <bytes>\" per line in issue order (step B); -index and the neighbourhood flags are then not used")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tracePath == "" && (*indexDir == "" || *prefixHex == "" || *depth == 0) {
		fs.Usage()
		return errors.New("-index, -prefix and -depth are required")
	}
	if *depth > uint(swarm.MaxPO) {
		return fmt.Errorf("-depth must be at most %d", swarm.MaxPO)
	}
	if *groupBits == 0 || *groupBits > 24 {
		return errors.New("-group-bits must be between 1 and 24")
	}
	if *extentSlot <= 0 || *shards <= 0 || *window < 0 || *maxRunGap < 0 || *page < 0 || *queueDepth < 1 {
		return errors.New("-extent-slots, -shards and -queue-depth must be positive; -window, -max-run-gap and -page not negative")
	}
	var (
		prefix, overlay []byte
		err             error
	)
	if *tracePath == "" {
		if prefix, err = parseAddr(*prefixHex); err != nil {
			return fmt.Errorf("-prefix: %w", err)
		}
		if *overlayHex != "" {
			if overlay, err = parseAddr(*overlayHex); err != nil {
				return fmt.Errorf("-overlay: %w", err)
			}
		}
	}

	cfg := config{
		window:      *window,
		maxRunGap:   *maxRunGap,
		page:        *page,
		queueDepth:  *queueDepth,
		lp:          layoutParams{groupBits: *groupBits, extentSlots: *extentSlot, shards: *shards},
		storeBase:   *storeBase,
		fiemapBase:  *fiemapBase,
		doubling:    *doubling,
		fioDir:      *fioDir,
		fioShardDir: *fioShards,
		allowance:   map[string][2]float64{},
	}
	if cfg.targets, err = parseInts(*targets); err != nil {
		return fmt.Errorf("-extrapolate: %w", err)
	}
	if cfg.budgets, err = parseFloats(*budgets, -1); err != nil {
		return fmt.Errorf("-budgets: %w", err)
	}
	for name, s := range map[string]string{nameUnsorted: *allowU, nameCapped: *allowC, nameWhole: *allowW, namePrefix: *allowP} {
		v, err := parseFloats(s, 2)
		if err != nil {
			return fmt.Errorf("allowance for %s: %w", name, err)
		}
		cfg.allowance[name] = [2]float64{v[0], v[1]}
	}
	cfg.drives = defaultDrives(*capacity)
	for _, f := range []struct {
		s     string
		scale float64
		set   func(*driveParams, float64)
	}{
		{*t2t, 1e-3, func(d *driveParams, v float64) { d.trackToTrack = v }},
		{*avg, 1e-3, func(d *driveParams, v float64) { d.avgSeek = v }},
		{*full, 1e-3, func(d *driveParams, v float64) { d.fullStroke = v }},
		{*outer, 1e6, func(d *driveParams, v float64) { d.outerRate = v }},
		{*inner, 1e6, func(d *driveParams, v float64) { d.innerRate = v }},
	} {
		v, err := parseFloats(f.s, 2)
		if err != nil {
			return err
		}
		for i := range cfg.drives {
			f.set(&cfg.drives[i], v[i]*f.scale)
			cfg.drives[i].rpm = *rpm
		}
	}
	if *tracePath != "" {
		f, err := os.Open(*tracePath)
		if err != nil {
			return err
		}
		reqs, err := parseTrace(f, cfg.fiemapBase)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("-trace: %w", err)
		}
		writeTraceReport(out, filepath.Base(*tracePath), reqs, cfg.drives, cfg.queueDepth)
		return nil
	}
	if *fiemapPath != "" {
		f, err := os.Open(*fiemapPath)
		if err != nil {
			return err
		}
		cfg.fiemap, err = parseFiemap(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("-fiemap: %w", err)
		}
	}

	ds, err := load(loadOpts{
		indexDir: *indexDir,
		engine:   *engine,
		prefix:   prefix,
		depth:    uint8(*depth),
		minBin:   uint8(*minBin),
		overlay:  overlay,
		radius:   uint8(*radius),
		lp:       cfg.lp,
	})
	if err != nil {
		return err
	}

	shown := hex.EncodeToString(prefix[:(*depth+7)/8])
	if *hidePrefix {
		shown = "(hidden)"
	}
	fmt.Fprintf(out, "# Layout analysis, prefix %s at depth %d\n\n", shown, *depth)
	fmt.Fprintf(out, "Index engine: %s. Counts are calculated from the index copy.\n\n", ds.engine)
	if ds.dirty {
		fmt.Fprintln(out, "WARNING: goleveldb records that the last writer of this store did not close it cleanly. The copy may have been taken from a running or crashed node; take it again with the node stopped.")
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "- chunkBin entries walked: %d; in the neighbourhood: %d; dropped by the chunk-type filter: %d\n",
		ds.chunkBinScanned, ds.inNeighbourhood, ds.rogue)
	fmt.Fprintf(out, "- neighbourhood entries read: %d (%d distinct chunks, %d batches); with no retrievalIdx entry: %d\n",
		len(ds.items), ds.distinctChunks, ds.batches, ds.unlocated)
	fmt.Fprintf(out, "- retrievalIdx entries: %d; within the radius: %d\n", ds.storedTotal, ds.storedInRadius)
	if overlay == nil {
		fmt.Fprintln(out, "- no -overlay given: every stored chunk is treated as within the radius in the prefix simulation")
	}
	fmt.Fprintln(out, "- not applied: the sampler's batch-balance filter, which needs the batch store; it can only remove reads")

	scs := analyze(ds, cfg)
	for _, sc := range scs {
		writeScenario(out, sc, cfg.budgets)
	}

	if cfg.fioDir != "" {
		return writeFioLogs(ds, cfg)
	}
	return nil
}

// scaledStore is the read sequences of one store size.
type scaledStore struct {
	seqs     map[string][]fileReq // per strategy
	sizes    []int64              // shard file sizes of the arrival layout
	simSizes []int64              // shard file sizes of the simulated prefix layout
	runs     []extentRun          // runs of the prefix layout
}

// sequences returns the four strategies' reads for a store scaled k times.
func sequences(ds *dataset, sim simLayout, cfg config, k int64) scaledStore {
	items := ds.items
	if k != 1 {
		items = scaleItems(items, k)
		sim = scaleSim(sim, k, cfg.lp.extentSlots)
	}
	n := max(cfg.lp.shards, len(ds.shardSlots))
	sizes := make([]int64, n)
	for i, s := range ds.shardSlots {
		sizes[i] = s * slotSize * k
	}
	simSizes := make([]int64, n)
	for i, e := range sim.extents {
		simSizes[i] = e * cfg.lp.extentSlots * slotSize
	}
	runs := buildRuns(sim.wanted, cfg.lp.extentSlots, cfg.maxRunGap)
	return scaledStore{
		seqs: map[string][]fileReq{
			nameUnsorted: strategyUnsorted(items),
			nameCapped:   strategyCapped(items, cfg.window),
			nameWhole:    strategyWhole(items),
			namePrefix:   strategyPrefix(runs),
		},
		sizes:    sizes,
		simSizes: simSizes,
		runs:     runs,
	}
}

func sum(v []int64) int64 {
	var s int64
	for _, x := range v {
		s += x
	}
	return s
}

// analyze builds the scenarios: the measured store with contiguous files, the
// measured store with its FIEMAP layout if one was given, and each
// extrapolated store with contiguous files.
func analyze(ds *dataset, cfg config) []scenario {
	sim := simulatePrefix(ds.stored, cfg.lp)

	type scale struct {
		k       int64
		title   string
		extra   bool
		decides bool
	}
	scales := []scale{{1, fmt.Sprintf("doubling %d (measured store)", cfg.doubling), false, cfg.doubling == decisionDoubling}}
	for _, t := range cfg.targets {
		if t > cfg.doubling && t-cfg.doubling < 40 {
			scales = append(scales, scale{int64(1) << (t - cfg.doubling), fmt.Sprintf("doubling %d", t), true, t == decisionDoubling})
		}
	}

	var out []scenario
	for _, s := range scales {
		st := sequences(ds, sim, cfg, s.k)
		seqs, sizes, simSizes, runs := st.seqs, st.sizes, st.simSizes, st.runs
		arrival := newContiguousMap(sizes, cfg.storeBase)
		prefixMap := newContiguousMap(simSizes, cfg.storeBase)
		mappings := []struct {
			name string
			m    mapper
		}{{"contiguous", arrival}}
		if s.k == 1 && cfg.fiemap != nil {
			mappings = append(mappings, struct {
				name string
				m    mapper
			}{"FIEMAP", fiemapMap{files: cfg.fiemap, base: cfg.fiemapBase}})
		}
		for _, mp := range mappings {
			sc := scenario{title: s.title, extrapolated: s.extra, mapping: mp.name, storeBytes: sum(sizes), decides: s.decides}
			capacity := cfg.drives[0].capacity
			if mp.name == "contiguous" && cfg.storeBase+sum(sizes) > capacity {
				sc.overCapacity = append(sc.overCapacity, "arrival layout")
			}
			if cfg.storeBase+sum(simSizes) > capacity {
				sc.overCapacity = append(sc.overCapacity, "simulated prefix layout")
			}
			for _, name := range []string{nameUnsorted, nameCapped, nameWhole, namePrefix} {
				m, oneOutstanding := mp.m, false
				if name == namePrefix {
					m, oneOutstanding = prefixMap, true
				}
				r := evaluate(name, seqs[name], m, cfg, oneOutstanding)
				switch name {
				case nameCapped:
					r.stats.extra = append(r.stats.extra, fmt.Sprintf("window %d entries, %d windows",
						cfg.window, windows(len(ds.items), cfg.window)))
				case namePrefix:
					r.stats.extra = append(r.stats.extra, prefixNotes(r, runs, sim, simSizes, cfg, mp.name)...)
				}
				sc.results = append(sc.results, r)
			}
			out = append(out, sc)
		}
	}
	return out
}

func windows(n, w int) int {
	if w <= 0 || n == 0 {
		return 0
	}
	return (n + w - 1) / w
}

func prefixNotes(r *strategyResult, runs []extentRun, sim simLayout, simSizes []int64, cfg config, mapping string) []string {
	wantedBytes := int64(len(sim.wanted)) * slotSize
	extents := map[[2]int64]struct{}{}
	for _, x := range runs {
		extents[[2]int64{int64(x.shard), x.first / cfg.lp.extentSlots}] = struct{}{}
	}
	notes := []string{
		fmt.Sprintf("simulated layout: %d groups used, %d extents in total, %s of shard files", sim.groups, sum(sim.extents), fmtBytes(sum(simSizes))),
		fmt.Sprintf("%d runs over %d extents; wanted slots %d (%s); read through gaps %s",
			len(runs), len(extents), len(sim.wanted), fmtBytes(wantedBytes), fmtBytes(r.stats.bytes-wantedBytes)),
		"one run read outstanding by design (spec, step 3), so the queued column equals the one-outstanding column",
	}
	if mapping != "contiguous" {
		notes = append(notes, "the prefix layout is simulated, so it is always mapped as contiguous files")
	}
	return notes
}

// evaluate computes the statistics and the modelled times of one sequence.
func evaluate(name string, reqs []fileReq, m mapper, cfg config, oneOutstanding bool) *strategyResult {
	r := &strategyResult{name: name, stats: sequenceStats(reqs), allowance: cfg.allowance[name]}
	res := deviceReqs(reqs, m, cfg.page)
	dev := res.reqs
	r.devReqs, r.unmapped, r.cached, r.trimmed = len(dev), res.noIO, res.cached, res.trimmed
	devSizes := make([]int64, len(dev))
	for i, d := range dev {
		devSizes[i] = d.n
	}
	r.devSizes = newDist(devSizes)
	for _, d := range cfg.drives {
		qd1 := serviceQD1(d, dev)
		r.preds = append(r.preds, prediction{drive: d.name, queue: "1 outstanding", seconds: qd1})
		q := qd1
		if !oneOutstanding {
			q = serviceQueued(d, dev, cfg.queueDepth)
		}
		r.preds = append(r.preds, prediction{drive: d.name, queue: fmt.Sprintf("queue %d", cfg.queueDepth), seconds: q})
	}
	r.finish()
	return r
}

func writeFioLogs(ds *dataset, cfg config) error {
	if err := os.MkdirAll(cfg.fioDir, 0o755); err != nil {
		return err
	}
	sim := simulatePrefix(ds.stored, cfg.lp)
	seqs := sequences(ds, sim, cfg, 1).seqs
	shards := max(cfg.lp.shards, len(ds.shardSlots))
	for name, reqs := range seqs {
		file := filepath.Join(cfg.fioDir, strings.ReplaceAll(name, " ", "-")+".iolog")
		data := strings.Join(fioLog(reqs, cfg.fioShardDir, shards), "\n") + "\n"
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// parseAddr parses a hex address or prefix and pads it to a full address.
func parseAddr(s string) ([]byte, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || len(b) > swarm.HashSize {
		return nil, fmt.Errorf("want 1 to %d bytes, got %d", swarm.HashSize, len(b))
	}
	out := make([]byte, swarm.HashSize)
	copy(out, b)
	return out, nil
}

func parseInts(s string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		v, err := strconv.Atoi(f)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// parseFloats parses a comma-separated list; n >= 0 requires exactly n values.
func parseFloats(s string, n int) ([]float64, error) {
	var out []float64
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		v, err := strconv.ParseFloat(f, 64)
		if err != nil {
			return nil, err
		}
		if v < 0 {
			return nil, fmt.Errorf("negative value %v", v)
		}
		out = append(out, v)
	}
	if n >= 0 && len(out) != n {
		return nil, fmt.Errorf("want %d comma-separated values, got %q", n, s)
	}
	return out, nil
}
