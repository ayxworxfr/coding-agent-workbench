"""Message routing, commands, approvals and run lifecycle."""

from __future__ import annotations

import asyncio
import json
import logging
import re
from dataclasses import dataclass
from typing import Any

from config import Settings
from domain import ToolRequest
from feishu.cards import render_notice_card
from feishu.client import FeishuClient
from logging_setup import log_context, log_event
from openwebui.catalog import AgentCatalog, CatalogError
from openwebui.client import (
    OpenWebUIClient,
    WebUIError,
    new_message_id,
    new_session_id,
)
from providers import normalize_provider, provider_label

from . import view
from .runner import RunContext, TurnRunner
from .store import BridgeStore, RunRecord

log = logging.getLogger(__name__)

MENTION_RE = re.compile(r"@_user_\d+\s*")
HELP_TEXT = """可用命令：
/new        开启新会话（当前映射会清空）
/stop       停止正在执行的任务
/status     查看当前会话与工作目录
/agent      查看可用 Agent；/agent codex 切换底层 CLI
/cwd <路径>  切换工作目录，并在下一条消息新建会话
/answer 内容 回答 Agent 的追问
/help       显示本帮助

直接发文字就是给 Agent 的任务。工具审批会以卡片按钮出现。"""


@dataclass(frozen=True)
class FeishuMessage:
    message_id: str
    chat_id: str
    chat_type: str
    thread_id: str | None
    sender_open_id: str
    text: str

    @property
    def session_key(self) -> str:
        return _session_key(self.chat_id, self.thread_id)

    @property
    def in_thread(self) -> bool:
        return bool(self.thread_id)


