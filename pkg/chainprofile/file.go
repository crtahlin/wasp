// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"gopkg.in/yaml.v2"
)

// The raw types mirror the YAML schema. Every field is a pointer, so the
// loader knows which keys a file sets. Values whose form needs our own
// parsing (durations, percentages, amounts, addresses, "auto") are read as
// text: yaml.v2 keeps the text of a scalar decoded into a string, so YAML
// 1.1's reading of "off" as false does not reach them.
type rawProfile struct {
	Name      *string `yaml:"name"`
	Base      *string `yaml:"base"`
	Status    *string `yaml:"status"`
	ChainID   *int64  `yaml:"chain-id"`
	NetworkID any     `yaml:"network-id"`

	BlockTime       *rawBlockTime `yaml:"block-time"`
	BlockProduction *string       `yaml:"block-production"`
	BlockNumber     *string       `yaml:"block-number"`
	Randomness      *string       `yaml:"randomness"`
	L1DataFee       *string       `yaml:"l1-data-fee"`

	Contracts         *rawContracts         `yaml:"contracts"`
	StorageIncentives *rawStorageIncentives `yaml:"storage-incentives"`
	Tokens            *rawTokens            `yaml:"tokens"`
	Postage           *rawPostage           `yaml:"postage"`
	RPC               *rawRPC               `yaml:"rpc"`
	Transactions      *rawTransactions      `yaml:"transactions"`
	Fees              *rawFees              `yaml:"fees"`
}

type rawBlockTime struct {
	Fallback     *string  `yaml:"fallback"`
	DriftWarning *string  `yaml:"drift-warning"`
	RefuseFactor *float64 `yaml:"refuse-factor"`
}

type rawAddress struct {
	Address *string `yaml:"address"`
}

type rawPostageStamp struct {
	Address     *string `yaml:"address"`
	DeployBlock *uint64 `yaml:"deploy-block"`
}

type rawContracts struct {
	ABI                      *string           `yaml:"abi"`
	PostageStamp             *rawPostageStamp  `yaml:"postage-stamp"`
	Redistribution           *rawAddress       `yaml:"redistribution"`
	Staking                  *rawAddress       `yaml:"staking"`
	StoragePriceOracle       *rawAddress       `yaml:"storage-price-oracle"`
	SwapFactory              *string           `yaml:"swap-factory"`
	SwapPriceOracle          *string           `yaml:"swap-price-oracle"`
	ChequebookBytecodeHashes []string          `yaml:"chequebook-bytecode-hashes"`
	BytecodeHashes           map[string]string `yaml:"bytecode-hashes"`
}

type rawRevealGuard struct {
	CancelAtRemainingBlocks *uint64 `yaml:"cancel-at-remaining-blocks"`
}

type rawStorageIncentives struct {
	BlocksPerRound      *string         `yaml:"blocks-per-round"`
	PhaseCheckBlocks    *uint64         `yaml:"phase-check-blocks"`
	RevealGuard         *rawRevealGuard `yaml:"reveal-guard"`
	SampleBudgetWarning *string         `yaml:"sample-budget-warning"`
}

type rawNative struct {
	Symbol      *string `yaml:"symbol"`
	FundingHint *string `yaml:"funding-hint"`
}

type rawSwarm struct {
	Address  *string `yaml:"address"`
	Symbol   *string `yaml:"symbol"`
	Decimals *uint64 `yaml:"decimals"`
}

type rawTokens struct {
	Native *rawNative `yaml:"native"`
	Swarm  *rawSwarm  `yaml:"swarm"`
}

type rawPostage struct {
	Snapshot          *string `yaml:"snapshot"`
	ConfirmationDepth *uint64 `yaml:"confirmation-depth"`
	BatchUsableBlocks *uint64 `yaml:"batch-usable-blocks"`
	LogPageMax        *uint64 `yaml:"log-page-max"`
	LogPageMin        *uint64 `yaml:"log-page-min"`
}

type rawRPC struct {
	Endpoints         []string `yaml:"endpoints"`
	MaxBlockLag       *uint64  `yaml:"max-block-lag"`
	BlockSyncInterval *uint64  `yaml:"block-sync-interval"`
}

