// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The scenarios use symbolic links, which need extra privileges on Windows.

//go:build unix

package storer_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/storer"
)

const notChunkStore = "holds entries that are not chunk-store files"

// assertGuardRefused checks a refusal by the target guards: the error, and
// that nothing under dataDir or the other roots changed, keys and
// statestore included.
func assertGuardRefused(t *testing.T, err error, want, dataDir string, before []string, roots ...string) {
	t.Helper()
	if !errors.Is(err, storer.ErrNukeRefused) {
		t.Fatalf("nuke: %v, want ErrNukeRefused", err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err, want)
	}
	if after := snapshot(t, append([]string{dataDir}, roots...)...); !slices.Equal(before, after) {
		t.Fatalf("a refused nuke changed the files:\nbefore %v\nafter  %v", before, after)
	}
	for _, p := range []string{filepath.Join(dataDir, "keys", "swarm.key"), filepath.Join(dataDir, "statestore", "CURRENT")} {
		if !exists(t, p) {
			t.Fatalf("%s was removed", p)
		}
	}
}

func guardOptions() storer.NukeOptions {
	return storer.NukeOptions{DeviceOf: newFakeDevices().deviceOf}
}

// TestNukeCaseVariantAlias: on a case-insensitive file system a link to
// the data directory spelled with other letter case is the data directory.
func TestNukeCaseVariantAlias(t *testing.T) {
	t.Parallel()

	variant := func(dataDir string) string { return filepath.Join(filepath.Dir(dataDir), "DATA") }
	dataDir, localstore := unsafeDataDir(t, variant, false)
	if _, err := os.Stat(variant(dataDir)); err != nil {
		t.Skip("the file system is case-sensitive")
	}
	before := snapshot(t, dataDir)
	_, err := storer.NewLocalstoreNuke(localstore, guardOptions())
	assertGuardRefused(t, err, "is the data directory", dataDir, before)
}

// TestNukeSymlinkAlias: a link to a second symbolic link that points at the
// data directory.
func TestNukeSymlinkAlias(t *testing.T) {
	t.Parallel()

	alias := filepath.Join(t.TempDir(), "alias")
	dataDir, localstore := unsafeDataDir(t, func(d string) string {
		if err := os.Symlink(d, alias); err != nil {
			t.Fatal(err)
		}
		return alias
	}, false)
	before := snapshot(t, dataDir)
	_, err := storer.NewLocalstoreNuke(localstore, guardOptions())
	assertGuardRefused(t, err, "is the data directory", dataDir, before)
}

// TestNukeForeignTarget: a link to a directory that is not a chunk store,
// another node's data directory or a home directory, is refused by the
// content allowlist, with or without a split record.
func TestNukeForeignTarget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		files []string
		want  string
	}{
		{"another node's data directory", []string{"keys/swarm.key", "statestore/CURRENT", "localstore/sharky/shard_000"}, "keys, localstore, statestore"},
		{"a home directory", []string{".ssh/id_ed25519", ".profile"}, ".profile, .ssh"},
		{"chunk-store files and one unknown file", []string{"shard_000", "free_000", ".DIRTY", "notes.txt"}, ": notes.txt;"},
		{"a shard name that is a directory", []string{"shard_000/x"}, ": shard_000;"},
		{"more than five unknown entries", []string{"a", "b", "c", "d", "e", "f", "g"}, "a, b, c, d, e and 2 more"},
	}
	for _, tc := range cases {
		for _, record := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/record=%v", tc.name, record), func(t *testing.T) {
				t.Parallel()
				foreign := filepath.Join(t.TempDir(), "foreign")
				for _, f := range tc.files {
					p := filepath.Join(foreign, f)
					if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
						t.Fatal(err)
					}
					writeFile(t, p, "x")
				}
				dataDir, localstore := unsafeDataDir(t, func(string) string { return foreign }, record)
				before := snapshot(t, dataDir, foreign)
				_, err := storer.NewLocalstoreNuke(localstore, guardOptions())
				assertGuardRefused(t, err, notChunkStore, dataDir, before, foreign)
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %q does not list %q", err, tc.want)
				}
				if !strings.Contains(err.Error(), "find ") || !strings.Contains(err.Error(), "-mindepth 1 -delete") {
					t.Fatalf("error %q does not give the remedy", err)
				}
			})
		}
	}
}

// TestNukeAllowedEntries: a target holding only chunk-store files and
// metadata is emptied; the file system's lost+found is left in place.
func TestNukeAllowedEntries(t *testing.T) {
	t.Parallel()

	target := filepath.Join(t.TempDir(), "bee-sharky")
	if err := os.MkdirAll(filepath.Join(target, "lost+found"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shard_000", "shard_031", "free_000", "free_031", ".DIRTY", "layout", "layout.tmp", ".DS_Store"} {
		writeFile(t, filepath.Join(target, name), "x")
	}
	dataDir, localstore := unsafeDataDir(t, func(string) string { return target }, false)
	nuke, err := storer.NewLocalstoreNuke(localstore, guardOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, target); !slices.Equal(got, []string{"lost+found"}) {
		t.Fatalf("the target holds %v, want only lost+found", got)
	}
	if !exists(t, filepath.Join(dataDir, "keys", "swarm.key")) {
		t.Fatal("the keys were removed")
	}
}

// TestNukeEmptyTarget: an empty target passes and stays.
func TestNukeEmptyTarget(t *testing.T) {
	t.Parallel()

	target := filepath.Join(t.TempDir(), "bee-sharky")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	_, localstore := unsafeDataDir(t, func(string) string { return target }, false)
	nuke, err := storer.NewLocalstoreNuke(localstore, guardOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	assertNuked(t, localstore, target, true)
}

// TestNukeTargetSwapped: the target is replaced after the decision, by a
// symbolic link to another directory or by another directory. Remove
// refuses and empties nothing.
func TestNukeTargetSwapped(t *testing.T) {
	t.Parallel()

	for _, viaLink := range []bool{true, false} {
		t.Run(fmt.Sprintf("symbolic link=%v", viaLink), func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "bee-sharky")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(target, "shard_000"), "x")
			_, localstore := unsafeDataDir(t, func(string) string { return target }, false)
			nuke, err := storer.NewLocalstoreNuke(localstore, guardOptions())
			if err != nil {
				t.Fatal(err)
			}

			victim := filepath.Join(t.TempDir(), "victim")
			if err := os.Mkdir(victim, 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(victim, "shard_000"), "precious")
			if err := os.Rename(target, target+".orig"); err != nil {
				t.Fatal(err)
			}
			if viaLink {
				if err := os.Symlink(victim, target); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Rename(victim, target); err != nil {
				t.Fatal(err)
			}

			err = nuke.Remove()
			if !errors.Is(err, storer.ErrNukeRefused) || !strings.Contains(err.Error(), "changed after it was checked") {
				t.Fatalf("remove: %v, want a refusal for a changed target", err)
			}
			if !exists(t, filepath.Join(target, "shard_000")) {
				t.Fatal("the swapped-in directory was emptied")
			}
		})
	}
}
