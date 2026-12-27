// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bee

import (
	"strconv"
	"strings"
	"time"
)

var (
	version    string // automatically set semantic version number
	commitHash string // automatically set git commit hash
	commitTime string // automatically set git commit time

	// upstreamBase is the ethersphere/bee release tag this fork is currently
	// synced to, injected at build time from the repo-root .upstream-base file.
	// This fork carries its own semver line, so this is the only way an operator
	// (or a peer reading the libp2p user agent) can tell which upstream code
	// base is actually running.
	upstreamBase string

	// Version is the version this node shows to other nodes and API
	// readers: the upstream Bee release it is built on, plus the commit, in
	// the form stock Bee uses (2.8.5-<commit>). The operator decided that a
	// wasp node does not identify as wasp on the network (wasp #1058,
	// docs/experiments/bee-version-on-wire/spec.md). A binary built without
	// the Makefile or goreleaser has no upstream base and shows the fork
	// version instead.
	Version = versionString(upstreamBase, version, commitHash)

	// ForkVersion is this fork's own release and the commit
	// (0.1.6-rc.3-<commit>). It is shown only on the machine: by
	// `bee version` and in the start-up log.
	ForkVersion = versionString("", version, commitHash)

	// UpstreamBase returns the ethersphere/bee release this build derives from,
	// or "unknown" when the binary was not built through the Makefile.
	UpstreamBase = func() string {
		if upstreamBase == "" {
			return "unknown"
		}
		return upstreamBase
	}()

	// CommitTime returns the time of the commit from which this code was derived.
	// If it's not set (in the case of running the code directly without compilation)
	// then the current time will be returned.
	CommitTime = func() string {
		if commitTime == "" {
			commitTime = strconv.Itoa(int(time.Now().Unix()))
		}
		return commitTime
	}
)

// versionString returns the upstream base without its "v", or version when
// there is no upstream base, followed by "-" and commitHash, or by "-dev"
// without one.
func versionString(upstreamBase, version, commitHash string) string {
	base := version
	if upstreamBase != "" && upstreamBase != "unknown" {
		base = strings.TrimPrefix(upstreamBase, "v")
	}
	if commitHash != "" {
		return base + "-" + commitHash
	}
	return base + "-dev"
}
