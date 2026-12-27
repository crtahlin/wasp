// Copyright 2022 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/bigint"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	"github.com/gorilla/mux"
)

func (s *Service) stakingAccessHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.stakingSem.TryAcquire(1) {
			s.logger.Debug("staking access: simultaneous on-chain operations not supported")
			s.logger.Error(nil, "staking access: simultaneous on-chain operations not supported")
			jsonhttp.TooManyRequests(w, "simultaneous on-chain operations not supported")
			return
		}
		defer s.stakingSem.Release(1)

		h.ServeHTTP(w, r)
	})
}

type getStakeResponse struct {
	StakedAmount   *bigint.BigInt `json:"stakedAmount"`
	MinimumDeposit *bigint.BigInt `json:"minimumDeposit"`
	// Versions lists the stake in every listed staking version, read
	// only; present only with more than one version (#1025).
	Versions []stakeVersionResponse `json:"versions,omitempty"`
}

type stakeVersionResponse struct {
	Version      int            `json:"version"`
	Address      string         `json:"address"`
	StakedAmount *bigint.BigInt `json:"stakedAmount,omitempty"`
	Error        string         `json:"error,omitempty"`
}

type getWithdrawableResponse struct {
	WithdrawableAmount *bigint.BigInt `json:"withdrawableAmount"`
}
type stakeTransactionReponse struct {
	TxHash string `json:"txHash"`
	// Version and StakingAddress name the staking version a deposit went
	// to; set only with more than one version (#1025).
	Version        *int   `json:"version,omitempty"`
	StakingAddress string `json:"stakingAddress,omitempty"`
}

// stakingVersionQuery is the optional query parameter that names a staking
// version by its index in the staking list (#1025).
const stakingVersionQuery = "version"

// stakingVersionParam parses the optional version parameter: nil when it is
// not given, false when it is not a version index.
func stakingVersionParam(r *http.Request) (*int, bool) {
	q := r.URL.Query()
	if !q.Has(stakingVersionQuery) {
		return nil, true
	}
	n, err := strconv.Atoi(q.Get(stakingVersionQuery))
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}

// stakingTarget selects the staking version of a request with pick and
// writes the response when it is refused, with fallback as the message of
// an unexpected error. It reports whether the request goes on.
func (s *Service) stakingTarget(w http.ResponseWriter, r *http.Request, logger log.Logger, fallback string, pick func(context.Context, *int) (staking.Target, error)) (staking.Target, bool) {
	version, ok := stakingVersionParam(r)
	if !ok {
		jsonhttp.BadRequest(w, "query parameter version must be a staking version index")
		return staking.Target{}, false
	}
	t, err := pick(r.Context(), version)
	if err == nil {
		return t, true
	}
	writeStakingTargetError(w, logger, fallback, err)
	return staking.Target{}, false
}

// writeStakingTargetError answers a refused staking version selection.
func writeStakingTargetError(w http.ResponseWriter, logger log.Logger, fallback string, err error) {
	var (
		explicit *staking.ExplicitVersionError
		unlinked *staking.NotLinkedError
		owed     *staking.OwedRevealError
	)
	switch {
	case errors.As(err, &owed), errors.Is(err, staking.ErrRedepositFrozen):
		logger.Debug("staking request refused", "error", err)
		jsonhttp.Conflict(w, err.Error())
	case errors.Is(err, staking.ErrUnknownVersion), errors.As(err, &explicit), errors.As(err, &unlinked),
		errors.Is(err, staking.ErrTargetPaused), errors.Is(err, staking.ErrRecoverFromDepositTarget):
		logger.Debug("staking request refused", "error", err)
		jsonhttp.BadRequest(w, err.Error())
	case errors.Is(err, staking.ErrRoundUnknown):
		logger.Debug("staking version not known yet", "error", err)
		jsonhttp.ServiceUnavailable(w, err.Error())
	default:
		logger.Debug(fallback, "error", err)
		logger.Error(nil, fallback)
		jsonhttp.InternalServerError(w, fallback)
	}
}

type stakeDepositErrorResponse struct {
	Code           int            `json:"code"`
	Message        string         `json:"message"`
	MinimumDeposit *bigint.BigInt `json:"minimumDeposit"`
}

