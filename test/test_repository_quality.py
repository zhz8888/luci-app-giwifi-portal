# -*- coding: utf-8 -*-
"""仓库质量的自动化检查。

覆盖 YAML 语法与格式、工作流结构、步骤命名、拼写检查工具配置及开发依赖声明。
需要先安装 requirements-dev.txt 中的开发依赖（PyYAML、yamllint、codespell）。
"""
import importlib.util
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

try:
    import yaml
except ModuleNotFoundError as exc:
    raise SystemExit("缺少 PyYAML，请先执行: python -m pip install -r requirements-dev.txt") from exc


ROOT = Path(__file__).resolve().parent.parent
WORKFLOW_DIR = ROOT / ".github" / "workflows"
REQUIREMENTS = ROOT / "requirements-dev.txt"
IGNORED_DIRS = {".git", "dist", "artifacts", ".gotmp", "__pycache__"}


class UniqueKeyLoader(yaml.SafeLoader):
    """按 GitHub Actions 的 YAML 1.0/1.2 习惯解析布尔值，并拒绝重复映射键。"""


# PyYAML 默认把 on/off/yes/no 当作布尔值；工作流的 on 触发器必须保持字符串键。
UniqueKeyLoader.yaml_implicit_resolvers = {
    first: [(tag, regexp) for tag, regexp in resolvers if tag != "tag:yaml.org,2002:bool"]
    for first, resolvers in yaml.SafeLoader.yaml_implicit_resolvers.items()
}
UniqueKeyLoader.add_implicit_resolver(
    "tag:yaml.org,2002:bool",
    re.compile(r"^(?:true|True|TRUE|false|False|FALSE)$"),
    list("tTfF"),
)


def _construct_unique_mapping(loader, node, deep=False):
    """构造映射；遇到重复键时抛出 ConstructorError，避免后值静默覆盖前值。"""
    loader.flatten_mapping(node)
    mapping = {}
    for key_node, value_node in node.value:
        key = loader.construct_object(key_node, deep=deep)
        try:
            duplicate = key in mapping
        except TypeError as exc:
            raise yaml.constructor.ConstructorError(
                "while constructing a mapping",
                node.start_mark,
                "found an unhashable mapping key",
                key_node.start_mark,
            ) from exc
        if duplicate:
            raise yaml.constructor.ConstructorError(
                "while constructing a mapping",
                node.start_mark,
                "found duplicate key %r" % (key,),
                key_node.start_mark,
            )
        mapping[key] = loader.construct_object(value_node, deep=deep)
    return mapping


UniqueKeyLoader.add_constructor(
    yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG,
    _construct_unique_mapping,
)


def load_yaml_text(text):
    """使用严格加载器解析 YAML 文本。"""
    return yaml.load(text, Loader=UniqueKeyLoader)


def yaml_files():
    """返回仓库内全部受版本管理的 YAML 候选文件（跳过构建与缓存目录）。"""
    found = []
    for pattern in ("*.yml", "*.yaml"):
        for path in ROOT.rglob(pattern):
            if path.is_file() and not any(part in IGNORED_DIRS for part in path.relative_to(ROOT).parts):
                found.append(path)
    return sorted(set(found))


