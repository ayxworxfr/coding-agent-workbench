#!/usr/bin/env python3
"""Measure HTTP and OCI registry download throughput.

The script is intentionally dependency-free and works on macOS and Linux. It
can test any HTTP(S) URL, or resolve a Docker/OCI image manifest and download
the first bytes of its largest layer through the registry API (the same path
``docker pull`` uses, without requiring a running Docker daemon).

Proxy environment variables (HTTP_PROXY / HTTPS_PROXY / NO_PROXY) are honored.
Use ``--no-proxy`` to bypass them.

Examples:
    python3 scripts/speedtest.py all
    python3 scripts/speedtest.py http --url https://speed.cloudflare.com/__down?bytes=50000000
    python3 scripts/speedtest.py http --url https://example.com/file.bin --duration 20 --bytes 50MB
    python3 scripts/speedtest.py registry --image ghcr.io/open-webui/open-terminal:0.18.9-agents
    python3 scripts/speedtest.py registry --image ubuntu:24.04 --platform linux/amd64 --json
"""

from __future__ import annotations

import argparse
import json
import os
import platform
import re
import socket
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable
from dataclasses import asdict, dataclass, field
from typing import Any, cast

USER_AGENT = "coding-agent-workbench-speedtest/1.0"
CHUNK_SIZE = 64 * 1024
DEFAULT_HTTP_URLS = (
    "https://mirrors.aliyun.com/ubuntu/ls-lR.gz",
    "https://speed.cloudflare.com/__down?bytes=100000000",
)
DEFAULT_IMAGE = "ghcr.io/open-webui/open-terminal:0.18.9-agents"
DEFAULT_REGISTRY_BYTES = 20 * 1024 * 1024
MANIFEST_TYPES = (
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
)
SIZE_RE = re.compile(r"^\s*(\d+(?:\.\d+)?)\s*([kmgt]?)(?:i?b)?\s*$", re.IGNORECASE)
SIZE_MULTIPLIERS = {"": 1, "k": 1024, "m": 1024**2, "g": 1024**3, "t": 1024**4}
CHALLENGE_PARAM_RE = re.compile(r'([A-Za-z_][A-Za-z0-9_]*)=(?:"([^"]*)"|([^,\s]+))')


@dataclass
class Result:
    kind: str
    target: str
    ok: bool = False
    error: str = ""
    dns_ms: float | None = None
    ttfb_ms: float | None = None
    bytes: int = 0
    seconds: float = 0.0
    total_seconds: float = 0.0
    mib_per_s: float = 0.0
    mbps: float = 0.0
    detail: dict[str, Any] = field(default_factory=dict)


@dataclass(frozen=True)
class ImageRef:
    registry: str
    repository: str
    reference: str


class Progress:
    """Render a transient progress line only when stderr is a terminal."""

    def __init__(self, enabled: bool) -> None:
        self.enabled = enabled
        self._last = 0.0

    def update(self, total: int, started: float) -> None:
        if not self.enabled:
            return
        now = time.perf_counter()
        if now - self._last < 0.3:
            return
        self._last = now
        elapsed = max(now - started, 1e-6)
        rate = total / elapsed / 1024 / 1024
        sys.stderr.write(f"\r  下载 {human_bytes(total)}  {rate:.2f} MiB/s      ")
        sys.stderr.flush()

    def clear(self) -> None:
        if self.enabled:
            sys.stderr.write("\r" + " " * 60 + "\r")
            sys.stderr.flush()


def human_bytes(size: float) -> str:
    units = ("B", "KiB", "MiB", "GiB", "TiB")
    value = float(size)
    for unit in units:
        if value < 1024 or unit == units[-1]:
            return f"{int(value)} B" if unit == "B" else f"{value:.1f} {unit}"
        value /= 1024
    return f"{value:.1f} TiB"


def parse_size(value: str) -> int:
    match = SIZE_RE.match(value)
    if not match:
        raise argparse.ArgumentTypeError(f"无法解析大小: {value}（示例: 20MB、512KiB）")
    multiplier = SIZE_MULTIPLIERS[match.group(2).lower()]
    return int(float(match.group(1)) * multiplier)


