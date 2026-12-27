// Copyright 2022 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/sctx"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/transaction"
)

const (
	loggerName      = "redistributionContract"
	BoostTipPercent = 50
	// RevealBaseFeeMultiple is the fee cap of a commit, reveal or claim in
	// multiples of the latest base fee (plus the tip), against twice for
	// other transactions: a lottery transaction that is not included in
	// its phase loses the round or freezes the stake, and a cap of four
	// times stays above a base fee rising through about 11 full blocks.
	// The fee paid is unchanged (#793, #796).
	RevealBaseFeeMultiple = 4
)

type Contract interface {
	ReserveSalt(context.Context) ([]byte, error)
	IsPlaying(context.Context, uint8) (bool, error)
	IsWinner(context.Context) (bool, error)
	// Claim, Commit and Reveal call beforeBroadcast (if not nil) with the
	// signed hash after the transaction is stored and before it is sent;
	// see transaction.Service.SendWithHook.
	Claim(ctx context.Context, proofs ChunkInclusionProofs, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)
	Commit(ctx context.Context, obfusHash []byte, round uint64, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)
	Reveal(ctx context.Context, storageDepth uint8, reserveCommitmentHash []byte, randomNonce []byte, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error)
	// CurrentRound returns the round the contract is in. The node computes
	// the round itself from its compiled-in round length; this lets it check
	// that the two agree before committing (#540).
	CurrentRound(context.Context) (uint64, error)
	// RoundAnchorAt is currentRoundAnchor() at an explicit block, on the
	// endpoint in use (#933).
	RoundAnchorAt(ctx context.Context, block uint64) ([]byte, error)
	// RoundAnchorAtElsewhere is RoundAnchorAt on an endpoint other than
	// the one in use, which stays in use; transaction.ErrNoOtherEndpoint
	// when there is none (#933).
	RoundAnchorAtElsewhere(ctx context.Context, block uint64) ([]byte, error)
	// EstimateCommit simulates commit(0x00..00, round) from the node's
	// address at the latest block and returns the simulation's error, nil
	// when it passes. No transaction is sent. An AlreadyCommitted() revert
	// (EstimateRevert) means the node's overlay has a commit in the round
	// (#933).
	EstimateCommit(ctx context.Context, round uint64) error
}

type contract struct {
	overlay                   swarm.Address
	owner                     common.Address
	logger                    log.Logger
	txService                 transaction.Service
	incentivesContractAddress common.Address
	incentivesContractABI     abi.ABI
	gasLimit                  uint64
}

func New(
	overlay swarm.Address,
	owner common.Address,
	logger log.Logger,
	txService transaction.Service,
	incentivesContractAddress common.Address,
	incentivesContractABI abi.ABI,
	gasLimit uint64,
) Contract {
	return &contract{
		overlay:                   overlay,
		owner:                     owner,
		logger:                    logger.WithName(loggerName).Register(),
		txService:                 txService,
		incentivesContractAddress: incentivesContractAddress,
		incentivesContractABI:     incentivesContractABI,
		gasLimit:                  gasLimit,
	}
}

// IsPlaying checks if the overlay is participating in the upcoming round.
func (c *contract) IsPlaying(ctx context.Context, depth uint8) (bool, error) {
	callData, err := c.incentivesContractABI.Pack("isParticipatingInUpcomingRound", c.owner, depth)
	if err != nil {
		return false, err
	}

	result, err := c.callTx(ctx, callData)
	if err != nil {
		return false, fmt.Errorf("IsPlaying: owner %v depth %d: %s%w", c.owner, depth, c.revertName(err), err)
	}

	results, err := c.incentivesContractABI.Unpack("isParticipatingInUpcomingRound", result)
	if err != nil {
		return false, fmt.Errorf("IsPlaying: results %v: %w", results, err)
	}

	return results[0].(bool), nil
}

