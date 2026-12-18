// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package redistribution

import (
	"fmt"
	"strings"
	"sync"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/config"
)

// Contracts selects the redistribution contract a lottery call goes to
// (wasp #947, the #945 spec, section 2). The names follow Bee v2.8.4.
type Contracts interface {
	// ForRound returns the contract of the round a call belongs to.
	ForRound(round uint64) Contract
	// AddressForRound returns the address of ForRound(round); zero for a
	// Single set built without one.
	AddressForRound(round uint64) common.Address
	// ForAddress returns the contract at addr: the listed version's own
	// when addr is listed, otherwise one built for addr with version 0's
	// ABI. It is how a reveal reaches the contract its commit went to.
	ForAddress(addr common.Address) Contract
	// Addresses lists every listed address, version 0 first.
	Addresses() []common.Address
	// Version0 is the address of version 0, the contract every build
	// before the switch plays.
	Version0() common.Address
}

type single struct {
	c    Contract
	addr common.Address
}

// Single returns Contracts that selects c for every round and every
// address. Its addresses are zero.
func Single(c Contract) Contracts {
	return &single{c: c}
}

// SingleAt is Single with c's address.
func SingleAt(addr common.Address, c Contract) Contracts {
	return &single{c: c, addr: addr}
}

func (s *single) ForRound(uint64) Contract              { return s.c }
func (s *single) AddressForRound(uint64) common.Address { return s.addr }
func (s *single) ForAddress(common.Address) Contract    { return s.c }
func (s *single) Version0() common.Address              { return s.addr }
func (s *single) Addresses() []common.Address           { return []common.Address{s.addr} }

// Factory builds the contract for an address with an ABI; node.go binds
// the overlay, owner, logger, transaction service and gas limit.
type Factory func(addr common.Address, contractABI abi.ABI) Contract

// Versioned is the contract set of a version list.
type Versioned struct {
	versions  []config.ContractVersion
	abis      []abi.ABI
	contracts []Contract
	build     Factory
	// floor, when not -1, is the lowest version played: ForRound never
	// returns an earlier one (PlayingFrom).
	floor int

	mu     sync.Mutex
	others map[common.Address]Contract
}

// NewVersioned builds one contract per version with build. The list must
// pass config.ValidateContractVersions.
func NewVersioned(versions []config.ContractVersion, build Factory) (*Versioned, error) {
	if err := config.ValidateContractVersions(versions); err != nil {
		return nil, err
	}
	v := &Versioned{
		versions: append([]config.ContractVersion(nil), versions...),
		build:    build,
		floor:    -1,
		others:   make(map[common.Address]Contract),
	}
	for i, ver := range versions {
		a, err := abi.JSON(strings.NewReader(ver.ABI))
		if err != nil {
			return nil, fmt.Errorf("redistribution version %d ABI: %w", i, err)
		}
		v.abis = append(v.abis, a)
		v.contracts = append(v.contracts, build(ver.Address, a))
	}
	return v, nil
}

// Versions returns the list.
func (v *Versioned) Versions() []config.ContractVersion {
	return append([]config.ContractVersion(nil), v.versions...)
}

// ABI returns version i's parsed ABI.
func (v *Versioned) ABI(i int) abi.ABI { return v.abis[i] }

func (v *Versioned) index(round uint64) int {
	i := config.VersionIndex(v.versions, round)
	if v.floor > i {
		i = v.floor
	}
	return i
}

// ForRound implements Contracts.
func (v *Versioned) ForRound(round uint64) Contract {
	return v.contracts[v.index(round)]
}

// AddressForRound implements Contracts.
func (v *Versioned) AddressForRound(round uint64) common.Address {
	return v.versions[v.index(round)].Address
}

// Version0 implements Contracts.
func (v *Versioned) Version0() common.Address {
	return v.versions[0].Address
}

// Addresses implements Contracts.
func (v *Versioned) Addresses() []common.Address {
	out := make([]common.Address, len(v.versions))
	for i, ver := range v.versions {
		out[i] = ver.Address
	}
	return out
}

// Listed reports whether addr is a listed version, and which; the first
// one when the list holds it twice.
func (v *Versioned) Listed(addr common.Address) (int, bool) {
	for i, ver := range v.versions {
		if ver.Address == addr {
			return i, true
		}
	}
	return 0, false
}

// ForAddress implements Contracts. An unlisted address gets a contract
// built with version 0's ABI: the reveal is encoded the same way in every
// listed ABI (the #945 spec, section 2), so only a revert's decoding
// depends on the choice.
func (v *Versioned) ForAddress(addr common.Address) Contract {
	if i, ok := v.Listed(addr); ok {
		return v.contracts[i]
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if c, ok := v.others[addr]; ok {
		return c
	}
	c := v.build(addr, v.abis[0])
	v.others[addr] = c
	return c
}

// PlayingFrom returns the set that plays addr from round 0 on and the
// list's selection after it: redistribution-use-new-contract (#1001). When
// addr is version i, ForRound(r) is version max(i, ForRound's own), so
// from that version's FromRound on the set is the list's. When addr is not
// listed, a test chain's override, every round plays addr.
func (v *Versioned) PlayingFrom(addr common.Address) Contracts {
	if i, ok := v.Listed(addr); ok {
		w := &Versioned{versions: v.versions, abis: v.abis, contracts: v.contracts, build: v.build, floor: i, others: v.others}
		return &sharedOthers{Versioned: w, base: v}
	}
	return &pinned{base: v, addr: addr}
}

// sharedOthers is a floored view that shares the base set's unlisted
// contracts, so that one address has one contract.
type sharedOthers struct {
	*Versioned
	base *Versioned
}

func (s *sharedOthers) ForAddress(addr common.Address) Contract { return s.base.ForAddress(addr) }

// pinned plays one unlisted address in every round.
type pinned struct {
	base *Versioned
	addr common.Address
}

func (p *pinned) ForRound(uint64) Contract              { return p.base.ForAddress(p.addr) }
func (p *pinned) AddressForRound(uint64) common.Address { return p.addr }
func (p *pinned) ForAddress(addr common.Address) Contract {
	return p.base.ForAddress(addr)
}
func (p *pinned) Version0() common.Address { return p.base.Version0() }
func (p *pinned) Addresses() []common.Address {
	return append(p.base.Addresses(), p.addr)
}

// RoundReaderVersionsOf is the version list round reads go to for the set
// cs, with redistribution-use-new-contract's floor applied: a round of a
// version below the floor is read from the played contract.
func RoundReaderVersionsOf(cs Contracts) []RoundReaderVersion {
	switch v := cs.(type) {
	case *Versioned:
		return v.readerVersions()
	case *sharedOthers:
		return v.readerVersions()
	case *pinned:
		return []RoundReaderVersion{{Address: v.addr, ABI: v.base.abis[0]}}
	default:
		return nil
	}
}

func (v *Versioned) readerVersions() []RoundReaderVersion {
	out := make([]RoundReaderVersion, len(v.versions))
	for j, ver := range v.versions {
		k := j
		if v.floor > k {
			k = v.floor
		}
		out[j] = RoundReaderVersion{Address: v.versions[k].Address, ABI: v.abis[k], FromRound: ver.FromRound}
	}
	return out
}
