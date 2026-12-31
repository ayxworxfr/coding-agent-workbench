# 消息排队与 Steer 设计

日期：2026-12-31
状态：待评审

## 1. 目标

- 同一会话已有任务在执行时，用户继续发送普通消息不再被拒绝，而是进入内存 FIFO 队列，当前任务结束后按顺序执行。
- 支持显式 `/steer <内容>`：在任务执行中把补充要求交给内核，让模型在当前 turn 的下一次处理机会吸收，不新建 workbench run、不新建进度卡片。
- 两个后端都支持 steer：OpenCode 使用 v2 原生 `delivery: "steer"`；Claude Code 使用 `--input-format stream-json` 的多消息输入与队列语义。
- 保证顺序、不丢消息、不重复启动 run；`/stop`、调度器、`send_file` 重试、压缩、审批/表单等既有行为保持清晰可预测。

## 2. 非目标与约束

- 不改 SQLite 表结构；队列是进程内状态，重启后清空，和当前活动 run 一样由启动清理流程处理。
- 不改调度器重试时窗（15 分钟 / 每 2 分钟）；调度器在会话忙（含队列非空）时仍返回 `ErrSessionBusy`，不进入用户队列。
- 压缩期间继续拒绝普通消息；不把消息排到压缩后面。
- 命令不排队。命令总是立即处理，除非命令本身要求空闲。
- 日志不输出消息正文、token 或 API key。
- 现有 Agent port、OpenCode/Claude Code 契约和通道渲染不变量全部保留。

## 3. 用户可见语义

| 场景 | 行为 |
|---|---|
| 空闲时发送文字/文件 | 和现在一样立即创建 run、发送进度卡片并执行 |
| 忙时发送普通消息 | 进入 FIFO 队列；回复 `已加入排队（第 N 条），当前任务完成后会按顺序处理。`；轮到时新建 run 和卡片 |
| 队列已满（上限 20 条） | 拒绝并提示 `排队消息已达上限（20 条），请等待当前任务完成或发送 /stop。`，不落队列 |
| 执行中 `/steer <内容>` | 调用后端 steer；成功回复 `已插入当前任务。`；消息进入当前 run，不新建卡片 |
| 空闲时 `/steer <内容>` | 当作普通任务立即执行 |
| `/steer` 不支持、当前刚结束或调用失败 | 把消息放到队列最前并回复原因；队列满时提示失败，不静默丢弃 |
| `/queue` | 列出排队消息（序号 + 单行摘要）；空队列回复 `没有排队消息。` |
| `/queue clear` | 清空队列但不停当前任务，回复清空条数 |
| `/stop` 有活动 run | 中止内核；只有中止被内核确认后，才停止当前 run 并清空队列，回复包含清空条数 |
| `/stop` 中止未被确认 | 保持 run 和队列不变，回复 `停止请求未能确认...` |
| `/stop` 无活动 run 但有队列 | 清空队列并回复清空条数 |
| `/status` | 除现有字段外显示队列条数 |
| 忙时 `/new` `/clear` `/compact` `/cwd` | 继续拒绝，队列非空也视为忙，避免丢弃排队消息 |

`/steer` 和 `/queue` 是命令，必须带文字参数时保留参数中的换行和空格；`/steer` 不支持附带文件（当前命令带文件会走普通消息路径，保持既有行为）。

## 4. 服务内部模型

### 4.1 预处理后的消息 job

入队前把消息变成可独立启动的 job，避免延迟执行时再访问已失效的入站上下文：

```go
type promptJob struct {
    in         domain.Inbound // 只保留平台/用户/chat/thread 等回复路由
    origin     promptOrigin
    promptText string         // 已拼接文件路径、send_file 提示、工作目录
    titleText  string
    queuedAt   time.Time
}
```

- 文件在入队时通过现有 `saveInboundFiles` 下载到工作目录；下载失败直接向用户报错，不建队列项。
- `promptText` 用现有 `buildPromptText` 生成，因此排队消息和直接消息的提示词一致。
- 队列项不保留 `InboundFile.Open` 闭包，避免延迟执行时使用已过期的回调上下文。
- `promptQueue` 是一个小的值语义集合（`len/push/pushFront/pop/clear/snapshot`），**不自己加锁**，统一由 `sessionState.mu` 保护；这样 run、queue、starting、stopping 的判断可以原子完成。

