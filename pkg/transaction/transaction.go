// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/safe"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// loggerName is the tree path name of the logger for this package.
const loggerName = "transaction"

const (
	storedTransactionPrefix  = "transaction_stored_"
	pendingTransactionPrefix = "transaction_pending_"
)

var (
	// ErrTransactionReverted denotes that the sent transaction has been
	// reverted.
	ErrTransactionReverted = errors.New("transaction reverted")
	ErrUnknownTransaction  = errors.New("unknown transaction")
	// ErrNotBroadcast denotes an error raised before the transaction was
	// handed to the backend, so it cannot have reached the network.
	ErrNotBroadcast = errors.New("transaction not broadcast")
	// ErrNoRawTransaction denotes a stored transaction without its signed
	// bytes (stored by an older version), which cannot be rebroadcast.
	ErrNoRawTransaction = errors.New("stored transaction has no signed bytes")
	// ErrReceiptTimeout means the transaction was broadcast, but no receipt
	// arrived before the wait timed out. The transaction may still be mined.
	ErrReceiptTimeout = errors.New("transaction was not mined before the wait timed out; it may still be pending")
	// ErrApprovalTimeout means the token approval before an operation was not
	// mined in time. The approval hash is omitted: resending it does not
	// complete the operation and only spends gas.
	ErrApprovalTimeout = errors.New("approval was not mined before the wait timed out")
)

// SentTransactionError is returned by SendAndWait when the wait for the
// receipt of a stored transaction ended with an error other than its
// timeout, such as a cancelled context or a nonce used by another
// transaction. Hash is that transaction, which may still be mined.
type SentTransactionError struct {
	Hash common.Hash
	err  error
}

func (e *SentTransactionError) Error() string {
	return fmt.Sprintf("%s: transaction %s", e.err, e.Hash.Hex())
}

func (e *SentTransactionError) Unwrap() error { return e.err }

// ReceiptTimeoutError is returned by SendAndWait when the receipt wait times out.
// Hash is the transaction the client can resend. It is zero when resending would not complete the operation.
type ReceiptTimeoutError struct {
	Hash common.Hash
	err  error
}

// NewReceiptTimeout reports that hash was broadcast but not mined in time.
func NewReceiptTimeout(hash common.Hash) *ReceiptTimeoutError {
	return &ReceiptTimeoutError{Hash: hash, err: ErrReceiptTimeout}
}

// NewApprovalTimeout reports that the token approval was not mined in time.
// The approval hash is omitted.
func NewApprovalTimeout() *ReceiptTimeoutError {
	return &ReceiptTimeoutError{err: ErrApprovalTimeout}
}

func (e *ReceiptTimeoutError) Error() string {
	if e.Hash == (common.Hash{}) {
		return e.cause().Error()
	}
	return fmt.Sprintf("%s: %s", e.cause(), e.Hash.Hex())
}

func (e *ReceiptTimeoutError) Unwrap() error {
	return e.cause()
}

// Message is the client-facing text, without the transaction hash.
func (e *ReceiptTimeoutError) Message() string {
	return e.cause().Error()
}

// TxHash is the hex hash to show the client, or empty when there is nothing to resend.
func (e *ReceiptTimeoutError) TxHash() string {
	if e.Hash == (common.Hash{}) {
		return ""
	}
	return e.Hash.String()
}

func (e *ReceiptTimeoutError) cause() error {
	if e.err != nil {
		return e.err
	}
	return ErrReceiptTimeout
}

// DefaultBaseFeeMultiple is the base-fee multiple of every transaction
// whose request sets none and gives no gas price: its fee cap is at least
// this many times the latest base fee plus the tip. It equals the
// lottery's RevealBaseFeeMultiple (#793). The fee paid is still the base
// fee plus the tip (#936).
const DefaultBaseFeeMultiple = 4

// ReplacementBumpPercent is how much a same-nonce replacement raises the
// stored fee cap and tip at least; nodes accept a replacement only with
// both raised by 10 % or more.
const ReplacementBumpPercent = 12

// AmbiguousPendingTimeout is the longest time WaitForSentReceipt makes a
// caller wait for the receipt after an ambiguous send (#802). It no longer
// releases a nonce: a pending entry counts for the next nonce until the
// chain's account nonce passes it (#819).
const AmbiguousPendingTimeout = 10 * time.Minute

// BeforeBroadcastFunc is called with the signed transaction's hash after
// the signed transaction is stored and before it is sent. An error stops
// the send.
type BeforeBroadcastFunc func(txHash common.Hash) error

// TxState is the state of a sent transaction as seen on chain.
type TxState int

const (
	// TxPending: the backend knows the transaction and has no receipt.
	TxPending TxState = iota
	// TxMined: mined with a successful receipt.
	TxMined
	// TxReverted: mined with a failed receipt.
	TxReverted
	// TxNotFound: the backend does not know the transaction and its nonce
	// is not used yet.
	TxNotFound
	// TxCancelled: the backend does not know the transaction and its nonce
	// is used by another transaction.
	TxCancelled
)

func (s TxState) String() string {
	switch s {
	case TxPending:
		return "pending"
	case TxMined:
		return "mined"
	case TxReverted:
		return "reverted"
	case TxNotFound:
		return "not found"
	case TxCancelled:
		return "cancelled"
	}
	return "unknown" //nolint:goconst // the literal reads better than a shared constant
}

// notBroadcastError marks err as raised before the send; its text is the
// text of err.
type notBroadcastError struct{ err error }

func (e *notBroadcastError) Error() string   { return e.err.Error() }
func (e *notBroadcastError) Unwrap() []error { return []error{ErrNotBroadcast, e.err} }

func notBroadcast(err error) error {
	if err == nil || errors.Is(err, ErrNotBroadcast) {
		return err
	}
	return &notBroadcastError{err: err}
}

const (
	DefaultGasLimit        = 1_000_000 // Used for contract operations when setGasLimit flag is enabled
	DefaultTipBoostPercent = 25
	MaxGasLimit            = 10_000_000 // Maximum allowed gas limit to prevent excessive values
	MinGasLimit            = 21_000     // Minimum gas for any transaction
	GasBufferPercent       = 33         // Add 33% buffer to estimated gas
	FallbackGasLimit       = 900_000    // Fallback when estimation fails and no minimum is set
)

// TxRequest describes a request for a transaction that can be executed.
type TxRequest struct {
	To                   *common.Address // recipient of the transaction
	Data                 []byte          // transaction data
	GasPrice             *big.Int        // gas price or nil if suggested gas price should be used
	GasLimit             uint64          // gas limit or 0 if it should be estimated
	MinEstimatedGasLimit uint64          // minimum gas limit to use if the gas limit was estimated; it will not apply when this value is 0 or when GasLimit is not 0
	GasFeeCap            *big.Int        // adds a cap to maximum fee user is willing to pay
	FeePriority          int             // fee priority; when set, it takes precedence over GasPrice
	Value                *big.Int        // amount of wei to send
	Description          string          // optional description
	// FallbackOnEstimateError, when estimation fails, uses the configured
	// gas-limit-fallback instead of MinEstimatedGasLimit, but never less
	// than MinEstimatedGasLimit. The chequebook's transactions set it, as
	// Bee v2.8.3 does by having no minimum there; the lottery calls do not,
	// and keep falling back to their minimum.
	FallbackOnEstimateError bool
	// MinBaseFeeMultiple, when above 0 and GasPrice is nil, raises the fee
	// cap to at least this many times the latest base fee plus the tip.
	// The fee paid is still the base fee plus the tip; a higher cap only
	// keeps the transaction includable through more blocks of rising base
	// fee (#793).
	MinBaseFeeMultiple uint64
	// SelfReplacing marks a transaction whose sender replaces it itself
	// with raised fees, as the revealer does its reveals (#793). The
	// pending-transaction watchdog sends its bytes again but never
	// replaces it (#819).
	SelfReplacing bool
	// TipFromHistory, when GasPrice is nil, raises the tip to what recent
	// blocks included (the history tip), for the send and for every
	// replacement; a replacement's tip also follows the last few blocks
	// (the recent tip). Only lottery transactions set it (#796, #846).
	TipFromHistory bool
	// NoSendOnEstimateRevert: when the gas estimate answers that the call
	// reverts, the transaction is not sent; the error wraps
	// ErrEstimateReverted and ErrNotBroadcast, and the estimate's own error,
	// so its revert data stays readable with errors.As. Any other estimate
	// error keeps the fallback. Not stored: a replacement reuses the stored
	// gas limit and does not estimate (#851).
	NoSendOnEstimateRevert bool
	// MinTipCap, when not nil and GasPrice is nil, raises the tip of this
	// send to at least this value, and the fee cap by the same amount. It
	// is not stored: a replacement raises the tip from the stored one
	// (wasp #1060).
	MinTipCap *big.Int
}

