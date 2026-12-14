// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWriteFile(t *testing.T) {
	t.Parallel()

	var b bytes.Buffer
	writeFile(&b, "shard_007", 8192, []fileExtent{
		{logical: 0, physical: 1_048_576, length: 4096},
		{logical: 4096, physical: 9_437_184, length: 4096, flags: 1 | fiemapExtentUnwritten},
	})
	want := "file shard_007 size 8192\n" +
		"extent shard_007 0 1048576 4096 0\n" +
		"extent shard_007 4096 9437184 4096 2049 unwritten\n"
	if b.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestShardFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"shard_001", "shard_000", "free_000", "shard_1", "shard_0000", ".DS_Store"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "shard_002"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := shardFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"shard_000", "shard_001"}) {
		t.Fatalf("got %v", got)
	}
	if _, err := shardFiles(t.TempDir()); err == nil {
		t.Fatal("empty directory: want an error")
	}
}
