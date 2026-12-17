// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ethersphere/bee/v2/pkg/swarm"
	ma "github.com/multiformats/go-multiaddr"
)

const (
	// mainnetNetworkID is the network id of Swarm mainnet. The tool never
	// runs against it.
	mainnetNetworkID = 1

	// maxDuration bounds the timed part of one run.
	maxDuration = time.Hour

	patternRepeatHeld   = "repeat-held"
	patternStrictOrigin = "strict-origin"

	// defaultRetries is Bee v2.8.4's budget for one chunk: maxPushErrors
	// (32) failed attempts per PushChunkToClosest, times the pusher's
	// DefaultRetryCount (6) on a shallow receipt.
	defaultRetries = 32 * 6
)

var (
	errNoTarget       = errors.New("-target is required: the full multiaddress of one bench node, ending in /p2p/<peer id>")
	errTargetNoPeerID = errors.New("-target must end in /p2p/<peer id>")
	errNoNetworkID    = errors.New("-network-id is required: the bench network id")
	errMainnet        = errors.New("-network-id 1 is Swarm mainnet; this tool runs only against testnet or private bench networks")
	errNoPattern      = errors.New("-pattern is required: repeat-held or strict-origin")
	errNoRate         = errors.New("-rate is required and must be above 0")
	errNoDuration     = errors.New("-duration is required and must be above 0")
	errLongDuration   = fmt.Errorf("-duration must be at most %s", maxDuration)
	errNoStamper      = errors.New("-stamper-api and -batch-id are required")
)

// config is the validated command line.
type config struct {
	Target       ma.Multiaddr  `json:"-"`
	NetworkID    uint64        `json:"network_id"`
	Pattern      string        `json:"pattern"`
	Rate         float64       `json:"rate"`
	Duration     time.Duration `json:"duration_ns"`
	Identities   int           `json:"identities"`
	Concurrency  int           `json:"concurrency"`
	Chunks       int           `json:"chunks"`
	Anchor       swarm.Address `json:"-"`
	AnchorSet    bool          `json:"anchor_set"`
	POMin        uint8         `json:"po_min"`
	POMax        uint8         `json:"po_max"`
	OriginRadius uint8         `json:"origin_radius"`
	Retries      int           `json:"retries"`
	StamperAPI   string        `json:"-"`
	BatchID      []byte        `json:"-"`
	Listen       string        `json:"listen"`
}

