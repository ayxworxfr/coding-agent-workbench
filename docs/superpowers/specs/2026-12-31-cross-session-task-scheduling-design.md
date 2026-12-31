# 跨会话任务调度 方案设计

**版本** 1.0 ｜ **日期** 2026-12-31 ｜ **状态** 待评审

---

## 1 项目定义

### 1.1 产品定位

给 coding-agent-workbench 增加一层跨会话控制面：让任意一个会话里的内核，都能列出其它任务、看清某个任务当前在做什么、往指定任务投递一句话、停掉指定任务。用户的角色从「人肉路由器」变成「只在下命令和看结果时出现」。

覆盖范围：同一部署实例内的会话之间。不预设多租户、不跨机器、不做内核层面的编队协议；并行任务的组织方式（lead / worker、任务列表、相互对话）仍由内核自己的能力承担。

服务对象：单个自建用户（手机上的飞书 / Telegram），以及被当作调用方的内核 agent。

### 1.2 核心原则

| 原则 | 具体要求 |
|---|---|
| 只做内核做不到的 | 需要聊天地址、队列、审批、卡片的能力由 workbench 提供；"谁跟谁怎么协作"不得由 workbench 定义 |
| 不搬运历史 | workbench 不得把任何会话正文投递给另一个会话；跨会话的历史读取由内核用文件系统自行完成 |
| 复用既有语义 | 跨会话投递与人工发消息必须走同一条提交路径，不得新增并行、排队之外的状态 |
| 返回有预算 | 任一控制面工具的返回不得包含对话正文，体积上限 4 KB |
| 只推不拉 | 进度由被派任务的会话在收尾时主动回报，调用方不得以轮询获取进度 |
| 单写者 | 只有 workbench 进程可以写会话状态；MCP 子进程只做协议转换，不得直连数据库 |
| 默认收窄 | 列表默认只返回活跃或需要介入的任务，静默任务不得出现在默认结果中 |
| 人机可辨 | 由 AI 投递到用户聊天里的消息必须带来源标记，不得与用户输入混淆 |

### 1.3 成功标准

用户在一次对话里就能完成对多个任务的分派、观察与纠偏，全程不出现「由人复制粘贴上下文」的动作。

---

## 2 设计决策摘要

**形态**：纯 Go，不新增进程类型以外的东西——workbench 二进制新增 `mcp-serve` 子命令做 stdio↔HTTP 协议转换，控制面端点挂在现有 loopback HTTP 服务上，四个动词的实现留在 `internal/service`。

**结论**：用 MCP 门面暴露控制面动词，把「跨会话」收敛为四个工具加两列元数据；编队、任务列表、mailbox 一律交给内核。

**代价**：新增 `task_metadata` 表（保存 `title`、`archived_at`，不改 `sessions` 表），HTTP 层新增服务依赖与写端点鉴权，约 2–3 人日；不引入新依赖。

**主要风险**：headless 模式下内核是否加载 `.mcp.json` 与 `--mcp-config`（§9.2 R1），这决定整条链路能不能自动生效。

**明确不做**：

1. 不实现 mailbox、共享任务列表、lead/worker 协议、编队自治。
2. 不提供读取 transcript 的工具。
3. 不做 tag / 分组体系（`title` 之外的分类暂不引入）。
4. 不做会话真删除，只做归档标记。
5. 不把控制面暴露到回环地址以外。

---

## 3 需求与约束

| 字段 | 内容 | 确定性 |
|---|---|---|
| 目标能力 | 任意会话可列出、观察、投递、停止其它任务；人不再中转上下文 | 已确认 |
| 必须项 | 四个动词；跨会话投递复用现有队列语义；任务可归档；默认列表收窄 | 已确认 |
| 可选项 | `stalled` 自动判定；投递失败标记 `unreachable`；按关键词过滤 | 已确认（作可选项） |
| 技术栈约束 | 保持 Go 单二进制；沿用 `modernc.org/sqlite`、现有 HTTP 与 Agent port；不引入新运行时 | 已确认 |
| 维护能力 | 单人自建、碎片时间维护，改动面必须小而集中 | 已确认 |
| 交付形态 | 源码入库 + 二进制部署（systemd 单服务） | 已确认 |
| 时间盒 | 首版（M1 只读部分）一个工作日内可用 | 假设 |

