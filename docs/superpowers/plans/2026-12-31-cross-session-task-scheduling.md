# 跨会话任务调度 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让任意会话里的内核通过 MCP 工具 `list_tasks`、`task_detail`、`send_to_task`、`stop_task`、`archive_task` 观察、投递和停止其它任务，人不再充当中转。

**Architecture:** workbench 主进程新增任务控制面：`sessions` 增加 `title`/`archived_at`，`internal/service` 提供任务列表、快照、投递、停止、归档；现有 loopback HTTP 增加带 Bearer token 的 `/api/v1/tasks` 端点；`workbench mcp-serve` 是纯 stdio↔HTTP 协议转换子进程，不碰数据库，只转发 JSON-RPC 工具调用。`send_to_task` 复用 `startPrompt` 队列语义并打 AI 来源标记，`stop_task` 复用带内核确认的停止路径。

**Tech Stack:** Go 单二进制、`modernc.org/sqlite`、现有 `internal/agent` / `internal/httpapi` / `internal/service`、手写 MCP stdio JSON-RPC（不引入新依赖）。

**Spec:** `docs/superpowers/specs/2026-12-31-cross-session-task-scheduling-design.md`

## Global Constraints

- 开发阶段：**不做历史数据兼容、不做向前/向后兼容、不写迁移脚本**；直接改 `internal/store/schema.sql`，不需要的旧代码直接删掉。
- 不新增进程类型：`workbench mcp-serve` 是同一个二进制的子命令，只做 stdio MCP 协议转换，不直连数据库；控制面只在 loopback HTTP，写端点必须校验 Bearer token。
- 任何工具响应不得包含会话正文（助手消息正文）；`task_detail` 只返回工具调用元数据和最新一条**工具输出**的尾部 300 字；单个工具响应 JSON ≤ 4096 字节。
- `send_to_task` 必须复用现有 `startPrompt` 提交路径：忙则入队、队列上限 20、`/stop` 清队列、没有 steer/插队语义；队列满、压缩中、归档、不可达必须明确报错。
- `stop_task` 必须复用 `stopSessionResult`：内核未确认中止就返回失败，不得本地假停。
- 任务粒度沿用现有 `sessionKey(platform,user,chat,thread)`；不改 session 维度；Telegram forum topic 必须把 `MessageThreadID` 写入 `ThreadID` 并在该 topic 内回复。
- 默认列表收窄：只返回活跃或 24 小时内有活动的任务；支持 `state`、`query`、`limit`、`include_archived` 过滤；归档与不可达任务默认隐藏。
- 不实现 mailbox、共享任务列表、lead/worker 协议、编队自治、tag/分组体系、transcript 读取工具、会话真删除。
- token 不落配置文件、不进日志；日志不输出消息正文、token、API key。
- 普通测试不依赖网络、真实 Claude、OpenCode、Telegram/飞书 token。
- 保留无关工作区改动（`scripts/weather-notify.sh`），不要 stage/commit；不动生产库。

## Review Focus

1. **返回值泄露正文或超过 4 KB**：`list_tasks`/`task_detail` 不能把助手正文塞进结果，超长响应不能被截断后照常返回。测试：`TestTaskDetailToolActivityWithoutAssistantBody`、`TestTaskListBudget`、`TestRunRejectsOversizedResponse`（Tasks 2、6）。
2. **跨会话投递破坏既有队列语义**：忙时必须入队而不是另起 run，队满/压缩中/归档/不可达必须返回错误且不污染队列；AI 投递必须能与人工消息区分。测试：`TestSendToTaskQueuesWhenBusy`、`TestSendToTaskQueueFull`、`TestSendToTaskCompacting`、`TestSendToTaskRejectsArchivedAndUnreachable`、`TestAgentOriginMessagesTagged`（Task 3）。
3. **stop 假停**：内核 abort 未确认时不能结束 run、不能清队列、不能返回成功。测试：`TestStopTaskAbortUnconfirmedFails`、`TestStopTaskReusesConfirmedStop`（Task 4）。
4. **默认列表收窄与任务生命周期**：归档、不可达、超出 24 小时的静默任务默认不可见；`/clear` 不改变 task_id；`archive_task` 拒绝运行中任务。测试：`TestListTasksDefaultActiveAndPriority`、`TestArchiveTaskRejectsBusyAndHidesList`、`TestSendToTaskMarksUnreachableOnChannelFailure`（Tasks 2、3、4）。
5. **MCP stdout 被日志污染或 token 泄漏**：`mcp-serve` 的日志走 stderr，stdout 只有 JSON-RPC；工具参数里的正文不能进日志。测试：`TestRunInitializeAndToolsList`、`TestRunToolCallPassesArgumentsAndLogsWithoutText`、`TestHTTPClientMapsStatusAndBearer`（Task 6）。
6. **Telegram topic 被合并成一个任务**：topic 的消息/回调必须带 `ThreadID`，回发也落在同一 topic。测试：`TestDispatchPreservesMessageThreadID`、`TestSendUsesMessageThreadID`（Task 8）。

## File Structure

- `internal/store/schema.sql`、`internal/store/store.go`：`sessions.title`/`archived_at`、任务查询与最新 run 查询。
- `internal/service/tasks.go`（新）：任务 DTO、列表/快照、`SendToTask`、`StopTask`、`ArchiveTask`、预算裁剪。
- `internal/service/service.go`、`queue.go`、`runs.go`：活动时间、标题、`promptFromAgent`、队列满/压缩错误、来源标记、不可达集合。
- `internal/httpapi/tasks.go`（新）+ `server.go`：带 token 的 `/api/v1/tasks` 端点与错误映射。
- `internal/mcpserver/`（新）：stdio JSON-RPC、工具 schema、HTTP 客户端、`--mcp-config` 配置生成。
- `internal/config/config.go`：`WORKBENCH_MCP_TOKEN`、token 生成。
- `internal/agent/claudecode/client.go`、`internal/agent/factory/factory.go`：Claude Code `--mcp-config` 注入。
- `internal/channel/telegram/telegram.go`：forum topic `MessageThreadID`。
- `workspace/opencode.json`、`deploy/workbench.env.example`、`README.md`、`CLAUDE.md`：OpenCode MCP 配置与契约文档。

