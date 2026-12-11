// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux

package storer

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// blockDeviceName resolves st_dev to the kernel's block device name through
// /sys/dev/block, for the start log line. It returns "unknown" when the
// device is not a block device there, for example a network or overlay file
// system.
func blockDeviceName(dev uint64) string {
	target, err := os.Readlink(fmt.Sprintf("/sys/dev/block/%d:%d", unix.Major(dev), unix.Minor(dev)))
	if err != nil {
		return "unknown"
	}
	return filepath.Base(target)
}
