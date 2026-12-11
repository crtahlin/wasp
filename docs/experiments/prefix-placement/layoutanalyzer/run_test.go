// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	batchstore "github.com/ethersphere/bee/v2/pkg/postage/batchstore/mock"
	stabilmock "github.com/ethersphere/bee/v2/pkg/stabilization/mock"
	chunktest "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	kademlia "github.com/ethersphere/bee/v2/pkg/topology/mock"
)

// TestRunOnRealStore fills a store through the storer's own reserve write
// path, closes it, and runs the analyzer on its index directory. The locations
// the analyzer joins must point at the chunks' bytes in the real shard files.
func TestRunOnRealStore(t *testing.T) {
	t.Parallel()

	const perPO, maxPO, depth = 6, 8, 3
	base := swarm.RandAddress(t)
	dir := t.TempDir()

	opts := &storer.Options{
		StorageEngine:          storer.EnginePebble,
		CacheCapacity:          100,
		Logger:                 log.Noop,
		Address:                base,
		RadiusSetter:           kademlia.NewTopologyDriver(),
		ReserveCapacity:        1000,
		SamplerReadConcurrency: 4,
		Batchstore:             batchstore.New(),
		ReserveWakeUpDuration:  time.Second,
		StartupStabilizer:      stabilmock.NewSubscriber(true),
		ShutdownTimeout:        60 * time.Second,
	}

	db, err := storer.New(context.Background(), dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]bool{} // chunk data of the neighbourhood
	putter := db.ReservePutter()
	for po := range maxPO {
		for range perPO {
			ch := chunktest.GenerateValidRandomChunkAt(t, base, po).WithBatch(3, 2, false)
			if err := putter.Put(context.Background(), ch); err != nil {
				t.Fatal(err)
			}
			// The generator only guarantees a proximity above po.
			if swarm.Proximity(ch.Address().Bytes(), base.Bytes()) >= depth {
				data[string(ch.Data())] = true
			}
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	indexDir := filepath.Join(dir, "indexstore")
	wantInNbhd := len(data)

	ds, err := load(loadOpts{
		indexDir: indexDir,
		prefix:   base.Bytes(),
		depth:    depth,
		overlay:  base.Bytes(),
		lp:       layoutParams{groupBits: 14, extentSlots: 4096, shards: 32},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ds.chunkBinScanned != perPO*maxPO || ds.inNeighbourhood != wantInNbhd || len(ds.items) != wantInNbhd || ds.unlocated != 0 {
		t.Fatalf("scanned %d, in neighbourhood %d, items %d, unlocated %d; want %d, %d, %d, 0",
			ds.chunkBinScanned, ds.inNeighbourhood, len(ds.items), ds.unlocated, perPO*maxPO, wantInNbhd, wantInNbhd)
	}
	if ds.storedTotal != perPO*maxPO || ds.storedInRadius != perPO*maxPO {
		t.Fatalf("stored %d, in radius %d; want %d", ds.storedTotal, ds.storedInRadius, perPO*maxPO)
	}

	// Every joined location holds one of the neighbourhood's chunks.
	for _, it := range ds.items {
		f, err := os.Open(filepath.Join(dir, "sharky", fmt.Sprintf("shard_%03d", it.shard)))
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, it.length)
		_, err = f.ReadAt(buf, it.slot*slotSize)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !data[string(buf)] {
			t.Fatalf("shard %d slot %d does not hold a neighbourhood chunk", it.shard, it.slot)
		}
	}

	// The whole command.
	var out bytes.Buffer
	fioDir := t.TempDir()
	err = run([]string{
		"-index", indexDir,
		"-prefix", hex.EncodeToString(base.Bytes()[:2]),
		"-depth", fmt.Sprint(depth),
		"-overlay", base.String(),
		"-extrapolate", "3",
		"-fio-dir", fioDir,
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	report := out.String()
	for _, want := range []string{
		fmt.Sprintf("in the neighbourhood: %d", wantInNbhd),
		"## doubling 0 (measured store), contiguous mapping",
		"## doubling 3, contiguous mapping (EXTRAPOLATED",
		"| " + namePrefix + " |",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}
	b, err := os.ReadFile(filepath.Join(fioDir, "whole-sort.iolog"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), " read "); n != wantInNbhd {
		t.Fatalf("fio log has %d reads, want %d", n, wantInNbhd)
	}

	// -hide-prefix keeps the neighbourhood's address out of the report.
	shown := hex.EncodeToString(base.Bytes()[:1])
	if !strings.Contains(report, "prefix "+shown+" at depth") {
		t.Fatalf("report does not show the prefix %s", shown)
	}
	out.Reset()
	if err := run([]string{
		"-index", indexDir, "-prefix", base.String(), "-depth", fmt.Sprint(depth), "-extrapolate", "", "-hide-prefix",
	}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "prefix (hidden) at depth") || strings.Contains(out.String(), shown+" at depth") {
		t.Fatalf("-hide-prefix: header is %q", strings.SplitN(out.String(), "\n", 2)[0])
	}

	// Bad input is refused before anything is opened.
	for _, args := range [][]string{
		{},
		{"-index", indexDir, "-prefix", "zz", "-depth", "3"},
		{"-index", indexDir, "-prefix", "ab", "-depth", "40"},
		{"-index", indexDir, "-prefix", "ab", "-depth", "3", "-seek-avg", "4"},
	} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Errorf("args %v: want an error", args)
		}
	}
}
