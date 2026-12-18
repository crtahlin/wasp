// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

// pushsyncWaitOnOverdraftFor reads pushsync-wait-on-overdraft through the
// helper the start command uses to fill node.Options (#986).
func pushsyncWaitOnOverdraftFor(t *testing.T, cfgBody string, args ...string) bool {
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
	return pushsyncWaitOnOverdraft(c.config)
}

func TestPushsyncWaitOnOverdraftSetting(t *testing.T) {
	t.Run("off by default", func(t *testing.T) {
		if pushsyncWaitOnOverdraftFor(t, "") {
			t.Fatal("got true, want false")
		}
	})
	t.Run("widening on leaves it off", func(t *testing.T) {
		if pushsyncWaitOnOverdraftFor(t, "pushsync-widen-on-want-self: true\n") {
			t.Fatal("got true, want false")
		}
	})
	t.Run("config file on", func(t *testing.T) {
		if !pushsyncWaitOnOverdraftFor(t, "pushsync-wait-on-overdraft: true\n") {
			t.Fatal("got false, want true")
		}
	})
	t.Run("environment on", func(t *testing.T) {
		t.Setenv("BEE_PUSHSYNC_WAIT_ON_OVERDRAFT", "true")
		if !pushsyncWaitOnOverdraftFor(t, "") {
			t.Fatal("got false, want true")
		}
	})
	t.Run("flag on", func(t *testing.T) {
		if !pushsyncWaitOnOverdraftFor(t, "", "--pushsync-wait-on-overdraft") {
			t.Fatal("got false, want true")
		}
	})
}
