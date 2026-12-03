SHELL := bash

# Build output is ignored scratch state (AGENTS.md); never write to dist/.
DIST ?= .amp/dist

# VERSION must name a release tag (vX.Y.Z) or the placeholder dev. --match
# selects the tag namespace and --exclude drops anything with a character other
# than digits and dots (rc tags and the like). No --always: on an untagged repo
# describe fails and VERSION becomes dev. The commit is stamped separately.
VERSION := $(shell git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude 'v*[!0-9.]*' --dirty 2>/dev/null || echo dev)
COMMIT  := $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo unknown)$(shell git rev-parse -q --verify HEAD >/dev/null 2>&1 && ! git diff --quiet HEAD 2>/dev/null && echo -dirty)
DATE    := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# The nix package must use the same variable names (main.version/commit/date).
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

# Every shell script the repo ships.
SHELLCHECK_FILES := .envrc .agents/setup contrib/check-gofumpt contrib/check-commit-msg contrib/update-vendor-hash contrib/lib/binary-flake.sh contrib/promote-stable contrib/publish-unstable contrib/release scripts/install.sh

.PHONY: check fmt fmt-check lint test race build check-lite-deps cross-compile hooks changelog release-notes update-vendor-hash

check: lint test build

fmt:
	gofumpt -w cmd internal asset assets config app application lean examples extensions scripts

fmt-check:
	@contrib/check-gofumpt $$(find cmd internal asset assets config app application lean examples extensions scripts -name '*.go' -type f)

lint: fmt-check
	shellcheck -x $(SHELLCHECK_FILES)
	golangci-lint run

test:
	go test ./...

# -race needs cgo, so set it here: CI may export CGO_ENABLED=0 for every job.
race:
	CGO_ENABLED=1 go test -race ./...

build: check-lite-deps
	@mkdir -p .amp/bin
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o .amp/bin/ky ./cmd/ky
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o .amp/bin/kyl ./cmd/kyl

# Release assets. Names are written out, never derived. Every target platform
# gets its own kyl dependency check first, because the dependency graph can
# differ per GOOS/GOARCH.
cross-compile:
	$(MAKE) check-lite-deps GOOS=linux GOARCH=amd64
	$(MAKE) check-lite-deps GOOS=darwin GOARCH=arm64
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST)/ky-linux-amd64  ./cmd/ky
	CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST)/kyl-linux-amd64 ./cmd/kyl
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o $(DIST)/ky-darwin-arm64  ./cmd/ky
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o $(DIST)/kyl-darwin-arm64 ./cmd/kyl

# The lean binary must not pull in the full terminal frontend. Honors
# GOOS/GOARCH from the environment, so cross-compile runs it per target.
check-lite-deps:
	@set -e; deps="$$(CGO_ENABLED=0 go list -deps ./cmd/kyl)"; \
	if printf '%s\n' "$$deps" | grep -E '^(charm\.land/|github\.com/charmbracelet/|github\.com/kybernata/ky/internal/tui$$)'; then \
	  echo 'kyl unexpectedly depends on the full terminal interface' >&2; exit 1; \
	fi

# Refresh the flake's vendorHash after go.mod or go.sum change.
update-vendor-hash:
	contrib/update-vendor-hash

hooks:
	pre-commit install --hook-type pre-commit --hook-type commit-msg

# Requires repository history. Generated output is never tracked.
# changelog writes the full history for reading; release-notes writes only the
# slice for TAG, header stripped, for the release body.
changelog:
	@mkdir -p $(DIST)
	git-cliff --output $(DIST)/CHANGELOG.md

# TAG may name an existing tag (CI) or one about to be cut (a local dry run);
# those need different git-cliff selections, so probe for the ref first.
release-notes:
	@test -n "$(TAG)" || { echo "error: TAG is required, e.g. make release-notes TAG=v0.0.1" >&2; exit 1; }
	@mkdir -p $(DIST)
	@rm -f $(DIST)/RELEASE_NOTES.md
	@if git rev-parse -q --verify "refs/tags/$(TAG)" >/dev/null; then \
		test "$$(git rev-parse HEAD)" = "$$(git rev-parse "$(TAG)^{commit}")" \
			|| { echo "release-notes: HEAD is not $(TAG); check out the tag" >&2; exit 1; }; \
		git-cliff --current --strip header --output $(DIST)/RELEASE_NOTES.md; \
	else \
		git-cliff --unreleased --tag "$(TAG)" --strip header --output $(DIST)/RELEASE_NOTES.md; \
	fi
