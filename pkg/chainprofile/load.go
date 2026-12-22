// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/log"
)

// MaxConfirmationDepth is the largest postage.confirmation-depth accepted;
// it equals pkg/postage/listener's MaxConfirmationDepth.
const MaxConfirmationDepth = 64

// Flags are the existing settings that override a profile key. A pointer
// is nil when the setting is not set. The address settings follow today's
// rule: an empty value means not set.
type Flags struct {
	// BlockTime is the block-time setting's text when it is set.
	BlockTime *string
	// BlockTimeValue is the block-time setting's text whether it is set or
	// not (its default otherwise). A network ID without a fixed chain builds
	// its fallback block time from it, as before profiles.
	BlockTimeValue string

	BlockSyncInterval        *uint64
	PostageConfirmationDepth *uint64
	PostageSyncBlockRange    *uint64
	SkipPostageSnapshot      *bool
	PostageStampAddress      string
	PostageStampStartBlock   uint64
	RedistributionAddress    string
	StakingAddress           string
	BzzTokenAddress          string
	// SwapFactoryAddress and SwapPriceOracleAddress are only logged here:
	// the node keeps reading them as before, unvalidated.
	SwapFactoryAddress     string
	SwapPriceOracleAddress string
	MinimumGasTipCap       *uint64
	GasLimitFallback       *uint64
	// BlocksPerRound is redistribution-blocks-per-round when it is set: a
	// positive integer or auto (#903).
	BlocksPerRound *string
	// PhaseCheckBlocks is storage-incentives-phase-check-blocks when it
	// is set (#903). Its bound depends on the round length and is checked
	// where the storage incentives are set up.
	PhaseCheckBlocks *uint64
	RPCEndpoints     []string
}

// Options select and resolve a profile.
type Options struct {
	// Setting is the chain-profile setting: empty, a preset name or a
	// file path.
	Setting   string
	NetworkID uint64
	Flags     Flags
}

// Result is a resolved profile and what loading it found.
type Result struct {
	// Profile is the profile the node uses. When loading the selected
	// profile was refused, it is the profile the network ID selects, with
	// the flags applied.
	Profile Profile
	// Fallback is the profile the network ID selects, with the flags
	// applied. A start refused by the chain-ID check (check 1) is built
	// from it until the refusal is raised.
	Fallback Profile
	// Pending is every refusal found while loading, or nil. The node
	// raises it after its early reveal has started (spec section 12), so
	// that a reveal owed at a refused restart is still sent.
	Pending error
	// LotteryPending is a refusal that applies only to a node that runs
	// the storage incentives, or nil: a malformed redistribution-address,
	// which the node checked only there before profiles.
	LotteryPending error
}

// RefusalError marks a refusal found while loading the chain profile.
type RefusalError struct {
	Errs []error
}

func (e *RefusalError) Error() string {
	msgs := make([]string, 0, len(e.Errs))
	for _, err := range e.Errs {
		msgs = append(msgs, err.Error())
	}
	return "chain profile: " + strings.Join(msgs, "; ")
}

// Unwrap returns the individual refusals.
func (e *RefusalError) Unwrap() []error { return e.Errs }

// ForNetworkID returns the profile a network ID selects when chain-profile
// is not set (spec section 2): gnosis on 1, sepolia on 10, sepolia with the
// given fallback block time on 5, and custom with it on any other.
func ForNetworkID(networkID uint64, fallback time.Duration) Profile {
	var p Profile
	switch networkID {
	case config.Mainnet.NetworkID:
		p = Gnosis()
	case config.Testnet.NetworkID:
		p = Sepolia()
	case stagingNetworkID:
		p = Sepolia()
		p.BlockTime.Fallback = fallback
	default:
		p = custom(fallback)
	}
	p.Source = SourceNetworkID
	return p
}

