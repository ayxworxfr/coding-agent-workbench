#!/usr/bin/env python3
"""Initialize Open WebUI for the workbench.

Creates the first admin (if needed), signs in, ensures an API key, writes it
back to .env, and verifies that the bridge can see the Terminal and its Agent
models. Runs with the standard library only.

Usage:
    python3 scripts/bootstrap.py
    python3 scripts/bootstrap.py --check-only
"""

from __future__ import annotations

import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ENV = ROOT / ".env"
LINE_RE = re.compile(r"^(?P<key>[A-Z0-9_]+)=(?P<value>.*)$")


def load_env(path: Path) -> dict[str, str]:
    if not path.exists():
        raise SystemExit("缺少 .env，请先执行 make init")
    values: dict[str, str] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        match = LINE_RE.match(line.strip())
        if match:
            values[match.group("key")] = match.group("value").strip()
    return values


def save_env_key(key: str, value: str) -> None:
    lines = ENV.read_text(encoding="utf-8").splitlines(keepends=True)
    out, replaced = [], False
    for line in lines:
        match = LINE_RE.match(line.rstrip("\n"))
        if match and match.group("key") == key:
            out.append(f"{key}={value}\n")
            replaced = True
        else:
            out.append(line)
    if not replaced:
        out.append(f"{key}={value}\n")
    ENV.write_text("".join(out), encoding="utf-8")
    os.chmod(ENV, 0o600)


class HttpError(RuntimeError):
    def __init__(self, status: int, body: str):
        self.status = status
        self.body = body
        super().__init__(f"HTTP {status}: {body[:500]}")


def request_json(
    method: str,
    url: str,
    *,
    token: str | None = None,
    payload: dict | None = None,
    timeout: float = 30,
) -> dict:
    data = json.dumps(payload).encode() if payload is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", f"Bearer {token}")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", "replace")
            return json.loads(raw) if raw else {}
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace")
        raise HttpError(exc.code, body) from exc
    except urllib.error.URLError as exc:
        raise ConnectionError(str(exc.reason)) from exc


def wait_for_webui(base: str, timeout: int = 180) -> None:
    deadline = time.time() + timeout
    print(f"等待 Open WebUI 就绪: {base}")
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(f"{base}/health", timeout=5) as resp:
                if resp.status == 200:
                    print("  Open WebUI 已就绪")
                    return
        except Exception:
            pass
        time.sleep(2)
    raise SystemExit(f"Open WebUI 在 {timeout}s 内没有就绪，请检查 docker compose logs open-webui")


def signup_or_signin(base: str, env: dict[str, str]) -> str:
    email = env.get("OPENWEBUI_ADMIN_EMAIL") or "admin@example.com"
    password = env.get("OPENWEBUI_ADMIN_PASSWORD") or ""
    name = env.get("OPENWEBUI_ADMIN_NAME") or "Admin"
    if not password:
        raise SystemExit("OPENWEBUI_ADMIN_PASSWORD 为空，请执行 make init 生成")

    try:
        result = request_json(
            "POST",
            f"{base}/api/v1/auths/signup",
            payload={"name": name, "email": email, "password": password},
        )
        print(f"  已创建管理员: {email}")
        return result["token"]
    except HttpError as exc:
        # 400: email already taken / weak password; 403: signup disabled with users present.
        if exc.status not in (400, 403):
            raise
        print(f"  管理员已存在，改用登录: {email}")

    try:
        result = request_json(
            "POST",
            f"{base}/api/v1/auths/signin",
            payload={"email": email, "password": password},
        )
        return result["token"]
    except HttpError as exc:
        raise SystemExit(
            f"登录失败（HTTP {exc.status}）。请确认 .env 中 OPENWEBUI_ADMIN_EMAIL / "
            f"OPENWEBUI_ADMIN_PASSWORD 与浏览器里注册的账号一致。\n{exc.body[:300]}"
        ) from exc


def resolve_api_key(base: str, env: dict[str, str]) -> tuple[str, bool]:
    """Return (api_key, created). Falls back to a fresh login if the key is stale."""
    current = (env.get("OPENWEBUI_API_KEY") or "").strip()
    if current:
        try:
            request_json("GET", f"{base}/api/v1/machines/", token=current, timeout=10)
            return current, False
        except HttpError as exc:
            if exc.status != 401:
                raise
            print("  现有 OPENWEBUI_API_KEY 已失效，重新生成")
        except ConnectionError:
            raise

    token = signup_or_signin(base, env)
    try:
        result = request_json("GET", f"{base}/api/v1/auths/api_key", token=token)
        key = (result.get("api_key") or "").strip()
        if key:
            return key, False
    except HttpError:
        pass

    result = request_json("POST", f"{base}/api/v1/auths/api_key", token=token)
    key = (result.get("api_key") or "").strip()
    if not key:
        raise SystemExit("Open WebUI 没有返回 API Key，请确认 ENABLE_API_KEYS=true")
    return key, True


