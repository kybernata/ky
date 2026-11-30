SHELL := bash

.PHONY: check fmt fmt-check lint test race build hooks changelog

check: lint test build

fmt:
	gofumpt -w cmd internal asset assets config app application lean examples extensions

fmt-check:
	@contrib/check-gofumpt $$(find cmd internal asset assets config app application lean examples extensions -name '*.go' -type f)

lint: fmt-check
	shellcheck .envrc .agents/setup contrib/check-gofumpt contrib/check-commit-msg
	golangci-lint run

test:
	go test ./...

race:
	go test -race ./...

build:
	@mkdir -p .amp/bin
	CGO_ENABLED=0 go build -o .amp/bin/ky ./cmd/ky
	CGO_ENABLED=0 go build -o .amp/bin/kyl ./cmd/kyl
	@deps="$$(go list -deps ./cmd/kyl)" && ! grep -E '^(charm\.land/|github\.com/charmbracelet/|github\.com/kybernata/ky/internal/tui$$)' <<<"$$deps"

hooks:
	pre-commit install --hook-type pre-commit --hook-type commit-msg

changelog:
	@mkdir -p .amp/release
	git-cliff --output .amp/release/CHANGELOG.md