---

### Task 1: Store task metadata (`title` / `archived_at`)

**Files:**
- Modify: `internal/store/schema.sql`
- Modify: `internal/store/store.go`
- Test: `internal/store/store_test.go`

**Interfaces:**
- Consumes: 现有 `Store`、`Session`、`Run`。
- Produces:
  - `Session.Title string`（JSON `title`）、`Session.ArchivedAt *time.Time`（JSON `archived_at,omitempty`）
  - `func (s *Store) GetSessionByID(ctx context.Context, id int64) (Session, error)`
  - `func (s *Store) SetSessionTitle(ctx context.Context, id int64, title string) error`
  - `func (s *Store) ArchiveSession(ctx context.Context, id int64, at time.Time) error`
  - `func (s *Store) ListTaskSessions(ctx context.Context, since time.Time, includeArchived bool, limit int) ([]Session, error)`
  - `func (s *Store) LatestRun(ctx context.Context, sessionID int64) (Run, bool, error)`

- [ ] **Step 1: Write failing store tests**

在 `internal/store/store_test.go` 增加：
- `TestSessionTitleAndArchive`：创建 session；`SetSessionTitle(ctx, id, "修 queue 反序")` 后 `GetSessionByID` 的 `Title == "修 queue 反序"`；`ArchiveSession` 后 `ArchivedAt != nil`；`ListTaskSessions(ctx, time.Now().Add(-24*time.Hour), false, 10)` 不含该行，`includeArchived=true` 含该行；`ListSessions` 也能读出新字段。
- `TestListTaskSessionsSinceFilter`：创建两个 session，用 `st.db.Exec("UPDATE sessions SET updated_at = ? WHERE id = ?", oldUnix, id)` 把一个改旧；`ListTaskSessions(ctx, now-24h, false, 10)` 只返回新的，`since.IsZero()` 返回全部。
- `TestLatestRun`：无 run 返回 `false`；创建并完成 run-1 后再创建 run-2，返回 run-2（按 `started_at DESC, rowid DESC`）。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/store -run 'TestSessionTitleAndArchive|TestListTaskSessionsSinceFilter|TestLatestRun' -v`
Expected: FAIL（字段/方法未定义）。

- [ ] **Step 3: Implement**

`schema.sql` 的 `sessions` 直接加两列（开发阶段无迁移）：

```sql
title       TEXT    NOT NULL DEFAULT '',
archived_at INTEGER,
```

并加 `CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC);`。`store.go` 更新所有 `SELECT sessions` 与 `scanSession`（`sql.NullInt64` 读 `archived_at`），实现上述五个方法；`ListTaskSessions` 在 `since` 非零时过滤 `updated_at >= since`，按 `updated_at DESC` 排序，`limit` 上限 500；`LatestRun` 按 `started_at DESC, rowid DESC LIMIT 1`，无行返回 `(Run{}, false, nil)`。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/store`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/store/schema.sql internal/store/store.go internal/store/store_test.go
git commit -m "feat(store): add task title and archive metadata"
```

---

### Task 2: Service task read model (`list_tasks` / `task_detail`)

**Files:**
- Create: `internal/service/tasks.go`
- Modify: `internal/service/service.go`
- Modify: `internal/service/queue.go`
- Modify: `internal/service/runs.go`
- Test: `internal/service/tasks_test.go`

**Interfaces:**
- Consumes: Task 1 store 方法、现有 `sessionState`、`s.approvals`、`s.forms`、`runState.tools`。
- Produces:
  - 错误：`ErrTaskNotFound`、`ErrTaskArchived`、`ErrTaskUnreachable`、`ErrTaskEmptyText`
  - `type TaskRoute struct { Platform string; ChatID string; ThreadID string }`（JSON `platform`/`chat_id`/`thread_id`）
  - `type TaskSummary struct { TaskID, Title string; Chat TaskRoute; RunStatus string; Queued int; WaitingApproval bool; LastActivityAt *time.Time; Stalled bool; KernelSessionID string }`
  - `type TaskList struct { Tasks []TaskSummary `json:"tasks"`; HasMore bool `json:"has_more"` }`
  - `type TaskToolCall struct { Tool, Input, Status string }`
  - `type TaskDetail struct { TaskSummary; RecentTools []TaskToolCall `json:"recent_tools"`; OutputTail string `json:"output_tail,omitempty"`; Reason string `json:"reason,omitempty"` }`
  - `type TaskFilter struct { State string; Query string; Limit int; IncludeArchived bool }`
  - `func (s *Service) ListTasks(ctx context.Context, filter TaskFilter) (TaskList, error)`
  - `func (s *Service) GetTaskDetail(ctx context.Context, taskID string) (TaskDetail, error)`
  - 内部辅助：`taskIDFor(id int64) string`（`strconv.FormatInt(id, 10)`）、`parseTaskID(taskID string) (int64, error)`（非法或 ≤0 返回 `ErrTaskNotFound`）、`oneLine(s, maxRunes)`（若已有同名函数复用）。

语义固定：
- `title` = 最近一次被接受的 prompt 的一行摘要（`oneLine(titleText, 60)`）；`preparePrompt` 后通过 `store.SetSessionTitle` 更新；所有 origin 都更新。
- `last_activity_at` 只来自内存：`sessionState.lastActivityAt` 在 prompt 接受、run 开始、`handleAgentEvent`、`finishRun` 时刷新；重启后/未加载的会话为 `nil`（JSON 省略），不得用 `updated_at` 冒充。
- `waiting_approval` = 该 session 存在未解决 approval 或未解决 form。
- `run_status`：有活动 run 取 `run.status`；否则取 `store.LatestRun` 的 status；没有 run 返回 `"idle"`。
- `stalled` = `run_status == "running"` 且 `last_activity_at` 非空且距今 > 5 分钟；阈值常量 `stalledAfter = 5 * time.Minute`。
- 默认 `State=""`/`"active"`：未归档、不在内存 `unreachable` 集合、且（存在活动状态：run/starting/preparing/queue/compacting/waiting approval/form，或 `row.UpdatedAt`/`lastActivityAt` 在 24 小时内）；`State="all"` 返回所有未归档任务（仍受 limit 约束）。`Query` 对 `title` 做大小写不敏感子串匹配；`Limit<=0` 取 20，最大 50。
- 排序优先级：`waiting_approval`（0）> `run_status` 为 `error`/`timeout`（1）> `stalled`（2）> `run_status=="running"`（3）> 其余（4）；同级按 `last_activity_at` 降序、再按 task_id 降序。
- `has_more`：过滤后超过 `limit`，或返回体因 4 KB 预算被裁剪时为 `true`。
- `task_detail`：`RecentTools` 取活动 run 最近 3 条 `run.tools`（`Tool`、`Input=oneLine(tool.Input, 120)`、`Status`）；`OutputTail` 取最新一条工具输出（空则取 `Error`）的末尾 300 个 rune；**不得**取 `run.text` 助手正文。无活动 run 时 `Reason="no active run"`，`RecentTools=[]`、`OutputTail=""`。
- 4 KB 预算：`ListTasks` 先把每条 `Title` 限 60 rune；序列化超过 4096 字节时依次清空尾部任务的 `LastActivityAt`、`Stalled`、`KernelSessionID`、`Chat`、`Queued`、`WaitingApproval`、`RunStatus`，仍超则从尾部丢弃任务并置 `HasMore=true`；保留 `task_id`/`title`。

- [ ] **Step 1: Write failing service tests**

在 `internal/service/tasks_test.go` 增加：
- `TestListTasksDefaultActiveAndPriority`：构造 5 个 session（通过 `store.GetOrCreateSession`/`svc.sessionFor` 或直接填 `svc.sessions`），分别设为等审批（向 `svc.approvals`/`svc.forms` 注入 pending 项）、`run_status=error`、`stalled`（活动 run + `lastActivityAt` 6 分钟前）、`running`、静默且 `updated_at` 25 小时前；断言默认返回前 4 个且顺序为审批→失败→stalled→running；`state=all` 含静默；`query="queue"` 只匹配标题含 queue 的任务；`limit=1` 时 `len(Tasks)==1 && HasMore`。
- `TestListTasksArchivedFilter`：归档任务默认不返回，`IncludeArchived=true` 返回。
- `TestTaskDetailToolActivityWithoutAssistantBody`：活动 run 的 `text="assistant secret prose"`，`tools` 有 4 条，最后一条 `Output` 为 400 个 `"x"`；断言只返回后 3 条工具、`Input` 被压成单行、`OutputTail` 为最后 300 个 `x`，且整个 JSON 不含 `"assistant secret prose"`；无活动 run 的任务返回 `Reason=="no active run"`。
- `TestTaskListBudget`：20 个任务标题各 60 个中文字符，`json.Marshal(list)` 长度 ≤ 4096；返回的每个 task 都有 `task_id`；发生裁剪时 `HasMore==true`。
- `TestTaskIDStableAcrossClear`：对任务执行 `/new` 后 `kernel_session_id` 为空，但 `GetTaskDetail("id")` 仍使用同一个 `task_id` 并返回 `Title`。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/service -run 'TestListTasks|TestTaskDetail|TestTaskListBudget|TestTaskIDStable' -v`
Expected: FAIL（类型/方法未定义）。

