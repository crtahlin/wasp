// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storer"
)

// The storer reports its sub-phase; a rename would silently drop it.
var _ interface{ ClosePhase() string } = (*storer.DB)(nil)

// The stop progress line (#1053). It changes how often a line is written,
// not what the node does, so neither value is a setting.
const (
	// stopProgressInterval is how often a running stop writes the line.
	// A stop shorter than this writes nothing.
	stopProgressInterval = 30 * time.Second
	// stopProgressWarnAfter is when the line moves from info to warning
	// level, so an operator at warning verbosity still sees a long stop.
	stopProgressWarnAfter = 60 * time.Second
)

// Names in waiting_on that are steps rather than closers.
const (
	stopStepAPIServer  = "api server"
	stopStepRevealWait = "reveal-wait"
	stopStepLocalstore = "localstore"
)

// storeCloseState is what store_closed reports. A kill while it is
// storeOpen leaves sharky's dirty marker, so the next start runs a full
// recovery.
type storeCloseState int

const (
	storeOpen storeCloseState = iota
	storeClosed
	storeClosedWithError
)

func (s storeCloseState) String() string {
	switch s {
	case storeClosed:
		return "true"
	case storeClosedWithError:
		return "closed_with_error"
	default:
		return "false"
	}
}

// stopProgress records what a running stop waits on.
type stopProgress struct {
	mu      sync.Mutex
	running []string // started and not finished, in start order
	store   storeCloseState
	// storePhase names the storer's part of its Close; nil when the
	// localstore does not report one.
	storePhase func() string
}

func newStopProgress(localstore any) *stopProgress {
	p := &stopProgress{}
	if s, ok := localstore.(interface{ ClosePhase() string }); ok {
		p.storePhase = s.ClosePhase
	}
	return p
}

func (p *stopProgress) begin(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = append(p.running, name)
}

func (p *stopProgress) end(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := slices.Index(p.running, name); i >= 0 {
		p.running = slices.Delete(p.running, i, i+1)
	}
}

// storeDone records that the localstore's Close returned.
func (p *stopProgress) storeDone(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.store = storeClosedWithError
	} else {
		p.store = storeClosed
	}
}

// snapshot returns waiting_on, with the storer's sub-phase on the
// localstore entry, and store_closed.
func (p *stopProgress) snapshot() (string, string) {
	p.mu.Lock()
	running := slices.Clone(p.running)
	store := p.store
	p.mu.Unlock()

	for i, name := range running {
		if name != stopStepLocalstore || p.storePhase == nil {
			continue
		}
		if phase := p.storePhase(); phase != "" {
			running[i] = name + ":" + phase
		}
	}
	return "[" + strings.Join(running, ", ") + "]", store.String()
}

// report writes the line every interval until done is closed: info level
// until warnAfter, warning level after.
func (p *stopProgress) report(done <-chan struct{}, logger log.Logger, interval, warnAfter time.Duration) {
	start := time.Now()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		elapsed := time.Since(start)
		waitingOn, storeClosed := p.snapshot()
		kv := []any{
			"elapsed", elapsed.Round(time.Second),
			"waiting_on", waitingOn,
			"store_closed", storeClosed,
		}
		if elapsed >= warnAfter {
			logger.Warning("stop in progress", kv...)
		} else {
			logger.Info("stop in progress", kv...)
		}
	}
}

// stopProgressTiming returns the line's interval and warning threshold.
func (b *Bee) stopProgressTiming() (time.Duration, time.Duration) {
	interval, warnAfter := b.stopProgressInterval, b.stopProgressWarnAfter
	if interval <= 0 {
		interval = stopProgressInterval
	}
	if warnAfter <= 0 {
		warnAfter = stopProgressWarnAfter
	}
	return interval, warnAfter
}
