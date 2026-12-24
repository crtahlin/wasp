// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore

import (
	"strings"
	"sync"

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
// The wrapper also remembers the WAL file Pebble created last, so that
// Store.PutSync can sync it for real.
type walWriteFS struct {
	vfs.FS

	mu sync.Mutex
	// cur is the WAL file created last, unwrapped, so that its Sync is the
	// real one. gen counts the WAL files created, so that PutSync can tell
	// whether a new one was started while it wrote.
	cur vfs.File
	gen uint64
}

func isWAL(name string) bool { return strings.HasSuffix(name, ".log") }

func (fs *walWriteFS) wrap(name string, f vfs.File, created bool) vfs.File {
	if !isWAL(name) {
		return f
	}
	if created {
		fs.mu.Lock()
		fs.cur = f
		fs.gen++
		fs.mu.Unlock()
	}
	return walFile{File: f}
}

func (fs *walWriteFS) Create(name string) (vfs.File, error) {
	f, err := fs.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return fs.wrap(name, f, true), nil
}

// ReuseForWrite is how Pebble starts a new WAL in a recycled log file.
func (fs *walWriteFS) ReuseForWrite(oldname, newname string) (vfs.File, error) {
	f, err := fs.FS.ReuseForWrite(oldname, newname)
	if err != nil {
		return nil, err
	}
	return fs.wrap(newname, f, true), nil
}

func (fs *walWriteFS) OpenReadWrite(name string, opts ...vfs.OpenOption) (vfs.File, error) {
	f, err := fs.FS.OpenReadWrite(name, opts...)
	if err != nil {
		return nil, err
	}
	return fs.wrap(name, f, false), nil
}

// current returns the WAL file created last and the count of WAL files
// created so far.
func (fs *walWriteFS) current() (vfs.File, uint64) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.cur, fs.gen
}

// walFile is a WAL file whose syncs do nothing.
type walFile struct {
	vfs.File
}

func (walFile) Sync() error                { return nil }
func (walFile) SyncData() error            { return nil }
func (walFile) SyncTo(int64) (bool, error) { return false, nil }
