// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chaincheck

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
)

// HeaderSpan is how many blocks apart check 12 reads its two headers.
const HeaderSpan = 100

// Backend is what the start checks read from the chain.
type Backend interface {
	HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error)
	CodeAt(ctx context.Context, account common.Address, blockNumber *big.Int) ([]byte, error)
	CallContract(ctx context.Context, call ethereum.CallMsg, blockNumber *big.Int) ([]byte, error)
}

// Addresses are the contract and token addresses the node uses.
type Addresses struct {
	PostageStamp   common.Address
	Redistribution common.Address
	Staking        common.Address
	// Token is the BZZ token. A zero address is not compared: the node
	// refuses it later, as before these checks, with its own message.
	Token common.Address
	// StoragePriceOracle is contracts.storage-price-oracle, nil when not
	// set; the storage PriceOracle is then the one
	// Redistribution.OracleContract() names.
	StoragePriceOracle *common.Address
}

// ABIs are the contract ABIs the node uses.
type ABIs struct {
	PostageStamp   abi.ABI
	Redistribution abi.ABI
	Staking        abi.ABI
	PriceOracle    abi.ABI
}

// StartOptions configure the start checks.
type StartOptions struct {
	Backend   Backend
	Addresses Addresses
	ABIs      ABIs
	// BytecodeHashes is contracts.bytecode-hashes: the keccak256 of a
	// contract's runtime code, by the names of ScannedContracts.
	BytecodeHashes map[string][32]byte
	// Lottery is set on a full node that runs the storage incentives: it
	// checks all four contracts and makes all seven reads of check 3.
	// Other nodes check PostageStamp and Staking and read only the two
	// bzzToken() answers.
	Lottery bool
	// BlockTime is the configured block time; check 12 runs only when it
	// is explicit and RefuseFactor is not 0.
	BlockTime         time.Duration
	BlockTimeExplicit bool
	RefuseFactor      float64
	// MaxHeadAge, when not 0, is how old the latest header may be: with an
	// older one the endpoint is still syncing, its head can be below the
	// EIP-1559 fork or the contracts' deployment, and every check is
	// reported as not read instead of refusing a correct profile. The node
	// waits for a synced endpoint before the checks, so this only guards
	// against an endpoint that falls behind again in between.
	MaxHeadAge time.Duration
	// Now is the clock for MaxHeadAge; nil is time.Now.
	Now func() time.Time
	// Head, when not nil, is the latest header the caller already read;
	// the checks then do not read it again (#947).
	Head *types.Header
	// OtherRedistribution are the listed Redistribution versions other
	// than Addresses.Redistribution, the one of the head's round (#947).
	// Each is checked like it, code, selectors and links, but a
	// disagreement only logs an error, counts a failure and adds a
	// warning; it never refuses the start.
	OtherRedistribution []ContractRef
	Logger              log.Logger
	Failures            *Failures
	// OnOutcome, when not nil, is called as a check's outcome moves up in
	// the run of the active version, with OutcomePassed, OutcomeNotRead or
	// OutcomeRefused, in the order the checks run and before Start
	// returns. It is not called from the warn-only runs of the other
	// Redistribution versions. GET /chain shows the outcomes while the
	// checks run (#916).
	OnOutcome func(check, outcome string)
}

// The outcomes of a check, as OnOutcome and GET /chain name them (#916).
// OutcomeDisagreed is the overlay check's (check 7), which disagrees
// without refusing; OutcomeNotRun is a check that has not run (yet).
const (
	OutcomePassed    = "passed"
	OutcomeNotRead   = "not-read"
	OutcomeDisagreed = "disagreed"
	OutcomeRefused   = "refused"
	OutcomeNotRun    = "not-run"
)

// ContractRef is one more Redistribution version to check warn-only.
type ContractRef struct {
	Address common.Address
	ABI     abi.ABI
	// BytecodeHash, when not nil, is the pinned code hash that applies to
	// this version: contracts.bytecode-hashes.redistribution pins
	// version 0 only.
	BytecodeHash *[32]byte
	// Staking is the staking contract of this version's contract set,
	// which its Stakes() must answer (#1025); zero means
	// Addresses.Staking. StakingABI is that contract's ABI.
	Staking    common.Address
	StakingABI abi.ABI
}

