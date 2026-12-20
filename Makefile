SHELL := /bin/bash
.DEFAULT_GOAL := help
COVER_FILE ?= coverage.out
RACE_DETECTOR ?= -race
COUNT ?= 1
TIMEOUT ?= 15m
TEST ?= ./...
IMPORT_PATH := github.com/moeryomenko/k8labs

.PHONY: default help build test cover vet lint lint-fix fmt mod tidy check parity verify install clean
help: ## Prints this help message
	@echo "Commands:"
	@grep -F -h '##' $(MAKEFILE_LIST) \
		| grep -F -v fgrep \
		| sort \
		| grep -E '^[a-zA-Z_-]+:.*?## .*$$' \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-30s\033[0m %s\n", $$1, $$2}'

build: ## Build the CLI, guest and experiment suite in bin/
	@set -euo pipefail; \
	if [[ -L bin || ( -e bin && ! -d bin ) ]]; then echo "refusing unsafe bin directory" >&2; exit 1; fi; \
	mkdir -p bin; \
	for f in k8labs k8labs-guest k8labs-experiments.test; do \
	  if [[ -L bin/$$f || ( -e bin/$$f && ! -f bin/$$f ) ]]; then echo "refusing unsafe output bin/$$f" >&2; exit 1; fi; \
	done; \
	go build -trimpath -o bin/k8labs ./cmd/k8labs; \
	go build -trimpath -o bin/k8labs-guest ./cmd/k8labs-guest; \
	go test -trimpath -c -o bin/k8labs-experiments.test ./experiments/suite

test: ## Run tests with race detection and coverage (override TEST, COUNT, TIMEOUT)
	@if [[ -L "$(COVER_FILE)" || ( -e "$(COVER_FILE)" && ! -f "$(COVER_FILE)" ) ]]; then echo "refusing unsafe coverage file" >&2; exit 1; fi
	@go tool gotestsum --format-hide-empty-pkg -f testname -- $(RACE_DETECTOR) -count=$(COUNT) -timeout=$(TIMEOUT) -coverprofile="$(COVER_FILE)" $(TEST)
	@go tool cover -func="$(COVER_FILE)" | grep ^total:

cover: test ## Run tests and write an HTML coverage report
	@if [[ -L coverage.html || ( -e coverage.html && ! -f coverage.html ) ]]; then echo "refusing unsafe coverage report" >&2; exit 1; fi
	@go tool cover -html="$(COVER_FILE)" -o coverage.html

vet: ## Run Go vet
	@go vet ./...

lint: ## Check Go source without modifying it
	@go tool golangci-lint run ./...

lint-fix: ## Apply supported linter fixes
	@go tool golangci-lint run --fix ./...

fmt: ## Format Go files outside the frozen migration fixtures
	@set -euo pipefail; tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	go build -o "$$tmp/golines" github.com/segmentio/golines; \
	go build -o "$$tmp/gofumpt" mvdan.cc/gofumpt; \
	go build -o "$$tmp/goimports" golang.org/x/tools/cmd/goimports; \
	git ls-files -co --exclude-standard -z -- '*.go' ':(exclude)testdata/migration' > "$$tmp/list"; \
	while IFS= read -r -d '' file; do \
	  if [[ -f "$$file" && ! -L "$$file" ]]; then printf '%s\0' "$$file"; fi; \
	done < "$$tmp/list" > "$$tmp/files"; \
	xargs -0 -r -n 100 gofmt -s -w -- < "$$tmp/files"; \
	xargs -0 -r -n 100 "$$tmp/goimports" -local $(IMPORT_PATH) -w -- < "$$tmp/files"; \
	xargs -0 -r -n 100 "$$tmp/gofumpt" -w -- < "$$tmp/files"; \
	PATH="$$tmp:$$PATH" xargs -0 -r -n 100 "$$tmp/golines" --base-formatter=gofumpt --ignore-generated --tab-len=1 --max-len=120 -w -- < "$$tmp/files"

mod: tidy ## Tidy and synchronize dependencies
tidy: ## Tidy both modules and synchronize the workspace
	@GOWORK=off go mod tidy
	@GOWORK=off go -C tools mod tidy
	@go work sync
	@GOWORK=off go mod tidy
	@GOWORK=off go -C tools mod tidy

check: lint vet test ## Run lint, vet and tests

parity: build ## Compare the CLI with the saved compatibility fixtures
	@./scripts/go-cli-parity.sh ./bin/k8labs

verify: ## Run the full Go verification and installation fixtures
	@./scripts/go-verify.sh

install: ## Install into explicit PREFIX
	@test -n "$(PREFIX)" || { echo "PREFIX is required" >&2; exit 2; }
	@./scripts/install-go.sh "$(PREFIX)"

clean: ## Remove only named build and coverage outputs
	@if [[ -L bin || ( -e bin && ! -d bin ) ]]; then echo "refusing unsafe bin directory" >&2; exit 1; fi
	@rm -f -- bin/k8labs bin/k8labs-guest bin/k8labs-experiments.test coverage.out coverage.html
