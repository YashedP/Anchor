GO ?= go
GO_TOOLCHAIN ?= go1.25.12
GOVULNCHECK_VERSION ?= v1.6.0
SWAG ?= $(shell $(GO) env GOPATH)/bin/swag
GOLANGCI_LINT ?= $(shell $(GO) env GOPATH)/bin/golangci-lint
APP_BIN ?= server
DOCKER_IMAGE ?= boilerplate-backend
PORT ?= 8090
BATCH_SIZE ?= 500
MAX_BATCHES ?= 10

.DEFAULT_GOAL := help

.PHONY: help setup deps tools run db-cleanup test race coverage build docs govuln verify lint lint-interfaces docker-build docker-run

help: ## Show available commands
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make <target>\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

setup: ## Create .env from .env.example if missing
	@test -f .env || cp .env.example .env
	@echo ".env is ready"

deps: ## Download Go module dependencies
	$(GO) mod download

tools: ## Install local CLI tools used by Make targets
	$(GO) install github.com/swaggo/swag/v2/cmd/swag@v2.0.0-rc5
	$(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.11.4

run: setup ## Start the API server
	$(GO) run ./cmd/server/main.go

db-cleanup: ## Delete expired database resources in bounded batches
	$(GO) run ./cmd/dbcleanup -batch-size=$(BATCH_SIZE) -max-batches=$(MAX_BATCHES)

test: ## Run all Go tests
	$(GO) test ./...

race: ## Run all Go tests with the race detector
	$(GO) test -race ./...

coverage: ## Generate and print Go coverage summary
	@test -f coverage.out || $(GO) test -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out

build: ## Build the server binary
	$(GO) build -o $(APP_BIN) ./cmd/server

docs: ## Regenerate Swagger docs
	$(SWAG) --version | grep 'v2\.'
	$(SWAG) init -v3.1 -d cmd/server,internal/handler,internal/api,internal/model -g main.go -o docs --instanceName session --outputTypes json,yaml
	$(GO) run ./cmd/openapicontract normalize docs/session_swagger.json docs/session_swagger.yaml internal/handler
	$(GO) run ./cmd/openapicontract api-docs docs/session_swagger.json docs/session_swagger.yaml docs/api_swagger.json docs/api_swagger.yaml
	$(GO) run ./cmd/openapicontract verify docs/session_swagger.json docs/session_swagger.yaml docs/api_swagger.json docs/api_swagger.yaml internal/handler internal/routes/routes.go ../bruno

lint: lint-interfaces ## Run linters
	$(GOLANGCI_LINT) run ./...

lint-interfaces: ## Run consumer-owned interface analyzer
	$(GO) run ./cmd/consumeriface ./...

govuln: ## Scan reachable Go code for known vulnerabilities
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

verify: ## Run the local release verification gate
	git diff --check
	$(MAKE) govuln
	$(GO) test ./...
	$(GO) test -race ./...
	$(GO) test -coverprofile=coverage.out ./...
	$(GO) build -o $(APP_BIN) ./cmd/server
	$(MAKE) docs
	@before_file="$$(mktemp)"; after_file="$$(mktemp)"; \
	shasum docs/session_swagger.json docs/session_swagger.yaml docs/api_swagger.json docs/api_swagger.yaml > "$$before_file"; \
	$(MAKE) docs; \
	shasum docs/session_swagger.json docs/session_swagger.yaml docs/api_swagger.json docs/api_swagger.yaml > "$$after_file"; \
	if ! cmp -s "$$before_file" "$$after_file"; then \
		echo "make docs is not stable"; \
		diff "$$before_file" "$$after_file" || true; \
		rm -f "$$before_file" "$$after_file"; \
		exit 1; \
	fi; \
	rm -f "$$before_file" "$$after_file"
	$(GOLANGCI_LINT) cache clean
	$(MAKE) lint
	@test -s coverage.out
	@grep -q '^mode:' coverage.out
	@grep -qv '^mode:' coverage.out

docker-build: ## Build the Docker image
	docker build -t $(DOCKER_IMAGE) .

docker-run: setup ## Run the Docker image on PORT
	mkdir -p data
	docker run --rm --env-file .env \
		-v "$(CURDIR)/.env:/app/.env:ro" \
		-v "$(CURDIR)/data:/app/data" \
		-p $(PORT):$(PORT) $(DOCKER_IMAGE)
