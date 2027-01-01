#!/usr/bin/env python3
"""GiWiFi 本地/交叉构建脚本。

单一 Python 实现，在 Linux、macOS 与 Windows 上提供一致的本机构建、交叉编译、
格式化、静态检查、单元测试、完整检查与清理动作。脚本仅使用 Python 标准库。
"""
from __future__ import annotations

import os
import platform
import shlex
import shutil
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path
from typing import List, Mapping, Optional, Sequence, TextIO

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_PKG_NAME = "giwifi-portal"
DEFAULT_PKG_VERSION = "1.0.0_rc1"
DEFAULT_GO_PKG = "github.com/zhz8888/luci-app-giwifi-portal"
DEFAULT_TAGS = "netgo osusergo"
VALID_ACTIONS = ("build", "fmt", "vet", "test", "check", "clean")
HELP_ACTIONS = ("-h", "--help", "help")

USAGE = """用法：python3 scripts/build.py [动作 ...]
Windows PowerShell 可使用：python scripts/build.py [动作 ...]

动作（可组合；未指定时默认执行 build）：
  build    构建 Go 二进制到 dist/
  fmt      使用 gofmt -w 格式化仓库中的 Go 源码
  vet      运行 go vet ./...
  test     运行 go test ./... -count=1
  check    只读检查：gofmt -l 无输出，再执行 vet 与 test
  clean    删除 dist/ 目录
  help     显示本帮助

环境变量（均可选，默认值如下）：
  PKG_NAME=giwifi-portal
  PKG_VERSION=1.0.0_rc1
  GO=go                  GOFMT=gofmt
  GOOS / GOARCH         默认取 go env GOOS / go env GOARCH
  GOARM / GOMIPS / GOMIPS64
  OUT=dist/<PKG_NAME>[.exe]（GOOS=windows 时追加 .exe）
  CGO_ENABLED=0  GOTOOLCHAIN=local  GOPROXY=off  GOWORK=off
  TAGS="netgo osusergo"
  LDFLAGS="-s -w -X <GO_PKG>/internal/version.Version=<PKG_VERSION>"
  GO_PKG=github.com/zhz8888/luci-app-giwifi-portal

日志：
  脚本会输出仓库与运行环境摘要、动作阶段、实际命令、耗时、退出码和构建产物大小；
  go build 使用 -v 输出参与构建的包，命令失败时保留其原始输出并汇总失败上下文。

示例：
  python3 scripts/build.py build
  python3 scripts/build.py check
  python3 scripts/build.py vet test
  python3 scripts/build.py clean
  GOOS=linux GOARCH=amd64 OUT=dist/giwifi-portal-linux-amd64 python3 scripts/build.py build
  GOOS=linux GOARCH=arm64 OUT=dist/giwifi-portal-linux-arm64 python3 scripts/build.py build
  GOOS=linux GOARCH=arm GOARM=7 OUT=dist/giwifi-portal-linux-arm python3 scripts/build.py build
  GOOS=linux GOARCH=mipsle GOMIPS=softfloat OUT=dist/giwifi-portal-linux-mipsle python3 scripts/build.py build
  GOOS=linux GOARCH=mips GOMIPS=softfloat OUT=dist/giwifi-portal-linux-mips python3 scripts/build.py build
"""


class BuildError(Exception):
    """表示可预期的构建或命令失败，并携带应返回给调用方的退出码。"""

    def __init__(self, message: str, exit_code: int = 1) -> None:
        super().__init__(message)
        self.exit_code = exit_code


