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

// feeCapsFor reads transaction-min-fee-cap and transaction-max-fee-cap as
// the start command does (#936).
func feeCapsFor(t *testing.T, cfgBody string, args ...string) (uint64, uint64) {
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
	return c.config.GetUint64(optionNameTransactionMinFeeCap), c.config.GetUint64(optionNameTransactionMaxFeeCap)
}

func TestTransactionFeeCapSettings(t *testing.T) {
	t.Run("off by default", func(t *testing.T) {
		if lo, hi := feeCapsFor(t, ""); lo != 0 || hi != 0 {
			t.Fatalf("got %d and %d, want 0 and 0", lo, hi)
		}
	})
	t.Run("config file", func(t *testing.T) {
		lo, hi := feeCapsFor(t, "transaction-min-fee-cap: 100000000\ntransaction-max-fee-cap: 2000000000\n")
		if lo != 100_000_000 || hi != 2_000_000_000 {
			t.Fatalf("got %d and %d, want 100000000 and 2000000000", lo, hi)
		}
	})
	t.Run("flags", func(t *testing.T) {
		lo, hi := feeCapsFor(t, "", "--transaction-min-fee-cap=7", "--transaction-max-fee-cap=9")
		if lo != 7 || hi != 9 {
			t.Fatalf("got %d and %d, want 7 and 9", lo, hi)
		}
	})
	t.Run("start passes them to the node", func(t *testing.T) {
		src, err := os.ReadFile("start.go")
		if err != nil {
			t.Fatal(err)
		}
		flat := strings.Join(strings.Fields(string(src)), " ")
		for _, want := range []string{
			"TransactionMinFeeCap: c.config.GetUint64(optionNameTransactionMinFeeCap)",
			"TransactionMaxFeeCap: c.config.GetUint64(optionNameTransactionMaxFeeCap)",
		} {
			if !strings.Contains(flat, want) {
				t.Fatalf("start.go does not contain %q", want)
			}
		}
	})
	t.Run("the node passes them to the transaction service", func(t *testing.T) {
		src, err := os.ReadFile(filepath.Join("..", "..", "..", "pkg", "node", "node.go"))
		if err != nil {
			t.Fatal(err)
		}
		flat := strings.Join(strings.Fields(string(src)), " ")
		for _, want := range []string{
			"transaction.WithFeeCapBounds(o.TransactionMinFeeCap, o.TransactionMaxFeeCap)",
			"transaction.ValidateFeeCapBounds(o.TransactionMinFeeCap, o.TransactionMaxFeeCap)",
		} {
			if !strings.Contains(flat, want) {
				t.Fatalf("pkg/node/node.go does not contain %q", want)
			}
		}
	})
}
