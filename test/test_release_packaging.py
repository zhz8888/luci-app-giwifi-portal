# -*- coding: utf-8 -*-
"""发布产物归一化命名与受控输出目录的单元测试。"""
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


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
        self.assertEqual(f("backend", "giwifi-portal_1.0.0-r1_x86_64.ipk", "1.0.0", "1", "ipk"), "giwifi-portal-1.0.0-r1-x86_64.ipk")
        self.assertEqual(f("backend", "giwifi-portal-1.0.0-r1.apk", "1.0.0", "1", "apk"), "giwifi-portal-1.0.0-r1-x86_64.apk")
        self.assertEqual(f("luci", "luci-app-giwifi-portal_1.0.0-r1_all.ipk", "1.0.0", "1", "ipk"), "luci-app-giwifi-portal-1.0.0-r1.ipk")
        self.assertEqual(f("luci", "luci-app-giwifi-portal-1.0.0-r1.apk", "1.0.0", "1", "apk"), "luci-app-giwifi-portal-1.0.0-r1.apk")
        self.assertEqual(f("i18n", "luci-i18n-giwifi-portal-zh-cn_0.261220.61591_all.ipk", "1.0.0", "1", "ipk"), "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.ipk")
        self.assertEqual(f("i18n", "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.apk", "1.0.0", "1", "apk"), "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.apk")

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
                "giwifi-portal-1.0.0-r1-x86_64.ipk",
                "luci-app-giwifi-portal-1.0.0-r1.ipk",
                "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.ipk",
            ])
            self.assertTrue(all(p.is_file() and p.parent == output for p in result))
            marker = json.loads((output / self.tool.OUTPUT_MARKER).read_text(encoding="utf-8"))
            self.assertEqual(marker["generator"], "giwifi-openwrt-packages")
            # 带所有权标记且仅含脚本产物时允许再次发布，并清理旧目录备份。
            result2 = self.tool.publish_package_directory(output, packages, "1.0.0", "1", "ipk", repo)
            self.assertEqual([p.name for p in result2], [p.name for p in result])
            self.assertEqual(sorted(p.name for p in output.iterdir()), sorted([".giwifi-package-output.json", "giwifi-portal-1.0.0-r1-x86_64.ipk", "luci-app-giwifi-portal-1.0.0-r1.ipk", "luci-i18n-giwifi-portal-zh-cn-0.261220.61591.ipk"]))
            self.assertEqual([p.name for p in output.parent.iterdir()], ["export"])
            # 用户向脚本输出目录放入未知文件后必须拒绝整体替换且保留文件。
            sentinel = output / "notes.txt"
            sentinel.write_text("do not delete", encoding="utf-8")
            with self.assertRaises(self.tool.BuildFailure):
                self.tool.publish_package_directory(output, packages, "1.0.0", "1", "ipk", repo)
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "do not delete")


if __name__ == "__main__":
    unittest.main()