// Load selects, reads and resolves the chain profile. It never fails: a
// problem is returned in Result.Pending, with today's value in place of
// what was refused. Info and warning lines go to logger.
func Load(logger log.Logger, o Options) Result {
	var refusals []error
	refuse := func(err error) { refusals = append(refusals, err) }

	// The fallback block time a network ID without a fixed chain builds
	// from the block-time setting.
	networkFallback := DefaultFlagBlockTime
	if d, err := ParseBlockTime(o.Flags.BlockTimeValue); err == nil && CheckBlockTimeRange(d) == nil {
		networkFallback = d
	}
	selected := ForNetworkID(o.NetworkID, networkFallback)

	chosen := selected
	switch setting := strings.TrimSpace(o.Setting); {
	case setting == "":
	case isPreset(setting):
		p, _ := Preset(setting)
		p.Source = SourcePreset
		chosen = p
	default:
		p, errs := fromFile(setting)
		if len(errs) == 0 {
			errs = validate(p)
		}
		if len(errs) > 0 {
			for _, err := range errs {
				refuse(fmt.Errorf("%s: %w", setting, err))
			}
		} else {
			chosen = p
		}
	}

	profile, flagRefusals, lotteryRefusals := applyFlags(logger, chosen, o.NetworkID, o.Flags, true)
	refusals = append(refusals, flagRefusals...)
	fallback, _, _ := applyFlags(logger, selected, o.NetworkID, o.Flags, false)

	warn(logger, profile, o.NetworkID)

	res := Result{Profile: profile, Fallback: fallback}
	if len(refusals) > 0 {
		res.Pending = &RefusalError{Errs: refusals}
	}
	if len(lotteryRefusals) > 0 {
		res.LotteryPending = &RefusalError{Errs: lotteryRefusals}
	}
	return res
}

func isPreset(name string) bool {
	_, ok := Preset(name)
	return ok
}

// validate checks the values a profile file states.
func validate(p Profile) []error {
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	add(oneOf("status", p.Status, StatusAccepted, StatusProposed))
	add(oneOf("block-production", p.BlockProduction, "regular", "on-demand"))
	add(oneOf("block-number", p.BlockNumber, "own-chain", "parent-chain"))
	if p.BlockNumber == "parent-chain" {
		add(errors.New("block-number: parent-chain is refused: the contracts' rounds would not follow this chain's block numbers"))
	}
	add(oneOf("randomness", p.Randomness, "beacon", "l1-origin", "sequencer", "constant"))
	add(oneOf("l1-data-fee", p.L1DataFee, "none", "op-stack"))
	add(oneOf("postage.snapshot", p.Postage.Snapshot, SnapshotEmbedded, SnapshotOff))
	add(oneOf("transactions.monitor-poll", p.Transactions.MonitorPoll, monitorPollConfigured, monitorPollMeasured))
	add(validateABIName(p.Contracts.ABI))
	errs = append(errs, validateVersions(p)...)
	if d := p.Postage.ConfirmationDepth; d < 1 || d > MaxConfirmationDepth {
		add(fmt.Errorf("postage.confirmation-depth %d: must be a number from 1 to %d", d, MaxConfirmationDepth))
	}
	if p.BlockTime.Fallback == 0 {
		add(errors.New("block-time.fallback: must not be 0"))
	} else {
		add(CheckBlockTimeRange(p.BlockTime.Fallback))
	}
	if p.BlockTime.DriftWarning <= 0 {
		add(errors.New("block-time.drift-warning: must be above 0%"))
	}
	if p.ChainID <= 0 {
		add(fmt.Errorf("chain-id %d: must be a positive chain ID", p.ChainID))
	}
	// A factor of 1 or less would refuse a node whose block time is
	// exactly right as soon as the chain's mean moves at all (#907).
	if f := p.BlockTime.RefuseFactor; f < 0 || (f > 0 && f <= 1) || math.IsNaN(f) || math.IsInf(f, 0) {
		add(fmt.Errorf("block-time.refuse-factor %g: must be 0, which turns the check off, or above 1", f))
	}
	for name := range p.Contracts.BytecodeHashes {
		if !slices.Contains(BytecodeHashNames(), name) {
			add(fmt.Errorf("contracts.bytecode-hashes.%s: not a contract the start check reads; use %s", name, strings.Join(BytecodeHashNames(), ", ")))
		}
	}
	return errs
}

// validateABIName checks contracts.abi. It is empty only when the file
// carries its own versions list, whose entries name their ABIs.
func validateABIName(name string) error {
	if name == "" {
		return nil
	}
	if _, ok := RedistributionABI(name); !ok {
		return fmt.Errorf("contracts.abi: %q is not supported by this build; accepted: %s (#904)", name, strings.Join(ABINames(), ", "))
	}
	return nil
}

