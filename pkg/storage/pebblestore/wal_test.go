// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
//
// The LOCK file is left out: it holds no data, the copy is opened with its
// own lock, and on Windows the open store's lock on it makes it unreadable.
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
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
	return strictStoreOn(t, memTableSize, nil)
}

// strictStoreOn is strictStore with the store's file system wrapped by wrap,
// when wrap is not nil.
func strictStoreOn(t *testing.T, memTableSize uint64, wrap func(vfs.FS) vfs.FS) (*pebblestore.Store, func() *pebblestore.Store) {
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
		if wrap != nil {
			opts.FS = wrap(fs)
		}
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

// PutSync must also survive when its writes go into WAL files that Pebble
// has since closed and replaced. A small memtable makes Pebble start a new
// WAL file every few writes.
func TestPutSyncSurvivesNewWALFiles(t *testing.T) {
	t.Parallel()

	s, reset := strictStore(t, 64<<10)
	val := make([]byte, 8<<10)
	const n = 100
	for i := range n {
		if err := s.PutSync(&walItem{id: strconv.Itoa(i), val: val}); err != nil {
			t.Fatal(err)
		}
	}

	s = reset()
	for i := range n {
		if err := s.Get(&walItem{id: strconv.Itoa(i)}); err != nil {
			t.Fatalf("PutSync item %d after a reset to the synced state: %v, want it stored", i, err)
		}
	}
}

// A power loss after Pebble started new WAL files must leave a store that
// opens, with every write that went into a WAL file Pebble has closed since.
// Pebble relies on the previous WAL file being synced when it is closed: if
// two WAL files end in a torn record, it reports the older one as corrupt and
// refuses to open. Only writes in the newest WAL file may be lost.
func TestPowerLossKeepsClosedWALFiles(t *testing.T) {
	t.Parallel()

	var cfs *countingFS
	s, reset := strictStoreOn(t, 64<<10, func(fs vfs.FS) vfs.FS {
		if cfs == nil {
			cfs = &countingFS{FS: fs}
		}
		return cfs
	})
	val := make([]byte, 8<<10)
	const n = 100
	// inClosed is the number of writes made before the newest WAL file
	// was started, so all of them went into WAL files closed since.
	inClosed := 0
	for i := range n {
		cfs.mu.Lock()
		before := len(cfs.files)
		cfs.mu.Unlock()
		if err := s.Put(&walItem{id: strconv.Itoa(i), val: val}); err != nil {
			t.Fatal(err)
		}
		cfs.mu.Lock()
		if len(cfs.files) != before {
			inClosed = i
		}
		cfs.mu.Unlock()
	}
	if inClosed == 0 {
		t.Fatal("no new WAL file was started")
	}

	// reset fails the test if the store does not open.
	s = reset()
	for i := range inClosed {
		if err := s.Get(&walItem{id: strconv.Itoa(i)}); err != nil {
			t.Fatalf("item %d of %d written before the newest WAL file, after a reset to the synced state: %v, want it stored", i, inClosed, err)
		}
	}
}

// New must not change the options it is given: a caller that opens a store
// again with the same options would otherwise wrap the file system twice.
func TestNewLeavesOptionsUnchanged(t *testing.T) {
	t.Parallel()

	opts := pebblestore.DefaultOptions()
	fs := opts.FS
	s, err := pebblestore.New(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if opts.FS != fs {
		t.Fatalf("New changed the caller's opts.FS from %T to %T", fs, opts.FS)
	}
}

// PutSync and plain writes from many goroutines at once, with WAL files
// replaced every few writes, must neither fail nor lose a write. PutSync once
// synced the WAL file itself, from outside Pebble's WAL writer, which panicked
// in Pebble's disk-health checker and could sync a file Pebble had closed.
func TestConcurrentPutSyncAndPut(t *testing.T) {
	t.Parallel()

	opts := pebblestore.DefaultOptions()
	opts.MemTableSize = 64 << 10
	s, err := pebblestore.New(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	const (
		writers = 8
		each    = 100
	)
	val := make([]byte, 8<<10)
	errC := make(chan error, writers)
	for w := range writers {
		go func() {
			for i := range each {
				item := &walItem{id: strconv.Itoa(w) + "-" + strconv.Itoa(i), val: val}
				var err error
				if i%2 == 0 {
					err = s.PutSync(item)
				} else {
					err = s.Put(item)
				}
				if err != nil {
					errC <- fmt.Errorf("writer %d, write %d: %w", w, i, err)
					return
				}
			}
			errC <- nil
		}()
	}
	for range writers {
		if err := <-errC; err != nil {
			t.Fatal(err)
		}
	}
	for w := range writers {
		for i := range each {
			if err := s.Get(&walItem{id: strconv.Itoa(w) + "-" + strconv.Itoa(i)}); err != nil {
				t.Fatalf("item %d-%d: %v", w, i, err)
			}
		}
	}
}

// countingFS counts the syncs that reach each WAL file, and how many WAL
// files were started in a recycled log file.
type countingFS struct {
	vfs.FS

	mu       sync.Mutex
	files    []*countingFile
	recycled int
}

type countingFile struct {
	vfs.File
	name   string
	syncs  atomic.Int64
	closed atomic.Bool
}

func (f *countingFile) Sync() error { f.syncs.Add(1); return f.File.Sync() }

func (f *countingFile) SyncData() error { f.syncs.Add(1); return f.File.SyncData() }

func (f *countingFile) SyncTo(n int64) (bool, error) { f.syncs.Add(1); return f.File.SyncTo(n) }

func (f *countingFile) Close() error { f.closed.Store(true); return f.File.Close() }

func (fs *countingFS) track(name string, f vfs.File, recycled bool) vfs.File {
	if !strings.HasSuffix(name, ".log") {
		return f
	}
	cf := &countingFile{File: f, name: name}
	fs.mu.Lock()
	fs.files = append(fs.files, cf)
	if recycled {
		fs.recycled++
	}
	fs.mu.Unlock()
	return cf
}

func (fs *countingFS) Create(name string) (vfs.File, error) {
	f, err := fs.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return fs.track(name, f, false), nil
}

func (fs *countingFS) ReuseForWrite(oldname, newname string) (vfs.File, error) {
	f, err := fs.FS.ReuseForWrite(oldname, newname)
	if err != nil {
		return nil, err
	}
	return fs.track(newname, f, true), nil
}

func (fs *countingFS) OpenReadWrite(name string, opts ...vfs.OpenOption) (vfs.File, error) {
	f, err := fs.FS.OpenReadWrite(name, opts...)
	if err != nil {
		return nil, err
	}
	return fs.track(name, f, false), nil
}

// The wrapper itself, method by method, including the methods Pebble v1.1.5
// does not call on a WAL file (Sync, SyncTo, OpenReadWrite): with no PutSync
// in progress a WAL file's syncs do nothing, closing it syncs it once, and
// other files are not touched.
func TestWALWriteFSMethods(t *testing.T) {
	t.Parallel()

	cfs := &countingFS{FS: vfs.NewMem()}
	fs := pebblestore.NewWALWriteFS(cfs)

	created, err := fs.Create("a.log")
	if err != nil {
		t.Fatal(err)
	}
	opened, err := fs.OpenReadWrite("b.log")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []vfs.File{created, opened} {
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := f.SyncData(); err != nil {
			t.Fatal(err)
		}
		if _, err := f.SyncTo(0); err != nil {
			t.Fatal(err)
		}
	}
	cfs.mu.Lock()
	files := append([]*countingFile(nil), cfs.files...)
	cfs.mu.Unlock()
	if len(files) != 2 {
		t.Fatalf("%d WAL files reached the file system below, want 2", len(files))
	}
	for _, f := range files {
		if n := f.syncs.Load(); n != 0 {
			t.Errorf("%s: %d syncs reached the file system with no PutSync in progress, want 0", f.name, n)
		}
	}

	if err := errors.Join(created.Close(), opened.Close()); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if n := f.syncs.Load(); n != 1 {
			t.Errorf("%s: %d syncs after close, want 1", f.name, n)
		}
	}
}

// Plain writes must not sync a WAL file, also when the WAL is in a recycled
// log file; the only sync a WAL file gets is the one when it is closed. A
// PutSync must sync it.
func TestNoWALSyncPerWrite(t *testing.T) {
	t.Parallel()

	cfs := &countingFS{FS: vfs.Default}
	opts := pebblestore.DefaultOptions()
	opts.FS = cfs
	opts.MemTableSize = 64 << 10
	s, err := pebblestore.New(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	val := make([]byte, 8<<10)
	for i := 0; i < 2000; i++ {
		id := strconv.Itoa(i)
		var err error
		switch i % 3 {
		case 0:
			err = s.Put(&walItem{id: id, val: val})
		case 1:
			b := s.Batch(context.Background())
			if err = b.Put(&walItem{id: id, val: val}); err == nil {
				err = b.Commit()
			}
		case 2:
			err = s.Delete(&walItem{id: strconv.Itoa(i - 2)})
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	cfs.mu.Lock()
	files := append([]*countingFile(nil), cfs.files...)
	recycled := cfs.recycled
	cfs.mu.Unlock()
	if recycled == 0 {
		t.Fatal("no WAL file was started in a recycled log file; the test does not cover that path")
	}
	var open *countingFile
	for _, f := range files {
		n := f.syncs.Load()
		if f.closed.Load() {
			if n > 1 {
				t.Errorf("closed WAL file %s was synced %d times, want at most once, at close", f.name, n)
			}
			continue
		}
		if n != 0 {
			t.Errorf("open WAL file %s was synced %d times by plain writes, want 0", f.name, n)
		}
		open = f
	}
	if open == nil {
		t.Fatal("no open WAL file")
	}

	if err := s.PutSync(&walItem{id: "synced", val: []byte("s")}); err != nil {
		t.Fatal(err)
	}
	cfs.mu.Lock()
	files = append([]*countingFile(nil), cfs.files...)
	cfs.mu.Unlock()
	var synced bool
	for _, f := range files {
		if !f.closed.Load() && f.syncs.Load() > 0 {
			synced = true
		}
	}
	if !synced {
		t.Fatal("PutSync did not sync the open WAL file")
	}
}
