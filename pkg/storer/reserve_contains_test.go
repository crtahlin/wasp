// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/postage"
	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	chunk "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// TestReserveContains is test 9 of the spec (#967): true for a stored chunk
// with its stamp, false otherwise, false and no error without a reserve, and
// it does not wait for the reserve-has-concurrency slots.
func TestReserveContains(t *testing.T) {
	t.Parallel()

	baseAddr := swarm.RandAddress(t)
	opts := dbTestOps(baseAddr, 1000, nil, nil, time.Second)
	opts.ReserveHasConcurrency = 1
	st, err := diskStorer(t, opts)()
	if err != nil {
		t.Fatal(err)
	}

	ch := chunk.GenerateTestRandomChunkAt(t, baseAddr, 0)
	if err := st.ReservePutter().Put(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	stampHash, err := ch.Stamp().Hash()
	if err != nil {
		t.Fatal(err)
	}

	// Every slot of the pullsync bound is taken: ReserveHas would wait,
	// ReserveContains must not.
	release := st.HoldReserveHasSlots()
	defer release()

	type answer struct {
		has bool
		err error
	}
	ask := func(addr swarm.Address, batchID, stampHash []byte) answer {
		done := make(chan answer, 1)
		go func() {
			has, err := st.ReserveContains(addr, batchID, stampHash)
			done <- answer{has, err}
		}()
		select {
		case a := <-done:
			return a
		case <-time.After(5 * time.Second):
			t.Fatal("ReserveContains waited for the reserve-has-concurrency slots")
			return answer{}
		}
	}

	if a := ask(ch.Address(), ch.Stamp().BatchID(), stampHash); a.err != nil || !a.has {
		t.Fatalf("stored chunk: has %v, err %v; want true", a.has, a.err)
	}
	other := postagetesting.MustNewStamp()
	otherHash, err := other.Hash()
	if err != nil {
		t.Fatal(err)
	}
	if a := ask(ch.Address(), other.BatchID(), otherHash); a.err != nil || a.has {
		t.Fatalf("same chunk, other stamp: has %v, err %v; want false", a.has, a.err)
	}
	// Same address, batch, index and timestamp, another signature: a
	// different stamp hash. The pushsync repeat fast path relies on this
	// answer to never skip the signature check of a stamp the reserve does
	// not hold byte for byte (#969).
	st0 := ch.Stamp()
	resigned := postage.NewStamp(st0.BatchID(), st0.Index(), st0.Timestamp(), postagetesting.MustNewSignature())
	resignedHash, err := resigned.Hash()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(resignedHash, stampHash) {
		t.Fatal("the new signature equals the stored one")
	}
	if a := ask(ch.Address(), st0.BatchID(), resignedHash); a.err != nil || a.has {
		t.Fatalf("same chunk and batch, stamp with another signature: has %v, err %v; want false", a.has, a.err)
	}
	if a := ask(swarm.RandAddress(t), ch.Stamp().BatchID(), stampHash); a.err != nil || a.has {
		t.Fatalf("other chunk: has %v, err %v; want false", a.has, a.err)
	}
}

// TestReserveContainsWithoutReserve: a node without a reserve answers false
// and no error.
func TestReserveContainsWithoutReserve(t *testing.T) {
	t.Parallel()

	opts := dbTestOps(swarm.RandAddress(t), 0, nil, nil, time.Second)
	st, err := diskStorer(t, opts)()
	if err != nil {
		t.Fatal(err)
	}
	has, err := st.ReserveContains(swarm.RandAddress(t), postagetesting.MustNewID(), make([]byte, 32))
	if err != nil || has {
		t.Fatalf("has %v, err %v; want false and no error", has, err)
	}
}

// BenchmarkReserveContains times the reserve check pushsync makes on a
// repeat: the stamp hash and ReserveContains, for a chunk that is in the
// reserve (spec #967, Design, part 5). duplicate_put times a
// ReservePutVerified of the same chunk, the check the reserve already makes
// under the batch lock, for context. Run each in its own process.
func BenchmarkReserveContains(b *testing.B) {
	for _, store := range []struct {
		name string
		open func(testing.TB, *storer.Options) func() (*storer.DB, error)
	}{{"mem", memStorer}, {"disk", diskStorer}} {
		b.Run(store.name, func(b *testing.B) {
			baseAddr := swarm.RandAddress(b)
			st, err := store.open(b, dbTestOps(baseAddr, 10000, nil, nil, time.Hour))()
			if err != nil {
				b.Fatal(err)
			}
			ch := chunk.GenerateTestRandomChunkAt(b, baseAddr, 0)
			if err := st.ReservePutter().Put(context.Background(), ch); err != nil {
				b.Fatal(err)
			}

			b.Run("contains", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					stampHash, err := ch.Stamp().Hash()
					if err != nil {
						b.Fatal(err)
					}
					has, err := st.ReserveContains(ch.Address(), ch.Stamp().BatchID(), stampHash)
					if err != nil || !has {
						b.Fatalf("has %v, err %v", has, err)
					}
				}
			})
			b.Run("duplicate_put", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if err := st.ReservePutVerified(context.Background(), ch, swarm.ChunkTypeContentAddressed); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
