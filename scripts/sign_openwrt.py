#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""GiWiFi Portal OpenWrt 软件包原生签名与验签工具。

支持两类软件包的原生信任链：
  - OpenWrt 25.12+ APK v3：使用 apk-tools 的 adbsign 逐个重签，并立即用项目公钥验签；
  - OpenWrt 24.10 IPK（opkg）：保持 IPK 原始字节，生成 Packages/Packages.gz，
    再用 usign 对 Packages 生成原生 Packages.sig，索引中的 SHA256sum/Size 钉住每个包。

私钥只从外部文件读取，绝不写入输出目录或日志；默认读取当前用户配置目录，
也可用参数或环境变量 GIWIFI_APK_SIGNING_KEY / GIWIFI_OPKG_SIGNING_KEY 注入。
输入产物只读，所有签名都在新的输出目录中完成，不会覆盖原始构建产物。
"""
from __future__ import annotations

import argparse
import gzip
import hashlib
import io
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

ROOT_DIR = Path(__file__).resolve().parent.parent
DEFAULT_PRIVATE_DIR = Path.home() / ".config" / "giwifi-portal" / "signing"
DEFAULT_APK_PRIVATE_KEY = DEFAULT_PRIVATE_DIR / "apk" / "private-key.pem"
DEFAULT_OPKG_PRIVATE_KEY = DEFAULT_PRIVATE_DIR / "opkg" / "key-build"
DEFAULT_APK_PUBLIC_KEY = ROOT_DIR / "keys" / "apk" / "public-key.pem"
DEFAULT_OPKG_PUBLIC_KEY = ROOT_DIR / "keys" / "opkg" / "key-build.pub"


class SigningError(RuntimeError):
    """签名、验签或输入校验失败。"""


def log(message):
    """输出统一前缀的进度行。"""
    print("[sign-openwrt] %s" % message, flush=True)


def sha256_file(path):
    """流式计算文件 SHA-256。"""
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def require_file(path, description):
    """要求文件存在并返回规范化绝对路径；错误信息不回显文件内容。"""
    resolved = Path(path).expanduser().resolve()
    if not resolved.is_file():
        raise SigningError("缺少%s: %s" % (description, resolved))
    return resolved


def resolve_tool(command, description):
    """解析可执行工具，支持 PATH 中的命令名或显式绝对/相对路径。"""
    expanded = str(Path(command).expanduser())
    if os.path.dirname(expanded):
        candidate = Path(expanded).resolve()
        if candidate.is_file() and os.access(str(candidate), os.X_OK):
            return str(candidate)
    else:
        found = shutil.which(expanded)
        if found:
            return found
    raise SigningError("找不到可执行的%s: %s" % (description, command))


def run_tool(command, what, cwd=None):
    """运行外部签名工具；失败时携带退出码与截断后的 stderr/stdout。"""
    try:
        proc = subprocess.run(
            [str(part) for part in command],
            cwd=str(cwd) if cwd else None,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=300,
        )
    except OSError as error:
        raise SigningError("%s无法执行: %s" % (what, error)) from error
    except subprocess.TimeoutExpired as error:
        raise SigningError("%s超时（300 秒）" % what) from error
    if proc.returncode != 0:
        detail = (proc.stderr.strip() or proc.stdout.strip())[-2000:]
        raise SigningError("%s失败（退出码 %d）%s" % (what, proc.returncode, ("\n" + detail) if detail else ""))
    return proc


def discover_packages(directory, suffix):
    """只读取输入目录第一层的指定扩展名普通文件，按文件名稳定排序。"""
    directory = Path(directory)
    return sorted(
        (path for path in directory.iterdir() if path.is_file() and path.name.endswith(suffix)),
        key=lambda path: path.name,
    )


def normalize_member(name):
    """把 tar 成员路径归一化为无前导 ./ 的相对路径。"""
    while name.startswith("./"):
        name = name[2:]
    return name


def read_ipk_control(path):
    """读取 OpenWrt IPK（gzip 外层 tar）内 control.tar.gz 的 ./control 文本。"""
    try:
        with tarfile.open(str(path), mode="r:gz") as outer:
            member = next((item for item in outer.getmembers() if item.isfile() and normalize_member(item.name) == "control.tar.gz"), None)
            if member is None:
                raise SigningError("IPK 缺少 control.tar.gz: %s" % path)
            control_blob = outer.extractfile(member).read()
        with tarfile.open(fileobj=io.BytesIO(control_blob), mode="r:gz") as inner:
            member = next((item for item in inner.getmembers() if item.isfile() and normalize_member(item.name) == "control"), None)
            if member is None:
                raise SigningError("IPK 的 control.tar.gz 缺少 control: %s" % path)
            return inner.extractfile(member).read().decode("utf-8")
    except (tarfile.TarError, OSError, EOFError, UnicodeDecodeError) as error:
        raise SigningError("无法解析 IPK 控制信息 %s: %s" % (path, error)) from error


def parse_control_fields(text):
    """解析 Debian 风格控制字段的首行键值，忽略续行；仅用于元数据校验。"""
    fields = {}
    for line in text.splitlines():
        if not line or line[0] in " \t" or ":" not in line:
            continue
        key, value = line.split(":", 1)
        fields.setdefault(key.strip(), value.strip())
    return fields


def render_opkg_index(package_paths):
    """按 OpenWrt 24.10 的 ipkg-make-index.sh 格式生成确定性 Packages 索引。"""
    stanzas = []
    for path in indexable_ipk_paths(package_paths):
        path = Path(path)
        control = read_ipk_control(path)
        fields = parse_control_fields(control)
        for required in ("Package", "Version", "Architecture"):
            if not fields.get(required):
                raise SigningError("IPK control 缺少字段 %s: %s" % (required, path.name))
        lines = control.splitlines(keepends=True)
        description_index = next((index for index, line in enumerate(lines) if line.startswith("Description:")), None)
        if description_index is None:
            raise SigningError("IPK control 缺少 Description 字段: %s" % path.name)
        injected = [
            "Filename: %s\n" % path.name,
            "Size: %d\n" % path.stat().st_size,
            "SHA256sum: %s\n" % sha256_file(path),
        ]
        rendered = "".join(lines[:description_index]) + "".join(injected) + "".join(lines[description_index:])
        if not rendered.endswith("\n"):
            rendered += "\n"
        stanzas.append(rendered)
    if not stanzas:
        raise SigningError("输入目录没有可写入 opkg 索引的 IPK 软件包")
    # 官方脚本每个包后额外 echo 一个空行，因此文件（含末条记录）以两个 LF 结尾。
    return "".join(stanza + "\n" for stanza in stanzas).encode("utf-8")


def indexable_ipk_paths(package_paths):
    """返回应进入普通 opkg 索引的 IPK；与官方脚本一致排除 kernel/libc。"""
    return [Path(path) for path in package_paths if Path(path).name.split("_", 1)[0] not in ("kernel", "libc")]


def gzip_deterministic(data):
    """生成不包含时间戳和原文件名的确定性 gzip 数据。"""
    buffer = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=buffer, compresslevel=9, mtime=0) as handle:
        handle.write(data)
    return buffer.getvalue()


def parse_opkg_index(data):
    """解析已生成或待验签的 Packages，返回包字段列表。"""
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as error:
        raise SigningError("Packages 索引不是合法 UTF-8") from error
    entries = []
    for block in text.strip().split("\n\n"):
        if not block.strip():
            continue
        fields = parse_control_fields(block)
        if fields:
            entries.append(fields)
    return entries


def check_apk_tool(apk_tool):
    """只接受支持 APK v3 adbsign 的 apk-tools 3.x。"""
    proc = run_tool([apk_tool, "--version"], "查询 apk-tools 版本")
    first = proc.stdout.strip().splitlines()[0] if proc.stdout.strip() else ""
    if not first.startswith("apk-tools 3."):
        raise SigningError("需要支持 adbsign 的 apk-tools 3.x，当前为: %s" % (first or "未知版本"))
    return first


def sign_apk_packages(staging_dir, package_paths, apk_key, apk_public_key, apk_tool):
    """复制 APK 到输出暂存目录后原位重签副本；源文件只读，最终用项目公钥强制验签。"""
    results = []
    with tempfile.TemporaryDirectory(prefix="giwifi-apk-trust-") as temp_dir:
        trust_dir = Path(temp_dir)
        shutil.copyfile(str(apk_public_key), str(trust_dir / "public-key.pem"))
        for source in package_paths:
            target = staging_dir / source.name
            shutil.copy2(str(source), str(target))
            before = run_tool([apk_tool, "adbdump", "--format", "json", str(source)], "读取签名前 APK 元数据")
            # CI 产物可能带不可信的临时签名；--allow-untrusted 仅用于读取并替换旧签名，
            # --reset-signatures 删除旧签名，新签名写入后立即以项目公钥单独验签。
            run_tool([
                apk_tool, "--allow-untrusted", "adbsign", "--reset-signatures",
                "--sign-key", str(apk_key), str(target),
            ], "APK 重签 %s" % source.name)
            after = run_tool([apk_tool, "adbdump", "--format", "json", str(target)], "读取签名后 APK 元数据")
            if before.stdout != after.stdout:
                raise SigningError("APK 重签后元数据或内容哈希发生变化: %s" % source.name)
            run_tool([apk_tool, "verify", "--keys-dir", str(trust_dir), str(target)], "APK 项目公钥验签 %s" % source.name)
            digest = sha256_file(target)
            results.append({"name": target.name, "sha256": digest, "size": target.stat().st_size})
            log("APK 已签名并验签: %s（%d 字节，SHA-256 %s）" % (target.name, target.stat().st_size, digest))
    return results


def sign_opkg_feed(staging_dir, package_paths, opkg_key, opkg_public_key, usign):
    """复制 IPK 原字节到输出目录，生成并 usign 签名 opkg 软件源索引。"""
    copied = []
    for source in indexable_ipk_paths(package_paths):
        target = staging_dir / source.name
        shutil.copy2(str(source), str(target))
        copied.append(target)
    packages_bytes = render_opkg_index(copied)
    (staging_dir / "Packages").write_bytes(packages_bytes)
    (staging_dir / "Packages.gz").write_bytes(gzip_deterministic(packages_bytes))
    run_tool([usign, "-S", "-m", "Packages", "-s", str(opkg_key), "-x", "Packages.sig"], "usign 签署 opkg 索引", cwd=staging_dir)
    run_tool([usign, "-V", "-m", "Packages", "-p", str(opkg_public_key), "-x", "Packages.sig"], "usign 项目公钥验签 opkg 索引", cwd=staging_dir)
    public_fp = run_tool([usign, "-F", "-p", str(opkg_public_key)], "读取 usign 公钥指纹").stdout.strip()
    signature_fp = run_tool([usign, "-F", "-x", str(staging_dir / "Packages.sig")], "读取 usign 签名指纹").stdout.strip()
    if not public_fp or public_fp != signature_fp:
        raise SigningError("usign 签名指纹与项目公钥不匹配: 公钥=%r 签名=%r" % (public_fp, signature_fp))
    if gzip.decompress((staging_dir / "Packages.gz").read_bytes()) != packages_bytes:
        raise SigningError("Packages.gz 与已签名的 Packages 不一致")
    entries = parse_opkg_index(packages_bytes)
    if len(entries) != len(copied):
        raise SigningError("opkg 索引条目数与 IPK 数量不一致: %d != %d" % (len(entries), len(copied)))
    for entry in entries:
        package_file = staging_dir / entry.get("Filename", "")
        try:
            size_matches = package_file.is_file() and package_file.stat().st_size == int(entry.get("Size", "-1"))
        except ValueError:
            size_matches = False
        if not size_matches or sha256_file(package_file) != entry.get("SHA256sum"):
            raise SigningError("opkg 索引中的包校验信息不匹配: %s" % entry.get("Package"))
    log("opkg 索引已签名并验签: %d 个 IPK，usign 指纹 %s" % (len(copied), public_fp))
    return {
        "packages": [{"name": entry["Package"], "version": entry.get("Version", ""), "architecture": entry.get("Architecture", ""), "filename": entry.get("Filename", ""), "sha256": entry.get("SHA256sum", "")} for entry in entries],
        "usign_fingerprint": public_fp,
        "packages_sha256": hashlib.sha256(packages_bytes).hexdigest(),
        "packages_gz_sha256": sha256_file(staging_dir / "Packages.gz"),
        "packages_sig_sha256": sha256_file(staging_dir / "Packages.sig"),
    }


def sign_packages(args):
    """处理 sign 子命令：校验输入和密钥、在暂存目录签名/验签、成功后原子发布输出目录。"""
    input_dir = Path(args.input_dir).expanduser().resolve()
    if not input_dir.is_dir():
        raise SigningError("输入目录不存在: %s" % input_dir)
    output_dir = Path(args.output_dir).expanduser().resolve()
    if output_dir.exists():
        raise SigningError("输出路径已存在，拒绝覆盖（请指定新的输出目录）: %s" % output_dir)
    apk_paths = discover_packages(input_dir, ".apk")
    ipk_paths = discover_packages(input_dir, ".ipk")
    if not apk_paths and not ipk_paths:
        raise SigningError("输入目录没有 .apk 或 .ipk 软件包: %s" % input_dir)

    apk_config = None
    if apk_paths:
        apk_key = require_file(args.apk_key, " APK 签名私钥（--apk-key 或 GIWIFI_APK_SIGNING_KEY）")
        apk_public_key = require_file(args.apk_public_key, " APK 公钥（--apk-public-key 或 GIWIFI_APK_PUBLIC_KEY）")
        apk_tool = resolve_tool(args.apk_tool, " apk-tools（--apk-tool 或 GIWIFI_APK_TOOL）")
        log("APK 签名工具: %s" % check_apk_tool(apk_tool))
        apk_config = (apk_key, apk_public_key, apk_tool)
    opkg_config = None
    if ipk_paths:
        opkg_key = require_file(args.opkg_key, " opkg 签名私钥（--opkg-key 或 GIWIFI_OPKG_SIGNING_KEY）")
        opkg_public_key = require_file(args.opkg_public_key, " opkg 公钥（--opkg-public-key 或 GIWIFI_OPKG_PUBLIC_KEY）")
        usign = resolve_tool(args.usign, " usign（--usign 或 GIWIFI_USIGN）")
        opkg_config = (opkg_key, opkg_public_key, usign)

    try:
        output_dir.parent.mkdir(parents=True, exist_ok=True)
    except OSError as error:
        raise SigningError("无法创建输出父目录 %s: %s" % (output_dir.parent, error)) from error
    staging_dir = Path(tempfile.mkdtemp(prefix=".%s.tmp-" % output_dir.name, dir=str(output_dir.parent)))
    try:
        os.chmod(str(staging_dir), 0o755)
        if apk_config:
            sign_apk_packages(staging_dir, apk_paths, *apk_config)
        if opkg_config:
            sign_opkg_feed(staging_dir, ipk_paths, *opkg_config)
        os.replace(str(staging_dir), str(output_dir))
    except BaseException:
        shutil.rmtree(str(staging_dir), ignore_errors=True)
        raise
    log("签名输出目录已发布: %s" % output_dir)
    return 0


def verify_signed_directory(directory, apk_tool=None, usign=None, apk_public_key=None, opkg_public_key=None):
    """验证目录内全部已签 APK 或已签 opkg 软件源；任何篡改或公钥不匹配均抛出异常。"""
    directory = Path(directory).expanduser().resolve()
    if not directory.is_dir():
        raise SigningError("待验证目录不存在: %s" % directory)
    apk_paths = discover_packages(directory, ".apk")
    ipk_paths = discover_packages(directory, ".ipk")
    if not apk_paths and not ipk_paths:
        raise SigningError("待验证目录没有 .apk 或 .ipk 软件包: %s" % directory)
    summary = {"apk": [], "opkg": {}}
    if apk_paths:
        if not apk_tool:
            raise SigningError("验证 APK 需要指定 apk-tools")
        apk_tool = resolve_tool(apk_tool, " apk-tools")
        log("APK 验签工具: %s" % check_apk_tool(apk_tool))
        public_key = require_file(apk_public_key or DEFAULT_APK_PUBLIC_KEY, " APK 公钥")
        with tempfile.TemporaryDirectory(prefix="giwifi-apk-verify-") as temp_dir:
            trust_dir = Path(temp_dir)
            shutil.copyfile(str(public_key), str(trust_dir / "public-key.pem"))
            for path in apk_paths:
                run_tool([apk_tool, "verify", "--keys-dir", str(trust_dir), str(path)], "APK 公钥验签 %s" % path.name)
                digest = sha256_file(path)
                summary["apk"].append({"name": path.name, "sha256": digest})
                log("APK 验签通过: %s（SHA-256 %s）" % (path.name, digest))
    if ipk_paths:
        if not usign:
            raise SigningError("验证 opkg 软件源需要指定 usign")
        usign = resolve_tool(usign, " usign")
        public_key = require_file(opkg_public_key or DEFAULT_OPKG_PUBLIC_KEY, " opkg 公钥")
        packages_path = directory / "Packages"
        compressed_path = directory / "Packages.gz"
        signature_path = directory / "Packages.sig"
        for path, description in ((packages_path, "Packages 索引"), (compressed_path, "Packages.gz"), (signature_path, "Packages.sig")):
            if not path.is_file():
                raise SigningError("已签 opkg 软件源缺少%s: %s" % (description, path))
        packages_bytes = packages_path.read_bytes()
        try:
            compressed_matches = gzip.decompress(compressed_path.read_bytes()) == packages_bytes
        except (OSError, EOFError):
            compressed_matches = False
        if not compressed_matches:
            raise SigningError("Packages.gz 与 Packages 不一致")
        run_tool([usign, "-V", "-m", "Packages", "-p", str(public_key), "-x", "Packages.sig"], "usign 公钥验签 opkg 索引", cwd=directory)
        public_fp = run_tool([usign, "-F", "-p", str(public_key)], "读取 usign 公钥指纹").stdout.strip()
        signature_fp = run_tool([usign, "-F", "-x", str(signature_path)], "读取 usign 签名指纹").stdout.strip()
        if not public_fp or public_fp != signature_fp:
            raise SigningError("usign 签名与公钥指纹不一致")
        entries = parse_opkg_index(packages_bytes)
        # 发布资产在同一扁平目录内汇总五个架构：后端 giwifi-portal 会在不同 Architecture
        # 上重复出现，必须按 (Package, Architecture, Version) 判重，而不是仅按包名。
        identities = [(entry.get("Package", ""), entry.get("Architecture", ""), entry.get("Version", "")) for entry in entries]
        indexed_ipks = indexable_ipk_paths(ipk_paths)
        if len(entries) != len(indexed_ipks) or any(not all(identity) for identity in identities) or len(set(identities)) != len(identities):
            raise SigningError("Packages 条目与目录内 IPK 数量或包身份不一致")
        expected = {path.name: path for path in indexed_ipks}
        seen = set()
        for entry in entries:
            filename = entry.get("Filename", "")
            if not filename or Path(filename).name != filename or filename not in expected or filename in seen:
                raise SigningError("Packages 的 Filename 非法或重复: %r" % filename)
            seen.add(filename)
            path = expected[filename]
            try:
                size_matches = path.stat().st_size == int(entry.get("Size", "-1"))
            except ValueError:
                size_matches = False
            if not size_matches or sha256_file(path) != entry.get("SHA256sum"):
                raise SigningError("IPK 与已签索引中的大小或 SHA-256 不一致: %s" % filename)
            log("IPK 经已签索引校验通过: %s（SHA-256 %s）" % (filename, entry.get("SHA256sum")))
        summary["opkg"] = {"count": len(entries), "usign_fingerprint": public_fp}
        log("opkg 软件源验签通过: %d 个 IPK，usign 指纹 %s" % (len(entries), public_fp))
    return summary


def verify_command(args):
    """处理 verify 子命令。"""
    summary = verify_signed_directory(
        args.directory, apk_tool=args.apk_tool, usign=args.usign,
        apk_public_key=args.apk_public_key, opkg_public_key=args.opkg_public_key,
    )
    log("验证完成: APK %d 个，IPK %d 个" % (len(summary["apk"]), summary["opkg"].get("count", 0)))
    return 0


def build_parser():
    """构造命令行解析器；私钥/公钥路径均可由环境变量提供，便于本地与 CI 注入。"""
    parser = argparse.ArgumentParser(
        description="签名或验证 OpenWrt 原生软件包（25.12+ APK v3 与 24.10 IPK/opkg）。",
        epilog="私钥仅保存在仓库外；公钥默认读取仓库 keys/ 目录。",
    )
    subparsers = parser.add_subparsers(dest="command", required=True)

    sign = subparsers.add_parser("sign", help="签名输入目录中的全部 APK/IPK，输出到新的目录")
    sign.add_argument("--input-dir", required=True, help="待签名的 OpenWrt 原生软件包目录（只读）")
    sign.add_argument("--output-dir", required=True, help="新的签名输出目录；已存在时拒绝覆盖")
    sign.add_argument("--apk-key", default=os.environ.get("GIWIFI_APK_SIGNING_KEY") or str(DEFAULT_APK_PRIVATE_KEY), help="APK ECDSA P-256 私钥文件，默认 $HOME/.config/giwifi-portal/signing/apk/private-key.pem")
    sign.add_argument("--apk-public-key", default=os.environ.get("GIWIFI_APK_PUBLIC_KEY") or str(DEFAULT_APK_PUBLIC_KEY), help="用于签后强制验签的 APK 公钥，默认仓库 keys/apk/public-key.pem")
    sign.add_argument("--opkg-key", default=os.environ.get("GIWIFI_OPKG_SIGNING_KEY") or str(DEFAULT_OPKG_PRIVATE_KEY), help="usign 私钥文件，默认 $HOME/.config/giwifi-portal/signing/opkg/key-build")
    sign.add_argument("--opkg-public-key", default=os.environ.get("GIWIFI_OPKG_PUBLIC_KEY") or str(DEFAULT_OPKG_PUBLIC_KEY), help="用于签后强制验签的 opkg usign 公钥，默认仓库 keys/opkg/key-build.pub")
    sign.add_argument("--apk-tool", default=os.environ.get("GIWIFI_APK_TOOL") or "apk", help="apk-tools 3.x 可执行文件，默认 PATH 中的 apk 或 GIWIFI_APK_TOOL")
    sign.add_argument("--usign", default=os.environ.get("GIWIFI_USIGN") or "usign", help="OpenWrt usign 可执行文件，默认 PATH 中的 usign 或 GIWIFI_USIGN")
    sign.set_defaults(handler=sign_packages)

    verify = subparsers.add_parser("verify", help="仅使用公钥验证已签 APK 或已签 opkg 软件源")
    verify.add_argument("--dir", dest="directory", required=True, help="已签产物目录")
    verify.add_argument("--apk-public-key", default=os.environ.get("GIWIFI_APK_PUBLIC_KEY") or str(DEFAULT_APK_PUBLIC_KEY), help="APK 公钥文件，默认仓库 keys/apk/public-key.pem")
    verify.add_argument("--opkg-public-key", default=os.environ.get("GIWIFI_OPKG_PUBLIC_KEY") or str(DEFAULT_OPKG_PUBLIC_KEY), help="opkg usign 公钥文件，默认仓库 keys/opkg/key-build.pub")
    verify.add_argument("--apk-tool", default=os.environ.get("GIWIFI_APK_TOOL") or "apk", help="apk-tools 3.x 可执行文件，默认 PATH 中的 apk 或 GIWIFI_APK_TOOL")
    verify.add_argument("--usign", default=os.environ.get("GIWIFI_USIGN") or "usign", help="OpenWrt usign 可执行文件，默认 PATH 中的 usign 或 GIWIFI_USIGN")
    verify.set_defaults(handler=verify_command)
    return parser


def main(argv=None):
    """命令行入口：成功返回 0，签名/验签失败返回 1 并输出诊断。"""
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return args.handler(args)
    except SigningError as error:
        print("[sign-openwrt] 错误: %s" % error, file=sys.stderr, flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
