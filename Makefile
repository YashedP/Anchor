GO ?= go
GO_TOOLCHAIN ?= go1.27.5
GOVULNCHECK_VERSION ?= v1.6.0
GOLANGCI_LINT_VERSION ?= v2.15.0
SWAG_VERSION ?= v2.0.0-rc6
SWAG ?= $(shell $(GO) env GOPATH)/bin/swag
GOLANGCI_LINT ?= $(shell $(GO) env GOPATH)/bin/golangci-lint
APP_BIN ?= server
DB_CLEANUP_BIN ?= dbcleanup
AWS ?= aws
BATCH_SIZE ?= 500
MAX_BATCHES ?= 10
COMPOSE_PRODUCTION ?= docker compose -f compose.yaml
COMPOSE ?= $(COMPOSE_PRODUCTION) -f compose.development.yaml
VERIFY_IMAGE ?= go-boilerplate:verify
ACCESS_TOKEN_ALG ?= ML-DSA-44

.DEFAULT_GOAL := help

.PHONY: help setup create-bucket access-token-key deps tools run run-native db-cleanup test race coverage build docs govuln verify lint lint-interfaces compose-check container-build

help: ## Show available commands
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make <target>\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

setup: ## Prepare configuration, validate Compose, and build the container
	@command -v docker >/dev/null || { echo "docker is required"; exit 1; }
	@set -eu; \
	if [ ! -f .env ]; then \
		cp .env.example .env; \
	fi; \
	read_value() { \
		awk -v key="$$1" 'index($$0, key "=") == 1 { value = substr($$0, length(key) + 2) } END { print value }' .env; \
	}; \
	set_value() { \
		key="$$1"; \
		value="$$2"; \
		tmp=$$(mktemp ".env.tmp.XXXXXX"); \
		trap 'rm -f "$$tmp"' 0 1 2 15; \
		awk -v key="$$key" -v value="$$value" ' \
			BEGIN { updated = 0 } \
			index($$0, key "=") == 1 { if (!updated) print key "=" value; updated = 1; next } \
			{ print } \
			END { if (!updated) print key "=" value } \
		' .env > "$$tmp"; \
		mv "$$tmp" .env; \
		trap - 0 1 2 15; \
	}; \
	if [ -z "$$(read_value OAUTH_STATE_ENCRYPTION_KEY)" ] || [ -z "$$(read_value API_KEY_HASH_PEPPER)" ]; then \
		command -v openssl >/dev/null 2>&1 || { echo "openssl is required to generate development secrets" >&2; exit 1; }; \
	fi; \
	if [ -z "$$(read_value OAUTH_STATE_ENCRYPTION_KEY)" ]; then \
		set_value OAUTH_STATE_ENCRYPTION_KEY "$$(openssl rand -base64 32 | tr -d '\n')"; \
	fi; \
	if [ -z "$$(read_value API_KEY_HASH_PEPPER)" ]; then \
		set_value API_KEY_HASH_PEPPER "$$(openssl rand -base64 32 | tr -d '\n')"; \
	fi
	$(COMPOSE) config --quiet
	$(COMPOSE) build