func (s *Service) stakingDepositHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("post_stake_deposit").Build()

	paths := struct {
		Amount *big.Int `map:"amount" validate:"required"`
	}{}
	if response := s.mapStructure(mux.Vars(r), &paths); response != nil {
		response("invalid path params", logger, w)
		return
	}

	target, ok := s.stakingTarget(w, r, logger, "cannot stake", s.stakingVersions.Deposit)
	if !ok {
		return
	}
	txHash, err := target.Contract.DepositStake(r.Context(), paths.Amount)
	if err != nil {
		if writeReceiptTimeout(w, err) {
			logger.Debug("deposit stake: receipt timed out", "error", err)
			logger.Error(nil, "deposit stake: receipt timed out")
			return
		}
		if minErr, ok := errors.AsType[*staking.MinDepositError](err); ok {
			logger.Debug("insufficient stake amount", "minimum_deposit", minErr.Minimum, "error", err)
			logger.Error(nil, "insufficient stake amount")
			jsonhttp.BadRequest(w, stakeDepositErrorResponse{
				Code:           http.StatusBadRequest,
				Message:        "insufficient stake amount",
				MinimumDeposit: bigint.Wrap(minErr.Minimum),
			})
			return
		}
		if errors.Is(err, staking.ErrNotImplemented) {
			logger.Debug("not implemented", "error", err)
			logger.Error(nil, "not implemented")
			jsonhttp.NotImplemented(w, "not implemented")
			return
		}
		if errors.Is(err, staking.ErrInsufficientFunds) {
			logger.Debug("out of funds", "error", err)
			logger.Error(nil, "out of funds")
			jsonhttp.BadRequest(w, "out of funds")
			return
		}
		logger.Debug("deposit failed", "error", err)
		logger.Error(nil, "deposit failed")
		jsonhttp.InternalServerError(w, "cannot stake")
		return
	}

	// if the deposit is successful, we should update the height of the node in the staking contract
	// this is done to make sure that the node is participating in the redistribution game with the correct height
	// if the node has started with insufficient stake
	tx, updated, err := target.Contract.UpdateHeight(r.Context())
	if err != nil {
		logger.Debug("update height failed", "error", err)
		logger.Error(nil, "update height failed")
	} else if updated {
		logger.Warning("reserve capacity doubling updated after stake deposit. Node will be FROZEN for ~2 rounds.", "transaction", tx)
	}

	resp := stakeTransactionReponse{TxHash: txHash.String()}
	if s.stakingVersions.Len() > 1 {
		resp.Version, resp.StakingAddress = &target.Index, target.Address.Hex()
		s.logger.Info("stake deposited", "staking_version", target.Index, "staking_address", target.Address, "transaction", txHash)
	}
	jsonhttp.OK(w, resp)
}

func (s *Service) getPotentialStake(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("get_stake").Build()

	target, ok := s.stakingTarget(w, r, logger, "get staked amount failed", s.stakingVersions.Read)
	if !ok {
		return
	}
	stakedAmount, err := target.Contract.GetPotentialStake(r.Context())
	if err != nil {
		logger.Debug("get staked amount failed", "overlayAddr", s.overlay, "error", err)
		logger.Error(nil, "get staked amount failed")
		jsonhttp.InternalServerError(w, "get staked amount failed")
		return
	}

	versions := s.stakeOfVersions(r.Context())
	minDeposit, err := target.Contract.GetMinDeposit(r.Context())
	if err != nil {
		if errors.Is(err, staking.ErrOraclePriceUnavailable) {
			logger.Debug("oracle price unavailable", "overlayAddr", s.overlay, "error", err)
			jsonhttp.OK(w, getStakeResponse{
				StakedAmount: bigint.Wrap(stakedAmount),
				Versions:     versions,
			})
			return
		}
		logger.Debug("get minimum deposit failed", "overlayAddr", s.overlay, "error", err)
		logger.Error(nil, "get minimum deposit failed")
		jsonhttp.InternalServerError(w, "get minimum deposit failed")
		return
	}

	jsonhttp.OK(w, getStakeResponse{
		StakedAmount:   bigint.Wrap(stakedAmount),
		MinimumDeposit: bigint.Wrap(minDeposit),
		Versions:       versions,
	})
}

