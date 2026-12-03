"""Feishu bridge entry point."""

from __future__ import annotations

import asyncio
import logging
import os
import threading
from concurrent.futures import TimeoutError as FutureTimeout
from typing import Any

import lark_oapi as lark
from lark_oapi.event.callback.model.p2_card_action_trigger import (
    P2CardActionTriggerResponse,
)

from bridge.service import BridgeService
from bridge.store import BridgeStore
from config import Settings
from feishu.client import FeishuClient
from health import HealthState, start_http_server
from logging_setup import configure_logging, log_event
from openwebui.catalog import AgentCatalog
from openwebui.client import OpenWebUIClient

log = logging.getLogger(__name__)


def main() -> int:
    log_file = configure_logging(os.getenv("LOG_LEVEL", "INFO"))
    try:
        settings = Settings.from_env()
    except ValueError as exc:
        log_event(
            log,
            logging.ERROR,
            "config.invalid",
            str(exc),
            outcome="failed",
            exc_info=True,
        )
        return 2

    log_event(
        log,
        logging.INFO,
        "bridge.start",
        (
            f"启动 feishu-bridge openwebui={settings.openwebui_base_url} "
            f"machine={settings.machine_id or '(auto)'} "
            f"model={settings.agent_model or '(auto)'} "
            f"workdir={settings.workdir or '(default)'} "
            f"approval={settings.tool_approval_mode} log_file={log_file or '-'}"
        ),
        outcome="starting",
    )
    try:
        asyncio.run(_run(settings))
    except KeyboardInterrupt:
        return 0
    return 0


async def _run(settings: Settings) -> None:
    health = HealthState()
    start_http_server(settings.http_port, health)
    health.update(port=settings.http_port)

    if not settings.openwebui_ready:
        health.update(status="disabled", reason="OPENWEBUI_API_KEY missing")
        log_event(
            log,
            logging.WARNING,
            "bridge.disabled",
            "OPENWEBUI_API_KEY 为空，飞书桥暂不启动。执行 make bootstrap 后重启容器。",
            outcome="disabled",
        )
        await _wait_forever()
        return

    if not settings.feishu_enabled:
        health.update(status="disabled", feishu="disabled", reason="Feishu credentials missing")
        log_event(
            log,
            logging.WARNING,
            "bridge.disabled",
            "FEISHU_APP_ID / FEISHU_APP_SECRET 未配置，飞书入口未启动；"
            "Web 工作台不受影响。填写 .env 后 make restart。",
            outcome="disabled",
        )
        await _wait_forever()
        return

    store = BridgeStore(settings.db_path)
    webui = OpenWebUIClient(
        settings.openwebui_base_url,
        settings.openwebui_api_key,
        timeout=settings.openwebui_timeout,
    )
    catalog = AgentCatalog(webui, settings)
    feishu = FeishuClient(settings.feishu_app_id, settings.feishu_app_secret)
    service = BridgeService(
        settings=settings,
        feishu=feishu,
        webui=webui,
        catalog=catalog,
        store=store,
    )

    loop = asyncio.get_running_loop()
    await service.recover()
    _start_lark(settings, service, loop, health)
    health.update(status="ok", feishu="started")
    health_task = asyncio.create_task(_health_loop(service, webui, health))

    log_event(
        log,
        logging.INFO,
        "bridge.ready",
        f"飞书桥已启动。健康检查: http://127.0.0.1:{settings.http_port}/healthz",
        outcome="ok",
    )
    try:
        await _wait_forever()
    finally:
        health_task.cancel()
        await service.shutdown()
        await webui.aclose()
        store.close()


def _start_lark(
    settings: Settings,
    service: BridgeService,
    loop: asyncio.AbstractEventLoop,
    health: HealthState,
) -> None:
    def on_message(data: Any) -> None:
        try:
            asyncio.run_coroutine_threadsafe(service.handle_message_event(data), loop)
        except RuntimeError:
            log_event(
                log,
                logging.WARNING,
                "bridge.stopped",
                "事件循环已关闭，忽略消息",
                outcome="ignored",
            )

    def on_card_action(data: Any) -> P2CardActionTriggerResponse:
        future = asyncio.run_coroutine_threadsafe(service.handle_card_action(data), loop)
        try:
            result = future.result(timeout=2.5)
        except FutureTimeout:
            return _card_response("info", "处理中，请稍候…")
        except Exception:
            log_event(
                log,
                logging.ERROR,
                "feishu.card_callback_failed",
                "处理卡片回调失败",
                outcome="error",
                exc_info=True,
            )
            return _card_response("error", "操作失败，请查看桥日志")
        return P2CardActionTriggerResponse(result)

    dispatcher = (
        lark.EventDispatcherHandler.builder("", "")
        .register_p2_im_message_receive_v1(on_message)
        .register_p2_card_action_trigger(on_card_action)
        .build()
    )

    def run() -> None:
        try:
            ws = lark.ws.Client(
                app_id=settings.feishu_app_id,
                app_secret=settings.feishu_app_secret,
                event_handler=dispatcher,
                log_level=lark.LogLevel.WARNING,
                auto_reconnect=True,
            )
            log_event(
                log,
                logging.INFO,
                "feishu.connecting",
                "建立飞书长连接…",
                outcome="connecting",
            )
            ws.start()
        except Exception:
            health.update(feishu="failed")
            log_event(
                log,
                logging.ERROR,
                "feishu.connect_failed",
                "飞书长连接失败",
                outcome="failed",
                exc_info=True,
            )

    threading.Thread(target=run, name="feishu-ws", daemon=True).start()


async def _health_loop(service: BridgeService, webui: OpenWebUIClient, health: HealthState) -> None:
    while True:
        try:
            ok = await webui.health()
            health.update(
                status="ok",
                openwebui="ok" if ok else "down",
                runs=service.active_count(),
            )
        except Exception:
            log.debug("健康检查失败", exc_info=True)
        await asyncio.sleep(60)


async def _wait_forever() -> None:
    await asyncio.Event().wait()


def _card_response(kind: str, content: str) -> P2CardActionTriggerResponse:
    return P2CardActionTriggerResponse({"toast": {"type": kind, "content": content}})


if __name__ == "__main__":
    raise SystemExit(main())
