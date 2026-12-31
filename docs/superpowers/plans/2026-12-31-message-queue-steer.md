# 消息排队与 Steer Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 同一会话忙时支持 FIFO 消息排队，并支持 `/steer` 把补充消息注入当前执行中的 turn，OpenCode 和 Claude Code 两个后端都可用。

**Architecture:** Service 层新增内存 `promptQueue` 和预处理 `promptJob`，`starting`/`stopPending` 保证同一会话最多一个 run；Agent port 增加可选 `Steerer` 接口和 `EventSteerDelivered`，OpenCode 用原生 `delivery:"steer"`，Claude Code 在活动 stream-json 进程上续写 user frame 并利用 `queued_turn_count`/`user_message_uuids` 合并同一 run；service 用 `steerInFlight`/`steerAwaiting`/`deferredTerminal` 处理 idle 与 steer 的竞争，失败回退队首。

**Tech Stack:** Go, SQLite (不变), OpenCode v2.4.4 HTTP/SSE, Claude Code v2.1.346 stream-json CLI.

**Spec:** `docs/superpowers/specs/2026-12-31-message-queue-steer-design.md`

## Global Constraints

- 不改 SQLite 表结构；队列只在内存，重启清空。
- 不改调度器重试时窗（15 分钟 / 每 2 分钟）；调度器忙时返回 `ErrSessionBusy`，不进入用户队列。
- 命令不排队；`/new` `/clear` `/compact` `/cwd` 在 run、`starting` 或队列非空时继续拒绝。
- 队列上限 20 条；steer 等待确认 grace 默认 10 秒；普通测试不依赖网络、真实 Claude、OpenCode 或 bot token。
- 日志不输出消息正文、token、API key。
- 保持 `CLAUDE.md` 中所有既有不变量；保留无关工作区改动（如 `scripts/weather-notify.sh`），不要 stage/commit。
- 每个 commit 末尾附 `Co-Authored-By: Claude Code <noreply@anthropic.com>`。

## Review Focus

1. **run 刚结束与新消息/队列泵同时发生**：不能丢消息、不能双启动 run；顺序必须是当前 run → 队首 → 后续。测试：`TestBusyPromptsQueueAndRunFIFO`、`TestQueuePumpStartsOnlyOneRun`（Task 3）。
2. **steer 请求与内核 idle 竞争**：idle 到达时 steer 还在飞或等待交付，不能提前结束 run 或启动队列。测试：`TestSteerRaceWithIdleDefersFinish`、`TestSteerDeferredTerminalFinishesAfterGrace`（Task 5）。
3. **`/stop` abort 未被确认**：不能清队列、不能结束 run、不能启动下一条。测试：`TestStopAbortFailurePreservesQueueAndRun`（Task 4）。
4. **忙时带文件消息**：文件必须在入队时用有效入站上下文下载，失败立即提示而不是延迟失败。测试：`TestQueuedFilesSavedAtEnqueue`（Task 3）。
5. **后端不支持 steer / 无活动 turn / 队列满**：不能静默丢消息；fallback 必须插到队首且回复原因。测试：`TestSteerUnsupportedFallsBackToFrontOfQueue`、`TestQueueFullRejectsNewPrompt`（Tasks 3、5）。

---

### Task 1: Agent steer port + OpenCode adapter

**Files:**
- Modify: `internal/agent/agent.go`
- Modify: `internal/agent/events.go`
- Modify: `internal/agent/opencode/client.go`
- Modify: `internal/agent/opencode/normalize.go`
- Test: `internal/agent/opencode/client_v2_test.go`
- Test: `internal/agent/opencode/normalize_v2_test.go`

**Interfaces:**
- Consumes: 现有 `agent.Agent`、OpenCode v2 `/api/session/{id}/prompt`。
- Produces:
  - `agent.ErrSteerUnsupported`、`agent.ErrNoActiveTurn`
  - `agent.Steerer`：`Steer(ctx context.Context, session Session, text string) error`
  - `agent.EventSteerDelivered = "session.steer.delivered"`
  - `(*opencode.Client).Steer(ctx context.Context, session agent.Session, text string) error`

- [ ] **Step 1: Write failing tests**