- [ ] **Step 3: Implement**

- `service.go`：`Service` 增加 `unreachable map[int64]struct{}`（`New` 初始化）；`sessionState` 增加 `lastActivityAt time.Time`；在 `handleAgentEvent`（定位到 session 后）、`launchPrompt`、`finishRun` 和 prompt 接受处更新 `lastActivityAt`。
- `tasks.go`：实现上述 DTO、错误、`taskSummary`（复用同一逻辑给 list/detail 和 Task 3 的 `SendToTask` 快照）、`ListTasks`、`GetTaskDetail`、预算裁剪；`waiting_approval` 通过 `s.approvalsMu`/`s.formsMu` 扫描 pending 且 `resolved==false` 的条目（不得在持有 `sess.mu` 时扫描）。
- `queue.go`：`preparePrompt` 返回的 `titleText` 在 `startPrompt` 被接受后写入 session 标题（`oneLine(titleText, 60)` + `store.SetSessionTitle`，失败只记 warn 不阻断）；同时刷新 `lastActivityAt`。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/service`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/service
git commit -m "feat(service): add task list and detail read model"
```

---

### Task 3: `send_to_task` — reuse queue path, provenance, unreachable

**Files:**
- Modify: `internal/service/tasks.go`
- Modify: `internal/service/queue.go`
- Modify: `internal/service/runs.go`
- Modify: `internal/service/service.go`
- Test: `internal/service/task_control_test.go`
- Test: `internal/service/service_test.go`（给 `fakeChannel` 增加 `sendErr error`）