type StoredTransaction struct {
	To          *common.Address // recipient of the transaction
	Data        []byte          // transaction data
	GasPrice    *big.Int        // used gas price
	GasLimit    uint64          // used gas limit
	GasTipBoost int             // adds a tip for the miner for prioritizing transaction
	GasTipCap   *big.Int        // adds a cap to the tip
	GasFeeCap   *big.Int        // adds a cap to maximum fee user is willing to pay
	FeePriority int             // fee priority that priced the transaction
	Value       *big.Int        // amount of wei to send
	Nonce       uint64          // used nonce
	Created     int64           // creation timestamp
	Description string          // description
	Raw         []byte          // the signed transaction, as sent
	// Replaces is the transaction this one replaces at the same nonce, or
	// zero. Every transaction at a nonce links back to the first one, the
	// original (#819).
	Replaces common.Hash
	// SelfReplacing is TxRequest.SelfReplacing, kept by its replacements.
	SelfReplacing bool
	// TipFromHistory is TxRequest.TipFromHistory, kept by its
	// replacements, so a replacement is priced as the original was.
	TipFromHistory bool
	// MinBaseFeeMultiple is TxRequest.MinBaseFeeMultiple, kept by its
	// replacements, so a replacement keeps the original's headroom.
	MinBaseFeeMultiple uint64
	// CancelReason is set on a cancellation the node sent itself:
	// CancelReasonReveal for one that protects a reveal.
	CancelReason string
	// CancelledForReveal is set on a transaction the node cancelled to
	// protect a reveal.
	CancelledForReveal bool
	// DroppedAtReset is set on a transaction that
	// transaction-reset-nonce-floor found at or above the first free nonce:
	// the node never sends, replaces or cancels it again (#985). An earlier
	// build ignores the field.
	DroppedAtReset bool `json:"droppedAtReset,omitempty"`
}

// CancelReasonReveal is the CancelReason of a cancellation sent to protect
// a reveal owed behind a blocked nonce (#819).
const CancelReasonReveal = "reveal"

// CancelReasonLate is the CancelReason of a cancellation of a lottery
// transaction that can no longer succeed because its phase is over (#845).
const CancelReasonLate = "late"

// pendingTransaction is the value stored under the pending key.
type pendingTransaction struct {
	// Ambiguous is set when the send returned an error: the transaction
	// may or may not have reached the network. It only tells
	// WaitForSentReceipt to wait for the receipt.
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Blocked is set by the watchdog when every endpoint gave a definite
	// answer, or the fee raise limit was reached; BlockedReason holds the
	// answer. The nonce still counts.
	Blocked       bool   `json:"blocked,omitempty"`
	BlockedReason string `json:"blockedReason,omitempty"`
	// Mined is set when the receipt that settles the nonce has arrived;
	// the entry is removed once the chain nonce is above its nonce.
	Mined bool `json:"mined,omitempty"`
}

