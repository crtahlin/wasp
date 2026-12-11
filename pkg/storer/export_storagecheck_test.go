// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

// Names of the record files of the start-up check (wasp #892).
const (
	SplitRecordName  = splitRecordName
	ModeRecordName   = modeRecordName
	LayoutFileName   = layoutFileName
	RecordTempSuffix = recordTempSuffix
)

// IndexDirHasData exposes the engine guard's data test, which must ignore the
// record files.
var IndexDirHasData = indexDirHasData

// SetStorageCheckSeams replaces the device reader and the record writer's
// crash points of the start-up check, so tests can simulate stores on two
// devices, a missing drive, renumbering and a crash without real mounts.
// A nil function keeps the real one.
func SetStorageCheckSeams(o *Options, deviceOf func(string) (uint64, error), afterWriteStep func(name, step string) error) {
	o.storageSeams = &storageCheckSeams{deviceOf: deviceOf, afterWriteStep: afterWriteStep}
}

// SetPrefixRequested sets the placement-mode setting of #894, which the stale
// chunk store rule reads.
func SetPrefixRequested(o *Options, v bool) {
	o.prefixRequested = v
}