def resolve_ms(host: str, port: int) -> float | None:
    try:
        started = time.perf_counter()
        socket.getaddrinfo(host, port, type=socket.SOCK_STREAM)
        return (time.perf_counter() - started) * 1000
    except OSError:
        return None


def make_ssl_context(insecure: bool) -> ssl.SSLContext:
    cafile = None
    if not os.environ.get("SSL_CERT_FILE"):
        try:
            import certifi
        except ImportError:
            pass
        else:
            cafile = certifi.where()
    try:
        context = ssl.create_default_context(cafile=cafile)
    except (OSError, ssl.SSLError):
        context = ssl.create_default_context()
    if insecure:
        context.check_hostname = False
        context.verify_mode = ssl.CERT_NONE
    return context


def build_opener(
    proxy: str | None, no_proxy: bool, insecure: bool
) -> urllib.request.OpenerDirector:
    handlers: list[urllib.request.BaseHandler] = []
    if no_proxy:
        handlers.append(urllib.request.ProxyHandler({}))
    elif proxy:
        handlers.append(urllib.request.ProxyHandler({"http": proxy, "https": proxy}))
    handlers.append(urllib.request.HTTPSHandler(context=make_ssl_context(insecure)))
    return urllib.request.build_opener(*handlers)


def response_reader(response: Any) -> Callable[[int], bytes]:
    stream = getattr(response, "fp", None)
    for candidate in (
        getattr(stream, "read1", None),
        getattr(response, "read1", None),
        getattr(response, "read", None),
    ):
        if callable(candidate):
            return cast(Callable[[int], bytes], candidate)
    raise RuntimeError("无法读取响应流")


def download(
    opener: urllib.request.OpenerDirector,
    request: urllib.request.Request,
    result: Result,
    *,
    limit: int,
    duration: float,
    timeout: float,
    progress: Progress,
) -> None:
    started = time.perf_counter()
    with opener.open(request, timeout=timeout) as response:
        opened = time.perf_counter()
        result.ttfb_ms = (opened - started) * 1000
        result.detail["status"] = getattr(response, "status", None)
        content_length = response.headers.get("Content-Length")
        if content_length:
            result.detail["content_length"] = int(content_length)

        read = response_reader(response)
        total = 0
        body_started = opened
        while True:
            chunk = read(CHUNK_SIZE)
            if not chunk:
                break
            if limit and total + len(chunk) >= limit:
                total = limit
                progress.update(total, body_started)
                break
            total += len(chunk)
            now = time.perf_counter()
            progress.update(total, body_started)
            if duration > 0 and now - body_started >= duration:
                break

    finished = time.perf_counter()
    result.bytes = total
    result.seconds = max(finished - body_started, 1e-6)
    result.total_seconds = finished - started
    result.mib_per_s = total / result.seconds / 1024 / 1024
    result.mbps = total * 8 / result.seconds / 1e6
    result.ok = True
    if total == 0:
        raise RuntimeError("响应没有数据")


def measure_http(
    opener: urllib.request.OpenerDirector,
    url: str,
    *,
    limit: int,
    duration: float,
    timeout: float,
    progress: Progress,
) -> Result:
    result = Result(kind="http", target=url)
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme not in {"http", "https"} or not parsed.hostname:
        raise ValueError("URL 必须是 http:// 或 https://")
    default_port = 443 if parsed.scheme == "https" else 80
    result.dns_ms = resolve_ms(parsed.hostname, parsed.port or default_port)

    headers = {"User-Agent": USER_AGENT, "Accept-Encoding": "identity"}
    if limit:
        headers["Range"] = f"bytes=0-{limit - 1}"
    request = urllib.request.Request(url, headers=headers)
    download(
        opener,
        request,
        result,
        limit=limit,
        duration=duration,
        timeout=timeout,
        progress=progress,
    )
    return result


