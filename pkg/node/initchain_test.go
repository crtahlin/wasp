// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/statestore/mock"
)

// fakeRPC is a JSON-RPC endpoint that reports a chain ID and answers the
// few calls InitChain makes.
func fakeRPC(t *testing.T, chainID int64) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var result any
		switch req.Method {
		case "web3_clientVersion":
			result = "fake/v1"
		case "eth_chainId":
			result = fmt.Sprintf("0x%x", chainID)
		case "eth_blockNumber":
			result = "0x10"
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"not served"}}`, req.ID)
			return
		}
		b, _ := json.Marshal(result)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func initChainOn(t *testing.T, accepted AcceptedChains, chains ...int64) (int64, error, error) {
	t.Helper()
	key, err := crypto.GenerateSecp256k1Key()
	if err != nil {
		t.Fatal(err)
	}
	urls := make([]string, 0, len(chains))
	for _, c := range chains {
		urls = append(urls, fakeRPC(t, c))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	backend, _, chainID, monitor, txs, refusal, err := InitChain(ctx, log.Noop, mock.NewStateStore(), accepted,
		crypto.NewDefaultSigner(key), 5*time.Second, true, 0, 0,
		BlockchainRPCConfig{Endpoints: urls, DialTimeout: time.Second, TLSTimeout: time.Second, IdleTimeout: time.Second, Keepalive: time.Second}, 10, 0)
	if err == nil {
		_ = txs.Close()
		_ = monitor.Close()
		backend.Close()
	}
	return chainID, refusal, err
}

// TestInitChainCheck1 checks check 1 with a chain profile (spec section 12,
// "Check 1 with a profile"): the profile's chain is accepted; the persisted
// chain or the network-ID preset's chain is accepted with a refusal the
// node raises after its early reveal has started; any other chain is
// refused at once, as before profiles.
func TestInitChainCheck1(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		accepted    AcceptedChains
		chains      []int64
		wantRefusal string
		wantErr     string
	}{
		{"profile chain", AcceptedChains{Profile: 12345, NetworkPreset: 100}, []int64{12345}, "", ""},
		{"profile chain, two endpoints", AcceptedChains{Profile: 12345, NetworkPreset: 100}, []int64{12345, 12345}, "", ""},
		{"network preset chain", AcceptedChains{Profile: 12345, NetworkPreset: 100}, []int64{100}, "is on chain 100, but the chain profile is for chain 12345", ""},
		{"persisted chain", AcceptedChains{Profile: 12345, Persisted: 777, NetworkPreset: 100}, []int64{777, 777}, "is on chain 777", ""},
		{"no accepted chain", AcceptedChains{Profile: 12345, Persisted: 777, NetworkPreset: 100}, []int64{999}, "", "connected to wrong network: expected chain id 12345, got 999"},
		{"endpoints disagree", AcceptedChains{Profile: 12345, NetworkPreset: 100}, []int64{12345, 100}, "", "endpoints disagree"},
		// The path every node took before profiles: one accepted chain.
		{"single, right chain", AcceptedChains{Profile: 100, NetworkPreset: 100}, []int64{100}, "", ""},
		{"single, wrong chain", AcceptedChains{Profile: 100, NetworkPreset: 100}, []int64{11155111}, "", "is on chain 11155111, but this node is configured for 100"},
		{"any chain", AcceptedChains{Profile: -1, Persisted: 777, NetworkPreset: -1}, []int64{4321}, "", ""},
		// A file profile on a network ID without a fixed chain (4242): the
		// network-ID preset accepts the endpoint's chain, so another chain
		// than the profile's is a refusal raised later, not at once.
		{"no fixed chain, profile chain", AcceptedChains{Profile: 12345, NetworkPreset: -1}, []int64{12345}, "", ""},
		{"no fixed chain, other chain", AcceptedChains{Profile: 12345, NetworkPreset: -1}, []int64{4321}, "is on chain 4321, but the chain profile is for chain 12345", ""},
		{"no fixed chain, persisted chain", AcceptedChains{Profile: 12345, Persisted: 777, NetworkPreset: -1}, []int64{777}, "is on chain 777", ""},
		{"no fixed chain, persisted elsewhere, other chain", AcceptedChains{Profile: 12345, Persisted: 777, NetworkPreset: -1}, []int64{4321}, "is on chain 4321", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chainID, refusal, err := initChainOn(t, tc.accepted, tc.chains...)
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %v, want %q", err, tc.wantErr)
				}
				return
			case err != nil:
				t.Fatalf("error %v", err)
			}
			if chainID != tc.chains[0] {
				t.Errorf("chain id %d, want %d", chainID, tc.chains[0])
			}
			if tc.wantRefusal == "" {
				if refusal != nil {
					t.Errorf("refusal %v, want none", refusal)
				}
			} else if refusal == nil || !strings.Contains(refusal.Error(), tc.wantRefusal) {
				t.Errorf("refusal %v, want %q", refusal, tc.wantRefusal)
			}
		})
	}
}

// TestDialEndpointFollowsTheAcceptedChain checks that an endpoint adopted
// after start must be on the chain InitChain accepted, not on any chain.
func TestDialEndpointFollowsTheAcceptedChain(t *testing.T) {
	t.Parallel()

	url := fakeRPC(t, 100)
	want := int64(-1)
	dial := dialEndpoint(url, http.DefaultTransport.(*http.Transport), func() int64 { return want }, 0, 5*time.Second, 10, 0)
	b, err := dial(context.Background())
	if err != nil {
		t.Fatalf("any chain: %v", err)
	}
	b.Close()

	want = 12345
	if _, err := dial(context.Background()); err == nil || !strings.Contains(err.Error(), "is on chain 100") {
		t.Fatalf("after the accepted chain is fixed: %v", err)
	}
}

// TestInitChainFixesTheDialChain checks that, when more than one chain can
// be accepted, an endpoint adopted later must be on the chain InitChain
// accepted, not on any chain.
func TestInitChainFixesTheDialChain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		accepted AcceptedChains
		chain    int64
		want     int64
	}{
		{"profile chain", AcceptedChains{Profile: 12345, NetworkPreset: 100}, 12345, 12345},
		{"network preset chain, refused later", AcceptedChains{Profile: 12345, NetworkPreset: 100}, 100, 100},
		{"single chain, as before", AcceptedChains{Profile: 100, NetworkPreset: 100}, 100, 100},
		{"any chain, as before", AcceptedChains{Profile: -1, NetworkPreset: -1}, 4321, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, err := crypto.GenerateSecp256k1Key()
			if err != nil {
				t.Fatal(err)
			}
			var dialChain func() int64
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, dialChainObserverKey{}, func(f func() int64) { dialChain = f })
			urls := []string{fakeRPC(t, tc.chain), fakeRPC(t, tc.chain)}
			backend, _, _, monitor, txs, _, err := InitChain(ctx, log.Noop, mock.NewStateStore(), tc.accepted,
				crypto.NewDefaultSigner(key), 5*time.Second, true, 0, 0,
				BlockchainRPCConfig{Endpoints: urls, DialTimeout: time.Second, TLSTimeout: time.Second, IdleTimeout: time.Second, Keepalive: time.Second}, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = txs.Close()
				_ = monitor.Close()
				backend.Close()
			}()
			if dialChain == nil {
				t.Fatal("the dial chain was not observed")
			}
			if got := dialChain(); got != tc.want {
				t.Errorf("a later endpoint must be on chain %d, want %d", got, tc.want)
			}
		})
	}
}
