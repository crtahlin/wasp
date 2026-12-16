// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pullsync_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/streamtest"
	"github.com/ethersphere/bee/v2/pkg/pullsync"
	"github.com/ethersphere/bee/v2/pkg/repeatwatch"
	"github.com/ethersphere/bee/v2/pkg/soc"
	"github.com/ethersphere/bee/v2/pkg/storer"
	mock "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// Tests of the pull-sync counters of #967.

// emptyBinReserve answers every subscription with a closed channel, so the
// server builds an empty offer.
type emptyBinReserve struct{ *mock.ReserveStore }

func (emptyBinReserve) SubscribeBin(context.Context, uint8, uint64) (<-chan *storer.BinC, func(), <-chan error) {
	c := make(chan *storer.BinC)
	close(c)
	return c, func() {}, make(chan error)
}

// TestPerRequestHistograms is test 7 of the spec: an offer of 5 chunks of
// which 1 is wanted.
func TestPerRequestHistograms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, _ := newPullSync(t, nil, 5, mock.WithSubscribeResp(results, nil), mock.WithChunks(chunks...))
		recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()))
		client, _ := newPullSync(t, recorder, 0, mock.WithChunks(someChunks(1, 2, 3, 4)...))

		if _, _, err := client.Sync(context.Background(), swarm.ZeroAddress, 0, 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		if n, sum := server.OfferedPerRequest(); n != 1 || sum != float64(len(results)) {
			t.Fatalf("offered_per_request: %d observations, sum %v; want 1 and %d", n, sum, len(results))
		}
		if n, sum := server.WantedPerRequest(); n != 1 || sum != 1 {
			t.Fatalf("wanted_per_request: %d observations, sum %v; want 1 and 1", n, sum)
		}
		if n, _ := server.OfferBuildSeconds(); n != 1 {
			t.Fatalf("offer_build_seconds: %d observations, want 1", n)
		}
	})
}

// TestEmptyOfferHistograms: an empty offer records 0 offered and no wanted.
func TestEmptyOfferHistograms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := pullsync.New(nil, emptyBinReserve{mock.NewReserve()}, func(swarm.Chunk) {}, func(*soc.SOC) {},
			func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil }, log.Noop, 5, pullsync.DefaultMaxChunksPerSecond)
		t.Cleanup(func() { _ = server.Close() })
		recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()))
		client, _ := newPullSync(t, recorder, 0)

		if _, _, err := client.Sync(context.Background(), swarm.ZeroAddress, 0, 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		if n, sum := server.OfferedPerRequest(); n != 1 || sum != 0 {
			t.Fatalf("offered_per_request: %d observations, sum %v; want one 0", n, sum)
		}
		if n, _ := server.WantedPerRequest(); n != 0 {
			t.Fatalf("wanted_per_request: %d observations for an empty offer, want 0", n)
		}
	})
}

// TestOfferBuiltRequesterGone: a request whose requester goes away after
// makeOffer returned nil is observed in offer_build_seconds and not in
// offered_per_request.
func TestOfferBuiltRequesterGone(t *testing.T) {
	ctxs := &streamCtxs{}
	var once atomic.Bool
	t.Cleanup(pullsync.SetAfterMakeOffer(func() {
		if once.CompareAndSwap(false, true) {
			ctxs.drop(0)
		}
	}))
	synctest.Test(t, func(t *testing.T) {
		server, _ := newPullSync(t, nil, 5, mock.WithSubscribeResp(results, nil), mock.WithChunks(chunks...))
		recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()), streamtest.WithBaseAddr(peerA),
			streamtest.WithMiddlewares(ctxs.middleware))
		client, _ := newPullSync(t, recorder, 0)
		res := startSync(context.Background(), client, 0, 0)
		synctest.Wait()
		<-res

		if got := server.RequestsAbandonedTotal(); got != 1 {
			t.Fatalf("abandoned %v, want 1 (test setup)", got)
		}
		if n, _ := server.OfferBuildSeconds(); n != 1 {
			t.Fatalf("offer_build_seconds: %d observations, want 1", n)
		}
		if n, _ := server.OfferedPerRequest(); n != 0 {
			t.Fatalf("offered_per_request: %d observations for an offer never written, want 0", n)
		}
	})
}

// TestRequestsSameRange is test 8 of the spec.
func TestRequestsSameRange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, _ := newPullSync(t, nil, 5,
			mock.WithSubscribeResp(results, nil), mock.WithSubscribeResp(results, nil), mock.WithSubscribeResp(results, nil),
			mock.WithChunks(chunks...))
		recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()))
		client, _ := newPullSync(t, recorder, 0, mock.WithChunks(chunks...))

		for _, start := range []uint64{0, 0, 5} {
			if _, _, err := client.Sync(context.Background(), swarm.ZeroAddress, 0, start); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if got := server.RequestsSameRange(); got != 1 {
			t.Fatalf("requests_same_range_total %v, want 1", got)
		}
		if got := server.RangeTrackerDropped(); got != 0 {
			t.Fatalf("range_tracker_dropped_total %v, want 0", got)
		}
	})
}

// TestRequestsSameRangeWindow: a request after the window is new; the old
// entry's count is observed.
func TestRequestsSameRangeWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, _ := newPullSync(t, nil, 5,
			mock.WithSubscribeResp(results, nil), mock.WithSubscribeResp(results, nil), mock.WithSubscribeResp(results, nil),
			mock.WithChunks(chunks...))
		var mu sync.Mutex
		now := time.Unix(1_000_000, 0)
		server.SetRangeClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
		recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()))
		client, _ := newPullSync(t, recorder, 0, mock.WithChunks(chunks...))

		sync0 := func() {
			if _, _, err := client.Sync(context.Background(), swarm.ZeroAddress, 0, 0); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		sync0()
		sync0()
		mu.Lock()
		now = now.Add(repeatwatch.DefaultWindow)
		mu.Unlock()
		sync0()
		if got := server.RequestsSameRange(); got != 1 {
			t.Fatalf("requests_same_range_total %v, want 1", got)
		}
		if n, sum := server.RangeRepeatsPerRange(); n != 1 || sum != 1 {
			t.Fatalf("range_repeats_per_peer_range: %d observations, sum %v; want one 1", n, sum)
		}
	})
}

