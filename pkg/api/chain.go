// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api

import (
	"net/http"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
)

// GET /chain reports, from memory, the chain the node believes it is on
// (#916, docs/experiments/chain-state-api/spec.md). The values come from a
// ChainInfoSource the node sets; the handler makes no chain call.

// ChainInfoSource gives the chain information GET /chain reports. The node
// implements it over values it already holds; ChainInfo must not call the
// chain.
type ChainInfoSource interface {
	ChainInfo() ChainInfo
}

// ChainInfo is what GET /chain reports. A nil pointer is reported as null;
// so is a zero duration where the field says so.
type ChainInfo struct {
	ChainID    int64
	NetworkID  uint64
	Profile    ChainProfile
	RPC        ChainRPC
	BlockTime  ChainBlockTime
	Round      *ChainRound // nil: the node does not run the storage incentives
	Lottery    *ChainLottery
	Contracts  ChainContracts
	Postage    ChainPostage
	Checks     ChainChecks
	BlockOrder *ChainBlockOrder
}

// ChainProfile is the chain profile in use and where it came from.
type ChainProfile struct {
	Name, Source, Status string
}

// ChainRPC is the number of RPC endpoints and the 1-based position of the
// active one; never a URL.
type ChainRPC struct {
	Endpoints, Active int
}

// ChainBlockTime is the block time in use and its inputs.
type ChainBlockTime struct {
	InUse      time.Duration
	Source     string // explicit, measured or fallback
	Configured time.Duration
	Explicit   bool
	// Span and Window are nil while nothing is measured
	Span, Window *time.Duration
	LotteryStep  time.Duration
	// CheckedAtStart is nil when check 12 did not measure
	CheckedAtStart *time.Duration
}

// ChainRound is the round length and the values derived from it.
type ChainRound struct {
	Length                   *uint64
	Auto                     bool
	ConfiguredLength         *uint64
	Source                   string
	ConfirmedAtBlock         *uint64
	Stopped                  bool
	LastMismatchRound        *uint64
	RevealStartOffset        *uint64
	ClaimStartOffset         *uint64
	PhaseCheckBlocks         uint64
	SamplingBudgetBlocks     *uint64
	SamplingBudget           *time.Duration
	SampleBudgetWarningShare float64
}

// ChainLottery is the lottery round and the contract version of it.
type ChainLottery struct {
	Round                       *uint64
	ActiveRedistributionVersion *int
	NextSwitchRound             *uint64
	// NextSwitchBlock is the first block of the next version when it
	// starts a new round length (#1026).
	NextSwitchBlock *uint64
	CommittingWith  *ChainCommittingWith
}

// ChainCommittingWith is what the node commits with.
type ChainCommittingWith struct {
	RoundLength      uint64
	ChainID          int64
	Redistribution   common.Address
	ConfirmedAtBlock *uint64
}

// ChainContractVersion is one entry of a contract version list.
type ChainContractVersion struct {
	Version   int
	Address   common.Address
	ABI       string
	FromRound uint64
	// FromBlock and RoundLength are set for a version that starts a new
	// round length (#1026).
	FromBlock   *uint64
	RoundLength *uint64
}

// ChainContracts are the contracts the node uses.
type ChainContracts struct {
	Redistribution         []ChainContractVersion
	Staking                []ChainContractVersion
	PostageStamp           common.Address
	PostageStampStartBlock uint64
	Token                  common.Address
	StoragePriceOracle     *common.Address
	// StoragePriceOracleSource is configured or read-at-start; empty when
	// StoragePriceOracle is nil
	StoragePriceOracleSource string
}

// ChainPostage is the postage confirmation depth and the snapshot use.
type ChainPostage struct {
	ConfirmationDepth   uint64
	SnapshotUsedAtStart bool
}

// ChainChecks are the start checks' outcomes and every check's failures.
type ChainChecks struct {
	StartComplete bool
	AtStart       map[string]string
	Failures      map[string]uint64
}

// ChainBlockOrder is the highest head and the step-back state.
type ChainBlockOrder struct {
	HighestHead *uint64
	StepBack    string
}

// chainInfoSource boxes the source for the atomic pointer.
type chainInfoSource struct {
	src ChainInfoSource
}

// SetChainInfo sets the source GET /chain answers from. It can be called
// while the API serves; before it is called the endpoint answers 503.
func (s *Service) SetChainInfo(src ChainInfoSource) {
	if s != nil {
		s.chainInfo.Store(&chainInfoSource{src: src})
	}
}

