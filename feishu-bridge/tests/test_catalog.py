from typing import Any

import pytest

from config import Settings
from openwebui.catalog import AgentCatalog, CatalogError


class FakeWebUIClient:
    def __init__(self, models):
        self.models = models

    async def list_machines(self):
        return [{"id": "m1", "name": "Open Terminal"}]

    async def list_models(self, machine_id, *, cwd=None):
        assert machine_id == "m1"
        return self.models


def models():
    return [
        {
            "id": "agent:m1:claude-code:opus",
            "name": "claude-code/opus",
            "agent": {"machine_id": "m1", "provider": "claude-code", "model": "opus"},
        },
        {
            "id": "agent:m1:codex:gpt-5",
            "name": "codex/gpt-5",
            "agent": {"machine_id": "m1", "provider": "codex", "model": "gpt-5"},
        },
        {
            "id": "deepseek-flash",
            "name": "deepseek-flash",
            "owned_by": "openai",
        },
        {
            "id": "text-embedding-3-small",
            "name": "text-embedding-3-small",
            "owned_by": "openai",
        },
    ]


def settings(**overrides):
    values: dict[str, Any] = {
        "machine_id": "m1",
        "agent_provider": "claude-code",
        "workdir": "/workspace",
    }
    values.update(overrides)
    return Settings(**values)


async def test_resolve_each_provider() -> None:
    catalog = AgentCatalog(FakeWebUIClient(models()), settings())

    claude = await catalog.resolve("claude-code")
    codex = await catalog.resolve("codex")

    assert claude.provider == "claude-code"
    assert claude.model_id == "agent:m1:claude-code:opus"
    assert codex.provider == "codex"
    assert codex.model_id == "agent:m1:codex:gpt-5"


async def test_available_prefers_configured_provider() -> None:
    catalog = AgentCatalog(FakeWebUIClient(models()), settings(agent_provider="codex"))

    targets = await catalog.available()

    assert [target.provider for target in targets] == [
        "codex",
        "claude-code",
        "direct",
    ]


async def test_unknown_provider_lists_alternatives() -> None:
    catalog = AgentCatalog(FakeWebUIClient(models()), settings())

    with pytest.raises(CatalogError) as caught:
        await catalog.resolve("gemini")

    assert "gemini" in str(caught.value)
    assert "claude-code" in str(caught.value)


async def test_model_selector_is_applied_within_provider() -> None:
    catalog = AgentCatalog(
        FakeWebUIClient(models()),
        settings(agent_provider="codex", agent_model="codex/gpt-5"),
    )

    target = await catalog.resolve("codex")
    assert target.model_id == "agent:m1:codex:gpt-5"

    with pytest.raises(CatalogError):
        await catalog.resolve("claude-code")


async def test_direct_provider_uses_normal_model() -> None:
    catalog = AgentCatalog(FakeWebUIClient(models()), settings(agent_provider="direct"))

    target = await catalog.resolve("direct")

    assert target.kind == "model"
    assert target.provider == "direct"
    assert target.model_id == "deepseek-flash"
    assert target.machine_id == "m1"


async def test_direct_model_selector() -> None:
    catalog = AgentCatalog(
        FakeWebUIClient(models()),
        settings(agent_provider="direct", direct_model="deepseek-flash"),
    )

    target = await catalog.resolve("direct")
    assert target.model_id == "deepseek-flash"


async def test_embedding_models_are_not_direct_candidates() -> None:
    catalog = AgentCatalog(FakeWebUIClient(models()), settings(agent_provider="direct"))

    targets = await catalog.available()
    direct_ids = [target.model_id for target in targets if target.provider == "direct"]

    assert direct_ids == ["deepseek-flash"]


async def test_no_agents_mentions_auth_hints() -> None:
    catalog = AgentCatalog(FakeWebUIClient([]), settings())

    with pytest.raises(CatalogError) as caught:
        await catalog.resolve("codex")

    text = str(caught.value)
    assert "Claude Code" in text
    assert "Codex" in text
    assert "Open WebUI 模型" in text
