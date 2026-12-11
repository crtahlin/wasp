// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The scenarios use symbolic links, which need extra privileges on Windows.
// The check itself is the same code on every system; only the device reader
// differs, and these tests replace it.

//go:build unix

package storer_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	chunktesting "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// fakeDevices is the device seam of the start-up check: it gives every path
// under a "mounted" prefix that mount's device number and every other path
// the index device, so tests can simulate separate drives, a missing drive
// and renumbering without real mounts. Like the real reader it follows
// symbolic links and fails on a path that does not exist.
type fakeDevices struct {
	mu     sync.Mutex
	mounts map[string]uint64
	index  uint64
}

func newFakeDevices() *fakeDevices {
	return &fakeDevices{mounts: make(map[string]uint64), index: 1}
}

// mount makes every path under dir report dev. It returns the key unmount
// takes.
func (d *fakeDevices) mount(t *testing.T, dir string, dev uint64) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mounts[resolved] = dev
	return resolved
}

func (d *fakeDevices) unmount(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.mounts, key)
}

func (d *fakeDevices) renumber(index uint64, key string, dev uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.index = index
	d.mounts[key] = dev
}

func (d *fakeDevices) deviceOf(p string) (uint64, error) {
	if _, err := os.Stat(p); err != nil {
		return 0, err
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for prefix, dev := range d.mounts {
		if resolved == prefix || strings.HasPrefix(resolved, prefix+string(filepath.Separator)) {
			return dev, nil
		}
	}
	return d.index, nil
}

type openConfig struct {
	nodeStart  bool
	removeTemp bool
	prefix     bool
	hook       func(name, step string) error
	logger     log.Logger
}

func checkOptions(t *testing.T, d *fakeDevices, c openConfig) *storer.Options {
	t.Helper()
	opts := dbTestOps(swarm.RandAddress(t), 0, nil, nil, time.Minute)
	opts.NodeStart = c.nodeStart
	opts.RemoveRecordTempFiles = c.removeTemp
	opts.Logger = log.Noop
	if c.logger != nil {
		opts.Logger = c.logger
	}
	storer.SetPrefixRequested(opts, c.prefix)
	if d != nil {
		storer.SetStorageCheckSeams(opts, d.deviceOf, c.hook)
	}
	return opts
}

func openWith(t *testing.T, base string, d *fakeDevices, c openConfig) (*storer.DB, error) {
	t.Helper()
	return storer.New(context.Background(), base, checkOptions(t, d, c))
}

func mustOpen(t *testing.T, base string, d *fakeDevices, c openConfig) *storer.DB {
	t.Helper()
	db, err := openWith(t, base, d, c)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return db
}

func mustClose(t *testing.T, db *storer.DB) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func putChunks(t *testing.T, db *storer.DB, n int) []swarm.Chunk {
	t.Helper()
	chunks := chunktesting.GenerateTestRandomChunks(n)
	for _, ch := range chunks {
		if err := db.Cache().Put(context.Background(), ch); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	return chunks
}

func assertReadable(t *testing.T, db *storer.DB, chunks []swarm.Chunk) {
	t.Helper()
	for _, ch := range chunks {
		got, err := db.Lookup().Get(context.Background(), ch.Address())
		if err != nil {
			t.Fatalf("get %s: %v", ch.Address(), err)
		}
		if !bytes.Equal(got.Data(), ch.Data()) {
			t.Fatalf("chunk %s: data differs", ch.Address())
		}
	}
}

func assertRefused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("the store opened, want a refusal")
	}
	if !errors.Is(err, storer.ErrChunkStoreRefused) {
		t.Fatalf("error %v is not ErrChunkStoreRefused", err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err, want)
	}
}

func recordPath(base, name string) string {
	return filepath.Join(base, "indexstore", name)
}

