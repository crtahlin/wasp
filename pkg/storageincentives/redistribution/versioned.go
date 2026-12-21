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
	// ForRound returns the contract of the round of epoch 0 a call
	// belongs to.
	ForRound(round uint64) Contract
	// AddressForRound returns the address of ForRound(round); zero for a
	// Single set built without one.
	AddressForRound(round uint64) common.Address
	// ForRoundIn returns the contract of the round of the epoch of the
	// round schedule (#1026): ForRound in epoch 0, the epoch's from-block
	// version in a later one.
	ForRoundIn(epoch int, round uint64) Contract
	// AddressForRoundIn returns the address of ForRoundIn(epoch, round).
	AddressForRoundIn(epoch int, round uint64) common.Address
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

func (s *single) ForRound(uint64) Contract                     { return s.c }
func (s *single) AddressForRound(uint64) common.Address        { return s.addr }
func (s *single) ForRoundIn(int, uint64) Contract              { return s.c }
func (s *single) AddressForRoundIn(int, uint64) common.Address { return s.addr }
func (s *single) ForAddress(common.Address) Contract           { return s.c }
func (s *single) Version0() common.Address                     { return s.addr }
func (s *single) Addresses() []common.Address                  { return []common.Address{s.addr} }

// Factory builds the contract for an address with an ABI; node.go binds
// the overlay, owner, logger, transaction service and gas limit.
type Factory func(addr common.Address, contractABI abi.ABI) Contract

// Versioned is the contract set of a version list.
type Versioned struct {
	versions  []config.ContractVersion
	abis      []abi.ABI
	contracts []Contract
	build     Factory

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
	return config.VersionIndex(v.versions, round)
}

// ForRound implements Contracts.
func (v *Versioned) ForRound(round uint64) Contract {
	return v.contracts[v.index(round)]
}

// AddressForRound implements Contracts.
func (v *Versioned) AddressForRound(round uint64) common.Address {
	return v.versions[v.index(round)].Address
}

// ForRoundIn implements Contracts.
func (v *Versioned) ForRoundIn(epoch int, round uint64) Contract {
	return v.contracts[config.VersionIndexIn(v.versions, epoch, round)]
}

// AddressForRoundIn implements Contracts.
func (v *Versioned) AddressForRoundIn(epoch int, round uint64) common.Address {
	return v.versions[config.VersionIndexIn(v.versions, epoch, round)].Address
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

// RoundReaderVersionsOf is the version list round reads go to for the set
// cs.
func RoundReaderVersionsOf(cs Contracts) []RoundReaderVersion {
	switch v := cs.(type) {
	case *Versioned:
		return v.readerVersions()
	default:
		return nil
	}
}

func (v *Versioned) readerVersions() []RoundReaderVersion {
	out := make([]RoundReaderVersion, len(v.versions))
	for j, ver := range v.versions {
		out[j] = RoundReaderVersion{Address: ver.Address, ABI: v.abis[j], FromRound: ver.FromRound, FromBlock: ver.FromBlock}
	}
	return out
}
