// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

type transactionServiceMock struct {
	send                 func(ctx context.Context, request *transaction.TxRequest, boost int) (txHash common.Hash, err error)
	waitForReceipt       func(ctx context.Context, txHash common.Hash) (receipt *types.Receipt, err error)
	watchSentTransaction func(txHash common.Hash) (chan types.Receipt, chan error, error)
	call                 func(ctx context.Context, request *transaction.TxRequest) (result []byte, err error)
	callAt               func(ctx context.Context, request *transaction.TxRequest, block uint64, elsewhere bool) (result []byte, err error)
	pendingTransactions  func() ([]common.Hash, error)
	resendTransaction    func(ctx context.Context, txHash common.Hash) (*transaction.ResendResult, error)
	pendingState         func(txHash common.Hash) (transaction.PendingState, error)
	blockedNonce         func() (uint64, string, bool)
	blockedBefore        func(nonce uint64) []transaction.BlockedTransaction
	isLottery            func(txHash common.Hash) bool
	cancelForReveal      func(ctx context.Context, txHash common.Hash, round uint64) (common.Hash, error)
	cancelLateLottery    func(ctx context.Context, txHash common.Hash, round uint64, phase string) (common.Hash, error)
	transactionReceipt   func(ctx context.Context, txHash common.Hash) (*types.Receipt, error)
	storedTransaction    func(txHash common.Hash) (*transaction.StoredTransaction, error)
	cancelTransaction    func(ctx context.Context, originalTxHash common.Hash) (common.Hash, error)
	transactionFee       func(ctx context.Context, txHash common.Hash) (*big.Int, error)
	sendWithHook         func(ctx context.Context, request *transaction.TxRequest, boost int, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)
	rebroadcast          func(ctx context.Context, txHash common.Hash) error
	replace              func(ctx context.Context, txHash common.Hash, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)
	transactionStatus    func(ctx context.Context, txHash common.Hash) (transaction.TxState, error)
	raiseTipFromHistory  func(ctx context.Context, tip *big.Int) *big.Int
	includedTip          func(ctx context.Context) (*big.Int, error)
}

// SendWithHook calls the function set with WithSendWithHookFunc. Without
// one it calls the send function and then the hook with the returned hash.
func (m *transactionServiceMock) SendWithHook(ctx context.Context, request *transaction.TxRequest, boostPercent int, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error) {
	if m.sendWithHook != nil {
		return m.sendWithHook(ctx, request, boostPercent, beforeBroadcast)
	}
	txHash, err := m.Send(ctx, request, boostPercent)
	if err != nil {
		return txHash, err
	}
	if beforeBroadcast != nil {
		if err := beforeBroadcast(txHash); err != nil {
			return common.Hash{}, err
		}
	}
	return txHash, nil
}

func (m *transactionServiceMock) RebroadcastTransaction(ctx context.Context, txHash common.Hash) error {
	if m.rebroadcast != nil {
		return m.rebroadcast(ctx, txHash)
	}
	return errors.New("not implemented")
}

func (m *transactionServiceMock) ReplaceTransaction(ctx context.Context, txHash common.Hash, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error) {
	if m.replace != nil {
		return m.replace(ctx, txHash, beforeBroadcast)
	}
	return common.Hash{}, errors.New("not implemented")
}

func (m *transactionServiceMock) TransactionStatus(ctx context.Context, txHash common.Hash) (transaction.TxState, error) {
	if m.transactionStatus != nil {
		return m.transactionStatus(ctx, txHash)
	}
	return 0, errors.New("not implemented")
}

// RaiseTipFromHistory calls the function set with
// WithRaiseTipFromHistoryFunc. Without one it returns tip, as the service
// does without a fee history.
func (m *transactionServiceMock) RaiseTipFromHistory(ctx context.Context, tip *big.Int) *big.Int {
	if m.raiseTipFromHistory != nil {
		return m.raiseTipFromHistory(ctx, tip)
	}
	return tip
}

// IncludedTip calls the function set with WithIncludedTipFunc. Without
// one it returns an error, as the service does without a fee history.
func (m *transactionServiceMock) IncludedTip(ctx context.Context) (*big.Int, error) {
	if m.includedTip != nil {
		return m.includedTip(ctx)
	}
	return nil, errors.New("not implemented")
}