**假设与影响**：

- 假设 headless 内核能加载项目级 MCP 配置。若不成立，§4.2 的注入方式要改为在启动参数里显式传配置，M1 工期不变，§7 部署命令要改。
- 假设一个聊天窗口对应一个任务，且用户用 Telegram 的 forum topic 承载并行任务。若不成立（全部任务挤在一个窗口里），§5.4 的列表分组依据要改成 `title` 前缀，且需要一个「多任务同窗」的路由方案，属新增需求。
- 假设调用方是内核而不是人。若不成立（人直接调 HTTP），§6.2 的鉴权要求要提高一档。

---

## 4 总体架构

### 4.1 处理流程

```text
用户 (飞书 / Telegram)
   │ 普通消息 / /steer / /stop
   ▼
[入口层] channel adapter ──► service.Handle ──► sessionKey(platform,user,chat,thread)
   │                                              │
   │                              ┌───────────────┴────────────────┐
   │                              ▼                                ▼
   │                        现有提交路径                     控制面 verbs
   │                     (queue / startPrompt)          list / detail / send / stop
   │                              │                                ▲
   │                              ▼                                │
   │                        agent adapter ──► 内核进程 ──► MCP 子进程 (stdio)
   │                              ▲                                │
   └──────────────────────────────┴────────────────────────────────┘
                                   HTTP (127.0.0.1 + token)
```

主链路两段：**人 → 现有提交路径 → 内核**，以及 **内核 → MCP 子进程 → HTTP → 控制面 verbs → 现有提交路径**。第二段不新增执行路径，终点复用第一段的队列与启动逻辑。瓶颈在服务端的单会话串行约束（同一会话同时只有一个 run），这是既有不变量，本次不改。

### 4.2 模块职责

| 模块 | 负责 | 不负责 | 输入 → 输出 | 替换成本 |
|---|---|---|---|---|
| `internal/mcpserver`（新增） | stdio MCP 协议解析；工具 schema 与参数校验；HTTP 转发与错误映射；4 KB 返回预算 | 不持有任何状态；不访问数据库；不决定业务语义 | MCP 请求 → HTTP 调用 → 工具结果 | 低（可换成任何协议前端） |
| `internal/httpapi`（扩展） | 新增 4 个控制面端点；token 鉴权；把请求委派给 service | 不做业务判断；不直接读 `sessionState` | HTTP → service 方法 | 中（端点被 MCP 子进程依赖） |
| `internal/service`（扩展） | 四个动词实现；列表过滤与排序；`stalled` / `unreachable` 判定；归档 | 不定义编队与协作语义；不读写 transcript | 结构化参数 → 结构化结果 | 高（核心状态所在） |
| `internal/store`（扩展） | `title`、`archived_at` 两列与查询；按活跃度过滤的 SQL | 不缓存运行态；不承担列表的业务排序 | 行 → 结构化记录 | 低 |
| `internal/agent/*`（微改） | 启动内核时注入 MCP 配置（`--mcp-config` 或项目级 `.mcp.json`） | 不理解工具语义；不代理调用 | 启动参数 | 低 |

---

## 5 关键机制

### 5.1 工具集与返回预算

**规则**：只暴露四个工具——`list_tasks`、`task_detail`、`send_to_task`、`stop_task`。`list_tasks` 返回字段固定为 `task_id`、`title`、`chat`（platform/chat_id/thread_id）、`run_status`、`queued`、`waiting_approval`、`last_activity_at`、`stalled`、`kernel_session_id`、`has_more`；`task_detail` 额外给最近 3 条工具调用（名称 + 单行输入 + 最新一条工具输出的尾部 300 字）；不返回助手正文。任一工具返回体积上限 4 KB。

**为什么这样定**：返回值一旦可以装下正文，调用方就会开始把别的会话内容读进自己的上下文，token 成本和污染同时失控；而「做过什么」本来就在磁盘上，交给内核自己读更省。

