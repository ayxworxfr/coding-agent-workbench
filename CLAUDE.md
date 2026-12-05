# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

`workbench` is a Go control plane for a remote coding agent. Feishu (WebSocket
long connection) and Telegram (long polling) are the only inbound channels.
OpenCode `serve` is the execution kernel; it is a separate process that listens
on `127.0.0.1:4096` and owns tools, permissions and model calls. The Go process
never executes model-generated commands itself.

The old Python + Open WebUI + Open Terminal implementation is archived on
`archive/python-v1` and tagged `python-v1.0.0`. Do not resurrect it.

`docs/远程编码工作台 方案设计.md` is the product/architecture spec; this file is
the implementation-oriented companion.

## Commands

```bash
make test                 # all unit tests
make test-race            # race detector (required before merging concurrency changes)
make lint                 # gofmt check + go vet
make build                # bin/workbench, CGO_ENABLED=0
make run                  # go run ./cmd/workbench (auto-loads .env)
make opencode             # download/verify pinned OpenCode for the current platform
make opencode-linux       # cache the Linux OpenCode release used by docker builds
make opencode-serve       # run ./bin/opencode with OPENCODE_SERVER_PASSWORD from .env
make skills-sync          # merge ~/.claude/skills and ~/.agents/skills into ./skills
make docker               # build the workbench + OpenCode container image
make docker-run           # run that image with .env and workspace/
scripts/fetch-opencode.sh [asset] [outdir]  # explicit asset, used by release CI
```

VS Code: `.vscode/launch.json` has a debug config that loads `.env`, a
current-package test config, and an opt-in `TestOpenCodeEndToEnd` config.
`.vscode/tasks.json` mirrors `build`, `test`, `test-race`, `lint`, `run`,
`opencode: fetch` and `opencode: serve`. `.vscode/settings.json` defaults the
Go test command to `-race` and excludes generated directories.

CI is `.github/workflows/ci.yml` (gofmt, vet, test -race, build, image build).
Release is `.github/workflows/release.yml` on `v*` tags; it builds the
workbench matrix, downloads the matching OpenCode asset, verifies SHA256,
packages both binaries plus README/env/systemd/license, publishes via
`gh release create`, and pushes multi-arch images to GHCR.

## Architecture

```mermaid
flowchart LR
    F["Feishu channel"] --> S["service"]
    T["Telegram channel"] --> S
    S --> A["opencode agent adapter"]
    A --> K["opencode serve"]
    S --> DB[("SQLite")]
    S --> H["httpapi"]
```

- `cmd/workbench/main.go` — config, logging, store, agent client, channel
  construction, HTTP server, signal handling.
- `internal/domain` — transport-neutral `Inbound`, structured `Outbound`
  (`Title`/`Tone`/`Text`/`Tools`/`Footer`/`Approval`/`Form`), `Channel`,
  `Handler`.
  Channels depend on this, not on each other.
- `internal/render` — shared tool labels, status icons, tool-argument summaries
  and Markdown scan primitives used by both channels.
- `internal/channel/feishu` — official `larksuite/oapi-sdk-go/v3`; long
  connection dispatcher (`OnP2MessageReceiveV1`, `OnP2CardActionTrigger`); Card
  2.0 header/tone, sectioned body, `hr` separators and `PATCH` updates.
  `markdown.go` adapts model output for Feishu's renderer.
- `internal/channel/telegram` — `go-telegram-bot-api/v5`; lazy connection with
  retry, long polling, Markdown→Telegram-HTML conversion (`format.go`), inline
  approval keyboards, `editMessageText`. SDK logs and errors are redacted.
- `internal/service` — session mapping, one active run per session, event
  normalization, throttled stream updates, approval and form lifecycles, `/new`, `/stop`,
  `/status`, `/cwd`, `/help`; `buildOutbound` fills the structured sections.
- `internal/agent/opencode` — HTTP/SSE adapter. `normalize.go` folds
  `message.part.*`, `session.next.*`, `permission.asked` and
  `permission.v2.asked` into `agent.Event`.