def parse_image(value: str) -> ImageRef:
    value = value.strip()
    if not value:
        raise ValueError("镜像名不能为空")
    if "://" in value:
        raise ValueError("镜像名不要带 https://，示例: ghcr.io/open-webui/open-terminal:tag")

    digest = ""
    if "@" in value:
        value, digest = value.split("@", 1)
    name = value
    tag = "latest"
    last_slash = name.rfind("/")
    last_colon = name.rfind(":")
    if last_colon > last_slash:
        name, tag = name[:last_colon], name[last_colon + 1 :]

    parts = name.split("/")
    if len(parts) > 1 and ("." in parts[0] or ":" in parts[0] or parts[0] == "localhost"):
        registry = parts[0]
        repository = "/".join(parts[1:])
    else:
        registry = "registry-1.docker.io"
        repository = name
        if "/" not in repository:
            repository = f"library/{repository}"

    if not repository:
        raise ValueError(f"无法解析镜像仓库: {value}")
    if registry in {"docker.io", "index.docker.io"}:
        registry = "registry-1.docker.io"
    return ImageRef(registry=registry, repository=repository, reference=digest or tag or "latest")


def registry_scheme(registry: str) -> str:
    host = registry
    if registry.startswith("["):
        host = registry.split("]", 1)[0] + "]"
    elif ":" in registry:
        host = registry.rsplit(":", 1)[0]
    return "http" if host in {"localhost", "127.0.0.1", "::1", "[::1]"} else "https"


def registry_host_port(registry: str) -> tuple[str, int]:
    default_port = 443 if registry_scheme(registry) == "https" else 80
    if registry.startswith("["):
        host, _, rest = registry.partition("]")
        host += "]"
        if rest.startswith(":"):
            return host, int(rest[1:])
        return host, default_port
    if ":" in registry:
        host, port_text = registry.rsplit(":", 1)
        if port_text.isdigit():
            return host, int(port_text)
    return registry, default_port


def registry_url(ref: ImageRef, suffix: str) -> str:
    repository = urllib.parse.quote(ref.repository, safe="/")
    scheme = registry_scheme(ref.registry)
    return f"{scheme}://{ref.registry}/v2/{repository}/{suffix}"


def manifest_url(ref: ImageRef) -> str:
    return registry_url(ref, "manifests/" + urllib.parse.quote(ref.reference, safe=":"))


def parse_challenge(value: str) -> tuple[str, dict[str, str]]:
    scheme, _, rest = value.partition(" ")
    params = {}
    for match in CHALLENGE_PARAM_RE.finditer(rest):
        value = match.group(2) if match.group(2) is not None else match.group(3)
        params[match.group(1).lower()] = value
    return scheme.lower(), params


def fetch_token(
    opener: urllib.request.OpenerDirector,
    challenge: str,
    ref: ImageRef,
    timeout: float,
) -> str:
    scheme, params = parse_challenge(challenge)
    if scheme != "bearer" or "realm" not in params:
        raise RuntimeError(f"不支持的 registry 认证方式: {challenge[:120]}")

    query = {"scope": params.get("scope") or f"repository:{ref.repository}:pull"}
    if params.get("service"):
        query["service"] = params["service"]
    realm = params["realm"]
    separator = "&" if "?" in realm else "?"
    token_url = realm + separator + urllib.parse.urlencode(query)

    request = urllib.request.Request(token_url, headers={"User-Agent": USER_AGENT})
    try:
        with opener.open(request, timeout=timeout) as response:
            payload = json.loads(response.read())
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace")[:300]
        raise RuntimeError(f"获取 registry token 失败: HTTP {exc.code} {body}") from exc
    if not isinstance(payload, dict):
        raise RuntimeError("registry token 响应不是 JSON 对象")
    token = payload.get("token") or payload.get("access_token")
    if not token:
        raise RuntimeError("registry token 响应缺少 token")
    return str(token)