在 `client_v2_test.go` 增加 `TestSteerSendsDeliverySteer`：httptest 服务在 `/api/session/ses_1/prompt` 解码 body，断言 `text == "补充"` 且 `delivery == "steer"`，返回 200 `{"data":{"id":"msg_2"}}`；断言 `c.Steer(ctx, agent.Session{ID: "ses_1"}, "补充")` 返回 nil。子测试 `v1 unsupported` 用 `c := New(Config{}); c.mode.Store(modeV1)`，断言 `errors.Is(c.Steer(...), agent.ErrSteerUnsupported)` 且未发 HTTP 请求。

在 `normalize_v2_test.go` 增加 `TestNormalizeV2InboxDelivered`：输入 `{"id":"evt_inbox","type":"session.inbox.delivered","data":{"sessionID":"ses_1"}}`，断言事件类型为 `agent.EventSteerDelivered`、`SessionID == "ses_1"`。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/agent/opencode -run 'TestSteerSendsDeliverySteer|TestNormalizeV2InboxDelivered' -v`
Expected: 编译失败（`Steer` 未定义 / `EventSteerDelivered` 未定义）或断言失败。

- [ ] **Step 3: Implement**

- `agent.go` 增加两个 sentinel 错误和可选接口 `Steerer`，注释说明只对活动 turn 生效。
- `events.go` 增加 `EventSteerDelivered`。
- `opencode/client.go` 增加 `promptV2Request{Text string; Delivery string}`；v2 `Steer` 发送 `delivery:"steer"`，1.x 直接返回 `agent.ErrSteerUnsupported`；在包级加 `var _ agent.Steerer = (*Client)(nil)`。
- `opencode/normalize.go` 将 `session.inbox.delivered` 规范化为 `agent.EventSteerDelivered`。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/agent/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/agent/agent.go internal/agent/events.go internal/agent/opencode/client.go internal/agent/opencode/normalize.go internal/agent/opencode/client_v2_test.go internal/agent/opencode/normalize_v2_test.go
git commit -m "feat(agent): add steer capability for OpenCode inbox"
```

---

### Task 2: Claude Code adapter steer

**Files:**
- Modify: `internal/agent/claudecode/normalize.go`
- Modify: `internal/agent/claudecode/client.go`
- Test: `internal/agent/claudecode/normalize_test.go`
- Test: `internal/agent/claudecode/client_test.go`

**Interfaces:**
- Consumes: Task 1 的 `agent.Steerer`、`agent.ErrNoActiveTurn`、`agent.EventSteerDelivered`。
- Produces:
  - `resultLine.QueuedTurnCount int`（json `queued_turn_count`）、`resultLine.UserMessageUUIDs []string`（json `user_message_uuids`）
  - `(*Client).Steer(ctx context.Context, session agent.Session, text string) error`
  - `runningPrompt` 内 `steerMu sync.Mutex`、`pendingSteers map[string]struct{}`、`finishing bool`
  - `(*runningPrompt).settleSteers(rl *resultLine) (delivered []string, more bool)`
  - `userMessageFrame(text, messageUUID string) map[string]any`

- [ ] **Step 1: Write failing tests**

- `normalize_test.go` 增加 `TestResultQueueMetadata`：解析含 `"queued_turn_count":1,"user_message_uuids":["u1","u2"]` 的 result 行后，断言 `p.lastResult.QueuedTurnCount == 1` 且 UUID 切片为 `["u1","u2"]`。
- `client_test.go` 增加 fake 场景：
  - `steer_absorbed`：读取第一行 user；输出 init 和 assistant 文本 `"first"`；读取第二行（记录到 `FAKE_CLAUDE_STEER_FILE`）；解析第二行 uuid；输出 assistant 文本 `"second"` 和 result `{"queued_turn_count":0,"user_message_uuids":["<uuid>"]}`。
  - `steer_queued`：读取第一行；输出 init + assistant `"first"`；读取第二行并取 uuid；输出 result1 `{"queued_turn_count":1,"user_message_uuids":[]}`；再输出 assistant `"second"` 和 result2 `{"queued_turn_count":0,"user_message_uuids":["<uuid>"]}`。