// IsWinner checks if the overlay is winner by sending a transaction to blockchain.
func (c *contract) IsWinner(ctx context.Context) (isWinner bool, err error) {
	callData, err := c.incentivesContractABI.Pack("isWinner", common.BytesToHash(c.overlay.Bytes()))
	if err != nil {
		return false, err
	}

	result, err := c.callTx(ctx, callData)
	if err != nil {
		return false, fmt.Errorf("IsWinner: overlay %v : %s%w", common.BytesToHash(c.overlay.Bytes()), c.revertName(err), err)
	}

	results, err := c.incentivesContractABI.Unpack("isWinner", result)
	if err != nil {
		return false, fmt.Errorf("IsWinner: results %v : %w", results, err)
	}
	return results[0].(bool), nil
}

// CurrentRound returns the contract's current round.
func (c *contract) CurrentRound(ctx context.Context) (uint64, error) {
	callData, err := c.incentivesContractABI.Pack("currentRound")
	if err != nil {
		return 0, err
	}

	result, err := c.callTx(ctx, callData)
	if err != nil {
		return 0, fmt.Errorf("CurrentRound: %w", err)
	}

	results, err := c.incentivesContractABI.Unpack("currentRound", result)
	if err != nil {
		return 0, fmt.Errorf("CurrentRound: results %v : %w", results, err)
	}
	round, ok := results[0].(uint64)
	if !ok {
		return 0, fmt.Errorf("CurrentRound: unexpected result type %T", results[0])
	}
	return round, nil
}

// Claim sends a transaction to blockchain if a win is claimed.
func (c *contract) Claim(ctx context.Context, proofs ChunkInclusionProofs, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error) {
	callData, err := c.incentivesContractABI.Pack("claim", proofs.A, proofs.B, proofs.C)
	if err != nil {
		return common.Hash{}, err
	}
	request := &transaction.TxRequest{
		To:                   &c.incentivesContractAddress,
		Data:                 callData,
		GasPrice:             sctx.GetGasPrice(ctx),
		GasLimit:             max(sctx.GetGasLimit(ctx), c.gasLimit),
		MinEstimatedGasLimit: 800_000,
		Value:                big.NewInt(0),
		Description:          "claim win transaction",
	}
	lotteryPricing(ctx, request)
	txHash, err := c.sendAndWait(ctx, request, BoostTipPercent, waitOnAmbiguous, beforeBroadcast)
	if err != nil {
		return txHash, fmt.Errorf("claim: %w", err)
	}

	return txHash, nil
}

// Commit submits the obfusHash hash by sending a transaction to the blockchain.
func (c *contract) Commit(ctx context.Context, obfusHash []byte, round uint64, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error) {
	callData, err := c.incentivesContractABI.Pack("commit", common.BytesToHash(obfusHash), round)
	if err != nil {
		return common.Hash{}, err
	}
	request := &transaction.TxRequest{
		To:                   &c.incentivesContractAddress,
		Data:                 callData,
		GasPrice:             sctx.GetGasPrice(ctx),
		GasLimit:             max(sctx.GetGasLimit(ctx), c.gasLimit),
		MinEstimatedGasLimit: 800_000,
		Value:                big.NewInt(0),
		Description:          "commit transaction",
	}
	lotteryPricing(ctx, request)
	txHash, err := c.sendAndWait(ctx, request, BoostTipPercent, waitOnAmbiguous, beforeBroadcast)
	if err != nil {
		return txHash, fmt.Errorf("commit: obfusHash %v: %w", common.BytesToHash(obfusHash), err)
	}

	return txHash, nil
}

