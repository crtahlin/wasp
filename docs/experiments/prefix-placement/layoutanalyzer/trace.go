// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// The trace file format, for Phase -1 step B: the device requests of a block
// trace, one per line, in the order they were issued to the device:
//
//	# any comment
//	<position> <bytes>
//
// position is the request's start in bytes on the block device that holds
// the filesystem, the same frame as the FIEMAP physical offsets, and bytes its
// length. A blkparse dump of the issue (D) events gives both, from the sector
// minus the partition's first sector, times 512, and the sector count times
// 512.

// parseTrace reads a trace file.
func parseTrace(r io.Reader, base int64) ([]devReq, error) {
	var out []devReq
	sc := bufio.NewScanner(r)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		f := strings.Fields(text)
		if len(f) != 2 {
			return nil, fmt.Errorf("line %d: want \"<position> <bytes>\"", line)
		}
		pos, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || pos < 0 {
			return nil, fmt.Errorf("line %d: bad position %q", line, f[0])
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("line %d: bad length %q", line, f[1])
		}
		out = append(out, devReq{pos: base + pos, n: n})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// writeTraceReport replays traced device requests through the drive model, in
// their traced order, with one request outstanding and with the queue.
func writeTraceReport(w io.Writer, name string, reqs []devReq, drives []driveParams, queueDepth int) {
	sizes := make([]int64, 0, len(reqs))
	var total int64
	backward := 0
	for i, r := range reqs {
		sizes = append(sizes, r.n)
		total += r.n
		if i > 0 && r.pos < reqs[i-1].pos+reqs[i-1].n {
			backward++
		}
	}
	fmt.Fprintf(w, "# Trace replay: %s\n\n", name)
	fmt.Fprintf(w, "- device requests: %d; total bytes: %s; requests starting behind the previous one's end: %d\n",
		len(reqs), fmtBytes(total), backward)
	fmt.Fprintf(w, "- request sizes: %s\n\n", fmtDist(newDist(sizes)))
	fmt.Fprintf(w, "Table: modelled I/O time of the traced requests, %s (estimate from the drive model)\n\n", name)
	fmt.Fprintln(w, "| Drive end | 1 outstanding | queue |")
	fmt.Fprintln(w, "|---|---|---|")
	for _, d := range drives {
		fmt.Fprintf(w, "| %s | %s | %s (depth %d) |\n", d.name,
			fmtSeconds(serviceQD1(d, reqs)), fmtSeconds(serviceQueued(d, reqs, queueDepth)), queueDepth)
	}
}
