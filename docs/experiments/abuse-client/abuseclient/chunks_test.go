// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	beeconfig "github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/pushsync/pb"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

func TestMineChunk(t *testing.T) {
	t.Parallel()

	anchor := swarm.RandAddress(t)
	for _, r := range [][2]uint8{{0, 0}, {3, 3}, {2, 6}, {8, 31}} {
		for i := 0; i < 5; i++ {
			ch, err := mineChunk(anchor, r[0], r[1], mineTries(r[0]))
			if err != nil {
				t.Fatal(err)
			}
			po := swarm.Proximity(anchor.Bytes(), ch.Address().Bytes())
			if po < r[0] || po > r[1] {
				t.Fatalf("range %v: got proximity %d", r, po)
			}
		}
	}
	if _, err := mineChunk(anchor, 30, 31, 4); !errors.Is(err, errMineExhausted) {
		t.Fatalf("got %v, want %v", err, errMineExhausted)
	}
}

func TestPrice(t *testing.T) {
	t.Parallel()

	a := swarm.MustParseHexAddress("8000000000000000000000000000000000000000000000000000000000000000")
	if got := price(a, a); got != basePrice {
		t.Fatalf("same address: got %d, want %d", got, basePrice)
	}
	b := swarm.MustParseHexAddress("0000000000000000000000000000000000000000000000000000000000000000")
	if got := price(a, b); got != 32*basePrice {
		t.Fatalf("proximity 0: got %d, want %d", got, 32*basePrice)
	}
}

