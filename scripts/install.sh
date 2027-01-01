#!/bin/sh
# GiWiFi OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk）在线安装脚本。
#
# 后端自 1.0.0 起是静态 Go 二进制，因此 giwifi-portal 软件包按架构区分：
# 本脚本自动识别包管理器与设备架构，从 GitHub Release 标签对应的附件下载
# 原生命名的 giwifi-portal_<版本>-r<发布号>_<架构>.ipk（24.10）
# 或 giwifi-portal-<版本>-r<发布号>-<架构>.apk（25.12），同时安装 LuCI 与中文翻译包。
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
#   GIWIFI_REF=v1.0.0-rc1 指定 GitHub Release 标签（默认由包版本映射：_rcN 转为 -rcN）
#   GIWIFI_BASE=...     显式指定可信的 HTTPS 附件根地址（不再自动回退第三方）
#   GIWIFI_ARCH=...     强制指定 OpenWrt ARCH_PACKAGES 值（跳过自动识别）
#   GIWIFI_I18N_VERSION=... 覆盖翻译包版本（默认从 SHA256SUMS 读取实际版本）
#   GIWIFI_ALLOW_DOWNGRADE=1 显式允许以低版本覆盖已安装的高版本（默认拒绝降级）
set -eu

fail() {
    echo "[ERROR] $*" >&2
    exit 1
}

REPO="${GIWIFI_REPO:-zhz8888/luci-app-giwifi-portal}"
VERSION="${GIWIFI_VERSION:-1.0.0_rc1}"
RELEASE="${GIWIFI_RELEASE:-1}"
# OpenWrt apk 的包版本只接受下划线候选标识（如 1.0.0_rc1-r1），GitHub 标签保持常见的连字符写法
# （如 v1.0.0-rc1）。安装器仅对标签做此映射；发行附件名仍严格使用清单中的包版本。
TAG_VERSION=$(printf '%s' "$VERSION" | sed 's/_rc\([0-9][0-9]*\)$/-rc\1/')
REF="${GIWIFI_REF:-v$TAG_VERSION}"
I18N_VERSION="${GIWIFI_I18N_VERSION:-}"
I18N_PKG="luci-i18n-giwifi-portal-zh-cn"
APK_PUBLIC_KEY_ASSET="giwifi-apk-public-key.pem"
OPKG_PUBLIC_KEY_ASSET="giwifi-opkg-key-build.pub"
# 固定信任锚：与仓库 keys/ 中项目公钥文件的 SHA-256 一致。签名密钥轮换时
# 必须同步更新这两项；绝不信任只由同一可替换下载源提供的公钥。
APK_PUBLIC_KEY_SHA256='39a9057559efcf1311ebef3259f70b7ccc4858b3cc769128966f4046067a5b57'
OPKG_PUBLIC_KEY_SHA256='702ceeec6f10dbedd121b259782ef5075db8d2ae96d44b7e6eb8fcbeb79d3f94'
APK_KEYS_DIR="${GIWIFI_APK_KEYS_DIR:-/etc/apk/keys}"
# GitHub Release 的每个附件使用 /releases/download/<tag>/<asset>；GitHub 会重定向到对象存储。
DEFAULT_BASE="https://github.com/$REPO/releases/download/$REF"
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
  aarch64_cortex-a53        -> GOARCH=arm64
  aarch64_cortex-a72        -> GOARCH=arm64
  aarch64_cortex-a76        -> GOARCH=arm64
  arm_cortex-a7_neon-vfpv4  -> GOARCH=arm   GOARM=7
  arm_cortex-a9_vfpv3-d16   -> GOARCH=arm   GOARM=7
  arm_cortex-a15_neon-vfpv4 -> GOARCH=arm   GOARM=7
  mips_24kc                 -> GOARCH=mips   GOMIPS=softfloat
  mipsel_24kc               -> GOARCH=mipsle GOMIPS=softfloat
不在上表中的架构没有预编译包（.apk/.ipk）；可在该架构与版本（24.10.x/25.12.x）
的 OpenWrt SDK 中打包，或使用 scripts/build.sh / scripts/build.ps1 交叉编译后，
按 docs/CONFIGURATION.md 手动部署。
TABLE
}

