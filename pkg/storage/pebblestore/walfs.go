// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore

import (
	"strings"
	"sync/atomic"

	"github.com/cockroachdb/pebble/vfs"
)

// walWriteFS makes Sync, SyncData and SyncTo no-ops for the WAL files (names
// ending in .log) of the file system it wraps, and passes every other call
// and every other file through unchanged (wasp #1046).
//
// The store commits with pebble.Sync. Pebble then writes the record to the
// WAL file with a write call and asks for a sync, which this wrapper drops.
// So a commit returns once the record is with the operating system: it
// survives a killed process, as a goleveldb write does, but not a power
// loss, and it costs no fsync. Pebble's syncs of its table files, its
// MANIFEST and its directories still reach the disk.
//
// Two exceptions keep the guarantees Pebble relies on:
//
//   - While syncWanted is above zero, WAL syncs reach the disk. PutSync
//     raises it around its write, so the sync Pebble's WAL writer makes for
//     that write is a real one. The sync is still made by Pebble's own
//     writer goroutine, the only one that touches the file.
//   - Closing a WAL file syncs it first. Pebble closes the previous WAL when
//     it starts a new one and relies on that close having synced it: after
//     a power loss only the newest WAL may end in a torn record, or the
//     store refuses to open. That is one fsync per WAL file, not per write.
type walWriteFS struct {
	vfs.FS

	// syncWanted counts the PutSync calls in progress.
	syncWanted atomic.Int64
}

func isWAL(name string) bool { return strings.HasSuffix(name, ".log") }

func (fs *walWriteFS) wrap(name string, f vfs.File) vfs.File {
	if !isWAL(name) {
		return f
	}
	return &walFile{File: f, fs: fs}
}

func (fs *walWriteFS) Create(name string) (vfs.File, error) {
	f, err := fs.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return fs.wrap(name, f), nil
}

// ReuseForWrite is how Pebble starts a new WAL in a recycled log file.
func (fs *walWriteFS) ReuseForWrite(oldname, newname string) (vfs.File, error) {
	f, err := fs.FS.ReuseForWrite(oldname, newname)
	if err != nil {
		return nil, err
	}
	return fs.wrap(newname, f), nil
}

// OpenReadWrite is not used for WAL files by Pebble v1.1.5, which creates
// them with Create or ReuseForWrite. It is wrapped all the same, so that a
// later Pebble that opens a WAL this way does not bring back a sync per
// commit.
func (fs *walWriteFS) OpenReadWrite(name string, opts ...vfs.OpenOption) (vfs.File, error) {
	f, err := fs.FS.OpenReadWrite(name, opts...)
	if err != nil {
		return nil, err
	}
	return fs.wrap(name, f), nil
}

// walFile is a WAL file whose syncs do nothing unless a PutSync is in
// progress, and which is synced when it is closed.
type walFile struct {
	vfs.File
	fs *walWriteFS
}

func (f *walFile) Sync() error {
	if f.fs.syncWanted.Load() > 0 {
		return f.File.Sync()
	}
	return nil
}

func (f *walFile) SyncData() error {
	if f.fs.syncWanted.Load() > 0 {
		return f.File.SyncData()
	}
	return nil
}

func (f *walFile) SyncTo(length int64) (bool, error) {
	if f.fs.syncWanted.Load() > 0 {
		return f.File.SyncTo(length)
	}
	return false, nil
}

func (f *walFile) Close() error {
	serr := f.File.Sync()
	cerr := f.File.Close()
	if serr != nil {
		return serr
	}
	return cerr
}
