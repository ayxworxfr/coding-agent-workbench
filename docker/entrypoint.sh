#!/usr/bin/env bash
# Run the kernel and the control plane in one container. The kernel stays on
# loopback; only the workbench HTTP API is reachable from outside the image.
set -euo pipefail

# Make a proxy bound to the host's loopback reachable from the container.
. /usr/local/bin/proxy-env.sh

backend="${WORKBENCH_AGENT:-claudecode}"
kernel_pid=""

if [[ "${backend}" == "opencode" ]]; then
  if [[ -z "${OPENCODE_SERVER_PASSWORD:-}" ]]; then
    echo "docker-entrypoint: OPENCODE_SERVER_PASSWORD is required for WORKBENCH_AGENT=opencode" >&2
    exit 1
  fi
  export OPENCODE_BASE_URL="${OPENCODE_BASE_URL:-http://127.0.0.1:4096}"
  opencode serve --hostname 127.0.0.1 --port 4096 &
  kernel_pid=$!
fi

workbench &
workbench_pid=$!

stop() {
  if [[ -n "${kernel_pid}" ]]; then
    kill -TERM "${workbench_pid}" "${kernel_pid}" 2>/dev/null || true
  else
    kill -TERM "${workbench_pid}" 2>/dev/null || true
  fi
}

stopping=0
trap 'stopping=1; stop' TERM INT

status=0
if [[ -n "${kernel_pid}" ]]; then
  wait -n "${kernel_pid}" "${workbench_pid}" || status=$?
else
  wait "${workbench_pid}" || status=$?
fi

stop
if [[ -n "${kernel_pid}" ]]; then
  wait "${kernel_pid}" "${workbench_pid}" 2>/dev/null || true
else
  wait "${workbench_pid}" 2>/dev/null || true
fi

if (( stopping )); then
  exit 0
fi
exit "${status}"
