// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/cmd/bee/cmd"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/spf13/viper"
)

const testRPCEndpoint = "http://localhost:8545"

func TestResolveNodeMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		config   map[string]any
		wantMode node.NodeMode
		wantErr  string
		// wantOptions holds the values the resolver must leave in config for the
		// rest of startup to read. Keys not listed are not checked.
		wantOptions map[string]bool
	}{
		// ── node-mode set: the mode owns the config ──────────────────────────────
		{
			name: "full with rpc only implies swap, chequebook and incentives",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              true,
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: true,
			},
		},
		{
			name: "full with all options explicitly enabled succeeds",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "full",
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameSwapEnable:              true,
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: true,
			},
			wantMode: node.FullMode,
		},
		{
			name: "full without rpc is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode: "full",
			},
			wantErr: "full node requires blockchain-rpc-endpoint",
		},
		{
			// A non-staking full node is a legitimate opt-out.
			name: "full with storage-incentives explicitly false honors the opt-out",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "full",
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              true,
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			// Disabling swap must not drag an implied chequebook into a
			// contradiction the operator never wrote.
			name: "full with swap explicitly false leaves chequebook off",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameSwapEnable:           false,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: true,
			},
		},
		{
			// Receive-only swap: cash out cheques without issuing them.
			name: "full with chequebook explicitly false keeps swap on",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameChequebookEnable:     false,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:       true,
				cmd.OptionNameChequebookEnable: false,
			},
		},
		{
			name: "full with chequebook explicitly true and swap explicitly false is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameSwapEnable:           false,
				cmd.OptionNameChequebookEnable:     true,
			},
			wantErr: "chequebook-enable requires swap-enable",
		},
		{
			// NewBee never runs the reserve or the incentives agent for a
			// bootnode, so full mode must not imply swap, chequebook or
			// incentives there.
			name: "full bootnode does not imply swap, chequebook or incentives",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.OptionNameBootnodeMode:         true,
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name: "full bootnode with swap explicitly enabled enables chequebook",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.OptionNameBootnodeMode:         true,
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameSwapEnable:           true,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:       true,
				cmd.OptionNameChequebookEnable: true,
			},
		},
		{
			name: "full bootnode with storage-incentives explicitly false succeeds",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "full",
				cmd.OptionNameBootnodeMode:            true,
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
			wantMode: node.FullMode,
		},
		{
			name: "light with rpc succeeds without swap",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.LightMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name: "light with rpc, swap and chequebook succeeds",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameSwapEnable:           true,
				cmd.OptionNameChequebookEnable:     true,
			},
			wantMode: node.LightMode,
		},
		{
			name: "light without rpc is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode: "light",
			},
			wantErr: "light node requires blockchain-rpc-endpoint",
		},
		{
			name: "light with chequebook but no swap is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameChequebookEnable:     true,
			},
			wantErr: "chequebook-enable requires swap-enable",
		},
		{
			name: "light with swap enables chequebook",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameSwapEnable:           true,
			},
			wantMode: node.LightMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:       true,
				cmd.OptionNameChequebookEnable: true,
			},
		},
		{
			name: "light rejects storage-incentives-enable",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "light",
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameStorageIncentivesEnable: true,
			},
			wantErr: "light node cannot have storage-incentives-enable",
		},
		{
			name: "ultra-light succeeds",
			config: map[string]any{
				cmd.OptionNameNodeMode: "ultra-light",
			},
			wantMode: node.UltraLightMode,
		},
		{
			name: "ultra-light with rpc ignores rpc and succeeds",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "ultra-light",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.UltraLightMode,
		},
		{
			name: "ultra-light rejects swap-enable",
			config: map[string]any{
				cmd.OptionNameNodeMode:   "ultra-light",
				cmd.OptionNameSwapEnable: true,
			},
			wantErr: "ultra-light node cannot have swap-enable",
		},
		{
			name: "ultra-light rejects storage-incentives-enable",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "ultra-light",
				cmd.OptionNameStorageIncentivesEnable: true,
			},
			wantErr: "ultra-light node cannot have storage-incentives-enable",
		},
		{
			name: "ultra-light rejects chequebook-enable",
			config: map[string]any{
				cmd.OptionNameNodeMode:         "ultra-light",
				cmd.OptionNameChequebookEnable: true,
			},
			wantErr: "ultra-light node cannot have chequebook-enable",
		},
		{
			name: "node-mode takes precedence over legacy full-node",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.OptionNameFullNode:             true,
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.LightMode,
		},
		{
			name: "invalid node-mode value is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode: "superlight",
			},
			wantErr: "invalid node-mode",
		},
		{
			name: "uppercase node-mode is accepted",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "FULL",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.FullMode,
		},
		{
			name: "node-mode surrounded by whitespace is accepted",
			config: map[string]any{
				cmd.OptionNameNodeMode:             " light ",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.LightMode,
		},
		{
			name: "whitespace-only node-mode is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode: "  ",
			},
			wantErr: "invalid node-mode",
		},
		{
			name: "full with whitespace-only rpc is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "full",
				cmd.ConfigKeyBlockchainRpcEndpoint: "  ",
			},
			wantErr: "full node requires blockchain-rpc-endpoint",
		},
		{
			name: "light with whitespace-only rpc is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.ConfigKeyBlockchainRpcEndpoint: "  ",
			},
			wantErr: "light node requires blockchain-rpc-endpoint",
		},
		{
			name: "light rejects reserve-capacity-doubling",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "light",
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameReserveCapacityDoubling: 1,
			},
			wantErr: "reserve capacity doubling is only allowed for full nodes",
		},
		{
			name: "full accepts reserve-capacity-doubling",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "full",
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameReserveCapacityDoubling: 1,
			},
			wantMode: node.FullMode,
		},
		{
			name: "light rejects chequebook-verification",
			config: map[string]any{
				cmd.OptionNameNodeMode:               "light",
				cmd.ConfigKeyBlockchainRpcEndpoint:   testRPCEndpoint,
				cmd.OptionNameSwapEnable:             true,
				cmd.OptionNameChequebookVerification: true,
			},
			wantErr: "chequebook-verification requires",
		},
		{
			name: "full with swap off accepts chequebook-verification",
			config: map[string]any{
				cmd.OptionNameNodeMode:               "full",
				cmd.ConfigKeyBlockchainRpcEndpoint:   testRPCEndpoint,
				cmd.OptionNameSwapEnable:             false,
				cmd.OptionNameChequebookVerification: true,
			},
			wantMode: node.FullMode,
		},
		{
			name: "full bootnode without swap accepts chequebook-verification",
			config: map[string]any{
				cmd.OptionNameNodeMode:               "full",
				cmd.ConfigKeyBlockchainRpcEndpoint:   testRPCEndpoint,
				cmd.OptionNameBootnodeMode:           true,
				cmd.OptionNameChequebookVerification: true,
			},
			wantMode: node.FullMode,
		},
		{
			name: "full accepts chequebook-verification",
			config: map[string]any{
				cmd.OptionNameNodeMode:               "full",
				cmd.ConfigKeyBlockchainRpcEndpoint:   testRPCEndpoint,
				cmd.OptionNameChequebookVerification: true,
			},
			wantMode: node.FullMode,
		},
		{
			name: "bootnode implies no swap, chequebook or incentives",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "bootnode",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameBootnodeMode:            true,
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name: "uppercase bootnode is accepted",
			config: map[string]any{
				cmd.OptionNameNodeMode:             " BOOTNODE ",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantMode:    node.FullMode,
			wantOptions: map[string]bool{cmd.OptionNameBootnodeMode: true},
		},
		{
			name: "bootnode without rpc is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode: "bootnode",
			},
			wantErr: "bootnode requires blockchain-rpc-endpoint",
		},
		{
			name: "bootnode with swap enables chequebook",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "bootnode",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameSwapEnable:           true,
			},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameBootnodeMode:     true,
				cmd.OptionNameSwapEnable:       true,
				cmd.OptionNameChequebookEnable: true,
			},
		},
		{
			name: "bootnode accepts storage incentives it cannot use and reserve doubling",
			config: map[string]any{
				cmd.OptionNameNodeMode:                "bootnode",
				cmd.ConfigKeyBlockchainRpcEndpoint:    testRPCEndpoint,
				cmd.OptionNameStorageIncentivesEnable: true,
				cmd.OptionNameReserveCapacityDoubling: 1,
			},
			wantMode:    node.FullMode,
			wantOptions: map[string]bool{cmd.OptionNameBootnodeMode: true},
		},
		{
			name: "bootnode rejects chequebook without swap",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "bootnode",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameChequebookEnable:     true,
			},
			wantErr: "chequebook-enable requires swap-enable",
		},
		{
			name: "bootnode overrides an explicit bootnode-mode false",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "bootnode",
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
				cmd.OptionNameBootnodeMode:         false,
			},
			wantMode:    node.FullMode,
			wantOptions: map[string]bool{cmd.OptionNameBootnodeMode: true},
		},
		{
			name: "bootnode accepts chequebook-verification without swap",
			config: map[string]any{
				cmd.OptionNameNodeMode:               "bootnode",
				cmd.ConfigKeyBlockchainRpcEndpoint:   testRPCEndpoint,
				cmd.OptionNameChequebookVerification: true,
			},
			wantMode: node.FullMode,
		},
		{
			name: "light bootnode is rejected",
			config: map[string]any{
				cmd.OptionNameNodeMode:             "light",
				cmd.OptionNameBootnodeMode:         true,
				cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint,
			},
			wantErr: "boot node must be started as a full node",
		},

		// ── node-mode unset: legacy behavior, as before node-mode ───────────────
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Start from the real start flags, so options a case leaves out
			// keep their production defaults.
			cfg := boundStartConfig(t, nil)
			for k, v := range tt.config {
				cfg.Set(k, v)
			}

			gotMode, err := cmd.ResolveNodeModeForTest(cfg)

			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil (mode=%q)", tt.wantErr, gotMode)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %q", tt.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotMode != tt.wantMode {
				t.Errorf("got mode %q, want %q", gotMode, tt.wantMode)
			}
			for key, want := range tt.wantOptions {
				if got := cfg.GetBool(key); got != want {
					t.Errorf("option %q: got %t, want %t", key, got, want)
				}
			}
		})
	}
}

