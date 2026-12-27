// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

// The tests of docs/experiments/pending-after-reset/spec.md (#985): after
// a history replacement, transaction-reset-nonce-floor also removes the
// pending entries that sit above a nonce no stored transaction uses, marks
// every stored transaction at or above the first free nonce, and replaces
// each removed transaction in the pools with a zero-value transfer.

const resetBlockTime = 5 * time.Second

var resetChainID = big.NewInt(100)

func gwei(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(1_000_000_000)) }

// resetBackend is an endpoint whose chain nonce, pending nonce, known
// hashes and receipts are set by the test. It records every transaction
// it is sent, through SendTransaction or Broadcast, and accepts each.
type resetBackend struct {
	mu           sync.Mutex
	chainNonce   uint64
	pendingNonce uint64
	nonceErr     error
	known        map[common.Hash]bool
	receipts     map[common.Hash]*types.Receipt
	feeCap, tip  *big.Int
	sent         []*types.Transaction
}

func newResetBackend() *resetBackend {
	return &resetBackend{
		known:    make(map[common.Hash]bool),
		receipts: make(map[common.Hash]*types.Receipt),
		feeCap:   gwei(2),
		tip:      gwei(1),
	}
}

func (b *resetBackend) setNonces(chain, pending uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.chainNonce, b.pendingNonce = chain, pending
}

func (b *resetBackend) know(h common.Hash) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.known[h] = true
}

func (b *resetBackend) setReceipt(h common.Hash) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.receipts[h] = &types.Receipt{TxHash: h, Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(100)}
}

func (b *resetBackend) failNonceAt(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nonceErr = err
}

func (b *resetBackend) sends() []*types.Transaction {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*types.Transaction(nil), b.sent...)
}

func (b *resetBackend) record(tx *types.Transaction) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, tx)
}

func (b *resetBackend) NonceAt(_ context.Context, _ common.Address, _ *big.Int) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.nonceErr != nil {
		return 0, b.nonceErr
	}
	return b.chainNonce, nil
}

func (b *resetBackend) PendingNonceAt(context.Context, common.Address) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pendingNonce, nil
}

func (b *resetBackend) TransactionByHash(_ context.Context, h common.Hash) (*types.Transaction, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.known[h] {
		return types.NewTx(&types.DynamicFeeTx{}), true, nil
	}
	return nil, false, ethereum.NotFound
}

func (b *resetBackend) TransactionReceipt(_ context.Context, h common.Hash) (*types.Receipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.receipts[h]; ok {
		return r, nil
	}
	return nil, ethereum.NotFound
}

func (b *resetBackend) SuggestFeeHistory(context.Context, int) (*big.Int, *big.Int, error) {
	return nil, nil, errors.New("not used")
}

func (b *resetBackend) SuggestedFeeAndTip(_ context.Context, gasPrice *big.Int, _ int) (*big.Int, *big.Int, error) {
	if gasPrice != nil {
		return new(big.Int).Set(gasPrice), new(big.Int).Set(gasPrice), nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return new(big.Int).Set(b.feeCap), new(big.Int).Set(b.tip), nil
}

func (b *resetBackend) SendTransaction(_ context.Context, tx *types.Transaction) error {
	b.record(tx)
	return nil
}

func (b *resetBackend) Broadcast(_ context.Context, tx *types.Transaction) []transaction.SendAnswer {
	b.record(tx)
	return []transaction.SendAnswer{{Endpoint: "only"}}
}

func (b *resetBackend) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return &types.Header{Number: big.NewInt(100), BaseFee: big.NewInt(1), Time: uint64(time.Now().Unix())}, nil
}

func (b *resetBackend) BalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	return gwei(1_000_000_000), nil
}
func (b *resetBackend) BlockNumber(context.Context) (uint64, error) { return 100, nil }
func (b *resetBackend) CallContract(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
	return nil, nil
}
func (b *resetBackend) ChainID(context.Context) (*big.Int, error) { return resetChainID, nil }
func (b *resetBackend) Close()                                    {}
func (b *resetBackend) CodeAt(context.Context, common.Address, *big.Int) ([]byte, error) {
	return nil, nil
}

func (b *resetBackend) EstimateGas(context.Context, ethereum.CallMsg) (uint64, error) {
	return 21_000, nil
}

func (b *resetBackend) FeeHistory(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
	return nil, errors.New("no fee history")
}

func (b *resetBackend) FilterLogs(context.Context, ethereum.FilterQuery) ([]types.Log, error) {
	return nil, nil
}
func (b *resetBackend) SuggestGasTipCap(context.Context) (*big.Int, error) { return gwei(1), nil }

