# syntax=docker/dockerfile:1

# Build the control plane without requiring the target platform's toolchain,
# then use a cached OpenCode release or download the matching one.
ARG GO_VERSION=1.26
ARG OPENCODE_VERSION=v2.4.4

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src

ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GOPROXY=https://goproxy.cn,direct
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" go mod download

COPY . .
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOHOSTARCH)} \
    go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o /out/workbench ./cmd/workbench

FROM --platform=$BUILDPLATFORM debian:bookworm-slim AS opencode
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG OPENCODE_VERSION
ARG OPENCODE_BASE_URL
ARG TARGETARCH
ARG DEBIAN_MIRROR=mirrors.tencent.com
# The base image has no CA bundle before ca-certificates is installed. Copy
# one from the Go build image so a mirror that redirects to HTTPS still works.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \
    --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
    if [ -n "${DEBIAN_MIRROR}" ]; then \
      for f in /etc/apt/sources.list /etc/apt/sources.list.d/debian.sources; do \
        if [ -f "$f" ]; then sed -i "s|deb.debian.org|${DEBIAN_MIRROR}|g" "$f"; fi; \
      done; \
    fi; \
    apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl tar
WORKDIR /src
COPY scripts/fetch-opencode.sh scripts/fetch-opencode.sh
# Release binaries cached by `make opencode-linux`, or copied in with scp.
# A clean checkout only has .gitkeep here, so CI still downloads the release.
COPY docker/opencode/ /assets/
RUN arch="${TARGETARCH:-$(uname -m)}"; \
    case "${arch}" in \
      amd64|x86_64) arch=amd64; asset=opencode-linux-x64.tar.gz ;; \
      arm64|aarch64) arch=arm64; asset=opencode-linux-arm64.tar.gz ;; \
      *) echo "unsupported TARGETARCH: ${arch}" >&2; exit 1 ;; \
    esac; \
    mkdir -p /out; \
    chmod +x scripts/fetch-opencode.sh; \
    cached="/assets/${OPENCODE_VERSION}/${arch}/opencode"; \
    if [ -f "${cached}" ]; then \
      echo "using cached OpenCode ${OPENCODE_VERSION} for ${arch}"; \
      install -m 0755 "${cached}" /out/opencode; \
    else \
      echo "no cached OpenCode ${OPENCODE_VERSION} for ${arch}; downloading ${asset}"; \
      OPENCODE_VERSION="${OPENCODE_VERSION}" OPENCODE_BASE_URL="${OPENCODE_BASE_URL}" \
        OPENCODE_SKIP_LICENSE=1 scripts/fetch-opencode.sh "${asset}" /out; \
    fi

FROM debian:bookworm-slim AS runtime

ARG DEBIAN_MIRROR=mirrors.tencent.com
# See the opencode stage: apt needs a CA bundle before it can install one.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \
    --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
    if [ -n "${DEBIAN_MIRROR}" ]; then \
      for f in /etc/apt/sources.list /etc/apt/sources.list.d/debian.sources; do \
        if [ -f "$f" ]; then sed -i "s|deb.debian.org|${DEBIAN_MIRROR}|g" "$f"; fi; \
      done; \
    fi; \
    apt-get update \
 && apt-get install -y --no-install-recommends \
      bash ca-certificates curl git jq less openssh-client procps ripgrep tini tzdata \
 && useradd --create-home --home-dir /home/workbench --shell /bin/bash workbench \
 && mkdir -p /workspace /data /home/workbench/.claude \
 && chown -R workbench:workbench /home/workbench /workspace /data

COPY --from=build /out/workbench /usr/local/bin/workbench
COPY --from=opencode /out/opencode /usr/local/bin/opencode
COPY third_party/opencode/LICENSE /usr/share/licenses/opencode/LICENSE
COPY README.md THIRD_PARTY_NOTICES.md /usr/share/doc/workbench/
COPY docker/entrypoint.sh /usr/local/bin/docker-entrypoint.sh
COPY docker/proxy-env.sh /usr/local/bin/proxy-env.sh
RUN chmod 0755 /usr/local/bin/docker-entrypoint.sh /usr/local/bin/proxy-env.sh

ENV HOME=/home/workbench \
    XDG_CONFIG_HOME=/home/workbench/.config \
    XDG_DATA_HOME=/home/workbench/.local/share \
    XDG_CACHE_HOME=/home/workbench/.cache \
    WORKBENCH_LISTEN=0.0.0.0:8090 \
    WORKBENCH_DB=/data/workbench.db \
    WORKBENCH_WORKDIR=/workspace \
    OPENCODE_BASE_URL=http://127.0.0.1:4096 \
    OPENCODE_USERNAME=opencode

USER workbench
WORKDIR /workspace
EXPOSE 8090

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD curl -fsS http://127.0.0.1:8090/healthz || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/docker-entrypoint.sh"]
