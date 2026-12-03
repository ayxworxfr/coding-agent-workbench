FROM python:3.12.16-slim

# 默认走国内源；海外构建可覆盖：
#   docker build --build-arg PIP_INDEX_URL=https://pypi.org/simple \
#                --build-arg APT_MIRROR=deb.debian.org ...
ARG PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple
ARG APT_MIRROR=mirrors.aliyun.com

ENV PIP_INDEX_URL=$PIP_INDEX_URL \
    PYTHONUNBUFFERED=1

RUN set -eux; \
    if [ -f /etc/apt/sources.list.d/debian.sources ]; then \
      sed -i "s|http://deb.debian.org|https://${APT_MIRROR}|g; s|http://security.debian.org|https://${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources; \
    fi; \
    if [ -f /etc/apt/sources.list ]; then \
      sed -i "s|http://deb.debian.org|https://${APT_MIRROR}|g; s|http://security.debian.org|https://${APT_MIRROR}|g" /etc/apt/sources.list; \
    fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      tini \
      gosu \
      curl \
      git \
      jq \
      less \
      procps \
      iptables \
      ipset \
      dnsmasq \
      libcap2-bin \
      ca-certificates; \
    rm -rf /var/lib/apt/lists/*

COPY requirements.txt /tmp/requirements.txt
RUN set -eux; \
    pip install --no-cache-dir -r /tmp/requirements.txt; \
    rm -f /tmp/requirements.txt; \
    pip uninstall -y pip setuptools 2>/dev/null || true; \
    find /usr/local/lib/python3.12 -type d -name __pycache__ -exec rm -rf {} + 2>/dev/null || true; \
    find /usr/local/lib/python3.12 -type f \( -name '*.pyc' -o -name '*.pyo' \) -delete 2>/dev/null || true

RUN useradd -m -s /bin/bash -u 1000 user

WORKDIR /app
COPY entrypoint-slim.sh /app/entrypoint-slim.sh
RUN chmod +x /app/entrypoint-slim.sh

ENV SHELL=/bin/bash \
    OPEN_TERMINAL_BROWSER_NO_SANDBOX=true

EXPOSE 8000
ENTRYPOINT ["/usr/bin/tini", "--", "/app/entrypoint-slim.sh"]
CMD ["run"]