func exists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	if err == nil {
		return true
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return false
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// linkedLayout is the recommended layout: base/sharky is a symbolic link
// into a subdirectory of a drive mounted elsewhere. It returns the store's
// base path, the drive's mount root and the link target.
func linkedLayout(t *testing.T) (base, drive, target string) {
	t.Helper()
	base = t.TempDir()
	drive = t.TempDir()
	target = filepath.Join(drive, "bee-sharky")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, "sharky")); err != nil {
		t.Fatal(err)
	}
	return base, drive, target
}

const splitMessage = "the index records that it was on a separate device"

// TestStorageCheckDefaultUnchanged is rule 8: a node whose stores were never
// split, opened with the real device reader, gets no record file and opens
// and reopens as before.
func TestStorageCheckDefaultUnchanged(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	db := mustOpen(t, base, nil, openConfig{nodeStart: true})
	chunks := putChunks(t, db, 10)
	mustClose(t, db)

	db = mustOpen(t, base, nil, openConfig{nodeStart: true})
	assertReadable(t, db, chunks)
	mustClose(t, db)

	for _, name := range []string{
		storer.SplitRecordName, storer.ModeRecordName,
		storer.SplitRecordName + storer.RecordTempSuffix,
	} {
		if exists(t, recordPath(base, name)) {
			t.Fatalf("%s was written on a store that was never split", name)
		}
	}
}

// TestIndexDirHasDataIgnoresRecords: the record files must not make an empty
// index look like a goleveldb store with data, which would bind it to
// goleveldb instead of the default engine.
func TestIndexDirHasDataIgnoresRecords(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{
		".storage-engine",
		storer.SplitRecordName, storer.SplitRecordName + storer.RecordTempSuffix,
		storer.ModeRecordName, storer.ModeRecordName + storer.RecordTempSuffix,
	} {
		writeFile(t, filepath.Join(dir, name), "version=1\n")
	}
	if storer.IndexDirHasData(dir) {
		t.Fatal("marker and record files counted as store data")
	}
	writeFile(t, filepath.Join(dir, "CURRENT"), "x")
	if !storer.IndexDirHasData(dir) {
		t.Fatal("a store file was not counted as data")
	}
}

// TestSplitStoreWithLink covers the recommended layout end to end: the
// record is written at the first split start, a start with the drive
// missing is refused and writes nothing, the drive mounted late makes the
// next start pass with the data intact, and renumbered devices do not
// cause a false refusal.
func TestSplitStoreWithLink(t *testing.T) {
	t.Parallel()

	base, drive, target := linkedLayout(t)
	d := newFakeDevices()
	key := d.mount(t, drive, 2)

	db := mustOpen(t, base, d, openConfig{nodeStart: true})
	chunks := putChunks(t, db, 20)
	mustClose(t, db)

	record, err := os.ReadFile(recordPath(base, storer.SplitRecordName))
	if err != nil {
		t.Fatalf("no split record after the first split start: %v", err)
	}
	if string(record) != "version=1\nindex_dev=1\nsharky_dev=2\n" {
		t.Fatalf("split record = %q", record)
	}

	t.Run("drive missing", func(t *testing.T) {
		away := target + ".away"
		if err := os.Rename(target, away); err != nil {
			t.Fatal(err)
		}
		d.unmount(key)

		_, err := openWith(t, base, d, openConfig{nodeStart: true})
		assertRefused(t, err, splitMessage)
		if exists(t, target) {
			t.Fatal("a refused start created the link target")
		}
		if fi, err := os.Lstat(filepath.Join(base, "sharky")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("the sharky link was replaced: %v", err)
		}

		// Late mount: the drive comes back and the next start passes.
		if err := os.Rename(away, target); err != nil {
			t.Fatal(err)
		}
		key = d.mount(t, drive, 2)
		db := mustOpen(t, base, d, openConfig{nodeStart: true})
		assertReadable(t, db, chunks)
		mustClose(t, db)
	})

	t.Run("renumbered devices", func(t *testing.T) {
		d.renumber(7, key, 9)
		db := mustOpen(t, base, d, openConfig{nodeStart: true})
		assertReadable(t, db, chunks)
		mustClose(t, db)
		// The stored numbers are kept for diagnostics, not rewritten.
		record, err := os.ReadFile(recordPath(base, storer.SplitRecordName))
		if err != nil || string(record) != "version=1\nindex_dev=1\nsharky_dev=2\n" {
			t.Fatalf("split record changed: %q, %v", record, err)
		}
	})
}

