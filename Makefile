SHELL := /bin/bash
.DEFAULT_GOAL := help

LOCALBIN              ?= $(CURDIR)/bin/tools
GOLANGCI_LINT         ?= $(LOCALBIN)/golangci-lint
GOLANGCI_LINT_VERSION ?= v2.15.0
GITLEAKS              ?= $(LOCALBIN)/gitleaks
GITLEAKS_VERSION      ?= v8.30.1

.PHONY: help generate specs-docs test lint lint-fix check-generated secrets ci tools

help: ## List targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "%-18s %s\n", $$1, $$2}'

generate: ## Regenerate Go code from the pinned specs in api/
	go generate ./...

specs-docs: ## Re-extract api/docs/*.json from docs.slack.dev (network; review the diff)
	go run ./tools/slackdocs -out api/docs

test: ## Run all tests with the race detector
	go test -race -count=1 ./...

lint: $(GOLANGCI_LINT) ## Run golangci-lint v2
	$(GOLANGCI_LINT) run ./...

lint-fix: $(GOLANGCI_LINT) ## Run golangci-lint with auto-fix
	$(GOLANGCI_LINT) run --fix ./...

check-generated: generate ## Fail if regeneration changes any tracked file
	git diff --exit-code

secrets: $(GITLEAKS) ## Scan git history for secrets; GITLEAKS_RANGE=a..b limits the commits
	$(GITLEAKS) git --no-banner --redact $(if $(GITLEAKS_RANGE),--log-opts="$(GITLEAKS_RANGE)")

ci: check-generated lint test ## Everything CI runs

tools: $(GOLANGCI_LINT) $(GITLEAKS) ## Install dev tools to bin/tools

$(GOLANGCI_LINT):
	@mkdir -p $(LOCALBIN)
	@test -s $@ || GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(GITLEAKS):
	@mkdir -p $(LOCALBIN)
	@test -s $@ || GOBIN=$(LOCALBIN) go install github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)