### 4.2 状态与会话生命周期

`sessionState` 增加：

```go
queue       promptQueue
stopPending bool
```

`runState` 增加 steer 状态（见第 5 节）：

```go
steerInFlight    int
steerAwaiting    int
deferredTerminal *terminalState
steerTimer       *time.Timer
```

提交路径：

1. `startPrompt` 先做调度器/send_file 重试的忙判断（保持原语义），再 `preparePrompt` 生成 job。
2. 持 `sess.mu` 决定：
   - 空闲、无 `starting`、队列为空且不在停止中：设置 `starting=true`，直接 `launchPrompt`。
   - 否则用户消息：检查容量后入队并回复位置；随后尝试 `pumpQueue`（覆盖极短的刚结束窗口）。
   - 调度器返回 `ErrSessionBusy`；`send_file` 重试记日志并跳过。
3. `launchPrompt` 拥有 `starting` 的所有权；成功创建 run 后 run 接管会话。启动失败时在释放 `starting` 后触发 `pumpQueue`，避免队列卡死。
4. `finishRun` 清理当前 run 后触发 `pumpQueue`；启动下一个 job 用服务生命周期 context 起 goroutine，不阻塞事件循环。
5. `pumpQueue` 在同一把锁内检查 `run == nil && !starting && !stopPending && !compacting && queue 非空`，弹出队首并置 `starting=true`，保证同一会话最多一个 run。

队列消息启动后就是普通 run：独立卡片、独立 `RunTimeout`、正常的审批/表单、`send_file` 和统计。当前 run 错误或超时结束时队列继续执行；只有用户 `/stop` 会清空队列。

## 5. Steer 抽象与后端实现

### 5.1 Agent port

新增可选接口与错误：

```go
var ErrSteerUnsupported = errors.New("kernel does not support steering")
var ErrNoActiveTurn = errors.New("kernel has no active turn to steer")

type Steerer interface {
    Steer(ctx context.Context, session Session, text string) error
}
```

新增规范化事件：

```go
EventSteerDelivered = "session.steer.delivered"
```

`Agent` 主接口不变，后端不能 steer 时只需不实现 `Steerer` 或返回 `ErrSteerUnsupported`。

### 5.2 OpenCode

- v2 `Steer` 调 `POST /api/session/{id}/prompt`，body 为 `{"text": ..., "delivery": "steer"}`。1.x 返回 `ErrSteerUnsupported`。
- `session.inbox.delivered` 规范化为 `EventSteerDelivered`（普通 prompt 也可能触发，服务只在有等待中的 steer 时递减计数，其余当活动事件处理）。
- 若 steer 到达时当前 execution 刚好结束，OpenCode 会把消息保留在 inbox 或唤醒下一次执行；服务用延迟终态 + grace 兜底，不把 run 过早结束。

### 5.3 Claude Code

继续使用每轮一个子进程，但允许在 turn 运行期间往同一进程续写 user frame：

- `Steer` 找到活动 `runningPrompt`，持 `steerMu` 检查未进入 `finishing`，写入带 `uuid` 的 stream-json user frame，并记录到 `pendingSteers`；写失败或没有活动进程返回 `ErrNoActiveTurn`（无此能力时返回 `ErrSteerUnsupported`）。
- 解析 `result` 的 `queued_turn_count` 与 `user_message_uuids`。
- `runPrompt` 收到结果时：
  - 把 `user_message_uuids` 中匹配的 steer 标为 delivered，发 `EventSteerDelivered`；
  - 若仍有 `pendingSteers` 或 `queued_turn_count > 0`，**不关闭 stdin、不发终态事件**，继续读下一个 turn 的事件；同一个 workbench run 持续接收输出；
  - 否则标记 `finishing`，关闭 stdin，按现有逻辑等进程退出后发终态事件。
- `Steer` 与结果处理通过 `steerMu` 串行，保证不会把消息写进已决定退出的进程。
- `Abort` 仍杀整个进程组；未消费的 steer 随进程结束，由服务 `/stop` 清空队列并结束 run。

### 5.4 服务端 steer 状态机

