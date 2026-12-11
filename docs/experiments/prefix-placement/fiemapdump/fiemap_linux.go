// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// From linux/fiemap.h and linux/fs.h.
const (
	fsIocFiemap      = 0xC020660B // _IOWR('f', 11, struct fiemap)
	fiemapFlagSync   = 0x1        // FIEMAP_FLAG_SYNC
	fiemapExtentLast = 0x1        // FIEMAP_EXTENT_LAST
	fiemapHeaderSize = 32         // sizeof(struct fiemap)
	fiemapExtentSize = 56         // sizeof(struct fiemap_extent)
	extentsPerCall   = 256
)

// fiemap returns every extent of f, asking for a batch at a time.
func fiemap(f *os.File) ([]fileExtent, error) {
	buf := make([]byte, fiemapHeaderSize+extentsPerCall*fiemapExtentSize)
	// The kernel fills the struct in the host's byte order.
	ne := binary.NativeEndian
	var out []fileExtent
	var start uint64
	for {
		clear(buf)
		ne.PutUint64(buf[0:], start)                   // fm_start
		ne.PutUint64(buf[8:], ^uint64(0)-start)        // fm_length: to the end
		ne.PutUint32(buf[16:], fiemapFlagSync)         // fm_flags
		ne.PutUint32(buf[24:], uint32(extentsPerCall)) // fm_extent_count
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsIocFiemap, uintptr(unsafe.Pointer(&buf[0])))
		if errno != 0 {
			return nil, fmt.Errorf("FIEMAP: %w", errno)
		}
		mapped := ne.Uint32(buf[20:]) // fm_mapped_extents
		if mapped == 0 {
			return out, nil
		}
		var last fileExtent
		for i := range int(mapped) {
			e := buf[fiemapHeaderSize+i*fiemapExtentSize:]
			last = fileExtent{
				logical:  ne.Uint64(e[0:]),
				physical: ne.Uint64(e[8:]),
				length:   ne.Uint64(e[16:]),
				flags:    ne.Uint32(e[40:]),
			}
			out = append(out, last)
		}
		if last.flags&fiemapExtentLast != 0 {
			return out, nil
		}
		start = last.logical + last.length
	}
}
