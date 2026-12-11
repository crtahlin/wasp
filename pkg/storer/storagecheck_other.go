// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !unix

package storer

// deviceOf is not available here: the device rules of the start-up check
// are skipped, and no split record is written.
func deviceOf(string) (uint64, error) {
	return 0, errDeviceUnsupported
}

// isDirSyncUnsupported: a directory cannot be fsynced on this system.
func isDirSyncUnsupported(err error) bool {
	return err != nil
}