type chainProfileResponse struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Status string `json:"status"`
}

type chainRPCResponse struct {
	Endpoints int `json:"endpoints"`
	Active    int `json:"active"`
}

type chainBlockTimeResponse struct {
	InUseSeconds          float64  `json:"inUseSeconds"`
	Source                string   `json:"source"`
	ConfiguredSeconds     float64  `json:"configuredSeconds"`
	Explicit              bool     `json:"explicit"`
	SpanSeconds           *float64 `json:"spanSeconds"`
	WindowSeconds         *float64 `json:"windowSeconds"`
	LotteryStepSeconds    float64  `json:"lotteryStepSeconds"`
	CheckedAtStartSeconds *float64 `json:"checkedAtStartSeconds"`
}

type chainRoundResponse struct {
	Length                   *uint64  `json:"length"`
	Auto                     bool     `json:"auto"`
	ConfiguredLength         *uint64  `json:"configuredLength"`
	Source                   string   `json:"source"`
	ConfirmedAtBlock         *uint64  `json:"confirmedAtBlock"`
	Stopped                  bool     `json:"stopped"`
	LastMismatchRound        *uint64  `json:"lastMismatchRound"`
	RevealStartOffset        *uint64  `json:"revealStartOffset"`
	ClaimStartOffset         *uint64  `json:"claimStartOffset"`
	PhaseCheckBlocks         uint64   `json:"phaseCheckBlocks"`
	SamplingBudgetBlocks     *uint64  `json:"samplingBudgetBlocks"`
	SamplingBudgetSeconds    *float64 `json:"samplingBudgetSeconds"`
	SampleBudgetWarningShare float64  `json:"sampleBudgetWarningShare"`
}

type chainCommittingWithResponse struct {
	RoundLength      uint64         `json:"roundLength"`
	ChainID          int64          `json:"chainID"`
	Redistribution   common.Address `json:"redistribution"`
	ConfirmedAtBlock *uint64        `json:"confirmedAtBlock"`
}

type chainLotteryResponse struct {
	Round                       *uint64                      `json:"round"`
	ActiveRedistributionVersion *int                         `json:"activeRedistributionVersion"`
	NextSwitchRound             *uint64                      `json:"nextSwitchRound"`
	NextSwitchBlock             *uint64                      `json:"nextSwitchBlock"`
	CommittingWith              *chainCommittingWithResponse `json:"committingWith"`
}

type chainContractVersionResponse struct {
	Version     int            `json:"version"`
	Address     common.Address `json:"address"`
	ABI         string         `json:"abi"`
	FromRound   uint64         `json:"fromRound"`
	FromBlock   *uint64        `json:"fromBlock"`
	RoundLength *uint64        `json:"roundLength"`
}

type chainContractsResponse struct {
	Redistribution           []chainContractVersionResponse `json:"redistribution"`
	Staking                  []chainContractVersionResponse `json:"staking"`
	PostageStamp             common.Address                 `json:"postageStamp"`
	PostageStampStartBlock   uint64                         `json:"postageStampStartBlock"`
	Token                    common.Address                 `json:"token"`
	StoragePriceOracle       *common.Address                `json:"storagePriceOracle"`
	StoragePriceOracleSource *string                        `json:"storagePriceOracleSource"`
}

type chainPostageResponse struct {
	ConfirmationDepth   uint64 `json:"confirmationDepth"`
	SnapshotUsedAtStart bool   `json:"snapshotUsedAtStart"`
}

type chainChecksResponse struct {
	StartComplete bool              `json:"startComplete"`
	AtStart       map[string]string `json:"atStart"`
	Failures      map[string]uint64 `json:"failures"`
}

type chainBlockOrderResponse struct {
	HighestHead *uint64 `json:"highestHead"`
	StepBack    string  `json:"stepBack"`
}

type chainResponse struct {
	ChainID    int64                    `json:"chainID"`
	NetworkID  uint64                   `json:"networkID"`
	Profile    chainProfileResponse     `json:"profile"`
	RPC        chainRPCResponse         `json:"rpc"`
	BlockTime  chainBlockTimeResponse   `json:"blockTime"`
	Round      *chainRoundResponse      `json:"round"`
	Lottery    *chainLotteryResponse    `json:"lottery"`
	Contracts  chainContractsResponse   `json:"contracts"`
	Postage    chainPostageResponse     `json:"postage"`
	Checks     chainChecksResponse      `json:"checks"`
	BlockOrder *chainBlockOrderResponse `json:"blockOrder"`
}

