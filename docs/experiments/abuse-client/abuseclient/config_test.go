// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

const (
	testTarget = "/ip4/127.0.0.1/tcp/1634/p2p/16Uiu2HAmTm8rHGMBbkhEdPCvgzNsT6ia5jTe3jyYHw1YWZRBLmKd"
	testBatch  = "0101010101010101010101010101010101010101010101010101010101010101"
)

// validArgs is a complete, valid command line; each case below removes or
// changes one flag.
func validArgs() map[string]string {
	return map[string]string{
		"-target":      testTarget,
		"-network-id":  "10",
		"-pattern":     patternRepeatHeld,
		"-rate":        "10",
		"-duration":    "1m",
		"-stamper-api": "http://stamper.invalid",
		"-batch-id":    testBatch,
	}
}

func argList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func TestParseConfigRefuses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		edit func(map[string]string)
		want error
		text string
	}{
		{name: "no target", edit: func(m map[string]string) { delete(m, "-target") }, want: errNoTarget},
		{name: "empty target", edit: func(m map[string]string) { m["-target"] = "" }, want: errNoTarget},
		{name: "target without peer id", edit: func(m map[string]string) { m["-target"] = "/ip4/127.0.0.1/tcp/1634" }, want: errTargetNoPeerID},
		{name: "target not a multiaddress", edit: func(m map[string]string) { m["-target"] = "127.0.0.1:1634" }, text: "-target"},
		{name: "no network id", edit: func(m map[string]string) { delete(m, "-network-id") }, want: errNoNetworkID},
		{name: "mainnet", edit: func(m map[string]string) { m["-network-id"] = "1" }, want: errMainnet},
		{name: "no pattern", edit: func(m map[string]string) { delete(m, "-pattern") }, want: errNoPattern},
		{name: "unknown pattern", edit: func(m map[string]string) { m["-pattern"] = "pullsync" }, text: "-pattern"},
		{name: "no rate", edit: func(m map[string]string) { delete(m, "-rate") }, want: errNoRate},
		{name: "negative rate", edit: func(m map[string]string) { m["-rate"] = "-1" }, want: errNoRate},
		{name: "no duration", edit: func(m map[string]string) { delete(m, "-duration") }, want: errNoDuration},
		{name: "duration over an hour", edit: func(m map[string]string) { m["-duration"] = "61m" }, want: errLongDuration},
		{name: "no stamper", edit: func(m map[string]string) { delete(m, "-stamper-api") }, want: errNoStamper},
		{name: "no batch", edit: func(m map[string]string) { delete(m, "-batch-id") }, want: errNoStamper},
		{name: "short batch", edit: func(m map[string]string) { m["-batch-id"] = "0101" }, text: "-batch-id"},
		{name: "po range inverted", edit: func(m map[string]string) { m["-po-min"] = "9"; m["-po-max"] = "8" }, text: "-po-min"},
		{name: "po-min too deep to mine", edit: func(m map[string]string) { m["-po-min"] = "21" }, text: "2^24"},
		{name: "zero identities", edit: func(m map[string]string) { m["-identities"] = "0" }, text: "-identities"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := validArgs()
			tc.edit(m)
			_, err := parseConfig(argList(m), io.Discard)
			if err == nil {
				t.Fatal("accepted")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("got %v, want it to mention %q", err, tc.text)
			}
		})
	}
}

// The safety checks run before anything else: a run without a target or
// on mainnet is refused even when every other flag is missing too.
func TestParseConfigSafetyFirst(t *testing.T) {
	t.Parallel()

	if _, err := parseConfig(nil, io.Discard); !errors.Is(err, errNoTarget) {
		t.Fatalf("no flags: got %v, want %v", err, errNoTarget)
	}
	if _, err := parseConfig([]string{"-target=" + testTarget}, io.Discard); !errors.Is(err, errNoNetworkID) {
		t.Fatalf("target only: got %v, want %v", err, errNoNetworkID)
	}
	if _, err := parseConfig([]string{"-target=" + testTarget, "-network-id=1"}, io.Discard); !errors.Is(err, errMainnet) {
		t.Fatalf("mainnet: got %v, want %v", err, errMainnet)
	}
}

func TestParseConfigValid(t *testing.T) {
	t.Parallel()

	m := validArgs()
	m["-network-id"] = "5"
	m["-pattern"] = patternStrictOrigin
	m["-anchor"] = testBatch
	m["-po-min"] = "3"
	m["-po-max"] = "4"
	c, err := parseConfig(argList(m), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.NetworkID != 5 || c.Pattern != patternStrictOrigin || c.Rate != 10 || c.POMin != 3 || c.POMax != 4 || !c.AnchorSet || c.Retries != defaultRetries {
		t.Fatalf("unexpected config %+v", c)
	}
}

// run refuses mainnet before it creates any identity or connection.
func TestRunRefusesMainnet(t *testing.T) {
	t.Parallel()

	m := validArgs()
	m["-network-id"] = "1"
	if err := run(context.Background(), argList(m), io.Discard, io.Discard); !errors.Is(err, errMainnet) {
		t.Fatalf("got %v, want %v", err, errMainnet)
	}
	if _, err := newIdentity(context.Background(), mainnetNetworkID, "127.0.0.1:0", nil); !errors.Is(err, errMainnet) {
		t.Fatalf("newIdentity: got %v, want %v", err, errMainnet)
	}
}
