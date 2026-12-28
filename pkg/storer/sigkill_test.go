// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unix

package storer_test

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	postagetesting "github.com/ethersphere/bee/v2/pkg/postage/testing"
	pullerMock "github.com/ethersphere/bee/v2/pkg/puller/mock"
	chunk "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/storer/internal/upload"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// sigkillChildEnv names the data directory of the child process; the
	// test runs as the child when it is set.
	sigkillChildEnv = "WASP_TEST_SIGKILL_CHILD_DIR"
	sigkillChunks   = 200
	// The child's lines of the protocol start with sigkillTag; the parent
	// ignores every other line it prints. A chunk line is the tag, a kind
	// and the chunk's address.
	sigkillTag   = "wasp-sigkill-test "
	sigkillReady = sigkillTag + "ready"
	// sigkillWatchdog ends a child that the parent failed to kill.
	sigkillWatchdog = 3 * time.Minute

	// Kinds of chunk the children report.
	kindReserve = "reserve"
	kindCache   = "cache"
	kindTail    = "tail"
	kindUpload  = "upload"

	// The mixed child: cache puts first, then rounds of one reserve put
	// and one cached read, then a tail written after the last synced
	// commit.
	mixedCachePuts     = 100
	mixedTailReads     = 10
	mixedTailCachePuts = 5

	uploadChunks = 20
)

// sigkillOpts are the storer options of both the child and the parent. The
// engine is set explicitly, so the test keeps testing Pebble if the default
// changes.
func sigkillOpts() *storer.Options {
	opts := dbTestOps(swarm.MustParseHexAddress(strings.Repeat("00", 32)), 1000, nil, nil, time.Minute)
	opts.StorageEngine = storer.EnginePebble
	return opts
}

// sigkillExit reports an error to the parent and ends the child.
func sigkillExit(what string, err error) {
	fmt.Fprintln(os.Stdout, sigkillTag+"error: "+what+":", err)
	os.Exit(2)
}

func sigkillReport(kind string, addr swarm.Address) {
	fmt.Fprintln(os.Stdout, sigkillTag+kind+" "+addr.String())
}

// sigkillOpen opens the child's disk storer with its reserve worker
// started, as a full node has it.
func sigkillOpen(ctx context.Context, dir string) *storer.DB {
	st, err := storer.New(ctx, dir, sigkillOpts())
	if err != nil {
		sigkillExit("open", err)
	}
	readyC := make(chan struct{})
	st.StartReserveWorker(ctx, pullerMock.NewMockRateReporter(0), networkRadiusFunc(0), readyC)
	<-readyC
	return st
}

// sigkillReserveChild puts sigkillChunks chunks of one batch into the
// reserve.
func sigkillReserveChild(ctx context.Context, st *storer.DB) {
	batch := postagetesting.MustNewBatch()
	putter := st.ReservePutter()
	for range sigkillChunks {
		ch := chunk.GenerateTestRandomChunk().WithStamp(postagetesting.MustNewBatchStamp(batch.ID))
		if err := putter.Put(ctx, ch); err != nil {
			sigkillExit("put", err)
		}
		sigkillReport(kindReserve, ch.Address())
	}
}

// sigkillMixedChild makes mixedCachePuts cache puts, then sigkillChunks
// rounds of one reserve put and one cached read, then a tail of
// mixedTailReads cached reads and mixedTailCachePuts cache puts. The reserve
// puts commit synced and the cache commits unsynced, so the tail comes after
// the last synced commit.
func sigkillMixedChild(ctx context.Context, st *storer.DB) {
	cached := make([]swarm.Address, 0, mixedCachePuts)
	for range mixedCachePuts {
		ch := chunk.GenerateTestRandomChunk()
		if err := st.Cache().Put(ctx, ch); err != nil {
			sigkillExit("cache put", err)
		}
		cached = append(cached, ch.Address())
		sigkillReport(kindCache, ch.Address())
	}

	batch := postagetesting.MustNewBatch()
	putter := st.ReservePutter()
	for i := range sigkillChunks {
		ch := chunk.GenerateTestRandomChunk().WithStamp(postagetesting.MustNewBatchStamp(batch.ID))
		if err := putter.Put(ctx, ch); err != nil {
			sigkillExit("reserve put", err)
		}
		sigkillReport(kindReserve, ch.Address())
		if _, err := st.Lookup().Get(ctx, cached[i%len(cached)]); err != nil {
			sigkillExit("cached read", err)
		}
	}

	for i := range mixedTailReads {
		if _, err := st.Lookup().Get(ctx, cached[i]); err != nil {
			sigkillExit("tail read", err)
		}
	}
	for range mixedTailCachePuts {
		ch := chunk.GenerateTestRandomChunk()
		if err := st.Cache().Put(ctx, ch); err != nil {
			sigkillExit("tail cache put", err)
		}
		sigkillReport(kindTail, ch.Address())
	}
}

