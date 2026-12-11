// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The scenarios use symbolic links, which need extra privileges on Windows.

//go:build unix

package storer_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storer"
)

// splitNode is a store whose chunk store sits on a simulated separate drive,
// with chunks in it and a split record written by its first start.
type splitNode struct {
	base   string // the localstore directory
	shards string // the directory holding the shard files (the drive side)
	d      *fakeDevices
	key    string // the fake mount of the drive
	// removeDrive simulates the drive missing: its files move away and
	// whatever the layout leaves behind on the system drive stays.
	removeDrive func(t *testing.T)
}

type nukeLayout int

const (
	linkToSubdir nukeLayout = iota
	linkToMountRoot
	directMount
)

func (l nukeLayout) String() string {
	return [...]string{"link to a subdirectory", "link to the mount root", "direct mount"}[l]
}

// newLocalstoreDir returns <data-dir>/localstore in a new data directory,
// as nuke sees it: the data directory is the parent of localstore.
func newLocalstoreDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "localstore")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSplitNode(t *testing.T, layout nukeLayout) *splitNode {
	t.Helper()
	n := &splitNode{d: newFakeDevices()}
	switch layout {
	case linkToSubdir:
		n.base = newLocalstoreDir(t)
		drive := t.TempDir()
		target := filepath.Join(drive, "bee-sharky")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(n.base, "sharky")); err != nil {
			t.Fatal(err)
		}
		n.shards = target
		n.key = n.d.mount(t, drive, 2)
		n.removeDrive = func(t *testing.T) {
			t.Helper()
			if err := os.Rename(target, filepath.Join(t.TempDir(), "away")); err != nil {
				t.Fatal(err)
			}
			n.d.unmount(n.key)
		}
	case linkToMountRoot:
		n.base = newLocalstoreDir(t)
		drive := t.TempDir()
		if err := os.Symlink(drive, filepath.Join(n.base, "sharky")); err != nil {
			t.Fatal(err)
		}
		n.shards = drive
		n.key = n.d.mount(t, drive, 2)
		n.removeDrive = func(t *testing.T) {
			t.Helper()
			moveContents(t, drive, filepath.Join(t.TempDir(), "away"))
			n.d.unmount(n.key)
		}
	case directMount:
		n.base = newLocalstoreDir(t)
		sharkyDir := filepath.Join(n.base, "sharky")
		if err := os.Mkdir(sharkyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		n.shards = sharkyDir
		n.key = n.d.mount(t, sharkyDir, 2)
		n.removeDrive = func(t *testing.T) {
			t.Helper()
			moveContents(t, sharkyDir, filepath.Join(t.TempDir(), "away"))
			n.d.unmount(n.key)
		}
	}

	db := mustOpen(t, n.base, n.d, openConfig{nodeStart: true})
	putChunks(t, db, 10)
	mustClose(t, db)
	if !exists(t, recordPath(n.base, storer.SplitRecordName)) {
		t.Fatal("no split record after the first split start")
	}
	// A hidden entry, as a .DIRTY left by an unclean exit, and a stray
	// entry in the localstore directory.
	writeFile(t, filepath.Join(n.shards, ".DIRTY"), "")
	writeFile(t, filepath.Join(n.base, "stray"), "x")
	return n
}

func (n *splitNode) nukeOptions() storer.NukeOptions {
	return storer.NukeOptions{Logger: log.Noop, DeviceOf: n.d.deviceOf}
}

// moveContents moves every entry of src into a new directory dst and leaves
// src empty, as an unmount leaves a bare mount point.
func moveContents(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// snapshot lists every path under the given roots without following links,
// so a refused nuke can be shown to have removed nothing.
func snapshot(t *testing.T, roots ...string) []string {
	t.Helper()
	var paths []string
	for _, root := range roots {
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			paths = append(paths, p)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(paths)
	return paths
}

// logged is s as pkg/log writes a string value: quoted, so a backslash in a
// Windows path appears escaped.
func logged(s string) string {
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list))
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

func assertNukeRefused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("nuke was not refused")
	}
	if !errors.Is(err, storer.ErrNukeRefused) {
		t.Fatalf("error %v is not ErrNukeRefused", err)
	}
	for _, s := range []string{want, "indexstore/" + storer.SplitRecordName, "If the drive is gone for good"} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("error %q does not contain %q", err, s)
		}
	}
}