class RepositoryYamlTest(unittest.TestCase):
    def test_loader_rejects_duplicate_keys_and_keeps_on_trigger(self):
        """严格加载器应发现重复键，同时把 on 视为字符串而不是布尔值。"""
        with self.assertRaises(yaml.constructor.ConstructorError):
            load_yaml_text("jobs: {}\njobs: {}\n")
        parsed = load_yaml_text("on:\n  push:\nrun: true\n")
        self.assertIn("on", parsed)
        self.assertNotIn(True, parsed)
        self.assertIs(parsed["run"], True)

    def test_all_yaml_files_parse_without_duplicate_keys(self):
        """仓库所有 YAML 文件必须可解析、非空且不存在重复键。"""
        files = yaml_files()
        relative = {path.relative_to(ROOT).as_posix() for path in files}
        for expected in (".github/workflows/ci.yml", ".github/workflows/release.yml",
                         ".golangci.yml", ".yamllint.yml"):
            self.assertIn(expected, relative)
        for path in files:
            with self.subTest(path=path.relative_to(ROOT).as_posix()):
                data = load_yaml_text(path.read_text(encoding="utf-8"))
                self.assertIsInstance(data, dict)
                self.assertTrue(data)

    def test_workflow_structure_and_english_step_names(self):
        """校验工作流作业、步骤、Action 引用与纯英文步骤名的结构约束。"""
        workflows = sorted(WORKFLOW_DIR.glob("*.yml"))
        self.assertEqual([p.name for p in workflows], ["ci.yml", "release.yml"])
        for path in workflows:
            doc = load_yaml_text(path.read_text(encoding="utf-8"))
            with self.subTest(workflow=path.name):
                self.assertIsInstance(doc.get("name"), str)
                self.assertIn("on", doc)
                self.assertIn("permissions", doc)
                jobs = doc.get("jobs")
                self.assertIsInstance(jobs, dict)
                self.assertTrue(jobs)
                for job_id, job in jobs.items():
                    with self.subTest(workflow=path.name, job=job_id):
                        self.assertRegex(job_id, r"^[a-z][a-z0-9-]*$")
                        self.assertIsInstance(job, dict)
                        self.assertIsInstance(job.get("runs-on"), str)
                        steps = job.get("steps")
                        self.assertIsInstance(steps, list)
                        self.assertTrue(steps)
                        for index, step in enumerate(steps, 1):
                            with self.subTest(workflow=path.name, job=job_id, step=index):
                                self.assertIsInstance(step, dict)
                                name = step.get("name")
                                self.assertIsInstance(name, str)
                                self.assertTrue(name.strip())
                                self.assertTrue(name.isascii(), "步骤名必须为纯英文: %r" % name)
                                self.assertRegex(name, r"[A-Za-z]")
                                self.assertEqual(("run" in step) + ("uses" in step), 1)
                                if "uses" in step:
                                    self.assertRegex(
                                        step["uses"],
                                        r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+$",
                                    )
                                else:
                                    self.assertIsInstance(step["run"], str)
                                    self.assertTrue(step["run"].strip())

    def test_quality_tooling_is_pinned_and_wired_into_ci(self):
        """确保质量工具写入开发依赖，并由 CI 实际安装和执行。"""
        requirements = REQUIREMENTS.read_text(encoding="utf-8").splitlines()
        pins = [line.strip() for line in requirements if line.strip() and not line.startswith("#")]
        names = {pin.split("==", 1)[0]: pin.split("==", 1)[1] for pin in pins}
        self.assertEqual(set(names), {"PyYAML", "codespell", "yamllint"})
        for name, version in names.items():
            self.assertRegex(version, r"^[0-9]+\.[0-9]+\.[0-9]+$", name)
        ci_text = (WORKFLOW_DIR / "ci.yml").read_text(encoding="utf-8")
        for marker in (
            "python3 -m pip install -r requirements-dev.txt",
            "python3 -m yamllint -f parsable",
            "python3 -m codespell_lib",
            "python3 test/test_repository_quality.py",
            "CGO_ENABLED=1 go test -race ./... -count=1",
        ):
            self.assertIn(marker, ci_text)


class QualityToolsTest(unittest.TestCase):
    def run_module(self, module, *args):
        """在当前 Python 解释器中运行开发依赖提供的检查模块。"""
        return subprocess.run(
            [sys.executable, "-m", module, *args],
            cwd=ROOT, capture_output=True, timeout=120,
        )

    def test_yamllint_passes(self):
        """所有 YAML 文件必须通过 yamllint 的语法、缩进与结构规则。"""
        targets = [path.relative_to(ROOT).as_posix() for path in yaml_files()]
        proc = self.run_module("yamllint", "-f", "parsable", *targets)
        self.assertEqual(proc.returncode, 0, proc.stdout.decode("utf-8", "replace") + proc.stderr.decode("utf-8", "replace"))

    def test_codespell_passes(self):
        """业务源码、脚本、工作流与文档必须通过 codespell 拼写检查。"""
        proc = self.run_module("codespell_lib")
        self.assertEqual(proc.returncode, 0, proc.stdout.decode("utf-8", "replace") + proc.stderr.decode("utf-8", "replace"))


