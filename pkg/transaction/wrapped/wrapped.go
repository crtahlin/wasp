// Copyright 2021 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package wrapped

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/transaction/backend"
	"github.com/ethersphere/bee/v2/pkg/transaction/wrapped/cache"
)

const maxAverageBlockTime = 30 * time.Second

// minMeasureSpan is the shortest span of header timestamps a block time is
// measured over. Header timestamps are whole seconds, so on a chain with
// sub-second blocks two headers whose timestamps are 1 s apart can be
// anywhere from just over 0 s to just under 2 s apart; measuring over at
// least 2 s makes that rounding a smaller share of the span
// (spec docs/experiments/chain-profile/spec.md, section 4, #902).
const minMeasureSpan = 2 * time.Second

// measureMarks is how many recent headers are kept to find a span of at
// least minMeasureSpan.
const measureMarks = 32

// measureSpan is how far back the block time that AverageBlockTime reports
// is measured: from the newest header at least this much older than the
// newest one. One missed slot then moves it by about 2 % on a 5 s chain,
// not by the 11 % of one window of 10 blocks (spec
// docs/experiments/block-time-smoothing/spec.md, section 4, #556).
const measureSpan = 300 * time.Second

// maxSpanMarks caps the headers kept for measureSpan: 300 s at one header
// read per second takes 300 of them.
const maxSpanMarks = 1024

// headerMark is a header's number and timestamp.
type headerMark struct {
	number    uint64
	timestamp time.Time
}

var _ transaction.Backend = (*wrappedBackend)(nil)

// DefaultFeeHistoryBlockCount is the default eth_feeHistory block window.
const DefaultFeeHistoryBlockCount = 100

// MaxFeeHistoryBlockCount is the largest eth_feeHistory window Bee requests.
// Geth and Nethermind reject counts above 1024, and that rejection makes every
// fee-priority price fall back, so a higher configuration value is clamped here.
const MaxFeeHistoryBlockCount = 1000

var feeHistoryRewardPercentiles = []float64{10, 50, 90}

type blockNumberAnchor struct {
	number           uint64
	timestamp        time.Time
	averageBlockTime time.Duration
}

type wrappedBackend struct {
	backend           backend.Geth
	metrics           metrics
	minimumGasTipCap  int64
	blockTime         time.Duration
	blockSyncInterval uint64
	blockNumberCache  *cache.SingleFlightCache[blockNumberAnchor]
	// observed is the last block time measured over measureSpan, the span
	// value, in nanoseconds, or 0 before the first measurement.
	observed atomic.Int64
	// window is the last block time measured between two header reads,
	// the window value, in nanoseconds, or 0 before the first measurement.
	window atomic.Int64

	// marks are the recent fresh headers, oldest first, for a measurement
	// over a span of at least minMeasureSpan.
	marksMu sync.Mutex
	marks   []headerMark
	// spanMarks are the fresh headers of about the last measureSpan,
	// oldest first, for the span value. Guarded by marksMu.
	spanMarks        []headerMark
	feeHistoryBlocks uint64
}

func NewBackend(
	backend backend.Geth,
	minimumGasTipCap uint64,
	blockTime time.Duration,
	blockSyncInterval uint64,
	feeHistoryBlockCount uint64,
) transaction.Backend {
	if blockSyncInterval == 0 {
		blockSyncInterval = 1
	}
	// Zero means unset, the same way a zero block sync interval means the default.
	if feeHistoryBlockCount == 0 {
		feeHistoryBlockCount = DefaultFeeHistoryBlockCount
	}
	if feeHistoryBlockCount > MaxFeeHistoryBlockCount {
		feeHistoryBlockCount = MaxFeeHistoryBlockCount
	}

	return &wrappedBackend{
		backend:           backend,
		minimumGasTipCap:  int64(minimumGasTipCap),
		blockTime:         blockTime,
		metrics:           newMetrics(),
		blockSyncInterval: blockSyncInterval,
		blockNumberCache:  cache.NewSingleFlightCache[blockNumberAnchor]("block_number"),
		feeHistoryBlocks:  feeHistoryBlockCount,
	}
}