// Reveal submits the storageDepth, reserveCommitmentHash and RandomNonce in a transaction to blockchain.
func (c *contract) Reveal(ctx context.Context, storageDepth uint8, reserveCommitmentHash []byte, RandomNonce []byte, beforeBroadcast transaction.BeforeBroadcastFunc) (common.Hash, error) {
	callData, err := c.incentivesContractABI.Pack("reveal", storageDepth, common.BytesToHash(reserveCommitmentHash), common.BytesToHash(RandomNonce))
	if err != nil {
		return common.Hash{}, err
	}
	request := &transaction.TxRequest{
		To:                   &c.incentivesContractAddress,
		Data:                 callData,
		GasPrice:             sctx.GetGasPrice(ctx),
		GasLimit:             max(sctx.GetGasLimit(ctx), c.gasLimit),
		MinEstimatedGasLimit: 800_000,
		Value:                big.NewInt(0),
		Description:          "reveal transaction",
	}
	lotteryPricing(ctx, request)
	txHash, err := c.sendAndWait(ctx, request, BoostTipPercent, failOnAmbiguous, beforeBroadcast)
	if err != nil {
		return txHash, fmt.Errorf("reveal: storageDepth %d reserveCommitmentHash %v RandomNonce %v: %w", storageDepth, common.BytesToHash(reserveCommitmentHash), common.BytesToHash(RandomNonce), err)
	}

	return txHash, nil
}

// lotteryPricing sets how a commit, reveal or claim is priced and replaced:
// the tip from what recent blocks included (#796, #846), a fee cap of
// RevealBaseFeeMultiple times the base fee (#793), and replacements left to
// the sender, which replaces each of them within its phase; the transaction
// watchdog sends them again but never replaces them. A transaction whose
// gas estimate reverts is not sent (#851), unless ctx carries
// WithEstimateRevertFallback.
func lotteryPricing(ctx context.Context, request *transaction.TxRequest) {
	request.TipFromHistory = true
	request.MinBaseFeeMultiple = RevealBaseFeeMultiple
	request.SelfReplacing = true
	request.NoSendOnEstimateRevert = !EstimateRevertFallback(ctx)
	request.MinTipCap = MinTip(ctx)
}

// ReserveSalt provides the current round anchor by transacting on the blockchain.
func (c *contract) ReserveSalt(ctx context.Context) ([]byte, error) {
	callData, err := c.incentivesContractABI.Pack("currentRoundAnchor")
	if err != nil {
		return nil, err
	}

	result, err := c.callTx(ctx, callData)
	if err != nil {
		return nil, err
	}

	results, err := c.incentivesContractABI.Unpack("currentRoundAnchor", result)
	if err != nil {
		return nil, err
	}
	salt := results[0].([32]byte)
	return salt[:], nil
}

// RoundAnchorAt implements Contract.
func (c *contract) RoundAnchorAt(ctx context.Context, block uint64) ([]byte, error) {
	return c.roundAnchorAt(ctx, block, false)
}

// RoundAnchorAtElsewhere implements Contract.
func (c *contract) RoundAnchorAtElsewhere(ctx context.Context, block uint64) ([]byte, error) {
	return c.roundAnchorAt(ctx, block, true)
}

// roundAnchorAt is the ReserveSalt call made at an explicit block.
func (c *contract) roundAnchorAt(ctx context.Context, block uint64, elsewhere bool) ([]byte, error) {
	callData, err := c.incentivesContractABI.Pack("currentRoundAnchor")
	if err != nil {
		return nil, err
	}
	req := &transaction.TxRequest{To: &c.incentivesContractAddress, Data: callData}
	var result []byte
	if elsewhere {
		result, err = c.txService.CallAtElsewhere(ctx, req, block)
	} else {
		result, err = c.txService.CallAt(ctx, req, block)
	}
	if err != nil {
		return nil, fmt.Errorf("currentRoundAnchor() at block %d: %w", block, err)
	}
	results, err := c.incentivesContractABI.Unpack("currentRoundAnchor", result)
	if err != nil {
		return nil, fmt.Errorf("currentRoundAnchor() at block %d: %w", block, err)
	}
	salt, ok := results[0].([32]byte)
	if !ok {
		return nil, fmt.Errorf("currentRoundAnchor() at block %d: unexpected result type %T", block, results[0])
	}
	return salt[:], nil
}

