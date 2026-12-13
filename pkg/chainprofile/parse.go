// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package chainprofile

import (
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// Accepted range of a configured block time (spec section 4). The upper
// bound is the wrapped backend's maxAverageBlockTime, above which a
// measured average counts as a stall.
const (
	MinBlockTime = 100 * time.Millisecond
	MaxBlockTime = 30 * time.Second
)

// zeroDuration matches a duration text that is exactly zero, such as
// "0s" or "0.0ms".
var zeroDuration = regexp.MustCompile(`^0*\.?0*[a-zµ]+$`)

// ParseBlockTime parses a block time: a Go duration ("250ms", "2s") or a
// plain number, which means seconds ("5", "0.25"). An empty text means not
// set and gives 0, as an empty value did when the setting was a number. A
// value that is not a finite number, is negative, or is not zero but
// rounds to 0 is refused, so it cannot pass as "not set". It does not check
// the range; see CheckBlockTimeRange.
func ParseBlockTime(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		switch {
		case math.IsNaN(f) || math.IsInf(f, 0):
			return 0, fmt.Errorf("block time %q is not a finite number", s)
		case f < 0:
			return 0, fmt.Errorf("negative block time %q", s)
		case f*float64(time.Second) >= math.MaxInt64:
			return 0, fmt.Errorf("block time %q is too large", s)
		}
		d := time.Duration(f * float64(time.Second))
		if f != 0 && d == 0 {
			return 0, fmt.Errorf("block time %q is not zero but rounds to 0", s)
		}
		return d, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("block time %q is neither a duration nor a number of seconds", s)
	}
	if d < 0 {
		return 0, fmt.Errorf("negative block time %q", s)
	}
	if d == 0 && !zeroDuration.MatchString(s) {
		return 0, fmt.Errorf("block time %q is not zero but rounds to 0", s)
	}
	return d, nil
}

// CheckBlockTimeRange refuses a block time outside MinBlockTime to
// MaxBlockTime. 0 means not set and is accepted.
func CheckBlockTimeRange(d time.Duration) error {
	if d == 0 || (d >= MinBlockTime && d <= MaxBlockTime) {
		return nil
	}
	return fmt.Errorf("block time %s is outside the accepted range of %s to %s", d, MinBlockTime, MaxBlockTime)
}

// parsePercent parses a percentage written with its % sign, "12.5%", into
// a fraction, from 0% to 100%. A plain number is refused: "20" could mean
// 20% or 2000%, and read as a fraction it would silently set 2000%.
func parsePercent(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if !strings.HasSuffix(s, "%") {
		return 0, fmt.Errorf("%q is not a percentage: write it with a %% sign, such as 20%%", s)
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "%")), 64)
	switch {
	case err != nil || math.IsNaN(f) || math.IsInf(f, 0):
		return 0, fmt.Errorf("%q is not a percentage: write it as a number with a %% sign, such as 20%%", s)
	case f < 0 || f > 100:
		return 0, fmt.Errorf("percentage %q is outside 0%% to 100%%", s)
	}
	return f / 100, nil
}

// parseWei parses a native amount in wei, with an optional unit: "0",
// "1000", "100gwei", "1000wei".
func parseWei(s string) (uint64, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	mult := big.NewInt(1)
	switch {
	case strings.HasSuffix(s, "gwei"):
		s = strings.TrimSuffix(s, "gwei")
		mult = big.NewInt(1_000_000_000)
	case strings.HasSuffix(s, "wei"):
		s = strings.TrimSuffix(s, "wei")
	}
	v, ok := new(big.Int).SetString(strings.TrimSpace(s), 10)
	if !ok || v.Sign() < 0 {
		return 0, fmt.Errorf("amount %q is not a whole number of wei or gwei", s)
	}
	v.Mul(v, mult)
	if !v.IsUint64() {
		return 0, fmt.Errorf("amount %q is too large", s)
	}
	return v.Uint64(), nil
}

// parseAddress parses a hex address and refuses a malformed one.
func parseAddress(s string) (common.Address, error) {
	s = strings.TrimSpace(s)
	if !common.IsHexAddress(s) {
		return common.Address{}, fmt.Errorf("malformed address %q", s)
	}
	return common.HexToAddress(s), nil
}

// parseHash parses a 32-byte hex hash, with or without 0x.
func parseHash(s string) ([32]byte, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "0x")
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return [32]byte{}, fmt.Errorf("malformed 32-byte hash %q", s)
	}
	return [32]byte(b), nil
}

// parseBlocksPerRound parses "auto" or a positive integer.
func parseBlocksPerRound(s string) (uint64, bool, error) {
	s = strings.TrimSpace(s)
	if s == "auto" {
		return 0, true, nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v == 0 {
		return 0, false, fmt.Errorf("blocks per round %q is neither a positive integer nor auto", s)
	}
	return v, false, nil
}

func oneOf(key, v string, allowed ...string) error {
	for _, a := range allowed {
		if v == a {
			return nil
		}
	}
	return fmt.Errorf("%s: unknown value %q, expected one of %s", key, v, strings.Join(allowed, ", "))
}
