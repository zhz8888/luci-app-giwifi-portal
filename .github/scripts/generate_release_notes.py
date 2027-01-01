#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""生成中文单语 GitHub Release 发布说明。

正文对齐参考项目 dsh-android-emulator-helper 的中文 Release 版式：一句中文摘要标题、
概述段，以及“本版包含 / 相较上一版的变化 / 安装 / 验证 / 发布产物”五个固定分区；
只写中文，不生成英文镜像或双语分隔线。

脚本仅使用 Python 标准库，默认读取 GIWIFI_PKG_VERSION、GIWIFI_PKG_RELEASE 与
GIWIFI_ARCH_LIST（兼容旧的无前缀变量）。未设置时版本与发布号回退到 openwrt/Makefile，
架构列表回退到内置支持矩阵；传入 --artifacts-dir 时输出实际 i18n 附件名并核对完整矩阵。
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
    "aarch64_generic": ("arm64", "`GOARM64=v8.0`"),
    "aarch64_cortex-a53": ("arm64", "`GOARM64=v8.0`"),
    "aarch64_cortex-a72": ("arm64", "`GOARM64=v8.0`"),
    "aarch64_cortex-a76": ("arm64", "`GOARM64=v8.2`"),
    "arm_cortex-a7_neon-vfpv4": ("arm", "`GOARM=7`"),
    "arm_cortex-a9_vfpv3-d16": ("arm", "`GOARM=7`"),
    "arm_cortex-a15_neon-vfpv4": ("arm", "`GOARM=7`"),
    "mips_24kc": ("mips", "`GOMIPS=softfloat`"),
    "mipsel_24kc": ("mipsle", "`GOMIPS=softfloat`"),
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


I18N_PACKAGE = "luci-i18n-giwifi-portal-zh-cn"

# Release 中文标题副标题与各版本“相较……”小节的内容。正文固定使用中文单语五分区，
# 对齐参考项目 zhz8888/dsh-android-emulator-helper 的中文 Release 版式，不生成英文镜像。
_RELEASE_TAGLINES = {
    "v1.0.0-rc1": "纯 Go 认证后端、原生 ECMP 与双格式签名发布进入候选验收",
    "v1.0.0": "纯 Go 认证后端、原生 ECMP 与双格式签名发布正式交付",
}


def _release_base_tag(version):
    """把 OpenWrt 包版本映射为 GitHub 标签；包版本下划线候选标识还原为连字符。"""
    tag_version = version.split("+", 1)[0].replace("_", "-")
    return "v%s" % tag_version


def _load_artifact_names(directory):
    """读取发布目录中的实际附件名，供发布说明输出精确的 i18n 文件名并核对清单完整性。

    build_release_artifacts.py 会在同一目录写入隐藏的 .giwifi-release-artifacts.json 归属标记，
    它不是对外发布的 Release 附件；只统计可见的普通文件，避免把构建元数据误判为多余附件。
    """
    path = Path(directory).expanduser()
    if not path.is_dir():
        raise ValueError("发布产物目录不存在：%s" % path)
    return sorted(item.name for item in path.iterdir() if item.is_file() and not item.name.startswith("."))


def _resolve_i18n_names(artifact_names, full_version, version, release, architectures):
    """返回 (APK 名, IPK 名, 预期附件总数)；无实际目录时用通配名并保留附件矩阵计数。"""
    fallback_apk = I18N_PACKAGE + "-*.apk"
    fallback_ipk = I18N_PACKAGE + "_*_all.ipk"
    expected_base = []
    for arch in architectures:
        expected_base.append("giwifi-portal-%s-%s.apk" % (full_version, arch))
        expected_base.append("giwifi-portal_%s_%s.ipk" % (full_version, arch))
    expected_base.extend([
        "luci-app-giwifi-portal-%s.apk" % full_version,
        "luci-app-giwifi-portal_%s_all.ipk" % full_version,
        "luci-app-giwifi-portal-%s.zip" % version,
        "Packages", "Packages.gz", "Packages.sig",
        "giwifi-apk-public-key.pem", "giwifi-opkg-key-build.pub", "SHA256SUMS",
    ])
    if artifact_names is None:
        return fallback_apk, fallback_ipk, len(expected_base) + 2
    names = set(artifact_names)
    i18n_apk = sorted(n for n in names if n.startswith(I18N_PACKAGE + "-") and n.endswith(".apk"))
    i18n_ipk = sorted(n for n in names if n.startswith(I18N_PACKAGE + "_") and n.endswith("_all.ipk"))
    if len(i18n_apk) != 1 or len(i18n_ipk) != 1:
        raise ValueError("发布产物应各包含唯一的中文翻译 APK 与 IPK；实际为 %d / %d 个" % (len(i18n_apk), len(i18n_ipk)))
    expected = set(expected_base) | set(i18n_apk) | set(i18n_ipk)
    missing = sorted(expected - names)
    unexpected = sorted(names - expected)
    if missing or unexpected:
        raise ValueError("发布产物与发布矩阵不一致；缺少=%s，多余=%s" % ("、".join(missing) or "无", "、".join(unexpected) or "无"))
    return i18n_apk[0], i18n_ipk[0], len(expected)


