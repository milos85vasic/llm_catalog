# Thin wrappers around scripts/ci-local.sh. That script owns the whole pipeline:
# the gofmt/build/vet/test/shellcheck stages plus the GOCACHE/TMPDIR redirect that
# keeps build artefacts off the root filesystem. Every target here delegates to it
# so no entry point can accidentally run Go with the default (root-fs) cache.
#
# CI for this repository is LOCAL-ONLY by operator decision. There is no GitHub
# Actions workflow and no GitLab pipeline; do not add one.

.DEFAULT_GOAL := ci
SHELL := /usr/bin/env bash
CI := ./scripts/ci-local.sh

.PHONY: ci ci-race ci-phase1 test build fmt fmt-fix lint help

ci: ## Default gate: gofmt, build, vet, test, shellcheck (phase1 skipped)
	@"$(CI)"

ci-race: ## Same gate, with the test stage under the race detector
	@"$(CI)" --race

ci-phase1: ## Default gate plus ./test_phase1.sh (needs a live SMB share; slow)
	@"$(CI)" --phase1

test: ## Only the test stage
	@"$(CI)" --only test

build: ## Only the build stage
	@"$(CI)" --only build

fmt: ## Only the gofmt check (fails if any tracked .go file is unformatted)
	@"$(CI)" --only fmt

fmt-fix: ## Rewrite tracked .go files with gofmt
	@git ls-files -z -- '*.go' | xargs -0 -r gofmt -w

lint: ## gofmt check plus shellcheck on test_phase1.sh and catalog-scan
	@"$(CI)" --only fmt,shellcheck

help: ## List targets
	@grep -E '^[a-z-]+:.*## ' "$(MAKEFILE_LIST)" | sed 's/:.*## /\t/'
