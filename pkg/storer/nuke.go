// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ethersphere/bee/v2/pkg/log"
)

// ErrNukeRefused is returned when bee db nuke refuses to remove the
// localstore directory: a split store whose chunk-store drive is missing,
// incomplete or replaced by an empty mount point, or a chunk-store link
// whose target nuke must not empty (wasp #893). Nothing has been removed
// when it is returned.
var ErrNukeRefused = errors.New("refusing to nuke")

// maxLinkHops bounds the link-by-link resolution of a dangling link, as the
// kernel bounds symbolic link loops.
const maxLinkHops = 40

// NukeOptions configures the localstore part of bee db nuke.
type NukeOptions struct {
	Logger log.Logger
	// DeviceOf returns the device number (st_dev) of the file system that
	// holds path, following symbolic links, like os.Stat. Nil uses the real
	// reader; tests replace it to simulate separate drives without mounts.
	DeviceOf func(path string) (uint64, error)

	// lstat replaces os.Lstat for the sharky path, so tests can present
	// a Windows junction on any system.
	lstat func(path string) (fs.FileInfo, error)
	// afterIndexRemoved is called after indexstore is removed and before
	// anything else. An error stops the nuke there, as a crash would.
	afterIndexRemoved func() error
	// beforeRemoveEntry is called right before each entry of a kept target
	// is checked for the last time and removed, so tests can change the
	// directory at that point.
	beforeRemoveEntry func(name string)
}

// sharkyKind is what nuke does with the sharky path, decided before any
// removal and carried into Remove.
type sharkyKind int

const (
	sharkyNone     sharkyKind = iota // nothing at the sharky path
	sharkyPlain                      // a plain directory or file: removed
	sharkyLink                       // a link or junction: kept, target emptied
	sharkyDangling                   // a link to nothing: kept, warning
	sharkyMount                      // a mount point: kept and emptied
)

// LocalstoreNuke removes the localstore directory's contents for bee db
// nuke. A sharky path that is a symbolic link, a Windows junction or a
// mount point is kept and its target emptied, instead of removed (wasp
// #893; spec "bee db nuke on a split node" in
// docs/experiments/prefix-placement/spec.md).
//
// Use: NewLocalstoreNuke makes the decision before the countdown; Check
// makes it again after the countdown; Remove acts on the last decision.
type LocalstoreNuke struct {
	logger            log.Logger
	dir               string
	indexDir          string
	sharkyDir         string
	seams             *storageCheckSeams
	lstat             func(string) (fs.FileInfo, error)
	afterIndexRemoved func() error
	beforeRemoveEntry func(name string)

	kind   sharkyKind
	target string // what is emptied (sharkyLink, sharkyMount) or named (sharkyDangling)
	// targetInfo is the Lstat of target when the decision was made. Remove
	// empties target only if it is still that same directory.
	targetInfo fs.FileInfo
}