- 增加 `TestSteerAbsorbedIntoActiveTurn`：调用 `Prompt` 后立即 `Steer("补充")`，收集到 `EventIdle`；断言 `EventIdle` 只出现 1 次、至少 1 次 `EventSteerDelivered`、第二行 stdin 含 `"text":"补充"` 和非空 `uuid`。
- 增加 `TestSteerQueuedTurnSharesRun`：同样 Prompt + Steer，收集到 `EventIdle`；断言中间 result 不产生 idle（idle 只 1 次）、文本事件含 `"first"` 与 `"second"`、`EventSteerDelivered` 1 次。
- 增加 `TestSteerRequiresActiveTurn`：未调用 Prompt 的 session 调 `Steer` 返回 `errors.Is(err, agent.ErrNoActiveTurn)`。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/agent/claudecode -run 'TestResultQueueMetadata|TestSteer' -v`
Expected: FAIL（字段/方法未定义或行为不符）。

- [ ] **Step 3: Implement**

- `normalize.go` 给 `resultLine` 增加两个 json 字段。
- `client.go`：
  - `userMessageFrame` 生成 `type:"user"`、`message.role:"user"`、text content、`parent_tool_use_id:null`、`uuid`。
  - `Steer` 用 `c.promptFor(session.ID)` 找活动进程；无进程或 `finishing` 返回 `agent.ErrNoActiveTurn`；持 `steerMu` 写 frame 并把 uuid 放入 `pendingSteers`，写失败移除并返回错误。
  - `runPrompt` 的 `handle` 在终端结果事件上调用 `proc.settleSteers(p.lastResult)`：先对 `delivered` 逐个发 `EventSteerDelivered`；`more == true` 时丢弃终端事件并继续读；`more == false` 时保留终端事件并关闭 stdin，按原有逻辑等进程退出后发终态。
  - `settleSteers` 从 `pendingSteers` 删除 `rl.UserMessageUUIDs` 命中的 uuid；当 `len(pendingSteers) > 0 || rl.QueuedTurnCount > 0` 返回 more=true，否则标记 `finishing` 并关闭 stdin。关闭 stdin 与写 frame 都通过锁串行。
  - 包级 `var _ agent.Steerer = (*Client)(nil)`。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/agent/claudecode -v`
Expected: PASS；既有一轮进程测试不回归。

- [ ] **Step 5: Commit**

```bash
git add internal/agent/claudecode/normalize.go internal/agent/claudecode/client.go internal/agent/claudecode/normalize_test.go internal/agent/claudecode/client_test.go
git commit -m "feat(claudecode): steer active stream-json turn via queued user frames"
```

---

### Task 3: Service queue and launch refactor

**Files:**
- Create: `internal/service/queue.go`
- Modify: `internal/service/service.go`
- Modify: `internal/service/runs.go`
- Create: `internal/service/queue_test.go`

**Interfaces:**
- Consumes: 现有 `saveInboundFiles`、`buildPromptText`、`promptFailed`、`finishRun`、`startPrompt` 调用方。
- Produces:
  - `type promptJob struct { in domain.Inbound; origin promptOrigin; promptText, titleText string; queuedAt time.Time }`
  - `type promptQueue struct{ items []promptJob }`，方法 `len() int`、`push(promptJob)`、`pushFront(promptJob)`、`pop() (promptJob, bool)`、`clear() int`、`snapshot() []promptJob`（不加锁，调用方持 `sess.mu`）
  - `sessionState.queue promptQueue`、`sessionState.stopPending bool`
  - `Service.runCtx context.Context`，`(*Service).serviceContext() context.Context`
  - `(*Service).preparePrompt(ctx, sess, in, text, origin) (promptJob, error)`
  - `(*Service).launchPrompt(ctx, sess, job) error`
  - `(*Service).pumpQueue(ctx, sess)`
  - `startPrompt` 签名不变，忙时把用户消息入队。

- [ ] **Step 1: Write failing tests**

在 `queue_test.go` 中加一个 deadline 轮询 helper `waitFor(t, 2*time.Second, cond)`，并写：

