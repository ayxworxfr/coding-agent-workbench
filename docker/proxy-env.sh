#!/usr/bin/env bash
# Rewrite host-loopback proxy URLs for processes inside the container.
#
# A proxy bound to the host's 127.0.0.1 or localhost is unreachable from the
# container. compose and `make docker-run` map host.docker.internal to the
# Docker host gateway, so rewrite those two loopback names. Never print the
# proxy URL itself: it may contain credentials.

rewrite_loopback_proxy() {
  local name value rewritten

  if ! getent hosts host.docker.internal >/dev/null 2>&1; then
    echo "docker-entrypoint: host.docker.internal is not available; loopback proxy URLs will not work" >&2
    return
  fi

  for name in HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy; do
    value="${!name:-}"
    if [[ -z "$value" ]]; then
      continue
    fi
    rewritten="${value//127.0.0.1/host.docker.internal}"
    rewritten="${rewritten//localhost/host.docker.internal}"
    if [[ "$rewritten" != "$value" ]]; then
      export "$name=$rewritten"
      echo "docker-entrypoint: rewrote $name to use host.docker.internal" >&2
    fi
  done
}

rewrite_loopback_proxy
