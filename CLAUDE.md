# CLAUDE.md

Implementation guide for Claude Code working in this repository. Product and
design context lives in `README.md` and `docs/远程编码工作台 方案设计.md`; this
file records the contracts and invariants that changes must preserve.

## Project

`workbench` is a Go control plane for a remote coding agent. Feishu (WebSocket
long connection) and Telegram (long polling) are the only inbound channels.
Claude Code CLI is the default kernel; OpenCode `serve` (separate process on
`127.0.0.1:4096`) is optional. OpenCode owns tools, permissions and model calls;
the Claude Code adapter spawns `claude` per turn. The Go process never executes
model-generated commands itself.

The old Python + Open WebUI + Open Terminal implementation is archived on
`archive/python-v1` and tagged `python-v1.0.0`. Do not resurrect it.

## Commands

```bash
make test                 # all unit tests
make test-race            # race detector (required before merging concurrency changes)
make lint                 # gofmt check + go vet
make build                # bin/workbench, CGO_ENABLED=0
make run                  # go run ./cmd/workbench (auto-loads .env)
make opencode             # download/verify pinned OpenCode for current platform
make opencode-linux       # cache Linux OpenCode release used by docker builds
make opencode-serve       # run ./bin/opencode with OPENCODE_SERVER_PASSWORD from .env
make skills-sync          # merge ~/.claude/skills and ~/.agents/skills into ./skills
make docker               # build workbench + OpenCode container image
make docker-run           # run that image with .env and workspace/
scripts/fetch-opencode.sh [asset] [outdir]  # explicit asset, used by release CI
```

VS Code has `.env` debug config, current-package test config and opt-in
`TestOpenCodeEndToEnd` config; tasks mirror build/test/lint/run/opencode;
settings default to `go test -race` and exclude generated directories.
CI (`.github/workflows/ci.yml`) runs gofmt, vet, `go test -race ./...`, build
and Docker build. Release (`.github/workflows/release.yml`, `v*` tags) builds the
workbench matrix, downloads/verifies matching OpenCode assets, packages both
with README/env/systemd/license, publishes via `gh release create`, and pushes
multi-arch images to GHCR.

## Architecture

```mermaid
flowchart LR
    F["Feishu channel"] --> S["service"]
    T["Telegram channel"] --> S
    S --> A["agent.Agent port"]
    A --> O["opencode adapter"]
    A --> C["claudecode adapter"]
    O --> K["opencode serve"]
    C --> CLI["claude CLI subprocess"]
    S --> DB[("SQLite")]
    S --> H["httpapi"]
```

- `cmd/workbench/main.go` — config, logging, store, agent factory, channels,
  HTTP server, signal handling; `mcp-serve` subcommand (`mcp.go`) runs the
  stdio MCP front-end without loading config or database.
- `internal/domain` — `Inbound` (with lazy `InboundFile`), structured `Outbound`
  (`Title`/`Tone`/`Text`/`Tools`/`Footer`/`Approval`/`Form`/`Files`), `Channel`,
  `Handler`. Channels depend on this, not on each other.
- `internal/render` — shared tool labels, status icons, argument summaries and
  Markdown scan primitives.
- `internal/channel/feishu` — `larksuite/oapi-sdk-go/v3`; long connection
  (`OnP2MessageReceiveV1`, `OnP2CardActionTrigger`); Card 2.0 rendering and
  `PATCH` updates. `files.go` handles file/image/audio/media messages,
  `post` messages (`content`/`content_v2`, top-level `files[]`, `img`/`media`),
  quoted replies (`parent_id`/`root_id` via `Im.Message.Get`), lazy
  `message.resource` downloads and `im/v1/files` / `im/v1/images` uploads.
- `internal/channel/telegram` — `go-telegram-bot-api/v5`; lazy reconnecting long
  polling, Markdown→HTML (`format.go`), table rendering (`table.go`), inline
  approval/form keyboards, `editMessageText`. SDK logs/errors are redacted.
  `files.go` extracts attachments (including `ReplyToMessage`) with lazy
  `getFile` downloads and sends photos/documents. Forum topics: raw
  `getUpdates` decoding preserves `message_thread_id` (inbound messages and
  callbacks), and outbound messages/files use raw `sendMessage`/`sendPhoto`/
  `sendDocument` requests with `message_thread_id` because the pinned SDK
  predates topics.
- `internal/service` — sessions, one active run per session, in-memory prompt
  queue and steer state, event normalization, throttled updates,
  approvals/forms, commands, files, and cross-task control (`tasks.go`).
  Imports only `internal/agent`, never a concrete adapter.
- `internal/mcpserver` — stdio JSON-RPC MCP front-end (`Run`, `NewHTTPClient`,
  `ClaudeMCPConfig`): five tools, 4 KB response budget, bearer-authenticated
  HTTP calls to the control plane; logs go to stderr and never contain message
  text or tokens.
- `internal/scheduler` — built-in cron scheduler configured by
  `WORKBENCH_SCHEDULES`; independent of the agent backend. Supports shell
  actions and prompt actions routed through `Service.RunScheduledPrompt` (the
  configured `claudecode`/`opencode` backend). A busy session (active run,
  starting, compacting, or non-empty prompt queue) returns
  `service.ErrSessionBusy` (mapped to `scheduler.ErrSessionBusy`), which the
  scheduler retries for up to 15 minutes every 2 minutes and then records as
  `skipped`; excluded from retries, a non-busy final failure posts one chat
  message with the reason, while busy/skipped prompts post nothing. Scheduled
  prompts never post the interactive "still running" notice. Per-task state is
  stored in `scheduled_task_state`; scheduler examples live in
  `deploy/schedules.example.json`.