**边界**：`task_detail` 的 300 字尾部只用于判断「卡在哪一步」，不能作为历史依据；需要历史时必须走内核的文件工具。

### 5.2 只推不拉

**规则**：调用方派任务时约定「完成后用 `send_to_task` 回报一行结论」；`list_tasks` 只允许在用户明确询问时调用，禁止定时轮询。

**为什么这样定**：三个 worker、五秒一轮的轮询就是持续的模型调用支出，而它换来的信息与一次主动回报等价。

**边界**：用户明确要求「持续盯到完成」时，允许由 workbench 的调度器按固定间隔投递一次摘要，而不是让内核轮询。

### 5.3 复用既有提交与停止语义

**规则**：`send_to_task` 必须调用现有 `startPrompt`（忙则入队、队列上限 20、`/stop` 清队列），`stop_task` 必须调用现有停止路径（内核未确认中止即失败，不得本地假停）。投递到用户侧的消息带来源前缀，形如「来自任务 <title>」。

**为什么这样定**：新增一条"AI 专用"的提交或停止路径，会让错误处理、并发不变量、卡片渲染各多一套分支，行为不可预测且难测；复用同一条路径则天然继承全部既有测试。

**边界**：跨会话投递不享有任何优先级，不得插队到队首；只有人在自己会话里发 `/steer` 才有插话特权。

### 5.4 列表过滤与活性判定

**规则**：默认只返回「有 run 在跑、有排队、在等审批 / 表单、`stalled`、最近 24 小时内有活动」的任务，上限 20 条并给 `has_more`；排序按「需要人介入」优先（等审批 > 失败 > `stalled` > 运行中 > 静默），不按时间。`stalled` 判定为 `run_status=running` 且 `last_activity_at` 距今超过 15 分钟。

**为什么这样定**：`sessions` 表只增不减（保留策略只清 runs / approvals / processed_events），默认全量列举迟早变成滚动屏，而人真正需要的是「谁在等我」。

**边界**：`last_activity_at` 依赖内存中的 run 事件时间戳，进程重启后对历史 run 不可得，此时该字段留空而非猜测。

### 5.5 任务生命周期与不可达标记

**规则**：`/clear`（等价 `/new`）只重建内核会话，不删 `sessions` 行、不改任务归属；归档是新操作，写 `archived_at`，归档任务不出现在默认列表。`send_to_task` 因聊天不可达（退群、删 topic、机器人被移出）失败一次，即把该任务标 `unreachable` 并移出默认列表。

**为什么这样定**：内核会话换了之后旧 transcript 仍在磁盘但已不被引用，任务却依然存在且可继续投递；而不做 `unreachable` 标记的话，调用方会对着一个已死的群反复投递。

**边界**：归档不停止运行中的任务；对 `unreachable` 的任务发 `send_to_task` 直接返回错误，不进入队列。

---

## 6 数据与契约

### 6.1 数据模型

| 表 | 作用 | 关键不变量 |
|---|---|---|
| `sessions` | 聊天窗口 ↔ 内核会话映射（结构不变） | `(platform,user_id,chat_id,thread_id)` 唯一；`kernel_session_id` 必须指向当前有效内核会话 |
| `task_metadata` | 每个 session 一行的任务元数据：`title`、`archived_at` | `session_id` 主键并级联删除；`archived_at` 为 NULL 表示活跃 |
| `runs` | 每次执行的记录，本次不改结构 | 同一 `session_id` 同时最多一条 `status='running'`；`ended_at` 只在终态写入 |
| `approvals` | 审批记录，本次不改 | 忠于 run，run 结束时置终态 |
| `processed_events` | 事件去重，本次不改 | `(platform, event_id)` 唯一 |

开发阶段直接修改 `internal/store/schema.sql`，不写迁移脚本、不做历史数据兼容，本文不复制 DDL。

### 6.2 接口契约