// RedistributionLink is what the start checks found for one
// Redistribution version's links (#1025, the #914 spec, section 1).
type RedistributionLink struct {
	Redistribution common.Address
	// Staking is the staking contract of the version's contract set.
	Staking common.Address
	// StakesAgreed is set when Stakes() was read and answered Staking.
	StakesAgreed bool
	// Disagreed is set when any link read of the version answered
	// another address than its set's contract.
	Disagreed bool
}

// Result is what the start checks found.
type Result struct {
	// Passed lists the checks that ran and passed, NotRead those whose
	// reads failed, in the order of spec section 12.
	Passed  []string
	NotRead []string
	// MeasuredBlockTime is the mean block time check 12 measured, 0 when
	// it did not measure.
	MeasuredBlockTime time.Duration
	// Warnings are the disagreements of the warn-only checks of the other
	// Redistribution versions (#947).
	Warnings []string
	// StoragePriceOracle is the address Redistribution.OracleContract()
	// answered in check 3 of the active version; nil when the read was not
	// made or failed (#916).
	StoragePriceOracle *common.Address
	// Links holds the link outcome of every Redistribution version
	// checked, the active one first; empty on a node that does not run
	// the storage incentives (#1025).
	Links []RedistributionLink
}

// RefusalError is a start refusal of one check.
type RefusalError struct {
	Check string
	Msg   string
}

func (e *RefusalError) Error() string { return "chain check " + e.Check + ": " + e.Msg }

type outcome int

const (
	passed outcome = iota + 1
	notRead
	disagreed
)

type run struct {
	o        StartOptions
	state    map[string]outcome
	refusals []error
	// warnOnly turns a refusal into a warning: an error line, a counted
	// failure and an entry in warnings, never a refusal (#947).
	warnOnly bool
	warnings []string
	// oracle is what Redistribution.OracleContract() answered in links
	oracle *common.Address
	// stakesAgreed is set when Redistribution.Stakes() answered the
	// configured staking contract, linksDisagreed when any link read
	// disagreed (#1025)
	stakesAgreed   bool
	linksDisagreed bool
}

func (r *run) set(check string, o outcome) {
	if o > r.state[check] {
		r.state[check] = o
		if !r.warnOnly && r.o.OnOutcome != nil {
			r.o.OnOutcome(check, o.name())
		}
	}
}

// name is the outcome's name for OnOutcome; a disagreement in a run that
// is not warn-only refuses the start.
func (o outcome) name() string {
	switch o {
	case passed:
		return OutcomePassed
	case notRead:
		return OutcomeNotRead
	default:
		return OutcomeRefused
	}
}

func (r *run) pass(check string) { r.set(check, passed) }

func (r *run) refusef(check, format string, args ...any) {
	r.o.Failures.Fail(check)
	msg := fmt.Sprintf(format, args...)
	if check == ContractLinks {
		r.linksDisagreed = true
	}
	if r.warnOnly {
		r.o.Logger.Error(nil, "chain check of a listed redistribution contract version other than the current one disagrees; the node starts", "check", check, "reason", msg)
		r.warnings = append(r.warnings, "chain check "+check+": "+msg)
		return
	}
	r.set(check, disagreed)
	r.refusals = append(r.refusals, &RefusalError{Check: check, Msg: msg})
}

// unreadf records a failed read: today's behaviour is kept, so the node
// starts, with an error logged (spec section 12, "When a read fails").
func (r *run) unreadf(check, format string, args ...any) {
	r.set(check, notRead)
	r.o.Logger.Error(nil, "chain check could not be read; the node starts as it did before this check", "check", check, "reason", fmt.Sprintf(format, args...))
}