- `internal/agent` — `Agent` port, event constants (`events.go`), sentinels
  (`ErrNotFound`, `ErrFormUnsupported`, `ErrUsageUnsupported`,
  `ErrCompactUnsupported`, `ErrSteerUnsupported`, `ErrNoActiveTurn`), optional
  `Bootstrapper`, and optional `Steerer` (`Steer(ctx, Session, text) error`).
  `EventSteerDelivered` reports that a steered message entered the active
  execution.
- `internal/agent/factory` — adapter selection from `config.Agent.Backend`.
- `internal/agent/opencode` — HTTP/SSE adapter; `normalize.go` folds
  `message.part.*`, `session.next.*`, `permission.asked`,
  `permission.v2.asked` into `agent.Event`.
- `internal/agent/claudecode` — CLI adapter; `normalize.go` parses stream-json;
  `transcript.go` reads `cost-state` baseline after restart. MCP config is
  built per prompt launch using `agent.Session.TaskID`.
- `internal/store` — pure-Go SQLite (`modernc.org/sqlite`), embedded schema;
  `sessions.backend` records which adapter owns `kernel_session_id`.
- `internal/httpapi` — `/healthz`, `/readyz` (includes `backend`),
  `/api/v1/sessions`, `/api/v1/providers`, and token-protected
  `/api/v1/tasks` control endpoints; spec in `api/openapi.yaml`.

## Agent port and backend selection

`internal/agent.Agent` is the service's only kernel dependency. Never import an
adapter package or switch on adapter-specific event strings in the service.

- `Name()` returns the backend ID (`opencode` or `claudecode`), stored in
  `sessions.backend`, shown by `/status`, logged at startup, and compared during
  backend switching.
- `Prompt(ctx, session, text)` starts one turn. `session.ID` is the kernel
  session ID; `session.Directory` is the workdir at that moment. Hosted kernels
  ignore the directory; CLI kernels use it as `cmd.Dir` (service passes current
  `row.Workdir` every prompt).
- Events use constants from `events.go` and the known `SessionID`. Adapters own
  identity keys (`AssistantMessageID`/`TextID`, `ToolCallID`).
  `Event.ContextLimit` is an optional step-usage hint when the model catalog has
  no context window.
- Unsupported capabilities return sentinels: `ErrFormUnsupported`,
  `ErrUsageUnsupported`, `ErrCompactUnsupported`, `ErrSteerUnsupported`.
  `ErrNoActiveTurn` means a steer found no active turn; the service falls back
  to queueing it at the front. `ErrNotFound` marks missing kernel resources
  (OpenCode 404), checked with `agent.IsNotFound`.
- A one-time startup step implements `Bootstrapper`; service calls `Bootstrap`
  once after `Health`. OpenCode uses it for provider credentials; service never
  reads `OPENCODE_*` credentials directly.
- `Stream(ctx)` owns the event channel for the process lifetime and closes it
  after `ctx` ends and all in-flight prompts stop.

Selection and switching:

- `WORKBENCH_AGENT` is `claudecode` (default) or `opencode`; `factory.New`
  builds the adapter (empty means `claudecode`). Config is
  `config.Agent{Backend, StartupTimeout, OpenCode, ClaudeCode}`.
- Schema default for `sessions.backend` is `claudecode`.
- On first session use, `Service.syncBackend` compares `row.Backend` with
  `agent.Name()`; on mismatch it clears `kernel_session_id` and updates the row.
  Chat mapping and workdir survive; agent context does not.
- `Store.ResetRunningRuns(ctx, backend)` returns only stale kernel sessions for
  the current backend, so switching never aborts another kernel's sessions.

## OpenCode adapter contract

Pinned kernel: `v2.4.4`. Startup probes generation (`GET /api/info`, then
`GET /global/health`) and keeps a 1.x fallback.

**2.x**

- Health: `GET /api/info` → `{version,...}`.
- Session: `POST /api/session` body
  `{title, location:{directory}, model:{id,providerID}}` → `{data:{id,...}}`.
- Prompt: `POST /api/session/{id}/prompt` body `{text}` → 200 (starts
  execution). Steer: same endpoint with `{text, delivery:"steer"}` injects the
  message into the active execution; 1.x returns `ErrSteerUnsupported`.
  Abort: `POST /api/session/{id}/interrupt`.
- Permission: `POST /api/session/{id}/permission/{requestID}/reply` body
  `{decision: once|always|reject}` → 204.
- Forms: `POST /api/session/{id}/form/{formID}/reply` body
  `{answer:{fieldKey: value}}` → 204 (`string` option = string, multiselect =
  array, boolean = bool); list `GET /api/session/{id}/form`; cancel
  `DELETE /api/session/{id}/form/{formID}`.
- Usage: `GET /api/session/{id}` → `{data:{cost,tokens,model,...}}`, cumulative;
  `cost` is per-run baseline, `model` resolves title model/context limit.
  1.x returns `ErrUsageUnsupported` and omits run cost.
- Compact: `POST /api/session/{id}/compact` body `{}` (empty body is 400) →
  `{data:{id,sessionID,type:"compaction",...}}`. Queues summary and returns
  before it runs. Progress: `session.compaction.started` (`reason`, `inputID`),
  `session.compaction.ended` (`text`, `tokens`, `cost`),
  `session.compaction.failed` (`error`). Compaction ends with its own
  `session.execution.succeeded`; never treat it as the end of a user turn. 1.x
  returns `ErrCompactUnsupported`; service points at `/clear`.
- Events: `GET /api/event`, SSE frame `{id,type,data}`:
  `session.text.delta`, `session.text.ended` (`assistantMessageID`, `ordinal`,
  `text` — multiple blocks per message keyed by `ordinal`),
  `session.tool.input.started` (`name`), `session.tool.called` (`input`),
  `session.tool.success`, `session.tool.failed`, `permission.asked`,
  `form.created` (`form` with `id`, `title`, `fields`, `options`),
  `session.execution.started|succeeded|failed|interrupted`,
  `session.inbox.delivered` → `EventSteerDelivered`,
  `session.usage.updated` (cumulative `cost`, `tokens`),
  `session.step.ended|failed` (step `cost`, `tokens`; reliable per-step usage in
  2.4.4), `message.updated` (completed messages may carry `info.cost`,
  `info.tokens`, `info.model{providerID,id}`).
