# 运行时与部署

## 环境变量

| 变量 | 用途 |
| --- | --- |
| `DEEPSEEK_API_KEY` | 调用模型改写简报；缺失时降级为裸标题列表 |
| `HOT_NEWS_MODEL` | 模型名，默认 `deepseek-chat` |
| `FEISHU_APP_ID` / `FEISHU_APP_SECRET` | 飞书应用凭证，发送消息需要 |
| `HOT_NEWS_CHAT_ID` / `DAILY_BRIEF_CHAT_ID` / `WEATHER_CHAT_ID` / `FEISHU_CHAT_ID` | 目标会话 ID，按此顺序取第一个非空值 |
| `WORKBENCH_ROOT` | workbench 项目根目录（可选；未设置时向上查找 `go.mod` 或 `.env`） |
| `WORKBENCH_ENV` | 显式指定环境文件路径（可选） |
| `WORKBENCH_DB` | workbench SQLite 路径，用于在未指定 chat_id 时查最近的飞书会话 |

`.env` 查找顺序：`$WORKBENCH_ENV` → `$WORKBENCH_ROOT/.env` → 当前目录 `.env` → `/etc/workbench/env`，找到第一个存在的文件即停；已存在的进程环境变量优先，不会被覆盖。

不依赖固定的绝对路径；把整个 `daily-brief/` 目录复制到 Claude Code / OpenCode 的任意 skills 目录即可在其他机器上使用，只要提供上面需要的环境变量。

## chat_id 解析顺序

1. 命令行 `--chat-id`
2. 环境变量 `HOT_NEWS_CHAT_ID` → `DAILY_BRIEF_CHAT_ID` → `WEATHER_CHAT_ID` → `FEISHU_CHAT_ID`
3. SQLite 查询：按顺序尝试 `--db`、`$WORKBENCH_DB`、`<root>/data/workbench.db`、`<cwd>/data/workbench.db` 中存在的第一个库，取 `sessions` 表最近一条 `platform='feishu'` 的 `chat_id`

## 数据源与降级

并行请求，互不阻塞：

- 综合：百度热搜（失败回退头条热榜），再补新浪新闻 `lid=2509`、`lid=2515` 的近期条目（带摘要，仅保留 3 天内）
- 财经：百度财经（失败回退新浪财经 `lid=2516`），再补新浪财经 `lid=2516` 的近期条目

全部按标题去重。抓取失败只往 stderr 打日志；全部来源都没有候选时报错退出。

发送链路：优先 `msg_type=post` 富文本；飞书返回非 0 时回退 `msg_type=text` 纯文本；模型调用失败或没有 `DEEPSEEK_API_KEY` 时直接发原始标题列表。

## 定时任务接入

workbench 内置调度器读取 `WORKBENCH_SCHEDULES` 指向的 JSON 文件，每天 06:00（Asia/Shanghai）执行，不依赖 OpenCode：

```bash
python3 "$WORKBENCH_ROOT/workspace/.claude/skills/daily-brief/scripts/brief.py" --send
```

脚本会自动定位项目根目录和 `.env`。其他服务器上把整个 `daily-brief/` 放到任意 skills 目录后，在调度配置或 cron/systemd timer 里执行 `python3 <skill>/scripts/brief.py --send` 即可，也可设置 `HOT_NEWS_CHAT_ID` 指定会话。

预览时把 `--send` 换成 `--dry-run`。