// logSink collects log output.
type logSink struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logSink) lines(substr string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, substr) {
			out = append(out, line)
		}
	}
	return out
}

func rangePeer(i int) swarm.Address {
	b := make([]byte, swarm.HashSize)
	b[0] = byte(i + 1)
	return swarm.NewAddress(b)
}

// TestRangeReportLines is test 6 of the spec for pullsync: a span with
// requests but no repeats writes the summary and no peer line; with repeats
// it names the peers; a span with no request writes nothing.
func TestRangeReportLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &logSink{}
		logger := log.NewLogger("test", log.WithSink(logs), log.WithSynchronousSink(), log.WithVerbosity(log.VerbosityInfo)).Build()
		server := pullsync.New(nil, mock.NewReserve(), func(swarm.Chunk) {}, func(*soc.SOC) {},
			func(ch swarm.Chunk) (swarm.Chunk, error) { return ch, nil }, logger, 5, pullsync.DefaultMaxChunksPerSecond)
		t.Cleanup(func() { _ = server.Close() })
		var mu sync.Mutex
		now := time.Unix(1_000_000, 0)
		server.SetRangeClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
		advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

		var streams []p2p.Stream
		request := func(peer swarm.Address, bin uint8, start uint64) {
			recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()), streamtest.WithBaseAddr(peer))
			streams = append(streams, openRaw(t, recorder, bin, start))
			synctest.Wait()
		}

		// Span 1: peer 0 makes 3 requests, peer 1 makes 1; no repeat.
		request(rangePeer(0), 20, 1)
		request(rangePeer(0), 20, 2)
		request(rangePeer(0), 21, 1)
		request(rangePeer(1), 20, 1)
		advance(repeatwatch.DefaultReportInterval)
		request(rangePeer(1), 22, 1) // ends span 1: 5 requests in all

		summary := logs.lines("pullsync range repeat window summary")
		if len(summary) != 1 {
			t.Fatalf("%d summary lines, want 1", len(summary))
		}
		for _, want := range []string{`"max_requests_per_peer"=3`, `"requests"=5`, `"peers_with_requests"=2`, `"peers_with_repeats"=0`, `"max_repeats_per_peer_range"=0`} {
			if !strings.Contains(summary[0], want) {
				t.Fatalf("summary %q lacks %s", summary[0], want)
			}
		}
		if got := len(logs.lines("pullsync peer repeats range requests")); got != 0 {
			t.Fatalf("%d peer lines for a span without repeats, want 0", got)
		}

		// Span 2: peer 2 repeats a range twice; no report within the next
		// 10 minutes.
		request(rangePeer(2), 23, 7)
		request(rangePeer(2), 23, 7)
		request(rangePeer(2), 23, 7)
		if got := len(logs.lines("pullsync range repeat window summary")); got != 1 {
			t.Fatalf("%d summary lines within the interval, want 1", got)
		}
		advance(repeatwatch.DefaultReportInterval)
		request(rangePeer(3), 24, 1)
		summary = logs.lines("pullsync range repeat window summary")
		if len(summary) != 2 || !strings.Contains(summary[1], `"max_repeats_per_peer_range"=2`) {
			t.Fatalf("summaries %q, want a second one with max 2", summary)
		}
		peers := logs.lines("pullsync peer repeats range requests")
		if len(peers) != 1 || !strings.Contains(peers[0], rangePeer(2).String()) || !strings.Contains(peers[0], `"range_repeats"=2`) {
			t.Fatalf("peer lines %q, want one naming peer 2 with 2 repeats", peers)
		}

		for _, s := range streams {
			_ = s.Reset()
		}
		synctest.Wait()
	})
}

// writeRefusedStream fails every write, so the server cannot write its offer.
type writeRefusedStream struct{ p2p.Stream }

func (writeRefusedStream) Write([]byte) (int, error) { return 0, errors.New("write refused") }

// TestOfferWriteFails: an offer that is built but cannot be written is
// observed in offer_build_seconds and not in offered_per_request, which is
// observed only after the write.
func TestOfferWriteFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, _ := newPullSync(t, nil, 5, mock.WithSubscribeResp(results, nil), mock.WithChunks(chunks...))
		refuse := func(h p2p.HandlerFunc) p2p.HandlerFunc {
			return func(ctx context.Context, p p2p.Peer, s p2p.Stream) error {
				return h(ctx, p, writeRefusedStream{s})
			}
		}
		recorder := streamtest.New(streamtest.WithProtocols(server.Protocol()), streamtest.WithBaseAddr(peerA),
			streamtest.WithMiddlewares(refuse))
		client, _ := newPullSync(t, recorder, 0)
		if _, _, err := client.Sync(context.Background(), swarm.ZeroAddress, 0, 0); err == nil {
			t.Fatal("sync succeeded although the server could not write its offer")
		}
		synctest.Wait()

		if n, _ := server.OfferBuildSeconds(); n != 1 {
			t.Fatalf("offer_build_seconds: %d observations, want 1 (test setup)", n)
		}
		if n, _ := server.OfferedPerRequest(); n != 0 {
			t.Fatalf("offered_per_request: %d observations for an offer whose write failed, want 0", n)
		}
	})
}