- Models: `GET /api/model` →
  `{data:[{modelID,providerID,name,limit:{context,output},cost:[{input,output,cache}],...}]}`.
- Credentials: `POST /api/credential` body
  `{integrationID,label,value:{type:"key",key},activate:true}`; existing active
  credentials left alone.
- Drop `server.connected`; `streamOnce` emits one synthetic
  `agent.EventConnected` per handshake.

**1.x**

- Health: `GET /global/health` → `{healthy,version}`.
- Session: `POST /session?directory=...` body `{title}`.
- Prompt: `POST /session/{id}/prompt_async` body
  `{parts:[{type:"text",text}], model?:{providerID,modelID}}` → 204.
- Abort: `POST /session/{id}/abort`.
- Permission: `POST /session/{id}/permissions/{pid}`
  `{response:once|always|reject}`; newer 1.x may use
  `POST /permission/{pid}/reply` `{reply}`.
- Events: `GET /global/event` envelope
  `{directory,payload:{id,type,properties}}`: `session.next.text.delta`,
  `session.next.text.ended`, `session.next.tool.*`, `permission.asked`,
  `permission.v2.asked`, `session.idle`, `session.status`, `session.error`.
- Providers: `GET /config/providers`; auth: `PUT /auth/{provider}` body
  `{type:"api",key}`.
- Forms are 2.x-only: `ReplyForm` returns `ErrFormUnsupported`; service cancels
  instead of blocking.
- MCP: project-level `workspace/opencode.json` registers the local
  `workbench mcp-serve` server under `mcp.servers.workbench`, with
  `WORKBENCH_MCP_TOKEN` passed through the shared environment file. Restart
  `opencode serve` after changing that config.

If the OpenCode shape changes, update `normalize.go`, `client.go`, adapter tests
and this contract together. Never retry prompt 4xx; surface the error. Never
expose port 4096—Basic Auth is still a local trust boundary.

## Claude Code adapter contract

`internal/agent/claudecode` drives the `claude` CLI (verified with v2.1.334 and
v2.1.346). Requirements: `claude` on `PATH` or `CLAUDE_BIN`; authenticated via
`claude auth login` or `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN` (optional
`ANTHROPIC_BASE_URL`). Child inherits workbench env, so `.env` values reach it.

- Health: `claude --version` → trimmed stdout (e.g. `2.1.334 (Claude Code)`).
- Create session: local UUID (`google/uuid`); Claude has no create-without-prompt.
- Prompt: `claude --print --input-format stream-json --output-format
  stream-json --verbose --include-partial-messages
  --permission-prompt-tool=stdio [--model M] [--permission-mode P]
  [--allowedTools a,b] [--disallowedTools c,d] [--mcp-config JSON]`. The task
  is one stream-json
  user line on stdin (`{"type":"user","message":{"role":"user","content":
  [{"type":"text","text":...}]},"parent_tool_use_id":null}`); stdin stays open
  for `control_response` frames and additional steered user frames (each with
  a `uuid`). It closes only when a `result` reports no pending steers and
  `queued_turn_count == 0`; otherwise the same process reads the next turn's
  events. `cmd.Dir = Session.Directory`. First turn
  `--session-id <uuid>`; when transcript exists
  (`<CLAUDE_CONFIG_DIR or ~/.claude>/projects/*/<uuid>.jsonl`) use
  `--resume <uuid>`. Never pass both. `/compact` still uses text stdin without
  `--input-format`.
- stream-json:
  - `system/init` (`session_id`, `model`, `claude_code_version`) supplies default
    model.
  - `stream_event` wraps API SSE: `message_start` (message ID/model and
    prompt-side usage), `content_block_start` (`text` or `tool_use` with
    `id`/`name`), `content_block_delta` (`text_delta` streams; `thinking_delta`
    / `signature_delta` ignored), `content_block_stop`, `message_delta` (final
    per-call `usage`, including output tokens). `message_delta` emits
    `EventStepUsage` with that call's tokens; missing input/cache counters merge
    from `message_start`.
  - `assistant` (`message.id`, `message.content[]`) carries complete blocks:
    `text` is fallback when no partial streamed; `tool_use` carries complete
    `input`. Its `message.usage` is only a fallback for context stats when no
    `message_delta` usage arrived.
  - `user` (`msg.content[]` `tool_result`: `tool_use_id`, `content`, `is_error`)
    → `EventToolSuccess` / `EventToolFailed`; `content` is string or text blocks.
  - `result` (`subtype`, `is_error`, `result`, `total_cost_usd`, `usage`,
    `modelUsage`, `queued_turn_count`, `user_message_uuids`) emits
    `EventUsage` (cumulative `modelUsage` tokens and `total_cost_usd`),
    `EventStepUsage` (latest per-call usage plus `modelUsage` key as model ID
    and `contextWindow` as `ContextLimit`), then `EventIdle` or
    `EventRunError` only when no steered/queued turn remains. Matching
    `user_message_uuids` emit `EventSteerDelivered`; an intermediate result
    with pending steers or `queued_turn_count > 0` keeps stdin open and does
    not emit a terminal event. Never use `result.usage` for context: it
    sums every main-loop call in the turn (a 15-call turn reported 1.46M while
    the real context was ~109K). `result.usage` is only a fallback when no
    per-call usage was seen. `usage.output_tokens` includes thinking tokens, so
    `Reasoning` stays zero.
- Transcript usage: Claude appends `{"type":"cost-state","totalCostUSD":...,
  "modelUsage":{...}}` after each turn. `SessionInfo` returns live counter after
  a result, else last `cost-state` (baseline after restart).
