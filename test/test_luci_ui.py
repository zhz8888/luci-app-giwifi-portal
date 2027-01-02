# -*- coding: utf-8 -*-
"""LuCI 软件包的静态检查。

这些测试不需要路由器或 JavaScript 运行时，用于保护目录布局、
构建入口约束以及视图依赖的官方 LuCI API 用法。
"""
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
# 采用 UA3F 风格布局：Go 源码在仓库根，OpenWrt 打包资产在 openwrt/ 下。
BACKEND_MAKEFILE = ROOT / "openwrt" / "Makefile"
UI = ROOT / "openwrt" / "luci-app-giwifi-portal"
CONFIG = ROOT / "configs" / "giwifi-portal"
BUILD_PY = ROOT / "scripts" / "build.py"
INSTALL_ONLINE = ROOT / "scripts" / "install.sh"
RELEASE_WORKFLOW = ROOT / ".github" / "workflows" / "release.yml"
RELEASE_NOTES_SCRIPT = ROOT / ".github" / "scripts" / "generate_release_notes.py"
VIEW = UI / "htdocs" / "luci-static" / "resources" / "view" / "network" / "giwifi.js"
MENU = UI / "root" / "usr" / "share" / "luci" / "menu.d" / "luci-app-giwifi-portal.json"
ACL = UI / "root" / "usr" / "share" / "rpcd" / "acl.d" / "luci-app-giwifi-portal.json"


def pkg_version(path):
    """从 Makefile 读取 PKG_VERSION 字段。"""
    for line in path.read_text(encoding="utf-8").splitlines():
        m = re.match(r"\s*PKG_VERSION\s*:?=\s*(\S+)", line)
        if m:
            return m.group(1)
    raise AssertionError("PKG_VERSION not found in %s" % path)


