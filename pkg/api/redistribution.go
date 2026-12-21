// Copyright 2023 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api

import (
	"encoding/json"
	"net/http"

	"github.com/ethersphere/bee/v2/pkg/bigint"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/tracing"
)

type redistributionStatusResponse struct {
	MinimumGasFunds           *bigint.BigInt `json:"minimumGasFunds"`
	HasSufficientFunds        bool           `json:"hasSufficientFunds"`
	IsFrozen                  bool           `json:"isFrozen"`
	IsFullySynced             bool           `json:"isFullySynced"`
	Phase                     string         `json:"phase"`
	Round                     uint64         `json:"round"`
	LastWonRound              uint64         `json:"lastWonRound"`
	LastPlayedRound           uint64         `json:"lastPlayedRound"`
	LastFrozenRound           uint64         `json:"lastFrozenRound"`
	LastSelectedRound         uint64         `json:"lastSelectedRound"`
	LastSampleDurationSeconds float64        `json:"lastSampleDurationSeconds"`
	Block                     uint64         `json:"block"`
	Reward                    *bigint.BigInt `json:"reward"`
	Fees                      *bigint.BigInt `json:"fees"`
	IsHealthy                 bool           `json:"isHealthy"`
	RevealPending             bool           `json:"revealPending"`
	SafeToRestartAfterBlock   uint64         `json:"safeToRestartAfterBlock"`
	StopWaitedForReveal       uint64         `json:"stopWaitedForReveal"`
	RevealMissedOnStop        uint64         `json:"revealMissedOnStop"`
	RevealAfterRestart        uint64         `json:"revealAfterRestart"`
	Enabled                   bool           `json:"enabled"`
	HasCommittedThisRound     bool           `json:"hasCommittedThisRound"`
	HasRevealedThisRound      bool           `json:"hasRevealedThisRound"`
	FundsCheckGas             fundsCheckGas  `json:"fundsCheckGas"`
}

// fundsCheckGas is what the funds check reads from the node's recorded
// gas (#910): the highest gas used of the last five commits, reveals and
// claims (0 with none), their sum per round with 250,000 for a kind with
// none, the rounds the requirement covers, and whether
// fees.funds-check.gas-from-receipts is on.
type fundsCheckGas struct {
	Active   bool   `json:"active"`
	Commit   uint64 `json:"commit"`
	Reveal   uint64 `json:"reveal"`
	Claim    uint64 `json:"claim"`
	PerRound uint64 `json:"perRound"`
	Rounds   uint64 `json:"rounds"`
}

type redistributionToggleRequest struct {
	Enabled *bool `json:"enabled"`
}

type redistributionToggleResponse struct {
	Enabled bool `json:"enabled"`
}

func (s *Service) redistributionStatusHandler(w http.ResponseWriter, r *http.Request) {
	logger := tracing.NewLoggerWithTraceID(r.Context(), s.logger.WithName("get_redistributionstate").Build())

	if s.beeMode != FullMode {
		jsonhttp.BadRequest(w, errOperationSupportedOnlyInFullMode)
		return
	}

	status, err := s.redistributionAgent.Status()
	if err != nil {
		logger.Debug("get redistribution status", "overlay_address", s.overlay.String(), "error", err)
		logger.Error(nil, "get redistribution status")
		jsonhttp.InternalServerError(w, "failed to get redistribution status")
		return
	}

	minGasFunds, hasSufficientFunds, err := s.redistributionAgent.HasEnoughFundsToPlay(r.Context())
	if err != nil {
		logger.Debug("has enough funds to play", "overlay_address", s.overlay.String(), "error", err)
		logger.Error(nil, "has enough funds to play")
		jsonhttp.InternalServerError(w, "failed to calculate if node has enough funds to play")
		return
	}

	revealPending, safeToRestartAfterBlock := s.redistributionAgent.RevealPending()
	gas := s.redistributionAgent.FundsCheckGas()

	rd := status.RoundData[status.Round]
	jsonhttp.OK(w, redistributionStatusResponse{
		MinimumGasFunds:           bigint.Wrap(minGasFunds),
		HasSufficientFunds:        hasSufficientFunds,
		IsFrozen:                  status.IsFrozen,
		IsFullySynced:             status.IsFullySynced,
		Phase:                     status.Phase.String(),
		LastWonRound:              status.LastWonRound,
		LastPlayedRound:           status.LastPlayedRound,
		LastFrozenRound:           status.LastFrozenRound,
		LastSelectedRound:         status.LastSelectedRound,
		LastSampleDurationSeconds: status.SampleDuration.Seconds(),
		Round:                     status.Round,
		Block:                     status.Block,
		Reward:                    bigint.Wrap(status.Reward),
		Fees:                      bigint.Wrap(status.Fees),
		IsHealthy:                 status.IsHealthy,
		RevealPending:             revealPending,
		SafeToRestartAfterBlock:   safeToRestartAfterBlock,
		StopWaitedForReveal:       status.StopWaitedForReveal,
		RevealMissedOnStop:        status.RevealMissedOnStop,
		RevealAfterRestart:        status.RevealAfterRestart,
		Enabled:                   s.redistributionAgent.IsEnabled(),
		HasCommittedThisRound:     rd.CommitKey != nil,
		HasRevealedThisRound:      rd.HasRevealed,
		FundsCheckGas: fundsCheckGas{
			Active:   gas.Active,
			Commit:   gas.Commit,
			Reveal:   gas.Reveal,
			Claim:    gas.Claim,
			PerRound: gas.PerRound,
			Rounds:   gas.Rounds,
		},
	})
}

func (s *Service) redistributionToggleHandler(w http.ResponseWriter, r *http.Request) {
	logger := tracing.NewLoggerWithTraceID(r.Context(), s.logger.WithName("patch_redistributionstate").Build())

	if s.beeMode != FullMode {
		jsonhttp.BadRequest(w, errOperationSupportedOnlyInFullMode)
		return
	}

	var body redistributionToggleRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		logger.Debug("decode body failed", "error", err)
		logger.Error(nil, "decode body failed")
		jsonhttp.BadRequest(w, "invalid request body")
		return
	}
	if body.Enabled == nil {
		jsonhttp.BadRequest(w, "enabled is required")
		return
	}

	s.redistributionAgent.SetEnabled(*body.Enabled)
	jsonhttp.OK(w, redistributionToggleResponse{Enabled: *body.Enabled})
}