// Service is the service to send transactions. It takes care of gas price, gas
// limit and nonce management.
type Service interface {
	io.Closer
	// Send creates a transaction based on the request (with gasprice increased by provided percentage) and sends it.
	Send(ctx context.Context, request *TxRequest, tipCapBoostPercent int) (txHash common.Hash, err error)
	// SendWithHook is Send with a hook: the signed transaction is stored
	// first, then beforeBroadcast (if not nil) is called with its hash,
	// then the transaction is sent. Errors raised before the send wrap
	// ErrNotBroadcast. If the send itself fails, the hash is returned with
	// the error, the transaction stays stored and counts as pending for
	// the next nonce, since it may have reached the network.
	SendWithHook(ctx context.Context, request *TxRequest, tipCapBoostPercent int, beforeBroadcast BeforeBroadcastFunc) (txHash common.Hash, err error)
	// RebroadcastTransaction sends the stored signed transaction again,
	// unchanged (same nonce, same fees, same hash). Send errors are
	// returned.
	RebroadcastTransaction(ctx context.Context, txHash common.Hash) error
	// ReplaceTransaction signs the stored transaction again with the same
	// nonce and raised fees, stores it, calls beforeBroadcast (if not nil)
	// with the new hash and sends it. Errors are as for SendWithHook.
	ReplaceTransaction(ctx context.Context, txHash common.Hash, beforeBroadcast BeforeBroadcastFunc) (common.Hash, error)
	// RaiseTipFromHistory returns the higher of tip and the tip priced
	// from what recent blocks included, as a lottery transaction's first
	// send is priced, or tip when the fee history is unavailable. The fee
	// history is read at most once per block, shared with the sends and
	// replacements (#796).
	RaiseTipFromHistory(ctx context.Context, tip *big.Int) *big.Int
	// IncludedTip returns the median over the latest historyTipBlocks
	// blocks of each block's historyTipPercentile included tip, without
	// the margin a send adds. It shares the per-block fee history read of
	// the sends: in a block where one has read it, no eth_feeHistory call
	// is made (#847).
	IncludedTip(ctx context.Context) (*big.Int, error)
	// TransactionStatus looks the transaction up on chain. It does not
	// check whether the backend is synced; a caller acting on TxNotFound
	// checks that with IsSynced.
	TransactionStatus(ctx context.Context, txHash common.Hash) (TxState, error)
	// SendAndWait sends the request and waits until the transaction is mined.
	// It returns ErrTransactionReverted when the transaction failed.
	// timeout limits the wait for the receipt. Zero waits until the transaction
	// is mined or ctx is cancelled. A deadline returns *ReceiptTimeoutError with
	// the broadcast hash. Broadcasting the transaction is not limited by timeout.
	SendAndWait(ctx context.Context, request *TxRequest, tipCapBoostPercent int, timeout time.Duration) (receipt *types.Receipt, err error)
	// Call simulate a transaction based on the request.
	Call(ctx context.Context, request *TxRequest) (result []byte, err error)
	// CallAt simulates the request at an explicit block, an eth_call with
	// that block number rather than the latest (#903).
	CallAt(ctx context.Context, request *TxRequest, block uint64) (result []byte, err error)
	// CallAtElsewhere is CallAt on an endpoint other than the one in use,
	// which stays in use. It returns ErrNoOtherEndpoint when the backend
	// has no other endpoint. Read-only; no send uses it (#903).
	CallAtElsewhere(ctx context.Context, request *TxRequest, block uint64) (result []byte, err error)
	// WaitForReceipt waits until the transaction with the given hash, or a
	// replacement of it with the same recipient, value and data, has been
	// mined, and returns that receipt, or until the context is cancelled.
	// Another transaction mined at the nonce returns
	// ErrTransactionCancelled (ErrCancelledForReveal for a cancellation that
	// protected a reveal). This is only valid for transactions sent by this
	// service.
	WaitForReceipt(ctx context.Context, txHash common.Hash) (receipt *types.Receipt, err error)
	// WaitForSentReceipt waits for the receipt of a transaction for which
	// Send or SendWithHook returned txHash and sendErr. After a send error
	// once the transaction was stored, the receipt decides, with a wait of
	// at most AmbiguousPendingTimeout (#802). See the package function
	// WaitForSentReceipt.
	WaitForSentReceipt(ctx context.Context, txHash common.Hash, sendErr error) (*types.Receipt, error)
	// WatchSentTransaction start watching the given transaction.
	// This wraps the monitors watch function by loading the correct nonce from the store.
	// The receipt channel gets the receipt of whichever transaction is mined
	// at the nonce; WaitForReceipt decides what it means.
	// This is only valid for transaction sent by this service.
	WatchSentTransaction(txHash common.Hash) (<-chan types.Receipt, <-chan error, error)
	// StoredTransaction retrieves the stored information for the transaction
	StoredTransaction(txHash common.Hash) (*StoredTransaction, error)
	// PendingTransactions retrieves the list of all pending transaction hashes
	PendingTransactions() ([]common.Hash, error)
	// ResendTransaction sends the stored signed bytes of a transaction
	// again to every endpoint, unchanged, when its nonce is not used yet;
	// otherwise it reports what used the nonce. See ResendResult.
	ResendTransaction(ctx context.Context, txHash common.Hash) (*ResendResult, error)
	// TransactionReceipt returns the receipt of the transaction, or of a
	// replacement of it for the same operation that was mined instead.
	TransactionReceipt(ctx context.Context, txHash common.Hash) (*types.Receipt, error)
	// PendingState reports the state of a stored transaction for the API:
	// the empty state for one that is neither pending nor cancelled to
	// protect a reveal.
	PendingState(txHash common.Hash) (PendingState, error)
	// BlockedNonce reports the lowest pending nonce that the watchdog marked
	// blocked, with the endpoint's answer.
	BlockedNonce() (nonce uint64, reason string, ok bool)
	// BlockedBefore lists the blocked pending entries with a nonce below
	// nonce, in ascending nonce order.
	BlockedBefore(nonce uint64) []BlockedTransaction
	// SetLotteryContracts sets the redistribution contracts' addresses,
	// every listed version (#947): a transaction to any of them is a
	// lottery transaction, which is never cancelled automatically (#819).
	SetLotteryContracts(addresses ...common.Address)
	// IsLotteryTransaction reports whether the stored transaction is a
	// commit, reveal or claim of the storage incentives.
	IsLotteryTransaction(txHash common.Hash) bool
	// CancelForReveal replaces a blocked transaction with a zero-value
	// transfer to the node's own address at the same nonce, stored before
	// it is sent, to protect the reveal of round. See
	// docs/experiments/send-everywhere/spec.md, part 6.
	CancelForReveal(ctx context.Context, txHash common.Hash, round uint64) (common.Hash, error)
	// CancelLateLottery replaces a lottery transaction that can no longer
	// succeed, because its phase is over, with a zero-value transfer to the
	// node's own address at the same nonce. See
	// docs/experiments/reveal-owed/spec.md, part 2.
	CancelLateLottery(ctx context.Context, txHash common.Hash, round uint64, phase string) (common.Hash, error)
	// CancelTransaction cancels a previously sent transaction by double-spending its nonce with zero-transfer one
	CancelTransaction(ctx context.Context, originalTxHash common.Hash) (common.Hash, error)
	// TransactionFee retrieves the transaction fee
	TransactionFee(ctx context.Context, txHash common.Hash) (*big.Int, error)
	// UnwrapABIError tries to unwrap the ABI error if the given error is not nil.
	// The original error is wrapped together with the ABI error if it exists.
	UnwrapABIError(ctx context.Context, req *TxRequest, err error, abiErrors map[string]abi.Error) error
}

type transactionService struct {
	wg     sync.WaitGroup
	lock   sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc

	// pendingMu orders every read-and-write of a pending key. It is held
	// only around store operations, never across a network call, and never
	// while waiting for lock.
	pendingMu sync.Mutex

	logger           log.Logger
	backend          Backend
	signer           crypto.Signer
	sender           common.Address
	store            storage.StateStorer
	chainID          *big.Int
	monitor          Monitor
	fallbackGasLimit uint64

	blockTime        func() time.Duration
	now              func() time.Time
	lotteryContracts atomic.Pointer[[]common.Address]
	metrics          metrics
	watchdog         watchdogState
	watchdogKick     chan struct{}
	noWatchdog       bool
	// history is the fee history read, at most once per block (#796).
	history *feeHistoryCache

	// floorMu makes a raise of the nonce floor one step (#934).
	floorMu         sync.Mutex
	resetNonceFloor bool
	// floorGap and floorWarnedAt throttle the below-floor warning; they
	// are guarded by lock.
	floorGap      bool
	floorWarnedAt time.Time
	// gapWarned and gapWarnedAt throttle the warning about a pending entry
	// above a gap (#985); they are guarded by lock.
	gapWarned   bool
	gapWarnedAt time.Time

	// minFeeCap and maxFeeCap are transaction-min-fee-cap and
	// transaction-max-fee-cap; nil when off (#936).
	minFeeCap *big.Int
	maxFeeCap *big.Int

	// resetMu guards resetTransfers, the replacement transfers sent by
	// transaction-reset-nonce-floor whose nonce the chain has not passed
	// (#985).
	resetMu        sync.Mutex
	resetTransfers []resetTransfer
}

// Option configures a transaction service.
type Option func(*transactionService)

// WithBlockTime sets the configured block time the watchdog's bounds use
// until the backend measures one (ObservedBlockTime).
func WithBlockTime(d time.Duration) Option {
	return func(t *transactionService) {
		if d > 0 {
			t.blockTime = ObservedBlockTime(t.backend, d)
		}
	}
}

// WithFeeCapBounds sets transaction-min-fee-cap and
// transaction-max-fee-cap, in wei; 0 turns each off. See
// docs/experiments/fee-floor-all-transactions/spec.md, part 5. NewService
// refuses a minimum above the maximum (ValidateFeeCapBounds).
func WithFeeCapBounds(minFeeCap, maxFeeCap uint64) Option {
	return func(t *transactionService) {
		if minFeeCap > 0 {
			t.minFeeCap = new(big.Int).SetUint64(minFeeCap)
		}
		if maxFeeCap > 0 {
			t.maxFeeCap = new(big.Int).SetUint64(maxFeeCap)
		}
	}
}

// ErrFeeCapBounds is returned for a transaction-min-fee-cap above
// transaction-max-fee-cap.
var ErrFeeCapBounds = errors.New("transaction-min-fee-cap is above transaction-max-fee-cap")

// ValidateFeeCapBounds returns ErrFeeCapBounds when both bounds are on and
// the minimum is above the maximum.
func ValidateFeeCapBounds(minFeeCap, maxFeeCap uint64) error {
	if minFeeCap > 0 && maxFeeCap > 0 && minFeeCap > maxFeeCap {
		return fmt.Errorf("%w: %d > %d wei", ErrFeeCapBounds, minFeeCap, maxFeeCap)
	}
	return nil
}

// DefaultBlockTime is the block time assumed without WithBlockTime: Gnosis
// Chain's.
const DefaultBlockTime = 5 * time.Second

