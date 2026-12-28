// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/sharky"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/leveldbstore"
	test "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/cache"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/transaction"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// commitCounts records which commit method each batch of a store was ended
// with.
type commitCounts struct {
	synced, unsynced atomic.Int64
}

// recordingStore hands out batches that record their commits. With noSync
// set the batches implement CommitNoSync, as the Pebble batch does; without
// it they do not, as the goleveldb and in-memory batches do not.
type recordingStore struct {
	storage.BatchStore
	counts *commitCounts
	noSync bool
}

func (s *recordingStore) Batch(ctx context.Context) storage.Batch {
	b := &recordingBatch{Batch: s.BatchStore.Batch(ctx), counts: s.counts}
	if s.noSync {
		return &recordingNoSyncBatch{b}
	}
	return b
}

type recordingBatch struct {
	storage.Batch
	counts *commitCounts
}

func (b *recordingBatch) Commit() error {
	b.counts.synced.Add(1)
	return b.Batch.Commit()
}

type recordingNoSyncBatch struct{ *recordingBatch }

func (b *recordingNoSyncBatch) CommitNoSync() error {
	b.counts.unsynced.Add(1)
	return b.Batch.Commit()
}

func newRecordingStorage(t *testing.T, noSync bool) (transaction.Storage, *commitCounts) {
	t.Helper()
	sharkyStore, err := sharky.New(&dirFS{basedir: t.TempDir()}, 32, swarm.SocMaxChunkSize)
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := leveldbstore.New("", nil)
	if err != nil {
		t.Fatal(err)
	}
	counts := &commitCounts{}
	st := transaction.NewStorage(sharkyStore, &recordingStore{BatchStore: store, counts: counts, noSync: noSync})
	t.Cleanup(func() { _ = st.Close() })
	return st, counts
}

// CommitNoSync asks the batch for an unsynced commit only when that is safe:
// not after a sharky slot was released and not after PutSync, and Commit
// never asks for one (wasp #1046, spec "Design after the bench gate",
// test 3).
func TestCommitNoSync(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	want := func(t *testing.T, counts *commitCounts, synced, unsynced int64) {
		t.Helper()
		if got := counts.synced.Load(); got != synced {
			t.Errorf("synced batch commits = %d, want %d", got, synced)
		}
		if got := counts.unsynced.Load(); got != unsynced {
			t.Errorf("unsynced batch commits = %d, want %d", got, unsynced)
		}
	}

	t.Run("unsynced when nothing is released", func(t *testing.T) {
		t.Parallel()
		st, counts := newRecordingStorage(t, true)

		tx, done := st.NewTransaction(ctx)
		defer done()
		ch := test.GenerateTestRandomChunk()
		if err := tx.IndexStore().Put(&cache.CacheEntryItem{Address: ch.Address(), AccessTimestamp: 1}); err != nil {
			t.Fatal(err)
		}
		if err := tx.ChunkStore().Put(ctx, ch); err != nil {
			t.Fatal(err)
		}
		if err := tx.CommitNoSync(); err != nil {
			t.Fatal(err)
		}
		want(t, counts, 0, 1)

		// The unsynced commit stored the transaction like a synced one.
		if _, err := st.ChunkStore().Get(ctx, ch.Address()); err != nil {
			t.Fatalf("chunk after CommitNoSync: %v", err)
		}
	})

	t.Run("synced when a slot was released", func(t *testing.T) {
		t.Parallel()
		st, counts := newRecordingStorage(t, true)

		ch := test.GenerateTestRandomChunk()
		if err := st.Run(ctx, func(s transaction.Store) error {
			return s.ChunkStore().Put(ctx, ch)
		}); err != nil {
			t.Fatal(err)
		}
		want(t, counts, 1, 0)

		tx, done := st.NewTransaction(ctx)
		defer done()
		// The only reference: the delete releases the chunk's slot.
		if err := tx.ChunkStore().Delete(ctx, ch.Address()); err != nil {
			t.Fatal(err)
		}
		if err := tx.CommitNoSync(); err != nil {
			t.Fatal(err)
		}
		want(t, counts, 2, 0)
	})

	t.Run("synced after PutSync", func(t *testing.T) {
		t.Parallel()
		st, counts := newRecordingStorage(t, true)

		tx, done := st.NewTransaction(ctx)
		defer done()
		ch := test.GenerateTestRandomChunk()
		if err := tx.IndexStore().PutSync(&cache.CacheEntryItem{Address: ch.Address(), AccessTimestamp: 1}); err != nil {
			t.Fatal(err)
		}
		if err := tx.CommitNoSync(); err != nil {
			t.Fatal(err)
		}
		want(t, counts, 1, 0)
	})

	t.Run("synced for a batch without the method", func(t *testing.T) {
		t.Parallel()
		st, counts := newRecordingStorage(t, false)

		tx, done := st.NewTransaction(ctx)
		defer done()
		ch := test.GenerateTestRandomChunk()
		if err := tx.IndexStore().Put(&cache.CacheEntryItem{Address: ch.Address(), AccessTimestamp: 1}); err != nil {
			t.Fatal(err)
		}
		if err := tx.CommitNoSync(); err != nil {
			t.Fatal(err)
		}
		want(t, counts, 1, 0)
	})

	t.Run("Commit is always synced", func(t *testing.T) {
		t.Parallel()
		st, counts := newRecordingStorage(t, true)

		tx, done := st.NewTransaction(ctx)
		defer done()
		ch := test.GenerateTestRandomChunk()
		if err := tx.IndexStore().Put(&cache.CacheEntryItem{Address: ch.Address(), AccessTimestamp: 1}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := st.Run(ctx, func(s transaction.Store) error {
			return s.IndexStore().Put(&cache.CacheEntryItem{Address: ch.Address(), AccessTimestamp: 2})
		}); err != nil {
			t.Fatal(err)
		}
		want(t, counts, 2, 0)
	})

	t.Run("closed store", func(t *testing.T) {
		t.Parallel()
		st, _ := newRecordingStorage(t, true)
		stopper, ok := st.(interface{ StopAdmitting(func(int64)) })
		if !ok {
			t.Fatalf("storage %T cannot stop admitting", st)
		}
		stopper.StopAdmitting(nil)

		tx, done := st.NewTransaction(ctx)
		defer done()
		if err := tx.CommitNoSync(); !errors.Is(err, transaction.ErrClosed) {
			t.Fatalf("CommitNoSync on a closed store = %v, want transaction.ErrClosed", err)
		}
	})
}
