// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// The mapping file format, written by the fiemapdump helper:
//
//	# any comment
//	file shard_000 size <bytes>
//	extent shard_000 <logical> <physical> <length> <flags> [unwritten]
//
// All numbers are decimal bytes. logical is the offset in the file, physical
// the offset on the block device that holds the filesystem, as FIEMAP reports
// them. flags is FIEMAP's fe_flags, in decimal. The optional word unwritten
// marks an extent that is allocated but was never written
// (FIEMAP_EXTENT_UNWRITTEN, 0x800 in flags); the kernel reads it as zeros
// without device I/O, as it does a hole.

// fiemapExtentUnwritten is FIEMAP_EXTENT_UNWRITTEN from linux/fiemap.h.
const fiemapExtentUnwritten = 0x800

// fileExtent is one mapped run of a file.
type fileExtent struct {
	logical, physical, length int64
	unwritten                 bool
}

// fileMap is the physical layout of one shard file.
type fileMap struct {
	size    int64
	extents []fileExtent // sorted by logical offset
}

// parseShardName returns the shard number of a sharky shard file name.
func parseShardName(name string) (int, error) {
	s, ok := strings.CutPrefix(name, "shard_")
	if !ok {
		return 0, fmt.Errorf("not a shard file name: %q", name)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 255 {
		return 0, fmt.Errorf("not a shard file name: %q", name)
	}
	return n, nil
}

// parseFiemap reads a mapping file.
func parseFiemap(r io.Reader) (map[int]*fileMap, error) {
	files := map[int]*fileMap{}
	get := func(name string) (*fileMap, error) {
		n, err := parseShardName(name)
		if err != nil {
			return nil, err
		}
		f, ok := files[n]
		if !ok {
			f = &fileMap{}
			files[n] = f
		}
		return f, nil
	}
	sc := bufio.NewScanner(r)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		switch fields[0] {
		case "file":
			if len(fields) != 4 || fields[2] != "size" {
				return nil, fmt.Errorf("line %d: want \"file <name> size <bytes>\"", line)
			}
			f, err := get(fields[1])
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			if f.size, err = strconv.ParseInt(fields[3], 10, 64); err != nil || f.size < 0 {
				return nil, fmt.Errorf("line %d: bad size %q", line, fields[3])
			}
		case "extent":
			if len(fields) != 6 && (len(fields) != 7 || fields[6] != "unwritten") {
				return nil, fmt.Errorf("line %d: want \"extent <name> <logical> <physical> <length> <flags> [unwritten]\"", line)
			}
			f, err := get(fields[1])
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			var v [3]int64
			for i := range v {
				if v[i], err = strconv.ParseInt(fields[2+i], 10, 64); err != nil || v[i] < 0 {
					return nil, fmt.Errorf("line %d: bad number %q", line, fields[2+i])
				}
			}
			if v[2] == 0 {
				return nil, fmt.Errorf("line %d: zero-length extent", line)
			}
			flags, err := strconv.ParseUint(fields[5], 10, 32)
			if err != nil {
				return nil, fmt.Errorf("line %d: bad flags %q", line, fields[5])
			}
			unwritten := len(fields) == 7 || flags&fiemapExtentUnwritten != 0
			f.extents = append(f.extents, fileExtent{logical: v[0], physical: v[1], length: v[2], unwritten: unwritten})
		default:
			return nil, fmt.Errorf("line %d: unknown record %q", line, fields[0])
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for n, f := range files {
		sort.Slice(f.extents, func(i, j int) bool { return f.extents[i].logical < f.extents[j].logical })
		for i := 1; i < len(f.extents); i++ {
			prev := f.extents[i-1]
			if prev.logical+prev.length > f.extents[i].logical {
				return nil, fmt.Errorf("shard_%03d: overlapping extents at logical %d", n, f.extents[i].logical)
			}
		}
	}
	return files, nil
}

// mapper translates a read of n bytes at offset off of a shard file into the
// device requests that serve it. It appends to out and also returns how many
// of the bytes need no device I/O: holes and unwritten extents, which the
// kernel serves as zeros.
type mapper interface {
	mapRead(shard int, off, n int64, out []devReq) ([]devReq, int64)
}

// contiguousMap places the shard files back to back on the device, in shard
// order, starting at base. This is how a fresh drive would lay out files that
// were written one after the other.
type contiguousMap struct {
	start []int64
}

func newContiguousMap(sizes []int64, base int64) contiguousMap {
	start := make([]int64, len(sizes))
	pos := base
	for i, s := range sizes {
		start[i] = pos
		pos += s
	}
	return contiguousMap{start: start}
}

func (m contiguousMap) mapRead(shard int, off, n int64, out []devReq) ([]devReq, int64) {
	return append(out, devReq{pos: m.start[shard] + off, n: n}), 0
}

// fiemapMap uses the files' recorded physical layout. base is added to every
// physical offset, for a filesystem that starts inside a larger drive.
type fiemapMap struct {
	files map[int]*fileMap
	base  int64
}

func (m fiemapMap) mapRead(shard int, off, n int64, out []devReq) ([]devReq, int64) {
	f, ok := m.files[shard]
	if !ok {
		return out, n
	}
	ext := f.extents
	// First extent that ends after off.
	i := sort.Search(len(ext), func(i int) bool { return ext[i].logical+ext[i].length > off })
	var unmapped int64
	end := off + n
	pos := off
	for pos < end {
		if i >= len(ext) || ext[i].logical >= end {
			unmapped += end - pos
			break
		}
		e := ext[i]
		if e.logical > pos {
			unmapped += e.logical - pos
			pos = e.logical
		}
		segEnd := min(end, e.logical+e.length)
		if e.unwritten {
			unmapped += segEnd - pos
			pos = segEnd
			i++
			continue
		}
		phys := m.base + e.physical + (pos - e.logical)
		size := segEnd - pos
		if k := len(out); k > 0 && out[k-1].pos+out[k-1].n == phys && pos != off {
			out[k-1].n += size
		} else {
			out = append(out, devReq{pos: phys, n: size})
		}
		pos = segEnd
		i++
	}
	return out, unmapped
}