**Interfaces:**
- Consumes: Task 2 的 `TaskSummary`/`taskSummary`、现有 `startPrompt`、`preparePrompt`、`launchPrompt`、`queueAck`、`buildOutbound`。
- Produces:
  - `promptOrigin` 增加 `promptFromAgent`；`runState` 增加 `agentOrigin bool`
  - `ErrTaskQueueFull`、`ErrTaskCompacting`
  - `type SendResult struct { TaskID string `json:"task_id"`; Queued int `json:"queued"`; RunStatus string `json:"run_status"` }`
  - `func (s *Service) SendToTask(ctx context.Context, taskID, text string) (SendResult, error)`
  - 标记常量 `agentSourceMarker = "【AI 转达】"`

语义固定：
- `SendToTask`：`parseTaskID` → `store.GetSessionByID`（无行/非法 → `ErrTaskNotFound`）；`ArchivedAt != nil` → `ErrTaskArchived`；在 `unreachable` 集合 → `ErrTaskUnreachable`；空文本 → `ErrTaskEmptyText`；补全 `domain.Inbound`（platform/user_id/chat_id/thread_id 来自行）后调用 `startPrompt(ctx, in, text, promptFromAgent)`。
- 对 `promptFromAgent`：`startPrompt` 的忙路径照旧入队（最多 20），队满时返回 `ErrTaskQueueFull`（不新增队条目）；压缩中返回 `ErrTaskCompacting`；`promptFailed` 返回 error 而不是吞掉；`launchPrompt` 中频道 `Send` 失败返回 `ErrTaskUnreachable`；`SendToTask` 收到 `ErrTaskUnreachable` 或缺 channel 时把 session id 加入 `s.unreachable` 并返回错误。
- 来源标记：`promptFromAgent` 的进度卡片、排队回执、最终 outbound 正文前缀均为 `【AI 转达】`；人工消息不加。队列/停止语义不变。
- `queueAck` 文本由调用处按 origin 加前缀；`buildOutbound` 在 `run.agentOrigin` 时把 `agentSourceMarker` 加在正文最前（保留原有标题/工具/footer 逻辑）。

- [ ] **Step 1: Write failing tests**

`service_test.go` 的 `fakeChannel` 增加 `sendErr error`，`Send` 在设置时返回零 ref + `sendErr`。在 `task_control_test.go` 增加：
- `TestSendToTaskStartsIdleTask`：空闲目标任务，`SendToTask` 返回 `TaskID`；断言 `fa.prompts` 包含原始 `text`、进度消息 `Text` 含 `【AI 转达】`、任务状态为 running。
- `TestSendToTaskQueuesWhenBusy`：目标任务有活动 run；`SendToTask` 后队列长度 1，回执 `Text` 含 `【AI 转达】`；触发 `EventIdle` 后队列泵出第二条 prompt，证明复用现有 FIFO。
- `TestSendToTaskQueueFull`：直接填满 20 条队列后调用，返回 `errors.Is(err, ErrTaskQueueFull)`，队列仍为 20，无新 run。
- `TestSendToTaskCompacting`：目标任务 `compacting=true`，返回 `ErrTaskCompacting`，不产生队列/run。
- `TestSendToTaskRejectsArchivedAndUnreachable`：归档任务返回 `ErrTaskArchived`；空闲任务但 `fc.sendErr = errors.New("bot was kicked")` 时 `SendToTask` 返回 `ErrTaskUnreachable`，随后再次调用仍直接返回 `ErrTaskUnreachable`，默认 `ListTasks` 不含它。
- `TestAgentOriginMessagesTagged`：AI 投递的进度、排队回执、最终 outbound 都含 `【AI 转达】`；人工 `Handle` 的消息不含。
- `TestSendToTaskReusesExistingQueueBehaviors`：忙时入队、`/stop` 清队列、上限 20 与人工路径一致（可在现有 queue 测试断言上复用新增断言）。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/service -run 'TestSendToTask|TestAgentOriginMessagesTagged' -v`
Expected: FAIL（方法/常量未定义）。

- [ ] **Step 3: Implement**

- `tasks.go`：新增 `SendToTask`、错误与快照 helper；channel 缺失视为不可达并 mark。
- `queue.go`：`startPrompt` 的队满分支对 `promptFromAgent` 返回 `ErrTaskQueueFull`（保留原有队满提示发送）；`compactingPrompt` 增加 `promptFromAgent` → `ErrTaskCompacting`；排队回执对 agent origin 加标记。
- `runs.go`：`launchPrompt` 对 agent origin 的进度文本加标记、设置 `run.agentOrigin`，频道 Send 失败时返回 `ErrTaskUnreachable` 包装；`promptFailed` 对 `promptFromAgent` 返回 error；`buildOutbound` 加来源前缀。
- 不要再建第二条提交/排队路径；所有入队/启动都走 `startPrompt`。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/service`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/service
git commit -m "feat(service): send messages to other tasks via existing queue"
```

---

### Task 4: `stop_task` and `archive_task`

**Files:**
- Modify: `internal/service/tasks.go`
- Test: `internal/service/task_control_test.go`

**Interfaces:**
- Consumes: Task 1 `ArchiveSession`/`GetSessionByID`、现有 `stopSessionResult`、`sessionFor`。
- Produces:
  - `ErrTaskBusy`、`ErrTaskStopUnconfirmed`
  - `type StopResult struct { TaskID string `json:"task_id"`; Stopped bool `json:"stopped"`; Cleared int `json:"cleared"`; KernelConfirmed bool `json:"kernel_confirmed"` }`
  - `func (s *Service) StopTask(ctx context.Context, taskID string) (StopResult, error)`
  - `type ArchiveResult struct { TaskID string `json:"task_id"`; Archived bool `json:"archived"` }`
  - `func (s *Service) ArchiveTask(ctx context.Context, taskID string) (ArchiveResult, error)`

语义固定：
- `StopTask`：加载 session 行并以现有 `sessionFor` 取得状态；调用 `stopSessionResult(ctx, sess)`。`errStopStarting` 或 abort 错误都返回 `fmt.Errorf("%w: %v", ErrTaskStopUnconfirmed, err)`；成功返回 `Stopped=res.stopped`、`Cleared=res.cleared`、`KernelConfirmed=res.stopped`。内核未确认时 run/队列保持原状。
- `ArchiveTask`：任务不存在返回 `ErrTaskNotFound`；已归档幂等返回 `Archived=true`；存在 run、`starting`、`preparing>0`、非空队列或 `isCompacting()` 时返回 `ErrTaskBusy`；否则 `store.ArchiveSession(ctx, id, time.Now())`，更新内存 `row.ArchivedAt`，返回 `Archived=true`。归档不停止任务、不删行。
- `ArchiveTask` 不清除 queue（busy 时已拒绝）；归档任务从默认列表消失，`SendToTask` 返回 `ErrTaskArchived`。

- [ ] **Step 1: Write failing tests**

在 `task_control_test.go` 增加：
- `TestStopTaskReusesConfirmedStop`：目标任务有活动 run + 1 条队列；`StopTask` 返回 `Stopped=true`、`KernelConfirmed=true`、`Cleared=1`；run 以 `aborted` 收尾，队列清空，`fa.aborts` 记录 kernel id。
- `TestStopTaskAbortUnconfirmedFails`：`fa.abortErr = errors.New("kernel timeout")`；`StopTask` 返回 `errors.Is(err, ErrTaskStopUnconfirmed)`；run 仍在运行、队列保留、无 finish 更新。
- `TestStopTaskWhileStartingFails`：`sess.starting=true` 时返回 `ErrTaskStopUnconfirmed`，队列保留。
- `TestArchiveTaskRejectsBusyAndHidesList`：活动 run/队列/starting 时 `ArchiveTask` 返回 `ErrTaskBusy` 且 `ArchivedAt==nil`；结束后归档成功；默认 `ListTasks` 不含、`IncludeArchived=true` 含；`SendToTask` 返回 `ErrTaskArchived`；再次 `ArchiveTask` 返回 `Archived=true`。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/service -run 'TestStopTask|TestArchiveTask' -v`
Expected: FAIL。