- `internal/store` — pure-Go SQLite (`modernc.org/sqlite`), embedded schema.
- `internal/httpapi` — `/healthz`, `/readyz`, `/api/v1/sessions`,
  `/api/v1/providers`; spec in `api/openapi.yaml`.

## OpenCode contract

The pinned kernel is `v2.4.4`. The adapter probes the generation at startup
(`GET /api/info` first, then `GET /global/health`) and keeps a v1 fallback so a
1.x `serve` can still be used for development.

**OpenCode 2.x**

- Health: `GET /api/info` -> `{version,...}`.
- Create session: `POST /api/session` body
  `{title, location:{directory}, model:{id,providerID}}` -> `{data:{id,...}}`.
- Prompt: `POST /api/session/{id}/prompt` body `{text}` -> 200. The prompt
  starts execution; it is not `prompt_async`.
- Abort: `POST /api/session/{id}/interrupt`.
- Permission: `POST /api/session/{id}/permission/{requestID}/reply`
  body `{decision: once|always|reject}` -> 204.
- Form reply: `POST /api/session/{id}/form/{formID}/reply` body
  `{answer:{fieldKey: value}}` -> 204. `value` is a string for a string option
  field, an array of option values for a multiselect field, or a bool for a
  boolean field. List pending forms: `GET /api/session/{id}/form` ->
  `{data:[form,...]}`. Cancel: `DELETE /api/session/{id}/form/{formID}`.
- Session usage: `GET /api/session/{id}` -> `{data:{cost,tokens,model,...}}`.
  `cost` and `tokens` are cumulative for the kernel session; `model` is the
  session model. The service uses `cost` as the per-run baseline and `model`
  to resolve the title's model/context limit. 1.x kernels return
  `agent.ErrUsageUnsupported` and the run cost is omitted.
- Compact: `POST /api/session/{id}/compact` body `{}` (an empty body is a 400;
  the JSON object is required) -> `{data:{id,sessionID,type:"compaction",...}}`.
  The endpoint queues the summary and returns before it runs. Progress arrives
  as `session.compaction.started` (`reason`, `inputID`),
  `session.compaction.ended` (`text`, `tokens`, `cost`) and
  `session.compaction.failed` (`error`). Compaction is its own execution and
  ends with `session.execution.succeeded`; that event must not be mistaken for
  the end of a user turn. 1.x has no compaction; `Compact` returns
  `agent.ErrCompactUnsupported` and the service points at `/clear`.
- Events: `GET /api/event`, SSE. Each `data:` frame is
  `{id,type,data}`. Relevant types: `session.text.delta`,
  `session.text.ended` (carries `assistantMessageID`, `ordinal`, `text`; a
  single assistant message can contain several text blocks and `ordinal`
  identifies the block), `session.tool.input.started` (carries `name`),
  `session.tool.called` (carries `input`), `session.tool.success`,
  `session.tool.failed`, `permission.asked`, `form.created` (carries
  `form` with `id`, `title`, `fields`, and `options`), `session.execution.started`,
  `session.execution.succeeded|failed|interrupted`, `session.usage.updated`
  (carries cumulative `cost` and `tokens`), `session.step.ended|failed`
  (carries the step's `cost` and `tokens`; in 2.4.4 this is the reliable
  per-step usage source), and `message.updated` (when emitted, completed
  assistant messages carry `info.cost`, `info.tokens` and
  `info.model{providerID,id}`).
- Models: `GET /api/model` ->
  `{data:[{modelID,providerID,name,limit:{context,output},cost:[{input,output,cache}],...}]}`.
  `limit.context` powers the context percentage and `cost` marks free models.
- Credentials: `POST /api/credential` body
  `{integrationID,label,value:{type:"key",key},activate:true}`. Existing active
  credentials are left alone.
- `server.connected` is dropped; `streamOnce` emits one synthetic
  `agent.EventConnected` per handshake.

**OpenCode 1.x**