class LuCIPackageTest(unittest.TestCase):
    def test_package_layout(self):
        """验证仓库布局、构建入口与 OpenWrt/LuCI 资产齐全。"""
        for required in ("go.mod", "go.sum", "main.go", "LICENSE", "README.md"):
            self.assertTrue((ROOT / required).is_file(), required)
        for folder in ("cmd", "configs", "docs", "internal", "openwrt", "scripts"):
            self.assertTrue((ROOT / folder).is_dir(), folder)
        # scripts/ 仅保留单一 Python 构建脚本、在线安装脚本与 OpenWrt 软件包签名工具；根 Makefile 不再作为构建入口。
        script_files = sorted(p.name for p in (ROOT / "scripts").iterdir() if p.is_file())
        self.assertEqual(script_files, ["build.py", "install.sh", "sign_openwrt.py"])
        self.assertFalse((ROOT / "scripts" / "build.sh").exists())
        self.assertFalse((ROOT / "scripts" / "build.ps1").exists())
        self.assertFalse((ROOT / "scripts" / "install-online.sh").exists())
        self.assertFalse((ROOT / "Makefile").exists())
        self.assertTrue((ROOT / "cmd" / "root.go").is_file())
        for retired in ("build_release.py",):
            self.assertFalse((ROOT / "scripts" / retired).exists(), retired)
        ci_workflow = ROOT / ".github" / "workflows" / "ci.yml"
        self.assertTrue(ci_workflow.is_file())
        ci_text = ci_workflow.read_text(encoding="utf-8")
        for marker in ("workflow_dispatch:", "pull_request:", "python3 scripts/build.py check",
                       "python3 scripts/build.py build",
                       "test/test_build.py", "test/test_luci_ui.py", "test/test_openwrt_auth.py", "matrix:"):
            self.assertIn(marker, ci_text)
        self.assertNotIn("scripts/build.sh", ci_text)
        self.assertNotIn("scripts/build.ps1", ci_text)
        self.assertNotIn("make -f Makefile", ci_text)
        self.assertNotIn("gh release", ci_text)
        self.assertTrue(BACKEND_MAKEFILE.is_file())
        self.assertTrue((ROOT / "openwrt" / "files" / "giwifi-policy").is_file())
        self.assertTrue((ROOT / "openwrt" / "files" / "giwifi-portal.init").is_file())
        self.assertTrue((ROOT / "configs" / "giwifi-portal").is_file())
        self.assertFalse((ROOT / "giwifi-portal").exists())
        self.assertFalse((ROOT / "luci-app-giwifi-portal").exists())
        self.assertTrue((UI / "Makefile").is_file())
        self.assertTrue((UI / "htdocs").is_dir())
        self.assertTrue((UI / "root").is_dir())
        self.assertTrue((UI / "po" / "templates" / "giwifi.pot").is_file())
        self.assertTrue((UI / "po" / "zh_Hans" / "giwifi.po").is_file())
        self.assertTrue((UI / "htdocs" / "luci-static" / "resources" / "icons" / "giwifi.svg").is_file())
        self.assertIn("luci.mk", (UI / "Makefile").read_text(encoding="utf-8"))
        config = CONFIG.read_text(encoding="utf-8")
        self.assertIn("config status 'status'", config)
        self.assertIn("config log 'log'", config)
        self.assertIn("config wifi 'wifi'", config)
        self.assertIn("config wifi_wan 'campus_5g'", config)

    def test_ecmp_policy_ownership_and_nonblocking_safety(self):
        """验证 ECMP 只管理标记路由、备份恢复原始默认路由且锁不丢事件。"""
        script = (ROOT / "openwrt" / "files" / "giwifi-policy").read_text(encoding="utf-8")
        code_lines = [line.strip() for line in script.splitlines() if not line.lstrip().startswith("#")]
        self.assertNotIn("flock -n", code_lines)
        self.assertIn("flock 9", code_lines)
        self.assertIn("ORIGINAL_DEFAULTS_FILE", script)
        self.assertIn('proto "$ROUTE_PROTO" metric "$ROUTE_METRIC"', script)
        self.assertIn("restore_original_defaults", script)
        self.assertIn("restore_hash_policy", script)
        self.assertNotIn("ip route del default 2>/dev/null", script)
        # 状态与锁不能使用可预测的共享 /tmp 目录；目录创建与使用前必须校验属主/权限。
        self.assertNotIn("/tmp/giwifi-policy", script)
        self.assertIn("STATE_ROOT=/run/giwifi-policy", script)
        self.assertIn("ensure_private_dir", script)
        self.assertIn("umask 077; mkdir -m 700", script)
        # DHCP 续租后的新原始路由要刷新快照；恢复旧网关前必须校验仍在接口 on-link 子网。
        self.assertIn("capture_original_defaults", script)
        self.assertIn("gateway_on_link", script)
        self.assertIn("not on-link", script)
        # 绑定 wifi_wan 的账号按 netifd 当前 STA 的 l3_device 动态解析出口，不能使用静态 interface。
        self.assertIn("resolve_wifi_iface()", script)
        self.assertIn("config_get wifi_wan \"$cfg\" wifi_wan ''", script)
        self.assertIn("@.l3_device", script)
        self.assertIn("iface=$(resolve_wifi_iface \"$wifi_wan\")", script)
        # 恢复只允许 0..3 的合法 sysctl 原值；陈旧快照只能用 add 补缺，不能 replace 覆盖现行默认路由。
        self.assertIn("0|1|2|3)", script)
        self.assertIn("ip -4 route add $line", script)
        self.assertNotIn("ip -4 route replace $line", script)
        self.assertIn('metric == "" || metric == "0"', script)
        self.assertIn('operstate', script)
        sysctl = (ROOT / "openwrt" / "files" / "99-giwifi-ecmp.conf").read_text(encoding="utf-8")
        active = [line for line in sysctl.splitlines() if line.strip() and not line.lstrip().startswith("#")]
        self.assertEqual(active, [], "sysctl 模板不得在插件未启用时无条件生效")

    def test_versions_are_consistent(self):
        """验证后端 Makefile、LuCI Makefile 与前端视图版本一致。"""
        backend = pkg_version(BACKEND_MAKEFILE)
        ui = pkg_version(UI / "Makefile")
        view = re.search(r"const VERSION = '([^']+)'", VIEW.read_text(encoding="utf-8")).group(1)
        self.assertEqual(backend, ui)
        self.assertEqual(ui, view)

    def test_official_makefile_markers(self):
        """验证两个 OpenWrt Makefile 的包名、依赖与静态构建标记。"""
        ui_makefile = (UI / "Makefile").read_text(encoding="utf-8")
        backend_makefile = BACKEND_MAKEFILE.read_text(encoding="utf-8")
        # OpenWrt 包扫描器只识别包含指定标记的 Makefile；LuCI feed 模板在
        # luci.mk 引入下方带有注释形式的 BuildPackage 标记。
        self.assertIn("call BuildPackage", ui_makefile)
        self.assertIn("include $(TOPDIR)/feeds/luci/luci.mk", ui_makefile)
        self.assertIn("PKG_NAME:=luci-app-giwifi-portal", ui_makefile)
        self.assertIn("LUCI_DEPENDS:=+giwifi-portal", ui_makefile)

        # 后端自 1.0.0 起是静态 Go 二进制：不得再声明为架构无关，也不得引入 Python 依赖。
        self.assertIn("call BuildPackage", backend_makefile)
        self.assertIn("PKG_NAME:=giwifi-portal", backend_makefile)
        self.assertNotRegex(
            backend_makefile,
            r"(?m)^\s*PKGARCH\s*:?=\s*all\s*$",
            "giwifi-portal is a Go binary and must not be PKGARCH:=all")
        self.assertNotIn("+python3-", backend_makefile)
        self.assertNotIn("python3-light", backend_makefile)
        # 由 packages feed 提供 Go 构建支持，并采用无 CGO 的静态构建。
        self.assertIn("golang-package.mk", backend_makefile)
        self.assertIn("golang/host", backend_makefile)
        self.assertIn("CGO_ENABLED=0", backend_makefile)
        self.assertIn("GOOS=linux", backend_makefile)
        self.assertIn("GOTOOLCHAIN=local", backend_makefile)
        self.assertIn("GOWORK=off", backend_makefile)
        # 同时兼容 25.12 的 GO_BIN_PATH 与 24.10 的 staging_dir/hostpkg/bin/go。
        self.assertIn("GO_BIN_PATH", backend_makefile)
        self.assertIn("$(GO) build", backend_makefile)
        self.assertIn("+ip-full", backend_makefile)
        self.assertIn("+ca-bundle", backend_makefile)
        # 版本号通过 -ldflags 从 PKG_VERSION 注入二进制。
        self.assertIn("internal/version.Version=$(PKG_VERSION)", backend_makefile)
        # 不再安装解释型入口，但仍需安装策略/init/hotplug/sysctl/配置模板。
        self.assertNotIn("files/usr/bin/giwifi-portal", backend_makefile)
        self.assertIn("/usr/bin/giwifi-portal", backend_makefile)
        self.assertIn("luci-app-giwifi-portal", backend_makefile)
        # UA3F 风格根模块快照：Build/Prepare 复制 ../go.mod、../main.go 等。
        self.assertIn("../go.mod", backend_makefile)
        self.assertIn("../go.sum", backend_makefile)
        self.assertIn("../main.go", backend_makefile)
        self.assertIn("../cmd", backend_makefile)
        self.assertIn("../internal", backend_makefile)
        for path in ("files/giwifi-policy",
                     "files/giwifi-portal.init",
                     "files/90-giwifi-policy",
                     "files/99-giwifi-ecmp.conf",
                     "../configs/giwifi-portal"):
            self.assertIn(path, backend_makefile)

    def test_build_script(self):
        """验证单一 Python 构建脚本包含完整动作、固定构建参数与详细诊断日志。"""
        self.assertFalse((ROOT / "Makefile").exists(), "根 Makefile 已停用")
        self.assertTrue(BUILD_PY.is_file())
        text = BUILD_PY.read_text(encoding="utf-8")
        for marker in ("build", "fmt", "vet", "test", "check", "clean", "PKG_VERSION",
                       "CGO_ENABLED", "GOTOOLCHAIN", "GOPROXY", "GOWORK",
                       "internal/version.Version", "netgo osusergo", "trimpath", "buildvcs=false",
                       "logger.command", "命令完成", "构建环境", "构建产物大小", "命令失败"):
            self.assertIn(marker, text)
        self.assertNotIn("subprocess.run(shell=True", text)
    def test_current_release_baseline_versions_are_consistent_everywhere(self):
        """验证当前候选版基线在 Makefile、脚本、工作流和文档资产命名中一致，防止候选版被标成正式版。"""
        # OpenWrt apk 仅接受下划线候选标识；GitHub 标签保持连字符，两者由工作流与安装器显式映射。
        expected = "1.0.0_rc1"
        public_tag = "v1.0.0-rc1"
        full_version = "1.0.0_rc1-r1"
        backend = pkg_version(BACKEND_MAKEFILE)
        ui = pkg_version(UI / "Makefile")
        view = re.search(r"const VERSION = '([^']+)'",
                         VIEW.read_text(encoding="utf-8")).group(1)
        self.assertEqual(backend, expected)
        self.assertEqual(ui, expected)
        self.assertEqual(view, expected)
        for script in (INSTALL_ONLINE, BUILD_PY):
            text = script.read_text(encoding="utf-8")
            self.assertIn(expected, text, "%s must reference %s" % (script, expected))
            # 安装与构建脚本不得引用上游历史 2.1.20 资产；历史 Python 实现仅作为测试夹具存在。
            offending = [line for line in text.splitlines() if "2.1.20" in line]
            self.assertEqual(offending, [],
                             "%s must not reference upstream legacy 2.1.20 assets" % script)
        release_text = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("  GIWIFI_PKG_VERSION: '%s'" % expected, release_text)
        self.assertNotIn("\n  PKG_VERSION:", release_text)
        self.assertNotIn("\n  PKG_RELEASE:", release_text)
        self.assertNotIn("\n  ARCH_LIST:", release_text)
        self.assertIn("tag_version=$(printf '%s' \"$GIWIFI_PKG_VERSION\" | sed 's/_rc\\([0-9][0-9]*\\)$/-rc\\1/')", release_text)
        self.assertIn('test "$GITHUB_REF_NAME" = "v$tag_version"', release_text)
        self.assertIn("TAG_VERSION=$(printf '%s' \"$VERSION\" | sed 's/_rc\\([0-9][0-9]*\\)$/-rc\\1/')", INSTALL_ONLINE.read_text(encoding="utf-8"))
        for rel_path in ("README.md", "docs/BUILDING.md", "docs/CONFIGURATION.md"):
            doc = (ROOT / rel_path).read_text(encoding="utf-8")
            self.assertIn(full_version, doc, rel_path)
        readme = (ROOT / "README.md").read_text(encoding="utf-8")
        self.assertIn("当前为候选版（Pre-release）", readme)
        self.assertIn("内置候选包版本 `1.0.0_rc1`，默认标签为映射后的 `v1.0.0-rc1`", readme)
        self.assertIn(public_tag, readme)

    def test_online_install_script_is_go_only(self):
        """验证仅保留的在线安装脚本不依赖 Python 运行时并支持双版本包管理器。"""
        text = INSTALL_ONLINE.read_text(encoding="utf-8")
        for forbidden in ("python3-light", "python3-urllib", "python3-openssl", "GIWIFI_LOCAL_PKG", "GIWIFI_LOCAL_IPK", "--binary"):
            self.assertNotIn(forbidden, text)
        for marker in ("opkg", "PKG_MGR", "PKG_EXT", "DISTRIB_ARCH", "opkg print-architecture",
                       "opkg install", "apk verify --keys-dir", "apk add \"$@\"", "usign -V", "arch_normalize"):
            self.assertIn(marker, text)
        self.assertNotIn("apk add --allow-untrusted", text)
        # 原生验签材料与防降级开关必须有明确文案。
        for marker in ("APK_PUBLIC_KEY_ASSET", "OPKG_PUBLIC_KEY_ASSET", "Packages.sig", "GIWIFI_ALLOW_DOWNGRADE", "verify_opkg_signed_entry"):
            self.assertIn(marker, text)
        self.assertIn('PKG_MGR="apk"', text)
        self.assertIn('PKG_EXT="apk"', text)
        self.assertIn('PKG_MGR="opkg"', text)
        self.assertIn('PKG_EXT="ipk"', text)
        self.assertIn("giwifi-portal-$VERSION-r$RELEASE-$ARCH.apk", text)
        self.assertIn("giwifi-portal_${VERSION}-r${RELEASE}_${ARCH}.ipk", text)
        self.assertIn("luci-app-giwifi-portal-$VERSION-r$RELEASE.apk", text)
        self.assertIn("luci-app-giwifi-portal_${VERSION}-r${RELEASE}_all.ipk", text)
        self.assertNotIn("-all.apk", text)
        self.assertNotIn("-all.ipk", text)
        self.assertIn('I18N_PKG="luci-i18n-giwifi-portal-zh-cn"', text)
        self.assertIn('I18N_PREFIX="${I18N_PKG}-"', text)
        self.assertIn('I18N_PREFIX="${I18N_PKG}_"', text)
        self.assertIn('I18N_SUFFIX="_all.ipk"', text)
        self.assertNotIn("https://gh-proxy.com/", text)
        self.assertNotIn("ghproxy.net", text)
        for marker in ("SHA256SUMS", "mktemp -d", "sha256sum", "GIWIFI_I18N_VERSION", "manifest_hash"):
            self.assertIn(marker, text)
        self.assertIn("scripts/install.sh", text)
        # 自定义镜像根必须为 HTTPS；不可因一次错配把清单与安装包一起暴露给明文中间人。
        self.assertIn('https://?*) ;;', text)
        # 默认资产来自版本标签对应的 GitHub Release 附件，不再从分支 raw/artifacts 取包。
        self.assertIn('REF="${GIWIFI_REF:-v$TAG_VERSION}"', text)
        self.assertIn("TAG_VERSION=$(printf '%s' \"$VERSION\" | sed 's/_rc\\([0-9][0-9]*\\)$/-rc\\1/')", text)
        self.assertIn('DEFAULT_BASE="https://github.com/$REPO/releases/download/$REF"', text)
        self.assertIn('validate_token GIWIFI_REF "$REF"', text)
        self.assertNotIn("raw.githubusercontent.com/$REPO/$REF/artifacts", text)

    def test_first_install_registration_and_release_i18n_contract(self):
        """验证全新安装会注册 procd 配置触发器，且发布门禁与安装器对 i18n 的要求一致。"""
        makefile = BACKEND_MAKEFILE.read_text(encoding="utf-8")
        postinst = makefile.split("define Package/giwifi-portal/postinst", 1)[1].split("endef", 1)[0]
        self.assertIn("/etc/init.d/giwifi-portal enable", postinst)
        self.assertIn("/etc/init.d/giwifi-portal start", postinst)
        self.assertIn("/etc/init.d/giwifi-portal restart", postinst)
        self.assertIn("PKG_UPGRADE", postinst)
        self.assertIn("IPKG_UPGRADE", postinst)
        self.assertNotIn("uci show giwifi-portal", postinst)
        release = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("I18N_GLOB: 'luci-i18n-giwifi-portal-zh-cn*'", release)
        self.assertIn('if [ "$i18n_count" -ne 1 ]', release)
        self.assertNotIn('if [ "$i18n_count" -lt 1 ]', release)
        # 标签发布前必须真实复核 SHA256SUMS 与原生签名，而不是仅检查同名文件存在。
        self.assertIn("build_release_artifacts.py --verify-only", release)
        for asset in ("Packages", "Packages.sig", "giwifi-apk-public-key.pem", "giwifi-opkg-key-build.pub"):
            self.assertIn("'artifacts/%s'" % asset, release)

    def test_release_workflow_builds_signs_and_publishes_without_committing_artifacts(self):
        """标签发布直接构建、签名、公钥复核并上传 GitHub Release，不向 Git 提交或推送生成产物。"""
        text = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        for marker in (
            "  push:\n    tags:\n      - 'v*'",
            "secrets.GIWIFI_APK_PRIVATE_KEY_B64",
            "secrets.GIWIFI_OPKG_PRIVATE_KEY_B64",
            "umask 077",
            "chmod 600",
            "python3 .github/scripts/build_release_artifacts.py \\",
            "--verify-only",
            "Remove temporary release signing keys",
            "if: always()",
            "sha256sum -c SHA256SUMS",
            "uses: softprops/action-gh-release@v3",
            "files: ${{ steps.release_assets.outputs.files }}",
            "fail_on_unmatched_files: true",
            "prerelease: ${{ contains(github.ref_name, '-') }}",
            "Install aria2 downloader",
            "Prepare official SDK signing tools",
            "ghcr.io/openwrt/sdk:x86_64-25.12.7",
            'docker cp "$cid:/builder/staging_dir/host"',
            "Install OpenWrt SDK host prerequisites",
            "python3 -m pip install --disable-pip-version-check setuptools",
            "import setuptools",
            "GITHUB_TOKEN: ${{ github.token }}",
        ):
            self.assertIn(marker, text)
        for forbidden in ("git add", "git commit", "git push", "HEAD:main", "workflow_dispatch:", "Commit verified artifacts"):
            self.assertNotIn(forbidden, text)
        cleanup = text.index("name: Remove temporary release signing keys")
        publish = text.index("name: Publish GitHub release")
        self.assertLess(text.index("name: Build, sign and verify all architectures"), cleanup)
        self.assertLess(text.index("name: Re-verify signed artifacts with public keys only"), cleanup)
        self.assertLess(cleanup, publish)
        self.assertFalse((ROOT / ".github" / "workflows" / "release-assets.yml").exists())
        ignore = (ROOT / ".gitignore").read_text(encoding="utf-8")
        self.assertIn("\nartifacts/\n", ignore)

    def test_openwrt_dual_version_support(self):
        """验证 Go 版本基线、CI 与发布流程同时覆盖 24.10.x（opkg/ipk）与 25.12.x（apk）。"""
        go_mod = (ROOT / "go.mod").read_text(encoding="utf-8")
        self.assertRegex(go_mod, r"(?m)^go 1\.23$")
        ci_text = (ROOT / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8")
        self.assertIn("1.23.x", ci_text)
        self.assertIn("1.26.x", ci_text)
        release_text = (ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
        for marker in ("APK_EXT: 'apk'", "IPK_EXT: 'ipk'", ".ipk", "24.10", "25.12"):
            self.assertIn(marker, release_text)
        notes_script = RELEASE_NOTES_SCRIPT.read_text(encoding="utf-8")
        for marker in ("原生签名", "usign -V", "opkg install", "SHA256SUMS"):
            self.assertIn(marker, notes_script)
        for rel_path in ("README.md", "docs/CONFIGURATION.md", "docs/BUILDING.md",
                         "docs/ARCHITECTURE.md", "docs/TROUBLESHOOTING.md"):
            doc = (ROOT / rel_path).read_text(encoding="utf-8")
            self.assertIn("24.10", doc, rel_path)
            self.assertIn("25.12", doc, rel_path)

    def test_release_workflow_uses_python_notes_and_action(self):
        """验证 Release 说明由独立 Python 脚本生成，并由 softprops/action-gh-release 最新大版本发布。"""
        self.assertTrue(RELEASE_NOTES_SCRIPT.is_file())
        release_text = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        for marker in (
            "python3 .github/scripts/generate_release_notes.py --artifacts-dir artifacts --output release-notes.md",
            "uses: softprops/action-gh-release@v3",
            "name: ${{ github.ref_name }}",
            "body_path: release-notes.md",
            "files: ${{ steps.release_assets.outputs.files }}",
            "fail_on_unmatched_files: true",
        ):
            self.assertIn(marker, release_text)
        self.assertNotIn("GiWiFi LuCI ${{ github.ref_name }} 发布说明", release_text)
        self.assertNotIn("gh release create", release_text)
        self.assertNotIn("GH_TOKEN", release_text)
        self.assertNotIn("Write release notes", release_text)

    def test_release_notes_generator_outputs_chinese_notes(self):
        """验证发布说明生成脚本输出完整的中文 Markdown，并严格使用 UTF-8 与 LF。"""
        arches = [
            "x86_64",
            "aarch64_generic",
            "aarch64_cortex-a53",
            "aarch64_cortex-a72",
            "aarch64_cortex-a76",
            "arm_cortex-a7_neon-vfpv4",
            "arm_cortex-a9_vfpv3-d16",
            "arm_cortex-a15_neon-vfpv4",
            "mips_24kc",
            "mipsel_24kc",
        ]
        env = os.environ.copy()
        for name in ("GIWIFI_PKG_VERSION", "GIWIFI_PKG_RELEASE", "GIWIFI_ARCH_LIST"):
            env.pop(name, None)
        env.update({
            "GIWIFI_PKG_VERSION": "1.0.0_rc1",
            "GIWIFI_PKG_RELEASE": "1",
            "GIWIFI_ARCH_LIST": " ".join(arches),
            "PYTHONDONTWRITEBYTECODE": "1",
        })
        with tempfile.TemporaryDirectory() as tmp:
            output = Path(tmp) / "nested" / "release-notes.md"
            proc = subprocess.run(
                [sys.executable, str(RELEASE_NOTES_SCRIPT), "--output", str(output)],
                env=env, capture_output=True, timeout=30)
            self.assertEqual(proc.returncode, 0, proc.stderr.decode("utf-8", "replace"))
            raw = output.read_bytes()
        notes = raw.decode("utf-8")
        self.assertEqual(proc.stdout.decode("utf-8"), notes)
        self.assertTrue(notes.endswith("\n"))
        self.assertNotIn("\r", notes)
        for marker in (
            "## v1.0.0-rc1 — 纯 Go 认证后端、原生 ECMP 与双格式签名发布进入候选验收",
            "当前发布号为 **1.0.0_rc1-r1**，后端与 LuCI 包覆盖下文列出的 10 个架构。",
            "候选版（Pre-release）声明",
            "GitHub Release 会被标记为预发布，不会被设为 Latest 正式版",
            "真实设备兼容性与稳定性验收",
            "### 本版包含",
            "### 相较初始实现的变化",
            "### 安装",
            "### 验证",
            "### 发布产物",
            "纯 Go 静态后端",
            "原生签名发布与安全安装",
            "OpenWrt 24.10.x（opkg/ipk）",
            "OpenWrt 25.12.x（apk）",
            "mkdir -p /etc/apk/keys",
            "cp ./giwifi-apk-public-key.pem /etc/apk/keys/giwifi-portal.pem",
            "usign -V -m ./Packages",
            "opkg install",
            "scripts/install.sh",
            "GitHub Release 标签 `v1.0.0-rc1`",
            "scripts/build.py",
            "sha256sum -c SHA256SUMS",
            "docs/CONFIGURATION.md",
            "docs/BUILDING.md",
            "docs/TROUBLESHOOTING.md",
            "`GOARM=7`",
            "`GOMIPS=softfloat`",
            "`GOARM64=v8.0`",
            "`GOARM64=v8.2`",
        ):
            self.assertIn(marker, notes)
        self.assertNotIn("GOMIPS64=hardfloat", notes)
        for arch in arches:
            self.assertIn("`giwifi-portal-1.0.0_rc1-r1-%s.apk`" % arch, notes)
            self.assertIn("`giwifi-portal_1.0.0_rc1-r1_%s.ipk`" % arch, notes)
        for marker in (
            "`luci-app-giwifi-portal-1.0.0_rc1-r1.apk`",
            "`luci-app-giwifi-portal_1.0.0_rc1-r1_all.ipk`",
            "`luci-app-giwifi-portal-1.0.0_rc1.zip`",
            "`SHA256SUMS`",
            "覆盖其余 30 个附件",
        ):
            self.assertIn(marker, notes)
        # 没有实际产物目录时只给上游语言包通配名，不能凭空写死特定翻译版本。
        for marker in (
            "`" + "luci-i18n-giwifi-portal-zh-cn-" + "*.apk`",
            "`" + "luci-i18n-giwifi-portal-zh-cn_" + "*_all.ipk`",
        ):
            self.assertIn(marker, notes)
        self.assertNotIn("{{SECRET_", notes)
        for english in (
            "release for GiWiFi",
            "The backend is",
            "Packages:",
            "Install on OpenWrt",
            "Architecture mapping",
            "Verify downloaded files",
            "What this version contains",
            "### Install",
            "### Verification",
            "### Release artifact",
        ):
            self.assertNotIn(english, notes)
        # 版式对齐参考项目的五个固定中文小节，仅保留中文单半边，不生成英文镜像或 --- 分隔线。
        self.assertTrue(notes.startswith("## v1.0.0-rc1 — "))
        self.assertEqual(len(re.findall(r"^## ", notes, re.MULTILINE)), 1)
        self.assertNotIn("\n---\n", notes)
        headings = ["### 本版包含", "### 相较初始实现的变化", "### 安装", "### 验证", "### 发布产物"]
        self.assertEqual([line for line in notes.splitlines() if line.startswith("### ")], headings)
        self.assertEqual(notes.count("\n### "), len(headings))

    def test_release_notes_generator_reports_exact_artifacts_and_rejects_mismatch(self):
        """提供实际产物目录时输出精确 i18n 附件名并验证矩阵；任何多余或缺失附件都必须拒绝生成。"""
        arches = ["x86_64", "aarch64_generic"]
        full_version = "1.0.0_rc1-r1"
        i18n_base = "luci-i18n-giwifi-portal-zh-cn"
        i18n_version = "0.999999.00001"
        i18n_apk = i18n_base + "-" + i18n_version + ".apk"
        i18n_ipk = i18n_base + "_" + i18n_version + "_all.ipk"
        names = []
        for arch in arches:
            names.extend(["giwifi-portal-%s-%s.apk" % (full_version, arch),
                          "giwifi-portal_%s_%s.ipk" % (full_version, arch)])
        names.extend([
            "luci-app-giwifi-portal-%s.apk" % full_version,
            "luci-app-giwifi-portal_%s_all.ipk" % full_version,
            i18n_apk, i18n_ipk,
        ])
        names.extend([
            "luci-app-giwifi-portal-1.0.0_rc1.zip",
            "Packages", "Packages.gz", "Packages.sig",
            "giwifi-apk-public-key.pem", "giwifi-opkg-key-build.pub", "SHA256SUMS",
        ])
        self.assertEqual(len(names), 15)
        env = os.environ.copy()
        env.update({
            "GIWIFI_PKG_VERSION": "1.0.0_rc1",
            "GIWIFI_PKG_RELEASE": "1",
            "GIWIFI_ARCH_LIST": " ".join(arches),
            "PYTHONDONTWRITEBYTECODE": "1",
        })
        with tempfile.TemporaryDirectory() as tmp:
            artifacts = Path(tmp) / "artifacts"
            artifacts.mkdir()
            for name in names:
                (artifacts / name).write_bytes(b"fixture")
            # 发布构建器会写入隐藏归属标记；它不是上传附件，不得触发矩阵异常。
            (artifacts / ".giwifi-release-artifacts.json").write_text("{}", encoding="utf-8")
            proc = subprocess.run(
                [sys.executable, str(RELEASE_NOTES_SCRIPT), "--artifacts-dir", str(artifacts)],
                env=env, capture_output=True, timeout=30)
            self.assertEqual(proc.returncode, 0, proc.stderr.decode("utf-8", "replace"))
            notes = proc.stdout.decode("utf-8")
            self.assertIn("本 Release 共发布 **15 个附件**", notes)
            self.assertIn("`" + i18n_apk + "`", notes)
            self.assertIn("`" + i18n_ipk + "`", notes)
            self.assertIn("覆盖其余 14 个附件", notes)
            self.assertNotIn("*.apk", notes)
            self.assertEqual(len(re.findall(r"^## ", notes, re.MULTILINE)), 1)
            (artifacts / "unexpected.txt").write_bytes(b"unexpected")
            invalid = subprocess.run(
                [sys.executable, str(RELEASE_NOTES_SCRIPT), "--artifacts-dir", str(artifacts)],
                env=env, capture_output=True, timeout=30)
            self.assertEqual(invalid.returncode, 1)
            self.assertEqual(invalid.stdout, b"")
            error = invalid.stderr.decode("utf-8", "replace")
            self.assertIn("发布产物与发布矩阵不一致", error)
            self.assertIn("unexpected.txt", error)

    def test_release_notes_generator_defaults_and_validation(self):
        """验证脚本可从 Makefile 读取默认版本，并拒绝未知架构。"""
        env = os.environ.copy()
        for name in ("GIWIFI_PKG_VERSION", "GIWIFI_PKG_RELEASE", "GIWIFI_ARCH_LIST"):
            env.pop(name, None)
        env["PYTHONDONTWRITEBYTECODE"] = "1"
        proc = subprocess.run(
            [sys.executable, str(RELEASE_NOTES_SCRIPT)],
            env=env, capture_output=True, timeout=30)
        self.assertEqual(proc.returncode, 0, proc.stderr.decode("utf-8", "replace"))
        notes = proc.stdout.decode("utf-8")
        self.assertIn("## v1.0.0-rc1 — 纯 Go 认证后端、原生 ECMP 与双格式签名发布进入候选验收", notes)
        self.assertEqual(notes.count("| `arm_cortex-a7_neon-vfpv4` |"), 1)
        self.assertIn("`" + "luci-i18n-giwifi-portal-zh-cn-" + "*.apk`", notes)
        self.assertIn("`" + "luci-i18n-giwifi-portal-zh-cn_" + "*_all.ipk`", notes)
        for arch in ("aarch64_cortex-a53", "aarch64_cortex-a72", "aarch64_cortex-a76",
                     "arm_cortex-a9_vfpv3-d16", "arm_cortex-a15_neon-vfpv4",
                     "mips_24kc"):
            self.assertIn("| `%s` |" % arch, notes)

        invalid_env = env.copy()
        invalid_env["GIWIFI_ARCH_LIST"] = "unknown_arch"
        invalid = subprocess.run(
            [sys.executable, str(RELEASE_NOTES_SCRIPT)],
            env=invalid_env, capture_output=True, timeout=30)
        self.assertEqual(invalid.returncode, 1)
        self.assertEqual(invalid.stdout, b"")
        self.assertIn("不支持的架构", invalid.stderr.decode("utf-8", "replace"))
        self.assertIn("unknown_arch", invalid.stderr.decode("utf-8", "replace"))

    def test_release_notes_for_stable_version_has_no_prerelease_warning(self):
        """正式版号的发布说明不得保留候选版声明或预发布标记，防止 GA 发布被误标。"""
        env = os.environ.copy()
        env.update({"GIWIFI_PKG_VERSION": "1.0.0", "GIWIFI_PKG_RELEASE": "1", "PYTHONDONTWRITEBYTECODE": "1"})
        proc = subprocess.run([sys.executable, str(RELEASE_NOTES_SCRIPT)], env=env,
                              capture_output=True, timeout=30)
        self.assertEqual(proc.returncode, 0, proc.stderr.decode("utf-8", "replace"))
        notes = proc.stdout.decode("utf-8")
        self.assertIn("## v1.0.0 — 纯 Go 认证后端、原生 ECMP 与双格式签名发布正式交付", notes)
        self.assertIn("### 相较 v1.0.0-rc1 的变化", notes)
        self.assertIn("当前发布号为 **1.0.0-r1**", notes)
        self.assertIn("`giwifi-portal-1.0.0-r1-x86_64.apk`", notes)
        self.assertIn("`giwifi-portal_1.0.0-r1_x86_64.ipk`", notes)
        self.assertIn("`luci-app-giwifi-portal_1.0.0-r1_all.ipk`", notes)
        self.assertNotIn("候选版", notes)
        self.assertNotIn("Pre-release", notes)

    def test_text_files_use_lf_line_endings(self):
        """验证 .gitattributes 强制 LF，且仓库文本文件均使用 LF 换行。"""
        attrs = (ROOT / ".gitattributes").read_text(encoding="utf-8")
        self.assertIn("* text=auto eol=lf", attrs)
        for pattern in ("*.apk binary", "*.ipk binary", "*.zip binary", "*.exe binary"):
            self.assertIn(pattern, attrs)
        self.assertTrue((ROOT / ".editorconfig").is_file())
        ignored_dirs = {".git", "dist", ".gocache", ".gotmp", "__pycache__", ".pytest_cache", "artifacts", ".agents", ".work"}
        binary_suffixes = {".apk", ".ipk", ".zip", ".exe", ".dll", ".so", ".dylib", ".a", ".o",
                           ".png", ".jpg", ".jpeg", ".gif", ".ico", ".webp", ".pdf",
                           ".woff", ".woff2", ".ttf", ".otf"}
        bad = []
        for path in ROOT.rglob("*"):
            if not path.is_file():
                continue
            rel_parts = path.relative_to(ROOT).parts
            if any(part in ignored_dirs or part.startswith("pytest-cache-") for part in rel_parts):
                continue
            if path.suffix.lower() in binary_suffixes:
                continue
            data = path.read_bytes()
            if b"\x00" in data:
                continue
            if b"\r" in data:
                bad.append(str(path.relative_to(ROOT)))
        self.assertEqual(bad, [], "text files must use LF line endings: %r" % bad)

    def test_menu_action_path_exists(self):
        """验证 LuCI 菜单指向的视图文件存在且 ACL 依赖正确。"""
        menu = json.loads(MENU.read_text(encoding="utf-8"))
        entry = menu["admin/network/giwifi"]
        self.assertEqual(entry["action"], {"type": "view", "path": "network/giwifi"})
        self.assertTrue((UI / "htdocs" / "luci-static" / "resources" / "view" /
                         (entry["action"]["path"] + ".js")).is_file())
        self.assertEqual(entry["depends"]["acl"], ["luci-app-giwifi-portal"])

    def test_acl_covers_used_rpcs(self):
        """验证 ACL 覆盖前端使用的 UCI、ubus 与二进制执行权限。"""
        acl = json.loads(ACL.read_text(encoding="utf-8"))["luci-app-giwifi-portal"]
        self.assertIn("giwifi-portal", acl["read"]["uci"])
        self.assertIn("network", acl["read"]["uci"])
        self.assertIn("firewall", acl["read"]["uci"])
        self.assertIn("giwifi-portal", acl["write"]["uci"])
        self.assertIn("list", acl["read"]["ubus"]["file"])
        self.assertIn("list", acl["read"]["ubus"]["service"])
        self.assertIn("dump", acl["read"]["ubus"]["network.interface"])
        self.assertIn("exec", acl["write"]["file"]["/usr/bin/giwifi-portal"])
        self.assertIn("exec", acl["write"]["ubus"]["file"])

    def test_single_named_section_and_cfgvalue(self):
        """验证 LuCI 视图只使用单个命名段与标准 cfgvalue 读取方式。"""
        text = VIEW.read_text(encoding="utf-8")
        self.assertEqual(text.count("form.NamedSection, 'main'"), 1)
        self.assertEqual(text.count("o.textvalue"), 2)  # two GridSection preview cells
        self.assertIn("o.cfgvalue = function()", text)
        self.assertIn("this.super('renderRowActions', [ section_id, _('Edit') ])", text)
        for option in ("_version", "_daemon", "_switch", "_status", "_log"):
            self.assertIn("form.DummyValue, '%s'" % option, text)
        for marker in ("callNetworkInterfaceDump", "it.l3_device", "ifaceChoices.indexOf(cur)"):
            self.assertIn(marker, text)
        # 新增 WiFi 上联页签与账号绑定选项，且仍保持唯一 main 命名段与 cfgvalue 约定。
        self.assertIn("form.NamedSection, 'wifi', 'wifi'", text)
        self.assertIn("wifiPanel: function()", text)
        self.assertIn("form.ListValue, 'wifi_wan'", text)
        self.assertIn("findDuplicateWifiWAN: function()", text)
        self.assertEqual(text.count("form.NamedSection, 'main'"), 1)

    def test_dynamic_strings_are_text_nodes(self):
        """验证动态文本通过文本节点渲染，避免 innerHTML 注入。"""
        text = VIEW.read_text(encoding="utf-8")
        self.assertIn("dom.content(body, [ _('Detecting…') ])", text)
        self.assertIn("dom.content(body, [ text ])", text)
        self.assertIn("E('pre', {}, [ logText ])", text)
        self.assertIn("E('pre', {}, [ out ])", text)
        self.assertIn("E('span', {}, [ _('Login result'), ' - ', target ])", text)
        self.assertNotIn("dom.content(body, text)", text)
        self.assertNotIn("E('pre', {}, logText)", text)
        self.assertNotIn("E('pre', {}, out)", text)

    def test_exec_failures_are_reported_explicitly(self):
        """验证 fs.exec 的 RPC/权限拒绝不会被伪装成空日志或无输出。"""
        text = VIEW.read_text(encoding="utf-8")
        # 捕获拒绝原因，而不是吞掉异常后伪造空 stderr。
        self.assertIn("stderr: err && err.message ? String(err.message) : String(err || '')", text)
        self.assertNotIn("return { code: -1, stdout: '', stderr: '' }", text)
        self.assertIn("function execFailureText(res, fallback)", text)
        self.assertIn("_('Failed to execute command. Check permissions and try again.')", text)
        # 状态、日志、登录三个消费点都显式处理 code=-1 或失败退出。
        status_fn = text[text.index("statusValue: function()"):]
        status_fn = status_fn[:status_fn.index("render: function(data)")]
        self.assertIn("res.code === -1", status_fn)
        self.assertIn("execFailureText(res, _('Failed to retrieve status", status_fn)
        self.assertIn("res.code !== 0", status_fn)

        render_head = text[text.index("const version = data[2]"):]
        render_head = render_head[:render_head.index("const self = this;")]
        self.assertIn("logFailure = logRes.code === -1 || (logRes.code !== 0 && !logOut)", render_head)
        self.assertIn("logFailure", render_head)
        self.assertIn("execFailureText(logRes, _('Failed to execute command", render_head)

        login_fn = text[text.index("handleAccountLogin = function"):]
        login_fn = login_fn[:login_fn.index("handleAccountToggle = function")]
        self.assertIn("res.code === -1", login_fn)
        self.assertIn("execFailureText(res, _('Failed to execute command", login_fn)
        # 单账号登录必须发送带字段类型的标识，不能把接口/用户名的裸值按错误优先级匹配。
        self.assertIn("'@interface:' + iface", login_fn)
        self.assertIn("'@username:' + username", login_fn)
        self.assertIn("'@section:' + section_id", login_fn)
        self.assertIn("[ 'login', loginTarget ]", login_fn)
        self.assertNotIn("[ 'login', target ]", login_fn)

    def test_no_custom_css_or_theme_overrides(self):
        """验证视图不引入自定义 CSS、主题选择器或内联样式。"""
        text = VIEW.read_text(encoding="utf-8")
        self.assertEqual(list(ROOT.rglob("*.css")), [])
        self.assertNotIn("<style", text)
        self.assertNotIn("stylesheet", text)
        self.assertNotIn("innerHTML", text)
        self.assertNotIn("'style':", text)

        # 弹窗标题由 LuCI 以 HTML 写入，账号名必须转义；stacked 与普通弹窗共用该转义结果。
        self.assertIn("function escapeHtmlText(value)", text)
        self.assertIn("escapeHtmlText(user)", text)
        modal_title = text[text.index("s3.modaltitle = function"):]
        modal_title = modal_title[:modal_title.index("};")]
        self.assertIn("+ escapeHtmlText(user)", modal_title)
        self.assertNotIn("+ user", modal_title)

        # 动态 L3 接口只能暴露承载 IPv4/默认路由的 l3_device，不回退混入同接口的下层 device。
        self.assertIn("const l3Devs = runtime.map(function(it)", text)
        wan_zone = text[text.index("function addZone(zone)"):]
        wan_zone = wan_zone[:wan_zone.index("const zones = uci.sections")]
        self.assertIn("if (l3Devs.length)", wan_zone)
        self.assertIn("l3Devs.forEach(push)", wan_zone)
        self.assertIn("if (!zoneHasL3)", wan_zone)

        # 只使用 LuCI/Bootstrap 自带类名，视图不引入主题专属选择器或自定义类名。
        allowed = {
            "btn", "cbi-button", "cbi-button-action", "cbi-button-apply",
            "cbi-button-neutral", "cbi-button-edit", "cbi-button-remove", "button-row", "cbi-modal",
            "ifacebox", "ifacebox-head", "ifacebox-body",
            "ifacebadge", "middle", "cbi-value", "cbi-value-title", "cbi-value-field",
            "cbi-input-text", "cbi-input-select", "cbi-input-password"
        }
        used = set()
        for value in re.findall(r"'class':\s*'([^']+)'", text):
            used.update(value.split())
        if "'cbi-modal'" in text:
            used.add("cbi-modal")
        self.assertEqual(used - allowed, set())

    def test_po_catalog_covers_view_strings(self):
        """验证翻译目录覆盖视图中的全部可翻译字符串。"""
        text = VIEW.read_text(encoding="utf-8")
        msgs = []
        for m in re.findall(r"_\('((?:[^'\\]|\\.)*)'\)", text):
            s = m.replace("\\'", "'")
            if s not in msgs:
                msgs.append(s)

        po = (UI / "po" / "zh_Hans" / "giwifi.po").read_text(encoding="utf-8")
        raw = re.findall(r'^msgid "((?:[^"\\]|\\.)*)"$', po, re.M)
        po_msgs = [m.replace('\\"', '"').replace("\\\\", "\\") for m in raw if m]
        self.assertEqual([m for m in msgs if m not in po_msgs], [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
