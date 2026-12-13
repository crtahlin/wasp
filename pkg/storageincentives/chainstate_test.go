// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// recordingStore records every write: its key and whether it was synced.
// failChain fails the synced write of the chain state.
type recordingStore struct {
	storage.StateStorer
	mu        sync.Mutex
	writes    []string
	failChain bool
}

func (s *recordingStore) PutSync(key string, obj any) error {
	s.mu.Lock()
	fail := s.failChain && key == chainStateKey
	s.writes = append(s.writes, "sync:"+key)
	s.mu.Unlock()
	if fail {
		return errors.New("disk full")
	}
	return s.StateStorer.PutSync(key, obj)
}

func (s *recordingStore) Put(key string, obj any) error {
	s.mu.Lock()
	s.writes = append(s.writes, "put:"+key)
	s.mu.Unlock()
	return s.StateStorer.Put(key, obj)
}

func (s *recordingStore) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

func indexOfWrite(writes []string, w string) int {
	for i, x := range writes {
		if x == w {
			return i
		}
	}
	return -1
}

var testChain = ChainState{RoundLength: 152, ChainID: 100, RedistributionAddress: common.HexToAddress("0x6000000000000000000000000000000000000001")}

// TestCommitPersistsChainStateFirst checks that a commit persists the
// round length, chain ID and redistribution address with a synced write
// before its commit key, only when they change (spec section 5.3).
func TestCommitPersistsChainStateFirst(t *testing.T) {
	t.Parallel()

	store := &recordingStore{StateStorer: mock.NewStateStore()}
	f := newRevealFixture(t, store, newFakeChain(13), newFakeTxs())
	f.revealer.SetChain(testChain)

	if err := f.revealer.beginCommit(1, []byte("key")); err != nil {
		t.Fatal(err)
	}
	writes := store.log()
	chainAt, keyAt := indexOfWrite(writes, "sync:"+chainStateKey), indexOfWrite(writes, "sync:"+redistributionStatusKey)
	if chainAt < 0 || keyAt < 0 || chainAt > keyAt {
		t.Fatalf("writes %v: want the synced chain state before the synced commit key", writes)
	}
	got, ok, err := LoadChainState(store)
	if err != nil || !ok || got != testChain {
		t.Fatalf("persisted %+v %v %v, want %+v", got, ok, err, testChain)
	}

	// the same values: no second write
	f.revealer.endCommit(1, nil)
	if err := f.revealer.beginCommit(2, []byte("key")); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(store.log(), " "), chainStateKey); n != 1 {
		t.Fatalf("chain state written %d times for unchanged values", n)
	}

	// another contract: written again, also after a restart
	f.revealer.endCommit(2, nil)
	f.restart(t)
	other := testChain
	other.RedistributionAddress = common.HexToAddress("0x6000000000000000000000000000000000000002")
	f.revealer.SetChain(other)
	if err := f.revealer.beginCommit(3, []byte("key")); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := LoadChainState(store); got != other {
		t.Fatalf("persisted %+v after a change, want %+v", got, other)
	}
}

// TestNoCommitWithoutChainState checks the behaviour change: when the chain
// state cannot be persisted, no commit is made, and the error says why.
func TestNoCommitWithoutChainState(t *testing.T) {
	t.Parallel()

	store := &recordingStore{StateStorer: mock.NewStateStore(), failChain: true}
	f := newRevealFixture(t, store, newFakeChain(13), newFakeTxs())
	f.revealer.SetChain(testChain)
	f.setSample(1)

	sample, _ := f.state().SampleData(0)
	err := f.agent.commit(context.Background(), sample, 1)
	if err == nil || !strings.Contains(err.Error(), "not committing") || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("commit error %v, want it to say it did not commit and why", err)
	}
	if _, ok := f.state().CommitKey(1); ok {
		t.Fatal("commit key stored without the chain state")
	}
	if commits, _ := f.contract.counts(); commits != 0 {
		t.Fatalf("%d commits sent without the chain state", commits)
	}
}