// watchMonitor records every watch and never ends one.
type watchMonitor struct {
	mu      sync.Mutex
	watched []common.Hash
}

func (m *watchMonitor) WatchTransaction(txHash common.Hash, _ uint64) (<-chan types.Receipt, <-chan error, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watched = append(m.watched, txHash)
	return make(chan types.Receipt), make(chan error), nil
}

func (m *watchMonitor) Close() error { return nil }

func (m *watchMonitor) watches(h common.Hash) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, w := range m.watched {
		if w == h {
			n++
		}
	}
	return n
}

// resetFixture is a service on a resetBackend and a state store the test
// fills with stored transactions and pending entries before the start.
type resetFixture struct {
	t       *testing.T
	b       *resetBackend
	store   storage.StateStorer
	key     *ecdsa.PrivateKey
	sender  common.Address
	clock   *testClock
	logs    *logBuffer
	logger  log.Logger
	monitor *watchMonitor
	svc     transaction.Service
	closed  bool
}

func newResetFixture(t *testing.T, wrap func(storage.StateStorer) storage.StateStorer) *resetFixture {
	t.Helper()
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	sender, err := crypto.NewDefaultSigner(key).EthereumAddress()
	if err != nil {
		t.Fatal(err)
	}
	f := &resetFixture{
		t:      t,
		b:      newResetBackend(),
		store:  mock.NewStateStore(),
		key:    key,
		sender: sender,
		clock:  newTestClock(),
		logs:   &logBuffer{},
	}
	if wrap != nil {
		f.store = wrap(f.store)
	}
	f.logger = log.NewLogger(t.Name(), log.WithSink(f.logs), log.WithVerbosity(log.VerbosityAll)).Build()
	return f
}

var lotteryContract = common.HexToAddress("0x7777")

// put stores a signed transaction at nonce, as the node stores what it
// sends, and a pending entry for it when pending is set. A description
// starting as a lottery transaction's is sent to the lottery contract and
// marked SelfReplacing.
func (f *resetFixture) put(nonce uint64, description string, feeCap, tip *big.Int, pending bool) common.Hash {
	f.t.Helper()
	to := common.HexToAddress("0x9999")
	data := []byte{1, 2, 3, 4}
	selfReplacing := false
	for _, d := range []string{"commit", "reveal", "claim"} {
		if strings.HasPrefix(description, d) {
			to, selfReplacing = lotteryContract, true
		}
	}
	signed, err := crypto.NewDefaultSigner(f.key).SignTx(types.NewTx(&types.DynamicFeeTx{
		ChainID: resetChainID, Nonce: nonce, To: &to, Value: big.NewInt(0), Gas: 100_000,
		GasTipCap: tip, GasFeeCap: feeCap, Data: data,
	}), resetChainID)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := signed.MarshalBinary()
	if err != nil {
		f.t.Fatal(err)
	}
	h := signed.Hash()
	if err := f.store.Put(transaction.StoredTransactionKey(h), transaction.StoredTransaction{
		To: &to, Data: data, GasPrice: feeCap, GasLimit: 100_000, GasTipCap: tip, GasFeeCap: feeCap,
		Value: big.NewInt(0), Nonce: nonce, Created: f.clock.Now().Unix(), Description: description,
		Raw: raw, SelfReplacing: selfReplacing,
	}); err != nil {
		f.t.Fatal(err)
	}
	if pending {
		if err := f.store.Put(transaction.PendingTransactionKey(h), struct{}{}); err != nil {
			f.t.Fatal(err)
		}
	}
	return h
}

func (f *resetFixture) putFloor(v uint64) {
	f.t.Helper()
	if err := f.store.Put(transaction.NonceFloorKey, v); err != nil {
		f.t.Fatal(err)
	}
}

// start builds the service, with or without the reset setting.
func (f *resetFixture) start(reset bool) {
	f.t.Helper()
	if err := f.startErr(reset); err != nil {
		f.t.Fatal(err)
	}
}

// startErr is start that returns the service's start error.
func (f *resetFixture) startErr(reset bool) error {
	f.t.Helper()
	f.monitor = &watchMonitor{}
	svc, err := transaction.NewService(f.logger, f.sender, f.b, crypto.NewDefaultSigner(f.key), f.store, resetChainID, f.monitor, 0,
		transaction.WithBlockTime(resetBlockTime), transaction.WithClock(f.clock.Now), transaction.WithoutWatchdog(),
		transaction.WithResetNonceFloor(reset))
	if err != nil {
		return err
	}
	svc.SetLotteryContracts(lotteryContract)
	f.svc, f.closed = svc, false
	f.t.Cleanup(func() { _ = svc.Close() })
	return nil
}

