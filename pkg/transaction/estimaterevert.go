// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction

import (
	"errors"
	"strings"

	"github.com/ethereum/go-ethereum/rpc"
)

// ErrEstimateReverted denotes a transaction not sent because its gas
// estimate answered that the call reverts (TxRequest.NoSendOnEstimateRevert).
var ErrEstimateReverted = errors.New("gas estimate reverted")

// estimateRevertCode is the JSON-RPC error code of a reverted call.
const estimateRevertCode = 3

// IsEstimateRevert reports whether err is the chain's answer that the
// estimated call reverts: a JSON-RPC error with code 3, or with a message
// containing "execution reverted", found through any wrapping. A transport
// error, a timeout or any other error is not.
func IsEstimateRevert(err error) bool {
	var rpcErr rpc.Error
	if !errors.As(err, &rpcErr) {
		return false
	}
	return rpcErr.ErrorCode() == estimateRevertCode || strings.Contains(rpcErr.Error(), "execution reverted")
}
