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
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// sigkillChildEnv names the data directory of the child process; the
	// test runs as the child when it is set.
	sigkillChildEnv = "WASP_TEST_SIGKILL_CHILD_DIR"
	sigkillChunks   = 200
	// The child's lines of the protocol start with sigkillTag; the parent
	// ignores every other line it prints.
	sigkillTag   = "wasp-sigkill-test "
	sigkillReady = sigkillTag + "ready"
	sigkillChunk = sigkillTag + "chunk "
	// sigkillWatchdog ends a child that the parent failed to kill.
	sigkillWatchdog = 3 * time.Minute
)

// sigkillOpts are the storer options of both the child and the parent. The
// engine is set explicitly, so the test keeps testing Pebble if the default
// changes.
func sigkillOpts() *storer.Options {
	opts := dbTestOps(swarm.MustParseHexAddress(strings.Repeat("00", 32)), 1000, nil, nil, time.Minute)
	opts.StorageEngine = storer.EnginePebble
	return opts
}

// sigkillChild opens a disk storer, puts sigkillChunks chunks of one batch
// into the reserve, prints their addresses and a ready line, and waits to be
// killed, or ends itself after sigkillWatchdog.
func sigkillChild(dir string) {
	time.AfterFunc(sigkillWatchdog, func() { os.Exit(3) })
	ctx := context.Background()
	st, err := storer.New(ctx, dir, sigkillOpts())
	if err != nil {
		fmt.Fprintln(os.Stdout, sigkillTag+"error: open:", err)
		os.Exit(2)
	}
	readyC := make(chan struct{})
	st.StartReserveWorker(ctx, pullerMock.NewMockRateReporter(0), networkRadiusFunc(0), readyC)
	<-readyC

	batch := postagetesting.MustNewBatch()
	putter := st.ReservePutter()
	for range sigkillChunks {
		ch := chunk.GenerateTestRandomChunk().WithStamp(postagetesting.MustNewBatchStamp(batch.ID))
		if err := putter.Put(ctx, ch); err != nil {
			fmt.Fprintln(os.Stdout, sigkillTag+"error: put:", err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stdout, sigkillChunk+ch.Address().String())
	}
	fmt.Fprintln(os.Stdout, sigkillReady)
	select {}
}

// A reserve put that has returned must survive a SIGKILL of the process
// (wasp #1046). Before the fix the Pebble index store kept up to one 32 KiB
// WAL block of accepted writes in process memory, so a kill lost the last
// reserve puts while their chunk data stayed in the shard files.
func TestReserveSurvivesSIGKILL(t *testing.T) {
	if dir := os.Getenv(sigkillChildEnv); dir != "" {
		sigkillChild(dir)
		return
	}
	t.Parallel()

	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReserveSurvivesSIGKILL$")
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
		addrs []swarm.Address
		err   error
	}
	resC := make(chan result, 1)
	go func() {
		var res result
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if line == sigkillReady {
				resC <- res
				return
			}
			if !strings.HasPrefix(line, sigkillTag) {
				continue
			}
			addr, ok := strings.CutPrefix(line, sigkillChunk)
			if !ok {
				res.err = fmt.Errorf("child said %q", line)
				resC <- res
				return
			}
			b, err := hex.DecodeString(addr)
			if err != nil || len(b) != swarm.HashSize {
				res.err = fmt.Errorf("child said %q", line)
				resC <- res
				return
			}
			res.addrs = append(res.addrs, swarm.NewAddress(b))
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
	if len(res.addrs) != sigkillChunks {
		t.Fatalf("child reported %d chunks, want %d", len(res.addrs), sigkillChunks)
	}

	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	ctx := context.Background()
	st, err := storer.New(ctx, dir, sigkillOpts())
	if err != nil {
		t.Fatalf("reopen after the kill: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if got := st.ReserveSize(); got != sigkillChunks {
		t.Errorf("reserve size after SIGKILL = %d, want %d", got, sigkillChunks)
	}
	missing := 0
	for _, addr := range res.addrs {
		if _, err := st.Storage().ChunkStore().Get(ctx, addr); err != nil {
			missing++
		}
	}
	if missing > 0 {
		t.Errorf("%d of %d chunks cannot be read after SIGKILL", missing, sigkillChunks)
	}
}
