#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""生成中文版 GitHub Release 发布说明。

脚本仅使用 Python 标准库，默认从环境变量 PKG_VERSION、PKG_RELEASE 与
ARCH_LIST 读取发布参数（与 release.yml 共享同一组设置）。环境变量未设置时，
版本与发布号回退到 openwrt/Makefile，架构列表回退到下方内置的受支持架构表。
"""

import argparse
import os
import re
import sys
from pathlib import Path

ROOT_DIR = Path(__file__).resolve().parent.parent.parent
BACKEND_MAKEFILE = ROOT_DIR / "openwrt" / "Makefile"
REPOSITORY_URL = "https://github.com/zhz8888/luci-app-giwifi-portal"
DOCS_URL = REPOSITORY_URL + "/blob/main/docs"

# OpenWrt ARCH_PACKAGES 与 Go 交叉编译参数的对应关系。
ARCH_MATRIX = {
    "x86_64": ("amd64", "`amd64 v1` 基线"),
    "aarch64_generic": ("arm64", "`ARMv8.0` 基线"),
    "arm_cortex-a7_neon-vfpv4": ("arm", "`GOARM=7`"),
    "mipsel_24kc": ("mipsle", "`GOMIPS=softfloat`"),
    "mips64el_mips64r2": ("mips64le", "`GOMIPS64=hardfloat`"),
}

_IDENTIFIER_RE = re.compile(r"[0-9A-Za-z][0-9A-Za-z._+~-]*")


def _read_makefile_value(field):
    """从后端 OpenWrt Makefile 读取版本或发布号字段。"""
    text = BACKEND_MAKEFILE.read_text(encoding="utf-8")
    pattern = r"^%s\s*:?=\s*(\S+)\s*$" % re.escape(field)
    match = re.search(pattern, text, re.MULTILINE)
    if match is None:
        raise ValueError("无法从 openwrt/Makefile 读取 %s" % field)
    return match.group(1)


def _pick(cli_value, env_name, fallback):
    """按命令行、环境变量、默认值的顺序确定一个发布参数。"""
    if cli_value is not None and cli_value.strip():
        return cli_value.strip()
    env_value = os.environ.get(env_name, "").strip()
    if env_value:
        return env_value
    return fallback()


def _validate_identifier(label, value):
    """限制会写入 Markdown 与安装命令的版本号、发布号字符集。"""
    if not _IDENTIFIER_RE.fullmatch(value):
        raise ValueError("%s 含有不支持的字符：%r" % (label, value))
    return value


def resolve_architectures(raw):
    """解析架构列表；raw 为 None 时使用全部受支持架构。"""
    if raw is None:
        return list(ARCH_MATRIX)
    architectures = raw.split()
    if not architectures:
        raise ValueError("ARCH_LIST 不能为空")
    unknown = [arch for arch in architectures if arch not in ARCH_MATRIX]
    if unknown:
        raise ValueError("ARCH_LIST 包含不支持的架构：%s" % "、".join(unknown))
    duplicates = sorted({arch for arch in architectures if architectures.count(arch) > 1})
    if duplicates:
        raise ValueError("ARCH_LIST 包含重复的架构：%s" % "、".join(duplicates))
    return architectures


def render_release_notes(version, release, architectures):
    """渲染中文 Release 发布说明，返回以 LF 结尾的 Markdown 文本。"""
    version = _validate_identifier("PKG_VERSION", version.strip())
    release = _validate_identifier("PKG_RELEASE", release.strip())
    architectures = resolve_architectures(" ".join(architectures))
    full_version = "%s-r%s" % (version, release)
    # OpenWrt apk 包版本用下划线表达候选后缀（如 1.0.0_rc1-r1），GitHub 标签按常见写法显示为 v1.0.0-rc1；
    # 发布附件名仍严格使用实际包版本，避免安装器按清单找不到文件。
    tag_version = version.split("+", 1)[0].replace("_", "-")
    tag = "v%s" % tag_version
    prerelease = "-" in tag_version
    final_tag = "v%s" % tag_version.split("-", 1)[0]
    heading = "候选版发布说明" if prerelease else "发布说明"

    lines = [
        "# GiWiFi LuCI %s %s" % (tag, heading),
        "",
        "本版本为 GiWiFi 校园网自动认证插件，同时支持 **OpenWrt 24.10.x（opkg/ipk）** 与 **OpenWrt 25.12.x（apk）**，当前发布号为 **%s**。" % full_version,
        "",
    ]
    if prerelease:
        lines.extend([
            "> **候选版（Pre-release）声明**：`%s` 是正式版 `%s` 的发布候选，不是正式稳定版。它用于验证构建、签名、安装和升级流程，并供真实设备与真实校园网环境独立验收；在正式版发布前请不要将其作为生产环境的稳定版本。该 GitHub Release 会被标记为预发布，不会被设为 Latest 正式版。" % (tag, final_tag),
            "",
            "本次候选版仍需独立完成真实设备兼容性与稳定性验收；通过后再以同一代码基线发布正式版。",
            "",
        ])
    lines.extend([
        "## 版本亮点",
        "",
        "- 后端采用纯 Go 静态二进制（`CGO_ENABLED=0`、`GOOS=linux`），无需 Python 运行时，也不依赖 OpenSSL。",
        "- 同一套 UCI 配置、命令行工具与 LuCI 界面同时兼容 OpenWrt 24.10.x 与 25.12.x。",
        "- 运行期仅依赖 `ip-full`（原生 ECMP 多路径路由）与 `ca-bundle`（TLS 证书信任库）。",
        "- **原生签名发布**：APK 使用项目 ECDSA P-256 密钥重签并逐包验签；opkg 软件源索引由项目 usign 密钥签名并在安装前校验；在线安装器强制 HTTPS 与完整 SHA256，并默认拒绝降级。",
        "",
        "## 发布包清单",
        "",
        "- **后端程序**（每个架构分别提供 `.apk` 与 `.ipk`，请按设备架构选择）：",
    ])
    for arch in architectures:
        lines.append("  - `giwifi-portal-%s-%s.apk`（OpenWrt 25.12.x，apk）" % (full_version, arch))
        lines.append("  - `giwifi-portal-%s-%s.ipk`（OpenWrt 24.10.x，opkg）" % (full_version, arch))
    lines.extend([
        "- **LuCI 管理界面**（`noarch`，两代包格式各一个）：",
        "  - `luci-app-giwifi-portal-%s.apk`（OpenWrt 25.12.x，apk）" % full_version,
        "  - `luci-app-giwifi-portal-%s.ipk`（OpenWrt 24.10.x，opkg）" % full_version,
        "- **LuCI 简体中文语言包**（`noarch`）：",
        "  - `luci-i18n-giwifi-*.apk`（OpenWrt 25.12.x，apk）",
        "  - `luci-i18n-giwifi-*.ipk`（OpenWrt 24.10.x，opkg）",
        "- **源码包**：`luci-app-giwifi-portal-%s.zip`" % version,
        "- **校验和清单**：`SHA256SUMS`",
        "- **原生签名材料**：`Packages`、`Packages.gz`、`Packages.sig`（opkg 已签索引），以及 `giwifi-apk-public-key.pem`、`giwifi-opkg-key-build.pub` 两个项目公钥",
        "",
        "## 架构对应关系",
        "",
        "| OpenWrt `ARCH_PACKAGES` | Go `GOARCH` | 额外构建变量 |",
        "|:---|:---|:---|",
    ])
    for arch in architectures:
        goarch, extra = ARCH_MATRIX[arch]
        lines.append("| `%s` | `%s` | %s |" % (arch, goarch, extra))
    lines.extend([
        "",
        "> 未列出的 OpenWrt 架构不提供预编译包。请在对应版本（24.10.x 或 25.12.x）的 SDK 中自行构建，或使用 `scripts/build.sh`、`scripts/build.ps1` 交叉编译后手动安装；具体步骤见下文文档链接。",
        "",
        "## 安装方法",
        "",
        "### OpenWrt 25.12.x（apk）",
        "",
        "进入发布包所在目录，将 `<arch>` 替换为设备实际的 `ARCH_PACKAGES`（例如 `x86_64`）。先导入随发布包提供的项目 APK 公钥，再按原生信任链安装（无需 `--allow-untrusted`）：",
        "",
        "```sh",
        "mkdir -p /etc/apk/keys",
        "cp ./giwifi-apk-public-key.pem /etc/apk/keys/giwifi-portal.pem",
        "apk add \\",
        "  ./giwifi-portal-%s-<arch>.apk \\" % full_version,
        "  ./luci-app-giwifi-portal-%s.apk \\" % full_version,
        "  ./luci-i18n-giwifi-*.apk",
        "```",
        "",
        "### OpenWrt 24.10.x（opkg）",
        "",
        "进入发布包所在目录，将 `<arch>` 替换为设备实际的 `ARCH_PACKAGES`（例如 `x86_64`）。先核对公钥指纹并用 `usign` 验证已签 `Packages` 索引：",
        "",
        "```sh",
        "usign -F -p ./giwifi-opkg-key-build.pub",
        "usign -V -m ./Packages -p ./giwifi-opkg-key-build.pub -x ./Packages.sig",
        "opkg install \\",
        "  ./giwifi-portal-%s-<arch>.ipk \\" % full_version,
        "  ./luci-app-giwifi-portal-%s.ipk \\" % full_version,
        "  ./luci-i18n-giwifi-*.ipk",
        "```",
        "",
        "也可以使用仓库的 `scripts/install.sh`；该脚本自动识别包管理器（`apk` / `opkg`）与设备架构，默认从本 GitHub Release 标签 `v%s` 的附件下载并强制校验 `SHA256SUMS`，使用项目公钥验证 APK 签名或 opkg 已签索引、默认拒绝降级，然后安装对应的发布包。" % version,
        "",
        "## 文档",
        "",
        "- [项目说明与使用指南](%s#readme)" % REPOSITORY_URL,
        "- [安装、配置与使用](%s/CONFIGURATION.md)" % DOCS_URL,
        "- [构建、测试与发布](%s/BUILDING.md)" % DOCS_URL,
        "- [故障排查、安全与限制](%s/TROUBLESHOOTING.md)" % DOCS_URL,
        "",
        "## 安装前校验",
        "",
        "请先使用 `SHA256SUMS` 校验下载的发布包、公钥、签名索引与源码包，确认文件完整无误后再安装：",
        "",
        "```sh",
        "sha256sum -c SHA256SUMS",
        "```",
        "",
    ])
    return "\n".join(lines)


def _build_parser():
    parser = argparse.ArgumentParser(
        description="生成中文版 GitHub Release 发布说明（仅使用 Python 标准库）。",
    )
    parser.add_argument(
        "--pkg-version",
        default=None,
        help="包版本；默认读取 PKG_VERSION 环境变量或 openwrt/Makefile",
    )
    parser.add_argument(
        "--pkg-release",
        default=None,
        help="发布号；默认读取 PKG_RELEASE 环境变量或 openwrt/Makefile",
    )
    parser.add_argument(
        "--arch-list",
        default=None,
        help="空格分隔的 OpenWrt 架构列表；默认读取 ARCH_LIST 环境变量",
    )
    parser.add_argument(
        "--output",
        default=None,
        help="输出文件路径（UTF-8、LF）；省略时仅输出到标准输出",
    )
    return parser


def main(argv=None):
    args = _build_parser().parse_args(argv)
    try:
        # 工作流使用 GIWIFI_ 前缀避免覆盖 SDK 第三方 Makefile 的 PKG_VERSION；无前缀旧变量仅作兼容回退。
        version = _pick(
            args.pkg_version,
            "GIWIFI_PKG_VERSION",
            lambda: _pick(None, "PKG_VERSION", lambda: _read_makefile_value("PKG_VERSION")),
        )
        release = _pick(
            args.pkg_release,
            "GIWIFI_PKG_RELEASE",
            lambda: _pick(None, "PKG_RELEASE", lambda: _read_makefile_value("PKG_RELEASE")),
        )
        if args.arch_list is not None:
            raw_architectures = args.arch_list
        else:
            env_architectures = (os.environ.get("GIWIFI_ARCH_LIST") or os.environ.get("ARCH_LIST") or "").strip()
            raw_architectures = env_architectures or None
        architectures = resolve_architectures(raw_architectures)
        notes = render_release_notes(version, release, architectures)
        if args.output:
            output_path = Path(args.output)
            output_path.parent.mkdir(parents=True, exist_ok=True)
            output_path.write_bytes(notes.encode("utf-8"))
    except (OSError, ValueError) as exc:
        print("生成发布说明失败：%s" % exc, file=sys.stderr)
        return 1
    if hasattr(sys.stdout, "reconfigure"):
        sys.stdout.reconfigure(encoding="utf-8", newline="\n")
    sys.stdout.write(notes)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
