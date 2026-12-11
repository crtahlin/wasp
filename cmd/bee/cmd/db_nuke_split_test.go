// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The scenarios use symbolic links, which need extra privileges on Windows.

//go:build unix

package cmd_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/ethersphere/bee/v2/pkg/storer"
)

// splitRecordName is the split record of wasp #892.
const splitRecordName = ".storage-split"

// splitDataDir is a data directory whose localstore/sharky is a symbolic
// link to a subdirectory of a simulated drive, with a split record, all 32
// shard files, a hidden .DIRTY, a kademlia directory, a statestore and a
// stamper store.
type splitDataDir struct {
	dataDir string
	target  string // the link target on the drive
	drive   string // the drive's mount root
	present atomic.Bool
}

func newSplitDataDir(t *testing.T) *splitDataDir {
	t.Helper()
	s := &splitDataDir{dataDir: t.TempDir(), drive: t.TempDir()}
	s.target = filepath.Join(s.drive, "bee-sharky")
	s.present.Store(true)
	localstore := filepath.Join(s.dataDir, "localstore")
	for _, dir := range []string{
		filepath.Join(localstore, "indexstore"),
		s.target,
		filepath.Join(s.dataDir, "kademlia-metrics"),
		filepath.Join(s.dataDir, "stamperstore"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(localstore, "indexstore", splitRecordName), "version=1\nindex_dev=1\nsharky_dev=2\n")
	mustWrite(t, filepath.Join(localstore, "indexstore", "CURRENT"), "x")
	for i := range 32 {
		mustWrite(t, filepath.Join(s.target, fmt.Sprintf("shard_%03d", i)), "x")
	}
	mustWrite(t, filepath.Join(s.target, ".DIRTY"), "")
	mustWrite(t, filepath.Join(s.dataDir, "kademlia-metrics", "peers"), "x")
	mustWrite(t, filepath.Join(s.dataDir, "stamperstore", "CURRENT"), "x")
	if err := os.Symlink(s.target, filepath.Join(localstore, "sharky")); err != nil {
		t.Fatal(err)
	}
	return s
}

// deviceOf reports the drive as device 2 while it is present, and every
// other path as device 1. Like os.Stat it fails on a path that does not
// exist.
func (s *splitDataDir) deviceOf(p string) (uint64, error) {
	if _, err := os.Stat(p); err != nil {
		return 0, err
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return 0, err
	}
	drive, err := filepath.EvalSymlinks(s.drive)
	if err != nil {
		return 0, err
	}
	if s.present.Load() && strings.HasPrefix(resolved, drive+string(filepath.Separator)) {
		return 2, nil
	}
	return 1, nil
}

// removeDrive simulates the drive missing: the link then points at nothing.
func (s *splitDataDir) removeDrive(t *testing.T) {
	t.Helper()
	if err := os.Rename(s.target, s.target+".away"); err != nil {
		t.Error(err)
	}
	s.present.Store(false)
}

func (s *splitDataDir) nuke(t *testing.T, countdown func(), flags ...string) error {
	t.Helper()
	args := append([]string{"db", "nuke", "--data-dir", s.dataDir}, flags...)
	return newCommand(t,
		cmd.WithArgs(args...),
		cmd.WithNukeCountdown(countdown),
		cmd.WithNukeDeviceOf(s.deviceOf),
	).Execute()
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dirEntries(t *testing.T, dir string) []string {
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

// assertKeptAndEmptied: the link is kept, its target is empty, hidden
// entries included, and nothing else is left in localstore.
func (s *splitDataDir) assertKeptAndEmptied(t *testing.T) {
	t.Helper()
	localstore := filepath.Join(s.dataDir, "localstore")
	if got := dirEntries(t, localstore); len(got) != 1 || got[0] != "sharky" {
		t.Fatalf("localstore holds %v, want only the sharky link", got)
	}
	fi, err := os.Lstat(filepath.Join(localstore, "sharky"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the sharky link was not kept: %v", err)
	}
	if got := dirEntries(t, s.target); len(got) != 0 {
		t.Fatalf("the link target still holds %v", got)
	}
	if got := dirEntries(t, filepath.Join(s.dataDir, "kademlia-metrics")); len(got) != 0 {
		t.Fatalf("kademlia still holds %v", got)
	}
}

func (s *splitDataDir) assertUntouched(t *testing.T, target string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(s.dataDir, "localstore", "indexstore", splitRecordName)); err != nil {
		t.Fatalf("a refused nuke removed the split record: %v", err)
	}
	if got := dirEntries(t, filepath.Join(s.dataDir, "kademlia-metrics")); len(got) != 1 {
		t.Fatalf("a refused nuke changed kademlia: %v", got)
	}
	if got := dirEntries(t, target); len(got) != 33 {
		t.Fatalf("a refused nuke changed the drive: %d entries, want 33", len(got))
	}
}

// TestDBNukeSplitRefusedBeforeCountdown: with the drive missing, the
// refusal comes before the countdown, exits as an error and removes
// nothing.
func TestDBNukeSplitRefusedBeforeCountdown(t *testing.T) {
	t.Parallel()

	s := newSplitDataDir(t)
	s.removeDrive(t)
	var waited atomic.Bool
	err := s.nuke(t, func() { waited.Store(true) })
	if !errors.Is(err, storer.ErrNukeRefused) {
		t.Fatalf("nuke: %v, want ErrNukeRefused", err)
	}
	if !strings.Contains(err.Error(), "is a dangling link") {
		t.Fatalf("the refusal does not name the failed test: %v", err)
	}
	if waited.Load() {
		t.Fatal("the countdown ran before the refusal")
	}
	s.assertUntouched(t, s.target+".away")
}

// TestDBNukeSplitRecheckAfterCountdown: the drive goes missing during the
// countdown; the check repeated after it refuses before the first removal.
func TestDBNukeSplitRecheckAfterCountdown(t *testing.T) {
	t.Parallel()

	s := newSplitDataDir(t)
	err := s.nuke(t, func() { s.removeDrive(t) })
	if !errors.Is(err, storer.ErrNukeRefused) {
		t.Fatalf("nuke: %v, want ErrNukeRefused", err)
	}
	s.assertUntouched(t, s.target+".away")
}

// TestDBNukeSplitForgetOverlay: --forget-overlay keeps its meaning with a
// link: the statestore and stamper store are emptied, the link is kept and
// its target emptied.
func TestDBNukeSplitForgetOverlay(t *testing.T) {
	t.Parallel()

	s := newSplitDataDir(t)
	statestore := filepath.Join(s.dataDir, "statestore")
	if err := os.Mkdir(statestore, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(statestore, "CURRENT"), "x")

	if err := s.nuke(t, func() {}, "--forget-overlay"); err != nil {
		t.Fatal(err)
	}
	s.assertKeptAndEmptied(t)
	for _, dir := range []string{statestore, filepath.Join(s.dataDir, "stamperstore")} {
		if got := dirEntries(t, dir); len(got) != 0 {
			t.Fatalf("%s still holds %v", dir, got)
		}
	}
}

// TestDBNukeSplitForgetStamps: --forget-stamps keeps its meaning with a
// link: the statestore is nuked in place and the stamper store emptied.
func TestDBNukeSplitForgetStamps(t *testing.T) {
	t.Parallel()

	s := newSplitDataDir(t)
	if err := s.nuke(t, func() {}, "--forget-stamps"); err != nil {
		t.Fatal(err)
	}
	s.assertKeptAndEmptied(t)
	if got := dirEntries(t, filepath.Join(s.dataDir, "stamperstore")); len(got) != 0 {
		t.Fatalf("the stamper store still holds %v", got)
	}
	if got := dirEntries(t, filepath.Join(s.dataDir, "statestore")); len(got) == 0 {
		t.Fatal("the statestore was removed instead of nuked in place")
	}
}

// TestDBNukeLinkToParentRefused: localstore/sharky linked to "..", the data
// directory, with no split record. Nuke refuses before the countdown and
// removes nothing: keys, statestore and stamper store stay.
func TestDBNukeLinkToParentRefused(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	localstore := filepath.Join(dataDir, "localstore")
	for _, dir := range []string{"keys", "statestore", "stamperstore", "localstore/indexstore"} {
		if err := os.MkdirAll(filepath.Join(dataDir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{
		filepath.Join(dataDir, "keys", "swarm.key"),
		filepath.Join(dataDir, "statestore", "CURRENT"),
		filepath.Join(dataDir, "stamperstore", "CURRENT"),
		filepath.Join(localstore, "indexstore", "CURRENT"),
	}
	for _, p := range keep {
		mustWrite(t, p, "x")
	}
	if err := os.Symlink("..", filepath.Join(localstore, "sharky")); err != nil {
		t.Fatal(err)
	}

	var waited atomic.Bool
	err := newCommand(t,
		cmd.WithArgs("db", "nuke", "--data-dir", dataDir),
		cmd.WithNukeCountdown(func() { waited.Store(true) }),
	).Execute()
	if !errors.Is(err, storer.ErrNukeRefused) {
		t.Fatalf("nuke: %v, want ErrNukeRefused", err)
	}
	if waited.Load() {
		t.Fatal("the countdown ran before the refusal")
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a refused nuke removed %s: %v", p, err)
		}
	}
}