// validateVersions checks a file's version lists against the chain it
// names (#948, the #945 spec, sections 5 and 9, and the #914 spec,
// section 1, rules V2 and V3). On a chain config.GetByChainID knows, a
// list of the compiled-in length loads as before, a shorter one is
// refused, and a longer one must start with the compiled-in list (V3). A
// staking entry other than version 0 must start at a switch point of the
// redistribution list (V2): the running Redistribution's Stakes() cannot
// change, so a staking contract that starts anywhere else would never be
// the one the game reads. The top-level contracts.abi sets the ABI of a
// one-entry list only; on a list with later versions it must name version
// 0's ABI.
func validateVersions(p Profile) []error {
	var errs []error
	compiled, known := config.GetByChainID(p.ChainID)
	c := p.Contracts
	if known {
		errs = append(errs, extendsCompiled("contracts.redistribution.versions", c.RedistributionVersions, compiled.RedistributionVersions, p.ChainID)...)
		errs = append(errs, extendsCompiled("contracts.staking.versions", c.StakingVersions, compiled.StakingVersions, p.ChainID)...)
	}
	redistribution := c.RedistributionVersions
	if len(redistribution) == 0 {
		redistribution = compiled.RedistributionVersions
	}
	errs = append(errs, stakingAtSwitchPoints(c.StakingVersions, redistribution)...)
	if abi, ok := RedistributionABI(c.ABI); ok && len(redistribution) > 1 && abi != redistribution[0].ABI {
		errs = append(errs, fmt.Errorf("contracts.abi: %q applies only to a one-entry redistribution list; the list on chain %d has later versions, and its version 0 uses %s", c.ABI, p.ChainID, redistributionABIName(redistribution[0].ABI)))
	}
	// an entry that starts a new round length must fit both lengths
	// (rule V4), and needs a stated epoch 0 length (ErrAutoWithEpochs)
	if len(c.RedistributionVersions) > 0 && config.ValidateContractVersions(c.RedistributionVersions) == nil {
		switch {
		case p.StorageIncentives.Auto && len(config.LaterEpochs(c.RedistributionVersions)) > 0:
			errs = append(errs, ErrAutoWithEpochs)
		case !p.StorageIncentives.Auto:
			if _, err := config.ScheduleOf(p.StorageIncentives.BlocksPerRound, c.RedistributionVersions); err != nil {
				errs = append(errs, fmt.Errorf("contracts.redistribution.versions: %w", err))
			}
		}
	}
	return errs
}

// extendsCompiled is rule V3 for one list on a known chain. A list of the
// compiled-in length loads with any addresses, as before (#947, #948); a
// shorter one would drop a compiled-in switch and is refused; a longer one
// must start with the compiled-in list, with the same addresses and switch
// points, where a zero address is filled from the compiled-in entry. An
// entry beyond the compiled-in length has nothing to fill it from, so a
// zero address there is refused (ValidateContractVersions refuses it at
// every index above 0).
func extendsCompiled(key string, list, compiled []config.ContractVersion, chainID int64) []error {
	n := len(list)
	switch {
	case n == 0 || n == len(compiled):
		return nil
	case n < len(compiled):
		return []error{fmt.Errorf("%s: %d entries, but chain %d has %d compiled-in versions; a list on a known chain must have at least the compiled-in length", key, n, chainID, len(compiled))}
	}
	for i, want := range compiled {
		got := list[i]
		if got.FromRound != want.FromRound || got.FromBlock != want.FromBlock || (got.Address != (common.Address{}) && got.Address != want.Address) {
			return []error{fmt.Errorf("%s[%d]: a list longer than chain %d's compiled-in list must start with the compiled-in list; this entry is %s from round %d, the compiled-in one is %s from round %d",
				key, i, chainID, got.Address, got.FromRound, want.Address, want.FromRound)}
		}
	}
	return nil
}

