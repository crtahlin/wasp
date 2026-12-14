// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendsimulation"
)

// The tests of docs/experiments/nonce-floor/spec.md (#934): an endpoint
// that falls behind the node's own last mined transaction must not make
// the node sign a new transaction with that transaction's nonce.

// laggingBackend is one endpoint of the simulated chain that can be made
// to answer as if it were behind: its chain nonce and pending nonce are
// then a fixed value, as the local test chain's lag mode answers. It can
// also hide receipts, so that a test sees one source of the floor alone.
type laggingBackend struct {
	transaction.Backend
	lagged       atomic.Bool
	lagNonce     atomic.Uint64
	hideReceipts atomic.Bool
}

func (b *laggingBackend) lag(nonce uint64) {
	b.lagNonce.Store(nonce)
	b.lagged.Store(true)
}

func (b *laggingBackend) NonceAt(ctx context.Context, a common.Address, n *big.Int) (uint64, error) {
	if n == nil && b.lagged.Load() {
		return b.lagNonce.Load(), nil
	}
	return b.Backend.NonceAt(ctx, a, n)
}

func (b *laggingBackend) PendingNonceAt(ctx context.Context, a common.Address) (uint64, error) {
	if b.lagged.Load() {
		return b.lagNonce.Load(), nil
	}
	return b.Backend.PendingNonceAt(ctx, a)
}

func (b *laggingBackend) TransactionReceipt(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	if b.hideReceipts.Load() {
		return nil, ethereum.NotFound
	}
	return b.Backend.TransactionReceipt(ctx, h)
}

// floorHarness is a harness on one lagging endpoint.
func floorHarness(t *testing.T, cfg harnessConfig) (*harness, *laggingBackend) {
	t.Helper()
	var lb *laggingBackend
	cfg.backend = func(c *backendsimulation.Chain) transaction.Backend {
		lb = &laggingBackend{Backend: c.Endpoint("only")}
		return lb
	}
	return newHarness(t, cfg), lb
}

func readFloor(t *testing.T, store storage.StateStorer) (uint64, bool) {
	t.Helper()
	var v uint64
	err := store.Get(transaction.NonceFloorKey, &v)
	if errors.Is(err, storage.ErrNotFound) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return v, true
}

// waitFloor waits until the floor is at least want.
func waitFloor(t *testing.T, store storage.StateStorer, want uint64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v, ok := readFloor(t, store); ok && v >= want {
			return
		}
		if time.Now().After(deadline) {
			v, ok := readFloor(t, store)
			t.Fatalf("nonce floor is %d (set %v), want at least %d", v, ok, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// mineUntilNonce mines until the chain nonce of the sender reaches n.
func (h *harness) mineUntilNonce(n uint64) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for h.chain.Nonce(h.sender) < n {
		if time.Now().After(deadline) {
			h.t.Fatalf("chain nonce %d, want %d (%s)", h.chain.Nonce(h.sender), n, h.chain)
		}
		h.chain.Mine()
		time.Sleep(2 * time.Millisecond)
	}
}

func (h *harness) mustSend(description string) common.Hash {
	h.t.Helper()
	txHash, err := h.send(context.Background(), description, 1)
	if err != nil {
		h.t.Fatalf("send %s: %v", description, err)
	}
	return txHash
}

// sendNonce sends and returns the stored nonce, whatever the send answered:
// a reused nonce is refused by the chain with "nonce too low".
func (h *harness) sendNonce(description string) uint64 {
	h.t.Helper()
	txHash, err := h.send(context.Background(), description, 1)
	if txHash == (common.Hash{}) {
		h.t.Fatalf("send %s was not stored: %v", description, err)
	}
	return h.stored(txHash).Nonce
}

// sendNotBroadcast runs a send whose hook stops it after the nonce was
// chosen: the pending entries are looked at and nothing new is kept.
func (h *harness) sendNotBroadcast() {
	h.t.Helper()
	recipient := common.HexToAddress("0x1234")
	stop := errors.New("stopped by the test")
	_, err := h.svc.SendWithHook(context.Background(), &transaction.TxRequest{To: &recipient, Value: big.NewInt(1), GasLimit: 21_000, Description: "stopped"}, 0,
		func(common.Hash) error { return stop })
	if !errors.Is(err, stop) {
		h.t.Fatalf("send with stopping hook: %v", err)
	}
}

// A transaction is mined and seen mined, its entry is removed while the
// endpoint is current, and the endpoint then answers the nonce from before
// it. The next send takes the next free nonce. Fails on main.
func TestNonceFloorLagAfterReceipt(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})

	first := h.mustSend("first")
	if _, err := h.waitReceipt(first); err != nil {
		t.Fatal(err)
	}
	second := h.mustSend("second")
	if _, err := h.waitReceipt(second); err != nil {
		t.Fatal(err)
	}
	n := h.stored(second).Nonce
	h.check() // the entries are removed: the chain nonce is past them
	if h.isPending(second) {
		t.Fatal("the mined entry was not removed")
	}

	lb.lag(n)
	if got := h.sendNonce("lagged"); got != n+1 {
		t.Fatalf("nonce %d with a lagging endpoint, want %d", got, n+1)
	}
}

