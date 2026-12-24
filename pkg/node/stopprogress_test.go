// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
)

// blockingStore stands in for the storer: Close blocks until release is
// closed and reports the storer's sub-phase meanwhile.
type blockingStore struct {
	phase   string
	release chan struct{}
	err     error
}

func (s *blockingStore) Close() error {
	if s.release != nil {
		<-s.release
	}
	return s.err
}

func (s *blockingStore) ClosePhase() string { return s.phase }

// blockingRevealGuard has a pending reveal whose wait lasts until release
// is closed.
type blockingRevealGuard struct {
	release chan struct{}
}

func (g *blockingRevealGuard) BeginShutdown()                  {}
func (g *blockingRevealGuard) WaitBudget() time.Duration       { return time.Minute }
func (g *blockingRevealGuard) Close() error                    { return nil }
func (g *blockingRevealGuard) Pending() (uint64, uint64, bool) { return 1, 2, true }
func (g *blockingRevealGuard) Wait(ctx context.Context) error {
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return nil
}

// newProgressTestBee builds a Bee whose localstore close and reveal wait
// block until released, logging every level to buf.
func newProgressTestBee(buf *syncBuffer, store *blockingStore, reveal chan struct{}, interval, warnAfter time.Duration) *Bee {
	l := &shutdownLog{}
	rec := func(name string) *recordingCloser { return &recordingCloser{log: l, name: name} }
	return &Bee{
		logger: log.NewLogger("test",
			log.WithSink(buf),
			log.WithSynchronousSink(),
			log.WithVerbosity(log.VerbosityAll)).Build(),
		ctxCancel:              func() {},
		apiCloser:              rec("api"),
		p2pService:             rec("p2p"),
		storageIncetivesCloser: rec("agent"),
		localstoreCloser:       store,
		stateStoreCloser:       rec("statestore"),
		revealGuard:            &blockingRevealGuard{release: reveal},
		stopWaitForReveal:      true,
		stopProgressInterval:   interval,
		stopProgressWarnAfter:  warnAfter,
	}
}

// progressLines returns the "stop in progress" lines written so far.
func progressLines(buf *syncBuffer) []string {
	var out []string
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, "stop in progress") {
			out = append(out, line)
		}
	}
	return out
}

// waitForLine waits until a progress line contains every one of want and
// none of avoid, and returns it.
func waitForLine(t *testing.T, buf *syncBuffer, want, avoid []string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range progressLines(buf) {
			ok := true
			for _, w := range want {
				if !strings.Contains(line, w) {
					ok = false
				}
			}
			for _, a := range avoid {
				if strings.Contains(line, a) {
					ok = false
				}
			}
			if ok {
				return line
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no progress line with %q and without %q; log:\n%s", want, avoid, buf.String())
	return ""
}

func shutdownAsync(t *testing.T, b *Bee) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- b.Shutdown(context.Background()) }()
	return done
}

// Test 2 of the spec: the line names the running steps, the storer's
// sub-phase and store_closed=false while the localstore closes; true once
// it has returned; and nothing more after the stop ends.
func TestStopProgressNamesWhatTheStopWaitsOn(t *testing.T) {
	t.Parallel()

	buf := &syncBuffer{}
	store := &blockingStore{phase: "engine-close", release: make(chan struct{})}
	reveal := make(chan struct{})
	b := newProgressTestBee(buf, store, reveal, 10*time.Millisecond, time.Hour)
	done := shutdownAsync(t, b)

	waitForLine(t, buf,
		[]string{"localstore:engine-close", "reveal-wait", `"store_closed"="false"`, `"level"="info"`},
		nil)

	close(store.release)
	waitForLine(t, buf,
		[]string{"reveal-wait", `"store_closed"="true"`},
		[]string{"localstore"})

	close(reveal)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	n := len(progressLines(buf))
	time.Sleep(50 * time.Millisecond)
	if after := len(progressLines(buf)); after != n {
		t.Fatalf("%d progress lines written after the stop ended", after-n)
	}
	if strings.Contains(buf.String(), `"level"="warning"`) {
		t.Fatalf("a warning before the threshold; log:\n%s", buf.String())
	}
}