// stop closes the service; every receipt wait it started has registered
// its watch by then.
func (f *resetFixture) stop() {
	f.t.Helper()
	if !f.closed {
		_ = f.svc.Close()
		f.closed = true
	}
}

func (f *resetFixture) restart(reset bool) {
	f.t.Helper()
	f.stop()
	f.start(reset)
}

var errPeek = errors.New("stopped by the test after the nonce was chosen")

// peekNonce runs a send whose hook stops it after the transaction was
// signed and stored, and returns its nonce; nothing is sent and the pending
// entry goes again.
func (f *resetFixture) peekNonce() uint64 {
	f.t.Helper()
	var nonce uint64
	recipient := common.HexToAddress("0x1234")
	_, err := f.svc.SendWithHook(context.Background(), &transaction.TxRequest{To: &recipient, Value: big.NewInt(1), GasLimit: 21_000, Description: "peek"}, 0,
		func(h common.Hash) error {
			st, err := f.svc.StoredTransaction(h)
			if err != nil {
				return err
			}
			nonce = st.Nonce
			return errPeek
		})
	if !errors.Is(err, errPeek) {
		f.t.Fatalf("peek send: %v", err)
	}
	return nonce
}

// sendOne sends a plain transfer and returns what was signed.
func (f *resetFixture) sendOne(description string) *transaction.StoredTransaction {
	f.t.Helper()
	recipient := common.HexToAddress("0x1234")
	h, err := f.svc.Send(context.Background(), &transaction.TxRequest{To: &recipient, Value: big.NewInt(1), GasLimit: 21_000, Description: description}, 0)
	if err != nil {
		f.t.Fatalf("send %s: %v", description, err)
	}
	return f.stored(h)
}

func (f *resetFixture) stored(h common.Hash) *transaction.StoredTransaction {
	f.t.Helper()
	st, err := f.svc.StoredTransaction(h)
	if err != nil {
		f.t.Fatalf("stored transaction %s: %v", h, err)
	}
	return st
}

// storedRaw reads a stored record from the store, without the service.
func (f *resetFixture) storedRaw(h common.Hash) transaction.StoredTransaction {
	f.t.Helper()
	var st transaction.StoredTransaction
	if err := f.store.Get(transaction.StoredTransactionKey(h), &st); err != nil {
		f.t.Fatalf("stored transaction %s: %v", h, err)
	}
	return st
}

func (f *resetFixture) marked(h common.Hash) bool {
	f.t.Helper()
	return f.storedRaw(h).DroppedAtReset
}

func (f *resetFixture) isPending(h common.Hash) bool {
	f.t.Helper()
	var v map[string]any
	err := f.store.Get(transaction.PendingTransactionKey(h), &v)
	if errors.Is(err, storage.ErrNotFound) {
		return false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return true
}

// keyCount counts the store keys with prefix.
func (f *resetFixture) keyCount(prefix string) int {
	f.t.Helper()
	n := 0
	if err := f.store.Iterate(prefix, func(_, _ []byte) (bool, error) { n++; return false, nil }); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// observedCase is the state of #933's runs 3 to 6: a claim at nonce 13
// still pending from the replaced history, the floor at 14, and a chain
// whose account nonce went back to 8.
func observedCase(t *testing.T, poolHoldsClaim bool) (*resetFixture, common.Hash) {
	t.Helper()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 8)
	claim := f.put(13, "claim win transaction", gwei(10), gwei(5), true)
	if poolHoldsClaim {
		f.b.know(claim)
	}
	f.putFloor(14)
	return f, claim
}

const removedLine = "transaction-reset-nonce-floor: removed a pending transaction that cannot be mined on this chain"

// Test 1: the observed case. The next send is signed with the account's
// real nonce. Fails on main (14).
func TestResetRemovesTheEntryAboveTheGap(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, true)
	f.start(true)

	if got := f.peekNonce(); got != 8 {
		t.Fatalf("next nonce %d after the reset, want 8", got)
	}
	if f.isPending(claim) {
		t.Fatal("the claim above the gap is still pending")
	}
	if n := f.logs.count(removedLine); n != 1 {
		t.Fatalf("%d removal lines, want 1", n)
	}
	for _, want := range []string{`"nonce"=13`, `"chain_nonce"=8`, `"pending_nonce"=8`, `"first_free_nonce"=8`, `"description"="claim win transaction"`} {
		if f.logs.count(want) == 0 {
			t.Fatalf("no %s in the log", want)
		}
	}
}