func (b *wrappedBackend) TransactionReceipt(ctx context.Context, txHash common.Hash) (*types.Receipt, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.TransactionReceiptCalls.Inc()
	receipt, err := b.backend.TransactionReceipt(ctx, txHash)
	if err != nil {
		if !errors.Is(err, ethereum.NotFound) {
			b.metrics.TotalRPCErrors.Inc()
		}
		return nil, err
	}
	return receipt, nil
}

func (b *wrappedBackend) TransactionByHash(ctx context.Context, hash common.Hash) (*types.Transaction, bool, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.TransactionCalls.Inc()
	tx, isPending, err := b.backend.TransactionByHash(ctx, hash)
	if err != nil {
		if !errors.Is(err, ethereum.NotFound) {
			b.metrics.TotalRPCErrors.Inc()
		}
		return nil, false, err
	}
	return tx, isPending, err
}

func (b *wrappedBackend) BlockNumber(ctx context.Context) (uint64, error) {
	canReuseBlockAnchorFn := func(anchor blockNumberAnchor) bool {
		_, elapsedBlocks := b.estimatedBlockNumberWithElapsed(anchor, time.Now().UTC())
		return elapsedBlocks < b.blockSyncInterval
	}

	loadFreshBlockFn := func(prev blockNumberAnchor) (blockNumberAnchor, error) {
		b.metrics.TotalRPCCalls.Inc()
		b.metrics.BlockHeaderAsBlockNumberCalls.Inc()

		header, err := b.backend.HeaderByNumber(ctx, nil)
		if err != nil {
			b.metrics.TotalRPCErrors.Inc()
			return blockNumberAnchor{}, err
		}
		if header == nil || header.Number == nil {
			b.metrics.TotalRPCErrors.Inc()
			return blockNumberAnchor{}, errors.New("latest block header unavailable")
		}

		newNumber := header.Number.Uint64()
		newTime := time.Unix(int64(header.Time), 0).UTC()
		averageBlockTime, measured, stalled := b.measureWindow(prev, newNumber, newTime)
		b.addMark(headerMark{number: newNumber, timestamp: newTime})
		b.metrics.AverageBlockTimeSeconds.Set(averageBlockTime.Seconds())
		if measured {
			b.window.Store(int64(averageBlockTime))
		}
		// the span restarts after a stall, and after a step back: a lower
		// number than the last header's
		b.addSpanMark(headerMark{number: newNumber, timestamp: newTime}, measured, stalled || newNumber < prev.number)

		return blockNumberAnchor{
			number:           newNumber,
			timestamp:        newTime,
			averageBlockTime: averageBlockTime,
		}, nil
	}

	anchor, err := b.blockNumberCache.PeekOrLoad(
		ctx,
		canReuseBlockAnchorFn,
		loadFreshBlockFn,
	)
	if err != nil {
		return 0, err
	}
	return b.estimatedBlockNumber(anchor, time.Now().UTC()), nil
}

func (b *wrappedBackend) estimatedBlockNumber(anchor blockNumberAnchor, now time.Time) uint64 {
	currentBlock, _ := b.estimatedBlockNumberWithElapsed(anchor, now)
	return currentBlock
}

func (b *wrappedBackend) estimatedBlockNumberWithElapsed(anchor blockNumberAnchor, now time.Time) (uint64, uint64) {
	if now.Before(anchor.timestamp) {
		return anchor.number, 0
	}

	blockTime := anchor.averageBlockTime
	if blockTime == 0 {
		blockTime = b.blockTime
	}

	elapsedBlocks := uint64(now.Sub(anchor.timestamp) / blockTime)
	return anchor.number + elapsedBlocks, elapsedBlocks
}

// computeAverageBlockTime returns the observed block time between prev and the
// freshly loaded header, and whether it was measured. Falls back to the
// configured block time, reported as not measured, when prev is unset, the
// block number did not increase, or the header timestamp did not strictly
// increase. When the two timestamps differ by less than minMeasureSpan, it
// measures from the newest earlier header whose timestamp differs by at
// least that, and falls back when there is none.
func (b *wrappedBackend) computeAverageBlockTime(prev blockNumberAnchor, newNumber uint64, newTime time.Time) (time.Duration, bool) {
	averageBlockTime, measured, _ := b.measureWindow(prev, newNumber, newTime)
	return averageBlockTime, measured
}