type rawTransactions struct {
	CancellationDepth *uint64 `yaml:"cancellation-depth"`
	MonitorPoll       *string `yaml:"monitor-poll"`
	DebugGasLimit     *uint64 `yaml:"debug-gas-limit"`
}

type rawGas struct {
	Fallback *uint64 `yaml:"fallback"`
}

type rawFees struct {
	MinimumTip *string `yaml:"minimum-tip"`
	Gas        *rawGas `yaml:"gas"`
}

// readFile reads and parses a profile file into its raw form. Unknown keys
// are refused by yaml.v2's strict mode.
func readFile(path string) (*rawProfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	var raw rawProfile
	if err := yaml.UnmarshalStrict(data, &raw); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if raw.NetworkID != nil {
		return nil, errors.New("network-id is not a profile key: it is part of the overlay derivation and stays the network-id setting")
	}
	return &raw, nil
}

// noBaseTemplate is the starting point of a file without base: the gnosis
// node-chosen values, with every chain-bound and contract-bound key at the
// default of spec section 2, or unset where the key is required.
func noBaseTemplate() Profile {
	p := Gnosis()
	p.Name = ""
	p.ChainID = 0
	p.BlockTime.Fallback = 0
	p.Randomness = ""
	p.Contracts = Contracts{ABI: ABIV094}
	p.Tokens = Tokens{
		NativeSymbol:  config.Testnet.NativeTokenSymbol,
		SwarmSymbol:   config.Testnet.SwarmTokenSymbol,
		SwarmDecimals: defaultSwarmDecimals,
	}
	p.Postage.Snapshot = SnapshotOff
	return p
}

