SHELL := /bin/bash
GO ?= go
BIN := bin/workbench
IMAGE ?= coding-agent-workbench:dev
CONTAINER ?= coding-agent-workbench
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILT ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(BUILT)

.PHONY: all build test test-race vet fmt fmt-check lint run opencode opencode-serve tidy clean docker docker-run docker-stop docker-restart docker-logs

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

# Build the container image (workbench + OpenCode kernel).
docker:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(BUILT) \
		-t $(IMAGE) .

DOCKER_RUN = docker run -d --name $(CONTAINER) \
	--env-file .env \
	-e WORKBENCH_LISTEN=0.0.0.0:8090 \
	-e WORKBENCH_WORKDIR=/workspace \
	-e WORKBENCH_DB=/data/workbench.db \
	-p 127.0.0.1:8090:8090 \
	-v "$(CURDIR)/workspace:/workspace" \
	-v workbench-data:/data \
	$(IMAGE)

# Run the image in the background with the repository's .env and workspace.
docker-run: docker
	-docker rm -f $(CONTAINER)
	$(DOCKER_RUN)

# Stop the container created by docker-run; the named volumes are kept.
docker-stop:
	-docker stop $(CONTAINER)

# Rebuild the image, then recreate the container so a new build takes effect.
docker-restart: docker
	-docker stop $(CONTAINER)
	-docker rm -f $(CONTAINER)
	$(DOCKER_RUN)

docker-logs:
	docker logs -f $(CONTAINER)

clean:
	rm -rf bin dist
