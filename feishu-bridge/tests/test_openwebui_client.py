import json

import httpx
import pytest

from openwebui.client import OpenWebUIClient, WebUIError


def _client(handler) -> OpenWebUIClient:
    return OpenWebUIClient(
        "http://webui",
        "sk-test",
        timeout=5,
        transport=httpx.MockTransport(handler),
    )


async def test_new_turn_payload_asks_webui_to_create_chat() -> None:
    captured: dict = {}

    def handler(request: httpx.Request) -> httpx.Response:
        captured["path"] = request.url.path
        captured["body"] = json.loads(request.content)
        return httpx.Response(200, json={"status": True, "task_ids": ["t1"], "chat_id": "chat_new"})

    client = _client(handler)
    try:
        result = await client.start_turn(
            model="agent:m:claude-code:opus",
            machine_id="m",
            text="hello",
            assistant_id="a1",
            user_message_id="u1",
            session_id="feishu-s",
            workdir="/home/user/workspace",
            approval_mode="ask",
        )
    finally:
        await client.aclose()

    assert result["chat_id"] == "chat_new"
    assert captured["path"] == "/api/chat/completions"
    body = captured["body"]
    assert body["model"] == "agent:m:claude-code:opus"
    assert body["parent_id"] is None
    assert "chat_id" not in body
    assert body["machine_cwd"] == "/home/user/workspace"
    assert body["session_id"] == "feishu-s"
    assert body["params"]["tool_approval_mode"] == "ask"
    assert body["user_message"]["parentId"] is None
    assert body["user_message"]["childrenIds"] == ["a1"]
    assert body["background_tasks"]["title_generation"] is False


async def test_follow_up_payload_uses_chat_and_parent() -> None:
    captured: dict = {}

    def handler(request: httpx.Request) -> httpx.Response:
        captured["body"] = json.loads(request.content)
        return httpx.Response(200, json={"status": True, "task_ids": ["t2"]})

    client = _client(handler)
    try:
        await client.start_turn(
            model="agent:m:claude-code:opus",
            machine_id="m",
            text="again",
            assistant_id="a2",
            user_message_id="u2",
            session_id="feishu-s",
            chat_id="chat_1",
            parent_message_id="a1",
            workdir="/home/user/workspace",
        )
    finally:
        await client.aclose()

    body = captured["body"]
    assert body["chat_id"] == "chat_1"
    assert body["parent_id"] == "a1"
    assert body["user_message"]["parentId"] == "a1"
    assert "machine_cwd" not in body


async def test_direct_turn_sends_full_history() -> None:
    captured: dict = {}

    def handler(request: httpx.Request) -> httpx.Response:
        captured["body"] = json.loads(request.content)
        return httpx.Response(200, json={"status": True, "task_ids": ["t3"]})

    history = [
        {"role": "user", "content": "old question"},
        {"role": "assistant", "content": "old answer"},
        {"role": "user", "content": "new question"},
    ]
    client = _client(handler)
    try:
        await client.start_turn(
            model="deepseek-flash",
            machine_id="m",
            text="new question",
            assistant_id="a3",
            user_message_id="u3",
            session_id="feishu-s",
            chat_id="chat_1",
            parent_message_id="a2",
            messages=history,
        )
    finally:
        await client.aclose()

    assert captured["body"]["messages"] == history


async def test_resolve_tool_call_payload() -> None:
    captured: dict = {}

    def handler(request: httpx.Request) -> httpx.Response:
        captured["path"] = request.url.path
        captured["body"] = json.loads(request.content)
        return httpx.Response(200, json={"status": True})

    client = _client(handler)
    try:
        await client.resolve_tool_call(
            "chat_1", "msg_1", "call_1", "answer", answers={"q": {"label": "A"}}
        )
    finally:
        await client.aclose()

    assert captured["path"] == "/api/v1/chats/chat_1/messages/msg_1/resolve"
    assert captured["body"] == {
        "call_id": "call_1",
        "action": "answer",
        "answers": {"q": {"label": "A"}},
    }


async def test_http_error_surfaces_detail() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(401, json={"detail": "Invalid token"})

    client = _client(handler)
    try:
        with pytest.raises(WebUIError) as caught:
            await client.list_machines()
    finally:
        await client.aclose()

    assert caught.value.status == 401
    assert caught.value.detail == "Invalid token"
