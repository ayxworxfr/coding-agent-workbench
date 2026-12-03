SHELL := /bin/bash
COMPOSE ?= docker compose
PYTHON ?= python3

# 本地构建兜底镜像的 tag：优先读 .env 的 OPEN_TERMINAL_IMAGE。
OPEN_TERMINAL_IMAGE_LOCAL := $(shell sed -n 's/^OPEN_TERMINAL_IMAGE=//p' .env 2>/dev/null | tail -n 1 | tr -d '\r')
OPEN_TERMINAL_IMAGE_LOCAL := $(if $(strip $(OPEN_TERMINAL_IMAGE_LOCAL)),$(strip $(OPEN_TERMINAL_IMAGE_LOCAL)),ghcr.nju.edu.cn/open-webui/open-terminal:0.18.9-slim)

# Docker Compose gives the shell environment priority over .env. Claude Code
# users often export ANTHROPIC_* variables, which would silently change the
# container's model gateway. Treat .env as the single source of truth.
COMPOSE_ENV := env -u DEEPSEEK_API_KEY -u ANTHROPIC_BASE_URL -u ANTHROPIC_MODEL \
	-u ANTHROPIC_AUTH_TOKEN -u ANTHROPIC_API_KEY -u OPENAI_API_KEY \
	-u OPEN_TERMINAL_API_KEY -u OPENWEBUI_API_KEY -u FEISHU_APP_ID \
	-u FEISHU_APP_SECRET -u OPENWEBUI_WORKDIR -u OPENWEBUI_AGENT_MODEL \
	-u OPENWEBUI_AGENT_PROVIDER -u OPENWEBUI_DIRECT_MODEL \
	-u OPENWEBUI_OPENAI_API_KEY -u OPENWEBUI_OPENAI_BASE_URL -u WORKSPACE_PATH \
	-u OPEN_WEBUI_IMAGE -u OPEN_TERMINAL_IMAGE
COMPOSE_UP := $(COMPOSE_ENV) $(COMPOSE)

.PHONY: help init up down restart logs ps bootstrap doctor test lint fmt speedtest terminal-image

help:
	@echo "coding-agent-workbench"
	@echo ""
	@echo "  make init       创建 .env 并生成随机密钥（不会覆盖已有值）"
	@echo "  make up         构建并启动全部服务，随后自动初始化 Open WebUI"
	@echo "  make down       停止服务（保留数据卷）"
	@echo "  make restart    重启飞书桥（改了 .env 后常用）"
	@echo "  make logs       跟踪全部日志"
	@echo "  make ps         查看状态"
	@echo "  make bootstrap  只重新执行 Open WebUI 管理员/API Key/模型检查"
	@echo "  make doctor     检查 .env、容器、Agent 模型是否就绪"
	@echo "  make test       运行飞书桥单元测试"
	@echo "  make lint       运行 ruff 检查"
	@echo "  make speedtest  测试 HTTP / 镜像仓库下载速度"
	@echo "  make terminal-image  本地构建 Open Terminal slim（ghcr 拉不动时）"
	@echo ""
	@echo "首次使用：make init && \$$EDITOR .env && make up"

init:
	@$(PYTHON) scripts/init_env.py

terminal-image:
	docker build -t "$(OPEN_TERMINAL_IMAGE_LOCAL)" \
		-f scripts/open-terminal-slim/Dockerfile \
		scripts/open-terminal-slim

up: init
	@mkdir -p workspace
	$(COMPOSE_UP) up -d --build
	@$(PYTHON) scripts/bootstrap.py
	-$(COMPOSE_UP) up -d feishu-bridge
	@echo ""
	@echo "Open WebUI: http://127.0.0.1:3000"
	@echo "本地直接打开；服务器请先建立 SSH 隧道："
	@echo "  ssh -L 3000:127.0.0.1:3000 用户@服务器IP"

down:
	$(COMPOSE_UP) down

restart:
	$(COMPOSE_UP) up -d --force-recreate feishu-bridge

logs:
	$(COMPOSE_UP) logs -f --tail=200

ps:
	$(COMPOSE_UP) ps

bootstrap:
	@$(PYTHON) scripts/bootstrap.py

doctor:
	@$(PYTHON) scripts/bootstrap.py --check-only

test:
	cd feishu-bridge && uv run --extra dev pytest -q

lint:
	cd feishu-bridge && uv run --extra dev ruff check .

fmt:
	cd feishu-bridge && uv run --extra dev ruff format .

# 例：make speedtest ARGS="--no-proxy" / make speedtest ARGS="--bytes 10MB"
speedtest:
	@$(PYTHON) scripts/speedtest.py all $(ARGS)
