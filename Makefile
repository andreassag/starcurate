.DEFAULT_GOAL := help

PROVIDER ?= gemini
IMAGE_TAG ?= rg.fr-par.scw.cloud/starcurate/starcurate:$(PROVIDER)
BIN_DIR := bin

.PHONY: help build build-server build-backfill debug fmt vet lint test test-all-providers coverage bench bench-resources docker-build docker-test-limits clean

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

build: build-server build-backfill ## Build server and backfill binaries (PROVIDER=gemini|mistral)

build-server: ## Build static CGO_ENABLED=0 serverless binary
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -tags "$(PROVIDER)" -trimpath -ldflags="-s -w" -o $(BIN_DIR)/starcurate-server-$(PROVIDER) ./cmd/starcurate-server

build-backfill: ## Build local first-pass backfill CLI binary
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -tags "$(PROVIDER)" -trimpath -ldflags="-s -w" -o $(BIN_DIR)/starcurate-backfill-$(PROVIDER) ./cmd/starcurate-backfill

debug: ## Build unstripped debug binaries for Delve
	mkdir -p $(BIN_DIR)
	go build -tags "$(PROVIDER)" -gcflags="all=-N -l" -o $(BIN_DIR)/starcurate-server-debug ./cmd/starcurate-server
	go build -tags "$(PROVIDER)" -gcflags="all=-N -l" -o $(BIN_DIR)/starcurate-backfill-debug ./cmd/starcurate-backfill

fmt: ## Format Go sources with gofmt -s
	gofmt -s -w .

vet: ## Run go vet for PROVIDER
	go vet -tags "$(PROVIDER)" ./...

lint: ## Run format check, go vet, and golangci-lint (if installed)
	bash .github/scripts/check-format.sh
	go vet -tags gemini ./...
	go vet -tags mistral ./...
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run --build-tags "$(PROVIDER)"; \
	else \
		echo "golangci-lint not installed; skipped"; \
	fi

test: ## Run unit and integration tests with race detector for PROVIDER
	go test -race -tags "$(PROVIDER)" ./...

test-all-providers: ## Run tests for both gemini and mistral build tags
	go test -race -tags gemini ./...
	go test -race -tags mistral ./...

coverage: ## Run tests with race detector and enforce >= 80% coverage on internal/
	bash .github/scripts/check-coverage.sh "$(PROVIDER)"

bench: ## Run Go benchmarks for PROVIDER
	go test -tags "$(PROVIDER)" -bench=. -benchmem ./...

bench-resources: ## Check binary size, symbol isolation, and 150-repo RAM/RSS budget
	bash .github/scripts/check-resources.sh "$(PROVIDER)"

docker-build: ## Build minimal FROM scratch container image
	docker build --build-arg LLM_PROVIDER="$(PROVIDER)" -t "$(IMAGE_TAG)" .

docker-test-limits: ## Build and smoke-test container under 70 mvCPU / 128 MB RAM limits
	bash .github/scripts/check-docker-limits.sh "$(PROVIDER)" "$(IMAGE_TAG)"

clean: ## Remove build and coverage artifacts
	rm -rf $(BIN_DIR) coverage dist *.out
