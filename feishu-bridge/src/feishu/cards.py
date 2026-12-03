"""Feishu interactive card rendering (Card JSON 2.0)."""

from __future__ import annotations

from typing import Any

from bridge.view import describe_tool, tool_label, tool_lines
from domain import Question, ToolRequest, TurnSnapshot

_COLOR = {
    "running": "blue",
    "approval": "orange",
    "done": "green",
    "error": "red",
    "stopped": "grey",
}

_TITLE = {
    "running": "正在执行",
    "approval": "需要确认",
    "done": "已完成",
    "error": "执行失败",
    "stopped": "已停止",
}

_MAX_TOOL_LINES = 8
_MAX_PENDING = 4


def render_turn_card(
    snapshot: TurnSnapshot,
    *,
    chat_id: str,
    message_id: str,
    answers: dict[str, str] | None = None,
    note: str | None = None,
    max_chars: int = 3600,
    stopped: bool = False,
) -> dict[str, Any]:
    status = "stopped" if stopped else snapshot.status
    elements: list[dict[str, Any]] = []

    body = (snapshot.content or "").strip()
    if body:
        elements.append(_markdown(_truncate(body, max_chars)))
    elif status == "running":
        elements.append(_markdown("⏳ 正在思考…"))
    elif status == "approval":
        elements.append(_markdown("⏳ 等待你的操作。"))
    elif status == "done":
        elements.append(_markdown("（本轮没有文本输出）"))

    tools = tool_lines(snapshot.output, limit=_MAX_TOOL_LINES)
    if tools:
        elements.append({"tag": "hr"})
        elements.append(_markdown("\n".join(_with_summary(line) for line in tools)))

    if snapshot.pending:
        elements.append({"tag": "hr"})
        elements.extend(_pending_elements(snapshot.pending, chat_id, message_id, answers or {}))

    if snapshot.error:
        elements.append({"tag": "hr"})
        elements.append(_markdown(f"❌ **错误**\n{_truncate(snapshot.error, 1200)}"))

    if note:
        elements.append(_note(note))

    elements.append(_note(f"Open WebUI 会话 {_short_id(chat_id)} · {status_text(status)}"))
    return {
        "schema": "2.0",
        "config": {"update_multi": True},
        "header": {
            "template": _COLOR.get(status, "blue"),
            "title": {"tag": "plain_text", "content": _TITLE.get(status, "执行中")},
        },
        "body": {"elements": elements},
    }


def render_notice_card(
    title: str, body: str, *, color: str = "blue", note: str | None = None
) -> dict[str, Any]:
    elements = [_markdown(body)]
    if note:
        elements.append(_note(note))
    return {
        "schema": "2.0",
        "config": {"update_multi": True},
        "header": {
            "template": color,
            "title": {"tag": "plain_text", "content": title},
        },
        "body": {"elements": elements},
    }


def _pending_elements(
    pending: list[ToolRequest],
    chat_id: str,
    message_id: str,
    answers: dict[str, str],
) -> list[dict[str, Any]]:
    elements: list[dict[str, Any]] = []
    for request in pending[:_MAX_PENDING]:
        if request.is_question:
            elements.extend(_question_elements(request, chat_id, message_id, answers))
        else:
            elements.extend(_approval_elements(request, chat_id, message_id))
    if len(pending) > _MAX_PENDING:
        remaining = len(pending) - _MAX_PENDING
        elements.append(_note(f"还有 {remaining} 个待处理请求，可在浏览器中查看。"))
    approvals = [item for item in pending if not item.is_question]
    if len(approvals) > 1:
        elements.append(
            _button(
                "全部批准",
                {"a": "all", "ch": chat_id, "m": message_id},
                kind="primary",
            )
        )
    return elements


def _approval_elements(request: ToolRequest, chat_id: str, message_id: str) -> list[dict[str, Any]]:
    summary = describe_tool(request.name, request.arguments)
    text = f"⏳ **等待确认：{tool_label(request.name)}**"
    if summary:
        text += f"\n`{_escape_code(summary)}`"
    row = {
        "tag": "column_set",
        "flex_mode": "bisect",
        "horizontal_spacing": "default",
        "columns": [
            {
                "tag": "column",
                "width": "weighted",
                "weight": 1,
                "elements": [
                    _button(
                        "批准",
                        {
                            "a": "app",
                            "ch": chat_id,
                            "m": message_id,
                            "c": request.call_id,
                            "d": "approve",
                        },
                        kind="primary",
                    )
                ],
            },
            {
                "tag": "column",
                "width": "weighted",
                "weight": 1,
                "elements": [
                    _button(
                        "拒绝",
                        {
                            "a": "app",
                            "ch": chat_id,
                            "m": message_id,
                            "c": request.call_id,
                            "d": "reject",
                        },
                        kind="danger",
                    )
                ],
            },
        ],
    }
    return [_markdown(text), row]


def _question_elements(
    request: ToolRequest,
    chat_id: str,
    message_id: str,
    answers: dict[str, str],
) -> list[dict[str, Any]]:
    elements: list[dict[str, Any]] = []
    questions = request.questions
    if not questions:
        return [_markdown("💬 **Agent 需要你补充信息**\n请发送 `/answer 内容`。")]

    total = len(questions)
    answered = sum(1 for question in questions if question.question_id in answers)
    elements.append(_markdown(f"💬 **需要你的回答**（{answered}/{total}）"))
    for index, question in enumerate(questions):
        elements.extend(_one_question(request, index, question, chat_id, message_id, answers))
    return elements


def _one_question(
    request: ToolRequest,
    index: int,
    question: Question,
    chat_id: str,
    message_id: str,
    answers: dict[str, str],
) -> list[dict[str, Any]]:
    label = answers.get(question.question_id)
    if label:
        return [_markdown(f"✅ **{question.header}**：{label}")]
    elements = [_markdown(f"**{question.header}**\n{question.text}")]
    for option_index, option in enumerate(question.options):
        text = option.label
        if option.description:
            text += f" — {option.description}"
        elements.append(
            _button(
                _truncate(text, 40),
                {
                    "a": "ans",
                    "ch": chat_id,
                    "m": message_id,
                    "c": request.call_id,
                    "q": index,
                    "o": option_index,
                },
                kind="default",
            )
        )
    if question.allow_other:
        elements.append(_note("其他回答请发送 /answer 内容"))
    return elements


def _markdown(content: str) -> dict[str, Any]:
    return {"tag": "markdown", "content": content}


def _note(content: str) -> dict[str, Any]:
    return {"tag": "div", "text": {"tag": "lark_md", "content": f"*{content}*"}}


def _button(text: str, value: dict[str, Any], *, kind: str) -> dict[str, Any]:
    return {
        "tag": "button",
        "text": {"tag": "plain_text", "content": _truncate(text, 40)},
        "type": kind,
        "behaviors": [{"type": "callback", "value": value}],
    }


def _with_summary(line) -> str:
    if not line.summary:
        return f"{line.icon} **{line.name}**"
    return f"{line.icon} **{line.name}** `{_escape_code(line.summary)}`"


def _escape_code(text: str) -> str:
    return text.replace("`", "'").replace("\n", " ")


def _truncate(text: str, limit: int) -> str:
    if len(text) <= limit:
        return text
    return text[: limit - 8] + "\n…（已截断）"


def _short_id(value: str) -> str:
    return value[:8] if value else "-"


def status_text(status: str) -> str:
    return {
        "running": "执行中",
        "approval": "等待确认",
        "done": "已完成",
        "error": "失败",
        "stopped": "已停止",
    }.get(status, status)
