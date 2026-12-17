// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// maxReceiptCacheBytes is the gate of the spec for a full signature cache
// (#969, "The receipt signature cache").
const maxReceiptCacheBytes = 6_000_000

type noBatches struct{}

func (noBatches) Get([]byte) (*postage.Batch, error) { return nil, nil }

func cacheAddr(i int) swarm.Address {
	b := make([]byte, swarm.HashSize)
	binary.BigEndian.PutUint64(b, uint64(i)+1)
	return swarm.NewAddress(b)
}

func heapAlloc() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// TestReceiptCacheMemory fills the cache to its bound twice over and fails
// when it keeps more than the gate.
func TestReceiptCacheMemory(t *testing.T) {
	sig := bytes.Repeat([]byte{9}, signatureLen)
	base := heapAlloc()
	ps := &PushSync{}
	ps.SetRepeatFastPath(noBatches{})
	for i := range 2 * receiptCacheSize {
		ps.cacheSignature(cacheAddr(i), sig)
	}
	used := heapAlloc() - base
	runtime.KeepAlive(ps)
	if n := ps.signatures.Len(); n != receiptCacheSize {
		t.Fatalf("cache holds %d entries, want %d", n, receiptCacheSize)
	}
	t.Logf("full cache: %d entries keep %.2f MB (%.0f bytes per entry)", receiptCacheSize, float64(used)/1e6, float64(used)/receiptCacheSize)
	if used > maxReceiptCacheBytes {
		t.Fatalf("full cache keeps %d bytes, gate %d", used, maxReceiptCacheBytes)
	}
}

// TestReceiptCacheEviction: the least recently used signature leaves first,
// and a hit counts as a use.
func TestReceiptCacheEviction(t *testing.T) {
	t.Parallel()

	ps := &PushSync{}
	ps.SetRepeatFastPath(noBatches{})
	sig := func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, signatureLen) }
	for i := range receiptCacheSize {
		ps.cacheSignature(cacheAddr(i), sig(i))
	}
	// Use entry 0, so entry 1 is now the oldest.
	if _, ok := ps.cachedSignature(cacheAddr(0)); !ok {
		t.Fatal("entry 0 missing")
	}
	ps.cacheSignature(cacheAddr(receiptCacheSize), sig(1))
	if _, ok := ps.cachedSignature(cacheAddr(1)); ok {
		t.Fatal("entry 1 still cached, want it evicted")
	}
	got, ok := ps.cachedSignature(cacheAddr(0))
	if !ok || !bytes.Equal(got, sig(0)) {
		t.Fatalf("entry 0: %x %v", got, ok)
	}
}

// TestReceiptCacheCopies: a returned signature is a copy, so a caller that
// changes it does not change the cache.
func TestReceiptCacheCopies(t *testing.T) {
	t.Parallel()

	ps := &PushSync{}
	ps.SetRepeatFastPath(noBatches{})
	in := bytes.Repeat([]byte{1}, signatureLen)
	ps.cacheSignature(cacheAddr(0), in)
	in[0] = 2
	got, _ := ps.cachedSignature(cacheAddr(0))
	got[1] = 3
	again, _ := ps.cachedSignature(cacheAddr(0))
	if !bytes.Equal(again, bytes.Repeat([]byte{1}, signatureLen)) {
		t.Fatalf("cache changed through a caller's slice: %x", again)
	}
}

// TestReceiptCacheRefuses: signatures of another length and addresses of
// another size are not cached, and nothing is cached while the setting is
// off.
func TestReceiptCacheRefuses(t *testing.T) {
	t.Parallel()

	off := &PushSync{}
	off.cacheSignature(cacheAddr(0), bytes.Repeat([]byte{1}, signatureLen))
	if off.signatures != nil {
		t.Fatal("setting off created a cache")
	}

	ps := &PushSync{}
	ps.SetRepeatFastPath(noBatches{})
	ps.cacheSignature(cacheAddr(0), []byte{1, 2, 3})
	ps.cacheSignature(swarm.NewAddress([]byte{1, 2, 3}), bytes.Repeat([]byte{1}, signatureLen))
	if n := ps.signatures.Len(); n != 0 {
		t.Fatalf("cached %d entries, want 0", n)
	}
	if _, ok := ps.cachedSignature(swarm.NewAddress([]byte{1, 2, 3})); ok {
		t.Fatal("short address found")
	}
}

// TestRepeatFastPathNilBatch: a batch store that answers nil without an
// error does not let a delivery through.
func TestRepeatFastPathNilBatch(t *testing.T) {
	t.Parallel()

	ps := &PushSync{}
	ps.SetRepeatFastPath(noBatches{})
	ch := swarm.NewChunk(cacheAddr(0), nil).WithStamp(postage.NewStamp(make([]byte, 32), make([]byte, 8), make([]byte, 8), make([]byte, 65)))
	if ps.repeatFastPath(ch) {
		t.Fatal("fast path with a nil batch")
	}
}
