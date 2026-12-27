// Copyright 2021 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.
package chequebook

import "time"

var (
	LastIssuedChequeKey        = lastIssuedChequeKey
	LastReceivedChequeKey      = lastReceivedChequeKey
	CashoutActionKey           = cashoutActionKey
	SetCoveringBalanceCachedAt = func(s Service, at time.Time) {
		svc := s.(*service)
		svc.lock.Lock()
		defer svc.lock.Unlock()
		svc.coveringBalanceAt = at
	}
	PendingWithdrawals = func(s Service) int {
		svc := s.(*service)
		svc.lock.Lock()
		defer svc.lock.Unlock()
		return len(svc.pendingWithdrawals)
	}
	SetWithdrawalReceiptHold = func(s Service, d time.Duration) {
		s.(*service).withdrawalReceiptHold = d
	}
	SetCoveringBalanceReadTimeout = func(s Service, d time.Duration) {
		s.(*service).coveringBalanceReadTimeout = d
	}
	IssuerKey = issuerKey

	ChequeLiquidityValidity = chequeLiquidityValidity
)

// SetChequeStoreTimeNow sets the clock a cheque store reads, so that a test can
// move past the period for which liquidity values are reused.
func SetChequeStoreTimeNow(c ChequeStore, now func() time.Time) {
	c.(*chequeStore).timeNow = now
}