create-bucket: ## Create/select an S3 bucket: make create-bucket BUCKET=name
	@set -eu; \
	if [ -z "$(BUCKET)" ]; then \
		echo "BUCKET is required: make create-bucket BUCKET=my-app-dev" >&2; \
		exit 1; \
	fi; \
	if [ ! -f .env ]; then \
		echo ".env does not exist; run make setup first" >&2; \
		exit 1; \
	fi; \
	if ! command -v "$(AWS)" >/dev/null 2>&1; then \
		echo "AWS CLI not found: $(AWS)" >&2; \
		exit 1; \
	fi; \
	read_env() { \
		awk -v key="$$1" 'index($$0, key "=") == 1 { value = substr($$0, length(key) + 2) } END { print value }' .env; \
	}; \
	strip_quotes() { \
		value="$$1"; \
		case "$$value" in \
			\"*\") value=$${value#\"}; value=$${value%\"} ;; \
			\'*\') value=$${value#\'}; value=$${value%\'} ;; \
		esac; \
		printf '%s' "$$value"; \
	}; \
	region=$$(strip_quotes "$$(read_env S3_REGION)"); \
	access_key=$$(strip_quotes "$$(read_env S3_ACCESS_KEY)"); \
	secret_key=$$(strip_quotes "$$(read_env S3_SECRET_KEY)"); \
	endpoint=$$(strip_quotes "$$(read_env S3_ENDPOINT)"); \
	if [ -z "$$region" ] || [ -z "$$access_key" ] || [ -z "$$secret_key" ]; then \
		echo ".env must define S3_REGION, S3_ACCESS_KEY, and S3_SECRET_KEY" >&2; \
		exit 1; \
	fi; \
	run_s3() { \
		if [ -n "$$endpoint" ]; then \
			AWS_ACCESS_KEY_ID="$$access_key" AWS_SECRET_ACCESS_KEY="$$secret_key" \
				"$(AWS)" --endpoint-url "$$endpoint" --region "$$region" s3api "$$@"; \
		else \
			AWS_ACCESS_KEY_ID="$$access_key" AWS_SECRET_ACCESS_KEY="$$secret_key" \
				"$(AWS)" --region "$$region" s3api "$$@"; \
		fi; \
	}; \
	if run_s3 head-bucket --bucket "$(BUCKET)" >/dev/null 2>&1; then \
		echo "Bucket $(BUCKET) already exists"; \
	elif [ -n "$$endpoint" ] || [ "$$region" = "us-east-1" ]; then \
		run_s3 create-bucket --bucket "$(BUCKET)"; \
	else \
		run_s3 create-bucket --bucket "$(BUCKET)" \
			--create-bucket-configuration "LocationConstraint=$$region"; \
	fi; \
	tmp=$$(mktemp ".env.tmp.XXXXXX"); \
	trap 'rm -f "$$tmp"' 0 1 2 15; \
	awk -v bucket="$(BUCKET)" ' \
		BEGIN { updated = 0 } \
		/^S3_BUCKET=/ { if (!updated) print "S3_BUCKET=" bucket; updated = 1; next } \
		{ print } \
		END { if (!updated) print "S3_BUCKET=" bucket } \
	' .env > "$$tmp"; \
	mv "$$tmp" .env; \
	trap - 0 1 2 15; \
	echo "S3_BUCKET=$(BUCKET) saved to .env"

access-token-key: ## Print a single-line access-token signing key: make access-token-key [ACCESS_TOKEN_ALG=ML-DSA-44|ES256|RS256]
	@$(GO) run ./cmd/accesstokenkey -alg "$(ACCESS_TOKEN_ALG)" -single-line

deps: ## Download Go module dependencies
	$(GO) mod download

tools: ## Install local CLI tools used by Make targets
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) install github.com/swaggo/swag/v2/cmd/swag@$(SWAG_VERSION)
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

run: setup ## Run the Compose service in the foreground
	$(COMPOSE) up --build --remove-orphans

run-native: ## Start the API server directly with Go
	$(GO) run ./cmd/server/main.go

db-cleanup: ## Delete expired database resources and queued objects in bounded batches
	$(GO) run ./cmd/dbcleanup -batch-size=$(BATCH_SIZE) -max-batches=$(MAX_BATCHES)

test: ## Run all Go tests
	$(GO) test ./...

race: ## Run all Go tests with the race detector
	$(GO) test -race ./...

coverage: ## Generate and print Go coverage summary
	@test -f coverage.out || $(GO) test -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out

build: ## Build every shipped binary
	$(GO) build -o $(APP_BIN) ./cmd/server
	$(GO) build -o $(DB_CLEANUP_BIN) ./cmd/dbcleanup

compose-check: ## Validate production and development Compose configurations
	@command -v docker >/dev/null || { echo "docker is required"; exit 1; }
	$(COMPOSE_PRODUCTION) config --quiet --no-env-resolution
	$(COMPOSE) config --quiet --no-env-resolution

container-build: ## Build the production container image
	@command -v docker >/dev/null || { echo "docker is required"; exit 1; }
	docker build --tag $(VERIFY_IMAGE) .

docs: ## Regenerate OpenAPI documents
	$(SWAG) --version | grep 'v2\.'
	$(SWAG) init -v3.1 -d cmd/server,internal/handler,internal/api,internal/model -g main.go -o docs --instanceName session --outputTypes json,yaml
	$(GO) run ./cmd/openapicontract normalize docs/session_swagger.json docs/session_swagger.yaml internal/handler
	$(GO) run ./cmd/openapicontract api-docs docs/session_swagger.json docs/session_swagger.yaml docs/api_swagger.json docs/api_swagger.yaml
	$(GO) run ./cmd/openapicontract verify docs/session_swagger.json docs/session_swagger.yaml docs/api_swagger.json docs/api_swagger.yaml internal/handler internal/routes/routes.go bruno

lint: lint-interfaces ## Run linters
	$(GOLANGCI_LINT) config verify
	$(GOLANGCI_LINT) run ./...

lint-interfaces: ## Run consumer-owned interface analyzer
	$(GO) run ./cmd/consumeriface ./...

govuln: ## Scan reachable Go code for known vulnerabilities
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

verify: ## Run the local release verification gate
	git diff --check
	$(MAKE) govuln
	$(MAKE) test
	$(MAKE) race
	$(GO) test -coverprofile=coverage.out ./...
	$(MAKE) build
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
	$(MAKE) compose-check
	$(MAKE) container-build
