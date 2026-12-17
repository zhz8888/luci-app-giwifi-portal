#!/bin/sh
# GiWiFi OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk）在线一键安装脚本。
#
# 后端自 1.0.0 起是静态 Go 二进制，因此 giwifi-portal 软件包按架构区分：
# 本脚本自动识别包管理器与设备架构，并从仓库产物目录选择对应格式和架构的
# giwifi-portal-<版本>-r<发布号>-<架构>.<apk|ipk>，同时安装 LuCI 与中文翻译包。
#
# 用法（可直连 GitHub，或使用 GitHub 加速前缀 https://gh-proxy.com/）：
#   wget -qO- https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh
#   wget -qO- 'https://gh-proxy.com/https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh' | sh
#
# 可选覆盖项：
#   GIWIFI_REF=v1.0.0   指定使用哪个 Git 分支/标签的 artifacts/ 产物目录
#   GIWIFI_BASE=...     指定包含 apk/ipk 文件的镜像前缀
#   GIWIFI_ARCH=...     强制指定 OpenWrt ARCH_PACKAGES 值（跳过自动识别）
#   GIWIFI_I18N_VERSION=... 覆盖中文翻译包版本（默认使用脚本内置版本）
set -eu

REPO="${GIWIFI_REPO:-zhz8888/luci-app-giwifi-portal}"
REF="${GIWIFI_REF:-main}"
VERSION="${GIWIFI_VERSION:-1.0.0}"
RELEASE="${GIWIFI_RELEASE:-1}"
I18N_VERSION="${GIWIFI_I18N_VERSION:-0.261102.19468}"
DEFAULT_BASE="https://raw.githubusercontent.com/$REPO/$REF/artifacts"
MIRROR_BASES="https://gh-proxy.com/https://raw.githubusercontent.com/$REPO/$REF/artifacts"
if [ -n "${GIWIFI_BASE:-}" ]; then
    BASES="$GIWIFI_BASE"
else
    BASES="$DEFAULT_BASE $MIRROR_BASES"
fi

TMP="${TMPDIR:-/tmp}/giwifi-install.$$"
cleanup() {
    rm -rf "$TMP"
}
trap cleanup EXIT INT TERM

fail() {
    echo "[ERROR] $*" >&2
    exit 1
}

arch_table() {
    cat >&2 <<'TABLE'
支持的架构（OpenWrt ARCH_PACKAGES）与对应 Go 目标：
  x86_64                    -> GOARCH=amd64
  aarch64_generic           -> GOARCH=arm64
  arm_cortex-a7_neon-vfpv4  -> GOARCH=arm   GOARM=7
  mipsel_24kc               -> GOARCH=mipsle GOMIPS=softfloat
  mips64el_mips64r2         -> GOARCH=mips64le GOMIPS64=hardfloat
不在上表中的架构没有预编译包（.apk/.ipk）；可在该架构的 OpenWrt SDK 中
可在该架构与版本（24.10.x/25.12.x）的 OpenWrt SDK 中打包，或使用 scripts/build.sh / scripts/build.ps1 交叉编译后，按 docs/CONFIGURATION.md 手动部署。
TABLE
}

# 把设备报告的架构名归一化到 OpenWrt ARCH_PACKAGES
arch_normalize() {
    case "$1" in
        x86_64|amd64|x86-64|x64) echo x86_64 ;;
        aarch64_generic|aarch64|arm64|armv8*) echo aarch64_generic ;;
        arm_cortex-a7_neon-vfpv4|armv7l|armv7|armv8l) echo arm_cortex-a7_neon-vfpv4 ;;
        mipsel_24kc|mipsel|mipsle|mips32el) echo mipsel_24kc ;;
        mips64el_mips64r2|mips64el|mips64le) echo mips64el_mips64r2 ;;
        *) echo "" ;;
    esac
}

detect_arch() {
    raw=""
    # 1) OpenWrt 24.10/25.12 在 /etc/openwrt_release 中写入 DISTRIB_ARCH
    if [ -r /etc/openwrt_release ]; then
        raw=$(sed -n 's/^DISTRIB_ARCH=//p' /etc/openwrt_release 2>/dev/null | head -n 1 | tr -d "'\" \r\n")
    fi
    # 2) OpenWrt 25.12（apk）把目标架构写在 /etc/apk/arch
    if [ -z "$raw" ] && [ -r /etc/apk/arch ]; then
        raw=$(head -n 1 /etc/apk/arch 2>/dev/null | tr -d ' \r\n')
    fi
    # 3) apk 工具自报的架构
    if [ -z "$raw" ] && command -v apk >/dev/null 2>&1; then
        raw=$(apk --print-arch 2>/dev/null | head -n 1 | tr -d ' \r\n') || true
    fi
    # 4) OpenWrt 24.10（opkg）已配置的目标架构
    if [ -z "$raw" ] && command -v opkg >/dev/null 2>&1; then
        raw=$(opkg print-architecture 2>/dev/null | awk '$1 == "arch" && $2 != "all" && $2 != "noarch" { print $2; exit }') || true
    fi
    # 5) 内核报告的机器名
    if [ -z "$raw" ]; then
        raw=$(uname -m 2>/dev/null | tr -d ' \r\n') || true
    fi
    [ -n "$raw" ] || fail "无法识别设备架构（/etc/openwrt_release、/etc/apk/arch、apk/opkg、uname -m 均不可用）。"

    arch=$(arch_normalize "$raw")
    if [ -z "$arch" ]; then
        echo "不支持的设备架构: $raw" >&2
        arch_table
        fail "该架构没有预编译包（.apk/.ipk）。"
    fi
    echo "$arch"
}

