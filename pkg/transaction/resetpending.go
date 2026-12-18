// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import "errors"

// ErrDroppedAtReset is returned for a stored transaction that
// transaction-reset-nonce-floor marked as never to be sent, replaced or
// cancelled again (#985). Nothing is signed, stored or sent.
var ErrDroppedAtReset = errors.New("transaction: removed by transaction-reset-nonce-floor")

// CancelReasonReset is the CancelReason of the zero-value transfer that
// replaces, in the pools, a pending transaction removed by
// transaction-reset-nonce-floor (#985).
const CancelReasonReset = "reset"

// resetTransfersKey holds the nonce, fee cap and tip of each replacement
// transfer sent by transaction-reset-nonce-floor whose nonce the chain has
// not passed yet (#985).
const resetTransfersKey = "transaction_reset_transfers"