// assertNuked checks the result of a nuke that kept the sharky path: the
// localstore directory holds only sharky, and its target is empty, hidden
// entries included.
func assertNuked(t *testing.T, base, shards string, link bool) {
	t.Helper()
	if got := entries(t, base); !slices.Equal(got, []string{"sharky"}) {
		t.Fatalf("localstore holds %v after nuke, want only sharky", got)
	}
	fi, err := os.Lstat(filepath.Join(base, "sharky"))
	if err != nil {
		t.Fatal(err)
	}
	if isLink := fi.Mode()&os.ModeSymlink != 0; isLink != link {
		t.Fatalf("sharky is a link: %v, want %v", isLink, link)
	}
	if got := entries(t, shards); len(got) != 0 {
		t.Fatalf("the chunk store target still holds %v", got)
	}
}

// TestNukeSplitLayouts covers the six cases of the spec: each layout with
// the drive present is kept and emptied, and with the drive missing is
// refused before anything is removed.
func TestNukeSplitLayouts(t *testing.T) {
	t.Parallel()

	for _, layout := range []nukeLayout{linkToSubdir, linkToMountRoot, directMount} {
		t.Run(layout.String()+"/drive present", func(t *testing.T) {
			t.Parallel()
			n := newSplitNode(t, layout)
			nuke, err := storer.NewLocalstoreNuke(n.base, n.nukeOptions())
			if err != nil {
				t.Fatalf("nuke refused with the drive present: %v", err)
			}
			if err := nuke.Remove(); err != nil {
				t.Fatal(err)
			}
			assertNuked(t, n.base, n.shards, layout != directMount)
		})

		t.Run(layout.String()+"/drive missing", func(t *testing.T) {
			t.Parallel()
			n := newSplitNode(t, layout)
			n.removeDrive(t)
			want := map[nukeLayout]string{
				linkToSubdir:    "is a dangling link",
				linkToMountRoot: "is on the device of indexstore",
				directMount:     "is on the device of indexstore",
			}[layout]
			before := snapshot(t, n.base, n.shards)
			_, err := storer.NewLocalstoreNuke(n.base, n.nukeOptions())
			assertNukeRefused(t, err, want)
			if after := snapshot(t, n.base, n.shards); !slices.Equal(before, after) {
				t.Fatalf("a refused nuke changed the files:\nbefore %v\nafter  %v", before, after)
			}
		})
	}

	// A link to the mount root whose bare mount point lies on a third file
	// system, not the index device: the shard test refuses.
	t.Run("link to the mount root/drive missing, parent on another device", func(t *testing.T) {
		t.Parallel()
		n := newSplitNode(t, linkToMountRoot)
		n.removeDrive(t)
		n.d.mount(t, n.shards, 3)
		_, err := storer.NewLocalstoreNuke(n.base, n.nukeOptions())
		assertNukeRefused(t, err, "does not hold all")
		if !exists(t, recordPath(n.base, storer.SplitRecordName)) {
			t.Fatal("a refused nuke removed the split record")
		}
	})

	t.Run("record that does not parse still gates the refusal", func(t *testing.T) {
		t.Parallel()
		n := newSplitNode(t, linkToSubdir)
		writeFile(t, recordPath(n.base, storer.SplitRecordName), "garbage")
		n.removeDrive(t)
		_, err := storer.NewLocalstoreNuke(n.base, n.nukeOptions())
		assertNukeRefused(t, err, "is a dangling link")
	})
}