// Restart: a pending entry not marked mined, its transaction mined while
// the node was stopped; the start removes the entry, and the endpoint then
// lags. The next send takes the next free nonce. Fails on main.
func TestNonceFloorRestart(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})
	lb.hideReceipts.Store(true) // no receipt reaches the node

	txHash := h.mustSend("commit")
	n := h.stored(txHash).Nonce
	floorBefore, _ := readFloor(t, h.store)
	if floorBefore > n {
		t.Fatalf("floor %d already covers nonce %d before the restart", floorBefore, n)
	}
	_ = h.svc.Close()
	_ = h.monitor.Close()
	h.mineUntilNonce(n + 1)
	h.start()
	if h.isPending(txHash) {
		t.Fatal("the start did not remove the settled entry")
	}

	lb.lag(n)
	if got := h.sendNonce("reveal"); got != n+1 {
		t.Fatalf("nonce %d after a restart with a lagging endpoint, want %d", got, n+1)
	}
}

// Race through keptPending: the entry is removed by keptPending before any
// receipt; the floor is raised there alone, and a lagging endpoint then
// does not make the node reuse the nonce. Fails on main.
func TestNonceFloorKeptPendingSource(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})
	lb.hideReceipts.Store(true)

	txHash := h.mustSend("first")
	n := h.stored(txHash).Nonce
	h.mineUntilNonce(n + 1)
	h.sendNotBroadcast() // keptPending removes the entry
	if h.isPending(txHash) {
		t.Fatal("keptPending did not remove the settled entry")
	}

	lb.lag(n)
	if got := h.sendNonce("lagged"); got != n+1 {
		t.Fatalf("nonce %d with a lagging endpoint, want %d", got, n+1)
	}
	if v, _ := readFloor(t, h.store); v != n+1 {
		t.Fatalf("floor %d after keptPending removed nonce %d, want %d", v, n, n+1)
	}
}

// Race through the watchdog: the same with the watchdog's check removing
// the entry. Fails on main.
func TestNonceFloorWatchdogSource(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})
	lb.hideReceipts.Store(true)

	txHash := h.mustSend("first")
	n := h.stored(txHash).Nonce
	h.mineUntilNonce(n + 1)
	h.check()
	if h.isPending(txHash) {
		t.Fatal("the watchdog did not remove the settled entry")
	}

	lb.lag(n)
	if got := h.sendNonce("lagged"); got != n+1 {
		t.Fatalf("nonce %d with a lagging endpoint, want %d", got, n+1)
	}
	if v, _ := readFloor(t, h.store); v != n+1 {
		t.Fatalf("floor %d after the watchdog removed nonce %d, want %d", v, n, n+1)
	}
}