// NewService creates a new transaction service.
func NewService(logger log.Logger, overlayEthAddress common.Address, backend Backend, signer crypto.Signer, store storage.StateStorer, chainID *big.Int, monitor Monitor, fallbackGasLimit uint64, opts ...Option) (Service, error) {
	senderAddress, err := signer.EthereumAddress()
	if err != nil {
		return nil, err
	}

	if fallbackGasLimit == 0 {
		fallbackGasLimit = FallbackGasLimit
	}

	ctx, cancel := context.WithCancel(context.Background())

	t := &transactionService{
		ctx:              ctx,
		cancel:           cancel,
		logger:           logger.WithName(loggerName).WithValues("sender_address", overlayEthAddress).Register(),
		backend:          backend,
		signer:           signer,
		sender:           senderAddress,
		store:            store,
		chainID:          chainID,
		monitor:          monitor,
		fallbackGasLimit: fallbackGasLimit,
		now:              time.Now,
		metrics:          newMetrics(),
		watchdog:         newWatchdogState(),
		watchdogKick:     make(chan struct{}, 1),
		history:          newFeeHistoryCache(),
	}
	t.blockTime = ObservedBlockTime(backend, DefaultBlockTime)
	for _, opt := range opts {
		opt(t)
	}
	if t.minFeeCap != nil && t.maxFeeCap != nil && t.minFeeCap.Cmp(t.maxFeeCap) > 0 {
		cancel()
		return nil, ValidateFeeCapBounds(t.minFeeCap.Uint64(), t.maxFeeCap.Uint64())
	}

	if err = t.prepareFloor(t.ctx); err != nil {
		return nil, err
	}

	if err = t.loadResetTransfers(); err != nil {
		return nil, err
	}

	if t.resetNonceFloor {
		// before any receipt wait or watchdog check, so a removed entry
		// is never waited for or sent again (#985)
		if err = t.resetPendingAboveGap(t.ctx); err != nil {
			return nil, err
		}
		t.logger.Warning("transaction-reset-nonce-floor is set: this start removed and replaced the transactions listed above; remove the setting now, because at a start with a lagging endpoint it can remove and replace live transactions, owed reveals included")
	}

	if err = t.waitForAllPendingTx(); err != nil {
		return nil, err
	}

	if !t.noWatchdog {
		t.startWatchdog()
	}

	return t, nil
}

func (t *transactionService) waitForAllPendingTx() error {
	pending, err := t.keptPending(t.ctx)
	if err != nil {
		return err
	}

	for txHash := range pending {
		t.waitForPendingTx(txHash)
	}

	return nil
}

// Send creates and signs a transaction based on the request and sends it.
func (t *transactionService) Send(ctx context.Context, request *TxRequest, boostPercent int) (txHash common.Hash, err error) {
	return t.SendWithHook(ctx, request, boostPercent, nil)
}

// SendWithHook creates and signs a transaction based on the request, stores
// it, calls beforeBroadcast and sends it.
func (t *transactionService) SendWithHook(ctx context.Context, request *TxRequest, boostPercent int, beforeBroadcast BeforeBroadcastFunc) (txHash common.Hash, err error) {
	request = defaultPricing(request)

	t.lock.Lock()
	defer t.lock.Unlock()

	nonce, err := t.nextNonce(ctx)
	if err != nil {
		return common.Hash{}, notBroadcast(err)
	}

	tx, err := t.prepareTransaction(ctx, request, nonce, boostPercent)
	if err != nil {
		return common.Hash{}, notBroadcast(err)
	}

	signedTx, err := t.signer.SignTx(tx, t.chainID)
	if err != nil {
		return common.Hash{}, notBroadcast(err)
	}

	// A fee priority prices the transaction without the tip boost, as in
	// Bee v2.8.4 (#5695).
	boost := boostPercent
	if request.FeePriority != 0 {
		boost = 0
	}
	return t.storeAndBroadcast(ctx, signedTx, storeMeta{
		boost:          boost,
		feePriority:    request.FeePriority,
		description:    request.Description,
		selfReplacing:  request.SelfReplacing,
		tipFromHistory: request.TipFromHistory,
		// stored as requested; whether it applies is decided at each
		// signing, as in prepareTransaction
		minBaseFeeMultiple: request.MinBaseFeeMultiple,
	}, beforeBroadcast)
}

// defaultPricing returns a copy of request with the pricing every
// transaction gets unless its caller gives a gas price (#936): the
// base-fee multiple DefaultBaseFeeMultiple when it sets none, and the
// history tip when it sets no fee priority, whose tip is the operator's
// choice. The caller's request is not changed.
func defaultPricing(request *TxRequest) *TxRequest {
	r := *request
	if r.GasPrice == nil {
		if r.MinBaseFeeMultiple == 0 {
			r.MinBaseFeeMultiple = DefaultBaseFeeMultiple
		}
		if r.FeePriority == 0 {
			r.TipFromHistory = true
		}
	}
	return &r
}

// storeMeta is what storeTransaction keeps with a signed transaction
// besides its own fields.
type storeMeta struct {
	boost          int
	feePriority    int
	description    string
	replaces       common.Hash
	selfReplacing  bool
	tipFromHistory bool
	cancelReason   string
	// minBaseFeeMultiple is StoredTransaction.MinBaseFeeMultiple.
	minBaseFeeMultiple uint64
	// droppedAtReset is StoredTransaction.DroppedAtReset.
	droppedAtReset bool
}

// storeTransaction stores the signed transaction, its bytes included, and
// registers it as pending, so that its nonce counts before it is sent. It
// must be called with t.lock held.
func (t *transactionService) storeTransaction(signedTx *types.Transaction, meta storeMeta, pending pendingTransaction) error {
	if err := t.storeRecord(signedTx, meta); err != nil {
		return err
	}
	return t.putPending(signedTx.Hash(), pending)
}

// storeRecord stores the signed transaction, its bytes included, without
// a pending entry.
func (t *transactionService) storeRecord(signedTx *types.Transaction, meta storeMeta) error {
	raw, err := signedTx.MarshalBinary()
	if err != nil {
		return err
	}
	return t.store.Put(storedTransactionKey(signedTx.Hash()), StoredTransaction{
		To:             signedTx.To(),
		Data:           signedTx.Data(),
		GasPrice:       signedTx.GasPrice(),
		GasLimit:       signedTx.Gas(),
		GasTipBoost:    meta.boost,
		FeePriority:    meta.feePriority,
		GasTipCap:      signedTx.GasTipCap(),
		GasFeeCap:      signedTx.GasFeeCap(),
		Value:          signedTx.Value(),
		Nonce:          signedTx.Nonce(),
		Created:        t.now().Unix(),
		Description:    meta.description,
		Raw:            raw,
		Replaces:       meta.replaces,
		SelfReplacing:  meta.selfReplacing,
		TipFromHistory: meta.tipFromHistory,
		CancelReason:   meta.cancelReason,
		// missing, and so 0, on a transaction stored by an older build
		MinBaseFeeMultiple: meta.minBaseFeeMultiple,
		DroppedAtReset:     meta.droppedAtReset,
	})
}

