// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build windows

package storer_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/storer"
)

// TestNukeWindowsLinks: a chunk store made with mklink /J (a directory
// junction, which Lstat reports as irregular since Go 1.23) or mklink /D (a
// directory symbolic link) is kept and its target emptied, never removed.
func TestNukeWindowsLinks(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"/J", "/D"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			localstore := filepath.Join(t.TempDir(), "localstore")
			if err := os.MkdirAll(filepath.Join(localstore, "indexstore"), 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "bee-sharky")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"shard_000", ".DIRTY"} {
				if err := os.WriteFile(filepath.Join(target, name), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(localstore, "sharky")
			if out, err := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", kind, link, target).CombinedOutput(); err != nil {
				if kind == "/D" {
					t.Skipf("mklink /D needs the symbolic link privilege here: %v: %s", err, out)
				}
				t.Fatalf("mklink %s: %v: %s", kind, err, out)
			}

			nuke, err := storer.NewLocalstoreNuke(localstore, storer.NukeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := nuke.Remove(); err != nil {
				t.Fatal(err)
			}

			if _, err := os.Lstat(link); err != nil {
				t.Fatalf("the link was not kept: %v", err)
			}
			entries, err := os.ReadDir(localstore)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "sharky" {
				t.Fatalf("localstore holds %v, want only the link", entries)
			}
			left, err := os.ReadDir(target)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				t.Fatalf("the link target still holds %v", left)
			}
		})
	}
}