| 方法 | 路径 / 命令 | 用途 | 关键字段 | 失败处理 |
|---|---|---|---|---|
| MCP tool | `list_tasks` | 列出活跃任务 | `state`、`query`、`limit`、`include_archived`、`include_self`；默认排除自身并返回 `is_self` | 参数非法返回工具错误，不降级 |
| MCP tool | `task_detail` | 单任务运行态快照 | `task_id` | 任务不存在或无活跃 run 时返回空快照 + 原因 |
| MCP tool | `send_to_task` | 向指定任务投递一句话 | `task_id`、`text`；拒绝目标为自身 | 队列满 / 不可达 / 会话压缩中均返回明确错误码 |
| MCP tool | `stop_task` | 停止指定任务 | `task_id` | 内核未确认中止时返回失败，**不**标记已停止 |
| MCP tool | `archive_task` | 归档任务 | `task_id` | 归档运行中任务返回拒绝 |
| HTTP | `GET /api/v1/tasks` | `list_tasks` 的传输层 | 查询参数同上 | 401 / 400 / 500，响应体含错误码 |
| HTTP | `GET /api/v1/tasks/{id}` | `task_detail` | — | 404 |
| HTTP | `POST /api/v1/tasks/{id}/prompt` | `send_to_task` | `text` | 409（忙/满）、410（不可达）、503（压缩中） |
| HTTP | `POST /api/v1/tasks/{id}/stop` | `stop_task` | — | 409（内核未确认） |
| HTTP | `POST /api/v1/tasks/{id}/archive` | `archive_task` | — | 409（运行中拒绝） |
| 内部 | `workbench mcp-serve` | stdio MCP 前端 | `--addr`、`--token` | 连不上控制面时整体退出，不静默降级 |

### 6.3 结构化输出契约

```json
{"tasks":[{"task_id":"7f3c…","title":"修 queue 反序","chat":{"platform":"telegram","chat_id":"-1001","thread_id":"42"},"run_status":"running","queued":2,"waiting_approval":false,"last_activity_at":"2026-12-31T18:40:12+08:00","stalled":false,"is_self":false,"kernel_session_id":"ses_8a1"}],"has_more":true}
```

**硬规则**：

1. 任何响应不得包含会话正文；违反即视为实现缺陷，工具调用返回错误而不截断。
2. `task_id` 必须是稳定标识，不得随内核会话重建而变化。
3. 序列化后体积超过 4 KB 时，裁剪 `title` 与 `task_id` 之外的可选字段，并把 `has_more` 置真；不得裁剪到丢失 `task_id`。
4. `stop_task` 的成功响应必须携带内核确认字段；缺失即按失败处理。

---

## 7 运行与成本

| 项 | 内容 |
|---|---|
| 部署 | systemd 单服务；内核启动时注入 MCP 配置，见下 |
| 调度 | 不新增调度；`send_to_task` 走既有队列，顺序即投递顺序 |
| 暴露面 | 控制面只绑 `127.0.0.1`，需 Bearer token；不对公网开放；MCP 子进程由内核按需拉起 |
| 成本 | 单次 `list_tasks` 约 300–600 token；按「每小时主动查 1 次 + 收尾回报 1 次」估算，3 个并行任务日增约 1 万 token 输入；轮询模式会放大 10 倍以上，故禁止 |
| 观测 | `mcp-serve` 每次调用写一条日志（工具名、耗时、返回字节数），不写正文；健康判据为 `GET /healthz` 200 且最近 5 分钟内有 MCP 调用日志 |
| 备份与回滚 | 开发阶段不做向前/向后兼容：直接修改 `schema.sql`，不保留兼容分支或历史迁移；不需要的旧代码直接删除。备份沿用 sqlite 文件复制 + 保留 7 天 |

内核侧注入：

```json
{"mcpServers":{"workbench":{"command":"/usr/local/bin/workbench","args":["mcp-serve","--addr","127.0.0.1:8090"],"env":{"WORKBENCH_MCP_TOKEN":"<token>","WORKBENCH_TASK_ID":"<task_id>"}}}}
```

```bash
go build -o /usr/local/bin/workbench ./cmd/workbench && systemctl restart workbench
```

---

## 8 阶段与验收

### 8.1 里程碑