- Health: `GET /global/health` -> `{healthy,version}`.
- Create session: `POST /session?directory=...` body `{title}`.
- Prompt: `POST /session/{id}/prompt_async` body
  `{parts:[{type:"text",text}], model?:{providerID,modelID}}` -> 204.
- Abort: `POST /session/{id}/abort`.
- Permission: `POST /session/{id}/permissions/{pid}`
  `{response:once|always|reject}`; newer 1.x may use
  `POST /permission/{pid}/reply` `{reply}`.
- Events: `GET /global/event`, envelope `{directory,payload:{id,type,properties}}`.
  Relevant types: `session.next.text.delta`, `session.next.text.ended`,
  `session.next.tool.*`, `permission.asked`, `permission.v2.asked`,
  `session.idle`, `session.status`, `session.error`.
- Providers: `GET /config/providers`; auth: `PUT /auth/{provider}`
  body `{type:"api",key}`.
- Form replies are 2.x-only; `ReplyForm` returns `agent.ErrFormUnsupported`
  on 1.x, and the service cancels the form instead of blocking the kernel.

If the OpenCode shape changes, update `normalize.go`, `client.go`, the adapter
tests, and this contract together. Do not add retries for prompt 4xx; surface
the error to the user. Never expose port 4096 publicly. The kernel has its own
Basic Auth, but it is still a local trust boundary.

## Behavioral invariants

- `Outbound` is structured on purpose. Keep the assistant answer in `Text`, the
  status in `Title`/`Tone`, tool activity in `Tools`/`ToolCount`, and auxiliary
  metadata in `Footer`. Do not concatenate these into `Text`; each channel owns
  its layout.
- `toolViews` keeps only the most recent six tools and reports the total in
  `ToolCount`. Tool labels and argument summaries belong in `internal/render`,
  not in a channel.
- Run title/footer stats are part of `Outbound.Title`/`Footer`, built by
  `internal/service/usage.go`. The title is
  `{icon} {model} · {contextPercent} · 会话 {sessionCost}`; running and done
  rely on the icon, while error/timeout/aborted keep their status word. The
  footer is `上下文 used/limit · 缓存 rate% · 本轮 cost`, plus `用时` when
  final. Context and cache come from the latest `session.step.ended` tokens
  (the model comes from the `SessionInfo` baseline; `message.updated` is used
  when the kernel emits it); session cost is the cumulative
  `session.usage.updated` value; run cost is that total minus the baseline
  captured via `SessionInfo` before each prompt. Omit unknown fields instead
  of printing placeholders. Free models show `免费` only when the actual cost
  is zero. Context percent uses the latest step's `Total()` over the
  model's `limit.context`; below 1% it shows `<1%`.
- Feishu Markdown must pass through `adaptMarkdown`: `---` becomes `<hr>`,
  headings get a space after the hashes, task items become ☑/☐, tables get
  blank-line padding, and an unclosed streaming fence is closed for display.
  Markdown images `![alt](url)` become links because Card 2.0 treats the URL as
  an image key and rejects external image URLs, failing the whole card update.
  Code fences are left intact. Telegram output must pass through
  `formatMarkdown`, which escapes all model text and emits only supported HTML;
  images become 🖼 links.
  Telegram has no table entity: `table.go` renders tables as a bold header plus
  bullet rows (two-column rows as `key：value`; wider rows repeat each cell's
  header label so a wrapped line keeps the column mapping). Tables without
  outer pipes are detected from their separator row. Do not wrap tables in
  `<pre>`, which makes the table look like a code block.
- Telegram measures message text in UTF-16 code units after entity parsing and
  rejects anything over 4096. `formatChunks` splits the rendered HTML into
  balanced chunks, closing open tags at the boundary and reopening them in the
  next chunk. The final run update edits the primary message with the first
  chunk and sends the rest as follow-ups; a non-final streaming update shows
  the title plus the tail instead, so long output keeps moving. Do not
  truncate only the Markdown body: the limit covers title, tools, approval and
  footer together.
