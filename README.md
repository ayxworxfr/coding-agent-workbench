# workbench

通过飞书或 Telegram 远程指挥一个能读写文件、执行命令的编码 Agent。

- **控制面**：Go 单二进制，SQLite 保存会话、任务、审批和事件去重记录；任务按轮执行，进程重启后会把未完成任务标记为 `aborted`，不会显示成仍在运行。
- **执行内核**：默认 Claude Code CLI，可切换为 OpenCode `serve`（锁定 `v2.4.4`，兼容 1.x）。
- **接入方式**：飞书 WebSocket 长连接、Telegram 长轮询，都只需要出站网络，不需要公网域名、证书或端口映射。
- `main` 是 Go 重写版本；旧的 Python + Open WebUI + Open Terminal 实现归档在 `archive/python-v1` 分支和 `python-v1.0.0` tag。
- 设计背景与取舍见 [`docs/远程编码工作台 方案设计.md`](docs/远程编码工作台%20方案设计.md)。

```mermaid
flowchart LR
    U["飞书 / Telegram"] -->|"长连接 / 长轮询"| W["workbench<br/>Go 控制面"]
    W -->|"默认"| C["claude CLI"]
    W -->|"可选"| O["opencode serve<br/>127.0.0.1:4096"]
    C --> M["模型 API"]
    O --> M
    W --> DB[("SQLite")]
```

## 快速开始

默认使用 Claude Code CLI，需要：

- Go 1.26+
- 本机 `claude` CLI 2.x，并已登录或配置了 `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN`
- 一个模型供应商的 API Key

```bash
claude --version
claude auth status

cp .env.example .env
chmod 600 .env
$EDITOR .env

# 默认 WORKBENCH_AGENT=claudecode，不需要 opencode serve
make run
```

看到 `kernel ready`、`http api listening`、`channel starting` 后，就可以在飞书或 Telegram 给机器人发消息。

不配置任何 IM 渠道也能启动，此时只有 HTTP API，适合先验证内核：

```bash
curl -s http://127.0.0.1:8090/healthz
curl -s http://127.0.0.1:8090/readyz
```

改用 OpenCode：在 `.env` 写入 `WORKBENCH_AGENT=opencode`，执行 `make opencode` 下载内核，另开终端运行 `make opencode-serve`，再运行 `make run`。

## 使用

### IM 命令

| 命令 | 作用 |
| --- | --- |
| `/new`、`/clear` | 清空内核会话，下一条消息新建会话 |
| `/compact` | 压缩当前会话上下文，完成后单独通知 |
| `/stop` | 停止当前任务并清空排队消息（内核未确认中止时保留任务和队列） |
| `/steer <内容>` | 把补充要求插入当前执行中的任务，不新建任务卡片 |
| `/queue` | 查看排队消息；`/queue clear` 只清空队列，不停止当前任务 |
| `/status` | 查看会话 ID、当前后端、内核会话、工作目录、任务状态和队列条数 |
| `/cwd /absolute/path` | 切换工作目录并新建内核会话 |
| `/help` | 查看帮助 |

直接发送文字或文件就是任务。同一会话同一时间只允许一轮；运行中继续发送的普通消息会进入内存 FIFO 队列（最多 20 条），当前任务结束后按顺序执行，上传文件在入队时就保存到工作目录。执行中可以用 `/steer <内容>` 把补充要求插入当前轮，不新建任务卡片；后端不支持或任务刚结束时自动放到队首。`/stop` 在内核确认中止后停止当前任务并清空队列；`/queue clear` 只清队列。压缩期间不接受新任务，队列非空时 `/new`、`/clear`、`/compact`、`/cwd` 也会被拒绝。队列只在内存中，进程重启后清空。

回复标题显示模型、上下文占用和会话累计花费；页脚显示上下文 token、缓存命中率、本轮花费和用时。未知指标自动省略，免费模型显示“免费”。例如标题 `✅ DeepSeek Flash · 2% · 会话 $0.024`，页脚 `上下文 19K/1M · 缓存 88% · 本轮 $0.001 · 用时 1m23s`。上下文占用取最近一次模型 API 调用的 token 数；Claude Code 接入不认识的模型时，成本默认按 Claude Code 的估算单价显示，可配置 `CLAUDE_MODEL_PRICING` 按真实单价重算。

### 跨会话任务调度

workbench 通过 MCP 暴露任务控制面，任意会话里的内核都能调用 `list_tasks`、`task_detail`、`send_to_task`、`stop_task`、`archive_task`：

