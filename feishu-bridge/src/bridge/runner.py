"""Poll one Open WebUI agent turn and keep its Feishu card in sync."""

from __future__ import annotations

import asyncio
import contextlib
import logging
import time
from collections.abc import Awaitable, Callable
from dataclasses import dataclass
from typing import Any

from config import Settings
from domain import ToolRequest, TurnSnapshot
from feishu.cards import render_turn_card
from feishu.client import FeishuClient
from logging_setup import log_event
from openwebui.client import OpenWebUIClient, WebUIError

from . import view
from .store import BridgeStore

log = logging.getLogger(__name__)

FinishCallback = Callable[["TurnRunner", bool], Awaitable[None]]


@dataclass
class RunContext:
    session_key: str
    feishu_chat_id: str
    reply_to_message_id: str
    in_thread: bool
    chat_id: str
    assistant_id: str
    card_message_id: str | None
    workdir: str
    model_id: str


class TurnRunner:
    def __init__(
        self,
        *,
        settings: Settings,
        feishu: FeishuClient,
        webui: OpenWebUIClient,
        store: BridgeStore,
        context: RunContext,
        on_finished: FinishCallback,
    ) -> None:
        self.settings = settings
        self.feishu = feishu
        self.webui = webui
        self.store = store
        self.context = context
        self.on_finished = on_finished
        self.answers: dict[str, dict[str, dict[str, Any]]] = {}
        self._stop_event = asyncio.Event()
        self._last_card: dict[str, Any] | None = None
        self._last_snapshot: TurnSnapshot | None = None
        self._update_failures = 0
        self._started_at = time.monotonic()

    @property
    def session_key(self) -> str:
        return self.context.session_key

    @property
    def stopped(self) -> bool:
        return self._stop_event.is_set()

    def waiting_for_answer(self) -> bool:
        return bool(
            self._last_snapshot and any(item.is_question for item in self._last_snapshot.pending)
        )

    async def run(self) -> None:
        success = False
        failure: str | None = None
        stopped = False
        errors = 0
        empty_polls = 0
        deadline = self._started_at + self.settings.run_timeout_seconds

        while True:
            if self._stop_event.is_set():
                stopped = True
                break
            if time.monotonic() > deadline:
                failure = f"执行超过 {self.settings.run_timeout_seconds // 60} 分钟，已请求停止。"
                log_event(
                    log,
                    logging.WARNING,
                    "turn.timeout",
                    failure,
                    outcome="timeout",
                )
                await self._stop_agent()
                break

            try:
                payload = await self.webui.get_chat(self.context.chat_id)
                errors = 0
            except WebUIError as exc:
                if exc.status in (401, 404):
                    failure = (
                        "会话不存在，或 OPENWEBUI_API_KEY 已失效。"
                        if exc.status == 404
                        else "Open WebUI 鉴权失败，请重新执行 make bootstrap。"
                    )
                    break
                errors += 1
                log_event(
                    log,
                    logging.WARNING,
                    "poll.read_failed",
                    f"读取会话失败（第 {errors} 次）: {exc.detail}",
                    outcome="retry" if errors < 4 else "failed",
                )
                if errors >= 4:
                    failure = f"无法读取会话: {exc.detail}"
                    break
                await self._sleep(self.settings.card_update_interval)
                continue

            message = view.extract_assistant_message(payload, self.context.assistant_id)
            if message is None:
                empty_polls += 1
                if empty_polls >= 10:
                    failure = "Open WebUI 没有创建回复消息。"
                    break
                await self._sleep(self.settings.card_update_interval)
                continue
            empty_polls = 0

            snapshot = view.snapshot_from_message(message, task_ids=view.task_ids(payload))
            self._last_snapshot = snapshot
            await self._render(snapshot)

            if snapshot.error:
                failure = snapshot.error
                break
            if snapshot.done:
                success = True
                break

            interval = (
                self.settings.card_approval_interval
                if snapshot.pending
                else self.settings.card_update_interval
            )
            await self._sleep(interval)

        if failure:
            await self._render_failure(failure)
        elif stopped:
            await self._render(snapshot=None, stopped=True, note="已按你的请求停止。")
        await self._finish(success=success and not stopped)

    async def request_stop(self) -> None:
        self._stop_event.set()
        await self._stop_agent()

    async def apply_answer(
        self, request: ToolRequest, question_id: str, answer: dict[str, Any]
    ) -> bool:
        """Record one answer; return True when the whole question set is answered."""
        draft = self.answers.setdefault(request.call_id, {})
        draft[question_id] = answer
        return len(draft) >= len(request.questions)

    def answers_for(self, call_id: str) -> dict[str, dict[str, Any]]:
        return dict(self.answers.get(call_id, {}))

    def display_answers(self) -> dict[str, str]:
        result: dict[str, str] = {}
        for draft in self.answers.values():
            for question_id, answer in draft.items():
                label = answer.get("label") or answer.get("text")
                result[question_id] = str(label or "已选择")
        return result

    async def _render(
        self,
        snapshot: TurnSnapshot | None,
        *,
        stopped: bool = False,
        note: str | None = None,
    ) -> None:
        view_snapshot = (
            snapshot
            or self._last_snapshot
            or TurnSnapshot(error="已停止" if stopped else None, done=stopped)
        )
        card = render_turn_card(
            view_snapshot,
            chat_id=self.context.chat_id,
            message_id=self.context.assistant_id,
            answers=self.display_answers(),
            note=note,
            max_chars=self.settings.max_card_chars,
            stopped=stopped,
        )
        if card == self._last_card:
            return
        if await self._update_card(card):
            self._last_card = card

    async def _render_failure(self, failure: str) -> None:
        snapshot = self._last_snapshot or TurnSnapshot()
        snapshot.error = failure
        await self._render(snapshot, note="可在浏览器中打开同一会话查看完整上下文。")

    async def _update_card(self, card: dict[str, Any]) -> bool:
        message_id = self.context.card_message_id
        if message_id:
            ok = await self.feishu.update_card(message_id, card)
            if ok:
                self._update_failures = 0
                return True
            self._update_failures += 1
            if self._update_failures < 3:
                return False
            log_event(
                log,
                logging.WARNING,
                "card.update_failed",
                "卡片连续更新失败，改为发送新卡片",
                outcome="recover",
            )

        message_id = await self._send_card(card)
        if not message_id:
            return False
        self.context.card_message_id = message_id
        self._update_failures = 0
        await self.store.save_run(self._run_record())
        return True

    async def _send_card(self, card: dict[str, Any]) -> str | None:
        context = self.context
        if context.in_thread and context.reply_to_message_id:
            return await self.feishu.reply_card(context.reply_to_message_id, card, in_thread=True)
        return await self.feishu.send_card(context.feishu_chat_id, card)

    async def _sleep(self, seconds: float) -> None:
        with contextlib.suppress(TimeoutError):
            await asyncio.wait_for(self._stop_event.wait(), timeout=seconds)

    async def _stop_agent(self) -> None:
        try:
            await self.webui.stop_chat(self.context.chat_id)
        except WebUIError as exc:
            log_event(
                log,
                logging.WARNING,
                "stop.failed",
                f"停止任务失败: {exc.detail}",
                outcome="failed",
            )

    async def _finish(self, *, success: bool) -> None:
        if not success:
            # A failed or stopped reply is not a safe parent for the next turn.
            await self.store.clear_chat(self.session_key)
        await self.store.delete_run(self.session_key)
        try:
            await self.on_finished(self, success)
        except Exception:
            log_event(
                log,
                logging.ERROR,
                "turn.cleanup_failed",
                "清理运行状态失败",
                outcome="error",
                exc_info=True,
            )

    def _run_record(self):
        from .store import RunRecord

        return RunRecord(
            session_key=self.session_key,
            chat_id=self.context.chat_id,
            assistant_message_id=self.context.assistant_id,
            feishu_chat_id=self.context.feishu_chat_id,
            reply_to_message_id=self.context.reply_to_message_id,
            card_message_id=self.context.card_message_id,
            card_in_thread=self.context.in_thread,
            created_at=int(time.time()),
        )