// parseConfig parses and validates args. It refuses a missing target, a
// missing or mainnet network id and unbounded runs before anything else
// happens, so no key or connection is ever made for a refused run.
func parseConfig(args []string, output io.Writer) (config, error) {
	fs := flag.NewFlagSet("abuseclient", flag.ContinueOnError)
	fs.SetOutput(output)

	var (
		target       = fs.String("target", "", "full multiaddress of the one bench node to send traffic to, ending in /p2p/<peer id>; required")
		networkID    = fs.Uint64("network-id", 0, "bench network id; required, and 1 (mainnet) is refused")
		pattern      = fs.String("pattern", "", "repeat-held (re-push held chunks) or strict-origin (an upper-bound model of Bee v2.8.4's shallow-receipt retries: it leaves out the 5-minute skip of a failed first hop, the 5 s preemptive retry, multiplexed parallel pushes and the pusher's unlimited retries on ErrNoPush, so compare runs with a setting off and on, not absolute rates with mainnet); required")
		rate         = fs.Float64("rate", 0, "pushes per second across all identities; required")
		duration     = fs.Duration("duration", 0, "length of the timed part, at most 1h; required")
		identities   = fs.Int("identities", 1, "number of peer identities, each an ultra-light peer to the target")
		concurrency  = fs.Int("concurrency", 16, "pushes in flight at once across all identities")
		chunks       = fs.Int("chunks", 32, "number of chunks in the set")
		anchor       = fs.String("anchor", "", "overlay, in hex, the chunk proximity is measured to; default is the target's overlay")
		poMin        = fs.Uint("po-min", 0, "lowest proximity of a chunk to the anchor")
		poMax        = fs.Uint("po-max", uint(swarm.MaxPO), "highest proximity of a chunk to the anchor")
		originRadius = fs.Uint("origin-radius", 0, "strict-origin only: the origin's own storage radius in the receipt check")
		retries      = fs.Int("retries", defaultRetries, "strict-origin only: pushes per chunk at most; the default is Bee v2.8.4's 32 x 6, spent on the target as fast as -rate allows")
		stamperAPI   = fs.String("stamper-api", "", "API address of the bench node that issues stamps with POST /envelope; required, and refused when GET /wallet reports the mainnet chain or another chain than -network-id implies")
		batchID      = fs.String("batch-id", "", "bench batch id, in hex, for the stamps; required")
		listen       = fs.String("listen", "127.0.0.1:0", "local listen address of the identities")
	)

	if err := fs.Parse(args); err != nil {
		return config{}, err
	}

	var c config

	// The safety checks come first, in this order.
	if *target == "" {
		return c, errNoTarget
	}
	addr, err := ma.NewMultiaddr(*target)
	if err != nil {
		return c, fmt.Errorf("-target: %w", err)
	}
	if _, err := addr.ValueForProtocol(ma.P_P2P); err != nil {
		return c, errTargetNoPeerID
	}
	if *networkID == 0 {
		return c, errNoNetworkID
	}
	if *networkID == mainnetNetworkID {
		return c, errMainnet
	}

	switch *pattern {
	case patternRepeatHeld, patternStrictOrigin:
	case "":
		return c, errNoPattern
	default:
		return c, fmt.Errorf("-pattern %q: want %s or %s", *pattern, patternRepeatHeld, patternStrictOrigin)
	}
	if *rate <= 0 {
		return c, errNoRate
	}
	if *duration <= 0 {
		return c, errNoDuration
	}
	if *duration > maxDuration {
		return c, errLongDuration
	}
	if *identities < 1 || *concurrency < 1 || *chunks < 1 || *retries < 1 {
		return c, errors.New("-identities, -concurrency, -chunks and -retries must be at least 1")
	}
	if *poMin > *poMax || *poMax > uint(swarm.MaxPO) || *originRadius > uint(swarm.MaxPO) {
		return c, fmt.Errorf("want 0 <= -po-min <= -po-max <= %d and -origin-radius <= %d", swarm.MaxPO, swarm.MaxPO)
	}
	if *poMin > maxMinePO {
		return c, fmt.Errorf("-po-min above %d needs more than 2^24 candidates per chunk", maxMinePO)
	}
	if *stamperAPI == "" || *batchID == "" {
		return c, errNoStamper
	}
	batch, err := hex.DecodeString(strings.TrimPrefix(*batchID, "0x"))
	if err != nil || len(batch) != 32 {
		return c, errors.New("-batch-id must be 32 bytes in hex")
	}

	c = config{
		Target:       addr,
		NetworkID:    *networkID,
		Pattern:      *pattern,
		Rate:         *rate,
		Duration:     *duration,
		Identities:   *identities,
		Concurrency:  *concurrency,
		Chunks:       *chunks,
		POMin:        uint8(*poMin),
		POMax:        uint8(*poMax),
		OriginRadius: uint8(*originRadius),
		Retries:      *retries,
		StamperAPI:   strings.TrimSuffix(*stamperAPI, "/"),
		BatchID:      batch,
		Listen:       *listen,
	}
	if *anchor != "" {
		a, err := swarm.ParseHexAddress(*anchor)
		if err != nil || len(a.Bytes()) != swarm.HashSize {
			return config{}, errors.New("-anchor must be a 32-byte overlay in hex")
		}
		c.Anchor, c.AnchorSet = a, true
	}
	return c, nil
}
