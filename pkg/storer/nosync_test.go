// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/pebblestore"
	chunk "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/cache"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/chunkstore"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/upload"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// copyIndexStore copies the open storer's index store directory to a fresh
// directory and opens the copy read-only. That is what a start after a kill
// finds: what the process handed to the operating system, nothing more.
// Opening replays the WAL. The LOCK file is left out: it holds no data, the
// copy is opened with its own lock, and on Windows the open store's lock on
// it makes it unreadable.
func copyIndexStore(t *testing.T, dataDir string) *pebblestore.Store {
	t.Helper()
	src := filepath.Join(dataDir, "indexstore")
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == "LOCK" {
			continue
		}
		in, err := os.Open(filepath.Join(src, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // removed by the store since the listing
		}
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(filepath.Join(dst, e.Name()))
		if err != nil {
			_ = in.Close()
			t.Fatal(err)
		}
		_, cerr := io.Copy(out, in)
		if err := errors.Join(cerr, in.Close(), out.Close()); err != nil {
			t.Fatal(err)
		}
	}
	opts := pebblestore.DefaultOptions()
	opts.ReadOnly = true
	s, err := pebblestore.New(dst, opts)
	if err != nil {
		t.Fatalf("open the copy: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// openQuietStorer opens a disk storer on Pebble with no reserve worker, so
// that nothing but the test writes to the index store: a write by anything
// else could write out the commits the test expects to be missing.
func openQuietStorer(t *testing.T) (*storer.DB, string) {
	t.Helper()
	dir := t.TempDir()
	opts := dbTestOps(swarm.MustParseHexAddress(strings.Repeat("00", 32)), 1000, nil, nil, time.Minute)
	opts.StorageEngine = storer.EnginePebble
	st, err := storer.New(context.Background(), dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, dir
}

func hasItem(t *testing.T, s storage.Reader, item storage.Item) bool {
	t.Helper()
	err := s.Get(item)
	switch {
	case err == nil:
		return true
	case errors.Is(err, storage.ErrNotFound):
		return false
	default:
		t.Fatal(err)
		return false
	}
}

// Cache commits and the chunk puts of an upload session do not wait for the
// WAL write (wasp #1046, spec "Design after the bench gate", test 6). This
// guards the cost, not the safety: it fails when one of these commits is
// made synced again. It assumes nothing else writes the WAL buffer out
// before the copy, so no other writer runs and the subtests are not
// parallel. Run it with -count=50 to check that it does not fail at random.
func TestUnsyncedCommitsAreNotWaitedFor(t *testing.T) {
	t.Run("cache", func(t *testing.T) {
		st, dir := openQuietStorer(t)
		ctx := context.Background()

		chunks := chunk.GenerateTestRandomChunks(5)
		for _, ch := range chunks {
			if err := st.Cache().Put(ctx, ch); err != nil {
				t.Fatal(err)
			}
		}
		first, last := chunks[0].Address(), chunks[len(chunks)-1].Address()

		before := &cache.CacheEntryItem{Address: first}
		if err := st.Storage().IndexStore().Get(before); err != nil {
			t.Fatal(err)
		}
		// Make sure the read records a later access time.
		time.Sleep(time.Millisecond)
		// The read comes after the last cache put: a synced Cache.Getter
		// commit would write out that put as well as itself.
		if _, err := st.Lookup().Get(ctx, first); err != nil {
			t.Fatal(err)
		}
		after := &cache.CacheEntryItem{Address: first}
		if err := st.Storage().IndexStore().Get(after); err != nil {
			t.Fatal(err)
		}
		if after.AccessTimestamp == before.AccessTimestamp {
			t.Fatalf("the read did not change the access time %d", before.AccessTimestamp)
		}

		cp := copyIndexStore(t, dir)
		if hasItem(t, cp, &cache.CacheEntryItem{Address: last}) {
			t.Error("the last cache put's cache entry is in the copy: the cache put was synced")
		}
		if hasItem(t, cp, &chunkstore.RetrievalIndexItem{Address: last}) {
			t.Error("the last cache put's chunk entry is in the copy: the cache put was synced")
		}
		got := &cache.CacheEntryItem{Address: first}
		if hasItem(t, cp, got) && got.AccessTimestamp != before.AccessTimestamp {
			t.Errorf("the copy has the read's access time %d (before the read %d): the cached read was synced",
				got.AccessTimestamp, before.AccessTimestamp)
		}
	})

	for _, pin := range []bool{false, true} {
		name := "upload session without Done"
		if pin {
			name += ", pinned"
		}
		t.Run(name, func(t *testing.T) {
			st, dir := openQuietStorer(t)
			ctx := context.Background()

			tag, err := st.NewSession()
			if err != nil {
				t.Fatal(err)
			}
			session, err := st.Upload(ctx, pin, tag.TagID)
			if err != nil {
				t.Fatal(err)
			}
			batch := postagetesting.MustNewBatch()
			var last swarm.Address
			for range 3 {
				ch := chunk.GenerateTestRandomChunk().WithStamp(postagetesting.MustNewBatchStamp(batch.ID))
				if err := session.Put(ctx, ch); err != nil {
					t.Fatal(err)
				}
				last = ch.Address()
			}

			if hasItem(t, copyIndexStore(t, dir), &chunkstore.RetrievalIndexItem{Address: last}) {
				t.Error("the last upload put's chunk entry is in the copy: the upload put was synced")
			}
		})
	}
}

// A push report stays synced: it is not one of the kinds the spec lets
// commit unsynced, and a lost report would make the pusher send the chunk
// again or leave a tag's counters behind (wasp #1046). A report of a sent
// chunk only updates the tag, so it releases no slot and the slot-release
// fallback cannot hide an unsynced commit here.
func TestReportStaysSynced(t *testing.T) {
	st, dir := openQuietStorer(t)
	ctx := context.Background()

	tag, err := st.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	session, err := st.Upload(ctx, false, tag.TagID)
	if err != nil {
		t.Fatal(err)
	}
	batch := postagetesting.MustNewBatch()
	ch := chunk.GenerateTestRandomChunk().WithStamp(postagetesting.MustNewBatchStamp(batch.ID))
	if err := session.Put(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if err := session.Done(ch.Address()); err != nil {
		t.Fatal(err)
	}
	if err := st.Report(ctx, ch, storage.ChunkSent); err != nil {
		t.Fatal(err)
	}

	got, err := upload.TagInfo(copyIndexStore(t, dir), tag.TagID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sent != 1 {
		t.Fatalf("tag sent count in the copy = %d, want 1: the report was not synced", got.Sent)
	}
}
