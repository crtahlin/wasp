// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storer_test

import (
	"testing"
	"time"

	storer "github.com/ethersphere/bee/v2/pkg/storer"
)

// releaseCloser blocks Close until release is closed.
type releaseCloser struct {
	release chan struct{}
}

func (c *releaseCloser) Close() error {
	<-c.release
	return nil
}

func waitForPhase(t *testing.T, db *storer.DB, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if db.ClosePhase() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("close phase %q, want %q", db.ClosePhase(), want)
}

// TestClosePhase is #1053: the stop progress line names the part of Close
// that is running, in order: the drains, the wait for admitted store work,
// the close of the index store and sharky.
func TestClosePhase(t *testing.T) {
	t.Parallel()

	engine := &releaseCloser{release: make(chan struct{})}
	db := storer.NewForCloseTest(t, engine, 5*time.Second)
	work := make(chan struct{})
	storer.BlockStoreWork(db, work)
	releaseDrain := storer.HoldInFlight(db)

	if p := db.ClosePhase(); p != "" {
		t.Fatalf("phase %q before Close, want none", p)
	}

	done := make(chan error, 1)
	go func() { done <- db.Close() }()

	waitForPhase(t, db, "drain")
	releaseDrain()
	waitForPhase(t, db, "store-work")
	close(work)
	waitForPhase(t, db, "engine-close")
	close(engine.release)

	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if p := db.ClosePhase(); p != "closed" {
		t.Fatalf("phase %q after Close, want closed", p)
	}
}