def render_release_notes(version, release, architectures, artifact_names=None):
    """渲染中文单语 Release 正文，返回以 LF 结尾的 Markdown 文本。

    格式固定为一个 "## vX — 一句摘要" 标题、概述段与五个 "###" 小节：
    本版包含、相较上一版的变化、安装、验证、发布产物。候选版另带预发布声明。
    """
    version = _validate_identifier("PKG_VERSION", version.strip())
    release = _validate_identifier("PKG_RELEASE", release.strip())
    architectures = resolve_architectures(" ".join(architectures))
    full_version = "%s-r%s" % (version, release)
    tag = _release_base_tag(version)
    prerelease = "-" in tag[1:]
    final_tag = "v%s" % tag[1:].split("-", 1)[0]
    i18n_apk, i18n_ipk, asset_count = _resolve_i18n_names(
        artifact_names, full_version, version, release, architectures)
    tagline = _RELEASE_TAGLINES.get(tag)
    if tagline is None:
        tagline = "候选版进入构建、安装与验收流程" if prerelease else "版本更新、原生包与签名发布"

    lines = [
        "## %s — %s" % (tag, tagline),
        "",
        "本%s将 GiWiFi 校园网自动认证插件以纯 Go 后端和原生 LuCI 中文界面交付，同时支持 **OpenWrt 24.10.x（opkg/ipk）** 与 **OpenWrt 25.12.x（apk）**；当前发布号为 **%s**，后端与 LuCI 包覆盖下文列出的 %d 个架构。" % ("候选版" if prerelease else "版本", full_version, len(architectures)),
        "",
    ]
    if prerelease:
        lines.extend([
            "> **候选版（Pre-release）声明**：%s 是正式版 %s 的发布候选，不是正式稳定版。它用于验证构建、签名、安装和升级流程，并供真实设备与真实校园网环境独立验收；在正式版发布前请不要将其作为生产环境的稳定版本。该 GitHub Release 会被标记为预发布，不会被设为 Latest 正式版。" % (tag, final_tag),
            "",
            "候选版仍需独立完成真实设备兼容性与稳定性验收；通过后再以同一代码基线发布正式版。",
            "",
        ])
    lines.extend([
        "### 本版包含",
        "",
        "- **纯 Go 静态后端。** 后端仅使用 Go 标准库，以 `CGO_ENABLED=0`、`GOOS=linux` 编译架构相关的静态二进制，无需路由器上的 Python 运行时，也不依赖 OpenSSL。",
        "- **认证守护与多 WAN 能力。** 支持自动认证与掉线重登、指数退避与热点共享/配额耗尽类长退避、多账号独立绑定 WAN、在绑定冲突或设备数超限时可选自动换绑、定时重登与接口重启，以及终端 UA 预设/自定义和 UA3F 同步。",
        "- **原生 ECMP 与精简运行期依赖。** 多账号绑定不同 WAN 时由原生 `giwifi-policy` 管理带自有标记的 ECMP 默认路由，不依赖 mwan3；运行期仅需 `ip-full`（multipath 路由）与 `ca-bundle`（TLS 证书信任库）。",
        "- **双 OpenWrt 版本与目标架构矩阵。** 同一套 UCI 配置、命令行工具与 LuCI 界面同时兼容 OpenWrt 24.10.x 与 25.12.x；Go 后端提供各架构独立的 `.ipk` 与 `.apk`（IPK 保留下划线原生名，APK 采用连字符并在包名附加 `-<arch>` 后缀），LuCI 与简体中文语言包为 `noarch`。",
        "- **LuCI 中文管理界面。** 提供运行状态、账号管理、在线登录/停止、定时设置与认证日志查看，保存并应用后由 procd 自动重载服务。",
        "- **原生签名发布与安全安装。** APK 使用项目 ECDSA P-256 密钥重签并逐包验签；opkg 软件源索引由项目 usign 密钥签名并在安装前校验；在线安装器强制 HTTPS 与完整 SHA256，并默认拒绝降级。",
        "",
        "### 相较初始实现的变化" if tag == "v1.0.0-rc1" else ("### 相较 v1.0.0-rc1 的变化" if tag == "v1.0.0" else "### 相较上一版的变化"),
        "",
    ])
    if tag == "v1.0.0-rc1":
        lines.append("这是本项目首个对外发布的候选版，没有更早的公开 Release 可直接比较。相较初始实现，后续开发补齐了原生 OpenWrt 签名与安装器信任链，修复了重登触发与队列并发、认证日志隐私与裁剪、Portal 状态数值和原始文本边界、ECMP 策略路由归属与哈希策略生命周期、LuCI 动态三层接口与已保存绑定保护等问题，并统一了发布产物命名与校验。本候选版将上述改动冻结为同一个 1.0.0 基线；正式稳定版需在独立实机验收通过后另行发布。")
    elif tag == "v1.0.0":
        lines.append("v1.0.0 为正式稳定版本，沿用 1.0.0 基线的功能范围、安装方式与原生签名信任链；包版本使用不带后缀的 1.0.0-r1，并移除预发布标记，不再显示预览声明。")
    else:
        lines.append("相较上一版，本次以发布号 %s 更新版本元数据并重新构建、签名；实际功能与修复范围以对应标签的提交记录和发布产物为准。" % full_version)
    lines.extend([
        "",
        "### 安装",
        "",
        "发布产物同时覆盖两代 OpenWrt，请按设备系统与架构选择对应包格式。先进入下载目录，将下方 `<arch>` 替换为设备实际的 `ARCH_PACKAGES`（例如 `x86_64`）。",
        "",
        "**OpenWrt 25.12.x（apk）**",
        "",
        "导入随发布提供的项目 APK 公钥后按原生信任链安装，无需 `--allow-untrusted`：",
        "",
        "```sh",
        "mkdir -p /etc/apk/keys",
        "cp ./giwifi-apk-public-key.pem /etc/apk/keys/giwifi-portal.pem",
        "apk add \\",
        "  ./giwifi-portal-%s-<arch>.apk \\" % full_version,
        "  ./luci-app-giwifi-portal-%s.apk \\" % full_version,
        "  ./%s" % i18n_apk,
        "```",
        "",
        "**OpenWrt 24.10.x（opkg）**",
        "",
        "先核对公钥指纹并用 `usign` 验证已签 `Packages` 索引，再安装匹配架构的后端、LuCI 界面与中文语言包：",
        "",
        "```sh",
        "usign -F -p ./giwifi-opkg-key-build.pub",
        "usign -V -m ./Packages -p ./giwifi-opkg-key-build.pub -x ./Packages.sig",
        "opkg install \\",
        "  ./giwifi-portal_%s_<arch>.ipk \\" % full_version,
        "  ./luci-app-giwifi-portal_%s_all.ipk \\" % full_version,
        "  ./%s" % i18n_ipk,
        "```",
        "",
        "**在线安装脚本。** 也可使用仓库的 `scripts/install.sh`：脚本自动识别 apk/opkg 与设备架构，默认从本 GitHub Release 标签 `%s` 的附件下载并强制校验 `SHA256SUMS`，使用项目公钥验证 APK 签名或 opkg 已签索引、默认拒绝降级，然后安装对应发布包。" % tag,
        "",
        "文档：[项目说明与使用指南](%s#readme) · [安装、配置与使用](%s/CONFIGURATION.md) · [构建、测试与发布](%s/BUILDING.md) · [故障排查、安全与限制](%s/TROUBLESHOOTING.md)。未列出的架构不提供预编译包，可在对应版本 SDK 中自行构建，或用 `scripts/build.sh`、`scripts/build.ps1` 交叉编译后按安装文档手动部署。" % (REPOSITORY_URL, DOCS_URL, DOCS_URL, DOCS_URL),
        "",
        "### 验证",
        "",
    ])
    if tag == "v1.0.0-rc1":
        lines.extend([
            "- **发布提交的自动化门禁。** 对应提交的 CI 测试与 Release 工作流均为成功状态；Release 作业完成了 %d 个架构在 OpenWrt 24.10.8 与 25.12.7 真实 SDK 中的打包、项目原生重签、纯公钥复验、附件矩阵和校验和检查，全部步骤通过后才上传。" % len(architectures),
            "- **发布后独立复核。** 从 GitHub 实际下载全部 %d 个附件：`SHA256SUMS` 覆盖的其余 %d 个文件 %d/%d 校验通过；使用随发布提供的项目公钥复验 %d 个 APK 与 %d 个 IPK（opkg 经已签索引）全部通过。" % (asset_count, asset_count - 1, asset_count - 1, asset_count - 1, len(architectures) + 2, len(architectures) + 2),
        ])
    else:
        lines.extend([
            "- **发布前自动化门禁。** 标签工作流在真实 OpenWrt SDK 中逐一构建全部架构，使用项目公钥重签并运行 `build_release_artifacts.py --verify-only`：核对 `SHA256SUMS` 覆盖、APK 原生签名、opkg `Packages.sig` 与全部 IPK 负载；随后执行资产矩阵检查和 `sha256sum -c SHA256SUMS`，任一失败都会阻止发布。",
        ])
    lines.extend([
        "- **安装前本地校验。** 下载后先执行 `sha256sum -c SHA256SUMS`，确认发布包、公钥、签名索引与源码包完整；APK 公钥指纹或 opkg 已签索引不符时应停止安装。",
        "- **不在自动化内的范围。** 真实 OpenWrt 设备的安装与 LuCI 交互、升级/卸载、不同固件兼容性以及真实校园网认证稳定性均需独立实机验收，不包含在上述构建、签名或下载校验结果中。",
        "",
        "### 发布产物",
        "",
        "本 Release 共发布 **%d 个附件**，后端与 LuCI 包版本为 **%s**：" % (asset_count, full_version),
        "",
        "- **后端程序**（每个受支持架构分别提供 `.apk` 与 `.ipk`，请按设备架构选择）：",
    ])
    for arch in architectures:
        lines.append("  - `giwifi-portal-%s-%s.apk`（OpenWrt 25.12.x，apk）" % (full_version, arch))
        lines.append("  - `giwifi-portal_%s_%s.ipk`（OpenWrt 24.10.x，opkg）" % (full_version, arch))
    lines.extend([
        "- **LuCI 管理界面**（`noarch`，两代包格式各一个）：",
        "  - `luci-app-giwifi-portal-%s.apk`（OpenWrt 25.12.x，apk）" % full_version,
        "  - `luci-app-giwifi-portal_%s_all.ipk`（OpenWrt 24.10.x，opkg）" % full_version,
        "- **LuCI 简体中文语言包**（`noarch`，翻译包版本由上游语言包生成规则确定）：",
        "  - `%s`（OpenWrt 25.12.x，apk）" % i18n_apk,
        "  - `%s`（OpenWrt 24.10.x，opkg）" % i18n_ipk,
        "- **源码包**：`luci-app-giwifi-portal-%s.zip`" % version,
        "- **原生签名材料**：`Packages`、`Packages.gz`、`Packages.sig`（opkg 已签索引），以及 `giwifi-apk-public-key.pem`、`giwifi-opkg-key-build.pub` 两个项目公钥。",
        "- **校验和清单**：`SHA256SUMS`，覆盖其余 %d 个附件。" % (asset_count - 1),
        "",
        "| OpenWrt `ARCH_PACKAGES` | Go `GOARCH` | 额外构建变量 |",
        "|:---|:---|:---|",
    ])
    for arch in architectures:
        goarch, extra = ARCH_MATRIX[arch]
        lines.append("| `%s` | `%s` | %s |" % (arch, goarch, extra))
    lines.append("")
    return "\n".join(lines)


def _build_parser():
    parser = argparse.ArgumentParser(
        description="生成中文单语 GitHub Release 发布说明（仅使用 Python 标准库）。",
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
        "--artifacts-dir",
        default=None,
        help="已准备好的发布附件目录；提供时输出实际 i18n 文件名并核对发布矩阵，省略时输出通配名",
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
        artifact_names = _load_artifact_names(args.artifacts_dir) if args.artifacts_dir else None
        notes = render_release_notes(version, release, architectures, artifact_names=artifact_names)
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
