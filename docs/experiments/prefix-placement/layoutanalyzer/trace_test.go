// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTrace(t *testing.T) {
	t.Parallel()

	in := "# comment\n\n4096 8192\n0 4096\n"
	got, err := parseTrace(strings.NewReader(in), 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []devReq{{pos: 4196, n: 8192}, {pos: 100, n: 4096}}
	if len(got) != len(want) {
		t.Fatalf("got %d requests, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d: got %+v, want %+v", i, got[i], want[i])
		}
	}

	for _, bad := range []string{"1\n", "1 2 3\n", "-1 4096\n", "0 0\n", "x 4096\n"} {
		if _, err := parseTrace(strings.NewReader(bad), 0); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// TestRunTrace replays a trace file and checks that the report uses the drive
// model on the requests as given, in the given order.
func TestRunTrace(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "run.devreq")
	if err := os.WriteFile(file, []byte("0 4096\n4096 4096\n1000000000 8192\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"-trace", file, "-queue-depth", "2"}, &out); err != nil {
		t.Fatal(err)
	}
	report := out.String()
	for _, s := range []string{"device requests: 3", "total bytes: 16.0 KiB", "| fast |", "| slow |", "(depth 2)"} {
		if !strings.Contains(report, s) {
			t.Errorf("report lacks %q:\n%s", s, report)
		}
	}

	d := defaultDrives(8_000_000_000_000)[0]
	reqs := []devReq{{0, 4096}, {4096, 4096}, {1_000_000_000, 8192}}
	if want := fmtSeconds(serviceQD1(d, reqs)); !strings.Contains(report, "| fast | "+want+" |") {
		t.Errorf("fast one-outstanding time %s not in report:\n%s", want, report)
	}
}