func (m *transactionServiceMock) Send(ctx context.Context, request *transaction.TxRequest, boostPercent int) (txHash common.Hash, err error) {
	if m.send != nil {
		return m.send(ctx, request, boostPercent)
	}
	return common.Hash{}, errors.New("not implemented")
}

// SendAndWait composes the configured Send and WaitForReceipt functions,
// with the service's rule for a send whose outcome is unknown (#802): the
// receipt decides, through WaitForSentReceipt. A positive timeout limits
// only the wait for the receipt. Zero waits until the receipt arrives or
// ctx is cancelled.
func (m *transactionServiceMock) SendAndWait(ctx context.Context, request *transaction.TxRequest, boostPercent int, timeout time.Duration) (*types.Receipt, error) {
	txHash, sendErr := m.Send(ctx, request, boostPercent)
	if sendErr != nil && !transaction.SendOutcomeUnknown(txHash, sendErr) {
		return nil, sendErr
	}

	waitCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	receipt, err := m.WaitForSentReceipt(waitCtx, txHash, sendErr)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, transaction.NewReceiptTimeout(txHash)
		}
		return nil, err
	}

	if receipt.Status != types.ReceiptStatusSuccessful {
		return nil, transaction.ErrTransactionReverted
	}

	return receipt, nil
}