// stakingAtSwitchPoints is rule V2: every staking entry other than version
// 0 starts at a switch point of the redistribution list, in the same form
// and with the same value: a from-round entry at a from-round switch point,
// a from-block entry at a from-block switch point with the same round
// length (#1026).
func stakingAtSwitchPoints(staking, redistribution []config.ContractVersion) []error {
	var rounds, blocks []uint64
	lengthAt := make(map[uint64]uint64)
	for i := 1; i < len(redistribution); i++ {
		if r := redistribution[i]; r.FromBlock != 0 {
			blocks = append(blocks, r.FromBlock)
			lengthAt[r.FromBlock] = r.RoundLength
		} else {
			rounds = append(rounds, r.FromRound)
		}
	}
	const startsOnly = "a staking contract can only start where a new redistribution contract starts"
	var errs []error
	for i := 1; i < len(staking); i++ {
		v := staking[i]
		if v.FromBlock != 0 {
			switch {
			case slices.Contains(blocks, v.FromBlock) && lengthAt[v.FromBlock] == v.RoundLength:
			case slices.Contains(blocks, v.FromBlock):
				errs = append(errs, fmt.Errorf("contracts.staking.versions[%d]: from block %d with round-length %d, but the redistribution entry from that block gives round-length %d", i, v.FromBlock, v.RoundLength, lengthAt[v.FromBlock]))
			case len(blocks) == 0:
				errs = append(errs, fmt.Errorf("contracts.staking.versions[%d]: from block %d, but the redistribution list has no from-block switch point; %s", i, v.FromBlock, startsOnly))
			default:
				errs = append(errs, fmt.Errorf("contracts.staking.versions[%d]: from block %d is not a switch point of the redistribution list; %s; the nearest redistribution switch point is block %d", i, v.FromBlock, startsOnly, nearest(blocks, v.FromBlock)))
			}
			continue
		}
		round := v.FromRound
		switch {
		case slices.Contains(rounds, round):
		case len(rounds) == 0:
			errs = append(errs, fmt.Errorf("contracts.staking.versions[%d]: from round %d, but the redistribution list has no from-round switch point; %s", i, round, startsOnly))
		default:
			errs = append(errs, fmt.Errorf("contracts.staking.versions[%d]: from round %d is not a switch point of the redistribution list; %s; the nearest redistribution switch point is round %d", i, round, startsOnly, nearest(rounds, round)))
		}
	}
	return errs
}

// nearest is the value of points closest to v, the lower one on a tie.
// points is not empty.
func nearest(points []uint64, v uint64) uint64 {
	dist := func(a uint64) uint64 {
		if a > v {
			return a - v
		}
		return v - a
	}
	best := points[0]
	for _, p := range points[1:] {
		if d, b := dist(p), dist(best); d < b || (d == b && p < best) {
			best = p
		}
	}
	return best
}

// ErrAutoWithEpochs refuses blocks-per-round auto next to a redistribution
// entry with from-block (#1026). A node started after such an entry's
// block could not learn epoch 0's length from the contracts any more, and
// without it the node does not know the length of the rounds it committed
// before, so it would not commit at all; a stated length has no such gap.
var ErrAutoWithEpochs = errors.New("storage-incentives.blocks-per-round: auto is refused when a contracts.redistribution entry gives from-block; state the round length of the rounds before the first from-block (#1026)")

// BytecodeHashNames are the contract names contracts.bytecode-hashes
// takes: the contracts the start check scans (#907, spec section 12).
func BytecodeHashNames() []string {
	return []string{"postage-stamp", "redistribution", "staking", "storage-price-oracle"}
}

