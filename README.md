# workbench

用飞书或 Telegram 远程指挥一个能读写文件、执行命令的编码 Agent。

控制面是 Go 单二进制，执行内核是 [OpenCode](https://github.com/anomalyco/opencode) `serve`。两者同机旁挂：控制面只监听本机 HTTP，内核只监听 `127.0.0.1:4096`，手机端通过两条出站长连接接入，不需要公网域名、证书或端口映射。

> `main` 是 Go 重写版本。旧的 Python + Open WebUI + Open Terminal 实现归档在 `archive/python-v1` 分支和 `python-v1.0.0` tag。

## 架构

设计背景与取舍见 [`docs/远程编码工作台 方案设计.md`](docs/远程编码工作台%20方案设计.md)。

```mermaid
flowchart LR
    F["飞书 App"] -->|WebSocket 长连接| W["workbench<br/>Go 单二进制"]
    T["Telegram"] -->|getUpdates 长轮询| W
    W -->|HTTP + SSE<br/>127.0.0.1:4096| O["opencode serve<br/>编码内核"]
    O -->|HTTPS| D["DeepSeek / OpenAI 兼容模型"]
    W --> S[("SQLite<br/>会话 / 任务 / 审批 / 去重")]
    W -->|/healthz + REST| A["本地观测 / 后续 Web"]
```

- `internal/channel/feishu`：飞书官方 Go SDK，长连接收事件，Card 2.0 状态标题、分区正文、工具活动与审批按钮。
- `internal/channel/telegram`：Telegram Bot API 长轮询，Markdown→HTML 渲染、`editMessageText` 流式更新与内联键盘。
- `internal/service`：会话映射、单轮串行、事件归一、流式节流、审批生命周期，输出结构化 `Outbound`。
- `internal/render`：两个渠道共用的工具名称、状态图标、工具参数摘要和 Markdown 扫描规则。
- `internal/agent/opencode`：OpenCode HTTP/SSE 适配器，同时兼容 1.x 的 `permission.asked` 和 2.x 的 `permission.v2.asked`。
- `internal/store`：纯 Go SQLite（`modernc.org/sqlite`），无 CGO。
- `internal/httpapi`：`/healthz`、`/readyz` 和只读会话/模型接口，为后续 Web 页面预留。

## 能力

- 飞书和 Telegram 双入口，各自独立会话，互不串上下文。
- 流式文本；按状态显示标题（执行中 / 已完成 / 失败 / 超时 / 已停止），飞书用不同卡片颜色区分。
- 标题同时显示模型、上下文占用和会话累计花费；页脚显示上下文 token、缓存命中率、本轮花费和用时。数据来自 OpenCode 的模型列表、`session.usage.updated` 和 `session.step.ended`；未知指标自动省略，免费模型显示“免费”。例如：`✅ DeepSeek Flash · 2% · 会话 $0.024`，页脚 `上下文 19K/1M · 缓存 88% · 本轮 $0.001 · 用时 1m23s`。
- 正文、工具调用、审批、用时按区域分开；工具调用显示中文名称、关键参数和状态图标，最多展示最近 6 条。
- 飞书 Markdown 适配：`---` 转 `<hr>`、标题补空格、任务列表转 ☑/☐、表格前后留空、流式未闭合代码块自动收口；Telegram 把 Markdown 转成 HTML，代码块、链接和任务列表都能正常显示，表格转成表头加列表行。
- 工具审批：允许一次 / 总是允许 / 拒绝；超时自动拒绝。是否弹出审批由 OpenCode 的权限规则决定；默认 `build` agent 允许大多数工具，需要更严格时在 OpenCode 侧配置 `permissions`。
- `/stop` 中断当前轮，`/new` 或 `/clear` 重置内核会话，`/compact` 把当前上下文压缩成摘要，`/cwd` 切换工作目录。压缩期间不会接受新任务，完成或失败都会单独通知。
- 重启后把未完成任务标记为 aborted，不伪造“仍在运行”。
- 事件去重持久化到 SQLite，长连接重投不会重复执行。
- 跨平台构建：Linux / macOS / Windows × amd64 / arm64。
- GitHub Actions 自动测试、打包 workbench + 匹配平台的 OpenCode 二进制，并构建容器镜像。

## 快速开始

依赖：Go 1.26+、OpenCode `v2.4.4`、一个模型供应商的 API Key。

```bash
# 1. 下载当前平台的 OpenCode 到 ./bin（校验 SHA256）
make opencode

# 2. 配置
cp .env.example .env
chmod 600 .env
$EDITOR .env

# 3. 启动内核（另开一个终端；读取 .env 里的 OPENCODE_SERVER_PASSWORD）
make opencode-serve

# 4. 启动控制面
make run
```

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

白名单为空时拒绝所有人，并回复对方的 ID，方便首次接入。生产环境不要留空运行。

## Docker

镜像内同时包含 workbench 和匹配架构的 OpenCode 内核，不需要再装 Go、OpenCode 或 systemd。

```bash
cp .env.example .env
chmod 600 .env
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
| `/status` | 查看会话 ID、内核会话、工作目录、任务状态 |
| `/cwd /absolute/path` | 切换工作目录并新建内核会话 |
| `/help` | 帮助 |

直接发送文字就是任务。同一会话同一时间只允许一轮；运行中发新任务会被拒绝，先 `/stop`。

## OpenCode 与模型

控制面启动时会：

1. 轮询 `GET /global/health`，超过 `OPENCODE_STARTUP_TIMEOUT` 失败退出。
2. 如果配置了 `OPENCODE_API_KEY`，调用 `PUT /auth/{provider}` 写入供应商凭据。
3. 连接 `GET /global/event`，断线指数退避重连；重连后拉取一次会话消息补齐文本。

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

## VS Code

仓库自带 `.vscode`，用 VS Code 打开仓库根目录即可：

- 推荐扩展：Go、Makefile Tools、YAML、GitHub Actions、EditorConfig。
- `F5` 选择 **Workbench: debug**，会用 `.env` 启动控制面（先 `make opencode-serve` 把内核跑起来）。
- **Workbench: test current package** 调试当前包的测试；**Workbench: test service E2E** 需要内核已启动，会真实调用一次模型。
- `Cmd+Shift+P` → **Tasks: Run Task**：`build`、`test`、`test-race`、`lint`、`run`、`opencode: serve`。

`.vscode/settings.json` 默认 `go test -race`、保存时 gofmt、排除 `bin/`、`data/`、`dist/`。`.env` 不会被提交，也不会出现在搜索结果里。

## 部署

服务器上建议两个 systemd unit：

```bash
sudo useradd --system --create-home --home-dir /srv/workbench workbench
sudo install -m 0755 workbench /usr/local/bin/workbench
sudo install -m 0755 opencode /usr/local/bin/opencode
sudo install -d -o workbench -g workbench /srv/workbench/workspace /var/lib/workbench /etc/workbench
sudo install -m 0600 deploy/workbench.env.example /etc/workbench/env
sudo install -m 0644 deploy/systemd/opencode.service deploy/systemd/workbench.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now opencode workbench
```

unit 里已经设置 `Restart=always`、`NoNewPrivileges=true`、`ProtectSystem=strict`，
只允许写 `/srv/workbench` 和 `/var/lib/workbench`。`opencode` 只监听 `127.0.0.1:4096`，
`workbench` 的 HTTP 也只监听本机。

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

- **`kernel did not become ready`**：确认 `opencode serve --hostname 127.0.0.1 --port 4096` 已启动，`OPENCODE_BASE_URL` 一致；如果设置了 Basic Auth，确认 `OPENCODE_PASSWORD` 与内核的 `OPENCODE_SERVER_PASSWORD` 相同。
- **飞书没反应**：看日志是否有 `feishu websocket ready`；确认应用版本已发布、事件订阅是长连接、机器人被拉进群；确认发送者在白名单。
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
- Agent 以内核进程用户运行，能读写 `WORKBENCH_WORKDIR`；不要指向 `/` 或包含密钥的目录。
- 审批超时默认拒绝，避免内核无限等待。