// TestStartupRoundLength checks that a round committed before the start is
// revealed with the length it was committed with, the persisted one, while
// the configured length differs (spec section 5.3, "The early reveal after
// a restart").
func TestStartupRoundLength(t *testing.T) {
	t.Parallel()

	// committed with 76-block rounds: round 10 is blocks 760 to 835, its
	// reveal phase 779 to 797, its claim phase from 798
	store := mock.NewStateStore()
	f := newRevealFixture(t, store, newFakeChain(785), newFakeTxs())
	if err := f.state().SetCommitKey(10, []byte("key")); err != nil {
		t.Fatal(err)
	}
	f.state().SetCurrentBlock(785)
	f.blocksPerRound, f.blocksPerPhase = 152, 38
	f.restart(t)
	f.revealer.SetStartupRoundLength(76)

	round, deadline, ok := f.revealer.Pending()
	if !ok || round != 10 || deadline != 798 {
		t.Fatalf("pending round %d deadline %d ok %v, want round 10 until block 798", round, deadline, ok)
	}
	if r, last, ok := f.revealer.OwedAtStart(); !ok || r != 10 || last != 797 {
		t.Fatalf("owed at start: round %d last block %d ok %v", r, last, ok)
	}
	if got := f.revealer.revealStart(10); got != 779 {
		t.Fatalf("reveal start %d, want 779", got)
	}
	// a round not committed before the start uses the configured length
	if got := f.revealer.claimStart(11); got != 11*152+76 {
		t.Fatalf("claim start of a new round %d, want %d", got, 11*152+76)
	}

	// a startup round revealed since is no longer owed
	f.state().SetHasRevealed(10)
	if r, _, ok := f.revealer.OwedAtStart(); ok {
		t.Fatalf("round %d owed after its reveal", r)
	}

	// with no startup length set, the configured length decides
	f.restart(t)
	if _, _, ok := f.revealer.Pending(); ok {
		t.Fatal("pending under the configured length, where block 785 is round 5")
	}
}

// TestWaitBudgetFloor checks that a refused start bounds the reveal wait
// with at least the given block time, not a too short configured one
// (spec section 12, "The reveal wait after a refusal").
func TestWaitBudgetFloor(t *testing.T) {
	t.Parallel()

	f := revealFixtureInRevealPhase(t)
	f.state().SetCurrentBlock(f.chain.block())
	base := f.revealer.WaitBudget()
	if base <= 0 {
		t.Fatal("no reveal pending")
	}
	f.revealer.SetMinWaitBlockTime(5 * testBlockTime)
	if got := f.revealer.WaitBudget(); got != 5*base {
		t.Fatalf("budget %v with a 5 s floor, want %v", got, 5*base)
	}
	f.revealer.SetMinWaitBlockTime(testBlockTime / 2)
	if got := f.revealer.WaitBudget(); got != base {
		t.Fatalf("budget %v with a floor below the block time, want %v", got, base)
	}
}

// TestEarlyRevealChecksRealHead checks that the early reveal does not give
// up on the estimated block number alone: the estimate is past the claim
// start, the real head is not, and the reveal is sent (spec section 12,
// "The early reveal checks a real head before giving up").
func TestEarlyRevealChecksRealHead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// the claim phase of round 1 starts at block 20; the chain is at
		// 16, the estimate says 22
		chain := newFakeChain(testBlocksPerRound + 4)
		est := &aheadChain{fakeChain: chain, ahead: 6}
		f := newRevealFixture(t, mock.NewStateStore(), chain, newFakeTxs())
		f.setSample(1)
		if err := f.state().SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}
		f.state().SetCurrentBlock(chain.block())
		f.revealer.backend = est

		f.revealer.StartEarlyReveal()
		time.Sleep(3 * testBlockTime)
		synctest.Wait()
		if !f.state().HasRevealed(1) {
			t.Fatal("early reveal gave up on the estimate while the real head was in the reveal phase")
		}
		_ = f.revealer.Close()
	})
}

// TestEarlyRevealGivesUpOnRealHead checks that a real head past the claim
// start still ends the early reveal.
func TestEarlyRevealGivesUpOnRealHead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		chain := newFakeChain(2*testBlocksPerRound - 3) // round 1's claim phase
		f := newRevealFixture(t, mock.NewStateStore(), chain, newFakeTxs())
		f.setSample(1)
		if err := f.state().SetCommitKey(1, []byte("key")); err != nil {
			t.Fatal(err)
		}
		f.state().SetCurrentBlock(chain.block())

		f.revealer.StartEarlyReveal()
		time.Sleep(3 * testBlockTime)
		synctest.Wait()
		if _, reveals := f.contract.counts(); reveals != 0 {
			t.Fatal("revealed in the claim phase")
		}
		_ = f.revealer.Close()
	})
}