// measureWindow is computeAverageBlockTime that also reports a stall: a
// window above maxAverageBlockTime.
func (b *wrappedBackend) measureWindow(prev blockNumberAnchor, newNumber uint64, newTime time.Time) (averageBlockTime time.Duration, measured, stalled bool) {
	if prev.number == 0 || newNumber <= prev.number || !newTime.After(prev.timestamp) {
		return b.blockTime, false, false
	}

	base := headerMark{number: prev.number, timestamp: prev.timestamp}
	if newTime.Sub(prev.timestamp) < minMeasureSpan {
		var ok bool
		if base, ok = b.spanBase(newNumber, newTime); !ok {
			return b.blockTime, false, false
		}
	}

	elapsed := newTime.Sub(base.timestamp)
	blocks := newNumber - base.number

	averageBlockTime = elapsed / time.Duration(blocks)
	if averageBlockTime > maxAverageBlockTime {
		// A capped value comes from a stall, not from the chain's block
		// time, so it is not reported as a measurement: the last real one
		// stays in use (#540).
		return maxAverageBlockTime, false, true
	}

	return averageBlockTime, true, false
}

// addSpanMark updates the span value with a fresh header, in the order of
// section 2 of the spec: the span value is measured from the span marks
// as they were before the header, if the window was measured; the span
// marks are cleared on a stall or a step back (restart); the header is
// added unless the newest span mark has its number; old span marks are
// dropped.
func (b *wrappedBackend) addSpanMark(m headerMark, measured, restart bool) {
	b.marksMu.Lock()
	defer b.marksMu.Unlock()

	if measured {
		if span, ok := b.spanValue(m); ok {
			b.observed.Store(int64(span))
		}
	}
	if restart {
		b.spanMarks = b.spanMarks[:0]
	}
	if n := len(b.spanMarks); n > 0 && b.spanMarks[n-1].number == m.number {
		return
	}
	b.spanMarks = append(b.spanMarks, m)
	// keep exactly one span mark at or beyond measureSpan, as the base
	drop := 0
	for len(b.spanMarks)-drop >= 2 && m.timestamp.Sub(b.spanMarks[drop+1].timestamp) >= measureSpan {
		drop++
	}
	if over := len(b.spanMarks) - drop - maxSpanMarks; over > 0 {
		drop += over
	}
	if drop > 0 {
		b.spanMarks = append(b.spanMarks[:0], b.spanMarks[drop:]...)
	}
}

// spanValue measures the block time from the newest span mark below the
// new header's number that is at least measureSpan older, or else from
// the oldest one below it. Must be called with marksMu held.
func (b *wrappedBackend) spanValue(m headerMark) (time.Duration, bool) {
	var (
		base  headerMark
		found bool
	)
	for _, s := range b.spanMarks {
		if s.number >= m.number {
			continue
		}
		if !found || m.timestamp.Sub(s.timestamp) >= measureSpan {
			base, found = s, true
		}
	}
	if !found {
		return 0, false
	}
	elapsed := m.timestamp.Sub(base.timestamp)
	if elapsed < minMeasureSpan {
		return 0, false
	}
	span := elapsed / time.Duration(m.number-base.number)
	if span > maxAverageBlockTime {
		return 0, false
	}
	return span, true
}

// addMark keeps a fresh header for later measurements.
func (b *wrappedBackend) addMark(m headerMark) {
	b.marksMu.Lock()
	defer b.marksMu.Unlock()
	b.marks = append(b.marks, m)
	if len(b.marks) > measureMarks {
		b.marks = b.marks[len(b.marks)-measureMarks:]
	}
}

// spanBase returns the newest kept header below newNumber whose timestamp
// is at least minMeasureSpan before newTime.
func (b *wrappedBackend) spanBase(newNumber uint64, newTime time.Time) (headerMark, bool) {
	b.marksMu.Lock()
	defer b.marksMu.Unlock()
	for i := len(b.marks) - 1; i >= 0; i-- {
		m := b.marks[i]
		if m.number < newNumber && newTime.Sub(m.timestamp) >= minMeasureSpan {
			return m, true
		}
	}
	return headerMark{}, false
}