// The receipt alone raises the floor, with the entry still in place.
func TestNonceFloorReceiptSource(t *testing.T) {
	t.Parallel()
	h, _ := floorHarness(t, harnessConfig{})

	txHash := h.mustSend("first")
	n := h.stored(txHash).Nonce
	if _, err := h.waitReceipt(txHash); err != nil {
		t.Fatal(err)
	}
	waitFloor(t, h.store, n+1)
	if !h.isPending(txHash) {
		t.Fatal("the entry was removed: this test must see the receipt alone")
	}
}

// opStore records the state store operations on the floor and on pending
// entries, and can fail the floor's synced write.
type opStore struct {
	storage.StateStorer
	mu        sync.Mutex
	ops       []string
	failFloor atomic.Bool
}

func (s *opStore) record(op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, op)
}

func (s *opStore) PutSync(key string, v any) error {
	if key == transaction.NonceFloorKey {
		if s.failFloor.Load() {
			return errors.New("disk full")
		}
		s.record("floor")
	}
	return s.StateStorer.PutSync(key, v)
}

func (s *opStore) Delete(key string) error {
	if strings.HasPrefix(key, "transaction_pending_") {
		s.record("delete " + key)
	}
	return s.StateStorer.Delete(key)
}

func (s *opStore) Iterate(prefix string, f storage.StateIterFunc) error {
	if prefix == "transaction_pending_" {
		s.record("list")
	}
	return s.StateStorer.Iterate(prefix, f)
}

func (s *opStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = nil
}

func (s *opStore) sequence() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

// floorBeforeDelete checks that the removal of txHash's pending entry
// follows a synced floor write.
func floorBeforeDelete(t *testing.T, ops []string, txHash common.Hash) {
	t.Helper()
	floor := false
	for _, op := range ops {
		switch op {
		case "floor":
			floor = true
		case "delete " + transaction.PendingTransactionKey(txHash):
			if !floor {
				t.Fatalf("the pending entry was removed before the floor was written: %v", ops)
			}
			return
		}
	}
	t.Fatalf("the pending entry was not removed: %v", ops)
}

// At both removal sites the floor's synced write comes before the entry is
// removed; a failed floor write keeps the entry.
func TestNonceFloorWrittenBeforeDelete(t *testing.T) {
	t.Parallel()

	for _, site := range []string{"keptPending", "watchdog"} {
		t.Run(site, func(t *testing.T) {
			t.Parallel()
			var ops *opStore
			h, lb := floorHarness(t, harnessConfig{store: func(s storage.StateStorer) storage.StateStorer {
				ops = &opStore{StateStorer: s}
				return ops
			}})
			lb.hideReceipts.Store(true)
			remove := func() {
				if site == "keptPending" {
					h.sendNotBroadcast()
				} else {
					h.check()
				}
			}

			// a failed floor write keeps the entry, and its nonce counts
			kept := h.mustSend("kept")
			n := h.stored(kept).Nonce
			h.mineUntilNonce(n + 1)
			ops.failFloor.Store(true)
			remove()
			if !h.isPending(kept) {
				t.Fatal("the entry was removed although the floor write failed")
			}
			lb.lag(n)
			ops.failFloor.Store(false)
			if site == "keptPending" {
				// the lagged chain nonce keeps the entry; its nonce counts
				if got := h.sendNonce("after failed write"); got != n+1 {
					t.Fatalf("nonce %d after a failed floor write, want %d", got, n+1)
				}
			}
			lb.lagged.Store(false)

			ops.reset()
			remove()
			if h.isPending(kept) {
				t.Fatal("the settled entry was not removed")
			}
			floorBeforeDelete(t, ops.sequence(), kept)
		})
	}
}

