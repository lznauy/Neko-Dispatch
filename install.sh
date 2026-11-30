#!/bin/sh
# nekodispatch 安装脚本：从 GitHub Releases 下载最新（或指定）版本并安装。
# 用法：
#   curl -fsSL https://raw.githubusercontent.com/lznauy/wecom-bot/main/install.sh | sh
#   或下载后执行：./install.sh [版本号，如 v0.1.0]
set -e

REPO="${NEKODISPATCH_REPO:-lznauy/wecom-bot}"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
# 网络受限（GitHub 下载 403/超时）时可指定加速前缀，例如：
#   GH_PROXY=https://gh-proxy.com sh install.sh
GH_PROXY="${GH_PROXY:-}"

# fetch <url> <输出文件>：下载，失败时报出实际 URL 与 HTTP 码。
fetch() {
    echo "下载 ${GH_PROXY}${1}"
    code="$(curl -fsSL --retry 2 -w '%{http_code}' -o "$2" "${GH_PROXY}${1}" 2>/dev/null || echo failed)"
    if [ "$code" != "200" ] && [ "$code" != "302" ]; then
        echo "错误：下载失败 (HTTP $code)" >&2
        echo "  URL: ${GH_PROXY}${1}" >&2
        echo "  提示：网络访问 GitHub 受限时，可加加速前缀重试：" >&2
        echo "    GH_PROXY=<加速站前缀> sh install.sh" >&2
        return 1
    fi
}

# ---- 识别平台 ----
os="$(uname -s)"
arch="$(uname -m)"
case "$os" in
    Linux) os_name="linux" ;;
    Darwin) os_name="darwin" ;;
    *) echo "错误：不支持的操作系统: $os" >&2; exit 1 ;;
esac
case "$arch" in
    x86_64|amd64) arch_name="amd64" ;;
    aarch64|arm64) arch_name="arm64" ;;
    *) echo "错误：不支持的架构: $arch" >&2; exit 1 ;;
esac

# ---- 确定版本 ----
# 下载一律走 releases/latest/download/<资产名>（不走 GitHub API，不受匿名限流影响）；
# API 仅用于获取版本号用于显示与 SHA256SUMS 校验，失败则跳过校验。
if [ -n "$1" ]; then
    version="$1"
else
    echo "查询最新版本..."
    version="$(curl -fsSL --max-time 10 "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' || true)"
fi

if [ -n "$version" ]; then
    echo "安装 nekodispatch $version ($os_name-$arch_name)"
    base_url="https://github.com/${REPO}/releases/download/${version}"
else
    echo "无法获取版本号（API 限流或无网络访问 GitHub API），直接下载最新版 ($os_name-$arch_name)"
    base_url="https://github.com/${REPO}/releases/latest/download"
fi

# ---- 下载并校验 ----
tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

asset="nekodispatch-${os_name}-${arch_name}"
if ! fetch "${base_url}/${asset}" "$tmpdir/nekodispatch"; then
    # Older tags published the same program under its original asset name.
    asset="wecom-bot-${os_name}-${arch_name}"
    fetch "${base_url}/${asset}" "$tmpdir/nekodispatch"
fi

if [ -n "$version" ]; then
    echo "校验 SHA256..."
    if ! curl -fsSL --retry 2 "${GH_PROXY}${base_url}/SHA256SUMS" -o "$tmpdir/SHA256SUMS" 2>/dev/null; then
        echo "警告：无法下载 SHA256SUMS，跳过校验"
    else
        expected="$(grep "${asset}\$" "$tmpdir/SHA256SUMS" | awk '{print $1}')"
        if [ -z "$expected" ]; then
            echo "警告：SHA256SUMS 中未找到对应条目，跳过校验"
        else
            if command -v sha256sum >/dev/null 2>&1; then
                actual="$(sha256sum "$tmpdir/nekodispatch" | awk '{print $1}')"
            else
                actual="$(shasum -a 256 "$tmpdir/nekodispatch" | awk '{print $1}')"
            fi
            [ "$actual" = "$expected" ] || { echo "错误：校验和不匹配 (期望 $expected，实际 $actual)" >&2; exit 1; }
            echo "校验通过"
        fi
    fi
fi

# ---- 安装 ----
chmod +x "$tmpdir/nekodispatch"
if [ -w "$INSTALL_DIR" ] || mkdir -p "$INSTALL_DIR" 2>/dev/null && [ -w "$INSTALL_DIR" ]; then
    mv "$tmpdir/nekodispatch" "$INSTALL_DIR/nekodispatch"
    ln -sfn nekodispatch "$INSTALL_DIR/wecom-bot"
else
    echo "需要权限写入 $INSTALL_DIR，使用 sudo..."
    sudo mv "$tmpdir/nekodispatch" "$INSTALL_DIR/nekodispatch"
    sudo ln -sfn nekodispatch "$INSTALL_DIR/wecom-bot"
fi

echo
echo "已安装: $INSTALL_DIR/nekodispatch"
"$INSTALL_DIR/nekodispatch" -h 2>&1 | head -1 || true
echo
echo "启动管理后台：nekodispatch"
