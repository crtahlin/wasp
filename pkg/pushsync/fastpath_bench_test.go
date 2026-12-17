// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pushsync_test

import (
	"testing"

	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
)

// BenchmarkHandlerRepeatFastPath times one repeat delivery through the
// handler with pushsync-repeat-fast-path off and on (#969). The setup is
// that of BenchmarkHandlerRepeat: the real handler through streamtest, a
// real in-memory storer.DB that already holds the chunk, real stamp
// validation against a mock batch store and a real signer. The repeat
// tracker of #967 is on in both arms, as on a node.
//
// Run each arm in its own process, interleaved:
//
//	go test -run '^$' -bench 'BenchmarkHandlerRepeatFastPath/cac/on$' ./pkg/pushsync/
func BenchmarkHandlerRepeatFastPath(b *testing.B) {
	for _, kind := range []struct {
		name   string
		single bool
	}{{"cac", false}, {"soc", true}} {
		for _, arm := range []string{"off", "on"} {
			setup := func(b *testing.B) *handlerBench {
				b.Helper()
				hb := newHandlerBench(b, kind.single)
				if arm == "on" {
					hb.ps.SetRepeatFastPath(hb.batches)
					// One repeat fills the signature cache, as the
					// first delivery does on a node.
					if r := hb.deliver(b, streamtest.New(streamtest.WithProtocols(hb.ps.Protocol()), streamtest.WithBaseAddr(hb.peer))); r.Err != "" {
						b.Fatal(r.Err)
					}
				}
				return hb
			}
			b.Run(kind.name+"/"+arm, func(b *testing.B) {
				hb := setup(b)
				defer hb.finish()
				recorder := streamtest.New(streamtest.WithProtocols(hb.ps.Protocol()), streamtest.WithBaseAddr(hb.peer))
				b.ReportAllocs()
				for b.Loop() {
					if r := hb.deliver(b, recorder); r.Err != "" {
						b.Fatal(r.Err)
					}
				}
				checkFastPathArm(b, hb, arm)
			})
			b.Run(kind.name+"/"+arm+"_parallel", func(b *testing.B) {
				hb := setup(b)
				defer hb.finish()
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					recorder := streamtest.New(streamtest.WithProtocols(hb.ps.Protocol()), streamtest.WithBaseAddr(hb.peer))
					for pb.Next() {
						if r := hb.deliver(b, recorder); r.Err != "" {
							b.Error(r.Err)
							return
						}
					}
				})
				checkFastPathArm(b, hb, arm)
			})
		}
	}
}

// checkFastPathArm fails the benchmark when its arm did not measure what it
// claims: in the "on" arm every timed delivery must be a fast-path answer,
// in the "off" arm none.
func checkFastPathArm(b *testing.B, hb *handlerBench, arm string) {
	b.Helper()
	got := hb.ps.RepeatMetrics().FastPath
	switch {
	case arm == "on" && got < float64(b.N):
		b.Fatalf("fast-path answers %v, want at least %d", got, b.N)
	case arm == "off" && got != 0:
		b.Fatalf("fast-path answers %v with the setting off", got)
	}
}