// Concurrent raises never lower the floor. The store makes concurrent
// readers of the floor meet, so a raise that is not one step loses.
func TestNonceFloorConcurrentRaises(t *testing.T) {
	t.Parallel()
	meet := &meetingStore{}
	h, _ := floorHarness(t, harnessConfig{store: func(s storage.StateStorer) storage.StateStorer {
		meet.StateStorer = s
		return meet
	}})
	meet.on.Store(true)

	for round := range 20 {
		base := uint64(1000 * (round + 1))
		values := rand.Perm(16)
		var wg sync.WaitGroup
		for _, v := range values {
			wg.Go(func() {
				if err := transaction.RaiseFloor(h.svc, base+uint64(v)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if got, _ := readFloor(t, h.store); got != base+15 {
			t.Fatalf("round %d: floor %d after concurrent raises, want %d", round, got, base+15)
		}
	}
	if err := transaction.RaiseFloor(h.svc, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := readFloor(t, h.store); got != 20*1000+15 {
		t.Fatalf("a lower raise changed the floor to %d", got)
	}
}

// meetingStore holds a read of the floor until a second reader arrives or
// a short time passes.
type meetingStore struct {
	storage.StateStorer
	on      atomic.Bool
	mu      sync.Mutex
	waiting chan struct{}
}

func (s *meetingStore) Get(key string, v any) error {
	err := s.StateStorer.Get(key, v)
	if key != transaction.NonceFloorKey || !s.on.Load() {
		return err
	}
	s.mu.Lock()
	if s.waiting == nil {
		ch := make(chan struct{})
		s.waiting = ch
		s.mu.Unlock()
		select {
		case <-ch:
		case <-time.After(5 * time.Millisecond):
			s.mu.Lock()
			if s.waiting == ch {
				s.waiting = nil
			}
			s.mu.Unlock()
		}
		return err
	}
	close(s.waiting)
	s.waiting = nil
	s.mu.Unlock()
	return err
}

// interleavingStore runs a function once, right after the next read of
// the floor.
type interleavingStore struct {
	storage.StateStorer
	after atomic.Pointer[func()]
}

func (s *interleavingStore) Get(key string, v any) error {
	err := s.StateStorer.Get(key, v)
	if key == transaction.NonceFloorKey {
		if f := s.after.Swap(nil); f != nil {
			(*f)()
		}
	}
	return err
}

// Read order: the watchdog raises the floor and removes the entry between
// the send's listing of the pending entries and its read of the floor. The
// nonce is still the next free one.
func TestNonceFloorReadOrder(t *testing.T) {
	t.Parallel()
	inter := &interleavingStore{}
	h, lb := floorHarness(t, harnessConfig{store: func(s storage.StateStorer) storage.StateStorer {
		inter.StateStorer = s
		return inter
	}})
	lb.hideReceipts.Store(true)

	txHash := h.mustSend("first")
	n := h.stored(txHash).Nonce
	h.mineUntilNonce(n + 1)
	lb.lag(n) // the lagging chain nonce keeps the entry in the listing

	ran := false
	settle := func() {
		ran = true
		if err := transaction.SettleLikeWatchdog(h.svc, txHash); err != nil {
			t.Error(err)
		}
	}
	inter.after.Store(&settle)
	if got := h.sendNonce("lagged"); got != n+1 {
		t.Fatalf("nonce %d with the entry removed between the listing and the floor read, want %d", got, n+1)
	}
	if !ran {
		t.Fatal("the floor was not read during the send")
	}
}

// startStore records when the floor is first written and when the pending
// entries are first listed.
type startStore struct {
	storage.StateStorer
	mu  sync.Mutex
	ops []string
}

func (s *startStore) PutSync(key string, v any) error {
	if key == transaction.NonceFloorKey {
		s.mu.Lock()
		s.ops = append(s.ops, fmt.Sprintf("floor=%v", v))
		s.mu.Unlock()
	}
	return s.StateStorer.PutSync(key, v)
}

func (s *startStore) Iterate(prefix string, f storage.StateIterFunc) error {
	if prefix == "transaction_pending_" {
		s.mu.Lock()
		s.ops = append(s.ops, "list")
		s.mu.Unlock()
	}
	return s.StateStorer.Iterate(prefix, f)
}

// First start: an absent floor is seeded from the chain nonce before the
// pending entries are looked at; a floor that is set is not touched; a
// chain nonce that cannot be read leaves the floor absent.
func TestNonceFloorSeededAtFirstStart(t *testing.T) {
	t.Parallel()

	t.Run("seeded before the pending entries", func(t *testing.T) {
		t.Parallel()
		var ss *startStore
		h, lb := floorHarness(t, harnessConfig{store: func(s storage.StateStorer) storage.StateStorer {
			ss = &startStore{StateStorer: s}
			return ss
		}})
		// a node with history: the chain nonce is 7 at its next start
		_ = h.svc.Close()
		_ = h.monitor.Close()
		if err := h.store.Delete(transaction.NonceFloorKey); err != nil {
			t.Fatal(err)
		}
		lb.lag(7)
		ss.mu.Lock()
		ss.ops = nil
		ss.mu.Unlock()
		h.start()
		ss.mu.Lock()
		ops := append([]string(nil), ss.ops...)
		ss.mu.Unlock()
		if len(ops) < 2 || ops[0] != "floor=7" || ops[1] != "list" {
			t.Fatalf("start sequence %v, want the floor seeded with 7 before the listing", ops)
		}

		// set floors are not seeded again
		if err := transaction.RaiseFloor(h.svc, 20); err != nil {
			t.Fatal(err)
		}
		h.restart()
		if v, _ := readFloor(t, h.store); v != 20 {
			t.Fatalf("floor %d after a restart, want 20", v)
		}
	})

	t.Run("chain nonce unavailable", func(t *testing.T) {
		t.Parallel()
		h, _ := floorHarness(t, harnessConfig{})
		_ = h.svc.Close()
		_ = h.monitor.Close()
		if err := h.store.Delete(transaction.NonceFloorKey); err != nil {
			t.Fatal(err)
		}
		h.backend = nonceFailBackend{h.backend}
		h.start()
		if _, ok := readFloor(t, h.store); ok {
			t.Fatal("the floor was seeded without a chain nonce")
		}
	})
}

type nonceFailBackend struct{ transaction.Backend }

func (nonceFailBackend) NonceAt(context.Context, common.Address, *big.Int) (uint64, error) {
	return 0, errors.New("endpoint down")
}

// The floor survives a restart and only rises; the reset setting deletes
// it at start, logs the deleted value, and the floor is seeded again from
// the chain nonce.
func TestNonceFloorRestartAndReset(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})

	if err := transaction.RaiseFloor(h.svc, 50); err != nil {
		t.Fatal(err)
	}
	if err := transaction.RaiseFloor(h.svc, 30); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if v, _ := readFloor(t, h.store); v != 50 {
		t.Fatalf("floor %d after a restart, want 50", v)
	}

	lb.lag(4) // the chain nonce after a reset of the chain
	h.opts = []transaction.Option{transaction.WithResetNonceFloor(true)}
	h.restart()
	if v, ok := readFloor(t, h.store); !ok || v != 4 {
		t.Fatalf("floor %d (set %v) after the reset, want 4 seeded from the chain nonce", v, ok)
	}
	if h.logs.count("deleted the transaction nonce floor") != 1 || h.logs.count(`"deleted_floor"=50`) != 1 {
		t.Fatalf("the reset did not log the deleted floor once: %s", h.logs.buf.String())
	}

	// the reset option with no floor stored: nothing to delete, and the
	// operator is told so
	_ = h.svc.Close()
	_ = h.monitor.Close()
	if err := h.store.Delete(transaction.NonceFloorKey); err != nil {
		t.Fatal(err)
	}
	h.start()
	if h.logs.count("there is no transaction nonce floor to delete") != 1 {
		t.Fatalf("the reset with no floor was not logged once: %s", h.logs.buf.String())
	}
	if h.logs.count("deleted the transaction nonce floor") != 1 {
		t.Fatal("the reset with no floor logged a deletion")
	}

	// the reset option off: nothing is deleted
	if err := transaction.RaiseFloor(h.svc, 60); err != nil {
		t.Fatal(err)
	}
	h.opts = []transaction.Option{transaction.WithResetNonceFloor(false)}
	h.restart()
	if v, _ := readFloor(t, h.store); v != 60 {
		t.Fatalf("floor %d without the reset, want 60", v)
	}
	if h.logs.count("there is no transaction nonce floor to delete") != 1 {
		t.Fatal("a start without the reset logged that there was no floor to delete")
	}
}

// With an endpoint that is not behind, every nonce is the endpoint's
// pending nonce or a stored transaction's, as before the floor: sends,
// a replacement and a cancellation.
func TestNonceFloorNoChangeWithCurrentEndpoint(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})

	expectSend := func(name string) common.Hash {
		t.Helper()
		want, err := lb.PendingNonceAt(context.Background(), h.sender)
		if err != nil {
			t.Fatal(err)
		}
		txHash := h.mustSend(name)
		if got := h.stored(txHash).Nonce; got != want {
			t.Fatalf("%s: nonce %d, want the endpoint's pending nonce %d", name, got, want)
		}
		return txHash
	}

	a := expectSend("a")
	if _, err := h.waitReceipt(a); err != nil {
		t.Fatal(err)
	}
	h.check()
	b := expectSend("b") // pooled, not mined
	c := expectSend("c") // above a pooled one
	replaced, err := h.svc.ReplaceTransaction(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := h.stored(replaced).Nonce, h.stored(b).Nonce; got != want {
		t.Fatalf("replacement nonce %d, want %d", got, want)
	}
	cancelled, err := h.svc.CancelTransaction(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := h.stored(cancelled).Nonce, h.stored(c).Nonce; got != want {
		t.Fatalf("cancellation nonce %d, want %d", got, want)
	}
	h.mineUntilNonce(h.stored(c).Nonce + 1)
	h.check()
	expectSend("d")

	if got := metricValue(t, transaction.NonceBelowFloorMetric(h.svc)); got != 0 {
		t.Fatalf("below-floor counter %v with a current endpoint", got)
	}
	if n := h.logs.count("pending nonce is below a nonce this node knows is used"); n != 0 {
		t.Fatalf("%d below-floor warnings with a current endpoint", n)
	}
}

// The warning is logged when the gap starts and then at most every 10
// minutes while it lasts, and again when a new gap starts; the counter
// counts every nonce chosen below the floor.
func TestNonceFloorWarningAndCounter(t *testing.T) {
	t.Parallel()
	h, lb := floorHarness(t, harnessConfig{})
	const warning = "pending nonce is below a nonce this node knows is used"
	if err := transaction.RaiseFloor(h.svc, 5); err != nil {
		t.Fatal(err)
	}
	counter := transaction.NonceBelowFloorMetric(h.svc)
	expect := func(step string, warnings int, count float64) {
		t.Helper()
		if n := h.logs.count(warning); n != warnings {
			t.Fatalf("%s: %d warnings, want %d", step, n, warnings)
		}
		if got := metricValue(t, counter); got != count {
			t.Fatalf("%s: counter %v, want %v", step, got, count)
		}
	}

	lb.lag(0)
	h.sendNonce("one")
	expect("gap starts", 1, 1)
	if h.logs.count(`"endpoint"="#1"`) == 0 || h.logs.count(`"pending_nonce"=0`) == 0 || h.logs.count(`"floor"=5`) == 0 {
		t.Fatalf("the warning does not name the endpoint, its pending nonce and the floor: %s", h.logs.buf.String())
	}
	h.sendNonce("two")
	expect("same gap", 1, 2)
	h.clock.advance(transaction.NonceFloorWarnRepeat - time.Second)
	h.sendNonce("three")
	expect("within the repeat time", 1, 3)
	h.clock.advance(2 * time.Second)
	h.sendNonce("four")
	expect("after the repeat time", 2, 4)

	lb.lag(100) // the endpoint is current again: the gap closes
	h.sendNonce("current")
	expect("gap closed", 2, 4)
	lb.lag(0)
	h.sendNonce("again")
	expect("a new gap", 3, 5)
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
