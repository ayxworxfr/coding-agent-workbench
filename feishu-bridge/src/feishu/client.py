"""Small async wrapper over the official Lark/Feishu SDK.

The SDK is synchronous; every call runs in a worker thread and calls are
serialized so a burst of card updates cannot race on one client.
"""

from __future__ import annotations

import asyncio
import json
import logging
from typing import Any

import lark_oapi as lark
from lark_oapi.api.im.v1 import (
    CreateMessageRequest,
    PatchMessageRequest,
    PatchMessageRequestBody,
    ReplyMessageRequest,
    ReplyMessageRequestBody,
)

from logging_setup import log_event

log = logging.getLogger(__name__)

MAX_TEXT_CHARS = 4000


class FeishuClient:
    def __init__(self, app_id: str, app_secret: str) -> None:
        self.app_id = app_id
        self._client = (
            lark.Client.builder()
            .app_id(app_id)
            .app_secret(app_secret)
            .log_level(lark.LogLevel.WARNING)
            .build()
        )
        self._lock = asyncio.Lock()

    async def send_card(self, chat_id: str, card: dict[str, Any]) -> str | None:
        return await self._create(chat_id, "interactive", _card_json(card))

    async def reply_card(
        self, message_id: str, card: dict[str, Any], *, in_thread: bool = False
    ) -> str | None:
        return await self._reply(message_id, "interactive", _card_json(card), in_thread=in_thread)

    async def update_card(self, message_id: str, card: dict[str, Any]) -> bool:
        request = (
            PatchMessageRequest.builder()
            .message_id(message_id)
            .request_body(PatchMessageRequestBody.builder().content(_card_json(card)).build())
            .build()
        )
        return await self._run(self._patch, request, action="更新卡片", target=message_id)

    async def send_text(self, chat_id: str, text: str) -> bool:
        return bool(await self._create(chat_id, "text", _text_json(text)))

    async def reply_text(self, message_id: str, text: str, *, in_thread: bool = False) -> bool:
        return bool(await self._reply(message_id, "text", _text_json(text), in_thread=in_thread))

    # -- internals ---------------------------------------------------------

    async def _create(self, chat_id: str, msg_type: str, content: str) -> str | None:
        request = (
            CreateMessageRequest.builder()
            .receive_id_type("chat_id")
            .request_body({"receive_id": chat_id, "msg_type": msg_type, "content": content})
            .build()
        )
        return await self._run(
            self._create_message, request, action="发送消息", target=chat_id, want_id=True
        )

    async def _reply(
        self, message_id: str, msg_type: str, content: str, *, in_thread: bool
    ) -> str | None:
        request = (
            ReplyMessageRequest.builder()
            .message_id(message_id)
            .request_body(
                ReplyMessageRequestBody.builder()
                .msg_type(msg_type)
                .content(content)
                .reply_in_thread(in_thread)
                .build()
            )
            .build()
        )
        return await self._run(
            self._reply_message, request, action="回复消息", target=message_id, want_id=True
        )

    async def _run(self, func, request, *, action: str, target: str, want_id: bool = False):
        async with self._lock:
            try:
                response = await asyncio.to_thread(func, request)
            except Exception:
                log_event(
                    log,
                    logging.ERROR,
                    "feishu.send_failed",
                    f"{action}失败: {target}",
                    tool=action,
                    outcome="failed",
                    exc_info=True,
                )
                return None if want_id else False
        if response.code == 0:
            if not want_id:
                return True
            message_id = getattr(response.data, "message_id", None)
            if not message_id:
                log.error("%s成功但未返回 message_id: %s", action, target)
            return message_id
        log_event(
            log,
            logging.ERROR,
            "feishu.send_failed",
            f"{action}失败: {target} code={response.code} msg={response.msg} "
            f"log_id={response.get_log_id()}",
            tool=action,
            outcome="failed",
        )
        return None if want_id else False

    def _create_message(self, request: CreateMessageRequest):
        return self._client.im.v1.message.create(request)

    def _reply_message(self, request: ReplyMessageRequest):
        return self._client.im.v1.message.reply(request)

    def _patch(self, request: PatchMessageRequest):
        return self._client.im.v1.message.patch(request)


def _card_json(card: dict[str, Any]) -> str:
    return json.dumps(card, ensure_ascii=False, separators=(",", ":"))


def _text_json(text: str) -> str:
    if len(text) > MAX_TEXT_CHARS:
        text = text[: MAX_TEXT_CHARS - 20] + "\n…（已截断）"
    return json.dumps({"text": text}, ensure_ascii=False)
