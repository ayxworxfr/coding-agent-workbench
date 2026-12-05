#!/usr/bin/env bash
# Run the kernel and the control plane in one container. The kernel stays on
# loopback; only the workbench HTTP API is reachable from outside the image.
set -euo pipefail

if [[ -z "${OPENCODE_SERVER_PASSWORD:-}" ]]; then
  echo "docker-entrypoint: OPENCODE_SERVER_PASSWORD is required" >&2
  exit 1
fi

# Make a proxy bound to the host's loopback reachable from the container.
. /usr/local/bin/proxy-env.sh

export OPENCODE_BASE_URL="${OPENCODE_BASE_URL:-http://127.0.0.1:4096}"

opencode serve --hostname 127.0.0.1 --port 4096 &
kernel_pid=$!

workbench &
workbench_pid=$!

stop() {
  kill -TERM "${workbench_pid}" "${kernel_pid}" 2>/dev/null || true
}

stopping=0
trap 'stopping=1; stop' TERM INT

status=0
wait -n "${kernel_pid}" "${workbench_pid}" || status=$?

stop
wait "${kernel_pid}" "${workbench_pid}" 2>/dev/null || true

if (( stopping )); then
  exit 0
fi
exit "${status}"
