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
	"strconv"
	"strings"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/chunkstore"
)

// The record files of a store whose index and chunk store may sit on
// different devices (wasp #892). Both live in the index directory, next to
// .storage-engine, because a record on the chunk-store drive cannot protect
// against that drive being missing. See "Separating the index and chunk
// stores" in docs/experiments/prefix-placement/spec.md.
const (
	// splitRecordName holds the device numbers of indexstore and sharky from
	// the first time the two were seen on different devices.
	splitRecordName = ".storage-split"
	// modeRecordName holds the placement mode of a prefix store. This build
	// only reads it; it is written when a prefix store is created (#894).
	modeRecordName = ".storage-mode"
	// layoutFileName is the layout file in the sharky directory of a prefix
	// store (#894). This build only reads its mode.
	layoutFileName = "layout"
	// recordTempSuffix names the temporary file a record is written through.
	recordTempSuffix = ".tmp"
	// recordVersion is the only record format version this build knows.
	recordVersion = "1"

	placementArrival = "arrival"
	placementPrefix  = "prefix"
)

// ErrChunkStoreRefused is returned when the start-up check refuses to open
// the chunk store, because opening it could destroy data: the chunk-store
// drive is missing, incomplete or replaced by an empty mount point, or a
// record file cannot be read. A restart cannot fix it; the node wraps it in
// its configuration error so that it exits with status 78 (wasp #892).
var ErrChunkStoreRefused = errors.New("refusing to open the chunk store")

// errDeviceUnsupported is returned by the device reader on systems without
// stat(2) device numbers. The device rules are then skipped.
var errDeviceUnsupported = errors.New("device numbers are not available on this system")

// storageCheckSeams lets tests replace the parts of the check that need real
// mounts or a crash. Nil fields use the real implementation.
type storageCheckSeams struct {
	// deviceOf returns the device number (st_dev) of the file system that
	// holds path, following symbolic links, like os.Stat.
	deviceOf func(path string) (uint64, error)
	// afterWriteStep is called after each step of a record write
	// ("synced": the temporary file is written and synced; "renamed": it is
	// renamed into place). An error stops the write there, as a crash would.
	afterWriteStep func(name, step string) error
}

func (s *storageCheckSeams) device(path string) (uint64, error) {
	if s != nil && s.deviceOf != nil {
		return s.deviceOf(path)
	}
	return deviceOf(path)
}

func (s *storageCheckSeams) step(name, step string) error {
	if s != nil && s.afterWriteStep != nil {
		return s.afterWriteStep(name, step)
	}
	return nil
}

// storageCheck is the state of the shared start-up check between the checks
// made before the chunk store opens and the split record written after it.
type storageCheck struct {
	logger    log.Logger
	indexDir  string
	sharkyDir string
	nodeStart bool
	seams     *storageCheckSeams

	hasSplitRecord bool
	devicesKnown   bool
	indexDev       uint64
}

