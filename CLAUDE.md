# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

A self-hosted coding workbench: Open WebUI is the only backend, Open Terminal provides command/file tools in an isolated container, and `feishu-bridge` is a thin Feishu client over Open WebUI's REST API. The default is direct mode (a normal OpenAI-compatible model plus Terminal tools); the `agents` image adds the native `claude`/`codex` CLIs. Browser and Feishu share the same Open WebUI chat, workspace, file tree and diffs.

`docs/方案设计.md` describes the architecture, data flow and provider fallback; `README.md` is the operator-facing setup guide.

## Commands

```bash
# Stack (from repo root)
make init          # create .env and generate random secrets
make up            # build/start, create admin + API key, restart bridge
make bootstrap     # rerun admin/API-key/model discovery only
make doctor        # bootstrap --check-only
make restart       # recreate feishu-bridge after bridge-only .env changes
make logs          # all container logs
make ps / make down
make test          # bridge pytest
make lint / make fmt
make speedtest     # HTTP + registry throughput (scripts/speedtest.py)
make terminal-image  # build Open Terminal slim locally when GHCR blobs stall

# Bridge development (from feishu-bridge/)
uv sync --extra dev
uv run --extra dev pytest -q
uv run --extra dev pytest tests/test_service.py::test_message_starts_turn_and_approval_resolves -q
uv run --extra dev ruff check .
uv run --extra dev ruff format .

# Type checking (Node.js required; same config as Pylance)
npx --yes pyright -p pyrightconfig.json

# Compose syntax check without reading secrets
docker compose --env-file .env.example config --quiet
```

`make` targets intentionally run compose through `env -u ANTHROPIC_* ...`: Docker Compose gives exported shell variables priority over `.env`, and Claude Code users often have `ANTHROPIC_*` set. `.env` is the source of truth.

`scripts/speedtest.py` is a dependency-free ops utility: `http` tests any URL (defaults to an Aliyun mirror and Cloudflare), `registry` follows the Docker Registry API (anonymous bearer challenge, platform manifest, largest layer) and `all` runs both. It honors `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`; `--no-proxy` and `--insecure` cover broken local trust stores. Keep it stdlib-only so it runs on a fresh host before `uv sync`.

## Architecture / data flow

```mermaid
flowchart LR
    E["Feishu event"] --> B["bridge<br/>whitelist / dedupe"]
    B -->|"POST /api/chat/completions"| W["Open WebUI"]
    W --> T["Open Terminal"]
    T --> P["direct（默认）/ claude-code / codex<br/>后两者需 agents 镜像"]
    B -.->|"poll GET /api/v1/chats/{id}"| W
    W -.->|"content / output"| B
    B --> C["Feishu card"]
    B --- S[("SQLite<br/>sessions / runs / dedupe")]
```

- `feishu-bridge/src/bridge/service.py` — event routing, commands, whitelist, approval card callbacks, run recovery.
- `feishu-bridge/src/bridge/runner.py` — one turn's poll loop; renders/patches the Feishu card, detects pending approvals, handles timeout/stop.
- `feishu-bridge/src/bridge/view.py` — parses Open WebUI chat messages/output items into `TurnSnapshot`/`ToolRequest`.
- `feishu-bridge/src/feishu/` — sync Lark SDK wrapped in async methods (`client.py`) and Card JSON 2.0 rendering (`cards.py`).
- `feishu-bridge/src/openwebui/` — REST client and provider-aware machine/model discovery (`catalog.py`). `AgentCatalog` accepts a `ModelSource` Protocol, so tests can use a fake without subclassing the concrete client.
- `feishu-bridge/src/providers.py` — provider metadata, labels, auth hints and aliases (`claude` -> `claude-code`, `gpt`/`openai` -> `codex`, `openwebui`/`chat` -> `direct`).
- `feishu-bridge/src/bridge/store.py` — SQLite: `sessions` (Feishu session -> Open WebUI chat), `runs` (in-flight turns for restart recovery), `processed_messages` (dedupe).
- `feishu-bridge/src/logging_setup.py` — shared logging (stdout + rotating `/data/logs/bridge.log`), structured fields and context.

## Open WebUI API contracts the bridge depends on

Pinned images: `ghcr.io/open-webui/open-webui:v0.13.5-slim`; `ghcr.io/open-webui/open-terminal:0.18.9-slim`. The Open Terminal `agents` variant (`0.18.9-agents`) is only needed for native `claude`/`codex`; slim has no agent CLIs and sets `OPEN_TERMINAL_ENABLE_AGENTS=false`.

