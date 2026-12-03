from __future__ import annotations

import logging
import os
from dataclasses import dataclass, field
from typing import Literal

log = logging.getLogger(__name__)

ApprovalMode = Literal["ask", "auto", "full"]
APPROVAL_MODES = {"ask", "auto", "full"}


def _env(name: str, default: str = "") -> str:
    return (os.getenv(name) or default).strip()


def _env_bool(name: str, default: bool) -> bool:
    raw = os.getenv(name)
    if raw is None or not raw.strip():
        return default
    return raw.strip().lower() in {"1", "true", "yes", "on"}


def _env_int(name: str, default: int, minimum: int = 1) -> int:
    raw = (os.getenv(name) or "").strip()
    if not raw:
        return default
    try:
        value = int(raw)
    except ValueError as exc:
        raise ValueError(f"{name} 必须是整数，当前为 {raw!r}") from exc
    return max(minimum, value)


def _env_float(name: str, default: float, minimum: float = 0.2) -> float:
    raw = (os.getenv(name) or "").strip()
    if not raw:
        return default
    try:
        value = float(raw)
    except ValueError as exc:
        raise ValueError(f"{name} 必须是数字，当前为 {raw!r}") from exc
    return max(minimum, value)


def _env_set(name: str) -> frozenset[str]:
    raw = os.getenv(name) or ""
    return frozenset(item.strip() for item in raw.replace(";", ",").split(",") if item.strip())


@dataclass(frozen=True)
class Settings:
    # Feishu
    feishu_app_id: str = ""
    feishu_app_secret: str = ""
    feishu_allowed_open_ids: frozenset[str] = field(default_factory=frozenset)
    feishu_allowed_chat_ids: frozenset[str] = field(default_factory=frozenset)
    feishu_require_mention: bool = True

    # Open WebUI
    openwebui_base_url: str = "http://127.0.0.1:3000"
    openwebui_api_key: str = ""
    machine_id: str = ""
    agent_model: str = ""
    agent_provider: str = "claude-code"
    direct_model: str = ""
    workdir: str = ""
    tool_approval_mode: ApprovalMode = "auto"

    # Bridge
    db_path: str = "data/bridge.db"
    http_port: int = 8090
    log_level: str = "INFO"
    card_update_interval: float = 1.5
    card_approval_interval: float = 2.0
    run_timeout_seconds: int = 3600
    max_card_chars: int = 3600
    openwebui_timeout: float = 60.0

    @property
    def feishu_enabled(self) -> bool:
        return bool(self.feishu_app_id and self.feishu_app_secret)

    @property
    def openwebui_ready(self) -> bool:
        return bool(self.openwebui_api_key)

    @classmethod
    def from_env(cls) -> Settings:
        mode = _env("BRIDGE_TOOL_APPROVAL_MODE", "auto").lower() or "auto"
        if mode not in APPROVAL_MODES:
            raise ValueError(f"BRIDGE_TOOL_APPROVAL_MODE 只能是 ask/auto/full，当前为 {mode!r}")

        settings = cls(
            feishu_app_id=_env("FEISHU_APP_ID"),
            feishu_app_secret=_env("FEISHU_APP_SECRET"),
            feishu_allowed_open_ids=_env_set("FEISHU_ALLOWED_OPEN_IDS"),
            feishu_allowed_chat_ids=_env_set("FEISHU_ALLOWED_CHAT_IDS"),
            feishu_require_mention=_env_bool("FEISHU_REQUIRE_MENTION", True),
            openwebui_base_url=_env("OPENWEBUI_BASE_URL", "http://127.0.0.1:3000").rstrip("/"),
            openwebui_api_key=_env("OPENWEBUI_API_KEY"),
            machine_id=_env("OPENWEBUI_MACHINE_ID"),
            agent_model=_env("OPENWEBUI_AGENT_MODEL"),
            agent_provider=_env("OPENWEBUI_AGENT_PROVIDER", "claude-code"),
            direct_model=_env("OPENWEBUI_DIRECT_MODEL"),
            workdir=_env("OPENWEBUI_WORKDIR"),
            tool_approval_mode=mode,  # type: ignore[arg-type]
            db_path=_env("BRIDGE_DB_PATH", "data/bridge.db"),
            http_port=_env_int("BRIDGE_HTTP_PORT", 8090),
            log_level=_env("LOG_LEVEL", "INFO").upper(),
            card_update_interval=_env_float("BRIDGE_CARD_UPDATE_INTERVAL", 1.5),
            card_approval_interval=_env_float("BRIDGE_CARD_APPROVAL_INTERVAL", 2.0),
            run_timeout_seconds=_env_int("BRIDGE_RUN_TIMEOUT_SECONDS", 3600, minimum=60),
            max_card_chars=_env_int("BRIDGE_MAX_CARD_CHARS", 3600, minimum=800),
            openwebui_timeout=_env_float("OPENWEBUI_TIMEOUT", 60.0, minimum=5.0),
        )
        if settings.feishu_enabled and not settings.openwebui_ready:
            log.warning("飞书凭据已配置，但 OPENWEBUI_API_KEY 为空；请先执行 make bootstrap")
        return settings
