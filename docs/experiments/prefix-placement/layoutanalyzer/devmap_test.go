// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"reflect"
	"strings"
	"testing"
)

// sampleMap is in the format fiemapdump writes. shard_000 has two extents
// that are not contiguous on the device, then a hole; shard_001 has two
// extents that are.
const sampleMap = `# fiemapdump v1: byte offsets; physical is relative to the filesystem's block device
file shard_000 size 20480
extent shard_000 0 1000000 8192 0
extent shard_000 8192 5000000 8192 1
file shard_001 size 8192
extent shard_001 4096 9004096 4096 1
extent shard_001 0 9000000 4096 0
`

func TestParseFiemap(t *testing.T) {
	t.Parallel()

	files, err := parseFiemap(strings.NewReader(sampleMap))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].size != 20480 || files[1].size != 8192 {
		t.Fatalf("files: %+v", files)
	}
	// Sorted by logical offset whatever the input order.
	if files[1].extents[0].logical != 0 || files[1].extents[1].logical != 4096 {
		t.Fatalf("shard_001 extents not sorted: %+v", files[1].extents)
	}

	for _, bad := range []string{
		"file shard_000 size\n",
		"file shard_000 size -1\n",
		"file notashard size 1\n",
		"extent shard_000 0 0 4096\n",
		"extent shard_000 0 0 0 0\n",
		"extent shard_000 x 0 4096 0\n",
		"extent shard_000 0 0 4096 nope\n",
		"blob shard_000\n",
		"extent shard_000 0 0 8192 0\nextent shard_000 4096 100000 4096 0\n",
	} {
		if _, err := parseFiemap(strings.NewReader(bad)); err == nil {
			t.Errorf("want an error for %q", bad)
		}
	}
}

func TestFiemapMap(t *testing.T) {
	t.Parallel()

	files, err := parseFiemap(strings.NewReader(sampleMap))
	if err != nil {
		t.Fatal(err)
	}
	m := fiemapMap{files: files, base: 100}

	for _, tc := range []struct {
		name     string
		shard    int
		off, n   int64
		want     []devReq
		unmapped int64
	}{
		{"inside one extent", 0, 4096, 2048, []devReq{{1_000_100 + 4096, 2048}}, 0},
		{"across two extents", 0, 4096, 8192, []devReq{{1_000_100 + 4096, 4096}, {5_000_100, 4096}}, 0},
		{"into the hole", 0, 12288, 8192, []devReq{{5_000_100 + 4096, 4096}}, 4096},
		{"wholly in the hole", 0, 16384, 4096, nil, 4096},
		{"contiguous extents merge", 1, 0, 8192, []devReq{{9_000_100, 8192}}, 0},
		{"unknown shard", 7, 0, 4096, nil, 4096},
	} {
		got, unmapped := m.mapRead(tc.shard, tc.off, tc.n, nil)
		if !reflect.DeepEqual(got, tc.want) || unmapped != tc.unmapped {
			t.Errorf("%s: got %v unmapped %d, want %v unmapped %d", tc.name, got, unmapped, tc.want, tc.unmapped)
		}
	}

	// A read does not merge into the previous read's last request even when
	// they touch: they are separate requests to the drive.
	out, _ := m.mapRead(1, 0, 4096, nil)
	out, _ = m.mapRead(1, 4096, 4096, out)
	if len(out) != 2 {
		t.Fatalf("two reads: got %v, want two requests", out)
	}
}

// TestUnwrittenExtents: an extent marked unwritten, by the word or by the
// FIEMAP_EXTENT_UNWRITTEN flag, is served without device I/O, like a hole.
func TestUnwrittenExtents(t *testing.T) {
	t.Parallel()

	const in = `file shard_000 size 16384
extent shard_000 0 1000000 4096 0
extent shard_000 4096 2000000 4096 2048 unwritten
extent shard_000 8192 3000000 4096 2048
extent shard_000 12288 4000000 4096 1
`
	files, err := parseFiemap(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	ext := files[0].extents
	if ext[0].unwritten || !ext[1].unwritten || !ext[2].unwritten || ext[3].unwritten {
		t.Fatalf("unwritten flags: %+v", ext)
	}
	got, noIO := fiemapMap{files: files}.mapRead(0, 0, 16384, nil)
	want := []devReq{{1_000_000, 4096}, {4_000_000, 4096}}
	if !reflect.DeepEqual(got, want) || noIO != 8192 {
		t.Fatalf("got %v no-I/O %d, want %v and 8192", got, noIO, want)
	}
	if _, err := parseFiemap(strings.NewReader("extent shard_000 0 0 4096 0 written\n")); err == nil {
		t.Fatal("unknown seventh field: want an error")
	}
}

func TestContiguousMap(t *testing.T) {
	t.Parallel()

	m := newContiguousMap([]int64{100, 50, 10}, 7)
	got, unmapped := m.mapRead(2, 3, 4, nil)
	if !reflect.DeepEqual(got, []devReq{{7 + 150 + 3, 4}}) || unmapped != 0 {
		t.Fatalf("got %v", got)
	}
}