// checkChunkStore is the shared start-up check (wasp #892). It runs after the
// index store is open and before anything is created under the sharky path:
// before the os.Stat and os.Mkdir of the sharky directory, before the
// dirty-start recovery that writes .DIRTY, and before sharky opens its shard
// files with O_CREATE. A refusal leaves no file under the sharky path, so the
// next start cannot find shard files and pass.
//
// It refuses, with an error wrapping ErrChunkStoreRefused, when
//  1. a split record exists and sharky is now on the same device as
//     indexstore;
//  2. a split or mode record exists and the sharky directory is missing or
//     does not hold every shard file;
//  3. the mode record and sharky/layout disagree, or the layout is missing
//     on a prefix store that is not empty;
//
// or when a record cannot be read. A store with no record whose index is
// empty but whose shard files hold data gets a warning, and a refusal only
// when prefix mode is requested or sharky/layout exists. A store with neither
// record, which is every node that never split its stores, is never refused,
// so default behaviour is unchanged (rule 8).
//
// When the check passes, the caller opens the chunk store and then calls
// recordSplit.
func checkChunkStore(basePath string, index storage.Reader, opts *Options) (*storageCheck, error) {
	logger := opts.Logger
	if logger == nil {
		logger = log.Noop
	}
	c := &storageCheck{
		logger:    logger.WithName(loggerName).Register(),
		indexDir:  filepath.Join(basePath, indexPath),
		sharkyDir: filepath.Join(basePath, sharkyPath),
		nodeStart: opts.NodeStart,
		seams:     opts.storageSeams,
	}

	if opts.NodeStart || opts.RemoveRecordTempFiles {
		c.removeTempFiles()
	}

	split, err := readRecord(filepath.Join(c.indexDir, splitRecordName))
	if err != nil {
		return nil, err
	}
	if split != nil {
		if err := validateSplitRecord(split); err != nil {
			return nil, err
		}
	}
	mode, err := readRecord(filepath.Join(c.indexDir, modeRecordName))
	if err != nil {
		return nil, err
	}
	if mode != nil {
		if err := validateModeRecord(mode); err != nil {
			return nil, err
		}
	}
	c.hasSplitRecord = split != nil

	switch dev, err := c.seams.device(c.indexDir); {
	case err == nil:
		c.indexDev = dev
		c.devicesKnown = true
	case errors.Is(err, errDeviceUnsupported):
	default:
		return nil, fmt.Errorf("read the device of %s: %w", c.indexDir, err)
	}

	sharkyExists := false
	if fi, err := os.Stat(c.sharkyDir); err == nil {
		sharkyExists = fi.IsDir()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("stat %s: %w", c.sharkyDir, err)
	}

	// Rule 1: the split record says the stores were on two devices, and
	// they are now on one. Comparing the two current numbers means a device
	// renumbered between boots does not cause a false refusal.
	if split != nil && sharkyExists && c.devicesKnown {
		dev, err := c.seams.device(c.sharkyDir)
		if err != nil {
			return nil, fmt.Errorf("read the device of %s: %w", c.sharkyDir, err)
		}
		if dev == c.indexDev {
			return nil, c.splitRefusal()
		}
	}

	shards, err := inspectShards(c.sharkyDir, sharkyExists)
	if err != nil {
		return nil, err
	}

	// Rule 2: a record exists and the chunk store is missing or incomplete.
	if (split != nil || mode != nil) && shards.present < sharkyNoOfShards {
		if split != nil {
			return nil, c.splitRefusal()
		}
		return nil, fmt.Errorf("%w: the index records a prefix store (mode record in "+
			"indexstore/%s), but %s is missing or incomplete; restore the sharky "+
			"directory from a backup, or nuke and resync the node",
			ErrChunkStoreRefused, modeRecordName, c.sharkyDir)
	}

	layoutMode, layoutExists, err := readLayoutMode(c.sharkyDir, sharkyExists)
	if err != nil {
		return nil, err
	}

	// Rule 3: the mode record wins over sharky/layout, and they must agree.
	if mode != nil {
		recorded := mode["mode"]
		refuse := false
		switch {
		case layoutExists:
			refuse = layoutMode != recorded
		case recorded == placementPrefix:
			// A prefix store restored without its layout file. An empty
			// store is exempt: its layout is rewritten instead (#894).
			empty, err := indexEmpty(index)
			if err != nil {
				return nil, err
			}
			refuse = !empty || shards.withData > 0
		}
		if refuse {
			return nil, fmt.Errorf("%w: the mode record in indexstore/%s and %s "+
				"disagree, or the layout file is missing; restore the layout file, "+
				"or if it is lost, nuke and resync",
				ErrChunkStoreRefused, modeRecordName, filepath.Join(c.sharkyDir, layoutFileName))
		}
	}

	// A stale chunk store: no record, an empty index, and shard files with
	// content, for example after a nuke that did not empty a link target.
	if split == nil && mode == nil && shards.withData > 0 {
		empty, err := indexEmpty(index)
		if err != nil {
			return nil, err
		}
		if empty {
			target := c.sharkyDir
			if resolved, err := filepath.EvalSymlinks(c.sharkyDir); err == nil {
				target = resolved
			}
			if opts.prefixRequested || layoutExists {
				return nil, fmt.Errorf("%w: the index is empty but %s holds shard files "+
					"from an earlier store; empty it completely (find %s -mindepth 1 "+
					"-delete) and start again", ErrChunkStoreRefused, target, target)
			}
			c.logger.Warning("the index is empty but the chunk store holds shard files "+
				"from an earlier store; the old layout is kept and its slots are never "+
				"released. To start clean, stop the node, empty the directory completely "+
				"(find <path> -mindepth 1 -delete) and start again",
				"path", target, "shard_files_with_data", shards.withData)
		}
	}

	return c, nil
}