func (m *transactionServiceMock) WaitForReceipt(ctx context.Context, txHash common.Hash) (receipt *types.Receipt, err error) {
	if m.waitForReceipt != nil {
		return m.waitForReceipt(ctx, txHash)
	}
	if m.watchSentTransaction == nil {
		return nil, errors.New("not implemented")
	}

	receiptC, errC, err := m.WatchSentTransaction(txHash)
	if err != nil {
		return nil, err
	}
	select {
	case receipt := <-receiptC:
		return &receipt, nil
	case err := <-errC:
		return nil, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// WaitForSentReceipt applies transaction.WaitForSentReceipt to the mock's
// WaitForReceipt and StoredTransaction functions.
func (m *transactionServiceMock) WaitForSentReceipt(ctx context.Context, txHash common.Hash, sendErr error) (*types.Receipt, error) {
	return transaction.WaitForSentReceipt(ctx, m, log.Noop, txHash, sendErr)
}

func (m *transactionServiceMock) WatchSentTransaction(txHash common.Hash) (<-chan types.Receipt, <-chan error, error) {
	if m.watchSentTransaction != nil {
		return m.watchSentTransaction(txHash)
	}
	return nil, nil, errors.New("not implemented")
}

func (m *transactionServiceMock) Call(ctx context.Context, request *transaction.TxRequest) (result []byte, err error) {
	if m.call != nil {
		return m.call(ctx, request)
	}
	return nil, errors.New("not implemented")
}

// CallAt calls the function set with WithCallAtFunc, with elsewhere false.
func (m *transactionServiceMock) CallAt(ctx context.Context, request *transaction.TxRequest, block uint64) (result []byte, err error) {
	if m.callAt != nil {
		return m.callAt(ctx, request, block, false)
	}
	return nil, errors.New("not implemented")
}

// CallAtElsewhere calls the function set with WithCallAtFunc, with
// elsewhere true; without one it returns transaction.ErrNoOtherEndpoint.
func (m *transactionServiceMock) CallAtElsewhere(ctx context.Context, request *transaction.TxRequest, block uint64) (result []byte, err error) {
	if m.callAt != nil {
		return m.callAt(ctx, request, block, true)
	}
	return nil, transaction.ErrNoOtherEndpoint
}

func (m *transactionServiceMock) PendingTransactions() ([]common.Hash, error) {
	if m.pendingTransactions != nil {
		return m.pendingTransactions()
	}
	return nil, errors.New("not implemented")
}

func (m *transactionServiceMock) ResendTransaction(ctx context.Context, txHash common.Hash) (*transaction.ResendResult, error) {
	if m.resendTransaction != nil {
		return m.resendTransaction(ctx, txHash)
	}
	return nil, errors.New("not implemented")
}

func (m *transactionServiceMock) PendingState(txHash common.Hash) (transaction.PendingState, error) {
	if m.pendingState != nil {
		return m.pendingState(txHash)
	}
	return transaction.PendingState{}, nil
}

// BlockedNonce reports no blocked nonce unless WithBlockedNonceFunc sets one.
func (m *transactionServiceMock) BlockedNonce() (uint64, string, bool) {
	if m.blockedNonce != nil {
		return m.blockedNonce()
	}
	return 0, "", false
}

func (m *transactionServiceMock) BlockedBefore(nonce uint64) []transaction.BlockedTransaction {
	if m.blockedBefore != nil {
		return m.blockedBefore(nonce)
	}
	return nil
}

func (m *transactionServiceMock) SetLotteryContracts(...common.Address) {}

func (m *transactionServiceMock) IsLotteryTransaction(txHash common.Hash) bool {
	if m.isLottery != nil {
		return m.isLottery(txHash)
	}
	return true
}

func (m *transactionServiceMock) CancelForReveal(ctx context.Context, txHash common.Hash, round uint64) (common.Hash, error) {
	if m.cancelForReveal != nil {
		return m.cancelForReveal(ctx, txHash, round)
	}
	return common.Hash{}, errors.New("not implemented")
}

func (m *transactionServiceMock) CancelLateLottery(ctx context.Context, txHash common.Hash, round uint64, phase string) (common.Hash, error) {
	if m.cancelLateLottery != nil {
		return m.cancelLateLottery(ctx, txHash, round, phase)
	}
	return common.Hash{}, errors.New("not implemented")
}

func (m *transactionServiceMock) TransactionReceipt(ctx context.Context, txHash common.Hash) (*types.Receipt, error) {
	if m.transactionReceipt != nil {
		return m.transactionReceipt(ctx, txHash)
	}
	return nil, errors.New("not implemented")
}

func (m *transactionServiceMock) StoredTransaction(txHash common.Hash) (*transaction.StoredTransaction, error) {
	if m.storedTransaction != nil {
		return m.storedTransaction(txHash)
	}
	return nil, errors.New("not implemented")
}

func (m *transactionServiceMock) CancelTransaction(ctx context.Context, originalTxHash common.Hash) (common.Hash, error) {
	if m.cancelTransaction != nil {
		return m.cancelTransaction(ctx, originalTxHash)
	}
	return common.Hash{}, errors.New("not implemented")
}

func (m *transactionServiceMock) Close() error {
	return nil
}

// TransactionFee returns fee of transaction
func (m *transactionServiceMock) TransactionFee(ctx context.Context, txHash common.Hash) (*big.Int, error) {
	if m.transactionFee != nil {
		return m.transactionFee(ctx, txHash)
	}
	return big.NewInt(0), nil
}

func (m *transactionServiceMock) UnwrapABIError(_ context.Context, _ *transaction.TxRequest, err error, _ map[string]abi.Error) error {
	return err
}

// Option is the option passed to the mock Chequebook service
type Option interface {
	apply(*transactionServiceMock)
}

type optionFunc func(*transactionServiceMock)

func (f optionFunc) apply(r *transactionServiceMock) { f(r) }

func WithSendFunc(f func(context.Context, *transaction.TxRequest, int) (txHash common.Hash, err error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.send = f
	})
}

func WithWaitForReceiptFunc(f func(ctx context.Context, txHash common.Hash) (receipt *types.Receipt, err error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.waitForReceipt = f
	})
}

func WithWatchSentTransactionFunc(f func(txHash common.Hash) (chan types.Receipt, chan error, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.watchSentTransaction = f
	})
}

func WithCallFunc(f func(ctx context.Context, request *transaction.TxRequest) (result []byte, err error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.call = f
	})
}

// WithCallAtFunc sets what CallAt (elsewhere false) and CallAtElsewhere
// (elsewhere true) answer.
func WithCallAtFunc(f func(ctx context.Context, request *transaction.TxRequest, block uint64, elsewhere bool) (result []byte, err error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.callAt = f
	})
}

func WithStoredTransactionFunc(f func(txHash common.Hash) (*transaction.StoredTransaction, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.storedTransaction = f
	})
}

func WithPendingTransactionsFunc(f func() ([]common.Hash, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.pendingTransactions = f
	})
}

func WithResendTransactionFunc(f func(ctx context.Context, txHash common.Hash) (*transaction.ResendResult, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.resendTransaction = f
	})
}

func WithPendingStateFunc(f func(txHash common.Hash) (transaction.PendingState, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.pendingState = f
	})
}

func WithBlockedNonceFunc(f func() (uint64, string, bool)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.blockedNonce = f
	})
}