// TestNukeRecheck: the drive goes missing after the decision, during the
// countdown; the check repeated before the first removal refuses.
func TestNukeRecheck(t *testing.T) {
	t.Parallel()

	for _, layout := range []nukeLayout{linkToSubdir, linkToMountRoot, directMount} {
		t.Run(layout.String(), func(t *testing.T) {
			t.Parallel()
			n := newSplitNode(t, layout)
			nuke, err := storer.NewLocalstoreNuke(n.base, n.nukeOptions())
			if err != nil {
				t.Fatal(err)
			}
			n.removeDrive(t)
			assertNukeRefused(t, nuke.Check(), "")
			if !exists(t, recordPath(n.base, storer.SplitRecordName)) {
				t.Fatal("the recheck removed the split record")
			}
		})
	}
}

// TestNukeInterrupted: a nuke that stops after removing indexstore leaves no
// record, so a rerun with the drive present is not refused and empties the
// kept link target.
func TestNukeInterrupted(t *testing.T) {
	t.Parallel()

	n := newSplitNode(t, linkToSubdir)
	opts := n.nukeOptions()
	errStop := errors.New("simulated failure")
	storer.SetNukeInterrupt(&opts, errStop)
	nuke, err := storer.NewLocalstoreNuke(n.base, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); !errors.Is(err, errStop) {
		t.Fatalf("remove: %v, want the simulated failure", err)
	}
	if exists(t, filepath.Join(n.base, "indexstore")) {
		t.Fatal("indexstore was not removed first")
	}
	if !slices.Contains(entries(t, n.shards), "shard_000") {
		t.Fatal("the target was emptied before indexstore was removed")
	}

	nuke, err = storer.NewLocalstoreNuke(n.base, n.nukeOptions())
	if err != nil {
		t.Fatalf("the rerun was refused: %v", err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	assertNuked(t, n.base, n.shards, true)
}

// TestNukeDanglingLinkWithoutRecord: an old split node whose drive is
// missing and which has no record. The link is kept, the warning names the
// target, and the nuke of everything else completes.
func TestNukeDanglingLinkWithoutRecord(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, linkTo string) (base string) {
		t.Helper()
		base = t.TempDir()
		if err := os.MkdirAll(filepath.Join(base, "indexstore"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(base, "indexstore", "CURRENT"), "x")
		if err := os.Symlink(linkTo, filepath.Join(base, "sharky")); err != nil {
			t.Fatal(err)
		}
		return base
	}
	nukeAndLog := func(t *testing.T, base string) string {
		t.Helper()
		sink := new(syncBuffer)
		logger := log.NewLogger(t.Name(), log.WithSink(sink), log.WithVerbosity(log.VerbosityInfo))
		nuke, err := storer.NewLocalstoreNuke(base, storer.NukeOptions{Logger: logger, DeviceOf: newFakeDevices().deviceOf})
		if err != nil {
			t.Fatal(err)
		}
		if err := nuke.Remove(); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if got := entries(t, base); !slices.Equal(got, []string{"sharky"}) {
			t.Fatalf("localstore holds %v after nuke, want only the link", got)
		}
		return sink.String()
	}

	t.Run("absolute target", func(t *testing.T) {
		t.Parallel()
		target := filepath.Join(t.TempDir(), "bee-sharky")
		out := nukeAndLog(t, setup(t, target))
		if !strings.Contains(out, logged("find "+target+" -mindepth 1 -delete")) ||
			!strings.Contains(out, "the chunk store link points at nothing") {
			t.Fatalf("no warning naming the target: %s", out)
		}
	})

	t.Run("relative link, followed link by link", func(t *testing.T) {
		t.Parallel()
		// sharky -> ../hop (a link in the parent directory) -> drive/bee-sharky,
		// which does not exist.
		parent := t.TempDir()
		base := filepath.Join(parent, "localstore")
		if err := os.Mkdir(base, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("drive/bee-sharky", filepath.Join(parent, "hop")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../hop", filepath.Join(base, "sharky")); err != nil {
			t.Fatal(err)
		}
		out := nukeAndLog(t, base)
		want := filepath.Join(parent, "drive", "bee-sharky")
		if !strings.Contains(out, logged(want)) {
			t.Fatalf("the warning does not name %s: %s", want, out)
		}
	})
}

// TestNukeMountPointWithoutRecord: a directory on another device than the
// localstore directory is kept and emptied even without a split record.
func TestNukeMountPointWithoutRecord(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sharkyDir := filepath.Join(base, "sharky")
	if err := os.MkdirAll(filepath.Join(base, "indexstore"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sharkyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sharkyDir, "shard_000"), "x")
	writeFile(t, filepath.Join(sharkyDir, ".DIRTY"), "")
	d := newFakeDevices()
	d.mount(t, sharkyDir, 4)

	nuke, err := storer.NewLocalstoreNuke(base, storer.NukeOptions{DeviceOf: d.deviceOf})
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	assertNuked(t, base, sharkyDir, false)
}

// TestNukeDefaultUnchanged is rule 8: a store on one device, with a plain
// sharky directory and the real device reader, is removed completely.
func TestNukeDefaultUnchanged(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	db := mustOpen(t, base, nil, openConfig{nodeStart: true})
	putChunks(t, db, 10)
	mustClose(t, db)
	writeFile(t, filepath.Join(base, "sharky", ".DIRTY"), "")

	nuke, err := storer.NewLocalstoreNuke(base, storer.NukeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, base); len(got) != 0 {
		t.Fatalf("localstore holds %v after nuke, want nothing", got)
	}

	// A localstore directory that does not exist is not an error.
	nuke, err = storer.NewLocalstoreNuke(filepath.Join(base, "missing"), storer.NukeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
}

// unsafeDataDir is a data directory with keys, a statestore, a stamper store
// and a localstore whose sharky path is a link to linkTo, computed from the
// data directory.
func unsafeDataDir(t *testing.T, linkTo func(dataDir string) string, record bool) (dataDir, localstore string) {
	t.Helper()
	dataDir = filepath.Join(t.TempDir(), "data")
	localstore = filepath.Join(dataDir, "localstore")
	for _, dir := range []string{"keys", "statestore", "stamperstore", "kademlia-metrics", "localstore/indexstore"} {
		if err := os.MkdirAll(filepath.Join(dataDir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(dataDir, "keys", "swarm.key"), "{}")
	writeFile(t, filepath.Join(dataDir, "statestore", "CURRENT"), "x")
	writeFile(t, filepath.Join(dataDir, "stamperstore", "CURRENT"), "x")
	writeFile(t, filepath.Join(localstore, "indexstore", "CURRENT"), "x")
	if record {
		writeFile(t, recordPath(localstore, storer.SplitRecordName), "version=1\nindex_dev=1\nsharky_dev=2\n")
	}
	if err := os.Symlink(linkTo(dataDir), filepath.Join(localstore, "sharky")); err != nil {
		t.Fatal(err)
	}
	return dataDir, localstore
}

// TestNukeUnsafeLinkTarget: a link whose target nuke would empty, but which
// holds more than the chunk store, is refused before anything is removed,
// with or without a split record.
func TestNukeUnsafeLinkTarget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		linkTo func(dataDir string) string
		want   string
	}{
		{"relative link to the parent", func(string) string { return ".." }, "is the data directory"},
		{"file system root", func(string) string { return string(filepath.Separator) }, "is the root of the file system"},
		{"data directory", func(d string) string { return d }, "is the data directory"},
		{"localstore", func(d string) string { return filepath.Join(d, "localstore") }, "is the localstore directory"},
		{"indexstore", func(d string) string { return filepath.Join(d, "localstore", "indexstore") }, "is the indexstore directory"},
		{"ancestor of the data directory", func(d string) string { return filepath.Dir(d) }, "holds the data directory"},
		{"inside the data directory", func(d string) string { return filepath.Join(d, "keys") }, "is inside the data directory"},
	}
	for _, tc := range cases {
		for _, record := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/record=%v", tc.name, record), func(t *testing.T) {
				t.Parallel()
				dataDir, localstore := unsafeDataDir(t, tc.linkTo, record)
				before := snapshot(t, dataDir)
				_, err := storer.NewLocalstoreNuke(localstore, storer.NukeOptions{DeviceOf: newFakeDevices().deviceOf})
				if !errors.Is(err, storer.ErrNukeRefused) {
					t.Fatalf("nuke: %v, want ErrNukeRefused", err)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %q does not contain %q", err, tc.want)
				}
				if after := snapshot(t, dataDir); !slices.Equal(before, after) {
					t.Fatalf("a refused nuke changed the files:\nbefore %v\nafter  %v", before, after)
				}
				for _, p := range []string{filepath.Join(dataDir, "keys", "swarm.key"), filepath.Join(dataDir, "statestore", "CURRENT")} {
					if !exists(t, p) {
						t.Fatalf("%s was removed", p)
					}
				}
			})
		}
	}
}

// TestNukeLinkToFile: a link that resolves to something other than a
// directory is refused before any removal, with or without a record.
func TestNukeLinkToFile(t *testing.T) {
	t.Parallel()

	for _, record := range []bool{false, true} {
		t.Run(fmt.Sprintf("record=%v", record), func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "not-a-directory")
			writeFile(t, file, "x")
			dataDir, localstore := unsafeDataDir(t, func(string) string { return file }, record)
			before := snapshot(t, dataDir)
			_, err := storer.NewLocalstoreNuke(localstore, storer.NukeOptions{DeviceOf: newFakeDevices().deviceOf})
			if !errors.Is(err, storer.ErrNukeRefused) || !strings.Contains(err.Error(), "is not a directory") {
				t.Fatalf("nuke: %v, want a refusal naming a target that is not a directory", err)
			}
			if after := snapshot(t, dataDir); !slices.Equal(before, after) {
				t.Fatalf("a refused nuke changed the files:\nbefore %v\nafter  %v", before, after)
			}
			if !exists(t, file) {
				t.Fatal("the link target was removed")
			}
		})
	}
}