class BridgeService:
    def __init__(
        self,
        *,
        settings: Settings,
        feishu: FeishuClient,
        webui: OpenWebUIClient,
        catalog: AgentCatalog,
        store: BridgeStore,
    ) -> None:
        self.settings = settings
        self.feishu = feishu
        self.webui = webui
        self.catalog = catalog
        self.store = store
        self._runs: dict[str, TurnRunner] = {}
        self._tasks: dict[str, asyncio.Task] = {}
        self._active: set[str] = set()
        self._lock = asyncio.Lock()

    # -- incoming messages -------------------------------------------------

    async def handle_message_event(self, data: Any) -> None:
        event = getattr(data, "event", None)
        if event is None or getattr(event, "message", None) is None:
            return
        message = event.message
        sender = event.sender
        if sender is None or getattr(sender, "sender_type", "") == "app":
            return
        sender_id = getattr(sender, "sender_id", None)
        open_id = getattr(sender_id, "open_id", "") or ""
        if not open_id:
            log.warning("消息缺少 open_id，已忽略 message=%s", message.message_id)
            return

        chat_id = str(message.chat_id or "")
        if not chat_id:
            return

        if not await self.store.mark_message(str(message.message_id)):
            return

        if not self._sender_allowed(open_id):
            await self._reply_message(
                message.message_id,
                chat_id,
                f"未授权。请把你的 open_id 加入 .env 的 FEISHU_ALLOWED_OPEN_IDS：\n{open_id}",
                in_thread=bool(message.thread_id),
            )
            log_event(
                log,
                logging.WARNING,
                "message.unauthorized",
                f"拒绝未授权用户 open_id={open_id}",
                session=_session_key(chat_id, message.thread_id),
                chat=chat_id,
                outcome="rejected",
            )
            return

        allowed_chats = self.settings.feishu_allowed_chat_ids
        if allowed_chats and chat_id not in allowed_chats:
            log_event(
                log,
                logging.INFO,
                "message.chat_rejected",
                "忽略未授权群聊",
                chat=chat_id,
                outcome="ignored",
            )
            return

        if message.chat_type == "group" and self.settings.feishu_require_mention:
            mentions = message.mentions or []
            if not any(getattr(item, "mentioned_type", "") == "bot" for item in mentions):
                return

        text = _message_text(message.message_type, message.content)
        if text is None:
            await self._reply_message(
                message.message_id,
                chat_id,
                "目前只支持文本消息。",
                in_thread=bool(message.thread_id),
            )
            return

        text = MENTION_RE.sub("", text).strip()
        if not text:
            return

        incoming = FeishuMessage(
            message_id=str(message.message_id),
            chat_id=chat_id,
            chat_type=str(message.chat_type or ""),
            thread_id=str(message.thread_id) if message.thread_id else None,
            sender_open_id=open_id,
            text=text,
        )
        with log_context(session=incoming.session_key, chat=chat_id):
            await self._handle_text(incoming)

    async def _handle_text(self, message: FeishuMessage) -> None:
        command, argument = _parse_command(message.text)
        if command:
            handled = await self._handle_command(message, command, argument)
            if handled:
                return
            await self._reply(message, f"未知命令：{command}\n\n{HELP_TEXT}")
            return

        runner = self._runs.get(message.session_key)
        if runner or message.session_key in self._active:
            if runner and runner.waiting_for_answer():
                await self._reply(
                    message,
                    "正在等待你的回答。请点卡片按钮，或发送 /answer 内容。",
                )
            else:
                await self._reply(message, "上一条任务还在执行。发送 /stop 停止后可继续。")
            return

        await self._start_turn(message, message.text)

    async def _handle_command(self, message: FeishuMessage, command: str, argument: str) -> bool:
        if command in {"/help", "/帮助"}:
            await self._reply(message, HELP_TEXT)
            return True

        if command in {"/new", "/reset", "新会话"}:
            if message.session_key in self._active:
                await self._reply(message, "任务还在执行，先发送 /stop。")
                return True
            await self.store.clear_chat(message.session_key)
            await self._reply(message, "已清空当前会话映射。下一条消息会新建 Open WebUI 会话。")
            return True

        if command in {"/status", "/状态"}:
            await self._reply(message, await self._status_text(message.session_key))
            return True

        if command in {"/stop", "/停止"}:
            runner = self._runs.get(message.session_key)
            if not runner:
                await self._reply(message, "当前没有正在执行的任务。")
                return True
            await runner.request_stop()
            await self._reply(message, "已请求停止。")
            return True

        if command in {"/cwd", "/工作目录"}:
            if not argument:
                session = await self.store.get_session(message.session_key)
                current = (
                    (session.workdir if session else "") or self.settings.workdir or "（默认）"
                )
                await self._reply(
                    message,
                    f"当前工作目录：{current}\n用法：/cwd /home/user/workspace/项目名",
                )
                return True
            if not argument.startswith("/"):
                await self._reply(
                    message, "请使用容器内的绝对路径，例如 /home/user/workspace/my-repo。"
                )
                return True
            if message.session_key in self._active:
                await self._reply(message, "任务还在执行，先发送 /stop。")
                return True
            await self.store.set_workdir(message.session_key, argument)
            await self._reply(
                message,
                f"工作目录已切换为 {argument}，会话映射已清空。下一条消息会新建会话。",
            )
            return True

        if command in {"/agent", "/agent切换"}:
            await self._switch_agent(message, argument)
            return True

        if command in {"/answer", "/回答"}:
            await self._answer_with_text(message, argument)
            return True

        return False

    async def _switch_agent(self, message: FeishuMessage, argument: str) -> None:
        session_key = message.session_key
        if session_key in self._active:
            await self._reply(message, "任务还在执行，先发送 /stop。")
            return

        session = await self.store.get_session(session_key)
        current = normalize_provider(
            (session.provider if session else "") or self.settings.agent_provider
        )

        wanted = argument.strip()
        if not wanted:
            try:
                targets = await self.catalog.available()
            except CatalogError as exc:
                await self._reply(message, str(exc))
                return
            lines = ["可用 Agent："]
            seen: set[str] = set()
            for target in targets:
                if target.provider in seen:
                    continue
                seen.add(target.provider)
                mark = "（当前）" if target.provider == current else ""
                lines.append(f"- {target.provider}{mark}：{target.name}")
            lines.append("")
            lines.append("用法：/agent codex 切换；/agent default 恢复默认。")
            lines.append("切换会清空当前会话映射，下一条消息新建会话。")
            await self._reply(message, "\n".join(lines))
            return

        if wanted.lower() in {"default", "reset", "默认"}:
            await self.store.set_agent(session_key, "")
            await self._reply(
                message,
                f"已恢复默认 Agent：{provider_label(self.settings.agent_provider)}。"
                "下一条消息会新建会话。",
            )
            return

        provider = normalize_provider(wanted, default="")
        if not provider:
            await self._reply(message, "用法：/agent codex 或 /agent claude-code")
            return
        try:
            target = await self.catalog.resolve(provider)
        except CatalogError as exc:
            await self._reply(message, str(exc))
            return

        await self.store.set_agent(session_key, provider)
        await self._reply(
            message,
            f"已切换到 {provider_label(provider)}（{target.name}）。下一条消息会新建会话。",
        )

    async def _answer_with_text(self, message: FeishuMessage, text: str) -> None:
        if not text:
            await self._reply(message, "用法：/answer 你的回答")
            return
        runner = self._runs.get(message.session_key)
        if not runner:
            await self._reply(message, "当前没有等待回答的问题。")
            return
        try:
            payload = await self.webui.get_chat(runner.context.chat_id)
        except WebUIError as exc:
            await self._reply(message, f"读取会话失败：{exc.detail}")
            return
        message_data = view.extract_assistant_message(payload, runner.context.assistant_id)
        if not message_data:
            await self._reply(message, "还没有收到 Agent 的追问。")
            return
        snapshot = view.snapshot_from_message(message_data)
        questions = [req for req in snapshot.pending if req.is_question]
        if not questions:
            await self._reply(message, "当前没有等待回答的问题。")
            return
        if len(questions) > 1:
            await self._reply(message, "当前有多个追问，请使用卡片按钮逐题选择。")
            return
        request = questions[0]
        answered = runner.answers_for(request.call_id)
        unanswered = [q for q in request.questions if q.question_id not in answered]
        if len(unanswered) != 1:
            await self._reply(
                message,
                "这张卡片包含多个问题，请使用卡片按钮选择；剩余问题可以用 /answer 逐个补充。",
            )
            return
        question = unanswered[0]
        await self._answer_question(
            runner,
            request,
            question.question_id,
            {"type": "other", "text": text},
            reply=message,
        )

    # -- run lifecycle -----------------------------------------------------

    async def _start_turn(self, message: FeishuMessage, text: str) -> None:
        session_key = message.session_key
        async with self._lock:
            if session_key in self._active:
                await self._reply(message, "上一条任务还在执行。发送 /stop 停止后可继续。")
                return
            self._active.add(session_key)

        initial = render_notice_card("已收到", "正在启动 Agent…", color="blue")
        card_message_id = await self._send_card(message, initial)
        reply_to = message.message_id

        session = await self.store.get_session(session_key)
        provider = normalize_provider(
            (session.provider if session else "") or self.settings.agent_provider
        )
        try:
            target = await self._resolve_target(provider)
        except CatalogError as exc:
            await self._fail_start(message, card_message_id, str(exc))
            self._release(session_key)
            return

        workdir = (session.workdir if session else "") or self.settings.workdir
        chat_id = session.chat_id if session else None
        parent_id = session.last_message_id if session else None
        assistant_id = new_message_id()
        user_message_id = new_message_id()
        session_id = new_session_id()
        messages = await self._direct_messages(target, chat_id, text)

        try:
            response = await self._submit(
                target=target,
                text=text,
                workdir=workdir,
                chat_id=chat_id,
                parent_id=parent_id,
                assistant_id=assistant_id,
                user_message_id=user_message_id,
                session_id=session_id,
                messages=messages,
            )
        except WebUIError as exc:
            # A parent message can disappear when the chat was edited or deleted
            # in the browser. Start a clean conversation once instead of getting stuck.
            if chat_id and exc.status in (404, 409):
                log.info("会话 %s 无法续接，改为新会话: %s", chat_id, exc.detail)
                await self.store.clear_chat(session_key)
                chat_id = None
                parent_id = None
                assistant_id = new_message_id()
                user_message_id = new_message_id()
                session_id = new_session_id()
                try:
                    response = await self._submit(
                        target=target,
                        text=text,
                        workdir=workdir,
                        chat_id=None,
                        parent_id=None,
                        assistant_id=assistant_id,
                        user_message_id=user_message_id,
                        session_id=session_id,
                        messages=None,
                    )
                except WebUIError as retry_exc:
                    await self._fail_start(message, card_message_id, _webui_hint(retry_exc))
                    self._release(session_key)
                    return
            else:
                await self._fail_start(message, card_message_id, _webui_hint(exc))
                self._release(session_key)
                return

        effective_chat_id = str(response.get("chat_id") or chat_id or "")
        if not effective_chat_id:
            await self._fail_start(message, card_message_id, "Open WebUI 没有返回 chat_id。")
            self._release(session_key)
            return

        await self.store.save_chat(
            session_key,
            chat_id=effective_chat_id,
            last_message_id=assistant_id,
            model_id=target.model_id,
            provider=target.provider,
            workdir=workdir,
        )
        if not chat_id:
            await self.webui.set_title(effective_chat_id, f"飞书 · {' '.join(text.split())[:40]}")

        context = RunContext(
            session_key=session_key,
            feishu_chat_id=message.chat_id,
            reply_to_message_id=reply_to,
            in_thread=message.in_thread,
            chat_id=effective_chat_id,
            assistant_id=assistant_id,
            card_message_id=card_message_id,
            workdir=workdir,
            model_id=target.model_id,
        )
        runner = TurnRunner(
            settings=self.settings,
            feishu=self.feishu,
            webui=self.webui,
            store=self.store,
            context=context,
            on_finished=self._on_finished,
        )
        await self.store.save_run(_run_record(runner))
        self._runs[session_key] = runner
        log_event(
            log,
            logging.INFO,
            "turn.started",
            "已提交 Agent 轮次",
            session=session_key,
            chat=effective_chat_id,
            run=assistant_id,
            outcome="started",
        )
        task = asyncio.create_task(self._run_runner(runner))
        self._tasks[session_key] = task

    async def _submit(
        self,
        *,
        target,
        text: str,
        workdir: str,
        chat_id: str | None,
        parent_id: str | None,
        assistant_id: str,
        user_message_id: str,
        session_id: str,
        messages: list[dict[str, Any]] | None = None,
    ) -> dict[str, Any]:
        try:
            return await self.webui.start_turn(
                model=target.model_id,
                machine_id=target.machine_id,
                text=text,
                assistant_id=assistant_id,
                user_message_id=user_message_id,
                session_id=session_id,
                chat_id=chat_id,
                parent_message_id=parent_id,
                workdir=workdir,
                approval_mode=self.settings.tool_approval_mode,
                messages=messages,
            )
        except WebUIError as exc:
            if exc.status == 400:
                detail = exc.detail.lower()
                if "agent model" in detail or "machine" in detail:
                    self.catalog.invalidate()
                    target = await self._resolve_target(target.provider, force=True)
                    return await self.webui.start_turn(
                        model=target.model_id,
                        machine_id=target.machine_id,
                        text=text,
                        assistant_id=assistant_id,
                        user_message_id=user_message_id,
                        session_id=session_id,
                        chat_id=chat_id,
                        parent_message_id=parent_id,
                        workdir=workdir,
                        approval_mode=self.settings.tool_approval_mode,
                        messages=messages,
                    )
            raise

    async def _direct_messages(self, target, chat_id: str | None, text: str):
        if target.kind != "model" or not chat_id:
            return None
        try:
            payload = await self.webui.get_chat(chat_id)
        except WebUIError as exc:
            log_event(
                log,
                logging.WARNING,
                "direct.history_failed",
                f"读取直连模型历史失败，仅发送当前消息: {exc.detail}",
                chat=chat_id,
                outcome="degraded",
            )
            return None
        history = view.linear_messages(payload)
        return [*history, {"role": "user", "content": text}]

    async def _resolve_target(self, provider: str, *, force: bool = False):
        try:
            return await self.catalog.resolve(provider, force=force)
        except CatalogError:
            if force:
                raise
            self.catalog.invalidate()
            return await self.catalog.resolve(provider, force=True)

    async def _run_runner(self, runner: TurnRunner) -> None:
        context = runner.context
        try:
            with log_context(
                session=runner.session_key,
                chat=context.chat_id,
                run=context.assistant_id,
            ):
                await runner.run()
        except asyncio.CancelledError:
            raise
        except Exception:
            log_event(
                log,
                logging.ERROR,
                "turn.error",
                "运行 Agent 轮次失败",
                session=runner.session_key,
                chat=context.chat_id,
                run=context.assistant_id,
                outcome="error",
                exc_info=True,
            )
            await self.store.clear_chat(runner.session_key)
            await self.store.delete_run(runner.session_key)
            await self._patch_error(
                context.card_message_id, "桥内部错误，请查看 feishu-bridge 日志。"
            )
        finally:
            self._release(runner.session_key)

    async def _on_finished(self, runner: TurnRunner, success: bool) -> None:
        context = runner.context
        log_event(
            log,
            logging.INFO,
            "turn.finished",
            "轮次结束",
            session=runner.session_key,
            chat=context.chat_id,
            run=context.assistant_id,
            outcome="ok" if success else "failed",
        )
        self._release(runner.session_key)

    def _release(self, session_key: str) -> None:
        self._active.discard(session_key)
        self._runs.pop(session_key, None)
        self._tasks.pop(session_key, None)

    # -- card actions ------------------------------------------------------

    async def handle_card_action(self, data: Any) -> dict[str, Any]:
        event = getattr(data, "event", None)
        if event is None:
            return _toast("error", "无效的卡片事件")
        operator = getattr(event, "operator", None)
        open_id = getattr(operator, "open_id", "") or ""
        if not self._sender_allowed(open_id):
            log.warning("拒绝未授权卡片操作 open_id=%s", open_id)
            return _toast("error", "未授权")

        action = getattr(event, "action", None)
        value = getattr(action, "value", None) if action else None
        if not isinstance(value, dict):
            return _toast("error", "无法识别的操作")
        context = getattr(event, "context", None)
        chat_id_from_event = getattr(context, "open_chat_id", "") or ""
        kind = value.get("a")
        chat_id = str(value.get("ch") or chat_id_from_event)
        message_id = str(value.get("m") or "")
        call_id = str(value.get("c") or "")

        with log_context(session=chat_id, chat=chat_id, run=message_id):
            try:
                if kind == "app":
                    decision = value.get("d")
                    if decision not in {"approve", "reject"}:
                        return _toast("error", "未知决策")
                    await self.webui.resolve_tool_call(chat_id, message_id, call_id, decision)
                    log_event(
                        log,
                        logging.INFO,
                        "approval.resolved",
                        "工具审批已处理",
                        tool=call_id,
                        outcome=decision,
                    )
                    return _toast(
                        "success" if decision == "approve" else "info",
                        "已批准，继续执行" if decision == "approve" else "已拒绝",
                    )

                if kind == "all":
                    return await self._approve_all(chat_id, message_id)

                if kind == "ans":
                    return await self._handle_answer_action(
                        chat_id,
                        message_id,
                        call_id,
                        int(value.get("q", -1)),
                        int(value.get("o", -1)),
                    )
            except WebUIError as exc:
                log_event(
                    log,
                    logging.WARNING,
                    "approval.failed",
                    f"卡片操作失败: {exc.detail}",
                    tool=call_id,
                    outcome="failed",
                )
                if exc.status == 409:
                    return _toast("info", "该操作已处理")
                return _toast("error", f"操作失败：{exc.detail[:80]}")
            except Exception:
                log_event(
                    log,
                    logging.ERROR,
                    "approval.error",
                    "卡片操作异常",
                    tool=call_id,
                    outcome="error",
                    exc_info=True,
                )
                return _toast("error", "操作失败，请查看桥日志")
        return _toast("error", "未知操作")

    async def _approve_all(self, chat_id: str, message_id: str) -> dict[str, Any]:
        payload = await self.webui.get_chat(chat_id)
        message = view.extract_assistant_message(payload, message_id)
        if not message:
            return _toast("error", "找不到待审批消息")
        pending = [
            item
            for item in view.pending_tool_requests(message.get("output") or [])
            if not item.is_question
        ]
        if not pending:
            return _toast("info", "没有待批准的请求")
        approved = 0
        for request in pending:
            try:
                await self.webui.resolve_tool_call(chat_id, message_id, request.call_id, "approve")
                approved += 1
            except WebUIError as exc:
                if exc.status != 409:
                    log_event(
                        log,
                        logging.WARNING,
                        "approval.batch_failed",
                        f"批量批准失败: {exc.detail}",
                        tool=request.call_id,
                        outcome="failed",
                    )
        log_event(
            log,
            logging.INFO,
            "approval.batch",
            f"批量批准 {approved}/{len(pending)} 个请求",
            outcome="ok" if approved == len(pending) else "partial",
        )
        return _toast("success", f"已批准 {approved} 个请求")

    async def _handle_answer_action(
        self, chat_id: str, message_id: str, call_id: str, question_index: int, option_index: int
    ) -> dict[str, Any]:
        runner = self._find_runner(chat_id, message_id)
        request, question = await self._find_question(chat_id, message_id, call_id, question_index)
        if question is None:
            return _toast("error", "问题已失效，请刷新卡片")
        if option_index < 0 or option_index >= len(question.options):
            return _toast("error", "选项无效")
        answer = {"label": question.options[option_index].label}
        if runner is None:
            return _toast("error", "该轮次已结束，请重新发起任务")
        complete = await runner.apply_answer(request, question.question_id, answer)
        if not complete:
            return _toast(
                "info",
                f"已记录：{question.header}。还有问题未回答。",
            )
        answers = runner.answers_for(request.call_id)
        await self.webui.resolve_tool_call(
            chat_id, message_id, request.call_id, "answer", answers=answers
        )
        return _toast("success", "已提交回答")

    async def _answer_question(
        self,
        runner: TurnRunner,
        request: ToolRequest,
        question_id: str,
        answer: dict[str, Any],
        *,
        reply: FeishuMessage | None = None,
    ) -> None:
        complete = await runner.apply_answer(request, question_id, answer)
        if not complete:
            if reply:
                await self._reply(reply, "已记录，还有问题未回答。")
            return
        answers = runner.answers_for(request.call_id)
        try:
            await self.webui.resolve_tool_call(
                runner.context.chat_id,
                runner.context.assistant_id,
                request.call_id,
                "answer",
                answers=answers,
            )
        except WebUIError as exc:
            if reply:
                await self._reply(reply, f"提交回答失败：{exc.detail}")
            return
        if reply:
            await self._reply(reply, "已提交回答，Agent 继续执行。")

    async def _find_question(
        self, chat_id: str, message_id: str, call_id: str, question_index: int
    ) -> tuple[ToolRequest, Any]:
        payload = await self.webui.get_chat(chat_id)
        message = view.extract_assistant_message(payload, message_id)
        if not message:
            raise WebUIError(404, "消息不存在")
        request = next(
            (
                item
                for item in view.pending_tool_requests(message.get("output") or [])
                if item.call_id == call_id
            ),
            None,
        )
        if request is None or not request.is_question:
            raise WebUIError(404, "问题已处理")
        questions = request.questions
        if question_index < 0 or question_index >= len(questions):
            return request, None
        return request, questions[question_index]

    def _find_runner(self, chat_id: str, message_id: str) -> TurnRunner | None:
        for runner in self._runs.values():
            if runner.context.chat_id == chat_id and runner.context.assistant_id == message_id:
                return runner
        return None

    # -- recovery ----------------------------------------------------------

    async def recover(self) -> None:
        runs = await self.store.list_runs()
        if not runs:
            return
        log_event(
            log,
            logging.INFO,
            "bridge.recover",
            f"恢复 {len(runs)} 个未完成的飞书轮次",
            outcome="recovered",
        )
        for record in runs:
            session = await self.store.get_session(record.session_key)
            workdir = (session.workdir if session else "") or self.settings.workdir
            model_id = (session.model_id if session else "") or self.settings.agent_model
            context = RunContext(
                session_key=record.session_key,
                feishu_chat_id=record.feishu_chat_id,
                reply_to_message_id=record.reply_to_message_id,
                in_thread=record.card_in_thread,
                chat_id=record.chat_id,
                assistant_id=record.assistant_message_id,
                card_message_id=record.card_message_id,
                workdir=workdir,
                model_id=model_id,
            )
            runner = TurnRunner(
                settings=self.settings,
                feishu=self.feishu,
                webui=self.webui,
                store=self.store,
                context=context,
                on_finished=self._on_finished,
            )
            self._runs[record.session_key] = runner
            self._active.add(record.session_key)
            self._tasks[record.session_key] = asyncio.create_task(self._run_runner(runner))

    def active_count(self) -> int:
        return len(self._runs)

    async def shutdown(self) -> None:
        for task in list(self._tasks.values()):
            task.cancel()
        await asyncio.gather(*self._tasks.values(), return_exceptions=True)
        self._tasks.clear()

    # -- helpers -----------------------------------------------------------

    def _sender_allowed(self, open_id: str) -> bool:
        if not open_id:
            return False
        allowed = self.settings.feishu_allowed_open_ids
        if not allowed:
            return False
        return open_id in allowed

    async def _status_text(self, session_key: str) -> str:
        session = await self.store.get_session(session_key)
        runner = self._runs.get(session_key)
        if not session and not runner:
            return "当前还没有会话。直接发一条消息即可开始。"
        provider = normalize_provider(
            (session.provider if session else "") or self.settings.agent_provider
        )
        lines = [f"Agent：{provider_label(provider)}（{provider}）"]
        if runner:
            lines.append("状态：执行中")
            lines.append(f"Open WebUI 会话：{runner.context.chat_id}")
            lines.append(f"模型：{runner.context.model_id}")
        elif session and session.chat_id:
            lines.append("状态：空闲")
            lines.append(f"Open WebUI 会话：{session.chat_id}")
            lines.append(f"模型：{session.model_id or '未知'}")
        else:
            lines.append("状态：等待下一条消息时新建会话")
        workdir = (session.workdir if session else "") or self.settings.workdir or "（默认）"
        lines.append(f"工作目录：{workdir}")
        lines.append(f"审批模式：{self.settings.tool_approval_mode}")
        return "\n".join(lines)

    async def _send_card(self, message: FeishuMessage, card: dict[str, Any]) -> str | None:
        if message.in_thread:
            return await self.feishu.reply_card(message.message_id, card, in_thread=True)
        return await self.feishu.send_card(message.chat_id, card)

    async def _reply(self, message: FeishuMessage, text: str) -> None:
        await self._reply_message(
            message.message_id, message.chat_id, text, in_thread=message.in_thread
        )

    async def _reply_message(
        self, message_id: str, chat_id: str, text: str, *, in_thread: bool
    ) -> None:
        if in_thread:
            ok = await self.feishu.reply_text(message_id, text, in_thread=True)
        else:
            ok = await self.feishu.reply_text(message_id, text)
        if not ok:
            await self.feishu.send_text(chat_id, text)

    async def _fail_start(
        self, message: FeishuMessage, card_message_id: str | None, text: str
    ) -> None:
        log_event(
            log,
            logging.WARNING,
            "turn.start_failed",
            f"启动任务失败: {text}",
            session=message.session_key,
            chat=message.chat_id,
            outcome="failed",
        )
        card = render_notice_card("启动失败", text, color="red")
        if card_message_id and await self.feishu.update_card(card_message_id, card):
            return
        if card_message_id:
            await self.feishu.send_text(message.chat_id, f"启动失败：{text}")
        else:
            await self._reply(message, f"启动失败：{text}")

    async def _patch_error(self, card_message_id: str | None, text: str) -> None:
        if card_message_id:
            await self.feishu.update_card(
                card_message_id, render_notice_card("执行失败", text, color="red")
            )


