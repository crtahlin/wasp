// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pebblestore

import (
	"context"
	"fmt"
	"sync"

	"github.com/cockroachdb/pebble"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// Batch implements storage.BatchStore.
func (s *Store) Batch(ctx context.Context) storage.Batch {
	return &Batch{
		ctx:   ctx,
		batch: s.db.NewBatch(),
		store: s,
	}
}

type Batch struct {
	ctx context.Context

	mu    sync.Mutex // mu guards batch and done.
	batch *pebble.Batch
	store *Store
	done  bool
}

func (b *Batch) Put(item storage.Item) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}

	val, err := item.Marshal()
	if err != nil {
		return fmt.Errorf("unable to marshal item: %w", err)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.batch.Set(key(item), val, nil)
}

func (b *Batch) Delete(item storage.Item) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.batch.Delete(key(item), nil)
}

// Commit commits the batch with pebble.Sync, which makes the commit wait
// until the record, and every record before it, is written to the WAL file.
// The store's file system turns the sync that follows into a no-op
// (walWriteFS), so a killed process loses nothing and no fsync is paid
// (wasp #1046).
func (b *Batch) Commit() error {
	return b.commit(pebble.Sync)
}

// CommitNoSync commits the batch with pebble.NoSync: it returns once the
// record is in Pebble's in-memory WAL block, and a killed process loses it
// unless a later Commit, or a full block, has written it out. Only commits
// whose loss is harmless use it, through the CommitNoSync method of the
// storer's transactions (wasp #1046).
func (b *Batch) CommitNoSync() error {
	return b.commit(pebble.NoSync)
}

func (b *Batch) commit(opts *pebble.WriteOptions) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.done {
		return storage.ErrBatchCommitted
	}

	if err := b.batch.Commit(opts); err != nil {
		return fmt.Errorf("unable to commit batch: %w", err)
	}
	// A pebble batch holds a buffer that is only returned to the pool on Close.
	// goleveldb's has nothing to release, so this has no counterpart there and
	// is easy to leave out; leaving it out leaks a buffer per batch.
	if err := b.batch.Close(); err != nil {
		return fmt.Errorf("unable to close batch: %w", err)
	}

	b.done = true
	return nil
}
