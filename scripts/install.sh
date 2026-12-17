#!/bin/sh
# LanMate 桌面端一键安装（rustup 风格）：
#
#   curl -fsSL https://raw.githubusercontent.com/MelodyLucien/lanmate/main/scripts/install.sh | sh
#
# 从 GitHub Release 下载对应架构的静态二进制，装到 ~/.local/bin。
# 也可以直接指定版本与安装目录：
#   LANMATE_VERSION=v0.1.0 LANMATE_INSTALL_DIR=/usr/local/bin sh install.sh
set -eu

REPO="MelodyLucien/lanmate"
VERSION="${LANMATE_VERSION:-latest}"
INSTALL_DIR="${LANMATE_INSTALL_DIR:-$HOME/.local/bin}"

# ---- 识别平台 ----
os=$(uname -s)
arch=$(uname -m)
case "$os" in
    Linux) os_name="linux" ;;
    *) echo "错误：install.sh 目前只支持 Linux（桌面端为单个静态二进制，也可手动下载 release 里的包）。" >&2; exit 1 ;;
esac
case "$arch" in
    x86_64 | amd64) arch_name="amd64" ;;
    aarch64 | arm64) arch_name="arm64" ;;
    *) echo "错误：不支持的架构 $arch（支持 amd64 / arm64）。" >&2; exit 1 ;;
esac

# ---- 解析版本 ----
if [ "$VERSION" = "latest" ]; then
    url="https://github.com/$REPO/releases/latest/download/lanmate_${os_name}_${arch_name}.tar.gz"
else
    url="https://github.com/$REPO/releases/download/$VERSION/lanmate_${os_name}_${arch_name}.tar.gz"
fi

echo "==> 下载 $url"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# 命令优先级：curl / wget；失败时提示代理
if command -v curl > /dev/null 2>&1; then
    # --retry: 本机到 GitHub 的链路偶发中断，自动重连续传
    curl -fsSL --retry 5 --retry-delay 2 --retry-all-errors -C - -o "$tmp/lanmate.tar.gz" "$url" || {
        echo "下载失败。如果网络受限，可尝试：https_proxy=http://127.0.0.1:10810 curl -fsSL ..." >&2
        exit 1
    }
elif command -v wget > /dev/null 2>&1; then
    wget -q --tries=5 -O "$tmp/lanmate.tar.gz" "$url" || {
        echo "下载失败。如果网络受限，可尝试：https_proxy=http://127.0.0.1:10810 wget ..." >&2
        exit 1
    }
else
    echo "错误：需要 curl 或 wget。" >&2
    exit 1
fi

# ---- 校验与解包 ----
tar -xzf "$tmp/lanmate.tar.gz" -C "$tmp"
if [ ! -f "$tmp/lanmate" ]; then
    echo "错误：压缩包里没有 lanmate 二进制。" >&2
    exit 1
fi

mkdir -p "$INSTALL_DIR"
# 先装到临时名再改名，避免覆盖正在运行的二进制
mv "$tmp/lanmate" "$INSTALL_DIR/.lanmate.new"
chmod 755 "$INSTALL_DIR/.lanmate.new"
mv -f "$INSTALL_DIR/.lanmate.new" "$INSTALL_DIR/lanmate"

# ---- PATH 提示 ----
case ":$PATH:" in
    *":$INSTALL_DIR:"*) ;;
    *)
        echo
        echo "注意：$INSTALL_DIR 不在 PATH 里。把它加进 shell 配置："
        echo "  export PATH=\"$INSTALL_DIR:\$PATH\""
        ;;
esac

echo
echo "==> 安装完成：$INSTALL_DIR/lanmate"
"$INSTALL_DIR/lanmate" version 2>/dev/null || "$INSTALL_DIR/lanmate" --help | head -1
echo
echo "下一步："
echo "  1. 手机安装 LanMate APK 并启动服务"
echo "  2. lanmate scan          # 发现局域网里的手机"
echo "  3. lanmate pair          # 输入手机上显示的 6 位配对码"
echo "  4. lanmate shell         # 或直接运行 lanmate 进入交互界面"
