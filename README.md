# coding-agent-workbench

在浏览器和飞书里使用同一个编码 Agent 工作台。

Open WebUI 是唯一后端，Open Terminal 在隔离容器里提供命令和文件工具；默认 direct 模式由 Open WebUI 直接调用 OpenAI 兼容模型。需要原生 Claude Code / Codex 时，把 Open Terminal 换成 `agents` 镜像即可。飞书桥只负责消息与卡片，不维护自己的 Agent 会话；浏览器和飞书看到的是同一段会话、同一个工作区。

支持三种执行模式：

| 模式 | 底层 | 适用场景 |
| --- | --- | --- |
| `claude-code` | Open Terminal 内的 `claude` CLI | 有 Anthropic 兼容网关或 Claude 账号 |
| `codex` | Open Terminal 内的 `codex` CLI | 有 OpenAI 账号 / API Key，或能完成设备登录 |
| `direct` | Open WebUI 直连 OpenAI 兼容模型 + Terminal 工具 | 默认模式；不需要任何 CLI |

> 默认 `slim` 镜像只带 Terminal 工具，不带 `claude`/`codex`。使用前两种模式需要把 `OPEN_TERMINAL_IMAGE` 换成 `...:0.18.9-agents`。

```mermaid
flowchart LR
    Browser["浏览器"] --> WebUI["Open WebUI<br/>会话 / 文件树 / diff / 审批 / REST API"]
    Feishu["飞书 App"] --> Bridge["feishu-bridge"]
    Bridge --> WebUI

    WebUI --> Terminal["Open Terminal 容器<br/>workspace"]
    Terminal --> Claude["claude CLI<br/>agents 镜像"]
    Terminal --> Codex["codex CLI<br/>agents 镜像"]

    WebUI -.->|direct 模式| Model["OpenAI 兼容模型"]
```

完整设计说明见 [`docs/方案设计.md`](docs/方案设计.md)。

## 目录

```text
docker-compose.yml       Open WebUI + Open Terminal + 飞书桥
.env.example             所有配置项
Makefile                 init / up / bootstrap / logs / test / lint / speedtest
scripts/init_env.py      创建 .env，生成随机密钥
scripts/bootstrap.py     自动建管理员、API Key，并检查模型
scripts/speedtest.py     HTTP / Docker Registry 测速（仅标准库）
scripts/open-terminal-slim/  ghcr 拉不动时本地构建 Open Terminal slim
feishu-bridge/           飞书薄桥（Python，src 布局）
.vscode/                 Python 解释器、Pylance、pytest、ruff 配置
workspace/               默认挂载给 Agent 的项目目录
```

## 快速开始

依赖：Docker Engine + Docker Compose v2（本地 macOS 也可用 Docker Desktop / Colima）。

```bash
# 1. 生成 .env 和随机密钥（WEBUI_SECRET_KEY / OPEN_TERMINAL_API_KEY / 管理员密码）
make init

# 2. 编辑 .env：
#    Claude Code 填 DEEPSEEK_API_KEY；Codex 填 OPENAI_API_KEY；
#    direct 模式填 OPENWEBUI_OPENAI_API_KEY；用飞书再填 FEISHU_APP_ID / SECRET
$EDITOR .env

# 3. 启动并自动初始化
make up
```

`make up` 会做三件事：拉取/启动容器、创建 Open WebUI 管理员并写入 API Key、重启飞书桥读取新配置。首次启动后可以执行 `make doctor` 再确认一遍。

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

- `auto`（默认）：由后端按工具策略自动判断，能自动放行的直接执行，其余弹卡片；不同 provider 的判定能力可能不同。direct 模式没有配置 decisions 引擎时，后端无法判断风险，通常会退化为每个工具都询问。
- `ask`：每个工具调用都要确认。
- `full`：全部放行，仅建议在完全可信的任务里临时使用。飞书里如果不想看到审批卡片，把它设为 `full`。