- `TestBusyPromptsQueueAndRunFIFO`：`Handle("first")` 后 `Handle("second")`、`Handle("third")`；断言 `fa.prompts` 仍只有 1 条，`fc.sent` 有包含 `第 1 条`、`第 2 条` 的排队 ack；发送 `EventTextDelta` + `EventIdle` 后 wait 到第二条 prompt，断言文本为 `second` 且此时仍只有 1 个活动 run；再次 idle 后 wait 到第三条 `third`。
- `TestQueuePumpStartsOnlyOneRun`：活动 run 下入队两条，清空 `sess.run`（置于 idle 状态）后并发调用 `svc.pumpQueue(ctx, sess)` 8 次；wait 后断言 `fa.prompts` 只新增 1 条、队列还剩 1 条、`sess.run != nil`。
- `TestQueueFullRejectsNewPrompt`：活动 run 下调用 `Handle` 20 条；断言第 21 条收到 `已达上限`，队列长度仍 20，未发 21 次 prompt。
- `TestQueuedFilesSavedAtEnqueue`：活动 run 下发一条带 `domain.InboundFile{Name:"note.txt", Size:4, Open: ...}` 的消息；断言 `Open` 在 `Handle` 返回前已被调用 1 次，队列项 `promptText` 含 `.workbench/uploads` 路径；结束后启动该 job 时 prompt 仍含同一路径。
- `TestRunErrorStillDrainsQueue`：活动 run + 1 条排队；发送 `EventRunError` 后 wait 到第二条 prompt 启动；断言错误结果卡片存在且队列继续执行。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/service -run 'TestBusyPromptsQueueAndRunFIFO|TestQueuePumpStartsOnlyOneRun|TestQueueFullRejectsNewPrompt|TestQueuedFilesSavedAtEnqueue|TestRunErrorStillDrainsQueue' -v`
Expected: FAIL（当前忙时直接拒绝，无队列）。

- [ ] **Step 3: Implement**

- `queue.go`：实现 `promptJob`、`promptQueue`、`preparePrompt`、`launchPrompt`、`pumpQueue`；常量 `maxQueuedPrompts = 20`。`preparePrompt` 读取 `sess.row.Workdir`，调用 `saveInboundFiles` 与 `buildPromptText`，保留 `titleText`/`origin`，清空 job 内 `Files`。
- `service.go`：`sessionState` 加 `queue promptQueue` 与 `stopPending bool`；`Service` 加 `runCtx`，`Start` 设置 `s.runCtx = runCtx`；`serviceContext()` 在 `runCtx` 为空（单测未 Start）时返回 `context.Background()`。
- `runs.go`：把原 `startPrompt` 拆为“决定直接启动/入队”和 `launchPrompt`。入队判断、容量检查、`starting` 设置都在 `sess.mu` 内；`launchPrompt` 用 `defer` 清除 `starting`，若未产生 run 则调用 `pumpQueue`；`pumpQueue(ctx, sess)` 用 `sess.mu` 原子检查 `run == nil && !starting && !stopPending && !isCompacting && queue.len() > 0` 后弹队首并在 goroutine 中 `launchPrompt(ctx, sess, job)`；`finishRun` 调用时传 `s.serviceContext()`。
- `finishRun` 末尾调用 `s.pumpQueue(s.serviceContext(), sess)`。调度器/`send_file` 重试的忙判断保持不排队。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -race ./internal/service -run 'TestBusyPromptsQueueAndRunFIFO|TestQueuePumpStartsOnlyOneRun|TestQueueFullRejectsNewPrompt|TestQueuedFilesSavedAtEnqueue|TestRunErrorStillDrainsQueue' -v`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/service/queue.go internal/service/service.go internal/service/runs.go internal/service/queue_test.go
git commit -m "feat(service): queue busy user prompts as prepared jobs"
```

---

### Task 4: Queue/Stop commands and interaction guards

**Files:**
- Modify: `internal/service/commands.go`
- Modify: `internal/service/runs.go`
- Modify: `internal/service/queue.go`
- Test: `internal/service/queue_test.go`
- Test: `internal/service/service_test.go`

**Interfaces:**
- Consumes: Task 3 的 `promptQueue`、`pumpQueue`。
- Produces:
  - `(*Service).stopSession(ctx context.Context, sess *sessionState) (int, error)`
  - 命令 `/queue`、`/queue clear`；`/stop` 清空队列语义；`/status` 增加队列条数；`/new` `/compact` `/cwd` 队列非空视为忙。

- [ ] **Step 1: Write failing tests**

在 `queue_test.go` / `service_test.go` 增加：

- `TestStopAbortFailurePreservesQueueAndRun`：活动 run + 2 条排队，设 `fa.abortErr = errors.New("abort timeout")`，发送 `/stop`；断言最后回复含 `未能确认`，`sess.run != nil`，`sess.queue.len() == 2`，没有下一条 prompt 启动。
- `TestStopClearsQueueAfterConfirmedAbort`：同样场景但不设 abortErr，发送 `/stop`；断言回复含 `已停止` 和 `清空 2 条`，`sess.run == nil`，`sess.queue.len() == 0`，`fa.prompts` 仍 1 条。
- `TestStopWithoutRunClearsQueue`：在测试里持 `sess.mu` 往空会话的 `sess.queue` 压入两个 job（`run == nil`），发送 `/stop`；断言回复含 `清空 2 条`，队列为空。
- `TestQueueCommandListsAndClears`：活动 run + 2 条排队，`/status` 回复含 `队列: 2`；`/queue` 回复含两条摘要；`/queue clear` 回复含清空 2 条，队列为空且当前 run 仍在。
- `TestCommandsRejectedWhileQueueNonEmpty`：活动 run + 排队时发送 `/new`、`/compact`、`/cwd <tmpdir>`；断言均被拒绝且队列长度不变。
- `TestScheduledPromptBusyDoesNotEnqueue`：活动 run + 排队时调用 `RunScheduledPrompt`；断言返回 `ErrSessionBusy`、队列长度不变、没有定时任务 chat notice。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/service -run 'TestStopAbortFailurePreservesQueueAndRun|TestStopClearsQueueAfterConfirmedAbort|TestStopWithoutRunClearsQueue|TestQueueCommandListsAndClears|TestCommandsRejectedWhileQueueNonEmpty|TestScheduledPromptBusyDoesNotEnqueue' -v`
Expected: FAIL。