- Cost pricing: `modelUsage[].costBasis` is `unknown` for unrecognized model IDs
  (DeepSeek behind the Anthropic-compatible gateway), so `costUSD` /
  `total_cost_usd` is priced at the default model rate (for example
  $5/$25/$0.5 per Mtok on 2.1.334) and can be tens of times the real bill.
  `CLAUDE_MODEL_PRICING` (JSON map of model ID to USD/Mtok `input`, `output`,
  `cacheRead`, `cacheWrite`) sets `parser.costFunc` to recompute cost from
  `modelUsage` counters; transcript baselines and compaction use the same
  pricing. Configured models override; unpriced models keep their `costUSD`;
  without any configured price the kernel total is used.
- Interactive control protocol: `--permission-prompt-tool=stdio` makes the
  CLI emit `control_request` lines (`request_id`, `request.subtype`) and expose
  interactive tools (`AskUserQuestion`, `EnterPlanMode`, `ExitPlanMode`). The
  client intercepts them before stream parsing:
  - `subtype:"can_use_tool"`, `tool_name:"AskUserQuestion"` → `agent.Form`
    (`ID=request_id`, `CallID=tool_use_id`, `Title` from the single question's
    header or `需要确认`, one field `q0..qN` per question; `multiSelect` maps
    to type `multiselect`, option values/labels are the option labels,
    descriptions join into field `Description`). Emits `EventQuestion`;
    `ReplyForm` sends `control_response` success with
    `{behavior:"allow", updatedInput:{...input, answers:{question: value}}}`.
    Multi-select answers join labels with `", "`; unanswered fields become
    `"[No preference]"`. `CancelForm` sends `behavior:"deny"` with a continue
    message. `PendingForms` returns unanswered forms of the live process
    (empty after restart; CLI processes do not survive).
  - Other tools → `agent.Permission` (`ID=request_id`, `CallID=tool_use_id`,
    `Tool=tool_name`, `Summary` is the raw input JSON). Emits
    `EventPermission`; `ResolvePermission` sends `behavior:"deny"` for
    reject, or `behavior:"allow"` echoing `updatedInput` for once; `always`
    adds `updatedPermissions` from `permission_suggestions` (fallback: session
    `addRules` for the tool). Missing request/session returns wrapped
    `ErrNotFound`; `CancelForm`/missing cancel is a no-op.
  - `control_cancel_request` drops the pending entry; unsupported
    `control_request` subtypes get an error `control_response`. Echoed
    `control_response` lines on stdout are ignored by the parser.
  - Timeouts/aborts and process exit drop the process with its pending
    controls; `Abort`/shutdown still kills the process group.
- Context/auto-compact: the child inherits `CLAUDE_CODE_MAX_CONTEXT_TOKENS`
  (window assumed for unknown models) and `CLAUDE_CODE_AUTO_COMPACT_WINDOW`
  (when Claude Code auto-compacts; at least 100k tokens; unset means the model
  max, which is too late for long sessions). Workbench does not trigger
  auto-compaction itself; only `/compact` uses the separate headless process.
- Compact: launches the same CLI asynchronously with `--resume <uuid>` and
  `/compact` on stdin, in the session's workdir (remembered in memory or read
  from the transcript's `cwd` after restart). Stream signals: `system/status`
  `status:"compacting"`, then `compact_result:"success"|"failed"` with optional
  `compact_error`, `system/compact_boundary` on success, and a final `result`.
  A too-short session returns `result.subtype:"success"` with explanatory text
  and no `compact_boundary`, so `compactFailure` treats status/boundary as
  authoritative and reports only `EventCompactionStarted`, then
  `EventCompactionEnded` or `EventCompactionFailed`, `EventUsage` (cumulative
  cost from `total_cost_usd`), and `EventIdle` with
  `Status:"execution.succeeded"` to release the service's compaction gate.
  `result.usage` is zero for compaction; cumulative tokens come from
  `modelUsage`. An aborted process emits no terminal compaction events.
- Abort/shutdown kills the process group (`Setpgid` + `kill -pgid` on Unix;
  plain kill elsewhere) and waits. Terminal event is held until stdout EOF,
  `cmd.Wait` and running-prompt removal, so an immediate next prompt isn't
  rejected as "already running".
- Models: `ListProviders` starts a short-lived CLI process, sends an
  `initialize` control request, maps `models[].resolvedModel`/`displayName`
  (deduped, cached once per client), and merges the configured `--model` and
  observed per-session models with their context windows. Discovery failure
  falls back to configured/observed models.
- Unsupported: `Messages` (empty; transcript resync is unused). Permissions
  follow `CLAUDE_PERMISSION_MODE` (default `acceptEdits`; `bypassPermissions`
  is opt-in and warns at startup; `manual`/`default` prompts through
  `can_use_tool`; `acceptEdits`/`auto` prompt only for what they cannot
  approve), plus `CLAUDE_ALLOWED_TOOLS` / `CLAUDE_DISALLOWED_TOOLS`.
- No persistent stream: never emits `EventConnected`; `Stream` closes after
  `ctx` ends and prompt goroutines finish.

## Behavioral invariants

### Runs, streaming and persistence

- One active turn per `(platform,user,chat,thread)`. Busy user messages enter
  an in-memory FIFO `promptQueue` (cap 20) as prepared `promptJob`s: inbound
  files are downloaded and the prompt text is built before enqueueing, and the
  job clears `InboundFile` callbacks. Each queued job starts its own run and
  card when the previous run finishes. The queue is not persisted and clears
  on restart. Commands never queue.