// Test 2: the same when the new chain does not know the claim's hash.
// Fails on main.
func TestResetRemovesAnUnknownEntryAboveTheGap(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, false)
	f.start(true)

	if got := f.peekNonce(); got != 8 {
		t.Fatalf("next nonce %d after the reset, want 8", got)
	}
	if f.isPending(claim) {
		t.Fatal("the claim above the gap is still pending")
	}
}

// threeEntries stores pending entries at 8, 9 and 11 with the chain and
// pending nonce at 8.
func threeEntries(t *testing.T) (*resetFixture, [3]common.Hash) {
	t.Helper()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 8)
	return f, [3]common.Hash{
		f.put(8, "first", gwei(3), gwei(1), true),
		f.put(9, "second", gwei(3), gwei(1), true),
		f.put(11, "third", gwei(3), gwei(1), true),
	}
}

// Test 3: only the entry above the first free nonce goes. Fails on main
// (12).
func TestResetRemovesOnlyEntriesAboveTheGap(t *testing.T) {
	t.Parallel()
	f, h := threeEntries(t)
	f.start(true)

	if !f.isPending(h[0]) || !f.isPending(h[1]) {
		t.Fatal("an entry below the first free nonce was removed")
	}
	if f.marked(h[0]) || f.marked(h[1]) {
		t.Fatal("an entry below the first free nonce was marked")
	}
	if f.isPending(h[2]) || !f.marked(h[2]) {
		t.Fatalf("the entry at 11: pending %v, marked %v; want removed and marked", f.isPending(h[2]), f.marked(h[2]))
	}
	if got := f.peekNonce(); got != 10 {
		t.Fatalf("next nonce %d, want 10", got)
	}
}

// Test 4: without the reset nothing changes. Passes on main.
func TestNoResetNoChange(t *testing.T) {
	t.Parallel()
	f, h := threeEntries(t)
	f.start(false)

	for _, x := range h {
		if !f.isPending(x) || f.marked(x) {
			t.Fatalf("%s: pending %v, marked %v; want pending and not marked", x, f.isPending(x), f.marked(x))
		}
	}
	if n := len(f.b.sends()); n != 0 {
		t.Fatalf("%d sends at start, want 0", n)
	}
	if got := f.peekNonce(); got != 12 {
		t.Fatalf("next nonce %d, want 12", got)
	}
}

// Test 5: no gap; an unconfirmed reveal at the chain nonce is kept and
// waited for. Passes on main.
func TestResetKeepsAnEntryWithoutAGap(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 8)
	reveal := f.put(8, "reveal transaction", gwei(10), gwei(5), true)
	f.start(true)

	if !f.isPending(reveal) || f.marked(reveal) {
		t.Fatalf("reveal: pending %v, marked %v; want pending and not marked", f.isPending(reveal), f.marked(reveal))
	}
	if got := f.peekNonce(); got != 9 {
		t.Fatalf("next nonce %d, want 9", got)
	}
	if n := len(f.b.sends()); n != 0 {
		t.Fatalf("%d sends, want 0", n)
	}
	f.stop()
	if n := f.monitor.watches(reveal); n != 1 {
		t.Fatalf("%d receipt waits for the kept reveal, want 1", n)
	}
}

// Test 6: the pool's pending nonce covers the nonces below the entry.
// Passes on main.
func TestResetGapStartsAtThePendingNonce(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 10)
	entry := f.put(10, "withdraw", gwei(3), gwei(1), true)
	f.start(true)

	if !f.isPending(entry) || f.marked(entry) {
		t.Fatalf("entry: pending %v, marked %v; want pending and not marked", f.isPending(entry), f.marked(entry))
	}
	if got := f.peekNonce(); got != 11 {
		t.Fatalf("next nonce %d, want 11", got)
	}
}

// Test 7: the chain nonce cannot be read at the reset: nothing is removed,
// marked or sent, a Warning says so, and the service starts.
func TestResetWithoutAChainNonce(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, true)
	f.b.failNonceAt(errors.New("endpoint down"))
	f.start(true)

	if !f.isPending(claim) || f.marked(claim) {
		t.Fatalf("claim: pending %v, marked %v; want pending and not marked", f.isPending(claim), f.marked(claim))
	}
	if n := len(f.b.sends()); n != 0 {
		t.Fatalf("%d sends, want 0", n)
	}
	if n := f.logs.count("transaction-reset-nonce-floor: the chain nonce could not be read; no pending transaction was removed"); n != 1 {
		t.Fatalf("%d warnings, want 1", n)
	}
}

