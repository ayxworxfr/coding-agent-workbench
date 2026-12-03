"""Minimal Open WebUI API client used by the bridge."""

from __future__ import annotations

import json
import logging
import time
import urllib.parse
from typing import Any
from uuid import uuid4

import httpx

log = logging.getLogger(__name__)


class WebUIError(RuntimeError):
    def __init__(self, status: int | None, detail: Any):
        self.status = status
        self.detail = _detail_text(detail)
        super().__init__(f"Open WebUI HTTP {status}: {self.detail}" if status else self.detail)


class OpenWebUIClient:
    def __init__(
        self,
        base_url: str,
        api_key: str,
        *,
        timeout: float = 60.0,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        self._client = httpx.AsyncClient(
            base_url=base_url.rstrip("/"),
            headers={"Authorization": f"Bearer {api_key}"},
            timeout=httpx.Timeout(timeout, connect=10.0),
            transport=transport,
        )

    async def aclose(self) -> None:
        await self._client.aclose()

    async def health(self) -> bool:
        try:
            response = await self._client.get("/health", timeout=5)
            return response.status_code == 200
        except httpx.HTTPError:
            return False

    async def list_machines(self) -> list[dict[str, Any]]:
        data = await self._request("GET", "/api/v1/machines/")
        return data if isinstance(data, list) else []

    async def list_models(self, machine_id: str, *, cwd: str | None = None) -> list[dict[str, Any]]:
        params: dict[str, str] = {"machine_id": machine_id}
        if cwd:
            params["cwd"] = cwd
        data = await self._request("GET", "/api/v1/models", params=params)
        models = data.get("data") if isinstance(data, dict) else None
        return models if isinstance(models, list) else []

    async def start_turn(
        self,
        *,
        model: str,
        machine_id: str,
        text: str,
        assistant_id: str,
        user_message_id: str,
        session_id: str,
        chat_id: str | None = None,
        parent_message_id: str | None = None,
        workdir: str | None = None,
        approval_mode: str = "auto",
        messages: list[dict[str, Any]] | None = None,
    ) -> dict[str, Any]:
        """Start one turn.

        With a session_id Open WebUI runs the turn in the background and returns
        immediately; the reply is read back from the saved chat. Agent models
        read history from the chat; direct models need it in ``messages``.
        """
        now = int(time.time())
        user_message = {
            "id": user_message_id,
            "role": "user",
            "content": text,
            "parentId": parent_message_id,
            "childrenIds": [assistant_id],
            "timestamp": now,
            "models": [model],
        }
        payload: dict[str, Any] = {
            "model": model,
            "messages": messages or [{"role": "user", "content": text}],
            "stream": True,
            "id": assistant_id,
            "user_message": user_message,
            "machine_id": machine_id,
            "session_id": session_id,
            "params": {"tool_approval_mode": approval_mode},
            "background_tasks": {
                "title_generation": False,
                "tags_generation": False,
                "follow_up_generation": False,
            },
        }
        if chat_id:
            payload["chat_id"] = chat_id
            payload["parent_id"] = parent_message_id
        else:
            payload["parent_id"] = None
            if workdir:
                payload["machine_cwd"] = workdir

        data = await self._request("POST", "/api/chat/completions", json=payload)
        if not isinstance(data, dict):
            raise WebUIError(None, "Open WebUI 返回了非预期响应")
        if not data.get("chat_id") and not chat_id:
            raise WebUIError(
                None,
                "Open WebUI 没有返回 chat_id。请确认实例版本 >= 0.13.5，且请求带有 session_id。",
            )
        return data

    async def get_chat(self, chat_id: str) -> dict[str, Any]:
        data = await self._request("GET", f"/api/v1/chats/{_quote(chat_id)}")
        if not isinstance(data, dict) or not isinstance(data.get("chat"), dict):
            raise WebUIError(None, "Open WebUI 返回的会话格式不正确")
        return data

    async def resolve_tool_call(
        self,
        chat_id: str,
        message_id: str,
        call_id: str,
        action: str,
        answers: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        payload: dict[str, Any] = {"call_id": call_id, "action": action}
        if answers is not None:
            payload["answers"] = answers
        data = await self._request(
            "POST",
            f"/api/v1/chats/{_quote(chat_id)}/messages/{_quote(message_id)}/resolve",
            json=payload,
        )
        return data if isinstance(data, dict) else {}

    async def stop_chat(self, chat_id: str) -> dict[str, Any]:
        data = await self._request("POST", f"/api/tasks/chat/{_quote(chat_id)}/stop", json={})
        return data if isinstance(data, dict) else {}

    async def set_title(self, chat_id: str, title: str) -> None:
        try:
            await self._request(
                "POST",
                f"/api/v1/chats/{_quote(chat_id)}",
                json={"chat": {"title": title[:100]}},
            )
        except WebUIError as exc:
            log.debug("设置会话标题失败 chat=%s: %s", chat_id, exc)

    async def _request(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json: dict[str, Any] | None = None,
    ) -> Any:
        try:
            response = await self._client.request(method, path, params=params, json=json)
        except httpx.HTTPError as exc:
            raise WebUIError(None, f"无法连接 Open WebUI: {exc}") from exc
        if response.status_code >= 400:
            try:
                body = response.json()
            except ValueError:
                body = response.text
            detail = body.get("detail") if isinstance(body, dict) else body
            raise WebUIError(response.status_code, detail or response.reason_phrase)
        if not response.content:
            return {}
        try:
            return response.json()
        except ValueError as exc:
            raise WebUIError(None, "Open WebUI 返回了非 JSON 响应") from exc


def new_message_id() -> str:
    return uuid4().hex


def new_session_id() -> str:
    return f"feishu-{uuid4().hex}"


def _quote(value: str) -> str:
    return urllib.parse.quote(value, safe="")


def _detail_text(detail: Any) -> str:
    if isinstance(detail, str):
        return detail
    if detail is None:
        return "unknown error"
    try:
        return json.dumps(detail, ensure_ascii=False)
    except (TypeError, ValueError):
        return str(detail)