// fromFile builds a profile from a file. Every problem it finds is
// returned; the caller turns them into a pending refusal.
func fromFile(path string) (Profile, []error) {
	raw, err := readFile(path)
	if err != nil {
		return Profile{}, []error{err}
	}

	var (
		p    Profile
		errs []error
	)
	add := func(e error) { errs = append(errs, e) }

	if raw.Base != nil {
		b, ok := Preset(*raw.Base)
		if !ok {
			return Profile{}, []error{fmt.Errorf("base: unknown preset %q, expected one of %s", *raw.Base, strings.Join(Presets(), ", "))}
		}
		p = b
	} else {
		p = noBaseTemplate()
		errs = append(errs, missingRequired(raw)...)
	}

	p.Source = SourceFile
	switch {
	case raw.Name != nil:
		p.Name = *raw.Name
	case raw.Base == nil:
		p.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if raw.Status != nil {
		p.Status = *raw.Status
	}
	if raw.ChainID != nil {
		// a base preset used on another chain does not bring its version
		// lists: that chain's compiled-in lists, or one zero entry on an
		// unknown chain, apply instead (#947, the #945 spec, section 9)
		if raw.Base != nil && *raw.ChainID != p.ChainID {
			p.Contracts.RedistributionVersions = nil
			p.Contracts.StakingVersions = nil
		}
		p.ChainID = *raw.ChainID
	}

	if bt := raw.BlockTime; bt != nil {
		if bt.Fallback != nil {
			d, err := ParseBlockTime(*bt.Fallback)
			if err != nil {
				add(fmt.Errorf("block-time.fallback: %w", err))
			} else {
				p.BlockTime.Fallback = d
			}
		}
		if bt.DriftWarning != nil {
			f, err := parsePercent(*bt.DriftWarning)
			if err != nil {
				add(fmt.Errorf("block-time.drift-warning: %w", err))
			} else {
				p.BlockTime.DriftWarning = f
			}
		}
		if bt.RefuseFactor != nil {
			p.BlockTime.RefuseFactor = *bt.RefuseFactor
		}
	}
	setStr(&p.BlockProduction, raw.BlockProduction)
	setStr(&p.BlockNumber, raw.BlockNumber)
	setStr(&p.Randomness, raw.Randomness)
	setStr(&p.L1DataFee, raw.L1DataFee)

	if c := raw.Contracts; c != nil {
		setStr(&p.Contracts.ABI, c.ABI)
		if c.PostageStamp != nil {
			if c.PostageStamp.Address != nil {
				setAddrErr(&p.Contracts.PostageStamp, *c.PostageStamp.Address, "contracts.postage-stamp.address", add)
			}
			if c.PostageStamp.DeployBlock != nil {
				p.Contracts.PostageStampDeployBlock = *c.PostageStamp.DeployBlock
			}
			// A new address with the base's deploy block would sync another
			// contract's events from the wrong block, so the block is
			// required whenever the address is set, as the
			// postage-stamp-start-block flag is with its address flag. A
			// file without base lists it with the other required keys.
			if raw.Base != nil && c.PostageStamp.Address != nil && c.PostageStamp.DeployBlock == nil {
				add(errors.New("contracts.postage-stamp.deploy-block: required when contracts.postage-stamp.address is set"))
			}
		}
		if c.Redistribution != nil && c.Redistribution.Address != nil {
			setAddrErr(&p.Contracts.Redistribution, *c.Redistribution.Address, "contracts.redistribution.address", add)
		}
		if c.Staking != nil && c.Staking.Address != nil {
			setAddrErr(&p.Contracts.Staking, *c.Staking.Address, "contracts.staking.address", add)
		}
		if c.StoragePriceOracle != nil && c.StoragePriceOracle.Address != nil {
			var a common.Address
			if setAddrErr(&a, *c.StoragePriceOracle.Address, "contracts.storage-price-oracle.address", add) {
				p.Contracts.StoragePriceOracle = &a
			}
		}
		if c.SwapFactory != nil {
			setAddrErr(&p.Contracts.SwapFactory, *c.SwapFactory, "contracts.swap-factory", add)
		}
		if c.SwapPriceOracle != nil {
			setAddrErr(&p.Contracts.SwapPriceOracle, *c.SwapPriceOracle, "contracts.swap-price-oracle", add)
		}
		if c.ChequebookBytecodeHashes != nil {
			if protectedChain(p.ChainID) {
				add(fmt.Errorf("contracts.chequebook-bytecode-hashes: cannot be set on chain %d; on chains %d and %d the built-in hashes always apply", p.ChainID, config.Mainnet.ChainID, config.Testnet.ChainID))
			}
			hashes := make([][32]byte, 0, len(c.ChequebookBytecodeHashes))
			for _, h := range c.ChequebookBytecodeHashes {
				v, err := parseHash(h)
				if err != nil {
					add(fmt.Errorf("contracts.chequebook-bytecode-hashes: %w", err))
					continue
				}
				hashes = append(hashes, v)
			}
			p.Contracts.ChequebookBytecodeHashes = hashes
		}
		if c.BytecodeHashes != nil {
			p.Contracts.BytecodeHashes = make(map[string][32]byte, len(c.BytecodeHashes))
			for name, h := range c.BytecodeHashes {
				v, err := parseHash(h)
				if err != nil {
					add(fmt.Errorf("contracts.bytecode-hashes.%s: %w", name, err))
					continue
				}
				p.Contracts.BytecodeHashes[name] = v
			}
		}
	}

	if si := raw.StorageIncentives; si != nil {
		if si.BlocksPerRound != nil {
			v, auto, err := parseBlocksPerRound(*si.BlocksPerRound)
			if err != nil {
				add(fmt.Errorf("storage-incentives.blocks-per-round: %w", err))
			} else {
				p.StorageIncentives.BlocksPerRound, p.StorageIncentives.Auto = v, auto
			}
		}
		setU64(&p.StorageIncentives.PhaseCheckBlocks, si.PhaseCheckBlocks)
		if si.RevealGuard != nil {
			setU64(&p.StorageIncentives.CancelAtRemainingBlocks, si.RevealGuard.CancelAtRemainingBlocks)
		}
		if si.SampleBudgetWarning != nil {
			f, err := parsePercent(*si.SampleBudgetWarning)
			if err != nil {
				add(fmt.Errorf("storage-incentives.sample-budget-warning: %w", err))
			} else {
				p.StorageIncentives.SampleBudgetWarning = f
			}
		}
	}

	if t := raw.Tokens; t != nil {
		if t.Native != nil {
			setStr(&p.Tokens.NativeSymbol, t.Native.Symbol)
			setStr(&p.Tokens.NativeFundingHint, t.Native.FundingHint)
		}
		if t.Swarm != nil {
			if t.Swarm.Address != nil {
				setAddrErr(&p.Tokens.SwarmAddress, *t.Swarm.Address, "tokens.swarm.address", add)
			}
			setStr(&p.Tokens.SwarmSymbol, t.Swarm.Symbol)
			setU64(&p.Tokens.SwarmDecimals, t.Swarm.Decimals)
		}
	}

	if pg := raw.Postage; pg != nil {
		setStr(&p.Postage.Snapshot, pg.Snapshot)
		setU64(&p.Postage.ConfirmationDepth, pg.ConfirmationDepth)
		setU64(&p.Postage.BatchUsableBlocks, pg.BatchUsableBlocks)
		setU64(&p.Postage.LogPageMax, pg.LogPageMax)
		setU64(&p.Postage.LogPageMin, pg.LogPageMin)
	}

	if r := raw.RPC; r != nil {
		if r.Endpoints != nil {
			p.RPC.Endpoints = append([]string(nil), r.Endpoints...)
		}
		setU64(&p.RPC.MaxBlockLag, r.MaxBlockLag)
		setU64(&p.RPC.BlockSyncInterval, r.BlockSyncInterval)
	}

	if tx := raw.Transactions; tx != nil {
		setU64(&p.Transactions.CancellationDepth, tx.CancellationDepth)
		setStr(&p.Transactions.MonitorPoll, tx.MonitorPoll)
		setU64(&p.Transactions.DebugGasLimit, tx.DebugGasLimit)
	}

	if f := raw.Fees; f != nil {
		if f.MinimumTip != nil {
			v, err := parseWei(*f.MinimumTip)
			if err != nil {
				add(fmt.Errorf("fees.minimum-tip: %w", err))
			} else {
				p.Fees.MinimumTip = v
			}
		}
		if f.Gas != nil {
			setU64(&p.Fees.GasFallback, f.Gas.Fallback)
		}
	}

	return p, errs
}

// missingRequired lists the required keys a file without base omits.
func missingRequired(raw *rawProfile) []error {
	var missing []string
	if raw.ChainID == nil {
		missing = append(missing, "chain-id")
	}
	c := raw.Contracts
	if c == nil || c.PostageStamp == nil || c.PostageStamp.Address == nil {
		missing = append(missing, "contracts.postage-stamp.address")
	}
	if c == nil || c.PostageStamp == nil || c.PostageStamp.DeployBlock == nil {
		missing = append(missing, "contracts.postage-stamp.deploy-block")
	}
	if c == nil || c.Redistribution == nil || c.Redistribution.Address == nil {
		missing = append(missing, "contracts.redistribution.address")
	}
	if c == nil || c.Staking == nil || c.Staking.Address == nil {
		missing = append(missing, "contracts.staking.address")
	}
	if raw.BlockTime == nil || raw.BlockTime.Fallback == nil {
		missing = append(missing, "block-time.fallback")
	}
	if raw.Randomness == nil {
		missing = append(missing, "randomness")
	}
	if raw.Tokens == nil || raw.Tokens.Swarm == nil || raw.Tokens.Swarm.Address == nil {
		missing = append(missing, "tokens.swarm.address")
	}
	if len(missing) == 0 {
		return nil
	}
	return []error{fmt.Errorf("a profile without base must set %s", strings.Join(missing, ", "))}
}

func setStr(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}

func setU64(dst *uint64, v *uint64) {
	if v != nil {
		*dst = *v
	}
}

func setAddrErr(dst *common.Address, s, key string, add func(error)) bool {
	a, err := parseAddress(s)
	if err != nil {
		add(fmt.Errorf("%s: %w", key, err))
		return false
	}
	*dst = a
	return true
}
