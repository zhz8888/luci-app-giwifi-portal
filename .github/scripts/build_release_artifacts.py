#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""构建、签名并汇总完整的多架构 OpenWrt 发布资产（仅使用 Python 标准库）。

产物布局（默认仓库根 artifacts/；该目录已被 .gitignore 忽略，仅作为本地构建与 GitHub Release 上传的中间产物，不进入提交）：
  - 十个架构各自的后端 .apk 与 .ipk（共 20 个，已用项目 APK 密钥重签）；
  - 两代格式的 LuCI 界面包与唯一简体中文 i18n 包（noarch）；
  - opkg 已签软件源索引 Packages / Packages.gz / Packages.sig；
  - 项目 APK/opkg 公钥（扁平命名，供在线安装器随 SHA256SUMS 校验后使用）；
  - 源码包 luci-app-giwifi-portal-<version>.zip；
  - 覆盖全部文件的 SHA256SUMS。
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import zipfile
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
ROOT_DIR = SCRIPT_DIR.parent.parent
sys.path.insert(0, str(SCRIPT_DIR))
import test_openwrt_packages as builder  # noqa: E402

RELEASE_MARKER = ".giwifi-release-artifacts.json"
APK_PUBLIC_KEY_ASSET = "giwifi-apk-public-key.pem"
OPKG_PUBLIC_KEY_ASSET = "giwifi-opkg-key-build.pub"
SIGN_SCRIPT = ROOT_DIR / "scripts" / "sign_openwrt.py"
DOCKER_PULL_MAX_ATTEMPTS = 5
DOCKER_PULL_RETRY_DELAY_SECONDS = 3.0
DOCKER_PULL_MAX_RETRY_DELAY_SECONDS = 15.0

# 源码包只收开发/运行/构建源文件，不携带本机 dist/、.agents/、缓存或未跟踪迁移计划。
SOURCE_FILES = (
    "go.mod", "go.sum", "main.go", "LICENSE", "README.md", "requirements-dev.txt",
    ".gitignore", ".gitattributes", ".editorconfig", ".codespellrc", ".golangci.yml", ".yamllint.yml",
)
SOURCE_DIRS = ("cmd", "internal", "configs", "openwrt", "scripts", "docs", "test", "keys", ".github")
SKIP_DIR_NAMES = {"__pycache__", ".pytest_cache"}
SKIP_SUFFIXES = (".pyc", ".pyo", ".pyd")


class ReleaseFailure(RuntimeError):
    """发布资产构建、签名或校验失败。"""


def log(message):
    print("[release-assets] %s" % message, flush=True)


def sha256_file(path):
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def write_sha256_manifest(directory):
    """为目录内除清单/所有权标记外的全部普通文件生成确定性 SHA256SUMS。"""
    directory = Path(directory)
    files = sorted(
        path.relative_to(directory).as_posix()
        for path in directory.rglob("*")
        if path.is_file() and path.name not in {RELEASE_MARKER, "SHA256SUMS"}
    )
    lines = []
    for relative in files:
        if "/" in relative or "\\" in relative:
            raise ReleaseFailure("发布目录仅支持扁平文件名: %s" % relative)
        lines.append("%s  %s" % (sha256_file(directory / relative), relative))
    (directory / "SHA256SUMS").write_bytes(("\n".join(lines) + "\n").encode("utf-8"))
    return files


