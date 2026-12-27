GO ?= go
GOBIN ?= $$($(GO) env GOPATH)/bin
GOLANGCI_LINT ?= $(GOBIN)/golangci-lint
GOLANGCI_LINT_VERSION ?= v2.15.0
GOFUMPT_VERSION ?= v0.11.0
GCI_VERSION ?= v0.14.0
GOGOPROTOBUF ?= protoc-gen-gogofaster
GOGOPROTOBUF_VERSION ?= v1.3.1
BEEKEEPER_INSTALL_DIR ?= $(GOBIN)
BEEKEEPER_USE_SUDO ?= false
BEEKEEPER_CLUSTER ?= local
BEELOCAL_BRANCH ?= main
BEEKEEPER_BRANCH ?= master
REACHABILITY_OVERRIDE_PUBLIC ?= false
BATCHFACTOR_OVERRIDE_PUBLIC ?= 5
BEE_IMAGE ?= ethersphere/bee:latest
PLATFORM ?= linux/amd64

# Fuzzing knobs.
# FUZZTIME is the time budget per fuzz target, FUZZMINIMIZETIME caps input
# minimization once a crasher is found. Override on the command line, e.g.
#   make fuzz FUZZTIME=1m FUZZPKG=./pkg/soc/...
FUZZTIME ?= 10s
FUZZMINIMIZETIME ?= 5s
FUZZPKG ?= ./...
FUZZFLAGS ?=

BEE_API_VERSION ?= "$(shell grep '^  version:' openapi/Swarm.yaml | awk '{print $$2}')"

# --match 'v[0-9]*' so that exp-<slug> experiment marker tags can never be
# mistaken for a release tag. See docs/agent-playbooks/experiment-lifecycle.md.
VERSION ?= "$(shell git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null | cut -c2- || true)"
# Before the first release tag exists, git describe finds nothing. Fall back so
# builds still carry a coherent version string instead of an empty one.
VERSION := $(if $(patsubst "",,$(VERSION)),$(VERSION),"0.0.0-untagged")
UPSTREAM_BASE ?= "$(shell cat .upstream-base 2>/dev/null || echo unknown)"
COMMIT_HASH ?= "$(shell git describe --long --dirty --always --match "" || true)"
CLEAN_COMMIT ?= "$(shell git describe --long --always --match "" || true)"
LDFLAGS ?= -s -w \
-X github.com/ethersphere/bee/v2.version="$(VERSION)" \
-X github.com/ethersphere/bee/v2.commitHash="$(COMMIT_HASH)" \
-X github.com/ethersphere/bee/v2.upstreamBase="$(UPSTREAM_BASE)" \
-X github.com/ethersphere/bee/v2/pkg/api.Version="$(BEE_API_VERSION)" \
-X github.com/ethersphere/bee/v2/pkg/p2p/libp2p.reachabilityOverridePublic="$(REACHABILITY_OVERRIDE_PUBLIC)" \
-X github.com/ethersphere/bee/v2/pkg/postage/listener.batchFactorOverridePublic="$(BATCHFACTOR_OVERRIDE_PUBLIC)"

# Go 1.26 made the Green Tea garbage collector the default. It has a bounds-check
# bug in tryDeferToSpanScan (runtime/mgcmark_greenteagc.go) that corrupts the heap
# under wasp's allocation profile, crashing the node within seconds to minutes on a
# loaded mainnet node. See issue #69 and https://github.com/golang/go/issues/73646.
#
# GOEXPERIMENT is a BUILD-time toolchain variable — setting it in a systemd unit or
# any other runtime environment does nothing. It must be exported for the build.
#
# Revisit when a Go release fixes the bug: Green Tea is a genuine throughput win we
# want back. Verify any change with `go version -m dist/bee | grep GOEXPERIMENT`.
#
# Deliberately ':=' rather than '?='. With '?=' an inherited GOEXPERIMENT from the
# environment (boringcrypto, say) silently wins and quietly reinstates Green Tea —
# and this bug's whole danger is that a wrong build looks completely normal until a
# loaded node corrupts its heap. ':=' holds against the environment while still
# allowing a deliberate override on the command line, which is how you would test
# Green Tea again: make GOEXPERIMENT=greenteagc binary
GOEXPERIMENT := nogreenteagc
export GOEXPERIMENT

