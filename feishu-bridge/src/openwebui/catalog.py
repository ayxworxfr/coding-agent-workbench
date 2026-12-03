"""Discover the Terminal and its agent models from Open WebUI."""

from __future__ import annotations

import asyncio
import logging
import time
from typing import Any

from config import Settings
from domain import AgentTarget

from .client import OpenWebUIClient, WebUIError

log = logging.getLogger(__name__)

_CACHE_TTL = 300.0


class CatalogError(RuntimeError):
    pass


class AgentCatalog:
    def __init__(self, client: OpenWebUIClient, settings: Settings) -> None:
        self._client = client
        self._settings = settings
        self._lock = asyncio.Lock()
        self._target: AgentTarget | None = None
        self._expires_at = 0.0

    async def resolve(self, *, force: bool = False) -> AgentTarget:
        async with self._lock:
            if not force and self._target and time.monotonic() < self._expires_at:
                return self._target
            target = await self._discover()
            self._target = target
            self._expires_at = time.monotonic() + _CACHE_TTL
            return target

    def invalidate(self) -> None:
        self._target = None
        self._expires_at = 0.0

    async def _discover(self) -> AgentTarget:
        try:
            machines = await self._client.list_machines()
        except WebUIError as exc:
            raise CatalogError(f"读取 Terminal 列表失败: {exc.detail}") from exc

        if not machines:
            raise CatalogError(
                "Open WebUI 没有可用的 Terminal。请确认 docker compose 中的 "
                "MACHINE_CONNECTIONS 已生效。"
            )

        machine = self._pick_machine(machines)
        machine_id = str(machine.get("id") or "")
        if not machine_id:
            raise CatalogError("Terminal 缺少 id，无法继续")

        try:
            models = await self._client.list_models(machine_id, cwd=self._settings.workdir or None)
        except WebUIError as exc:
            raise CatalogError(f"读取 Agent 模型失败: {exc.detail}") from exc

        agents = [model for model in models if isinstance(model.get("agent"), dict)]
        if not agents:
            raise CatalogError(
                "Terminal 没有发现 Agent 模型。请检查 open-terminal 的日志与 "
                "DEEPSEEK_API_KEY；确认 Claude Code 能在容器内启动。"
            )

        model = self._pick_model(agents)
        return AgentTarget(
            machine_id=machine_id,
            model_id=str(model.get("id") or ""),
            name=str(model.get("name") or model.get("id") or ""),
        )

    def _pick_machine(self, machines: list[dict[str, Any]]) -> dict[str, Any]:
        wanted = self._settings.machine_id
        if wanted:
            for machine in machines:
                if machine.get("id") == wanted:
                    return machine
            available = ", ".join(str(m.get("id")) for m in machines)
            raise CatalogError(f"找不到 OPENWEBUI_MACHINE_ID={wanted}，当前可用: {available}")
        return machines[0]

    def _pick_model(self, agents: list[dict[str, Any]]) -> dict[str, Any]:
        selector = self._settings.agent_model.strip()
        preferred = self._settings.agent_provider.strip()

        def provider_of(model: dict[str, Any]) -> str:
            return str((model.get("agent") or {}).get("provider") or "")

        if selector:
            if selector.startswith("agent:"):
                matches = [m for m in agents if m.get("id") == selector]
                if matches:
                    return matches[0]
            matches = [m for m in agents if m.get("name") == selector]
            if matches:
                return matches[0]
            matches = [
                m
                for m in agents
                if str(m.get("name") or "").startswith(selector.rstrip("/") + "/")
                or provider_of(m) == selector
            ]
            if matches:
                return matches[0]
            names = ", ".join(str(m.get("name")) for m in agents)
            raise CatalogError(f"找不到 OPENWEBUI_AGENT_MODEL={selector}，当前可用: {names}")

        if preferred:
            matches = [m for m in agents if provider_of(m) == preferred]
            if matches:
                return matches[0]
        return agents[0]
