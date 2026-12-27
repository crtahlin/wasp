// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"math/big"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp"
	"github.com/ethersphere/bee/v2/pkg/jsonhttp/jsonhttptest"
	"github.com/ethersphere/bee/v2/pkg/transaction/backendnoop"
)

type fakeChainInfo struct{ info api.ChainInfo }

func (f fakeChainInfo) ChainInfo() api.ChainInfo { return f.info }

func u64(v uint64) *uint64                   { return &v }
func dur(d time.Duration) *time.Duration     { return &d }
func addrp(a common.Address) *common.Address { return &a }
func intp(v int) *int                        { return &v }
func secs(f float64) time.Duration           { return time.Duration(f * float64(time.Second)) }

// checkMap has every check name with the outcome v.
func checkMap(v string) map[string]string {
	m := make(map[string]string)
	for _, n := range chaincheck.Names() {
		m[n] = v
	}
	return m
}

// countMap has every check name with a count of 0.
func countMap() map[string]uint64 {
	m := make(map[string]uint64)
	for _, n := range chaincheck.Names() {
		m[n] = 0
	}
	return m
}

var (
	exampleRedist0 = common.HexToAddress("0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d")
	exampleRedist1 = common.HexToAddress("0xf33a7b949c077b5c88534180b84876e07f8a4d06")
	exampleStaking = common.HexToAddress("0x0000000000000000000000000000000000000a01")
	examplePostage = common.HexToAddress("0x0000000000000000000000000000000000000a02")
	exampleToken   = common.HexToAddress("0x0000000000000000000000000000000000000a03")
	exampleOracle  = common.HexToAddress("0x0000000000000000000000000000000000000a04")
)

// fullChainInfo is the example of spec section 3: a full node with
// storage incentives on Gnosis Chain before the round-329983 switch.
func fullChainInfo() api.ChainInfo {
	atStart := checkMap("passed")
	for _, n := range []string{"phase-split", "randomness", "snapshot", "block-time"} {
		atStart[n] = "not-run"
	}
	return api.ChainInfo{
		ChainID:   100,
		NetworkID: 1,
		Profile:   api.ChainProfile{Name: "gnosis", Source: "network-id", Status: "accepted"},
		RPC:       api.ChainRPC{Endpoints: 2, Active: 1},
		BlockTime: api.ChainBlockTime{
			InUse:       secs(5.085),
			Source:      "measured",
			Configured:  5 * time.Second,
			Explicit:    false,
			Span:        dur(secs(5.085)),
			Window:      dur(5 * time.Second),
			LotteryStep: 5 * time.Second,
		},
		Round: &api.ChainRound{
			Length:                   u64(152),
			ConfiguredLength:         u64(152),
			Source:                   "stated",
			ConfirmedAtBlock:         u64(50143280),
			RevealStartOffset:        u64(38),
			ClaimStartOffset:         u64(76),
			PhaseCheckBlocks:         5,
			SamplingBudgetBlocks:     u64(112),
			SamplingBudget:           dur(secs(569.52)),
			SampleBudgetWarningShare: 0.8,
		},
		Lottery: &api.ChainLottery{
			Round:                       u64(329890),
			ActiveRedistributionVersion: intp(0),
			NextSwitchRound:             u64(329983),
			CommittingWith:              &api.ChainCommittingWith{RoundLength: 152, ChainID: 100, Redistribution: exampleRedist0, ConfirmedAtBlock: u64(50143280)},
		},
		Contracts: api.ChainContracts{
			Redistribution: []api.ChainContractVersion{
				{Version: 0, Address: exampleRedist0, ABI: "v0.9.4", FromRound: 0},
				{Version: 1, Address: exampleRedist1, ABI: "v0.9.5", FromRound: 329983},
			},
			Staking:                  []api.ChainContractVersion{{Version: 0, Address: exampleStaking, ABI: "v0.9.4", FromRound: 0}},
			PostageStamp:             examplePostage,
			PostageStampStartBlock:   31305656,
			Token:                    exampleToken,
			StoragePriceOracle:       addrp(exampleOracle),
			StoragePriceOracleSource: "read-at-start",
		},
		Postage:    api.ChainPostage{ConfirmationDepth: 4},
		Checks:     api.ChainChecks{StartComplete: true, AtStart: atStart, Failures: countMap()},
		BlockOrder: &api.ChainBlockOrder{HighestHead: u64(50143300), StepBack: "none"},
	}
}

