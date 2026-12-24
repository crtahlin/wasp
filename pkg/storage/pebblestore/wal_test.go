// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/cockroachdb/pebble/vfs"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/pebblestore"
)

// walItem is a small item with a value, so a test can tell a stored item
// from a missing one.
type walItem struct {
	id  string
	val []byte
}

func (i *walItem) ID() string               { return i.id }
func (i *walItem) Namespace() string        { return "wal" }
func (i *walItem) Marshal() ([]byte, error) { return i.val, nil }
func (i *walItem) Unmarshal(b []byte) error { i.val = append([]byte(nil), b...); return nil }
func (i *walItem) Clone() storage.Item      { c := *i; return &c }
func (i *walItem) String() string           { return i.id }

// copyDir copies every regular file in src to dst. It reads the files while
// the store that writes them is still open, which is what a later start
// finds on the disk after the process was killed: what the process handed
// to the operating system, nothing more.
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		in, err := os.Open(filepath.Join(src, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			// Removed by the store since the listing, as an obsolete
			// OPTIONS file is: a killed process would not have left it
			// either.
			continue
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
}

// openCopy copies the open store's directory to a fresh directory and opens
// the copy read-only. Opening replays the WAL, as a start after a kill does.
func openCopy(t *testing.T, dir string) *pebblestore.Store {
	t.Helper()
	cp := t.TempDir()
	copyDir(t, dir, cp)
	opts := pebblestore.DefaultOptions()
	opts.ReadOnly = true
	s, err := pebblestore.New(cp, opts)
	if err != nil {
		t.Fatalf("open the copy: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func openStore(t *testing.T, dir string) *pebblestore.Store {
	t.Helper()
	s, err := pebblestore.New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A write that has returned must already be in the store's files, so that a
// process killed right after it loses nothing (wasp #1046). Before the fix
// the store committed with pebble.NoSync, which leaves the record in Pebble's
// current 32 KiB WAL block in process memory until a block fills. Every
// subtest writes far less than 32 KiB, so on that code the copy misses the
// write.
func TestReturnedWriteIsInTheFile(t *testing.T) {
	t.Parallel()

	t.Run("put", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := openStore(t, dir)
		// Closed only after the copy was taken; until then the store is
		// in the state a killed process leaves behind.
		t.Cleanup(func() { _ = s.Close() })

		if err := s.Put(&walItem{id: "a", val: []byte("value-a")}); err != nil {
			t.Fatal(err)
		}

		got := &walItem{id: "a"}
		if err := openCopy(t, dir).Get(got); err != nil {
			t.Fatalf("put item in the copy: %v, want it stored", err)
		}
		if string(got.val) != "value-a" {
			t.Fatalf("put item value = %q, want %q", got.val, "value-a")
		}
	})

	t.Run("batch commit", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := openStore(t, dir)
		t.Cleanup(func() { _ = s.Close() })

		b := s.Batch(context.Background())
		for i := range 6 {
			if err := b.Put(&walItem{id: strconv.Itoa(i), val: []byte("value")}); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Commit(); err != nil {
			t.Fatal(err)
		}

		cp := openCopy(t, dir)
		for i := range 6 {
			if err := cp.Get(&walItem{id: strconv.Itoa(i)}); err != nil {
				t.Fatalf("batch item %d in the copy: %v, want it stored", i, err)
			}
		}
	})

	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		// Write the item and close the store, so the item is on disk
		// whatever the write path does.
		s := openStore(t, dir)
		if err := s.Put(&walItem{id: "d", val: []byte("value-d")}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = openStore(t, dir)
		t.Cleanup(func() { _ = s.Close() })

		if err := s.Delete(&walItem{id: "d"}); err != nil {
			t.Fatal(err)
		}

		if err := openCopy(t, dir).Get(&walItem{id: "d"}); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("deleted item in the copy: %v, want storage.ErrNotFound", err)
		}
	})
}

// strictStore gives a test a store on Pebble's in-memory file system that
// can drop everything not synced, and a function that drops it: it stops all
// syncs, closes the store (so the abandoned store cannot make anything
// durable that was not already), resets the file system to what was synced
// and opens the store again.
func strictStore(t *testing.T, memTableSize uint64) (*pebblestore.Store, func() *pebblestore.Store) {
	t.Helper()
	fs := vfs.NewStrictMem()
	// Pebble syncs the store's directory but not the one above it, so the
	// store's directory is created and synced here; otherwise the reset
	// would drop the whole store and the test would show nothing about
	// PutSync.
	if err := fs.MkdirAll("db", 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := fs.OpenDir("")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(root.Sync(), root.Close()); err != nil {
		t.Fatal(err)
	}
	open := func() *pebblestore.Store {
		t.Helper()
		opts := pebblestore.DefaultOptions()
		opts.FS = fs
		if memTableSize > 0 {
			opts.MemTableSize = memTableSize
		}
		s, err := pebblestore.New("db", opts)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		return s
	}
	s := open()
	reset := func() *pebblestore.Store {
		t.Helper()
		fs.SetIgnoreSyncs(true)
		_ = s.Close()
		fs.ResetToSyncedState()
		fs.SetIgnoreSyncs(false)
		s2 := open()
		t.Cleanup(func() { _ = s2.Close() })
		return s2
	}
	return s, reset
}

// PutSync must survive the loss of everything not synced, which a WAL write
// alone does not give: the store makes the WAL syncs no-ops, so PutSync has
// to sync the WAL itself (wasp #1046).
func TestPutSyncSurvivesResetToSyncedState(t *testing.T) {
	t.Parallel()

	s, reset := strictStore(t, 0)
	// A plain Put is handed to the operating system but not synced, so it
	// is not required to survive the reset; it is here only to show that
	// PutSync is not relying on a sync some other write made.
	if err := s.Put(&walItem{id: "plain", val: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSync(&walItem{id: "synced", val: []byte("value-s")}); err != nil {
		t.Fatal(err)
	}

	got := &walItem{id: "synced"}
	if err := reset().Get(got); err != nil {
		t.Fatalf("PutSync item after a reset to the synced state: %v, want it stored", err)
	}
	if string(got.val) != "value-s" {
		t.Fatalf("PutSync item value = %q, want %q", got.val, "value-s")
	}
}

// PutSync must also survive when the write itself makes Pebble start a new
// WAL file. Then PutSync cannot tell which file holds the record and flushes
// the memtables instead of syncing one file. A small memtable makes that
// happen within a few writes.
func TestPutSyncSurvivesANewWAL(t *testing.T) {
	t.Parallel()

	s, reset := strictStore(t, 64<<10)
	val := make([]byte, 8<<10)
	var id string
	for i := 0; id == "" && i < 1000; i++ {
		before := pebblestore.WALGeneration(s)
		item := &walItem{id: strconv.Itoa(i), val: val}
		if err := s.PutSync(item); err != nil {
			t.Fatal(err)
		}
		if pebblestore.WALGeneration(s) != before {
			id = item.id
		}
	}
	if id == "" {
		t.Fatal("no PutSync started a new WAL file in 1000 writes")
	}

	if err := reset().Get(&walItem{id: id}); err != nil {
		t.Fatalf("item whose PutSync started a new WAL file, after a reset to the synced state: %v, want it stored", err)
	}
}
