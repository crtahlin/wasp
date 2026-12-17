// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package postage

import "github.com/ethersphere/bee/v2/pkg/swarm"

// CheckBucketIndex runs the checks of Stamp.Valid that need no signature
// recovery: the bucket in the stamp index must be the chunk address's bucket
// at the batch's bucket depth, and the index within the bucket must be below
// 2^(depth-bucketDepth). It returns ErrBucketMismatch or ErrInvalidIndex.
// Stamp.Valid calls it, so both use one definition; the pushsync repeat fast
// path calls it alone for a stamp whose signature was checked when its chunk
// was stored (wasp #969).
func CheckBucketIndex(stamp swarm.Stamp, chunkAddr swarm.Address, depth, bucketDepth uint8) error {
	bucket, index := BucketIndexFromBytes(stamp.Index())
	if toBucket(bucketDepth, chunkAddr) != bucket {
		return ErrBucketMismatch
	}
	if index >= 1<<int(depth-bucketDepth) {
		return ErrInvalidIndex
	}
	return nil
}
