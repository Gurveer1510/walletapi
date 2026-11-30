.DEFAULT_GOAL := help

GO ?= go
BINARY := bin/wallet-api$(shell $(GO) env GOEXE)

.PHONY: help run build test test-race fmt vet tidy check

help:
	@echo make run        - Start the API
	@echo make build      - Build the server into bin/
	@echo make test       - Run all tests
	@echo make test-race  - Run tests with the race detector
	@echo make fmt        - Format Go files
	@echo make vet        - Run static checks
	@echo make tidy       - Tidy Go dependencies
	@echo make check      - Run all assessment checks

run:
	$(GO) run ./cmd/server

build:
	$(GO) build -o "$(BINARY)" ./cmd/server

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

# Keep these commands sequential, even when make is invoked with -j.
check:
	$(GO) mod tidy
	$(GO) fmt ./...
	$(GO) vet ./...
	$(GO) test ./...
	$(GO) test -race ./...
	$(GO) build ./...