// Test 8: a marked transaction reads as cancelled, unless it has a
// receipt. Fails on main for the first part (pending).
func TestResetMarkedStatus(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, true)
	f.start(true)

	ctx := context.Background()
	if st, err := f.svc.TransactionStatus(ctx, claim); err != nil || st != transaction.TxCancelled {
		t.Fatalf("status %v, %v; want cancelled", st, err)
	}
	f.b.setReceipt(claim)
	if st, err := f.svc.TransactionStatus(ctx, claim); err != nil || st != transaction.TxMined {
		t.Fatalf("status with a receipt %v, %v; want mined", st, err)
	}
}

// Test 9: every call that would sign at a marked transaction's nonce, or
// send its bytes, refuses it, and nothing is stored or sent. A resend of a
// marked transaction whose nonce the chain passed still reports it mined.
// Fails on main for the first part.
func TestResetRefusals(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, true)
	f.start(true)

	ctx := context.Background()
	sendsBefore := len(f.b.sends())
	storedBefore := f.keyCount(transaction.StoredTransactionPrefix)

	calls := map[string]func() error{
		"ReplaceTransaction": func() error { _, err := f.svc.ReplaceTransaction(ctx, claim, nil); return err },
		"CancelTransaction":  func() error { _, err := f.svc.CancelTransaction(ctx, claim); return err },
		"CancelForReveal":    func() error { _, err := f.svc.CancelForReveal(ctx, claim, 7); return err },
		"CancelLateLottery":  func() error { _, err := f.svc.CancelLateLottery(ctx, claim, 7, "claim"); return err },
		"RebroadcastTransaction": func() error {
			return f.svc.RebroadcastTransaction(ctx, claim)
		},
		"ResendTransaction": func() error { _, err := f.svc.ResendTransaction(ctx, claim); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, transaction.ErrDroppedAtReset) {
			t.Errorf("%s: %v, want ErrDroppedAtReset", name, err)
		}
	}
	if n := len(f.b.sends()) - sendsBefore; n != 0 {
		t.Errorf("%d sends after the start, want 0", n)
	}
	if n := f.keyCount(transaction.StoredTransactionPrefix) - storedBefore; n != 0 {
		t.Errorf("%d new stored transactions, want 0", n)
	}
	if hashes, err := f.svc.PendingTransactions(); err != nil || len(hashes) != 0 {
		t.Errorf("pending %v, %v; want none", hashes, err)
	}

	t.Run("a resend of a mined marked transaction reports it mined", func(t *testing.T) {
		f.b.setNonces(14, 14)
		f.b.setReceipt(claim)
		res, err := f.svc.ResendTransaction(ctx, claim)
		if err != nil || res == nil || !res.Mined {
			t.Fatalf("resend %+v, %v; want mined", res, err)
		}
	})
}

// Test 10: the restarted node never sends the removed claim again. Fails
// on main (the watchdog sends it).
func TestResetNoResendAfterStart(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, true)
	f.start(true)

	before := len(f.b.sends())
	f.clock.advanceBlocks(transaction.OverdueBlocks + 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	transaction.CheckPending(ctx, f.svc)
	for _, tx := range f.b.sends()[before:] {
		t.Errorf("the watchdog sent %s at nonce %d (claim %s)", tx.Hash(), tx.Nonce(), claim)
	}
}

// opRecorder records writes of stored transactions and deletions of
// pending entries.
type opRecorder struct {
	storage.StateStorer
	mu  sync.Mutex
	ops []string
}

func (s *opRecorder) note(key string, v any) {
	if !strings.HasPrefix(key, transaction.StoredTransactionPrefix) {
		return
	}
	st, ok := v.(transaction.StoredTransaction)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, fmt.Sprintf("stored %s marked=%v", strings.TrimPrefix(key, transaction.StoredTransactionPrefix), ok && st.DroppedAtReset))
}

func (s *opRecorder) Put(key string, v any) error {
	s.note(key, v)
	return s.StateStorer.Put(key, v)
}

func (s *opRecorder) PutSync(key string, v any) error {
	s.note(key, v)
	return s.StateStorer.PutSync(key, v)
}

func (s *opRecorder) Delete(key string) error {
	if strings.HasPrefix(key, "transaction_pending_") {
		s.mu.Lock()
		s.ops = append(s.ops, "delete pending "+strings.TrimPrefix(key, "transaction_pending_"))
		s.mu.Unlock()
	}
	return s.StateStorer.Delete(key)
}

func (s *opRecorder) index(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, o := range s.ops {
		if o == op {
			return i
		}
	}
	return -1
}

