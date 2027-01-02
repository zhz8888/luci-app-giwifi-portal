#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""在 Linux 上基于官方 OpenWrt SDK 构建并校验本项目全部软件包。

覆盖 OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk）：下载并校验 SDK、
准备只包含本项目软件包与必需依赖的构建配置、编译后端 giwifi-portal、
LuCI 管理界面及简体中文语言包，然后检查包格式、控制元数据、文件载荷，
并实际运行包内编译出的静态 giwifi-portal 验证版本号。

脚本只用于开发与 CI，不参与 OpenWrt 软件包构建本身；依赖 Linux、
GNU make、tar+zstd、C 编译器、aria2c 及 OpenWrt SDK 自带工具链。
"""
import argparse
import concurrent.futures
import hashlib
import io
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
from pathlib import Path

DEFAULT_SDK_BASE_URL = "https://downloads.openwrt.org/releases"
OPENWRT_SDK_IMAGE_REPO = "ghcr.io/openwrt/sdk"
DEFAULT_GO_MIRROR = "https://go.dev/dl"
DEFAULT_DOWNLOAD_JOBS = 2
DOWNLOAD_MAX_ATTEMPTS = 30
DOWNLOAD_MAX_STALLED_ATTEMPTS = 5
ARIA2_MAX_CONNECTIONS = 8
ARIA2_MIN_SPLIT_SIZE = "1M"
ARIA2_CONNECT_TIMEOUT_SECONDS = 30
ARIA2_TIMEOUT_SECONDS = 60
ARIA2_LOWEST_SPEED_LIMIT = "1K"
DOWNLOAD_RETRY_DELAY_SECONDS = 2.0
DOWNLOAD_MAX_RETRY_DELAY_SECONDS = 10.0
ARIA2_RETRYABLE_EXIT_CODES = frozenset((2, 5, 6, 7, 19, 22, 29))
ARIA2_RESUME_ERROR_CODES = frozenset((8, 10))
TARGET = "x86_64"
OUTPUT_MARKER = ".giwifi-package-output.json"

# OpenWrt ARCH_PACKAGES -> 官方 SDK 的 target/subtarget。每个架构使用对应目标 SDK，
# 由真实 OpenWrt 打包规则生成该架构的后端包；LuCI 与 i18n 为 noarch。
# 架构矩阵与 UA3F v3.7.0 发布保持一致（OpenWrt SDK 仍使用 24.10.8 / 25.12.7）。
ARCH_TARGETS = {
    "x86_64": ("x86", "64"),
    "aarch64_generic": ("armsr", "armv8"),
    "aarch64_cortex-a53": ("bcm27xx", "bcm2710"),
    "aarch64_cortex-a72": ("bcm27xx", "bcm2711"),
    "aarch64_cortex-a76": ("bcm27xx", "bcm2712"),
    "arm_cortex-a7_neon-vfpv4": ("bcm27xx", "bcm2709"),
    "arm_cortex-a9_vfpv3-d16": ("mvebu", "cortexa9"),
    "arm_cortex-a15_neon-vfpv4": ("armsr", "armv7"),
    "mips_24kc": ("ath79", "generic"),
    "mipsel_24kc": ("malta", "le"),
}

# 各发布架构后端 ELF 的 e_ident 类别/字节序与 e_machine（ELF 规范）。
# x86_64 可在 Linux x86_64 构建主机直接执行 --version；其余仅静态校验 ELF 头与 file 静态链接属性。
ELF_TARGETS = {
    "x86_64": (2, 62, 1),                    # ELFCLASS64, EM_X86_64, ELFDATA2LSB
    "aarch64_generic": (2, 183, 1),          # ELFCLASS64, EM_AARCH64, ELFDATA2LSB
    "aarch64_cortex-a53": (2, 183, 1),       # ELFCLASS64, EM_AARCH64, ELFDATA2LSB
    "aarch64_cortex-a72": (2, 183, 1),       # ELFCLASS64, EM_AARCH64, ELFDATA2LSB
    "aarch64_cortex-a76": (2, 183, 1),       # ELFCLASS64, EM_AARCH64, ELFDATA2LSB
    "arm_cortex-a7_neon-vfpv4": (1, 40, 1),  # ELFCLASS32, EM_ARM, ELFDATA2LSB
    "arm_cortex-a9_vfpv3-d16": (1, 40, 1),   # ELFCLASS32, EM_ARM, ELFDATA2LSB
    "arm_cortex-a15_neon-vfpv4": (1, 40, 1), # ELFCLASS32, EM_ARM, ELFDATA2LSB
    "mips_24kc": (1, 8, 2),                  # ELFCLASS32, EM_MIPS, ELFDATA2MSB
    "mipsel_24kc": (1, 8, 1),                # ELFCLASS32, EM_MIPS, ELFDATA2LSB
}

# 官方预编译 Go 工具链（linux-amd64）SHA256，用于跳过 feed 中耗时的源码级联编译。
PREBUILT_GO_SHA256 = {
    "1.23.12": "d3847fef834e9db11bf64e3fb34db9c04db14e068eeb064f49af747010454f90",
    "1.26.12": "625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f",
}

# 已验证的 x86_64 SDK 版本与官方 SHA256；更新版本时只需维护此表。
KNOWN_SDKS = {
    "24.10.8": {
        "file": "openwrt-sdk-24.10.8-x86-64_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
        "sha256": "ac4a0405d2eea821b06f93c14ba13ffa90ad0457648903df7dde02570027ab21",
    },
    "25.12.7": {
        "file": "openwrt-sdk-25.12.7-x86-64_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
        "sha256": "361302a2b1b006e4391155ad604f14f394f6e2d7ce6e196a959c786158e5dde7",
    },
}

# 发布矩阵十个架构各自的官方 SDK 镜像文件名与 SHA256（来自 downloads.openwrt.org
# 对应版本的 target/subtarget/sha256sums）。KNOWN_SDKS 保留为 x86_64 的兼容入口。
KNOWN_ARCH_SDKS = {
    "24.10.8": {
        "x86_64": KNOWN_SDKS["24.10.8"],
        "aarch64_generic": {
            "file": "openwrt-sdk-24.10.8-armsr-armv8_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "5f430f5b30c9ea6dc472710356c139abf916b7ebd5de14e108e9cc204f40a2a4",
        },
        "aarch64_cortex-a53": {
            "file": "openwrt-sdk-24.10.8-bcm27xx-bcm2710_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "9c89335497b1e590fb1a6024c33d31d5b4f1a721b299b92c0aa848441371f471",
        },
        "aarch64_cortex-a72": {
            "file": "openwrt-sdk-24.10.8-bcm27xx-bcm2711_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "d97df62039b38cfea152de7c4c8981178dd3d078187f0cb00f95c0e86fb07ea0",
        },
        "aarch64_cortex-a76": {
            "file": "openwrt-sdk-24.10.8-bcm27xx-bcm2712_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "7b5fd1f72047c09986c1c24191971bb7caebf276406c7ea6281d62a1931593c1",
        },
        "arm_cortex-a7_neon-vfpv4": {
            "file": "openwrt-sdk-24.10.8-bcm27xx-bcm2709_gcc-13.3.0_musl_eabi.Linux-x86_64.tar.zst",
            "sha256": "d8e0b0ade0fe09ed173b48c828692c5df31b4ac23cb84a8714ee9c53d016986e",
        },
        "arm_cortex-a9_vfpv3-d16": {
            "file": "openwrt-sdk-24.10.8-mvebu-cortexa9_gcc-13.3.0_musl_eabi.Linux-x86_64.tar.zst",
            "sha256": "4a2ce19ffe18f615135849ba5e0a4b0b83aa324b2551984c38e2df782307860e",
        },
        "arm_cortex-a15_neon-vfpv4": {
            "file": "openwrt-sdk-24.10.8-armsr-armv7_gcc-13.3.0_musl_eabi.Linux-x86_64.tar.zst",
            "sha256": "c30c6fc09d8038351e1cccb7d8565d8f3e4447dd017d15de8c7e83960fdb4718",
        },
        "mips_24kc": {
            "file": "openwrt-sdk-24.10.8-ath79-generic_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "e46c4d0127061486ef4ce681f527f8a3980702011cafbf7801aff965a366dd8d",
        },
        "mipsel_24kc": {
            "file": "openwrt-sdk-24.10.8-malta-le_gcc-13.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "3f2c57511619cdb9aa22b7445f52095b4dc4b787a1eeebb03eedc1cbd13f4ed1",
        },
    },
    "25.12.7": {
        "x86_64": KNOWN_SDKS["25.12.7"],
        "aarch64_generic": {
            "file": "openwrt-sdk-25.12.7-armsr-armv8_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "ad105188a7a5152096a49123c679d0a2ffdb921dedb3c0d048b726568abf4d34",
        },
        "aarch64_cortex-a53": {
            "file": "openwrt-sdk-25.12.7-bcm27xx-bcm2710_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "1dcf44f165391a2ca3c2e26e411b0efef852f995081e8dc829dd8d68a5375e80",
        },
        "aarch64_cortex-a72": {
            "file": "openwrt-sdk-25.12.7-bcm27xx-bcm2711_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "8b3a13f5ab99037556db6bd52e3c0e337b44f817d222e65cddde322cf31c4d50",
        },
        "aarch64_cortex-a76": {
            "file": "openwrt-sdk-25.12.7-bcm27xx-bcm2712_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "b2af26efdf503dec5b58a6743074b177f3c13c176696b2c6260fe0413c3285ef",
        },
        "arm_cortex-a7_neon-vfpv4": {
            "file": "openwrt-sdk-25.12.7-bcm27xx-bcm2709_gcc-14.3.0_musl_eabi.Linux-x86_64.tar.zst",
            "sha256": "abb7348617ff33be7f1a4f2904bb5e82a25b3c62228f9cbfc9c932b924c071b2",
        },
        "arm_cortex-a9_vfpv3-d16": {
            "file": "openwrt-sdk-25.12.7-mvebu-cortexa9_gcc-14.3.0_musl_eabi.Linux-x86_64.tar.zst",
            "sha256": "e6e3945ae9470d21b6fad0c80faebadc4a80e0fa5bfd01b77dd946fb5bf6bd37",
        },
        "arm_cortex-a15_neon-vfpv4": {
            "file": "openwrt-sdk-25.12.7-armsr-armv7_gcc-14.3.0_musl_eabi.Linux-x86_64.tar.zst",
            "sha256": "ba9e4b8533b7cae0c838258ea6dc57248ed781c3cc5ab703c3ea6d090b5d141d",
        },
        "mips_24kc": {
            "file": "openwrt-sdk-25.12.7-ath79-generic_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "3a247b11c2873effa721c5bc1a116942a46d940364b0fc3479bb8e24ae0f0819",
        },
        "mipsel_24kc": {
            "file": "openwrt-sdk-25.12.7-malta-le_gcc-14.3.0_musl.Linux-x86_64.tar.zst",
            "sha256": "31c8b79b60bf0062b29cad353da93419c68d00a6f50e471cbfa7ed4e38272908",
        },
    },
}

# 构建配置中只显式选择本项目的三个包；其余按 SDK 元数据仅保留编译必经依赖。
PROJECT_PACKAGES = (
    "giwifi-portal",
    "luci-app-giwifi-portal",
    "luci-i18n-giwifi-portal-zh-cn",
)


class BuildFailure(RuntimeError):
    """构建或软件包校验失败。"""


LOG_LOCK = threading.Lock()


def log(message):
    """线程安全地输出带刷新时间戳的进度行。"""
    with LOG_LOCK:
        print("[openwrt-test] %s" % message, flush=True)


def write_utf8_lf(path, content):
    """以 UTF-8 与 LF 写入文本，兼容官方 SDK 镜像内较旧的 Python 3。"""
    path = Path(path)
    with path.open("w", encoding="utf-8", newline="\n") as handle:
        handle.write(content)


def run_logged(command, cwd, log_path, env=None, quiet=False):
    """执行命令并把完整输出写入日志；失败时打印末尾内容便于定位。

    每份日志都包含命令、工作目录以及退出码和耗时元数据，因此成功但没有标准输出的
    静默命令（例如不带 verbose 的 tar 解压）也不会留下 0 字节的日志文件。
    """
    command_text = " ".join(str(part) for part in command)
    if not quiet:
        log("run: " + command_text)
    log_path = Path(log_path)
    log_path.parent.mkdir(parents=True, exist_ok=True)
    start = time.monotonic()
    header = "# command: %s\n# cwd: %s\n# --- command output ---\n" % (command_text, Path(cwd).resolve())
    with log_path.open("wb") as handle:
        handle.write(header.encode("utf-8"))
        handle.flush()
        proc = subprocess.run(
            [str(part) for part in command],
            cwd=str(cwd),
            env=env,
            stdout=handle,
            stderr=subprocess.STDOUT,
            stdin=subprocess.DEVNULL,
        )
    elapsed = time.monotonic() - start
    footer = "\n# --- end of command output ---\nexit code: %d\nelapsed: %.2fs\n" % (proc.returncode, elapsed)
    with log_path.open("ab") as handle:
        handle.write(footer.encode("utf-8"))
    if proc.returncode != 0:
        lines = log_path.read_text(encoding="utf-8", errors="replace").splitlines()
        tail = "\n".join(lines[-150:])
        raise BuildFailure(
            "命令失败（退出码 %d，耗时 %.1fs）: %s\n日志: %s\n--- 日志末尾 ---\n%s"
            % (proc.returncode, elapsed, " ".join(str(p) for p in command), log_path, tail)
        )
    if not quiet:
        log("完成（%.1fs）: %s" % (elapsed, Path(str(command[0])).name + " " + " ".join(str(p) for p in command[1:3])))


def sha256_file(path):
    """计算文件 SHA256 十六进制摘要。"""
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def find_aria2_tool():
    """查找 aria2c；缺失时明确失败，不再回退到 curl 或 wget。"""
    executable = shutil.which("aria2c")
    if not executable:
        raise BuildFailure("缺少 aria2c，无法执行多线程断点续传下载")
    return executable


def run_aria2_tool(executable, url, destination):
    """调用 aria2c 对单个文件执行多连接下载或续传，返回退出码与诊断文本。"""
    destination = Path(destination)
    command = [
        executable,
        "--allow-overwrite=true",
        "--auto-file-renaming=false",
        "--continue=true",
        "--max-concurrent-downloads=1",
        "--split=%d" % ARIA2_MAX_CONNECTIONS,
        "--max-connection-per-server=%d" % ARIA2_MAX_CONNECTIONS,
        "--min-split-size=%s" % ARIA2_MIN_SPLIT_SIZE,
        "--max-tries=1",
        "--retry-wait=0",
        "--connect-timeout=%d" % ARIA2_CONNECT_TIMEOUT_SECONDS,
        "--timeout=%d" % ARIA2_TIMEOUT_SECONDS,
        "--lowest-speed-limit=%s" % ARIA2_LOWEST_SPEED_LIMIT,
        "--file-allocation=none",
        "--summary-interval=0",
        "--download-result=hide",
        "--console-log-level=warn",
        "--user-agent=giwifi-openwrt-package-test/1.0",
        "--dir",
        str(destination.parent),
        "--out",
        destination.name,
        url,
    ]
    proc = subprocess.run(
        command,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    diagnostic = ((proc.stderr or "") + "\n" + (proc.stdout or "")).strip()
    return proc.returncode, diagnostic


def is_retryable_aria2_exit(returncode):
    """判断 aria2c 退出码是否属于可通过续传重试的瞬时故障。"""
    return returncode in ARIA2_RETRYABLE_EXIT_CODES


def download_file(url, destination, expected_sha256):
    """使用 aria2c 多线程断点续传并校验 SHA256，按进展动态管理重试预算。"""
    destination = Path(destination)
    destination.parent.mkdir(parents=True, exist_ok=True)
    if destination.is_file():
        actual = sha256_file(destination)
        if actual == expected_sha256:
            log("复用已校验下载: %s" % destination.name)
            return destination
        log("现有下载校验不符，重新下载: %s" % destination.name)
        destination.unlink()
    partial = destination.with_name(destination.name + ".part")
    control = Path(str(partial) + ".aria2")
    if partial.is_file() and sha256_file(partial) == expected_sha256:
        if control.exists():
            control.unlink()
        os.replace(partial, destination)
        log("复用已完成的断点文件并校验通过: %s" % destination.name)
        return destination
    aria2 = find_aria2_tool()
    log("使用 aria2c 下载（%d 连接）%s" % (ARIA2_MAX_CONNECTIONS, url))
    stalled_attempts = 0
    try:
        for attempt in range(1, DOWNLOAD_MAX_ATTEMPTS + 1):
            attempt_start_offset = partial.stat().st_size if partial.exists() else 0
            returncode, diagnostic = run_aria2_tool(aria2, url, partial)
            if returncode == 0:
                actual = sha256_file(partial) if partial.is_file() else ""
                if actual != expected_sha256:
                    raise BuildFailure(
                        "SHA256 不匹配: %s\n实际: %s\n期望: %s"
                        % (destination.name, actual or "<文件不存在>", expected_sha256)
                    )
                if control.exists():
                    control.unlink()
                os.replace(partial, destination)
                log(
                    "下载并校验通过: %s（%.1f MiB，aria2c）"
                    % (destination.name, destination.stat().st_size / (1024.0 * 1024.0))
                )
                return destination

            retained = partial.stat().st_size if partial.exists() else 0
            resume_unsupported = (
                attempt_start_offset > 0
                and (
                    returncode in ARIA2_RESUME_ERROR_CODES
                    or "does not support resume" in diagnostic.lower()
                    or "cannot resume" in diagnostic.lower()
                )
            )
            if resume_unsupported:
                for path in (partial, control):
                    if path.exists():
                        path.unlink()
                retained = 0
            made_progress = retained > attempt_start_offset
            if made_progress:
                stalled_attempts = 0
            else:
                stalled_attempts += 1
            retryable = resume_unsupported or is_retryable_aria2_exit(returncode)
            if (
                not retryable
                or attempt >= DOWNLOAD_MAX_ATTEMPTS
                or stalled_attempts >= DOWNLOAD_MAX_STALLED_ATTEMPTS
            ):
                detail = diagnostic[-500:] if diagnostic else "无 aria2c 诊断输出"
                raise BuildFailure(
                    "下载失败: %s（aria2c 退出码 %d，已保留 %d 字节）\n%s"
                    % (destination.name, returncode, retained, detail)
                )
            delay = min(
                DOWNLOAD_RETRY_DELAY_SECONDS * max(1, stalled_attempts),
                DOWNLOAD_MAX_RETRY_DELAY_SECONDS,
            )
            reason = (
                "断点续传不受支持，已清理 .part/.aria2 将从零重试"
                if resume_unsupported
                else "aria2c 退出码 %d" % returncode
            )
            log(
                "下载中断（第 %d/%d 次，连续无进展 %d/%d）: %s；"
                "已保留 %d 字节（本次新增 %d），%.1f 秒后重试"
                % (
                    attempt,
                    DOWNLOAD_MAX_ATTEMPTS,
                    stalled_attempts,
                    DOWNLOAD_MAX_STALLED_ATTEMPTS,
                    reason,
                    retained,
                    retained - attempt_start_offset if retained >= attempt_start_offset else 0,
                    delay,
                )
            )
            time.sleep(delay)
        raise BuildFailure("下载尝试次数耗尽: %s" % url)
    finally:
        for path in (partial, control):
            if path.exists():
                path.unlink()


def official_sdk_image(version, arch):
    """返回 OpenWrt 官方 SDK 容器镜像的完整标签。"""
    return "%s:%s-%s" % (OPENWRT_SDK_IMAGE_REPO, arch, version)


def prefetch_go_archives(go_mirror, cache_dir, jobs=DEFAULT_DOWNLOAD_JOBS):
    """在宿主机预取全部预编译 Go 工具链，供容器构建环境共享复用。"""
    cache_dir = Path(cache_dir)
    specs = []
    for go_version, expected_sha256 in sorted(PREBUILT_GO_SHA256.items()):
        filename = "go%s.linux-amd64.tar.gz" % go_version
        specs.append((
            "%s/%s" % (go_mirror.rstrip("/"), filename),
            cache_dir / "go" / filename,
            expected_sha256,
            filename,
        ))
    return download_files_concurrently(specs, min(jobs, len(specs)) if specs else 1)


def download_files_concurrently(specs, jobs):
    """按指定并发度下载多个 (url, destination, sha256, label) 任务并在失败时终止。"""
    if jobs <= 1 or len(specs) <= 1:
        results = []
        for url, destination, expected_sha256, label in specs:
            log("预取 %s" % label)
            results.append(download_file(url, destination, expected_sha256))
        return results
    results = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        pending = {
            pool.submit(download_file, url, destination, expected_sha256): label
            for url, destination, expected_sha256, label in specs
        }
        try:
            for future in concurrent.futures.as_completed(pending):
                label = pending[future]
                results.append(future.result())
                log("预取完成: %s" % label)
        except Exception:
            for future in pending:
                future.cancel()
            raise
    return results

def sdk_cache_dir(cache_dir, version, arch):
    """返回某版本/架构的 SDK 解压缓存目录。"""
    cache_suffix = "" if arch == TARGET else "-" + arch
    return Path(cache_dir) / ("sdk-" + version + cache_suffix)


def sdk_archive_spec(sdk_base_url, version, arch):
    """返回 SDK 下载 URL、文件名与固定 SHA256。"""
    target_dir, subtarget_dir = ARCH_TARGETS[arch]
    image = KNOWN_ARCH_SDKS[version][arch]
    url = "%s/%s/targets/%s/%s/%s" % (
        sdk_base_url.rstrip("/"),
        version,
        target_dir,
        subtarget_dir,
        image["file"],
    )
    return url, image["file"], image["sha256"]


def sdk_is_ready(sdk_dir, sdk_file):
    """判断 SDK 是否已完整解压并带有匹配镜像文件的标记。"""
    sdk_dir = Path(sdk_dir)
    marker = sdk_dir / ".giwifi-sdk-image"
    expected = "%s\n" % sdk_file
    return (
        marker.is_file()
        and marker.read_text(encoding="utf-8") == expected
        and (sdk_dir / "Makefile").is_file()
    )


def extract_sdk(archive, sdk_dir, sdk_file, log_path):
    """首次使用时解压 SDK，并通过标记文件复用已经准备好的构建树。"""
    sdk_dir = Path(sdk_dir)
    marker = sdk_dir / ".giwifi-sdk-image"
    expected = "%s\n" % sdk_file
    if sdk_is_ready(sdk_dir, sdk_file):
        log("复用已解压 SDK: %s" % sdk_dir)
        return sdk_dir
    if archive is None:
        raise BuildFailure("SDK 未解压且没有可用的归档文件: %s" % sdk_file)
    if sdk_dir.exists():
        shutil.rmtree(sdk_dir)
    extract_dir = sdk_dir.with_name(sdk_dir.name + ".extracting-%d" % os.getpid())
    if extract_dir.exists():
        shutil.rmtree(extract_dir)
    extract_dir.mkdir(parents=True)
    try:
        run_logged(
            ["tar", "--zstd", "-xf", str(archive), "-C", str(extract_dir), "--strip-components=1"],
            cwd=extract_dir.parent,
            log_path=log_path,
        )
        if not (extract_dir / "Makefile").is_file():
            raise BuildFailure("SDK 解压结构异常：缺少 Makefile")
        os.replace(extract_dir, sdk_dir)
    finally:
        if extract_dir.exists():
            shutil.rmtree(extract_dir)
    write_utf8_lf(marker, expected)
    log("SDK 解压完成: %s" % sdk_dir)
    return sdk_dir


def write_feeds_conf(sdk_dir, git_mirror):
    """仅保留 base/packages/luci 三个 feed，并统一为浅克隆的 GitHub 官方镜像。"""
    default = (sdk_dir / "feeds.conf.default").read_text(encoding="utf-8")
    prefix = git_mirror.rstrip("/") + "/" if git_mirror else ""
    replacements = (
        ("https://git.openwrt.org/openwrt/openwrt.git", prefix + "https://github.com/openwrt/openwrt.git"),
        ("https://git.openwrt.org/feed/packages.git", prefix + "https://github.com/openwrt/packages.git"),
        ("https://git.openwrt.org/project/luci.git", prefix + "https://github.com/openwrt/luci.git"),
    )
    selected = []
    for line in default.splitlines():
        if not re.match(r"^src-git(?:-full)?(?:\s+--\S+)*\s+(?:base|packages|luci)\s+", line):
            continue
        if line.startswith("src-git-full"):
            line = "src-git" + line[len("src-git-full"):]
        for old, new in replacements:
            if old in line:
                line = line.replace(old, new, 1)
                break
        selected.append(line)
    if len(selected) != 3:
        raise BuildFailure("无法从 feeds.conf.default 解析 base/packages/luci 三个 feed")
    write_utf8_lf(sdk_dir / "feeds.conf", "\n".join(selected) + "\n")
    log("feeds.conf 已写入（base、packages、luci，国内镜像前缀: %s）" % (git_mirror or "无，直连 GitHub"))


def prepare_feeds(sdk_dir, log_dir, env):
    """拉取并安装三个 feed；完整成功后写标记，重复执行可复用。"""
    marker = sdk_dir / ".giwifi-feeds-ready"
    sources_ready = (
        (sdk_dir / "feeds" / "base").exists()
        and (sdk_dir / "feeds" / "packages" / "lang" / "golang").is_dir()
        and (sdk_dir / "feeds" / "luci" / "luci.mk").is_file()
    )
    installed_ready = (
        (sdk_dir / "package" / "feeds" / "base" / "ucode").exists()
        and (sdk_dir / "package" / "feeds" / "packages" / "golang").exists()
        and (sdk_dir / "package" / "feeds" / "luci" / "luci-base").exists()
    )
    if marker.is_file() and sources_ready and installed_ready:
        log("复用已准备好的 OpenWrt feeds 与包定义")
        return
    indexes_ready = all((sdk_dir / "feeds" / (feed + ".index")).is_file() for feed in ("base", "packages", "luci"))
    if sources_ready and indexes_ready:
        log("复用已拉取的 OpenWrt feeds 源码，跳过网络更新")
    else:
        run_logged(
            ["./scripts/feeds", "update", "base", "packages", "luci"],
            cwd=sdk_dir,
            log_path=log_dir / "feeds-update.log",
            env=env,
        )
    for feed in ("base", "packages", "luci"):
        run_logged(
            ["./scripts/feeds", "install", "-a", "-p", feed],
            cwd=sdk_dir,
            log_path=log_dir / ("feeds-install-%s.log" % feed),
            env=env,
            quiet=True,
        )
        log("feeds install 完成: %s" % feed)
    installed_ready = (
        (sdk_dir / "package" / "feeds" / "base" / "ucode").exists()
        and (sdk_dir / "package" / "feeds" / "packages" / "golang").exists()
        and (sdk_dir / "package" / "feeds" / "luci" / "luci-base").exists()
    )
    if not installed_ready:
        raise BuildFailure("feeds 安装后仍缺少基础包/Go/LuCI 定义（检查 feeds 源是否完整）")
    write_utf8_lf(marker, "base packages luci\n")
    log("OpenWrt feeds 更新并安装完成")


def read_makefile_var(path, name):
    """读取 Makefile 中第一个变量赋值，支持 := 与 =。"""
    pattern = re.compile(r"^\s*%s\s*:?=\s*(.*?)\s*$" % re.escape(name))
    for line in Path(path).read_text(encoding="utf-8", errors="replace").splitlines():
        match = pattern.match(line)
        if match:
            return match.group(1).strip()
    return ""


def required_go_version(sdk_dir):
    """从 packages feed 的 golang 元数据解析当前 SDK 默认 Go 版本。"""
    golang_dir = sdk_dir / "feeds" / "packages" / "lang" / "golang"
    if not golang_dir.is_dir():
        raise BuildFailure("packages feed 缺少 lang/golang")
    text = (golang_dir / "golang" / "Makefile").read_text(encoding="utf-8", errors="replace")
    major = re.search(r"^GO_VERSION_MAJOR_MINOR\s*:?=\s*(\S+)", text, re.MULTILINE)
    patch = re.search(r"^GO_VERSION_PATCH\s*:?=\s*(\S+)", text, re.MULTILINE)
    if major:
        return major.group(1) + (("." + patch.group(1)) if patch and patch.group(1) else "")
    # OpenWrt 25.12 将默认版本放在 golang-values.mk，并拆分到版本目录。
    values = (golang_dir / "golang-values.mk").read_text(encoding="utf-8", errors="replace")
    default = re.search(r"^GO_DEFAULT_VERSION\s*:?=\s*(\S+)", values, re.MULTILINE)
    if not default:
        raise BuildFailure("无法从 golang feed 解析默认 Go 版本")
    versioned = golang_dir / ("golang" + default.group(1)) / "Makefile"
    if not versioned.is_file():
        raise BuildFailure("找不到默认 Go 版本目录: %s" % versioned)
    text = versioned.read_text(encoding="utf-8", errors="replace")
    major = re.search(r"^GO_VERSION_MAJOR_MINOR\s*:?=\s*(\S+)", text, re.MULTILINE)
    patch = re.search(r"^GO_VERSION_PATCH\s*:?=\s*(\S+)", text, re.MULTILINE)
    if not major:
        raise BuildFailure("无法从 %s 解析 Go 版本" % versioned)
    return major.group(1) + (("." + patch.group(1)) if patch and patch.group(1) else "")


def prefetch_go_toolchain(sdk_dir, go_mirror, cache_dir, log_dir):
    """从指定镜像下载并校验官方预编译 Linux amd64 Go 工具链。

    直接使用官方预编译 Go 可跳过 OpenWrt feed 从 Go 1.4 级联编译多个 bootstrap
    编译器的十几分钟开销，同时仍由真实 OpenWrt Makefile 编译目标架构的软件包。
    """
    version = required_go_version(sdk_dir)
    if version not in PREBUILT_GO_SHA256:
        raise BuildFailure("Go %s 未配置官方预编译包校验值，支持: %s" % (version, "、".join(PREBUILT_GO_SHA256)))
    expected = PREBUILT_GO_SHA256[version]
    filename = "go%s.linux-amd64.tar.gz" % version
    archive = download_file(go_mirror.rstrip("/") + "/" + filename, cache_dir / "go" / filename, expected)
    toolchain_dir = cache_dir / "go-toolchains" / ("go" + version)
    marker = toolchain_dir / ".giwifi-go-toolchain"
    go_bin = toolchain_dir / "bin" / "go"
    if marker.is_file() and marker.read_text(encoding="utf-8") == filename + "\n" and go_bin.is_file():
        log("复用已解压 Go %s 预编译工具链" % version)
        return go_bin
    if toolchain_dir.exists():
        shutil.rmtree(toolchain_dir)
    toolchain_dir.mkdir(parents=True)
    run_logged(
        ["tar", "-xzf", str(archive), "-C", str(toolchain_dir), "--strip-components=1"],
        cwd=cache_dir,
        log_path=log_dir / "extract-go-toolchain.log",
    )
    if not go_bin.is_file():
        raise BuildFailure("Go 工具链解压异常：缺少 bin/go")
    write_utf8_lf(marker, filename + "\n")
    run_logged([go_bin, "version"], cwd=cache_dir, log_path=log_dir / "go-toolchain-version.log")
    log("Go %s 预编译工具链就绪（来自 %s）" % (version, go_mirror))
    return go_bin


def prepare_build_config(sdk_dir, log_dir, env):
    """从 SDK 默认配置派生只关注本项目的配置，避免构建无关内核模块与全部软件包。"""
    backup = sdk_dir / ".config.giwifi-sdk-default"
    if not backup.is_file():
        run_logged(["make", "defconfig"], cwd=sdk_dir, log_path=log_dir / "defconfig-sdk-default.log", env=env, quiet=True)
        generated = sdk_dir / ".config"
        if not generated.is_file():
            raise BuildFailure("make defconfig 未生成 .config")
        shutil.copyfile(generated, backup)
        log("已保存 SDK 默认配置快照")
    full = backup.read_text(encoding="utf-8", errors="replace").splitlines()
    keep = set(PROJECT_PACKAGES)
    output = []
    for line in full:
        package_match = re.match(r"^CONFIG_PACKAGE_([^=]+)=[ym]$", line)
        if package_match:
            name = package_match.group(1)
            if name in keep:
                output.append("CONFIG_PACKAGE_%s=m" % name)
            else:
                output.append("# CONFIG_PACKAGE_%s is not set" % name)
            continue
        if re.match(r"^(# )?CONFIG_(?:ALL|ALL_KMODS|ALL_NONSHARED|BUILDBOT)[= ]", line):
            symbol = re.search(r"CONFIG_([A-Z_]+)", line).group(1)
            output.append("# CONFIG_%s is not set" % symbol)
            continue
        if re.match(r"^(# )?CONFIG_LUCI_LANG_zh_Hans[= ]", line):
            output.append("CONFIG_LUCI_LANG_zh_Hans=y")
            continue
        output.append(line)
    rendered = "\n".join(output) + "\n"
    write_utf8_lf(sdk_dir / ".config", rendered)
    run_logged(["make", "oldconfig"], cwd=sdk_dir, log_path=log_dir / "oldconfig-project.log", env=env, quiet=True)
    final = (sdk_dir / ".config").read_text(encoding="utf-8", errors="replace")
    for package in PROJECT_PACKAGES:
        if not re.search(r"^CONFIG_PACKAGE_%s=[my]$" % re.escape(package), final, re.MULTILINE):
            raise BuildFailure("精简配置未选中项目软件包: %s" % package)
    if not re.search(r"^CONFIG_LUCI_LANG_zh_Hans=[my]$", final, re.MULTILINE):
        raise BuildFailure("精简配置未启用简体中文语言包")
    for disabled in ("CONFIG_ALL", "CONFIG_ALL_KMODS", "CONFIG_ALL_NONSHARED"):
        if re.search(r"^%s=y$" % disabled, final, re.MULTILINE):
            raise BuildFailure("精简配置仍启用全选开关: %s" % disabled)
    log("已生成最小项目构建配置（三个项目包 + 必需依赖，关闭全量包/内核模块）")


def stage_sources(repo_root, sdk_dir):
    """把后端与 LuCI 源码分别放入 SDK/package，避免嵌套重复的包定义。"""
    backend_dst = sdk_dir / "package" / "giwifi-portal"
    luci_dst = sdk_dir / "package" / "luci-app-giwifi-portal"
    for dst in (backend_dst, luci_dst):
        if dst.exists():
            shutil.rmtree(dst)
    backend_dst.mkdir(parents=True)
    # 后端 Makefile 的 Build/Prepare 从包目录父级读取根 Go 模块与配置模板。
    for name in ("go.mod", "go.sum", "main.go", "LICENSE"):
        shutil.copy(repo_root / name, backend_dst / name)
    for name in ("cmd", "internal", "configs"):
        shutil.copytree(repo_root / name, backend_dst / name)
    (backend_dst / "openwrt").mkdir()
    shutil.copy2(repo_root / "openwrt" / "Makefile", backend_dst / "openwrt" / "Makefile")
    shutil.copytree(repo_root / "openwrt" / "files", backend_dst / "openwrt" / "files")
    shutil.copytree(repo_root / "openwrt" / "luci-app-giwifi-portal", luci_dst)
    log("源码暂存完成: package/giwifi-portal 与 package/luci-app-giwifi-portal（无嵌套重复）")


def build_env(git_mirror):
    """构造构建环境，并在配置了国内 GitHub 代理时改写 git 下载地址。"""
    env = os.environ.copy()
    # 这些是 OpenWrt package Makefile 和 SDK 脚本自己赋值的通用变量；调用者环境里的同名值会覆盖
    # 第三方包版本与产物名（例如 csstidy 的源码归档名），必须在传给 make 前清除。
    for name in ("PKG_VERSION", "PKG_RELEASE", "PKG_NAME", "ARCH_LIST", "APK_EXT", "IPK_EXT", "I18N_GLOB"):
        env.pop(name, None)
    if git_mirror:
        prefix = git_mirror.rstrip("/") + "/"
        entries = (
            ("url.%shttps://github.com/.insteadOf" % prefix, "https://github.com/"),
            ("url.%shttps://github.com/openwrt/.insteadOf" % prefix, "https://git.openwrt.org/project/"),
            ("url.%shttps://github.com/openwrt/.insteadOf" % prefix, "https://git.openwrt.org/openwrt/"),
        )
        start = int(env.get("GIT_CONFIG_COUNT", "0") or "0")
        for offset, (key, value) in enumerate(entries):
            env["GIT_CONFIG_KEY_%d" % (start + offset)] = key
            env["GIT_CONFIG_VALUE_%d" % (start + offset)] = value
        env["GIT_CONFIG_COUNT"] = str(start + len(entries))
    return env


def enable_github_api_auth(sdk_dir, env):
    """让 SDK 的 GitHub 归档下载使用运行器令牌，避免多架构构建共享匿名 IP 每小时 60 次限额。

    OpenWrt 的 dl_github_archive.py 默认不读取令牌；仅在环境中提供 GITHUB_TOKEN 时为其请求补上
    Bearer 头，不改动 SDK 缓存内的下载内容或校验和。无令牌的本地构建仍可沿用匿名请求。
    """
    token = env.get("GITHUB_TOKEN")
    if not token:
        log("未提供 GITHUB_TOKEN，SDK 的 GitHub API 归档时间戳查询沿用匿名限额")
        return False
    script = sdk_dir / "scripts" / "dl_github_archive.py"
    if not script.is_file():
        raise BuildFailure("SDK 缺少 scripts/dl_github_archive.py，无法启用 GitHub 认证下载")
    text = script.read_text(encoding="utf-8", errors="replace")
    marker = "# GIWIFI_GITHUB_AUTH"
    if marker not in text:
        anchor = "            'User-Agent': 'OpenWrt',\n"
        if text.count(anchor) != 1:
            raise BuildFailure("无法识别 SDK 的 GitHub API 请求头，拒绝盲目修改下载脚本")
        addition = anchor + "            # GIWIFI_GITHUB_AUTH：运行器令牌仅从环境读取，避免写死或泄露到日志。\n            'Authorization': 'Bearer ' + os.environ.get('GITHUB_TOKEN', ''),\n"
        write_utf8_lf(script, text.replace(anchor, addition, 1))
    log("已为 SDK 的 GitHub API 归档下载启用运行器令牌认证")
    return True


def build_packages(sdk_dir, repo_root, log_dir, jobs, env, go_bin):
    """在真实 SDK 中先构建主机工具，再以原始 Makefile 编译三个项目软件包。"""
    for pattern in ("bin/**/*giwifi*",):
        for stale in sdk_dir.glob(pattern):
            if stale.is_file():
                stale.unlink()
    version = read_makefile_var(repo_root / "openwrt" / "Makefile", "PKG_VERSION")
    release = read_makefile_var(repo_root / "openwrt" / "Makefile", "PKG_RELEASE")
    if not version or not release:
        raise BuildFailure("无法从 openwrt/Makefile 读取 PKG_VERSION/PKG_RELEASE")
    common = ["V=s", "-j%d" % jobs]
    # 只构建项目包编译真正需要的主机工具；不拉起 iproute2/kernel/linux 等与打包校验无关的
    # OpenWrt 运行时依赖树（它们属于目标固件完整构建，不是 SDK 单包开发测试范围）。
    host_targets = [
        "package/feeds/base/lua/host/compile",
        "package/feeds/luci/luci-base/host/compile",
        "package/feeds/luci/csstidy/host/compile",
    ]
    run_logged(
        ["make"] + host_targets + common,
        cwd=sdk_dir,
        log_path=log_dir / "build-host-tools.log",
        env=env,
    )
    no_deps = ["NO_DEPS=1", "GO=%s" % go_bin]
    run_logged(
        ["make"] + no_deps + ["package/giwifi-portal/openwrt/compile"] + common,
        cwd=sdk_dir,
        log_path=log_dir / "build-backend.log",
        env=env,
    )
    run_logged(
        ["make"] + no_deps + ["package/luci-app-giwifi-portal/compile"] + common,
        cwd=sdk_dir,
        log_path=log_dir / "build-luci.log",
        env=env,
    )
    log("OpenWrt 软件包构建成功: backend + luci-app + luci-i18n (版本 %s-r%s，Go %s)" % (
        version, release, required_go_version(sdk_dir)))
    return version, release

def choose_package(sdk_dir, extension, version, release, pattern, target=TARGET):
    """在 SDK 的输出目录唯一匹配目标软件包，避免误用旧版本或依赖包。"""
    root = sdk_dir / "bin" / "packages" / target
    candidates = sorted(path for path in root.rglob(pattern) if path.is_file())
    if len(candidates) != 1:
        listing = "\n".join("  " + str(path.relative_to(sdk_dir)) for path in sorted(root.rglob("*")) if path.is_file() and "giwifi" in path.name)
        raise BuildFailure(
            "期望唯一匹配 %s（扩展名 %s），实际 %d 个:\n%s\n--- 相关输出 ---\n%s"
            % (pattern, extension, len(candidates), "\n".join(str(p) for p in candidates), listing)
        )
    return candidates[0]


def release_package_name(label, path, version, release, extension, target=TARGET):
    """按 UA3F 发布命名约定导出：IPK 保留下划线原生名，架构 APK 追加 -<arch> 后缀。"""
    path = Path(path)
    if label == "backend":
        if extension == "ipk":
            return "giwifi-portal_%s-r%s_%s.ipk" % (version, release, target)
        return "giwifi-portal-%s-r%s-%s.apk" % (version, release, target)
    if label == "luci":
        if extension == "ipk":
            return "luci-app-giwifi-portal_%s-r%s_all.ipk" % (version, release)
        return "luci-app-giwifi-portal-%s-r%s.apk" % (version, release)
    if label == "i18n":
        if extension == "apk":
            match = re.fullmatch(r"luci-i18n-giwifi-portal-zh-cn-(.+)\.apk", path.name)
            if not match:
                raise BuildFailure("无法从翻译包原始文件名解析 PO 版本: %s" % path.name)
            return "luci-i18n-giwifi-portal-zh-cn-%s.apk" % match.group(1)
        match = re.fullmatch(r"luci-i18n-giwifi-portal-zh-cn_(.+)_all\.ipk", path.name)
        if not match:
            raise BuildFailure("无法从翻译包原始文件名解析 PO 版本: %s" % path.name)
        return "luci-i18n-giwifi-portal-zh-cn_%s_all.ipk" % match.group(1)
    raise BuildFailure("未知的软件包角色: %s" % label)


def validate_output_directory(output_dir, repo_root):
    """仅允许写入不存在目录、空目录或带所有权标记且只含脚本产物的旧输出目录。"""
    output_dir = Path(output_dir).expanduser().resolve()
    repo_root = Path(repo_root).expanduser().resolve()
    forbidden = {Path(output_dir.anchor), Path.home().resolve(), repo_root}
    if output_dir in forbidden:
        raise BuildFailure("拒绝将受保护路径作为输出目录: %s" % output_dir)
    if not output_dir.exists():
        return
    if not output_dir.is_dir() or output_dir.is_symlink():
        raise BuildFailure("输出路径已存在但不是普通目录: %s" % output_dir)
    entries = list(output_dir.iterdir())
    if not entries:
        return
    marker = output_dir / OUTPUT_MARKER
    try:
        metadata = json.loads(marker.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise BuildFailure("输出目录非空且没有本脚本所有权标记，拒绝覆盖: %s" % output_dir) from error
    if not isinstance(metadata, dict) or metadata.get("generator") != "giwifi-openwrt-packages":
        raise BuildFailure("输出目录所有权标记无效，拒绝覆盖: %s" % output_dir)
    allowed = {OUTPUT_MARKER}
    for entry in entries:
        if entry.name not in allowed and not entry.is_file():
            raise BuildFailure("脚本输出目录含未知条目 %s，拒绝整体删除: %s" % (entry.name, output_dir))
        if entry.name not in allowed and entry.suffix not in (".apk", ".ipk"):
            raise BuildFailure("脚本输出目录含未知文件 %s，拒绝整体删除: %s" % (entry.name, output_dir))


def normalize_member(name):
    """把包内路径归一化为无前导 ./ 的相对路径。"""
    while name.startswith("./"):
        name = name[2:]
    return name


def read_ipk(path):
    """读取 OpenWrt ipk（gzip 外层 tar，内含 control.tar.gz 与 data.tar.gz）。"""
    result = {"format": "ipk", "control_fields": {}, "control_files": {}, "payload": {}}
    with tarfile.open(path, "r:*") as outer:
        names = {normalize_member(member.name): member for member in outer.getmembers() if member.isfile()}
        for required in ("control.tar.gz", "data.tar.gz"):
            if required not in names:
                raise BuildFailure("ipk 缺少 %s: %s" % (required, path))
            blob = outer.extractfile(names[required]).read()
            with tarfile.open(fileobj=io.BytesIO(blob), mode="r:*") as inner:
                for member in inner.getmembers():
                    if not member.isfile():
                        continue
                    key = normalize_member(member.name)
                    data = inner.extractfile(member).read()
                    if required == "control.tar.gz":
                        result["control_files"][key] = (member, data)
                    else:
                        result["payload"][key] = (member, data)
        control_blob = result["control_files"].get("control", (None, b""))[1]
    for line in control_blob.decode("utf-8", "replace").splitlines():
        if line.startswith(" ") or ":" not in line:
            continue
        key, value = line.split(":", 1)
        result["control_fields"][key.strip()] = value.strip()
    return result


def _run_apk_tool(args, what):
    """运行 apk-tools 并检查退出码，返回解码后的标准输出。"""
    proc = subprocess.run([str(arg) for arg in args], capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=60)
    if proc.returncode != 0:
        raise BuildFailure("%s失败（退出码 %d）: %s\n%s" % (what, proc.returncode, " ".join(str(arg) for arg in args), proc.stderr[-2000:]))
    return proc.stdout


def apk_add_command(apk_tool, root, target, dummy_files, paths, is_root=None):
    """构造临时空根安装命令；root 用户下禁止向 apk 传递 --usermode。"""
    if is_root is None:
        is_root = hasattr(os, "geteuid") and os.geteuid() == 0
    command = [apk_tool, "add", "--root", root, "--initdb"]
    if not is_root:
        command.append("--usermode")
    command += [
        "--allow-untrusted", "--no-network", "--no-cache", "--arch", target, "--no-scripts",
    ] + list(dummy_files) + list(paths)
    return command


def read_apk_packages(paths, apk_tool, target=TARGET):
    """用 SDK 自带 apk-tools 3 校验并读取真实 APK v3 软件包。

    APK v3 是带签名与压缩控制段的二进制 ADBd 容器，不是普通 tar。
    这里用临时空根 + 空依赖桩安装原始包，再从已安装数据库读取元数据与脚本；
    所有操作均在临时目录内完成，不触碰真实系统或 OpenWrt rootfs。
    """
    apk_tool = Path(apk_tool)
    if not apk_tool.is_file():
        raise BuildFailure("SDK 缺少 apk-tools: %s" % apk_tool)
    paths = [Path(path) for path in paths]
    results = {}
    with tempfile.TemporaryDirectory(prefix="giwifi-apk-inspect-") as temp_dir:
        temp = Path(temp_dir)
        for path in paths:
            _run_apk_tool([apk_tool, "verify", "--allow-untrusted", path], "apk verify")
        empty = temp / "empty"
        empty.mkdir()
        dummy_files = []
        for name in ("libc", "ip-full", "ca-bundle", "luci-base", "luci-mod-network"):
            dummy = temp / ("stub-%s.apk" % name)
            _run_apk_tool(
                [apk_tool, "mkpkg", "--info", "name:" + name, "--info", "version:0", "--info", "arch:" + target,
                 "--info", "description:temporary dependency stub for package verification", "--info", "license:MIT",
                 "--files", empty, "--output", dummy],
                "apk mkpkg",
            )
            dummy_files.append(dummy)
        root = temp / "root"
        add_command = apk_add_command(apk_tool, root, target, dummy_files, paths)
        _run_apk_tool(add_command, "apk add 到临时校验根")
        names = ["giwifi-portal", "luci-app-giwifi-portal", "luci-i18n-giwifi-portal-zh-cn"]
        info_raw = _run_apk_tool(
            [apk_tool, "--root", root, "--allow-untrusted", "--no-network", "--no-cache", "--arch", target,
             "info", "--installed", "--all", "--format", "json"] + names,
            "apk info 查询包元数据",
        )
        infos = json.loads(info_raw)
        scripts = {}
        scripts_archive = root / "lib" / "apk" / "db" / "scripts.tar.gz"
        if scripts_archive.is_file():
            with tarfile.open(scripts_archive, "r:gz") as archive:
                for member in archive.getmembers():
                    if not member.isfile():
                        continue
                    match = re.match(r"^(giwifi-portal|luci-app-giwifi-portal|luci-i18n-giwifi-portal-zh-cn)-.*\.(post-install|pre-deinstall|post-upgrade|pre-upgrade)$", member.name)
                    if match:
                        scripts.setdefault(match.group(1), {})[match.group(2)] = archive.extractfile(member).read().decode("utf-8", "replace")
        for index, path in enumerate(paths):
            info = next((item for item in infos if item.get("name") == names[index]), None)
            if info is None:
                raise BuildFailure("apk 元数据中找不到包 %s" % names[index])
            destination = temp / ("extract-%d" % index)
            destination.mkdir()
            _run_apk_tool([apk_tool, "extract", "--allow-untrusted", "--destination", destination, path], "apk extract")
            payload = {}
            for file_path in sorted(destination.rglob("*")):
                if file_path.is_file():
                    payload[file_path.relative_to(destination).as_posix()] = (None, file_path.read_bytes())
            results[info["name"]] = {
                "format": "apk",
                "control_fields": {
                    "Package": info.get("name", ""),
                    "Version": info.get("version", ""),
                    "Architecture": info.get("arch", ""),
                    "Depends": ", ".join(info.get("depends", [])),
                    "License": info.get("license", ""),
                },
                "control_files": {},
                "payload": payload,
                "scripts": scripts.get(info["name"], {}),
            }
    return results

def load_package(path):
    """解析 ipk 容器；APK v3 统一由 read_apk_packages 通过 SDK apk-tools 读取。"""
    if path.suffix == ".ipk":
        return read_ipk(path)
    raise BuildFailure("不支持的独立解析格式: %s" % path)


def require(condition, message):
    """断言式校验，失败时抛出 BuildFailure。"""
    if not condition:
        raise BuildFailure(message)


def verify_packages(sdk_dir, extension, version, release, output_dir, target=TARGET):
    """校验三份真实软件包的格式、元数据、载荷与后端可执行版本，并导出到输出目录。"""
    if extension == "ipk":
        backend = choose_package(sdk_dir, extension, version, release, "giwifi-portal_%s-r%s_%s.ipk" % (version, release, target), target)
        luci = choose_package(sdk_dir, extension, version, release, "luci-app-giwifi-portal_%s-r%s_all.ipk" % (version, release), target)
        i18n = choose_package(sdk_dir, extension, version, release, "luci-i18n-giwifi-portal-zh-cn_*_all.ipk", target)
    else:
        backend = choose_package(sdk_dir, extension, version, release, "giwifi-portal-%s-r%s.apk" % (version, release), target)
        luci = choose_package(sdk_dir, extension, version, release, "luci-app-giwifi-portal-%s-r%s.apk" % (version, release), target)
        i18n = choose_package(sdk_dir, extension, version, release, "luci-i18n-giwifi-portal-zh-cn-*.apk", target)

    packages = [("backend", backend), ("luci", luci), ("i18n", i18n)]
    parsed = {}
    if extension == "apk":
        apk_results = read_apk_packages([backend, luci, i18n], sdk_dir / "staging_dir" / "host" / "bin" / "apk", target)
        parsed["backend"] = apk_results["giwifi-portal"]
        parsed["luci"] = apk_results["luci-app-giwifi-portal"]
        parsed["i18n"] = apk_results["luci-i18n-giwifi-portal-zh-cn"]
    for label, path in packages:
        info = parsed.get(label)
        if info is None:
            info = load_package(path)
            parsed[label] = info
        fields = info["control_fields"]
        log("已解析 %s: %s (%d bytes, Package=%s, Version=%s, Arch=%s)" % (
            label, path.name, path.stat().st_size, fields.get("Package"), fields.get("Version"), fields.get("Architecture")))

    backend_info = parsed["backend"]
    fields = backend_info["control_fields"]
    require(fields.get("Package") == "giwifi-portal", "后端包名不符: %r" % fields.get("Package"))
    require(fields.get("Version") == "%s-r%s" % (version, release), "后端包版本不符: %r" % fields.get("Version"))
    require(fields.get("Architecture") == target, "后端包架构应为 %s: %r" % (target, fields.get("Architecture")))
    depends = fields.get("Depends", "")
    for dependency in ("ip-full", "ca-bundle"):
        require(dependency in [item.strip().split(" ")[0] for item in depends.split(",")], "后端包 Depends 缺少 %s: %r" % (dependency, depends))
    payload = backend_info["payload"]
    expected_backend_files = {
        "usr/bin/giwifi-portal",
        "usr/sbin/giwifi-policy",
        "etc/init.d/giwifi-portal",
        "etc/hotplug.d/iface/90-giwifi-policy",
        "etc/sysctl.d/99-giwifi-ecmp.conf",
        "etc/config/giwifi-portal",
    }
    require(expected_backend_files.issubset(payload.keys()), "后端包载荷缺少文件: %s" % sorted(expected_backend_files - set(payload.keys())))
    require(not any(name.startswith("usr/lib/python") or name.endswith(".py") for name in payload), "后端包不应包含 Python 运行时或脚本")
    control_files = backend_info["control_files"]
    if extension == "ipk":
        require("conffiles" in control_files, "后端包缺少 conffiles")
        conffiles = control_files["conffiles"][1].decode("utf-8", "replace").splitlines()
        for hook in ("postinst", "prerm"):
            require(hook in control_files, "后端包缺少维护脚本 %s" % hook)
        postinst = control_files["postinst"][1].decode("utf-8", "replace") + control_files.get("postinst-pkg", (None, b""))[1].decode("utf-8", "replace")
    else:
        conffiles_name = "lib/apk/packages/giwifi-portal.conffiles"
        require(conffiles_name in payload, "后端 APK 缺少 conffiles 记录: %s" % conffiles_name)
        conffiles = payload[conffiles_name][1].decode("utf-8", "replace").splitlines()
        scripts = backend_info.get("scripts", {})
        for hook in ("post-install", "pre-deinstall", "post-upgrade"):
            require(hook in scripts, "后端 APK 缺少维护脚本 %s" % hook)
        postinst = scripts["post-install"] + scripts["post-upgrade"]
    require("/etc/config/giwifi-portal" in [item.strip() for item in conffiles], "conffiles 未保护 /etc/config/giwifi-portal")
    require("PKG_UPGRADE" in postinst and "IPKG_UPGRADE" in postinst, "postinst 未同时识别 PKG_UPGRADE 与 IPKG_UPGRADE")

    # 校验从真实 OpenWrt 包中解出的静态 ELF 目标架构；仅 x86_64 二进制可在构建主机直接执行 --version。
    binary_bytes = payload["usr/bin/giwifi-portal"][1]
    require(binary_bytes[:4] == b"\x7fELF", "后端 /usr/bin/giwifi-portal 不是 ELF")
    expected_class, expected_machine, expected_data = ELF_TARGETS[target]
    require(binary_bytes[4] == expected_class, "后端 ELF 字长不符 %s: class=%d" % (target, binary_bytes[4]))
    require(binary_bytes[5] == expected_data, "后端 ELF 字节序不符 %s: data=%d" % (target, binary_bytes[5]))
    byteorder = "little" if expected_data == 1 else "big"
    machine = int.from_bytes(binary_bytes[18:20], byteorder)
    require(machine == expected_machine, "后端 ELF 目标架构不是 %s: e_machine=%d" % (target, machine))
    with tempfile.TemporaryDirectory(prefix="giwifi-pkg-run-") as temp_dir:
        binary = Path(temp_dir) / "giwifi-portal"
        binary.write_bytes(binary_bytes)
        binary.chmod(binary.stat().st_mode | stat.S_IXUSR)
        file_output = subprocess.run(["file", str(binary)], capture_output=True, text=True, encoding="utf-8", check=True).stdout
        require("statically linked" in file_output, "后端二进制不是静态链接: %s" % file_output.strip())
        if target == "x86_64":
            version_run = subprocess.run([str(binary), "--version"], capture_output=True, text=True, encoding="utf-8", timeout=15)
            require(version_run.returncode == 0, "包内二进制 --version 返回 %d: %s" % (version_run.returncode, version_run.stderr))
            require(version_run.stdout.strip() == "giwifi-portal %s" % version, "包内二进制版本输出不符: %r" % version_run.stdout)

    luci_info = parsed["luci"]
    fields = luci_info["control_fields"]
    require(fields.get("Package") == "luci-app-giwifi-portal", "LuCI 包名不符: %r" % fields.get("Package"))
    require(fields.get("Version") == "%s-r%s" % (version, release), "LuCI 包版本不符: %r" % fields.get("Version"))
    arch_all = "all" if extension == "ipk" else "noarch"
    require(fields.get("Architecture") == arch_all, "LuCI 包架构应为 %s: %r" % (arch_all, fields.get("Architecture")))
    luci_depends = [item.strip().split(" ")[0] for item in fields.get("Depends", "").split(",")]
    for dependency in ("giwifi-portal", "luci-base", "luci-mod-network"):
        require(dependency in luci_depends, "LuCI 包 Depends 缺少 %s: %r" % (dependency, fields.get("Depends")))
    expected_luci_files = {
        "www/luci-static/resources/view/network/giwifi.js",
        "www/luci-static/resources/icons/giwifi.svg",
        "usr/share/luci/menu.d/luci-app-giwifi-portal.json",
        "usr/share/rpcd/acl.d/luci-app-giwifi-portal.json",
    }
    require(expected_luci_files.issubset(luci_info["payload"].keys()), "LuCI 包载荷缺少文件: %s" % sorted(expected_luci_files - set(luci_info["payload"].keys())))

    i18n_info = parsed["i18n"]
    fields = i18n_info["control_fields"]
    require(fields.get("Package") == "luci-i18n-giwifi-portal-zh-cn", "i18n 包名不符: %r" % fields.get("Package"))
    require(fields.get("Architecture") == arch_all, "i18n 包架构应为 %s: %r" % (arch_all, fields.get("Architecture")))
    require(any("giwifi.zh-cn.lmo" in name for name in i18n_info["payload"]), "i18n 包缺少 giwifi.zh-cn.lmo 翻译载荷: %s" % sorted(i18n_info["payload"]))

    exported = publish_package_directory(
        output_dir, (("backend", backend), ("luci", luci), ("i18n", i18n)),
        version, release, extension, Path(__file__).resolve().parent.parent.parent, target)
    log("软件包校验全部通过: 格式=%s, 后端=%s, LuCI=%s, i18n=%s" % (extension, backend.name, luci.name, i18n.name))
    return exported


def publish_package_directory(output_dir, labeled_packages, version, release, extension, repo_root, target=TARGET):
    """把已校验产物归一化命名后发布到受控输出目录；旧目录须带所有权标记才可替换。"""
    output_dir = Path(output_dir)
    exported = []
    validate_output_directory(output_dir, repo_root)
    output_dir.parent.mkdir(parents=True, exist_ok=True)
    staging = Path(tempfile.mkdtemp(prefix=".%s.tmp-" % output_dir.name, dir=str(output_dir.parent)))
    backup = None
    try:
        os.chmod(staging, 0o755)
        for label, path in labeled_packages:
            destination = staging / release_package_name(label, path, version, release, extension, target)
            if destination.exists():
                raise BuildFailure("发布归一化文件名冲突: %s" % destination.name)
            shutil.copy2(path, destination)
            exported.append(destination)
            log("导出软件包: %s（%.1f KiB）" % (destination.name, destination.stat().st_size / 1024.0))
        marker = staging / OUTPUT_MARKER
        write_utf8_lf(marker, json.dumps({"generator": "giwifi-openwrt-packages", "format": extension, "version": version, "release": release, "arch": target}, ensure_ascii=False) + "\n")
        if output_dir.exists():
            backup = output_dir.with_name(".%s.old-%d" % (output_dir.name, os.getpid()))
            if backup.exists():
                raise BuildFailure("临时备份路径已存在，拒绝覆盖: %s" % backup)
            os.replace(output_dir, backup)
        try:
            os.replace(staging, output_dir)
        except BaseException:
            if backup is not None and backup.exists() and not output_dir.exists():
                os.replace(backup, output_dir)
            raise
        if backup is not None:
            shutil.rmtree(backup)
    except BaseException:
        if staging.exists():
            shutil.rmtree(staging, ignore_errors=True)
        raise
    return [output_dir / path.name for path in exported]


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description="基于官方 OpenWrt SDK 完整构建并校验 giwifi-portal 软件包（24.10 ipk / 25.12 apk）。")
    parser.add_argument("--version", default=os.environ.get("OPENWRT_SDK_VERSION", ""), help="OpenWrt SDK 版本（如 24.10.8、25.12.7），默认读取 OPENWRT_SDK_VERSION")
    parser.add_argument("--arch", default=os.environ.get("OPENWRT_PACKAGE_ARCH", TARGET), help="目标 OpenWrt ARCH_PACKAGES（默认 x86_64；发布矩阵还支持 aarch64_generic、aarch64_cortex-a53、aarch64_cortex-a72、aarch64_cortex-a76、arm_cortex-a7_neon-vfpv4、arm_cortex-a9_vfpv3-d16、arm_cortex-a15_neon-vfpv4、mips_24kc、mipsel_24kc）")
    parser.add_argument("--sdk-base-url", default=os.environ.get("OPENWRT_SDK_BASE_URL", DEFAULT_SDK_BASE_URL), help="SDK 下载镜像根地址，例如北大镜像 https://mirrors.pku.edu.cn/openwrt/releases")
    parser.add_argument("--git-mirror", default=os.environ.get("OPENWRT_GIT_MIRROR", ""), help="GitHub 官方仓库的加速前缀（如 https://gh-proxy.com/），留空则直连 GitHub")
    parser.add_argument("--go-mirror", default=os.environ.get("OPENWRT_GO_MIRROR", DEFAULT_GO_MIRROR), help="Go 源码包下载镜像，例如 https://mirrors.aliyun.com/golang")
    parser.add_argument("--cache-dir", default=os.environ.get("OPENWRT_SDK_CACHE_DIR", str(Path.home() / ".cache" / "giwifi-openwrt-sdk")), help="SDK 下载、解压与构建缓存目录")
    parser.add_argument("--repo-root", default=str(Path(__file__).resolve().parent.parent.parent), help="项目仓库根目录")
    parser.add_argument("--output-dir", default=os.environ.get("OPENWRT_PACKAGE_OUTPUT_DIR", ""), help="导出已校验软件包的目录，默认 dist/openwrt-packages/<version>")
    parser.add_argument("--jobs", type=int, default=int(os.environ.get("OPENWRT_BUILD_JOBS", "0") or "0"), help="并行构建任务数，默认 CPU 核数")
    parser.add_argument("--sdk-dir", default=os.environ.get("OPENWRT_SDK_DIR", ""), help="直接使用已准备好的 SDK 目录，跳过下载与解压（容器内通常为 /builder）")
    parser.add_argument("--prefetch-go", action="store_true", help="仅预取 PREBUILT_GO_SHA256 中的预编译 Go 工具链后退出")
    return parser.parse_args(argv)


def main(argv=None):
    args = parse_args(argv)
    cache_dir = Path(args.cache_dir).expanduser().resolve()
    if args.prefetch_go:
        cache_dir.mkdir(parents=True, exist_ok=True)
        archives = prefetch_go_archives(args.go_mirror, cache_dir)
        log("预取 Go 工具链完成: %s" % "、".join(path.name for path in archives))
        return 0
    version = args.version.strip()
    if not version:
        raise SystemExit("错误: 必须通过 --version 或 OPENWRT_SDK_VERSION 指定 OpenWrt SDK 版本")
    arch = (args.arch or TARGET).strip()
    if version not in KNOWN_ARCH_SDKS:
        raise SystemExit("错误: 未知 OpenWrt SDK 版本 %s，支持: %s" % (version, "、".join(KNOWN_ARCH_SDKS)))
    if arch not in ARCH_TARGETS or arch not in KNOWN_ARCH_SDKS[version]:
        raise SystemExit("错误: 不支持的发布架构 %s，支持: %s" % (arch, "、".join(ARCH_TARGETS)))
    image = KNOWN_ARCH_SDKS[version][arch]
    cache_suffix = "" if arch == TARGET else "-" + arch
    repo_root = Path(args.repo_root).expanduser().resolve()
    if args.output_dir:
        output_dir = Path(args.output_dir).expanduser().resolve()
    elif arch == TARGET:
        output_dir = repo_root / "dist" / "openwrt-packages" / version
    else:
        output_dir = repo_root / "dist" / "openwrt-packages" / (version + "-" + arch)
    validate_output_directory(output_dir, repo_root)
    jobs = args.jobs if args.jobs > 0 else (os.cpu_count() or 2)
    log("开始 OpenWrt %s/%s 软件包构建测试（jobs=%d，缓存 %s）" % (version, arch, jobs, cache_dir))
    log("下载镜像: SDK=%s；GitHub 加速=%s；Go=%s" % (args.sdk_base_url, args.git_mirror or "直连", args.go_mirror))
    cache_dir.mkdir(parents=True, exist_ok=True)
    log_dir = cache_dir / "logs" / (version + cache_suffix)
    log_dir.mkdir(parents=True, exist_ok=True)

    sdk_file = image["file"]
    if args.sdk_dir:
        sdk_dir = Path(args.sdk_dir).expanduser().resolve()
        if not (sdk_dir / "Makefile").is_file() or not (sdk_dir / "scripts" / "feeds").is_file():
            raise BuildFailure("指定的 SDK 目录结构无效: %s" % sdk_dir)
        log("使用外部 SDK 目录: %s" % sdk_dir)
    else:
        sdk_dir = sdk_cache_dir(cache_dir, version, arch)
        if sdk_is_ready(sdk_dir, sdk_file):
            archive = None
        else:
            sdk_url, _, expected_sha256 = sdk_archive_spec(args.sdk_base_url, version, arch)
            archive = download_file(sdk_url, cache_dir / "downloads" / sdk_file, expected_sha256)
        sdk_dir = extract_sdk(archive, sdk_dir, sdk_file, log_dir / "extract-sdk.log")
    write_feeds_conf(sdk_dir, args.git_mirror)
    env = build_env(args.git_mirror)
    enable_github_api_auth(sdk_dir, env)
    prepare_feeds(sdk_dir, log_dir, env)
    go_bin = prefetch_go_toolchain(sdk_dir, args.go_mirror, cache_dir, log_dir)
    stage_sources(repo_root, sdk_dir)
    prepare_build_config(sdk_dir, log_dir, env)
    version_in_makefile, release = build_packages(sdk_dir, repo_root, log_dir, jobs, env, go_bin)
    if version_in_makefile != version:
        # OpenWrt SDK 版本与项目版本号是不同概念；这里仅确保与仓库元数据一致即可。
        log("项目版本 %s-r%s 在 OpenWrt SDK %s 上构建" % (version_in_makefile, release, version))
    extension = "ipk" if version.startswith("24.10.") else "apk"
    exported = verify_packages(sdk_dir, extension, version_in_makefile, release, output_dir, arch)
    log("全部完成: %d 个 %s 软件包已通过构建与内容校验，输出目录 %s" % (len(exported), extension, output_dir))
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except BuildFailure as error:
        print("[openwrt-test] 失败: %s" % error, file=sys.stderr, flush=True)
        raise SystemExit(1)