# TEST_TIMEOUT bounds a single package's tests.
#
# Go's default is 10 minutes, which pkg/api exceeds under the race detector on
# a contended runner. TestBzzUploadDownloadWithRedundancy alone takes 6s
# normally, 123s under -race on a fast developer machine, and was observed at
# 9m42s and still running on a macOS CI runner — erasure coding over hundreds
# of chunks, with every memory access instrumented.
#
# The package then blew the whole budget and the job failed with
# "panic: test timed out", which reads like a deadlock and was filed as one.
# It is not: the tests are slow, not stuck. See issue #79.
#
# Raise the bound rather than the tests, because a genuine hang still fails —
# just later — while a slow-but-correct suite stops being reported as broken.
TEST_TIMEOUT ?= 30m

# TEST_PKGS selects the packages test-ci and test-ci-race run. CI splits the
# race run into shards with it (#519); locally it defaults to everything.
TEST_PKGS ?= ./...

.PHONY: all
all: build lint test-race binary

.PHONY: binary
binary: export CGO_ENABLED=0
binary: dist FORCE
	$(GO) version
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/bee ./cmd/bee

dist:
	mkdir $@

.PHONY: beekeeper
beekeeper:
ifeq ($(BEEKEEPER_BRANCH), master)
	curl -sSfL https://raw.githubusercontent.com/ethersphere/beekeeper/master/scripts/install.sh | BEEKEEPER_INSTALL_DIR=$(BEEKEEPER_INSTALL_DIR) USE_SUDO=$(BEEKEEPER_USE_SUDO) bash
else
	git clone -b $(BEEKEEPER_BRANCH) https://github.com/ethersphere/beekeeper.git && mv beekeeper beekeeper_src && cd beekeeper_src && mkdir -p $(BEEKEEPER_INSTALL_DIR) && make binary
ifeq ($(BEEKEEPER_USE_SUDO), true)
	sudo mv beekeeper_src/dist/beekeeper $(BEEKEEPER_INSTALL_DIR)
else
	mv beekeeper_src/dist/beekeeper $(BEEKEEPER_INSTALL_DIR)
endif
	rm -rf beekeeper_src
endif
	test -f ~/.beekeeper.yaml || curl -sSfL https://raw.githubusercontent.com/ethersphere/beekeeper/$(BEEKEEPER_BRANCH)/config/beekeeper-local.yaml -o ~/.beekeeper.yaml
	mkdir -p ~/.beekeeper && curl -sSfL https://raw.githubusercontent.com/ethersphere/beekeeper/$(BEEKEEPER_BRANCH)/config/local.yaml -o ~/.beekeeper/local.yaml

.PHONY: beelocal
beelocal:
	curl -sSfL https://raw.githubusercontent.com/ethersphere/beelocal/$(BEELOCAL_BRANCH)/beelocal.sh | bash

.PHONY: deploylocal
deploylocal:
	beekeeper create bee-cluster --cluster-name $(BEEKEEPER_CLUSTER)

.PHONY: testlocal
testlocal:
	export PATH=${PATH}:$(GOBIN)
	beekeeper check --cluster-name local --checks=ci-full-connectivity,ci-manifest,ci-pingpong,ci-pss,ci-pushsync-chunks,ci-retrieval,ci-settlements,ci-soc

.PHONY: testlocal-all
testlocal-all: beekeeper beelocal deploylocal testlocal

.PHONY: install-formatters
install-formatters:
	$(GO) install github.com/daixiang0/gci@$(GCI_VERSION)
	$(GO) install mvdan.cc/gofumpt@$(GOFUMPT_VERSION)

FOLDER=$(shell pwd)

.PHONY: format
format:
	$(GOBIN)/gofumpt -l -w $(FOLDER)

.PHONY: format-imports
format-imports:
	$(GOBIN)/gci write -s standard -s default -s "prefix($$($(GO) list -m))" `find $(FOLDER) -type f \! -name "*.pb.go" -name "*.go" \! -path \*/\.git/\* -exec echo {} \;`

.PHONY: lint
lint: linter
	$(GOLANGCI_LINT) run ./...

.PHONY: nilaway
nilaway: nilaway-bin
	$(GOBIN)/nilaway ./...

.PHONY: nilaway-bin
nilaway-bin:
	test -f $(GOBIN)/nilaway || $(GO) install go.uber.org/nilaway/cmd/nilaway@latest

.PHONY: linter
linter:
	$(GOLANGCI_LINT) version --short 2>/dev/null | grep -qx '$(GOLANGCI_LINT_VERSION:v%=%)' || GOBIN=$(GOBIN) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: protocol-freeze
protocol-freeze:
	scripts/protocol-freeze.sh --check