// seconds is a duration as a number of seconds; nil stays nil.
func seconds(d *time.Duration) *float64 {
	if d == nil {
		return nil
	}
	v := d.Seconds()
	return &v
}

func contractVersions(vs []ChainContractVersion) []chainContractVersionResponse {
	out := make([]chainContractVersionResponse, 0, len(vs))
	for _, v := range vs {
		out = append(out, chainContractVersionResponse(v))
	}
	return out
}

func newChainResponse(c ChainInfo) chainResponse {
	r := chainResponse{
		ChainID:   c.ChainID,
		NetworkID: c.NetworkID,
		Profile:   chainProfileResponse(c.Profile),
		RPC:       chainRPCResponse(c.RPC),
		BlockTime: chainBlockTimeResponse{
			InUseSeconds:          c.BlockTime.InUse.Seconds(),
			Source:                c.BlockTime.Source,
			ConfiguredSeconds:     c.BlockTime.Configured.Seconds(),
			Explicit:              c.BlockTime.Explicit,
			SpanSeconds:           seconds(c.BlockTime.Span),
			WindowSeconds:         seconds(c.BlockTime.Window),
			LotteryStepSeconds:    c.BlockTime.LotteryStep.Seconds(),
			CheckedAtStartSeconds: seconds(c.BlockTime.CheckedAtStart),
		},
		Contracts: chainContractsResponse{
			Redistribution:         contractVersions(c.Contracts.Redistribution),
			Staking:                contractVersions(c.Contracts.Staking),
			PostageStamp:           c.Contracts.PostageStamp,
			PostageStampStartBlock: c.Contracts.PostageStampStartBlock,
			Token:                  c.Contracts.Token,
			StoragePriceOracle:     c.Contracts.StoragePriceOracle,
		},
		Postage: chainPostageResponse(c.Postage),
		Checks:  chainChecksResponse(c.Checks),
	}
	if c.Contracts.StoragePriceOracle != nil && c.Contracts.StoragePriceOracleSource != "" {
		src := c.Contracts.StoragePriceOracleSource
		r.Contracts.StoragePriceOracleSource = &src
	}
	if rd := c.Round; rd != nil {
		r.Round = &chainRoundResponse{
			Length:                   rd.Length,
			Auto:                     rd.Auto,
			ConfiguredLength:         rd.ConfiguredLength,
			Source:                   rd.Source,
			ConfirmedAtBlock:         rd.ConfirmedAtBlock,
			Stopped:                  rd.Stopped,
			LastMismatchRound:        rd.LastMismatchRound,
			RevealStartOffset:        rd.RevealStartOffset,
			ClaimStartOffset:         rd.ClaimStartOffset,
			PhaseCheckBlocks:         rd.PhaseCheckBlocks,
			SamplingBudgetBlocks:     rd.SamplingBudgetBlocks,
			SamplingBudgetSeconds:    seconds(rd.SamplingBudget),
			SampleBudgetWarningShare: rd.SampleBudgetWarningShare,
		}
	}
	if l := c.Lottery; l != nil {
		r.Lottery = &chainLotteryResponse{
			Round:                       l.Round,
			ActiveRedistributionVersion: l.ActiveRedistributionVersion,
			NextSwitchRound:             l.NextSwitchRound,
			NextSwitchBlock:             l.NextSwitchBlock,
		}
		if cw := l.CommittingWith; cw != nil {
			v := chainCommittingWithResponse(*cw)
			r.Lottery.CommittingWith = &v
		}
	}
	if bo := c.BlockOrder; bo != nil {
		v := chainBlockOrderResponse(*bo)
		r.BlockOrder = &v
	}
	return r
}

// chainGetHandler answers GET /chain from the node's chain information.
// It reads neither the chain backend nor the redistribution agent, which
// the node sets after this endpoint serves.
func (s *Service) chainGetHandler(w http.ResponseWriter, _ *http.Request) {
	src := s.chainInfo.Load()
	if src == nil || src.src == nil {
		jsonhttp.ServiceUnavailable(w, "chain information is not available yet")
		return
	}
	jsonhttp.OK(w, newChainResponse(src.src.ChainInfo()))
}
