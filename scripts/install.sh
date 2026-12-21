#!/bin/sh
# GiWiFi OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk）在线安装脚本。
#
# 后端自 1.0.0 起是静态 Go 二进制，因此 giwifi-portal 软件包按架构区分：
# 本脚本自动识别包管理器与设备架构，从仓库产物目录选择对应格式和架构的
# giwifi-portal-<版本>-r<发布号>-<架构>.<apk|ipk>，同时安装 LuCI 与中文翻译包。
#
# 用法（只从官方 GitHub 仓库或管理员显式指定的可信 HTTPS 源下载）：
#   wget -qO- https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh
#
# 安全约束：
#   - 不自动回退第三方加速镜像；GIWIFI_BASE 仅用于管理员显式指定可信镜像根；
#   - 必须先取得 SHA256SUMS，且三个包的清单条目和 sha256sum 工具缺一不可；
#   - 下载目录通过 mktemp -d 创建为当前 root 私有目录，只安装明确列出的三个文件。
#
# 可选覆盖项：
#   GIWIFI_REF=v1.0.0   指定使用哪个 Git 分支/标签的 artifacts/ 产物目录
#   GIWIFI_BASE=...     显式指定可信的 HTTPS 镜像前缀（不再自动回退第三方）
#   GIWIFI_ARCH=...     强制指定 OpenWrt ARCH_PACKAGES 值（跳过自动识别）
#   GIWIFI_I18N_VERSION=... 覆盖翻译包版本（默认从 SHA256SUMS 读取实际版本）
set -eu

fail() {
    echo "[ERROR] $*" >&2
    exit 1
}

REPO="${GIWIFI_REPO:-zhz8888/luci-app-giwifi-portal}"
REF="${GIWIFI_REF:-main}"
VERSION="${GIWIFI_VERSION:-1.0.0}"
RELEASE="${GIWIFI_RELEASE:-1}"
I18N_VERSION="${GIWIFI_I18N_VERSION:-}"
I18N_PREFIX="luci-i18n-giwifi-portal-zh-cn-"
DEFAULT_BASE="https://raw.githubusercontent.com/$REPO/$REF/artifacts"
BASE="${GIWIFI_BASE:-$DEFAULT_BASE}"
BASE="${BASE%/}"

# 清单与安装包来自同一根地址；仅接受 HTTPS，防止自定义 http 镜像被中间人同时替换。
case "$BASE" in
    https://?*) ;;
    *) fail "GIWIFI_BASE 必须是可信的 HTTPS 根地址: $BASE" ;;
esac

if [ "$(id -u)" != "0" ]; then
    fail "请用 root 运行。"
fi

command -v mktemp >/dev/null 2>&1 || fail "缺少 mktemp，无法安全创建安装临时目录。"
TMP=$(mktemp -d "${TMPDIR:-/tmp}/giwifi-install.XXXXXX") || fail "无法创建私有临时目录。"
if [ ! -d "$TMP" ] || [ -L "$TMP" ]; then
    fail "安装临时目录不是受控的普通目录。"
fi
chmod 700 "$TMP" || fail "无法设置安装临时目录权限。"
cleanup() {
    rm -rf "$TMP"
}
trap cleanup EXIT HUP INT TERM

arch_table() {
    cat >&2 <<'TABLE'
支持的架构（OpenWrt ARCH_PACKAGES）与对应 Go 目标：
  x86_64                    -> GOARCH=amd64
  aarch64_generic           -> GOARCH=arm64
  arm_cortex-a7_neon-vfpv4  -> GOARCH=arm   GOARM=7
  mipsel_24kc               -> GOARCH=mipsle GOMIPS=softfloat
  mips64el_mips64r2         -> GOARCH=mips64le GOMIPS64=hardfloat
不在上表中的架构没有预编译包（.apk/.ipk）；可在该架构与版本（24.10.x/25.12.x）
的 OpenWrt SDK 中打包，或使用 scripts/build.sh / scripts/build.ps1 交叉编译后，
按 docs/CONFIGURATION.md 手动部署。
TABLE
}

# 把设备报告的架构名归一化到 OpenWrt ARCH_PACKAGES。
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

validate_token() {
    name="$1"
    value="$2"
    if [ -z "$value" ]; then
        fail "$name 不能为空。"
    fi
    case "$value" in
        *[!A-Za-z0-9._+~-]*) fail "$name 含非法字符: $value" ;;
    esac
}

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
validate_token GIWIFI_VERSION "$VERSION"
validate_token GIWIFI_RELEASE "$RELEASE"
echo "== 设备架构: $ARCH（包管理器: $PKG_MGR，格式: .$PKG_EXT） =="

