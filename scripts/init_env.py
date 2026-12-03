#!/usr/bin/env python3
"""Create .env from .env.example and fill in generated secrets.

The script is intentionally dependency-free so it runs on a fresh server before
any Python packages are installed. Existing values are never overwritten.
"""

from __future__ import annotations

import os
import re
import secrets
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ENV = ROOT / ".env"
EXAMPLE = ROOT / ".env.example"

GENERATED = {
    "WEBUI_SECRET_KEY": lambda: secrets.token_hex(32),
    "OPEN_TERMINAL_API_KEY": lambda: secrets.token_hex(32),
    "OPENWEBUI_ADMIN_PASSWORD": lambda: secrets.token_urlsafe(18),
}

# Values a usable deployment needs. Web-only runs can ignore the Feishu ones.
REQUIRED = {
    "DEEPSEEK_API_KEY": "Claude Code 使用的模型网关密钥",
    "FEISHU_APP_ID": "飞书应用 App ID（不用飞书入口可留空）",
    "FEISHU_APP_SECRET": "飞书应用 App Secret（不用飞书入口可留空）",
}

LINE_RE = re.compile(r"^(?P<key>[A-Z0-9_]+)=(?P<value>.*)$")


def parse(lines: list[str]) -> dict[str, str]:
    values: dict[str, str] = {}
    for line in lines:
        match = LINE_RE.match(line.rstrip("\n"))
        if match:
            values[match.group("key")] = match.group("value")
    return values


def replace_value(lines: list[str], key: str, value: str) -> list[str]:
    out = []
    replaced = False
    for line in lines:
        match = LINE_RE.match(line.rstrip("\n"))
        if match and match.group("key") == key:
            out.append(f"{key}={value}\n")
            replaced = True
        else:
            out.append(line)
    if not replaced:
        out.append(f"{key}={value}\n")
    return out


def ensure_workspace() -> Path | None:
    values = parse(ENV.read_text(encoding="utf-8").splitlines(keepends=True))
    raw = (values.get("WORKSPACE_PATH") or "./workspace").strip()
    if not raw:
        return None
    path = Path(raw).expanduser()
    if not path.is_absolute():
        path = ROOT / path
    path.mkdir(parents=True, exist_ok=True)
    return path


def main() -> int:
    if not ENV.exists():
        if not EXAMPLE.exists():
            print("缺少 .env.example", file=sys.stderr)
            return 1
        ENV.write_text(EXAMPLE.read_text(encoding="utf-8"), encoding="utf-8")
        print("已从 .env.example 创建 .env")

    lines = ENV.read_text(encoding="utf-8").splitlines(keepends=True)
    values = parse(lines)
    generated: list[tuple[str, str]] = []

    for key, factory in GENERATED.items():
        if not (values.get(key) or "").strip():
            value = factory()
            lines = replace_value(lines, key, value)
            generated.append((key, value))

    os.chmod(ENV, 0o600)
    ENV.write_text("".join(lines), encoding="utf-8")

    workspace = ensure_workspace()
    if workspace:
        print(f"工作目录: {workspace}")

    if generated:
        print("已生成并写入 .env：")
        for key, value in generated:
            if key == "OPENWEBUI_ADMIN_PASSWORD":
                print(f"  {key}={value}    <-- 登录 Open WebUI 的管理员密码")
            else:
                print(f"  {key}=<已生成>")

    missing = [
        f"  {key}  ({hint})"
        for key, hint in REQUIRED.items()
        if not (parse(ENV.read_text(encoding='utf-8').splitlines(keepends=True)).get(key) or "").strip()
    ]
    if missing:
        print("\n还需要填写：")
        print("\n".join(missing))
        print("编辑 .env 后执行 make up。不填飞书配置时 Web 工作台仍可单独使用。")

    print("\n.env 权限已设为 600。")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
