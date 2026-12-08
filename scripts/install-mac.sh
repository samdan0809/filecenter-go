#!/usr/bin/env bash
# filecenter macOS 一键安装：下载 → chmod → 去 Gatekeeper 隔离 → 装入 PATH
#
# 用法：
#   curl -fsSL https://raw.githubusercontent.com/samdan0809/filecenter-go/main/scripts/install-mac.sh | bash
#   # GitHub 访问慢/不通时（国内）：
#   curl -fsSL https://gitee.com/samdan/filecenter-go/raw/main/scripts/install-mac.sh | bash -s -- v0.0.2
#   # 或本地已下载脚本： bash install-mac.sh [版本号]   （缺省取 latest）
#
# 可选环境变量：
#   PREFIX=/usr/local/bin   安装目录（默认，无写权限自动 sudo）
#   FC_BASE=<url>           下载地址前缀（默认 GitHub Releases）

set -euo pipefail

REPO="samdan0809/filecenter-go"
VERSION="${1:-latest}"
PREFIX="${PREFIX:-/usr/local/bin}"
BASE="${FC_BASE:-https://github.com/$REPO/releases/download}"

if [ "$(uname -s)" != "Darwin" ]; then
  echo "本脚本仅用于 macOS（Linux 直接用 filecenter-linux-*，Windows 用 .exe）" >&2
  exit 1
fi

if [ "$VERSION" = "latest" ]; then
  VERSION=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" \
    | grep -o '"tag_name": *"[^"]*"' | head -1 | cut -d'"' -f4) || true
  if [ -z "${VERSION:-}" ]; then
    echo "获取最新版本失败（GitHub API 不通？），请指定版本号：bash install-mac.sh v0.0.2" >&2
    exit 1
  fi
fi

case "$(uname -m)" in
  arm64)  ARCH=arm64 ;;   # Apple Silicon: M1/M2/M3/M4
  x86_64) ARCH=amd64 ;;   # Intel Mac
  *) echo "不支持的架构: $(uname -m)" >&2; exit 1 ;;
esac

FILE="filecenter-darwin-$ARCH"
URL="$BASE/$VERSION/$FILE"
TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT

echo "下载 $URL"
curl -fL --progress-bar -o "$TMP" "$URL"

# 安装（默认目录不可写时借 sudo）
if [ -w "$PREFIX" ]; then
  RUN=""
else
  echo "$PREFIX 不可写，使用 sudo"
  RUN="sudo"
fi
$RUN mkdir -p "$PREFIX"
$RUN mv "$TMP" "$PREFIX/filecenter"
trap - EXIT
$RUN chmod +x "$PREFIX/filecenter"
# 去掉浏览器下载带来的隔离属性，避免 Gatekeeper「无法验证开发者」拦截
$RUN xattr -d com.apple.quarantine "$PREFIX/filecenter" 2>/dev/null || true

"$PREFIX/filecenter" version
echo "✅ 安装完成：$PREFIX/filecenter（$VERSION, darwin-$ARCH）"
echo "下一步：filecenter ping   # 或 filecenter gui"
