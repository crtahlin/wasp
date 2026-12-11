// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

import "io/fs"

// SetNukeInterrupt makes the nuke stop with err right after it removed
// indexstore, as a crash or a failed removal at that point would.
func SetNukeInterrupt(o *NukeOptions, err error) {
	o.afterIndexRemoved = func() error { return err }
}

// SetNukeLstat replaces os.Lstat for the sharky path, so a test can present
// a Windows junction (reported as irregular since Go 1.23) on any system.
func SetNukeLstat(o *NukeOptions, f func(path string) (fs.FileInfo, error)) {
	o.lstat = f
}

// SetNukeBeforeRemoveEntry calls f right before each entry of a kept target
// is checked for the last time and removed.
func SetNukeBeforeRemoveEntry(o *NukeOptions, f func(name string)) {
	o.beforeRemoveEntry = f
}
