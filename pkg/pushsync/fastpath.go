// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync

import (
	"fmt"

	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	lru "github.com/hashicorp/golang-lru/v2"
)

// The repeat fast path (wasp #969, docs/experiments/repeat-fast-path/spec.md).
// A store-path delivery whose address, batch and stamp hash are already in
// the reserve is answered without stamp validation, without the reserve put
// and, on a cache hit, without a new receipt signature. The receipt is the
// one the full path would send.

// receiptCacheSize bounds the receipt signature cache. About 4 MB when full
// (TestReceiptCacheMemory).
const receiptCacheSize = 16_384

// signatureLen is the length of a receipt signature (crypto.Signer.Sign).
const signatureLen = 65

// BatchGetter looks a batch up in the batch store, without any signature
// recovery. The batch store satisfies it.
type BatchGetter interface {
	Get(id []byte) (*postage.Batch, error)
}

// SetRepeatFastPath turns the repeat fast path on, with the batch store it
// checks a repeat's batch against. Nil leaves it off. Call it before the
// protocol is added, like SetChunkHolder.
func (ps *PushSync) SetRepeatFastPath(batches BatchGetter) {
	if batches == nil {
		ps.batches, ps.signatures = nil, nil
		return
	}
	c, err := lru.New[[swarm.HashSize]byte, [signatureLen]byte](receiptCacheSize)
	if err != nil {
		// Only a size below one fails.
		panic(fmt.Sprintf("pushsync: receipt cache: %v", err))
	}
	ps.batches, ps.signatures = batches, c
}

// repeatFastPath reports whether a delivery whose address, batch and stamp
// hash are in the reserve may skip stamp validation and the reserve put: the
// batch must still be in the batch store and the stamp's bucket and index
// must still fit it. The signature and owner are not checked again: the
// stamp bytes equal the stored stamp, whose signature and owner were checked
// when it was stored (spec, "Why this cannot accept a stamp the full path
// would refuse").
func (ps *PushSync) repeatFastPath(chunk swarm.Chunk) bool {
	stamp := chunk.Stamp()
	b, err := ps.batches.Get(stamp.BatchID())
	if err != nil || b == nil {
		return false
	}
	return postage.CheckBucketIndex(stamp, chunk.Address(), b.Depth, b.BucketDepth) == nil
}

// cachedSignature returns the receipt signature cached for addr.
func (ps *PushSync) cachedSignature(addr swarm.Address) ([]byte, bool) {
	k, ok := signatureKey(addr)
	if !ok {
		return nil, false
	}
	sig, ok := ps.signatures.Get(k)
	if !ok {
		return nil, false
	}
	return append([]byte(nil), sig[:]...), true
}

// cacheSignature keeps a receipt signature for addr. Receipt signatures
// depend only on the address and the node's key (RFC 6979), so a cached
// one is the same bytes the signer would make again.
func (ps *PushSync) cacheSignature(addr swarm.Address, sig []byte) {
	if ps.signatures == nil || len(sig) != signatureLen {
		return
	}
	k, ok := signatureKey(addr)
	if !ok {
		return
	}
	var v [signatureLen]byte
	copy(v[:], sig)
	ps.signatures.Add(k, v)
}

func signatureKey(addr swarm.Address) (k [swarm.HashSize]byte, ok bool) {
	b := addr.Bytes()
	if len(b) != swarm.HashSize {
		return k, false
	}
	copy(k[:], b)
	return k, true
}