- [ ] **Step 3: Implement**

- `stopSession` 实现设计文档第 6 节：无 run 时有 `starting` 返回现有“启动中”错误，否则清空队列；有 run 时先置 `stopPending=true`，锁外 `Abort`；失败清 `stopPending` 并尝试 `pumpQueue` 后返回错误；成功清队列、清 `stopPending`，若 run 仍活动则 `finishRun` aborted，返回清空条数（steer 定时器由 Task 5 在 `finishRun` 内统一清理）。
- `commands.go`：`/stop` 调用 `stopSession` 并按条数组织回复；新增 `/queue` 分支（只读展示 `snapshot()` 的单行摘要，`/queue clear` 调 `clear()`）；`/status` 增加 `队列: N`；`/new` `/clear` `/compact` `/cwd` 的忙条件统一加 `sess.queue.len() > 0`；更新 `helpText`（`/steer` 行可留到 Task 5）。
- 调度器在 `startPrompt` 前置忙判断包含 `queue.len() > 0`；`send_file` 重试同样把队列非空视为忙并记日志跳过；`pumpQueue` 检查 `!sess.stopPending`。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -race ./internal/service -v`
Expected: PASS（含既有 /stop abort 失败测试）。

- [ ] **Step 5: Commit**

```bash
git add internal/service/commands.go internal/service/runs.go internal/service/queue.go internal/service/queue_test.go internal/service/service_test.go
git commit -m "feat(service): add queue commands and confirmed stop clears queue"
```

---

### Task 5: Service steer flow and deferred terminal state machine

**Files:**
- Create: `internal/service/steer.go`
- Modify: `internal/service/service.go`
- Modify: `internal/service/commands.go`
- Modify: `internal/service/runs.go`
- Modify: `internal/service/queue.go`
- Modify: `internal/service/service_test.go`（fakeAgent 增加 steer 能力）
- Create: `internal/service/steer_test.go`

**Interfaces:**
- Consumes: Task 1/2 的 `agent.Steerer`、`agent.ErrSteerUnsupported`、`agent.ErrNoActiveTurn`、`agent.EventSteerDelivered`；Task 3 的 `promptJob`、`preparePrompt`、`pumpQueue`、`serviceContext`；Task 4 的 `stopPending`、`stopSession`。
- Produces:
  - `runState` 增加 `steerInFlight int`、`steerAwaiting int`、`deferredTerminal *terminalState`、`steerTimer *time.Timer`
  - `type terminalState struct { status, errText string }`
  - `Service.steerGrace time.Duration`（`New` 默认 `10 * time.Second`）
  - `(*Service).steerPrompt(ctx context.Context, in domain.Inbound, text string) error`
  - `(*Service).attemptSteer(ctx context.Context, sess *sessionState, run *runState, job promptJob) error`
  - `(*Service).deferOrFinish(ctx context.Context, sess *sessionState, run *runState, status, errText string)`
  - fakeAgent 增加 `steers []string`、`steerErr error`、`steerFn func(context.Context, agent.Session, string) error` 与 `Steer(...)` 方法；`steerlessAgent`（嵌入 `agent.Agent` 接口）用于测试无 `Steerer` 能力。

- [ ] **Step 1: Write failing tests**

在 `steer_test.go` 写：

- `TestSteerInjectsIntoActiveRun`：`Handle("first")` 后发送 `/steer 别改测试`；断言回复含 `已插入当前任务`，`fa.steers` 为 1 条且含 `别改测试`，`fa.prompts` 仍 1 条；随后发送 `EventSteerDelivered`、`EventTextDelta`、`EventIdle`，断言最终卡片完成且只更新同一卡片。
- `TestSteerUnsupportedFallsBackToFrontOfQueue`：构造 `svc.agent = steerlessAgent{Agent: fa}`；活动 run 下先普通发送 `B` 入队，再 `/steer C`；断言回复含 `队首`，队列 snapshot 顺序为 `C, B`；结束当前 run 后断言下一条 prompt 是 `C`，再下一条是 `B`。
- `TestSteerNoActiveTurnStartsNormalPrompt`：空闲时 `/steer hello`；断言 `fa.prompts` 新增 `hello`、`fa.steers` 为空、发送了进度卡片。
- `TestSteerRaceWithIdleDefersFinish`：`fa.steerFn` 阻塞在 channel 上；启动 run 并入队 1 条普通消息后 goroutine 发 `/steer x`；等 steer 进入阻塞后调用 `handleAgentEvent(EventIdle)`；断言 `sess.run != nil`、`run.final == false`，且排队消息没有启动；释放 steer 返回 nil，等调用完成；再发 `EventSteerDelivered`、`EventTextDelta`、`EventIdle`；wait 到队列消息启动，断言只产生一次当前 run 最终结果。
- `TestSteerDeferredTerminalFinishesAfterGrace`：`svc.steerGrace = 20 * time.Millisecond`；启动 run，`/steer x` 成功后发送 `EventIdle`（无 delivered）；wait 到 `sess.run == nil`，断言最终卡片存在且未一直挂起。
- `TestSteerWhileCompactingRejected`：启动压缩后 `/steer x`；断言回复含 `正在压缩`，`fa.steers` 为空。
- `TestStopOverridesInFlightSteer`：阻塞 `steerFn`，活动 run + 排队 1 条；goroutine 发 `/steer x`，等进入阻塞后 `Handle("/stop")`（abort 成功）；释放 steer 返回 nil；wait 到最终状态为 aborted，断言队列为空、后续不会启动第二条 prompt，并回复补充消息未插入。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/service -run 'TestSteer|TestStopOverridesInFlightSteer' -v`
Expected: FAIL（无 `/steer` 命令与状态机）。

