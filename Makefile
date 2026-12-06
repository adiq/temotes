# Thin wrappers around the Go toolchain and Docker. `make help` lists targets.

BINARY    ?= temotes
PKG       := ./cmd/temotes
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
REVISION  ?= $(shell git rev-parse HEAD 2>/dev/null)
LDFLAGS   := -s -w -X main.version=$(VERSION) -X main.revision=$(REVISION)
IMAGE     ?= temotes:local
GOLANGCI_LINT_VERSION ?= v2.15.0
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build ./temotes with the same flags as the Docker image
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) $(PKG)

.PHONY: run
run: ## Run the server with variables from .env (go run)
	@test -f .env || { echo ".env not found: cp .env.example .env and fill in TWITCH_CLIENT_ID/SECRET"; exit 1; }
	set -a && . ./.env && set +a && go run $(PKG)

.PHONY: test
test: ## Run all tests with the race detector
	go test -race ./...

.PHONY: cover
cover: ## Run tests with coverage and print the total
	go test -race -coverprofile=coverage.out -covermode=atomic ./...
	go tool cover -func=coverage.out | tail -n 1

.PHONY: lint
lint: ## Run golangci-lint (version pinned in this Makefile and in CI)
	$(GOLANGCI_LINT) run ./...

.PHONY: fmt
fmt: ## Format the code (gofmt + goimports via golangci-lint)
	$(GOLANGCI_LINT) fmt ./...

.PHONY: vuln
vuln: ## Scan dependencies for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

.PHONY: openapi
openapi: ## Regenerate web/openapi/v2.yaml from the code
	@mkdir -p web/openapi
	PUBLIC_BASE_URL=https://emotes.adamcy.pl go run $(PKG) openapi -format yaml -o web/openapi/v2.yaml

.PHONY: docker
docker: ## Build the Docker image (IMAGE=temotes:local by default)
	docker build --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION) -t $(IMAGE) .

.PHONY: clean
clean: ## Remove build outputs
	rm -f $(BINARY) coverage.out