- [ ] **Step 3: Implement**

在 `tasks.go` 增加 `ErrTaskBusy`/`ErrTaskStopUnconfirmed`、`StopTask`、`ArchiveTask` 及结果类型；复用 `stopSessionResult`，不复制中止逻辑；检查活跃状态时持有 `sess.mu` 并在锁外调用 store。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/service`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/service
git commit -m "feat(service): stop and archive tasks via existing lifecycle"
```

---

### Task 5: Config token + HTTP control plane + main wiring

**Files:**
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`
- Create: `internal/httpapi/tasks.go`
- Modify: `internal/httpapi/server.go`
- Test: `internal/httpapi/server_test.go`
- Modify: `cmd/workbench/main.go`

**Interfaces:**
- Consumes: Task 2–4 的 service 方法、类型与错误；现有 `httpapi.Server`。
- Produces:
  - `config.Workbench.MCPToken string`（环境变量 `WORKBENCH_MCP_TOKEN`）
  - `func config.GenerateToken() (string, error)`（crypto/rand 32 字节 hex）
  - `type TaskController interface`（方法精确匹配 Task 2–4 的 `ListTasks`、`GetTaskDetail`、`SendToTask`、`StopTask`、`ArchiveTask`）
  - `func httpapi.New(addr string, log *slog.Logger, st *store.Store, ag agent.Agent, tasks TaskController, token string) *Server`
  - HTTP 错误体 `{"code":"...","error":"..."}`

端点（仅 `/api/v1/tasks*` 需要 `Authorization: Bearer <token>`，使用 `subtle.ConstantTimeCompare`；`/healthz`、`/readyz`、现有只读端点不变）：
- `GET /api/v1/tasks?state=&query=&limit=&include_archived=` → `TaskList`；`state` 只接受 ``/`active`/`all`，`limit` 非整数或 <1 → 400，`include_archived` 非 bool → 400。
- `GET /api/v1/tasks/{id}` → `TaskDetail`；未找到 404。
- `POST /api/v1/tasks/{id}/prompt` body `{"text":"..."}`；空文本 400；成功返回 `SendResult`。
- `POST /api/v1/tasks/{id}/stop` → `StopResult`。
- `POST /api/v1/tasks/{id}/archive` → `ArchiveResult`。
- 错误映射：`ErrTaskNotFound`→404 `not_found`；`ErrTaskArchived`→410 `archived`；`ErrTaskUnreachable`→410 `unreachable`；`ErrTaskQueueFull`→409 `queue_full`；`ErrTaskBusy`→409 `busy`；`ErrTaskStopUnconfirmed`→409 `stop_unconfirmed`；`ErrTaskCompacting`→503 `compacting`；`ErrTaskEmptyText`/参数错→400 `bad_request`；其余 500 `internal`。
- `main.go`：`cfg.Workbench.MCPToken` 为空时调用 `config.GenerateToken()` 并记一条不含 token 的 warn；把 token 传给 `httpapi.New(..., svc, token)`。

- [ ] **Step 1: Write failing tests**

- `config_test.go`：`TestLoadMCPToken` 设置 `WORKBENCH_MCP_TOKEN=abc` 断言读入；`TestGenerateToken` 断言两次生成非空、长度 64、不同。
- `httpapi/server_test.go`：用实现 `TaskController` 的 fake 写测试（`httptest.NewRecorder` 调用 `srv` handler，或通过 `httptest.NewServer`）：
  - `TestTasksRequireBearerToken`：无头/错 token → 401，且 task controller 未被调用；正确 token → 200；`/healthz` 无 token 仍 200。
  - `TestTasksListParamsAndResponse`：断言 query 被映射为 `TaskFilter{State:"all", Query:"queue", Limit:5, IncludeArchived:true}`，响应 JSON 含 `tasks`/`has_more`。
  - `TestTasksDetailNotFoundAndPromptValidation`：404 `not_found`；空 `text` 400；非法 limit/state → 400。
  - `TestTasksErrorStatusMapping`：表驱动覆盖 `ErrTaskArchived`(410)、`ErrTaskUnreachable`(410)、`ErrTaskQueueFull`(409)、`ErrTaskBusy`(409)、`ErrTaskStopUnconfirmed`(409)、`ErrTaskCompacting`(503) 的状态码和 `code`。
  - `TestTasksArchiveRoute`：`POST /api/v1/tasks/7/archive` 调用 `ArchiveTask(ctx, "7")`。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/config ./internal/httpapi -run 'TestLoadMCPToken|TestGenerateToken|TestTasks' -v`