// recordSplit runs once the chunk store has opened. It logs the devices of
// both stores and, the first time they are on different devices, writes the
// split record. A node start refuses when the record cannot be written; a
// tool logs a warning and continues without it.
func (c *storageCheck) recordSplit() error {
	if !c.devicesKnown {
		c.logger.Info("store devices", "index_path", c.indexDir, "index_device", "unknown",
			"sharky_path", c.sharkyDir, "sharky_device", "unknown")
		return nil
	}
	sharkyDev, err := c.seams.device(c.sharkyDir)
	if err != nil {
		return fmt.Errorf("read the device of %s: %w", c.sharkyDir, err)
	}
	split := sharkyDev != c.indexDev
	c.logger.Info("store devices",
		"index_path", c.indexDir,
		"index_st_dev", c.indexDev,
		"index_block_device", blockDeviceName(c.indexDev),
		"sharky_path", c.sharkyDir,
		"sharky_st_dev", sharkyDev,
		"sharky_block_device", blockDeviceName(sharkyDev),
		"separate_devices", split,
	)
	if !split || c.hasSplitRecord {
		return nil
	}

	content := fmt.Sprintf("version=%s\nindex_dev=%d\nsharky_dev=%d\n", recordVersion, c.indexDev, sharkyDev)
	if err := writeRecord(c.indexDir, splitRecordName, []byte(content), c.seams); err != nil {
		if c.nodeStart {
			// Not logged here: the node logs the returned error once.
			return fmt.Errorf("the index and chunk stores are on separate devices but the "+
				"split record indexstore/%s cannot be written: %w", splitRecordName, err)
		}
		c.logger.Warning("the index and chunk stores are on separate devices but the split record "+
			"cannot be written; continuing without it", "file", filepath.Join(c.indexDir, splitRecordName), "error", err)
		return nil
	}
	c.hasSplitRecord = true
	c.logger.Info("the index and chunk stores are on separate devices; wrote the split record",
		"file", filepath.Join(c.indexDir, splitRecordName))
	return nil
}

// splitRefusal is the refusal for rules 1 and 2 when a split record exists.
func (c *storageCheck) splitRefusal() error {
	return fmt.Errorf("%w: the index records that it was on a separate device (split "+
		"record in indexstore/%s), but %s is missing, incomplete or on the index "+
		"device; mount the chunk-store drive, or if the stores were moved onto one "+
		"device on purpose see 'Clearing the split record' in the operator "+
		"documentation; if the drive is gone for good, follow 'If the drive is gone "+
		"for good' under 'bee db nuke on a split node' (tidy the link or fstab line, "+
		"delete indexstore/%s, then nuke and resync)",
		ErrChunkStoreRefused, splitRecordName, c.sharkyDir, splitRecordName)
}

// removeTempFiles deletes temporary files left by a record write that did
// not finish. It never creates anything, so it is safe on a missing drive.
func (c *storageCheck) removeTempFiles() {
	for _, p := range []string{
		filepath.Join(c.indexDir, splitRecordName+recordTempSuffix),
		filepath.Join(c.indexDir, modeRecordName+recordTempSuffix),
		filepath.Join(c.sharkyDir, layoutFileName+recordTempSuffix),
	} {
		err := os.Remove(p)
		switch {
		case err == nil:
			c.logger.Info("removed the temporary file of an unfinished record write", "file", p)
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		default:
			// A dangling sharky link gives ENOTDIR or similar on some
			// systems; nothing was there to remove.
			c.logger.Debug("remove temporary record file", "file", p, "error", err)
		}
	}
}

type shardState struct {
	present  int // shard_NNN files that exist
	withData int // shard_NNN files with a size above 0
}

