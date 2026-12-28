// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	chunk "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/prometheus/client_golang/prometheus"
)

// beeStatusPairs are the literal (component, method) label values Bee v2.8.5
// records in bee_localstore_method_calls_duration, read from pkg/storer at
// upstream/v2.8.5; beeComponents are the component names of its metric
// wrappers, each recorded with Get or Put. A status snapshot sends that
// histogram to every peer that asks, so a value outside these sets tells a
// wasp node apart (wasp #1075). To refresh after an upstream sync:
//
//	git grep -hoE 'MethodCallsDuration\.WithLabelValues\("[^"]*", *"[^"]*"\)' upstream/<tag> -- pkg/storer ':!*_test.go'
var (
	beeStatusPairs = map[string]bool{
		"cachestore RemoveOldest": true,
		"cachestore ShallowCopy":  true,
		"pinstore DeletePin":      true,
		"pinstore HasPin":         true,
		"pinstore Pins":           true,
		"reserve EvictBatch":      true,
		"reserve ReserveGet":      true,
		"reserve ReserveHas":      true,
		"reserve unreserve":       true,
	}
	beeComponents = map[string]bool{
		"cachestore":  true,
		"netstore":    true,
		"pinstore":    true,
		"reserve":     true,
		"uploadstore": true,
	}
)

// TestStatusLabelsAreBees scans pkg/storer for every label value recorded in
// the histogram a status snapshot carries, and fails on one Bee v2.8.5 does
// not have (wasp #1075). A wasp-only method or component records in
// MethodCallsLocalDuration instead.
func TestStatusLabelsAreBees(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`MethodCallsDuration\.WithLabelValues\(([^)]*)\)`)
	pair := regexp.MustCompile(`^"([^"]*)", *"([^"]*)"$`)
	wrapper := regexp.MustCompile(`(?s)(?:putterWithMetrics|getterWithMetrics)\{.*?\n\s*"([^"]+)",?\s*\n`)

	var scanned int
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range literal.FindAllStringSubmatch(src, -1) {
			scanned++
			p := pair.FindStringSubmatch(strings.TrimSpace(m[1]))
			if p == nil {
				t.Errorf("%s: MethodCallsDuration recorded with labels %q that are not literals; use durationFor or literals Bee has", f, m[1])
				continue
			}
			if !beeStatusPairs[p[1]+" "+p[2]] {
				t.Errorf("%s: MethodCallsDuration label (%s, %s) is not one Bee v2.8.5 records; record it in MethodCallsLocalDuration", f, p[1], p[2])
			}
		}
		for _, m := range wrapper.FindAllStringSubmatch(src, -1) {
			scanned++
			if !beeComponents[m[1]] && !storer.LocalComponents[m[1]] {
				t.Errorf("%s: metric component %q is neither Bee's nor in localComponents", f, m[1])
			}
		}
	}
	// the scan itself must find what it looks for
	if scanned < len(beeStatusPairs)+len(beeComponents) {
		t.Fatalf("scanned %d label uses, fewer than Bee's %d: the patterns no longer match the code", scanned, len(beeStatusPairs)+len(beeComponents))
	}
}

// TestStatusMetricsCarryNoWaspLabels runs ReserveContains, then checks that
// the collectors a status snapshot sends have no ReserveContains label, and
// that the node's own metrics still record it (wasp #1075).
func TestStatusMetricsCarryNoWaspLabels(t *testing.T) {
	t.Parallel()

	opts := dbTestOps(swarm.RandAddress(t), 1000, nil, nil, time.Second)
	st, err := diskStorer(t, opts)()
	if err != nil {
		t.Fatal(err)
	}
	ch := chunk.GenerateTestRandomChunk()
	if _, err := st.ReserveContains(ch.Address(), postagetesting.MustNewID(), make([]byte, 32)); err != nil {
		t.Fatal(err)
	}

	methods := func(cs []prometheus.Collector) map[string]bool {
		t.Helper()
		reg := prometheus.NewRegistry()
		reg.MustRegister(cs...)
		fams, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, f := range fams {
			for _, m := range f.GetMetric() {
				for _, l := range m.GetLabel() {
					if l.GetName() == "method" {
						seen[f.GetName()+" "+l.GetValue()] = true
					}
				}
			}
		}
		return seen
	}

	for k := range methods(st.StatusMetrics()) {
		if strings.HasSuffix(k, " ReserveContains") {
			t.Fatalf("status metrics carry %q", k)
		}
	}
	if !methods(st.Metrics())["bee_localstore_method_calls_local_duration ReserveContains"] {
		t.Fatalf("the node's own metrics lost the ReserveContains duration: %v", methods(st.Metrics()))
	}
}
