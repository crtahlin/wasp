// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	beeconfig "github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

const (
	// maxMinePO bounds -po-min: a chunk at proximity p takes about 2^p
	// candidates.
	maxMinePO = 20

	// basePrice is the node's price per proximity order (pkg/node
	// basePrice), used with pkg/pricer's formula to estimate what the
	// target debits for a receipt.
	basePrice = 10_000
)

var (
	errMineExhausted  = errors.New("no chunk found in the proximity range")
	errStamperMainnet = errors.New("the stamping node is on the mainnet chain; this tool runs only against testnet or private bench networks")
	errStamperChain   = errors.New("the stamping node is on another chain than -network-id implies")
)

// mineChunk returns a random content-addressed chunk whose address has a
// proximity to anchor in [poMin, poMax]. It gives up after maxTries
// candidates.
func mineChunk(anchor swarm.Address, poMin, poMax uint8, maxTries int) (swarm.Chunk, error) {
	payload := make([]byte, swarm.ChunkSize)
	if _, err := io.ReadFull(rand.Reader, payload); err != nil {
		return nil, err
	}
	for i := 0; i < maxTries; i++ {
		binary.BigEndian.PutUint64(payload, uint64(i))
		ch, err := cac.New(payload)
		if err != nil {
			return nil, err
		}
		po := swarm.Proximity(anchor.Bytes(), ch.Address().Bytes())
		if po >= poMin && po <= poMax {
			return ch, nil
		}
	}
	return nil, fmt.Errorf("%w [%d, %d] after %d candidates", errMineExhausted, poMin, poMax, maxTries)
}

// mineTries is the candidate budget for one chunk at proximity at least
// poMin: sixteen times the expected count, with a floor.
func mineTries(poMin uint8) int {
	return max(1<<10, 16<<poMin)
}

// price estimates what the target debits for a receipt of a chunk: the
// fixed pricer of pkg/pricer, from the target's own overlay.
func price(target, chunk swarm.Address) uint64 {
	return uint64(swarm.MaxPO-swarm.Proximity(target.Bytes(), chunk.Bytes())+1) * basePrice
}

// stamper gets stamps from a bench node that owns a batch, through its
// POST /envelope/{address} endpoint, so the batch key never leaves it.
type stamper struct {
	api     string
	batchID []byte
	client  *http.Client
}

func newStamper(api string, batchID []byte) *stamper {
	return &stamper{api: api, batchID: batchID, client: &http.Client{Timeout: 30 * time.Second}}
}

type envelopeResponse struct {
	Index     string `json:"index"`
	Timestamp string `json:"timestamp"`
	Signature string `json:"signature"`
}

type walletResponse struct {
	ChainID int64 `json:"chainID"`
}

// checkChain refuses a stamping node on the mainnet chain, and one on
// another chain than networkID implies where the network fixes its chain.
// The node API has no endpoint for the network id, so the chain id of
// GET /wallet stands in for it. It runs before any stamp is requested.
func (s *stamper) checkChain(ctx context.Context, networkID uint64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.api+"/wallet", nil)
	if err != nil {
		return errors.New("stamper: build request")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return errors.New("stamper: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("stamper: wallet status %d", resp.StatusCode)
	}
	var w walletResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&w); err != nil {
		return fmt.Errorf("stamper: decode wallet: %w", err)
	}
	if w.ChainID == beeconfig.Mainnet.ChainID {
		return errStamperMainnet
	}
	if want := chainprofile.NetworkChainID(networkID); want != chainprofile.FromEndpoint && w.ChainID != want {
		return fmt.Errorf("%w: chain %d, want %d", errStamperChain, w.ChainID, want)
	}
	return nil
}

// stamp returns a stamp for the chunk address. Its errors never name the
// API address or the batch.
func (s *stamper) stamp(ctx context.Context, addr swarm.Address) (*postage.Stamp, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api+"/envelope/"+addr.String(), nil)
	if err != nil {
		return nil, errors.New("stamper: build request")
	}
	req.Header.Set("Swarm-Postage-Batch-Id", hex.EncodeToString(s.batchID))
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("stamper: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("stamper: status %d", resp.StatusCode)
	}
	var env envelopeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&env); err != nil {
		return nil, fmt.Errorf("stamper: decode response: %w", err)
	}
	index, err1 := hex.DecodeString(env.Index)
	ts, err2 := hex.DecodeString(env.Timestamp)
	sig, err3 := hex.DecodeString(env.Signature)
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, fmt.Errorf("stamper: decode envelope: %w", err)
	}
	return postage.NewStamp(s.batchID, index, ts, sig), nil
}

// receiptCheck is the outcome of Bee v2.8.4's origin receipt check.
type receiptCheck struct {
	Signer  swarm.Address
	PO      uint8
	Shallow bool
}

// checkReceipt applies Bee v2.8.4's checkReceipt (pkg/pushsync, v2.8.4):
// the signer's overlay is recovered from the signature, and the receipt is
// shallow when the signer's proximity to the chunk is below the origin's
// own radius or below the radius the receipt reports.
func checkReceipt(rec *pb.Receipt, networkID uint64, originRadius uint8) (receiptCheck, error) {
	addr := swarm.NewAddress(rec.Address)
	pub, err := crypto.Recover(rec.Signature, addr.Bytes())
	if err != nil {
		return receiptCheck{}, fmt.Errorf("receipt recover: %w", err)
	}
	signer, err := crypto.NewOverlayAddress(*pub, networkID, rec.Nonce)
	if err != nil {
		return receiptCheck{}, fmt.Errorf("receipt storer address: %w", err)
	}
	po := swarm.Proximity(addr.Bytes(), signer.Bytes())
	return receiptCheck{
		Signer:  signer,
		PO:      po,
		Shallow: po < originRadius || uint32(po) < rec.StorageRadius,
	}, nil
}