.PHONY: check-whitespace
check-whitespace:
	TREE=$$(git hash-object -t tree /dev/null); \
	TW=$$(git diff-index --cached --check --diff-filter=d "$${TREE}"); \
	[ "$${TW}" != "" ] && echo "Trailing whitespaces found:\n $${TW}" && exit 1; exit 0

.PHONY: test-race
test-race:
ifdef cover
	$(GO) test -race -failfast -timeout $(TEST_TIMEOUT) -coverprofile=cover.out -v ./...
else
	$(GO) test -race -failfast -timeout $(TEST_TIMEOUT) -v ./...
endif

.PHONY: test-integration
test-integration:
	$(GO) test -tags=integration -timeout $(TEST_TIMEOUT) -v ./...

.PHONY: test
test:
ifdef cover
	$(GO) test -failfast -timeout $(TEST_TIMEOUT) -coverprofile=cover.out -v ./...
else
	$(GO) test -failfast -timeout $(TEST_TIMEOUT) -v ./...
endif

.PHONY: test-ci
test-ci:
ifdef cover
	$(GO) test -timeout $(TEST_TIMEOUT) -coverprofile=cover.out $(TEST_PKGS)
else
	$(GO) test -timeout $(TEST_TIMEOUT) $(TEST_PKGS)
endif

.PHONY: test-ci-race
test-ci-race:
ifdef cover
	$(GO) test -race -timeout $(TEST_TIMEOUT) -coverprofile=cover.out $(TEST_PKGS)
else
	$(GO) test -race -timeout $(TEST_TIMEOUT) $(TEST_PKGS)
endif

# Run every fuzz target for FUZZTIME each. Go only fuzzes one target per
# invocation, so enumerate the targets and run them sequentially. Failures are
# collected and reported at the end instead of stopping the whole run.
.PHONY: fuzz
fuzz:
	@set -u; \
	failed=""; \
	for pkg in $$($(GO) list $(FUZZPKG)); do \
		targets=$$($(GO) test -list '^Fuzz' $$pkg 2>/dev/null | grep '^Fuzz' || true); \
		for t in $$targets; do \
			echo "==> fuzzing $$t ($$pkg) for $(FUZZTIME)"; \
			$(GO) test $$pkg -run '^$$' -fuzz "^$$t$$" \
				-fuzztime=$(FUZZTIME) -fuzzminimizetime=$(FUZZMINIMIZETIME) $(FUZZFLAGS) \
				|| failed="$$failed $$pkg:$$t"; \
		done; \
	done; \
	if [ -n "$$failed" ]; then \
		echo "fuzz failures:$$failed"; \
		exit 1; \
	fi

# Replay the seed corpus and the regression fixtures committed under
# testdata/fuzz/ without generating new inputs.
.PHONY: fuzz-regression
fuzz-regression:
	$(GO) test -run '^Fuzz' $(FUZZFLAGS) $(FUZZPKG)

.PHONY: build
build: export CGO_ENABLED=0
build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" ./...

# example: make docker-build PLATFORM=linux/amd64 BEE_IMAGE=ethersphere/bee:latest REACHABILITY_OVERRIDE_PUBLIC=false BATCHFACTOR_OVERRIDE_PUBLIC=5
.PHONY: docker-build
docker-build:
	docker build -f Dockerfile.dev \
		--platform $(PLATFORM) \
		-t $(BEE_IMAGE) . \
		--build-arg REACHABILITY_OVERRIDE_PUBLIC=$(REACHABILITY_OVERRIDE_PUBLIC) \
		--build-arg BATCHFACTOR_OVERRIDE_PUBLIC=$(BATCHFACTOR_OVERRIDE_PUBLIC)
	@echo "Docker image: $(BEE_IMAGE)"

.PHONY: githooks
githooks:
	ln -f -s ../../.githooks/pre-push .git/hooks/pre-push

.PHONY: protobuftools
protobuftools:
	which protoc || ( echo "install protoc for your system from https://github.com/protocolbuffers/protobuf/releases" && exit 1)
	which $(GOGOPROTOBUF) || ( cd /tmp && GO111MODULE=on $(GO) install github.com/gogo/protobuf/$(GOGOPROTOBUF)@$(GOGOPROTOBUF_VERSION) )

.PHONY: protobuf
protobuf: GOFLAGS=-mod=mod # use modules for protobuf file include option
protobuf: protobuftools
	$(GO) generate -run protoc ./...

.PHONY: clean
clean:
	$(GO) clean
	rm -rf dist/

FORCE:
