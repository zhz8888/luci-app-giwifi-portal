# -*- coding: utf-8 -*-
"""仓库质量的自动化检查。

覆盖 YAML 语法与格式、工作流结构、步骤命名、拼写检查工具配置及开发依赖声明。
需要先安装 requirements-dev.txt 中的开发依赖（PyYAML、yamllint、codespell）。
"""
import hashlib
import importlib.util
import itertools
import re
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock

try:
    import yaml
except ModuleNotFoundError as exc:
    raise SystemExit("缺少 PyYAML，请先执行: python -m pip install -r requirements-dev.txt") from exc


ROOT = Path(__file__).resolve().parent.parent
WORKFLOW_DIR = ROOT / ".github" / "workflows"
REQUIREMENTS = ROOT / "requirements-dev.txt"
IGNORED_DIRS = {".git", "dist", "artifacts", ".gotmp", "__pycache__"}
# 工作流引用的外部 Action 统一使用上游最新大版本标签，自动接收兼容修复与运行时更新。
ACTION_MAJOR_VERSIONS = {
    "actions/checkout": "v7",
    "actions/setup-go": "v7",
    "actions/setup-python": "v7",
    "actions/upload-artifact": "v7",
    "softprops/action-gh-release": "v3",
}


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

    def test_workflow_actions_use_latest_major_version_tags(self):
        """全部外部 Action 必须使用已核实的最新大版本标签，不得指定具体次版本或补丁版本。"""
        referenced = {}
        for path in sorted(WORKFLOW_DIR.glob("*.yml")):
            doc = load_yaml_text(path.read_text(encoding="utf-8"))
            for job_id, job in doc["jobs"].items():
                for index, step in enumerate(job["steps"], 1):
                    if "uses" not in step:
                        continue
                    action, separator, version = step["uses"].partition("@")
                    with self.subTest(workflow=path.name, job=job_id, step=index, uses=step["uses"]):
                        self.assertEqual(separator, "@")
                        self.assertIn(action, ACTION_MAJOR_VERSIONS, "新增外部 Action 时必须同步核实并登记最新大版本")
                        self.assertRegex(version, r"^v[0-9]+$", "Action 引用只能写大版本标签，例如 @v3")
                        self.assertEqual(version, ACTION_MAJOR_VERSIONS[action])
                    referenced.setdefault(action, []).append("%s:%s:%d" % (path.name, job_id, index))
        self.assertEqual(set(referenced), set(ACTION_MAJOR_VERSIONS), "版本清单必须覆盖工作流实际引用的全部外部 Action")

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

    def test_all_ci_build_outputs_are_uploaded_as_artifacts(self):
        """每个构建任务的矩阵产物都必须以唯一名称上传，且失败时仍尝试保留已有产物。"""
        doc = load_yaml_text((WORKFLOW_DIR / "ci.yml").read_text(encoding="utf-8"))
        jobs = doc["jobs"]

        def expand_matrix(job_id, template):
            matrix = jobs[job_id].get("strategy", {}).get("matrix", {})
            if not matrix:
                return [template]
            if "include" in matrix:
                entries = matrix["include"]
            else:
                keys = list(matrix)
                entries = [dict(zip(keys, values)) for values in itertools.product(*(matrix[key] for key in keys))]
            rendered = []
            for entry in entries:
                name = template
                for key, value in entry.items():
                    name = name.replace("${{ matrix.%s }}" % key, str(value))
                self.assertNotIn("${{ matrix.", name)
                rendered.append(name)
            return rendered

        uploads = []
        for job_id, job in jobs.items():
            for index, step in enumerate(job["steps"]):
                if step.get("uses", "").startswith("actions/upload-artifact@"):
                    uploads.append((job_id, index, step))
        all_names = []
        for job_id, index, step in uploads:
            with self.subTest(job=job_id, artifact=step["with"].get("name")):
                self.assertEqual(step["uses"], "actions/upload-artifact@v7")
                names = expand_matrix(job_id, step["with"]["name"])
                all_names.extend(names)
                if step["with"]["name"].endswith("-build-logs"):
                    self.assertEqual(step.get("if"), "always()", "日志上传必须在失败时也尝试执行")
                    self.assertEqual(step["with"]["if-no-files-found"], "warn")
                    self.assertEqual(step["with"]["retention-days"], 7)
                elif job_id in ("go-test", "cross-build"):
                    self.assertEqual(step["with"]["if-no-files-found"], "warn")
                    self.assertEqual(step.get("if"), "always()")
                    self.assertEqual(step["with"]["retention-days"], 7)
                else:
                    self.assertEqual(step["with"]["if-no-files-found"], "error")
        self.assertEqual(len(all_names), len(set(all_names)), "矩阵展开后的 artifact 名称不得重复")

        job_uploads = {(job_id, step["with"]["name"]): step for job_id, _, step in uploads}
        expected = (
            ("go-test", "giwifi-portal-linux-amd64-go${{ matrix.go-version }}", "dist/giwifi-portal"),
            ("cross-build", "giwifi-portal-linux-${{ matrix.goarch }}", "${{ matrix.out }}"),
            ("openwrt-packages", "openwrt-packages-${{ matrix.version }}", "dist/openwrt-packages/${{ matrix.version }}/*"),
            ("openwrt-packages", "openwrt-signed-packages-${{ matrix.version }}", "dist/signed-packages/${{ matrix.version }}/*"),
            ("go-test", "giwifi-portal-linux-amd64-go${{ matrix.go-version }}-build-logs", "dist/ci-logs/go-test/go${{ matrix.go-version }}"),
            ("cross-build", "giwifi-portal-linux-${{ matrix.goarch }}-build-logs", "dist/ci-logs/cross-build/${{ matrix.goarch }}"),
            ("openwrt-packages", "openwrt-packages-${{ matrix.version }}-build-logs", "dist/ci-logs/openwrt-packages/${{ matrix.version }}"),
        )
        for job_id, name, path in expected:
            with self.subTest(job=job_id, upload=name):
                step = job_uploads[(job_id, name)]
                self.assertEqual(step["with"]["path"], path)
                self.assertTrue(all(step["with"].get(key) for key in ("name", "path", "if-no-files-found")))
        self.assertEqual(set(job_uploads), {(job_id, name) for job_id, name, _ in expected})

        # 新增上传步骤必须位于对应构建之后，确保归档的是最终生成物。
        self.assertEqual(jobs["go-test"]["steps"][-1]["name"], "Upload native binary (Go ${{ matrix.go-version }})")
        self.assertEqual(jobs["cross-build"]["steps"][-1]["name"], "Upload cross-compiled binary (${{ matrix.goarch }})")

    def test_ci_build_commands_tee_complete_output_into_uploaded_logs(self):
        """编译与测试命令必须保留完整输出，OpenWrt 还需收集未截断的 SDK 原始日志。"""
        doc = load_yaml_text((WORKFLOW_DIR / "ci.yml").read_text(encoding="utf-8"))
        jobs = doc["jobs"]
        tee_commands = (
            ("go-test", "Format check, vet and unit tests (scripts/build.py check)", 'python3 scripts/build.py check 2>&1 | tee "$log_dir/check.log"'),
            ("go-test", "Run Go race detector", 'CGO_ENABLED=1 go test -race ./... -count=1 2>&1 | tee "$log_dir/race.log"'),
            ("go-test", "Build native binary with scripts/build.py", 'python3 scripts/build.py build 2>&1 | tee "$log_dir/build.log"'),
            ("cross-build", "Cross-compile static ELF with scripts/build.py", 'python3 scripts/build.py build 2>&1 | tee "$log_dir/build.log"'),
            ("openwrt-packages", "Build and verify OpenWrt packages", '2>&1 | tee "$log_dir/test_openwrt_packages.log"'),
        )
        for job_id, step_name, tee_command in tee_commands:
            steps = {step["name"]: step for step in jobs[job_id]["steps"]}
            run = steps[step_name]["run"]
            with self.subTest(job=job_id, step=step_name):
                self.assertIn("set -euo pipefail", run, "pipefail 必须保留 tee 之前的失败退出码")
                self.assertIn('mkdir -p "$log_dir"', run)
                self.assertRegex(run, r'log_dir="dist/ci-logs/[a-z0-9/-]+(\$\{\{ matrix\.[a-z-]+ \}\})?"')
                self.assertIn(tee_command, run)

        openwrt_steps = {step["name"]: step for step in jobs["openwrt-packages"]["steps"]}
        collect = openwrt_steps["Collect OpenWrt SDK build logs"]
        self.assertEqual(collect.get("if"), "always()")
        for marker in (
            'source_dir="$HOME/.cache/giwifi-openwrt-sdk/logs/${{ matrix.version }}"',
            'target_dir="$PWD/dist/ci-logs/openwrt-packages/${{ matrix.version }}/sdk"',
            'if [ -d "$source_dir" ]; then',
            'cp -a "$source_dir/." "$target_dir/"',
        ):
            self.assertIn(marker, collect["run"])

        # 日志上传步骤必须晚于日志生成步骤，确保归档包含本轮完整输出。
        for job_id, log_name, producer in (
            ("go-test", "Upload build logs (Go ${{ matrix.go-version }})", "Build native binary with scripts/build.py"),
            ("cross-build", "Upload build logs (${{ matrix.goarch }})", "Cross-compile static ELF with scripts/build.py"),
            ("openwrt-packages", "Upload OpenWrt build logs", "Collect OpenWrt SDK build logs"),
        ):
            names = [step["name"] for step in jobs[job_id]["steps"]]
            self.assertLess(names.index(producer), names.index(log_name))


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
        prefetch = steps["Prefetch Go toolchains with aria2"]
        self.assertIn("--prefetch-go", prefetch["run"])
        build = steps["Build and verify OpenWrt packages"]
        self.assertIn("ghcr.io/openwrt/sdk:x86_64-${{ matrix.version }}", build["run"])
        self.assertIn("docker run", build["run"])
        self.assertIn("python3 /workspace/.github/scripts/test_openwrt_packages.py", build["run"])
        self.assertIn("--sdk-dir /builder", build["run"])
        self.assertIn('docker cp "$cid:/builder/staging_dir/host"', build["run"])
        upload = steps["Upload OpenWrt packages"]
        self.assertEqual(upload["uses"], "actions/upload-artifact@v7")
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

    def test_prefetch_go_archives_uses_concurrent_aria2_specs(self):
        """Go 工具链预取应把两个固定校验值交给 aria2 并发下载器。"""
        builder = self.load_builder()
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.object(
                builder,
                "download_files_concurrently",
                return_value=[Path("one"), Path("two")],
            ) as concurrent:
                result = builder.prefetch_go_archives("https://go.dev/dl", Path(tmp))
            specs, jobs = concurrent.call_args.args
            self.assertEqual(len(result), 2)
            self.assertEqual(jobs, 2)
            self.assertEqual(len(specs), 2)
            self.assertEqual(
                [(Path(item[1]).name, item[2]) for item in specs],
                [
                    ("go1.23.12.linux-amd64.tar.gz", builder.PREBUILT_GO_SHA256["1.23.12"]),
                    ("go1.26.12.linux-amd64.tar.gz", builder.PREBUILT_GO_SHA256["1.26.12"]),
                ],
            )

    def test_apk_add_command_omits_usermode_for_root_container(self):
        """root 容器中不得向 apk add 传递 --usermode，非 root 环境仍保留该参数。"""
        builder = self.load_builder()
        root_command = builder.apk_add_command(
            "/builder/staging_dir/host/bin/apk",
            Path("/tmp/root"),
            "x86_64",
            [Path("stub.apk")],
            [Path("package.apk")],
            is_root=True,
        )
        self.assertNotIn("--usermode", root_command)
        self.assertIn("--initdb", root_command)
        non_root_command = builder.apk_add_command(
            "/builder/staging_dir/host/bin/apk",
            Path("/tmp/root"),
            "x86_64",
            [Path("stub.apk")],
            [Path("package.apk")],
            is_root=False,
        )
        self.assertIn("--usermode", non_root_command)

    def test_run_logged_writes_non_empty_metadata_for_silent_commands(self):
        """成功但没有输出的静默命令也必须留下包含命令、目录、退出码和耗时的非空日志。"""
        builder = self.load_builder()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            log_path = root / "logs" / "silent.log"
            builder.run_logged([sys.executable, "-c", "pass"], cwd=root, log_path=log_path, quiet=True)
            self.assertGreater(log_path.stat().st_size, 0)
            text = log_path.read_text(encoding="utf-8")
        self.assertIn("# command: %s -c pass" % sys.executable, text)
        self.assertIn("# cwd: %s" % root.resolve(), text)
        self.assertLess(text.index("# --- command output ---"), text.index("# --- end of command output ---"))
        self.assertIn("exit code: 0", text)
        self.assertRegex(text, r"elapsed: [0-9]+\.[0-9]{2}s")

    def test_run_logged_captures_output_and_failure_metadata(self):
        """命令输出必须原样夹在元数据之间，失败日志仍需记录真实退出码并抛出构建失败。"""
        builder = self.load_builder()
        script = "import sys; print('stdout-proof'); print('stderr-proof', file=sys.stderr); sys.exit(3)"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            log_path = root / "logs" / "failure.log"
            with self.assertRaises(builder.BuildFailure) as caught:
                builder.run_logged([sys.executable, "-c", script], cwd=root, log_path=log_path, quiet=True)
            self.assertIn("stdout-proof", str(caught.exception))
            self.assertIn("stderr-proof", str(caught.exception))
            self.assertGreater(log_path.stat().st_size, 0)
            text = log_path.read_text(encoding="utf-8")
        end_marker = "# --- end of command output ---"
        self.assertLess(text.index("stdout-proof"), text.index(end_marker))
        self.assertLess(text.index("stderr-proof"), text.index(end_marker))
        self.assertIn("exit code: 3", text)
        self.assertRegex(text, r"elapsed: [0-9]+\.[0-9]{2}s")

    def test_aria2_command_uses_multithreaded_resume_and_speed_guards(self):
        """aria2c 应启用 8 连接分片、续传、低速中止与单次尝试，由 Python 管理外层重试。"""
        builder = self.load_builder()
        destination = Path("downloads") / "sdk.tar.zst.part"
        completed = subprocess.CompletedProcess([], 0, stdout="", stderr="")
        with mock.patch.object(builder.subprocess, "run", return_value=completed) as run:
            returncode, diagnostic = builder.run_aria2_tool(
                "/usr/bin/aria2c", "https://example.invalid/sdk.tar.zst", destination
            )
        self.assertEqual(returncode, 0)
        self.assertEqual(diagnostic, "")
        command = run.call_args.args[0]
        for expected in (
            "--allow-overwrite=true",
            "--auto-file-renaming=false",
            "--continue=true",
            "--split=8",
            "--max-connection-per-server=8",
            "--min-split-size=1M",
            "--max-tries=1",
            "--retry-wait=0",
            "--connect-timeout=30",
            "--timeout=60",
            "--lowest-speed-limit=1K",
            "--file-allocation=none",
        ):
            self.assertIn(expected, command)
        self.assertEqual(command[command.index("--dir") + 1], str(destination.parent))
        self.assertEqual(command[command.index("--out") + 1], destination.name)
        self.assertEqual(command[-1], "https://example.invalid/sdk.tar.zst")

    def test_find_aria2_tool_requires_aria2c(self):
        """下载工具必须为 aria2c，缺失时直接给出明确错误。"""
        builder = self.load_builder()
        with mock.patch.object(builder.shutil, "which", return_value="/usr/bin/aria2c") as which:
            self.assertEqual(builder.find_aria2_tool(), "/usr/bin/aria2c")
            which.assert_called_once_with("aria2c")
        with mock.patch.object(builder.shutil, "which", return_value=None):
            with self.assertRaises(builder.BuildFailure):
                builder.find_aria2_tool()

    def test_download_file_retries_transient_failure(self):
        """aria2c 瞬时网络失败后应重试，完整内容通过 SHA256 后才原子替换。"""
        builder = self.load_builder()
        content = b"openwrt-sdk-retry-payload"
        calls = []

        def fake_run(executable, url, partial):
            calls.append(partial.stat().st_size if partial.exists() else 0)
            if len(calls) == 1:
                return 6, "network problem"
            partial.write_bytes(content)
            return 0, ""

        with tempfile.TemporaryDirectory() as tmp:
            destination = Path(tmp) / "downloads" / "sdk.tar.zst"
            with mock.patch.object(builder, "find_aria2_tool", return_value="/usr/bin/aria2c"):
                with mock.patch.object(builder, "run_aria2_tool", side_effect=fake_run) as run_tool:
                    with mock.patch.object(builder, "DOWNLOAD_RETRY_DELAY_SECONDS", 0.0):
                        with mock.patch.object(builder.time, "sleep") as sleep:
                            result = builder.download_file(
                                "https://example.invalid/sdk.tar.zst",
                                destination,
                                hashlib.sha256(content).hexdigest(),
                            )
            self.assertEqual(result, destination)
            self.assertEqual(destination.read_bytes(), content)
            self.assertFalse(destination.with_name(destination.name + ".part").exists())
            self.assertEqual(run_tool.call_count, 2)
            self.assertEqual(calls, [0, 0])
            sleep.assert_called_once_with(0.0)

    def test_download_file_resumes_existing_partial_and_control_file(self):
        """第二次 aria2c 调用必须看到前次 .part 与 .aria2，下载成功后清除控制文件。"""
        builder = self.load_builder()
        content = b"complete-openwrt-sdk-payload"
        first_chunk = content[:10]
        seen_sizes = []

        def fake_run(executable, url, partial):
            size = partial.stat().st_size if partial.exists() else 0
            seen_sizes.append(size)
            control = Path(str(partial) + ".aria2")
            if len(seen_sizes) == 1:
                partial.write_bytes(first_chunk)
                control.write_text("aria2-control", encoding="ascii")
                return 7, "unfinished downloads"
            self.assertEqual(size, len(first_chunk))
            self.assertTrue(control.is_file())
            with partial.open("ab") as handle:
                handle.write(content[size:])
            control.unlink()
            return 0, ""

        with tempfile.TemporaryDirectory() as tmp:
            destination = Path(tmp) / "downloads" / "sdk.tar.zst"
            with mock.patch.object(builder, "find_aria2_tool", return_value="/usr/bin/aria2c"):
                with mock.patch.object(builder, "run_aria2_tool", side_effect=fake_run) as run_tool:
                    with mock.patch.object(builder, "DOWNLOAD_RETRY_DELAY_SECONDS", 0.0):
                        with mock.patch.object(builder.time, "sleep"):
                            result = builder.download_file(
                                "https://example.invalid/sdk.tar.zst",
                                destination,
                                hashlib.sha256(content).hexdigest(),
                            )
            self.assertEqual(result, destination)
            self.assertEqual(destination.read_bytes(), content)
            self.assertEqual(seen_sizes, [0, len(first_chunk)])
            self.assertEqual(run_tool.call_count, 2)
            self.assertFalse(Path(str(destination) + ".aria2").exists())

    def test_download_file_progress_resets_stalled_attempt_budget(self):
        """每次续传只要取得新字节就重置连续无进展计数，允许超过停滞阈值。"""
        builder = self.load_builder()
        content = b"abcdef"
        seen_sizes = []

        def fake_run(executable, url, partial):
            size = partial.stat().st_size if partial.exists() else 0
            seen_sizes.append(size)
            if len(seen_sizes) < 3:
                with partial.open("ab") as handle:
                    handle.write(content[size:size + 1])
                return 5, "download aborted, because it could not keep up"
            with partial.open("ab") as handle:
                handle.write(content[size:])
            return 0, ""

        with tempfile.TemporaryDirectory() as tmp:
            destination = Path(tmp) / "downloads" / "sdk.tar.zst"
            with mock.patch.object(builder, "find_aria2_tool", return_value="/usr/bin/aria2c"):
                with mock.patch.object(builder, "run_aria2_tool", side_effect=fake_run) as run_tool:
                    with mock.patch.object(builder, "DOWNLOAD_MAX_ATTEMPTS", 6):
                        with mock.patch.object(builder, "DOWNLOAD_MAX_STALLED_ATTEMPTS", 2):
                            with mock.patch.object(builder, "DOWNLOAD_RETRY_DELAY_SECONDS", 0.0):
                                with mock.patch.object(builder.time, "sleep") as sleep:
                                    result = builder.download_file(
                                        "https://example.invalid/sdk.tar.zst",
                                        destination,
                                        hashlib.sha256(content).hexdigest(),
                                    )
            self.assertEqual(result, destination)
            self.assertEqual(destination.read_bytes(), content)
            self.assertEqual(seen_sizes, [0, 1, 2])
            self.assertEqual(run_tool.call_count, 3)
            self.assertEqual(sleep.call_count, 2)

    def test_download_file_stops_after_consecutive_stalled_attempts(self):
        """连续多次完全没有新增字节时应提前失败，不能空耗全部总尝试次数。"""
        builder = self.load_builder()
        with tempfile.TemporaryDirectory() as tmp:
            destination = Path(tmp) / "downloads" / "sdk.tar.zst"
            with mock.patch.object(builder, "find_aria2_tool", return_value="/usr/bin/aria2c"):
                with mock.patch.object(
                    builder,
                    "run_aria2_tool",
                    return_value=(6, "network problem"),
                ) as run_tool:
                    with mock.patch.object(builder, "DOWNLOAD_MAX_ATTEMPTS", 10):
                        with mock.patch.object(builder, "DOWNLOAD_MAX_STALLED_ATTEMPTS", 2):
                            with mock.patch.object(builder, "DOWNLOAD_RETRY_DELAY_SECONDS", 0.0):
                                with mock.patch.object(builder.time, "sleep") as sleep:
                                    with self.assertRaises(builder.BuildFailure):
                                        builder.download_file(
                                            "https://example.invalid/sdk.tar.zst",
                                            destination,
                                            hashlib.sha256(b"unused").hexdigest(),
                                        )
            self.assertEqual(run_tool.call_count, 2)
            self.assertEqual(sleep.call_count, 1)
            self.assertFalse(destination.exists())
            self.assertFalse(destination.with_name(destination.name + ".part").exists())
            self.assertFalse(Path(str(destination) + ".part.aria2").exists())

    def test_download_file_resets_partial_when_resume_is_unsupported(self):
        """aria2c 报告无法续传时清理 .part/.aria2 并从零重试。"""
        builder = self.load_builder()
        content = b"fresh-full-payload"
        seen_sizes = []

        def fake_run(executable, url, partial):
            size = partial.stat().st_size if partial.exists() else 0
            seen_sizes.append(size)
            if len(seen_sizes) == 1:
                return 8, "Remote server did not support resume"
            partial.write_bytes(content)
            return 0, ""

        with tempfile.TemporaryDirectory() as tmp:
            destination = Path(tmp) / "downloads" / "sdk.tar.zst"
            partial = destination.with_name(destination.name + ".part")
            control = Path(str(partial) + ".aria2")
            partial.parent.mkdir(parents=True)
            partial.write_bytes(b"stale-prefix")
            control.write_text("old-control", encoding="ascii")
            with mock.patch.object(builder, "find_aria2_tool", return_value="/usr/bin/aria2c"):
                with mock.patch.object(builder, "run_aria2_tool", side_effect=fake_run) as run_tool:
                    with mock.patch.object(builder, "DOWNLOAD_RETRY_DELAY_SECONDS", 0.0):
                        with mock.patch.object(builder.time, "sleep"):
                            result = builder.download_file(
                                "https://example.invalid/sdk.tar.zst",
                                destination,
                                hashlib.sha256(content).hexdigest(),
                            )
            self.assertEqual(result, destination)
            self.assertEqual(destination.read_bytes(), content)
            self.assertEqual(seen_sizes, [len(b"stale-prefix"), 0])
            self.assertEqual(run_tool.call_count, 2)
            self.assertFalse(control.exists())

    def test_download_file_does_not_retry_checksum_mismatch(self):
        """下载内容校验和不匹配属于完整性失败，不得通过重试掩盖并必须清理半成品。"""
        builder = self.load_builder()
        content = b"unexpected-payload"
        expected = hashlib.sha256(b"expected-payload").hexdigest()

        def fake_run(executable, url, partial):
            partial.write_bytes(content)
            return 0, ""

        with tempfile.TemporaryDirectory() as tmp:
            destination = Path(tmp) / "downloads" / "sdk.tar.zst"
            with mock.patch.object(builder, "find_aria2_tool", return_value="/usr/bin/aria2c"):
                with mock.patch.object(builder, "run_aria2_tool", side_effect=fake_run) as run_tool:
                    with mock.patch.object(builder.time, "sleep") as sleep:
                        with self.assertRaises(builder.BuildFailure):
                            builder.download_file(
                                "https://example.invalid/sdk.tar.zst", destination, expected
                            )
            self.assertEqual(run_tool.call_count, 1)
            sleep.assert_not_called()
            self.assertFalse(destination.exists())
            self.assertFalse(destination.with_name(destination.name + ".part").exists())
            self.assertFalse(Path(str(destination) + ".part.aria2").exists())

    def test_download_files_concurrently_uses_requested_parallelism(self):
        """并发预取必须同时运行多个下载任务，且每个任务只执行一次。"""
        builder = self.load_builder()
        barrier = threading.Barrier(2)
        lock = threading.Lock()
        active = 0
        max_active = 0
        calls = []

        def fake_download(url, destination, expected_sha256):
            nonlocal active, max_active
            with lock:
                active += 1
                max_active = max(max_active, active)
                calls.append(url)
            barrier.wait(timeout=5)
            with lock:
                active -= 1
            return destination

        specs = [
            ("https://example.invalid/%d" % index, Path("out-%d" % index), "sha-%d" % index, "arch-%d" % index)
            for index in range(4)
        ]
        with mock.patch.object(builder, "download_file", side_effect=fake_download):
            results = builder.download_files_concurrently(specs, 2)
        self.assertEqual(len(results), 4)
        self.assertEqual(max_active, 2)
        self.assertEqual(set(calls), {item[0] for item in specs})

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
        self.assertEqual(upload["uses"], "actions/upload-artifact@v7")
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
