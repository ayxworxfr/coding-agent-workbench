import json

from domain import ToolRequest, TurnSnapshot
from feishu.cards import render_notice_card, render_turn_card


def _buttons(card: dict) -> list[dict]:
    found: list[dict] = []

    def walk(node):
        if isinstance(node, dict):
            if node.get("tag") == "button":
                found.append(node)
            for value in node.values():
                walk(value)
        elif isinstance(node, list):
            for item in node:
                walk(item)

    walk(card)
    return found


def test_approval_card_has_approve_and_reject_callbacks() -> None:
    pending = ToolRequest(
        call_id="call_1",
        name="Bash",
        arguments={"command": "rm -rf build"},
        status="pending",
        has_provider_data=True,
    )
    card = render_turn_card(
        TurnSnapshot(content="准备清理", pending=[pending]),
        chat_id="chat_1",
        message_id="msg_1",
    )

    assert card["header"]["template"] == "orange"
    buttons = _buttons(card)
    assert {button["text"]["content"] for button in buttons} == {"批准", "拒绝"}
    approve = next(button for button in buttons if button["text"]["content"] == "批准")
    value = approve["behaviors"][0]["value"]
    assert value == {
        "a": "app",
        "ch": "chat_1",
        "m": "msg_1",
        "c": "call_1",
        "d": "approve",
    }


def test_codex_agent_tool_approval_uses_readable_label() -> None:
    pending = ToolRequest(
        call_id="call_codex",
        name="agent_tool",
        arguments={"command": "pytest -q", "reason": "run tests"},
        status="pending",
        has_provider_data=True,
    )
    card = render_turn_card(
        TurnSnapshot(pending=[pending]),
        chat_id="chat_1",
        message_id="msg_1",
    )

    text = json.dumps(card, ensure_ascii=False)
    assert "Agent 工具" in text
    assert "pytest -q" in text


def test_question_card_lists_options_with_indices() -> None:
    request = ToolRequest(
        call_id="call_q",
        name="ask_user",
        arguments={
            "questions": [
                {
                    "id": "q1",
                    "header": "目录",
                    "question": "用哪个目录？",
                    "options": [
                        {"label": "workspace", "description": "默认"},
                        {"label": "repo", "description": "已有仓库"},
                    ],
                }
            ]
        },
        status="pending",
    )
    card = render_turn_card(
        TurnSnapshot(pending=[request]),
        chat_id="chat_1",
        message_id="msg_1",
    )

    buttons = _buttons(card)
    values = [button["behaviors"][0]["value"] for button in buttons]
    assert {"a": "ans", "ch": "chat_1", "m": "msg_1", "c": "call_q", "q": 0, "o": 0} in values
    assert {"a": "ans", "ch": "chat_1", "m": "msg_1", "c": "call_q", "q": 0, "o": 1} in values
    assert "其他回答请发送 /answer 内容" in json.dumps(card, ensure_ascii=False)


def test_answered_question_is_shown_as_complete() -> None:
    request = ToolRequest(
        call_id="call_q",
        name="ask_user",
        arguments={
            "questions": [
                {
                    "id": "q1",
                    "header": "目录",
                    "question": "用哪个目录？",
                    "options": [{"label": "workspace"}, {"label": "repo"}],
                }
            ]
        },
        status="pending",
    )
    card = render_turn_card(
        TurnSnapshot(pending=[request]),
        chat_id="chat_1",
        message_id="msg_1",
        answers={"q1": "workspace"},
    )

    assert "✅ **目录**：workspace" in json.dumps(card, ensure_ascii=False)
    assert _buttons(card) == []


def test_done_card_is_green_and_truncates_content() -> None:
    card = render_turn_card(
        TurnSnapshot(content="x" * 5000, done=True),
        chat_id="chat_1",
        message_id="msg_1",
        max_chars=1000,
    )

    assert card["header"]["template"] == "green"
    body = card["body"]["elements"][0]["content"]
    assert len(body) <= 1000
    assert body.endswith("（已截断）")


def test_notice_card_shape() -> None:
    card = render_notice_card("标题", "内容", color="red")

    assert card["schema"] == "2.0"
    assert card["header"]["template"] == "red"
    assert card["body"]["elements"][0]["content"] == "内容"
