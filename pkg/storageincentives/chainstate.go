// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethersphere/bee/v2/pkg/storage"
)

// chainStateKey is the state-store key of the persisted chain state. It is
// its own key, not a field of the redistribution status, so that an older
// release, which saves the status without fields it does not know, leaves
// it alone.
const chainStateKey = "redistribution_chain"

// ChainState is what the node commits with: the round length, the block of
// the read that last confirmed it (0 until #903 confirms lengths), the
// chain ID and the redistribution contract address. It is persisted before
// the first commit with these values, so that the early reveal after a
// restart uses the values the commit was made with, even when the
// configuration has changed or fails to load (spec section 5.3, "Persisted
// length", and section 12).
type ChainState struct {
	RoundLength           uint64         `json:"roundLength"`
	ConfirmedAtBlock      uint64         `json:"confirmedAtBlock"`
	ChainID               int64          `json:"chainId"`
	RedistributionAddress common.Address `json:"redistributionAddress"`
}

// ErrChainStateUnreadable is returned when the persisted chain state is
// stored but cannot be decoded, or decodes without a chain ID or a
// redistribution address (a stored null or {}), which no commit was made
// with.
var ErrChainStateUnreadable = errors.New("persisted chain state cannot be decoded")

// sameCommitValues reports whether two states describe the same round
// length, chain and contract; the confirmation block does not count.
func (c ChainState) sameCommitValues(o ChainState) bool {
	return c.RoundLength == o.RoundLength && c.ChainID == o.ChainID && c.RedistributionAddress == o.RedistributionAddress
}

// LoadChainState reads the persisted chain state. The second result is
// false when none is stored, which is the case for a node that has not
// committed since this was introduced.
func LoadChainState(store storage.StateStorer) (ChainState, bool, error) {
	var cs ChainState
	err := store.Get(chainStateKey, &cs)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return ChainState{}, false, nil
	case err != nil:
		var (
			syntaxErr *json.SyntaxError
			typeErr   *json.UnmarshalTypeError
		)
		if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
			return ChainState{}, false, fmt.Errorf("%w: %w", ErrChainStateUnreadable, err)
		}
		return ChainState{}, false, fmt.Errorf("read persisted chain state: %w", err)
	}
	if cs.ChainID == 0 || cs.RedistributionAddress == (common.Address{}) {
		return ChainState{}, false, fmt.Errorf("%w: no chain ID or redistribution address in %+v", ErrChainStateUnreadable, cs)
	}
	return cs, true, nil
}

// saveChainStateSync writes the chain state with a synced write.
func saveChainStateSync(store storage.StateStorer, cs ChainState) error {
	if err := store.PutSync(chainStateKey, cs); err != nil {
		return fmt.Errorf("write persisted chain state: %w", err)
	}
	return nil
}
