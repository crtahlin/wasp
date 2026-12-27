// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bee_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ethersphere/bee/v2"
)

// The version other nodes see is the upstream Bee release, without its "v",
// plus the commit; without an upstream base it is the fork version (wasp
// #1058).
func TestVersionString(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, upstreamBase, version, commit, want string
	}{
		{"release build", "v2.8.5", "0.1.6-rc.3", "96023aa4a", "2.8.5-96023aa4a"},
		{"upstream base without v", "2.8.5", "0.1.6-rc.3", "96023aa4a", "2.8.5-96023aa4a"},
		{"no upstream base", "", "0.1.6-rc.3", "96023aa4a", "0.1.6-rc.3-96023aa4a"},
		{"upstream base unknown", "unknown", "0.1.6-rc.3", "96023aa4a", "0.1.6-rc.3-96023aa4a"},
		{"no commit", "v2.8.5", "0.1.6-rc.3", "", "2.8.5-dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := bee.VersionString(tc.upstreamBase, tc.version, tc.commit); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The binary, built with the values the Makefile and goreleaser inject,
// reports the upstream Bee release as its version and keeps the fork release
// on the second line (wasp #1058). A test binary has no upstream base, so
// only a real build shows that Version is taken from it.
func TestBuiltVersionIsUpstreamBase(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	t.Parallel()

	bin := filepath.Join(t.TempDir(), "bee")
	if runtime.GOOS == "windows" {
		// go build -o adds no .exe, and exec finds only names with one
		bin += ".exe"
	}
	ldflags := "-X github.com/ethersphere/bee/v2.version=0.1.6-rc.3" +
		" -X github.com/ethersphere/bee/v2.commitHash=96023aa4a" +
		" -X github.com/ethersphere/bee/v2.upstreamBase=v2.8.5"
	build := exec.CommandContext(t.Context(), "go", "build", "-ldflags", ldflags, "-o", bin, "./cmd/bee")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOEXPERIMENT=nogreenteagc")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.CommandContext(t.Context(), bin, "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := "bee 2.8.5-96023aa4a\nwasp build 0.1.6-rc.3-96023aa4a of bee v2.8.5\n"
	if string(out) != want {
		t.Fatalf("bee version printed %q, want %q", out, want)
	}
}
