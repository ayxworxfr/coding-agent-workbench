# coding-agent-workbench

在浏览器和飞书里使用同一个 Claude Code 工作台。

Open WebUI 是唯一后端，Open Terminal 在隔离容器里运行 `claude`，飞书桥只负责消息与卡片。浏览器和飞书看到的是同一段会话、同一个工作区。

```text
浏览器  ──┐
          ├──►  Open WebUI（会话 / 文件树 / diff / 审批 / REST API）
飞书 App ─┘            │
                        │  Open Terminal 连接（Bearer）
                        ▼
              Open Terminal 容器（claude CLI / workspace）
                        │  ANTHROPIC_BASE_URL = DeepSeek 兼容网关
                        ▼
                  DeepSeek 模型接口
```

完整设计说明见 [`docs/方案设计.md`](docs/方案设计.md)。

## 目录

```text
docker-compose.yml       Open WebUI + Open Terminal + 飞书桥
.env.example             所有配置项
Makefile                 init / up / bootstrap / logs / test
scripts/init_env.py      创建 .env，生成随机密钥
scripts/bootstrap.py     自动建管理员、API Key，并检查 Agent 模型
feishu-bridge/           飞书薄桥（Python）
workspace/               默认挂载给 Agent 的项目目录
```

## 快速开始

依赖：Docker Engine + Docker Compose v2（本地 macOS 也可用 Docker Desktop / Colima）。

```bash
# 1. 生成 .env 和随机密钥（WEBUI_SECRET_KEY / OPEN_TERMINAL_API_KEY / 管理员密码）
make init

# 2. 编辑 .env，至少填写 DEEPSEEK_API_KEY；用飞书再填 FEISHU_APP_ID / SECRET
$EDITOR .env

# 3. 启动并自动初始化
make up
```

`make up` 会做三件事：启动容器、创建 Open WebUI 管理员并写入 API Key、重启飞书桥读取新配置。

访问：

- 本机：<http://127.0.0.1:3000>
- 服务器：先建立隧道 `ssh -L 3000:127.0.0.1:3000 用户@服务器IP`，再打开 <http://localhost:3000>

管理员账号在 `.env` 的 `OPENWEBUI_ADMIN_EMAIL` / `OPENWEBUI_ADMIN_PASSWORD`。端口只绑定 `127.0.0.1`，公网访问请走 Cloudflare Tunnel 或带鉴权的 Nginx。

### 把项目放进工作区

默认把仓库里的 `workspace/` 挂到容器的 `/home/user/workspace`。服务器上建议直接挂已有仓库：

```bash
# .env
WORKSPACE_PATH=/srv/projects/my-repo
```

改完执行 `make up`。在飞书里用 `/cwd /home/user/workspace/my-repo` 可以切换工作目录（下一条消息新建会话）。

## 飞书接入

