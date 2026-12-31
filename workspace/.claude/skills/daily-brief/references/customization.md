# 提示词与排版自定义

## 编辑提示词位置

`scripts/brief.py` 顶部的 `EDITORIAL_PROMPT` 常量控制筛选与改写。它按「角色 + 目标 + 输入 + 过程 + 输出」组织：

- **角色**：每天早起写简报的新闻编辑
- **目标**：普通上班族通勤时在手机上扫完、不点链接也能看懂，默认 5-8 条
- **筛选标准**：优先影响面大、贴近生活工作；去重；跳过时政/领导人/会议/官方活动、明星八卦、猎奇暴力、传闻、营销、琐碎小改动；不选标题党话题；宁缺毋滥
- **写法**：`title` 平实概括（≤20 字，不用感叹号/问号/夸张词）；`summary` 用两三句讲清“发生了什么、是什么”（≤90 字，有摘要用摘要事实，仅有标题可结合公认常识补背景但不编造具体数字/言行/原因）；`comment` 一句话简评影响或看点（≤45 字）；两者都不能缺
- **输出**：严格 JSON（`headline` + `picks[].id/title/summary/comment`），包含正例和反例，避免格式漂移

候选会编号为 `C1...Cn` 并标注分类、来源、是否有摘要；模型只返回候选编号，来源和链接由脚本从原始候选回填，避免模型编造 URL。

## 调参入口

| 需求 | 修改位置 |
| --- | --- |
| 改条数 | `--limit`（默认 8），或 `EDITORIAL_PROMPT` 里的条数描述；`normalize` 同样按 `limit` 截断 |
| 改关注方向 | `--focus "AI 行业"` 会在提示词末尾追加“本次特别关注” |
| 改模型 | `--model` 或 `HOT_NEWS_MODEL` |
| 改来源 | `collect_candidates()` 里的 `baidu_tab` / `toutiao_hot` / `sina_recent` 调用，以及 `sina_recent` 的 lid（2509 国内、2515 科技、2516 财经） |
| 改飞书排版 | `build_post_content()`（富文本 post）与 `build_text()`（纯文本/降级） |
| 改降级行为 | `main()` 中 `--raw` / `--plain` 分支与 `send_feishu()` |

## 飞书富文本结构

`build_post_content()` 输出：

```json
{
  "zh_cn": {
    "title": "每日热点 · 12月29日 周二",
    "content": [
      [{"tag": "text", "text": "今日看点", "style": ["bold"]}],
      [{"tag": "text", "text": "一句话概括"}],
      [{"tag": "text", "text": "🔥 综合热点", "style": ["bold"]}],
      [{"tag": "text", "text": "1. "}, {"tag": "text", "text": "标题", "style": ["bold"]}, {"tag": "a", "text": " 原文", "href": "..."}],
      [{"tag": "text", "text": "事情：事情说明"}],
      [{"tag": "text", "text": "简评：简评（来源）"}]
    ]
  }
}
```

每条占三段：标题行（可带原文链接）+ 事情说明 + 简评来源；综合和财经分栏，没有条目的分栏自动省略。发送失败会自动退回 `build_text()` 的纯文本。
