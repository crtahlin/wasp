// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// TestFiemap maps a freshly written file. Filesystems without FIEMAP support
// (tmpfs, some overlay filesystems) skip the test.
func TestFiemap(t *testing.T) {
	t.Parallel()

	p := filepath.Join(t.TempDir(), "shard_000")
	const size = 1 << 20
	if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	extents, err := fiemap(f)
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTTY) {
		t.Skipf("filesystem does not support FIEMAP: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(extents) == 0 {
		t.Skip("no extents reported (filesystem keeps small files inline)")
	}
	var covered uint64
	for i, e := range extents {
		if i == 0 && e.logical != 0 {
			t.Fatalf("first extent starts at %d", e.logical)
		}
		covered += e.length
	}
	if covered < size {
		t.Fatalf("extents cover %d bytes of %d", covered, size)
	}
	if extents[len(extents)-1].flags&fiemapExtentLast == 0 {
		t.Fatal("last extent lacks the LAST flag")
	}
}