// Test 11: no receipt wait is started for a removed entry, and its record
// is marked before its pending entry is deleted. Fails on main for the
// first part.
func TestResetOrder(t *testing.T) {
	t.Parallel()
	rec := &opRecorder{}
	f := newResetFixture(t, func(s storage.StateStorer) storage.StateStorer { rec.StateStorer = s; return rec })
	f.b.setNonces(8, 8)
	kept := f.put(8, "commit transaction", gwei(10), gwei(5), true)
	claim := f.put(13, "claim win transaction", gwei(10), gwei(5), true)
	f.b.know(claim)
	f.start(true)
	f.stop()

	if n := f.monitor.watches(kept); n != 1 {
		t.Fatalf("%d receipt waits for the kept entry, want 1", n)
	}
	if n := f.monitor.watches(claim); n != 0 {
		t.Fatalf("%d receipt waits for the removed claim, want 0", n)
	}
	key := strings.TrimPrefix(transaction.PendingTransactionKey(claim), "transaction_pending_")
	mark := rec.index(fmt.Sprintf("stored %s marked=true", key))
	del := rec.index("delete pending " + key)
	if mark < 0 || del < 0 || mark > del {
		t.Fatalf("mark at %d, delete at %d; want the mark first (%v)", mark, del, rec.ops)
	}
}

const gapWarning = "a pending transaction sits above a nonce no stored transaction uses"

// Test 12: without the reset, an entry above a gap is warned about once,
// then again only after 10 minutes, and the chosen nonce does not change.
// In the #934 lag case there is no warning. Fails on main for the first
// part.
//
// The store is test 1's with the floor at the chain nonce, as main leaves
// it after transaction-reset-nonce-floor: with the floor at 14 the first
// free nonce counted from max(P, floor) is 14, the claim at 13 is below
// it, and the floor warning of #934 is the one that applies.
func TestGapWarningWithoutReset(t *testing.T) {
	t.Parallel()

	t.Run("an entry above a gap", func(t *testing.T) {
		t.Parallel()
		f, claim := observedCase(t, true)
		f.putFloor(8)
		f.start(false)
		if got := f.peekNonce(); got != 14 {
			t.Fatalf("next nonce %d, want 14 (unchanged)", got)
		}
		if n := f.logs.count(gapWarning); n != 1 {
			t.Fatalf("%d gap warnings, want 1", n)
		}
		for _, want := range []string{`"first_free_nonce"=8`, `"pending_nonce"=8`, `"floor"=8`, `"nonce"=13`, fmt.Sprintf(`"tx"="%s"`, claim)} {
			if f.logs.count(want) == 0 {
				t.Fatalf("no %s in the log", want)
			}
		}
		_ = f.peekNonce()
		if n := f.logs.count(gapWarning); n != 1 {
			t.Fatalf("%d gap warnings before 10 minutes, want 1", n)
		}
		f.clock.mu.Lock()
		f.clock.now = f.clock.now.Add(transaction.NonceFloorWarnRepeat)
		f.clock.mu.Unlock()
		if got := f.peekNonce(); got != 14 {
			t.Fatalf("next nonce %d, want 14 (unchanged)", got)
		}
		if n := f.logs.count(gapWarning); n != 2 {
			t.Fatalf("%d gap warnings after 10 minutes, want 2", n)
		}
	})

	// Entries at 8 and 9 with the endpoint's pending nonce at 8, as on a
	// node whose endpoint does not hold its two latest transactions: the
	// walk over the kept entries gives 10, nothing sits above a gap.
	t.Run("contiguous entries above the pending nonce", func(t *testing.T) {
		t.Parallel()
		f := newResetFixture(t, nil)
		f.b.setNonces(8, 8)
		f.putFloor(8)
		f.put(8, "first", gwei(3), gwei(1), true)
		f.put(9, "second", gwei(3), gwei(1), true)
		f.start(false)
		if got := f.peekNonce(); got != 10 {
			t.Fatalf("next nonce %d, want 10", got)
		}
		if n := f.logs.count(gapWarning); n != 0 {
			t.Fatalf("%d gap warnings, want 0", n)
		}
	})

	t.Run("the lag case of #934", func(t *testing.T) {
		t.Parallel()
		f := newResetFixture(t, nil)
		f.b.setNonces(12, 12)
		f.putFloor(14)
		f.put(14, "next", gwei(3), gwei(1), true)
		f.start(false)
		if got := f.peekNonce(); got != 15 {
			t.Fatalf("next nonce %d, want 15", got)
		}
		if n := f.logs.count(gapWarning); n != 0 {
			t.Fatalf("%d gap warnings, want 0", n)
		}
	})
}

