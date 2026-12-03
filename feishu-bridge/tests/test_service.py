import asyncio
import json
from types import SimpleNamespace
from typing import Any, cast

from bridge.service import BridgeService
from bridge.store import BridgeStore
from config import Settings
from domain import AgentTarget


class FakeFeishu:
    def __init__(self) -> None:
        self.cards: dict[str, dict] = {}
        self.texts: list[str] = []
        self._counter = 0

    async def _new_id(self) -> str:
        self._counter += 1
        return f"om_card_{self._counter}"

    async def send_card(self, chat_id, card):
        message_id = await self._new_id()
        self.cards[message_id] = card
        return message_id

    async def reply_card(self, message_id, card, *, in_thread=False):
        return await self.send_card("chat", card)

    async def update_card(self, message_id, card):
        self.cards[message_id] = card
        return True

    async def send_text(self, chat_id, text):
        self.texts.append(text)
        return True

    async def reply_text(self, message_id, text, *, in_thread=False):
        self.texts.append(text)
        return True


class FakeCatalog:
    def __init__(self) -> None:
        self.invalidated = 0
        self.resolved: list[str | None] = []

    def _target(self, provider: str) -> AgentTarget:
        if provider == "direct":
            return AgentTarget(
                machine_id="m1",
                provider="direct",
                model_id="deepseek-flash",
                name="deepseek-flash",
                kind="model",
            )
        model = "opus" if provider == "claude-code" else "gpt-5"
        return AgentTarget(
            machine_id="m1",
            provider=provider,
            model_id=f"agent:m1:{provider}:{model}",
            name=f"{provider}/{model}",
        )

    async def resolve(self, provider=None, *, force=False):
        self.resolved.append(provider)
        return self._target(provider or "claude-code")

    async def available(self, *, force=False):
        return [
            self._target("claude-code"),
            self._target("codex"),
            self._target("direct"),
        ]

    def invalidate(self) -> None:
        self.invalidated += 1


class FakeWebUI:
    def __init__(self, mode: str = "approval") -> None:
        self.mode = mode
        self.assistant_id = ""
        self.started: list[dict] = []
        self.resolved: list[tuple] = []
        self.titles: list[str] = []
        self.stopped = False
        self.chat_override: dict | None = None

    async def start_turn(self, **kwargs):
        self.assistant_id = kwargs["assistant_id"]
        self.started.append(kwargs)
        return {"status": True, "chat_id": "chat_1", "task_ids": ["t1"]}

    def _message(self):
        if self.resolved:
            return {
                "id": self.assistant_id,
                "content": "完成",
                "done": True,
                "output": [
                    {
                        "type": "function_call",
                        "call_id": "call_1",
                        "name": "Bash",
                        "arguments": "{}",
                        "status": "completed",
                    }
                ],
            }
        if self.mode == "question":
            call = {
                "type": "function_call",
                "call_id": "q_call",
                "name": "ask_user",
                "arguments": json.dumps(
                    {
                        "questions": [
                            {
                                "id": "q1",
                                "header": "目录",
                                "question": "用哪个目录？",
                                "options": [
                                    {"label": "A", "description": "第一个"},
                                    {"label": "B", "description": "第二个"},
                                ],
                            }
                        ]
                    }
                ),
                "status": "pending",
                "provider_data": {},
            }
        else:
            call = {
                "type": "function_call",
                "call_id": "call_1",
                "name": "Bash",
                "arguments": '{"command": "ls"}',
                "status": "pending",
                "provider_data": {},
            }
        return {
            "id": self.assistant_id,
            "content": "",
            "done": False,
            "output": [call],
        }

    async def get_chat(self, chat_id):
        if self.chat_override is not None:
            return self.chat_override
        return {
            "chat": {"history": {"messages": {self.assistant_id: self._message()}}},
            "task_ids": [] if self.resolved else ["t1"],
        }

    async def resolve_tool_call(self, chat_id, message_id, call_id, action, answers=None):
        self.resolved.append((call_id, action, answers))
        return {"status": True}

    async def stop_chat(self, chat_id):
        self.stopped = True
        return {}

    async def set_title(self, chat_id, title):
        self.titles.append(title)

    async def health(self):
        return True


