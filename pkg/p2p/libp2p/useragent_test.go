// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package libp2p_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
)

// TestUserAgentIsStockBee is wasp #1058: a wasp node sends the stock Bee user
// agent, bee/<version> <go version> <os>/<arch>, with bee.Version, and no wasp
// token, so crawlers count it as a Bee node of its upstream release.
func TestUserAgentIsStockBee(t *testing.T) {
	t.Parallel()

	ua := libp2p.UserAgent()
	want := "bee/" + bee.Version + " " + libp2p.GoVersion(runtime.Version()) + " " + runtime.GOOS + "/" + runtime.GOARCH
	if ua != want {
		t.Fatalf("user agent %q, want %q", ua, want)
	}
	if strings.Contains(strings.ToLower(ua), "wasp") {
		t.Fatalf("user agent %q names wasp", ua)
	}
	if strings.Contains(ua, "X:") {
		t.Fatalf("user agent %q carries a GOEXPERIMENT suffix, which stock Bee does not send", ua)
	}
}

// TestUserAgentString pins the format against literals.
func TestUserAgentString(t *testing.T) {
	t.Parallel()

	got := libp2p.UserAgentString("2.8.5-96023aa4a", "go1.26.4", "linux", "amd64")
	if want := "bee/2.8.5-96023aa4a go1.26.4 linux/amd64"; got != want {
		t.Fatalf("user agent %q, want %q", got, want)
	}
}

// A GOEXPERIMENT build's runtime.Version carries a suffix stock Bee does not
// send; the agent drops it (wasp #1058).
func TestGoVersionDropsExperiment(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"go1.27.4":                  "go1.27.4",
		"go1.27.4-X:nogreenteagc":   "go1.27.4",
		"go1.27.4 X:nogreenteagc":   "go1.27.4",
		"devel go1.28-abcdef X:a,b": "devel go1.28-abcdef",
	} {
		if got := libp2p.GoVersion(in); got != want {
			t.Errorf("GoVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