// TestSplitStoreWithDirectMount: the drive mounted at the sharky directory
// itself. Without the drive the mount point is an empty directory on the
// index device; the start is refused by rule 1 and leaves it empty.
func TestSplitStoreWithDirectMount(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sharkyDir := filepath.Join(base, "sharky")
	if err := os.Mkdir(sharkyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := newFakeDevices()
	key := d.mount(t, sharkyDir, 2)

	db := mustOpen(t, base, d, openConfig{nodeStart: true})
	chunks := putChunks(t, db, 20)
	mustClose(t, db)
	if !exists(t, recordPath(base, storer.SplitRecordName)) {
		t.Fatal("no split record after the first split start")
	}

	// Unmount: the drive's files go elsewhere and an empty mount point is
	// left on the index device.
	hidden := filepath.Join(t.TempDir(), "drive")
	if err := os.Rename(sharkyDir, hidden); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sharkyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	d.unmount(key)

	_, err := openWith(t, base, d, openConfig{nodeStart: true})
	assertRefused(t, err, splitMessage)
	entries, err := os.ReadDir(sharkyDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a refused start wrote %d entries into the bare mount point", len(entries))
	}

	// Mounted again: the start passes.
	if err := os.Remove(sharkyDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(hidden, sharkyDir); err != nil {
		t.Fatal(err)
	}
	d.mount(t, sharkyDir, 2)
	db = mustOpen(t, base, d, openConfig{nodeStart: true})
	assertReadable(t, db, chunks)
	mustClose(t, db)
}

// TestSplitStoreReplacedDrive: a replacement drive holding a copy of every
// shard file passes; an empty replacement is refused by rule 2 and gets no
// files.
func TestSplitStoreReplacedDrive(t *testing.T) {
	t.Parallel()

	base, drive, target := linkedLayout(t)
	d := newFakeDevices()
	d.mount(t, drive, 2)
	db := mustOpen(t, base, d, openConfig{nodeStart: true})
	chunks := putChunks(t, db, 20)
	mustClose(t, db)

	link := filepath.Join(base, "sharky")
	relink := func(to string) {
		t.Helper()
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("empty replacement", func(t *testing.T) {
		newDrive := t.TempDir()
		newTarget := filepath.Join(newDrive, "bee-sharky")
		if err := os.Mkdir(newTarget, 0o700); err != nil {
			t.Fatal(err)
		}
		d.mount(t, newDrive, 5)
		relink(newTarget)

		_, err := openWith(t, base, d, openConfig{nodeStart: true})
		assertRefused(t, err, splitMessage)
		entries, err := os.ReadDir(newTarget)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("a refused start wrote %d entries onto the replacement drive", len(entries))
		}
	})

	t.Run("replacement with all shards", func(t *testing.T) {
		newDrive := t.TempDir()
		newTarget := filepath.Join(newDrive, "bee-sharky")
		copyDir(t, target, newTarget)
		d.mount(t, newDrive, 6)
		relink(newTarget)

		db := mustOpen(t, base, d, openConfig{nodeStart: true})
		assertReadable(t, db, chunks)
		mustClose(t, db)
	})
}

// TestSplitStoreConsolidation: moving the chunk store back onto the index
// device is refused while the split record exists (also the case of a
// consolidation under an older binary followed by an upgrade), and passes
// once the record is deleted, after which no record is written again.
func TestSplitStoreConsolidation(t *testing.T) {
	t.Parallel()

	base, drive, target := linkedLayout(t)
	d := newFakeDevices()
	d.mount(t, drive, 2)
	db := mustOpen(t, base, d, openConfig{nodeStart: true})
	chunks := putChunks(t, db, 20)
	mustClose(t, db)

	link := filepath.Join(base, "sharky")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	copyDir(t, target, link)

	_, err := openWith(t, base, d, openConfig{nodeStart: true})
	assertRefused(t, err, splitMessage)

	if err := os.Remove(recordPath(base, storer.SplitRecordName)); err != nil {
		t.Fatal(err)
	}
	db = mustOpen(t, base, d, openConfig{nodeStart: true})
	assertReadable(t, db, chunks)
	mustClose(t, db)
	if exists(t, recordPath(base, storer.SplitRecordName)) {
		t.Fatal("a split record was written for stores on one device")
	}
}

// TestModeRecord covers the refusals that a mode record brings, as far as
// they apply without the prefix allocator: the record is written by the
// tests here, as #894 will write it at prefix-store creation.
func TestModeRecord(t *testing.T) {
	t.Parallel()

	modeRecord := func(mode string) string { return "version=1\nmode=" + mode + "\n" }
	layout := func(mode string) string { return "version=1\nmode=" + mode + "\n" }

	// storeWithData opens a store on one device, puts chunks and closes it.
	storeWithData := func(t *testing.T) (string, []swarm.Chunk) {
		t.Helper()
		base := t.TempDir()
		db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true})
		chunks := putChunks(t, db, 10)
		mustClose(t, db)
		return base, chunks
	}

	t.Run("prefix store with the sharky directory missing", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		if err := os.Mkdir(filepath.Join(base, "indexstore"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("prefix"))
		_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertRefused(t, err, "the index records a prefix store")
		if exists(t, filepath.Join(base, "sharky")) {
			t.Fatal("a refused start created the sharky directory")
		}
	})

	t.Run("prefix store with data and no layout", func(t *testing.T) {
		t.Parallel()
		base, _ := storeWithData(t)
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("prefix"))
		_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertRefused(t, err, "the layout file is missing")
	})

	t.Run("empty prefix store that lost its layout passes", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		sharkyDir := filepath.Join(base, "sharky")
		if err := os.MkdirAll(filepath.Join(base, "indexstore"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(sharkyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < storer.SharkyShardLimit(); i++ {
			writeFile(t, filepath.Join(sharkyDir, fmt.Sprintf("shard_%03d", i)), "")
		}
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("prefix"))
		db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true})
		mustClose(t, db)
	})

	t.Run("mode record and layout disagree", func(t *testing.T) {
		t.Parallel()
		base, _ := storeWithData(t)
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("prefix"))
		writeFile(t, filepath.Join(base, "sharky", storer.LayoutFileName), layout("arrival"))
		_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertRefused(t, err, "disagree")
	})

	t.Run("mode record and layout agree", func(t *testing.T) {
		t.Parallel()
		base, chunks := storeWithData(t)
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("prefix"))
		writeFile(t, filepath.Join(base, "sharky", storer.LayoutFileName), layout("prefix"))
		db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertReadable(t, db, chunks)
		mustClose(t, db)
	})

	t.Run("arrival mode record without a layout", func(t *testing.T) {
		t.Parallel()
		base, chunks := storeWithData(t)
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("arrival"))
		db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertReadable(t, db, chunks)
		mustClose(t, db)
	})

	t.Run("prefix store on one device with an incomplete sharky directory", func(t *testing.T) {
		t.Parallel()
		base, _ := storeWithData(t)
		writeFile(t, recordPath(base, storer.ModeRecordName), modeRecord("prefix"))
		if err := os.Remove(filepath.Join(base, "sharky", "shard_000")); err != nil {
			t.Fatal(err)
		}
		_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertRefused(t, err, "the index records a prefix store")
		if exists(t, filepath.Join(base, "sharky", "shard_000")) {
			t.Fatal("a refused start recreated the missing shard file")
		}
	})
}

