// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command abuseclient is a test-only bench tool for the hardening work of
// issue #966. It connects to ONE bench node, the target, as one or more
// ultra-light peers, and repeats push-sync deliveries at a set rate:
//
//   - repeat-held: re-push chunks the target already holds, with the same
//     valid stamps;
//   - strict-origin: push chunks through the target and push each again on
//     a shallow receipt, using Bee v2.8.4's receipt check, up to a budget
//     of pushes per chunk. This is an upper-bound model of v2.8.4's
//     retries, not a replica: it leaves out the 5-minute skip of a failed
//     first hop shared across pusher retries, the 5 s preemptive retry,
//     the multiplexed parallel pushes and the pusher's unlimited retries
//     on ErrNoPush. Compare runs with a setting off and on; absolute
//     repeat rates are not comparable with mainnet.
//
// It is for the bench only. It refuses to run without an explicit target
// multiaddress and network id, refuses network id 1 (mainnet), and the
// handshake itself refuses a target on any other network than the one
// given. The stamping node is refused when GET /wallet reports the
// mainnet chain, or another chain than the network id implies. It is a
// main package under docs/, so the node binary cannot
// import it. See docs/experiments/abuse-client/spec.md and the abuse client
// section of docs/agent-playbooks/test-bench.md.
//
// Usage:
//
//	abuseclient -target /ip4/<addr>/tcp/<port>/p2p/<peer id> -network-id <id> \
//	  -pattern repeat-held -rate 10 -duration 10m -identities 8 \
//	  -po-min <target radius> -stamper-api <api> -batch-id <batch>
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// lightRefreshRate is the time-based allowance per second the node grants
// a light peer (pkg/node refreshRate / lightFactor).
const lightRefreshRate = 450_000

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "abuseclient:", err)
		}
		os.Exit(1)
	}
}

// report is the JSON written at the end of a run.
type report struct {
	Config       config    `json:"config"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Identities   int       `json:"identities_connected"`
	SetupDropped int       `json:"setup_chunks_dropped,omitempty"`
	// Schedule counts operations, not pushes: a started operation can end
	// without a push (skipped_budget, skipped_no_chunk_ready). Pushes
	// sent are Pushes.Sent.
	Schedule       scheduleResult `json:"schedule"`
	Pushes         pushReport     `json:"pushes"`
	Origin         *originReport  `json:"strict_origin,omitempty"`
	PaymentsFailed int64          `json:"payments_failed"`
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	cfg, err := parseConfig(args, stderr)
	if err != nil {
		return err
	}
	logf := func(format string, a ...any) { fmt.Fprintf(stderr, format+"\n", a...) }

	// The stamping node is checked before any key or connection is made.
	st := newStamper(cfg.StamperAPI, cfg.BatchID)
	if err := st.checkChain(ctx, cfg.NetworkID); err != nil {
		return err
	}

	// Identities.
	ids := make([]*identity, 0, cfg.Identities)
	defer func() {
		for _, id := range ids {
			_ = id.close()
		}
	}()
	for i := 0; i < cfg.Identities; i++ {
		id, err := newIdentity(ctx, cfg.NetworkID, cfg.Listen, log.Noop)
		if err != nil {
			return fmt.Errorf("identity %d: %w", i, err)
		}
		ids = append(ids, id)
		if err := id.connect(ctx, cfg.Target); err != nil {
			return fmt.Errorf("identity %d: connect to target: %w", i, err)
		}
		if err := id.waitThreshold(ctx, 15*time.Second); err != nil {
			return fmt.Errorf("identity %d: %w", i, err)
		}
	}
	target := ids[0].target
	logf("connected %d identities to target %s", len(ids), target)

	// The target starts its accounting for a new peer asynchronously.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
	}

	var payFailures counter
	payCtx, stopPay := context.WithCancel(ctx)
	defer stopPay()
	for _, id := range ids {
		go id.payLoop(payCtx, &payFailures)
	}

	// Chunks and stamps, outside the timed part.
	anchor := target
	if cfg.AnchorSet {
		anchor = cfg.Anchor
	}
	chunks := make([]swarm.Chunk, 0, cfg.Chunks)
	var priceSum uint64
	for i := 0; i < cfg.Chunks; i++ {
		ch, err := mineChunk(anchor, cfg.POMin, cfg.POMax, mineTries(cfg.POMin))
		if err != nil {
			return err
		}
		stamp, err := st.stamp(ctx, ch.Address())
		if err != nil {
			return err
		}
		chunks = append(chunks, ch.WithStamp(stamp))
		priceSum += price(target, ch.Address())
	}
	perIdentity := float64(lightRefreshRate) / (float64(priceSum) / float64(len(chunks)))
	logf("%d chunks stamped; estimated sustainable rate %.1f pushes/s per identity, %.1f for all", len(chunks), perIdentity, perIdentity*float64(len(ids)))

	peers := make([]pushPeer, len(ids))
	for i, id := range ids {
		peers[i] = id
	}

	rep := report{Config: cfg, Identities: len(ids)}
	stats := newPushStats()
	runCtx, finish := context.WithCancel(ctx)
	defer finish()

	var op func(i int)
	var origin *strictOrigin
	switch cfg.Pattern {
	case patternRepeatHeld:
		// The setup is bounded by -duration, so a target that never
		// receipts cannot hold the run.
		setupCtx, cancelSetup := context.WithTimeout(ctx, cfg.Duration)
		held, dropped := setupHeld(setupCtx, peers, chunks, cfg.NetworkID)
		cancelSetup()
		rep.SetupDropped = dropped
		if len(held) == 0 {
			return errors.New("no chunk was receipted by the target inside its own radius; raise -po-min to the target's storage radius")
		}
		logf("setup: %d chunks held by the target, %d dropped", len(held), dropped)
		op = repeatHeldOp(ctx, peers, held, cfg.NetworkID, stats)
	case patternStrictOrigin:
		origin = newStrictOrigin(peers, chunks, cfg, stats, finish)
		op = origin.op(ctx)
	}

	// Progress every 10 seconds.
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				sent, receipts, errs := stats.progress()
				logf("sent %d receipts %d errors %d", sent, receipts, errs)
			}
		}
	}()

	p := newPool(cfg.Concurrency)
	rep.Start = time.Now()
	rep.Schedule = runSchedule(runCtx, realClock{}, cfg.Rate, cfg.Duration, func(i int) bool {
		return p.tryGo(func() { op(i) })
	})
	p.wait()
	rep.End = time.Now()
	finish()
	<-progressDone

	rep.Pushes = stats.report(rep.End.Sub(rep.Start), cfg.Duration)
	if origin != nil {
		o := origin.report()
		rep.Origin = &o
	}
	rep.PaymentsFailed = payFailures.value()

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}