def make_settings(**overrides) -> Settings:
    values = {
        "openwebui_base_url": "http://webui",
        "openwebui_api_key": "sk-test",
        "feishu_app_id": "app",
        "feishu_app_secret": "secret",
        "feishu_allowed_open_ids": frozenset({"ou_1"}),
        "feishu_require_mention": False,
        "workdir": "/home/user/workspace",
        "tool_approval_mode": "ask",
        "card_update_interval": 0.01,
        "card_approval_interval": 0.01,
        "openwebui_timeout": 5,
    }
    values.update(overrides)
    return Settings(**values)


_message_seq = 0


def message_event(
    text: str,
    *,
    message_id: str | None = None,
    open_id: str = "ou_1",
    chat_type: str = "p2p",
) -> SimpleNamespace:
    global _message_seq
    _message_seq += 1
    message = SimpleNamespace(
        message_id=message_id or f"om_in_{_message_seq}",
        chat_id="oc_1",
        chat_type=chat_type,
        thread_id=None,
        message_type="text",
        content=json.dumps({"text": text}),
        mentions=[],
    )
    sender = SimpleNamespace(sender_type="user", sender_id=SimpleNamespace(open_id=open_id))
    return SimpleNamespace(event=SimpleNamespace(message=message, sender=sender))


def card_action(value: dict, *, open_id: str = "ou_1") -> SimpleNamespace:
    return SimpleNamespace(
        event=SimpleNamespace(
            operator=SimpleNamespace(open_id=open_id),
            action=SimpleNamespace(value=value),
            context=SimpleNamespace(open_chat_id="oc_1", open_message_id="om_card"),
        )
    )


async def wait_until(predicate, seconds: float = 3.0) -> None:
    loop = asyncio.get_running_loop()
    deadline = loop.time() + seconds
    while loop.time() < deadline:
        if predicate():
            return
        await asyncio.sleep(0.01)
    raise AssertionError("condition was not met in time")


def cards_text(feishu: FakeFeishu) -> str:
    return json.dumps(feishu.cards, ensure_ascii=False)


async def _stack(mode: str = "approval"):
    store = BridgeStore(":memory:")
    feishu = FakeFeishu()
    webui = FakeWebUI(mode)
    catalog = FakeCatalog()
    service = BridgeService(
        settings=make_settings(),
        feishu=cast(Any, feishu),
        webui=cast(Any, webui),
        catalog=cast(Any, catalog),
        store=store,
    )
    return service, store, feishu, webui, catalog


async def test_message_starts_turn_and_approval_resolves() -> None:
    service, store, feishu, webui, _ = await _stack()
    try:
        await service.handle_message_event(message_event("看一下项目"))
        assert len(webui.started) == 1
        assert webui.started[0]["machine_id"] == "m1"
        assert webui.started[0]["approval_mode"] == "ask"

        await wait_until(lambda: "等待确认" in cards_text(feishu))
        result = await service.handle_card_action(
            card_action(
                {
                    "a": "app",
                    "ch": "chat_1",
                    "m": webui.assistant_id,
                    "c": "call_1",
                    "d": "approve",
                }
            )
        )
        assert result["toast"]["type"] == "success"

        await wait_until(lambda: service.active_count() == 0)
        assert webui.resolved == [("call_1", "approve", None)]
        assert "已完成" in cards_text(feishu)
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.chat_id == "chat_1"
        assert session.last_message_id == webui.assistant_id
        assert session.provider == "claude-code"
    finally:
        await service.shutdown()
        store.close()


