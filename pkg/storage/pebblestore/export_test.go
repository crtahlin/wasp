// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore

import "github.com/cockroachdb/pebble/vfs"

// NewWALWriteFS wraps fs as the store does, so that a test can call the
// wrapper's methods directly, including those Pebble v1.1.5 does not use.
func NewWALWriteFS(fs vfs.FS) vfs.FS { return &walWriteFS{FS: fs} }