def registry_json(
    opener: urllib.request.OpenerDirector,
    url: str,
    ref: ImageRef,
    *,
    token: str | None,
    timeout: float,
) -> tuple[dict[str, Any], str | None]:
    for attempt in range(2):
        headers = {"User-Agent": USER_AGENT, "Accept": ", ".join(MANIFEST_TYPES)}
        if token:
            headers["Authorization"] = f"Bearer {token}"
        request = urllib.request.Request(url, headers=headers)
        try:
            with opener.open(request, timeout=timeout) as response:
                payload = json.loads(response.read())
                if not isinstance(payload, dict):
                    raise RuntimeError("registry 返回的 JSON 不是对象")
                return payload, token
        except urllib.error.HTTPError as exc:
            if exc.code == 401 and attempt == 0:
                challenge = exc.headers.get("WWW-Authenticate", "")
                exc.close()
                token = fetch_token(opener, challenge, ref, timeout)
                continue
            body = exc.read().decode("utf-8", "replace")[:300]
            raise RuntimeError(f"registry 请求失败: HTTP {exc.code} {body}") from exc
    raise RuntimeError("registry 认证失败")


def host_platform() -> str:
    machine = platform.machine().lower()
    architecture = {
        "arm64": "arm64",
        "aarch64": "arm64",
        "x86_64": "amd64",
        "amd64": "amd64",
    }.get(machine, machine)
    return f"linux/{architecture}"


def select_manifest(index: dict[str, Any], wanted: str) -> dict[str, Any]:
    entries = index.get("manifests")
    if not isinstance(entries, list):
        return index

    parts = wanted.split("/")
    want_os = parts[0]
    want_arch = parts[1] if len(parts) > 1 else ""
    want_variant = parts[2] if len(parts) > 2 else ""
    available: list[str] = []
    for entry in entries:
        if not isinstance(entry, dict):
            continue
        info = entry.get("platform") or {}
        os_name = str(info.get("os") or "")
        architecture = str(info.get("architecture") or "")
        variant = str(info.get("variant") or "")
        label = f"{os_name}/{architecture}" + (f"/{variant}" if variant else "")
        available.append(label)
        if os_name != want_os or (want_arch and architecture != want_arch):
            continue
        if want_variant and variant and variant != want_variant:
            continue
        if entry.get("digest"):
            return entry

    choices = ", ".join(sorted({label for label in available if label != "/"}))
    raise RuntimeError(f"镜像没有 {wanted} 平台，可用: {choices or '未知'}")


def largest_layer(manifest: dict[str, Any]) -> dict[str, Any]:
    layers = manifest.get("layers")
    if not isinstance(layers, list):
        raise RuntimeError("manifest 没有 layers（可能是镜像索引或非镜像制品）")
    candidates = []
    for layer in layers:
        if not isinstance(layer, dict) or not layer.get("digest"):
            continue
        media_type = str(layer.get("mediaType") or "")
        if "foreign" in media_type:
            continue
        size = int(layer.get("size") or 0)
        if size > 0:
            candidates.append(layer)
    if not candidates:
        raise RuntimeError("manifest 没有可下载的层")
    return max(candidates, key=lambda layer: int(layer.get("size") or 0))


def measure_registry(
    opener: urllib.request.OpenerDirector,
    image: str,
    *,
    limit: int,
    duration: float,
    timeout: float,
    platform_name: str,
    progress: Progress,
) -> Result:
    result = Result(kind="registry", target=image)
    ref = parse_image(image)
    host, port = registry_host_port(ref.registry)
    result.dns_ms = resolve_ms(host, port)

    manifest, token = registry_json(opener, manifest_url(ref), ref, token=None, timeout=timeout)
    result.detail["manifest_type"] = str(manifest.get("mediaType") or "")
    if isinstance(manifest.get("manifests"), list):
        chosen = select_manifest(manifest, platform_name)
        digest = str(chosen["digest"])
        result.detail["platform"] = platform_name
        child = ImageRef(ref.registry, ref.repository, digest)
        manifest, token = registry_json(
            opener, manifest_url(child), child, token=token, timeout=timeout
        )
    else:
        result.detail["platform"] = "single-manifest"

    layer = largest_layer(manifest)
    layer_size = int(layer.get("size") or 0)
    digest = str(layer["digest"])
    result.detail["layer"] = digest
    result.detail["layer_size"] = layer_size
    if layer_size <= 0:
        raise RuntimeError("镜像层大小无效")

    range_end = min(limit, layer_size) - 1 if limit else layer_size - 1
    headers = {
        "User-Agent": USER_AGENT,
        "Accept-Encoding": "identity",
        "Range": f"bytes=0-{range_end}",
    }
    if token:
        headers["Authorization"] = f"Bearer {token}"
    blob_url = registry_url(ref, "blobs/" + urllib.parse.quote(digest, safe=":"))

    for attempt in range(2):
        request = urllib.request.Request(blob_url, headers=headers)
        try:
            download(
                opener,
                request,
                result,
                limit=limit,
                duration=duration,
                timeout=timeout,
                progress=progress,
            )
            return result
        except urllib.error.HTTPError as exc:
            if exc.code != 401 or attempt > 0:
                raise
            challenge = exc.headers.get("WWW-Authenticate", "")
            exc.close()
            token = fetch_token(opener, challenge, ref, timeout)
            headers["Authorization"] = f"Bearer {token}"
    return result