在飞书里发起的会话会以 `飞书 · 任务摘要` 为标题出现在浏览器里，之后可以在浏览器继续查看文件树、diff 和完整输出。

## 选择底层 Agent

默认是 `direct` + `slim`。下面两种原生 CLI 模式需要先把 `OPEN_TERMINAL_IMAGE` 换成 `0.18.9-agents`；`slim`/`alpine` 镜像里没有这些命令。

```bash
# .env
OPEN_TERMINAL_IMAGE=ghcr.io/open-webui/open-terminal:0.18.9-agents
make up
```

### Claude Code（需要 agents 镜像）

Compose 会为容器注入：

```bash
ANTHROPIC_BASE_URL=https://api.deepseek.com/anthropic
ANTHROPIC_AUTH_TOKEN=<DEEPSEEK_API_KEY>
ANTHROPIC_MODEL=            # 留空使用 CLI 默认模型
```

也可以把 `ANTHROPIC_BASE_URL` 换成其它 Anthropic 兼容网关。

### Codex（需要 agents 镜像）

Codex 也由 Open Terminal 的 `agents` 镜像内置，桥不绑定具体 CLI：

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

注意：`.env` 里的 `ANTHROPIC_BASE_URL` / `DEEPSEEK_API_KEY` 是给 Claude Code 用的 Anthropic 兼容网关，Codex 不会使用它。Codex 需要 OpenAI 账号或 OpenAI 兼容的 `OPENAI_API_KEY`。

### direct 模式（默认）

默认模式。Open WebUI 直接调用一个 OpenAI 兼容模型，同时使用 Open Terminal 的文件和命令工具：

```bash
# .env
OPENWEBUI_OPENAI_BASE_URL=https://api.deepseek.com/v1
OPENWEBUI_OPENAI_API_KEY=sk-你的deepseek-key
# 可选；留空会自动优先选择 deepseek 模型
OPENWEBUI_DIRECT_MODEL=deepseek-flash
# 默认已是 direct；保留用于显式指定
OPENWEBUI_AGENT_PROVIDER=direct
```

```bash
make up
```

然后在飞书里 `/agent direct`，或直接把 `OPENWEBUI_AGENT_PROVIDER=direct` 作为默认。

direct 模式不依赖 `claude` / `codex` 二进制，只需要模型支持 function calling。Open WebUI 会把 `machine_id` 对应的 Terminal 工具（读写文件、执行命令、搜索等）注入给模型，审批仍然走同一套卡片按钮。

浏览器里体验 direct：选择 Terminal（`open-terminal`）和普通模型（例如 `deepseek-flash`），直接对话即可；不需要选 `agent:` 开头的 Agent 模型。当前 DeepSeek 接口返回的模型是 `deepseek-flash` 和 `deepseek-v4-pro`。

注意：direct 模式是普通模型 + 工具循环，不是原生编码 Agent；复杂任务的效果取决于模型本身，但不需要任何 CLI，适合作为默认或兜底。

## 本地开发与 VS Code

```bash
cd feishu-bridge
uv sync --extra dev                         # 创建 .venv 并安装开发依赖
uv run --extra dev pytest -q                # 全部测试
uv run --extra dev pytest tests/test_service.py::test_message_starts_turn_and_approval_resolves -q
uv run --extra dev ruff check .
uv run --extra dev ruff format .
```

仓库自带 `.vscode/settings.json`：

- 解释器指向 `feishu-bridge/.venv/bin/python`
- Pylance 通过 `python.analysis.extraPaths` 找到 `feishu-bridge/src`
- pytest 以 `feishu-bridge` 为工作目录
- Ruff 作为 Python 默认格式化器

如果 VS Code 仍显示导入报错：`Cmd+Shift+P` → **Python: Select Interpreter** → 选 `.venv`，再执行 **Python: Restart Language Server**。

命令行类型检查（需要 Node.js）：