[ "$(id -u)" = "0" ] || fail "请用 root 运行。"
if command -v apk >/dev/null 2>&1; then
    PKG_MGR="apk"
    PKG_EXT="apk"
elif command -v opkg >/dev/null 2>&1; then
    PKG_MGR="opkg"
    PKG_EXT="ipk"
else
    fail "未找到 apk 或 opkg 包管理器，仅支持 OpenWrt 24.10.x（opkg）与 25.12.x（apk）。"
fi

if [ -n "${GIWIFI_ARCH:-}" ]; then
    ARCH=$(arch_normalize "$GIWIFI_ARCH")
    [ -n "$ARCH" ] || { arch_table; fail "GIWIFI_ARCH 不受支持: $GIWIFI_ARCH"; }
else
    ARCH=$(detect_arch)
fi
echo "== 设备架构: $ARCH（包管理器: $PKG_MGR，格式: .$PKG_EXT） =="

PACKAGES="
giwifi-portal-$VERSION-r$RELEASE-$ARCH.$PKG_EXT
luci-app-giwifi-portal-$VERSION-r$RELEASE.$PKG_EXT
luci-i18n-giwifi-zh-cn-$I18N_VERSION.$PKG_EXT
"

fetch() {
    if command -v wget >/dev/null 2>&1; then
        wget -q -O "$2" "$1" || return 1
    elif command -v curl >/dev/null 2>&1; then
        curl -fsSL "$1" -o "$2" || return 1
    else
        return 1
    fi
}

mkdir -p "$TMP"

echo "== 从 GitHub 下载 GiWiFi 安装包 ($REF) =="
for pkg in $PACKAGES; do
    echo "  -> $pkg"
    ok=0
    for base in $BASES; do
        if fetch "$base/$pkg" "$TMP/$pkg"; then
            ok=1
            break
        fi
        echo "     下载失败，尝试下一个镜像..."
    done
    [ "$ok" = "1" ] || fail "所有下载源均失败: $pkg（架构 $ARCH，包格式 .$PKG_EXT；若该版本未发布此格式/架构，请见 README 的架构表）"
done

# 可选校验：仓库同时发布 SHA256SUMS 时逐项核对；
# 未发布校验文件或校验工具缺失时跳过，不阻断正常安装流程。
sums_ok=0
for base in $BASES; do
    if fetch "$base/SHA256SUMS" "$TMP/SHA256SUMS" 2>/dev/null; then
        sums_ok=1
        break
    fi
done
if [ "$sums_ok" = "1" ] && command -v sha256sum >/dev/null 2>&1; then
    echo "== 校验 SHA256SUMS =="
    for pkg in $PACKAGES; do
        want=$(awk -v n="$pkg" '$2 == n || $2 == "*" n { print $1; exit }' \
            "$TMP/SHA256SUMS" 2>/dev/null) || true
        [ -n "$want" ] || continue
        got=$(sha256sum "$TMP/$pkg" | awk '{print $1}')
        if [ "$want" != "$got" ]; then
            fail "校验失败: $pkg（期望 $want，实际 $got）"
        fi
        echo "  [OK] $pkg"
    done
else
    echo "== 跳过 SHA256SUMS 校验（未发布校验文件或无 sha256sum 工具）=="
fi

echo "== 安装（$PKG_MGR）=="
if [ "$PKG_MGR" = "apk" ]; then
    apk add --allow-untrusted "$TMP"/*.apk
else
    opkg install "$TMP"/*.ipk
fi

rm -f /tmp/luci-indexcache*
rm -rf /tmp/luci-modulecache
/etc/init.d/rpcd reload 2>/dev/null || true
/etc/init.d/uhttpd restart 2>/dev/null || true

echo ""
echo "安装完成。"
echo "打开 LuCI: 网络 -> GiWiFi 认证"
echo "首次安装默认不启动服务，请配置账号后打开“启用守护”。"