class BuildLogger:
    """把带级别前缀的构建日志分别写入标准输出和标准错误。"""

    def __init__(self, stdout: Optional[TextIO] = None, stderr: Optional[TextIO] = None) -> None:
        self.stdout = sys.stdout if stdout is None else stdout
        self.stderr = sys.stderr if stderr is None else stderr

    def _emit(self, stream: TextIO, level: str, message: str) -> None:
        """单行输出日志并立即刷新，避免子进程输出与阶段日志乱序。"""
        print("[build] [%s] %s" % (level, message), file=stream, flush=True)

    def info(self, message: str) -> None:
        """输出普通过程信息。"""
        self._emit(self.stdout, "INFO", message)

    def step(self, message: str) -> None:
        """输出动作或阶段开始标记。"""
        self._emit(self.stdout, "STEP", message)

    def ok(self, message: str) -> None:
        """输出成功结果。"""
        self._emit(self.stdout, "OK", message)

    def command(self, message: str) -> None:
        """输出即将执行的外部命令。"""
        self._emit(self.stdout, "CMD", message)

    def error(self, message: str) -> None:
        """把错误与诊断信息写入标准错误。"""
        self._emit(self.stderr, "ERROR", message)


@dataclass(frozen=True)
class BuildConfig:
    """保存一次构建调用使用的参数，避免动作之间共享可变环境状态。"""

    pkg_name: str
    pkg_version: str
    go_pkg: str
    go: str
    gofmt: str
    cgo_enabled: str
    gotoolchain: str
    goproxy: str
    gowork: str
    tags: str
    goarm: str
    gomips: str
    gomips64: str
    goos: str
    goarch: str
    out: str
    ldflags: str

    @classmethod
    def from_environment(cls, env: Optional[Mapping[str, str]] = None) -> "BuildConfig":
        """读取环境变量；空值按未设置处理，与旧脚本的默认值语义保持一致。"""
        source = os.environ if env is None else env

        def get(name: str, default: str = "") -> str:
            value = source.get(name)
            return default if value is None or value == "" else value

        pkg_name = get("PKG_NAME", DEFAULT_PKG_NAME)
        pkg_version = get("PKG_VERSION", DEFAULT_PKG_VERSION)
        go_pkg = get("GO_PKG", DEFAULT_GO_PKG)
        ldflags = get("LDFLAGS")
        if not ldflags:
            ldflags = "-s -w -X %s/internal/version.Version=%s" % (go_pkg, pkg_version)
        return cls(
            pkg_name=pkg_name,
            pkg_version=pkg_version,
            go_pkg=go_pkg,
            go=get("GO", "go"),
            gofmt=get("GOFMT", "gofmt"),
            cgo_enabled=get("CGO_ENABLED", "0"),
            gotoolchain=get("GOTOOLCHAIN", "local"),
            goproxy=get("GOPROXY", "off"),
            gowork=get("GOWORK", "off"),
            tags=get("TAGS", DEFAULT_TAGS),
            goarm=get("GOARM"),
            gomips=get("GOMIPS"),
            gomips64=get("GOMIPS64"),
            goos=get("GOOS"),
            goarch=get("GOARCH"),
            out=get("OUT"),
            ldflags=ldflags,
        )


def format_env_value(value: str) -> str:
    """为环境摘要安全地呈现空值、路径和含空格参数。"""
    if value == "":
        return '""'
    if any(character.isspace() for character in value):
        return shlex.quote(value)
    return value


def format_command(command: Sequence[str]) -> str:
    """按当前平台习惯展示 argv，不经过 shell 执行。"""
    if os.name == "nt":
        return subprocess.list2cmdline(list(command))
    return shlex.join(list(command))


def normalize_exit_code(returncode: int) -> int:
    """把负信号退出码或异常零值转换为稳定的进程退出码。"""
    if returncode < 0:
        return 128 + abs(returncode)
    return returncode or 1