// stakeOfVersions reads the stake in every listed staking version; nil with
// one version, which GET /stake reports as before.
func (s *Service) stakeOfVersions(ctx context.Context) []stakeVersionResponse {
	if s.stakingVersions.Len() < 2 {
		return nil
	}
	out := make([]stakeVersionResponse, 0, s.stakingVersions.Len())
	for _, t := range s.stakingVersions.All() {
		v := stakeVersionResponse{Version: t.Index, Address: t.Address.Hex()}
		if amount, err := t.Contract.GetPotentialStake(ctx); err != nil {
			v.Error = err.Error()
		} else {
			v.StakedAmount = bigint.Wrap(amount)
		}
		out = append(out, v)
	}
	return out
}

func (s *Service) getWithdrawableStakeHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("get_stake").Build()

	target, ok := s.stakingTarget(w, r, logger, "get staked amount failed", s.stakingVersions.Read)
	if !ok {
		return
	}
	withdrawableAmount, err := target.Contract.GetWithdrawableStake(r.Context())
	if err != nil {
		logger.Debug("get staked amount failed", "overlayAddr", s.overlay, "error", err)
		logger.Error(nil, "get staked amount failed")
		jsonhttp.InternalServerError(w, "get staked amount failed")
		return
	}

	jsonhttp.OK(w, getWithdrawableResponse{WithdrawableAmount: bigint.Wrap(withdrawableAmount)})
}

func (s *Service) withdrawStakeHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("withdraw_stake").Build()

	target, ok := s.stakingTarget(w, r, logger, "cannot withdraw stake", s.stakingVersions.Read)
	if !ok {
		return
	}
	txHash, err := target.Contract.WithdrawStake(r.Context())
	if err != nil {
		if writeReceiptTimeout(w, err) {
			logger.Debug("withdraw stake: receipt timed out", "error", err)
			logger.Error(nil, "withdraw stake: receipt timed out")
			return
		}
		if errors.Is(err, staking.ErrInsufficientStake) {
			logger.Debug("insufficient stake", "overlayAddr", s.overlay, "error", err)
			logger.Error(nil, "insufficient stake")
			jsonhttp.BadRequest(w, "insufficient stake to withdraw")
			return
		}
		logger.Debug("withdraw stake failed", "error", err)
		logger.Error(nil, "withdraw stake failed")
		jsonhttp.InternalServerError(w, "cannot withdraw stake")
		return
	}

	jsonhttp.OK(w, stakeTransactionReponse{TxHash: txHash.String()})
}

type legacyStakeEntryResponse struct {
	DeploymentID     string         `json:"deploymentId"`
	Address          string         `json:"address"`
	RecoverableStake *bigint.BigInt `json:"recoverableStake,omitempty"`
	Paused           bool           `json:"paused"`
	RecoverMethod    string         `json:"recoverMethod"`
	Error            string         `json:"error,omitempty"`
}

type legacyStakeResponse struct {
	Deployments []legacyStakeEntryResponse `json:"deployments"`
}

// legacyStakeHandler reports, per known retired staking contract on this chain,
// how much of the node's stake is recoverable and how. It is read-only and
// moves no funds. See docs/experiments/stake-recovery.
func (s *Service) legacyStakeHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("get_stake_legacy").Build()

	resp := legacyStakeResponse{Deployments: []legacyStakeEntryResponse{}}
	if s.legacyStake == nil {
		jsonhttp.OK(w, resp)
		return
	}

	statuses, err := s.legacyStake.Discover(r.Context())
	if err != nil {
		logger.Debug("legacy stake discovery failed", "error", err)
		logger.Error(nil, "legacy stake discovery failed")
		jsonhttp.InternalServerError(w, "legacy stake discovery failed")
		return
	}

	for _, st := range statuses {
		entry := legacyStakeEntryResponse{
			DeploymentID:  st.DeploymentID,
			Address:       st.Address.String(),
			Paused:        st.Paused,
			RecoverMethod: string(st.RecoverMethod),
			Error:         st.Error,
		}
		if st.RecoverableStake != nil {
			entry.RecoverableStake = bigint.Wrap(st.RecoverableStake)
		}
		resp.Deployments = append(resp.Deployments, entry)
	}

	jsonhttp.OK(w, resp)
}