# 把设备报告的架构名归一化到 OpenWrt ARCH_PACKAGES。
arch_normalize() {
    case "$1" in
        x86_64|amd64|x86-64|x64) echo x86_64 ;;
        aarch64_generic|aarch64|arm64) echo aarch64_generic ;;
        aarch64_cortex-a53) echo aarch64_cortex-a53 ;;
        aarch64_cortex-a72) echo aarch64_cortex-a72 ;;
        aarch64_cortex-a76) echo aarch64_cortex-a76 ;;
        arm_cortex-a7_neon-vfpv4|armv7l|armv7|armv8l) echo arm_cortex-a7_neon-vfpv4 ;;
        arm_cortex-a9_vfpv3-d16) echo arm_cortex-a9_vfpv3-d16 ;;
        arm_cortex-a15_neon-vfpv4) echo arm_cortex-a15_neon-vfpv4 ;;
        mips_24kc|mips|mips32) echo mips_24kc ;;
        mipsel_24kc|mipsel|mipsle|mips32el) echo mipsel_24kc ;;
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

# installed_version 读取已安装包的版本；查询成功但未安装时返回空串，
# 包管理器查询本身失败时返回非零，由调用方 fail closed。
# apk-tools 3 的 --manifest 输出稳定为“包名 版本”；opkg status 使用状态段落。
installed_version() {
    pkg="$1"
    if [ "$PKG_MGR" = "apk" ]; then
        # 查询全量已安装清单：包未安装时命令仍成功，仅 awk 无精确匹配。
        if ! query_output=$(apk list --installed --manifest 2>/dev/null); then
            return 1
        fi
        printf '%s\n' "$query_output" | awk -v p="$pkg" '$1 == p { print $2; exit }'
    else
        if ! query_output=$(opkg status 2>/dev/null); then
            return 1
        fi
        printf '%s\n' "$query_output" | awk -v p="$pkg" '
            BEGIN { RS=""; FS="\n" }
            {
                name = ""; version = ""; installed = 0
                for (i = 1; i <= NF; i++) {
                    if (index($i, "Package: ") == 1) name = substr($i, 10)
                    else if (index($i, "Version: ") == 1) version = substr($i, 10)
                    else if (index($i, "Status: ") == 1 && index($i, " installed") > 0) installed = 1
                }
                if (name == p && installed) { print version; exit }
            }'
    fi
}

# version_gt 比较本项目使用的 OpenWrt 包版本（可带 _rc1 等预发布后缀与 -r<数字> 发布号），
# left>right 返回 0。主版本数字相同时，正式版高于同版本候选版；同为候选版时按标识符规则
# 比较；最后比较发布号。例：1.0.0 > 1.0.0_rc2 > 1.0.0_rc1 > 1.0.0_beta1，与 apk version 语义一致。
version_gt() {
    awk -v a="$1" -v b="$2" '
        BEGIN {
            a_rev = 0; b_rev = 0
            if (match(a, /-r[0-9]+$/)) { a_rev = substr(a, RSTART + 2, RLENGTH - 2) + 0; a = substr(a, 1, RSTART - 1) }
            if (match(b, /-r[0-9]+$/)) { b_rev = substr(b, RSTART + 2, RLENGTH - 2) + 0; b = substr(b, 1, RSTART - 1) }
            a_pre = ""; b_pre = ""
            # OpenWrt apk 用下划线引入候选标识；同时识别连字符兼容外部或旧式版本字符串。
            a_pos = index(a, "_"); b_pos = index(b, "_")
            a_dash = index(a, "-"); b_dash = index(b, "-")
            if (a_dash > 0 && (a_pos == 0 || a_dash < a_pos)) a_pos = a_dash
            if (b_dash > 0 && (b_pos == 0 || b_dash < b_pos)) b_pos = b_dash
            if (a_pos > 0) { a_pre = substr(a, a_pos + 1); a = substr(a, 1, a_pos - 1) }
            if (b_pos > 0) { b_pre = substr(b, b_pos + 1); b = substr(b, 1, b_pos - 1) }
            na = split(a, A, "."); nb = split(b, B, ".")
            n = (na > nb ? na : nb)
            for (i = 1; i <= n; i++) {
                av = (i <= na ? A[i] + 0 : 0); bv = (i <= nb ? B[i] + 0 : 0)
                if (av > bv) exit 0
                if (av < bv) exit 1
            }
            # 主版本相同：没有预发布后缀的正式版高于同版本候选版。
            if (a_pre == "" && b_pre != "") exit 0
            if (a_pre != "" && b_pre == "") exit 1
            if (a_pre != "" || b_pre != "") {
                na = split(a_pre, A, "."); nb = split(b_pre, B, ".")
                n = (na > nb ? na : nb)
                for (i = 1; i <= n; i++) {
                    if (i > na) exit 1
                    if (i > nb) exit 0
                    x = A[i]; y = B[i]
                    if (x == y) continue
                    nx = (x ~ /^[0-9]+$/); ny = (y ~ /^[0-9]+$/)
                    if (nx && ny) exit (x + 0 > y + 0 ? 0 : 1)
                    # 纯数字标识符优先级低于含字母的标识符。
                    if (nx != ny) exit (nx ? 1 : 0)
                    exit (x > y ? 0 : 1)
                }
            }
            exit (a_rev > b_rev ? 0 : 1)
        }' </dev/null
}