// NewLocalstoreNuke prepares the nuke of the localstore directory dir and
// makes the decision. It removes nothing. A refusal wraps ErrNukeRefused.
func NewLocalstoreNuke(dir string, opts NukeOptions) (*LocalstoreNuke, error) {
	logger := opts.Logger
	if logger == nil {
		logger = log.Noop
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	lstat := opts.lstat
	if lstat == nil {
		lstat = os.Lstat
	}
	n := &LocalstoreNuke{
		logger:            logger.WithName(loggerName).Register(),
		dir:               dir,
		indexDir:          filepath.Join(dir, indexPath),
		sharkyDir:         filepath.Join(dir, sharkyPath),
		seams:             &storageCheckSeams{deviceOf: opts.DeviceOf},
		lstat:             lstat,
		afterIndexRemoved: opts.afterIndexRemoved,
		beforeRemoveEntry: opts.beforeRemoveEntry,
	}
	if err := n.Check(); err != nil {
		return nil, err
	}
	return n, nil
}

// Check makes the decision, and Remove acts on the last one. Call it again
// after the countdown, because the drive can be unmounted while nuke waits.
//
// First it decides what to do with the sharky path, and refuses when a link
// does not resolve to a directory, or resolves to a directory whose emptying
// would delete more than the chunk store (see checkTarget).
//
// Then, only when the split record indexstore/.storage-split exists,
// whether or not it parses, it refuses unless the sharky path resolves (not
// a dangling link), its target is not on the device of indexstore
// (start-up rule 1) and it holds all shard files. Device numbers alone
// cannot tell an unmounted mount point from a plain sharky directory, which
// is why the record gates this part.
func (n *LocalstoreNuke) Check() error {
	if err := n.classify(); err != nil {
		return err
	}

	_, err := os.Lstat(filepath.Join(n.indexDir, splitRecordName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check for the split record: %w", err)
	}

	switch n.kind {
	case sharkyNone:
		return n.splitRefusal(n.sharkyDir, "does not exist")
	case sharkyDangling:
		return n.splitRefusal(n.target, "is a dangling link")
	case sharkyPlain:
		if fi, err := os.Stat(n.sharkyDir); err == nil && !fi.IsDir() {
			return n.splitRefusal(n.sharkyDir, "is not a directory")
		}
	}

	switch indexDev, err := n.seams.device(n.indexDir); {
	case errors.Is(err, errDeviceUnsupported):
		// No device numbers on this system: only the shard test applies,
		// as in the start-up check.
	case err != nil:
		return fmt.Errorf("read the device of %s: %w", n.indexDir, err)
	default:
		sharkyDev, err := n.seams.device(n.sharkyDir)
		if err != nil {
			return fmt.Errorf("read the device of %s: %w", n.sharkyDir, err)
		}
		if sharkyDev == indexDev {
			return n.splitRefusal(n.resolved(), "is on the device of indexstore")
		}
	}

	shards, err := inspectShards(n.sharkyDir, true)
	if err != nil {
		return err
	}
	if shards.present < sharkyNoOfShards {
		return n.splitRefusal(n.resolved(), fmt.Sprintf("does not hold all %d shard files", sharkyNoOfShards))
	}
	return nil
}

// classify decides what Remove does with the sharky path and sets n.kind
// and n.target.
func (n *LocalstoreNuke) classify() error {
	n.kind, n.target, n.targetInfo = sharkyNone, "", nil

	fi, err := n.lstat(n.sharkyDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stat %s: %w", n.sharkyDir, err)
	}

	// resolves is false only when the path points at nothing.
	stat, statErr := os.Stat(n.sharkyDir)
	resolves := statErr == nil
	if !resolves && !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", n.sharkyDir, statErr)
	}

	// A symbolic link, or, on Windows since Go 1.23, a directory junction or
	// mounted folder, which Lstat reports as irregular rather than as a link.
	symlink := fi.Mode()&fs.ModeSymlink != 0
	junction := !symlink && fi.Mode()&fs.ModeIrregular != 0 && resolves && stat.IsDir()
	if symlink || junction {
		if !resolves {
			n.kind, n.target = sharkyDangling, n.danglingTarget()
			return nil
		}
		if !stat.IsDir() {
			return n.targetRefusal(n.resolved(), "is not a directory")
		}
		target, err := n.linkTarget(junction)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", n.sharkyDir, err)
		}
		if err := n.checkTarget(target); err != nil {
			return err
		}
		return n.keepTarget(sharkyLink, target)
	}

	if fi.IsDir() {
		mount, err := n.isMountPoint()
		if err != nil {
			return err
		}
		if mount {
			// The mount point is the sharky path itself, inside localstore:
			// the one place under localstore that nuke empties.
			return n.keepTarget(sharkyMount, n.sharkyDir)
		}
	}
	n.kind = sharkyPlain
	return nil
}

// linkTarget resolves the sharky link to the directory it points at.
// filepath.EvalSymlinks does not follow a Windows junction, which Lstat
// reports as irregular, so a junction is read with os.Readlink first.
func (n *LocalstoreNuke) linkTarget(junction bool) (string, error) {
	p := n.sharkyDir
	if junction {
		dest, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(p), dest)
		}
		p = dest
	}
	return filepath.EvalSymlinks(p)
}

// keepTarget records a target that Remove keeps and empties, after the
// content allowlist has passed, together with its identity for Remove.
func (n *LocalstoreNuke) keepTarget(kind sharkyKind, target string) error {
	if err := n.checkContents(target); err != nil {
		return err
	}
	fi, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("stat %s: %w", target, err)
	}
	n.kind, n.target, n.targetInfo = kind, target, fi
	return nil
}