def run_command(
    command: Sequence[str],
    logger: BuildLogger,
    *,
    cwd: Path,
    env: Optional[Mapping[str, str]] = None,
    capture: bool = False,
) -> subprocess.CompletedProcess:
    """执行外部命令并记录命令、耗时与退出码；失败时抛出带诊断信息的 BuildError。"""
    command_list = [str(part) for part in command]
    command_text = format_command(command_list)
    logger.command(command_text)
    started = time.monotonic()
    kwargs = {
        "cwd": str(cwd),
        "env": dict(env) if env is not None else None,
        "shell": False,
    }
    if capture:
        kwargs.update(
            {
                "capture_output": True,
                "text": True,
                "encoding": "utf-8",
                "errors": "replace",
            }
        )
    try:
        completed = subprocess.run(command_list, **kwargs)
    except FileNotFoundError as exc:
        elapsed = time.monotonic() - started
        message = (
            "无法执行命令 %s：找不到可执行文件 %r（请检查 PATH 以及 GO/GOFMT 环境变量，耗时 %.2fs）"
            % (command_text, command_list[0], elapsed)
        )
        logger.error(message)
        raise BuildError(message, 127) from exc
    except OSError as exc:
        elapsed = time.monotonic() - started
        message = "无法执行命令 %s：%s（耗时 %.2fs）" % (command_text, exc, elapsed)
        logger.error(message)
        raise BuildError(message, 1) from exc

    elapsed = time.monotonic() - started
    if completed.returncode != 0:
        if capture:
            stdout = (completed.stdout or "").rstrip()
            stderr = (completed.stderr or "").rstrip()
            if stdout:
                logger.error("命令标准输出：\n%s" % stdout)
            if stderr:
                logger.error("命令标准错误：\n%s" % stderr)
        message = "命令失败（退出码 %d，耗时 %.2fs）：%s" % (
            completed.returncode,
            elapsed,
            command_text,
        )
        logger.error(message)
        raise BuildError(message, normalize_exit_code(completed.returncode))

    logger.info("命令完成（退出码 0，耗时 %.2fs）：%s" % (elapsed, command_text))
    return completed


def resolve_go_environment_value(go: str, name: str, logger: BuildLogger, root: Path) -> str:
    """通过 go env 解析未显式指定的 GOOS 或 GOARCH，并校验返回值非空。"""
    completed = run_command([go, "env", name], logger, cwd=root, capture=True)
    value = (completed.stdout or "").strip()
    if not value:
        message = "%s env %s 返回空值，无法确定构建目标" % (go, name)
        logger.error(message)
        raise BuildError(message, 1)
    logger.info("已解析 %s=%s（来自 %s env %s）" % (name, value, go, name))
    return value


def list_unformatted_files(gofmt: str, logger: BuildLogger, root: Path) -> List[str]:
    """返回 gofmt -l 列出的未格式化文件，用于格式化和 check 的诊断输出。"""
    completed = run_command([gofmt, "-l", "."], logger, cwd=root, capture=True)
    return [line.strip() for line in (completed.stdout or "").splitlines() if line.strip()]


def log_startup(config: BuildConfig, actions: Sequence[str], logger: BuildLogger, root: Path) -> None:
    """输出不会泄露凭据的构建上下文，便于从 CI 日志判断实际执行参数。"""
    logger.info("GiWiFi 构建脚本启动")
    logger.info("仓库目录: %s" % root)
    logger.info("运行平台: %s；Python: %s" % (platform.platform(), platform.python_version()))
    logger.info("执行动作: %s" % " ".join(actions))
    fields = (
        ("PKG_NAME", config.pkg_name),
        ("PKG_VERSION", config.pkg_version),
        ("GO_PKG", config.go_pkg),
        ("GO", config.go),
        ("GOFMT", config.gofmt),
        ("GOOS", config.goos or "<auto>"),
        ("GOARCH", config.goarch or "<auto>"),
        ("GOARM", config.goarm),
        ("GOMIPS", config.gomips),
        ("GOMIPS64", config.gomips64),
        ("OUT", config.out or "<auto>"),
        ("CGO_ENABLED", config.cgo_enabled),
        ("GOTOOLCHAIN", config.gotoolchain),
        ("GOPROXY", config.goproxy),
        ("GOWORK", config.gowork),
        ("TAGS", config.tags),
        ("LDFLAGS", config.ldflags),
    )
    logger.info("构建环境: " + " ".join("%s=%s" % (name, format_env_value(value)) for name, value in fields))


