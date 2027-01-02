# -*- coding: utf-8 -*-
"""发布产物归一化命名与受控输出目录的单元测试。"""
import hashlib
import importlib.util
import json
import os
import shutil
import subprocess
import tempfile
import unittest
import zipfile
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
INSTALL_SCRIPT = ROOT / "scripts" / "install.sh"


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class ReleasePackagingTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tool = load_module("giwifi_openwrt_packages", ROOT / ".github" / "scripts" / "test_openwrt_packages.py")

    def test_release_names_match_installer_contract(self):
        f = self.tool.release_package_name
        self.assertEqual(f("backend", "giwifi-portal_1.0.0-r1_x86_64.ipk", "1.0.0", "1", "ipk"), "giwifi-portal_1.0.0-r1_x86_64.ipk")
        self.assertEqual(f("backend", "giwifi-portal-1.0.0-r1.apk", "1.0.0", "1", "apk"), "giwifi-portal-1.0.0-r1-x86_64.apk")
        self.assertEqual(f("luci", "luci-app-giwifi-portal_1.0.0-r1_all.ipk", "1.0.0", "1", "ipk"), "luci-app-giwifi-portal_1.0.0-r1_all.ipk")
        self.assertEqual(f("luci", "luci-app-giwifi-portal-1.0.0-r1.apk", "1.0.0", "1", "apk"), "luci-app-giwifi-portal-1.0.0-r1.apk")
        self.assertEqual(f("i18n", "luci-i18n-giwifi-portal-zh-cn_0.261220.61591_all.ipk", "1.0.0", "1", "ipk"), "luci-i18n-giwifi-portal-zh-cn_0.261220.61591_all.ipk")
        self.assertEqual(f("i18n", "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.apk", "1.0.0", "1", "apk"), "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.apk")
        # 预发布候选版的连字符只属于 PKG_VERSION，必须完整保留到发布资产名与安装器约定中。
        self.assertEqual(f("backend", "giwifi-portal-1.0.0_rc1-r1.apk", "1.0.0_rc1", "1", "apk"), "giwifi-portal-1.0.0_rc1-r1-x86_64.apk")
        self.assertEqual(f("backend", "giwifi-portal_1.0.0_rc1-r1_x86_64.ipk", "1.0.0_rc1", "1", "ipk"), "giwifi-portal_1.0.0_rc1-r1_x86_64.ipk")
        self.assertEqual(f("luci", "luci-app-giwifi-portal_1.0.0_rc1-r1_all.ipk", "1.0.0_rc1", "1", "ipk"), "luci-app-giwifi-portal_1.0.0_rc1-r1_all.ipk")
        self.assertEqual(f("luci", "luci-app-giwifi-portal-1.0.0_rc1-r1.apk", "1.0.0_rc1", "1", "apk"), "luci-app-giwifi-portal-1.0.0_rc1-r1.apk")

    def test_foreign_output_directory_is_refused_without_deletion(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            foreign = root / "precious"
            foreign.mkdir()
            sentinel = foreign / "notes.txt"
            sentinel.write_text("keep me", encoding="utf-8")
            with self.assertRaises(self.tool.BuildFailure):
                self.tool.validate_output_directory(foreign, root)
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "keep me")
            for protected in (root, Path.home()):
                with self.assertRaises(self.tool.BuildFailure):
                    self.tool.validate_output_directory(protected, root)

    def test_publish_normalizes_and_only_replaces_owned_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = root / "repo"
            repo.mkdir()
            raw = root / "raw"
            raw.mkdir()
            packages = []
            for label, name in (
                ("backend", "giwifi-portal_1.0.0-r1_x86_64.ipk"),
                ("luci", "luci-app-giwifi-portal_1.0.0-r1_all.ipk"),
                ("i18n", "luci-i18n-giwifi-portal-zh-cn_0.261220.61591_all.ipk"),
            ):
                path = raw / name
                path.write_bytes(("payload-" + label).encode())
                packages.append((label, path))
            output = repo / "dist" / "export"
            result = self.tool.publish_package_directory(output, packages, "1.0.0", "1", "ipk", repo)
            self.assertEqual([p.name for p in result], [
                "giwifi-portal_1.0.0-r1_x86_64.ipk",
                "luci-app-giwifi-portal_1.0.0-r1_all.ipk",
                "luci-i18n-giwifi-portal-zh-cn_0.261220.61591_all.ipk",
            ])
            self.assertTrue(all(p.is_file() and p.parent == output for p in result))
            marker = json.loads((output / self.tool.OUTPUT_MARKER).read_text(encoding="utf-8"))
            self.assertEqual(marker["generator"], "giwifi-openwrt-packages")
            # 带所有权标记且仅含脚本产物时允许再次发布，并清理旧目录备份。
            result2 = self.tool.publish_package_directory(output, packages, "1.0.0", "1", "ipk", repo)
            self.assertEqual([p.name for p in result2], [p.name for p in result])
            self.assertEqual(sorted(p.name for p in output.iterdir()), sorted([".giwifi-package-output.json", "giwifi-portal_1.0.0-r1_x86_64.ipk", "luci-app-giwifi-portal_1.0.0-r1_all.ipk", "luci-i18n-giwifi-portal-zh-cn_0.261220.61591_all.ipk"]))
            self.assertEqual([p.name for p in output.parent.iterdir()], ["export"])
            # 用户向脚本输出目录放入未知文件后必须拒绝整体替换且保留文件。
            sentinel = output / "notes.txt"
            sentinel.write_text("do not delete", encoding="utf-8")
            with self.assertRaises(self.tool.BuildFailure):
                self.tool.publish_package_directory(output, packages, "1.0.0", "1", "ipk", repo)
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "do not delete")


