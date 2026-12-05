#!/usr/bin/env bash
# Download and verify the pinned OpenCode release binary.
#
# Usage:
#   scripts/fetch-opencode.sh [asset] [outdir]
#
# With no arguments it detects the current platform and writes ./bin/opencode.
# Set OPENCODE_VERSION to override the pin (default v2.4.4).
set -euo pipefail

VERSION="${OPENCODE_VERSION:-v2.4.4}"
ASSET="${1:-}"
OUT="${2:-bin}"

if [[ -z "$ASSET" ]]; then
  case "$(uname -s)" in
    Darwin)
      case "$(uname -m)" in
        arm64) ASSET="opencode-darwin-arm64.zip" ;;
        x86_64) ASSET="opencode-darwin-x64.zip" ;;
        *) echo "unsupported macOS arch: $(uname -m)" >&2; exit 1 ;;
      esac
      ;;
    Linux)
      case "$(uname -m)" in
        aarch64|arm64) ASSET="opencode-linux-arm64.tar.gz" ;;
        x86_64|amd64) ASSET="opencode-linux-x64.tar.gz" ;;
        *) echo "unsupported Linux arch: $(uname -m)" >&2; exit 1 ;;
      esac
      ;;
    MINGW*|MSYS*|CYGWIN*)
      case "$(uname -m)" in
        aarch64|arm64) ASSET="opencode-windows-arm64.zip" ;;
        x86_64|amd64) ASSET="opencode-windows-x64.zip" ;;
        *) echo "unsupported Windows arch: $(uname -m)" >&2; exit 1 ;;
      esac
      ;;
    *) echo "unsupported OS: $(uname -s)" >&2; exit 1 ;;
  esac
fi

BASE="${OPENCODE_BASE_URL:-https://github.com/anomalyco/opencode/releases/download}"
BASE="${BASE%/}/${VERSION}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "downloading ${VERSION}/${ASSET}"
curl -fL --retry 3 --retry-all-errors --retry-delay 2 --connect-timeout 15 \
  -o "$TMP/$ASSET" "$BASE/$ASSET"
curl -fL --retry 3 --retry-all-errors --retry-delay 2 --connect-timeout 15 \
  -o "$TMP/SHA256SUMS" "$BASE/SHA256SUMS"

EXPECTED="$(awk -v a="$ASSET" '$2 == a {print $1}' "$TMP/SHA256SUMS")"
if [[ -z "$EXPECTED" ]]; then
  echo "checksum for $ASSET not found in SHA256SUMS" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "$TMP/$ASSET" | awk '{print $1}')"
else
  ACTUAL="$(shasum -a 256 "$TMP/$ASSET" | awk '{print $1}')"
fi
if [[ "$EXPECTED" != "$ACTUAL" ]]; then
  echo "checksum mismatch for $ASSET" >&2
  echo "expected $EXPECTED" >&2
  echo "actual   $ACTUAL" >&2
  exit 1
fi

mkdir -p "$TMP/unpack"
case "$ASSET" in
  *.tar.gz) tar -xzf "$TMP/$ASSET" -C "$TMP/unpack" ;;
  *.zip) unzip -q "$TMP/$ASSET" -d "$TMP/unpack" ;;
  *) echo "unknown archive type: $ASSET" >&2; exit 1 ;;
esac

BINARY="$(find "$TMP/unpack" -type f \( -name opencode -o -name opencode.exe \) | head -n 1)"
if [[ -z "$BINARY" ]]; then
  echo "opencode binary not found in $ASSET" >&2
  exit 1
fi

mkdir -p "$OUT"
TARGET="$OUT/opencode"
if [[ "$BINARY" == *.exe ]]; then
  TARGET="$OUT/opencode.exe"
fi
if command -v install >/dev/null 2>&1; then
  install -m 0755 "$BINARY" "$TARGET"
else
  cp "$BINARY" "$TARGET"
  chmod 0755 "$TARGET"
fi

# Keep the kernel license next to the binary for redistributable packages.
# Docker builds use the license vendored in third_party/ and set this to 1 so
# a blocked raw.githubusercontent.com cannot stall the build.
if [[ "${OPENCODE_SKIP_LICENSE:-0}" == "1" ]]; then
  :
elif curl -fsSL --retry 2 --connect-timeout 10 -o "$OUT/OPENCODE_LICENSE" \
  "https://raw.githubusercontent.com/anomalyco/opencode/${VERSION}/LICENSE"; then
  :
else
  echo "warning: could not download OpenCode LICENSE" >&2
  rm -f "$OUT/OPENCODE_LICENSE"
fi

echo "installed $TARGET"
