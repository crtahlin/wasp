// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command fiemapdump records where the sharky shard files of a node sit on
// the block device, for the prefix placement layout analyzer
// (docs/experiments/prefix-placement/layoutanalyzer). It asks the filesystem
// with the FIEMAP ioctl, which is Linux only, and writes one line per extent:
//
//	file shard_000 size <bytes>
//	extent shard_000 <logical> <physical> <length> <flags> [unwritten]
//
// It only reads: the files are opened read-only, and the ioctl asks the
// filesystem to flush pending writes of the file first so that every extent
// has a physical position. Run it with the node stopped, at the same time as
// the index store is copied.
//
// Usage:
//
//	fiemapdump <sharky directory> > shards.fiemap
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

// fileExtent is one extent as FIEMAP reports it.
type fileExtent struct {
	logical, physical, length uint64
	flags                     uint32
}

var shardName = regexp.MustCompile(`^shard_[0-9]{3}$`)

// fiemapExtentUnwritten is FIEMAP_EXTENT_UNWRITTEN from linux/fiemap.h: the
// extent is allocated but was never written, so a read returns zeros without
// device I/O. Such extents are marked "unwritten" in the output.
const fiemapExtentUnwritten = 0x800

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: fiemapdump <sharky directory>")
		os.Exit(2)
	}
	if err := dump(os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fiemapdump:", err)
		os.Exit(1)
	}
}

// shardFiles returns the shard file names in dir, in order.
func shardFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && shardName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no shard_NNN files in %s", dir)
	}
	return names, nil
}

func dump(dir string, w io.Writer) error {
	names, err := shardFiles(dir)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "# fiemapdump v1: byte offsets; physical is relative to the filesystem's block device")
	for _, name := range names {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}
		extents, err := fiemap(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		writeFile(w, name, st.Size(), extents)
	}
	return nil
}

// writeFile writes one file's records in the analyzer's format.
func writeFile(w io.Writer, name string, size int64, extents []fileExtent) {
	fmt.Fprintf(w, "file %s size %d\n", name, size)
	for _, e := range extents {
		mark := ""
		if e.flags&fiemapExtentUnwritten != 0 {
			mark = " unwritten"
		}
		fmt.Fprintf(w, "extent %s %d %d %d %d%s\n", name, e.logical, e.physical, e.length, e.flags, mark)
	}
}