// signedReceipt returns a receipt for addr signed by a fresh storer, and
// the storer's overlay.
func signedReceipt(t *testing.T, networkID uint64, addr swarm.Address, radius uint32) (*pb.Receipt, swarm.Address) {
	t.Helper()
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytes.Repeat([]byte{7}, 32)
	overlay, err := crypto.NewOverlayAddress(key.PublicKey, networkID, nonce)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := crypto.NewDefaultSigner(key).Sign(addr.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return &pb.Receipt{Address: addr.Bytes(), Signature: sig, Nonce: nonce, StorageRadius: radius}, overlay
}

// The check is Bee v2.8.4's: shallow when po < the origin's radius or
// po < the radius the receipt reports, deep otherwise.
func TestCheckReceipt(t *testing.T) {
	t.Parallel()

	const networkID = 10
	addr := swarm.RandAddress(t)
	rec, overlay := signedReceipt(t, networkID, addr, 0)
	po := swarm.Proximity(addr.Bytes(), overlay.Bytes())

	for _, tc := range []struct {
		name          string
		originRadius  uint8
		receiptRadius uint32
		shallow       bool
	}{
		{name: "both radii at the storer's proximity", originRadius: po, receiptRadius: uint32(po), shallow: false},
		{name: "both radii zero", shallow: false},
		{name: "origin radius above", originRadius: po + 1, shallow: true},
		{name: "receipt radius above", receiptRadius: uint32(po) + 1, shallow: true},
	} {
		r := *rec
		r.StorageRadius = tc.receiptRadius
		got, err := checkReceipt(&r, networkID, tc.originRadius)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !got.Signer.Equal(overlay) || got.PO != po || got.Shallow != tc.shallow {
			t.Fatalf("%s: got %+v, want signer %s po %d shallow %v", tc.name, got, overlay, po, tc.shallow)
		}
	}

	// A receipt checked with another network id names another signer.
	got, err := checkReceipt(rec, networkID+1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Signer.Equal(overlay) {
		t.Fatal("signer recovered with the wrong network id")
	}

	bad := *rec
	bad.Signature = []byte{1, 2, 3}
	if _, err := checkReceipt(&bad, networkID, 0); err == nil {
		t.Fatal("accepted a malformed signature")
	}
}

const (
	// testNetworkID is a private network: its chain is not fixed by the
	// network id, so any chain but mainnet's is accepted.
	testNetworkID = 7
	testChainID   = 12345
)

// stamperServer answers GET /wallet with chainID and POST
// /envelope/{address} the way the node does.
func stamperServer(t *testing.T, batch []byte, chainID int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/wallet" {
			_ = json.NewEncoder(w).Encode(walletResponse{ChainID: chainID})
			return
		}
		if r.Method != http.MethodPost || len(r.URL.Path) != len("/envelope/")+64 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Swarm-Postage-Batch-Id") != hex.EncodeToString(batch) {
			http.Error(w, "batch with id not found", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(envelopeResponse{
			Index:     hex.EncodeToString(make([]byte, 8)),
			Timestamp: hex.EncodeToString(bytes.Repeat([]byte{1}, 8)),
			Signature: hex.EncodeToString(bytes.Repeat([]byte{2}, 65)),
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestStamper(t *testing.T) {
	t.Parallel()

	batch := bytes.Repeat([]byte{9}, 32)
	srv := stamperServer(t, batch, testChainID)

	st, err := newStamper(srv.URL, batch).stamp(context.Background(), swarm.RandAddress(t))
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b[:32], batch) || b[40] != 1 || b[48] != 2 {
		t.Fatalf("unexpected stamp %x", b)
	}

	_, err = newStamper(srv.URL, bytes.Repeat([]byte{8}, 32)).stamp(context.Background(), swarm.RandAddress(t))
	if err == nil {
		t.Fatal("accepted a refused batch")
	}
	if bytes.Contains([]byte(err.Error()), []byte(srv.URL)) {
		t.Fatalf("error names the API address: %v", err)
	}
}

// The stamping node must not be on the mainnet chain, and must be on the
// chain the network id implies where the network fixes one.
func TestStamperCheckChain(t *testing.T) {
	t.Parallel()

	batch := bytes.Repeat([]byte{9}, 32)
	for _, tc := range []struct {
		networkID uint64
		chainID   int64
		want      error
	}{
		{networkID: 10, chainID: beeconfig.Testnet.ChainID},
		{networkID: 10, chainID: beeconfig.Mainnet.ChainID, want: errStamperMainnet},
		{networkID: 10, chainID: testChainID, want: errStamperChain},
		{networkID: 5, chainID: beeconfig.Testnet.ChainID},
		{networkID: 5, chainID: testChainID, want: errStamperChain},
		{networkID: testNetworkID, chainID: testChainID},
		{networkID: testNetworkID, chainID: beeconfig.Mainnet.ChainID, want: errStamperMainnet},
	} {
		srv := stamperServer(t, batch, tc.chainID)
		err := newStamper(srv.URL, batch).checkChain(context.Background(), tc.networkID)
		if !errors.Is(err, tc.want) {
			t.Fatalf("network %d, chain %d: got %v, want %v", tc.networkID, tc.chainID, err, tc.want)
		}
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A well-formed body, so only the status check refuses it.
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(walletResponse{ChainID: testChainID})
	}))
	t.Cleanup(failing.Close)
	if err := newStamper(failing.URL, batch).checkChain(context.Background(), testNetworkID); err == nil {
		t.Fatal("accepted a stamping node whose chain is unknown")
	}
}

// run checks the stamping node before it creates any identity: a run
// against a stamping node on mainnet fails with that error, not with a
// connection error to the (unreachable) target.
func TestRunRefusesMainnetStamper(t *testing.T) {
	t.Parallel()

	batch := bytes.Repeat([]byte{9}, 32)
	srv := stamperServer(t, batch, beeconfig.Mainnet.ChainID)
	m := validArgs()
	m["-network-id"] = strconv.Itoa(testNetworkID)
	m["-stamper-api"] = srv.URL
	m["-batch-id"] = hex.EncodeToString(batch)
	if err := run(context.Background(), argList(m), io.Discard, io.Discard); !errors.Is(err, errStamperMainnet) {
		t.Fatalf("got %v, want %v", err, errStamperMainnet)
	}
}

func TestBudget(t *testing.T) {
	t.Parallel()

	b := newBudget()
	if b.reserve(1) {
		t.Fatal("reserved before a threshold was announced")
	}
	b.setThreshold(100)
	if !b.reserve(60) {
		t.Fatal("refused a push within the threshold")
	}
	if b.reserve(50) {
		t.Fatal("reserved past the threshold with a push in flight")
	}
	b.release(60, true)
	if b.reserve(50) {
		t.Fatal("reserved past the threshold with the debt of a receipt")
	}
	if !b.reserve(40) {
		t.Fatal("refused a push that fits")
	}
	b.release(40, false)
	b.paid(30)
	if !b.reserve(70) {
		t.Fatal("refused a push after a payment made room")
	}
	b.release(70, false)
	b.paid(1000)
	if b.debt != 0 {
		t.Fatalf("debt %d after over-payment, want 0", b.debt)
	}
}