// AverageBlockTime returns the block time measured over about the last
// measureSpan of headers, or 0 before the first measurement. See
// transaction.BlockTimer.
func (b *wrappedBackend) AverageBlockTime() time.Duration {
	return time.Duration(b.observed.Load())
}

// WindowBlockTime returns the block time last measured between two header
// reads, the value the block-number estimate uses, or 0 before the first
// measurement. See transaction.WindowBlockTimer.
func (b *wrappedBackend) WindowBlockTime() time.Duration {
	return time.Duration(b.window.Load())
}

func (b *wrappedBackend) HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.BlockHeaderCalls.Inc()
	header, err := b.backend.HeaderByNumber(ctx, number)
	if err != nil {
		if !errors.Is(err, ethereum.NotFound) {
			b.metrics.TotalRPCErrors.Inc()
		}
		return nil, err
	}
	return header, nil
}

func (b *wrappedBackend) BalanceAt(ctx context.Context, address common.Address, block *big.Int) (*big.Int, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.BalanceCalls.Inc()
	balance, err := b.backend.BalanceAt(ctx, address, block)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return balance, nil
}

func (b *wrappedBackend) NonceAt(ctx context.Context, account common.Address, blockNumber *big.Int) (uint64, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.NonceAtCalls.Inc()
	nonce, err := b.backend.NonceAt(ctx, account, blockNumber)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return 0, err
	}
	return nonce, nil
}

func (b *wrappedBackend) CallContract(ctx context.Context, call ethereum.CallMsg, blockNumber *big.Int) ([]byte, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.CallContractCalls.Inc()
	result, err := b.backend.CallContract(ctx, call, blockNumber)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return result, nil
}

func (b *wrappedBackend) CodeAt(ctx context.Context, contract common.Address, blockNumber *big.Int) ([]byte, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.CodeAtCalls.Inc()
	code, err := b.backend.CodeAt(ctx, contract, blockNumber)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return code, nil
}

func (b *wrappedBackend) PendingNonceAt(ctx context.Context, account common.Address) (uint64, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.PendingNonceCalls.Inc()
	nonce, err := b.backend.PendingNonceAt(ctx, account)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return 0, err
	}
	return nonce, nil
}

func (b *wrappedBackend) SuggestGasTipCap(ctx context.Context) (*big.Int, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.SuggestGasTipCapCalls.Inc()
	gasTipCap, err := b.backend.SuggestGasTipCap(ctx)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return gasTipCap, nil
}

func (b *wrappedBackend) EstimateGas(ctx context.Context, msg ethereum.CallMsg) (uint64, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.EstimateGasCalls.Inc()
	gas, err := b.backend.EstimateGas(ctx, msg)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return 0, err
	}
	return gas, nil
}

func (b *wrappedBackend) FeeHistory(ctx context.Context, blockCount uint64, lastBlock *big.Int, rewardPercentiles []float64) (*ethereum.FeeHistory, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.FeeHistoryCalls.Inc()
	history, err := b.backend.FeeHistory(ctx, blockCount, lastBlock, rewardPercentiles)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return history, nil
}

func (b *wrappedBackend) SendTransaction(ctx context.Context, tx *types.Transaction) error {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.SendTransactionCalls.Inc()
	err := b.backend.SendTransaction(ctx, tx)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return err
	}
	return nil
}

func (b *wrappedBackend) FilterLogs(ctx context.Context, query ethereum.FilterQuery) ([]types.Log, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.FilterLogsCalls.Inc()
	logs, err := b.backend.FilterLogs(ctx, query)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return logs, nil
}

func (b *wrappedBackend) ChainID(ctx context.Context) (*big.Int, error) {
	b.metrics.TotalRPCCalls.Inc()
	b.metrics.ChainIDCalls.Inc()
	chainID, err := b.backend.ChainID(ctx)
	if err != nil {
		b.metrics.TotalRPCErrors.Inc()
		return nil, err
	}
	return chainID, nil
}

func (b *wrappedBackend) Close() {
	b.backend.Close()
}