const fullChainJSON = `{
  "chainID": 100,
  "networkID": 1,
  "profile": {"name": "gnosis", "source": "network-id", "status": "accepted"},
  "rpc": {"endpoints": 2, "active": 1},
  "blockTime": {
    "inUseSeconds": 5.085,
    "source": "measured",
    "configuredSeconds": 5,
    "explicit": false,
    "spanSeconds": 5.085,
    "windowSeconds": 5,
    "lotteryStepSeconds": 5,
    "checkedAtStartSeconds": null
  },
  "round": {
    "length": 152,
    "auto": false,
    "configuredLength": 152,
    "source": "stated",
    "confirmedAtBlock": 50143280,
    "stopped": false,
    "lastMismatchRound": null,
    "revealStartOffset": 38,
    "claimStartOffset": 76,
    "phaseCheckBlocks": 5,
    "samplingBudgetBlocks": 112,
    "samplingBudgetSeconds": 569.52,
    "sampleBudgetWarningShare": 0.8
  },
  "lottery": {
    "round": 329890,
    "activeRedistributionVersion": 0,
    "nextSwitchRound": 329983,
    "nextSwitchBlock": null,
    "committingWith": {"roundLength": 152, "chainID": 100, "redistribution": "0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d", "confirmedAtBlock": 50143280}
  },
  "contracts": {
    "redistribution": [
      {"version": 0, "address": "0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d", "abi": "v0.9.4", "fromRound": 0, "fromBlock": null, "roundLength": null},
      {"version": 1, "address": "0xf33a7b949c077b5c88534180b84876e07f8a4d06", "abi": "v0.9.5", "fromRound": 329983, "fromBlock": null, "roundLength": null}
    ],
    "staking": [
      {"version": 0, "address": "0x0000000000000000000000000000000000000a01", "abi": "v0.9.4", "fromRound": 0, "fromBlock": null, "roundLength": null}
    ],
    "postageStamp": "0x0000000000000000000000000000000000000a02",
    "postageStampStartBlock": 31305656,
    "token": "0x0000000000000000000000000000000000000a03",
    "storagePriceOracle": "0x0000000000000000000000000000000000000a04",
    "storagePriceOracleSource": "read-at-start"
  },
  "postage": {"confirmationDepth": 4, "snapshotUsedAtStart": false},
  "checks": {
    "startComplete": true,
    "atStart": {
      "chain-id": "passed", "contracts": "passed", "contract-links": "passed",
      "round-length": "passed", "phase-split": "not-run", "block-number": "passed",
      "overlay": "passed", "block-continuity": "passed", "fee-model": "passed",
      "randomness": "not-run", "snapshot": "not-run", "block-time": "not-run"
    },
    "failures": {
      "chain-id": 0, "contracts": 0, "contract-links": 0, "round-length": 0,
      "phase-split": 0, "block-number": 0, "overlay": 0, "block-continuity": 0,
      "fee-model": 0, "randomness": 0, "snapshot": 0, "block-time": 0
    }
  },
  "blockOrder": {"highestHead": 50143300, "stepBack": "none"}
}`

// lightChainInfo is a light node: no round, no lottery, no block order,
// nothing measured yet, check 12 not run, no price oracle read.
func lightChainInfo() api.ChainInfo {
	return api.ChainInfo{
		ChainID:   100,
		NetworkID: 1,
		Profile:   api.ChainProfile{Name: "gnosis", Source: "network-id", Status: "accepted"},
		RPC:       api.ChainRPC{Endpoints: 1, Active: 1},
		BlockTime: api.ChainBlockTime{
			InUse:       5 * time.Second,
			Source:      "fallback",
			Configured:  5 * time.Second,
			LotteryStep: 5 * time.Second,
		},
		Contracts: api.ChainContracts{
			Redistribution:         []api.ChainContractVersion{{Version: 0, Address: exampleRedist0, ABI: "v0.9.4"}},
			Staking:                []api.ChainContractVersion{{Version: 0, Address: exampleStaking, ABI: "unnamed"}},
			PostageStamp:           examplePostage,
			PostageStampStartBlock: 31305656,
			Token:                  exampleToken,
		},
		Postage: api.ChainPostage{ConfirmationDepth: 4},
		Checks:  api.ChainChecks{AtStart: checkMap("not-run"), Failures: countMap()},
	}
}