// aheadChain estimates the block number ahead of its real headers, as the
// wrapped backend can with a block time that is too short.
type aheadChain struct {
	*fakeChain
	ahead uint64
}

func (c *aheadChain) BlockNumber(ctx context.Context) (uint64, error) {
	b, err := c.fakeChain.BlockNumber(ctx)
	return b + c.ahead, err
}

// TestStopWaitChecksRealHead checks that the stop wait, like the early
// reveal, does not give up on the estimated block number alone.
func TestStopWaitChecksRealHead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := revealFixtureInRevealPhase(t) // block 17, claim phase from 20
		f.state().SetCurrentBlock(f.chain.block())
		f.revealer.backend = &aheadChain{fakeChain: f.chain, ahead: 6}
		if err := f.revealer.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !f.state().HasRevealed(1) {
			t.Fatal("the stop wait gave up on the estimate while the real head was in the reveal phase")
		}
		_ = f.revealer.Close()
	})
}

// TestOwedRound checks that the round a reveal is owed for is the newest
// with a commit key and no reveal, whatever order the stored rounds are
// visited in. Many owed rounds, read many times, make an answer that
// depends on the map's iteration order fail the test on every run.
func TestOwedRound(t *testing.T) {
	t.Parallel()

	f := newRevealFixture(t, mock.NewStateStore(), newFakeChain(13), newFakeTxs())
	if _, ok := f.state().OwedRound(); ok {
		t.Fatal("owed with no commit key")
	}
	// owed: rounds 10 to 29; newer rounds are revealed or have no key
	for round := uint64(10); round < 30; round++ {
		if err := f.state().SetCommitKey(round, []byte("key")); err != nil {
			t.Fatal(err)
		}
	}
	for round := uint64(30); round < 40; round++ {
		if err := f.state().SetCommitKey(round, []byte("key")); err != nil {
			t.Fatal(err)
		}
		f.state().SetHasRevealed(round)
	}
	f.state().SetSampleData(50, SampleData{}, 0) // a round with data but no commit key
	for i := 0; i < 200; i++ {
		if round, ok := f.state().OwedRound(); !ok || round != 29 {
			t.Fatalf("read %d: owed round %d %v, want 29", i, round, ok)
		}
	}
}

// rawEntry stores the given bytes as they are.
type rawEntry []byte

func (r rawEntry) MarshalBinary() ([]byte, error) { return r, nil }

// TestCommitOverwritesUnreadableChainState checks that an entry the node
// ignored at start does not block every later commit: it counts as none
// and is overwritten before the commit.
func TestCommitOverwritesUnreadableChainState(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"{not json", "null", "{}"} {
		store := mock.NewStateStore()
		if err := store.Put(chainStateKey, rawEntry(body)); err != nil {
			t.Fatal(err)
		}
		f := newRevealFixture(t, store, newFakeChain(13), newFakeTxs())
		f.revealer.SetChain(testChain)
		if err := f.revealer.beginCommit(1, []byte("key")); err != nil {
			t.Fatalf("%s: commit refused: %v", body, err)
		}
		if got, ok, err := LoadChainState(store); err != nil || !ok || got != testChain {
			t.Fatalf("%s: entry %+v %v %v, want it rewritten to %+v", body, got, ok, err, testChain)
		}
	}
}

// TestLoadChainStateRefusesEmptyValues checks that a stored null or {}
// decodes to no chain state, not to a zero one: on a refused start that
// would send the early reveal to the zero address.
func TestLoadChainStateRefusesEmptyValues(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"null", "{}", `{"roundLength":152,"chainId":100}`, `{"roundLength":152,"redistributionAddress":"0x6000000000000000000000000000000000000001"}`} {
		store := mock.NewStateStore()
		if err := store.Put(chainStateKey, rawEntry(body)); err != nil {
			t.Fatal(err)
		}
		cs, ok, err := LoadChainState(store)
		if !errors.Is(err, ErrChainStateUnreadable) || ok || cs != (ChainState{}) {
			t.Errorf("%s: got %+v %v %v, want ErrChainStateUnreadable and none", body, cs, ok, err)
		}
	}
}