class OpenWrtPackageBuildTest(unittest.TestCase):
    def load_builder(self):
        """加载仓库内的 OpenWrt 包构建校验脚本（导入不执行 main）。"""
        path = ROOT / ".github" / "scripts" / "test_openwrt_packages.py"
        self.assertTrue(path.is_file())
        spec = importlib.util.spec_from_file_location("giwifi_openwrt_package_builder", path)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def test_known_sdk_metadata_and_ci_matrix_match(self):
        """确认构建脚本的 SDK 版本、文件名、SHA256 与 CI 矩阵一致。"""
        builder = self.load_builder()
        doc = load_yaml_text((WORKFLOW_DIR / "ci.yml").read_text(encoding="utf-8"))
        job = doc["jobs"]["openwrt-packages"]
        matrix_versions = job["strategy"]["matrix"]["version"]
        self.assertEqual(matrix_versions, ["24.10.8", "25.12.7"])
        self.assertEqual(job["timeout-minutes"], 75)
        self.assertIs(job["strategy"]["fail-fast"], False)
        steps = {step["name"]: step for step in job["steps"]}
        build = steps["Build and verify OpenWrt packages"]
        self.assertIn("python3 .github/scripts/test_openwrt_packages.py --version", build["run"])
        upload = steps["Upload OpenWrt packages"]
        self.assertEqual(upload["uses"], "actions/upload-artifact@v7.0.2")
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        self.assertIn("dist/openwrt-packages/", upload["with"]["path"])
        for version in matrix_versions:
            image = builder.KNOWN_SDKS[version]
            self.assertRegex(image["sha256"], r"^[0-9a-f]{64}$")
            self.assertTrue(image["file"].startswith("openwrt-sdk-%s-x86-64_" % version))
            self.assertTrue(image["file"].endswith(".Linux-x86_64.tar.zst"))
        for go_version in ("1.23.12", "1.26.12"):
            self.assertRegex(builder.PREBUILT_GO_SHA256[go_version], r"^[0-9a-f]{64}$")
        self.assertIn(".github/scripts/test_openwrt_packages.py",
                      next(line for line in doc["jobs"]["go-test"]["steps"] if "py_compile" in str(line.get("run", "")))["run"])

    def test_signing_workflow_consumes_actions_secrets_on_main(self):
        """确认主分支 CI 从仓库 Actions 密钥导入对应私钥、签名并上传已签制品。"""
        doc = load_yaml_text((WORKFLOW_DIR / "ci.yml").read_text(encoding="utf-8"))
        job = doc["jobs"]["openwrt-packages"]
        steps = {step["name"]: step for step in job["steps"]}
        for name, secret, version in (
            ("Import APK signing key from Actions secrets", "GIWIFI_APK_PRIVATE_KEY_B64", "25.12.7"),
            ("Import opkg signing key from Actions secrets", "GIWIFI_OPKG_PRIVATE_KEY_B64", "24.10.8"),
        ):
            step = steps[name]
            with self.subTest(step=name):
                self.assertEqual(step["env"]["SIGNING_KEY_B64"], "${{ secrets.%s }}" % secret)
                self.assertIn("github.event_name != 'pull_request'", step["if"])
                self.assertIn("github.ref == 'refs/heads/main'", step["if"])
                self.assertIn("matrix.version == '%s'" % version, step["if"])
                self.assertIn("umask 077", step["run"])
                self.assertIn("base64 --decode", step["run"])
                self.assertIn("chmod 600", step["run"])
        sign = steps["Sign OpenWrt packages with project keys"]
        self.assertIn("github.event_name != 'pull_request'", sign["if"])
        self.assertIn("github.ref == 'refs/heads/main'", sign["if"])
        for marker in (
            "python3 scripts/sign_openwrt.py sign",
            "--input-dir \"dist/openwrt-packages/${{ matrix.version }}\"",
            "--output-dir \"dist/signed-packages/${{ matrix.version }}\"",
            "--apk-key \"$RUNNER_TEMP/giwifi-signing/apk/private-key.pem\"",
            "--opkg-key \"$RUNNER_TEMP/giwifi-signing/opkg/key-build\"",
        ):
            self.assertIn(marker, sign["run"])
        upload = steps["Upload signed OpenWrt packages"]
        self.assertEqual(upload["if"], sign["if"])
        self.assertEqual(upload["uses"], "actions/upload-artifact@v7.0.2")
        self.assertEqual(upload["with"]["name"], "openwrt-signed-packages-${{ matrix.version }}")
        self.assertEqual(upload["with"]["path"], "dist/signed-packages/${{ matrix.version }}/*")
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        self.assertIn("always()", steps["Remove temporary package signing keys"]["if"])
        self.assertIn("rm -rf \"$RUNNER_TEMP/giwifi-signing\"", steps["Remove temporary package signing keys"]["run"])
        # 私钥只能从 Actions Secrets 注入临时目录，不得把实际密钥字面量写进工作流。
        workflow_text = (WORKFLOW_DIR / "ci.yml").read_text(encoding="utf-8")
        for forbidden in ("BEGIN EC PRIVATE KEY", "BEGIN PRIVATE KEY", "untrusted comment: secret"):
            self.assertNotIn(forbidden, workflow_text)

    def test_feeds_conf_switches_to_mirror_and_shallow_clone(self):
        """验证国内 GitHub 加速前缀、浅克隆与 25.12 的 --root=package 选项均被保留。"""
        builder = self.load_builder()
        sample = "\n".join([
            "src-git-full base https://git.openwrt.org/openwrt/openwrt.git;v24.10.8",
            "src-git packages https://git.openwrt.org/feed/packages.git^23abaa6f",
            "src-git luci https://git.openwrt.org/project/luci.git^cac97ed6",
            "src-git routing https://git.openwrt.org/feed/routing.git^946e9ff9",
            "src-git-full telephony https://git.openwrt.org/feed/telephony.git^92892fa2",
            "",
        ])
        with tempfile.TemporaryDirectory() as tmp:
            sdk = Path(tmp)
            (sdk / "feeds.conf.default").write_text(sample, encoding="utf-8")
            builder.write_feeds_conf(sdk, "https://gh-proxy.com/")
            result = (sdk / "feeds.conf").read_text(encoding="utf-8")
        self.assertEqual(len(result.splitlines()), 3)
        self.assertNotIn("src-git-full", result)
        self.assertNotIn("git.openwrt.org", result)
        self.assertNotIn("routing", result)
        self.assertIn("src-git base https://gh-proxy.com/https://github.com/openwrt/openwrt.git;v24.10.8", result)
        self.assertIn("https://gh-proxy.com/https://github.com/openwrt/packages.git^23abaa6f", result)
        self.assertIn("https://gh-proxy.com/https://github.com/openwrt/luci.git^cac97ed6", result)
        sample_2512 = sample.replace("src-git-full base", "src-git --root=package base").replace(";v24.10.8", "^9b2171e9")
        with tempfile.TemporaryDirectory() as tmp:
            sdk = Path(tmp)
            (sdk / "feeds.conf.default").write_text(sample_2512, encoding="utf-8")
            builder.write_feeds_conf(sdk, "")
            result = (sdk / "feeds.conf").read_text(encoding="utf-8")
        self.assertIn("src-git --root=package base https://github.com/openwrt/openwrt.git^9b2171e9", result)
        self.assertNotIn("gh-proxy", result)


if __name__ == "__main__":
    unittest.main(verbosity=2)
