# -*- coding: utf-8 -*-
"""单一 Python 构建脚本的行为与诊断日志测试。

这些测试使用模拟的 go/gofmt 子进程，不依赖真实 Go 工具链；覆盖环境默认值、
构建目标解析、命令参数与日志、失败退出码、格式检查清单以及 CLI 返回码。
"""
import functools
import importlib.util
import io
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
BUILD_SCRIPT = ROOT / "scripts" / "build.py"


@functools.lru_cache(maxsize=1)
def load_build_module():
    """加载构建脚本为模块，供不启动真实外部命令的单元测试调用。"""
    module_name = "giwifi_build_script_under_test"
    spec = importlib.util.spec_from_file_location(module_name, BUILD_SCRIPT)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[module_name] = module
    spec.loader.exec_module(module)
    return module


def make_config(module, **overrides):
    """构造独立配置，避免测试读取当前进程的真实构建环境变量。"""
    values = {
        "pkg_name": "giwifi-portal",
        "pkg_version": "1.0.0_rc1",
        "go_pkg": "github.com/zhz8888/luci-app-giwifi-portal",
        "go": "fake-go",
        "gofmt": "fake-gofmt",
        "cgo_enabled": "0",
        "gotoolchain": "local",
        "goproxy": "off",
        "gowork": "off",
        "tags": "netgo osusergo",
        "goarm": "",
        "gomips": "",
        "gomips64": "",
        "goos": "linux",
        "goarch": "arm64",
        "out": "dist/test-bin",
        "ldflags": "-s -w -X github.com/zhz8888/luci-app-giwifi-portal/internal/version.Version=1.0.0_rc1",
    }
    values.update(overrides)
    return module.BuildConfig(**values)


class BuildScriptTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.module = load_build_module()

    def test_environment_defaults_and_empty_value_fallbacks(self):
        """未设置或为空的环境变量必须回退到旧脚本默认值，显式值则原样保留。"""
        with mock.patch.dict(os.environ, {}, clear=True):
            config = self.module.BuildConfig.from_environment()
        self.assertEqual(config.pkg_name, "giwifi-portal")
        self.assertEqual(config.pkg_version, "1.0.0_rc1")
        self.assertEqual(config.cgo_enabled, "0")
        self.assertEqual(config.gotoolchain, "local")
        self.assertEqual(config.goproxy, "off")
        self.assertEqual(config.gowork, "off")
        self.assertEqual(config.tags, "netgo osusergo")
        self.assertIn("internal/version.Version=1.0.0_rc1", config.ldflags)

        environment = {
            "PKG_VERSION": "9.9.9",
            "GOOS": "linux",
            "GOARCH": "amd64",
            "OUT": "",
            "LDFLAGS": "-s -w -X example.Version=9.9.9",
        }
        with mock.patch.dict(os.environ, environment, clear=True):
            config = self.module.BuildConfig.from_environment()
        self.assertEqual(config.pkg_version, "9.9.9")
        self.assertEqual(config.goos, "linux")
        self.assertEqual(config.goarch, "amd64")
        self.assertEqual(config.out, "")
        self.assertEqual(config.ldflags, "-s -w -X example.Version=9.9.9")

    def test_build_logs_environment_command_duration_and_output(self):
        """build 应透传目标环境、使用 -v、记录命令与耗时并核对输出大小。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            calls = []

            def fake_run(command, **kwargs):
                calls.append((list(command), kwargs))
                output = Path(command[command.index("-o") + 1])
                output.write_bytes(b"binary")
                return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

            stdout = io.StringIO()
            stderr = io.StringIO()
            logger = self.module.BuildLogger(stdout, stderr)
            config = make_config(self.module, goarm="7", out="dist/test-bin")
            with mock.patch.object(self.module.subprocess, "run", side_effect=fake_run):
                self.module.run_build(config, logger, root)

            self.assertEqual(len(calls), 1)
            command, kwargs = calls[0]
            self.assertEqual(command[:3], ["fake-go", "build", "-v"])
            self.assertIn("-trimpath", command)
            self.assertIn("-buildvcs=false", command)
            self.assertIn("netgo osusergo", command)
            self.assertEqual(kwargs["cwd"], str(root))
            self.assertFalse(kwargs["shell"])
            build_env = kwargs["env"]
            self.assertEqual(build_env["GOOS"], "linux")
            self.assertEqual(build_env["GOARCH"], "arm64")
            self.assertEqual(build_env["GOARM"], "7")
            self.assertEqual(build_env["CGO_ENABLED"], "0")
            self.assertEqual(build_env["GOPROXY"], "off")

            text = stdout.getvalue()
            self.assertIn("[build] [CMD] fake-go build -v", text)
            self.assertIn("目标环境: GOOS=linux GOARCH=arm64 GOARM=7", text)
            self.assertIn("命令完成（退出码 0，耗时 ", text)
            self.assertIn("构建产物大小: 6 bytes", text)
            self.assertIn("built dist/test-bin (giwifi-portal 1.0.0_rc1", text)
            self.assertEqual(stderr.getvalue(), "")

    def test_build_resolves_auto_goos_and_goarch_from_go_env(self):
        """未设置 GOOS/GOARCH 时必须通过 go env 解析，并记录解析结果和最终环境。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            calls = []

            def fake_run(command, **kwargs):
                calls.append(list(command))
                if command[1:] == ["env", "GOOS"]:
                    return subprocess.CompletedProcess(command, 0, stdout="linux\n", stderr="")
                if command[1:] == ["env", "GOARCH"]:
                    return subprocess.CompletedProcess(command, 0, stdout="arm64\n", stderr="")
                if command[1] == "build":
                    Path(command[command.index("-o") + 1]).write_bytes(b"binary")
                    return subprocess.CompletedProcess(command, 0, stdout="", stderr="")
                raise AssertionError("unexpected command: %r" % (command,))

            stdout = io.StringIO()
            logger = self.module.BuildLogger(stdout, io.StringIO())
            config = make_config(self.module, goos="", goarch="", out="dist/auto-bin")
            with mock.patch.object(self.module.subprocess, "run", side_effect=fake_run):
                self.module.run_build(config, logger, root)

            self.assertEqual(calls[0], ["fake-go", "env", "GOOS"])
            self.assertEqual(calls[1], ["fake-go", "env", "GOARCH"])
            self.assertEqual(calls[2][:3], ["fake-go", "build", "-v"])
            text = stdout.getvalue()
            self.assertIn("已解析 GOOS=linux", text)
            self.assertIn("已解析 GOARCH=arm64", text)
            self.assertIn("目标环境: GOOS=linux GOARCH=arm64", text)

    def test_build_detects_missing_output_after_success(self):
        """go build 返回 0 但未生成输出文件时必须失败，避免 CI 上传不存在的产物。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def fake_run(command, **kwargs):
                return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

            logger = self.module.BuildLogger(io.StringIO(), io.StringIO())
            with mock.patch.object(self.module.subprocess, "run", side_effect=fake_run):
                with self.assertRaises(self.module.BuildError) as caught:
                    self.module.run_build(make_config(self.module), logger, root)
            self.assertEqual(caught.exception.exit_code, 1)
            self.assertIn("输出产物不存在", str(caught.exception))

    def test_command_failure_reports_exit_code_and_command(self):
        """非零退出码应保留命令上下文、耗时与原始退出码，供 CI 准确定位失败命令。"""
        with tempfile.TemporaryDirectory() as tmp:
            stderr = io.StringIO()
            logger = self.module.BuildLogger(io.StringIO(), stderr)

            def fake_run(command, **kwargs):
                return subprocess.CompletedProcess(command, 2, stdout="", stderr="")

            with mock.patch.object(self.module.subprocess, "run", side_effect=fake_run):
                with self.assertRaises(self.module.BuildError) as caught:
                    self.module.run_vet(make_config(self.module), logger, Path(tmp))
            self.assertEqual(caught.exception.exit_code, 2)
            diagnostic = stderr.getvalue()
            self.assertIn("命令失败（退出码 2，耗时 ", diagnostic)
            self.assertIn("fake-go vet ./...", diagnostic)

    def test_missing_executable_has_actionable_diagnostic(self):
        """工具不存在时应返回 127 并提示检查 PATH 以及 GO/GOFMT 环境变量。"""
        with tempfile.TemporaryDirectory() as tmp:
            stderr = io.StringIO()
            logger = self.module.BuildLogger(io.StringIO(), stderr)

            def fake_run(command, **kwargs):
                raise FileNotFoundError(2, "No such file or directory", command[0])

            with mock.patch.object(self.module.subprocess, "run", side_effect=fake_run):
                with self.assertRaises(self.module.BuildError) as caught:
                    self.module.run_vet(make_config(self.module, go="missing-go"), logger, Path(tmp))
            self.assertEqual(caught.exception.exit_code, 127)
            diagnostic = stderr.getvalue()
            self.assertIn("无法执行命令", diagnostic)
            self.assertIn("missing-go", diagnostic)
            self.assertIn("PATH 以及 GO/GOFMT 环境变量", diagnostic)

    def test_check_lists_unformatted_files_and_stops_before_vet(self):
        """gofmt -l 有输出时应列出全部违规文件，并阻止后续 vet/test 白费执行。"""
        with tempfile.TemporaryDirectory() as tmp:
            stderr = io.StringIO()
            logger = self.module.BuildLogger(io.StringIO(), stderr)
            calls = []

            def fake_run(command, **kwargs):
                calls.append(list(command))
                return subprocess.CompletedProcess(
                    command, 0, stdout="main.go\ninternal/example.go\n", stderr=""
                )

            with mock.patch.object(self.module.subprocess, "run", side_effect=fake_run):
                with self.assertRaises(self.module.BuildError) as caught:
                    self.module.run_check(make_config(self.module), logger, Path(tmp))
            self.assertEqual(caught.exception.exit_code, 1)
            self.assertEqual(calls, [["fake-gofmt", "-l", "."]])
            diagnostic = stderr.getvalue()
            self.assertIn("main.go", diagnostic)
            self.assertIn("internal/example.go", diagnostic)
            self.assertIn("scripts/build.py fmt", diagnostic)

    def test_clean_handles_existing_and_absent_dist(self):
        """clean 应递归删除 dist 并记录结果，重复执行时不应报错。"""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "dist" / "nested").mkdir(parents=True)
            (root / "dist" / "nested" / "artifact.bin").write_bytes(b"data")
            stdout = io.StringIO()
            logger = self.module.BuildLogger(stdout, io.StringIO())
            self.module.run_clean(make_config(self.module), logger, root)
            self.assertFalse((root / "dist").exists())
            self.module.run_clean(make_config(self.module), logger, root)
            self.assertIn("removed %s" % (root / "dist"), stdout.getvalue())
            self.assertIn("目录不存在，无需删除", stdout.getvalue())

    def test_cli_help_and_unknown_action_contract(self):
        """命令行帮助返回 0，未知动作返回 2 并输出可用动作。"""
        env = os.environ.copy()
        env["PYTHONIOENCODING"] = "utf-8"
        help_result = subprocess.run(
            [sys.executable, str(BUILD_SCRIPT), "--help"],
            cwd=ROOT,
            env=env,
            capture_output=True,
            text=True,
            encoding="utf-8",
            timeout=30,
        )
        self.assertEqual(help_result.returncode, 0, help_result.stderr)
        self.assertIn("python3 scripts/build.py", help_result.stdout)
        self.assertIn("check", help_result.stdout)

        bad_result = subprocess.run(
            [sys.executable, str(BUILD_SCRIPT), "unknown-action"],
            cwd=ROOT,
            env=env,
            capture_output=True,
            text=True,
            encoding="utf-8",
            timeout=30,
        )
        self.assertEqual(bad_result.returncode, 2)
        self.assertIn("未知动作: unknown-action", bad_result.stderr)


if __name__ == "__main__":
    unittest.main()