// storeAndBroadcast stores the signed transaction, calls beforeBroadcast and
// sends the transaction. It must be called with t.lock held.
//
// The pending key is written before the send, ambiguous until the send
// returns nil: a node that stops between the two still counts the nonce.
func (t *transactionService) storeAndBroadcast(ctx context.Context, signedTx *types.Transaction, meta storeMeta, beforeBroadcast BeforeBroadcastFunc) (common.Hash, error) {
	txHash := signedTx.Hash()

	if err := t.storeTransaction(signedTx, meta, pendingTransaction{Ambiguous: true}); err != nil {
		return common.Hash{}, notBroadcast(err)
	}

	if beforeBroadcast != nil {
		if err := beforeBroadcast(txHash); err != nil {
			// Not sent: the nonce is free again.
			if derr := t.deletePending(txHash); derr != nil {
				t.logger.Error(derr, "unregistering a transaction that was not sent failed", "tx", txHash)
			}
			return common.Hash{}, notBroadcast(err)
		}
	}

	t.logger.V(1).Register().Debug("sending transaction", "tx", txHash, "nonce", signedTx.Nonce())

	sendErr := t.backend.SendTransaction(ctx, signedTx)
	t.waitForPendingTx(txHash)
	if sendErr != nil {
		// The transaction may have reached the network through the
		// endpoint: it stays stored, ambiguous, and its nonce counts until
		// the chain nonce passes it; the watchdog sends it again.
		return txHash, sendErr
	}

	// The entry can be gone already: the transaction was mined and a
	// watchdog check removed it before the send returned, as
	// waitForPendingTx allows for too.
	if err := t.updatePending(txHash, func(p *pendingTransaction) { p.Ambiguous = false }); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return txHash, err
	}

	return txHash, nil
}

// SendAndWait sends the request and waits for the transaction to be mined.
// A transaction that ran out of an estimated gas limit is sent once more with
// twice that limit, capped at MaxGasLimit; there is no retry when the cap
// would not raise the limit. A gas limit set by the caller is never changed.
// timeout limits each wait for a receipt. Zero waits until the receipt arrives
// or ctx is cancelled. A deadline returns *ReceiptTimeoutError with the
// broadcast hash. Each attempt, including the out-of-gas retry, gets the
// full timeout. Broadcasting is not limited by timeout.
func (t *transactionService) SendAndWait(ctx context.Context, request *TxRequest, boostPercent int, timeout time.Duration) (*types.Receipt, error) {
	receipt, txHash, err := t.sendAndWait(ctx, request, boostPercent, timeout)
	if err != nil {
		return nil, err
	}
	if receipt.Status == types.ReceiptStatusSuccessful {
		return receipt, nil
	}

	if request.GasLimit != 0 {
		return nil, ErrTransactionReverted
	}
	gasLimit, err := t.outOfGasLimit(txHash, receipt)
	if err != nil {
		return nil, err
	}

	retryGasLimit := min(2*gasLimit, MaxGasLimit)
	if retryGasLimit <= gasLimit {
		return nil, ErrTransactionReverted
	}

	retry := *request
	retry.GasLimit = retryGasLimit
	retry.Description = request.Description + " (retry after out of gas)"

	t.logger.Warning("transaction ran out of gas, sending it again with a higher gas limit",
		"tx_hash", txHash,
		"gas_limit", gasLimit,
		"retry_gas_limit", retry.GasLimit,
		"description", request.Description,
	)

	receipt, _, err = t.sendAndWait(ctx, &retry, boostPercent, timeout)
	if err != nil {
		return nil, fmt.Errorf("retry after out of gas: %w", err)
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return nil, fmt.Errorf("retry after out of gas: %w", ErrTransactionReverted)
	}

	return receipt, nil
}

// sendAndWait sends the request and returns the receipt whatever its status.
// A positive timeout limits only the wait for the receipt.
func (t *transactionService) sendAndWait(ctx context.Context, request *TxRequest, boostPercent int, timeout time.Duration) (*types.Receipt, common.Hash, error) {
	txHash, sendErr := t.Send(ctx, request, boostPercent)
	if sendErr != nil && !SendOutcomeUnknown(txHash, sendErr) {
		return nil, common.Hash{}, sendErr
	}

	waitCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	// After a send error once the transaction was stored, the receipt
	// decides, as everywhere in wasp (#802): WaitForSentReceipt waits for
	// it, at most AmbiguousPendingTimeout.
	receipt, err := t.WaitForSentReceipt(waitCtx, txHash, sendErr)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, txHash, NewReceiptTimeout(txHash)
		}
		// The transaction was stored and may still be mined: keep its hash
		// in the error, so the caller can report it.
		return nil, txHash, &SentTransactionError{Hash: txHash, err: err}
	}

	return receipt, txHash, nil
}

// outOfGasLimit returns the gas limit of a failed transaction that used all
// of it (a revert refunds unused gas), or ErrTransactionReverted otherwise.
func (t *transactionService) outOfGasLimit(txHash common.Hash, receipt *types.Receipt) (uint64, error) {
	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return 0, fmt.Errorf("%w: stored transaction: %w", ErrTransactionReverted, err)
	}
	if stored.GasLimit == 0 || receipt.GasUsed < stored.GasLimit {
		return 0, ErrTransactionReverted
	}
	return stored.GasLimit, nil
}

func (t *transactionService) waitForPendingTx(txHash common.Hash) {
	t.wg.Go(func() {
		safe.Run(t.logger, "transaction-wait-pending", func() {
			switch _, err := t.WaitForReceipt(t.ctx, txHash); err {
			case nil:
				t.logger.Info("pending transaction confirmed", "tx", txHash)
				// The nonce is used, whatever happens to the entry: the
				// floor keeps it when an endpoint lags (#934).
				if stored, err := t.StoredTransaction(txHash); err != nil {
					t.logger.Error(err, "reading a confirmed transaction's nonce failed", "tx", txHash)
				} else if err := t.raiseFloor(stored.Nonce + 1); err != nil {
					t.logger.Error(err, "raising the nonce floor failed", "tx", txHash)
				}
				// The entry is removed once the chain nonce is above its
				// nonce (#819); until then it shows as mined.
				if err := t.updatePending(txHash, func(p *pendingTransaction) { p.Mined = true }); err != nil && !errors.Is(err, storage.ErrNotFound) {
					t.logger.Error(err, "marking a pending transaction mined failed", "tx", txHash)
				}
			default:
				if errors.Is(err, ErrTransactionCancelled) {
					t.logger.Warning("pending transaction cancelled", "tx", txHash)
				} else if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrMonitorClosed) {
					t.logger.Error(err, "waiting for pending transaction failed", "tx", txHash)
				}
			}
		})
	})
}

func (t *transactionService) Call(ctx context.Context, request *TxRequest) ([]byte, error) {
	data, err := t.backend.CallContract(ctx, t.callMsg(request), nil)
	if err != nil {
		return nil, err
	}

	return data, nil
}

func (t *transactionService) CallAt(ctx context.Context, request *TxRequest, block uint64) ([]byte, error) {
	return t.backend.CallContract(ctx, t.callMsg(request), new(big.Int).SetUint64(block))
}

func (t *transactionService) CallAtElsewhere(ctx context.Context, request *TxRequest, block uint64) ([]byte, error) {
	b, ok := t.backend.(ElsewhereCaller)
	if !ok {
		return nil, ErrNoOtherEndpoint
	}
	return b.CallContractElsewhere(ctx, t.callMsg(request), new(big.Int).SetUint64(block))
}

func (t *transactionService) callMsg(request *TxRequest) ethereum.CallMsg {
	return ethereum.CallMsg{
		From:     t.sender,
		To:       request.To,
		Data:     request.Data,
		GasPrice: request.GasPrice,
		Gas:      request.GasLimit,
		Value:    request.Value,
	}
}

func (t *transactionService) StoredTransaction(txHash common.Hash) (*StoredTransaction, error) {
	var tx StoredTransaction
	err := t.store.Get(storedTransactionKey(txHash), &tx)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrUnknownTransaction
		}
		return nil, err
	}
	return &tx, nil
}