- `run.text` is rebuilt from `textSegment`s keyed by assistant message and text
  block (`agent.Event.TextID`: OpenCode 2.x `ordinal`, 1.x `textID`/`partID`).
  `session.text.ended` carries the text of one block, not of the whole run, so
  it must replace only that segment; `run.text = ev.Text` loses every earlier
  block. `resync` concatenates all assistant messages after the latest user
  message instead of keeping only the last one.
- One active turn per `(platform,user,chat,thread)`. `handlePrompt` rejects a
  second prompt while `sess.run != nil`.
- `/compact` is accepted only while the session is idle, and `/new` / `/cwd`
  are rejected while a compaction is pending. The kernel runs compaction as
  its own execution, so the compaction execution's `session.execution.succeeded`
  is consumed instead of finishing a later user turn, and `handlePrompt` waits
  until that idle arrives. The result is reported as a new message. A lost
  terminal event must not block prompts forever: the gate clears after a short
  grace following the result event, or after a hard timeout from the request.
  `/clear` is an alias for `/new`.
- Session rows are unique on `(platform,user_id,chat_id,thread_id)`;
  `thread_id` is stored as `''` not NULL. Telegram topics are not wired yet.
- `run.final` is the single finish guard. `finishRun` clears `sess.run`, closes
  `run.done`, writes `runs.status`, and sends exactly one final update.
- `flushRun` and `finishRun` share `run.flushMu`; final updates therefore
  serialize after any in-flight stream update.
- `pendingApproval.resolved` plus removal from `s.approvals` prevents double
  resolution. Approval IDs are short because Telegram callback data is capped at
  64 bytes.
- Forms are structured too: `Outbound.Form` carries field/option/selection
  views; callbacks carry the service-local form ID plus field/option indexes,
  never option values. `FormFieldView.Index` is the field's index in the full
  kernel form; channels must put that value in callback data because Telegram
  may display only one field at a time. `pendingForm.resolved` plus removal
  from `s.forms` prevents double replies. Supported field kinds are `string`
  with options, `multiselect` with options, and `boolean` (rendered as Yes/No).
  Multiselect toggles options and honors `minItems`/`maxItems`; its answer is
  an array of option values, a boolean field's answer is a bool, and a string
  field's answer is one option value. Feishu renders every field on one card;
  Telegram asks multi-field forms one field at a time, using `SubmitLabel`
  "下一题" between fields and "提交" on the last one, and lets an optional
  field be skipped. A single-field single-select form submits on the first
  choice; a multiselect form always needs an explicit Submit. Forms expire
  with `WORKBENCH_APPROVAL_TIMEOUT`, are invalidated when the run finishes,
  and are cancelled when they cannot be rendered (text/number fields without
  options, conditional/hidden fields, too many fields/options, or a 1.x
  kernel). Fields with options are rendered even when the kernel marks them
  `custom: true`; the free-text custom path is not exposed yet. Legacy
  `question.asked` events carry no structured fields and still take the
  auto-cancel path.
- Feishu card updates produced while handling a `card.action.trigger` must be
  returned in the callback response (`callback.Card`), not PATCHed before the
  response is sent. The Feishu client re-renders the original card when the
  callback response arrives, so an in-flight PATCH snaps the card back to its
  previous state. `feishu.Bot.Update` captures such updates through a context
  value installed by `onCardAction`; PATCH remains for updates outside a
  callback (timeout, run finished, stream updates). This applies to form and
  approval cards alike.
- Kernel turns can outlive their workbench run: canceling a stale form may
  let a queued prompt continue and create a new form after the run was already
  closed. That ownerless form blocks the whole session, and the next prompt
  sits at "processing" forever. `Start` interrupts the kernel sessions of
  runs reset at startup, and `handlePrompt` calls `PendingForms` before every
  prompt; when forms exist it interrupts the stale turn and cancels each one
  before prompting.
- Unauthorized users get their own ID in a reply; an empty whitelist denies
  everyone. Never silently accept an unknown sender.
