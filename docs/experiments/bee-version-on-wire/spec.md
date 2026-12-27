# Report the Bee release version on the wire

Issue: [#1058](https://github.com/crtahlin/wasp/issues/1058)

## Problem

The operator decided on 2026-12-27 that wasp nodes must no longer appear as
wasp on the network, for example in Swarmscan's client distribution. They
are to report the Bee release they are built on, in the form stock Bee uses.

Today a wasp node sends this libp2p user agent (the free-text string a peer
or crawler reads during the identify exchange):

```
wasp/0.1.6-rc.3-783d2cd51 bee/2.8.3 go1.26.4 linux/amd64
```

Stock Bee v2.8.5 sends:

```
bee/2.8.5-<commit> go1.26.4 linux/amd64
```

The same fork version also appears in `/health`, `/readiness`, the
`bee_info` metric labels and the tracing service version.

The fork's leading `wasp/` token was added on purpose in #474
(`docs/experiments/wasp-user-agent/spec.md`), so that swarmscan would list
wasp as its own client. This spec reverses that decision, by the operator's
choice.

`main` is now on Bee v2.8.5 (`.upstream-base`, merged in #1065), so a node
built from it may report 2.8.5. That order is required: a node must not
report a Bee release whose code it does not contain.

## Hypothesis

With `bee.Version` taken from the upstream base instead of the fork's
release tag, every place that shows a version to another node or to a
reader of the API shows the Bee release. The node then appears as Bee
v2.8.5 to crawlers. Nothing changes in how peers treat it: the handshake
checks the protocol version and the network ID, never the user agent.

## Design

`version.go` (package `bee`):

- `Version` becomes the upstream base without its `v`, plus `-` and the
  commit hash, for example `2.8.5-96023aa4a`, the form stock Bee uses. A
  binary built without the Makefile or goreleaser has no upstream base;
  it then falls back to the fork version, as before.
- New `ForkVersion`: the fork's own release tag plus the commit hash
  (`0.1.6-rc.3-96023aa4a`), which `Version` was until now. It is shown
  only on the machine.

Both build paths already inject the upstream base: the Makefile from
`.upstream-base`, goreleaser from the `UPSTREAM_BASE` environment variable.
So neither changes.

Where each value appears:

| Place | Value after the change |
|---|---|
| libp2p user agent | `bee/<Version> <go version> <os>/<arch>`, the stock format |
| `/health`, `/readiness` `version` | `Version` |
| `bee_info` metric `version` label, tracing service version | `Version` |
| `bee version` | `bee <Version>`, then on a second line the wasp build and fork release (`ForkVersion`) |
| start-up log | `version` = `Version`, `fork_version` = `ForkVersion`, `upstream_base` |
| start-up warning that this is an unofficial build | unchanged, local log only |
| release tags, package names, image names | unchanged; see below |

`userAgentString` in `pkg/p2p/libp2p/libp2p.go` goes back to the stock
format, and its tests change with it.

Found in review: wasp builds with `GOEXPERIMENT=nogreenteagc` (#69), which
makes `runtime.Version()` read `go1.27.4-X:nogreenteagc`. Stock Bee v2.8.5
sets no experiment and builds with the same Go 1.27.4, so the suffix alone
would tell a wasp node apart. The agent drops the suffix. The release
workflow also refuses to build when `.upstream-base` is missing or not a
version, because such a build would quietly report the fork version on the
wire.

### What is not changed

- Release tags stay on the fork's line (`v0.1.x`) for now. They are not
  sent to other nodes, so they do not affect what crawlers see. Renaming
  releases to follow Bee's numbers raises questions this change does not
  need to answer, such as how to name a second fork release on the same
  Bee base. That is a separate decision.
- Package and image names (`wasp`, `ghcr.io/crtahlin/wasp`) are not seen
  by other nodes.

### Consequences for operators

- Anything that checks the installed build by the version in `/health`
  now reads `2.8.5-<commit>`, not `0.1.6-...`. The commit hash still
  identifies the build exactly; `bee version` shows the fork release. The
  fleet's install checks must compare the commit, or use `bee version`.
- Two builds from different fork commits on the same Bee base report the
  same Bee version and differ only in the commit hash.

## Protocol impact

None. The user agent is informational. The handshake gates on
`ProtocolVersion` and `NetworkID`, and
`docs/agent-playbooks/protocol-compatibility.md` lists the user agent as
safe to change. `make protocol-freeze` must stay green; it does not read
the user agent, so passing it is necessary but not evidence. The evidence
is that inbound connections from stock Bee peers keep arriving after the
change.

## Measurement

1. Unit tests: the user agent is exactly `bee/<upstream base>-<commit>
   <go> <os>/<arch>`, with no `wasp` in it. `/health` reports the same
   `Version`. The fallback without an upstream base reports the fork
   version.
2. On a bench node: the identify user agent a peer sees (read from a second
   node's debug log or `/peers` user agent) is the Bee form, and inbound
   connections from stock peers continue.
3. On the network: swarmscan's client distribution no longer lists a
   `wasp/` row for our nodes once they run the build. That is read by eye
   from swarmscan and is not a precise measurement.

A negative result would be a peer or crawler that treats the node
differently because of the changed string. Nothing in Bee parses the user
agent, so none is expected.

## Rollout and rollback

It goes out with the next build the fleet installs. Rollback is the
previous binary. There is no setting: the operator decided the node must
not identify as wasp, so there is no reason to switch it back on.

## Upstream portability

Nothing for Ethersphere to adopt. This change makes wasp look like stock
Bee on the wire.

## Configuration

None.