// TestUnreadableRecords: a zero-length or unparsable record refuses with a
// message naming the file.
func TestUnreadableRecords(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, file, content string
	}{
		{"empty split record", storer.SplitRecordName, ""},
		{"split record without device numbers", storer.SplitRecordName, "version=1\n"},
		{"split record with no version line", storer.SplitRecordName, "index_dev=1\nsharky_dev=2\n"},
		{"split record of an unknown version", storer.SplitRecordName, "version=2\nindex_dev=1\nsharky_dev=2\n"},
		{"empty mode record", storer.ModeRecordName, ""},
		{"mode record with an unknown mode", storer.ModeRecordName, "version=1\nmode=sorted\n"},
		{"mode record that is not key=value", storer.ModeRecordName, "version=1\nprefix\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true})
			mustClose(t, db)
			writeFile(t, recordPath(base, tc.file), tc.content)
			_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true})
			assertRefused(t, err, tc.file)
		})
	}
}

// syncBuffer is a log sink safe for the storer's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestStaleChunkStore: no record, an empty index and shard files with
// content, as after a nuke that did not empty a link target. Arrival mode
// warns and opens (rule 8); prefix mode or a layout file refuses.
func TestStaleChunkStore(t *testing.T) {
	t.Parallel()

	staleBase := func(t *testing.T) string {
		t.Helper()
		base := t.TempDir()
		sharkyDir := filepath.Join(base, "sharky")
		if err := os.Mkdir(sharkyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(sharkyDir, "shard_000"), strings.Repeat("x", 4104))
		return base
	}

	t.Run("arrival mode warns", func(t *testing.T) {
		t.Parallel()
		base := staleBase(t)
		sink := new(syncBuffer)
		logger := log.NewLogger(t.Name(), log.WithSink(sink), log.WithVerbosity(log.VerbosityInfo))
		db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true, logger: logger})
		mustClose(t, db)
		if !strings.Contains(sink.String(), "the index is empty but the chunk store holds shard files") {
			t.Fatalf("no stale-store warning in the log: %s", sink.String())
		}
	})

	t.Run("prefix mode refuses", func(t *testing.T) {
		t.Parallel()
		base := staleBase(t)
		_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true, prefix: true})
		assertRefused(t, err, "-mindepth 1 -delete")
	})

	t.Run("a layout file refuses", func(t *testing.T) {
		t.Parallel()
		base := staleBase(t)
		writeFile(t, filepath.Join(base, "sharky", storer.LayoutFileName), "version=1\nmode=prefix\n")
		_, err := openWith(t, base, newFakeDevices(), openConfig{nodeStart: true})
		assertRefused(t, err, "holds shard files from an earlier store")
	})

	t.Run("the message names the resolved link target", func(t *testing.T) {
		t.Parallel()
		base, _, target := linkedLayout(t)
		writeFile(t, filepath.Join(target, "shard_000"), strings.Repeat("x", 4104))
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			t.Fatal(err)
		}
		// One device, so no split record is involved.
		_, err = openWith(t, base, newFakeDevices(), openConfig{nodeStart: true, prefix: true})
		assertRefused(t, err, "find "+resolved+" -mindepth 1 -delete")
	})
}