- Inbound event IDs are deduped in `processed_events`; Telegram uses
  `update_id`, Feishu uses the event header ID.
- Logs must not include message bodies, tokens or API keys. Use structured
  `slog` fields (`run`, `session`, `platform`, `approval`). Telegram SDK errors
  embed the bot token in request URLs; always pass them through
  `telegram.redactSecret` and never let the SDK's default logger print them.
- Telegram's channel connects lazily and retries every 5 seconds. A network or
  proxy failure must never prevent Feishu or the HTTP API from starting.

## Testing

- `internal/service/service_test.go` uses a fake agent/channel and a real
  in-memory SQLite store; it covers prompt streaming, multi-message and
  multi-text-block accumulation, resync, finish, approval resolve,
  form selection/submit/timeout/invalidation, Telegram's one-field-at-a-time
  sequence, clearing orphan kernel forms on start and before a prompt,
  whitelist denial, `/stop`, `/new`, `/clear`, `/compact` (busy, unsupported,
  empty-history and prompt-gating paths), structured `buildOutbound` sections,
  and usage-driven titles/footers including the `/new` reset.
- `internal/service/usage_test.go` covers token/cost formatting, context and
  cache percentages, fallback titles, failure wording and free models.
- `internal/agent/opencode` tests use `httptest`; `normalize_test.go` covers both
  permission generations and text/tool/idle events, and `normalize_v2_test.go`
  covers per-block text identity, `session.usage.updated`,
  `session.step.ended`, completed `message.updated` cost/tokens/model, and the
  `session.compaction.*` lifecycle. `client_v2_test.go` covers the compact
  request path and required `{}` body.
- `internal/agent` tests cover `TokenUsage.Total`/`CacheRate`.
- `internal/render` tests cover labels, icons and JSON tool-argument summaries.
- `internal/channel/feishu` tests assert card header/sections and
  `adaptMarkdown`; `card_test.go` covers approval buttons, form option rows,
  selected state, submit visibility, and tool layout; `feishu_test.go` covers
  form callback parsing and returning the updated card in the callback
  response.
- `internal/channel/telegram` tests cover approval and form callback data, the
  two-row approval keyboard, form keyboards and submit labels, Markdown→HTML
  conversion (headings, rules, fences, links, tables including headerless and
  no-outer-pipe forms), UTF-16 message chunking with balanced tags across code
  fences, the streaming tail, and token redaction.
- Run `go test -race ./...` before finishing concurrency changes. The test suite
  must not require network, a bot token or a running OpenCode.
- If the OpenCode event/endpoint shape changes, update `normalize.go`,
  `client.go`, the adapter tests, and this contract together.

## Skills

OpenCode 2.4.4 discovers skills from `~/.claude/skills`, `~/.agents/skills`
and, relative to the workdir, `.claude/skills`, `.agents/skills` and
`.opencode/skills`. `<workdir>/skills` is not discovered. The kernel builds the
index at startup, so restart it after changing skills.

- `workspace/AGENTS.md` is the project instruction file. It points the agent at
  the `inhabiting-persona` skill at
  `workspace/.claude/skills/inhabiting-persona/SKILL.md`. The persona is
  explicitly triggered (`叫她出来` / `小鲸鱼` / `进角色` / `用她的口吻`) and
  exits on `退下` / `出戏` / `先干活`; ordinary engineering prompts stay out
  of character.
- The persona card is `assets/persona-card.md` inside the skill, not
  `SKILL.md`. The main skill is the workflow (trigger/exit, three iron rules,
  per-turn script flow); the card and `references/` are loaded on demand.
  Editing the card changes the persona without touching the workflow.
- The skill's scripts under `scripts/` are Node.js (`.mjs`, stdlib only).
  `persona.mjs` assembles system/user, `memory.mjs` owns the JSONL memory,
  `selfcheck.mjs` gates proactive speech and `guard.mjs` tiers risky actions.
  Memory/state live outside the repo at `~/.local/share/inhabiting-persona/`
  (`PERSONA_HOME` overrides); inside the container that path is not on a
  volume, so it is ephemeral unless mounted. The runtime image has no Node.js,
  so the script flow only works where `node` is available (`make run` on the
  host); the skill still degrades to the persona card plus `references/`
  otherwise.