# check_downgrade 将已安装版本高于目标的包记录到 DOWNGRADES；显式允许时仅警告。
check_downgrade() {
    pkg="$1"; want="$2"
    if have=$(installed_version "$pkg"); then
        have=$(printf '%s' "$have" | tr -d '\r\n')
    else
        fail "无法查询 $pkg 的已安装版本，不能确认是否降级，已拒绝安装。"
    fi
    [ -n "$have" ] || return 0
    if version_gt "$have" "$want"; then
        if [ "${GIWIFI_ALLOW_DOWNGRADE:-0}" = "1" ]; then
            echo "[WARN] $pkg 已安装 $have 高于目标 $want，因 GIWIFI_ALLOW_DOWNGRADE=1 继续降级" >&2
        else
            DOWNGRADES="${DOWNGRADES:+$DOWNGRADES；}$pkg 已安装 $have，目标 $want"
        fi
    fi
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
validate_token GIWIFI_REF "$REF"
echo "== 设备架构: $ARCH（包管理器: $PKG_MGR，格式: .$PKG_EXT） =="

# 两代包管理器使用各自的原生文件名：IPK 保留下划线格式，APK 为后端追加架构后缀。
if [ "$PKG_MGR" = "apk" ]; then
    I18N_PREFIX="${I18N_PKG}-"
    I18N_SUFFIX=".apk"
    BACKEND_PACKAGE="giwifi-portal-$VERSION-r$RELEASE-$ARCH.apk"
    LUCI_PACKAGE="luci-app-giwifi-portal-$VERSION-r$RELEASE.apk"
else
    I18N_PREFIX="${I18N_PKG}_"
    I18N_SUFFIX="_all.ipk"
    BACKEND_PACKAGE="giwifi-portal_${VERSION}-r${RELEASE}_${ARCH}.ipk"
    LUCI_PACKAGE="luci-app-giwifi-portal_${VERSION}-r${RELEASE}_all.ipk"
fi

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
    fail "无法下载 SHA256SUMS（Release $REF 尚未发布或缺少附件），拒绝在未校验的情况下安装。"
fi
[ -s "$SUMS_FILE" ] || fail "SHA256SUMS 为空或无效。"

if [ -z "$I18N_VERSION" ]; then
    i18n_names=$(awk -v prefix="$I18N_PREFIX" -v suffix="$I18N_SUFFIX" '
        NF >= 2 {
            n = $2
            sub(/^\*/, "", n)
            if (length(n) > length(prefix) + length(suffix) &&
                substr(n, 1, length(prefix)) == prefix &&
                substr(n, length(n) - length(suffix) + 1) == suffix)
                print n
        }' "$SUMS_FILE")
    i18n_count=$(printf '%s\n' "$i18n_names" | awk 'NF { n++ } END { print n + 0 }')
    [ "$i18n_count" = "1" ] || fail "SHA256SUMS 中应恰有一个 ${I18N_PREFIX}*${I18N_SUFFIX} 翻译包，实际 $i18n_count 个。"
    I18N_VERSION=${i18n_names#"$I18N_PREFIX"}
    I18N_VERSION=${I18N_VERSION%"$I18N_SUFFIX"}
fi
validate_token GIWIFI_I18N_VERSION "$I18N_VERSION"
I18N_PACKAGE="${I18N_PREFIX}${I18N_VERSION}${I18N_SUFFIX}"

# 防降级：在任何安装动作前比较三个包的已装版本；默认拒绝，管理员可显式覆盖。
DOWNGRADES=""
check_downgrade "giwifi-portal" "$VERSION-r$RELEASE"
check_downgrade "luci-app-giwifi-portal" "$VERSION-r$RELEASE"
check_downgrade "$I18N_PKG" "$I18N_VERSION"
if [ -n "$DOWNGRADES" ]; then
    fail "检测到已安装版本高于本次目标，已拒绝降级：$DOWNGRADES。如确需降级，请显式设置 GIWIFI_ALLOW_DOWNGRADE=1 后重试。"
fi

PACKAGES="$BACKEND_PACKAGE
$LUCI_PACKAGE
$I18N_PACKAGE"

manifest_hash() {
    awk -v n="$1" '$2 == n || $2 == "*" n { print tolower($1); exit }' "$SUMS_FILE"
}

verify_file() {
    file="$1"; name="$2"
    [ -f "$file" ] && [ ! -L "$file" ] || fail "下载结果不是普通文件: $name"
    want=$(manifest_hash "$name")
    case "$want" in
        ""|*[!0-9a-f]*) fail "SHA256SUMS 缺少或包含非法校验值: $name" ;;
    esac
    [ "${#want}" -eq 64 ] || fail "SHA256SUMS 校验值长度错误: $name"
    got=$(sha256sum "$file" | awk '{ print tolower($1) }')
    [ "$want" = "$got" ] || fail "校验失败: $name（期望 $want，实际 $got）"
    echo "  [OK] $name"
}

verify_package() {
    pkg="$1"
    verify_file "$TMP/$pkg" "$pkg"
}

# verify_pinned_public_key 将下载公钥与脚本内固定 SHA-256 比较，防止同时替换
# 清单、公钥和签名来伪造整个信任链。
verify_pinned_public_key() {
    pkey_file="$1"; pkey_name="$2"; pkey_expected="$3"
    [ -f "$pkey_file" ] && [ ! -L "$pkey_file" ] || fail "下载的公钥不是普通文件: $pkey_name"
    pkey_got=$(sha256sum "$pkey_file" | awk '{ print tolower($1) }')
    [ "$pkey_got" = "$pkey_expected" ] || fail "项目公钥固定指纹不匹配: $pkey_name（期望 $pkey_expected，实际 $pkey_got），拒绝信任该来源。"
    echo "  [OK] 项目公钥固定指纹: $pkey_name"
}

# 下载并校验某个发布附件；附件也必须列入 SHA256SUMS。
fetch_asset() {
    rel="$1"; local_name="$2"
    fetch "$BASE/$rel" "$TMP/$local_name" || fail "下载失败: $rel"
    verify_file "$TMP/$local_name" "$rel"
}

# opkg_index_field 从已通过 usign 验证的 Packages 索引中读取指定 IPK 的字段值。
opkg_index_field() {
    awk -v target="$1" -v field="$2" '
        BEGIN { RS=""; FS="\n" }
        {
            filename = ""; value = ""
            for (i = 1; i <= NF; i++) {
                line = $i
                if (index(line, "Filename: ") == 1) filename = substr(line, 11)
                else if (index(line, field ": ") == 1) value = substr(line, length(field) + 3)
            }
            if (filename == target) { print value; exit }
        }' "$TMP/Packages"
}

verify_opkg_signed_entry() {
    pkg="$1"
    idx_sha=$(opkg_index_field "$pkg" "SHA256sum")
    idx_size=$(opkg_index_field "$pkg" "Size" | tr -d ' \r\n')
    manifest_sha=$(manifest_hash "$pkg")
    actual_size=$(wc -c < "$TMP/$pkg" | tr -d ' \r\n')
    idx_sha=$(printf '%s' "$idx_sha" | tr 'A-F' 'a-f')
    case "$idx_sha" in
        ""|*[!0-9a-f]*) fail "已签 opkg 索引缺少或包含非法 SHA256sum: $pkg" ;;
    esac
    [ "${#idx_sha}" -eq 64 ] || fail "已签 opkg 索引 SHA256sum 非法: $pkg"
    [ "$idx_sha" = "$manifest_sha" ] || fail "已签 opkg 索引与 SHA256SUMS 不一致: $pkg"
    [ "$idx_size" = "$actual_size" ] || fail "已签 opkg 索引大小不匹配: $pkg（索引 $idx_size，实际 $actual_size）"
    echo "  [OK] opkg 已签索引匹配: $pkg"
}

echo "== 从 $BASE 下载并强制校验安装包（$REF） =="
for pkg in $PACKAGES; do
    echo "  -> $pkg"
    fetch "$BASE/$pkg" "$TMP/$pkg" || fail "下载失败: $pkg（架构 $ARCH，包格式 .$PKG_EXT；请确认 Release $REF 包含该变体）"
    verify_package "$pkg"
done

if [ "$PKG_MGR" = "apk" ]; then
    echo "== 验证 APK 原生签名（项目公钥） =="
    fetch_asset "$APK_PUBLIC_KEY_ASSET" "apk-public-key.pem"
    verify_pinned_public_key "$TMP/apk-public-key.pem" "$APK_PUBLIC_KEY_ASSET" "$APK_PUBLIC_KEY_SHA256"
    APK_TRUST_DIR="$TMP/apk-trust"
    mkdir -p "$APK_TRUST_DIR"
    cp "$TMP/apk-public-key.pem" "$APK_TRUST_DIR/public-key.pem"
    for pkg in $PACKAGES; do
        apk verify --keys-dir "$APK_TRUST_DIR" "$TMP/$pkg" >/dev/null 2>&1 || fail "APK 原生签名验证失败: $pkg"
        echo "  [OK] APK 签名: $pkg"
    done
else
    echo "== 验证 opkg 已签软件源索引（项目公钥） =="
    command -v usign >/dev/null 2>&1 || fail "opkg 原生验签需要 usign 工具；请先从 OpenWrt 官方软件源安装 usign 后重试。"
    fetch_asset "Packages" "Packages"
    fetch_asset "Packages.sig" "Packages.sig"
    fetch_asset "$OPKG_PUBLIC_KEY_ASSET" "opkg-key-build.pub"
    verify_pinned_public_key "$TMP/opkg-key-build.pub" "$OPKG_PUBLIC_KEY_ASSET" "$OPKG_PUBLIC_KEY_SHA256"
    usign -V -m "$TMP/Packages" -p "$TMP/opkg-key-build.pub" -x "$TMP/Packages.sig" >/dev/null 2>&1 || fail "opkg Packages.sig 原生签名验证失败。"
    echo "  [OK] opkg Packages.sig 签名与项目公钥匹配"
    for pkg in $PACKAGES; do
        verify_opkg_signed_entry "$pkg"
    done
fi

echo "== 安装（$PKG_MGR，仅安装已校验并完成原生验签的三个明确文件） =="
set -- "$TMP/$BACKEND_PACKAGE" "$TMP/$LUCI_PACKAGE" "$TMP/$I18N_PACKAGE"
if [ "$PKG_MGR" = "apk" ]; then
    # 安装项目公钥后不带 --allow-untrusted，由 apk 使用项目公钥校验签名。
    mkdir -p "$APK_KEYS_DIR"
    cp "$TMP/apk-public-key.pem" "$APK_KEYS_DIR/giwifi-portal.pem"
    chmod 0644 "$APK_KEYS_DIR/giwifi-portal.pem"
    apk add "$@"
else
    # IPK 字节不可改；三包已逐一核对至经项目公钥验证的 Packages 签名索引。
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