// Test 13: records of transactions mined only in the replaced history,
// without pending entries, are marked too. Fails on main (not found, and
// the replacement stores a pending entry at 9).
func TestResetMarksRecordsWithoutEntries(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 8)
	commit := f.put(8, "commit transaction", gwei(10), gwei(5), false)
	reveal := f.put(9, "reveal transaction", gwei(10), gwei(5), false)
	claim := f.put(10, "claim win transaction", gwei(10), gwei(5), true)
	f.start(true)

	for name, h := range map[string]common.Hash{"commit": commit, "reveal": reveal, "claim": claim} {
		if !f.marked(h) {
			t.Errorf("the %s is not marked", name)
		}
	}
	if st, err := f.svc.TransactionStatus(context.Background(), reveal); err != nil || st != transaction.TxCancelled {
		t.Fatalf("reveal status %v, %v; want cancelled", st, err)
	}
	if _, err := f.svc.ReplaceTransaction(context.Background(), reveal, nil); !errors.Is(err, transaction.ErrDroppedAtReset) {
		t.Fatalf("replace: %v, want ErrDroppedAtReset", err)
	}
	if hashes, err := f.svc.PendingTransactions(); err != nil || len(hashes) != 0 {
		t.Fatalf("pending %v, %v; want none", hashes, err)
	}
}

// Test 14: each removed transaction is replaced in the pools by one
// zero-value transfer to the node's own address, priced above it, stored
// without a pending entry. Fails on main.
func TestResetReplacementTransfer(t *testing.T) {
	t.Parallel()
	f, claim := observedCase(t, true)
	f.start(true)

	sends := f.b.sends()
	if len(sends) != 1 {
		t.Fatalf("%d sends at start, want 1", len(sends))
	}
	tx := sends[0]
	if tx.To() == nil || *tx.To() != f.sender || tx.Value().Sign() != 0 || tx.Nonce() != 13 || len(tx.Data()) != 0 {
		t.Fatalf("sent to %v value %v nonce %d data %x; want a zero-value transfer to %s at 13", tx.To(), tx.Value(), tx.Nonce(), tx.Data(), f.sender)
	}
	c := f.storedRaw(claim)
	if tx.GasFeeCap().Cmp(transaction.Bumped(c.GasFeeCap)) < 0 || tx.GasTipCap().Cmp(transaction.Bumped(c.GasTipCap)) < 0 {
		t.Fatalf("fee cap %v tip %v; want at least %v and %v", tx.GasFeeCap(), tx.GasTipCap(), transaction.Bumped(c.GasFeeCap), transaction.Bumped(c.GasTipCap))
	}
	st := f.storedRaw(tx.Hash())
	if st.Replaces != claim || st.CancelReason != transaction.CancelReasonReset || !st.DroppedAtReset {
		t.Fatalf("stored transfer: replaces %s reason %q marked %v", st.Replaces, st.CancelReason, st.DroppedAtReset)
	}
	if f.isPending(tx.Hash()) {
		t.Fatal("the transfer has a pending entry")
	}
	if got := f.peekNonce(); got != 8 {
		t.Fatalf("next nonce %d, want 8", got)
	}
}

// Test 17: a new transaction at a remembered transfer's nonce is priced
// above the transfer, also after a restart without the setting; once the
// chain nonce is past the transfer, the list and its key are gone. Fails on
// main.
func TestResetTransferPricing(t *testing.T) {
	t.Parallel()

	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			t.Parallel()
			f, _ := observedCase(t, true)
			f.start(true)
			sends := f.b.sends()
			if len(sends) != 1 {
				t.Fatalf("%d sends at the start, want the one transfer", len(sends))
			}
			transfer := sends[0]
			if restart {
				f.restart(false)
			}

			// nonces 8 to 12; the endpoint keeps answering 8, the entries
			// count
			for n := uint64(8); n < 13; n++ {
				st := f.sendOne(fmt.Sprintf("send %d", n))
				if st.Nonce != n || st.GasFeeCap.Cmp(gwei(2)) != 0 || st.GasTipCap.Cmp(gwei(1)) != 0 {
					t.Fatalf("send at %d: nonce %d fee cap %v tip %v; want the suggested fees", n, st.Nonce, st.GasFeeCap, st.GasTipCap)
				}
			}
			// the chain nonce reaches the transfer's nonce, not past it:
			// the transfer is still remembered for the send at 13
			f.b.setNonces(13, 8)
			at13 := f.sendOne("at the transfer's nonce")
			if at13.Nonce != 13 {
				t.Fatalf("nonce %d, want 13", at13.Nonce)
			}
			if at13.GasFeeCap.Cmp(transaction.Bumped(transfer.GasFeeCap())) < 0 || at13.GasTipCap.Cmp(transaction.Bumped(transfer.GasTipCap())) < 0 {
				t.Fatalf("at 13: fee cap %v tip %v; want at least %v and %v", at13.GasFeeCap, at13.GasTipCap, transaction.Bumped(transfer.GasFeeCap()), transaction.Bumped(transfer.GasTipCap()))
			}
			at14 := f.sendOne("after it")
			if at14.Nonce != 14 || at14.GasFeeCap.Cmp(gwei(2)) != 0 || at14.GasTipCap.Cmp(gwei(1)) != 0 {
				t.Fatalf("at 14: nonce %d fee cap %v tip %v; want the suggested fees", at14.Nonce, at14.GasFeeCap, at14.GasTipCap)
			}

			var v any
			if err := f.store.Get(transaction.ResetTransfersKey, &v); err != nil {
				t.Fatalf("the transfers key: %v", err)
			}
			f.b.setNonces(14, 15)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			transaction.CheckPending(ctx, f.svc)
			if err := f.store.Get(transaction.ResetTransfersKey, &v); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("the transfers key after the chain nonce passed it: %v, %v", v, err)
			}
		})
	}
}

