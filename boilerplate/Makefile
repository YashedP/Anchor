GO ?= go
SWAG ?= swag
GOLANGCI_LINT ?= $(shell $(GO) env GOPATH)/bin/golangci-lint
APP_BIN ?= server
DOCKER_IMAGE ?= boilerplate-backend
PORT ?= 8090

.DEFAULT_GOAL := help

.PHONY: help setup deps tools run test build docs lint lint-interfaces docker-build docker-run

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

test: ## Run all Go tests
	$(GO) test ./...

build: ## Build the server binary
	$(GO) build -o $(APP_BIN) ./cmd/server

docs: ## Regenerate Swagger docs
	$(SWAG) --version | grep 'v2\.'
	$(SWAG) init -v3.1 -d cmd/server,internal/handler,internal/api,internal/model -g main.go -o docs --tags '!internal' --outputTypes json,yaml
	$(SWAG) init -v3.1 -d cmd/server,internal/handler,internal/api,internal/model -g main.go -o docs --instanceName internal --outputTypes json,yaml

lint: lint-interfaces ## Run linters
	$(GOLANGCI_LINT) run ./...

lint-interfaces: ## Run consumer-owned interface analyzer
	$(GO) run ./cmd/consumeriface ./...

docker-build: ## Build the Docker image
	docker build -t $(DOCKER_IMAGE) .

docker-run: setup ## Run the Docker image on PORT
	docker run --rm --env-file .env -v "$(CURDIR)/.env:/app/.env:ro" -p $(PORT):$(PORT) $(DOCKER_IMAGE)
