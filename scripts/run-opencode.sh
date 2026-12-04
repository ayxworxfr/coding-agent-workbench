#!/usr/bin/env bash
# Start the pinned kernel with the same Basic Auth password as workbench.
set -euo pipefail

cd "$(dirname "$0")/.."
if [[ -f .env ]]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
fi

if [[ ! -x ./bin/opencode ]]; then
  echo "bin/opencode not found; run 'make opencode' first" >&2
  exit 1
fi
if [[ -z "${OPENCODE_SERVER_PASSWORD:-}" ]]; then
  echo "OPENCODE_SERVER_PASSWORD is empty; set it in .env" >&2
  exit 1
fi

exec ./bin/opencode serve \
  --hostname "${OPENCODE_HOST:-127.0.0.1}" \
  --port "${OPENCODE_PORT:-4096}"
