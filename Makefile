SHELL := /bin/bash
GO ?= go
BIN := bin/workbench
IMAGE ?= coding-agent-workbench:dev
CONTAINER ?= coding-agent-workbench
OPENCODE_VERSION ?= v2.4.4
OPENCODE_ARCH ?= $(shell uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
OPENCODE_ASSET ?= $(if $(filter amd64,$(OPENCODE_ARCH)),opencode-linux-x64.tar.gz,opencode-linux-arm64.tar.gz)
OPENCODE_CACHE := docker/opencode/$(OPENCODE_VERSION)/$(OPENCODE_ARCH)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILT ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(BUILT)

.PHONY: all build test test-race vet fmt fmt-check lint run opencode opencode-linux opencode-serve tidy clean docker docker-run docker-stop docker-restart docker-logs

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

# Download the Linux OpenCode release used by the container image. The result
# is cached under docker/opencode/<version>/<arch>/ and reused by every build,
# so a slow network only pays for it once. Copy that directory to another
# machine (scp) to build there without downloading.
opencode-linux:
	@if [ "$(OPENCODE_ARCH)" != amd64 ] && [ "$(OPENCODE_ARCH)" != arm64 ]; then \
	  echo "unsupported OPENCODE_ARCH: $(OPENCODE_ARCH)" >&2; exit 1; \
	fi; \
	if [ ! -f "$(OPENCODE_CACHE)/opencode" ]; then \
	  echo "fetching $(OPENCODE_ASSET) into $(OPENCODE_CACHE)"; \
	  ./scripts/fetch-opencode.sh "$(OPENCODE_ASSET)" "$(OPENCODE_CACHE)"; \
	fi

# Run the kernel with OPENCODE_SERVER_PASSWORD from .env.
opencode-serve:
	./scripts/run-opencode.sh

# Build the container image (workbench + OpenCode kernel).
docker: opencode-linux
	docker build \
		--build-arg OPENCODE_VERSION=$(OPENCODE_VERSION) \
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
docker-restart:
	-docker stop $(CONTAINER)
	-docker rm -f $(CONTAINER)
	$(DOCKER_RUN)

docker-logs:
	docker logs -f $(CONTAINER)

clean:
	rm -rf bin dist