// checkTarget refuses a link target whose emptying would delete more than
// the chunk store: the file system root, the data directory, localstore or
// indexstore, anything inside one of them, and any directory that holds the
// data directory. It compares file identity (os.SameFile), not path
// strings, so a second spelling of the same directory (a different letter
// case on a case-insensitive file system, a firmlink, a bind mount, a
// junction) is caught. The content allowlist in checkContents is the
// primary guard; this is a second one.
func (n *LocalstoreNuke) checkTarget(target string) error {
	target = filepath.Clean(target)
	targetInfo, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("stat %s: %w", target, err)
	}
	if filepath.Dir(target) == target {
		return n.targetRefusal(target, "is the root of the file system")
	}
	if root, err := os.Stat(filepath.VolumeName(target) + string(filepath.Separator)); err == nil && os.SameFile(targetInfo, root) {
		return n.targetRefusal(target, "is the root of the file system")
	}

	dataDir := filepath.Dir(n.dir)
	type protected struct {
		name string
		info fs.FileInfo
	}
	var guarded []protected
	for _, p := range []struct{ path, name string }{
		{dataDir, "the data directory"},
		{n.dir, "the localstore directory"},
		{n.indexDir, "the indexstore directory"},
	} {
		// A directory that does not exist (indexstore after an interrupted
		// nuke) cannot be emptied by mistake.
		if fi, err := os.Stat(p.path); err == nil {
			guarded = append(guarded, protected{p.name + " " + p.path, fi})
		}
	}

	// The target and each of its ancestors: "is" and "is inside".
	for p := target; ; p = filepath.Dir(p) {
		if fi, err := os.Stat(p); err == nil {
			for _, g := range guarded {
				if os.SameFile(fi, g.info) {
					if p == target {
						return n.targetRefusal(target, "is "+g.name)
					}
					return n.targetRefusal(target, "is inside "+g.name)
				}
			}
		}
		if filepath.Dir(p) == p {
			break
		}
	}

	// The data directory's ancestors: "holds". Walked as given, absolute
	// and with links resolved.
	starts := []string{dataDir}
	if resolved, err := filepath.EvalSymlinks(dataDir); err == nil {
		starts = append(starts, resolved)
	}
	for _, start := range starts {
		for p := filepath.Dir(start); ; p = filepath.Dir(p) {
			if fi, err := os.Stat(p); err == nil && os.SameFile(fi, targetInfo) {
				return n.targetRefusal(target, "holds the data directory "+dataDir)
			}
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	return nil
}

// Top-level entries that nuke may find in a chunk store. The files sharky
// and the recovery write, and operating-system metadata files, are removed
// when the target is emptied; the file system's own directories at a mount
// root are left in place. Anything else makes nuke refuse.
var (
	// chunkStoreFile matches sharky's shard and free-slot files.
	chunkStoreFile = regexp.MustCompile(`^(shard|free)_[0-9]{3,}$`)
	// chunkStoreFiles are the other files the recovery and the prefix mode
	// (#894) write into the chunk store.
	chunkStoreFiles = map[string]bool{
		sharkyDirtyFileName:               true,
		layoutFileName:                    true,
		layoutFileName + recordTempSuffix: true,
	}
	// osMetadataFiles are removed with the chunk store.
	osMetadataFiles = map[string]bool{
		".DS_Store":   true,
		"Thumbs.db":   true,
		"desktop.ini": true,
	}
	// fileSystemDirs belong to the file system at a mount root and are
	// left in place.
	fileSystemDirs = map[string]bool{
		"lost+found":                true,
		"System Volume Information": true,
		"$RECYCLE.BIN":              true,
	}
)

// maxListedEntries bounds the entries a content refusal names.
const maxListedEntries = 5

// checkContents is the content allowlist, the primary guard against
// emptying the wrong directory: nuke empties a kept target only when every
// entry at its top level is a chunk-store file or known file-system or
// operating-system metadata. It does not depend on how the path is
// spelled. An empty target passes.
func (n *LocalstoreNuke) checkContents(target string) error {
	entries, err := os.ReadDir(target)
	if err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	var unexpected []string
	for _, e := range entries {
		if !allowedEntry(e) {
			unexpected = append(unexpected, e.Name())
		}
	}
	if len(unexpected) == 0 {
		return nil
	}
	sort.Strings(unexpected)
	listed, more := unexpected, ""
	if len(listed) > maxListedEntries {
		more = fmt.Sprintf(" and %d more", len(listed)-maxListedEntries)
		listed = listed[:maxListedEntries]
	}
	return fmt.Errorf("%w: %s, which nuke would empty as the chunk store behind %s, "+
		"holds entries that are not chunk-store files: %s%s; nuke empties only a "+
		"directory that holds nothing but chunk-store files. Check the directory; if "+
		"it is the chunk store and nothing else, empty it by hand with "+
		"find %s -mindepth 1 -delete, then run nuke again",
		ErrNukeRefused, target, n.sharkyDir, strings.Join(listed, ", "), more, target)
}

// allowedEntry reports whether a top-level entry of a chunk store is one
// nuke may meet there.
func allowedEntry(e fs.DirEntry) bool {
	return allowedMode(e.Name(), e.Type())
}

// allowedMode reports whether name, with the file type in mode (as Lstat
// or a directory listing gives it), is an entry nuke may meet in a chunk
// store: a regular file for the files it removes, a directory for the file
// system's own directories it keeps.
func allowedMode(name string, mode fs.FileMode) bool {
	switch {
	case chunkStoreFile.MatchString(name), chunkStoreFiles[name], osMetadataFiles[name]:
		return mode.IsRegular()
	case fileSystemDirs[name]:
		return mode.IsDir()
	}
	return false
}

func (n *LocalstoreNuke) splitRefusal(target, reason string) error {
	return fmt.Errorf("%w: indexstore/%s records that the chunk store is on a separate "+
		"device, but %s (resolved to %s) %s; mount the chunk-store drive and run nuke "+
		"again, or if the drive is gone for good, follow 'If the drive is gone for good' "+
		"in the operator documentation (tidy the link or fstab line, delete "+
		"indexstore/%s, then nuke)",
		ErrNukeRefused, splitRecordName, n.sharkyDir, target, reason, splitRecordName)
}

func (n *LocalstoreNuke) targetRefusal(target, reason string) error {
	return fmt.Errorf("%w: %s is a link that resolves to %s, which %s; nuke empties the "+
		"target of a chunk-store link, and emptying this one would delete more than "+
		"the chunk store; point the link at a directory that holds only the chunk "+
		"store, or remove the link, and run nuke again",
		ErrNukeRefused, n.sharkyDir, target, reason)
}

// Remove removes the localstore directory's contents: indexstore first, and
// with it both record files, then every other entry except sharky, then
// sharky. Because indexstore goes first, an interrupted nuke leaves no
// record, and a rerun with the drive present empties the kept link or mount
// point as usual.
//
// What happens to sharky is the decision of the last Check, not a new
// reading: a plain directory is removed; a link, junction or mount point is
// kept and its target emptied, hidden entries included, and is never
// removed; a dangling link is kept, with a warning naming its target.
func (n *LocalstoreNuke) Remove() error {
	if err := os.RemoveAll(n.indexDir); err != nil {
		return fmt.Errorf("delete %s: %w", indexPath, err)
	}
	if n.afterIndexRemoved != nil {
		if err := n.afterIndexRemoved(); err != nil {
			return err
		}
	}

	names, err := readDirNames(n.dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == indexPath || name == sharkyPath {
			continue
		}
		if err := os.RemoveAll(filepath.Join(n.dir, name)); err != nil {
			return fmt.Errorf("delete %s: %w", name, err)
		}
	}

	switch n.kind {
	case sharkyPlain:
		if err := os.RemoveAll(n.sharkyDir); err != nil {
			return fmt.Errorf("delete %s: %w", sharkyPath, err)
		}
	case sharkyLink:
		if err := n.sameTarget(); err != nil {
			return err
		}
		if err := n.emptyDir(n.target); err != nil {
			return fmt.Errorf("empty %s: %w", n.target, err)
		}
		n.logger.Info("kept the chunk store link and emptied its target", "link", n.sharkyDir, "target", n.target)
	case sharkyMount:
		if err := n.sameTarget(); err != nil {
			return err
		}
		if err := n.emptyDir(n.target); err != nil {
			return fmt.Errorf("empty %s: %w", n.target, err)
		}
		n.logger.Info("kept the chunk store mount point and emptied it", "path", n.target)
	case sharkyDangling:
		n.logger.Warning("the chunk store link points at nothing; kept the link and did "+
			"not empty its target. When the drive returns, empty the target completely "+
			"before the next start",
			"link", n.sharkyDir, "target", n.target,
			"remedy", fmt.Sprintf("find %s -mindepth 1 -delete", n.target))
	}
	return nil
}

// sameTarget checks, right before the target is emptied, that it is still
// the directory the decision examined: not swapped for another directory,
// and not replaced by a symbolic link, which is never followed here.
func (n *LocalstoreNuke) sameTarget() error {
	fi, err := os.Lstat(n.target)
	if err != nil {
		return fmt.Errorf("stat %s: %w", n.target, err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !os.SameFile(fi, n.targetInfo) {
		return fmt.Errorf("%w: %s changed after it was checked; nothing in it was "+
			"removed. Check it and run nuke again", ErrNukeRefused, n.target)
	}
	return nil
}

// isMountPoint reports whether the sharky directory is on another device
// than the localstore directory that holds it.
func (n *LocalstoreNuke) isMountPoint() (bool, error) {
	parentDev, err := n.seams.device(n.dir)
	switch {
	case errors.Is(err, errDeviceUnsupported):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the device of %s: %w", n.dir, err)
	}
	sharkyDev, err := n.seams.device(n.sharkyDir)
	if err != nil {
		return false, fmt.Errorf("read the device of %s: %w", n.sharkyDir, err)
	}
	return sharkyDev != parentDev, nil
}

// resolved names what the sharky path resolves to, for messages.
func (n *LocalstoreNuke) resolved() string {
	if r, err := filepath.EvalSymlinks(n.sharkyDir); err == nil {
		return r
	}
	return n.sharkyDir
}

// danglingTarget names the target of a link that points at nothing.
// filepath.EvalSymlinks fails there, so the link is followed link by link
// with os.Readlink, a relative link resolved against the directory that
// holds it, up to the first path that does not exist. A failure to resolve
// is never fatal: the link itself is named then.
func (n *LocalstoreNuke) danglingTarget() string {
	cur := n.sharkyDir
	for range maxLinkHops {
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return cur
		}
		if err != nil {
			return n.sharkyDir
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			return cur
		}
		dest, err := os.Readlink(cur)
		if err != nil {
			return n.sharkyDir
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(cur), dest)
		}
		cur = dest
	}
	return n.sharkyDir
}

// emptyDir removes the chunk-store and metadata files of dir, hidden ones
// included, keeps the file system's own directories, and keeps dir. The
// content allowlist was checked before the countdown and after it, but the
// directory can change after that, so every entry is checked again: all of
// them first, then each one right before it is removed. A removable entry
// must still be a regular file, and is removed with os.Remove, never
// os.RemoveAll. On any other entry emptyDir stops at once, removes nothing
// more, and names the entry.
func (n *LocalstoreNuke) emptyDir(dir string) error {
	names, err := readDirNames(dir)
	if err != nil {
		return err
	}
	sort.Strings(names)
	check := func(name string) (keep bool, err error) {
		p := filepath.Join(dir, name)
		fi, err := os.Lstat(p)
		if err != nil {
			return false, fmt.Errorf("stat %s: %w", p, err)
		}
		if !allowedMode(name, fi.Mode()) {
			return false, fmt.Errorf("%w: %s changed after it was checked and now holds %s, "+
				"which is not a chunk-store file; stopped without removing anything more. "+
				"Check the directory and run nuke again", ErrNukeRefused, dir, name)
		}
		return fileSystemDirs[name], nil
	}
	for _, name := range names {
		if _, err := check(name); err != nil {
			return err
		}
	}
	for _, name := range names {
		if n.beforeRemoveEntry != nil {
			n.beforeRemoveEntry(name)
		}
		keep, err := check(name)
		if err != nil {
			return err
		}
		if keep {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// readDirNames returns the names in dir, or none when dir does not exist.
func readDirNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(0)
	return names, errors.Join(err, f.Close())
}