// TestResolveNodeModeWithBoundFlags runs the resolver against a viper bound to
// the real start command flags, as production does, so the flag defaults are
// exercised: an unset node-mode must select the legacy regime, and the flag
// defaults of the sub-options must not count as explicitly set.
func TestResolveNodeModeWithBoundFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		args        []string
		wantMode    node.NodeMode
		wantErr     string
		wantOptions map[string]bool
	}{
		{
			// wasp leaves the mode unset without node-mode: full-node and
			// the chain endpoints decide in NewBee, as before.
			name:     "no flags selects legacy regime and keeps old defaults",
			args:     nil,
			wantMode: "",
			wantOptions: map[string]bool{
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: true,
			},
		},
		{
			name:     "node-mode full with rpc implies the full stack",
			args:     []string{"--node-mode=full", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              true,
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: true,
			},
		},
		{
			name:     "node-mode light with rpc leaves swap and chequebook off",
			args:     []string{"--node-mode=light", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			wantMode: node.LightMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name:     "node-mode full bootnode does not inherit chequebook or incentives defaults",
			args:     []string{"--node-mode=full", "--bootnode-mode", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name:     "node-mode bootnode does not inherit chequebook or incentives defaults",
			args:     []string{"--node-mode=bootnode", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameBootnodeMode:            true,
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name:     "node-mode full bootnode with swap enables chequebook",
			args:     []string{"--node-mode=full", "--bootnode-mode", "--swap-enable", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              true,
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name:     "node-mode ultra-light leaves chequebook and incentives off",
			args:     []string{"--node-mode=ultra-light"},
			wantMode: node.UltraLightMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              false,
				cmd.OptionNameChequebookEnable:        false,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
		{
			name:    "node-mode ultra-light rejects chequebook-enable",
			args:    []string{"--node-mode=ultra-light", "--chequebook-enable"},
			wantErr: "ultra-light node cannot have chequebook-enable",
		},
		{
			name:     "node-mode full with incentives explicitly disabled",
			args:     []string{"--node-mode=full", "--blockchain-rpc-endpoint=" + testRPCEndpoint, "--storage-incentives-enable=false"},
			wantMode: node.FullMode,
			wantOptions: map[string]bool{
				cmd.OptionNameSwapEnable:              true,
				cmd.OptionNameChequebookEnable:        true,
				cmd.OptionNameStorageIncentivesEnable: false,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := boundStartConfig(t, tt.args)

			gotMode, err := cmd.ResolveNodeModeForTest(cfg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotMode != tt.wantMode {
				t.Errorf("got mode %q, want %q", gotMode, tt.wantMode)
			}
			for key, want := range tt.wantOptions {
				if got := cfg.GetBool(key); got != want {
					t.Errorf("option %q: got %t, want %t", key, got, want)
				}
			}
		})
	}
}

func TestResolveNodeModeWarnings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		// wantErr is the expected resolution error, empty for none. want lists
		// substrings the log must contain; absent lists substrings it must not.
		wantErr      string
		want, absent []string
	}{
		{
			name: "ultra-light with rpc",
			args: []string{"--node-mode=ultra-light", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want: []string{"blockchain-rpc-endpoint is ignored in ultra-light mode"},
		},
		{
			name:   "ultra-light without rpc",
			args:   []string{"--node-mode=ultra-light"},
			absent: []string{"blockchain-rpc-endpoint is ignored"},
		},
		{
			name:   "light with rpc",
			args:   []string{"--node-mode=light", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			absent: []string{"blockchain-rpc-endpoint is ignored"},
		},
		{
			name: "light without swap explains the upload limit",
			args: []string{"--node-mode=light", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want: []string{"uploads and downloads are limited to the free pseudosettle allowance"},
		},
		{
			name:   "light with swap does not explain the upload limit",
			args:   []string{"--node-mode=light", "--swap-enable", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			absent: []string{"pseudosettle allowance"},
		},
		{
			name:   "full without swap does not explain the upload limit",
			args:   []string{"--node-mode=full", "--swap-enable=false", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			absent: []string{"pseudosettle allowance"},
		},
		{
			name:   "full with swap explicitly disabled reports it at info",
			args:   []string{"--node-mode=full", "--swap-enable=false", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want:   []string{`"level"="info"`, `"msg"="option implied by node-mode is explicitly disabled" "node_mode"="full" "option"="swap-enable"`},
			absent: []string{`"level"="warning"`},
		},
		{
			name:   "full with implied options unset does not report them",
			args:   []string{"--node-mode=full", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			absent: []string{"explicitly disabled"},
		},
		{
			name: "full bootnode with storage incentives enabled",
			args: []string{"--node-mode=full", "--bootnode-mode", "--storage-incentives-enable", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want: []string{"storage-incentives-enable has no effect on a bootnode"},
		},
		{
			name:   "full bootnode without storage incentives",
			args:   []string{"--node-mode=full", "--bootnode-mode", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			absent: []string{"has no effect on a bootnode"},
		},
		{
			name: "full with bootnode-mode is deprecated in favor of node-mode bootnode",
			args: []string{"--node-mode=full", "--bootnode-mode", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want: []string{"bootnode-mode is deprecated; use node-mode: bootnode"},
		},
		{
			name:   "node-mode bootnode is not deprecated",
			args:   []string{"--node-mode=bootnode", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			absent: []string{"is deprecated", "has no effect", "is ignored"},
		},
		{
			name:   "bootnode warns about storage incentives it cannot use",
			args:   []string{"--node-mode=bootnode", "--storage-incentives-enable", "--reserve-capacity-doubling=1", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want:   []string{"storage-incentives-enable has no effect on a bootnode"},
			absent: []string{"reserve-capacity-doubling"},
		},
		{
			name: "bootnode reports an ignored bootnode-mode false",
			args: []string{"--node-mode=bootnode", "--bootnode-mode=false", "--blockchain-rpc-endpoint=" + testRPCEndpoint},
			want: []string{"bootnode-mode=false is ignored with node-mode: bootnode"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := boundStartConfig(t, tc.args)

			var buf bytes.Buffer
			logger := log.NewLogger("resolve-node-mode-"+t.Name(), log.WithSink(&buf))
			_, err := cmd.ResolveNodeModeWithLoggerForTest(cfg, logger)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
			for _, w := range tc.want {
				if !strings.Contains(buf.String(), w) {
					t.Errorf("log does not contain %q; log: %s", w, buf.String())
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(buf.String(), a) {
					t.Errorf("log contains %q; log: %s", a, buf.String())
				}
			}
		})
	}
}

// TestNodeModeBootnodeMatchesFullBootnode checks that node-mode: bootnode
// resolves exactly like node-mode: full with the deprecated bootnode-mode for
// every combination of the options a bootnode config may carry: the same mode
// and option values, or the same error.
func TestNodeModeBootnodeMatchesFullBootnode(t *testing.T) {
	t.Parallel()

	tri := []string{"", "true", "false"}
	options := []string{
		cmd.OptionNameBootnodeMode,
		cmd.OptionNameSwapEnable,
		cmd.OptionNameChequebookEnable,
		cmd.OptionNameStorageIncentivesEnable,
		cmd.OptionNameChequebookVerification,
	}
	resolve := func(args []string) string {
		cfg := boundStartConfig(t, args)
		mode, err := cmd.ResolveNodeModeForTest(cfg)
		if err != nil {
			return "error: " + err.Error()
		}
		got := fmt.Sprintf("mode=%s reserve-capacity-doubling=%d", mode, cfg.GetInt(cmd.OptionNameReserveCapacityDoubling))
		for _, o := range options {
			got += fmt.Sprintf(" %s=%t", o, cfg.GetBool(o))
		}
		return got
	}

	var compared int
	for _, rpc := range []bool{false, true} {
		for _, swap := range tri {
			for _, chequebook := range tri {
				for _, incentives := range tri {
					for _, verification := range []string{"", "true"} {
						for _, doubling := range []string{"", "1"} {
							var rest []string
							add := func(name, value string) {
								if value != "" {
									rest = append(rest, "--"+name+"="+value)
								}
							}
							if rpc {
								add("blockchain-rpc-endpoint", testRPCEndpoint)
							}
							add(cmd.OptionNameSwapEnable, swap)
							add(cmd.OptionNameChequebookEnable, chequebook)
							add(cmd.OptionNameStorageIncentivesEnable, incentives)
							add(cmd.OptionNameChequebookVerification, verification)
							add(cmd.OptionNameReserveCapacityDoubling, doubling)

							bootnode := resolve(append([]string{"--node-mode=bootnode"}, rest...))
							alias := resolve(append([]string{"--node-mode=full", "--bootnode-mode"}, rest...))
							if bootnode != alias {
								t.Errorf("%v:\n  node-mode=bootnode:            %s\n  node-mode=full, bootnode-mode: %s", rest, bootnode, alias)
							}
							compared++
						}
					}
				}
			}
		}
	}
	t.Logf("compared %d option combinations", compared)
}

// boundStartConfig returns a viper bound to the real start command flags
// parsed from args, as production does.
func boundStartConfig(t *testing.T, args []string) *viper.Viper {
	t.Helper()

	root, err := cmd.NewCommand(cmd.WithHomeDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	startCmd := root.SubCommandForTest("start")
	if startCmd == nil {
		t.Fatal("start subcommand not found")
	}
	if err := startCmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	cfg := viper.New()
	if err := cmd.BindStartFlagsForTest(cfg, startCmd); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestResolveNodeModeLegacyLeavesModeUnset: without node-mode wasp neither
// infers a mode nor rejects a configuration (Bee v2.8.4 does both), so
// every configuration that started before the sync still starts, and its
// option values are left as configured.
func TestResolveNodeModeLegacyLeavesModeUnset(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		config map[string]any
	}{
		{name: "nothing set"},
		{name: "full-node without rpc", config: map[string]any{cmd.OptionNameFullNode: true}},
		{name: "full-node with rpc", config: map[string]any{cmd.OptionNameFullNode: true, cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint}},
		{name: "light with swap", config: map[string]any{cmd.ConfigKeyBlockchainRpcEndpoint: testRPCEndpoint, cmd.OptionNameSwapEnable: true}},
		{name: "bootnode without full-node", config: map[string]any{cmd.OptionNameBootnodeMode: true}},
		{name: "chequebook without swap", config: map[string]any{cmd.OptionNameChequebookEnable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := viper.New()
			for k, v := range tc.config {
				cfg.Set(k, v)
			}
			before := cfg.AllSettings()
			mode, err := cmd.ResolveNodeModeForTest(cfg)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if mode != "" {
				t.Fatalf("mode %q, want unset", mode)
			}
			if after := cfg.AllSettings(); len(after) != len(before) {
				t.Fatalf("config changed: before %v, after %v", before, after)
			}
		})
	}
}