// TestNukeKeepsTheDecision: Remove acts on the decision of the last Check.
// A mount point unmounted between Check and Remove is still kept and
// emptied, never removed.
func TestNukeKeepsTheDecision(t *testing.T) {
	t.Parallel()

	n := newSplitNode(t, directMount)
	nuke, err := storer.NewLocalstoreNuke(n.base, n.nukeOptions())
	if err != nil {
		t.Fatal(err)
	}
	n.d.unmount(n.key)
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	assertNuked(t, n.base, n.shards, false)
}

// irregularInfo presents a directory as Lstat reports a Windows junction
// since Go 1.23: irregular, not a link and not a directory.
type irregularInfo struct{ fs.FileInfo }

func (irregularInfo) Mode() fs.FileMode { return fs.ModeIrregular }
func (irregularInfo) IsDir() bool       { return false }

// TestNukeJunction: a sharky path that Lstat reports as irregular and that
// resolves to a directory is a junction: kept, and its target emptied.
func TestNukeJunction(t *testing.T) {
	t.Parallel()

	base := newLocalstoreDir(t)
	target := filepath.Join(t.TempDir(), "bee-sharky")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(target, "shard_000"), "x")
	writeFile(t, filepath.Join(target, ".DIRTY"), "")
	link := filepath.Join(base, "sharky")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	opts := storer.NukeOptions{DeviceOf: newFakeDevices().deviceOf}
	storer.SetNukeLstat(&opts, func(p string) (fs.FileInfo, error) {
		fi, err := os.Lstat(p)
		if err != nil || p != link {
			return fi, err
		}
		return irregularInfo{fi}, nil
	})
	nuke, err := storer.NewLocalstoreNuke(base, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := nuke.Remove(); err != nil {
		t.Fatal(err)
	}
	assertNuked(t, base, target, true)
}
