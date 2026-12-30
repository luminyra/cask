GO ?= go
COVER_MIN ?= 95
COUNT ?= 10
MODULES := . mysql postgres caskvet casktest
COVER_TARGETS := $(addprefix cover-,$(MODULES))
export GOWORK := off

.DEFAULT_GOAL := help
.PHONY: help fmt fmt-check tidy vet fix test cover $(COVER_TARGETS) check vuln integration bench bench-pg

help: ## List targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-12s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

define in_modules
	@set -e; for module in $(MODULES); do (cd "$$module" && $(1)); done
endef

fmt: ## Format Go files
	gofmt -w .

fmt-check: ## Check formatting
	@files="$$(gofmt -l .)" || exit 1; \
	test -z "$$files" || { echo "Run gofmt on:"; echo "$$files"; exit 1; }

TIDY = GOWORK=off $(GO) mod tidy -diff

tidy: ## Verify module metadata against the selected dependencies
	$(call in_modules,$(TIDY))

vet: ## Run static analysis in every module
	$(call in_modules,$(GO) vet ./...)

fix: ## Fail if go fix would change a file in any module (the CI gate)
	@test -f go.mod && find . -name go.mod -not -path './.git/*' -exec sh -c ' \
		status=0; for mod do \
			dir=$${mod%/*}; out=$$(cd "$$dir" && $(GO) fix -diff ./...) || status=1; \
			if [ -n "$$out" ]; then printf "%s\n" "$$out"; status=1; fi; \
		done; exit $$status' sh {} +

test: ## Run tests
	$(call in_modules,$(GO) test -count=1 ./...)

cover: $(COVER_TARGETS) ## Verify coverage with randomized race tests in each module

$(filter-out cover-casktest,$(COVER_TARGETS)): cover-%:
	@set -eu; tmp=$$(mktemp -d); trap 'rm -r "$$tmp"' EXIT; \
	cd "$*"; echo "== $*"; \
	$(GO) test -race -shuffle=on -count=1 -coverpkg=$(if $(filter .,$*),./...,.) -coverprofile="$$tmp/cover" ./...; \
	$(GO) tool cover -func="$$tmp/cover" > "$$tmp/report"; \
	awk -v min="$(COVER_MIN)" '/^total:/ { print; ok = ($$NF+0 >= min) } END { exit !ok }' "$$tmp/report"

# casktest needs a PostgreSQL server for coverage, so make integration covers it.
cover-casktest:
	cd casktest && $(GO) test -race -shuffle=on -count=1 ./...

vuln: ## Scan for reachable vulnerabilities
	$(call in_modules,govulncheck ./...)


check: fmt-check tidy vet fix cover ## Run the repository checks

bench: ## Benchmark the core package
	$(GO) test -run='^$$' -bench=. -benchmem -count=$(COUNT) .

bench-pg: ## Benchmark against handwritten SQL on a disposable PostgreSQL server
	GO="$(GO)" COUNT="$(COUNT)" ./scripts/bench-pg.sh

integration: ## Run the SQLite, PostgreSQL and MySQL contracts and the casktest suite
	GO="$(GO)" ./scripts/integration.sh