Expected: FAIL（字段/类型未定义）。

- [ ] **Step 3: Implement**

`config.go` 增加字段与读取、`GenerateToken`；`httpapi/server.go` 扩展 `Server` 保存 `tasks`/`token`，注册新路由并加鉴权包装；`tasks.go` 实现 handler、参数解析、JSON 编解码与错误映射；`main.go` 更新 `httpapi.New` 调用与 token 生成（token 值绝不写日志）。保留 `GET /api/v1/sessions` 的既有行为。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/config ./internal/httpapi`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/config internal/httpapi cmd/workbench/main.go
git commit -m "feat(httpapi): expose token-protected task control endpoints"
```

---

### Task 6: MCP stdio server, HTTP client, `mcp-serve` subcommand

**Files:**
- Create: `internal/mcpserver/server.go`
- Create: `internal/mcpserver/client.go`
- Create: `internal/mcpserver/server_test.go`
- Create: `internal/mcpserver/client_test.go`
- Modify: `cmd/workbench/main.go`

**Interfaces:**
- Consumes: Task 5 的 HTTP 端点与 token。
- Produces:
  - `type ListArgs struct { State, Query string; Limit int; IncludeArchived bool }`
  - `type API interface { ListTasks(context.Context, ListArgs) (json.RawMessage, error); TaskDetail(context.Context, string) (json.RawMessage, error); SendToTask(context.Context, string, string) (json.RawMessage, error); StopTask(context.Context, string) (json.RawMessage, error); ArchiveTask(context.Context, string) (json.RawMessage, error) }`
  - `func NewHTTPClient(baseURL, token string, httpClient *http.Client) *HTTPClient`（实现 `API`）
  - `func Run(ctx context.Context, in io.Reader, out io.Writer, api API, log *slog.Logger) error`
  - `mcp-serve` 子命令：`workbench mcp-serve [--addr host:port] [--token token]`；默认 addr 取 `WORKBENCH_LISTEN` 否则 `127.0.0.1:8090`，默认 token 取 `WORKBENCH_MCP_TOKEN`，空 token 直接报错退出；不读配置/数据库。

MCP 工具定义（stdout 只能写 JSON-RPC，日志用 `slog.NewJSONHandler(os.Stderr, ...)`）：
- `list_tasks`：可选 `state`（enum `active`/`all`）、`query`、`limit`（1..50）、`include_archived`；工具 description 明确“仅用户明确询问当前任务情况时调用，禁止轮询”。
- `task_detail`：必填 `task_id`。
- `send_to_task`：必填 `task_id`、`text`（非空）。
- `stop_task`：必填 `task_id`。
- `archive_task`：必填 `task_id`。

协议与预算：
- 逐行 JSON-RPC 2.0；处理 `initialize`（回显请求 `protocolVersion` 或 `"2024-11-05"`，`capabilities.tools`、`serverInfo`）、`notifications/initialized`（通知不回响应）、`ping`、`tools/list`、`tools/call`；未知方法返回 JSON-RPC `-32601`，坏 JSON 返回 `-32700`；通知（无 id）不回包。
- `tools/call` 成功返回 `{"content":[{"type":"text","text":"<原始 JSON>"}],"isError":false}`；参数非法/API 错误返回 `isError:true` 与错误文本（HTTP 错误解析 `{"code","error"}` 格式化为 `code: error`）；响应超过 `maxToolBytes = 4096` 时返回 `isError:true`（`"response exceeds 4096 byte budget"`），不得静默截断。
- 每次工具调用日志只记录 `tool`、`duration_ms`、`bytes`，不得记录 `text`、`query` 或响应正文。
- `HTTPClient` 设置 `Authorization: Bearer <token>`；`ListTasks` 映射 query（`state`、`query`、`limit`、`include_archived`）；`SendToTask` POST `{"text":...}`；限制读取响应体大小；`http.Client` 超时由调用方 context 控制。
- `cmd/workbench`：在 `config.Load()` 之前检测 `os.Args[1] == "mcp-serve"`，走独立 `runMCPServe`；正常 `workbench` 行为不变。

- [ ] **Step 1: Write failing tests**

