from __future__ import annotations

import json
from dataclasses import dataclass, field
from typing import Any


@dataclass(frozen=True)
class AgentTarget:
    machine_id: str
    provider: str
    model_id: str
    name: str
    # "agent" = an Open Terminal CLI agent; "model" = a normal Open WebUI model
    # using the Terminal's file/command tools.
    kind: str = "agent"


@dataclass(frozen=True)
class QuestionOption:
    label: str
    description: str = ""


@dataclass(frozen=True)
class Question:
    question_id: str
    header: str
    text: str
    options: tuple[QuestionOption, ...] = ()
    allow_other: bool = True

    @classmethod
    def from_dict(cls, index: int, data: dict[str, Any]) -> Question:
        options = tuple(
            QuestionOption(
                label=str(option.get("label") or "").strip(),
                description=str(option.get("description") or "").strip(),
            )
            for option in (data.get("options") or [])
            if isinstance(option, dict)
        )
        return cls(
            question_id=str(data.get("id") or data.get("question") or index),
            header=str(data.get("header") or "").strip() or f"问题 {index + 1}",
            text=str(data.get("question") or "").strip(),
            options=options,
            allow_other=bool(data.get("allow_other", True)),
        )


@dataclass(frozen=True)
class ToolRequest:
    call_id: str
    name: str
    arguments: dict[str, Any]
    status: str
    has_provider_data: bool = False

    @property
    def is_question(self) -> bool:
        return self.name == "ask_user"

    @property
    def questions(self) -> tuple[Question, ...]:
        if not self.is_question:
            return ()
        raw = self.arguments.get("questions")
        if not isinstance(raw, list):
            return ()
        return tuple(
            Question.from_dict(index, item)
            for index, item in enumerate(raw)
            if isinstance(item, dict)
        )


@dataclass(frozen=True)
class ToolLine:
    icon: str
    name: str
    summary: str


@dataclass
class TurnSnapshot:
    content: str = ""
    done: bool = False
    error: str | None = None
    output: list[dict[str, Any]] = field(default_factory=list)
    task_ids: list[str] = field(default_factory=list)
    pending: list[ToolRequest] = field(default_factory=list)

    @property
    def running(self) -> bool:
        return not self.done and not self.error

    @property
    def waiting_for_user(self) -> bool:
        return bool(self.pending)

    @property
    def status(self) -> str:
        if self.error:
            return "error"
        if self.pending:
            return "approval"
        if self.done:
            return "done"
        return "running"


def parse_arguments(raw: Any) -> dict[str, Any]:
    if isinstance(raw, dict):
        return raw
    if not isinstance(raw, str) or not raw.strip():
        return {}
    try:
        value = json.loads(raw)
    except (TypeError, ValueError):
        return {"_raw": raw}
    return value if isinstance(value, dict) else {"_raw": raw}
