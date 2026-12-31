---
name: daily-brief
description: '每日热点/早报简报：抓取中文热搜和财经新闻，用模型筛选并改写成可读简报，按飞书富文本排版推送。Use when the user asks 每日热点、热点简报、早报、新闻推送、定时推送热点、daily brief、hot news digest，或要调整简报的来源、筛选规则和排版。'
---

# 每日简报

把一堆标题党热搜变成手机上能一眼看完的简报：抓候选 → 模型筛选改写 → 飞书富文本排版 → 发送；失败自动降级，不中断定时任务。

## 快速开始

脚本在 `scripts/brief.py`，只依赖 Python 3 标准库：

```bash
# 预览（默认不发送）
python3 scripts/brief.py --dry-run

# 只输出模型筛选后的结构化 JSON
python3 scripts/brief.py --json

# 实际发送到飞书会话
python3 scripts/brief.py --send

# 强制纯文本 / 跳过模型
python3 scripts/brief.py --send --plain
python3 scripts/brief.py --send --raw
```

常用参数：`--focus "AI 行业"` 追加关注方向，`--limit 6` 限制条数（默认 8，范围 5-8），`--model` 覆盖模型，`--chat-id` 指定会话，`--db` 指定查询会话的 SQLite 路径。

## 工作流

1. 并行抓取百度热搜、百度财经、新浪新闻/财经候选，自动去重与时区日期。
2. 用 `EDITORIAL_PROMPT` 让模型挑 5-8 条，每条写成「平实标题 + 事情说明 + 简评」：说明讲清发生了什么（两句话、不超过 90 字），简评给影响或看点（不超过 45 字）；过滤时政/八卦/猎奇/广告，不编造事实，输出严格 JSON。
3. 飞书 `post` 富文本排版：今日看点 + 综合热点 + 财经要闻，标题加粗、附原文链接，下接「事情：说明」和「简评：点评（来源）」。
4. 失败降级：富文本发送失败退回纯文本；模型不可用退回裸标题列表。

## 配置与接入

环境变量从 `WORKBENCH_ENV`、`WORKBENCH_ROOT/.env`、当前目录 `.env` 或 `/etc/workbench/env` 自动加载，不依赖固定目录。

- 变量与聊天 ID 解析顺序：见 `references/runtime.md`
- 修改提示词、选材规则和飞书排版：见 `references/customization.md`

## 参考

- `references/runtime.md` — 数据源、降级策略、环境变量、chat_id 解析、定时任务接入与跨服务器部署
- `references/customization.md` — 编辑提示词结构、示例、排版函数与调参方式