var errCrash = errors.New("simulated crash")

func crashAt(step string) func(name, s string) error {
	return func(name, s string) error {
		if name == storer.SplitRecordName && s == step {
			return errCrash
		}
		return nil
	}
}

// TestSplitRecordCrashPoints: a crash between the write steps leaves either
// no record and a temporary file, which the next node start deletes before
// writing the record again, or the whole record.
func TestSplitRecordCrashPoints(t *testing.T) {
	t.Parallel()

	t.Run("temporary file written, rename not done", func(t *testing.T) {
		t.Parallel()
		base, drive, _ := linkedLayout(t)
		d := newFakeDevices()
		d.mount(t, drive, 2)

		_, err := openWith(t, base, d, openConfig{nodeStart: true, hook: crashAt("synced")})
		if !errors.Is(err, errCrash) {
			t.Fatalf("got %v, want the simulated crash", err)
		}
		if errors.Is(err, storer.ErrChunkStoreRefused) {
			t.Fatal("a write failure is not a refusal of the store")
		}
		if exists(t, recordPath(base, storer.SplitRecordName)) {
			t.Fatal("the record exists although the rename was not done")
		}
		if !exists(t, recordPath(base, storer.SplitRecordName+storer.RecordTempSuffix)) {
			t.Fatal("the temporary file is missing")
		}

		// The index store was closed on that error path: a second open
		// would otherwise fail on the store's lock.
		db := mustOpen(t, base, d, openConfig{nodeStart: true})
		mustClose(t, db)
		if exists(t, recordPath(base, storer.SplitRecordName+storer.RecordTempSuffix)) {
			t.Fatal("the next node start left the temporary file")
		}
		if !exists(t, recordPath(base, storer.SplitRecordName)) {
			t.Fatal("the next node start did not write the record")
		}
	})

	t.Run("renamed, directory not synced", func(t *testing.T) {
		t.Parallel()
		base, drive, target := linkedLayout(t)
		d := newFakeDevices()
		key := d.mount(t, drive, 2)

		_, err := openWith(t, base, d, openConfig{nodeStart: true, hook: crashAt("renamed")})
		if !errors.Is(err, errCrash) {
			t.Fatalf("got %v, want the simulated crash", err)
		}
		if !exists(t, recordPath(base, storer.SplitRecordName)) {
			t.Fatal("the record is missing after the rename")
		}
		// The record protects at once.
		if err := os.Rename(target, target+".away"); err != nil {
			t.Fatal(err)
		}
		d.unmount(key)
		_, err = openWith(t, base, d, openConfig{nodeStart: true})
		assertRefused(t, err, splitMessage)
	})
}

