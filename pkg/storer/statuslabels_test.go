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

// allowedSharedUses are the only lines of non-test code that may name
// MethodCallsDuration, the histogram a status snapshot sends: its field, its
// constructor, observeDuration's pick, and StatusMetrics. Every recording
// then goes through observeDuration, which sends only the pairs Bee v2.8.5
// records to it (wasp #1075).
var allowedSharedUses = []*regexp.Regexp{
	regexp.MustCompile(`^MethodCallsDuration\s+\*prometheus\.HistogramVec$`),
	regexp.MustCompile(`^MethodCallsDuration: prometheus\.NewHistogramVec\($`),
	regexp.MustCompile(`^h = m\.MethodCallsDuration$`),
	regexp.MustCompile(`^db\.metrics\.MethodCallsDuration,$`),
}

// TestStatusHistogramOnlyThroughObserveDuration fails on any use of the
// shared histogram that bypasses observeDuration, whatever its form:
// WithLabelValues, With, GetMetricWith or an alias (wasp #1075).
func TestStatusHistogramOnlyThroughObserveDuration(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`\bMethodCallsDuration\b`)
	var uses int
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "//") || !name.MatchString(code) {
				continue
			}
			uses++
			ok := false
			for _, re := range allowedSharedUses {
				ok = ok || re.MatchString(code)
			}
			if !ok {
				t.Errorf("%s:%d: %q uses the status histogram directly; record through observeDuration", f, i+1, code)
			}
		}
	}
	if uses != len(allowedSharedUses) {
		t.Fatalf("found %d uses of MethodCallsDuration, want exactly the %d allowed ones", uses, len(allowedSharedUses))
	}
}

// statusMethods returns "metric component method" for every series the
// collectors hold.
func statusMethods(t *testing.T, cs []prometheus.Collector) map[string]bool {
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
			var comp, meth string
			for _, l := range m.GetLabel() {
				switch l.GetName() {
				case "component":
					comp = l.GetValue()
				case "method":
					meth = l.GetValue()
				}
			}
			if meth != "" {
				seen[f.GetName()+" "+comp+" "+meth] = true
			}
		}
	}
	return seen
}

// observeDuration sends a pair Bee records to the status histogram and any
// other pair, a wasp-only method or a Bee component with a method Bee does
// not record for it, to the local one (wasp #1075).
func TestObserveDurationRoutesByBeePairs(t *testing.T) {
	t.Parallel()

	st, err := diskStorer(t, dbTestOps(swarm.RandAddress(t), 1000, nil, nil, time.Second))()
	if err != nil {
		t.Fatal(err)
	}
	st.ObserveDuration("reserve", "ReserveHas")
	st.ObserveDuration("reserve", "Get")
	st.ObserveDuration("localingest", "Put")

	status := statusMethods(t, st.StatusMetrics())
	const shared, local = "bee_localstore_method_calls_duration", "bee_localstore_method_calls_local_duration"
	if !status[shared+" reserve ReserveHas"] {
		t.Error("a pair Bee records is missing from the status histogram")
	}
	for _, p := range []string{"reserve Get", "localingest Put"} {
		if status[shared+" "+p] {
			t.Errorf("status histogram carries %q, which Bee does not record", p)
		}
	}
	all := statusMethods(t, st.Metrics())
	for _, p := range []string{"reserve Get", "localingest Put"} {
		if !all[local+" "+p] {
			t.Errorf("local histogram lost %q", p)
		}
	}
	if len(storer.StatusPairs) != 16 {
		t.Errorf("%d status pairs, want Bee v2.8.5's 16", len(storer.StatusPairs))
	}
}

// TestStatusMetricsCarryNoWaspLabels runs ReserveContains, then checks that
// the collectors a status snapshot sends have no ReserveContains label, and
// that the node's own metrics still record it (wasp #1075).
func TestStatusMetricsCarryNoWaspLabels(t *testing.T) {
	t.Parallel()

	st, err := diskStorer(t, dbTestOps(swarm.RandAddress(t), 1000, nil, nil, time.Second))()
	if err != nil {
		t.Fatal(err)
	}
	ch := chunk.GenerateTestRandomChunk()
	if _, err := st.ReserveContains(ch.Address(), postagetesting.MustNewID(), make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	for k := range statusMethods(t, st.StatusMetrics()) {
		if strings.HasSuffix(k, " ReserveContains") {
			t.Fatalf("status metrics carry %q", k)
		}
	}
	if !statusMethods(t, st.Metrics())["bee_localstore_method_calls_local_duration reserve ReserveContains"] {
		t.Fatal("the node's own metrics lost the ReserveContains duration")
	}
}
