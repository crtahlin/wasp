// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"slices"
	"testing"

	test "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/cache"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/transaction"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

type collectorSource interface {
	Metrics() []prometheus.Collector
	StatusMetrics() []prometheus.Collector
}

// gather registers the collectors in a fresh registry and returns the
// metric families by name.
func gather(t *testing.T, cs []prometheus.Collector) map[string]*dto.MetricFamily {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(cs...)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]*dto.MetricFamily, len(mfs))
	for _, mf := range mfs {
		out[mf.GetName()] = mf
	}
	return out
}

// labelSets returns every metric of the family as "name{label=value,...}".
func labelSets(mfs map[string]*dto.MetricFamily) []string {
	var out []string
	for name, mf := range mfs {
		for _, m := range mf.GetMetric() {
			s := name + "{"
			for _, lp := range m.GetLabel() {
				s += lp.GetName() + "=" + lp.GetValue() + ","
			}
			out = append(out, s+"}")
		}
	}
	slices.Sort(out)
	return out
}

// The metrics a node sends to peers in the status protocol must be the same
// whether a commit was unsynced or not, so that a peer cannot tell the node
// from stock Bee by them. The unsynced commits are timed in a local metric
// that is not sent (wasp #1046).
func TestCommitNoSyncStatusMetricsUnchanged(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	run := func(t *testing.T, noSync bool) (transaction.Storage, *commitCounts) {
		t.Helper()
		st, counts := newRecordingStorage(t, noSync)
		tx, done := st.NewTransaction(ctx)
		defer done()
		ch := test.GenerateTestRandomChunk()
		if err := tx.IndexStore().Put(&cache.CacheEntryItem{Address: ch.Address(), AccessTimestamp: 1}); err != nil {
			t.Fatal(err)
		}
		if err := tx.CommitNoSync(); err != nil {
			t.Fatal(err)
		}
		return st, counts
	}

	stockSt, stockCounts := run(t, false)
	st, counts := run(t, true)
	if stockCounts.synced.Load() != 1 || counts.unsynced.Load() != 1 {
		t.Fatalf("setup: stock synced commits %d, unsynced commits %d, want 1 and 1",
			stockCounts.synced.Load(), counts.unsynced.Load())
	}

	stock := labelSets(gather(t, stockSt.(collectorSource).StatusMetrics()))
	got := labelSets(gather(t, st.(collectorSource).StatusMetrics()))
	if !slices.Equal(got, stock) {
		t.Fatalf("status metrics after an unsynced commit:\n%v\nwant the same as after a synced one:\n%v", got, stock)
	}

	all := gather(t, st.(collectorSource).Metrics())
	mf, ok := all["bee_transaction_commit_nosync_duration"]
	if !ok {
		t.Fatal("Metrics() has no bee_transaction_commit_nosync_duration")
	}
	var n uint64
	for _, m := range mf.GetMetric() {
		n += m.GetHistogram().GetSampleCount()
	}
	if n != 1 {
		t.Fatalf("bee_transaction_commit_nosync_duration counted %d commits, want 1", n)
	}
	if _, ok := gather(t, st.(collectorSource).StatusMetrics())["bee_transaction_commit_nosync_duration"]; ok {
		t.Fatal("StatusMetrics() sends bee_transaction_commit_nosync_duration to peers")
	}
}