- `server_test.go`：
  - `TestRunInitializeAndToolsList`：向 `Run` 输入 `initialize` + `tools/list` 两行 JSON，断言响应 id 匹配、工具名集合恰为 5 个且 schema 必填字段正确。
  - `TestRunToolCallPassesArgumentsAndLogsWithoutText`：fake API 记录调用并返回 `{"ok":true}`；发送 `tools/call` `send_to_task` `{"task_id":"7","text":"秘密正文"}`；断言 API 收到参数、输出是合法 JSON-RPC 且 `isError=false`；捕获 stderr logger 输出，断言不含 `秘密正文` 和 token。
  - `TestRunToolErrors`：未知工具、缺 `task_id`、空 `text`、API 返回错误 → 均得到 `isError:true` 的工具结果（或参数错误），且不 panic。
  - `TestRunRejectsOversizedResponse`：fake API 返回 5000 字节 JSON，断言 `isError:true` 且文本含预算错误。
- `client_test.go`：
  - `TestHTTPClientMapsStatusAndBearer`：`httptest.Server` 断言 `Authorization: Bearer tok`、`GET /api/v1/tasks?state=all&query=q&limit=5&include_archived=true`、`POST /api/v1/tasks/7/prompt` body `{"text":"hi"}`；对 409/410/503 返回解析后的错误，错误文本含 code。
  - `TestHTTPClientArchiveAndStop`：断言对应路径/方法。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/mcpserver -v`
Expected: 编译失败（包不存在）。

- [ ] **Step 3: Implement**

实现 `client.go`（HTTP 调用与错误类型）、`server.go`（scanner + JSON-RPC 分发 + 工具 schema/参数校验/预算/日志）和 `cmd/workbench` 的子命令分发；`Run` 在 `in` EOF 时正常返回。`mcp-serve` 使用独立的 stderr JSON logger，不调用 `logging.Setup`（它写 stdout）。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/mcpserver ./cmd/workbench`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/mcpserver cmd/workbench
git commit -m "feat(mcp): add stdio MCP server for cross-task controls"
```

---

### Task 7: Kernel MCP configuration injection

**Files:**
- Create: `internal/mcpserver/config.go`
- Create: `internal/mcpserver/config_test.go`
- Modify: `internal/agent/claudecode/client.go`
- Modify: `internal/agent/claudecode/client_test.go`
- Modify: `internal/agent/factory/factory.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `cmd/workbench/main.go`
- Modify: `workspace/opencode.json`
- Modify: `deploy/workbench.env.example`

**Interfaces:**
- Consumes: Task 5 token、Task 6 `mcp-serve` 子命令。
- Produces:
  - `config.ClaudeCode.MCPConfig string`（运行时字段，非环境变量）
  - `claudecode.Config.MCPConfig string`；`promptArgs` 在非空时追加 `--mcp-config <JSON>`
  - `func mcpserver.ClaudeMCPConfig(executable, addr, token string) (string, error)`，返回
    `{"mcpServers":{"workbench":{"command":"<executable>","args":["mcp-serve","--addr","<addr>"],"env":{"WORKBENCH_MCP_TOKEN":"<token>"}}}}`
  - `main.go` 在 `factory.New` 前用 `os.Executable()`、`cfg.Workbench.Listen`、token 生成 MCP 配置并赋给 `cfg.Agent.ClaudeCode.MCPConfig`；若 `os.Executable()` 失败则返回错误。

OpenCode 配置（`workspace/opencode.json`，与 `opencode.service` 共用 `/etc/workbench/env`）：
```json
"mcp": {
  "servers": {
    "workbench": {
      "type": "local",
      "command": ["/usr/local/bin/workbench", "mcp-serve"],
      "environment": {
        "WORKBENCH_MCP_TOKEN": "{env:WORKBENCH_MCP_TOKEN}",
        "WORKBENCH_LISTEN": "{env:WORKBENCH_LISTEN}"
      }
    }
  }
}
```
`deploy/workbench.env.example` 增加 `WORKBENCH_MCP_TOKEN=replace-with-a-long-random-token` 注释：workbench 与 opencode 共用；不写入日志；轮换后重启两个服务。

- [ ] **Step 1: Write failing tests**

