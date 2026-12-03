import json
import logging
from typing import Any

from logging_setup import _ContextFilter, _JsonFormatter, _TextFormatter, log_context


def _record(message: str = "hello") -> Any:
    return logging.LogRecord(
        name="bridge.test",
        level=logging.INFO,
        pathname=__file__,
        lineno=1,
        msg=message,
        args=(),
        exc_info=None,
    )


def test_context_filter_injects_session_and_chat() -> None:
    record = _record()

    with log_context(session="oc_1", chat="chat_1", run="msg_1"):
        _ContextFilter().filter(record)

    assert record.session == "oc_1"
    assert record.chat == "chat_1"
    assert record.run == "msg_1"


def test_text_formatter_uses_stable_fields() -> None:
    record = _record("轮次结束")
    record.event = "turn.finished"
    record.session = "oc_1"
    record.outcome = "ok"

    text = _TextFormatter().format(record)

    assert "轮次结束" in text
    assert "event=turn.finished" in text
    assert "session=oc_1" in text
    assert "outcome=ok" in text


def test_json_formatter_quotes_multiline_messages() -> None:
    record = _record("line1\nline2")
    record.event = "bridge.start"
    record.session = "oc_1"

    line = _JsonFormatter().format(record)
    payload = json.loads(line)

    assert payload["event"] == "bridge.start"
    assert payload["session"] == "oc_1"
    assert payload["message"] == "line1\nline2"
    assert payload["level"] == "INFO"
    assert payload["logger"] == "bridge.test"