- [ ] **Step 3: Implement**

- `service.go`：`: New` 初始化 `steerGrace: 10 * time.Second`；增加 `terminalState`、`runState` 字段。
- `steer.go`：
  - `steerPrompt` 解析/校验文本；压缩中拒绝；无活动 run 且无 `starting`/队列时转 `startPrompt` 普通任务；`starting` 或队列存在时入队首；有活动 run 时构造 `promptJob` 调 `attemptSteer`。成功回 `已插入当前任务。`；不支持/无活动/失败回退 `queue.pushFront` 并回复对应提示；队列满回复失败提示。
  - `attemptSteer` 持 `sess.mu` 校验 run 活跃后 `steerInFlight++`；锁外以 10 秒超时调用 `agent.Steerer.Steer`（无接口返回 `ErrSteerUnsupported`）；回锁后 `steerInFlight--`，成功则 `steerAwaiting++`，若 `deferredTerminal != nil` 启动 `steerGrace` 定时器；若 run 已 `final`：因 `/stop` 结束（status `aborted`）则丢弃迟到结果并回复未插入，否则视为自然结束返回错误由 `steerPrompt` 回退队首；失败返回错误并由 `steerPrompt` 回退；若已有 `deferredTerminal` 且无其他等待，先放队首再触发 `finishRun` 延后终态。
  - 定时器 helper 在 `deferredTerminal != nil` 且 `steerInFlight == 0` 时安排 `time.AfterFunc`，到期清结束状态、记 warning 并 `finishRun`。