// prepareTransaction creates a signable transaction based on a request.
func (t *transactionService) prepareTransaction(ctx context.Context, request *TxRequest, nonce uint64, boostPercent int) (tx *types.Transaction, err error) {
	var gasLimit uint64
	if request.GasLimit == 0 {
		// Estimate gas using pending state for consistency with PendingNonceAt
		gasLimit, err = t.backend.EstimateGas(ctx, ethereum.CallMsg{
			From:  t.sender,
			To:    request.To,
			Data:  request.Data,
			Value: request.Value,
		})

		if err != nil {
			if request.NoSendOnEstimateRevert && IsEstimateRevert(err) {
				return nil, fmt.Errorf("%w: %w", ErrEstimateReverted, err)
			}
			t.logger.Warning("gas estimation failed, using fallback",
				"error", err,
				"description", request.Description,
			)

			if request.MinEstimatedGasLimit > 0 && !request.FallbackOnEstimateError {
				gasLimit = request.MinEstimatedGasLimit
			} else if len(request.Data) > 0 {
				// Contract call - use configured fallback, never below the
				// request's minimum
				gasLimit = max(t.fallbackGasLimit, request.MinEstimatedGasLimit)
			} else {
				// Simple transfer - use minimum
				gasLimit = MinGasLimit
			}
		} else {
			// Estimation succeeded - add buffer for state changes
			gasLimit += gasLimit * GasBufferPercent / 100

			// Apply minimum if specified
			if gasLimit < request.MinEstimatedGasLimit {
				gasLimit = request.MinEstimatedGasLimit
			}

			// Cap at maximum
			if gasLimit > MaxGasLimit {
				gasLimit = MaxGasLimit
			}
		}

		// Ensure absolute minimum
		if gasLimit < MinGasLimit {
			gasLimit = MinGasLimit
		}
	} else {
		// Use provided gas limit with bounds validation
		gasLimit = min(max(request.GasLimit, MinGasLimit), MaxGasLimit)
	}

	if gasLimit == 0 {
		return nil, errors.New("gas limit cannot be zero")
	}

	/*
		Transactions are EIP 1559 dynamic transactions where there are three fee related fields:
			1. base fee is the price that will be burned as part of the transaction.
			2. max fee is the max price we are willing to spend as gas price.
			3. max priority fee is max price want to give to the miner to prioritize the transaction.
		as an example:
		if base fee is 15, max fee is 20, and max priority is 3, gas price will be 15 + 3 = 18
		if base is 15, max fee is 20, and max priority fee is 10,
		gas price will be 15 + 10 = 25, but since 25 > 20, gas price is 20.
		notice that gas price does not exceed 20 as defined by max fee.
	*/

	var gasFeeCap, gasTipCap *big.Int
	if request.FeePriority != 0 {
		// Bee v2.8.4's fee priority (#5695): priced from eth_feeHistory.
		// No wasp caller sets it together with TipFromHistory.
		gasFeeCap, gasTipCap, err = t.backend.SuggestFeeHistory(ctx, request.FeePriority)
	} else if request.GasPrice == nil && request.TipFromHistory {
		gasFeeCap, gasTipCap, err = t.suggestedFeeAndHistoryTip(ctx, boostPercent)
	} else {
		gasFeeCap, gasTipCap, err = t.backend.SuggestedFeeAndTip(ctx, request.GasPrice, boostPercent)
	}
	if err != nil {
		return nil, err
	}
	if request.GasPrice == nil && request.MinTipCap != nil && gasTipCap.Cmp(request.MinTipCap) < 0 {
		gasFeeCap = addToFeeCap(gasFeeCap, gasTipCap, request.MinTipCap)
		gasTipCap = new(big.Int).Set(request.MinTipCap)
	}
	suggestedFeeCap := gasFeeCap
	if request.GasPrice == nil && request.MinBaseFeeMultiple > 0 {
		gasFeeCap = t.raiseFeeCap(ctx, gasFeeCap, gasTipCap, request.MinBaseFeeMultiple)
		gasFeeCap = t.raiseToMinFeeCap(gasFeeCap)
	}
	if request.GasPrice == nil && !t.isLottery(request.To, request.SelfReplacing, request.Description) {
		gasFeeCap = t.limitFloorToMaxFeeCap(gasFeeCap, suggestedFeeCap)
	}
	// above a replacement transfer of transaction-reset-nonce-floor at
	// this nonce, which another pool may still hold (#985)
	gasFeeCap, gasTipCap = t.aboveResetTransfer(nonce, gasFeeCap, gasTipCap)

	t.logger.Debug("prepared transaction",
		"to", request.To,
		"value", request.Value,
		"gas_limit", gasLimit,
		"gas_fee_cap", gasFeeCap,
		"gas_tip_cap", gasTipCap,
		"fee_priority", FeePriorityName(request.FeePriority),
		"nonce", nonce,
		"description", request.Description,
	)

	return types.NewTx(&types.DynamicFeeTx{
		Nonce:     nonce,
		ChainID:   t.chainID,
		To:        request.To,
		Value:     request.Value,
		Gas:       gasLimit,
		GasFeeCap: gasFeeCap,
		GasTipCap: gasTipCap,
		Data:      request.Data,
	}), nil
}

// raiseToMinFeeCap returns gasFeeCap raised to transaction-min-fee-cap,
// when it is set. It applies where the base-fee floor applies (#936).
func (t *transactionService) raiseToMinFeeCap(gasFeeCap *big.Int) *big.Int {
	if t.minFeeCap == nil {
		return gasFeeCap
	}
	return bigMax(gasFeeCap, t.minFeeCap)
}

// limitFloorToMaxFeeCap returns gasFeeCap lowered to
// transaction-max-fee-cap, when it is set, but never below suggested, the
// fee cap before the floors: the maximum limits what the floors add, and
// never prices a send below the endpoint's suggestion (#936).
func (t *transactionService) limitFloorToMaxFeeCap(gasFeeCap, suggested *big.Int) *big.Int {
	if t.maxFeeCap == nil || gasFeeCap.Cmp(t.maxFeeCap) <= 0 {
		return gasFeeCap
	}
	return bigMax(new(big.Int).Set(t.maxFeeCap), suggested)
}

// raiseFeeCap returns gasFeeCap raised to at least multiple times the
// latest base fee plus gasTipCap. Without a readable base fee it returns
// gasFeeCap unchanged: the suggestion it came from is still valid.
func (t *transactionService) raiseFeeCap(ctx context.Context, gasFeeCap, gasTipCap *big.Int, multiple uint64) *big.Int {
	header, err := t.backend.HeaderByNumber(ctx, nil)
	if err != nil || header == nil || header.BaseFee == nil {
		t.logger.Debug("base fee unavailable; keeping the suggested fee cap", "error", err)
		return gasFeeCap
	}
	floor := new(big.Int).Mul(header.BaseFee, new(big.Int).SetUint64(multiple))
	floor.Add(floor, gasTipCap)
	return bigMax(gasFeeCap, floor)
}

func storedTransactionKey(txHash common.Hash) string {
	return fmt.Sprintf("%s%x", storedTransactionPrefix, txHash)
}

func pendingTransactionKey(txHash common.Hash) string {
	return fmt.Sprintf("%s%x", pendingTransactionPrefix, txHash)
}

func (t *transactionService) nextNonce(ctx context.Context) (uint64, error) {
	onchainNonce, err := t.backend.PendingNonceAt(ctx, t.sender)
	if err != nil {
		return 0, err
	}

	pending, err := t.keptPending(t.ctx)
	if err != nil {
		return 0, err
	}

	// The floor is read after the listing: every removal of an entry
	// raises the floor first, so an entry missing from the listing is
	// covered by this read (#934).
	floor, _, err := t.readFloor()
	if err != nil {
		return 0, fmt.Errorf("read nonce floor: %w", err)
	}

	// The next nonce is above every kept entry's and at least the floor.
	// Counting from onchainNonce-1 wrapped around at nonce 0, so the first
	// transaction of a new account had its nonce used again.
	next := max(onchainNonce, floor)
	for _, nonce := range pending {
		next = max(next, nonce+1)
	}

	t.noteBelowFloor(onchainNonce, floor, onchainNonce < floor)
	t.noteGap(onchainNonce, floor, pending)
	t.logger.Debug("next nonce", "pending_nonce", onchainNonce, "floor", floor, "kept_pending", len(pending), "nonce", next)

	return next, nil
}