- 发起 `Steer` 前持 `sess.mu` 确认 `sess.run == run && !run.final`，`run.steerInFlight++`，释放锁后调用后端。
- 终态事件（`EventIdle`、`EventStatus idle`、`EventRunError`、`EventStepFailed`、`EventInterrupted`）统一经 `deferOrFinish`：
  - 若 `steerInFlight > 0 || steerAwaiting > 0`，记录 `deferredTerminal` 并延后结束，不发最终卡片、不启动队首；
  - 否则正常 `finishRun`。
- 后端返回成功后 `steerInFlight--`、`steerAwaiting++`；若已有 `deferredTerminal`，启动 `steerGrace`（默认 10 秒，测试可注入）定时器。
- 收到 `EventSteerDelivered`：活动标记、`steerAwaiting--`、清除 `deferredTerminal` 和定时器，等待该次执行后续真正的 idle。
- 其他模型活动事件（文本/工具/prompted 等）到达时也清除 `deferredTerminal`，避免把旧 execution 的 idle 当成新执行结束。
- grace 到期仍无交付/活动：记警告并按 `deferredTerminal` 结束 run，防止内核丢事件导致挂到 2 小时超时。
- 后端返回错误/不支持/无活动 turn：把 job 放到**队列最前**，回复对应原因；若 `deferredTerminal` 已在等待，先放队首再按延后终态结束当前 run，保证队首消息成为下一个 run。
- `/stop` 等强制结束路径忽略 steer 等待，直接 `finishRun`；之后才返回的 steer 结果若发现 run 已因 abort 结束，则丢弃消息并回复未插入；若 run 是自然结束，则按失败回退队首。

## 6. `/stop` 与队列的原子性

`stopSession(ctx, sess) (cleared int, err error)`：

1. 持锁：若无 run：
   - 正在 `starting`：沿用 `任务正在启动，稍后再发送 /stop。`，不动队列；
   - 否则清空队列并返回条数。
2. 有 run：置 `stopPending = true` 阻止 `pumpQueue`；释放锁调用 `Abort`。
3. `Abort` 失败：清除 `stopPending`，尝试 `pumpQueue`（如果 run 在 abort 期间已经自然结束），返回错误；队列保持不变。
4. `Abort` 成功：持锁清空队列、清除 `stopPending` 并取消 steer 定时器；若 run 仍活动则 `finishRun(..., "aborted", "已被用户停止")`；若 run 已被事件循环结束则直接返回清空条数。`finishRun` 内部不启动队列（队列已空）。

停止窗口内新到的用户消息可能入队，随后被本次 `/stop` 一并清空；这是 `/stop` 的明确语义，回复必须告诉用户清空了几条。

## 7. 与其他能力的交互

- **文件**：入队时保存并拼入 `promptText`；队列项执行时不再访问入站下载回调。
- **审批/表单**：属于各自 run；排队消息在当前 run 结束、清理审批/表单后启动。steer 不修改审批/表单状态，等待用户回答时补充消息由内核决定何时吸收。
- **`send_file` 重试**：仍是当前 run 结束后的特殊 follow-up；若队列已启动下一条或会话忙则记日志跳过，保持现有行为。
- **调度器**：忙或队列非空返回 `ErrSessionBusy`，由调度器按原时窗重试；最终失败仍发一条失败通知，忙跳过仍不发消息。
- **压缩**：压缩期间普通消息和 `/steer` 都提示稍候；`/queue` 此时查询/清空允许。
- **重启**：队列不持久化；启动时沿用现有 `ResetRunningRuns` 和审批过期逻辑。已入队文件留在上传目录，由保留策略/人工清理。

## 8. 测试策略

- Agent/OpenCode：`Steer` 请求体、1.x 不支持、`session.inbox.delivered` 规范化。
- Claude Code：fake CLI 覆盖 steer 被当前 turn 吸收、steer 排队为同一进程下一 turn、无活动 turn 返回错误、结果字段解析；真实模型只在现有 opt-in E2E 中验证。
- Service：FIFO、容量上限、入队文件保存、启动失败/运行错误不卡队列、`/queue`、`/stop` abort 失败保留队列、abort 成功清空、调度器 busy、steer 成功/空闲转普通任务/不支持回退队首、steer 与 idle 竞争时延后终态、grace 超时、`/stop` 覆盖进行中的 steer。
- 全部普通测试不依赖网络、真实 Claude、OpenCode 或 bot token；并发改动跑 `go test -race ./...`。