func WithBlockedBeforeFunc(f func(nonce uint64) []transaction.BlockedTransaction) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.blockedBefore = f
	})
}

func WithIsLotteryTransactionFunc(f func(txHash common.Hash) bool) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.isLottery = f
	})
}

func WithCancelForRevealFunc(f func(ctx context.Context, txHash common.Hash, round uint64) (common.Hash, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.cancelForReveal = f
	})
}

func WithCancelLateLotteryFunc(f func(ctx context.Context, txHash common.Hash, round uint64, phase string) (common.Hash, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.cancelLateLottery = f
	})
}

func WithTransactionReceiptFunc(f func(ctx context.Context, txHash common.Hash) (*types.Receipt, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.transactionReceipt = f
	})
}

func WithCancelTransactionFunc(f func(ctx context.Context, originalTxHash common.Hash) (common.Hash, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.cancelTransaction = f
	})
}

func WithTransactionFeeFunc(f func(ctx context.Context, txHash common.Hash) (*big.Int, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.transactionFee = f
	})
}

func WithSendWithHookFunc(f func(ctx context.Context, request *transaction.TxRequest, boost int, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.sendWithHook = f
	})
}

func WithRebroadcastTransactionFunc(f func(ctx context.Context, txHash common.Hash) error) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.rebroadcast = f
	})
}

func WithReplaceTransactionFunc(f func(ctx context.Context, txHash common.Hash, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.replace = f
	})
}

func WithTransactionStatusFunc(f func(ctx context.Context, txHash common.Hash) (transaction.TxState, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.transactionStatus = f
	})
}

func WithRaiseTipFromHistoryFunc(f func(ctx context.Context, tip *big.Int) *big.Int) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.raiseTipFromHistory = f
	})
}

func WithIncludedTipFunc(f func(ctx context.Context) (*big.Int, error)) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.includedTip = f
	})
}

func New(opts ...Option) transaction.Service {
	mock := new(transactionServiceMock)
	for _, o := range opts {
		o.apply(mock)
	}
	return mock
}

type Call struct {
	abi    *abi.ABI
	to     common.Address
	result []byte
	method string
	params []any
}

func ABICall(abi *abi.ABI, to common.Address, result []byte, method string, params ...any) Call {
	return Call{
		to:     to,
		abi:    abi,
		result: result,
		method: method,
		params: params,
	}
}

func WithABICallSequence(calls ...Call) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.call = func(ctx context.Context, request *transaction.TxRequest) ([]byte, error) {
			if len(calls) == 0 {
				return nil, errors.New("unexpected call")
			}

			call := calls[0]

			data, err := call.abi.Pack(call.method, call.params...)
			if err != nil {
				return nil, err
			}

			if !bytes.Equal(data, request.Data) {
				return nil, fmt.Errorf("wrong data. wanted %x, got %x", data, request.Data)
			}

			if request.To == nil {
				return nil, errors.New("call with no recipient")
			}
			if *request.To != call.to {
				return nil, fmt.Errorf("wrong recipient. wanted %x, got %x", call.to, *request.To)
			}

			calls = calls[1:]

			return call.result, nil
		}
	})
}

func WithABICall(abi *abi.ABI, to common.Address, result []byte, method string, params ...any) Option {
	return WithABICallSequence(ABICall(abi, to, result, method, params...))
}

func WithABISend(abi *abi.ABI, txHash common.Hash, expectedAddress common.Address, expectedValue *big.Int, method string, params ...any) Option {
	return optionFunc(func(s *transactionServiceMock) {
		s.send = func(ctx context.Context, request *transaction.TxRequest, boost int) (common.Hash, error) {
			data, err := abi.Pack(method, params...)
			if err != nil {
				return common.Hash{}, err
			}

			if !bytes.Equal(data, request.Data) {
				return common.Hash{}, fmt.Errorf("wrong data. wanted %x, got %x", data, request.Data)
			}

			if request.To != nil && *request.To != expectedAddress {
				return common.Hash{}, fmt.Errorf("sending to wrong contract. wanted %x, got %x", expectedAddress, request.To)
			}
			if request.Value.Cmp(expectedValue) != 0 {
				return common.Hash{}, fmt.Errorf("sending with wrong value. wanted %d, got %d", expectedValue, request.Value)
			}

			return txHash, nil
		}
	})
}
