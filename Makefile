BINARY := poe2-zht
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: help build test lint fmt clean

.DEFAULT_GOAL := help

help: ## Show this help message
	@awk 'BEGIN {FS = ":.*## "; printf "Usage: make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z_-]+:.*## / {printf "  \033[36m%-8s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build the Apple Silicon binary
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BINARY) .

test: ## Run go vet and all tests (macOS only)
	go vet ./...
	go test -race -count=1 ./...

lint: ## Run golangci-lint
	go tool -modfile=tools/golangci-lint/go.mod golangci-lint run ./...

fmt: ## Format all Go source files
	go fmt ./...

clean: ## Remove the built binary
	rm -f $(BINARY)