- `internal/mcpserver/config_test.go`：`TestClaudeMCPConfig` 解析返回 JSON，断言 command/args/env 值正确，token 只在 env 中。
- `internal/agent/claudecode/client_test.go`：`TestPromptInjectsMCPConfig` 用现有 `FAKE_CLAUDE_ARGS_FILE` 与 `newFakeClient(t, "text", Config{MCPConfig: <json>})`，断言 args 文件含 `--mcp-config` 且后一项解析回同一 JSON；`compact` 不带该参数（只断言 prompt 参数即可）。
- `internal/config/config_test.go`：`TestWorkspaceOpenCodeConfigHasMCP` 读取 `../../workspace/opencode.json`，断言 `mcp.servers.workbench.type == "local"`、command 含 `workbench` 与 `mcp-serve`、env 使用 `{env:WORKBENCH_MCP_TOKEN}`。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/mcpserver ./internal/agent/claudecode ./internal/config -run 'TestClaudeMCPConfig|TestPromptInjectsMCPConfig|TestWorkspaceOpenCodeConfig' -v`
Expected: FAIL。

- [ ] **Step 3: Implement**

增加配置字段与生成函数；`claudecode.Client` 保存 `mcpConfig`，`promptArgs` 追加 `--mcp-config`；`factory.New` 传递；`main.go` 组装；更新 `workspace/opencode.json` 与 env example。真实内核探活（R1/R2）留部署验收：用带 `.mcp.json`/`opencode.json` 的 headless 会话询问可用工具，应看到 5 个 `workbench` 工具；若 OpenCode 版本配置形状不符，只改配置结构并记录到 `CLAUDE.md`，不改工具层。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/agent/... ./internal/config ./internal/mcpserver`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/mcpserver/config.go internal/mcpserver/config_test.go internal/agent/claudecode internal/agent/factory internal/config/config.go cmd/workbench/main.go workspace/opencode.json deploy/workbench.env.example
git commit -m "feat(agent): inject workbench MCP config into kernels"
```

---

### Task 8: Telegram forum topic as task identity

**Files:**
- Modify: `internal/channel/telegram/telegram.go`
- Modify: `internal/channel/telegram/files.go`（如发送文件路径需要设置 thread）
- Test: `internal/channel/telegram/telegram_test.go`

**Interfaces:**
- Consumes: `domain.Inbound.ThreadID`、`domain.ChatRef.ThreadID`。
- Produces: 所有入站消息/回调填充 `ThreadID`；所有出站 `Send` 将 `ChatRef.ThreadID` 转为 Telegram `MessageThreadID`。

- [ ] **Step 1: Write failing tests**

在 `telegram_test.go` 增加：
- `TestDispatchPreservesMessageThreadID`：构造 `tgbotapi.Update`，`Message.MessageThreadID = 42`，调用 `bot.dispatch`（文本消息、`api=nil` 即可），handler 捕获到 `Inbound.ThreadID == "42"`；再测回调 `CallbackQuery.Message.MessageThreadID = 7` 时 `Inbound.ThreadID == "7"`。
- `TestSendUsesMessageThreadID`：用 httptest 假 Bot API 捕获请求 JSON，`bot.Send` 传 `ChatRef{Platform: "telegram", ChatID: "123", ThreadID: "42"}`，断言请求体含 `"message_thread_id":42`；空 `ThreadID` 时该字段不出现（或为 0）。

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/channel/telegram -run 'TestDispatchPreservesMessageThreadID|TestSendUsesMessageThreadID' -v`
Expected: FAIL（ThreadID 未填充/未发送）。

- [ ] **Step 3: Implement**

`dispatch` 的消息与 callback 分支用 `strconv.Itoa` 填充 `ThreadID`（仅 `MessageThreadID > 0`）；`Send` 构造 `tgbotapi.NewMessage`/文件消息时设置 `MessageThreadID`（解析失败返回明确错误，不回退到主频道）；保持非 topic 聊天行为不变。

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/channel/telegram`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/channel/telegram
git commit -m "feat(telegram): route forum topics as separate tasks"
```

---

### Task 9: Contracts, docs, and full verification

**Files:**
- Modify: `README.md`
- Modify: `CLAUDE.md`
- Test/Verify: 全仓库

**Interfaces:**
- Consumes: Tasks 1–8。
- Produces: 文档与既有不变量同步；最终验证通过。

- [ ] **Step 1: Update documentation**

在 `CLAUDE.md` 记录：
- 架构/契约：`internal/mcpserver`（stdio JSON-RPC、5 个工具、4 KB 预算、日志 stderr、无正文）、`internal/httpapi` 的 `/api/v1/tasks` 端点与 Bearer token、`sessions.title/archived_at`、`promptFromAgent` 来源标记、`unreachable` 内存集合、列表过滤/排序/stalled 5 分钟/24 小时窗口、`stop_task` 必须内核确认。
- 任务粒度与 Telegram topic `MessageThreadID`；`send_to_task` 复用 `startPrompt` 队列语义；不做 mailbox/共享任务列表/lead-worker/transcript 工具/tag 分组/真删除。
- Claude Code `--mcp-config` 注入与 OpenCode `workspace/opencode.json` MCP 配置、`WORKBENCH_MCP_TOKEN` 轮换方式。
- 测试说明更新（新增 `tasks_test.go`、`task_control_test.go`、`httpapi/server_test.go`、`internal/mcpserver` 测试）。
在 `README.md` 补充 MCP 工具、`/tasks` 无（如果未实现则不写）、env token、OpenCode 重启说明。

- [ ] **Step 2: Run formatting, vet, race tests**

Run: `gofmt -l .`（预期仅无输出；不要改 `scripts/weather-notify.sh`）
Run: `go vet ./...`
Run: `go test -race ./...`
Expected: 全绿。

- [ ] **Step 3: Manual smoke for MCP stdout cleanliness**

Run:
```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoke","version":"1"}}}' | ./bin/workbench mcp-serve --token test-token --addr 127.0.0.1:1
```
（先 `make build`）Expected: stdout 只有一行合法 JSON-RPC `result`，没有日志；stderr 可以为空或日志；命令不读取数据库/配置。真实内核 MCP 加载按 Task 7 的 R1/R2 验收步骤由部署环境验证，不在单元测试中依赖网络/真实 Claude/OpenCode。

- [ ] **Step 4: Commit**

```bash
git add README.md CLAUDE.md
git commit -m "docs: document cross-session task scheduling"
```

---

## 自检（写完计划后）

- **Spec 覆盖**：§5.1 工具/预算（Task 2/6）；§5.2 只推不拉（工具 description Task 6）；§5.3 复用提交/停止与来源标记（Task 3/4）；§5.4 过滤/排序/stalled（Task 2）；§5.5 生命周期/归档/unreachable（Task 1/2/3/4）；§6.2 HTTP 契约（Task 5）；§7 注入/token（Task 5/7）；§8 阶段（对应任务）。
- **类型一致**：`TaskFilter`/`TaskList`/`TaskSummary`/`TaskDetail`/`SendResult`/`StopResult`/`ArchiveResult` 与 `TaskController`、HTTP、MCP API 使用同一组签名。
- **Review Focus**：每条均在对应任务有测试；实际实现时若发现 `task_detail` 的工具输出仍可能含敏感正文，按硬规则收紧为仅工具名/状态/输入单行摘要。
