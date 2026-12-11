// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

// SetNukeInterrupt makes the nuke stop with err right after it removed
// indexstore, as a crash or a failed removal at that point would.
func SetNukeInterrupt(o *NukeOptions, err error) {
	o.afterIndexRemoved = func() error { return err }
}
