# Graft: the binary and its image.
#
# `make` builds ./graft for this machine. `make check` is the gate before a
# commit, and `make land` runs it before it lands. CI runs it again on every
# pull request and before every release.
# `make image` builds the deployed image for linux/amd64.

SHELL := /bin/bash
VERSION := $(shell sed -E 's/ .*//' VERSION)
IMAGE ?= graft:$(VERSION)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: default build runner run run-workspace test lint check land image host-suite clean scan

default: build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o graft ./cmd/graft

# The runner alone (ORC-0077), as a person's own machine has it.
runner:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o graft-runner ./cmd/graft-runner

# Local run against ./work with the engine in Graft's own process,
# signed in as the fixed local user. It needs a program file in
# GRAFT_PROGRAM_FILE, a database in GRAFT_DATABASE_URL, and the hub's and
# the forge's settings (docs/runbook.md).
# Start `make run-workspace` beside it.
run: build
	GRAFT_AUTH_MODE=none GRAFT_DATA_DIR=$(CURDIR)/data GRAFT_WORK_DIR=$(CURDIR)/work ./graft

run-workspace: build
	GRAFT_WORK_DIR=$(CURDIR)/work ./graft workspace

# The desk's tests run one after another and take about ten minutes, which
# is Go's own limit for one package.
test:
	go test -timeout 20m ./...

lint:
	go vet ./...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

check: lint test scan

# release-damnit runs the config's check on the tree that lands and signs
# its proof. From a worktree: make land BRANCH=<branch>.
land:
	release-damnit land $(BRANCH)

# The host contract's suite, which the runner's tests run with node, is
# built from the contract's own source: make host-suite CONTRACT=<a checkout
# of the repository that holds packages/host>. It needs bun.
host-suite:
	@test -n "$(CONTRACT)" || { echo "make host-suite CONTRACT=<checkout of the contract's repository>"; exit 2; }
	cd $(CONTRACT) && bun build packages/host/src/check-main.ts --target node --outfile $(CURDIR)/internal/host/testdata/host-suite.mjs
	git -C $(CONTRACT) describe --tags --always > internal/host/testdata/host-suite.version

image:
	docker build --platform linux/amd64 -t $(IMAGE) .

clean:
	rm -rf graft graft-runner data work dist

# Security flaws: the scanner reads what this change adds, and laws/caliper.yaml
# says what stops it. A machine without code-scan says so and goes on.
scan:
	@if command -v code-scan >/dev/null; then code-scan; else echo "scan: code-scan is not installed here, so the code was not scanned" >&2; fi