// TestLeftoverTempFiles: a node start or an import deletes the temporary
// file of an unfinished record write; the other tools leave it, which is
// harmless because nothing reads it.
func TestLeftoverTempFiles(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		cfg     openConfig
		removed bool
	}{
		{"node start", openConfig{nodeStart: true}, true},
		{"import", openConfig{removeTemp: true}, true},
		{"other tool", openConfig{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			db := mustOpen(t, base, newFakeDevices(), openConfig{nodeStart: true})
			mustClose(t, db)
			temps := []string{
				recordPath(base, storer.SplitRecordName+storer.RecordTempSuffix),
				recordPath(base, storer.ModeRecordName+storer.RecordTempSuffix),
				filepath.Join(base, "sharky", storer.LayoutFileName+storer.RecordTempSuffix),
			}
			for _, p := range temps {
				writeFile(t, p, "version=1\n")
			}

			db = mustOpen(t, base, newFakeDevices(), tc.cfg)
			mustClose(t, db)
			for _, p := range temps {
				if got := exists(t, p); got == tc.removed {
					t.Fatalf("%s: exists=%v, want removed=%v", filepath.Base(p), got, tc.removed)
				}
			}
			if exists(t, recordPath(base, storer.SplitRecordName)) {
				t.Fatal("a temporary file was taken for a record")
			}
		})
	}
}

// TestSplitRecordWriteFailure: a tool warns and continues without the
// record; a node start refuses.
func TestSplitRecordWriteFailure(t *testing.T) {
	t.Parallel()

	writeFails := func(name, step string) error { return errors.New("disk full") }

	t.Run("tool continues", func(t *testing.T) {
		t.Parallel()
		base, drive, _ := linkedLayout(t)
		d := newFakeDevices()
		d.mount(t, drive, 2)
		sink := new(syncBuffer)
		logger := log.NewLogger(t.Name(), log.WithSink(sink), log.WithVerbosity(log.VerbosityInfo))
		db := mustOpen(t, base, d, openConfig{hook: writeFails, logger: logger})
		mustClose(t, db)
		if exists(t, recordPath(base, storer.SplitRecordName)) {
			t.Fatal("record written although the write failed")
		}
		if !strings.Contains(sink.String(), "cannot be written; continuing without it") {
			t.Fatalf("no warning in the log: %s", sink.String())
		}
	})

	t.Run("node start refuses", func(t *testing.T) {
		t.Parallel()
		base, drive, _ := linkedLayout(t)
		d := newFakeDevices()
		d.mount(t, drive, 2)
		_, err := openWith(t, base, d, openConfig{nodeStart: true, hook: writeFails})
		if err == nil || !strings.Contains(err.Error(), "split record indexstore/.storage-split cannot be written") {
			t.Fatalf("got %v, want a refused start naming the split record", err)
		}
	})
}

// TestToolsRunTheCheck: the bee db paths that open sharky themselves run the
// same check. With the drive missing they refuse and create nothing; on a
// node that was split before the upgrade, the first tool run writes the
// split record.
func TestToolsRunTheCheck(t *testing.T) {
	t.Parallel()

	tools := []struct {
		name string
		run  func(t *testing.T, base string, opts *storer.Options) error
	}{
		{"validate", func(t *testing.T, base string, opts *storer.Options) error {
			t.Helper()
			return storer.ValidateRetrievalIndex(context.Background(), base, opts)
		}},
		{"validate reserve", func(t *testing.T, base string, opts *storer.Options) error {
			t.Helper()
			return storer.ValidateReserve(context.Background(), base, opts)
		}},
		{"validate-pin", func(t *testing.T, base string, opts *storer.Options) error {
			t.Helper()
			return storer.ValidatePinCollectionChunks(context.Background(), base, swarm.RandAddress(t).String(), t.TempDir(), opts)
		}},
		{"compact", func(t *testing.T, base string, opts *storer.Options) error {
			t.Helper()
			return storer.Compact(context.Background(), base, opts, false)
		}},
	}

	for _, tool := range tools {
		t.Run(tool.name+" refuses with the drive missing", func(t *testing.T) {
			t.Parallel()
			base, drive, target := linkedLayout(t)
			d := newFakeDevices()
			key := d.mount(t, drive, 2)
			db := mustOpen(t, base, d, openConfig{nodeStart: true})
			putChunks(t, db, 5)
			mustClose(t, db)

			if err := os.Rename(target, target+".away"); err != nil {
				t.Fatal(err)
			}
			d.unmount(key)
			err := tool.run(t, base, checkOptions(t, d, openConfig{}))
			assertRefused(t, err, splitMessage)
			if exists(t, target) {
				t.Fatal("the tool created the link target")
			}
		})
	}

	t.Run("validate writes the split record of a node split before the upgrade", func(t *testing.T) {
		t.Parallel()
		base, drive, _ := linkedLayout(t)
		d := newFakeDevices()
		// The first start sees one device, as a build without the check
		// would have recorded nothing.
		db := mustOpen(t, base, d, openConfig{nodeStart: true})
		putChunks(t, db, 5)
		mustClose(t, db)
		if exists(t, recordPath(base, storer.SplitRecordName)) {
			t.Fatal("record written while the stores were on one device")
		}

		d.mount(t, drive, 2)
		if err := storer.ValidateRetrievalIndex(context.Background(), base, checkOptions(t, d, openConfig{})); err != nil {
			t.Fatal(err)
		}
		if !exists(t, recordPath(base, storer.SplitRecordName)) {
			t.Fatal("the tool did not write the split record")
		}
	})
}

// copyDir copies the regular files of src into a new directory dst.
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		in, err := os.Open(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(filepath.Join(dst, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, in); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(in.Close(), out.Close()); err != nil {
			t.Fatal(err)
		}
	}
}
