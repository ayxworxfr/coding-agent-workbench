# daybook —— 今日视图

这不是手写的层，是 `memory.mjs consolidate` 从 `entries.jsonl` 生成的月度文件（`memory/daybook/YYYY-MM.md`）。

格式示意：

```markdown
## 2026-12-05

- 15:42 他决定把人格重写成 skill｜她说"随你，反正我还在"
- 16:10 他要求"别写太长"｜她重写了安装指南
- 16:20 「目的」人格 skill 第三版设计完成
```

用途：
- 她"想起昨天"时先读这里，不用扫全量条目；
- 快速 grep：`grep "12-05" memory/daybook/2026-12.md`；
- **不要手改**——下次生成会覆盖。要修正内容，改 `entries.jsonl` 里对应的条目。