type legacyRecoverResponse struct {
	DeploymentID string         `json:"deploymentId"`
	Mode         string         `json:"mode"`
	Recovered    *bigint.BigInt `json:"recovered,omitempty"`
	WithdrawTx   string         `json:"withdrawTx,omitempty"`
	DepositTx    string         `json:"depositTx,omitempty"`
	Phase        string         `json:"phase"`
	AlreadyDone  bool           `json:"alreadyDone,omitempty"`
	Error        string         `json:"error,omitempty"`
}

type legacyRecoverAllResponse struct {
	Recoveries []legacyRecoverResponse `json:"recoveries"`
}

type legacyStatusResponse struct {
	DeploymentID string         `json:"deploymentId"`
	Phase        string         `json:"phase"`
	Amount       *bigint.BigInt `json:"amount,omitempty"`
}

func parseRecoverMode(r *http.Request) (staking.RecoverMode, bool) {
	switch r.URL.Query().Get("mode") {
	case string(staking.RecoverModeWithdraw):
		return staking.RecoverModeWithdraw, true
	case string(staking.RecoverModeMigrate):
		return staking.RecoverModeMigrate, true
	default:
		return "", false
	}
}

func legacyRecoverResult(res staking.RecoverResult) legacyRecoverResponse {
	out := legacyRecoverResponse{
		DeploymentID: res.DeploymentID,
		Mode:         string(res.Mode),
		Phase:        res.Phase,
		AlreadyDone:  res.AlreadyDone,
		Error:        res.Error,
	}
	if res.Recovered != nil {
		out.Recovered = bigint.Wrap(res.Recovered)
	}
	if res.WithdrawTx != (common.Hash{}) {
		out.WithdrawTx = res.WithdrawTx.String()
	}
	if res.DepositTx != (common.Hash{}) {
		out.DepositTx = res.DepositTx.String()
	}
	return out
}

// legacyStakeRecoverHandler recovers stranded stake from one retired contract,
// either to the wallet (mode=withdraw) or into the current contract
// (mode=migrate). It moves funds. See docs/experiments/stake-recovery.
func (s *Service) legacyStakeRecoverHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("post_stake_legacy_recover").Build()

	if s.legacyStake == nil {
		jsonhttp.NotFound(w, "no legacy staking deployments configured")
		return
	}
	paths := struct {
		ID string `map:"id" validate:"required"`
	}{}
	if response := s.mapStructure(mux.Vars(r), &paths); response != nil {
		response("invalid path params", logger, w)
		return
	}
	mode, ok := parseRecoverMode(r)
	if !ok {
		jsonhttp.BadRequest(w, "query parameter mode must be withdraw or migrate")
		return
	}

	res, err := s.legacyStake.Recover(r.Context(), paths.ID, mode)
	if errors.Is(err, staking.ErrUnknownLegacyDeployment) {
		jsonhttp.NotFound(w, "unknown legacy staking deployment")
		return
	}
	if refusedStakeRecovery(err) {
		writeStakingTargetError(w, logger, "recover legacy stake failed", err)
		return
	}
	if errors.Is(err, staking.ErrInsufficientGas) {
		logger.Debug("insufficient native balance for gas", "deployment", paths.ID, "error", err)
		logger.Error(nil, "insufficient native balance for gas")
		jsonhttp.BadRequest(w, "insufficient native balance for gas")
		return
	}
	if err != nil {
		logger.Debug("recover legacy stake failed", "deployment", paths.ID, "error", err)
		logger.Error(nil, "recover legacy stake failed")
		jsonhttp.InternalServerError(w, "recover legacy stake failed")
		return
	}
	jsonhttp.OK(w, legacyRecoverResult(res))
}