// sigkillUploadChild makes one upload session of uploadChunks chunks and
// ends it with Done. Nothing is written after Done.
func sigkillUploadChild(ctx context.Context, st *storer.DB) {
	sigkillUpload(ctx, st, false)
}

// sigkillPinnedUploadChild is sigkillUploadChild with a pinned upload.
func sigkillPinnedUploadChild(ctx context.Context, st *storer.DB) {
	sigkillUpload(ctx, st, true)
}

func sigkillUpload(ctx context.Context, st *storer.DB, pin bool) {
	tag, err := st.NewSession()
	if err != nil {
		sigkillExit("new session", err)
	}
	session, err := st.Upload(ctx, pin, tag.TagID)
	if err != nil {
		sigkillExit("upload", err)
	}
	batch := postagetesting.MustNewBatch()
	var last swarm.Address
	for range uploadChunks {
		ch := chunk.GenerateTestRandomChunk().WithStamp(postagetesting.MustNewBatchStamp(batch.ID))
		if err := session.Put(ctx, ch); err != nil {
			sigkillExit("upload put", err)
		}
		last = ch.Address()
		sigkillReport(kindUpload, ch.Address())
	}
	if err := session.Done(last); err != nil {
		sigkillExit("done", err)
	}
}

var sigkillChildren = map[string]func(context.Context, *storer.DB){
	"TestReserveSurvivesSIGKILL":       sigkillReserveChild,
	"TestMixedCommitsSurviveSIGKILL":   sigkillMixedChild,
	"TestUploadSessionSurvivesSIGKILL": sigkillUploadChild,
	"TestPinnedUploadSurvivesSIGKILL":  sigkillPinnedUploadChild,
}

// sigkillChild runs the child of test name in dir, prints a ready line and
// waits to be killed, or ends itself after sigkillWatchdog.
func sigkillChild(name, dir string) {
	time.AfterFunc(sigkillWatchdog, func() { os.Exit(3) })
	ctx := context.Background()
	st := sigkillOpen(ctx, dir)
	sigkillChildren[name](ctx, st)
	fmt.Fprintln(os.Stdout, sigkillReady)
	select {}
}