const resetSetWarning = "transaction-reset-nonce-floor is set: this start removed and replaced the transactions listed above"

// Test 18: every start with the setting warns that it is still set; a
// start without it does not.
func TestResetStartWarning(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 8)
	f.start(false)
	if n := f.logs.count(resetSetWarning); n != 0 {
		t.Fatalf("%d warnings without the setting, want 0", n)
	}
	f.restart(true)
	if n := f.logs.count(resetSetWarning); n != 1 {
		t.Fatalf("%d warnings with the setting, want 1", n)
	}
	f.restart(true)
	if n := f.logs.count(resetSetWarning); n != 2 {
		t.Fatalf("%d warnings after a second start with the setting, want 2", n)
	}
}

// failingDeletes fails the deletion of pending entries.
type failingDeletes struct{ storage.StateStorer }

func (s failingDeletes) Delete(key string) error {
	if strings.HasPrefix(key, "transaction_pending_") {
		return errors.New("delete refused by the test")
	}
	return s.StateStorer.Delete(key)
}

// A pending entry the reset cannot delete fails the start: no transfer is
// sent and no removal is logged, so nothing reports a removal that did
// not happen (review of #985).
func TestResetFailsTheStartWhenADeleteFails(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t, func(s storage.StateStorer) storage.StateStorer { return failingDeletes{s} })
	f.b.setNonces(8, 8)
	claim := f.put(13, "claim win transaction", gwei(10), gwei(5), true)
	f.b.know(claim)

	if err := f.startErr(true); err == nil {
		t.Fatal("the start succeeded although the pending entry could not be deleted")
	}
	if n := len(f.b.sends()); n != 0 {
		t.Fatalf("%d sends, want 0", n)
	}
	if n := f.logs.count(removedLine); n != 0 {
		t.Fatalf("%d removal lines, want 0", n)
	}
}

// A pending entry whose record is marked, as a stop between the mark and
// the delete leaves it, is never sent again by the watchdog (review of
// #985).
func TestWatchdogSkipsAMarkedEntry(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t, nil)
	f.b.setNonces(8, 8)
	claim := f.put(13, "claim win transaction", gwei(10), gwei(5), true)
	st := f.storedRaw(claim)
	st.DroppedAtReset = true
	if err := f.store.Put(transaction.StoredTransactionKey(claim), st); err != nil {
		t.Fatal(err)
	}
	f.start(false)

	f.clock.advanceBlocks(transaction.OverdueBlocks + 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	transaction.CheckPending(ctx, f.svc)
	for _, tx := range f.b.sends() {
		t.Errorf("the watchdog sent %s at nonce %d", tx.Hash(), tx.Nonce())
	}
}

// keptPending, which reads the chain nonce when a pending entry exists,
// forgets a transfer whose nonce the chain passed (review of #985).
func TestResetTransferPrunedAtTheNextSend(t *testing.T) {
	t.Parallel()
	f, _ := observedCase(t, true)
	f.start(true)
	_ = f.sendOne("a pending entry, so the next send reads the chain nonce")

	var v any
	if err := f.store.Get(transaction.ResetTransfersKey, &v); err != nil {
		t.Fatalf("the transfers key: %v", err)
	}
	f.b.setNonces(14, 14)
	_ = f.peekNonce()
	if err := f.store.Get(transaction.ResetTransfersKey, &v); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("the transfers key after the chain nonce passed it: %v, %v", v, err)
	}
}