- Agent model IDs are `agent:<urlencoded machine_id>:<provider>:<model>` (display name is `<provider>/<model>`). Discover machines via `GET /api/v1/machines/`, then models via `GET /api/v1/models?machine_id=...&cwd=...`; filter models with an `agent` object. `catalog.py` caches discovery and resolves one target per provider, so Claude Code and Codex can be selected independently.
- Start a turn with `POST /api/chat/completions`:
  - new chat: no `chat_id`, `parent_id: null`, plus `user_message`, `id` (assistant msg id), `session_id`, `machine_id`, optional `machine_cwd`;
  - follow-up: `chat_id`, `parent_id` = previous assistant id, `user_message.parentId` = same;
  - `params.tool_approval_mode` is `ask|auto|full`. The server forces `full` unless `ENABLE_TOOL_PERMISSIONS=true`; `auto` also needs `ENABLE_TOOL_PERMISSIONS_AUTO=true`. In direct mode, `auto` usually falls back to per-call approval because no decisions engine is configured; `full` disables approval cards entirely.
  - With `session_id` the request returns `{status, task_ids, chat_id}` immediately; the reply is persisted to the chat.
- Read a turn with `GET /api/v1/chats/{chat_id}`. `chat.history.messages[assistant_id]` has `content`, `done`, `error`, and `output`. The GET overlays in-progress response streams, so polling is enough — the bridge does not use Socket.IO/SSE.
- Pending approvals are `output[]` items with `type=function_call`, `status=pending`, no `agent_resolution`, and no matching `function_call_output`. Resolve with `POST /api/v1/chats/{chat_id}/messages/{message_id}/resolve` body `{call_id, action: approve|reject|answer, answers?}`. `answers` is keyed by question id and values are `{"label": ...}` or `{"type": "other", "text": ...}`. `ask_user` questions are capped at 1-3 questions × 2-3 options by the backend.
  - Claude Code approval calls carry the tool name (`Bash`, `Edit`, ...).
  - Codex wraps command/file-change approvals as `name=agent_tool` with the raw app-server params as arguments; questions are still `name=ask_user`. `view.py` maps `agent_tool` to a readable label and summarizes `command`/`reason`/`changes`.
- `direct` provider (fallback when neither CLI can authenticate): a normal Open WebUI model (`deepseek-flash`, etc.) with `machine_id` set. Open WebUI automatically injects Open Terminal tools when `machine_id` is present; no `tool_ids` needed. Normal tools use names like `run_command`, `read_file`, `write_file`, `grep_search`; approvals land in the same pending/resolve flow. Unlike agent models, the request must carry the full conversation in `messages` (the bridge builds it from `view.linear_messages`), because there is no native agent transcript.
- Stop a running turn with `POST /api/tasks/chat/{chat_id}/stop`.
- Set chat title with `POST /api/v1/chats/{chat_id}` body `{"chat": {"title": ...}}`.

If Open WebUI changes these shapes, update `feishu-bridge/src/openwebui/client.py`, `view.py`, and the tests together. Do not copy random snippets from other Feishu projects without checking this contract.

## Behavioral invariants