| 阶段 | 交付 | 验收（工程判据） |
|---|---|---|
| M1 | `list_tasks` + `task_detail`（只读）+ `title` 列 | 在一段会话里问「有哪些任务、谁在等我」，内核返回列表且字段与库里一致；`go test -race ./...` 全绿 |
| M2 | `send_to_task` + `stop_task` + token 鉴权 | 从 A 会话给 B 会话派一句话，B 出现排队回执并正常执行；对运行中任务调 `stop_task`，中止未被内核确认时返回失败且 B 仍在跑 |
| M3 | 归档、`unreachable` 标记、来源前缀 | 归档任务不出现在默认列表；对已删 topic 投递一次后该任务从默认列表消失 |

### 8.2 实验指标

| 指标 | 目标 |
|---|---:|
| 单任务跨会话介入次数（人手动复制粘贴） | 0 次/天 |
| `list_tasks` 平均返回任务数 | ≤ 5 条 |
| 每次跨会话投递的平均 token 增量 | ≤ 800 |

---

## 9 边界与风险

### 9.1 数据与合规边界

- 聊天来源：只暴露 `platform`、`chat_id`、`thread_id` 三项路由标识，不暴露用户 open_id 与手机号；日志中带 `chat_id` 但不带任何消息正文。
- 内核 transcript：存放在宿主文件系统，workbench 不得读取后转投；如需跨会话引用，由内核自行读取并自负 token 成本。
- token：`WORKBENCH_MCP_TOKEN` 只经环境变量传入子进程，不落配置文件、不进日志；轮换方式为重启服务。

### 9.2 风险与待验证

| 风险 / 未知 | 触发条件 | 验证方法 | 判定阈值 | 若失败怎么办 |
|---|---|---|---|---|
| R1 headless 内核不加载项目级 MCP 配置 | 以 `--input-format stream-json` 启动时 | 起一个带 `.mcp.json` 的 headless 会话，问「你有哪些工具」 | 能看到 4 个工具名 | 改为启动参数显式注入配置，M1 不变 |
| R2 OpenCode 侧 MCP 配置方式未核实 | 切到 OpenCode 后端 | 按其官方文档配置一个本地 stdio server 并实测调用 | 工具可被调用 | 该后端先只支持只读工具，写入工具降级为不可用并明确报错 |
| R3 跨会话投递触发队列放大 | 脑一次派 10 条 | 观察队列长度与 run 数 | ≤ 20 且不出现同会话两 run | 收紧单次投递上限并加冷却 |
| R4 `stalled` 误判 | 内核长时间跑单条命令无事件 | 构造 8 分钟无事件的 run | 被判 stalled 且不被强停 | 只标状态不强停，阈值可配 |
| R5 归档任务仍被旧 `task_id` 投递 | 调用方持有过期列表 | 对归档任务发 `send_to_task` | 返回 404 或明确错误 | 已归档任务投递一律拒绝 |

---

## 10 最终设计决策

1. 跨会话能力只以四个工具加一个归档操作暴露，形态为 MCP stdio 服务（§5.1、§6.2）。
2. 控制面动词的实现全部留在 `internal/service`，MCP 子进程只做协议转换（§4.2）。
3. 跨会话投递与停止复用既有提交与停止路径，不新增状态机分支（§5.3）。
4. 任何工具返回不含会话正文，体积上限 4 KB（§5.1、§6.3）。
5. 进度靠主动回报，禁止内核轮询（§5.2）。
6. 任务粒度沿用「聊天窗口 = 任务」，不改 `sessionKey` 维度（§3 假设二）。
7. 新增 `task_metadata` 表保存 `title` 与 `archived_at`（不改 `sessions` 表），这是本次唯一结构改动（§6.1）。
8. 默认列表收窄并按「需要人介入」排序，`stalled` 阈值 15 分钟（§5.4）。
9. 不实现 mailbox、任务列表、编队协议；不做 transcript 读取工具（§2）。
10. 控制面只绑回环并强制 token，同一条投递路径对人、对 AI 都生效且可区分来源（§7、§9.1）。

---

## 附录 A 候选与选型

> 核实日期 2026-12-31。本次不是选开源项目，而是在四种集成形态之间取舍。