async def test_agent_command_lists_and_switches_provider() -> None:
    service, store, feishu, webui, _ = await _stack()
    try:
        await service.handle_message_event(message_event("/agent"))
        assert any("可用 Agent" in text and "codex" in text for text in feishu.texts)

        await service.handle_message_event(message_event("/agent codex"))
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.provider == "codex"
        assert any("已切换到 Codex" in text for text in feishu.texts)

        await service.handle_message_event(message_event("/agent default"))
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.provider == ""

        await service.handle_message_event(message_event("/agent codex"))
        await service.handle_message_event(message_event("写个脚本"))
        assert webui.started[-1]["model"] == "agent:m1:codex:gpt-5"
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.provider == "codex"
    finally:
        await service.shutdown()
        store.close()


async def test_direct_mode_sends_history_to_normal_model() -> None:
    service, store, feishu, webui, _ = await _stack()
    try:
        await store.save_chat(
            "oc_1",
            chat_id="chat_1",
            last_message_id="a_prev",
            model_id="deepseek-flash",
            provider="direct",
            workdir="/w",
        )
        webui.chat_override = {
            "chat": {
                "history": {
                    "currentId": "a_prev",
                    "messages": {
                        "u_prev": {
                            "id": "u_prev",
                            "role": "user",
                            "content": "之前的问题",
                            "parentId": None,
                        },
                        "a_prev": {
                            "id": "a_prev",
                            "role": "assistant",
                            "content": "之前的回答",
                            "parentId": "u_prev",
                        },
                    },
                }
            }
        }

        await service.handle_message_event(message_event("继续"))

        started = webui.started[-1]
        assert started["model"] == "deepseek-flash"
        assert started["machine_id"] == "m1"
        assert started["messages"] == [
            {"role": "user", "content": "之前的问题"},
            {"role": "assistant", "content": "之前的回答"},
            {"role": "user", "content": "继续"},
        ]
    finally:
        await service.shutdown()
        store.close()


async def test_question_button_submits_answer() -> None:
    service, store, feishu, webui, _ = await _stack(mode="question")
    try:
        await service.handle_message_event(message_event("帮我选一个目录"))
        await wait_until(lambda: "用哪个目录" in cards_text(feishu))

        buttons = [
            button
            for card in feishu.cards.values()
            for button in _walk_buttons(card)
            if button["behaviors"][0]["value"].get("a") == "ans"
        ]
        assert len(buttons) == 2
        value = buttons[0]["behaviors"][0]["value"]

        result = await service.handle_card_action(card_action(value))
        assert result["toast"]["type"] == "success"
        await wait_until(lambda: service.active_count() == 0)

        assert webui.resolved == [("q_call", "answer", {"q1": {"label": "A"}})]
    finally:
        await service.shutdown()
        store.close()


async def test_unauthorized_sender_gets_open_id_hint() -> None:
    service, store, feishu, webui, _ = await _stack()
    try:
        await service.handle_message_event(message_event("hi", open_id="ou_other"))
        assert webui.started == []
        assert any("ou_other" in text for text in feishu.texts)
    finally:
        await service.shutdown()
        store.close()


async def test_new_command_clears_mapping() -> None:
    service, store, feishu, webui, _ = await _stack()
    try:
        await store.save_chat(
            "oc_1",
            chat_id="chat_1",
            last_message_id="msg_1",
            model_id="agent:x",
            provider="claude-code",
            workdir="/w",
        )
        await service.handle_message_event(message_event("/new"))
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.chat_id is None
        assert any("已清空" in text for text in feishu.texts)
        assert webui.started == []
    finally:
        await service.shutdown()
        store.close()


async def test_unknown_command_does_not_start_turn() -> None:
    service, store, feishu, webui, _ = await _stack()
    try:
        await service.handle_message_event(message_event("/nope"))
        assert webui.started == []
        assert any("未知命令" in text for text in feishu.texts)
    finally:
        await service.shutdown()
        store.close()


def _walk_buttons(node):
    if isinstance(node, dict):
        if node.get("tag") == "button":
            yield node
        for value in node.values():
            yield from _walk_buttons(value)
    elif isinstance(node, list):
        for item in node:
            yield from _walk_buttons(item)