const lightChainJSON = `{
  "chainID": 100,
  "networkID": 1,
  "profile": {"name": "gnosis", "source": "network-id", "status": "accepted"},
  "rpc": {"endpoints": 1, "active": 1},
  "blockTime": {
    "inUseSeconds": 5, "source": "fallback", "configuredSeconds": 5, "explicit": false,
    "spanSeconds": null, "windowSeconds": null, "lotteryStepSeconds": 5, "checkedAtStartSeconds": null
  },
  "round": null,
  "lottery": null,
  "contracts": {
    "redistribution": [{"version": 0, "address": "0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d", "abi": "v0.9.4", "fromRound": 0, "fromBlock": null, "roundLength": null}],
    "staking": [{"version": 0, "address": "0x0000000000000000000000000000000000000a01", "abi": "unnamed", "fromRound": 0, "fromBlock": null, "roundLength": null}],
    "postageStamp": "0x0000000000000000000000000000000000000a02",
    "postageStampStartBlock": 31305656,
    "token": "0x0000000000000000000000000000000000000a03",
    "storagePriceOracle": null,
    "storagePriceOracleSource": null
  },
  "postage": {"confirmationDepth": 4, "snapshotUsedAtStart": false},
  "checks": {
    "startComplete": false,
    "atStart": {
      "chain-id": "not-run", "contracts": "not-run", "contract-links": "not-run",
      "round-length": "not-run", "phase-split": "not-run", "block-number": "not-run",
      "overlay": "not-run", "block-continuity": "not-run", "fee-model": "not-run",
      "randomness": "not-run", "snapshot": "not-run", "block-time": "not-run"
    },
    "failures": {
      "chain-id": 0, "contracts": 0, "contract-links": 0, "round-length": 0,
      "phase-split": 0, "block-number": 0, "overlay": 0, "block-continuity": 0,
      "fee-model": 0, "randomness": 0, "snapshot": 0, "block-time": 0
    }
  },
  "blockOrder": null
}`

// a round object with every nullable field null: auto before learning,
// unconfirmed, no mismatch; and a lottery before the agent is built
const autoRoundJSON = `{
  "length": null, "auto": true, "configuredLength": null, "source": "unconfirmed",
  "confirmedAtBlock": null, "stopped": false, "lastMismatchRound": null,
  "revealStartOffset": null, "claimStartOffset": null, "phaseCheckBlocks": 5,
  "samplingBudgetBlocks": null, "samplingBudgetSeconds": null, "sampleBudgetWarningShare": 0
}`

const earlyLotteryJSON = `{
  "round": null, "activeRedistributionVersion": null, "nextSwitchRound": null, "nextSwitchBlock": null,
  "committingWith": {"roundLength": 0, "chainID": 100, "redistribution": "0x5069cdfb3d9e56d23b1caee83ce6109a7e4fd62d", "confirmedAtBlock": null}
}`

func getChain(t *testing.T, client *http.Client) map[string]any {
	t.Helper()
	var raw []byte
	jsonhttptest.Request(t, client, http.MethodGet, "/chain", http.StatusOK, jsonhttptest.WithPutResponseBody(&raw))
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return got
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func sameJSON(t *testing.T, got, want map[string]any) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	g, _ := json.MarshalIndent(got, "", "  ")
	w, _ := json.MarshalIndent(want, "", "  ")
	t.Fatalf("response\n%s\nwant\n%s", g, w)
}

func chainServer(t *testing.T, o testServerOptions) (*http.Client, *api.Service) {
	t.Helper()
	o.RedistributionAgentDisabled = true
	client, _, _, _, s := newTestServer(t, o)
	return client, s
}

