// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package layoutscan_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/sharky"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/leveldbstore"
	"github.com/ethersphere/bee/v2/pkg/storage/pebblestore"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/chunkstore"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/reserve"
	"github.com/ethersphere/bee/v2/pkg/storer/layoutscan"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// synthChunk is one chunk of the synthetic store, with a known location.
type synthChunk struct {
	addr  swarm.Address
	bin   uint8
	binID uint64
	typ   swarm.ChunkType
	loc   sharky.Location
	ts    uint64
}

func addrOf(i int) swarm.Address {
	h := sha256.Sum256([]byte(fmt.Sprintf("chunk-%d", i)))
	return swarm.NewAddress(h[:])
}

// synthChunks returns chunks spread over bins 0 to 3. Bin IDs above 255 are
// included so that a little-endian or string-ordered key would sort wrongly.
func synthChunks() []synthChunk {
	out := make([]synthChunk, 0, 40)
	for i := range 40 {
		bin := uint8(i % 4)
		binID := uint64(i/4 + 1)
		if i%7 == 0 {
			binID += 300
		}
		typ := swarm.ChunkTypeContentAddressed
		if i%5 == 0 {
			typ = swarm.ChunkTypeSingleOwner
		}
		out = append(out, synthChunk{
			addr:  addrOf(i),
			bin:   bin,
			binID: binID,
			typ:   typ,
			loc:   sharky.Location{Shard: uint8(i % 32), Slot: uint32(1000 + i*3), Length: 4104},
			ts:    uint64(1_700_000_000 + i),
		})
	}
	return out
}

