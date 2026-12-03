# Open Terminal slim 镜像（本地构建兜底）

当 `ghcr.io` 或国内 ghcr 镜像源的 blob 一直卡在 `Waiting`、镜像拉不下来时，用这里的文件在本地构建同版本镜像。

- 上游：`open-webui/open-terminal` v0.18.9（MIT），许可证见同目录 `LICENSE`
- `entrypoint-slim.sh`：来自上游 v0.18.9，未修改
- `requirements.txt`：由构建后的镜像 `pip freeze` 生成，`open-terminal` 固定为 `0.18.9`

## 用法

```bash
make terminal-image   # 构建并 tag 成 .env 里的 OPEN_TERMINAL_IMAGE
make up
```

`make terminal-image` 会读取 `.env` 的 `OPEN_TERMINAL_IMAGE` 作为镜像 tag；没有 `.env` 时使用
`ghcr.nju.edu.cn/open-webui/open-terminal:0.18.9-slim`。

## 源

默认使用清华 PyPI 和阿里云 Debian 源。海外或其它网络可以覆盖：

```bash
docker build \
  --build-arg PIP_INDEX_URL=https://pypi.org/simple \
  --build-arg APT_MIRROR=deb.debian.org \
  -t open-terminal:0.18.9-slim \
  -f scripts/open-terminal-slim/Dockerfile \
  scripts/open-terminal-slim
```

这是本地兜底镜像，不是官方发布产物；不要把它推到公共 registry。