// The JSON of spec section 3: field names, numbers of seconds, 0x
// addresses and check maps with all 12 names.
func TestChainGet(t *testing.T) {
	t.Parallel()

	client, s := chainServer(t, testServerOptions{})
	s.SetChainInfo(fakeChainInfo{fullChainInfo()})
	sameJSON(t, getChain(t, client), decode(t, fullChainJSON))
}

// A light node: exactly the fields of spec section 4 are null, and every
// field is present.
func TestChainGetNulls(t *testing.T) {
	t.Parallel()

	// a light node answers 200 with the same shape
	for _, mode := range []api.BeeNodeMode{api.FullMode, api.LightMode} {
		client, s := chainServer(t, testServerOptions{BeeMode: mode})
		s.SetChainInfo(fakeChainInfo{lightChainInfo()})
		sameJSON(t, getChain(t, client), decode(t, lightChainJSON))
	}

	client, s := chainServer(t, testServerOptions{})

	info := lightChainInfo()
	info.Round = &api.ChainRound{Auto: true, Source: "unconfirmed", PhaseCheckBlocks: 5}
	info.Lottery = &api.ChainLottery{CommittingWith: &api.ChainCommittingWith{ChainID: 100, Redistribution: exampleRedist0}}
	info.BlockOrder = &api.ChainBlockOrder{StepBack: "none"}
	s.SetChainInfo(fakeChainInfo{info})
	got := getChain(t, client)
	sameJSON(t, got["round"].(map[string]any), decode(t, autoRoundJSON))
	sameJSON(t, got["lottery"].(map[string]any), decode(t, earlyLotteryJSON))
	sameJSON(t, got["blockOrder"].(map[string]any), decode(t, `{"highestHead": null, "stepBack": "none"}`))
}

// GET /chain is mounted with the same access-log suppression as /health
// and /status, because operators poll it. A source check: the suppression
// handler only unwraps the access log's response recorder, and in this
// router the compress and metrics handlers wrap the writer first, so the
// request is still logged at debug level for /health as for /chain
// (measured with a recording logger on 2026-12-21; existing behaviour,
// not changed here).
func TestChainGetAccessLogSuppressed(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "router.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "mountTechnicalDebug" {
			return true
		}
		for _, st := range fn.Body.List {
			var b strings.Builder
			if err := printer.Fprint(&b, fset, st); err != nil {
				t.Fatal(err)
			}
			src := b.String()
			if strings.Contains(src, `"/chain"`) {
				found = true
				if !strings.Contains(src, "httpaccess.NewHTTPAccessSuppressLogHandler()") {
					t.Errorf("/chain is mounted without the access-log suppression:\n%s", src)
				}
				if !strings.Contains(src, "s.checkChainAvailability") {
					t.Errorf("/chain is mounted without the chain check:\n%s", src)
				}
			}
		}
		return false
	})
	if !found {
		t.Fatal("/chain is not mounted in mountTechnicalDebug")
	}
}

// Before the node hands the API its chain information: 503.
func TestChainGetNotReady(t *testing.T) {
	t.Parallel()

	client, _ := chainServer(t, testServerOptions{})
	jsonhttptest.Request(t, client, http.MethodGet, "/chain", http.StatusServiceUnavailable,
		jsonhttptest.WithExpectedJSONResponse(jsonhttp.StatusResponse{
			Code:    http.StatusServiceUnavailable,
			Message: "chain information is not available yet",
		}),
	)
}

// An ultra-light node has no chain: 403, as GET /wallet.
func TestChainGetChainDisabled(t *testing.T) {
	t.Parallel()

	client, s := chainServer(t, testServerOptions{ChainBackend: new(backendnoop.Backend), BeeMode: api.UltraLightMode})
	s.SetChainInfo(fakeChainInfo{lightChainInfo()})
	jsonhttptest.Request(t, client, http.MethodGet, "/chain", http.StatusForbidden,
		jsonhttptest.WithExpectedJSONResponse(jsonhttp.StatusResponse{
			Code:    http.StatusForbidden,
			Message: "Chain is disabled. This endpoint is unavailable.",
		}),
	)
}

