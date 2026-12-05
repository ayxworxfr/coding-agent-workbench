# goal —— 在推进的事

一条目的 = 一件他还没做完的事 + 卡在哪。**她主动开口的由头几乎都来自这里。**

```
add --kind goal --text "工作台卡在记忆嵌入模型，等装 ollama" --tags 项目
add --kind goal --text "他想把人格做成 skill，设计到第三版" --tags 项目,人格
```

规则：
- 40 字内；写清"卡在哪"，不写"在做某事"这种没信息量的话。
- 做完了就 `add --kind fact --text "……已完成"`，然后把 goal 标 `done`（`--tags done`）或直接 `forget`。
- 同一件事不要建两条；进展用新的 event 记，goal 本身只在"目的变了"时更新。
