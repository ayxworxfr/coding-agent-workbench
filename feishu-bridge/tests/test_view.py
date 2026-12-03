from bridge.view import (
    content_text,
    describe_tool,
    linear_messages,
    pending_tool_requests,
    snapshot_from_message,
    tool_lines,
)


def test_pending_requests_skip_resolved_and_finished() -> None:
    output = [
        {
            "type": "function_call",
            "call_id": "a",
            "name": "Bash",
            "arguments": '{"command": "ls"}',
            "status": "pending",
            "provider_data": {"x": 1},
        },
        {
            "type": "function_call",
            "call_id": "b",
            "name": "Read",
            "arguments": "{}",
            "status": "pending",
            "agent_resolution": {"action": "approve"},
        },
        {
            "type": "function_call",
            "call_id": "c",
            "name": "Edit",
            "arguments": "{}",
            "status": "in_progress",
        },
        {
            "type": "function_call",
            "call_id": "d",
            "name": "Bash",
            "arguments": "{}",
            "status": "pending",
        },
        {"type": "function_call_output", "call_id": "d"},
    ]

    pending = pending_tool_requests(output)

    assert [item.call_id for item in pending] == ["a"]
    assert pending[0].arguments == {"command": "ls"}
    assert pending[0].has_provider_data is True


def test_ask_user_questions_are_parsed() -> None:
    output = [
        {
            "type": "function_call",
            "call_id": "q1",
            "name": "ask_user",
            "arguments": (
                '{"questions": [{"id": "q", "header": "方案", "question": "选哪个？",'
                ' "options": [{"label": "A", "description": "第一个"},'
                ' {"label": "B", "description": "第二个"}]}]}'
            ),
            "status": "pending",
        }
    ]

    request = pending_tool_requests(output)[0]

    assert request.is_question
    assert request.questions[0].question_id == "q"
    assert request.questions[0].options[1].label == "B"
    assert request.questions[0].allow_other is True


def test_snapshot_reads_error_and_done() -> None:
    snapshot = snapshot_from_message(
        {
            "content": "partial",
            "done": True,
            "error": {"content": "boom"},
            "output": [{"type": "function_call", "call_id": "x", "status": "completed"}],
        },
        task_ids=["t1"],
    )

    assert snapshot.done is True
    assert snapshot.status == "error"
    assert snapshot.error == "boom"
    assert snapshot.task_ids == ["t1"]


def test_tool_descriptions_prefer_known_fields() -> None:
    assert describe_tool("Bash", {"command": "pytest -q"}) == "pytest -q"
    assert describe_tool("Edit", {"file_path": "src/main.py"}) == "src/main.py"
    assert describe_tool("WebFetch", {"url": "https://example.com"}) == "https://example.com"
    assert describe_tool("ask_user", {}) == "需要你的回答"
    assert describe_tool("agent_tool", {"command": "pytest -q"}) == "pytest -q"


def test_linear_messages_walks_the_current_branch() -> None:
    payload = {
        "chat": {
            "history": {
                "currentId": "a2",
                "messages": {
                    "u1": {"id": "u1", "role": "user", "content": "第一问", "parentId": None},
                    "a1": {"id": "a1", "role": "assistant", "content": "第一答", "parentId": "u1"},
                    "u2": {"id": "u2", "role": "user", "content": "第二问", "parentId": "a1"},
                    "a2": {"id": "a2", "role": "assistant", "content": "第二答", "parentId": "u2"},
                    "other": {
                        "id": "other",
                        "role": "user",
                        "content": "别的分支",
                        "parentId": None,
                    },
                },
            }
        }
    }

    assert linear_messages(payload) == [
        {"role": "user", "content": "第一问"},
        {"role": "assistant", "content": "第一答"},
        {"role": "user", "content": "第二问"},
        {"role": "assistant", "content": "第二答"},
    ]


def test_content_text_handles_multimodal_parts() -> None:
    assert content_text([{"type": "text", "text": "hello"}, {"type": "image_url"}]) == "hello"


def test_tool_lines_deduplicate_call_ids() -> None:
    output = [
        {
            "type": "function_call",
            "call_id": "a",
            "name": "Bash",
            "arguments": '{"command": "ls"}',
            "status": "in_progress",
        },
        {
            "type": "function_call",
            "call_id": "a",
            "name": "Bash",
            "arguments": '{"command": "ls"}',
            "status": "completed",
        },
    ]

    lines = tool_lines(output)

    assert len(lines) == 1
    assert lines[0].icon == "🔧"
