# The verification gate. People and CI run the same targets.
#
# Adapted from the handbook template. The differences are: no generated code, a
# tidy check of tools/go.mod, a workflow check, a boundary check that also fails
# for a package without a probe or a linter that did not finish, and a
# vulnerability scan that always covers the standard library.
# Project-specific values and targets are in project.mk.
#
# Lint policy: https://github.com/BonzTM/coding-handbook/blob/main/golang/quality/linting.md
# CI and release: https://github.com/BonzTM/coding-handbook/blob/main/golang/operations/ci-and-release.md

SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

# -modfile does not work in workspace mode.
export GOWORK := off

# Tools have their own module, so a tool upgrade cannot change the application.
TOOL := go tool -modfile=tools/go.mod

include project.mk

.PHONY: help tidy tidy-check fmt fmt-check lint boundary-check workflow-lint vet test race cover vuln build run verify

help: ## Show this help.
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) \
		| sort \
		| awk 'BEGIN {FS = ":.*?## "} {printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}'

tidy: ## Update go.mod and go.sum of the application and the tools.
	go mod tidy
	go -C tools mod tidy
	go mod verify

tidy-check: ## Fail if go mod tidy would change a file.
	go mod tidy -diff
	go -C tools mod tidy -diff
	go mod verify

fmt: ## Format all Go source.
	$(TOOL) golangci-lint fmt

fmt-check: ## Fail if a file is not formatted or the formatter fails.
	@out="$$($(TOOL) golangci-lint fmt --diff)" || { echo "$$out"; exit 1; }; \
	if [ -n "$$out" ]; then echo "$$out"; echo "not formatted; run: make fmt"; exit 1; fi

lint: ## Run golangci-lint.
	$(TOOL) golangci-lint run

# Exit status 1 of golangci-lint means "issues found". Every other status means
# that the linter did not finish, and its report is then not a proof.
boundary-check: ## Prove that the import rules reject every import of the probes.
	@missing="$$(go list -f '{{.Dir}}' ./... | while read -r dir; do \
		if [ ! -f "$$dir/boundaryprobe/probe.go" ]; then echo "$$dir"; fi; done)"; \
	if [ -n "$$missing" ]; then echo "packages without boundaryprobe/probe.go:"; echo "$$missing"; exit 1; fi; \
	planted="$$(grep -HnE '^[[:space:]]+_ "' cmd/*/boundaryprobe/probe.go internal/*/boundaryprobe/probe.go \
		| cut -d: -f1,2 | sort -u)"; \
	status=0; \
	out="$$($(TOOL) golangci-lint run --build-tags boundaryprobe --enable-only depguard \
		--max-issues-per-linter 0 --max-same-issues 0 ./... 2>&1)" || status=$$?; \
	if [ "$$status" -ne 1 ]; then echo "$$out"; echo "golangci-lint exited $$status; expected 1 (issues found)"; exit 1; fi; \
	found="$$(grep -F '(depguard)' <<<"$$out" | cut -d: -f1,2 | sort -u)"; \
	if ! diff <(echo "$$planted") <(echo "$$found"); then \
		echo "< forbidden import that no rule rejected; > rejected import outside a probe"; exit 1; \
	fi; \
	echo "boundary-check: $$(wc -l <<<"$$planted") forbidden imports rejected"

# The optional helpers of actionlint depend on the machine, so the gate disables them.
workflow-lint: ## Check the GitHub workflows with actionlint.
	$(TOOL) actionlint -shellcheck= -pyflakes=

vet: ## Run go vet.
	go vet ./...

test: ## Run all tests.
	go test ./...

race: ## Run all tests with the race detector.
	go test -race ./...

cover: ## Write cover.out and print the total.
	go test -covermode=atomic -coverprofile=cover.out ./...
	go tool cover -func=cover.out | grep '^total:'

# A distribution can add a suffix to the Go version, such as go1.27.5-X:nodwarf5.
# govulncheck does not understand it, skips the standard library and reports success.
vuln: ## Report known vulnerabilities in reachable code.
	@version="$$(go env GOVERSION | cut -d- -f1)"; \
	if ! [[ "$$version" =~ ^go1\.[0-9]+(\.[0-9]+|rc[0-9]+)?$$ ]]; then \
		echo "cannot check the standard library of Go version $$version"; exit 1; fi; \
	echo "govulncheck with the standard library of $$version"; \
	GOVERSION="$$version" $(TOOL) govulncheck ./...

build: ## Compile all packages without cgo.
	CGO_ENABLED=0 go build ./...

run: ## Run acm with ARGS, for example: make run ARGS="version".
	go run ./cmd/$(APP) $(ARGS)

verify: tidy-check fmt-check lint boundary-check workflow-lint vet test race vuln build ## Run the full gate.
	@echo "verify: OK"
