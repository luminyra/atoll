GO ?= go
export GOWORK := off

.DEFAULT_GOAL := help
# acceptance is built, and run by hand: it needs a Ward and a Docker.
MODULES := . sdk/go tools integration

.PHONY: help fmt fmt-check tidy vet fix test check vuln integration acceptance

help: ## List targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-12s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

fmt: ## Format Go files
	gofmt -w .

fmt-check: ## Check formatting
	@files="$$(gofmt -l .)" || exit 1; \
	test -z "$$files" || { echo "Run gofmt on:"; echo "$$files"; exit 1; }

tidy: ## Verify module metadata against the published dependencies
	@for d in $(MODULES); do (cd $$d && $(GO) mod tidy -diff) || exit 1; done

vet: ## Run static analysis
	@for d in $(MODULES); do (cd $$d && $(GO) vet -tags=integration ./...) || exit 1; done

fix: ## Fail if go fix would change a file (the CI gate)
	@for d in $(MODULES); do out=$$(cd "$$d" && $(GO) fix -tags=integration -diff ./...) || exit 1; if [ -n "$$out" ]; then printf '%s\n' "$$out"; exit 1; fi; done

test: ## Run randomized race tests
	@for d in . sdk/go tools; do (cd $$d && $(GO) test -race -shuffle=on -count=1 ./...) || exit 1; done

integration: ## Run the PostgreSQL integration tests in Docker
	sh integration.sh

acceptance: ## Run the acceptance tests against a real Docker and Ward
	sh integration/run.sh -v

vuln: ## Scan for reachable vulnerabilities
	govulncheck ./...

check: fmt-check tidy vet fix test integration ## Run the repository checks
