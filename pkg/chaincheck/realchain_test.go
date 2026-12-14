// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build realchain

package chaincheck_test

// The start checks against today's deployments on Gnosis Chain and
// Sepolia, read-only: no transaction is sent (spec section
// "Measurement", checks 2 and 3; #907). The endpoints come from the
// environment, so that no URL, which may carry a key, is written here:
//
//	WASP_RPC_GNOSIS=<url> WASP_RPC_SEPOLIA=<url> \
//	  go test -tags realchain -count=1 -v -run TestRealChain ./pkg/chaincheck/

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	sio "github.com/ethersphere/go-storage-incentives-abi/abi"
)

func TestRealChain(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		cfg       config.ChainConfig
	}{
		{"gnosis", "WASP_RPC_GNOSIS", config.Mainnet},
		{"sepolia", "WASP_RPC_SEPOLIA", config.Testnet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := os.Getenv(tc.env)
			if url == "" {
				t.Skipf("%s not set", tc.env)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			c, err := ethclient.DialContext(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			chainID, err := c.ChainID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if chainID.Int64() != tc.cfg.ChainID {
				t.Fatalf("chain %d, want %d", chainID, tc.cfg.ChainID)
			}
			head, err := c.HeaderByNumber(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			abis := chaincheck.ABIs{
				PostageStamp:   abiutil.MustParseABI(tc.cfg.PostageStampABI),
				Redistribution: abiutil.MustParseABI(tc.cfg.RedistributionABI),
				Staking:        abiutil.MustParseABI(tc.cfg.StakingABI),
				PriceOracle:    abiutil.MustParseABI(sio.MainnetPriceOracleABI),
			}
			o := chaincheck.StartOptions{
				Backend: c,
				Addresses: chaincheck.Addresses{
					PostageStamp:   tc.cfg.PostageStampAddress,
					Redistribution: tc.cfg.RedistributionAddress,
					Staking:        tc.cfg.StakingAddress,
					Token:          tc.cfg.TokenContractAddress,
				},
				ABIs:     abis,
				Lottery:  true,
				Logger:   log.Noop,
				Failures: chaincheck.NewFailures(),
			}
			res, err := chaincheck.Start(ctx, o)
			t.Logf("chain %d, head %d, base fee %v", chainID, head.Number, head.BaseFee)
			t.Logf("passed %v, not read %v, refusal %v", res.Passed, res.NotRead, err)
			if err != nil || len(res.NotRead) != 0 || strings.Join(res.Passed, ",") != "contracts,contract-links,fee-model" {
				t.Fatalf("today's deployment did not pass every start check")
			}

			// the code, its hash and the selectors found, per contract
			oracle := common.HexToAddress(sio.MainnetPriceOracleAddress)
			if tc.name == "sepolia" {
				oracle = common.HexToAddress(sio.TestnetPriceOracleAddress)
			}
			for _, x := range []struct {
				name string
				addr common.Address
			}{
				{chaincheck.ContractPostageStamp, tc.cfg.PostageStampAddress},
				{chaincheck.ContractRedistribution, tc.cfg.RedistributionAddress},
				{chaincheck.ContractStaking, tc.cfg.StakingAddress},
				{chaincheck.ContractStoragePriceOracle, oracle},
			} {
				code, err := c.CodeAt(ctx, x.addr, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s %s: %d bytes, keccak256 %s, functions %d", x.name, x.addr, len(code), crypto.Keccak256Hash(code), len(chaincheck.CalledFunctions(x.name)))
			}

			// negative control 1: a selector the code does not carry is
			// reported missing
			code, err := c.CodeAt(ctx, tc.cfg.StakingAddress, nil)
			if err != nil {
				t.Fatal(err)
			}
			absent := map[string][4]byte{"absent()": {0xde, 0xad, 0xbe, 0xef}}
			if missing := chaincheck.MissingSelectors(code, absent); len(missing) != 1 {
				t.Fatalf("an absent selector was not reported missing: %v", missing)
			}
			t.Logf("negative control 1: %v reported missing in the Staking code", absent)

			// negative control 2: Staking's address given as the postage
			// stamp contract is refused by check 2
			wrong := o
			wrong.Addresses.PostageStamp = tc.cfg.StakingAddress
			wrong.Failures = chaincheck.NewFailures()
			_, err = chaincheck.Start(ctx, wrong)
			if err == nil || !strings.Contains(err.Error(), "createBatch(") {
				t.Fatalf("Staking's code passed as PostageStamp: %v", err)
			}
			t.Logf("negative control 2: %s", firstLine(err))

			// negative control 3: a wrong token is refused by check 3
			wrong = o
			wrong.Addresses.Token = common.HexToAddress("0x000000000000000000000000000000000000dEaD")
			wrong.Failures = chaincheck.NewFailures()
			_, err = chaincheck.Start(ctx, wrong)
			if err == nil || !strings.Contains(err.Error(), "bzzToken()") {
				t.Fatalf("a wrong token passed: %v", err)
			}
			t.Logf("negative control 3: %s", firstLine(err))
		})
	}
}

func firstLine(err error) string {
	s := fmt.Sprint(err)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