- 任务粒度沿用现有会话：`platform + user + chat + thread`；Telegram forum topic 会作为独立任务并回复到同一 topic。`task_id` 是稳定的会话 ID，`/clear` 不改变任务身份。
- `list_tasks` 默认只返回活跃或 24 小时内有活动的任务；支持 `state=active|all`、`query`（标题子串）、`limit`（最大 50）、`include_archived`、`include_self`；运行中且 15 分钟无活动标记 `stalled`。每个任务带 `is_self` 字段，默认排除调用方自身任务，`include_self=true` 时才会返回自己。列表按“等审批/表单 > 失败 > stalled > 运行中 > 静默”排序，返回体积上限 4 KB。
- 任何工具返回都不含助手正文；`task_detail` 只返回最近 3 条工具调用（名称、单行输入、状态）和最新一条工具输出的尾部 300 字。
- `send_to_task` 复用普通消息的提交路径：忙则入队（上限 20 条），没有 steer/插队；不能发给调用方自身任务（`is_self` 防自环），队列满、压缩中、已归档、聊天不可达返回明确错误。目标聊天中的进度、排队回执和最终结果会带 `【AI 转达】` 来源标记。
- `stop_task` 复用现有停止路径，内核未确认中止即失败；`archive_task` 拒绝有活动任务或队列的任务，归档任务不出现在默认列表（不删除数据）。
- 控制面只监听 loopback 的 `/api/v1/tasks*`，需要 `Authorization: Bearer <WORKBENCH_MCP_TOKEN>`。`workbench mcp-serve` 是同一二进制的 stdio MCP 子命令，只做协议转换，日志写 stderr。Claude Code 每次内核启动都会生成 `--mcp-config`，并把当前任务的 `WORKBENCH_TASK_ID` 注入 MCP 子进程环境；OpenCode 使用 `workspace/opencode.json` 中的 MCP 配置（修改后重启 opencode）。

### 文件收发

- **飞书**：支持文件、图片、音频、视频。可以私聊直接发文件，也可以把文件和文字一起发送，或者先发文件再引用（回复）该文件并 @ 机器人。
- **Telegram**：支持文档、图片、音频、视频、语音、动画和视频消息。可以直接发送文件（caption 会作为任务文字），也可以回复带文件的消息再提问。
- 白名单用户的消息才会下载附件，文件保存到 `<工作目录>/.workbench/uploads/<日期>/<随机目录>/<原文件名>`，路径会交给 Agent 读取。
- Agent 在回复中单独一行输出 `[[send_file:相对或绝对路径]]`，就会把工作目录内的文件发回用户；支持图片预览和普通文件，会按符号链接解析并拒绝目录外的文件。
- 单个上传/发送文件默认上限 20 MiB，可用 `WORKBENCH_MAX_FILE_BYTES` 调整。飞书文件+文字会以 `post` 富文本到达，附件在顶层 `files[]`；workbench 同时支持直接发送、引用/回复文件和 `post` 富文本。

## 接入渠道

### 飞书

