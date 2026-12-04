SHELL := /bin/bash
GO ?= go
BIN := bin/workbench
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILT ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(BUILT)

.PHONY: all build test test-race vet fmt fmt-check lint run opencode opencode-serve tidy clean

all: test build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/workbench

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

fmt-check:
	@files=$$(gofmt -l $$(find . -name '*.go' -not -path './.git/*')); \
	if [ -n "$$files" ]; then echo "gofmt needed:"; echo "$$files"; exit 1; fi

lint: fmt-check vet

run:
	$(GO) run ./cmd/workbench

tidy:
	$(GO) mod tidy

# Download the pinned OpenCode binary for the current platform into ./bin.
opencode:
	./scripts/fetch-opencode.sh

# Run the kernel with OPENCODE_SERVER_PASSWORD from .env.
opencode-serve:
	./scripts/run-opencode.sh

clean:
	rm -rf bin dist
