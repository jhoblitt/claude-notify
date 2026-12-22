# Managed by go-conventions (references/ci.md owns the target contract);
# converge rewrites it. `check` is the local gate; CI runs it and adds
# govulncheck (references/ci.md, "The gates").
GOLANGCI_LINT_VERSION ?= v2.14.0
# Module directories, relative to this file; a single-module repo uses ".".
MODULES ?= .
GOBIN ?= $(shell go env GOPATH)/bin

.DEFAULT_GOAL := help

.PHONY: help
help: ## Print this help message
	@awk 'BEGIN {FS = ":.*##"; printf "Usage:\n  make <target>\n\nTargets:\n"} \
	     /^[a-zA-Z_-]+:.*?##/ { printf "  %-16s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: print-golangci-version
print-golangci-version: ## Print the pinned golangci-lint version (CI reads this)
	@echo $(GOLANGCI_LINT_VERSION)

.PHONY: tools
tools: ## Install the pinned golangci-lint into GOBIN
	curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh \
	  | sh -s -- -b "$(GOBIN)" $(GOLANGCI_LINT_VERSION)

.PHONY: build
build: ## Compile every package
	@for m in $(MODULES); do (cd "$$m" && go build ./...) || exit 1; done

.PHONY: generate
generate: ## Run go generate (counterfeiter fakes and the like)
	@for m in $(MODULES); do (cd "$$m" && go generate ./...) || exit 1; done

.PHONY: generate-check
generate-check: generate ## Fail when go generate changes a tracked file
	@git diff --quiet -- $(MODULES) || { git --no-pager diff --stat -- $(MODULES); echo "go generate output is stale"; exit 1; }

.PHONY: fmt
fmt: ## Apply gofmt, gofumpt, and goimports through golangci-lint
	@for m in $(MODULES); do (cd "$$m" && golangci-lint fmt ./...) || exit 1; done

.PHONY: fmt-check
fmt-check: ## Fail when formatting would change a file
	@for m in $(MODULES); do \
	  out=$$(cd "$$m" && golangci-lint fmt --diff ./...) || exit 1; \
	  if [ -n "$$out" ]; then printf '%s\n' "$$out"; echo "formatting needed in $$m"; exit 1; fi; \
	done

.PHONY: vet
vet: ## go vet
	@for m in $(MODULES); do (cd "$$m" && go vet ./...) || exit 1; done

.PHONY: lint
lint: ## golangci-lint run
	@for m in $(MODULES); do (cd "$$m" && golangci-lint run ./...) || exit 1; done

.PHONY: fix
fix: ## Apply the go fix modernizers
	@for m in $(MODULES); do (cd "$$m" && go fix ./...) || exit 1; done

.PHONY: fix-check
fix-check: ## Fail when go fix would change a file
	@for m in $(MODULES); do \
	  out=$$(cd "$$m" && go fix -diff ./...) || exit 1; \
	  if [ -n "$$out" ]; then printf '%s\n' "$$out"; echo "go fix needed in $$m"; exit 1; fi; \
	done

.PHONY: tidy
tidy: ## go mod tidy
	@for m in $(MODULES); do (cd "$$m" && go mod tidy) || exit 1; done

.PHONY: tidy-check
tidy-check: ## Fail when go mod tidy would change go.mod or go.sum
	@for m in $(MODULES); do (cd "$$m" && go mod tidy -diff) || { echo "go mod tidy needed in $$m"; exit 1; }; done

.PHONY: test
test: ## Run every suite with the race detector
	@for m in $(MODULES); do (cd "$$m" && go test -race -count=1 ./...) || exit 1; done

.PHONY: test-integration
test-integration: ## Run every suite and the integration specs, which read GitHub
	@for m in $(MODULES); do (cd "$$m" && go test -tags integration -race -count=1 ./...) || exit 1; done

.PHONY: gitlab-up
gitlab-up: ## Bring up the disposable GitLab the live GitLab specs read (podman, 127.0.0.1:8943)
	go run ./tools/gitlab-instance up

.PHONY: gitlab-down
gitlab-down: ## Remove the disposable GitLab and everything gitlab-up made; the images stay
	go run ./tools/gitlab-instance down

.PHONY: test-gitlab
test-gitlab: ## Run every suite and the live GitLab specs against the disposable GitLab
	@test -f .gitlab-live/env || { echo "no .gitlab-live/env: run make gitlab-up first"; exit 1; }
	CLAUDE_NOTIFY_GITLAB_LIVE=$(CURDIR)/.gitlab-live/env go test -tags gitlab -race -count=1 ./...

.PHONY: test-advisory
test-advisory: ## Run the github suite and the live advisory specs, which write to the probe advisory; only its keeper runs them (see AGENTS.md)
	@test -f .advisory-live/env || { echo "no .advisory-live/env: the probe's keeper writes it by hand; see the head of internal/forge/github/advisory_live_test.go"; exit 1; }
	CLAUDE_NOTIFY_ADVISORY_LIVE=$(CURDIR)/.advisory-live/env go test -v -timeout 20m -tags advisory -race -count=1 ./internal/forge/github/

.PHONY: check
check: generate-check fmt-check vet lint fix-check tidy-check test ## The local gate