- One active turn per Feishu session (`chat_id` + optional `thread_id`). New messages while a turn is running are rejected with a hint; `/stop` first.
- The session row stores `provider` (`claude-code`, `codex`, `direct`). `OPENWEBUI_AGENT_PROVIDER` is the global default; `/agent <provider>` changes it per Feishu session and clears the chat mapping because Open WebUI allows one agent per chat. `/agent default` clears the override.
- `AgentTarget.kind` distinguishes `agent` (Open Terminal CLI model, ID starts `agent:`) from `model` (normal Open WebUI model for direct mode). Only direct mode passes full `messages` history; agent turns read the saved chat themselves.
- Session mapping is persisted. On a failed/stopped turn, `bridge/service.py` clears the chat mapping so the next prompt starts a clean conversation; on success it keeps the assistant message as the next `parentId`.
- `runs` rows are written before polling starts and deleted on finish. `BridgeService.recover()` resumes polls after a bridge restart.
- A Feishu user must be in `FEISHU_ALLOWED_OPEN_IDS`; an empty whitelist denies everyone (the bot replies with the sender's `open_id` to make onboarding possible). Card callbacks check the operator's open id too.
- Bridge does not store message bodies or agent state; only mapping/run metadata. Logs must not contain tokens or message content.
- The admin API key from `scripts/bootstrap.py` inherits admin permissions. Rotating `OPEN_TERMINAL_API_KEY` after first boot does not update `MACHINE_CONNECTIONS` already persisted in Open WebUI's DB — use Admin → Machines or reset the volume.

## Logging

Use `from logging_setup import log_event, log_context`. Every record has stable fields:

```
timestamp level logger message event=... session=... chat=... run=... tool=... outcome=...
```

- `configure_logging()` installs stdout + rotating file (`BRIDGE_LOG_DIR`, default `/data/logs` in Docker, `data/logs` locally) and honors `LOG_FORMAT=json`.
- Wrap request handling in `log_context(...)`; `TurnRunner.run()` is also wrapped by `service._run_runner`, so runner logs inherit session/chat/run.
- Use stable event names: `bridge.start`, `bridge.ready`, `message.unauthorized`, `turn.started`, `turn.finished`, `turn.error`, `approval.resolved`, `poll.read_failed`, `feishu.send_failed`.
- Keep INFO for lifecycle, WARNING for recoverable failures/denials, ERROR for failed operations. DEBUG for payload-level detail.

## Typing

- Pylance/Pyright run in `basic` mode. `feishu-bridge/pyrightconfig.json` supplies `extraPaths: ["src"]`, the `.venv`, and includes `src` + `tests`; `.vscode/settings.json` applies the same interpreter and source path in the editor.
- `src` is a flat import root: `config`, `domain`, `providers`, `logging_setup`, `bridge.*`, `feishu.*`, `openwebui.*`. Do not reintroduce a `feishu_bridge` wrapper package.
- Lark builders are typed. Pass SDK request bodies (`CreateMessageRequestBody.builder()...`), not raw `dict`; the runtime may tolerate a dict but Pylance rejects it.
- `FeishuClient._run` is overloaded: `want_id=True → str | None`, omitted/`False → bool`. Add call sites with the matching form, and cache `self._messages` after checking `self._client.im`.
- `AgentCatalog` takes a `ModelSource` Protocol; keep new discovery dependencies structural rather than importing the concrete `OpenWebUIClient` in tests.
- Test fakes may use `cast(Any, ...)` at the service boundary; production code should not.

## Testing

- `feishu-bridge/tests` uses pytest-asyncio. `test_service.py` runs the whole flow with fake Feishu/WebUI/Catalog and a real in-memory SQLite store; network is never required. It covers `/agent` provider switching.
- `test_catalog.py` covers provider selection, model selectors and auth hints with a fake Open WebUI client.
- `test_openwebui_client.py` asserts exact request payloads via `httpx.MockTransport`.
- `test_cards.py` asserts Card 2.0 button callback values; keep `behaviors[0].value` keys stable (`a`, `ch`, `m`, `c`, `q`, `o`, `d`). It also covers Codex `agent_tool` approvals.
- When changing the Feishu event shape, update the `SimpleNamespace` helpers in `test_service.py`; message ids default to unique values so dedupe does not swallow test events.
- Before finishing a typing-sensitive change, run `npx --yes pyright -p pyrightconfig.json` (expect 0 errors) in addition to pytest and ruff.

## Deployment gotchas

- Only `127.0.0.1` ports are published. Public access needs a tunnel/reverse proxy with WebSocket upgrade support.
- `open-webui` data lives in `/app/backend/data`; the Terminal home is `/home/user`; bridge state is `/data`.
- `WORKSPACE_PATH` (host) is mounted at `/home/user/workspace`; container paths (not host paths) are used by `/cwd` and `OPENWEBUI_WORKDIR`.
- `scripts/bootstrap.py` assumes the host can reach Open WebUI at `http://127.0.0.1:3000` and the first-admin signup is allowed even with `ENABLE_SIGNUP=false`.
- Claude Code auth uses `ANTHROPIC_BASE_URL` + `ANTHROPIC_AUTH_TOKEN`; Codex is independent: either `OPENAI_API_KEY` (passed into the Terminal container) or `docker compose exec -it open-terminal codex login --device-auth`, persisted in the `open-terminal-home` volume. The DeepSeek Anthropic gateway is not a Codex backend. These only apply after switching `OPEN_TERMINAL_IMAGE` to `0.18.9-agents` and enabling `OPEN_TERMINAL_ENABLE_AGENTS`; slim images have no CLIs.
- Direct mode is configured in the `open-webui` container: `ENABLE_OPENAI_API`, `OPENAI_API_BASE_URL` (from `OPENWEBUI_OPENAI_BASE_URL`) and `OPENAI_API_KEY` (from `OPENWEBUI_OPENAI_API_KEY`, separate from the Codex key). It still needs `machine_id` to get Terminal tools, so Open Terminal must be running even when neither CLI is authenticated.
- Image pulls from `ghcr.io` can fail late with `unexpected EOF`. The two pinned images are overridable via `OPEN_WEBUI_IMAGE` / `OPEN_TERMINAL_IMAGE` in `.env` (compose defaults stay on `ghcr.io`); `ghcr.nju.edu.cn` is a manifest-compatible mirror. The default slim variants are much smaller than the full/`agents` images; switch to `0.18.9-agents` only when native CLIs are required. Retry `docker pull` for the two pinned images before changing compose; a Docker HTTP/HTTPS proxy via Colima/Lima helps on slow networks. If a blob stays at `Waiting` with zero bytes, `make terminal-image` builds the same slim image locally from `scripts/open-terminal-slim/` (pinned PyPI deps + upstream entrypoint) and tags the `OPEN_TERMINAL_IMAGE` value from `.env`; it is a local fallback, not an official image.
- The editor setup assumes the repo root is opened in VS Code and `feishu-bridge/.venv` exists (`uv sync --extra dev`). If the workspace is opened at `feishu-bridge/`, the root `.vscode` settings and `extraPaths` do not apply.