// runSigkillChild runs the test's child in a new process, waits until it is
// ready, kills it with SIGKILL, and returns the addresses it reported by
// kind and the reopened storer. It returns false when the test itself is
// the child.
func runSigkillChild(t *testing.T) (map[string][]swarm.Address, *storer.DB, bool) {
	t.Helper()
	name := t.Name()
	if dir := os.Getenv(sigkillChildEnv); dir != "" {
		sigkillChild(name, dir)
		return nil, nil, false
	}
	t.Parallel()

	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+name+"$")
	cmd.Env = append(os.Environ(), sigkillChildEnv+"="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	type result struct {
		addrs map[string][]swarm.Address
		err   error
	}
	resC := make(chan result, 1)
	go func() {
		res := result{addrs: make(map[string][]swarm.Address)}
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if line == sigkillReady {
				resC <- res
				return
			}
			rest, ok := strings.CutPrefix(line, sigkillTag)
			if !ok {
				continue
			}
			kind, addr, ok := strings.Cut(rest, " ")
			b, err := hex.DecodeString(addr)
			if !ok || err != nil || len(b) != swarm.HashSize {
				res.err = fmt.Errorf("child said %q", line)
				resC <- res
				return
			}
			res.addrs[kind] = append(res.addrs[kind], swarm.NewAddress(b))
		}
		res.err = fmt.Errorf("child ended before it was ready: %w", sc.Err())
		resC <- res
	}()

	var res result
	select {
	case res = <-resC:
	case <-time.After(2 * time.Minute):
		t.Fatal("child not ready after 2 minutes")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}

	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	st, err := storer.New(context.Background(), dir, sigkillOpts())
	if err != nil {
		t.Fatalf("reopen after the kill: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return res.addrs, st, true
}

// readable counts the addresses whose chunk can be read.
func readable(t *testing.T, st *storer.DB, addrs []swarm.Address) int {
	t.Helper()
	n := 0
	for _, addr := range addrs {
		if _, err := st.Storage().ChunkStore().Get(context.Background(), addr); err == nil {
			n++
		}
	}
	return n
}

// A reserve put that has returned must survive a SIGKILL of the process
// (wasp #1046). Before the fix the Pebble index store kept up to one 32 KiB
// WAL block of accepted writes in process memory, so a kill lost the last
// reserve puts while their chunk data stayed in the shard files.
func TestReserveSurvivesSIGKILL(t *testing.T) {
	addrs, st, parent := runSigkillChild(t)
	if !parent {
		return
	}

	reserve := addrs[kindReserve]
	if len(reserve) != sigkillChunks {
		t.Fatalf("child reported %d chunks, want %d", len(reserve), sigkillChunks)
	}
	if got := st.ReserveSize(); got != sigkillChunks {
		t.Errorf("reserve size after SIGKILL = %d, want %d", got, sigkillChunks)
	}
	if n := readable(t, st, reserve); n != sigkillChunks {
		t.Errorf("%d of %d chunks cannot be read after SIGKILL", sigkillChunks-n, sigkillChunks)
	}
}

// Unsynced cache commits made between and after synced reserve puts must not
// hold back any reserve put, and whatever a kill keeps of the cache must be
// consistent (wasp #1046, spec "Design after the bench gate", test 5). The
// tail of cached reads and cache puts after the last reserve put may be lost
// and the test does not require it to survive: that is the design.
func TestMixedCommitsSurviveSIGKILL(t *testing.T) {
	addrs, st, parent := runSigkillChild(t)
	if !parent {
		return
	}

	reserve, cached, tail := addrs[kindReserve], addrs[kindCache], addrs[kindTail]
	if len(reserve) != sigkillChunks || len(cached) != mixedCachePuts || len(tail) != mixedTailCachePuts {
		t.Fatalf("child reported %d reserve, %d cache and %d tail chunks, want %d, %d and %d",
			len(reserve), len(cached), len(tail), sigkillChunks, mixedCachePuts, mixedTailCachePuts)
	}

	if got := st.ReserveSize(); got != sigkillChunks {
		t.Errorf("reserve size after SIGKILL = %d, want %d", got, sigkillChunks)
	}
	if n := readable(t, st, reserve); n != sigkillChunks {
		t.Errorf("%d of %d reserve chunks cannot be read after SIGKILL", sigkillChunks-n, sigkillChunks)
	}
	// The cache puts before the reserve puts were written out by them.
	nCached := readable(t, st, cached)
	if nCached != mixedCachePuts {
		t.Errorf("%d of %d cache chunks put before the reserve puts cannot be read after SIGKILL",
			mixedCachePuts-nCached, mixedCachePuts)
	}
	nTail := readable(t, st, tail)
	t.Logf("tail cache puts readable after SIGKILL: %d of %d (not required)", nTail, mixedTailCachePuts)
	if got, want := st.CacheSize(), int64(nCached+nTail); got != want {
		t.Errorf("cache size counted at start = %d, readable cache chunks = %d: the cache index is not consistent", got, want)
	}
}

// An upload session whose Done has returned must survive a SIGKILL, although
// its chunk puts commit unsynced: Done commits synced and so writes them out
// (wasp #1046, spec "Design after the bench gate", test 5). No pusher runs,
// so this checks the session's durability, not the cost of an upload.
func TestUploadSessionSurvivesSIGKILL(t *testing.T) {
	addrs, st, parent := runSigkillChild(t)
	if !parent {
		return
	}
	checkUploadAfterKill(t, st, addrs[kindUpload])
}

// A pinned upload whose Done has returned must keep its pin collection
// after a SIGKILL: Done closes the upload and the pin collection with two
// synced commits, after the unsynced chunk puts of both stores (wasp
// #1046).
func TestPinnedUploadSurvivesSIGKILL(t *testing.T) {
	addrs, st, parent := runSigkillChild(t)
	if !parent {
		return
	}
	uploaded := addrs[kindUpload]
	checkUploadAfterKill(t, st, uploaded)
	if len(uploaded) == 0 {
		return
	}
	root := uploaded[len(uploaded)-1]
	has, err := st.HasPin(root)
	if err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Error("pin collection of the upload is missing after SIGKILL")
	}
}

func checkUploadAfterKill(t *testing.T, st *storer.DB, uploaded []swarm.Address) {
	t.Helper()
	if len(uploaded) != uploadChunks {
		t.Fatalf("child reported %d upload chunks, want %d", len(uploaded), uploadChunks)
	}
	if n := readable(t, st, uploaded); n != uploadChunks {
		t.Errorf("%d of %d upload chunks cannot be read after SIGKILL", uploadChunks-n, uploadChunks)
	}
	pending := 0
	if err := upload.IteratePending(context.Background(), st.Storage(), func(swarm.Chunk) (bool, error) {
		pending++
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if pending != uploadChunks {
		t.Errorf("chunks pending upload after SIGKILL = %d, want %d", pending, uploadChunks)
	}
}
