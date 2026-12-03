"""Provider metadata and aliases for Open Terminal coding agents."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class ProviderInfo:
    id: str
    label: str
    auth_hint: str


_KNOWN = {
    "claude-code": ProviderInfo(
        id="claude-code",
        label="Claude Code",
        auth_hint=(
            "检查 DEEPSEEK_API_KEY / ANTHROPIC_BASE_URL，"
            "或在 open-terminal 容器里执行 claude 完成登录。"
        ),
    ),
    "codex": ProviderInfo(
        id="codex",
        label="Codex",
        auth_hint=(
            "设置 OPENAI_API_KEY，或在 open-terminal 容器里执行 "
            "codex login --device-auth / codex login --with-api-key。"
        ),
    ),
    "direct": ProviderInfo(
        id="direct",
        label="Open WebUI 模型",
        auth_hint=(
            "在 .env 配置 OPENWEBUI_OPENAI_BASE_URL / OPENWEBUI_OPENAI_API_KEY 并重启，"
            "然后设置 OPENWEBUI_DIRECT_MODEL 指向一个支持 function calling 的模型。"
        ),
    ),
}

_ALIASES = {
    "claude": "claude-code",
    "claude_code": "claude-code",
    "anthropic": "claude-code",
    "gpt": "codex",
    "openai": "codex",
    "openwebui": "direct",
    "chat": "direct",
    "model": "direct",
    "base": "direct",
}


def normalize_provider(value: str | None, default: str = "claude-code") -> str:
    raw = (value or "").strip().lower()
    if not raw:
        return default
    return _ALIASES.get(raw, raw)


def provider_info(value: str | None) -> ProviderInfo:
    provider_id = normalize_provider(value)
    return _KNOWN.get(
        provider_id,
        ProviderInfo(
            id=provider_id,
            label=provider_id or "Agent",
            auth_hint="确认对应 CLI 已安装，并已在 open-terminal 容器内完成登录。",
        ),
    )


def provider_label(value: str | None) -> str:
    return provider_info(value).label


def provider_auth_hint(value: str | None) -> str:
    return provider_info(value).auth_hint