// noCallBackend fails the test on every chain call.
type noCallBackend struct {
	t *testing.T
}

func (b noCallBackend) called(name string) error {
	b.t.Errorf("GET /chain called the chain backend: %s", name)
	return errors.New("no chain call expected")
}

func (b noCallBackend) BalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	return nil, b.called("BalanceAt")
}

func (b noCallBackend) BlockNumber(context.Context) (uint64, error) {
	return 0, b.called("BlockNumber")
}

func (b noCallBackend) CallContract(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
	return nil, b.called("CallContract")
}

func (b noCallBackend) ChainID(context.Context) (*big.Int, error) {
	return nil, b.called("ChainID")
}
func (b noCallBackend) Close() {}
func (b noCallBackend) CodeAt(context.Context, common.Address, *big.Int) ([]byte, error) {
	return nil, b.called("CodeAt")
}

func (b noCallBackend) EstimateGas(context.Context, ethereum.CallMsg) (uint64, error) {
	return 0, b.called("EstimateGas")
}

func (b noCallBackend) FeeHistory(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
	return nil, b.called("FeeHistory")
}

func (b noCallBackend) FilterLogs(context.Context, ethereum.FilterQuery) ([]types.Log, error) {
	return nil, b.called("FilterLogs")
}

func (b noCallBackend) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return nil, b.called("HeaderByNumber")
}

func (b noCallBackend) NonceAt(context.Context, common.Address, *big.Int) (uint64, error) {
	return 0, b.called("NonceAt")
}

func (b noCallBackend) PendingNonceAt(context.Context, common.Address) (uint64, error) {
	return 0, b.called("PendingNonceAt")
}

func (b noCallBackend) SendTransaction(context.Context, *types.Transaction) error {
	return b.called("SendTransaction")
}

func (b noCallBackend) SuggestGasTipCap(context.Context) (*big.Int, error) {
	return nil, b.called("SuggestGasTipCap")
}

func (b noCallBackend) TransactionByHash(context.Context, common.Hash) (*types.Transaction, bool, error) {
	return nil, false, b.called("TransactionByHash")
}

func (b noCallBackend) TransactionReceipt(context.Context, common.Hash) (*types.Receipt, error) {
	return nil, b.called("TransactionReceipt")
}

func (b noCallBackend) SuggestedFeeAndTip(context.Context, *big.Int, int) (*big.Int, *big.Int, error) {
	return nil, nil, b.called("SuggestedFeeAndTip")
}

func (b noCallBackend) SuggestFeeHistory(context.Context, int) (*big.Int, *big.Int, error) {
	return nil, nil, b.called("SuggestFeeHistory")
}

// The handler answers from memory: a chain backend whose every method
// fails the test is not called (spec, "Rule 8 and behaviour").
func TestChainGetNoRPC(t *testing.T) {
	t.Parallel()

	client, s := chainServer(t, testServerOptions{ChainBackend: noCallBackend{t: t}})
	s.SetChainInfo(fakeChainInfo{fullChainInfo()})
	for range 3 {
		sameJSON(t, getChain(t, client), decode(t, fullChainJSON))
	}
}

// The handler does not read the API's redistribution agent, which the
// node sets long after GET /chain serves: requests run while the agent
// is set, under the race detector (#916, spec section 7).
func TestChainGetWhileAgentSet(t *testing.T) {
	t.Parallel()

	client, s := chainServer(t, testServerOptions{FullAPIDisabled: true})
	s.SetChainInfo(fakeChainInfo{fullChainInfo()})
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 50 {
			s.SetRedistributionAgent(nil)
		}
	})
	for range 20 {
		getChain(t, client)
	}
	wg.Wait()
}

// The chain information can be set while the API serves.
func TestSetChainInfoWhileServing(t *testing.T) {
	t.Parallel()

	client, s := chainServer(t, testServerOptions{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 50 {
			s.SetChainInfo(fakeChainInfo{fullChainInfo()})
		}
	})
	for range 20 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/chain", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	wg.Wait()
}