- `/steer <内容>` injects into the active run through `agent.Steerer` without
  creating a new run. Unsupported, no-active-turn, or failed steers fall back
  to the front of the queue with a reply; an idle session treats `/steer` as a
  normal prompt. Terminal events during `steerInFlight`/`steerAwaiting` are
  held in `deferredTerminal`; `EventSteerDelivered` or other activity clears
  the deferred state, while a `steerGrace` timer (10s) finishes it if the
  kernel never confirms. `/stop` abort confirmation overrides pending steers;
  late steer results after abort are discarded and reported as not inserted.
- `/queue` lists queued summaries and `/queue clear` clears the queue without
  stopping the active run. `/stop` clears the queue only after the kernel
  confirms the abort; an unconfirmed abort preserves the run and queue. With no
  active run, `/stop` clears the queue. `/new` `/clear` `/compact` `/cwd` are
  rejected while a run, startup, compaction, or queue is active. `/status`
  includes the queue length.
- `run.text` is rebuilt from `textSegment`s keyed by assistant message and block
  (`Event.TextID`: OpenCode 2.x `ordinal`, 1.x `textID`/`partID`).
  `session.text.ended` replaces only that block; `run.text = ev.Text` loses
  earlier blocks. `resync` concatenates all assistant messages after the latest
  user message.
- `run.final` is the single finish guard: `finishRun` clears `sess.run`, closes
  `run.done`, writes `runs.status`, and sends exactly one final update.
  `flushRun` and `finishRun` share `run.flushMu`, serializing final updates after
  in-flight stream updates. If the final edit/update fails (rate limit, deleted
  message, oversized card), the service falls back to a new message (and a
  compact status notice if needed) so the terminal state still reaches the
  chat. `/stop` keeps the run active and reports the error when the kernel does
  not confirm the abort; only a confirmed abort finishes as stopped.
- `/compact` only while idle; `/new` and `/cwd` rejected while compaction is
  pending. Compaction's `session.execution.succeeded` is consumed for the
  compaction execution, not a later user turn; `handlePrompt` waits for the
  resulting idle. Result is reported as a new message. A lost terminal event
  clears the gate after a short grace following the result event or a hard
  timeout. `/clear` aliases `/new`.
- Sessions are unique on `(platform,user_id,chat_id,thread_id)`; `thread_id` is
  `''` not NULL. Telegram forum topics set `ThreadID` from `message_thread_id`
  and reply in the same topic; a chat/topic is one task.