- The persona must sound like a person, not a model: it does not disclose the
  underlying model, provider, kernel or platform, and only answers about the
  system itself when the user asks. Keep that rule in the card and
  `references/`, not in channel code.
- `workspace/opencode.json` no longer injects a persona file via `instructions`;
  the persona is activated by the skill's trigger instead of being global
  prompt text.
- `make skills-sync` merges `$HOME/.claude/skills` and `$HOME/.agents/skills`
  into `./skills`, dereferencing symlinks; `docker-run` and compose mount that
  directory read-only at `/home/workbench/.claude/skills`. `skills/` is
  gitignored except `.gitkeep`. Do not bake personal skills into the image.
- Project skills ride the existing `./workspace` mount and need no extra
  configuration. Keep the two paths distinct: project skills in
  `workspace/.claude/skills`, global skills in `./skills`.
- The container entrypoint rewrites loopback proxy URLs (`127.0.0.1`,
  `localhost`) in `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY` to
  `host.docker.internal` before starting the kernel and workbench. `compose.yaml`
  and `make docker-run` define the host gateway. Never log the proxy URL itself
  (it may contain credentials). The host proxy must accept connections from the
  Docker VM; a proxy bound only to the host loopback may still be unreachable.

## Deployment gotchas

- `WORKBENCH_WORKDIR` is resolved to an absolute path at startup. It is the
  directory the kernel works in; `/cwd` changes it in SQLite and resets the
  kernel session.
- systemd units assume `/srv/workbench/workspace`, `/var/lib/workbench`, and
  `/etc/workbench/env`. `opencode.service` needs `OPENCODE_SERVER_PASSWORD`;
  `workbench` reads `OPENCODE_PASSWORD` or `OPENCODE_SERVER_PASSWORD`.
- Feishu card updates require interactive card messages; the channel sends every
  reply as a Card 2.0 message so `PATCH` remains valid.
- Feishu long connection and Telegram polling need outbound access only. A
  mainland server may not reach `api.telegram.org`; verify before deploying the
  Telegram channel.
- The pinned OpenCode release is `v2.4.4`; `scripts/fetch-opencode.sh` verifies
  `SHA256SUMS`. Do not replace it with an unverified download.
- The Docker image runs both processes in one container: `docker/entrypoint.sh`
  starts `opencode serve` on loopback and `workbench` in the foreground, and
  forwards TERM to both. `WORKBENCH_LISTEN` defaults to `0.0.0.0:8090` inside
  the image, `WORKBENCH_WORKDIR` to `/workspace`, and `WORKBENCH_DB` to
  `/data/workbench.db`. The image runs as non-root `workbench` (UID 1000);
  bind-mounted workspaces must be writable by that UID. Do not publish 8090
  beyond the host loopback. The Dockerfile cross-compiles Go on
  `$BUILDPLATFORM` and uses `docker/opencode/<version>/<arch>/opencode` when
  present, otherwise it downloads the asset matching `$TARGETARCH`, so
  multi-arch builds do not need QEMU for the Go stage. `make opencode-linux`
  populates that cache; it is gitignored and can be scp'd to a machine with a
  slow GitHub connection. The Dockerfile, `make docker` and compose default
  `DEBIAN_MIRROR` to `mirrors.tencent.com` and `GOPROXY` to
  `https://goproxy.cn,direct`; override them for other networks. The apt
  steps use BuildKit cache mounts for the package lists and archives, so
  rebuilds do not re-download them.
  The image uses the MIT license vendored in `third_party/opencode/LICENSE`.
  CI builds the image from a clean checkout (cache absent, download path);
  release pushes `linux/amd64` and `linux/arm64` to GHCR.