fetch() {
    if command -v wget >/dev/null 2>&1; then
        wget -q -O "$2" "$1" || return 1
    elif command -v curl >/dev/null 2>&1; then
        curl -fsSL "$1" -o "$2" || return 1
    else
        return 1
    fi
}

command -v sha256sum >/dev/null 2>&1 || fail "缺少 sha256sum，拒绝在无法校验完整性的情况下安装。"
SUMS_FILE="$TMP/SHA256SUMS"
echo "== 从 $BASE 获取 SHA256SUMS =="
if ! fetch "$BASE/SHA256SUMS" "$SUMS_FILE"; then
    fail "无法下载 SHA256SUMS，拒绝在未校验的情况下安装。"
fi
[ -s "$SUMS_FILE" ] || fail "SHA256SUMS 为空或无效。"

if [ -z "$I18N_VERSION" ]; then
    i18n_names=$(awk -v prefix="$I18N_PREFIX" -v suffix=".$PKG_EXT" '
        NF >= 2 {
            n = $2
            sub(/^\*/, "", n)
            if (length(n) > length(prefix) + length(suffix) &&
                substr(n, 1, length(prefix)) == prefix &&
                substr(n, length(n) - length(suffix) + 1) == suffix)
                print n
        }' "$SUMS_FILE")
    i18n_count=$(printf '%s\n' "$i18n_names" | awk 'NF { n++ } END { print n + 0 }')
    [ "$i18n_count" = "1" ] || fail "SHA256SUMS 中应恰有一个 ${I18N_PREFIX}*.${PKG_EXT} 翻译包，实际 $i18n_count 个。"
    I18N_VERSION=${i18n_names#"$I18N_PREFIX"}
    I18N_VERSION=${I18N_VERSION%".$PKG_EXT"}
fi
validate_token GIWIFI_I18N_VERSION "$I18N_VERSION"

BACKEND_PACKAGE="giwifi-portal-$VERSION-r$RELEASE-$ARCH.$PKG_EXT"
LUCI_PACKAGE="luci-app-giwifi-portal-$VERSION-r$RELEASE.$PKG_EXT"
I18N_PACKAGE="${I18N_PREFIX}${I18N_VERSION}.$PKG_EXT"
PACKAGES="$BACKEND_PACKAGE
$LUCI_PACKAGE
$I18N_PACKAGE"

manifest_hash() {
    awk -v n="$1" '$2 == n || $2 == "*" n { print tolower($1); exit }' "$SUMS_FILE"
}

verify_package() {
    pkg="$1"
    [ -f "$TMP/$pkg" ] && [ ! -L "$TMP/$pkg" ] || fail "下载结果不是普通文件: $pkg"
    want=$(manifest_hash "$pkg")
    case "$want" in
        ""|*[!0-9a-f]*) fail "SHA256SUMS 缺少或包含非法校验值: $pkg" ;;
    esac
    [ "${#want}" -eq 64 ] || fail "SHA256SUMS 校验值长度错误: $pkg"
    got=$(sha256sum "$TMP/$pkg" | awk '{ print tolower($1) }')
    [ "$want" = "$got" ] || fail "校验失败: $pkg（期望 $want，实际 $got）"
    echo "  [OK] $pkg"
}

echo "== 从 $BASE 下载并强制校验安装包（$REF） =="
for pkg in $PACKAGES; do
    echo "  -> $pkg"
    fetch "$BASE/$pkg" "$TMP/$pkg" || fail "下载失败: $pkg（架构 $ARCH，包格式 .$PKG_EXT；请确认发布清单包含该变体）"
    verify_package "$pkg"
done

echo "== 安装（$PKG_MGR，仅安装已校验的三个明确文件） =="
set -- "$TMP/$BACKEND_PACKAGE" "$TMP/$LUCI_PACKAGE" "$TMP/$I18N_PACKAGE"
if [ "$PKG_MGR" = "apk" ]; then
    apk add --allow-untrusted "$@"
else
    opkg install "$@"
fi

rm -f /tmp/luci-indexcache*
rm -rf /tmp/luci-modulecache
/etc/init.d/rpcd reload 2>/dev/null || true
/etc/init.d/uhttpd restart 2>/dev/null || true

echo ""
echo "安装完成。"
echo "打开 LuCI: 网络 -> GiWiFi 认证"
echo "首次安装默认不启动服务，请配置账号后打开“启用守护”。"
