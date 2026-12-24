// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore

// WALGeneration returns how many WAL files the store has started, so a test
// can tell which write made Pebble start a new one. It is 0 for a store
// without the WAL wrapper.
func WALGeneration(s *Store) uint64 {
	if s.wal == nil {
		return 0
	}
	_, gen := s.wal.current()
	return gen
}