1. 在[飞书开放平台](https://open.feishu.cn/)创建企业自建应用，启用机器人能力。
2. 权限：接收消息、以应用身份发消息（`im:message`、`im:message:send_as_bot` 等）。
3. 事件订阅选择**长连接**，添加 `im.message.receive_v1`；卡片交互添加 `card.action.trigger`。
4. 发布应用版本，把 App ID / Secret 写入 `.env`。
5. `make restart`，在飞书里给机器人发一条消息。

首次发送会收到“未授权”，并带上你的 `open_id`。把它加入 `.env` 的 `FEISHU_ALLOWED_OPEN_IDS`（逗号分隔），再执行 `make restart`。

群聊默认需要 `@机器人`；可通过 `FEISHU_REQUIRE_MENTION=false` 关闭。需要限定群聊时填 `FEISHU_ALLOWED_CHAT_IDS`。

### 飞书里的用法

直接发文字就是任务。命令：

| 命令 | 作用 |
| --- | --- |
| `/new` | 清空映射，下一条消息新建 Open WebUI 会话 |
| `/stop` | 停止当前任务 |
| `/status` | 查看会话 ID、Agent、模型、工作目录 |
| `/agent` | 列出可用的底层 Agent；`/agent codex` 切换 |
| `/cwd <容器内绝对路径>` | 切换工作目录并新建会话 |
| `/answer <内容>` | 回答 Agent 的追问 |
| `/help` | 帮助 |

工具审批会以卡片按钮出现。审批模式由 `BRIDGE_TOOL_APPROVAL_MODE` 控制：

- `auto`（默认）：Claude 自己审常规操作，只把高风险操作抛给人。
- `ask`：每个工具调用都要确认。
- `full`：全部放行。

在飞书里发起的会话会以 `飞书 · 任务摘要` 为标题出现在浏览器里，之后可以在浏览器继续查看文件树、diff 和完整输出。

### 切换底层 Agent：Claude Code / Codex

默认使用 Claude Code。Codex 也由 Open Terminal 内置，桥不绑定具体 CLI：

```bash
# 全局默认
OPENWEBUI_AGENT_PROVIDER=codex
```

或在飞书里按会话切换（会清空当前会话映射）：

```text
/agent                # 查看可用 Agent
/agent codex          # 下一条消息改用 Codex
/agent claude-code    # 切回 Claude Code
/agent default        # 恢复 .env 里的默认值
```

Codex 需要先认证，二选一：

```bash
# 1. 设备登录（推荐，凭据持久化在 open-terminal-home 卷）
docker compose exec -it open-terminal codex login --device-auth

# 2. API Key：在 .env 填 OPENAI_API_KEY，然后重建容器
# OPENAI_API_KEY=sk-...
make up
```

注意：当前 `.env` 里的 `ANTHROPIC_BASE_URL` / `DEEPSEEK_API_KEY` 是给 Claude Code 用的 Anthropic 兼容网关，Codex 不会使用它。Codex 需要 OpenAI 账号或 OpenAI 兼容的 `OPENAI_API_KEY`。

### 两个 CLI 都不可用：direct 模式

如果云服务器无法登录 Claude Code / Codex，可以让 Open WebUI 直接调用一个 OpenAI 兼容模型，同时继续使用 Open Terminal 的文件和命令工具：

```bash
# .env
OPENWEBUI_OPENAI_BASE_URL=https://api.deepseek.com/v1
OPENWEBUI_OPENAI_API_KEY=sk-你的deepseek-key
# 可选；留空会自动优先选择 deepseek 模型
OPENWEBUI_DIRECT_MODEL=deepseek-chat
# 可选：全局默认改成 direct
OPENWEBUI_AGENT_PROVIDER=direct
```

```bash
make up
```

然后在飞书里 `/agent direct`，或直接把 `OPENWEBUI_AGENT_PROVIDER=direct` 作为默认。

direct 模式不依赖 `claude` / `codex` 二进制，只需要模型支持 function calling。Open WebUI 会把 `machine_id` 对应的 Terminal 工具（读写文件、执行命令、搜索等）注入给模型，审批仍然走同一套卡片按钮。

注意：direct 模式是普通模型 + 工具循环，不是原生编码 Agent；复杂任务的效果取决于模型本身，但作为云服务器上的兜底可用。

## 常用命令

```bash
make ps          # 容器状态
make logs        # 全部日志
make restart     # 重建飞书桥（改 .env 后）
make bootstrap   # 重新初始化管理员 / API Key / 模型检查
make doctor      # 只检查，不写配置
make down        # 停止（保留数据卷）
```

飞书桥日志同时输出到 stdout 和 `/data/logs/bridge.log`，滚动保留 5 个 10MB 文件：

```bash
docker compose exec feishu-bridge tail -f /data/logs/bridge.log
```

日志字段固定为 `event=... session=... chat=... run=... tool=... outcome=...`。需要接入 Loki/ELK 时设置 `LOG_FORMAT=json`。

## 开发飞书桥

```bash
cd feishu-bridge
uv run --extra dev pytest -q                 # 全部测试
uv run --extra dev pytest tests/test_service.py::test_message_starts_turn_and_approval_resolves -q
uv run --extra dev ruff check .
uv run --extra dev ruff format .
```

桥的协议细节（Open WebUI 请求形态、审批 resolve、会话映射）见 `CLAUDE.md`。

## 排障

- **页面打不开**：确认端口映射是 `3000:8080`；`make logs` 等待 `Uvicorn running`。
- **看不到 Agent 模型**：`make doctor`。确认对应 CLI 已认证：Claude Code 检查 `DEEPSEEK_API_KEY` / `ANTHROPIC_BASE_URL`；Codex 在容器内执行 `codex login --device-auth` 或配置 `OPENAI_API_KEY`。同时确认 `open-terminal` 在运行、`OPENWEBUI_WORKDIR` 目录存在。
- **`/agent codex` 报没有可用模型**：Codex 未登录或 `codex` 不在 PATH。进入容器执行 `codex login --device-auth`，再 `make doctor`。
- **两个 CLI 都用不了**：配置 `OPENWEBUI_OPENAI_BASE_URL` / `OPENWEBUI_OPENAI_API_KEY`，用 `/agent direct` 走普通模型 + Terminal 工具。`make doctor` 会列出直连模型。
- **飞书没反应**：确认桥日志里出现 `feishu.connecting`/`bridge.ready`；检查 App ID/Secret、长连接事件和版本发布；确认发送者在白名单。
- **审批卡片没出现**：确认 compose 里 `ENABLE_TOOL_PERMISSIONS=true`；`full` 模式本来就不会询问。
- **改了 `OPEN_TERMINAL_API_KEY` 后连不上 Terminal**：这个值在 Open WebUI 首次启动时会写入数据库，后续改 `.env` 不会自动覆盖。到 **Settings → Admin → Machines** 更新，或清空 `open-webui-data` 重新初始化。

## 安全

- 端口只绑 `127.0.0.1`，公网入口必须加鉴权。
- 飞书薄桥默认拒绝所有未列入 `FEISHU_ALLOWED_OPEN_IDS` 的用户；未配置白名单时不响应任何人。
- Agent 在独立容器里运行，只把 `workspace/` 挂进去，不挂宿主机根目录。
- `.env` 权限保持 `600`，不要提交；`make init` 会自动设置。
- 定期备份 `open-webui-data`、`open-terminal-home`、`feishu-bridge-data` 三个卷。