def run_build(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """解析目标平台并执行静态 Go 构建，最后核对并记录输出产物。"""
    started = time.monotonic()
    logger.step("解析构建目标")
    goos = config.goos or resolve_go_environment_value(config.go, "GOOS", logger, root)
    goarch = config.goarch or resolve_go_environment_value(config.go, "GOARCH", logger, root)
    out_display = config.out
    if not out_display:
        executable_suffix = ".exe" if goos == "windows" else ""
        out_display = "dist/%s%s" % (config.pkg_name, executable_suffix)
    out_path = Path(out_display)
    if not out_path.is_absolute():
        out_path = root / out_path

    logger.info(
        "目标环境: GOOS=%s GOARCH=%s GOARM=%s GOMIPS=%s GOMIPS64=%s"
        % (
            goos,
            goarch,
            config.goarm or '""',
            config.gomips or '""',
            config.gomips64 or '""',
        )
    )
    logger.info("输出路径: %s" % out_path)
    logger.info(
        "构建参数: CGO_ENABLED=%s GOTOOLCHAIN=%s GOPROXY=%s GOWORK=%s TAGS=%s"
        % (
            config.cgo_enabled,
            config.gotoolchain,
            config.goproxy,
            config.gowork,
            format_env_value(config.tags),
        )
    )
    try:
        out_path.parent.mkdir(parents=True, exist_ok=True)
    except OSError as exc:
        message = "无法创建输出目录 %s：%s" % (out_path.parent, exc)
        logger.error(message)
        raise BuildError(message, 1) from exc

    build_env = os.environ.copy()
    build_env.update(
        {
            "CGO_ENABLED": config.cgo_enabled,
            "GOOS": goos,
            "GOARCH": goarch,
            "GOARM": config.goarm,
            "GOMIPS": config.gomips,
            "GOMIPS64": config.gomips64,
            "GOTOOLCHAIN": config.gotoolchain,
            "GOPROXY": config.goproxy,
            "GOWORK": config.gowork,
        }
    )
    run_command(
        [
            config.go,
            "build",
            "-v",
            "-trimpath",
            "-buildvcs=false",
            "-tags",
            config.tags,
            "-ldflags",
            config.ldflags,
            "-o",
            str(out_path),
            ".",
        ],
        logger,
        cwd=root,
        env=build_env,
    )
    if not out_path.exists():
        message = "go build 已返回成功，但输出产物不存在: %s" % out_path
        logger.error(message)
        raise BuildError(message, 1)

    size_text = "无法读取大小"
    if out_path.is_file():
        try:
            size_text = "%d bytes" % out_path.stat().st_size
        except OSError as exc:
            size_text = "读取大小失败（%s）" % exc
    logger.info("构建产物大小: %s" % size_text)
    elapsed = time.monotonic() - started
    logger.ok(
        "built %s (%s %s, GOOS=%s GOARCH=%s, elapsed=%.2fs)"
        % (out_display, config.pkg_name, config.pkg_version, goos, goarch, elapsed)
    )


def run_fmt(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """执行 gofmt -w 并保留 Go 工具链的原始输出与退出码语义。"""
    logger.step("运行 gofmt -w .")
    run_command([config.gofmt, "-w", "."], logger, cwd=root)
    logger.ok("gofmt -w 完成")


def run_vet(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """执行 go vet 并保留 Go 工具链的原始诊断输出。"""
    logger.step("运行 go vet ./...")
    run_command([config.go, "vet", "./..."], logger, cwd=root)
    logger.ok("go vet 完成")


def run_test(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """执行全部 Go 测试并禁用测试缓存，确保每次运行都重新验证。"""
    logger.step("运行 go test ./... -count=1")
    run_command([config.go, "test", "./...", "-count=1"], logger, cwd=root)
    logger.ok("go test 完成")


def run_check_format(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """检查 gofmt 结果；发现未格式化文件时逐项列出并阻止后续检查。"""
    logger.step("检查 Go 代码格式")
    unformatted = list_unformatted_files(config.gofmt, logger, root)
    if unformatted:
        python_hint = "python scripts/build.py" if os.name == "nt" else "python3 scripts/build.py"
        logger.error("以下 Go 文件未通过 gofmt 检查，请先运行 %s fmt:" % python_hint)
        for path in unformatted:
            logger.error("  %s" % path)
        raise BuildError("gofmt 检查未通过", 1)
    logger.ok("gofmt -l . 无输出")


def run_check(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """按只读顺序执行格式、vet 与测试，任一阶段失败都会立即停止。"""
    run_check_format(config, logger, root)
    run_vet(config, logger, root)
    run_test(config, logger, root)


def run_clean(config: BuildConfig, logger: BuildLogger, root: Path) -> None:
    """删除仓库根 dist 目录；同时兼容普通目录、文件和旧符号链接。"""
    dist_path = root / "dist"
    logger.step("清理输出目录: %s" % dist_path)
    try:
        if dist_path.is_symlink() or dist_path.is_file():
            dist_path.unlink()
            logger.info("已删除文件或符号链接: %s" % dist_path)
        elif dist_path.exists():
            shutil.rmtree(dist_path)
            logger.info("已递归删除目录: %s" % dist_path)
        else:
            logger.info("目录不存在，无需删除: %s" % dist_path)
    except OSError as exc:
        message = "删除 %s 失败：%s" % (dist_path, exc)
        logger.error(message)
        raise BuildError(message, 1) from exc
    logger.ok("removed %s" % dist_path)


HANDLERS = {
    "build": run_build,
    "fmt": run_fmt,
    "vet": run_vet,
    "test": run_test,
    "check": run_check,
    "clean": run_clean,
}


def configure_output_streams() -> None:
    """在未显式指定 PYTHONIOENCODING 时以 UTF-8 输出中文日志。

    Windows 下 Python 被重定向到 PowerShell 管道时默认使用本地 ANSI 代码页，
    容易与 PowerShell 的 UTF-8 输出解码不一致；统一 UTF-8 可避免日志乱码，
    同时不影响调用方通过 PYTHONIOENCODING 显式选择编码。
    """
    if os.environ.get("PYTHONIOENCODING"):
        return
    for stream in (sys.stdout, sys.stderr):
        reconfigure = getattr(stream, "reconfigure", None)
        if callable(reconfigure):
            reconfigure(encoding="utf-8", errors="replace")


def print_usage(stream: TextIO) -> None:
    """输出帮助文本。"""
    print(USAGE, end="", file=stream)


def main(
    argv: Optional[Sequence[str]] = None,
    *,
    stdout: Optional[TextIO] = None,
    stderr: Optional[TextIO] = None,
) -> int:
    """解析动作并执行构建流程，返回兼容 shell 约定的进程退出码。"""
    args = list(sys.argv[1:] if argv is None else argv)
    if stdout is None and stderr is None:
        configure_output_streams()
    out = sys.stdout if stdout is None else stdout
    err = sys.stderr if stderr is None else stderr

    if any(argument in HELP_ACTIONS for argument in args):
        print_usage(out)
        return 0

    actions = [argument for argument in args if argument.strip()] or ["build"]
    unknown = [action for action in actions if action not in VALID_ACTIONS]
    if unknown:
        print(
            "[ERROR] 未知动作: %s（可用: build fmt vet test check clean help）" % unknown[0],
            file=err,
        )
        return 2

    logger = BuildLogger(out, err)
    config = BuildConfig.from_environment()
    log_startup(config, actions, logger, ROOT)

    for action in actions:
        started = time.monotonic()
        logger.step("开始动作: %s" % action)
        try:
            HANDLERS[action](config, logger, ROOT)
        except BuildError as exc:
            elapsed = time.monotonic() - started
            logger.error(
                "动作 %s 失败（退出码 %d，耗时 %.2fs）" % (action, exc.exit_code, elapsed)
            )
            return exc.exit_code
        except KeyboardInterrupt:
            elapsed = time.monotonic() - started
            logger.error("动作 %s 被用户中断（耗时 %.2fs）" % (action, elapsed))
            return 130
        elapsed = time.monotonic() - started
        logger.ok("动作 %s 完成（耗时 %.2fs）" % (action, elapsed))

    logger.ok("全部动作完成: %s" % " ".join(actions))
    return 0


if __name__ == "__main__":
    sys.exit(main())