// writeStore writes the synthetic chunks with the storer's own item types, so
// the keys and values have exactly the on-disk format the node writes.
func writeStore(t *testing.T, st storage.Store, chunks []synthChunk) {
	t.Helper()
	for _, c := range chunks {
		if err := st.Put(&reserve.ChunkBinItem{
			Bin:       c.bin,
			BinID:     c.binID,
			Address:   c.addr,
			BatchID:   make([]byte, swarm.HashSize),
			StampHash: make([]byte, swarm.HashSize),
			ChunkType: c.typ,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Put(&chunkstore.RetrievalIndexItem{
			Address:   c.addr,
			Timestamp: c.ts,
			Location:  c.loc,
			RefCnt:    1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// One chunk in retrievalIdx only, as a cache chunk would be.
	if err := st.Put(&chunkstore.RetrievalIndexItem{
		Address:   addrOf(1000),
		Timestamp: 1,
		Location:  sharky.Location{Shard: 3, Slot: 7, Length: 4104},
		RefCnt:    1,
	}); err != nil {
		t.Fatal(err)
	}
}

func buildPebble(t *testing.T, chunks []synthChunk) string {
	t.Helper()
	dir := t.TempDir()
	st, err := pebblestore.New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeStore(t, st, chunks)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".storage-engine"), []byte("pebble\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func buildLevelDB(t *testing.T, chunks []synthChunk) string {
	t.Helper()
	dir := t.TempDir()
	st, _, err := leveldbstore.New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeStore(t, st, chunks)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// No marker: a goleveldb store from before engine markers.
	return dir
}

// snapshot records every file's name, size and content hash.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil {
			return err
		}
		out[p] = fmt.Sprintf("%d:%x", n, h.Sum(nil))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWalk(t *testing.T) {
	t.Parallel()

	chunks := synthChunks()
	for _, tc := range []struct {
		name   string
		build  func(*testing.T, []synthChunk) string
		engine string
	}{
		{"pebble", buildPebble, layoutscan.EnginePebble},
		{"leveldb", buildLevelDB, layoutscan.EngineLevelDB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := tc.build(t, chunks)
			before := snapshot(t, dir)

			st, err := layoutscan.Open(dir, "")
			if err != nil {
				t.Fatal(err)
			}
			if st.Engine() != tc.engine {
				t.Fatalf("engine: got %q, want %q", st.Engine(), tc.engine)
			}

			// chunkBin from bin 1: key order is bin, then bin ID.
			want := make([]synthChunk, 0, len(chunks))
			for _, c := range chunks {
				if c.bin >= 1 {
					want = append(want, c)
				}
			}
			sort.Slice(want, func(i, j int) bool {
				if want[i].bin != want[j].bin {
					return want[i].bin < want[j].bin
				}
				return want[i].binID < want[j].binID
			})
			var got []layoutscan.BinEntry
			if err := st.WalkChunkBin(1, func(e layoutscan.BinEntry) (bool, error) {
				got = append(got, e)
				return false, nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(got) != len(want) {
				t.Fatalf("chunkBin entries: got %d, want %d", len(got), len(want))
			}
			for i := range want {
				g, w := got[i], want[i]
				if g.Bin != w.bin || g.BinID != w.binID || !g.Address.Equal(w.addr) || g.ChunkType != w.typ {
					t.Fatalf("entry %d: got bin %d id %d type %v, want bin %d id %d type %v",
						i, g.Bin, g.BinID, g.ChunkType, w.bin, w.binID, w.typ)
				}
			}

			// Stopping early.
			n := 0
			if err := st.WalkChunkBin(0, func(layoutscan.BinEntry) (bool, error) {
				n++
				return n == 3, nil
			}); err != nil {
				t.Fatal(err)
			}
			if n != 3 {
				t.Fatalf("stop: walked %d entries, want 3", n)
			}

			// retrievalIdx: every chunk plus the cache-only one, in address order.
			locs := map[string]synthChunk{}
			for _, c := range chunks {
				locs[c.addr.ByteString()] = c
			}
			var prev swarm.Address
			count := 0
			if err := st.WalkRetrieval(func(e layoutscan.RetrievalEntry) error {
				if !prev.IsZero() && prev.Compare(e.Address) >= 0 {
					t.Fatalf("retrievalIdx not in ascending address order")
				}
				prev = e.Address.Clone()
				count++
				if c, ok := locs[e.Address.ByteString()]; ok {
					if e.Location != c.loc || e.Timestamp != c.ts {
						t.Fatalf("location: got %v ts %d, want %v ts %d", e.Location, e.Timestamp, c.loc, c.ts)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if count != len(chunks)+1 {
				t.Fatalf("retrievalIdx entries: got %d, want %d", count, len(chunks)+1)
			}

			if err := st.Close(); err != nil {
				t.Fatal(err)
			}

			after := snapshot(t, dir)
			if len(before) != len(after) {
				t.Fatalf("read-only open changed the file set: %d files before, %d after", len(before), len(after))
			}
			for k, v := range before {
				if after[k] != v {
					t.Fatalf("read-only open changed %s", k)
				}
			}
		})
	}
}

func TestWalkCallbackError(t *testing.T) {
	t.Parallel()

	dir := buildPebble(t, synthChunks())
	st, err := layoutscan.Open(dir, layoutscan.EnginePebble)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	errStop := errors.New("stop")
	if err := st.WalkRetrieval(func(layoutscan.RetrievalEntry) error { return errStop }); !errors.Is(err, errStop) {
		t.Fatalf("got %v, want %v", err, errStop)
	}
}

// TestOpenRefusesLiveStore: while a writer holds the store, as a running node
// does, a read-only open fails on the store's LOCK file.
func TestOpenRefusesLiveStore(t *testing.T) {
	t.Parallel()

	t.Run("pebble", func(t *testing.T) {
		t.Parallel()
		dir := buildPebble(t, synthChunks())
		w, err := pebblestore.New(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		if st, err := layoutscan.Open(dir, ""); err == nil {
			_ = st.Close()
			t.Fatal("open succeeded while a writer holds the store")
		}
	})
	t.Run("leveldb", func(t *testing.T) {
		t.Parallel()
		dir := buildLevelDB(t, synthChunks())
		w, _, err := leveldbstore.New(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		if st, err := layoutscan.Open(dir, ""); err == nil {
			_ = st.Close()
			t.Fatal("open succeeded while a writer holds the store")
		}
	})
}

// TestDirty: a goleveldb copy that carries the unclean-shutdown marker is
// reported as dirty; a clean one and a pebble one are not.
func TestDirty(t *testing.T) {
	t.Parallel()

	clean := buildLevelDB(t, synthChunks())
	st, err := layoutscan.Open(clean, "")
	if err != nil {
		t.Fatal(err)
	}
	if st.Dirty() {
		t.Fatal("clean leveldb store reported dirty")
	}
	_ = st.Close()

	dirty := buildLevelDB(t, synthChunks())
	if err := os.WriteFile(filepath.Join(dirty, ".dirty-shutdown"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = layoutscan.Open(dirty, "")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Dirty() {
		t.Fatal("leveldb store with the dirty marker not reported dirty")
	}
	_ = st.Close()

	st, err = layoutscan.Open(buildPebble(t, synthChunks()), "")
	if err != nil {
		t.Fatal(err)
	}
	if st.Dirty() {
		t.Fatal("pebble store reported dirty")
	}
	_ = st.Close()
}

func TestDetectEngine(t *testing.T) {
	t.Parallel()

	empty := t.TempDir()
	if _, err := layoutscan.DetectEngine(empty); !errors.Is(err, layoutscan.ErrNoStore) {
		t.Fatalf("empty directory: got %v, want %v", err, layoutscan.ErrNoStore)
	}

	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, ".storage-engine"), []byte("rocks\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := layoutscan.DetectEngine(bad); err == nil {
		t.Fatal("unknown engine marker: want an error")
	}
	if _, err := layoutscan.Open(bad, "rocks"); err == nil {
		t.Fatal("unknown engine: want an error")
	}
}