```bash
cd feishu-bridge
npx --yes pyright -p pyrightconfig.json
```

## 常用命令

```bash
make ps          # 容器状态
make logs        # 全部日志
make up          # 构建/启动，并重新初始化管理员、API Key、模型检查
make restart     # 只重建飞书桥（改桥相关 .env 后）
make bootstrap   # 重新初始化管理员 / API Key / 模型检查
make doctor      # 只检查，不写配置
make test        # 飞书桥单元测试
make lint        # ruff 检查
make fmt         # ruff 格式化
make speedtest   # HTTP / 镜像仓库测速
make terminal-image  # 本地构建 Open Terminal slim（ghcr 拉不动时）
make down        # 停止（保留数据卷）
```

改了 Open WebUI / Terminal 相关环境变量时用 `make up`；只改飞书桥的配置时 `make restart` 就够了。

飞书桥日志同时输出到 stdout 和 `/data/logs/bridge.log`，滚动保留 5 个 10MB 文件：

```bash
docker compose exec feishu-bridge tail -f /data/logs/bridge.log
```

日志字段固定为 `event=... session=... chat=... run=... tool=... outcome=...`。需要接入 Loki/ELK 时设置 `LOG_FORMAT=json`。

## 测速

`scripts/speedtest.py` 只用标准库，可以测任意 HTTP(S) 地址，也可以按 OCI/Docker Registry 协议解析 manifest 并下载镜像层，用来区分「带宽慢」和「镜像源/代理慢」。

```bash
# HTTP（阿里云 + Cloudflare）和项目镜像仓库，各测 15 秒
make speedtest

# 任意 URL；--bytes 是硬上限
python3 scripts/speedtest.py http --url https://example.com/file.bin --duration 20
python3 scripts/speedtest.py http --url https://mirrors.aliyun.com/ubuntu/ls-lR.gz --bytes 20MB

# Docker/OCI 镜像：匿名 token + 选择平台，再下载最大层的前 20 MiB
python3 scripts/speedtest.py registry \
  --image ghcr.io/open-webui/open-terminal:0.18.9-slim \
  --bytes 20MB --platform linux/arm64

# 机器可读
python3 scripts/speedtest.py all --json
```

默认行为：

- HTTP：默认测阿里云 `https://mirrors.aliyun.com/ubuntu/ls-lR.gz` 和 Cloudflare `https://speed.cloudflare.com/__down?bytes=100000000`，各最多 15 秒；任一成功即返回 0，方便区分国内带宽和国际出口。
- Registry：`ghcr.io/open-webui/open-terminal:0.18.9-slim` 的最大层，默认最多 20 MiB；`--platform` 默认取当前机器架构。
- 代理：读取 `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY`；`--no-proxy` 直连，`--proxy http://127.0.0.1:7897` 显式指定。
- `CERTIFICATE_VERIFY_FAILED`：优先安装 Python CA 证书；临时测速可加 `--insecure`（不校验证书，不要用于正式请求）。
- `UNEXPECTED_EOF_WHILE_READING` / `SSL_ERROR_SYSCALL`：通常是目标或代理链路不可达，换 `--url`、`--no-proxy` 或代理节点；`--insecure` 一般无效。
- 输出同时给 `MiB/s`（1024²）和 `Mbps`（10⁶ bit/s）。

注意：宿主机测速走宿主机代理；容器里的 `docker pull` 走 Colima/Lima VM 的代理（常见是 `192.168.5.2:7897`）。两条路径可能不同，结果只代表对应路径的吞吐。

## 排障

