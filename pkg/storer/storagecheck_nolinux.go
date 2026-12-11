// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !linux

package storer

// blockDeviceName is resolved on Linux only.
func blockDeviceName(uint64) string { return "unknown" }
