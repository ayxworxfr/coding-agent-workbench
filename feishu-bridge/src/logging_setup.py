"""Common logging setup for the bridge.

Every record has the same structure:
    timestamp level logger message  event=... session=... chat=... run=... tool=... outcome=...

- Console: stdout, so `docker compose logs` / `make logs` have everything.
- File: rotating ``bridge.log`` under /data/logs inside Docker (BRIDGE_LOG_DIR
  or BRIDGE_LOG_FILE overrides the location).
- Format: text by default, JSON with LOG_FORMAT=json.

Use ``log_event`` for stable event names and ``log_context`` to attach the
session/chat to every record produced while handling one request.
"""

from __future__ import annotations

import json
import logging
import os
import sys
from collections.abc import Iterator
from contextlib import contextmanager
from contextvars import ContextVar, Token
from logging.handlers import RotatingFileHandler
from pathlib import Path
from typing import Any

# Fields that belong to the log schema. Values come from extra=... or the
# current context; unknown extra fields are ignored.
_FIELDS = ("event", "session", "chat", "run", "tool", "outcome")
_LOG_CONTEXT: ContextVar[dict[str, Any] | None] = ContextVar("log_context", default=None)
_MAX_BYTES = 10 * 1024 * 1024
_BACKUP_COUNT = 5


def get_logger(name: str) -> logging.Logger:
    return logging.getLogger(name)


def log_event(
    logger: logging.Logger,
    level: int,
    event: str,
    message: str,
    *,
    exc_info: bool = False,
    **fields: Any,
) -> None:
    """Log one structured event. ``fields`` may include session/chat/run/tool/outcome."""
    logger.log(level, message, extra={"event": event, **fields}, exc_info=exc_info)


@contextmanager
def log_context(**fields: Any) -> Iterator[None]:
    token = set_log_context(**fields)
    try:
        yield
    finally:
        reset_log_context(token)


def set_log_context(**fields: Any) -> Token:
    current = dict(_current_context())
    current.update(fields)
    return _LOG_CONTEXT.set(current)


def reset_log_context(token: Token) -> None:
    _LOG_CONTEXT.reset(token)


def _current_context() -> dict[str, Any]:
    return dict(_LOG_CONTEXT.get() or {})


class _ContextFilter(logging.Filter):
    def filter(self, record: logging.LogRecord) -> bool:
        context = _current_context()
        for name in _FIELDS:
            if not hasattr(record, name):
                setattr(record, name, context.get(name))
        return True


class _TextFormatter(logging.Formatter):
    def __init__(self) -> None:
        super().__init__(
            "%(asctime)s %(levelname)-5s %(name)-18s %(message)s",
            datefmt="%Y-%m-%d %H:%M:%S",
        )

    def format(self, record: logging.LogRecord) -> str:
        base = super().format(record)
        fields = [
            f"{name}={_clean(getattr(record, name))}"
            for name in _FIELDS
            if getattr(record, name, None) not in (None, "")
        ]
        return f"{base} {' '.join(fields)}".rstrip()


class _JsonFormatter(logging.Formatter):
    def format(self, record: logging.LogRecord) -> str:
        payload: dict[str, Any] = {
            "ts": self.formatTime(record, "%Y-%m-%dT%H:%M:%S%z"),
            "level": record.levelname,
            "logger": record.name,
            "message": record.getMessage(),
        }
        for name in _FIELDS:
            value = getattr(record, name, None)
            if value not in (None, ""):
                payload[name] = value
        if record.exc_info:
            payload["exception"] = self.formatException(record.exc_info)
        return json.dumps(payload, ensure_ascii=False, separators=(",", ":"))


def configure_logging(
    level: str = "INFO",
    *,
    log_file: str | Path | None = None,
    json_format: bool | None = None,
) -> Path | None:
    """Configure console + rotating-file logging. Returns the file path, if any."""
    log_level = getattr(logging, level.upper(), logging.INFO)
    if json_format is None:
        json_format = (os.getenv("LOG_FORMAT") or "text").strip().lower() == "json"

    formatter: logging.Formatter = _JsonFormatter() if json_format else _TextFormatter()
    context_filter = _ContextFilter()

    root = logging.getLogger()
    root.setLevel(log_level)
    for handler in list(root.handlers):
        root.removeHandler(handler)

    console = logging.StreamHandler(sys.stdout)
    console.setLevel(log_level)
    console.setFormatter(formatter)
    console.addFilter(context_filter)
    root.addHandler(console)

    target = Path(log_file) if log_file else _default_log_file()
    file_path: Path | None = None
    try:
        target.parent.mkdir(parents=True, exist_ok=True)
        file_handler = RotatingFileHandler(
            target,
            maxBytes=_MAX_BYTES,
            backupCount=_BACKUP_COUNT,
            encoding="utf-8",
        )
        file_handler.setLevel(log_level)
        file_handler.setFormatter(formatter)
        file_handler.addFilter(context_filter)
        root.addHandler(file_handler)
        file_path = target
    except OSError as exc:
        root.warning("无法写入日志文件 %s，仅输出到 stdout: %s", target, exc)

    # SDKs are noisy and can include request details.
    logging.getLogger("lark_oapi").setLevel(logging.WARNING)
    logging.getLogger("httpx").setLevel(logging.WARNING)

    root.info(
        "日志已初始化 level=%s format=%s file=%s",
        logging.getLevelName(log_level),
        "json" if json_format else "text",
        file_path or "-",
        extra={"event": "bridge.logging"},
    )
    return file_path


def _default_log_file() -> Path:
    explicit = (os.getenv("BRIDGE_LOG_FILE") or "").strip()
    if explicit:
        return Path(explicit)
    log_dir = (os.getenv("BRIDGE_LOG_DIR") or "").strip()
    if log_dir:
        return Path(log_dir) / "bridge.log"
    data_dir = Path("/data")
    if data_dir.is_dir() and os.access(data_dir, os.W_OK):
        return data_dir / "logs" / "bridge.log"
    return Path("data/logs/bridge.log")


def _clean(value: Any) -> str:
    text = str(value)
    if any(char.isspace() for char in text):
        return json.dumps(text, ensure_ascii=False)
    return text
