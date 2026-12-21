// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package layoutscan reads the chunk layout of a stopped node's index store:
// the chunkBin entries of the reserve and the sharky location of every chunk in
// retrievalIdx. It exists for offline analysis tools, such as the prefix
// placement layout analyzer (docs/experiments/prefix-placement), and is not
// used by the node.
//
// The store is opened read-only. It is meant to be pointed at a copy of an
// index store taken while the node was stopped, never at a live node's
// directory. Both engines take the store's LOCK file while it is open, so
// Open fails while a running node, or any other writer, holds the store. If
// the copy has no LOCK file, the engine creates an empty one; that is the
// only file a read-only open writes.
package layoutscan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethersphere/bee/v2/pkg/sharky"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/leveldbstore"
	"github.com/ethersphere/bee/v2/pkg/storage/pebblestore"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/chunkstore"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/reserve"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// Engine names, as written in the index store's .storage-engine marker.
const (
	EngineLevelDB = "leveldb"
	EnginePebble  = "pebble"
)

const engineMarker = ".storage-engine"

// ErrNoStore is returned when the directory holds no index store.
var ErrNoStore = errors.New("layoutscan: directory holds no index store")

// Store is a read-only handle on an index store.
type Store struct {
	st     storage.Store
	engine string
	dirty  bool
}

// Dirty reports whether goleveldb recorded that the last writer of the store
// did not close it cleanly. A copy taken from a node that was still running,
// or that crashed, shows this. Pebble keeps no such record, so it is always
// false for pebble.
func (s *Store) Dirty() bool { return s.dirty }

// Engine returns the engine the store was opened with.
func (s *Store) Engine() string { return s.engine }

// Close closes the store.
func (s *Store) Close() error { return s.st.Close() }

// DetectEngine returns the engine of the index store in dir, by the same rule
// the storer uses: the marker file if present, otherwise goleveldb for a
// directory that holds data (a store from before engine markers).
func DetectEngine(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, engineMarker))
	if err == nil {
		engine := strings.TrimSpace(string(b))
		switch engine {
		case EngineLevelDB, EnginePebble:
			return engine, nil
		default:
			return "", fmt.Errorf("layoutscan: unknown engine %q in marker", engine)
		}
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("layoutscan: read engine marker: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("layoutscan: read directory: %w", err)
	}
	for _, e := range entries {
		if e.Name() != engineMarker {
			return EngineLevelDB, nil
		}
	}
	return "", ErrNoStore
}

// Open opens the index store in dir read-only. engine may be empty, in which
// case it is detected with DetectEngine.
func Open(dir, engine string) (*Store, error) {
	if engine == "" {
		var err error
		if engine, err = DetectEngine(dir); err != nil {
			return nil, err
		}
	}
	switch engine {
	case EnginePebble:
		o := pebblestore.DefaultOptions()
		o.ReadOnly = true
		st, err := pebblestore.New(dir, o)
		if err != nil {
			return nil, fmt.Errorf("layoutscan: open pebble read-only: %w", err)
		}
		return &Store{st: st, engine: engine}, nil
	case EngineLevelDB:
		st, dirty, err := leveldbstore.New(dir, &opt.Options{ReadOnly: true})
		if err != nil {
			return nil, fmt.Errorf("layoutscan: open leveldb read-only: %w", err)
		}
		return &Store{st: st, engine: engine, dirty: dirty}, nil
	default:
		return nil, fmt.Errorf("layoutscan: unknown engine %q", engine)
	}
}

// BinEntry is one chunkBin entry: a reserve chunk with one of its stamps. A
// chunk stored under several stamps has several entries.
type BinEntry struct {
	Bin       uint8
	BinID     uint64
	Address   swarm.Address
	BatchID   []byte
	ChunkType swarm.ChunkType
}

// WalkChunkBin calls fn for every chunkBin entry with a bin of at least
// minBin, in key order: by bin, then by bin ID. This is the order in which the
// redistribution sampler walks the reserve. fn returning true stops the walk.
func (s *Store) WalkChunkBin(minBin uint8, fn func(BinEntry) (bool, error)) error {
	return s.st.Iterate(storage.Query{
		Factory:       func() storage.Item { return &reserve.ChunkBinItem{} },
		Prefix:        binPrefix(minBin),
		PrefixAtStart: true,
	}, func(r storage.Result) (bool, error) {
		it := r.Entry.(*reserve.ChunkBinItem)
		return fn(BinEntry{
			Bin:       it.Bin,
			BinID:     it.BinID,
			Address:   it.Address,
			BatchID:   it.BatchID,
			ChunkType: it.ChunkType,
		})
	})
}

// binPrefix is the chunkBin ID of (bin, bin ID 0), the first possible key of
// a bin. It matches the key layout of reserve.ChunkBinItem.ID.
func binPrefix(bin uint8) string {
	b := make([]byte, 9)
	b[0] = bin
	return string(b)
}

// RetrievalEntry is one retrievalIdx entry: where a stored chunk's data sits.
type RetrievalEntry struct {
	Address   swarm.Address
	Timestamp uint64
	Location  sharky.Location
	RefCnt    uint32
}

// WalkRetrieval calls fn for every retrievalIdx entry, in key order, which is
// ascending address order. This covers every chunk in sharky: reserve, cache,
// uploads and pinned chunks.
func (s *Store) WalkRetrieval(fn func(RetrievalEntry) error) error {
	return chunkstore.IterateItems(s.st, func(it *chunkstore.RetrievalIndexItem) error {
		return fn(RetrievalEntry{
			Address:   it.Address,
			Timestamp: it.Timestamp,
			Location:  it.Location,
			RefCnt:    it.RefCnt,
		})
	})
}