def format_error(exc: Exception) -> str:
    if isinstance(exc, urllib.error.HTTPError):
        try:
            body = exc.read().decode("utf-8", "replace").strip()
        except Exception:
            body = ""
        message = f"HTTP {exc.code}"
        return f"{message} {body[:200]}" if body else message
    if isinstance(exc, urllib.error.URLError):
        text = f"连接失败: {exc.reason}"
    else:
        text = str(exc) or exc.__class__.__name__
    lowered = text.lower()
    if "certificate_verify_failed" in lowered:
        text += "（可尝试 --insecure，或设置 SSL_CERT_FILE 指向 CA）"
    elif "unexpected_eof_while_reading" in lowered or "ssl_error_syscall" in lowered:
        text += "（目标或代理链路不可达；可尝试 --no-proxy、换代理节点，或换 --url）"
    return text


def print_result(result: Result) -> None:
    print(f"目标  {result.target}")
    if not result.ok:
        print(f"失败  {result.error or '未知错误'}")
        return

    if "platform" in result.detail:
        layer = str(result.detail.get("layer") or "")
        short_layer = layer if len(layer) <= 24 else f"{layer[:19]}…"
        layer_size = human_bytes(int(result.detail.get("layer_size") or 0))
        print(f"平台  {result.detail['platform']}    层  {short_layer}  {layer_size}")

    latency = []
    if result.dns_ms is not None:
        latency.append(f"DNS {result.dns_ms:.1f} ms")
    if result.ttfb_ms is not None:
        latency.append(f"首字节 {result.ttfb_ms:.1f} ms")
    if latency:
        print("延迟  " + " · ".join(latency))

    print(
        f"下载  {human_bytes(result.bytes)} / {result.seconds:.1f} s"
        f"（总耗时 {result.total_seconds:.1f} s）"
    )
    print(
        f"速度  {result.mib_per_s:.2f} MiB/s · {result.mbps:.1f} Mbps"
        f" · {result.mib_per_s * 60:.1f} MiB/min"
    )