// EstimateCommit implements Contract. The simulation is an eth_call from
// the node's address: it runs commit() exactly as a gas estimate does and
// answers with the same revert data, which EstimateRevert classifies.
func (c *contract) EstimateCommit(ctx context.Context, round uint64) error {
	callData, err := c.incentivesContractABI.Pack("commit", common.Hash{}, round)
	if err != nil {
		return err
	}
	if _, err := c.callTx(ctx, callData); err != nil {
		return fmt.Errorf("commit estimate: round %d: %s%w", round, c.revertName(err), err)
	}
	return nil
}

// SendError marks, in the error of a commit or claim whose send returned
// an error after the transaction was stored, the send's own error, so
// that the caller can tell it from the receipt wait's (#847). Its text is
// the text of Err.
type SendError struct {
	Err error
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// ambiguousSend says what sendAndWait does when the send itself returned an
// error after the transaction was stored, so that it may still reach the
// network (#772).
type ambiguousSend bool

const (
	// waitOnAmbiguous waits for the receipt, as for a successful send. The
	// transaction service re-broadcasts the stored transaction meanwhile, so
	// a claim or commit whose first send failed can still be mined in its
	// phase.
	waitOnAmbiguous ambiguousSend = true
	// failOnAmbiguous returns the send error at once. The revealer uses it:
	// it checks its reveal every block and replaces it with raised fees,
	// which a wait here would hold up until the claim phase.
	failOnAmbiguous ambiguousSend = false
)

func (c *contract) sendAndWait(ctx context.Context, request *transaction.TxRequest, boostPercent int, onAmbiguous ambiguousSend, beforeBroadcast transaction.BeforeBroadcastFunc) (txHash common.Hash, err error) {
	defer func() {
		err = c.txService.UnwrapABIError(
			ctx,
			request,
			err,
			c.incentivesContractABI.Errors,
		)
	}()

	txHash, err = c.txService.SendWithHook(ctx, request, boostPercent, beforeBroadcast)
	if err != nil {
		if onAmbiguous == failOnAmbiguous || errors.Is(err, transaction.ErrNotBroadcast) || txHash == (common.Hash{}) {
			return txHash, err
		}
		c.logger.Warning("sending the transaction returned an error; waiting for it to be mined", "description", request.Description, "tx", txHash, "error", err)
		sendErr := err
		receipt, err := c.txService.WaitForReceipt(ctx, txHash)
		if err != nil {
			return txHash, errors.Join(&SendError{Err: sendErr}, err)
		}
		if receipt.Status == 0 {
			return txHash, transaction.ErrTransactionReverted
		}
		return txHash, nil
	}
	receipt, err := c.txService.WaitForReceipt(ctx, txHash)
	if err != nil {
		return txHash, err
	}

	if receipt.Status == 0 {
		return txHash, transaction.ErrTransactionReverted
	}
	return txHash, nil
}

// revertName returns "Name() 0x<selector>: " when err carries revert data
// whose selector is one of the Redistribution contract's errors, so that a
// log line names the error instead of showing only the selector (#855). It
// returns "" for any other error.
func (c *contract) revertName(err error) string {
	data, ok := revertData(err)
	if !ok || len(data) < 4 {
		return ""
	}
	var id [4]byte
	copy(id[:], data[:4])
	abiErr, lookupErr := c.incentivesContractABI.ErrorByID(id)
	if lookupErr != nil {
		return ""
	}
	return fmt.Sprintf("%s 0x%x: ", abiErr.Sig, id)
}

// callTx simulates a transaction based on tx request.
func (c *contract) callTx(ctx context.Context, callData []byte) ([]byte, error) {
	result, err := c.txService.Call(ctx, &transaction.TxRequest{
		To:   &c.incentivesContractAddress,
		Data: callData,
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
