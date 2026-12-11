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

	"github.com/ethersphere/bee/v2/pkg/log"
)

// ErrNukeRefused is returned when bee db nuke refuses to remove a split
// store whose chunk-store drive is missing, incomplete or replaced by an
// empty mount point (wasp #893). Nothing has been removed when it is
// returned.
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

	// afterIndexRemoved is called after indexstore is removed and before
	// anything else. An error stops the nuke there, as a crash would.
	afterIndexRemoved func() error
}

// LocalstoreNuke removes the localstore directory's contents for bee db
// nuke. A sharky path that is a symbolic link or a mount point is kept and
// its target emptied, instead of removed (wasp #893; spec "bee db nuke on a
// split node" in docs/experiments/prefix-placement/spec.md).
//
// Use: NewLocalstoreNuke makes the refusal decision before the countdown;
// Check repeats it after the countdown; Remove removes.
type LocalstoreNuke struct {
	logger            log.Logger
	dir               string
	indexDir          string
	sharkyDir         string
	seams             *storageCheckSeams
	afterIndexRemoved func() error
}

// NewLocalstoreNuke prepares the nuke of the localstore directory dir and
// makes the refusal decision. It removes nothing. A refusal wraps
// ErrNukeRefused.
func NewLocalstoreNuke(dir string, opts NukeOptions) (*LocalstoreNuke, error) {
	logger := opts.Logger
	if logger == nil {
		logger = log.Noop
	}
	n := &LocalstoreNuke{
		logger:            logger.WithName(loggerName).Register(),
		dir:               dir,
		indexDir:          filepath.Join(dir, indexPath),
		sharkyDir:         filepath.Join(dir, sharkyPath),
		seams:             &storageCheckSeams{deviceOf: opts.DeviceOf},
		afterIndexRemoved: opts.afterIndexRemoved,
	}
	if err := n.Check(); err != nil {
		return nil, err
	}
	return n, nil
}

// Check is the refusal decision. It applies only when the split record
// indexstore/.storage-split exists, whether or not it parses: device numbers
// alone cannot tell an unmounted mount point from a plain sharky directory.
// With the record, it refuses unless the sharky path resolves (not a dangling
// link), its target is not on the device of indexstore (start-up rule 1) and
// it holds all shard files. Call it again after the countdown, because the
// drive can be unmounted while nuke waits.
func (n *LocalstoreNuke) Check() error {
	_, err := os.Lstat(filepath.Join(n.indexDir, splitRecordName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check for the split record: %w", err)
	}

	target := n.target()
	fi, err := os.Stat(n.sharkyDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if n.isLink() {
			return n.refusal(target, "is a dangling link")
		}
		return n.refusal(target, "does not exist")
	case err != nil:
		return fmt.Errorf("stat %s: %w", n.sharkyDir, err)
	case !fi.IsDir():
		return n.refusal(target, "is not a directory")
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
			return n.refusal(target, "is on the device of indexstore")
		}
	}

	shards, err := inspectShards(n.sharkyDir, true)
	if err != nil {
		return err
	}
	if shards.present < sharkyNoOfShards {
		return n.refusal(target, fmt.Sprintf("does not hold all %d shard files", sharkyNoOfShards))
	}
	return nil
}

func (n *LocalstoreNuke) refusal(target, reason string) error {
	return fmt.Errorf("%w: indexstore/%s records that the chunk store is on a separate "+
		"device, but %s (resolved to %s) %s; mount the chunk-store drive and run nuke "+
		"again, or if the drive is gone for good, follow 'If the drive is gone for good' "+
		"in the operator documentation (tidy the link or fstab line, delete "+
		"indexstore/%s, then nuke)",
		ErrNukeRefused, splitRecordName, n.sharkyDir, target, reason, splitRecordName)
}

// Remove removes the localstore directory's contents: indexstore first, and
// with it both record files, then every other entry except sharky, then
// sharky. Because indexstore goes first, an interrupted nuke leaves no
// record, and a rerun with the drive present empties the kept link or mount
// point as usual.
//
// A plain sharky directory is removed, as before. A symbolic link is kept
// and its target emptied, hidden entries included; a dangling link is kept,
// and a warning names the target it could not empty. A mount point (a
// directory on another device than the localstore directory, which includes
// a Btrfs subvolume) is kept and emptied.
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
	return n.removeSharky()
}

func (n *LocalstoreNuke) removeSharky() error {
	fi, err := os.Lstat(n.sharkyDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stat %s: %w", n.sharkyDir, err)
	}

	if fi.Mode()&fs.ModeSymlink != 0 {
		if _, err := os.Stat(n.sharkyDir); errors.Is(err, fs.ErrNotExist) {
			target := n.target()
			n.logger.Warning("the chunk store link points at nothing; kept the link and did "+
				"not empty its target. When the drive returns, empty the target completely "+
				"before the next start",
				"link", n.sharkyDir, "target", target,
				"remedy", fmt.Sprintf("find %s -mindepth 1 -delete", target))
			return nil
		}
		target, err := filepath.EvalSymlinks(n.sharkyDir)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", n.sharkyDir, err)
		}
		if err := emptyDir(target); err != nil {
			return fmt.Errorf("empty %s: %w", target, err)
		}
		n.logger.Info("kept the chunk store link and emptied its target", "link", n.sharkyDir, "target", target)
		return nil
	}

	mount, err := n.isMountPoint(fi)
	if err != nil {
		return err
	}
	if mount {
		if err := emptyDir(n.sharkyDir); err != nil {
			return fmt.Errorf("empty %s: %w", n.sharkyDir, err)
		}
		n.logger.Info("kept the chunk store mount point and emptied it", "path", n.sharkyDir)
		return nil
	}

	if err := os.RemoveAll(n.sharkyDir); err != nil {
		return fmt.Errorf("delete %s: %w", sharkyPath, err)
	}
	return nil
}

// isMountPoint reports whether the sharky directory is on another device
// than the localstore directory that holds it.
func (n *LocalstoreNuke) isMountPoint(fi fs.FileInfo) (bool, error) {
	if !fi.IsDir() {
		return false, nil
	}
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

func (n *LocalstoreNuke) isLink() bool {
	fi, err := os.Lstat(n.sharkyDir)
	return err == nil && fi.Mode()&fs.ModeSymlink != 0
}

// target names what the sharky path resolves to, for messages. For a link
// that resolves it is filepath.EvalSymlinks; for a dangling link that fails,
// so the link is followed link by link with os.Readlink, a relative link
// resolved against the directory that holds it, up to the first path that
// does not exist. A failure to resolve is never fatal: the link itself is
// named then.
func (n *LocalstoreNuke) target() string {
	if resolved, err := filepath.EvalSymlinks(n.sharkyDir); err == nil {
		return resolved
	}
	if !n.isLink() {
		return n.sharkyDir
	}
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

// emptyDir removes every entry of dir, hidden entries included, and keeps dir.
func emptyDir(dir string) error {
	names, err := readDirNames(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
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
