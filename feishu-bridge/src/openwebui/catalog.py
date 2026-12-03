"""Discover the Terminal and the agent models it exposes."""

from __future__ import annotations

import asyncio
import logging
import time
from dataclasses import dataclass
from typing import Any, Protocol

from config import Settings
from domain import AgentTarget
from providers import (
    normalize_provider,
    provider_auth_hint,
    provider_label,
)

from .client import WebUIError

log = logging.getLogger(__name__)

_CACHE_TTL = 300.0


class CatalogError(RuntimeError):
    pass


class ModelSource(Protocol):
    """The discovery calls the catalog needs from Open WebUI."""

    async def list_machines(self) -> list[dict[str, Any]]: ...

    async def list_models(
        self, machine_id: str, *, cwd: str | None = None
    ) -> list[dict[str, Any]]: ...


@dataclass(frozen=True)
class _CatalogCache:
    machine_id: str
    targets: tuple[AgentTarget, ...]
    expires_at: float


class AgentCatalog:
    """Caches machine/model discovery and resolves a target per provider.

    The bridge can use Claude Code and Codex side by side. Discovery is shared;
    only the selected model is cached per provider.
    """

    def __init__(self, client: ModelSource, settings: Settings) -> None:
        self._client = client
        self._settings = settings
        self._lock = asyncio.Lock()
        self._cache: _CatalogCache | None = None
        self._by_provider: dict[str, tuple[AgentTarget, float]] = {}

    async def resolve(self, provider: str | None = None, *, force: bool = False) -> AgentTarget:
        provider_id = normalize_provider(provider or self._settings.agent_provider)
        async with self._lock:
            if force:
                self._by_provider.clear()
            now = time.monotonic()
            cached = self._by_provider.get(provider_id)
            if cached and cached[1] > now and not force:
                return cached[0]
            targets = await self._targets_locked(force=force)
            target = self._select(targets, provider_id)
            self._by_provider[provider_id] = (target, now + _CACHE_TTL)
            return target

    async def available(self, *, force: bool = False) -> list[AgentTarget]:
        async with self._lock:
            return list(await self._targets_locked(force=force))

    def invalidate(self) -> None:
        self._cache = None
        self._by_provider.clear()

    async def _targets_locked(self, *, force: bool) -> tuple[AgentTarget, ...]:
        if not force and self._cache and self._cache.expires_at > time.monotonic():
            return self._cache.targets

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

        targets = tuple(
            target for model in models if (target := self._target(machine_id, model)) is not None
        )
        if not targets:
            raise CatalogError(self._no_target_message())

        preferred = normalize_provider(self._settings.agent_provider)
        targets = tuple(
            sorted(targets, key=lambda item: (item.provider != preferred, item.provider, item.name))
        )
        self._cache = _CatalogCache(
            machine_id=machine_id,
            targets=targets,
            expires_at=time.monotonic() + _CACHE_TTL,
        )
        return targets

    def _target(self, machine_id: str, model: dict[str, Any]) -> AgentTarget | None:
        model_id = str(model.get("id") or "")
        if not model_id:
            return None
        agent = model.get("agent")
        if isinstance(agent, dict) and agent:
            provider = normalize_provider(
                str(agent.get("provider") or ""), default=""
            ) or _provider_from_model_id(model_id)
            if not provider:
                return None
            return AgentTarget(
                machine_id=machine_id,
                provider=provider,
                model_id=model_id,
                name=str(model.get("name") or model_id),
                kind="agent",
            )
        if not _is_direct_model(model):
            return None
        return AgentTarget(
            machine_id=machine_id,
            provider="direct",
            model_id=model_id,
            name=str(model.get("name") or model_id),
            kind="model",
        )

    def _select(self, targets: tuple[AgentTarget, ...], provider: str) -> AgentTarget:
        if provider == "direct":
            return self._select_direct(targets)

        candidates = [
            item for item in targets if item.kind == "agent" and item.provider == provider
        ]
        if not candidates:
            available = sorted({item.provider for item in targets})
            raise CatalogError(
                f"没有可用的 {provider_label(provider)} 模型。"
                f"当前可用: {', '.join(available) or '无'}。"
                f"{provider_auth_hint(provider)}"
            )
        selector = self._settings.agent_model.strip()
        return (
            candidates[0]
            if not selector
            else self._match(candidates, selector, "OPENWEBUI_AGENT_MODEL")
        )

    def _select_direct(self, targets: tuple[AgentTarget, ...]) -> AgentTarget:
        candidates = [item for item in targets if item.kind == "model"]
        if not candidates:
            raise CatalogError(
                f"没有可用的 {provider_label('direct')} 模型。{provider_auth_hint('direct')}"
            )
        selector = self._settings.direct_model.strip()
        if selector:
            return self._match(candidates, selector, "OPENWEBUI_DIRECT_MODEL")
        # Prefer the model this deployment is most likely to have configured.
        preferred = [
            item for item in candidates if "deepseek" in f"{item.model_id} {item.name}".lower()
        ]
        return (preferred or candidates)[0]

    def _match(self, candidates: list[AgentTarget], selector: str, env_name: str) -> AgentTarget:
        for target in candidates:
            if selector in {target.model_id, target.name}:
                return target
        prefix = selector.rstrip("/") + "/"
        matches = [
            target
            for target in candidates
            if target.name.startswith(prefix) or target.provider == selector
        ]
        if matches:
            return matches[0]
        names = ", ".join(target.name for target in candidates[:20])
        raise CatalogError(f"找不到 {env_name}={selector}，当前可用: {names}")

    def _pick_machine(self, machines: list[dict[str, Any]]) -> dict[str, Any]:
        wanted = self._settings.machine_id
        if wanted:
            for machine in machines:
                if machine.get("id") == wanted:
                    return machine
            available = ", ".join(str(m.get("id")) for m in machines)
            raise CatalogError(f"找不到 OPENWEBUI_MACHINE_ID={wanted}，当前可用: {available}")
        return machines[0]

    def _no_target_message(self) -> str:
        hints = "\n".join(
            f"- {provider_label(provider)}: {provider_auth_hint(provider)}"
            for provider in ("claude-code", "codex", "direct")
        )
        return f"Terminal 没有发现可用的 Agent 或模型。\n{hints}"


def _provider_from_model_id(model_id: str) -> str:
    # agent:<encoded machine>:<provider>:<model>
    parts = model_id.split(":", 3)
    return parts[2] if len(parts) == 4 and parts[0] == "agent" else ""


def _is_direct_model(model: dict[str, Any]) -> bool:
    """A normal Open WebUI model that can use Terminal tools, not an agent."""
    model_id = str(model.get("id") or "").lower()
    if not model_id:
        return False
    pipeline = model.get("pipeline")
    if isinstance(pipeline, dict) and pipeline.get("type") == "filter":
        return False
    return not any(
        marker in model_id for marker in ("embedding", "rerank", "whisper", "tts", "moderation")
    )