def run_targets(
    kind: str,
    targets: list[str],
    runner: Callable[[str, Progress], Result],
    *,
    print_progress: bool,
    json_output: bool,
) -> list[Result]:
    results = []
    for target in targets:
        progress = Progress(enabled=print_progress and not json_output)
        try:
            result = runner(target, progress)
        except Exception as exc:  # keep other targets running
            result = Result(kind=kind, target=target, error=format_error(exc))
        finally:
            progress.clear()
        results.append(result)
        if not json_output:
            print_result(result)
            print()
    return results


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="测试 HTTP 或 OCI/Docker 镜像仓库的下载速度（仅用标准库）",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog=(
            "示例:\n"
            "  python3 scripts/speedtest.py all\n"
            "  python3 scripts/speedtest.py http --url https://example.com/file.bin\n"
            "  python3 scripts/speedtest.py registry --image ubuntu:24.04 --bytes 10MB\n"
            "\n"
            "代理默认读取 HTTP_PROXY / HTTPS_PROXY / NO_PROXY；--no-proxy 可绕过。"
        ),
    )
    subparsers = parser.add_subparsers(dest="mode", required=True)

    def add_common(target: argparse.ArgumentParser) -> None:
        target.add_argument(
            "--duration",
            type=float,
            default=15.0,
            help="最长下载秒数，0 表示不限时（默认 15）",
        )
        target.add_argument(
            "--bytes",
            dest="limit",
            type=parse_size,
            default=None,
            help="最多下载多少字节，支持 20MB / 512KiB；默认 HTTP 不限、registry 20MiB",
        )
        target.add_argument("--timeout", type=float, default=20.0, help="单次连接超时秒数")
        proxy_group = target.add_mutually_exclusive_group()
        proxy_group.add_argument("--proxy", help="显式 HTTP/HTTPS 代理，如 http://127.0.0.1:7897")
        proxy_group.add_argument("--no-proxy", action="store_true", help="忽略环境代理，直连")
        target.add_argument("--insecure", action="store_true", help="跳过 TLS 证书校验")
        target.add_argument("--json", action="store_true", help="输出 JSON，便于脚本消费")

    http_parser = subparsers.add_parser("http", help="测试任意 HTTP(S) URL")
    http_parser.add_argument(
        "--url",
        action="append",
        default=[],
        help="目标 URL，可重复；默认测阿里云镜像和 Cloudflare",
    )
    add_common(http_parser)

    registry_parser = subparsers.add_parser("registry", help="测试 Docker/OCI 镜像层下载")
    registry_parser.add_argument(
        "--image",
        action="append",
        default=[],
        help=f"镜像名，可重复；默认 {DEFAULT_IMAGE}",
    )
    registry_parser.add_argument(
        "--platform",
        default=host_platform(),
        help=f"镜像平台，默认 {host_platform()}",
    )
    add_common(registry_parser)

    all_parser = subparsers.add_parser("all", help="HTTP 与镜像仓库都测")
    all_parser.add_argument("--url", action="append", default=[], help="HTTP 目标，可重复")
    all_parser.add_argument("--image", action="append", default=[], help="镜像名，可重复")
    all_parser.add_argument("--platform", default=host_platform(), help="镜像平台")
    add_common(all_parser)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if args.duration < 0:
        parser.error("--duration 不能为负数")
    if args.timeout <= 0:
        parser.error("--timeout 必须大于 0")
    if args.duration <= 0 and args.mode in {"http", "all"} and not args.limit:
        parser.error("HTTP 测试在 --duration 0 时必须提供 --bytes")
    if args.duration <= 0 and args.mode == "registry" and args.limit == 0:
        parser.error("registry 测试在 --duration 0 时必须提供大于 0 的 --bytes")

    opener = build_opener(args.proxy, args.no_proxy, args.insecure)
    results: list[Result] = []
    print_progress = sys.stderr.isatty() and not args.json

    if args.mode in {"http", "all"}:
        urls: list[str] = args.url or list(DEFAULT_HTTP_URLS)
        if args.mode == "all" and not args.json:
            print("== HTTP 下载 ==")
        results.extend(
            run_targets(
                "http",
                urls,
                lambda url, progress: measure_http(
                    opener,
                    url,
                    limit=args.limit or 0,
                    duration=args.duration,
                    timeout=args.timeout,
                    progress=progress,
                ),
                print_progress=print_progress,
                json_output=args.json,
            )
        )
        if args.mode == "all" and not args.json:
            print()

    if args.mode in {"registry", "all"}:
        images = args.image or [DEFAULT_IMAGE]
        registry_limit = args.limit if args.limit is not None else DEFAULT_REGISTRY_BYTES
        if args.mode == "all" and not args.json:
            print("== 镜像仓库下载 ==")
        results.extend(
            run_targets(
                "registry",
                images,
                lambda image, progress: measure_registry(
                    opener,
                    image,
                    limit=registry_limit,
                    duration=args.duration,
                    timeout=args.timeout,
                    platform_name=args.platform,
                    progress=progress,
                ),
                print_progress=print_progress,
                json_output=args.json,
            )
        )

    if args.json:
        json.dump(
            {"results": [asdict(result) for result in results]},
            sys.stdout,
            ensure_ascii=False,
            indent=2,
        )
        print()

    return 0 if any(result.ok for result in results) else 1


if __name__ == "__main__":
    raise SystemExit(main())