// legacyStakeRecoverAllHandler sweeps every retired contract that holds stake,
// in the given mode, reporting a per-deployment outcome.
func (s *Service) legacyStakeRecoverAllHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("post_stake_legacy_recover_all").Build()

	if s.legacyStake == nil {
		jsonhttp.OK(w, legacyRecoverAllResponse{Recoveries: []legacyRecoverResponse{}})
		return
	}
	mode, ok := parseRecoverMode(r)
	if !ok {
		jsonhttp.BadRequest(w, "query parameter mode must be withdraw or migrate")
		return
	}

	results, err := s.legacyStake.RecoverAll(r.Context(), mode)
	if err != nil {
		logger.Debug("sweep legacy stake failed", "error", err)
		logger.Error(nil, "sweep legacy stake failed")
		jsonhttp.InternalServerError(w, "sweep legacy stake failed")
		return
	}
	resp := legacyRecoverAllResponse{Recoveries: make([]legacyRecoverResponse, 0, len(results))}
	for _, res := range results {
		resp.Recoveries = append(resp.Recoveries, legacyRecoverResult(res))
	}
	jsonhttp.OK(w, resp)
}

// legacyStakeStatusHandler reports the persisted recovery progress of one
// retired deployment.
func (s *Service) legacyStakeStatusHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("get_stake_legacy_status").Build()

	if s.legacyStake == nil {
		jsonhttp.NotFound(w, "no legacy staking deployments configured")
		return
	}
	paths := struct {
		ID string `map:"id" validate:"required"`
	}{}
	if response := s.mapStructure(mux.Vars(r), &paths); response != nil {
		response("invalid path params", logger, w)
		return
	}

	st, err := s.legacyStake.Status(r.Context(), paths.ID)
	if errors.Is(err, staking.ErrUnknownLegacyDeployment) {
		jsonhttp.NotFound(w, "unknown legacy staking deployment")
		return
	}
	if err != nil {
		logger.Debug("legacy stake status failed", "deployment", paths.ID, "error", err)
		logger.Error(nil, "legacy stake status failed")
		jsonhttp.InternalServerError(w, "legacy stake status failed")
		return
	}
	resp := legacyStatusResponse{DeploymentID: paths.ID, Phase: st.Phase}
	if st.Amount != nil {
		resp.Amount = bigint.Wrap(st.Amount)
	}
	jsonhttp.OK(w, resp)
}

func (s *Service) migrateStakeHandler(w http.ResponseWriter, r *http.Request) {
	logger := s.logger.WithName("migrate_stake").Build()

	target, ok := s.stakingTarget(w, r, logger, "cannot migrate stake", s.stakingVersions.Migrate)
	if !ok {
		return
	}
	txHash, err := target.Contract.MigrateStake(r.Context())
	if err != nil {
		if writeReceiptTimeout(w, err) {
			logger.Debug("migrate stake: receipt timed out", "error", err)
			logger.Error(nil, "migrate stake: receipt timed out")
			return
		}
		if errors.Is(err, staking.ErrInsufficientStake) {
			logger.Debug("insufficient stake", "overlayAddr", s.overlay, "error", err)
			logger.Error(nil, "insufficient stake")
			jsonhttp.BadRequest(w, "insufficient stake to migrate")
			return
		}
		if errors.Is(err, staking.ErrNotPaused) {
			logger.Debug("contract is not paused", "error", err)
			logger.Error(nil, "contract is not paused")
			jsonhttp.BadRequest(w, "contract is not paused")
			return
		}
		logger.Debug("migrate stake failed", "error", err)
		logger.Error(nil, "migrate stake failed")
		jsonhttp.InternalServerError(w, "cannot migrate stake")
		return
	}

	jsonhttp.OK(w, stakeTransactionReponse{TxHash: txHash.String()})
}

// refusedStakeRecovery reports a recovery that the staking version rules
// refused (#1025), which writeStakingTargetError answers.
func refusedStakeRecovery(err error) bool {
	var (
		explicit *staking.ExplicitVersionError
		unlinked *staking.NotLinkedError
		owed     *staking.OwedRevealError
	)
	return errors.As(err, &owed) || errors.As(err, &explicit) || errors.As(err, &unlinked) ||
		errors.Is(err, staking.ErrRedepositFrozen) || errors.Is(err, staking.ErrTargetPaused) || errors.Is(err, staking.ErrRecoverFromDepositTarget) ||
		errors.Is(err, staking.ErrRoundUnknown)
}