def _run_record(runner: TurnRunner) -> RunRecord:
    import time

    context = runner.context
    return RunRecord(
        session_key=context.session_key,
        chat_id=context.chat_id,
        assistant_message_id=context.assistant_id,
        feishu_chat_id=context.feishu_chat_id,
        reply_to_message_id=context.reply_to_message_id,
        card_message_id=context.card_message_id,
        card_in_thread=context.in_thread,
        created_at=int(time.time()),
    )


def _session_key(chat_id: str, thread_id: str | None) -> str:
    return f"{chat_id}:{thread_id}" if thread_id else chat_id


def _parse_command(text: str) -> tuple[str | None, str]:
    if not text.startswith("/"):
        return None, text
    name, _, argument = text.partition(" ")
    return name.lower(), argument.strip()


def _message_text(message_type: str, content: str) -> str | None:
    try:
        data = json.loads(content or "{}")
    except ValueError:
        return None
    if not isinstance(data, dict):
        return None
    if message_type == "text":
        return str(data.get("text") or "")
    if message_type == "post":
        parts: list[str] = []
        title = str(data.get("title") or "").strip()
        if title:
            parts.append(title)
        for line in data.get("content") or []:
            if not isinstance(line, list):
                continue
            pieces = [
                str(block.get("text") or "")
                for block in line
                if isinstance(block, dict) and block.get("tag") in {"text", "a"}
            ]
            if pieces:
                parts.append("".join(pieces))
        return "\n".join(parts)
    return None


def _webui_hint(exc: WebUIError) -> str:
    if exc.status == 401:
        return "Open WebUI 鉴权失败。请重新执行 make bootstrap，然后 make restart。"
    if exc.status == 400:
        return f"Open WebUI 拒绝了请求：{exc.detail}"
    if exc.status in (502, 503):
        return "Open Terminal 暂不可用，请检查 open-terminal 容器。"
    return f"Open WebUI 请求失败：{exc.detail}"


def _toast(kind: str, content: str) -> dict[str, Any]:
    return {"toast": {"type": kind, "content": content[:200]}}
