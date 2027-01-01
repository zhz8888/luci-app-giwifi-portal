# -*- coding: utf-8 -*-
"""OpenWrt 软件包签名工具的单元测试与真实产物集成测试。

默认无需路由器、OpenWrt SDK 或私钥，使用合成 IPK 检验索引与安全边界；
设置 GIWIFI_SIGNING_TEST_DIR 后，还会使用临时生成的测试密钥对真实构建产物
执行签名、验签和篡改拒绝测试。CI 的 openwrt-packages 作业负责开启该集成测试。
"""
import contextlib
import gzip
import hashlib
import importlib.util
import io
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SIGN_SCRIPT = ROOT / "scripts" / "sign_openwrt.py"


def load_signer():
    """加载仓库内签名脚本（导入不执行 main）。"""
    spec = importlib.util.spec_from_file_location("giwifi_sign_openwrt", SIGN_SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def tar_gz(entries):
    """把少量文本条目打成 gzip tar，返回字节。"""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, data in entries:
            info = tarfile.TarInfo(name)
            info.size = len(data)
            info.mode = 0o644
            info.mtime = 0
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


def make_ipk(path, control):
    """构造与 OpenWrt 相同外层结构的最小 IPK（外层 gzip tar，内层 control/data）。"""
    control_bytes = control.encode("utf-8") if isinstance(control, str) else control
    payload = tar_gz([("./usr/share/demo/readme.txt", b"demo payload\n")])
    control_archive = tar_gz([("./control", control_bytes)])
    with tarfile.open(str(path), mode="w:gz") as archive:
        for name, data in (("./debian-binary", b"2.0\n"), ("./control.tar.gz", control_archive), ("./data.tar.gz", payload)):
            info = tarfile.TarInfo(name)
            info.size = len(data)
            info.mode = 0o644
            info.mtime = 0
            archive.addfile(info, io.BytesIO(data))


class SigningUnitTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.signer = load_signer()

    def test_opkg_index_matches_openwrt_layout_and_pins_hashes(self):
        """索引应在 Description 前注入 Filename/Size/SHA256sum，并保留原字段顺序与续行。"""
        control = (
            "Package: demo-app\nVersion: 1.2.3-r1\nDepends: libc, demo-base\n"
            "Architecture: all\nDescription: Demo package\n Second line stays indented.\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            ipk = Path(tmp) / "demo-app_1.2.3-r1_all.ipk"
            make_ipk(ipk, control)
            data = self.signer.render_opkg_index([ipk])
            expected = (
                "Package: demo-app\nVersion: 1.2.3-r1\nDepends: libc, demo-base\n"
                "Architecture: all\nFilename: %s\nSize: %d\nSHA256sum: %s\n"
                "Description: Demo package\n Second line stays indented.\n\n"
            ) % (ipk.name, ipk.stat().st_size, hashlib.sha256(ipk.read_bytes()).hexdigest())
            self.assertEqual(data, expected.encode("utf-8"))
        self.assertEqual(data[-2:], b"\n\n")

    def test_discover_packages_accepts_only_named_formats_and_sorts(self):
        """输入发现只接受指定后缀的普通文件，不读取子目录或临时文件。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ("b.apk", "a.apk", "c.ipk", "SHA256SUMS", "notes.apk.txt"):
                (root / name).write_bytes(b"fixture")
            (root / "dir.apk").mkdir()
            (root / "nested").mkdir()
            (root / "nested" / "hidden.apk").write_bytes(b"fixture")
            self.assertEqual([p.name for p in self.signer.discover_packages(root, ".apk")], ["a.apk", "b.apk"])
            self.assertEqual([p.name for p in self.signer.discover_packages(root, ".ipk")], ["c.ipk"])

    def test_render_index_skips_kernel_libc_and_rejects_broken_ipk(self):
        """与上游一致地跳过 kernel/libc，并让损坏或缺少 Description 的 IPK 明确失败。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            normal = root / "normal_1.0_all.ipk"
            kernel = root / "kernel_6.6_all.ipk"
            libc = root / "libc_1.2_all.ipk"
            no_desc = root / "nodesc_1.0_all.ipk"
            broken = root / "broken_1.0_all.ipk"
            make_ipk(normal, "Package: normal\nVersion: 1.0\nArchitecture: all\nDescription: ok\n")
            make_ipk(kernel, "Package: kernel\nVersion: 6.6\nArchitecture: all\nDescription: skip\n")
            make_ipk(libc, "Package: libc\nVersion: 1.2\nArchitecture: all\nDescription: skip\n")
            make_ipk(no_desc, "Package: nodesc\nVersion: 1.0\nArchitecture: all\n")
            broken.write_bytes(b"not an ipk")
            rendered = self.signer.render_opkg_index([kernel, normal, libc]).decode("utf-8")
            self.assertIn("Package: normal\n", rendered)
            self.assertNotIn("Package: kernel", rendered)
            self.assertNotIn("Package: libc", rendered)
            self.assertEqual(rendered.count("Filename:"), 1)
            for invalid in (no_desc, broken):
                with self.subTest(invalid=invalid.name), self.assertRaises(self.signer.SigningError):
                    self.signer.render_opkg_index([invalid])

    def test_deterministic_gzip_has_no_timestamp(self):
        """索引压缩结果必须可复现，gzip 头 mtime 为零且内容可还原。"""
        sample = "Package: demo\n\n".encode("utf-8")
        first = self.signer.gzip_deterministic(sample)
        second = self.signer.gzip_deterministic(sample)
        self.assertEqual(first, second)
        self.assertEqual(first[4:8], b"\x00\x00\x00\x00")
        self.assertEqual(gzip.decompress(first), sample)

    def test_indexable_filter_matches_index_and_export(self):
        """签名导出与验证必须复用同一个索引过滤结果，不能复制后又按全量计数失败。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            names = ["kernel_6.6_all.ipk", "normal_1.0_all.ipk", "libc_1.2_all.ipk", "extra_1.0_all.ipk"]
            paths = [root / name for name in names]
            for path in paths:
                path.write_bytes(b"fixture")
            self.assertEqual([p.name for p in self.signer.indexable_ipk_paths(paths)], ["normal_1.0_all.ipk", "extra_1.0_all.ipk"])

    def test_verify_accepts_multiarch_same_package_and_rejects_duplicate_identity(self):
        """扁平发布目录可含同名的多架构后端，但同一 (Package,Architecture,Version) 不得重复。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            package_dir = root / "artifacts"
            package_dir.mkdir()
            packages = []
            for arch in ("aarch64_generic", "arm_cortex-a7_neon-vfpv4"):
                path = package_dir / ("giwifi-portal_1.0.0-r1_%s.ipk" % arch)
                make_ipk(path, "Package: giwifi-portal\nVersion: 1.0.0-r1\nArchitecture: %s\nDescription: multiarch\n" % arch)
                packages.append(path)
            usign = root / "fake-usign"
            usign.write_text("#!/bin/sh\nif [ \"$1\" = \"-F\" ]; then echo test-fingerprint; fi\nexit 0\n", encoding="utf-8")
            usign.chmod(0o755)
            public_key = root / "public.key"
            public_key.write_text("fixture public key\n", encoding="utf-8")
            (package_dir / "Packages.sig").write_bytes(b"fixture signature")

            def publish(paths):
                data = self.signer.render_opkg_index(paths)
                (package_dir / "Packages").write_bytes(data)
                (package_dir / "Packages.gz").write_bytes(self.signer.gzip_deterministic(data))

            publish(packages)
            summary = self.signer.verify_signed_directory(package_dir, usign=str(usign), opkg_public_key=str(public_key))
            self.assertEqual(summary["opkg"].get("count"), 2)

            duplicate = package_dir / "giwifi-portal_1.0.0-r1_dup_aarch64_generic.ipk"
            make_ipk(duplicate, "Package: giwifi-portal\nVersion: 1.0.0-r1\nArchitecture: aarch64_generic\nDescription: duplicate\n")
            publish(packages + [duplicate])
            with self.assertRaises(self.signer.SigningError):
                self.signer.verify_signed_directory(package_dir, usign=str(usign), opkg_public_key=str(public_key))

    def test_sign_refuses_existing_output_and_empty_input(self):
        """签名不得覆盖已有目录，空输入必须在读取任何私钥前失败。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            input_dir = root / "input"
            input_dir.mkdir()
            output_dir = root / "output"
            output_dir.mkdir()
            sentinel = output_dir / "keep.txt"
            sentinel.write_text("keep\n", encoding="utf-8")
            stderr = io.StringIO()
            with contextlib.redirect_stderr(stderr):
                rc = self.signer.main(["sign", "--input-dir", str(input_dir), "--output-dir", str(output_dir)])
            self.assertEqual(rc, 1)
            self.assertIn("拒绝覆盖", stderr.getvalue())
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "keep\n")
            self.assertEqual(sorted(p.name for p in output_dir.iterdir()), ["keep.txt"])
            empty_output = root / "new-output"
            stderr = io.StringIO()
            with contextlib.redirect_stderr(stderr):
                rc = self.signer.main(["sign", "--input-dir", str(input_dir), "--output-dir", str(empty_output)])
            self.assertEqual(rc, 1)
            self.assertIn("没有 .apk 或 .ipk", stderr.getvalue())
            self.assertFalse(empty_output.exists())

    def test_missing_private_key_is_reported_without_creating_output(self):
        """存在 APK 但私钥缺失时应报错且不留下输出或加载无关格式的密钥。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            input_dir = root / "input"
            input_dir.mkdir()
            (input_dir / "dummy.apk").write_bytes(b"not parsed before key check")
            output_dir = root / "output"
            stderr = io.StringIO()
            with contextlib.redirect_stderr(stderr):
                rc = self.signer.main([
                    "sign", "--input-dir", str(input_dir), "--output-dir", str(output_dir),
                    "--apk-key", str(root / "missing.pem"), "--apk-public-key", str(root / "missing-pub.pem"),
                    "--opkg-key", str(root / "missing-usign"), "--usign", str(root / "missing-tool"),
                ])
            self.assertEqual(rc, 1)
            self.assertIn("缺少 APK 签名私钥", stderr.getvalue())
            self.assertNotIn("BEGIN", stderr.getvalue())
            self.assertFalse(output_dir.exists())
            self.assertEqual([p.name for p in root.iterdir()], ["input"])


@unittest.skipUnless(os.environ.get("GIWIFI_SIGNING_TEST_DIR"), "仅在提供真实构建产物时运行")
class RealArtifactSigningTest(unittest.TestCase):
    def run_checked(self, command):
        """运行辅助命令，失败时输出其标准错误便于 CI 定位。"""
        proc = subprocess.run([str(part) for part in command], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=300)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        return proc

    def test_sign_verify_and_reject_tampering_with_ephemeral_keys(self):
        """用一次性密钥签名真实产物，验证通过且篡改副本被拒绝；不接触项目生产私钥。"""
        packages_dir = Path(os.environ["GIWIFI_SIGNING_TEST_DIR"]).resolve()
        apk_tool = os.environ.get("GIWIFI_SIGNING_TEST_APK_TOOL", "")
        usign = os.environ.get("GIWIFI_SIGNING_TEST_USIGN", "")
        openssl = os.environ.get("GIWIFI_SIGNING_TEST_OPENSSL") or shutil.which("openssl") or ""
        apks = sorted(paths for paths in packages_dir.glob("*.apk") if paths.is_file())
        ipks = sorted(paths for paths in packages_dir.glob("*.ipk") if paths.is_file())
        self.assertTrue(apks or ipks, "集成测试需要真实 .apk 或 .ipk 构建产物")
        with tempfile.TemporaryDirectory(prefix="giwifi-sign-it-") as temp_dir:
            root = Path(temp_dir)
            before = {path.name: hashlib.sha256(path.read_bytes()).hexdigest() for path in apks + ipks}
            sign_args = [sys.executable, str(SIGN_SCRIPT), "sign", "--input-dir", str(packages_dir), "--output-dir", str(root / "signed")]
            verify_args = [sys.executable, str(SIGN_SCRIPT), "verify", "--dir", str(root / "signed")]
            if apks:
                self.assertTrue(apk_tool, "需要 GIWIFI_SIGNING_TEST_APK_TOOL 指向 SDK apk-tools 3.x")
                self.assertTrue(openssl, "需要 openssl 生成临时 APK ECDSA 密钥")
                key_dir = root / "keys" / "apk"
                key_dir.mkdir(parents=True)
                private_key, public_key = key_dir / "private-key.pem", key_dir / "public-key.pem"
                self.run_checked([openssl, "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", str(private_key)])
                self.run_checked([openssl, "ec", "-in", str(private_key), "-pubout", "-out", str(public_key)])
                sign_args += ["--apk-key", str(private_key), "--apk-public-key", str(public_key), "--apk-tool", apk_tool]
                verify_args += ["--apk-public-key", str(public_key), "--apk-tool", apk_tool]
            if ipks:
                self.assertTrue(os.path.isfile(usign), "需要 GIWIFI_SIGNING_TEST_USIGN 指向 OpenWrt usign")
                key_dir = root / "keys" / "opkg"
                key_dir.mkdir(parents=True)
                private_key, public_key = key_dir / "key-build", key_dir / "key-build.pub"
                self.run_checked([usign, "-G", "-s", str(private_key), "-p", str(public_key), "-c", "GiWiFi ephemeral signing integration test key"])
                sign_args += ["--opkg-key", str(private_key), "--opkg-public-key", str(public_key), "--usign", usign]
                verify_args += ["--opkg-public-key", str(public_key), "--usign", usign]
            signed = self.run_checked(sign_args)
            self.assertIn("签名输出目录已发布", signed.stdout)
            verified = self.run_checked(verify_args)
            self.assertIn("验证完成", verified.stdout)
            output_dir = root / "signed"
            for apk in apks:
                self.assertTrue((output_dir / apk.name).is_file(), apk.name)
            if ipks:
                for name in ("Packages", "Packages.gz", "Packages.sig"):
                    self.assertTrue((output_dir / name).is_file(), name)
                for ipk in ipks:
                    self.assertEqual((output_dir / ipk.name).read_bytes(), ipk.read_bytes(), "IPK 本体必须保持原始字节")
            for path in apks + ipks:
                self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(), before[path.name], "原始构建产物不得被修改")
            # 篡改副本必须被拒绝：APK 改写内容块中段的字节；adbsign 的尾部可能包含
            # 不对应已签内容的填充或签名包装字节，翻转末尾字节不能稳定证明完整性校验有效。
            # opkg 索引追加一行。
            tampered = root / "tampered"
            shutil.copytree(str(output_dir), str(tampered))
            tamper_verify = [part if part != str(output_dir) else str(tampered) for part in verify_args]
            if apks:
                target = tampered / apks[0].name
                data = bytearray(target.read_bytes())
                index = len(data) // 2
                self.assertGreater(index, 0, "篡改样本过小，无法定位内容块")
                data[index] ^= 0x01
                target.write_bytes(bytes(data))
            else:
                with (tampered / "Packages").open("ab") as handle:
                    handle.write(b"\nPackage: injected\n")
            rejected = subprocess.run(tamper_verify, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=300)
            self.assertNotEqual(rejected.returncode, 0, "被篡改的软件包或索引不得通过验签")


if __name__ == "__main__":
    unittest.main(verbosity=2)