- **页面打不开**：确认端口映射是 `3000:8080`；`make logs` 等待 `Uvicorn running`。
- **镜像拉取很慢或 `unexpected EOF`**：这是 ghcr 连接中断，不是配置错误。先确认是带宽还是镜像源：
  ```bash
  make speedtest
  # 或只测同一个镜像仓库
  python3 scripts/speedtest.py registry --image ghcr.io/open-webui/open-terminal:0.18.9-slim
  ```
  如果阿里云成功、Cloudflare/GHCR 失败，说明本机有网但国际出口或代理节点不通，不是「没连 VPN」这么简单。国内网络可改用 ghcr 镜像源（`ghcr.nju.edu.cn` 已实测 manifest 可访问，路径与 ghcr.io 一致）：
  ```dotenv
  # .env
  OPEN_WEBUI_IMAGE=ghcr.nju.edu.cn/open-webui/open-webui:v0.13.5-slim
  OPEN_TERMINAL_IMAGE=ghcr.nju.edu.cn/open-webui/open-terminal:0.18.9-slim
  ```
  ```bash
  make up
  ```
  镜像源的大层速度仍可能受源站影响；条件允许时也可以给 Colima/Lima 配置 HTTP/HTTPS 代理后重试。删除这两个变量即回退到官方 `ghcr.io` 地址。
  如果进程在但日志长时间停在 `Waiting`、完全没有下载数据，可以直接在本地构建同版本镜像（官方 PyPI 包 + 上游 entrypoint）：
  ```bash
  make terminal-image
  make up
  ```
  `make terminal-image` 会读取 `.env` 里的 `OPEN_TERMINAL_IMAGE` 作为 tag，不需要改配置。构建细节见 `scripts/open-terminal-slim/README.md`。
- **看不到 Agent 模型 / `/agent` 只有 direct**：默认 `slim` 镜像没有 `claude`/`codex`，这是预期。要用原生 Agent，把 `OPEN_TERMINAL_IMAGE` 换成 `0.18.9-agents`，再确认 CLI 已认证：Claude Code 检查 `DEEPSEEK_API_KEY` / `ANTHROPIC_BASE_URL`；Codex 在容器内执行 `codex login --device-auth` 或配置 `OPENAI_API_KEY`。同时确认 `open-terminal` 在运行、`OPENWEBUI_WORKDIR` 目录存在。
- **`/agent codex` 报没有可用模型**（使用 agents 镜像时）：Codex 未登录或 `codex` 不在 PATH。进入容器执行 `codex login --device-auth`，再 `make doctor`。
- **两个 CLI 都用不了**：默认就是 `direct`，配置 `OPENWEBUI_OPENAI_BASE_URL` / `OPENWEBUI_OPENAI_API_KEY` 后即可用普通模型 + Terminal 工具；`make doctor` 会列出直连模型。
- **飞书没反应**：确认桥日志里出现 `feishu.connecting` / `bridge.ready`；检查 App ID/Secret、长连接事件和版本发布；确认发送者在白名单。
- **审批卡片没出现**：确认 compose 里 `ENABLE_TOOL_PERMISSIONS=true`；`full` 模式本来就不会询问。
- **改了 `OPEN_TERMINAL_API_KEY` 后连不上 Terminal**：这个值在 Open WebUI 首次启动时会写入数据库，后续改 `.env` 不会自动覆盖。到 **Settings → Admin → Machines** 更新，或清空 `open-webui-data` 重新初始化。

## 安全

- 端口只绑 `127.0.0.1`，公网入口必须加鉴权。
- 飞书薄桥默认拒绝所有未列入 `FEISHU_ALLOWED_OPEN_IDS` 的用户；未配置白名单时不响应任何人。
- Agent 在独立容器里运行，只把 `workspace/` 挂进去，不挂宿主机根目录。
- `.env` 权限保持 `600`，不要提交；`make init` 会自动设置。
- 定期备份 `open-webui-data`、`open-terminal-home`、`feishu-bridge-data` 三个卷。

## 相关文档

- [方案设计](docs/方案设计.md) — 架构、数据流、审批与降级设计
- [CLAUDE.md](CLAUDE.md) — 给后续编码 Agent 的项目约定与 API 契约