- Cross-task scheduling: `task_metadata` (one row per session) stores `title`
  (the latest accepted prompt's one-line summary, 60 runes) and `archived_at`
  (hides a task without deleting it); `sessions` keeps its original schema so
  existing databases open without alteration. `task_id` is the decimal `sessions.id` and survives `/clear`
  (kernel reset). `list_tasks` returns only active tasks or tasks active within
  24h by default; filters `state=active|all`, `query` (title substring),
  `limit` (default 20, max 50), `include_archived`, `include_self`; order is
  waiting approval/form > error/timeout > stalled > running > silent;
  `stalled` is a running task with no activity for 15 minutes. Every summary
  carries `is_self`; the calling task is excluded unless `include_self=true`
  (identified by `WORKBENCH_TASK_ID` injected into the MCP subprocess and sent
  as `X-Workbench-Task-ID`). `last_activity_at` is in-memory only (nil
  after restart); `waiting_approval` includes pending approvals and forms.
  `unreachable` is an in-memory set populated by failed `send_to_task` chat
  sends; unreachable/archived tasks are hidden from default lists and rejected
  by `send_to_task`. No tool response may contain assistant prose; `task_detail`
  exposes at most the last 3 tool calls (name + one-line input + status) and the
  latest tool output tail (300 runes); all task tool JSON is capped at 4 KB.
- `send_to_task` reuses `startPrompt` with `promptFromAgent`: busy tasks enqueue
  through the existing FIFO (cap 20), never steer; sending to the calling task
  itself is rejected (`ErrTaskSelf`); queue-full (`409 queue_full`),
  compacting (`503 compacting`), archived, and unreachable tasks return errors.
  AI-originated progress/queue/final messages carry `【AI 转达】`. `stop_task`
  reuses `stopSessionResult`; an unconfirmed kernel abort is
  `ErrTaskStopUnconfirmed` and leaves run/queue intact. `archive_task` rejects
  active/starting/preparing/compacting/queued tasks and is idempotent.
- MCP tools are `list_tasks`, `task_detail`, `send_to_task`, `stop_task`,
  `archive_task` over `workbench mcp-serve` (stdio JSON-RPC only; no database or
  config load; logs on stderr). Control endpoints require
  `Authorization: Bearer <WORKBENCH_MCP_TOKEN>`; token values never appear in
  logs/config files. Claude Code receives `--mcp-config` generated per kernel
  launch from `ClaudeMCPConfig` with `WORKBENCH_TASK_ID` in its env, so
  `mcp-serve` forwards the caller task ID as `X-Workbench-Task-ID`; `agent.Session`
  carries `TaskID`. OpenCode uses the `mcp.servers.workbench` entry in
  `workspace/opencode.json` with `{env:WORKBENCH_MCP_TOKEN}`. Normal tests never
  require network, real kernels, or bot tokens.
- `store.Prune` deletes runs/approvals/processed_events older than
  `WORKBENCH_RETENTION_DAYS` (default 30, `0` disables), then runs
  `PRAGMA wal_checkpoint(TRUNCATE)`. `main` prunes at startup and hourly.
  Startup `ResetRunningRuns` also marks any `pending` approval rows `expired`
  with `resolved_at`, because pending approvals only exist in the dead process.
- A CLI adapter must release its running-session entry before emitting terminal
  `EventIdle`/`EventRunError`; terminal events wait for stdout EOF, `cmd.Wait`,
  map removal, and usage/model metadata flush.
- Backend switch is detected per session (`syncBackend`), never at startup.
  Never pass one kernel's session ID to the other adapter; never abort another
  backend's stale sessions (`ResetRunningRuns` filters by backend).
- Inbound event IDs are deduped in `processed_events` (Telegram `update_id`,
  Feishu event header ID).
- Unauthorized users receive their own ID in a reply; an empty whitelist denies
  everyone. Never silently accept an unknown sender.
- Logs must not contain message bodies, tokens or API keys. Use structured
  `slog` fields (`run`, `session`, `platform`, `approval`). Telegram SDK errors
  embed the bot token in URLs: pass through `telegram.redactSecret`; never let
  the SDK logger print them.
- Telegram connects lazily and retries every 5 seconds; network/proxy failure
  must not prevent Feishu or HTTP API startup.

### Outbound layout, stats and interactions

- `Outbound` is structured: answer in `Text`, status in `Title`/`Tone`, activity
  in `Tools`/`ToolCount`, metadata in `Footer`, files in `Files`. Never
  concatenate into `Text`; each channel owns layout. `HasTextContent()` reports
  non-file content.
- `toolViews` keeps the latest six tools, total in `ToolCount`. Tool labels and
  argument summaries belong in `internal/render`.
- Title/footer (`internal/service/usage.go`): title
  `{icon} {model} · {contextPercent} · 会话 {sessionCost}`; running/done use the
  icon, error/timeout/aborted keep the status word. Footer
  `上下文 used/limit · 缓存 rate% · 本轮 cost` plus `用时` when final. Context and
  cache come from latest `session.step.ended` tokens (model from `SessionInfo`
  baseline; `message.updated` when emitted); session cost is cumulative
  `session.usage.updated`; run cost is total minus pre-prompt `SessionInfo`
  baseline. Omit unknown fields; `免费` only when actual cost is zero; below 1%
  shows `<1%`.
- Approvals: `pendingApproval.resolved` plus removal from `s.approvals` prevents
  double resolution. Approval IDs are short (Telegram callback data ≤64 bytes).
  A permission carrying `CallID` reuses the tool row already opened by
  `EventToolCalled` instead of appending a duplicate waiting row.
- Forms: `Outbound.Form` carries field/option/selection views; callbacks carry
  service-local form ID plus field/option indexes, never option values.
  `FormFieldView.Index` is the original kernel form index (Telegram may show one
  field at a time). A form with `Form.CallID` reuses that tool row (question
  row) and marks it by the same call ID; forms without it use `form:<local id>`.
  `pendingForm.resolved` plus removal from `s.forms` prevents double replies. Kinds: `string` with options, `multiselect`, `boolean`
  (Yes/No); multiselect honors `minItems`/`maxItems`; answers are array/bool/one
  option string. Feishu renders all fields on one card; Telegram asks
  multi-field forms one at a time (`SubmitLabel` `"下一题"` between fields,
  `"提交"` last), optional fields skippable. Single-field single-select submits
  on first choice; multiselect needs explicit Submit. Forms expire with
  `WORKBENCH_APPROVAL_TIMEOUT`, invalidate when run finishes, and cancel when
  unrenderable (text/number without options, conditional/hidden fields, too many
  fields/options, 1.x kernel). Fields with options render even if `custom: true`;
  free-text custom is not exposed. Legacy `question.asked` auto-cancels.
- Feishu callback updates: updates while handling `card.action.trigger` must be
  returned in `callback.Card`, not PATCHed before the response (client
  re-renders the original card and snaps PATCHed state back). `feishu.Bot.Update`
  captures them via context installed by `onCardAction`; PATCH is for updates
  outside callbacks. Applies to approval and form cards.
- Orphan kernel forms: cancelling a stale form may let a queued prompt create a
  new form after the run closed, blocking the session forever. `Start`
  interrupts kernel sessions of runs reset at startup; `handlePrompt` calls
  `PendingForms` before every prompt and, when forms exist, interrupts the stale
  turn and cancels each form first.

### Channel rendering

- Feishu Markdown must pass `adaptMarkdown`: `---` → `<hr>`, heading space
  after hashes, task items → ☑/☐, table blank-line padding, unclosed streaming
  fences closed for display. Images `![alt](url)` become links because Card 2.0
  rejects external image URLs as image keys and fails the whole card update.
  Code fences stay intact.
- Telegram output must pass `formatMarkdown`, escaping all model text and
  emitting only supported HTML; images become 🖼 links. Tables have no Telegram
  entity: `table.go` renders bold header plus bullet rows (two-column rows
  `key：value`; wider rows repeat each cell's header so wrapped lines keep column
  mapping); detect borderless tables from separator row. Never wrap tables in
  `<pre>`.
- Telegram measures text in UTF-16 units after entity parsing, limit 4096.
  `formatChunks` splits rendered HTML into balanced chunks, closing/reopening
  tags at boundaries. Final update edits primary message with first chunk and
  sends rest as follow-ups; non-final streaming shows title plus tail. Do not
  truncate only Markdown body: limit covers title, tools, approval, footer.
  API sends/edits retry HTTP 429 honoring `retry_after`; Feishu card JSON is
  capped at 28 KiB after marshaling by shrinking the markdown body while
  preserving title/tools/footer.

### Files

- Channels put attachments in `Inbound.Files` as lazy `InboundFile`; `Open` runs
  only after service authorization, so unknown senders never trigger downloads;
  `Open` is called at most once.
- Feishu reply events are text messages with only `parent_id`/`root_id`;
  `files.go` calls `Im.Message.Get` and extracts referenced
  file/image/audio/media (fallback `root_id`). Feishu "file + text" and
  multi-file messages arrive as `msg_type=post`: parse `content`/`content_v2`
  for text and top-level `files[]` (skip `is_folder`) plus `img`/`media` tags.
  Telegram reads `ReplyToMessage` alongside current attachment.
- Authorized uploads go to
  `<workdir>/.workbench/uploads/<date>/<uuid>/<sanitized name>` (files 0640,
  dirs 0750), max 10 inbound files, streaming cap `WORKBENCH_MAX_FILE_BYTES`
  (default 20 MiB). Prompt appends saved absolute paths plus `[[send_file:path]]`
  instruction; file-only prompt is `请查看我上传的文件。`. Never log file bodies
  or tokens.
- Outbound files use `Outbound.Files`. Resolve `[[send_file:path]]` only from
  final successful text, strip directives from display text, max 10 files/run,
  resolve relative paths against session workdir, reject symlink escapes outside
  workdir and empty/oversized files, report failures as warning message.
  Prompts include the current workdir with the send_file hint. After a
  path-resolution failure, the service starts one follow-up agent turn with the
  error, attempted path and workdir so the agent can correct the directive; the
  retry turn never retries again, and channel/upload errors are user-notified
  only. File-only outbounds skip text/card message.
- Feishu sends images via `im/v1/images` when ≤10 MiB (fallback file upload);
  others via `im/v1/files`. Telegram sends jpg/png/webp ≤10 MiB as photos
  (fallback document); others as documents.
- Never send the same file twice or block the event loop on uploads: delivery
  runs in a goroutine after the final update.

## Testing

- `internal/service/service_test.go` (fake agent/channel + real in-memory
  SQLite): streaming, multi-message/text-block accumulation, resync, finish,
  approvals, forms (selection/submit/timeout/invalidation, Telegram sequential),
  orphan form cleanup, whitelist denial, `/stop`/`/new`/`/clear`/`/compact`,
  structured `buildOutbound`, usage titles/footers and `/new` reset.
  `usage_test.go`: formatting, percentages, fallback titles, failure wording,
  free models. `files_test.go`: upload saving/sanitization, file-only defaults,
  declared/streamed limits, unauthorized download prevention, `[[send_file]]`,
  escape rejection, directive parsing, send_file failure retry. Also final-edit
  fallback delivery, scheduled failure chat notice, `/stop` unconfirmed abort.
  `queue_test.go`/`steer_test.go`: FIFO drain, single pump, queue cap, files
  saved at enqueue, error still drains, `/queue`, `/queue clear`, stop clears
  only after confirmed abort, commands rejected with queue, scheduler busy,
  steer injection, unsupported/no-active fallback, idle steer, idle-vs-steer
  race deferral, grace timeout, compacting rejection, and stop overriding an
  in-flight steer. `tasks_test.go`/`task_control_test.go`: task list filtering/
  ordering, stalled/approval/form state, task detail without assistant prose,
  4 KB budget, `send_to_task` queue reuse/provenance/unreachable, `stop_task`
  confirmation semantics, archive rules. `integration_test.go`: opt-in
  `OPENCODE_E2E=1` / `CLAUDE_E2E=1` real-model tests (two turns, resume, usage,
  Write tool).
- `internal/agent/opencode` (`httptest`): positive/legacy permission events,
  text/tool/idle, per-block text identity, usage/step/message.updated,
  compaction lifecycle, compact path and required `{}` body, steer
  `delivery:"steer"`, 1.x unsupported, and `session.inbox.delivered`
  normalization.
- `internal/agent/claudecode`: runs test binary as fake `claude`
  (`GO_FAKE_CLAUDE`/`TestMain`) for args, cwd/stream-json stdin, streaming,
  tools/results, errors, abort, crash stderr, already-running guard,
  permission control reasons (once/always/reject), AskUserQuestion form
  reply/cancel, model-list initialize discovery, multi-call context usage,
  configured model pricing, compaction success/failure/crash, steer frames
  absorbed or queued into the same run, and result queue metadata; stream-json,
  compact status and transcript/cost-state tests. No network/real Claude
  needed. Service tests cover tool-row reuse for approvals and CallID forms.
- `internal/config`: `WORKBENCH_AGENT`, Claude settings, permission
  normalization, `CLAUDE_MODEL_PRICING` parsing/validation, startup timeout
  fallback, `WORKBENCH_MCP_TOKEN`/`GenerateToken`, workspace OpenCode config.
  `internal/store`: pruning, backend-scoped `ResetRunningRuns`, title/archive/
  latest-run queries. `internal/render`: labels, icons, JSON argument summaries.
  `internal/scheduler`: cron parsing/timezone matching, task validation,
  shell/prompt execution, busy retry/skipped state, catch-up and state
  persistence.
- `internal/httpapi`: bearer auth, task list/detail/prompt/stop/archive
  endpoint status codes, config token. `internal/mcpserver`: JSON-RPC
  initialize/tools list/call, argument validation, 4 KB budget, stderr-only
  logging without message text, HTTP client auth/error mapping, Claude MCP
  config generation.
- `internal/channel/feishu`: cards, `adaptMarkdown`, approval/form layout and
  callbacks (including callback card response), file/image/post extraction,
  lazy resource download, quoted-file resolution, upload/send via `httptest`.
- `internal/channel/telegram`: callback data, keyboards, Markdown→HTML
  (headings/rules/fences/links/tables), UTF-16 chunking with balanced tags,
  streaming tail, token redaction, attachment extraction/captions (including
  `ReplyToMessage`), fake Bot API upload, message_thread_id inbound/outbound.
- Run `go test -race ./...` after concurrency changes. Normal tests must not
  need network, bot token, OpenCode or real Claude. If OpenCode endpoints/events
  change, update adapter code, tests and contract together; same for Claude Code
  stream-json.

## Skills

OpenCode 2.4.4 discovers skills from `~/.claude/skills`, `~/.agents/skills` and
workdir-relative `.claude/skills`, `.agents/skills`, `.opencode/skills`;
`<workdir>/skills` is not discovered. It indexes at startup, so restart after
changes. Claude Code reads `.claude/skills` and user-level `~/.claude/skills`, or
`$CLAUDE_CONFIG_DIR/skills` when `CLAUDE_CONFIG_DIR` is set.

- `workspace/AGENTS.md` points to
  `workspace/.claude/skills/inhabiting-persona/SKILL.md`. Triggers:
  `叫她出来` / `小鲸鱼` / `进角色` / `用她的口吻`; exit: `退下` / `出戏` /
  `先干活`. Ordinary engineering stays out of character.
- Persona card is `assets/persona-card.md` inside the skill, not `SKILL.md`;
  `SKILL.md` holds workflow, card and `references/` load on demand. Scripts under
  `scripts/` are stdlib-only Node `.mjs`: `persona.mjs` assembles prompts,
  `memory.mjs` owns JSONL memory, `selfcheck.mjs` gates proactive speech,
  `guard.mjs` tiers risky actions. State is in
  `~/.local/share/inhabiting-persona/` (`PERSONA_HOME` overrides); inside the
  container it is ephemeral unless mounted and the image has no Node, so scripts
  only run where `node` exists (`make run`); otherwise degrade to card plus
  `references/`.
- Persona must sound like a person, not a model: no disclosure of model,
  provider, kernel or platform; answer system questions only when asked. Keep
  rule in card/references, not channel code.
- `workspace/opencode.json` no longer injects persona via `instructions`; skill
  trigger activates it.
- `make skills-sync` dereferences and merges `$HOME/.claude/skills` and
  `$HOME/.agents/skills` into `./skills`; `docker-run`/compose mount it read-only
  at `/home/workbench/.claude/skills`. `skills/` is gitignored except
  `.gitkeep`; do not bake personal skills into the image. Project skills ride
  `./workspace`; keep project and global paths distinct.
- If a custom Claude Code wrapper sets `CLAUDE_CONFIG_DIR`, personal skills live
  at `$CLAUDE_CONFIG_DIR/skills`; point, mount or symlink that path to the same
  skills directory.
- Container entrypoint rewrites loopback proxy URLs (`127.0.0.1`, `localhost`)
  in `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY` to `host.docker.internal`;
  `compose.yaml`/`make docker-run` define the gateway. Never log proxy URLs;
  host proxy must accept Docker VM connections.

## Deployment notes

- `WORKBENCH_WORKDIR` resolves absolute at startup; `/cwd` changes it in SQLite
  and resets the kernel session.
- systemd assumes `/srv/workbench/workspace`, `/var/lib/workbench`,
  `/etc/workbench/env`. `workbench.service` does not require
  `opencode.service` (Claude Code is default); enable `opencode.service` only
  with `WORKBENCH_AGENT=opencode`. OpenCode service needs
  `OPENCODE_SERVER_PASSWORD`; workbench reads `OPENCODE_PASSWORD` or
  `OPENCODE_SERVER_PASSWORD`.
- Cross-task control needs `WORKBENCH_MCP_TOKEN` in the shared env file for
  OpenCode (`workspace/opencode.json` uses `{env:WORKBENCH_MCP_TOKEN}`); restart
  both workbench and opencode after rotating it. Claude Code gets its
  `--mcp-config` generated at startup, so an unset token still works for Claude
  with an ephemeral per-process token. `workbench mcp-serve` must keep stdout
  clean for JSON-RPC (logs on stderr).
- Feishu card updates require interactive card messages; every reply is Card
  2.0 so `PATCH` works.
- Feishu permissions: receiving events needs `im:message.p2p_msg` (single) or
  `im:message.group_at_msg` (group @); resource download needs `im:message`,
  `im:message:readonly` or `im:message.history:readonly`; reading quoted messages
  in groups needs `im:message.group_msg`; outbound upload needs `im:resource` or
  `im:resource:upload`. Republish app after changing scopes. Group messages
  without @ are dropped when `FEISHU_REQUIRE_MENTION=true`; quote the file and
  @ the bot.
- Feishu long connection and Telegram polling need outbound access only; a
  mainland server may not reach `api.telegram.org`.
- Pinned OpenCode is `v2.4.4`; `scripts/fetch-opencode.sh` verifies
  `SHA256SUMS`. Never use unverified downloads.
- Claude Code backend needs `claude` and auth for the workbench user; no
  `opencode.service`. Default `acceptEdits` prompts for non-edit tools;
  `bypassPermissions` is opt-in and warns at startup.
- Stock image ships only OpenCode: set `WORKBENCH_AGENT=opencode` unchanged, or
  provide `claude`/credentials via custom image/mount. `entrypoint.sh` skips
  `opencode serve` (and no longer requires `OPENCODE_SERVER_PASSWORD`) when
  backend is `claudecode`. Dockerfile pre-creates workbench-owned
  `/home/workbench/.claude`.
- Docker runtime: `entrypoint.sh` starts `opencode serve` on loopback only for
  OpenCode, runs `workbench` in foreground, forwards TERM. Defaults:
  `WORKBENCH_LISTEN=0.0.0.0:8090`, `WORKBENCH_WORKDIR=/workspace`,
  `WORKBENCH_DB=/data/workbench.db`. Non-root `workbench` (UID 1000); bind
  mounts writable by that UID. Never publish 8090 beyond host loopback.
- Docker build: Go cross-compiles on `$BUILDPLATFORM`; OpenCode uses
  `docker/opencode/<version>/<arch>/opencode` when present, else downloads
  matching `$TARGETARCH`, so no QEMU for Go. `make opencode-linux` populates the
  gitignored cache (can be scp'd). Dockerfile/make/compose default
  `DEBIAN_MIRROR=mirrors.tencent.com`, `GOPROXY=https://goproxy.cn,direct`;
  override for other networks. Apt uses BuildKit cache mounts. Image uses MIT
  license in `third_party/opencode/LICENSE`. CI builds from clean checkout
  (cache absent); release pushes `linux/amd64` and `linux/arm64` to GHCR.