// Start runs checks 9, 12, 2 and 3 of spec section 12 at start. The error
// joins one *RefusalError per disagreement; a read that fails refuses
// nothing.
func Start(ctx context.Context, o StartOptions) (Result, error) {
	if o.Logger == nil {
		o.Logger = log.Noop
	}
	r := &run{o: o, state: make(map[string]outcome)}

	if o.Now == nil {
		o.Now = time.Now
	}
	r.o = o
	head, err := o.Head, error(nil)
	if head == nil {
		head, err = o.Backend.HeaderByNumber(ctx, nil)
	}
	if err == nil && head != nil && o.MaxHeadAge > 0 && o.Now().Sub(time.Unix(int64(head.Time), 0)) > o.MaxHeadAge {
		return r.syncing(head), nil
	}
	head = r.feeModel(head, err)
	measured := r.blockTime(ctx, head)

	codeOK := r.contract(ctx, ContractPostageStamp, o.Addresses.PostageStamp, o.ABIs.PostageStamp)
	if o.Lottery {
		codeOK = r.contract(ctx, ContractRedistribution, o.Addresses.Redistribution, o.ABIs.Redistribution) && codeOK
	}
	codeOK = r.contract(ctx, ContractStaking, o.Addresses.Staking, o.ABIs.Staking) && codeOK
	// Reads of a contract without its code would only repeat check 2. When
	// a code read failed, check 3 did not run either: it is not read.
	switch {
	case codeOK:
		r.links(ctx)
	case r.state[Contracts] != disagreed:
		r.set(ContractLinks, notRead)
	}

	var (
		warnings []string
		links    []RedistributionLink
	)
	if o.Lottery {
		links = append(links, RedistributionLink{Redistribution: o.Addresses.Redistribution, Staking: o.Addresses.Staking, StakesAgreed: r.stakesAgreed, Disagreed: r.linksDisagreed})
		for _, other := range o.OtherRedistribution {
			w, link := r.otherRedistribution(ctx, other)
			warnings = append(warnings, w...)
			links = append(links, link)
		}
	}

	res := Result{MeasuredBlockTime: measured, Warnings: warnings, StoragePriceOracle: r.oracle, Links: links}
	for _, n := range Names() {
		switch r.state[n] {
		case passed:
			res.Passed = append(res.Passed, n)
		case notRead:
			res.NotRead = append(res.NotRead, n)
		}
	}
	return res, errors.Join(r.refusals...)
}

// feeModel is check 9 on the latest header and its read error: the
// header carries a base fee. fees.model has one value until #905,
// eip1559, so the check always runs. It returns the header for check 12.
func (r *run) feeModel(head *types.Header, err error) *types.Header {
	switch {
	case err != nil:
		r.unreadf(FeeModel, "latest block header: %v", err)
		return nil
	case head == nil || head.Number == nil:
		r.unreadf(FeeModel, "latest block header unavailable")
		return nil
	case head.BaseFee == nil:
		r.refusef(FeeModel, "the latest block header (block %d) carries no base fee, but this node sends only EIP-1559 transactions (fees.model eip1559); it could send none on this chain", head.Number)
	default:
		r.pass(FeeModel)
	}
	return head
}

// syncing reports every check that would have run as not read: the
// endpoint's head is too old to judge the profile by.
func (r *run) syncing(head *types.Header) Result {
	notRead := []string{Contracts, ContractLinks, FeeModel}
	if r.o.BlockTimeExplicit && r.o.RefuseFactor != 0 && r.o.BlockTime > 0 {
		notRead = append(notRead, BlockTime)
	}
	r.o.Logger.Error(nil, "chain checks could not be read: the blockchain rpc endpoint is still syncing; the node starts as it did before these checks",
		"head", head.Number, "head_time", time.Unix(int64(head.Time), 0).UTC(), "max_age", r.o.MaxHeadAge)
	return Result{NotRead: Order(notRead)}
}

