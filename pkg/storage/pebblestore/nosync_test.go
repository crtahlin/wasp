// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore_test

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/storage"
)

// An unsynced commit is not waited for, and a later synced commit writes it
// out (wasp #1046, spec "Design after the bench gate", test 2). Pebble's WAL
// is one sequential stream, so a synced commit returns only after every
// record before it is in the file.
//
// The first half assumes that nothing writes Pebble's WAL buffer out between
// the unsynced commit and the copy. Pebble's WAL writer goroutine writes
// every appended byte whenever it is awake, so no other writer may use the
// store here, and the test is not parallel. Run it with -count=50 to check
// that it does not fail at random.
func TestCommitNoSyncIsWrittenOutByALaterCommit(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	t.Cleanup(func() { _ = s.Close() })

	put := func(b storage.Batch, prefix string) {
		t.Helper()
		for i := range 4 {
			if err := b.Put(&walItem{id: prefix + strconv.Itoa(i), val: []byte("value")}); err != nil {
				t.Fatal(err)
			}
		}
	}
	has := func(st storage.Reader, prefix string) (found, missing int) {
		t.Helper()
		for i := range 4 {
			err := st.Get(&walItem{id: prefix + strconv.Itoa(i)})
			switch {
			case err == nil:
				found++
			case errors.Is(err, storage.ErrNotFound):
				missing++
			default:
				t.Fatal(err)
			}
		}
		return found, missing
	}

	b := s.Batch(context.Background())
	nb, ok := b.(interface{ CommitNoSync() error })
	if !ok {
		t.Fatalf("pebblestore batch %T has no CommitNoSync method", b)
	}
	put(b, "unsynced-")
	if err := nb.CommitNoSync(); err != nil {
		t.Fatal(err)
	}
	// The open store sees its own unsynced commit at once.
	if found, _ := has(s, "unsynced-"); found != 4 {
		t.Fatalf("open store has %d of 4 unsynced items, want 4", found)
	}

	if found, _ := has(openCopy(t, dir), "unsynced-"); found != 0 {
		t.Fatalf("copy after CommitNoSync has %d of 4 items, want 0: the commit was synced", found)
	}

	b = s.Batch(context.Background())
	put(b, "synced-")
	if err := b.Commit(); err != nil {
		t.Fatal(err)
	}

	cp := openCopy(t, dir)
	if found, _ := has(cp, "synced-"); found != 4 {
		t.Fatalf("copy after Commit has %d of 4 synced items, want 4", found)
	}
	if found, _ := has(cp, "unsynced-"); found != 4 {
		t.Fatalf("copy after Commit has %d of 4 earlier unsynced items, want 4: a synced commit must write out every record before it", found)
	}
}
