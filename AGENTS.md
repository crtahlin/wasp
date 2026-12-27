# AGENTS.md

> **This repository is `crtahlin/wasp`, an experimental downstream
> distribution of [`ethersphere/bee`](https://github.com/ethersphere/bee).**
> It is not the upstream project and is not affiliated with or endorsed by the
> Swarm Foundation. Upstream's own instructions follow below and still apply;
> where the two disagree, **this section wins**.

## Fork rules (non-negotiable)

**1. Nothing goes back to Ethersphere.**
The `upstream` remote is fetch-only, its push URL is deliberately set to
`DO_NOT_PUSH`. Never push to it, never open a pull request against
`ethersphere/bee`, never comment on an upstream issue or pull request on the
maintainer's behalf. Always pass `--repo crtahlin/wasp` to
`gh pr create` and `gh issue create`. This repository is deliberately **not** a
GitHub fork, so nothing about the platform will suggest upstream as a target;
keep it that way.

**2. No code before an issue and a merged spec.**
The order is: issue -> spec merged -> branch -> implement with tests and docs ->
pull request -> merge -> ledger row -> marker tag. See
`docs/agent-playbooks/experiment-lifecycle.md`. A change that arrives as code
first gets sent back, however good it is.

**3. Merge commits are the changelog.**
Every change lands on `main` as a `--no-ff` merge commit whose **subject is the
conventional-commit line**, for example
`feat(pushsync): parallel chunk dispatch (#12)`, not GitHub's default
`Merge pull request #12 from ...`.

```bash
gh pr merge <n> --merge --subject "feat(scope): what changed (#<n>)"
```

This one rule carries three separate loads: it is what `git-cliff` filters on to
build the changelog, what makes each experiment permanently inspectable
(`git diff M^1 M`), and what keeps the upstream merge base advancing so each
sync stays cheap. Breaking it breaks all three at once.

**4. Review before merging, then merge.**
Run `/review-pr` on a pull request before merging it, and act on what the review
finds rather than filing it away. Merging after a clean review is the normal
path and needs no further sign-off, waiting for approval on every change is
not the process. Pause for the operator only on something genuinely risky:
a protocol change, a migration, or anything that could affect a running node's
stake or data. There should rarely be such a change.

**5. Never squash-merge. Never delete a branch. Never force-push `main`.**
Squash and rebase merging are disabled at the repository level and automatic
branch deletion is off, do not re-enable them. Experiment branches are the
historical record.

**6. The wire surface is frozen.**
This client must stay protocol-compatible with stock Bee nodes.
`.github/protocol-freeze.lock` fingerprints every constant that determines
whether a stock peer will talk to us. Changing it requires an explicit
**Protocol impact** section in the spec and the `protocol-change` label. Read
`docs/agent-playbooks/protocol-compatibility.md` before touching anything under
`pkg/p2p/`, `pkg/swarm/`, or `pkg/config/`.

**7. Claims are measured, not asserted, and once is not measured.**
An optimization is not accepted because the code looks faster. It is accepted
because a before-and-after run on the test bench says so, with the numbers
recorded in the experiment's `measurement.md`.

**At least three runs per condition, reported with the spread.** Two runs on
this bench with identical code and identical peer count differed by 1.82x on
disk time per chunk. A single run measures the node's mood, and has already
produced one wrong published figure here. Match node state across a comparison
and normalise per unit of work. See `docs/agent-playbooks/test-bench.md`.

An HTTP 200 from an API endpoint is never proof that a node is healthy.

**8. Tuning constants become configuration, not edits.**
A hard-coded constant that measurably matters is exposed as a **config option
with the current value as its default**, not changed in place. A node with 8
cores and a slow disk wants different numbers from one with 32 cores and NVMe,
and no single compiled-in value serves both.

Order matters: **measure first, expose second.** A config option is permanent
surface area, documented, kept working across every upstream sync, and an
invitation to set it badly. Shipping a dial that turns out not to matter is
worse than not shipping it. Each such setting gets its own issue, gated on the
measurement that justifies it, with `db-block-cache-capacity` as the reference
shape.

Two things the option's documentation must state, not just its existence:
what raising it costs, and what lowering it costs. For anything that consumes
other nodes' resources (peer counts, connection limits, sync rates), say what
it costs *them*, because that operator is not the one who pays.

Not everything can be a runtime option. Anything determining on-disk layout is
write-once at initialisation or needs a migration; say which in the issue.

**9. Disclose AI assistance, in prose, not in commits.**
Issues, pull request descriptions, and comments in this repository end with:

```
Generated with help of AI.
```

That is deliberate for this repository and reverses the usual convention. The
work here is largely analytical, performance claims, protocol-compatibility
arguments, assessments of whether an upstream behaviour is a bug. A reader
weighing such an argument is entitled to know how it was produced.

Commit messages stay clean: **no `Co-Authored-By` trailers and no tool names.**
The commit log is a permanent technical record, and branches here are never
deleted, so anything landed there is effectively immovable. Note that
`git cherry-pick` preserves trailers by default, when re-landing work from
elsewhere, write the message explicitly rather than using `cherry-pick -x`.

**10. Nothing sensitive in the repository.**
This repository is public. No node addresses, hostnames, SSH configuration,
private keys, wallet addresses, or postage batch identifiers, in code, issues,
specs, or results. Bench machines are referenced by role name (`bench-1`,
`mainnet-canary`) only.

**11. Tag anything that is also wrong upstream.**
When you find a genuine defect that exists in unmodified upstream code, add the
`affects-upstream` label to the issue and write a section explaining what the
problem is, why it is upstream's rather than ours, and what the solution would
be. Verify the claim against the upstream tree, check the file at
`upstream/v2.8.1` or `upstream/master` and confirm the defect is present and
unmodified there, rather than assuming it, and say in the issue what you
checked.

The label is a **marker for a later human decision, and nothing more.** It does
not authorise contacting ethersphere, opening an issue there, or sending a
patch. Rule 1 governs that, without exception, and this label does not soften
it.

Tag defects, not preferences. An optimization we want for large-reserve nodes is
not an upstream defect; a function that computes the same quantity two different
ways is. If the problem is only suspected, reasoned from reading the code, not
measured or reproduced, leave it untagged and record in the issue what evidence
would justify the tag later. A set of findings that might one day be shown to
someone else is worth only as much as its weakest member, and an unverified claim
in that set is how the misattribution in #8 happened.

Carry corrections with the finding. Where an earlier report of the same problem
was wrong, say so in the issue and say what is actually true. Reporting a
plausible but false diagnosis is worse than reporting nothing.

**12. Wrap commit message bodies at 72 columns.**

`commitlint.config.js` sets `footer-max-line-length` to 72 and the parser treats the
first line containing a `#N` issue reference as the start of the footer. So a body
paragraph that mentions an issue (which most good commit messages do) is linted as
footer, and any line over 72 characters fails `Lint`. There is no `body-max-line-length`
rule, which makes the failure look arbitrary if you do not know this.

Wrapping every body line at 72 avoids it. Check before pushing:

```bash
git log -1 --format=%B | python3 -c 'import sys
for i, l in enumerate(sys.stdin.read().split("\n")):
    if i and len(l) > 72: print("too long:", l)'
```

Use character counting, not `awk`'s `length()`, which counts bytes and so
falsely flags any line containing an em-dash or other non-ASCII character.

**13. Keep `docs/DIFFERENCES.md` current.**

`docs/DIFFERENCES.md` lists every way wasp differs from upstream Bee. It compares
wasp with the **latest released** Bee version, the newest upstream tag that is
not a release candidate, and never with upstream `master`: operators choose
between releases, and `master` can carry work that is later changed or reverted.
The top of the file names the Bee release it was compared with and the wasp
commit it describes. Both lines must stay true.

Refresh it at each of these points:

- **A merge that changes what a node does compared with Bee.** That covers
  behaviour, a setting, an API endpoint, a metric, a log line an operator would
  act on, and packaging. Update the file in the same pull request, with `main`
  in the *In wasp* column.
- **An upstream sync.** The new base is now the latest release. Re-check every
  entry against it and remove each one the release covers. Name that release in
  the commit message.
- **A wasp release.** Replace `main` with the new version in the *In wasp*
  column.
- **At least once a month, and whenever Bee publishes a release.** A Bee release
  that wasp has not absorbed yet becomes the comparison point. Remove the
  entries it covers, and list what it adds under *Bee changes wasp does not
  have yet*.

The check:

```bash
git fetch upstream       # never --tags; see upstream-sync.md
git fetch origin         # origin/main, never main; see below
BASE="upstream/$(cat .upstream-base)"
LATEST=$(git tag -l 'upstream/v*' | grep -v -- '-rc' | sort -V | tail -1)
LAST=<wasp commit named at the top of docs/DIFFERENCES.md>

# Fork merges since the last refresh. Each is a candidate entry.
git log --first-parent --format='%h %s' "$LAST"..origin/main

# Files that both the fork and the latest Bee release changed since the
# base. Bee can only have adopted a fork change in one of these files, so
# read each one; a match is not proof of adoption.
comm -12 <(git diff --name-only "$BASE" "$LATEST" | sort) \
         <(git diff --name-only "$BASE" origin/main | sort)
```

**Compare against `origin/main`, never `main`.** `main` is a local branch ref
that only advances when the checkout holding it pulls. Any checkout that has not
pulled is behind, and a worktree is behind by default, since the branch is
checked out elsewhere and nothing in this workflow requires that checkout to
pull.

That matters more than it sounds, because the failure is silent and points the
wrong way: a diff against a stale `main` comes back **short by exactly the
changes you are looking for**, and where every such change is newer than the
stale ref it comes back empty. An empty diff reads as confirmation. That has
already put a false claim into a merged-candidate spec, which stated in bold
that `pkg/accounting` was unmodified when at that commit it carried 782 inserted
lines of fork change. See [#355](https://github.com/crtahlin/wasp/issues/355).

If you are unsure, `git rev-parse main origin/main` takes a second and settles
it.

When `$LATEST` equals `$BASE`, the second command prints nothing, and nothing
can have been adopted. A refresh that finds no change still updates the two
lines at the top of the file, so a reader can see when it was last checked.

**14. Keep `docs/UPSTREAM.md` current.**

`docs/UPSTREAM.md` lists every wasp issue that also applies to upstream Bee, the
ones carrying the `affects-upstream` label, with its status, fork branch and
merge commit. Update it whenever an issue gains or loses that label, and whenever
such an issue closes: add or amend its row with the outcome (`done`, and the
ledger's `validated` or `neutral` where it has one, or `not planned`) and the
branch and merge commit.

Resolve the commit from the fork-only range, not by issue number alone. Wasp
issue numbers collide with upstream Bee pull-request numbers in the shared
history, so a bare `git log --grep '(#N)'` can return an upstream commit. Use:

```bash
git fetch origin
git log --first-parent "upstream/$(cat .upstream-base)"..origin/main --grep "(#N)"
```

and, when the fix landed on its own branch without an issue reference in the
merge subject, resolve it from the branch tip instead. Do not link to the Bee
repository (rule 1); the label is a marker for a later human decision, nothing
more.

`origin/main` is used there for the reason given under rule 13: a stale local
`main` would silently narrow the range and could miss the very commit being
looked for.

**15. One git worktree per session and per agent.**

Every working session and every agent it starts works in its own git worktree
(`git worktree add <dir> -b <branch> origin/main`, or the harness's worktree
isolation), on its own branch. Never edit, build, switch branches or run a
merge in the main checkout or in another session's worktree. Two sessions in one
checkout overwrite each other's files and branch state without any error.

Before starting work that touches shared ground, such as an upstream sync, a
release or a change to many packages, check what the other sessions are doing
(`git worktree list`, `git ls-remote origin`, open pull requests) and agree who
does it. Scratch files go in a directory of your own, with names prefixed by
your task, never in a shared directory under a generic name.

**16. Never open a credentials file.**

No session or agent opens, prints, greps, sources or "masks" a file that holds
secrets, such as the bench inventory with host passwords and keys. Anything a
command prints reaches the model's context. Use host access only through the
existing ssh configuration and scripts that use secrets without printing them.
If a task seems to need a secret that cannot be used that way, stop and ask the
operator. Every prompt that sends an agent to a host repeats this rule.

## Writing

Plain language. No project-management jargon: not "park", "parked", "spike",
"blast radius", "backlog grooming", "circle back", "table it". Say what actually
happens: "decided not to proceed now, keeping the evidence", "stopped work on
it", "limits how far the damage reaches".

No English idioms, and no em-dashes. Define any term on first use.

This applies to committed artefacts, not only to conversation. "Park" reached
merged specs, a results document and issue comments before anyone noticed, and
it cost a cleanup commit. Check before merging, not after.

## Where the detail lives

| If you are... | Read |
|---|---|
| Starting or shipping an experiment | `docs/agent-playbooks/experiment-lifecycle.md` |
| Absorbing a new upstream release | `docs/agent-playbooks/upstream-sync.md` |
| Cutting a release | `docs/agent-playbooks/release-process.md` |
| Touching anything protocol-adjacent | `docs/agent-playbooks/protocol-compatibility.md` |
| Running or measuring on real nodes | `docs/agent-playbooks/test-bench.md` |
| Running nodes on a local chain with a chosen block time or round length | `docs/agent-playbooks/local-test-chain.md` |
| Preparing a node for a chain change, such as the Gnosis EEZ switch | `docs/operators/chain-switch.md` |
| Working on accounting, settlement or retrieval cost | `docs/bandwidth-incentives.md` |
| Provisioning a bench machine | `docs/agent-playbooks/bench-vm-spec.md` |
| Looking for how wasp differs from Bee | `docs/DIFFERENCES.md` |
| Looking for what also applies to upstream Bee | `docs/UPSTREAM.md` |
| Looking for what has been tried | `docs/experiments/INDEX.md` |
| Looking for what is planned | the issue tracker: `needs-spec` has no merged spec yet, `spec-ready` has one and is waiting on code |

## Fork-specific facts

- `main` tracks upstream **release tags**, never `master` HEAD. The current base
  is recorded in `.upstream-base` and is the single source of truth for it.
- The Go module path stays `github.com/ethersphere/bee/v2`. Do not rewrite it.
- Release tags are this fork's own line (`v0.1.0` onward). On the wire and in
  the API a node reports the upstream Bee release plus the commit
  (`2.8.5-<commit>`), never the fork's number and never the name wasp (#1058).
  `bee version` reports both.
- New fork-authored `.go` files carry
  `Copyright <year> The Wasp Authors.`, do not claim Swarm
  authorship for new work. Files inherited from upstream keep their existing
  headers untouched.
- **Wrap commit message bodies at 72 characters.** `commitlint.config.js` sets
  `footer-max-line-length: 72`, and commitlint treats a trailing paragraph
  containing an issue reference as a *footer*, so a normal-looking paragraph
  that mentions `#123` fails CI at 73 characters while the same paragraph
  without the reference passes. Wrapping everything at 72 avoids the trap.
- `make vet` does not exist despite the upstream checklist below mentioning it.
  The real sequence is `make format`, `make build`, `make test`, `make lint`,
  plus `make protocol-freeze` whenever the change is anywhere near the wire.

---

*Everything below this line is upstream's `AGENTS.md`, carried unmodified so it
stays mergeable. It describes the Bee codebase itself and remains accurate.*

Project instructions for **AI coding assistants and agents** (OpenAI Codex, Cursor, GitHub Copilot, Claude Code, and similar tools). This file is the canonical source of shared project instructions; `CLAUDE.md` imports this file for Claude Code.

## Project overview

Bee is the reference Go implementation of an Ethereum Swarm node. It implements decentralized storage and communication: content-addressed chunk storage, Kademlia-based routing, postage stamp accounting, push/pull syncing, PSS messaging, feeds, and storage incentives (redistribution game).

**Module**: `github.com/ethersphere/bee/v2`

**Go version**: 1.27 (see `go.mod`)

**License**: BSD 3-clause (see `LICENSE`)

Human-oriented contributing docs: `CONTRIBUTING.md`, `CODING.md`, `CODINGSTYLE.md`, `README.md`.

## Guidelines

Keep changes **minimal and focused**. Only touch code that belongs to the task. Do not refactor unrelated code, rename symbols for style only, or mix unrelated fixes in one commit or PR.

Read **`CONTRIBUTING.md`**, **`CODING.md`**, and **`CODINGSTYLE.md`** for process, patterns, and style. Prefer matching existing naming, types, imports, and log style in the files you edit.

Do **not** add, remove, or update `go.mod` dependencies unless the task **explicitly** requires it or the person asking for the work **explicitly** requests a dependency change.

Handle errors and logging the way this repo does: propagate errors with context (`fmt.Errorf("…: %w", err)`), avoid logging and returning the same error, and use structured logging with clear operator vs developer levels (see `CODING.md`).

Prefer **`package foo_test`** tests, **`export_test.go`** when you must export internals, and **`t.Parallel()`** only where it is safe. Add or update tests when behavior changes. Integration tests use **`-tags=integration`**.

Code that parses, decodes or validates untrusted input needs a fuzz target (`*_fuzz_test.go`, see **Fuzzing** in `CODING.md`).

## Pre-commit checklist

Before you finish a change set (especially before a commit or PR), run these and fix failures:

1. **Formatting** — `make format` (gofumpt; see `CODING.md`). `make format-imports` (gci) only regroups imports and is optional.
2. **Compile** — `make build` (all packages) and, when you need the binary artifact, `make binary` (`dist/bee`, `CGO_ENABLED=0`).
3. **Tests** — `make test` (unit tests, `-failfast`). For a single package use `go test ./pkg/<name>/...`. Use `make test-race` when concurrency is central to the change. Use `make test-integration` only when you touch integration-tagged code. Run `make fuzz-regression FUZZPKG=./pkg/<name>/...` when you touch fuzz targets or the input they cover. Run `make fuzz FUZZPKG=./pkg/<name>/...` when you add or change a fuzz target.
4. **Static checks** — `make lint` and `make vet` (see `.golangci.yml`).

CI pipelines may use `make test-ci` / `make test-ci-race` (see `Makefile` for flags).

## Dev commands (quick reference)

```bash
make binary          # dist/bee
make build           # compile all packages
make test            # unit tests
make test-race       # unit tests + race detector
make fuzz            # mutate-fuzz; set FUZZPKG=./pkg/<name>/...
make fuzz-regression # replay seeds; set FUZZPKG=./pkg/<name>/...
make lint            # golangci-lint (see .golangci.yml)
make vet             # go vet
make protobuf        # regenerate *.pb.go after changing .proto files
```

## Architecture

### Entry point and CLI

Binary built from `cmd/bee/main.go`. CLI uses Cobra + Viper:

- `bee start` — full or light node (`cmd/bee/cmd/start.go`)
- `bee init` — initialize data directory
- `bee deploy` — deploy smart contracts
- `bee db` — database management
- `bee version` — print version info

Configuration: option constants in `cmd/bee/cmd/cmd.go`. Viper reads CLI flags, environment variables (`BEE_` prefix), and YAML config.

### Node bootstrap

`pkg/node/node.go` is the main orchestrator. `NewBee()` wires subsystems via dependency injection; avoid global mutable state. The `Bee` struct holds service references and provides `Shutdown()` for teardown.

### HTTP API

- Router: `gorilla/mux` in `pkg/api/router.go`
- Route groups in `Mount()`:
  - `mountTechnicalDebug()` — `/node`, `/addresses`, `/health`, `/readiness`, `/metrics`, `/loggers`, pprof
  - `mountBusinessDebug()` — topology, accounting, settlements, stamps management
  - `mountAPI()` — `/bytes`, `/chunks`, `/bzz`, `/feeds`, `/soc`, `/stamps`, `/tags`, `/pins`, `/pss`, `/grantee`
- `checkRouteAvailability` can block endpoints during sync
- OpenAPI: `openapi/Swarm.yaml` (API versioning follows SemVer there; the main Bee release version does not)
- Endpoints exist at root (e.g. `/bytes`) and under `/v1/` (e.g. `/v1/bytes`)

### P2P networking

- Transport: libp2p (`pkg/p2p/libp2p/`)
- Wire formats: protobuf (gogo) — each protocol area has a `pb/` directory with `.proto` and `doc.go` (`go:generate` calling `protoc` + `--gogofaster_out`)
- Important protocol packages: `pushsync`, `pullsync`, `retrieval`, `pingpong`, `hive`, `pricing`

### Storage

- Chunk types: CAC (`pkg/cac/`), SOC (`pkg/soc/`)
- Interfaces: `pkg/storage/` (`Putter`, `Getter`, `Hasser`, `Deleter`)
- Local store: `pkg/storer/` (reserve, cache, upload, pinning)
- Blob engine: `pkg/sharky/`
- BMT: `pkg/bmt/`
- State: `pkg/statestore/` (LevelDB); `pkg/shed/` (typed LevelDB layer)

### Postage and incentives

- `pkg/postage/` — batches, stamps, services
- `pkg/postage/listener/` — on-chain events
- `pkg/postage/postagecontract/` — contract interaction
- Stamps: batch ID, depth (capacity), amount (per-chunk value)
- `pkg/storageincentives/` — redistribution / storage incentive game

## Key domain concepts

- **Address** — 32-byte hash (`pkg/swarm/`). Chunk and overlay addresses; proximity is XOR-based (more shared prefix bits = closer), not lexicographic ordering.
- **Chunk** — 4096 bytes of data (`ChunkSize = SectionSize * Branches = 32 * 128`), plus 8-byte span (`SpanSize`); `ChunkWithSpanSize = 4104`.
- **CAC** — content-addressed chunk; address from BMT root of data.
- **SOC** — single owner chunk; address from owner + id, with signature.
- **PO** — proximity order (shared prefix bits). `MaxPO = 31`, `ExtendedPO = 36`.
- **Neighborhood** — prefix / responsibility region for storage and sync.
- **Kademlia** — routing table over XOR distance (`pkg/topology/`).
- **Postage stamp** — payment signal attached to chunks.
- **Push sync / pull sync** — push new data toward neighborhood; pull historical sync between peers.
- **Redistribution** — incentive game proving reserve storage.

## Coding conventions (summary)

### Copyright (goheader)

Every `.go` file starts with:

```go
// Copyright <year> The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.
```

### Errors, logging, concurrency

- Propagate errors; do not log and return the same error. Use `fmt.Errorf("context: %w", err)`. Avoid stacking "failed to" prefixes.
- Sentinel errors: `var ErrFoo = errors.New("package: description")` — identity only, compared with `errors.Is`.
- Typed errors: a struct implementing `error` with exported fields, inspected with `errors.As` when callers need data about the failure.
- Logging: separate operator-facing (`Error`/`Warning`) from developer detail (`Debug`, V-levels). Keys: `lower_snake_case`, specific names. Runtime log tuning: `/loggers` API.
- Every goroutine needs a clear shutdown path. Channels: prefer unbuffered or size 1 unless strongly justified; an owning goroutine sends or closes.

### Testing

- Prefer external test packages: `package foo_test` not `package foo`.
- `export_test.go` in the real package to export symbols only for tests.
- Use `t.Parallel()` where safe. Avoid the word `fail` in test names. Integration: `-tags=integration`. Prefer `t.Fatal` / `t.FailNow` over `panic` in tests.
- Fuzzing: new or changed parsers, decoders and validators of untrusted input (peer protobufs, chunk/SOC data, stamps, manifests, API input) get a `func FuzzName(f *testing.F)` in `<name>_fuzz_test.go`, with `f.Add` seeds that cover valid inputs and size-boundary edge cases. If parse accepts, assert invariants.

### Style and tooling

- American English (e.g. marshaling, canceled).
- Avoid `init()` where possible (`gochecknoinits`).
- Enums often start at `iota + 1` when zero should mean "unset".
- Use `time.Time` / `time.Duration`, not raw ints for time.
- `var _ Interface = (*Impl)(nil)` where useful.
- Dependency injection over mutable globals. Exit only from `main()`.

### Commits

Never commit or push to git.

## Common pitfalls

- Do not confuse `ChunkSize` (4096 data bytes) with `ChunkWithSpanSize` (4104 including span).
- XOR distance: XOR between two addresses produces smaller integers as more prefix bits are shared, do not confuse this with lexicographic ordering of addresses.
- Goroutines must be stoppable (context cancel, quit channel, etc.).
- Full node vs light node: reserve and storage incentives are full-node concerns.
- Postage batches can be unusable (expired, depleted, unsynced); check before relying on stamps.
