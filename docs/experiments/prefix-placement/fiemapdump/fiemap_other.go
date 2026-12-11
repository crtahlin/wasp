// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !linux

package main

import (
	"errors"
	"os"
)

// fiemap is only available on Linux.
func fiemap(*os.File) ([]fileExtent, error) {
	return nil, errors.New("FIEMAP is only available on Linux")
}
