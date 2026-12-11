// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unix

package storer

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// deviceOf returns st_dev of the file system holding path. It uses os.Stat,
// which follows symbolic links, never Lstat: with Lstat a node whose sharky
// path is a link would see the link, which lives on the index device, and
// would never get a split record.
func deviceOf(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("stat %s: %w", path, errDeviceUnsupported)
	}
	return uint64(st.Dev), nil //nolint:unconvert // st.Dev is uint64 on Linux but int32 on darwin
}

// isDirSyncUnsupported reports an fsync error that only means the system
// cannot fsync a directory.
func isDirSyncUnsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP)
}