@unittest.skipIf(os.name != "posix", "在线安装器行为测试需要 POSIX sh 与伪造的包管理器命令")
class InstallerVersionGuardTest(unittest.TestCase):
    """通过伪造 PATH 中的 apk/opkg/wget/id，端到端验证在线安装器的防降级判定。"""

    VERSION = "1.0.0_rc1"
    RELEASE = "1"
    PUBLIC_TAG = "v1.0.0-rc1"
    I18N_VERSION = "0.261220.61591"

    def _prepare(self, root, manager="apk", installed=None):
        ext = "apk" if manager == "apk" else "ipk"
        bindir = root / "bin"
        source = root / "source"
        sysbin = root / "sysbin"
        bindir.mkdir()
        source.mkdir()
        sysbin.mkdir()
        # 隔离系统 PATH：某些开发机可能同时装有真实 apk/opkg，会让包管理器探测偏离本用例。
        for tool in ("awk", "basename", "cat", "chmod", "cp", "grep", "head", "mkdir", "mktemp", "rm", "sed", "sh", "sha256sum", "tr", "wc"):
            found = shutil.which(tool)
            self.assertIsNotNone(found, "测试环境缺少基础工具: %s" % tool)
            (sysbin / tool).symlink_to(found)
        log = root / "calls.log"
        db = root / "installed.db"
        db.write_text("".join("%s %s\n" % item for item in (installed or {}).items()), encoding="utf-8")

        def write_exe(name, body):
            path = bindir / name
            path.write_text("#!/bin/sh\n" + body, encoding="utf-8")
            path.chmod(0o755)

        # 以 root 身份门槛不依赖当前测试用户；只伪造 id -u。
        write_exe("id", 'if [ "$1" = "-u" ]; then echo 0; exit 0; fi\nexit 1\n')
        write_exe("wget", '''
dest=""; url=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -O) dest="$2"; shift 2 ;;
        -q) shift ;;
        *) url="$1"; shift ;;
    esac
done
printf '%s\n' "$url" >> "$FAKE_URLS"
src="${FAKE_SOURCE%/}/$(basename "$url")"
[ -f "$src" ] || exit 1
cp "$src" "$dest"
''')
        write_exe("apk", '''
printf 'apk %s\\n' "$*" >> "$FAKE_LOG"
cmd="$1"; shift
case "$cmd" in
    list)
        [ "${FAKE_APK_QUERY_FAIL:-0}" = "1" ] && exit 1
        awk '{ print $1, $2 }' "$FAKE_DB"
        ;;
    verify) [ "${FAKE_APK_VERIFY_FAIL:-0}" = "1" ] && exit 1; exit 0 ;;
    add) exit 0 ;;
esac
exit 0
''')
        write_exe("opkg", '''
printf 'opkg %s\\n' "$*" >> "$FAKE_LOG"
cmd="$1"; shift
case "$cmd" in
    status)
        [ "${FAKE_OPKG_QUERY_FAIL:-0}" = "1" ] && exit 1
        awk '{ printf "Package: %s\\nVersion: %s\\nStatus: install user installed\\n\\n", $1, $2 }' "$FAKE_DB"
        ;;
    install) exit 0 ;;
esac
exit 0
''')
        write_exe("usign", '''
printf 'usign %s\\n' "$*" >> "$FAKE_LOG"
[ "${FAKE_USIGN_FAIL:-0}" = "1" ] && exit 1
exit 0
''')
        # 本用例只保留被测包管理器，防止另一实现的伪造命令干扰探测优先级。
        (bindir / ("opkg" if manager == "apk" else "apk")).unlink()
        if ext == "apk":
            names = [
                "giwifi-portal-%s-r%s-x86_64.apk" % (self.VERSION, self.RELEASE),
                "luci-app-giwifi-portal-%s-r%s.apk" % (self.VERSION, self.RELEASE),
                "luci-i18n-giwifi-portal-zh-cn-%s.apk" % self.I18N_VERSION,
            ]
        else:
            names = [
                "giwifi-portal_%s-r%s_x86_64.ipk" % (self.VERSION, self.RELEASE),
                "luci-app-giwifi-portal_%s-r%s_all.ipk" % (self.VERSION, self.RELEASE),
                "luci-i18n-giwifi-portal-zh-cn_%s_all.ipk" % self.I18N_VERSION,
            ]
        sums = []
        package_payloads = []
        for index, name in enumerate(names):
            payload = ("payload-%d-%s" % (index, ext)).encode("utf-8")
            (source / name).write_bytes(payload)
            package_payloads.append((name, payload))
            sums.append("%s  %s" % (hashlib.sha256(payload).hexdigest(), name))
        extras = {
            # 安装器固定项目公钥指纹；桩产物使用仓库真实公钥字节（伪造签名工具不做密码验证）。
            "giwifi-apk-public-key.pem": (ROOT / "keys" / "apk" / "public-key.pem").read_bytes(),
            "giwifi-opkg-key-build.pub": (ROOT / "keys" / "opkg" / "key-build.pub").read_bytes(),
        }
        if ext == "ipk":
            stanzas = []
            for index, (name, payload) in enumerate(package_payloads):
                stanzas.append("\n".join([
                    "Package: fixture-%d" % index,
                    "Version: fixture",
                    "Architecture: all",
                    "Filename: %s" % name,
                    "Size: %d" % len(payload),
                    "SHA256sum: %s" % hashlib.sha256(payload).hexdigest(),
                    "Description: test fixture",
                    "",
                ]) + "\n")
            extras["Packages"] = "".join(stanzas).encode("utf-8")
            extras["Packages.sig"] = b"FAKE-USIGN-SIGNATURE\n"
        for name, payload in extras.items():
            (source / name).write_bytes(payload)
            sums.append("%s  %s" % (hashlib.sha256(payload).hexdigest(), name))
        (source / "SHA256SUMS").write_text("\n".join(sums) + "\n", encoding="utf-8")
        env = os.environ.copy()
        for key in ("GIWIFI_VERSION", "GIWIFI_RELEASE", "GIWIFI_I18N_VERSION", "GIWIFI_ALLOW_DOWNGRADE",
                    "GIWIFI_REF", "GIWIFI_BASE", "GIWIFI_REPO", "GIWIFI_TAG"):
            env.pop(key, None)
        env.update({
            "PATH": str(bindir) + os.pathsep + str(sysbin),
            "FAKE_LOG": str(log),
            "FAKE_URLS": str(root / "urls.log"),
            "FAKE_SOURCE": str(source),
            "FAKE_DB": str(db),
            "GIWIFI_ARCH": "x86_64",
            "GIWIFI_APK_KEYS_DIR": str(root / "apk-keys"),
            "PYTHONDONTWRITEBYTECODE": "1",
        })
        return env, log, ext

    def _run(self, env):
        proc = subprocess.run(["sh", str(INSTALL_SCRIPT)], env=env, text=True, encoding="utf-8", errors="replace", capture_output=True, timeout=30)
        return proc.returncode, proc.stdout + proc.stderr

    def test_default_downloads_come_from_versioned_github_release(self):
        """默认不得再从仓库分支 raw/artifacts 下载；每份清单、包、公钥和索引均指向对应 Release 标签。"""
        for manager in ("apk", "opkg"):
            with self.subTest(manager=manager), tempfile.TemporaryDirectory() as tmp:
                env, log, ext = self._prepare(Path(tmp), manager, {})
                rc, output = self._run(env)
                self.assertEqual(rc, 0, output)
                prefix = "https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/%s/" % self.PUBLIC_TAG
                if ext == "apk":
                    names = [
                        "giwifi-portal-%s-r%s-x86_64.apk" % (self.VERSION, self.RELEASE),
                        "luci-app-giwifi-portal-%s-r%s.apk" % (self.VERSION, self.RELEASE),
                        "luci-i18n-giwifi-portal-zh-cn-%s.apk" % self.I18N_VERSION,
                    ]
                else:
                    names = [
                        "giwifi-portal_%s-r%s_x86_64.ipk" % (self.VERSION, self.RELEASE),
                        "luci-app-giwifi-portal_%s-r%s_all.ipk" % (self.VERSION, self.RELEASE),
                        "luci-i18n-giwifi-portal-zh-cn_%s_all.ipk" % self.I18N_VERSION,
                    ]
                names += ["giwifi-apk-public-key.pem"] if ext == "apk" else ["Packages", "Packages.sig", "giwifi-opkg-key-build.pub"]
                expected = [prefix + "SHA256SUMS"] + [prefix + name for name in names]
                urls = Path(env["FAKE_URLS"]).read_text(encoding="utf-8").splitlines()
                self.assertEqual(urls, expected)
                self.assertNotIn("raw.githubusercontent.com", "\n".join(urls))
                self.assertNotIn("/artifacts/", "\n".join(urls))
                self.assertIn(prefix.rstrip("/"), output)

    def test_release_tag_override_and_explicit_https_mirror(self):
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "apk", {})
            env["GIWIFI_REF"] = "v1.0.0-rc2"
            rc, output = self._run(env)
            self.assertEqual(rc, 0, output)
            urls = Path(env["FAKE_URLS"]).read_text(encoding="utf-8").splitlines()
            self.assertTrue(urls)
            self.assertTrue(all(url.startswith("https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/v1.0.0-rc2/") for url in urls))
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "apk", {})
            env["GIWIFI_BASE"] = "https://mirror.example/giwifi/assets/"
            rc, output = self._run(env)
            self.assertEqual(rc, 0, output)
            urls = Path(env["FAKE_URLS"]).read_text(encoding="utf-8").splitlines()
            self.assertTrue(urls)
            self.assertTrue(all(url.startswith("https://mirror.example/giwifi/assets/") for url in urls))

    def test_release_tag_cannot_inject_path_or_query_before_network(self):
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "apk", {})
            env["GIWIFI_REF"] = "v1.0.0/../../other"
            rc, output = self._run(env)
            self.assertNotEqual(rc, 0)
            self.assertIn("GIWIFI_REF 含非法字符", output)
            self.assertFalse(Path(env["FAKE_URLS"]).exists())
            self.assertFalse(log.exists())

    def test_apk_newer_installed_is_refused_before_install(self):
        newer = {
            "giwifi-portal": "1.1.0-r1",
            "luci-app-giwifi-portal": "1.1.0-r1",
            "luci-i18n-giwifi-portal-zh-cn": "0.261221.1",
        }
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "apk", newer)
            rc, output = self._run(env)
            calls = log.read_text(encoding="utf-8")
            self.assertNotEqual(rc, 0)
            self.assertIn("拒绝降级", output)
            for name in newer:
                self.assertIn(name, output)
            self.assertIn("apk list --installed --manifest", calls)
            self.assertNotIn("apk add", calls)

    def test_apk_single_newer_package_or_newer_revision_is_refused(self):
        for label, package, version in (
            ("仅 LuCI 主版本更高", "luci-app-giwifi-portal", "1.0.1-r1"),
            ("仅后端发布号更高", "giwifi-portal", "1.0.0-r2"),
        ):
            with self.subTest(label), tempfile.TemporaryDirectory() as tmp:
                env, log, _ = self._prepare(Path(tmp), "apk", {package: version})
                rc, output = self._run(env)
                self.assertNotEqual(rc, 0)
                self.assertIn("拒绝降级", output)
                self.assertIn(package, output)
                self.assertNotIn("apk add", log.read_text(encoding="utf-8"))

    def test_apk_older_or_equal_versions_are_allowed(self):
        installed = {
            "giwifi-portal": "0.9.9-r9",
            "luci-app-giwifi-portal": "1.0.0_rc1-r1",
            "luci-i18n-giwifi-portal-zh-cn": "0.261220.1",
        }
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "apk", installed)
            rc, output = self._run(env)
            self.assertIn(rc, (0,), output)
            calls = log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len([line for line in calls if line.startswith("apk add ")]), 1)
            self.assertIn("[OK] luci-i18n-giwifi-portal-zh-cn-0.261220.61591.apk", output)

    def test_apk_explicit_override_allows_downgrade_with_warning(self):
        newer = {"luci-app-giwifi-portal": "2.0.0-r1"}
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "apk", newer)
            env["GIWIFI_ALLOW_DOWNGRADE"] = "1"
            rc, output = self._run(env)
            self.assertEqual(rc, 0, output)
            self.assertIn("[WARN]", output)
            self.assertIn("继续降级", output)
            calls = log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len([line for line in calls if line.startswith("apk add ")]), 1)

    def test_opkg_newer_revision_is_refused_and_explicit_override_allowed(self):
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "opkg", {"giwifi-portal": "1.0.0-r2"})
            rc, output = self._run(env)
            self.assertNotEqual(rc, 0)
            self.assertIn("拒绝降级", output)
            self.assertIn("giwifi-portal 已安装 1.0.0-r2，目标 1.0.0_rc1-r1", output)
            self.assertIn("opkg status", log.read_text(encoding="utf-8"))
            self.assertNotIn("opkg install", log.read_text(encoding="utf-8"))
            env["GIWIFI_ALLOW_DOWNGRADE"] = "1"
            rc, output = self._run(env)
            self.assertEqual(rc, 0, output)
            self.assertIn("[WARN]", output)
            calls = log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len([line for line in calls if line.startswith("opkg install ")]), 1)

    def test_opkg_older_and_equal_versions_are_allowed(self):
        installed = {
            "giwifi-portal": "0.9.9-r0",
            "luci-app-giwifi-portal": "1.0.0_rc1-r1",
            "luci-i18n-giwifi-portal-zh-cn": "0.0.1",
        }
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "opkg", installed)
            rc, output = self._run(env)
            self.assertEqual(rc, 0, output)
            calls = log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len([line for line in calls if line.startswith("opkg install ")]), 1)

    def test_apk_signature_failure_aborts_before_install_or_trusting_key(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env, log, _ = self._prepare(root, "apk", {})
            env["FAKE_APK_VERIFY_FAIL"] = "1"
            rc, output = self._run(env)
            self.assertNotEqual(rc, 0)
            self.assertIn("APK 原生签名验证失败", output)
            calls = log.read_text(encoding="utf-8").splitlines()
            self.assertTrue(any(line.startswith("apk verify --keys-dir ") for line in calls))
            self.assertFalse(any(line.startswith("apk add ") for line in calls))
            self.assertFalse((root / "apk-keys" / "giwifi-portal.pem").exists())

    def test_armv8l_normalizes_to_32bit_openwrt_arch(self):
        with tempfile.TemporaryDirectory() as tmp:
            env, _, _ = self._prepare(Path(tmp), "apk", {})
            env["GIWIFI_ARCH"] = "armv8l"
            rc, output = self._run(env)
            # 夹具仅包含 x86_64 后端包，因此会在下载阶段失败；关键是请求的目标架构。
            self.assertNotEqual(rc, 0, output)
            urls = Path(env["FAKE_URLS"]).read_text(encoding="utf-8").splitlines()
            backend = [u for u in urls if u.endswith(".apk") and "/giwifi-portal-1.0.0_rc1-r1-" in u]
            self.assertEqual(len(backend), 1, urls)
            self.assertTrue(backend[0].endswith("-arm_cortex-a7_neon-vfpv4.apk"), backend[0])
            self.assertNotIn("aarch64_generic", output)

    def test_release_architectures_use_native_format_names(self):
        """十个发布架构及常用别名都必须归一化到对应的原生 IPK/APK 文件名。"""
        cases = [
            ("x86_64", "x86_64"),
            ("aarch64_generic", "aarch64_generic"),
            ("aarch64_cortex-a53", "aarch64_cortex-a53"),
            ("aarch64_cortex-a72", "aarch64_cortex-a72"),
            ("aarch64_cortex-a76", "aarch64_cortex-a76"),
            ("arm_cortex-a7_neon-vfpv4", "arm_cortex-a7_neon-vfpv4"),
            ("arm_cortex-a9_vfpv3-d16", "arm_cortex-a9_vfpv3-d16"),
            ("arm_cortex-a15_neon-vfpv4", "arm_cortex-a15_neon-vfpv4"),
            ("mips_24kc", "mips_24kc"),
            ("mips", "mips_24kc"),
            ("mipsel_24kc", "mipsel_24kc"),
            ("mipsel", "mipsel_24kc"),
        ]
        for manager, ext in (("apk", "apk"), ("opkg", "ipk")):
            for given, expected_arch in cases:
                with self.subTest(manager=manager, arch=given), tempfile.TemporaryDirectory() as tmp:
                    env, _, _ = self._prepare(Path(tmp), manager, {})
                    env["GIWIFI_ARCH"] = given
                    _, output = self._run(env)
                    urls = Path(env["FAKE_URLS"]).read_text(encoding="utf-8").splitlines()
                    if ext == "apk":
                        expected = "https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/%s/giwifi-portal-%s-r%s-%s.apk" % (
                            self.PUBLIC_TAG, self.VERSION, self.RELEASE, expected_arch)
                    else:
                        expected = "https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/%s/giwifi-portal_%s-r%s_%s.ipk" % (
                            self.PUBLIC_TAG, self.VERSION, self.RELEASE, expected_arch)
                    self.assertIn(expected, urls, output)

    def test_installed_version_query_failure_fails_closed(self):
        for manager, fail_env in (("apk", "FAKE_APK_QUERY_FAIL"), ("opkg", "FAKE_OPKG_QUERY_FAIL")):
            with self.subTest(manager=manager), tempfile.TemporaryDirectory() as tmp:
                env, log, _ = self._prepare(Path(tmp), manager, {})
                env[fail_env] = "1"
                rc, output = self._run(env)
                self.assertNotEqual(rc, 0, output)
                self.assertIn("无法查询", output)
                self.assertIn("已拒绝安装", output)
                calls = log.read_text(encoding="utf-8") if log.exists() else ""
                self.assertNotIn("apk add ", calls)
                self.assertNotIn("opkg install ", calls)

    def test_public_key_must_match_pinned_fingerprint(self):
        # 同时替换公钥和 SHA256SUMS 时清单仍自洽，但固定指纹必须拦截。
        for manager, asset in (("apk", "giwifi-apk-public-key.pem"), ("opkg", "giwifi-opkg-key-build.pub")):
            with self.subTest(manager=manager), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                env, log, _ = self._prepare(root, manager, {})
                key_path = root / "source" / asset
                tampered = key_path.read_bytes() + b"attacker-key"
                key_path.write_bytes(tampered)
                manifest = root / "source" / "SHA256SUMS"
                lines = []
                for line in manifest.read_text(encoding="utf-8").splitlines():
                    if line.endswith("  " + asset):
                        line = hashlib.sha256(tampered).hexdigest() + "  " + asset
                    lines.append(line)
                manifest.write_text("\n".join(lines) + "\n", encoding="utf-8")
                rc, output = self._run(env)
                self.assertNotEqual(rc, 0, output)
                self.assertIn("项目公钥固定指纹不匹配", output)
                calls = log.read_text(encoding="utf-8") if log.exists() else ""
                self.assertNotIn("apk verify", calls)
                self.assertNotIn("apk add ", calls)
                self.assertNotIn("usign -V", calls)
                self.assertNotIn("opkg install ", calls)
                self.assertFalse((root / "apk-keys" / "giwifi-portal.pem").exists())

    def test_installer_exposes_repo_key_pin_hashes(self):
        text = INSTALL_SCRIPT.read_text(encoding="utf-8")
        assignments = {}
        for line in text.splitlines():
            if line.startswith(("APK_PUBLIC_KEY_SHA256=", "OPKG_PUBLIC_KEY_SHA256=")):
                key, value = line.split("=", 1)
                assignments[key] = value.strip("'\"")
        for variable, relative in (("APK_PUBLIC_KEY_SHA256", "keys/apk/public-key.pem"),
                                   ("OPKG_PUBLIC_KEY_SHA256", "keys/opkg/key-build.pub")):
            self.assertEqual(assignments.get(variable), hashlib.sha256((ROOT / relative).read_bytes()).hexdigest(), variable)

    def test_missing_key_manifest_entry_rejected_before_verification(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env, log, _ = self._prepare(root, "apk", {})
            manifest = root / "source" / "SHA256SUMS"
            lines = [line for line in manifest.read_text(encoding="utf-8").splitlines() if not line.endswith("  giwifi-apk-public-key.pem")]
            manifest.write_text("\n".join(lines) + "\n", encoding="utf-8")
            rc, output = self._run(env)
            self.assertNotEqual(rc, 0)
            self.assertIn("giwifi-apk-public-key.pem", output)
            calls = log.read_text(encoding="utf-8")
            self.assertNotIn("apk verify", calls)
            self.assertNotIn("apk add", calls)

    def test_prerelease_ordering_allows_older_rc_and_refuses_newer_versions(self):
        """候选版比较须与 apk 版本优先级一致：beta/rc0 可升级，rc2、更高发布号及正式版都高于 rc1。"""
        cases = (
            ("0.9.9-r0", True, "更旧的正式版可以升级"),
            ("1.0.0_beta1-r9", True, "同主版本的更早预发布标识可以升级"),
            ("1.0.0_rc0-r9", True, "更早的候选版即使发布号更高也仍比 rc1 旧"),
            ("1.0.0_rc1-r0", True, "同候选版的更低发布号可以升级"),
            ("1.0.0_rc1-r1", True, "同版本同发布号允许重装"),
            ("1.0.0_rc1-r2", False, "同候选版的更高发布号属于降级"),
            ("1.0.0_rc2-r1", False, "更高的候选版属于降级"),
            ("1.0.0-r1", False, "同版本正式版高于候选版，不得用 rc1 覆盖"),
            ("1.1.0_rc1-r1", False, "任何更高主版本的候选版也高于当前 rc1"),
        )
        for manager in ("apk", "opkg"):
            for installed, allowed, label in cases:
                with self.subTest(manager=manager, installed=installed, case=label), tempfile.TemporaryDirectory() as tmp:
                    env, log, _ = self._prepare(Path(tmp), manager, {"giwifi-portal": installed})
                    rc, output = self._run(env)
                    calls = log.read_text(encoding="utf-8") if log.exists() else ""
                    if allowed:
                        self.assertEqual(rc, 0, output)
                        self.assertTrue(("apk add " if manager == "apk" else "opkg install ") in calls, calls)
                    else:
                        self.assertNotEqual(rc, 0, output)
                        self.assertIn("拒绝降级", output)
                        self.assertNotIn("apk add ", calls)
                        self.assertNotIn("opkg install ", calls)

    def test_opkg_signature_failure_aborts_before_install(self):
        with tempfile.TemporaryDirectory() as tmp:
            env, log, _ = self._prepare(Path(tmp), "opkg", {})
            env["FAKE_USIGN_FAIL"] = "1"
            rc, output = self._run(env)
            self.assertNotEqual(rc, 0)
            self.assertIn("opkg Packages.sig 原生签名验证失败", output)
            calls = log.read_text(encoding="utf-8").splitlines()
            self.assertTrue(any(line.startswith("usign -V -m ") for line in calls))
            self.assertFalse(any(line.startswith("opkg install ") for line in calls))

    def test_opkg_signed_index_must_match_package_hash_and_size(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env, log, _ = self._prepare(root, "opkg", {})
            packages_path = root / "source" / "Packages"
            lines = packages_path.read_text(encoding="utf-8").splitlines()
            for index, line in enumerate(lines):
                if line.startswith("Size: "):
                    lines[index] = "Size: 999"
                    break
            modified = ("\n".join(lines) + "\n").encode("utf-8")
            packages_path.write_bytes(modified)
            manifest_path = root / "source" / "SHA256SUMS"
            manifest = []
            for line in manifest_path.read_text(encoding="utf-8").splitlines():
                if line.endswith("  Packages"):
                    line = hashlib.sha256(modified).hexdigest() + "  Packages"
                manifest.append(line)
            manifest_path.write_text("\n".join(manifest) + "\n", encoding="utf-8")
            rc, output = self._run(env)
            self.assertNotEqual(rc, 0)
            self.assertIn("已签 opkg 索引大小不匹配", output)
            self.assertNotIn("opkg install", log.read_text(encoding="utf-8"))


class ReleaseAssetBuilderTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.builder = load_module("giwifi_release_assets", ROOT / ".github" / "scripts" / "build_release_artifacts.py")

    def test_release_build_uses_official_sdk_container(self):
        """Release 构建应拉取官方 GHCR SDK 镜像并挂载仓库、缓存与输出后运行脚本。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = root / "repo"
            cache = root / "cache"
            build = root / "build"
            repo.mkdir()
            build.mkdir()
            args = SimpleNamespace(
                repo_root=repo,
                cache_dir=cache,
                build_dir=build,
                jobs=4,
                git_mirror="",
                go_mirror="https://go.dev/dl",
            )
            output_dir = build / "24.10.8" / "aarch64_generic"
            calls = []

            def fake_run(command, **kwargs):
                calls.append((list(command), kwargs))
                return subprocess.CompletedProcess(command, 0)

            with mock.patch.dict(os.environ, {"GITHUB_TOKEN": "test-token"}, clear=False):
                with mock.patch.object(self.builder.subprocess, "run", side_effect=fake_run):
                    self.builder.run_build_for_arch(args, "24.10.8", "aarch64_generic", output_dir)

            self.assertEqual(len(calls), 3)
            pull, run, cleanup = [item[0] for item in calls]
            image = "ghcr.io/openwrt/sdk:aarch64_generic-24.10.8"
            self.assertEqual(pull, ["docker", "pull", "--platform", "linux/amd64", image])
            self.assertEqual(run[:8], ["docker", "run", "--rm", "--platform", "linux/amd64", "--user", "0:0", "-e"])
            self.assertIn("PYTHONDONTWRITEBYTECODE=1", run)
            self.assertIn("GITHUB_TOKEN", run)
            for mount in (
                "%s:/workspace:ro" % repo,
                "%s:/cache" % cache,
                "%s:/artifacts" % build,
            ):
                self.assertIn(mount, run)
            self.assertIn(image, run)
            script_index = run.index("/workspace/.github/scripts/test_openwrt_packages.py")
            script_args = run[script_index + 1:]
            self.assertEqual(script_args[script_args.index("--sdk-dir") + 1], "/builder")
            self.assertEqual(script_args[script_args.index("--version") + 1], "24.10.8")
            self.assertEqual(script_args[script_args.index("--arch") + 1], "aarch64_generic")
            self.assertEqual(
                script_args[script_args.index("--output-dir") + 1],
                "/artifacts/24.10.8/aarch64_generic",
            )
            self.assertEqual(cleanup, ["docker", "image", "rm", image])

    def test_official_sdk_image_tag_format(self):
        """官方镜像 tag 必须由架构与 SDK 版本直接组成。"""
        tool = self.builder.builder
        self.assertEqual(
            tool.official_sdk_image("24.10.8", "aarch64_cortex-a53"),
            "ghcr.io/openwrt/sdk:aarch64_cortex-a53-24.10.8",
        )
        self.assertEqual(
            tool.official_sdk_image("25.12.7", "x86_64"),
            "ghcr.io/openwrt/sdk:x86_64-25.12.7",
        )

    def test_docker_pull_retries_transient_connection_failures(self):
        """GHCR 拉取连接重置后应保留缓存并重试，成功前不得执行容器构建。"""
        image = "ghcr.io/openwrt/sdk:arm_cortex-a7_neon-vfpv4-24.10.8"
        results = [
            subprocess.CompletedProcess([], 1),
            subprocess.CompletedProcess([], 1),
            subprocess.CompletedProcess([], 0),
        ]
        with mock.patch.object(self.builder.subprocess, "run", side_effect=results) as run:
            with mock.patch.object(self.builder.time, "sleep") as sleep:
                self.builder.pull_sdk_image(image)
        self.assertEqual(run.call_count, 3)
        for call in run.call_args_list:
            self.assertEqual(call.args[0], ["docker", "pull", "--platform", "linux/amd64", image])
        self.assertEqual([call.args[0] for call in sleep.call_args_list], [3.0, 6.0])

    def test_source_zip_is_deterministic_and_excludes_local_outputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            root.mkdir()
            for name in ("go.mod", "go.sum", "main.go", "LICENSE"):
                (root / name).write_text("fixture " + name + "\n", encoding="utf-8")
            for relative in ("scripts/build.py", "docs/guide.md", "internal/a.go", "test/sample.py", "cmd/root.go", "openwrt/Makefile", "keys/apk/public-key.pem"):
                path = root / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("source " + relative + "\n", encoding="utf-8")
            # 这些本地产物/缓存/未跟踪计划绝不能被源码包收录。
            for relative in ("dist/output.bin", ".agents/worktree/file", "GOLANG-MIGRATION-PLAN.zh-CN.md", "scripts/__pycache__/x.pyc", "test/.pytest_cache/state", "internal/a.pyc"):
                path = root / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(b"must-not-package")
            first = root / "dist" / "one.zip"
            second = root / "dist" / "two.zip"
            self.builder.build_source_zip(root, "1.0.0", first)
            self.builder.build_source_zip(root, "1.0.0", second)
            self.assertEqual(first.read_bytes(), second.read_bytes())
            with zipfile.ZipFile(first) as archive:
                names = sorted(archive.namelist())
                self.assertIn("luci-app-giwifi-portal-1.0.0/internal/a.go", names)
                self.assertIn("luci-app-giwifi-portal-1.0.0/scripts/build.py", names)
                self.assertIn("luci-app-giwifi-portal-1.0.0/keys/apk/public-key.pem", names)
                self.assertFalse(any("/dist/" in name or ".agents" in name or "__pycache__" in name or name.endswith(".pyc") for name in names))
                self.assertFalse(any("MIGRATION-PLAN" in name or ".pytest_cache" in name for name in names))
                info = archive.getinfo("luci-app-giwifi-portal-1.0.0/scripts/build.py")
                self.assertEqual(info.date_time, (2026, 1, 1, 0, 0, 0))

    def test_manifest_detects_tamper_missing_extra_and_rejects_subdirs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "alpha.bin").write_bytes(b"alpha")
            (root / ".giwifi-release-artifacts.json").write_text("{}\n", encoding="utf-8")
            files = self.builder.write_sha256_manifest(root)
            self.assertEqual(files, ["alpha.bin"])
            self.assertEqual(self.builder.verify_sha256_manifest(root), {"alpha.bin": hashlib.sha256(b"alpha").hexdigest()})
            (root / "alpha.bin").write_bytes(b"tampered")
            with self.assertRaises(self.builder.ReleaseFailure):
                self.builder.verify_sha256_manifest(root)
            (root / "alpha.bin").write_bytes(b"alpha")
            (root / "extra.bin").write_bytes(b"extra")
            with self.assertRaises(self.builder.ReleaseFailure):
                self.builder.verify_sha256_manifest(root)
            (root / "extra.bin").unlink()
            (root / "nested").mkdir()
            with self.assertRaises(self.builder.ReleaseFailure):
                self.builder.verify_sha256_manifest(root)

    def test_foreign_artifacts_directory_is_not_overwritten(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "artifacts"
            root.mkdir()
            sentinel = root / "notes.txt"
            sentinel.write_text("keep", encoding="utf-8")
            with self.assertRaises(self.builder.ReleaseFailure):
                self.builder.validate_owned_output(root)
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "keep")

    def test_build_env_strips_generic_package_make_variables(self):
        """调用者环境中的 PKG_VERSION 等通用变量会覆盖 csstidy 等第三方包；构建子进程环境必须剔除它们。"""
        tool = self.builder.builder
        saved = {name: os.environ.get(name) for name in ("PKG_VERSION", "PKG_RELEASE", "ARCH_LIST", "APK_EXT")}
        try:
            for name, value in saved.items():
                os.environ[name] = "caller-poison"
            env = tool.build_env("")
            for name in saved:
                self.assertNotIn(name, env)
        finally:
            for name, value in saved.items():
                if value is None:
                    os.environ.pop(name, None)
                else:
                    os.environ[name] = value

    def test_sdk_github_api_download_uses_runner_token_without_literals(self):
        """多架构构建共享匿名限额会阻断后段 SDK；仅当提供令牌时为 OpenWrt 下载脚本增加认证头，不得写死令牌。"""
        tool = self.builder.builder
        with tempfile.TemporaryDirectory() as tmp:
            sdk = Path(tmp)
            (sdk / "scripts").mkdir()
            script = sdk / "scripts" / "dl_github_archive.py"
            original = "        headers = {\n            'Accept': 'application/vnd.github.v3+json',\n            'User-Agent': 'OpenWrt',\n        }\n"
            script.write_text(original, encoding="utf-8", newline="\n")
            self.assertFalse(tool.enable_github_api_auth(sdk, {}))
            self.assertEqual(script.read_text(encoding="utf-8"), original)
            token = "fixture-token-not-real"
            self.assertTrue(tool.enable_github_api_auth(sdk, {"GITHUB_TOKEN": token}))
            patched = script.read_text(encoding="utf-8")
            self.assertEqual(patched.count("# GIWIFI_GITHUB_AUTH"), 1)
            self.assertIn("'Authorization': 'Bearer ' + os.environ.get('GITHUB_TOKEN', '')", patched)
            self.assertIn("'User-Agent': 'OpenWrt'", patched)
            self.assertNotIn(token, patched)
            self.assertTrue(tool.enable_github_api_auth(sdk, {"GITHUB_TOKEN": token}))
            self.assertEqual(script.read_text(encoding="utf-8"), patched)

    def test_sdk_matrix_covers_all_release_arches_with_verified_metadata(self):
        tool = self.builder.builder
        expected_arches = {
            "x86_64", "aarch64_generic", "aarch64_cortex-a53", "aarch64_cortex-a72",
            "aarch64_cortex-a76", "arm_cortex-a7_neon-vfpv4", "arm_cortex-a9_vfpv3-d16",
            "arm_cortex-a15_neon-vfpv4", "mips_24kc", "mipsel_24kc",
        }
        self.assertEqual(set(tool.ARCH_TARGETS), expected_arches)
        self.assertEqual(set(tool.ELF_TARGETS), set(tool.ARCH_TARGETS))
        self.assertEqual(set(tool.KNOWN_ARCH_SDKS), {"24.10.8", "25.12.7"})
        for version in ("24.10.8", "25.12.7"):
            self.assertEqual(set(tool.KNOWN_ARCH_SDKS[version]), set(tool.ARCH_TARGETS))
            for arch, image in tool.KNOWN_ARCH_SDKS[version].items():
                self.assertRegex(image["sha256"], r"^[0-9a-f]{64}$", (version, arch))
                self.assertTrue(image["file"].startswith("openwrt-sdk-%s-" % version), (version, arch))
                self.assertTrue(image["file"].endswith("Linux-x86_64.tar.zst"), (version, arch))
                target, subtarget = tool.ARCH_TARGETS[arch]
                self.assertIn("-%s-%s_" % (target, subtarget), image["file"])
        self.assertEqual(
            tool.release_package_name("backend", "giwifi-portal_1.0.0-r1_aarch64_generic.ipk", "1.0.0", "1", "ipk", "aarch64_generic"),
            "giwifi-portal_1.0.0-r1_aarch64_generic.ipk",
        )
        self.assertEqual(
            tool.release_package_name("backend", "giwifi-portal-1.0.0-r1.apk", "1.0.0", "1", "apk", "arm_cortex-a7_neon-vfpv4"),
            "giwifi-portal-1.0.0-r1-arm_cortex-a7_neon-vfpv4.apk",
        )


    def test_verify_only_needs_public_keys_but_no_private_keys(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            args = self.builder.parse_args([
                "--verify-only",
                "--output-dir", str(root / "artifacts"),
                "--build-dir", str(root / "build"),
                "--apk-key", str(root / "missing-apk-private-key.pem"),
                "--opkg-key", str(root / "missing-opkg-private-key"),
                "--apk-public-key", str(ROOT / "keys" / "apk" / "public-key.pem"),
                "--opkg-public-key", str(ROOT / "keys" / "opkg" / "key-build.pub"),
            ])
            self.assertFalse(Path(args.apk_key).exists())
            self.assertFalse(Path(args.opkg_key).exists())
            verified = {}
            original = self.builder.verify_release
            def fake_verify(current_args, directory):
                verified["directory"] = Path(directory)
                return {"apk": [], "opkg": {}}
            self.builder.verify_release = fake_verify
            try:
                rc = self.builder.build_release(args)
            finally:
                self.builder.verify_release = original
            self.assertEqual(rc, 0)
            self.assertEqual(verified.get("directory"), args.output_dir)


if __name__ == "__main__":
    unittest.main()