// WaitForReceipt waits until either the transaction with the given hash, or a
// replacement of it for the same operation, has been mined, or the context is
// cancelled. See Service.WaitForReceipt and
// docs/experiments/send-everywhere/spec.md, part 4.
func (t *transactionService) WaitForReceipt(ctx context.Context, txHash common.Hash) (receipt *types.Receipt, err error) {
	receiptC, errC, err := t.WatchSentTransaction(txHash)
	if err != nil {
		return nil, err
	}
	select {
	case receipt := <-receiptC:
		return t.receiptOutcome(txHash, &receipt)
	case err := <-errC:
		if errors.Is(err, ErrTransactionCancelled) {
			// The watch began after the nonce's watches were settled, or
			// the receipt was not fetched: a stored transaction at the
			// nonce may still have the receipt.
			if r := t.receiptAtNonce(ctx, txHash); r != nil {
				return t.receiptOutcome(txHash, r)
			}
		}
		return nil, err
	// don't wait longer than the context that was passed in
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// WatchSentTransaction starts watching the given transaction.
// This wraps the monitor's watch function by loading the correct nonce from the store.
// This is only valid for a transaction sent by this service.
func (t *transactionService) WatchSentTransaction(txHash common.Hash) (<-chan types.Receipt, <-chan error, error) {
	t.lock.Lock()
	defer t.lock.Unlock()

	// loading the tx here guarantees it was in fact sent from this transaction service
	// also it allows us to avoid having to load the transaction during the watch loop
	storedTransaction, err := t.StoredTransaction(txHash)
	if err != nil {
		return nil, nil, err
	}

	return t.monitor.WatchTransaction(txHash, storedTransaction.Nonce)
}

func (t *transactionService) PendingTransactions() ([]common.Hash, error) {
	txHashes := make([]common.Hash, 0)
	err := t.store.Iterate(pendingTransactionPrefix, func(key, value []byte) (stop bool, err error) {
		txHash := common.HexToHash(strings.TrimPrefix(string(key), pendingTransactionPrefix))
		txHashes = append(txHashes, txHash)
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return txHashes, nil
}

// RebroadcastTransaction sends the stored signed transaction again.
func (t *transactionService) RebroadcastTransaction(ctx context.Context, txHash common.Hash) error {
	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return err
	}
	if stored.DroppedAtReset {
		return ErrDroppedAtReset
	}
	if len(stored.Raw) == 0 {
		return ErrNoRawTransaction
	}
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(stored.Raw); err != nil {
		return err
	}
	if tx.Hash() != txHash {
		return fmt.Errorf("stored transaction %s decodes to hash %s", txHash, tx.Hash())
	}
	return t.backend.SendTransaction(ctx, tx)
}

// ReplaceTransaction sends a same-nonce replacement with raised fees.
func (t *transactionService) ReplaceTransaction(ctx context.Context, txHash common.Hash, beforeBroadcast BeforeBroadcastFunc) (common.Hash, error) {
	t.lock.Lock()
	defer t.lock.Unlock()

	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return common.Hash{}, notBroadcast(err)
	}
	if stored.DroppedAtReset {
		return common.Hash{}, notBroadcast(ErrDroppedAtReset)
	}

	fees, err := t.priceReplacement(ctx, stored, sctx.GetGasPrice(ctx))
	if err != nil {
		return common.Hash{}, notBroadcast(err)
	}
	gasFeeCap, gasTipCap := fees.feeCap, fees.tipCap

	signedTx, err := t.signer.SignTx(types.NewTx(&types.DynamicFeeTx{
		Nonce:     stored.Nonce,
		ChainID:   t.chainID,
		To:        stored.To,
		Value:     stored.Value,
		Gas:       stored.GasLimit,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Data:      stored.Data,
	}), t.chainID)
	if err != nil {
		return common.Hash{}, notBroadcast(err)
	}

	return t.storeAndBroadcast(ctx, signedTx, storeMeta{
		boost:          stored.GasTipBoost,
		description:    replacementDescription(stored.Description),
		replaces:       txHash,
		selfReplacing:  stored.SelfReplacing,
		tipFromHistory: stored.TipFromHistory,
		// a replacement of a replacement keeps it too
		minBaseFeeMultiple: stored.MinBaseFeeMultiple,
	}, beforeBroadcast)
}

// replacementPrice is the price of a same-nonce replacement.
type replacementPrice struct {
	// feeCap and tipCap are what the replacement is signed with.
	feeCap, tipCap *big.Int
	// atBaseFee is the fee cap the replacement would have from the latest
	// base fee alone, before the bump of the stored values: the
	// suggestion, raised by the history tip, to the floor and to the
	// minimum fee cap where they apply. The watchdog's raise limit is never
	// below it (#936).
	atBaseFee *big.Int
	// baseFee is the latest base fee read for the floor, or nil.
	baseFee *big.Int
}

// priceReplacement prices a replacement of stored, for ReplaceTransaction
// and the watchdog alike: the fee cap and the tip each the larger of the
// current suggestion and the stored value plus ReplacementBumpPercent; with
// TipFromHistory, the tip raised by the history and the recent tip (#796,
// #846); with a base-fee multiple, the fee cap raised to that multiple of
// the latest base fee plus the signed tip (#854) and to
// transaction-min-fee-cap (#936). gasPrice is a fixed gas price, or nil;
// with one, neither the history tip nor the floor applies.
func (t *transactionService) priceReplacement(ctx context.Context, stored *StoredTransaction, gasPrice *big.Int) (replacementPrice, error) {
	gasFeeCap, gasTipCap, err := t.backend.SuggestedFeeAndTip(ctx, gasPrice, stored.GasTipBoost)
	if err != nil {
		return replacementPrice{}, err
	}
	if stored.TipFromHistory && gasPrice == nil {
		// the history, and the recent tip, can only raise the tip above
		// the suggestion and the bumped stored tip, never lower it below
		// them
		tip := t.raiseTipFromHistory(ctx, bigMax(gasTipCap, bumped(stored.GasTipCap)), true)
		gasFeeCap = addToFeeCap(gasFeeCap, gasTipCap, tip)
		gasTipCap = tip
	}
	atBaseFee := gasFeeCap
	gasFeeCap = bigMax(gasFeeCap, bumped(stored.GasFeeCap))
	gasTipCap = bigMax(gasTipCap, bumped(stored.GasTipCap))
	var baseFee *big.Int
	if gasPrice == nil && stored.MinBaseFeeMultiple > 0 {
		// keep the original's headroom over the latest base fee, with
		// the tip that is signed (#854)
		if header, err := t.backend.HeaderByNumber(ctx, nil); err == nil && header != nil && header.BaseFee != nil {
			baseFee = header.BaseFee
			floor := new(big.Int).Mul(baseFee, new(big.Int).SetUint64(stored.MinBaseFeeMultiple))
			floor.Add(floor, gasTipCap)
			gasFeeCap = bigMax(gasFeeCap, floor)
			atBaseFee = bigMax(atBaseFee, floor)
		} else {
			t.logger.Debug("base fee unavailable; keeping the suggested fee cap", "error", err)
		}
		gasFeeCap = t.raiseToMinFeeCap(gasFeeCap)
		// the limit of the watchdog is never below the minimum it signs
		atBaseFee = t.raiseToMinFeeCap(atBaseFee)
	}
	gasFeeCap = bigMax(gasFeeCap, gasTipCap)
	return replacementPrice{feeCap: gasFeeCap, tipCap: gasTipCap, atBaseFee: atBaseFee, baseFee: baseFee}, nil
}

// replacementDescription names a replacement after the original's
// description, once: a replacement of a replacement is not described as a
// replacement twice.
func replacementDescription(description string) string {
	if strings.HasSuffix(description, " (replacement)") {
		return description
	}
	return description + " (replacement)"
}

// TransactionStatus looks the transaction up on chain.
func (t *transactionService) TransactionStatus(ctx context.Context, txHash common.Hash) (TxState, error) {
	receipt, err := t.backend.TransactionReceipt(ctx, txHash)
	switch {
	case err == nil && receipt != nil:
		if receipt.Status == types.ReceiptStatusSuccessful {
			return TxMined, nil
		}
		return TxReverted, nil
	case err != nil && !errors.Is(err, ethereum.NotFound):
		return 0, err
	}

	// A transaction transaction-reset-nonce-floor marked is never sent or
	// replaced again; without a receipt it counts as cancelled, whatever
	// a pool holds (#985).
	if stored, err := t.StoredTransaction(txHash); err == nil && stored.DroppedAtReset {
		return TxCancelled, nil
	}

	_, _, err = t.backend.TransactionByHash(ctx, txHash)
	if err == nil {
		// known to the backend; a mined one without its receipt yet is
		// pending too
		return TxPending, nil
	}
	if !errors.Is(err, ethereum.NotFound) {
		return 0, err
	}

	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		if errors.Is(err, ErrUnknownTransaction) {
			return TxNotFound, nil
		}
		return 0, err
	}
	nonce, err := t.backend.NonceAt(ctx, t.sender, nil)
	if err != nil {
		return 0, err
	}
	if nonce > stored.Nonce {
		return TxCancelled, nil
	}
	return TxNotFound, nil
}

// bumped raises v by ReplacementBumpPercent, rounded up, so that a small
// value is raised too and the replacement is not rejected as underpriced.
func bumped(v *big.Int) *big.Int {
	if v == nil {
		return new(big.Int)
	}
	n := new(big.Int).Mul(v, big.NewInt(100+ReplacementBumpPercent))
	n.Add(n, big.NewInt(99))
	return n.Div(n, big.NewInt(100))
}

func bigMax(a, b *big.Int) *big.Int {
	if a == nil || a.Cmp(b) < 0 {
		return new(big.Int).Set(b)
	}
	return a
}

func (t *transactionService) CancelTransaction(ctx context.Context, originalTxHash common.Hash) (common.Hash, error) {
	storedTransaction, err := t.StoredTransaction(originalTxHash)
	if err != nil {
		return common.Hash{}, err
	}
	if storedTransaction.DroppedAtReset {
		return common.Hash{}, ErrDroppedAtReset
	}

	gasFeeCap, gasTipCap, err := t.backend.SuggestedFeeAndTip(ctx, sctx.GetGasPrice(ctx), 0)
	if err != nil {
		return common.Hash{}, err
	}

	if gasFeeCap.Cmp(storedTransaction.GasFeeCap) <= 0 {
		gasFeeCap = storedTransaction.GasFeeCap
	}

	if gasTipCap.Cmp(storedTransaction.GasTipCap) <= 0 {
		gasTipCap = storedTransaction.GasTipCap
	}

	gasTipCap = new(big.Int).Div(new(big.Int).Mul(big.NewInt(int64(10)+100), gasTipCap), big.NewInt(100))

	gasFeeCap.Add(gasFeeCap, gasTipCap)

	signedTx, err := t.signer.SignTx(types.NewTx(&types.DynamicFeeTx{
		Nonce:     storedTransaction.Nonce,
		ChainID:   t.chainID,
		To:        &t.sender,
		Value:     big.NewInt(0),
		Gas:       21000,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Data:      []byte{},
	}), t.chainID)
	if err != nil {
		return common.Hash{}, err
	}

	// It still sends before it stores (#821).
	err = t.backend.SendTransaction(t.ctx, signedTx)
	if err != nil {
		return common.Hash{}, err
	}

	txHash := signedTx.Hash()
	err = t.storeTransaction(signedTx, storeMeta{
		boost:       storedTransaction.GasTipBoost,
		description: fmt.Sprintf("%s (cancellation)", storedTransaction.Description),
		replaces:    originalTxHash,
	}, pendingTransaction{})
	if err != nil {
		return common.Hash{}, err
	}

	t.waitForPendingTx(txHash)

	return txHash, err
}

// TransactionReceipt implements Service. Bee v2.8.4 looks the receipt up
// along its resend chain; wasp's replacements link back to their original
// instead, so a receipt mined at the nonce counts when receiptOutcome
// accepts it as the same operation.
func (t *transactionService) TransactionReceipt(ctx context.Context, txHash common.Hash) (*types.Receipt, error) {
	receipt, err := t.backend.TransactionReceipt(ctx, txHash)
	if err == nil && receipt != nil {
		return receipt, nil
	}
	if err != nil && !errors.Is(err, ethereum.NotFound) {
		return nil, err
	}
	if r := t.receiptAtNonce(ctx, txHash); r != nil {
		if out, oerr := t.receiptOutcome(txHash, r); oerr == nil {
			return out, nil
		}
	}
	return nil, ethereum.NotFound
}

func (t *transactionService) Close() error {
	t.cancel()
	t.wg.Wait()
	return nil
}

func (t *transactionService) TransactionFee(ctx context.Context, txHash common.Hash) (*big.Int, error) {
	trx, _, err := t.backend.TransactionByHash(ctx, txHash)
	if err != nil {
		return nil, err
	}
	return trx.Cost(), nil
}

func (t *transactionService) UnwrapABIError(ctx context.Context, req *TxRequest, err error, abiErrors map[string]abi.Error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		// a call with an ended context can only fail, and its failure
		// names the endpoint, not the cause (#847)
		return err
	}

	_, cErr := t.Call(ctx, req)
	if cErr == nil {
		return err
	}
	err = fmt.Errorf("%w: %s", err, cErr) //nolint:errorlint

	var derr rpc.DataError
	if !errors.As(cErr, &derr) {
		return err
	}

	res, ok := derr.ErrorData().(string)
	if !ok {
		return err
	}
	buf := common.FromHex(res)

	if reason, uErr := abi.UnpackRevert(buf); uErr == nil {
		return fmt.Errorf("%w: %s", err, reason)
	}

	// Revert data must be at least a 4-byte error selector; some RPC providers
	// return empty ("0x") or malformed data for a reverted transaction, which
	// would otherwise panic on the buf[:4] slice below.
	if len(buf) < 4 {
		return err
	}

	for _, abiError := range abiErrors {
		if !bytes.Equal(buf[:4], abiError.ID[:4]) {
			continue
		}

		data, uErr := abiError.Unpack(buf)
		if uErr != nil {
			continue
		}

		values, ok := data.([]any)
		if !ok {
			values = make([]any, len(abiError.Inputs))
			for i := range values {
				values[i] = "?"
			}
		}

		params := make([]string, len(abiError.Inputs))
		for i, input := range abiError.Inputs {
			if input.Name == "" {
				input.Name = fmt.Sprintf("arg%d", i)
			}
			params[i] = fmt.Sprintf("%s=%v", input.Name, values[i])

		}

		return fmt.Errorf("%w: %s(%s)", err, abiError.Name, strings.Join(params, ","))
	}

	return err
}
