// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// resetNonceFloorFor reads transaction-reset-nonce-floor as the start
// command does (#934).
func resetNonceFloorFor(t *testing.T, cfgBody string, args ...string) bool {
	t.Helper()

	c := &command{homeDir: t.TempDir()}
	if cfgBody != "" {
		p := filepath.Join(t.TempDir(), "bee.yaml")
		if err := os.WriteFile(p, []byte(cfgBody), 0o600); err != nil {
			t.Fatal(err)
		}
		c.cfgFile = p
	}
	cmd := &cobra.Command{Use: "start"}
	c.setAllFlags(cmd)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := c.initConfig(); err != nil {
		t.Fatal(err)
	}
	if err := c.config.BindPFlags(cmd.Flags()); err != nil {
		t.Fatal(err)
	}
	return c.config.GetBool(optionNameTransactionResetNonceFloor)
}

func TestTransactionResetNonceFloorSetting(t *testing.T) {
	t.Run("off by default", func(t *testing.T) {
		if resetNonceFloorFor(t, "") {
			t.Fatal("got true, want false")
		}
	})
	t.Run("config file on", func(t *testing.T) {
		if !resetNonceFloorFor(t, "transaction-reset-nonce-floor: true\n") {
			t.Fatal("got false, want true")
		}
	})
	t.Run("flag on", func(t *testing.T) {
		if !resetNonceFloorFor(t, "", "--transaction-reset-nonce-floor") {
			t.Fatal("got false, want true")
		}
	})
	t.Run("start passes it to the node", func(t *testing.T) {
		src, err := os.ReadFile("start.go")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(strings.Fields(string(src)), " "), "TransactionResetNonceFloor: c.config.GetBool(optionNameTransactionResetNonceFloor)") {
			t.Fatal("start.go does not pass transaction-reset-nonce-floor to the node options")
		}
	})
}