// blockTime is check 12: an explicit block-time within refuse-factor of
// the chain's mean over the last HeaderSpan blocks. A header that cannot
// be read, or a chain shorter than HeaderSpan, skips it with a debug line
// (spec section 4).
func (r *run) blockTime(ctx context.Context, head *types.Header) time.Duration {
	f := r.o.RefuseFactor
	if !r.o.BlockTimeExplicit || f == 0 || r.o.BlockTime <= 0 {
		return 0
	}
	skip := func(why string, args ...any) time.Duration {
		r.o.Logger.Debug("block time check skipped", "reason", fmt.Sprintf(why, args...))
		return 0
	}
	if head == nil || head.Number == nil {
		return skip("no latest block header")
	}
	h := head.Number.Uint64()
	if h < HeaderSpan {
		return skip("the chain has %d blocks, fewer than %d", h, HeaderSpan)
	}
	old, err := r.o.Backend.HeaderByNumber(ctx, new(big.Int).SetUint64(h-HeaderSpan))
	if err != nil || old == nil {
		return skip("header of block %d: %v", h-HeaderSpan, err)
	}
	if head.Time <= old.Time {
		return skip("headers %d and %d do not advance in time", h-HeaderSpan, h)
	}
	mean := time.Duration(head.Time-old.Time) * time.Second / HeaderSpan
	ratio := float64(r.o.BlockTime) / float64(mean)
	if ratio > f || ratio < 1/f {
		r.refusef(BlockTime, "block-time is set to %s, but the chain's mean block time over blocks %d to %d is %s, more than block-time.refuse-factor %g times off; remove block-time to use the measured block time, or correct it",
			r.o.BlockTime, h-HeaderSpan, h, mean, f)
	} else {
		r.pass(BlockTime)
	}
	return mean
}

// settingOf names the settings an address comes from, for the messages.
func settingOf(contract string) string {
	switch contract {
	case ContractPostageStamp:
		return "contracts.postage-stamp (postage-stamp-address)"
	case ContractRedistribution:
		return "contracts.redistribution (redistribution-address)"
	case ContractStaking:
		return "contracts.staking (staking-address)"
	default:
		return "contracts.storage-price-oracle, or Redistribution.OracleContract()"
	}
}

// contract is check 2 for one contract: code at the address, every
// selector the node calls in it, and the bytecode hash when one is set.
// It reports whether the code was read and passed.
func (r *run) contract(ctx context.Context, name string, addr common.Address, a abi.ABI) bool {
	code, err := r.o.Backend.CodeAt(ctx, addr, nil)
	if err != nil {
		r.unreadf(Contracts, "code of %s at %s: %v", name, addr, err)
		return false
	}
	if len(code) == 0 {
		r.refusef(Contracts, "there is no contract code at %s, the %s address of %s; set the address of the deployed contract", addr, name, settingOf(name))
		return false
	}
	ok := true
	if want, set := r.o.BytecodeHashes[name]; set {
		if got := crypto.Keccak256Hash(code); got != common.Hash(want) {
			r.refusef(Contracts, "the code at the %s address %s has hash %s, but contracts.bytecode-hashes.%s is %s", name, addr, got, name, common.Hash(want))
			ok = false
		}
	}
	sels, err := selectorsOf(a, calledFunctions[name])
	if err != nil {
		r.refusef(Contracts, "%s: %v", name, err)
		return false
	}
	if missing := MissingSelectors(code, sels); len(missing) > 0 {
		r.refusef(Contracts, "the code at the %s address %s (%s) lacks the function selectors of %s; it is not the %s contract this node calls",
			name, addr, settingOf(name), strings.Join(missing, ", "), name)
		ok = false
	}
	if ok {
		r.pass(Contracts)
	}
	return ok
}

// readAddress calls a getter that returns one address, at the latest
// block.
func (r *run) readAddress(ctx context.Context, to common.Address, a abi.ABI, method string) (common.Address, error) {
	return ReadAddress(ctx, r.o.Backend, to, a, method)
}