// applyFlags applies the existing settings to a profile. With log set, it
// logs every override that changes a value, once, with both values. The
// third result holds the refusals that apply only when the storage
// incentives run.
func applyFlags(logger log.Logger, p Profile, networkID uint64, f Flags, logOverrides bool) (Profile, []error, []error) {
	var refusals, lotteryRefusals []error
	override := func(key string, from, to any) {
		if logOverrides && fmt.Sprint(from) != fmt.Sprint(to) {
			logger.Info("chain profile value overridden by flag", "key", key, "profile_value", from, "flag_value", to)
		}
	}

	if f.BlockTime != nil {
		d, err := ParseBlockTime(*f.BlockTime)
		switch {
		case err != nil:
			refusals = append(refusals, fmt.Errorf("block-time: %w", err))
			p.BlockTime.Fallback, p.BlockTime.Explicit = NetworkBlockTime(networkID), false
		case d == 0:
			// 0 means not set, as before profiles. A network ID without a
			// fixed chain already built its fallback from it.
		case CheckBlockTimeRange(d) != nil:
			refusals = append(refusals, fmt.Errorf("block-time: %w", CheckBlockTimeRange(d)))
			p.BlockTime.Fallback, p.BlockTime.Explicit = NetworkBlockTime(networkID), false
		default:
			override("block-time.fallback", p.BlockTime.Fallback, d)
			p.BlockTime.Fallback, p.BlockTime.Explicit = d, true
		}
	}
	if f.BlockSyncInterval != nil {
		override("rpc.block-sync-interval", p.RPC.BlockSyncInterval, *f.BlockSyncInterval)
		p.RPC.BlockSyncInterval = *f.BlockSyncInterval
	}
	if f.PostageConfirmationDepth != nil {
		// Its range is checked where it is used (validatePostageConfirmationDepth
		// in pkg/node), as before profiles.
		override("postage.confirmation-depth", p.Postage.ConfirmationDepth, *f.PostageConfirmationDepth)
		p.Postage.ConfirmationDepth = *f.PostageConfirmationDepth
	}
	if f.PostageSyncBlockRange != nil {
		override("postage.log-page-max", p.Postage.LogPageMax, *f.PostageSyncBlockRange)
		p.Postage.LogPageMax = *f.PostageSyncBlockRange
	}
	if f.SkipPostageSnapshot != nil {
		snap := SnapshotEmbedded
		if *f.SkipPostageSnapshot {
			snap = SnapshotOff
		}
		override("postage.snapshot", p.Postage.Snapshot, snap)
		p.Postage.Snapshot = snap
	}
	if f.PostageStampAddress != "" {
		switch a, err := parseAddress(f.PostageStampAddress); {
		case err != nil:
			refusals = append(refusals, errors.New("malformed postage stamp address"))
		case f.PostageStampStartBlock == 0:
			refusals = append(refusals, errors.New("postage contract start block option not provided"))
		default:
			override("contracts.postage-stamp", fmt.Sprintf("%s@%d", p.Contracts.PostageStamp, p.Contracts.PostageStampDeployBlock), fmt.Sprintf("%s@%d", a, f.PostageStampStartBlock))
			p.Contracts.PostageStamp, p.Contracts.PostageStampDeployBlock = a, f.PostageStampStartBlock
		}
	}
	setAddr := func(key, value, malformed string, dst *common.Address, refused *[]error) {
		if value == "" {
			return
		}
		a, err := parseAddress(value)
		if err != nil {
			*refused = append(*refused, errors.New(malformed))
			return
		}
		override(key, *dst, a)
		*dst = a
	}
	// Before profiles a malformed redistribution-address refused only a
	// node that runs the storage incentives, and the staking, postage and
	// bzz token addresses refused every node; that stays so.
	setAddr("contracts.redistribution", f.RedistributionAddress, "malformed redistribution contract address", &p.Contracts.Redistribution, &lotteryRefusals)
	setAddr("contracts.staking", f.StakingAddress, "malformed staking contract address", &p.Contracts.Staking, &refusals)
	setAddr("tokens.swarm.address", f.BzzTokenAddress, "malformed bzz token address", &p.Tokens.SwarmAddress, &refusals)
	if f.SwapFactoryAddress != "" {
		override("contracts.swap-factory", p.Contracts.SwapFactory, f.SwapFactoryAddress)
	}
	if f.SwapPriceOracleAddress != "" {
		override("contracts.swap-price-oracle", p.Contracts.SwapPriceOracle, f.SwapPriceOracleAddress)
	}
	if f.MinimumGasTipCap != nil {
		override("fees.minimum-tip", p.Fees.MinimumTip, *f.MinimumGasTipCap)
		p.Fees.MinimumTip = *f.MinimumGasTipCap
	}
	if f.GasLimitFallback != nil {
		override("fees.gas.fallback", p.Fees.GasFallback, *f.GasLimitFallback)
		p.Fees.GasFallback = *f.GasLimitFallback
	}
	if f.BlocksPerRound != nil {
		v, auto, err := parseBlocksPerRound(*f.BlocksPerRound)
		switch {
		case err != nil:
			refusals = append(refusals, fmt.Errorf("redistribution-blocks-per-round: %w", err))
		default:
			override("storage-incentives.blocks-per-round", blocksPerRoundText(p.StorageIncentives), blocksPerRoundText(StorageIncentives{BlocksPerRound: v, Auto: auto}))
			p.StorageIncentives.BlocksPerRound, p.StorageIncentives.Auto = v, auto
		}
	}
	if f.PhaseCheckBlocks != nil {
		override("storage-incentives.phase-check-blocks", p.StorageIncentives.PhaseCheckBlocks, *f.PhaseCheckBlocks)
		p.StorageIncentives.PhaseCheckBlocks = *f.PhaseCheckBlocks
	}
	if len(f.RPCEndpoints) > 0 {
		// Endpoint URLs often carry API keys, so only their number is logged.
		override("rpc.endpoints", fmt.Sprintf("%d endpoints", len(p.RPC.Endpoints)), fmt.Sprintf("%d endpoints", len(f.RPCEndpoints)))
		p.RPC.Endpoints = append([]string(nil), f.RPCEndpoints...)
	}
	return p, refusals, lotteryRefusals
}

