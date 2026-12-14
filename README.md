# workbench

用飞书或 Telegram 远程指挥一个能读写文件、执行命令的编码 Agent。

控制面是 Go 单二进制，执行内核可选 [Claude Code](https://docs.anthropic.com/en/docs/claude-code) CLI（默认）或 [OpenCode](https://github.com/anomalyco/opencode) `serve`，由 `WORKBENCH_AGENT` 配置切换。OpenCode 模式下两者同机旁挂：控制面只监听本机 HTTP，内核只监听 `127.0.0.1:4096`；Claude Code 模式下控制面按轮启动 `claude` 子进程并解析 stream-json。手机端都通过出站长连接接入，不需要公网域名、证书或端口映射。

> `main` 是 Go 重写版本。旧的 Python + Open WebUI + Open Terminal 实现归档在 `archive/python-v1` 分支和 `python-v1.0.0` tag。

## 架构

设计背景与取舍见 [`docs/远程编码工作台 方案设计.md`](docs/远程编码工作台%20方案设计.md)。

```mermaid
flowchart LR
    F["飞书 App"] -->|WebSocket 长连接| W["workbench<br/>Go 单二进制"]
    T["Telegram"] -->|getUpdates 长轮询| W
    W -->|"WORKBENCH_AGENT=opencode<br/>HTTP + SSE"| O["opencode serve<br/>127.0.0.1:4096"]
    W -->|"WORKBENCH_AGENT=claudecode<br/>子进程 stream-json"| C["claude CLI<br/>Claude Code"]
    O -->|HTTPS| D["DeepSeek / Anthropic 兼容模型"]
    C -->|HTTPS| D
    W --> S[("SQLite<br/>会话 / 任务 / 审批 / 去重")]
    W -->|/healthz + REST| A["本地观测 / 后续 Web"]
```

- `internal/channel/feishu`：飞书官方 Go SDK，长连接收事件，Card 2.0 状态标题、分区正文、工具活动与审批按钮。
- `internal/channel/telegram`：Telegram Bot API 长轮询，Markdown→HTML 渲染、`editMessageText` 流式更新与内联键盘。
- `internal/service`：会话映射、单轮串行、事件归一、流式节流、审批生命周期，输出结构化 `Outbound`。只依赖 `internal/agent` 端口，不感知具体内核。
- `internal/render`：两个渠道共用的工具名称、状态图标、工具参数摘要和 Markdown 扫描规则。
- `internal/agent`：内核接口 `Agent`、归一化事件常量、`Bootstrapper` 可选启动阶段。
- `internal/agent/factory`：按 `WORKBENCH_AGENT` 构造 OpenCode 或 Claude Code 适配器。
- `internal/agent/opencode`：OpenCode HTTP/SSE 适配器，同时兼容 1.x 的 `permission.asked` 和 2.x 的 `permission.v2.asked`。
- `internal/agent/claudecode`：Claude Code CLI 适配器，按轮拉取 stream-json，支持会话恢复、工具活动、用量和中止。
- `internal/store`：纯 Go SQLite（`modernc.org/sqlite`），无 CGO；会话记录当前内核后端，切换后端时自动重置内核会话。
- `internal/httpapi`：`/healthz`、`/readyz` 和只读会话/模型接口，为后续 Web 页面预留。

## 能力

- 飞书和 Telegram 双入口，各自独立会话，互不串上下文。
- 流式文本；按状态显示标题（执行中 / 已完成 / 失败 / 超时 / 已停止），飞书用不同卡片颜色区分。
- 标题同时显示模型、上下文占用和会话累计花费；页脚显示上下文 token、缓存命中率、本轮花费和用时。OpenCode 的数据来自模型列表、`session.usage.updated` 和 `session.step.ended`；Claude Code 的数据来自 `result` 事件和 `modelUsage`。未知指标自动省略，免费模型显示“免费”。例如：`✅ DeepSeek Flash · 2% · 会话 $0.024`，页脚 `上下文 19K/1M · 缓存 88% · 本轮 $0.001 · 用时 1m23s`。
- 正文、工具调用、审批、用时按区域分开；工具调用显示中文名称、关键参数和状态图标，最多展示最近 6 条。
- 飞书 Markdown 适配：`---` 转 `<hr>`、标题补空格、任务列表转 ☑/☐、表格前后留空、流式未闭合代码块自动收口；Telegram 把 Markdown 转成 HTML，代码块、链接和任务列表都能正常显示，表格转成表头加列表行。
- 文件收发：飞书可上传文件、图片、音频、视频，Telegram 可上传文档、图片、音频、视频、语音、动画和视频消息。飞书可以直接把文件发给机器人（私聊），也可以把文件和文字一起发送（飞书会编码为富文本 `post`，附件在顶层 `files[]`），或先发文件再引用（回复）该文件并 @ 机器人；Telegram 可以直接发送文件（可在说明/caption 里写要求），也可以回复带文件的消息再提问。文件在通过白名单校验后才下载，保存到 `<工作目录>/.workbench/uploads/<日期>/<随机目录>/<原文件名>`，并把路径告诉 Agent 供其读取。Agent 在回复中单独一行输出 `[[send_file:相对或绝对路径]]` 即可把工作目录内的文件发回给用户（支持图片预览和普通文件，默认单个文件上限 20 MiB，`WORKBENCH_MAX_FILE_BYTES` 可调）。
- 工具审批（OpenCode）：允许一次 / 总是允许 / 拒绝；超时自动拒绝。是否弹出审批由 OpenCode 的权限规则决定；默认 `build` agent 允许大多数工具，需要更严格时在 OpenCode 侧配置 `permissions`。Claude Code 暂不支持交互审批，权限由 `CLAUDE_PERMISSION_MODE` 与工具白/黑名单控制。
- `/stop` 中断当前轮（Claude Code 会终止整个进程组），`/new` 或 `/clear` 重置内核会话，`/compact` 把当前上下文压缩成摘要（OpenCode），`/cwd` 切换工作目录。压缩期间不会接受新任务，完成或失败都会单独通知。
- 重启后把未完成任务标记为 aborted，不伪造“仍在运行”。
- 事件去重持久化到 SQLite，长连接重投不会重复执行。
- 跨平台构建：Linux / macOS / Windows × amd64 / arm64。
- GitHub Actions 自动测试、打包 workbench + 匹配平台的 OpenCode 二进制，并构建容器镜像（Claude Code 模式需要宿主机另行安装 `claude`）。

## 快速开始

默认执行内核是 Claude Code CLI。依赖：Go 1.26+、本机 `claude` CLI 2.x（已登录或配置了 `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN`）、一个模型供应商的 API Key。

```bash
# 1. 确认 Claude Code 可用并已登录
claude --version
claude auth status

# 2. 配置
cp .env.example .env
chmod 600 .env
$EDITOR .env

# 3. 启动控制面（默认 WORKBENCH_AGENT=claudecode，不需要 opencode serve）
make run
```

想改用 OpenCode 作为内核：在 `.env` 写入 `WORKBENCH_AGENT=opencode`，下载 OpenCode `v2.4.4`，另开终端启动 `make opencode-serve`，再 `make run`。详见[Claude Code 与配置切换](#claude-code-与配置切换)。

看到 `kernel ready`、`http api listening`、`channel starting` 后，在飞书或 Telegram 给机器人发消息。

不配置任何 IM 渠道也能启动，此时只有 HTTP API，适合先验证内核连通性：

```bash
curl -s http://127.0.0.1:8090/healthz
curl -s http://127.0.0.1:8090/readyz
```

## 配置

所有配置来自环境变量；`.env.example` 有完整注释。

| 变量 | 说明 |
| --- | --- |
| `WORKBENCH_LISTEN` | HTTP 监听地址，默认 `127.0.0.1:8090` |
| `WORKBENCH_DB` | SQLite 路径，默认 `./data/workbench.db` |
| `WORKBENCH_WORKDIR` | 内核工作目录，必须是绝对路径 |
| `WORKBENCH_STREAM_INTERVAL` | 流式刷新间隔，默认 `1500ms` |
| `WORKBENCH_APPROVAL_TIMEOUT` | 审批超时，默认 `10m` |
| `WORKBENCH_RUN_TIMEOUT` | 单轮超时，默认 `30m` |
| `WORKBENCH_MAX_FILE_BYTES` | 单个上传/发送文件的大小上限（字节），默认 `20971520`（20 MiB） |
| `WORKBENCH_AGENT` | 执行内核：`claudecode`（默认）或 `opencode` |
| `AGENT_STARTUP_TIMEOUT` | 启动时等待内核就绪的超时，默认 `60s`；未设置时回退 `OPENCODE_STARTUP_TIMEOUT` |
| `FEISHU_APP_ID` / `FEISHU_APP_SECRET` | 飞书企业自建应用 |
| `FEISHU_ALLOWED_OPEN_IDS` | 允许的飞书用户 `open_id`，逗号分隔 |
| `FEISHU_REQUIRE_MENTION` | 群聊里是否必须 @机器人，默认 `true` |
| `TELEGRAM_BOT_TOKEN` | BotFather 给的 token |
| `TELEGRAM_ALLOWED_USER_IDS` | 允许的 Telegram 数字用户 ID，逗号分隔 |
| `OPENCODE_BASE_URL` | 内核地址，默认 `http://127.0.0.1:4096` |
| `OPENCODE_USERNAME` / `OPENCODE_SERVER_PASSWORD` | 内核 Basic Auth；workbench 也接受 `OPENCODE_PASSWORD` |
| `OPENCODE_PROVIDER` | 供应商 ID，默认 `deepseek` |
| `OPENCODE_MODEL` | `provider/model` 或只写模型名；留空用内核默认 |
| `OPENCODE_AUTH_PROVIDER` | 启动时写入 Key 的供应商，默认 `deepseek` |
| `OPENCODE_API_KEY` | 供应商 Key；留空回退 `DEEPSEEK_API_KEY` |
| `CLAUDE_BIN` | `claude` 可执行文件，默认从 `PATH` 查找 `claude` |
| `CLAUDE_MODEL` | 传给 `claude --model`；留空使用 Claude Code 自己的默认模型 |
| `CLAUDE_PERMISSION_MODE` | `bypassPermissions`（默认）、`acceptEdits`、`auto`、`manual`、`dontAsk`、`plan` |
| `CLAUDE_ALLOWED_TOOLS` / `CLAUDE_DISALLOWED_TOOLS` | 传给 `--allowedTools` / `--disallowedTools`，逗号分隔，如 `Bash(git *),Read,Edit` |

白名单为空时拒绝所有人，并回复对方的 ID，方便首次接入。生产环境不要留空运行。

## Docker

镜像内同时包含 workbench 和匹配架构的 OpenCode 内核，不需要再装 Go、OpenCode 或 systemd。镜像默认只带 OpenCode，使用仓库内置镜像时请在 `.env` 中设置 `WORKBENCH_AGENT=opencode`；Claude Code 模式需要另行提供 `claude` 二进制和登录态或 API 凭据。

```bash
cp .env.example .env
chmod 600 .env
# 内置镜像只包含 OpenCode，先切到 opencode 后端
sed -i.bak 's/^WORKBENCH_AGENT=.*/WORKBENCH_AGENT=opencode/' .env
$EDITOR .env

# 构建并后台启动（首次会下载 OpenCode，之后复用 docker/opencode 缓存）
docker compose up -d --build

# 查看日志 / 停止
docker compose logs -f workbench
docker compose down
```

发布版本会推送多架构（amd64 / arm64）镜像到 GitHub Container Registry，也可以直接用：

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

### 构建缓存

OpenCode 只在第一次下载。`make docker` / `make docker-run` / `make docker-restart` 会先把对应架构的 Linux 版 OpenCode 校验并缓存到 `docker/opencode/<version>/<arch>/`，镜像构建直接使用这份文件，之后的构建不会再访问 GitHub。缓存目录不进 git。

下载慢的机器可以先在别处预取，再把整个版本目录复制过去：

```bash
make opencode-linux OPENCODE_ARCH=amd64        # 在 arm64 机器上省略 OPENCODE_ARCH

ssh user@host 'mkdir -p ~/project/coding-agent-workbench/docker/opencode'
scp -r docker/opencode/v2.4.4 user@host:~/project/coding-agent-workbench/docker/opencode/
```

目标机器已经装了同版本 `opencode`（`opencode --version` 为 `v2.4.4`）时，直接把二进制放进缓存目录即可，不需要复制安装包：

```bash
mkdir -p docker/opencode/v2.4.4/amd64
cp "$(command -v opencode)" docker/opencode/v2.4.4/amd64/opencode
```

目标机器执行 `make docker` 时会发现缓存并直接构建。`docker compose up -d --build` 也使用同一份缓存；如果缓存不存在，它会在构建容器里下载，所以离线或网络受限时先跑一次 `make opencode-linux`。

Dockerfile、`make docker` 和 `docker compose build` 都默认使用 `mirrors.tencent.com` 和 `goproxy.cn`；海外或其它网络可以覆盖：`make docker DEBIAN_MIRROR=deb.debian.org GOPROXY=https://proxy.golang.org,direct`，直接 `docker build` 时传同名 `--build-arg`。apt 的包列表和下载缓存走 BuildKit cache mount，重复构建不会重新下载。

### Skills

OpenCode 会从工作目录和容器 home 读取 skills。镜像本身不包含任何个人 skill。

- **项目级（零配置）**：`workspace/.claude/skills/`、`workspace/.agents/skills/`、`workspace/.opencode/skills/` 都会被索引。仓库自带 `workspace/.claude/skills/inhabiting-persona/`（人格驻留：人格卡、跨会话记忆、主动开口与动作闸门）和 `workspace/AGENTS.md`，后者说明角色由该 skill 管理、按触发词进入。项目级 skill 随 `./workspace` 挂载进容器，其他人克隆仓库即可复用。
- 人格卡在 `workspace/.claude/skills/inhabiting-persona/assets/persona-card.md`；`SKILL.md` 只保留触发、铁律和主流程，`references/` 按需读取。记忆和状态默认写到 `~/.local/share/inhabiting-persona/`（`PERSONA_HOME` 可覆盖），不随仓库提交。
- 该 skill 的脚本是 Node.js（`.mjs`，仅用标准库）。容器镜像没有 Node，脚本流程只在宿主机有 `node` 时可用（例如 `make run`）；没有 Node 时退化为按人格卡和 `references/` 口头执行。
- **全局级**：`make skills-sync` 会把 `~/.claude/skills` 和 `~/.agents/skills` 解引用合并到 `./skills`，容器把它只读挂到 `/home/workbench/.claude/skills`。compose 可以用 `WORKBENCH_SKILLS_DIR` 覆盖，默认 `./skills`。
- 直接 bind mount 不会跟随 symlink；`skills-sync` 会解引用。不使用同步时也可以直接把 skill 放进 `./skills`；再次执行 `make skills-sync` 会先清空该目录（保留 `.gitkeep`）。
- 修改 skills 后重新执行 `make skills-sync` 并重启容器，内核会在启动时重新建索引。容器路径固定为 `/home/workbench/.claude/skills`；`.claude` 和 `.agents` 两个来源在同步时已经合并。

- 容器内跑两个进程：`opencode serve` 只监听 `127.0.0.1:4096`，`workbench` 监听 `0.0.0.0:8090`；它自己等待内核就绪。
- 容器默认用非 root 用户 `workbench`（UID 1000）。`/workspace` 是 Agent 的工作目录，`/data` 保存 SQLite；`docker compose down` 不会删命名卷。
- 端口只映射到宿主机回环地址，不要 `0.0.0.0:8090:8090` 暴露到公网。
- 容器里的代理：entrypoint 会把 `HTTPS_PROXY` / `HTTP_PROXY` 里的 `127.0.0.1` 或 `localhost` 自动换成 `host.docker.internal`，所以 `.env` 可以继续写宿主机用的 `http://127.0.0.1:7897`。compose 和 `make docker-run` 已配置 `host.docker.internal` 映射；宿主机代理需要允许来自 Docker VM 的连接，改完代理配置后重启容器。
- Linux 宿主机用户 UID 不是 1000 时，给 `./workspace` 对应 UID 的写权限，或用 `--user` 运行并准备可写的主目录。
- 本地开发也可以用 `make docker` 构建、`make docker-run` 用当前 `.env` 和 `workspace` 后台启动；`make docker-stop` 停止，`make docker-restart` 重新构建并重建容器，`make docker-logs` 看日志。用 compose 时对应 `docker compose stop` / `restart` / `down`。

## 飞书接入

1. 在[飞书开放平台](https://open.feishu.cn/)创建企业自建应用，启用机器人能力。
2. 权限：接收消息、以应用身份发消息（`im:message`、`im:message:send_as_bot` 等）。
3. 事件订阅选择**长连接**，添加 `im.message.receive_v1`；卡片交互添加 `card.action.trigger`。
4. 发布应用版本，把 App ID / Secret 写入 `.env`。
5. 首次给机器人发消息会收到“未授权”及你的 `open_id`，把它加入 `FEISHU_ALLOWED_OPEN_IDS`，重启 workbench。

飞书消息统一用 Card 2.0 渲染，流式更新走 `PATCH /open-apis/im/v1/messages/{id}`。卡片结构：

- `header`：状态标题，执行中蓝色、完成绿色、需要审批橙色、失败红色、停止灰色。
- 正文：助手 Markdown，经过飞书适配（分隔线、标题、任务列表、表格、代码块；`![alt](url)` 转成链接，避免飞书把外部图片 URL 当成 image key 后拒绝整张卡片）。
- 工具区：`<hr>` 后显示工具名称、参数摘要和状态；只保留最近 6 条，更多时提示剩余数量。
- 审批区：单独的 Markdown 说明加三列按钮；审批完成后原卡片会被替换，按钮消失。
- 页脚：用时等辅助信息，小字斜体显示。

审批按钮的 callback value 只包含短审批 ID 和决策，不携带命令内容。

## Telegram 接入

1. 找 `@BotFather` 创建机器人，拿到 token。
2. 填入 `TELEGRAM_BOT_TOKEN`。
3. 首次私聊机器人会收到“未授权”及数字用户 ID，加入 `TELEGRAM_ALLOWED_USER_IDS`，重启。

Telegram 消息用 HTML 模式渲染：标题加粗、代码块用 `<pre><code>`、任务列表转 ☑/☐、分隔线转 `────────`，图片 `![alt](url)` 转成 🖼 链接，其余文本全部转义，避免模型输出破坏 HTML。Telegram 没有表格实体，表格会转成「加粗表头 + 每行一个条目」：两列表格按 `键：值` 展示，多列表格用 `·` 分隔，避免塞进代码块后看起来像代码。审批键盘分两行：第一行「允许一次 / 拒绝」，第二行「总是允许」。

Telegram 单条消息上限是 4096 个 UTF-16 单元（按实体解析后的可见文本计算）。超过上限的最终回答会按 HTML 标签边界拆成多条消息，代码块在拆分段之间自动闭合和重开；执行中的流式更新显示最新一段，完成后再补全全文。不会再因为消息过长而停在半截。

Telegram 连接失败不会让整个进程退出：控制面会记录警告并每 5 秒重试，连接成功后才开始长轮询；飞书和 HTTP API 不受影响。SDK 的错误日志会脱敏 `bot<token>`，不会把 token 写进日志。中国大陆网络通常需要给进程设置 `HTTPS_PROXY`，`.env` 里已给出本机示例。

Telegram 的编辑接口有频率限制，控制面默认 1.5 秒合并一次更新；最终消息会立即刷新。

## IM 内命令

| 命令 | 作用 |
| --- | --- |
| `/new` | 清空内核会话，下一条消息新建 |
| `/clear` | 同 `/new`，清空当前上下文 |
| `/compact` | 压缩当前会话上下文（保留摘要），完成后单独通知 |
| `/stop` | 中断当前轮 |
| `/status` | 查看会话 ID、当前后端、内核会话、工作目录、任务状态 |
| `/cwd /absolute/path` | 切换工作目录并新建内核会话 |
| `/help` | 帮助 |

直接发送文字就是任务。同一会话同一时间只允许一轮；运行中发新任务会被拒绝，先 `/stop`。

## OpenCode 与模型

控制面启动时会：

1. 轮询内核健康检查（2.x 用 `GET /api/info`，1.x 用 `GET /global/health`），超过 `AGENT_STARTUP_TIMEOUT`（或旧变量 `OPENCODE_STARTUP_TIMEOUT`）失败退出。
2. 如果配置了 `OPENCODE_API_KEY`，调用适配器写入供应商凭据（2.x `POST /api/credential`，1.x `PUT /auth/{provider}`）。
3. 连接事件流（2.x `GET /api/event`，1.x `GET /global/event`），断线指数退避重连；重连后拉取一次会话消息补齐文本。

适配器启动时会探测内核版本：

- OpenCode 2.x：`/api/info`、`/api/session`、`/api/session/{id}/prompt`、`/api/event`、`/api/session/{id}/permission/{id}/reply`。
- OpenCode 1.x：`/global/health`、`/session`、`/session/{id}/prompt_async`、`/global/event`、`/session/{id}/permissions/{id}`。

两条路径都实现了，探测失败或 404 时会自动回退；因此锁定的 2.4.4 和本地较旧的 1.x 都能跑。

模型示例：

```dotenv
OPENCODE_PROVIDER=deepseek
OPENCODE_MODEL=deepseek/deepseek-flash
```

`OPENCODE_MODEL` 留空时使用内核当前默认模型；`make run` 启动后可通过
`GET /api/v1/providers` 查看可用模型。

## Claude Code 与配置切换

`WORKBENCH_AGENT` 是内核选择开关：

```dotenv
# 默认，使用本机 Claude Code CLI
WORKBENCH_AGENT=claudecode

# 或连接 opencode serve
WORKBENCH_AGENT=opencode
```

切换后重启 workbench 即可。每个会话在 SQLite 里记录 `backend`；启动时如果发现记录的后端和当前配置不同，会自动清空 `kernel_session_id` 和用量统计（聊天映射和工作目录保留），下一条消息在新后端里新建会话，不会把 OpenCode 的会话 ID 误传给 Claude Code。`/status` 会显示当前后端。

前置条件：

- 本机有 Claude Code CLI 2.x（`claude --version`；也可以用 `CLAUDE_BIN` 指定路径）。
- 已通过 `claude auth login` 登录，或者给进程提供 `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN`。需要兼容网关时再设置 `ANTHROPIC_BASE_URL`。workbench 会把环境变量原样传给子进程，因此这些变量也可以写进 `.env`（不要提交）。
- 该模式下不需要启动 `opencode serve`，也不需要 `OPENCODE_*` 变量。

每一轮的控制面行为：

1. 第一次对某会话发消息时用 `--session-id <uuid>` 新建 Claude Code 会话；之后检测到 transcript 存在，改用 `--resume <uuid>` 续接上下文。
2. 以会话工作目录作为 `cmd.Dir`，通过 stdin 传入任务文本，启动 `claude --print --output-format stream-json --verbose --include-partial-messages`。
3. 解析 stream-json：`stream_event` 里的文本增量/完整块变成流式回答，`assistant` / `user` 里的 `tool_use` / `tool_result` 变成工具区，`result` 里的 `total_cost_usd`、`usage`、`modelUsage.contextWindow` 变成标题和页脚的模型、上下文、本轮花费与缓存命中率。
4. `/stop`、超时和进程退出会终止整个进程组；workbench 重启后，下一轮开始前会从 transcript 最后一条 `cost-state` 恢复累计花费基线。

配置示例：

```dotenv
WORKBENCH_AGENT=claudecode
CLAUDE_MODEL=sonnet
CLAUDE_PERMISSION_MODE=acceptEdits
CLAUDE_ALLOWED_TOOLS=Bash(git *),Read,Edit,Write
CLAUDE_DISALLOWED_TOOLS=WebFetch,WebSearch
```

权限与限制：

- Claude Code 不支持 workbench 的交互审批和表单；`ResolvePermission`/表单接口会明确返回未支持。权限由 `CLAUDE_PERMISSION_MODE` 与 `CLAUDE_ALLOWED_TOOLS` / `CLAUDE_DISALLOWED_TOOLS` 控制。
- 默认 `CLAUDE_PERMISSION_MODE=bypassPermissions`，和 OpenCode 默认 `build` agent 的宽松行为接近，但意味着**所有工具调用自动放行**。需要更严格时改成 `acceptEdits`、`auto`、`dontAsk`、`manual` 或 `plan`；启动日志会为默认模式打印警告。
- `/compact` 在 Claude Code 下不可用（没有等价的无头命令），提示用 `/clear` 开新会话；Claude Code 自身也会在长上下文时自动压缩。
- 每次调用都会创建 `claude` 子进程，首次启动比 HTTP 内核慢一点；`/readyz` 的 `kernel_version` 来自 `claude --version`，`backend` 为 `claudecode`。
- 容器镜像默认只打包 OpenCode；Claude Code 模式建议在宿主机或用自定义镜像提供 `claude` 与登录态。

## VS Code

仓库自带 `.vscode`，用 VS Code 打开仓库根目录即可：

- 推荐扩展：Go、Makefile Tools、YAML、GitHub Actions、EditorConfig。
- `F5` 选择 **Workbench: debug**，会用 `.env` 启动控制面；`WORKBENCH_AGENT=opencode` 时先 `make opencode-serve`。
- **Workbench: test current package** 调试当前包的测试；**Workbench: test service E2E** 需要内核已启动，会真实调用一次模型。
- `Cmd+Shift+P` → **Tasks: Run Task**：`build`、`test`、`test-race`、`lint`、`run`、`opencode: serve`。

`.vscode/settings.json` 默认 `go test -race`、保存时 gofmt、排除 `bin/`、`data/`、`dist/`。`.env` 不会被提交，也不会出现在搜索结果里。

## 部署

服务器默认使用 Claude Code 后端时只需要 workbench unit；使用 OpenCode 后端时再启用 `opencode.service`。

```bash
sudo useradd --system --create-home --home-dir /srv/workbench workbench
sudo install -m 0755 workbench /usr/local/bin/workbench
sudo install -m 0755 opencode /usr/local/bin/opencode
sudo install -d -o workbench -g workbench /srv/workbench/workspace /var/lib/workbench /etc/workbench
sudo install -m 0600 deploy/workbench.env.example /etc/workbench/env
sudo install -m 0644 deploy/systemd/opencode.service deploy/systemd/workbench.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now workbench
# 使用 OpenCode 后端时再启用：sudo systemctl enable --now opencode
```

unit 里已经设置 `Restart=always`、`NoNewPrivileges=true`、`ProtectSystem=strict`，
只允许写 `/srv/workbench` 和 `/var/lib/workbench`。`opencode` 只监听 `127.0.0.1:4096`，
`workbench` 的 HTTP 也只监听本机。Claude Code 模式需要 `claude` 位于 workbench 用户可执行的路径（可用 `CLAUDE_BIN` 指定）并能读写 `~/.claude`。

## 构建与发布

```bash
make test        # 单元测试
make test-race   # 竞态检测
make build       # bin/workbench
make lint        # gofmt + go vet
make opencode    # 下载并校验当前平台 OpenCode
make opencode-linux # 缓存容器构建用的 Linux OpenCode
make skills-sync # 合并 ~/.claude/skills 和 ~/.agents/skills 到 ./skills
make docker      # 构建 workbench + OpenCode 容器镜像
make docker-run  # 用 .env 和 workspace 运行镜像
```

推 `v*` tag 会触发 `.github/workflows/release.yml`：

- 矩阵构建 Linux（glibc）和 macOS 的 amd64/arm64；musl 与 Windows 条目保留在 workflow 中但默认注释。
- 每个包内包含 `workbench`、匹配平台的 `opencode`、README、配置样例、systemd unit 和 OpenCode LICENSE。
- 生成 `checksums.txt` 并发布到 GitHub Release。
- 同时构建并推送 `linux/amd64`、`linux/arm64` 镜像到 `ghcr.io/<owner>/<repo>`；标签为版本号、`major.minor` 和 `latest`（预发布标签不更新 `latest`）。

## HTTP API

当前提供：

```text
GET /healthz
GET /readyz
GET /api/v1/sessions
GET /api/v1/providers
```

契约见 [`api/openapi.yaml`](api/openapi.yaml)。默认只绑定 `127.0.0.1`；后续 Web 页面通过这组接口接入，不要直接暴露 OpenCode 的 4096 端口。

## 排障

- **`kernel did not become ready`**：OpenCode 后端确认 `opencode serve --hostname 127.0.0.1 --port 4096` 已启动、`OPENCODE_BASE_URL` 一致、Basic Auth 密码匹配；Claude Code 后端确认 `claude --version` 能在 workbench 用户下执行，必要时用 `CLAUDE_BIN` 指定绝对路径。
- **Claude Code 提示“提交任务失败”或工具被拒绝**：任务是否真的执行看最终消息里的 `claude 执行失败` / `未返回结果就退出` 和 stderr；鉴权失败请检查 `ANTHROPIC_API_KEY` 或 `claude auth status`；工具返回 permission denied 说明当前权限模式不允许，调整 `CLAUDE_PERMISSION_MODE` 或 `CLAUDE_ALLOWED_TOOLS`。
- **飞书没反应**：看日志是否有 `feishu websocket ready`；确认应用版本已发布、事件订阅是长连接、机器人被拉进群；确认发送者在白名单。
- **飞书收发文件失败**：确认事件订阅包含 `im.message.receive_v1`，并按使用场景开通权限后重新发布版本：
  - 接收消息：单聊需要 `im:message.p2p_msg`（或 `im:message.p2p_msg:readonly`）；群聊需要 `im:message.group_at_msg`（或 `im:message.group_at_msg:readonly`）。群聊里不带 @ 的裸文件消息在默认 `FEISHU_REQUIRE_MENTION=true` 下会被忽略，请引用文件并 @ 机器人（或私聊发送）。
  - 下载消息中的资源（获取消息中的资源文件）：需要 `im:message`、`im:message:readonly` 或 `im:message.history:readonly` 任一权限。
  - 引用/回复文件消息：需要先读取被引用消息（获取指定消息的内容）。单聊需要 `im:message` 或 `im:message:readonly`；群聊还需要 `im:message.group_msg`（获取群组中所有消息）。
  - 发送文件/图片上传：需要 `im:resource` 或 `im:resource:upload`。
  - 大小限制：上传发送文件不超过 30 MB、图片不超过 10 MB，下载资源小于 100 MB；`WORKBENCH_MAX_FILE_BYTES` 默认 20 MiB 也需满足。
- **Telegram 收文件失败**：Bot API 下载文件通常有 20 MB 上限；可以回复带文件的消息再提问。群聊里需要在 BotFather 关闭 privacy mode 或把机器人设为管理员才能收到非命令消息（@ 机器人或回复机器人的消息通常仍会收到）。
- **Telegram 一直 401/409**：token 错误，或同一个 bot 还有另一个进程在 `getUpdates`。同一 token 只能有一个长轮询消费者。
- **Telegram 连接 EOF/超时**：需要出站代理。确认 `HTTPS_PROXY` 对 workbench 进程可见（`make run` 会读取 `.env`）；日志里的 `telegram connect failed; retrying` 不会影响飞书。
- **飞书报 `card contains invalid image keys`**：卡片 Markdown 只接受上传后的 `image_key`，外部图片 URL 会被拒绝。workbench 已把 `![alt](url)` 转成链接；如果仍出现，检查模型是否输出了原始 `<img>` 标签。
- **审批按钮点了没反应**：确认飞书卡片回调 `card.action.trigger` 已订阅；Telegram 回调数据只包含短审批 ID，过期后会提示“审批已过期”。
- **消息更新太频繁/429**：把 `WORKBENCH_STREAM_INTERVAL` 调到 `2s` 或 `3s`。
- **任务卡住**：`/status` 看状态，`/stop` 中断；内核日志在 `opencode serve` 的终端或 systemd journal 里。

## 安全

- 白名单为空即拒绝所有人；不要把空白名单暴露在公网机器人上。
- 只监听 `127.0.0.1`；公网入口必须加隧道/反代和鉴权。
- `.env` / `/etc/workbench/env` 权限保持 `600`，不要提交。
- Agent 以内核进程用户运行，能读写 `WORKBENCH_WORKDIR`；不要指向 `/` 或包含密钥的目录。用户上传的文件保存在工作目录的 `.workbench/uploads/` 下；AI 只能把工作目录内（解析符号链接后）的文件发回，发送前仍应留意文件内容。
- 审批超时默认拒绝，避免内核无限等待。
- Claude Code 默认 `CLAUDE_PERMISSION_MODE=bypassPermissions`，所有工具调用自动放行且不支持交互审批；在多人或高权限主机上建议改为 `acceptEdits`/`dontAsk`/`plan`，并限制 `CLAUDE_ALLOWED_TOOLS`。
