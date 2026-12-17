// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package postage_test

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/postage"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// TestCheckBucketIndexMatchesValid: for a stamp with a valid signature by
// the batch owner, CheckBucketIndex returns exactly what Stamp.Valid
// returns, over buckets and indexes inside, at and beyond the limits
// (#969).
func TestCheckBucketIndexMatchesValid(t *testing.T) {
	t.Parallel()

	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	signer := crypto.NewDefaultSigner(key)
	owner, err := crypto.NewEthereumAddress(key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	id := postagetesting.MustNewID()
	addr := swarm.MustParseHexAddress("a5f0000000000000000000000000000000000000000000000000000000000000")
	ts := make([]byte, 8)

	var sawMismatch, sawIndex, sawValid bool
	for _, bucketDepth := range []uint8{0, 1, 8, 16} {
		for _, depth := range []uint8{bucketDepth, bucketDepth + 1, bucketDepth + 2, 20} {
			rightBucket := uint32(0)
			if bucketDepth > 0 {
				rightBucket = binary.BigEndian.Uint32(addr.Bytes()[:4]) >> (32 - bucketDepth)
			}
			for _, bucket := range []uint32{rightBucket, rightBucket ^ 1} {
				for _, index := range []uint32{0, 1, 3, 4, 1<<(depth-bucketDepth) - 1, 1 << (depth - bucketDepth)} {
					idx := make([]byte, 8)
					binary.BigEndian.PutUint32(idx[:4], bucket)
					binary.BigEndian.PutUint32(idx[4:], index)
					sig := postagetesting.MustNewValidSignature(signer, addr, id, idx, ts)
					st := postage.NewStamp(id, idx, ts, sig)

					want := st.Valid(addr, owner, depth, bucketDepth, false)
					got := postage.CheckBucketIndex(st, addr, depth, bucketDepth)
					if !errors.Is(got, want) && !(got == nil && want == nil) {
						t.Fatalf("bucket depth %d, depth %d, bucket %d, index %d: CheckBucketIndex %v, Valid %v",
							bucketDepth, depth, bucket, index, got, want)
					}
					switch {
					case errors.Is(want, postage.ErrBucketMismatch):
						sawMismatch = true
					case errors.Is(want, postage.ErrInvalidIndex):
						sawIndex = true
					case want == nil:
						sawValid = true
					}
				}
			}
		}
	}
	if !sawMismatch || !sawIndex || !sawValid {
		t.Fatalf("cases not covered: mismatch %v, index %v, valid %v", sawMismatch, sawIndex, sawValid)
	}
}
