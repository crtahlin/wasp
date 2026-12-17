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

// pushsyncRepeatFastPathFor reads pushsync-repeat-fast-path through the
// helper the start command uses to fill node.Options (#969).
func pushsyncRepeatFastPathFor(t *testing.T, cfgBody string, args ...string) bool {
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
	return pushsyncRepeatFastPath(c.config)
}

func TestPushsyncRepeatFastPathSetting(t *testing.T) {
	t.Run("off by default", func(t *testing.T) {
		if pushsyncRepeatFastPathFor(t, "") {
			t.Fatal("got true, want false")
		}
	})
	t.Run("another option on leaves it off", func(t *testing.T) {
		if pushsyncRepeatFastPathFor(t, "stop-wait-for-reveal: true\n") {
			t.Fatal("got true, want false")
		}
	})
	t.Run("config file on", func(t *testing.T) {
		if !pushsyncRepeatFastPathFor(t, "pushsync-repeat-fast-path: true\n") {
			t.Fatal("got false, want true")
		}
	})
	t.Run("config file off", func(t *testing.T) {
		if pushsyncRepeatFastPathFor(t, "pushsync-repeat-fast-path: false\n") {
			t.Fatal("got true, want false")
		}
	})
	t.Run("environment on", func(t *testing.T) {
		t.Setenv("BEE_PUSHSYNC_REPEAT_FAST_PATH", "true")
		if !pushsyncRepeatFastPathFor(t, "") {
			t.Fatal("got false, want true")
		}
	})
	t.Run("flag on", func(t *testing.T) {
		if !pushsyncRepeatFastPathFor(t, "", "--pushsync-repeat-fast-path") {
			t.Fatal("got false, want true")
		}
	})
}