| 候选形态 | 运行依赖 | 已知限制 |
|---|---|---|
| MCP stdio 门面 + 回环 HTTP 控制面（主推） | workbench 单二进制 + 子命令 | 需要给 HTTP 层加服务依赖与 token |
| 直接 HTTP，让内核用 shell 调 curl | 无新增 | 无工具 schema，模型易调错参数；错误处理靠模型自觉 |
| 复用内核自身的 subagent 能力 | 无 | 只能在同一会话内派生，跨聊天窗口做不到 |
| 依赖内核的 agent teams（实验特性，默认关闭） | 需开启实验开关 | 官方标注 session 恢复、任务协调、关闭流程有已知限制；workbench 无法感知其状态 |

权重按 `references/scoring.md` 默认值：能力匹配 30 / 维护活跃 20 / 许可 15 / 集成成本 15 / 运行时 10 / 可替换 10，满分 100。四个候选都是「集成形态」而非第三方项目，因此 star 门槛不适用，只保留「可编程」与「运行时」两条门槛。

| 候选形态 | 能力匹配 | 维护活跃 | 许可 | 集成成本 | 运行时 | 可替换 | 加权总分 | 结论 |
|---|---|---|---|---|---|---|---|---|
| MCP 门面 + 控制面 | 3 | 3 | 3 | 2 | 3 | 3 | 95.0 | 主推 |
| 内核 shell 调 HTTP | 1 | 3 | 3 | 3 | 3 | 3 | 80.0 | 备选（M1 应急） |
| 内核 subagent | 1 | 3 | 3 | 3 | 3 | 1 | 73.3 | 淘汰 |
| agent teams | 2 | 2 | 3 | 2 | 3 | 1 | 71.7 | 淘汰 |

**淘汰理由**：内核 shell 调 HTTP 没有工具 schema，参数正确性完全依赖模型自觉，能力匹配只有 1 分——分数高但不能当主推，仅作 M1 联调期的应急通道；内核 subagent 只能在同一会话内派生，跨聊天窗口的投递与停止无法达成；agent teams 属实验特性且默认关闭，官方已标注会话恢复与关闭流程的已知限制，把自用平台的调度建立在别人的实验开关上不可接受。

## 附录 B 事实来源

| 事实 | 来源链接 | 核实日期 |
|---|---|---|
| Claude Code 提供 subagents / agent view / agent teams / projects / dynamic workflows 五种并行方式 | https://code.claude.com/docs/en/agents | 2026-12-31（HTTP 200） |
| agent teams 为实验特性、默认关闭，含共享任务列表与 mailbox，官方标注会话恢复等已知限制 | https://code.claude.com/docs/en/agent-teams | 2026-12-31（HTTP 200） |
| Claude Code 支持 stdio 传输的 MCP server，可用 `claude mcp add --transport stdio` 或项目级 `.mcp.json` 配置 | https://code.claude.com/docs/en/mcp | 2026-12-31（HTTP 200） |
| 仓库 `sessions` 表无标题列、无归档列，`(platform,user_id,chat_id,thread_id)` 唯一 | 仓库 `internal/store/schema.sql` | 2026-12-31 |
| `/clear` 与 `/new` 等价，只重建内核会话，不删会话行 | 仓库 `internal/service/commands.go` | 2026-12-31 |
| 现有 HTTP 只读端点 4 个，服务只持有 store 与 agent，不持有 Service | 仓库 `internal/httpapi/server.go` | 2026-12-31 |
| 会话维度为 platform+user+chat+thread，队列上限 20 | 仓库 `internal/service/service.go`、`internal/service/queue.go` | 2026-12-31 |
| 保留策略只清 runs / approvals / processed_events，不动 sessions | 仓库 `internal/store/store.go` | 2026-12-31 |

**待验证项**：R1（headless 是否加载 MCP 配置）→ §9.2 R1 的实测方法；R2（OpenCode MCP 配置方式）→ §9.2 R2；`last_activity_at` 在进程重启后的可得性 → §5.4 边界，实现时以空值降级并记录一条 warn。

> （注：部分内容由豆包 AI 生成）