// warn logs what an operator should know about the resolved profile.
func warn(logger log.Logger, p Profile, networkID uint64) {
	if p.Status == StatusProposed {
		logger.Warning("chain profile values are proposals that have not been measured on the chain yet (#908)", "profile", p.Name)
	}
	if want := NetworkChainID(networkID); (networkID == config.Mainnet.NetworkID || networkID == config.Testnet.NetworkID) &&
		p.ChainID != FromEndpoint && p.ChainID != want {
		logger.Warning("chain profile is for another chain than this network ID uses; moving a node to another chain is a network decision, not a node decision",
			"profile", p.Name, "chain_id", p.ChainID, "network_id", networkID, "network_chain_id", want)
	}
	if keys := notApplied(p); len(keys) > 0 {
		logger.Warning("chain profile values not applied by this build", "profile", p.Name, "values", strings.Join(keys, ", "))
	}
}

// notApplied lists the profile values this build carries but does not
// read yet, where they differ from what the node does, each with the issue
// that will read it.
func notApplied(p Profile) []string {
	g := Gnosis()
	var out []string
	check := func(differs bool, key string, value any, issue string) {
		if differs {
			out = append(out, fmt.Sprintf("%s=%v (#%s)", key, value, issue))
		}
	}
	check(p.BlockProduction != g.BlockProduction, "block-production", p.BlockProduction, "906")
	check(p.Randomness != g.Randomness, "randomness", p.Randomness, "906")
	check(p.L1DataFee != g.L1DataFee, "l1-data-fee", p.L1DataFee, "906")
	check(p.Postage.BatchUsableBlocks != g.Postage.BatchUsableBlocks, "postage.batch-usable-blocks", p.Postage.BatchUsableBlocks, "904")
	check(p.RPC.MaxBlockLag != g.RPC.MaxBlockLag, "rpc.max-block-lag", p.RPC.MaxBlockLag, "904")
	check(p.Transactions.CancellationDepth != g.Transactions.CancellationDepth, "transactions.cancellation-depth", p.Transactions.CancellationDepth, "904")
	check(p.Transactions.MonitorPoll != g.Transactions.MonitorPoll, "transactions.monitor-poll", p.Transactions.MonitorPoll, "904")
	check(p.Transactions.DebugGasLimit != g.Transactions.DebugGasLimit, "transactions.debug-gas-limit", p.Transactions.DebugGasLimit, "909")

	// The token names and the funding hint are read from the chain ID
	// until #904, so they count as applied when they equal what the chain
	// ID gives today.
	if p.ChainID != FromEndpoint {
		today, _ := config.GetByChainID(p.ChainID)
		check(p.Tokens.NativeSymbol != today.NativeTokenSymbol, "tokens.native.symbol", p.Tokens.NativeSymbol, "904")
		check(p.Tokens.SwarmSymbol != today.SwarmTokenSymbol, "tokens.swarm.symbol", p.Tokens.SwarmSymbol, "904")
		check(p.Tokens.NativeFundingHint != fundingHintToday(p.ChainID), "tokens.native.funding-hint", p.Tokens.NativeFundingHint, "904")
	}
	return out
}

func fundingHintToday(chainID int64) string {
	switch chainID {
	case config.Mainnet.ChainID:
		return mainnetFundingHint
	case config.Testnet.ChainID:
		return testnetFundingHint
	default:
		return ""
	}
}

// blocksPerRoundText is the round length setting as an operator writes it.
func blocksPerRoundText(si StorageIncentives) string {
	if si.Auto {
		return "auto"
	}
	return fmt.Sprint(si.BlocksPerRound)
}
