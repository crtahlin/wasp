// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer

import (
	"strings"
	"testing"
)

// FuzzParseRecord feeds arbitrary bytes to the record parser of the start-up
// check (wasp #892). A record is read from disk at every start, so a damaged
// file must give an error, never a panic, and an accepted record must carry
// the one known version.
func FuzzParseRecord(f *testing.F) {
	f.Add([]byte("version=1\nindex_dev=2049\nsharky_dev=2065\n"))
	f.Add([]byte("version=1\nmode=prefix\n"))
	f.Add([]byte(""))
	f.Add([]byte("\n\n"))
	f.Add([]byte("version=2\n"))
	f.Add([]byte("mode=prefix\nversion=1\n"))
	f.Add([]byte("version=1\n=x\n"))
	f.Add([]byte("version=1\r\nmode=arrival\r\n"))
	// Found by this target: a repeated key overwrote the version.
	f.Add([]byte("version=1\nversion="))

	f.Fuzz(func(t *testing.T, data []byte) {
		fields, err := parseRecord(data)
		if err != nil {
			return
		}
		if fields["version"] != recordVersion {
			t.Fatalf("accepted a record with version %q", fields["version"])
		}
		for k := range fields {
			if k == "" || strings.ContainsAny(k, "\n") {
				t.Fatalf("accepted an invalid key %q", k)
			}
		}
		// The validators must not panic on whatever the parser accepts.
		_ = validateSplitRecord(fields)
		_ = validateModeRecord(fields)
	})
}
