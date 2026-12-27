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
	want := "bee/" + bee.Version + " " + runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
	if ua != want {
		t.Fatalf("user agent %q, want %q", ua, want)
	}
	if strings.Contains(strings.ToLower(ua), "wasp") {
		t.Fatalf("user agent %q names wasp", ua)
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