def pick_machine(base: str, key: str, env: dict[str, str]) -> dict:
    machines = request_json("GET", f"{base}/api/v1/machines/", token=key)
    if not isinstance(machines, list) or not machines:
        raise SystemExit(
            "Open WebUI 里没有可用的 Terminal。请确认 compose 的 MACHINE_CONNECTIONS 已生效，"
            "并查看 docker compose logs open-webui。"
        )
    wanted = (env.get("OPENWEBUI_MACHINE_ID") or "").strip()
    if wanted:
        for machine in machines:
            if machine.get("id") == wanted:
                return machine
        print(f"  未找到配置的 machine_id={wanted}，可用: {[m.get('id') for m in machines]}")
    return machines[0]


def discover_models(
    base: str, key: str, machine_id: str, env: dict[str, str]
) -> tuple[list[dict], list[dict]]:
    params = {"machine_id": machine_id}
    workdir = (env.get("OPENWEBUI_WORKDIR") or "").strip()
    if workdir:
        params["cwd"] = workdir
    url = f"{base}/api/v1/models?{urllib.parse.urlencode(params)}"
    models = request_json("GET", url, token=key, timeout=60).get("data") or []
    agents = [model for model in models if model.get("agent")]
    direct = [
        model
        for model in models
        if not model.get("agent")
        and not (
            isinstance(model.get("pipeline"), dict)
            and model["pipeline"].get("type") == "filter"
        )
        and not any(
            marker in str(model.get("id") or "").lower()
            for marker in ("embedding", "rerank", "whisper", "tts")
        )
    ]
    return agents, direct


def main() -> int:
    check_only = "--check-only" in sys.argv
    env = load_env(ENV)
    base = (env.get("OPENWEBUI_BASE_URL") or "http://127.0.0.1:3000").rstrip("/")
    # The compose file points the bridge at the internal name; the host script
    # must always use the published localhost port.
    if base.endswith(":8080") or "open-webui:" in base:
        base = "http://127.0.0.1:3000"

    wait_for_webui(base)
    key, created = resolve_api_key(base, env)

    if not check_only and (created or key != (env.get("OPENWEBUI_API_KEY") or "").strip()):
        save_env_key("OPENWEBUI_API_KEY", key)
        print("  API Key 已写入 .env")

    try:
        machine = pick_machine(base, key, env)
    except HttpError as exc:
        raise SystemExit(f"读取 Terminal 列表失败（HTTP {exc.status}）: {exc.body[:300]}") from exc

    machine_id = machine.get("id") or ""
    print(f"  Terminal: {machine.get('name') or machine_id} ({machine_id})")
    if machine_id and machine_id != (env.get("OPENWEBUI_MACHINE_ID") or "").strip():
        if not check_only:
            save_env_key("OPENWEBUI_MACHINE_ID", machine_id)

    try:
        agents, direct = discover_models(base, key, machine_id, env)
    except HttpError as exc:
        print(f"  发现模型失败（HTTP {exc.status}）: {exc.body[:300]}")
        agents, direct = [], []

    if agents:
        print("  可用 Agent 模型（Claude Code / Codex）:")
        for model in agents:
            print(f"    - {model.get('name')}  ->  {model.get('id')}")
    else:
        print(
            "  暂未发现 Agent 模型。常见原因：\n"
            "    1. Claude Code 未认证（检查 DEEPSEEK_API_KEY / ANTHROPIC_BASE_URL）\n"
            "    2. Codex 未登录（docker compose exec -it open-terminal codex login --device-auth）\n"
            "    3. 工作目录不存在（OPENWEBUI_WORKDIR）\n"
            "    4. open-terminal 还在启动，稍后执行 make bootstrap 重试"
        )

    if direct:
        print("  可用直连模型（direct 模式，不依赖 CLI）:")
        for model in direct[:10]:
            print(f"    - {model.get('name')}  ->  {model.get('id')}")
        print("    飞书里发送 /agent direct 即可使用。")
    else:
        print(
            "  没有直连模型。若 Claude Code / Codex 都不可用，可在 .env 配置 "
            "OPENWEBUI_OPENAI_API_KEY / OPENWEBUI_OPENAI_BASE_URL 后重启。"
        )

    if check_only:
        print("\n检查完成。")
    else:
        print("\n初始化完成。飞书桥将在下一次重启时读取新的 API Key：make restart")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