def verify_sha256_manifest(directory):
    """复核 SHA256SUMS：文件全部存在且哈希一致，目录内无未列入的普通文件。"""
    directory = Path(directory)
    manifest = directory / "SHA256SUMS"
    if not manifest.is_file():
        raise ReleaseFailure("发布目录缺少 SHA256SUMS: %s" % directory)
    expected = {}
    for raw in manifest.read_text(encoding="utf-8").splitlines():
        if not raw.strip():
            continue
        match = re.match(r"^([0-9a-f]{64})  ([^/\x00]+)$", raw)
        if not match:
            raise ReleaseFailure("SHA256SUMS 行格式非法: %r" % raw)
        digest, name = match.groups()
        if name in expected:
            raise ReleaseFailure("SHA256SUMS 重复条目: %s" % name)
        expected[name] = digest
    if not expected:
        raise ReleaseFailure("SHA256SUMS 为空")
    actual_files = sorted(
        path.name for path in directory.iterdir()
        if path.is_file() and path.name not in {RELEASE_MARKER, "SHA256SUMS"}
    )
    if sorted(expected) != actual_files:
        raise ReleaseFailure("SHA256SUMS 覆盖范围与目录内容不一致: 缺少 %s，多出 %s" % (
            sorted(set(actual_files) - set(expected)), sorted(set(expected) - set(actual_files))))
    for name, wanted in expected.items():
        actual = sha256_file(directory / name)
        if actual != wanted:
            raise ReleaseFailure("SHA256SUMS 校验失败: %s（期望 %s，实际 %s）" % (name, wanted, actual))
    if any(path.is_dir() for path in directory.iterdir()):
        raise ReleaseFailure("发布目录不应包含子目录（公钥使用扁平文件名）: %s" % directory)
    return expected