// inspectShards stats the shard files, 32 stats on a default store.
func inspectShards(sharkyDir string, exists bool) (shardState, error) {
	var s shardState
	if !exists {
		return s, nil
	}
	for i := 0; i < sharkyNoOfShards; i++ {
		fi, err := os.Stat(filepath.Join(sharkyDir, fmt.Sprintf("shard_%03d", i)))
		switch {
		case err == nil:
			s.present++
			if fi.Size() > 0 {
				s.withData++
			}
		case errors.Is(err, fs.ErrNotExist):
		default:
			return s, fmt.Errorf("stat shard file: %w", err)
		}
	}
	return s, nil
}

// indexEmpty reports whether the index has no retrievalIdx entry, with one
// iterator seek.
func indexEmpty(index storage.Reader) (bool, error) {
	if index == nil {
		return true, nil
	}
	empty := true
	err := index.Iterate(storage.Query{
		Factory:      func() storage.Item { return new(chunkstore.RetrievalIndexItem) },
		ItemProperty: storage.QueryItemID,
	}, func(storage.Result) (bool, error) {
		empty = false
		return true, nil
	})
	if err != nil {
		return false, fmt.Errorf("read the retrieval index: %w", err)
	}
	return empty, nil
}

// readLayoutMode reads the mode from sharky/layout, if the file exists.
func readLayoutMode(sharkyDir string, sharkyExists bool) (string, bool, error) {
	if !sharkyExists {
		return "", false, nil
	}
	p := filepath.Join(sharkyDir, layoutFileName)
	data, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read %s: %w", p, err)
	}
	if fields, perr := parseRecord(data); perr == nil {
		return fields["mode"], true, nil
	}
	// An unreadable layout cannot agree with any mode record.
	return "", true, nil
}

// readRecord reads a record file from the index directory. It returns nil
// fields and no error when the file does not exist, and a refusal naming the
// file when it is empty or cannot be parsed.
func readRecord(p string) (map[string]string, error) {
	data, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	fields, err := parseRecord(data)
	if err != nil {
		return nil, recordRefusal(p, err)
	}
	return fields, nil
}

func recordRefusal(p string, err error) error {
	return fmt.Errorf("%w: the record file %s cannot be read (%w); delete %s if the "+
		"stores are known to be in place, and the next start with both stores "+
		"present writes it again", ErrChunkStoreRefused, p, err, filepath.Base(p))
}

// parseRecord parses key=value lines, the first of which must be the version.
func parseRecord(data []byte) (map[string]string, error) {
	fields := make(map[string]string)
	first := true
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("line %q is not key=value", line)
		}
		if first {
			if key != "version" {
				return nil, errors.New("the first line is not the version")
			}
			if value != recordVersion {
				return nil, fmt.Errorf("unknown version %q", value)
			}
			first = false
		}
		if _, dup := fields[key]; dup {
			return nil, fmt.Errorf("key %q appears twice", key)
		}
		fields[key] = value
	}
	if first {
		return nil, errors.New("the file is empty")
	}
	return fields, nil
}

func validateSplitRecord(fields map[string]string) error {
	p := filepath.Join(indexPath, splitRecordName)
	for _, key := range []string{"index_dev", "sharky_dev"} {
		if _, err := strconv.ParseUint(fields[key], 10, 64); err != nil {
			return recordRefusal(p, fmt.Errorf("%s is not a device number", key))
		}
	}
	return nil
}

func validateModeRecord(fields map[string]string) error {
	switch fields["mode"] {
	case placementArrival, placementPrefix:
		return nil
	default:
		return recordRefusal(filepath.Join(indexPath, modeRecordName),
			fmt.Errorf("unknown mode %q", fields["mode"]))
	}
}

// writeRecord writes a record durably: a named temporary file, fsync, a
// rename into place, then an fsync of the directory. Unlike the plain
// os.WriteFile of .storage-engine, a crash at any point leaves either no
// record, or the whole record; a leftover temporary file is removed by the
// next node start or import.
func writeRecord(dir, name string, content []byte, seams *storageCheckSeams) error {
	final := filepath.Join(dir, name)
	tmp := final + recordTempSuffix

	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := seams.step(name, "synced"); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	if err := seams.step(name, "renamed"); err != nil {
		return err
	}
	return syncDir(dir)
}

// syncDir fsyncs a directory so that a rename in it is durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if isDirSyncUnsupported(err) {
		err = nil
	}
	return errors.Join(err, d.Close())
}