- `runs.go` / `service.go` 事件处理：
  - 终态分支（`EventIdle`、`EventStatus idle`、`EventRunError`、`EventStepFailed`、`EventInterrupted`）改走 `deferOrFinish`：有 `steerInFlight`/`steerAwaiting` 时记录 `deferredTerminal` 并返回；否则 `finishRun`。
  - `handleAgentEvent` 对 `EventSteerDelivered` 标记活动、`steerAwaiting--`、清 `deferredTerminal` 并停定时器；其它文本/工具/prompted 活动事件也清 `deferredTerminal` + 停定时器。
  - `finishRun` 开头停 `steerTimer` 并清 `deferredTerminal`；强制路径（stop/timeout）不受 steer 等待阻塞。
  - `stopSession` 清队列时同时停 steer 定时器。
- `commands.go`：`handleCommand` 增加 `/steer` 分支，保留参数原样（用 `strings.TrimPrefix` 去掉命令词，只 `TrimSpace` 两端）；`helpText` 增加 `/steer <内容>` 说明。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -race ./internal/service -v`
Expected: PASS；并跑 `go test -race ./...` 检查跨包并发。

- [ ] **Step 5: Commit**

```bash
git add internal/service/steer.go internal/service/service.go internal/service/commands.go internal/service/runs.go internal/service/queue.go internal/service/service_test.go internal/service/steer_test.go
git commit -m "feat(service): steer active runs with deferred completion and queue fallback"
```

---

### Task 6: Documentation and final verification

**Files:**
- Modify: `CLAUDE.md`
- Modify: `README.md`

**Interfaces:**
- Consumes: Tasks 1–5 的最终实现与契约。
- Produces: 文档更新后的仓库状态。

- [ ] **Step 1: Update contract docs**

- `CLAUDE.md`：
  - `internal/agent` 小节记录 `Steerer`、三个 sentinel 与 `EventSteerDelivered`。
  - OpenCode contract 记录 `Steer` 发 `delivery:"steer"`、`session.inbox.delivered` 映射。
  - Claude Code contract 记录多 user frame steer、`queued_turn_count`、`user_message_uuids`、中间 result 不关闭 stdin 的规则。
  - Behavioral invariants 记录 FIFO 队列（上限 20）、入队保存文件、命令不排队、调度器 queue 非空也 busy、`/stop` 仅 confirmed abort 清队列、steer 竞争用 `deferredTerminal` + grace、队列内存态重启清空。
  - Testing 小节补充 queue/steer 测试覆盖。
- `README.md` 的 IM 命令表加入 `/steer <内容>`、`/queue`、`/queue clear`，更新 `/stop` 说明为“停止当前任务并清空队列”；把“运行中发送新任务会被拒绝”改为排队 + steer 说明。

- [ ] **Step 2: Verify tree and tests**

Run:
```bash
gofmt -l .
go vet ./...
go test -race ./...
```
Expected: `gofmt -l .` 无输出；vet 无输出；所有包 PASS。

- [ ] **Step 3: Review final diff**

Run: `git diff --stat` 和 `git status --short`
Expected: 只有预期的实现/测试/文档文件；`scripts/weather-notify.sh` 仍为未暂存的既有改动，不被提交。

- [ ] **Step 4: Commit**

```bash
git add CLAUDE.md README.md
git commit -m "docs: document prompt queue and steer contracts"
```