// ReadAddress calls a getter without arguments that returns one address,
// such as Redistribution.Stakes(), at the latest block. The node reads a
// contract set's links with it before the first commit in that set
// (#1025).
func ReadAddress(ctx context.Context, caller Caller, to common.Address, a abi.ABI, method string) (common.Address, error) {
	data, err := a.Pack(method)
	if err != nil {
		return common.Address{}, err
	}
	res, err := caller.CallContract(ctx, ethereum.CallMsg{To: &to, Data: data}, nil)
	if err != nil {
		return common.Address{}, err
	}
	out, err := a.Unpack(method, res)
	if err != nil {
		return common.Address{}, err
	}
	if len(out) != 1 {
		return common.Address{}, fmt.Errorf("unexpected result %v", out)
	}
	addr, ok := out[0].(common.Address)
	if !ok {
		return common.Address{}, fmt.Errorf("unexpected result %v", out[0])
	}
	return addr, nil
}

// links is check 3, and check 2 for the storage PriceOracle, whose address
// one of its reads gives.
func (r *run) links(ctx context.Context) {
	a, abis := r.o.Addresses, r.o.ABIs
	read := func(what string, to common.Address, ab abi.ABI, method string) (common.Address, bool) {
		got, err := r.readAddress(ctx, to, ab, method)
		if err != nil {
			r.unreadf(ContractLinks, "%s at %s: %v", what, to, err)
			return common.Address{}, false
		}
		return got, true
	}
	expect := func(what string, got, want common.Address, setting string) {
		if got != want {
			r.refusef(ContractLinks, "%s answered %s, but %s is %s", what, got, setting, want)
			return
		}
		r.pass(ContractLinks)
	}

	if a.Token != (common.Address{}) {
		if got, ok := read("PostageStamp.bzzToken()", a.PostageStamp, abis.PostageStamp, "bzzToken"); ok {
			expect("PostageStamp.bzzToken()", got, a.Token, "tokens.swarm.address (bzz-token-address)")
		}
		if got, ok := read("Staking.bzzToken()", a.Staking, abis.Staking, "bzzToken"); ok {
			expect("Staking.bzzToken()", got, a.Token, "tokens.swarm.address (bzz-token-address)")
		}
	}
	if !r.o.Lottery {
		return
	}
	if got, ok := read("Redistribution.PostageContract()", a.Redistribution, abis.Redistribution, "PostageContract"); ok {
		expect("Redistribution.PostageContract()", got, a.PostageStamp, settingOf(ContractPostageStamp))
	}
	if got, ok := read("Redistribution.Stakes()", a.Redistribution, abis.Redistribution, "Stakes"); ok {
		r.stakesAgreed = got == a.Staking
		expect("Redistribution.Stakes()", got, a.Staking, settingOf(ContractStaking))
	}
	rOracle, rOK := read("Redistribution.OracleContract()", a.Redistribution, abis.Redistribution, "OracleContract")
	if rOK {
		got := rOracle
		r.oracle = &got
	}
	sOracle, sOK := read("Staking.OracleContract()", a.Staking, abis.Staking, "OracleContract")
	if rOK && sOK {
		// a difference is valid on chain and only warns (#1042)
		if rOracle != sOracle {
			WarnOraclesDiffer(r.o.Logger, a.Redistribution, rOracle, a.Staking, sOracle)
		} else {
			r.pass(ContractLinks)
		}
	}
	var oracle common.Address
	switch {
	case a.StoragePriceOracle != nil:
		oracle = *a.StoragePriceOracle
		if rOK {
			expect("Redistribution.OracleContract()", rOracle, oracle, "contracts.storage-price-oracle")
		}
	case rOK:
		oracle = rOracle
	default:
		r.unreadf(Contracts, "the storage PriceOracle's address: Redistribution.OracleContract() could not be read")
		return
	}
	if !r.contract(ctx, ContractStoragePriceOracle, oracle, abis.PriceOracle) {
		return
	}
	if got, ok := read("PriceOracle.postageStamp()", oracle, abis.PriceOracle, "postageStamp"); ok {
		expect("PriceOracle.postageStamp()", got, a.PostageStamp, settingOf(ContractPostageStamp))
	}
}

