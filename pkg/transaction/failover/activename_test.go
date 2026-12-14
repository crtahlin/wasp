// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package failover_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/transaction/backendmock"
)

// ActivePublicName names the serving endpoint by position, scheme and host,
// and follows a failover, without the secrets a configured URL can carry
// (#934: the below-floor warning names the endpoint).
func TestActivePublicName(t *testing.T) {
	t.Parallel()

	b := newBackend(t,
		endpoint("https://user:pass@primary.example.org/v3/pathkey?apikey=querykey",
			backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) { return 0, errDown })),
		endpoint("wss://secondary.example.org/ws/otherkey",
			backendmock.WithBlockNumberFunc(func(context.Context) (uint64, error) { return 1, nil })),
	)

	if got, want := b.ActivePublicName(), "#1 https://primary.example.org"; got != want {
		t.Fatalf("active name %q, want %q", got, want)
	}
	if _, err := b.BlockNumber(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := b.ActivePublicName()
	if want := "#2 wss://secondary.example.org"; got != want {
		t.Fatalf("active name after the failover %q, want %q", got, want)
	}
	for _, secret := range []string{"user", "pass", "pathkey", "querykey", "otherkey"} {
		if strings.Contains(got, secret) {
			t.Fatalf("active name %q shows %q", got, secret)
		}
	}
}
