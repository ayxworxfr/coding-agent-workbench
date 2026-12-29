#!/usr/bin/env bash
# Daily hot topics push for the Feishu chat that owns the workbench session.
# Thin wrapper around the project skill `daily-brief`; edit the prompt/layout in
# workspace/.claude/skills/daily-brief/scripts/brief.py.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export WORKBENCH_ROOT="$ROOT"

# Let the skill discover the workbench DB when running outside systemd.
if [ -z "${WORKBENCH_DB:-}" ] && [ -f "$ROOT/data/workbench.db" ]; then
  export WORKBENCH_DB="$ROOT/data/workbench.db"
fi

SKILL_SCRIPT="${DAILY_BRIEF_SCRIPT:-$ROOT/workspace/.claude/skills/daily-brief/scripts/brief.py}"
if [ ! -f "$SKILL_SCRIPT" ]; then
  echo "hot-news-notify: skill script not found: $SKILL_SCRIPT" >&2
  exit 1
fi

ARGS=()
if [ "${HOT_NEWS_DRY_RUN:-0}" = "1" ]; then
  ARGS+=(--dry-run)
else
  ARGS+=(--send)
fi

exec python3 "$SKILL_SCRIPT" "${ARGS[@]}" "$@"
