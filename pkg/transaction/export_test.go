// Copyright 2021 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"context"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/prometheus/client_golang/prometheus"
)

var StoredTransactionKey = storedTransactionKey

var Bumped = bumped

var NewerThan = newerThan

var HistoryTip = historyTip

// NewServiceWithoutWatchdog builds a service whose watchdog does not run
// on its own; a test runs its checks with CheckPending.
func WithoutWatchdog() Option {
	return func(t *transactionService) { t.noWatchdog = true }
}

// WithClock replaces the service's clock, which dates stored transactions
// and ages them for the watchdog.
func WithClock(now func() time.Time) Option {
	return func(t *transactionService) { t.now = now }
}

// CheckPending runs one watchdog check.
func CheckPending(ctx context.Context, s Service) { s.(*transactionService).checkPending(ctx) }

// CheckInterval and OverdueAge report the watchdog's bounds.
func CheckInterval(s Service) time.Duration { return s.(*transactionService).checkInterval() }
func OverdueAge(s Service) time.Duration    { return s.(*transactionService).overdueAge() }

// ServiceMetrics returns the service's collectors.
func ServiceMetrics(s Service) []prometheus.Collector { return s.(*transactionService).Metrics() }

const (
	OverdueBlocks = overdueBlocks
	CheckBlocks   = checkBlocks
	MaxFeeRaise   = maxFeeRaise
)

// WatchdogMetricSet holds the service's watchdog metrics.
type WatchdogMetricSet struct {
	OldestPendingAge   prometheus.Gauge
	BlockedNonces      prometheus.Gauge
	PendingResent      *prometheus.CounterVec
	Replacements       *prometheus.CounterVec
	CancelledForReveal prometheus.Counter
}

// WatchdogMetrics returns the service's watchdog metrics.
func WatchdogMetrics(s Service) WatchdogMetricSet {
	m := s.(*transactionService).metrics
	return WatchdogMetricSet{m.OldestPendingAge, m.BlockedNonces, m.PendingResent, m.Replacements, m.CancelledForReveal}
}

// StoredTransactionPrefix is the state store prefix of stored transactions.
const StoredTransactionPrefix = storedTransactionPrefix

var PendingTransactionKey = pendingTransactionKey

// NonceFloorKey is the state store key of the nonce floor (#934).
const NonceFloorKey = nonceFloorKey

// NonceFloorWarnRepeat is how often the below-floor warning repeats.
const NonceFloorWarnRepeat = nonceFloorWarnRepeat

// RaiseFloor raises the service's nonce floor.
func RaiseFloor(s Service, next uint64) error { return s.(*transactionService).raiseFloor(next) }

// SettleLikeWatchdog removes a pending entry as the watchdog's settled
// branch does: the floor is raised above its nonce, then the entry goes.
func SettleLikeWatchdog(s Service, txHash common.Hash) error {
	t := s.(*transactionService)
	stored, err := t.StoredTransaction(txHash)
	if err != nil {
		return err
	}
	if err := t.raiseFloor(stored.Nonce + 1); err != nil {
		return err
	}
	return t.deletePending(txHash)
}

// NonceBelowFloorMetric is the service's below-floor counter.
func NonceBelowFloorMetric(s Service) prometheus.Counter {
	return s.(*transactionService).metrics.NonceBelowFloor
}

// ResetTransfersKey is the state store key of the remembered reset
// transfers (#985).
const ResetTransfersKey = resetTransfersKey

// WaitingNonces is the number of nonces the watchdog records as waiting
// above transaction-max-fee-cap (#936).
func WaitingNonces(s Service) int {
	w := &s.(*transactionService).watchdog
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.waiting)
}