// otherRedistribution checks one more listed Redistribution version in
// warn-only mode (#947): its code and selectors, its pinned hash when one
// applies to it, and its links to the PostageStamp and Staking contracts
// and to contracts.storage-price-oracle when that is set. The staking
// contract's own oracle is not compared (#1042). The staking contract is
// the one of the version's contract set (#1025). It returns the warnings
// and the link outcome.
func (r *run) otherRedistribution(ctx context.Context, ref ContractRef) ([]string, RedistributionLink) {
	o := r.o
	o.Addresses.Redistribution = ref.Address
	o.ABIs.Redistribution = ref.ABI
	if ref.Staking != (common.Address{}) {
		o.Addresses.Staking = ref.Staking
		o.ABIs.Staking = ref.StakingABI
	}
	hashes := make(map[string][32]byte, len(o.BytecodeHashes))
	for k, v := range o.BytecodeHashes {
		if k != ContractRedistribution {
			hashes[k] = v
		}
	}
	if ref.BytecodeHash != nil {
		hashes[ContractRedistribution] = *ref.BytecodeHash
	}
	o.BytecodeHashes = hashes
	w := &run{o: o, state: make(map[string]outcome), warnOnly: true}
	if w.contract(ctx, ContractRedistribution, ref.Address, ref.ABI) {
		w.redistributionLinks(ctx)
	}
	return w.warnings, RedistributionLink{Redistribution: ref.Address, Staking: o.Addresses.Staking, StakesAgreed: w.stakesAgreed, Disagreed: w.linksDisagreed}
}

// redistributionLinks is the part of check 3 that reads the
// Redistribution contract: PostageContract(), Stakes() and, when
// contracts.storage-price-oracle is set, OracleContract() against the
// configured contracts.
func (r *run) redistributionLinks(ctx context.Context) {
	a, abis := r.o.Addresses, r.o.ABIs
	read := func(what string, to common.Address, ab abi.ABI, method string) (common.Address, bool) {
		got, err := r.readAddress(ctx, to, ab, method)
		if err != nil {
			r.unreadf(ContractLinks, "%s at %s: %v", what, to, err)
			return common.Address{}, false
		}
		return got, true
	}
	expect := func(what string, got, want common.Address, setting string) {
		if got != want {
			r.refusef(ContractLinks, "%s of %s answered %s, but %s is %s", what, a.Redistribution, got, setting, want)
		}
	}
	if got, ok := read("Redistribution.PostageContract()", a.Redistribution, abis.Redistribution, "PostageContract"); ok {
		expect("Redistribution.PostageContract()", got, a.PostageStamp, settingOf(ContractPostageStamp))
	}
	if got, ok := read("Redistribution.Stakes()", a.Redistribution, abis.Redistribution, "Stakes"); ok {
		r.stakesAgreed = got == a.Staking
		expect("Redistribution.Stakes()", got, a.Staking, settingOf(ContractStaking))
	}
	if a.StoragePriceOracle == nil {
		return
	}
	// the staking contract's oracle is not compared here: a difference
	// is valid on chain, and the node warns of it when the set first
	// plays (#1042)
	if rOracle, ok := read("Redistribution.OracleContract()", a.Redistribution, abis.Redistribution, "OracleContract"); ok {
		expect("Redistribution.OracleContract()", rOracle, *a.StoragePriceOracle, "contracts.storage-price-oracle")
	}
}

// MsgOraclesDiffer is the warning of a contract set whose staking
// contract reads another price oracle than its Redistribution contract.
// The chain allows it: StakeRegistry v0.9.4 reads its oracle only for the
// price that weights the stake, the same price for every node (read from
// the contract source, not measured; #1042), so the node plays the set.
const MsgOraclesDiffer = "the staking contract reads another price oracle than the redistribution contract; play continues, and stake weights use the staking contract's oracle price"

// WarnOraclesDiffer logs MsgOraclesDiffer with both contracts and both
// oracles.
func WarnOraclesDiffer(logger log.Logger, redistribution, redistributionOracle, staking, stakingOracle common.Address) {
	logger.Warning(MsgOraclesDiffer, "redistribution", redistribution, "redistribution_oracle", redistributionOracle, "staking", staking, "staking_oracle", stakingOracle)
}
