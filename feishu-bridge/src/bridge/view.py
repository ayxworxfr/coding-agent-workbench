"""Turn raw Open WebUI chat payloads into small, renderable views."""

from __future__ import annotations

import json
from typing import Any

from domain import ToolLine, ToolRequest, TurnSnapshot, parse_arguments

# Tools worth summarizing nicely in a phone-sized card.
_SUMMARY_FIELDS = {
    "Bash": ("command",),
    "BashOutput": ("bash_id",),
    "Read": ("file_path",),
    "Write": ("file_path",),
    "Edit": ("file_path",),
    "MultiEdit": ("file_path",),
    "NotebookEdit": ("notebook_path",),
    "Glob": ("pattern",),
    "Grep": ("pattern",),
    "WebFetch": ("url",),
    "WebSearch": ("query",),
    "Task": ("description",),
    "TodoWrite": ("todos",),
    # Codex sends command/file-change approvals as one synthetic tool call.
    "agent_tool": ("command", "reason", "changes", "item"),
    # Open Terminal tools used by normal Open WebUI models (direct mode).
    "run_command": ("command",),
    "read_file": ("path", "file_path"),
    "write_file": ("path", "file_path"),
    "replace_file_content": ("path", "file_path"),
    "list_files": ("path",),
    "display_file": ("path",),
    "grep_search": ("pattern", "query"),
    "match_files": ("pattern",),
    "search_files": ("path",),
    "glob_search": ("pattern",),
    "get_process_status": ("process_id",),
}

_TOOL_LABELS = {
    "agent_tool": "Agent 工具",
    "ask_user": "提问",
    "run_command": "运行命令",
    "read_file": "读取文件",
    "write_file": "写入文件",
    "replace_file_content": "修改文件",
    "list_files": "列目录",
    "display_file": "查看文件",
    "grep_search": "搜索内容",
    "match_files": "搜索文件",
    "search_files": "搜索文件",
    "glob_search": "匹配文件",
    "get_process_status": "查看进程",
}

_ICONS = {
    "pending": "⏳",
    "queued": "🔧",
    "in_progress": "🔧",
    "completed": "✅",
    "rejected": "❌",
    "failed": "❌",
    "incomplete": "❌",
}


def extract_assistant_message(payload: dict[str, Any], assistant_id: str) -> dict[str, Any] | None:
    chat = payload.get("chat") or {}
    history = chat.get("history") or {}
    messages = history.get("messages")
    if isinstance(messages, dict):
        return messages.get(assistant_id)
    legacy = chat.get("messages")
    if isinstance(legacy, list):
        return next((item for item in legacy if item.get("id") == assistant_id), None)
    return None


def task_ids(payload: dict[str, Any]) -> list[str]:
    ids = payload.get("task_ids")
    return [str(item) for item in ids] if isinstance(ids, list) else []


def linear_messages(payload: dict[str, Any], limit: int = 40) -> list[dict[str, str]]:
    """The current branch as plain user/assistant messages.

    Normal Open WebUI models (direct mode) receive their history in the request
    body; agent models read the stored chat themselves, so this is only used for
    direct mode.
    """
    chat = payload.get("chat") or {}
    history = chat.get("history") or {}
    messages = history.get("messages")
    if not isinstance(messages, dict):
        return []

    chain: list[dict[str, Any]] = []
    visited: set[str] = set()
    current = history.get("currentId")
    while current and current not in visited:
        visited.add(current)
        message = messages.get(current)
        if not isinstance(message, dict):
            break
        chain.append(message)
        current = message.get("parentId")
    chain.reverse()

    result: list[dict[str, str]] = []
    for message in chain:
        role = message.get("role")
        if role not in {"user", "assistant"}:
            continue
        text = content_text(message.get("content"))
        if text.strip():
            result.append({"role": role, "content": text})
    return result[-limit:]


def content_text(content: Any) -> str:
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "\n".join(
            str(part.get("text") or "")
            for part in content
            if isinstance(part, dict) and part.get("type") == "text"
        )
    if isinstance(content, dict):
        return str(content.get("text") or content.get("content") or "")
    return ""


def pending_tool_requests(output: list[dict[str, Any]]) -> list[ToolRequest]:
    """Tool calls the agent is blocked on, in the order Open WebUI persisted them."""
    resolved_ids = {
        item.get("call_id")
        for item in output
        if isinstance(item, dict) and item.get("type") == "function_call_output"
    }
    pending: list[ToolRequest] = []
    for item in output:
        if not isinstance(item, dict) or item.get("type") != "function_call":
            continue
        call_id = item.get("call_id") or item.get("id")
        if not call_id or call_id in resolved_ids or item.get("agent_resolution"):
            continue
        if item.get("status") not in {"pending", "requires_approval"}:
            continue
        arguments = parse_arguments(item.get("arguments"))
        pending.append(
            ToolRequest(
                call_id=str(call_id),
                name=str(item.get("name") or "tool"),
                arguments=arguments,
                status=str(item.get("status") or "pending"),
                has_provider_data=bool(item.get("provider_data") or item.get("native")),
            )
        )
    return pending


def snapshot_from_message(
    message: dict[str, Any],
    *,
    task_ids: list[str] | None = None,
) -> TurnSnapshot:
    output = message.get("output")
    output_items = (
        [item for item in output if isinstance(item, dict)] if isinstance(output, list) else []
    )
    return TurnSnapshot(
        content=str(message.get("content") or ""),
        done=bool(message.get("done")),
        error=_error_text(message.get("error")),
        output=output_items,
        task_ids=list(task_ids or []),
        pending=pending_tool_requests(output_items),
    )


def _error_text(raw: Any) -> str | None:
    if not raw:
        return None
    if isinstance(raw, str):
        return raw
    if isinstance(raw, dict):
        for key in ("content", "message", "detail", "error"):
            value = raw.get(key)
            if isinstance(value, str) and value.strip():
                return value.strip()
        return json.dumps(raw, ensure_ascii=False)
    return str(raw)


def tool_lines(output: list[dict[str, Any]], limit: int = 8) -> list[ToolLine]:
    calls: list[dict[str, Any]] = []
    seen: set[str] = set()
    for item in output:
        if not isinstance(item, dict) or item.get("type") != "function_call":
            continue
        call_id = str(item.get("call_id") or item.get("id") or "")
        if call_id in seen:
            continue
        seen.add(call_id)
        calls.append(item)
    lines = [
        ToolLine(
            icon=_ICONS.get(str(item.get("status") or ""), "•"),
            name=tool_label(str(item.get("name") or "tool")),
            summary=describe_tool(
                str(item.get("name") or "tool"),
                parse_arguments(item.get("arguments")),
            ),
        )
        for item in calls
    ]
    return lines[-limit:]


def tool_label(name: str) -> str:
    return _TOOL_LABELS.get(name, name)


def describe_tool(name: str, arguments: dict[str, Any]) -> str:
    if name == "ask_user":
        return "需要你的回答"
    for field_name in _SUMMARY_FIELDS.get(name, ()):
        value = arguments.get(field_name)
        if value:
            return _short(value)
    for key, value in arguments.items():
        if key.startswith("_"):
            continue
        if isinstance(value, (str, int, float)) and str(value).strip():
            return _short(value)
    return ""


def _short(value: Any, limit: int = 100) -> str:
    if isinstance(value, (dict, list)):
        text = json.dumps(value, ensure_ascii=False, separators=(",", ":"))
    else:
        text = str(value)
    text = " ".join(text.split())
    return text if len(text) <= limit else text[: limit - 1] + "…"