// A localstore Close that returned an error reports closed_with_error.
func TestStopProgressStoreClosedWithError(t *testing.T) {
	t.Parallel()

	buf := &syncBuffer{}
	store := &blockingStore{err: errors.New("close failed")}
	reveal := make(chan struct{})
	b := newProgressTestBee(buf, store, reveal, 10*time.Millisecond, time.Hour)
	done := shutdownAsync(t, b)

	waitForLine(t, buf, []string{"reveal-wait", `"store_closed"="closed_with_error"`}, nil)

	close(reveal)
	if err := <-done; err == nil {
		t.Fatal("Shutdown hid the localstore's close error")
	}
}

// Info until the warning threshold, warning after it.
func TestStopProgressRaisesTheLevel(t *testing.T) {
	t.Parallel()

	const warnAfter = 200 * time.Millisecond
	buf := &syncBuffer{}
	store := &blockingStore{phase: "drain", release: make(chan struct{})}
	reveal := make(chan struct{})
	b := newProgressTestBee(buf, store, reveal, 10*time.Millisecond, warnAfter)
	done := shutdownAsync(t, b)

	waitForLine(t, buf, []string{`"level"="warning"`, "localstore:drain"}, nil)
	close(store.release)
	close(reveal)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	lines := progressLines(buf)
	first := -1
	for i, line := range lines {
		if strings.Contains(line, `"level"="warning"`) {
			first = i
			break
		}
	}
	if first < 1 {
		t.Fatalf("no info line before the first warning; lines:\n%s", strings.Join(lines, "\n"))
	}
	for _, line := range lines[first:] {
		if !strings.Contains(line, `"level"="warning"`) {
			t.Fatalf("the level fell back after the threshold: %s", line)
		}
	}
}

// A stop shorter than the interval writes nothing.
func TestStopProgressQuietForAShortStop(t *testing.T) {
	t.Parallel()

	buf := &syncBuffer{}
	store := &blockingStore{}
	reveal := make(chan struct{})
	close(reveal)
	b := newProgressTestBee(buf, store, reveal, time.Second, time.Hour)
	if err := b.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if lines := progressLines(buf); len(lines) != 0 {
		t.Fatalf("a short stop wrote %d progress lines: %v", len(lines), lines)
	}
}

// With no localstore there is no store to leave dirty: store_closed=true.
func TestStopProgressNoLocalstore(t *testing.T) {
	t.Parallel()

	buf := &syncBuffer{}
	reveal := make(chan struct{})
	b := newProgressTestBee(buf, nil, reveal, 10*time.Millisecond, time.Hour)
	b.localstoreCloser = nil
	done := shutdownAsync(t, b)

	waitForLine(t, buf, []string{"reveal-wait", `"store_closed"="true"`}, []string{"localstore"})

	close(reveal)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The API server's shutdown is named while it waits for a request in
// progress.
func TestStopProgressNamesTheAPIServer(t *testing.T) {
	t.Parallel()

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	inHandler, releaseHandler := make(chan struct{}), make(chan struct{})
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(inHandler)
			<-releaseHandler
		}),
		ReadHeaderTimeout: time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-inHandler:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not reach the handler")
	}

	buf := &syncBuffer{}
	reveal := make(chan struct{})
	close(reveal)
	b := newProgressTestBee(buf, &blockingStore{}, reveal, 10*time.Millisecond, time.Hour)
	b.apiServer = srv
	done := shutdownAsync(t, b)

	waitForLine(t, buf, []string{"api server", `"store_closed"="false"`}, nil)

	close(releaseHandler)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The packaged values: a line every 30 s, warning level after 60 s.
func TestStopProgressDefaults(t *testing.T) {
	t.Parallel()

	interval, warnAfter := (&Bee{}).stopProgressTiming()
	if interval != 30*time.Second || warnAfter != 60*time.Second {
		t.Fatalf("interval %s, warning after %s; want 30s and 1m0s", interval, warnAfter)
	}
}