1. 在[飞书开放平台](https://open.feishu.cn/)创建企业自建应用，启用机器人能力。
2. 按需开通权限，改完权限后重新发布应用版本：
   - 接收消息：单聊 `im:message.p2p_msg`（或 `im:message.p2p_msg:readonly`）；群聊 @ 机器人 `im:message.group_at_msg`（或 `im:message.group_at_msg:readonly`）。
   - 发送消息：`im:message:send_as_bot`（或 `im:message`）。
   - 下载消息中的文件/图片/音视频：`im:message`、`im:message:readonly` 或 `im:message.history:readonly` 任一。
   - 读取被引用/回复的消息：单聊 `im:message` 或 `im:message:readonly`；群聊还需 `im:message.group_msg`。
   - 上传发送文件/图片：`im:resource` 或 `im:resource:upload`。
3. 事件订阅选择**长连接**，添加 `im.message.receive_v1`；卡片交互添加 `card.action.trigger`。
4. 把 App ID / Secret 写入 `.env`，发布应用版本。
5. 首次给机器人发消息会收到“未授权”及你的 `open_id`，加入 `FEISHU_ALLOWED_OPEN_IDS` 后重启。

默认 `FEISHU_REQUIRE_MENTION=true`，群聊必须 @ 机器人才会响应。群聊里的裸文件消息没有 @ 会被忽略，请引用文件再 @ 机器人，或私聊发送。

回复统一使用 Card 2.0：标题按状态变色（执行中蓝、完成绿、待审批橙、失败红、停止灰）；正文适配飞书 Markdown（`---`、标题、任务列表、表格、代码块，`![alt](url)` 转成链接）；工具区只显示最近 6 条；审批区带“允许一次 / 总是允许 / 拒绝”按钮，回调只含短审批 ID 和决策；页脚显示用时等信息。流式更新通过 `PATCH /open-apis/im/v1/messages/{id}` 完成。

平台限制：发送文件不超过 30 MB、图片不超过 10 MB，下载资源小于 100 MB；同时不能超过 `WORKBENCH_MAX_FILE_BYTES`（默认 20 MiB）。

### Telegram

1. 找 `@BotFather` 创建机器人，拿到 token，填入 `TELEGRAM_BOT_TOKEN`。
2. 首次私聊机器人会收到“未授权”及数字用户 ID，把它加入 `TELEGRAM_ALLOWED_USER_IDS` 后重启。

回复使用 HTML：标题加粗，代码块用 `<pre><code>`，任务列表转 ☑/☐，分隔线转成 `────────`，图片转成 🖼 链接，其余文本全部转义。表格会渲染成“加粗表头 + 每行条目”：两列显示 `键：值`，多列用 `·` 分隔。审批键盘分两行：第一行“允许一次 / 拒绝”，第二行“总是允许”。

单条消息上限为 4096 个 UTF-16 单元；超长回答会按 HTML 标签边界拆成多条，代码块在分段间自动闭合和重开。流式更新默认每 1.5 秒合并一次（`WORKBENCH_STREAM_INTERVAL`），最终消息立即刷新。

连接失败不会让进程退出：会记录警告并每 5 秒重试，连接成功后才开始长轮询；飞书和 HTTP API 不受影响。SDK 日志和错误会脱敏 bot token。中国大陆网络通常需要配置 `HTTPS_PROXY`。群聊需要关闭 BotFather 的 privacy mode 或把机器人设为管理员才能收到非命令消息；Bot API 下载文件通常有 20 MB 上限。

## 配置

配置全部来自环境变量，进程会自动加载当前目录的 `.env`；完整注释见 `.env.example`。`.env` 权限保持 `600`，不要提交。

| 变量 | 说明 |
| --- | --- |
| `WORKBENCH_LISTEN` | HTTP 监听地址，默认 `127.0.0.1:8090` |
| `WORKBENCH_DB` | SQLite 路径，默认 `./data/workbench.db` |
| `WORKBENCH_WORKDIR` | 内核工作目录，启动时解析为绝对路径 |
| `WORKBENCH_LOG_LEVEL` / `WORKBENCH_LOG_FORMAT` | 日志级别默认 `info`；格式 `json` 或 `text`，默认 `json` |
| `WORKBENCH_STREAM_INTERVAL` | 流式刷新间隔，默认 `1500ms` |
| `WORKBENCH_APPROVAL_TIMEOUT` | 审批超时，默认 `10m` |
| `WORKBENCH_RUN_TIMEOUT` | 单轮超时，默认 `2h` |
| `WORKBENCH_MAX_FILE_BYTES` | 单个上传/发送文件上限（字节），默认 `20971520`（20 MiB） |
| `WORKBENCH_RETENTION_DAYS` | 旧任务、审批和事件去重记录保留天数，默认 `30`；`0` 关闭清理 |
| `WORKBENCH_SCHEDULES` | 可选，内置定时任务 JSON 文件路径；不依赖 OpenCode |
| `WORKBENCH_MCP_TOKEN` | 可选，跨会话任务控制面 Bearer token；未设置时 workbench 生成本次进程临时 token（OpenCode 需显式配置） |
| `WORKBENCH_AGENT` | 执行内核：`claudecode`（默认）或 `opencode` |
| `AGENT_STARTUP_TIMEOUT` | 等待内核就绪超时，默认 `60s`；未设置时回退 `OPENCODE_STARTUP_TIMEOUT` |
| `FEISHU_APP_ID` / `FEISHU_APP_SECRET` | 飞书企业自建应用 |
| `FEISHU_ALLOWED_OPEN_IDS` | 允许的飞书用户 `open_id`，逗号分隔 |
| `FEISHU_REQUIRE_MENTION` | 群聊是否必须 @ 机器人，默认 `true` |
| `TELEGRAM_BOT_TOKEN` | BotFather 给的 token |
| `TELEGRAM_ALLOWED_USER_IDS` | 允许的 Telegram 数字用户 ID，逗号分隔 |
| `OPENCODE_BASE_URL` | OpenCode 地址，默认 `http://127.0.0.1:4096` |
| `OPENCODE_USERNAME` / `OPENCODE_SERVER_PASSWORD` | OpenCode Basic Auth；也接受 `OPENCODE_PASSWORD` |
| `OPENCODE_PROVIDER` | 供应商 ID，默认 `deepseek` |
| `OPENCODE_MODEL` | `provider/model` 或模型名；留空使用内核默认模型 |
| `OPENCODE_AUTH_PROVIDER` | 启动时写入 Key 的供应商，默认 `deepseek` |
| `OPENCODE_API_KEY` | 供应商 Key；留空回退 `DEEPSEEK_API_KEY` |
| `OPENCODE_REQUEST_TIMEOUT` | OpenCode 请求超时，默认 `30s` |
| `CLAUDE_BIN` | `claude` 可执行文件，默认从 `PATH` 查找 |
| `CLAUDE_MODEL` | 传给 `claude --model`；留空使用 Claude Code 默认模型 |
| `CLAUDE_PERMISSION_MODE` | `acceptEdits`（默认，编辑自动放行、其他工具需审批）、`bypassPermissions`、`auto`、`manual`（`default` 同义，交互审批）、`dontAsk`、`plan` |
| `CLAUDE_ALLOWED_TOOLS` / `CLAUDE_DISALLOWED_TOOLS` | 传给 `--allowedTools` / `--disallowedTools`，逗号分隔，如 `Bash(git *),Read,Edit` |
| `CLAUDE_MODEL_PRICING` | 可选 JSON，按每百万 token 的美元单价覆盖 Claude Code 对未知模型的成本估算，如 `{"deepseek-flash":{"input":0.15,"output":0.6,"cacheRead":0.003,"cacheWrite":0.15}}` |
| `CLAUDE_CODE_MAX_CONTEXT_TOKENS` | 可选，Claude Code 对未知模型假设的上下文窗口（token）；模型实际支持更大窗口时设为真实值 |
| `CLAUDE_CODE_AUTO_COMPACT_WINDOW` | 可选，Claude Code 自动压缩窗口（token，至少 `100000`）；不设置时按模型最大上下文才触发，建议明显小于 `CLAUDE_CODE_MAX_CONTEXT_TOKENS`，如 `300000` |

`HTTPS_PROXY`、`HTTP_PROXY`、`NO_PROXY` 等由进程继承。白名单为空时会拒绝所有人并回复对方 ID，方便首次接入；生产环境不要留空运行。

### 定时任务

workbench 自带 cron 调度器，读取 `WORKBENCH_SCHEDULES` 指向的 JSON 文件，不依赖 OpenCode；Claude Code 后端只需要 `workbench.service` 就能运行定时任务。配置示例见 [`deploy/schedules.example.json`](deploy/schedules.example.json)：

```json
{
  "tasks": [
    {
      "id": "daily-brief",
      "name": "每日热点",
      "cron": "0 6 * * *",
      "tz": "Asia/Shanghai",
      "action": {"type": "shell", "command": "python3 /path/to/brief.py --send"}
    }
  ]
}
```

- `action.type = "shell"`：直接执行 shell 命令，不经过模型；命令的工作目录是 `WORKBENCH_WORKDIR`，超时 10 分钟。
- `action.type = "prompt"`：通过当前配置的 Agent 后端（`claudecode` 或 `opencode`）在指定会话执行 prompt，并需要 `platform`、`user_id`、`chat_id`（可选 `thread_id`）。执行结果照常发到对应聊天。
- 每个任务的最近运行时间与状态保存在 workbench SQLite 的 `scheduled_task_state` 表；重启后最多补跑 30 分钟内错过的任务。修改任务文件后重启 workbench 生效。
- 会话正在执行、启动、压缩或队列非空时，定时 prompt 任务最多等待 15 分钟（每 2 分钟重试），仍未空出则记为 `skipped`；不会往聊天里发“上一轮还在执行”的提示，也不会进入用户队列。

## 执行内核

### Claude Code（默认）

需要本机有 `claude` CLI 2.x（`claude --version` 或 `CLAUDE_BIN`），并通过 `claude auth login` 登录，或提供 `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN`；使用兼容网关时设置 `ANTHROPIC_BASE_URL`。这些变量可以写进 `.env`，workbench 会传给子进程。此模式不需要 `opencode serve` 或 `OPENCODE_*` 变量。

每一轮的行为：

- 首次对会话发消息使用 `--session-id <uuid>` 新建 Claude Code 会话；检测到 transcript 后改用 `--resume <uuid>` 续接上下文。
- 以会话工作目录作为 `cmd.Dir`，运行 `claude --print --input-format stream-json --output-format stream-json --verbose --include-partial-messages --permission-prompt-tool=stdio`。用户任务以 stream-json 用户消息写入 stdin；stdin 在本轮结束前保持打开，用于回复权限、交互表单控制请求和 `/steer` 续写的 user frame（带 `uuid`）。只有 `result` 显示没有待处理的 steer 且 `queued_turn_count == 0` 时才关闭 stdin；中间 `result` 会把后续 turn 合并在同一个任务里。
- 解析 stream-json：文本增量/完整块用于回答，`tool_use` / `tool_result` 用于工具区。上下文占用取每次 API 调用的 `message_start`/`message_delta` 用量（最近一次调用为准）；`result` 的 `modelUsage`、`total_cost_usd` 用于累计 token、上下文窗口和会话花费。`result.usage` 是一轮内多次模型调用的合计，不能当作上下文占用。Claude Code 不认识的模型（如经兼容网关接入的 `deepseek-flash`）默认按 Claude Code 的估算单价计费，配置 `CLAUDE_MODEL_PRICING` 后会用 `modelUsage` 的 token 数和真实单价重算花费。
- **交互表单**：Claude Code 调用 `AskUserQuestion` 时，工作台将其渲染为与 OpenCode 一致的交互表单（支持单选和多选，飞书卡片 / Telegram 逐题键盘），用户选择后把答案写回 `AskUserQuestion` 的工具结果并继续本轮任务。
- **交互审批**：当 `CLAUDE_PERMISSION_MODE` 为 `manual`（`default` 同义）、`acceptEdits` 或 `auto` 等会询问的模式时，需要审批的工具调用通过 `can_use_tool` 控制请求发成审批卡片；`允许一次` 放行本次调用，`总是允许` 应用 Claude Code 建议的权限规则（无建议时添加当前会话的允许规则），`拒绝` 会把拒绝原因返回给模型。`ExitPlanMode` 等需要用户确认的工具也走同一审批流程。
- 运行中的 `/steer` 会作为额外 user frame 写入同一个 stream-json 进程，Claude Code 可以把补充要求吸收进当前 turn 或排队为同一进程的下一 turn；对应 UUID 会通过 `result.user_message_uuids` 确认。`/stop`、超时和进程退出会终止整个进程组；重启后从 transcript 最后一条 `cost-state` 恢复累计花费基线（配置 `CLAUDE_MODEL_PRICING` 时按相同单价重算）。
- 模型目录：`GET /api/v1/providers` 通过无头 CLI 的 `initialize` 控制响应读取可用模型并缓存，同时合并 `CLAUDE_MODEL` 和已观测到的会话模型。
- `/readyz` 的 `kernel_version` 来自 `claude --version`，`backend` 为 `claudecode`。

限制：

- 默认 `CLAUDE_PERMISSION_MODE=acceptEdits`：文件编辑自动放行，其他需要确认的工具调用会弹出审批；要全部自动放行需显式设置 `CLAUDE_PERMISSION_MODE=bypassPermissions`（启动时会打印警告），也可以用 `manual`（或 `default`）让所有工具都走审批。`dontAsk` 会直接拒绝需要审批的调用，`plan` 保持只读计划模式。
- `/compact` 通过 `claude --print ... --resume <uuid>` 执行无头 `/compact` 命令完成；上下文过短时会提示不需要压缩。Claude Code 自身也会在长上下文时自动压缩；触发时机取决于 `CLAUDE_CODE_AUTO_COMPACT_WINDOW`（不设置时按模型最大上下文才触发，长会话往往太晚，建议显式设成小于 `CLAUDE_CODE_MAX_CONTEXT_TOKENS` 的值）。
- 每轮都会启动一个新的 `claude` 子进程，首次启动比 OpenCode 略慢；默认镜像只带 OpenCode，Claude Code 模式需要自行提供 `claude` 和凭据。

```dotenv
WORKBENCH_AGENT=claudecode
CLAUDE_MODEL=sonnet
CLAUDE_PERMISSION_MODE=acceptEdits
CLAUDE_ALLOWED_TOOLS=Bash(git *),Read,Edit,Write
CLAUDE_DISALLOWED_TOOLS=WebFetch,WebSearch
```

### OpenCode

先启动内核：

```bash
make opencode          # 下载并校验当前平台的 OpenCode
make opencode-serve    # 使用 .env 中的 OPENCODE_SERVER_PASSWORD 启动
```

启动时 workbench 会轮询内核健康检查（超时由 `AGENT_STARTUP_TIMEOUT` 控制）；如果配置了 `OPENCODE_API_KEY`，会写入供应商凭据；之后连接事件流，断线重连并补齐会话文本。适配器同时支持 OpenCode 2.x（默认 `v2.4.4`）和 1.x，具体协议见 `CLAUDE.md`。

```dotenv
OPENCODE_PROVIDER=deepseek
OPENCODE_MODEL=deepseek/deepseek-flash
```

模型留空时使用内核默认模型；`make run` 后可通过 `GET /api/v1/providers` 查看可用模型。OpenCode 2.x 的 `/steer` 使用内核原生 `delivery:"steer"` inbox 语义；1.x 不支持 steer，会自动回退到队首。工具审批是否弹出由 OpenCode 的权限规则决定；默认 `build` agent 允许大多数工具，需要更严格时在 OpenCode 侧配置 `permissions`。

### 切换后端

`WORKBENCH_AGENT` 控制内核：`claudecode`（默认）或 `opencode`。切换后重启 workbench。每个会话会在 SQLite 中记录 `backend`；如果记录的后端与当前配置不同，会自动清空 `kernel_session_id` 和用量统计，保留聊天映射与工作目录，下一条消息在新后端新建会话。`/status` 会显示当前后端。

## 部署

### Docker

镜像内包含 workbench 和匹配架构的 OpenCode，不需要再安装 Go、OpenCode 或 systemd。默认镜像只带 OpenCode，使用仓库镜像时请在 `.env` 中设置 `WORKBENCH_AGENT=opencode`；Claude Code 模式需要额外提供 `claude` 二进制和凭据。

```bash
cp .env.example .env
chmod 600 .env
sed -i.bak 's/^WORKBENCH_AGENT=.*/WORKBENCH_AGENT=opencode/' .env
$EDITOR .env

docker compose up -d --build
docker compose logs -f workbench
docker compose down                 # 不会删除命名卷
```

也可以直接使用 GHCR 发布镜像：

```bash
docker pull ghcr.io/ayxworxfr/coding-agent-workbench:latest

docker run -d --name workbench \
  --env-file .env \
  --add-host=host.docker.internal:host-gateway \
  -e WORKBENCH_LISTEN=0.0.0.0:8090 \
  -e WORKBENCH_WORKDIR=/workspace \
  -e WORKBENCH_DB=/data/workbench.db \
  -p 127.0.0.1:8090:8090 \
  -v "$PWD/workspace:/workspace" \
  -v "$PWD/skills:/home/workbench/.claude/skills:ro" \
  -v workbench-data:/data \
  ghcr.io/ayxworxfr/coding-agent-workbench:latest
```

- 容器以非 root 用户 `workbench`（UID 1000）运行；`/workspace` 是 Agent 工作目录，`/data` 保存 SQLite。
- OpenCode 模式下 `opencode serve` 只监听 `127.0.0.1:4096`，workbench 监听容器内 `0.0.0.0:8090`；Claude Code 模式不启动 `opencode serve`。
- 只映射到宿主机回环地址，不要暴露 `0.0.0.0:8090:8090`。
- entrypoint 会把 `HTTP_PROXY` / `HTTPS_PROXY` 中的 `127.0.0.1`、`localhost` 替换为 `host.docker.internal`；宿主机代理需要允许 Docker VM 连接，改完代理需重启容器。
- Linux 宿主 UID 不是 1000 时，要给 `./workspace` 对应 UID 的写权限，或用 `--user` 运行并准备可写主目录。
- 本地可用 `make docker` 构建、`make docker-run` 启动、`make docker-stop` 停止、`make docker-restart` 重建、`make docker-logs` 看日志。

OpenCode 只在首次下载。`make docker` 会先把对应架构的 Linux OpenCode 校验并缓存到 `docker/opencode/<version>/<arch>/`，之后的构建不再访问 GitHub。网络慢时可以预取后复制：

```bash
make opencode-linux OPENCODE_ARCH=amd64        # arm64 可省略
ssh user@host 'mkdir -p ~/project/coding-agent-workbench/docker/opencode'
scp -r docker/opencode/v2.4.4 user@host:~/project/coding-agent-workbench/docker/opencode/
```

已有同版本 `opencode` 时，也可直接把二进制复制到 `docker/opencode/v2.4.4/amd64/opencode`。`docker compose up -d --build` 使用同一缓存，缓存缺失时在构建容器内下载。Dockerfile、`make docker` 和 compose 默认使用 `mirrors.tencent.com` 与 `goproxy.cn`，其它网络可覆盖：

```bash
make docker DEBIAN_MIRROR=deb.debian.org GOPROXY=https://proxy.golang.org,direct
```

直接 `docker build` 时传同名 `--build-arg`；apt 缓存走 BuildKit cache mount，重复构建不会重新下载。

### systemd

Claude Code 后端只需要 `workbench.service`；OpenCode 后端再启用 `opencode.service`。

```bash
sudo useradd --system --create-home --home-dir /srv/workbench workbench
sudo install -m 0755 workbench /usr/local/bin/workbench
sudo install -m 0755 opencode /usr/local/bin/opencode
sudo install -d -o workbench -g workbench /srv/workbench/workspace /var/lib/workbench /etc/workbench
sudo install -m 0600 deploy/workbench.env.example /etc/workbench/env
sudo install -m 0644 deploy/systemd/opencode.service deploy/systemd/workbench.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now workbench
# OpenCode 后端再执行：sudo systemctl enable --now opencode
```

unit 已设置 `Restart=always`、`NoNewPrivileges=true`、`ProtectSystem=strict`，只允许写 `/srv/workbench` 和 `/var/lib/workbench`。`opencode` 只监听 `127.0.0.1:4096`，workbench HTTP 只监听本机。Claude Code 模式需要 `claude` 位于 workbench 用户可执行路径，并能读写其配置目录。

### Skills

- **项目级**：OpenCode 会读取工作目录下的 `.claude/skills/`、`.agents/skills/`、`.opencode/skills/`；Claude Code 读取 `.claude/skills/`。仓库自带 `workspace/.claude/skills/inhabiting-persona/` 和 `workspace/AGENTS.md`，随 `./workspace` 挂载进容器。
- **全局级**：`make skills-sync` 会把 `~/.claude/skills` 和 `~/.agents/skills` 解引用合并到 `./skills`，容器只读挂载到 `/home/workbench/.claude/skills`；compose 可用 `WORKBENCH_SKILLS_DIR` 覆盖。再次执行 `skills-sync` 会清空 `./skills`（保留 `.gitkeep`）。修改后重启容器，让内核重新建索引。
- **人格 skill**：人格卡在 `assets/persona-card.md`，脚本是仅用标准库的 Node.js `.mjs`。容器镜像没有 Node，脚本流程只在宿主机有 `node` 时可用，否则退化为按人格卡和 `references/` 执行。记忆和状态默认写入 `~/.local/share/inhabiting-persona/`（`PERSONA_HOME` 可覆盖），不提交到仓库。
- **注意**：如果 Claude Code 启动脚本设置了 `CLAUDE_CONFIG_DIR`，用户级 skills 在 `$CLAUDE_CONFIG_DIR/skills`，不是 `~/.claude/skills`；需要把 `./skills` 同步、挂载或软链到该目录，否则只会加载内置 skill 和工作区 skill。

## 开发

```bash
make test        # 单元测试
make test-race   # 竞态检测
make build       # 构建 bin/workbench
make lint        # gofmt + go vet
make opencode    # 下载并校验当前平台 OpenCode
make opencode-linux # 缓存容器构建用的 Linux OpenCode
make skills-sync # 合并 ~/.claude/skills 和 ~/.agents/skills 到 ./skills
make docker      # 构建 workbench + OpenCode 镜像
make docker-run  # 用 .env 和 workspace 运行镜像
```

**VS Code**：仓库自带 `.vscode`，推荐 Go、Makefile Tools、YAML、GitHub Actions、EditorConfig。`F5` 选择 **Workbench: debug** 会用 `.env` 启动（OpenCode 模式先执行 `make opencode-serve`）；**Workbench: test current package** 调试当前包测试；**Workbench: test service E2E** 会真实调用一次模型；**Tasks: Run Task** 提供 `build`、`test`、`test-race`、`lint`、`run`、`opencode: serve`。保存时 gofmt，默认 `go test -race`，排除 `bin/`、`data/`、`dist/`，`.env` 不提交也不出现在搜索结果中。

**HTTP API**：

```text
GET /healthz
GET /readyz
GET /api/v1/sessions
GET /api/v1/providers
```

接口契约见 [`api/openapi.yaml`](api/openapi.yaml)。默认只绑定 `127.0.0.1`，不要直接暴露 OpenCode 的 4096 端口。

**发布**：代码支持跨平台构建（Linux / macOS / Windows × amd64 / arm64）。CI 运行测试、lint、构建和镜像构建；推 `v*` tag 触发 `.github/workflows/release.yml`：

- 矩阵构建 Linux（glibc）和 macOS 的 amd64/arm64；musl 与 Windows 条目保留在 workflow 中但默认注释。
- 每个发布包包含 `workbench`、匹配平台的 `opencode`、README、配置样例、systemd unit 和 OpenCode LICENSE；生成 `checksums.txt` 并发布到 GitHub Release。
- 同时推送 `linux/amd64`、`linux/arm64` 镜像到 `ghcr.io/<owner>/<repo>`，标签包括版本号、`major.minor` 和 `latest`（预发布不更新 `latest`）。

## 排障

- **`kernel did not become ready`**：OpenCode 后端检查 `opencode serve`、`OPENCODE_BASE_URL`、Basic Auth 密码；Claude Code 后端检查工作目录下的 `claude --version`，必要时设置 `CLAUDE_BIN`。
- **Claude Code 提交失败或工具被拒绝**：查看最终消息中的 stderr、`claude 执行失败`、`未返回结果就退出`；鉴权检查 `ANTHROPIC_API_KEY` 或 `claude auth status`；权限检查 `CLAUDE_PERMISSION_MODE` 和 `CLAUDE_ALLOWED_TOOLS`。
- **飞书没反应**：日志应有 `feishu websocket ready`；确认应用版本已发布、事件订阅为长连接、机器人在群内、发送者在白名单。
- **飞书收发文件失败**：检查事件订阅 `im.message.receive_v1`、上文权限清单和平台大小限制；改权限或代码后需要重新发布应用版本。
- **Telegram 收文件失败**：Bot API 下载上限约 20 MB；群聊关闭 privacy mode 或设为管理员；也可回复带文件的消息再提问。
- **Telegram 401/409**：token 错误，或同一 bot 有另一个进程占用 `getUpdates`。
- **Telegram 连接 EOF/超时**：需要出站代理，确认 `HTTPS_PROXY` 对进程可见；`telegram connect failed; retrying` 不影响飞书和 HTTP API。
- **飞书 `card contains invalid image keys`**：卡片只接受上传后的 `image_key`，workbench 已把 Markdown 图片转成链接；仍出现时检查模型是否输出了原始 `<img>` 标签。
- **审批按钮无反应**：确认飞书订阅了 `card.action.trigger`；Telegram 回调只带短审批 ID，过期会提示“审批已过期”。
- **消息更新频繁或 429**：把 `WORKBENCH_STREAM_INTERVAL` 调到 `2s` 或 `3s`。
- **任务卡住**：用 `/status` 查看状态、`/stop` 中断；OpenCode 日志在 `opencode serve` 终端或 systemd journal。
- **看不到自定义 skills**：确认 `./skills` 已同步并挂载；若设置了 `CLAUDE_CONFIG_DIR`，确保 `$CLAUDE_CONFIG_DIR/skills` 指向同一目录。

## 安全

- 白名单为空即拒绝所有人，不要把空白名单暴露在公网机器人上。
- 只监听 `127.0.0.1`；公网入口必须加隧道、反向代理或鉴权。
- `.env`、`/etc/workbench/env` 权限保持 `600`，不要提交或打印内容。
- Agent 以内核进程用户运行，能读写 `WORKBENCH_WORKDIR`；不要指向 `/` 或包含密钥的目录。上传文件保存在 `.workbench/uploads/` 下；AI 只能发回工作目录内（解析符号链接后）的文件，发送前仍需留意文件内容。
- 审批超时默认拒绝。Claude Code 默认 `acceptEdits` 会自动放行文件编辑，其他工具调用走审批；完全放行需显式配置 `bypassPermissions`，多人或高权限主机可同时用 `CLAUDE_ALLOWED_TOOLS` / `CLAUDE_DISALLOWED_TOOLS` 收窄工具范围。

## License

MIT，见 [`LICENSE`](LICENSE)。