def build_source_zip(repo_root, version, output_path):
    """确定性生成源码 zip：排序、固定时间戳与权限，排除缓存和本机产物。"""
    repo_root = Path(repo_root)
    prefix = "luci-app-giwifi-portal-%s" % version
    paths = []
    for name in SOURCE_FILES:
        candidate = repo_root / name
        if candidate.is_file():
            paths.append(candidate)
    for dirname in SOURCE_DIRS:
        base = repo_root / dirname
        if not base.is_dir():
            continue
        for path in base.rglob("*"):
            rel_parts = path.relative_to(repo_root).parts
            if any(part in SKIP_DIR_NAMES for part in rel_parts):
                continue
            if any(part.endswith(SKIP_SUFFIXES) for part in rel_parts):
                continue
            if path.is_file() and not path.is_symlink():
                paths.append(path)
    paths = sorted(set(paths), key=lambda p: p.relative_to(repo_root).as_posix())
    output_path = Path(output_path)
    with zipfile.ZipFile(output_path, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for path in paths:
            relative = path.relative_to(repo_root).as_posix()
            info = zipfile.ZipInfo("%s/%s" % (prefix, relative), date_time=(2026, 1, 1, 0, 0, 0))
            info.compress_type = zipfile.ZIP_DEFLATED
            mode = 0o755 if relative.startswith("scripts/") or relative.endswith(".sh") else 0o644
            info.external_attr = mode << 16
            archive.writestr(info, path.read_bytes())
    if not paths:
        raise ReleaseFailure("源码包没有任何文件")
    log("源码包已生成: %s（%d 个文件，%d 字节）" % (output_path.name, len(paths), output_path.stat().st_size))
    return output_path


def expected_build_files(output_dir, version, release, arch, ext=None):
    output_dir = Path(output_dir)
    if ext is None:
        ext = "ipk" if version.startswith("24.10.") else "apk"
    if ext == "ipk":
        backend = output_dir / ("giwifi-portal_%s-r%s_%s.ipk" % (version, release, arch))
        luci = output_dir / ("luci-app-giwifi-portal_%s-r%s_all.ipk" % (version, release))
        i18n = sorted(output_dir.glob("luci-i18n-giwifi-portal-zh-cn_*_all.ipk"))
    else:
        backend = output_dir / ("giwifi-portal-%s-r%s-%s.apk" % (version, release, arch))
        luci = output_dir / ("luci-app-giwifi-portal-%s-r%s.apk" % (version, release))
        i18n = sorted(output_dir.glob("luci-i18n-giwifi-portal-zh-cn-*.apk"))
    if len(i18n) != 1:
        raise ReleaseFailure("架构 %s/%s 输出应有唯一 i18n 包，实际 %d 个: %s" % (version, arch, len(i18n), output_dir))
    for path in (backend, luci, i18n[0]):
        if not path.is_file():
            raise ReleaseFailure("缺少 SDK 导出的软件包: %s" % path)
    return {"backend": backend, "luci": luci, "i18n": i18n[0]}


def docker_sdk_build_command(args, version, arch, output_dir):
    """构造在 OpenWrt 官方 SDK 容器内执行的构建命令。"""
    image = builder.official_sdk_image(version, arch)
    command = [
        "docker", "run", "--rm", "--platform", "linux/amd64", "--user", "0:0",
        "-e", "PYTHONDONTWRITEBYTECODE=1",
    ]
    if os.environ.get("GITHUB_TOKEN"):
        command += ["-e", "GITHUB_TOKEN"]
    command += [
        "-v", "%s:/workspace:ro" % args.repo_root,
        "-v", "%s:/cache" % args.cache_dir,
        "-v", "%s:/artifacts" % args.build_dir,
        image,
        "python3", "/workspace/.github/scripts/test_openwrt_packages.py",
        "--version", version,
        "--arch", arch,
        "--sdk-dir", "/builder",
        "--jobs", str(args.jobs),
        "--cache-dir", "/cache",
        "--repo-root", "/workspace",
        "--output-dir", "/artifacts/%s/%s" % (version, arch),
        "--git-mirror", args.git_mirror,
        "--go-mirror", args.go_mirror,
    ]
    return image, command


def pull_sdk_image(image):
    """拉取官方 SDK 镜像；对 GHCR 连接重置等瞬时错误保留已下载层并重试。"""
    for attempt in range(1, DOCKER_PULL_MAX_ATTEMPTS + 1):
        log("拉取官方 SDK 镜像（第 %d/%d 次）: %s" % (attempt, DOCKER_PULL_MAX_ATTEMPTS, image))
        proc = subprocess.run(["docker", "pull", "--platform", "linux/amd64", image])
        if proc.returncode == 0:
            return
        if attempt >= DOCKER_PULL_MAX_ATTEMPTS:
            raise ReleaseFailure("官方 SDK 镜像拉取失败（退出码 %d）: %s" % (proc.returncode, image))
        delay = min(
            DOCKER_PULL_RETRY_DELAY_SECONDS * attempt,
            DOCKER_PULL_MAX_RETRY_DELAY_SECONDS,
        )
        log("镜像拉取中断（退出码 %d），%.1f 秒后重试；Docker 会复用已下载层" % (proc.returncode, delay))
        time.sleep(delay)


def run_build_for_arch(args, version, arch, output_dir):
    """拉取官方 SDK 镜像并在容器内完成该版本/架构的构建与校验。"""
    image, command = docker_sdk_build_command(args, version, arch, output_dir)
    pull_sdk_image(image)
    log("在官方 SDK 容器内构建 OpenWrt %s / %s -> %s" % (version, arch, output_dir))
    try:
        proc = subprocess.run(command)
        if proc.returncode != 0:
            raise ReleaseFailure("OpenWrt %s/%s 容器构建失败（退出码 %d）" % (version, arch, proc.returncode))
    finally:
        subprocess.run(
            ["docker", "image", "rm", image],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )


def collect_inputs(args, release, project_version):
    """收集已验证的 SDK 导出包并分组为 apk/ipk 待签名列表。"""
    groups = {"apk": [], "ipk": []}
    for sdk_version in args.versions:
        ext = "ipk" if sdk_version.startswith("24.10.") else "apk"
        for arch in args.arches:
            files = expected_build_files(args.build_dir / sdk_version / arch, project_version, release, arch, ext)
            groups[ext].append(files["backend"])
            if arch == args.arches[0]:
                groups[ext].append(files["luci"])
                groups[ext].append(files["i18n"])
    return groups


def require_tool(value, label):
    if not value:
        raise ReleaseFailure("缺少%s；请通过命令行参数或环境变量指定" % label)
    if os.path.dirname(value):
        path = Path(value).expanduser().resolve()
        if path.is_file() and os.access(str(path), os.X_OK):
            return path
    else:
        found = shutil.which(value)
        if found:
            return Path(found)
    raise ReleaseFailure("找不到可执行的%s: %s" % (label, value))


def run_sign(command):
    proc = subprocess.run([str(part) for part in command])
    if proc.returncode != 0:
        raise ReleaseFailure("签名或验签命令失败（退出码 %d）: %s" % (proc.returncode, " ".join(str(p) for p in command)))


def validate_owned_output(output_dir):
    output_dir = Path(output_dir)
    if not output_dir.exists():
        return
    if output_dir.is_symlink() or not output_dir.is_dir():
        raise ReleaseFailure("输出路径已存在但不是普通目录: %s" % output_dir)
    entries = list(output_dir.iterdir())
    if not entries:
        return
    marker = output_dir / RELEASE_MARKER
    try:
        metadata = json.loads(marker.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise ReleaseFailure("输出目录非空且没有本脚本所有权标记，拒绝覆盖: %s" % output_dir) from error
    if not isinstance(metadata, dict) or metadata.get("generator") != "giwifi-release-artifacts":
        raise ReleaseFailure("输出目录所有权标记无效，拒绝覆盖: %s" % output_dir)


def publish_staging(staging, output_dir):
    output_dir = Path(output_dir)
    backup = None
    if output_dir.exists():
        if list(output_dir.iterdir()) == []:
            output_dir.rmdir()
        else:
            backup = output_dir.with_name(".%s.old-%d" % (output_dir.name, os.getpid()))
            if backup.exists():
                raise ReleaseFailure("临时备份路径已存在: %s" % backup)
            os.replace(output_dir, backup)
    try:
        os.replace(staging, output_dir)
    except BaseException:
        if backup is not None and backup.exists() and not output_dir.exists():
            os.replace(backup, output_dir)
        raise
    if backup is not None:
        shutil.rmtree(backup)


def verify_release(args, directory):
    directory = Path(directory)
    if not directory.is_dir():
        raise ReleaseFailure("发布目录不存在: %s" % directory)
    verify_sha256_manifest(directory)
    apk_tool = require_tool(args.apk_tool, " apk-tools")
    usign = require_tool(args.usign, " usign")
    for description, path in (("APK 公钥", args.apk_public_key), ("opkg 公钥", args.opkg_public_key)):
        if not Path(path).is_file():
            raise ReleaseFailure("缺少%s: %s" % (description, path))
    command = [sys.executable, SIGN_SCRIPT, "verify", "--dir", directory, "--apk-tool", apk_tool, "--usign", usign,
               "--apk-public-key", args.apk_public_key, "--opkg-public-key", args.opkg_public_key]
    run_sign(command)


def build_release(args):
    repo_root = args.repo_root
    version = builder.read_makefile_var(repo_root / "openwrt" / "Makefile", "PKG_VERSION")
    release = builder.read_makefile_var(repo_root / "openwrt" / "Makefile", "PKG_RELEASE")
    if not version or not release:
        raise ReleaseFailure("无法从 openwrt/Makefile 读取 PKG_VERSION/PKG_RELEASE")
    unknown = [arch for arch in args.arches if arch not in builder.ARCH_TARGETS]
    if unknown:
        raise ReleaseFailure("未知发布架构: %s" % "、".join(unknown))
    for sdk_version in args.versions:
        if sdk_version not in builder.KNOWN_ARCH_SDKS:
            raise ReleaseFailure("未知 SDK 版本: %s" % sdk_version)
        for arch in args.arches:
            if arch not in builder.KNOWN_ARCH_SDKS[sdk_version]:
                raise ReleaseFailure("SDK %s 缺少架构 %s 的官方校验信息" % (sdk_version, arch))
    for description, path in (("APK 公钥", Path(args.apk_public_key)), ("opkg 公钥", Path(args.opkg_public_key))):
        if not path.is_file():
            raise ReleaseFailure("缺少%s: %s" % (description, path))
    if not args.verify_only:
        # 私钥只在真正签名/重签时需要；--verify-only 必须能在只有公钥的机器上独立验收。
        for description, path in (("APK 私钥", Path(args.apk_key).expanduser()), ("opkg 私钥", Path(args.opkg_key).expanduser())):
            if not path.is_file():
                raise ReleaseFailure("缺少%s: %s" % (description, path))
        args.cache_dir.mkdir(parents=True, exist_ok=True)
        if not args.skip_build:
            log("预取 Go 工具链到共享缓存（aria2 多线程）")
            builder.prefetch_go_archives(args.go_mirror, args.cache_dir)
        for sdk_version in args.versions:
            for arch in args.arches:
                output_dir = args.build_dir / sdk_version / arch
                if args.skip_build:
                    log("跳过构建，复用已通过 SDK 校验的导出: %s/%s" % (sdk_version, arch))
                else:
                    run_build_for_arch(args, sdk_version, arch, output_dir)
        # SDK 缓存中的 host apk/usign 路径在首次构建解压 SDK 后才存在，因此在构建完成后解析工具。
        apk_tool = require_tool(args.apk_tool, " apk-tools")
        usign = require_tool(args.usign, " usign")
        groups = collect_inputs(args, release, version)
        work_root = Path(tempfile.mkdtemp(prefix="giwifi-release-work-", dir=str(args.build_dir)))
        staging = Path(tempfile.mkdtemp(prefix=".%s.tmp-" % args.output_dir.name, dir=str(args.output_dir.parent)))
        try:
            os.chmod(staging, 0o755)
            for ext in ("apk", "ipk"):
                if not groups[ext]:
                    continue
                input_dir = work_root / ("unsigned-" + ext)
                input_dir.mkdir()
                for source in groups[ext]:
                    shutil.copy2(source, input_dir / source.name)
                signed_dir = work_root / ("signed-" + ext)
                if ext == "apk":
                    log("重签并校验 %d 个 APK（项目公钥）" % len(groups[ext]))
                    run_sign([sys.executable, SIGN_SCRIPT, "sign", "--input-dir", input_dir, "--output-dir", signed_dir,
                              "--apk-key", args.apk_key, "--apk-public-key", args.apk_public_key, "--apk-tool", apk_tool])
                else:
                    log("生成并签名 opkg 索引（%d 个 IPK，usign 项目公钥）" % len(groups[ext]))
                    run_sign([sys.executable, SIGN_SCRIPT, "sign", "--input-dir", input_dir, "--output-dir", signed_dir,
                              "--opkg-key", args.opkg_key, "--opkg-public-key", args.opkg_public_key, "--usign", usign])
                for produced in sorted(signed_dir.iterdir()):
                    if produced.is_file():
                        shutil.copy2(produced, staging / produced.name)
            shutil.copy2(args.apk_public_key, staging / APK_PUBLIC_KEY_ASSET)
            shutil.copy2(args.opkg_public_key, staging / OPKG_PUBLIC_KEY_ASSET)
            build_source_zip(repo_root, version, staging / ("luci-app-giwifi-portal-%s.zip" % version))
            files = write_sha256_manifest(staging)
            metadata = {"generator": "giwifi-release-artifacts", "version": version, "release": release,
                        "versions": args.versions, "arches": args.arches, "signed": True}
            (staging / RELEASE_MARKER).write_text(json.dumps(metadata, ensure_ascii=False, sort_keys=True) + "\n", encoding="utf-8", newline="\n")
            log("暂存发布目录含 %d 个已哈希文件 + SHA256SUMS + 所有权标记" % len(files))
            verify_release(args, staging)
            validate_owned_output(args.output_dir)
            publish_staging(staging, args.output_dir)
            staging = None
            log("发布资产已原子发布: %s" % args.output_dir)
        finally:
            if staging is not None and staging.exists():
                shutil.rmtree(staging, ignore_errors=True)
            shutil.rmtree(work_root, ignore_errors=True)
    verify_release(args, args.output_dir)
    log("校验通过: SHA256SUMS、APK 原生签名、opkg Packages.sig 与全部 IPK")
    return 0


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description="构建、签名并汇总完整的多架构 OpenWrt 发布资产。")
    parser.add_argument("--output-dir", default=str(ROOT_DIR / "artifacts"), help="最终发布资产目录（默认仓库根 artifacts/）")
    parser.add_argument("--build-dir", default=str(ROOT_DIR / "dist" / "openwrt-release-build"), help="按架构缓存的 SDK 导出根目录")
    parser.add_argument("--repo-root", default=str(ROOT_DIR))
    parser.add_argument("--cache-dir", default=os.environ.get("OPENWRT_SDK_CACHE_DIR", str(Path.home() / ".cache" / "giwifi-openwrt-sdk")))
    parser.add_argument("--sdk-base-url", default=os.environ.get("OPENWRT_SDK_BASE_URL", builder.DEFAULT_SDK_BASE_URL))
    parser.add_argument("--git-mirror", default=os.environ.get("OPENWRT_GIT_MIRROR", ""))
    parser.add_argument("--go-mirror", default=os.environ.get("OPENWRT_GO_MIRROR", builder.DEFAULT_GO_MIRROR))
    parser.add_argument("--jobs", type=int, default=int(os.environ.get("OPENWRT_BUILD_JOBS", "0") or "0"), help="每个 SDK 构建的并行任务数，默认 CPU 核数")
    parser.add_argument("--versions", nargs="+", default=list(builder.KNOWN_ARCH_SDKS), help="要构建的 OpenWrt SDK 版本")
    parser.add_argument("--arches", nargs="+", default=list(builder.ARCH_TARGETS), help="要构建的 ARCH_PACKAGES 列表")
    parser.add_argument("--skip-build", action="store_true", help="复用 --build-dir 中已通过 SDK 校验的导出，仅汇总/签名")
    parser.add_argument("--verify-only", action="store_true", help="只校验既有 --output-dir（SHA256SUMS 与原生签名）")
    parser.add_argument("--apk-key", default=os.environ.get("GIWIFI_APK_SIGNING_KEY") or str(Path.home() / ".config" / "giwifi-portal" / "signing" / "apk" / "private-key.pem"))
    parser.add_argument("--opkg-key", default=os.environ.get("GIWIFI_OPKG_SIGNING_KEY") or str(Path.home() / ".config" / "giwifi-portal" / "signing" / "opkg" / "key-build"))
    parser.add_argument("--apk-public-key", default=os.environ.get("GIWIFI_APK_PUBLIC_KEY") or str(ROOT_DIR / "keys" / "apk" / "public-key.pem"))
    parser.add_argument("--opkg-public-key", default=os.environ.get("GIWIFI_OPKG_PUBLIC_KEY") or str(ROOT_DIR / "keys" / "opkg" / "key-build.pub"))
    parser.add_argument("--apk-tool", default=os.environ.get("GIWIFI_APK_TOOL", "apk"))
    parser.add_argument("--usign", default=os.environ.get("GIWIFI_USIGN", "usign"))
    args = parser.parse_args(argv)
    args.repo_root = Path(args.repo_root).expanduser().resolve()
    args.output_dir = Path(args.output_dir).expanduser().resolve()
    args.build_dir = Path(args.build_dir).expanduser().resolve()
    args.cache_dir = Path(args.cache_dir).expanduser().resolve()
    args.jobs = args.jobs if args.jobs > 0 else (os.cpu_count() or 2)
    return args


def main(argv=None):
    try:
        args = parse_args(argv)
        args.build_dir.mkdir(parents=True, exist_ok=True)
        args.output_dir.parent.mkdir(parents=True, exist_ok=True)
        return build_release(args)
    except (ReleaseFailure, OSError, ValueError) as error:
        print("[release-assets] 失败: %s" % error, file=sys.stderr, flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
