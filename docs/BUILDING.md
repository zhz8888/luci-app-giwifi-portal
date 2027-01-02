# 构建、测试与发布

本文面向本地开发和发布维护者，说明 Go 后端的本机/交叉构建、自动化测试、OpenWrt SDK 打包与 GitHub Release 流程。运行与配置说明见 [CONFIGURATION.md](CONFIGURATION.md)，架构见 [ARCHITECTURE.md](ARCHITECTURE.md)。

## 1. 前置条件

- **Go 1.23 或更高版本**：`go.mod` 声明 `go 1.23`。OpenWrt 24.10.x packages feed 提供 Go 1.23（分支当前为 1.23.12），OpenWrt 25.12.x 默认使用 Go 1.26；CI 同时验证 Go 1.23 与 Go 1.26。模块仅依赖 Go 标准库（`go.sum` 为空）。构建命令显式使用 `GOTOOLCHAIN=local`，不自动联网下载工具链。
- **Python 3**：本地/交叉构建与质量检查统一由 `scripts/build.py` 提供，Unix 使用 `python3 scripts/build.py ...`，Windows PowerShell 可使用 `python scripts/build.py ...`；构建脚本仅依赖 Python 标准库，且 Python 只用于开发/CI，不进入路由器运行时。回归测试与发布说明生成脚本同样只依赖标准库，`pytest` 为可选的测试运行器；YAML、拼写等仓库质量检查的第三方工具固定于 `requirements-dev.txt`。不再使用根 `Makefile`，OpenWrt SDK 打包仍由 `openwrt/Makefile` 与 LuCI 包内 `Makefile` 配方完成。
- **OpenWrt 24.10.x 或 25.12.x SDK / buildroot**（仅打包 `.ipk` / `.apk` 时需要）：目标版本、目标架构的 SDK，以及 `luci`、`packages` feed；Windows 原生环境无法运行 SDK，需在 Linux 或 WSL 中完成 SDK 构建。

## 2. 本机构建与交叉编译

仓库不再提供根 `Makefile`，本地/交叉构建与质量检查统一由单一 `scripts/build.py` 完成，在 Linux、macOS、Windows 上行为一致。脚本支持 `build`、`fmt`、`vet`、`test`、`check`、`clean` 动作，可组合执行（例如 `fmt vet test`）；未指定动作默认执行 `build`。`fmt` 会执行 `gofmt -w` 修改源码，`check` 为只读检查（`gofmt -l` 无输出 + `go vet` + `go test`）。

在仓库根目录执行：

```sh
python3 scripts/build.py build
python3 scripts/build.py fmt vet test
python3 scripts/build.py check
python3 scripts/build.py clean
```

Windows PowerShell 将解释器命令替换为 `python`，例如 `python scripts/build.py check`。脚本会输出仓库与运行平台、动作列表、关键构建环境、每个阶段、实际 argv 命令、命令耗时与退出码；`build` 使用 `go build -v` 显示参与构建的包并核对输出产物大小。外部命令失败时，脚本保留工具链原始输出，并输出失败命令、退出码、耗时和所属动作，CI 可直接从上传日志定位问题。

默认按本机 `GOOS/GOARCH` 构建到 `dist/giwifi-portal`（Windows 下为 `dist/giwifi-portal.exe`）。交叉编译 Linux 静态 ELF 时通过同名环境变量覆盖目标；`OUT` 建议显式指定，避免覆盖本机产物：

```sh
# amd64
GOOS=linux GOARCH=amd64 OUT=dist/giwifi-portal-linux-amd64 python3 scripts/build.py build

# arm64
GOOS=linux GOARCH=arm64 OUT=dist/giwifi-portal-linux-arm64 python3 scripts/build.py build

# 32 位 ARMv7
GOOS=linux GOARCH=arm GOARM=7 OUT=dist/giwifi-portal-linux-arm python3 scripts/build.py build

# MIPS 24Kc 大端（软浮点）
GOOS=linux GOARCH=mips GOMIPS=softfloat OUT=dist/giwifi-portal-linux-mips python3 scripts/build.py build

# MIPS 24Kc 小端（软浮点）
GOOS=linux GOARCH=mipsle GOMIPS=softfloat OUT=dist/giwifi-portal-linux-mipsle python3 scripts/build.py build
```

Windows PowerShell 使用相同的环境变量，例如交叉编译 ARM64 静态 ELF：

```powershell
$env:GOOS = 'linux'
$env:GOARCH = 'arm64'
$env:OUT = 'dist/giwifi-portal-linux-arm64'
python scripts/build.py build
Remove-Item Env:GOOS, Env:GOARCH, Env:OUT -ErrorAction SilentlyContinue
```

构建脚本支持的主要环境变量：

| 变量 | 默认值 | 说明 |
|:---|:---|:---|
| `PKG_NAME` | `giwifi-portal` | 可执行文件名与默认输出名 |
| `PKG_VERSION` | `1.0.0_rc1` | 注入到 `internal/version.Version` 的版本号 |
| `GO` / `GOFMT` | `go` / `gofmt` | Go 与格式化工具命令或路径 |
| `GO_PKG` | `github.com/zhz8888/luci-app-giwifi-portal` | 模块路径，用于拼接默认 `LDFLAGS` |
| `GOOS` / `GOARCH` | 本机 `go env` | Go 目标平台；发布目标为 `linux` 及支持的架构 |
| `GOARM` / `GOMIPS` / `GOMIPS64` | 空 | ARM/MIPS 浮点与指令集变体，按架构矩阵填写 |
| `OUT` | `dist/giwifi-portal[.exe]` | 输出文件路径；交叉编译建议显式传入 |
| `CGO_ENABLED` | `0` | 发布必须为 `0`，生成不依赖 libc/musl 的静态 ELF |
| `GOTOOLCHAIN` | `local` | 禁止自动下载工具链 |
| `GOPROXY` | `off` | 不访问模块代理（零第三方依赖） |
| `GOWORK` | `off` | 忽略上层 `go.work` |
| `TAGS` | `netgo osusergo` | 纯 Go 的 DNS 与用户解析实现 |
| `LDFLAGS` | `-s -w -X <GO_PKG>/internal/version.Version=<PKG_VERSION>` | 去符号并注入版本 |

构建命令使用 `-v -trimpath -buildvcs=false` 以保证可复现、避免把本机 VCS 信息编入二进制并显示参与编译的包。构建日志会打印目标平台、输出绝对路径、静态链接参数、产物大小和总耗时，但不会改变默认产物格式。`--version` 应输出 `giwifi-portal <PKG_VERSION>`。不要提交 `dist/` 下的本机构建产物。

`race` 检查需要 CGO，不影响 `CGO_ENABLED=0` 发布构建；CI 在 Ubuntu 上运行该检查，本地具备 C 编译器时也可执行：

```sh
go test -race ./... -count=1
```

## 3. 测试

### Go 单元与集成测试

```sh
python3 scripts/build.py check               # 格式检查 + go vet ./... + go test ./... -count=1
# 也可分开执行：
gofmt -l .                                  # 期望无输出
python3 scripts/build.py vet
python3 scripts/build.py test
```

Go 测试按内部包组织：`cmd` 与 `internal/version`（入口分发、退出码与默认版本）、`internal/config`（UCI 解析/账号投影/接口冲突）、`internal/portal`（HTML/表单/AES/编码/响应/会话及 35 份差分夹具）、`internal/transport`（HTTP 语义、TLS、超时、绑定错误等）、`internal/netstate`（接口状态与恢复）、`internal/logfile`（日志并发/裁剪/脱敏）、`internal/daemon`（CLI、认证流程、调度、恢复与生命周期）。新增边界测试覆盖 nil/零值接收者、错误格式化与分类、JSON 数值类型与非法输入、默认接口 IPv4 查询、日志裁剪阈值及上下文等待等场景。`internal/portal/testdata/diff/` 下的 HTML 是合成边界夹具，期望值固化在 `differential_test.go` 中，Go 解析器必须与 Python 参考实现一致。

### Python 回归、仓库质量检查与发布说明

```sh
# 首次运行质量检查前安装固定版本的开发依赖（PyYAML、yamllint、codespell）
python -m pip install -r requirements-dev.txt

# 先在仓库根构建 Go 后端（Windows PowerShell 可使用 python scripts/build.py build）
python3 scripts/build.py build

# 构建脚本动作、环境默认值、命令参数与诊断日志
python test/test_build.py

# LuCI 包结构、版本、i18n、打包标记与前端静态约束
python test/test_luci_ui.py

# 仓库质量：YAML 语法/重复键/yamllint、codespell 拼写、工作流结构与工具接入
python test/test_repository_quality.py

python -m yamllint -f parsable .github/workflows .yamllint.yml .golangci.yml
python -m codespell_lib

# Python 白盒回归 + 调用 Go 二进制的 mock Portal 端到端回归
GIWIFI_PORTAL_BIN="$PWD/dist/giwifi-portal" python test/test_openwrt_auth.py

# 语法检查
python -m py_compile .github/scripts/generate_release_notes.py .github/scripts/test_openwrt_packages.py scripts/build.py scripts/sign_openwrt.py test/test_build.py test/test_luci_ui.py test/test_openwrt_auth.py test/test_openwrt_signing.py test/test_release_packaging.py test/test_repository_quality.py
```

- Windows 下将 `GIWIFI_PORTAL_BIN` 设为 `dist\giwifi-portal.exe`；未设置时默认查找 `dist/giwifi-portal`（Windows 为 `.exe`）。
- `test/test_openwrt_auth.py` 会启动本地 mock Portal（临时端口）并调用 Go 二进制；白盒/密码学用例加载 `test/reference/giwifi-portal-legacy.py`，后者来自上游原始参考项目 [shihao618/openwrt-giwifi](https://github.com/shihao618/openwrt-giwifi) 的历史 Python 实现，仅作为协议回归测试夹具保留，不会打包或安装到路由器，也不作为旧版本回退方案。
- `test/test_repository_quality.py` 使用 PyYAML 严格加载器校验全部 YAML 文件（拒绝重复键，并保持工作流的 `on` 为字符串键），通过 `yamllint` 检查语法与格式，通过 `codespell` 检查业务源码、脚本、工作流和文档的英文拼写；同时还校验工作流作业/步骤/纯英文步骤名/Action 引用以及开发依赖与 CI 接入是否一致。
- `.yamllint.yml` 针对 GitHub Actions 保留 `on` 触发器写法并放宽内嵌命令的行长限制；`.codespellrc` 仅忽略代码中合法且易误报的短标识符（`ot`、`te`、`ser`、`notin`）及构建目录，不跳过业务源码。
- 设置 `PYTHONDONTWRITEBYTECODE=1` 可避免生成 `__pycache__`；如安装 pytest，也可运行 `python -m pytest test -q`。

## 4. 持续集成（GitHub Actions）

`.github/workflows/ci.yml` 在以下事件运行：

- `push` 到 `main`、`develop`、`master`；
- 针对这些分支的 `pull_request`；
- 手动 `workflow_dispatch`。

包含四个独立作业（所有构建产物都作为 Actions artifact 上传供检查与下载，不创建 Release）：

1. **go-test**：在 Go **1.23.x** 与 **1.26.x** 两个矩阵版本上分别执行：检出 → 安装对应 Go 与 Python 3.12 → `python3 scripts/build.py check`（gofmt、vet、单测）→ `CGO_ENABLED=1 go test -race ./... -count=1` → `python3 scripts/build.py build` 并验证 `--version` 与包版本一致 → `test_build.py`、`test_luci_ui.py`、`test_openwrt_auth.py`、`py_compile`；作业末尾以 `always()` 上传最终的 `dist/giwifi-portal` 为 `giwifi-portal-linux-amd64-go<版本>` artifact（保留 7 天，文件缺失仅告警）；1.23 覆盖 OpenWrt 24.10.x 的 Go 基线，1.26 覆盖 25.12.x 默认工具链；
2. **quality**：在 Python 3.12 上安装 `requirements-dev.txt`，执行 `yamllint`、`codespell` 与 `test/test_repository_quality.py`，校验全部 YAML、拼写、工作流结构、开发依赖固定版本及 CI 接入；
3. **openwrt-packages**：在 Ubuntu x86_64 运行完整的 OpenWrt SDK 打包校验，矩阵为 **24.10.8（opkg/ipk）** 与 **25.12.7（apk）**；下载并校验官方 SDK、更新并安装 `base/packages/luci` feeds、构建后端 `giwifi-portal`、LuCI 应用与简体中文语言包，校验真实包的格式、元数据、载荷并运行包内静态后端；通过后上传 `openwrt-packages-<版本>` artifact；在 `main` 的非 PR 运行中，使用项目密钥完成签名后还会上传 `openwrt-signed-packages-<版本>` artifact；
4. **cross-build**：使用 Go 1.23 基线与 Python 3.12，矩阵覆盖 `amd64`、`arm64`、`arm`（`GOARM=7`）、`mips`（`GOMIPS=softfloat`）、`mipsle`（`GOMIPS=softfloat`），逐架构设置 `GOOS/GOARCH/GOARM/GOMIPS/OUT` 并执行 `python3 scripts/build.py build`，确认静态 ELF 产物存在；随后以 `always()` 将各架构产物上传为独立的 `giwifi-portal-linux-<架构>` artifact（保留 7 天，文件缺失仅告警）。

所有编译任务同时归档完整编译日志（`if: always()`，保留 7 天；日志尚未生成时仅告警），不截断 `make V=s`、Go 测试或构建脚本的输出：

- **go-test**：`python3 scripts/build.py check`、Go race 检测与 `python3 scripts/build.py build` 的输出分别写入 `dist/ci-logs/go-test/go<版本>/` 下的 `check.log`、`race.log`、`build.log`，随 `giwifi-portal-linux-amd64-go<版本>-build-logs` artifact 上传；
- **cross-build**：每个架构的 `python3 scripts/build.py build` 完整输出写入 `dist/ci-logs/cross-build/<架构>/build.log`，随 `giwifi-portal-linux-<架构>-build-logs` artifact 上传；
- **openwrt-packages**：脚本控制台输出写入 `dist/ci-logs/openwrt-packages/<版本>/test_openwrt_packages.log`，并把 `<cache-dir>/logs/<版本>/` 中的原始 SDK 日志（含 `build-host-tools.log`、`build-backend.log`、`build-luci.log`）完整复制到同目录下的 `sdk/`，随 `openwrt-packages-<版本>-build-logs` artifact 上传；即使编译失败也会收集并上传已生成的日志。

OpenWrt 构建脚本通过 `run_logged` 统一记录每条命令：每份日志首部写入实际命令与工作目录，完整输出之后追加真实退出码与耗时。即使 `tar` 解压成功时没有标准输出，`extract-sdk.log`、`extract-go-toolchain.log` 等静默命令日志也会保留可审计的元数据，不再产生 0 字节文件。

GitHub Release 由独立的 `.github/workflows/release.yml` 在推送 `v*` 标签时处理，见第 6 节。

### 4.1 OpenWrt 软件包完整构建校验

[.github/scripts/test_openwrt_packages.py](../.github/scripts/test_openwrt_packages.py) 在真实官方 SDK 中完成全链路打包；CI 与 Release 默认在 OpenWrt 官方 Docker SDK 镜像内执行（需要 Docker、aria2、Python 3、网络与数 GB 缓存空间）：

1. 从 OpenWrt 官方 GHCR 仓库拉取精确版本镜像 `ghcr.io/openwrt/sdk:<ARCH_PACKAGES>-<SDK版本>`（例如 `x86_64-24.10.8`、`aarch64_cortex-a53-25.12.7`）；精确版本镜像在构建时已执行 `setup.sh` 并把 SDK 解压在 `/builder`。CI 与 Release 使用 `docker run --platform linux/amd64` 挂载只读仓库 `/workspace`、共享缓存 `/cache` 和构建输出 `/artifacts`，再以 `--sdk-dir /builder` 运行 `test_openwrt_packages.py`，因此不再从 `downloads.openwrt.org` 下载约 200–300 MiB 的 SDK 大文件；镜像拉取遇到瞬时连接重置时最多重试 5 次，并复用 Docker 已下载的层。宿主机仅用 aria2 预取两个版本的预编译 Go 工具链：每次 8 连接分片、`.aria2` 控制文件续传、最多 30 次尝试、连续 5 次无进展停止、退避封顶 10 秒，完整 SHA256 校验通过后缓存到 `/cache/go`。非容器直接运行模式仍保留 `aria2c` SDK 下载与断点续传能力，并支持用 `--sdk-base-url` 或 `OPENWRT_SDK_BASE_URL` 指定镜像；
2. 只保留 `base`、`packages`、`luci` 三个 feed 并固定到 SDK 默认提交；默认走 GitHub 官方镜像，可用 `--git-mirror` 或 `OPENWRT_GIT_MIRROR` 指定国内加速前缀（例如 `https://gh-proxy.com/`）；
3. 按 `packages` feed 的 golang 元数据解析当前 SDK 默认 Go 版本（24.10 为 1.23.12、25.12 为 1.26.12），从官方或国内镜像下载对应的**预编译 Linux amd64 Go 工具链**并做 SHA256 校验；跳过 OpenWrt feed 中耗时十几分钟的 Go 源码级联编译。默认官方 Go 源，可用 `--go-mirror` 或 `OPENWRT_GO_MIRROR` 切换国内镜像（例如 `https://mirrors.aliyun.com/golang`）；
4. 将后端源码与 LuCI 包分别暂存到 SDK 的 `package/giwifi-portal` 与 `package/luci-app-giwifi-portal`（避免嵌套重复包定义），从 SDK 默认配置派生最小项目配置：只选中 `giwifi-portal`、`luci-app-giwifi-portal`、`luci-i18n-giwifi-portal-zh-cn` 与必需依赖，并关闭全量包/内核模块构建；
5. 仅预构建项目包编译真正需要的主机工具（`lua/host`、`luci-base/host`、`csstidy/host`），再以 `NO_DEPS=1` 与显式预编译 Go 路径执行 `make package/giwifi-portal/openwrt/compile` 与 `make package/luci-app-giwifi-portal/compile`；不拉起 `iproute2 → kernel/linux` 等与 SDK 单包测试无关的 OpenWrt 运行时依赖树，原始 Makefile 的依赖元数据仍照常写入软件包。后者同时产出应用包和简体中文语言包；
6. 校验真实软件包：`.ipk` 直接解析 gzip 外层与控制/数据 tar；`.apk`（OpenWrt 25.12 的 APK v3 二进制容器）由 SDK 自带 `apk-tools` 执行 `verify`，在临时空根中以空依赖桩安装后读取 `info --format json` 元数据与安装脚本数据库，再用 `apk extract` 取出载荷。两种格式统一校验包名、版本、架构、依赖、`conffiles`、安装/卸载脚本和全部载荷文件；直接从后端包中提取 `usr/bin/giwifi-portal`，确认其为静态 ELF 并校验字长、字节序与 `e_machine`，在 x86_64 主机上额外运行 `--version` 验证输出与包版本一致；
7. 将三份通过校验的原生产物复制到 `dist/openwrt-packages/<SDK版本>/`（被 `.gitignore` 忽略），CI 将其作为测试 artifact 上传。这里保留 SDK 原生命名（如 `_1.0.0_rc1-r1_x86_64.ipk`、`-1.0.0_rc1-r1.apk` 等，i18n 版本由 LuCI 生成日期版本号），与发布工作流统一重命名、签名并上传 GitHub Release 的 `artifacts/` 本地暂存目录区分。

本地执行（首次会从源码构建 SDK 的 Go 主机工具链及基础依赖，较耗时）：

```sh
python3 .github/scripts/test_openwrt_packages.py --version 24.10.8
python3 .github/scripts/test_openwrt_packages.py --version 25.12.7
```

在国内网络环境下切换到国内镜像示例：

```sh
python3 .github/scripts/test_openwrt_packages.py --version 24.10.8 \
  --sdk-base-url https://mirrors.pku.edu.cn/openwrt/releases \
  --git-mirror https://gh-proxy.com/ \
  --go-mirror https://mirrors.aliyun.com/golang
```

SDK 下载缓存、feeds、构建日志与源码位于 `~/.cache/giwifi-openwrt-sdk/`（可用 `--cache-dir` 修改），不写入仓库受跟踪文件；脚本以 `V=s` 运行 `make`，完整构建日志保存在 `<cache-dir>/logs/<版本>/`。

## 5. OpenWrt SDK 打包

后端 `openwrt/Makefile` 与 LuCI `openwrt/luci-app-giwifi-portal/Makefile` 同时适用于 OpenWrt 24.10.x（opkg，生成 `.ipk`）与 OpenWrt 25.12.x（apk，生成 `.apk`）SDK。**每个目标版本、每个目标架构使用对应的 SDK 单独构建**，不能用一个架构或一种包格式的产物替代其他架构/格式。

两代 SDK 的关键差异与兼容处理：

| 项目 | OpenWrt 24.10.x | OpenWrt 25.12.x |
|:---|:---|:---|
| 包管理器 / 产物格式 | `opkg` / `.ipk` | `apk` / `.apk` |
| packages feed 默认 Go | Go 1.23.x（分支当前 1.23.12） | Go 1.26.x（另有其他版本变体可选） |
| host Go 定位 | `staging_dir/hostpkg/bin/go` 符号链接 | `GO_PKG_VARS` 内的 `GO_BIN_PATH`（指向默认版本） |
| 后端兼容方式 | `openwrt/Makefile` 检测 `GO_BIN_PATH` 为空时使用 `$(STAGING_DIR_HOSTPKG)/bin/go` | 保留 `GO_PKG_VARS` 的 `GO_BIN_PATH`，调用 `go` |
| 安装命令 | 验签已签 `Packages` 索引后 `opkg install`（已签包由在线安装器原生校验） | 导入项目 `giwifi-apk-public-key.pem` 后 `apk add`（无需 `--allow-untrusted`） |

`go.mod` 基线为 Go 1.23，因此同一份 Go 源码可直接在两代 SDK 的默认 Go 工具链上编译。

### 5.1 准备 feed 与包目录

在 **目标版本（24.10.x 或 25.12.x）的** SDK 根目录准备 feeds，然后按 UA3F 风格布局放置本仓库（后端 Makefile 需要从父目录读取 Go 模块根）：

```sh
./scripts/feeds update luci packages
./scripts/feeds install -a -p luci
./scripts/feeds install -a -p packages

# 后端：仓库根克隆/复制为 package/giwifi-portal（其中 openwrt/ 下为后端 Makefile 与 files/）
# LuCI：把 openwrt/luci-app-giwifi-portal/ 的内容放到 package/luci-app-giwifi-portal/
```

在 SDK 中后端包目录为 `package/giwifi-portal/openwrt/`（Makefile 所在目录）；它通过 `../go.mod`、`../go.sum`、`../main.go`、`../cmd`、`../internal` 访问仓库根。保持这个相对层级，尤其不要只单独复制 `openwrt/Makefile` 而丢失根模块。

### 5.2 编译

```sh
make package/giwifi-portal/openwrt/compile \
     package/luci-app-giwifi-portal/compile V=s
```

后端 `openwrt/Makefile` 的关键行为（两代版本共用）：

- `PKG_BUILD_DEPENDS:=golang/host`：Go 编译器来自 packages feed 的 `lang/golang`，只安装到构建主机，不进入路由器包；24.10 与 25.12 均提供该 host 依赖；
- `Build/Prepare`：复制根 Go 模块到 `$(PKG_BUILD_DIR)`，构建不写源码树；`Build/Configure` 与 `Build/InstallDev` 置空，直接在模块目录构建且不导出库；
- `Build/Compile`：使用 `$(GO_PKG_VARS)`（由 `golang-values.mk`/`golang-package.mk` 提供目标架构映射）、`CGO_ENABLED=0`、`GOOS=linux`、`GOTOOLCHAIN=local`、`GOPROXY=off`、`GOWORK=off`，核心可复现参数与本地构建脚本 `scripts/build.py` 对齐（`-trimpath -buildvcs=false -tags 'netgo osusergo'`，`-ldflags '-s -w -X ...Version=$(PKG_VERSION)'`；本地构建额外使用 `-v` 输出参与编译的包）；`GO` 变量在 24.10 回退到 hostpkg 的 `bin/go`、在 25.12 使用 `GO_PKG_VARS` 注入 PATH 的 `go`；
- 安装内容（两代格式一致）：`/usr/bin/giwifi-portal`、`/usr/sbin/giwifi-policy`、`/etc/init.d/giwifi-portal`、`/etc/hotplug.d/iface/90-giwifi-policy`、`/etc/sysctl.d/99-giwifi-ecmp.conf`、`/etc/config/giwifi-portal`（conffile，apk/ipk 升级均保留）；`postinst` 同时识别 `PKG_UPGRADE` 与 `IPKG_UPGRADE` 升级标志；包中不含 Python 运行时或测试/夹具文件；
- 软件包元数据：`DEPENDS:=+ip-full +ca-bundle`，无 Python 依赖。

LuCI 包由官方 `luci.mk` 构建，从 `htdocs/`、`root/` 与 `po/` 生成 `luci-app-giwifi-portal` 界面包及 `luci-i18n-giwifi-*` 翻译包（`noarch`）：在 24.10.x SDK 中输出 `.ipk`，在 25.12.x SDK 中输出 `.apk`。需要系统语言包时确认对应 SDK 构建输出中有对应格式的 i18n 包。

### 5.3 产物命名

SDK 原始输出位于 `bin/packages/<ARCH_PACKAGES>/`：24.10.x 输出 `.ipk`（原生采用下划线命名，如 `giwifi-portal_1.0.0_rc1-r1_<ARCH>.ipk`、`luci-i18n-giwifi-portal-zh-cn_<PO版本>_all.ipk`），25.12.x 输出 `.apk`（后端为 `giwifi-portal-1.0.0_rc1-r1.apk`，LuCI 为 `luci-app-giwifi-portal-1.0.0_rc1-r1.apk`，i18n 为 `luci-i18n-giwifi-portal-zh-cn-<PO版本>.apk`）。`.github/scripts/test_openwrt_packages.py --arch <ARCH_PACKAGES>` 校验后按下列原生格式命名并原子导出到 `dist/openwrt-packages/<SDK版本>[-<架构>]/`；发布资产脚本随后汇总十个架构、两个 SDK 版本（24.10.8 与 25.12.7）的产物，执行原生签名/验签、加入公钥与源码 zip，最终原子生成工作区根 `artifacts/`。该目录已被 `.gitignore` 忽略，**只在本地或 CI 暂存，绝不进入 Git 提交**；Release 工作流只把其中扁平的附件上传到 GitHub Release（附件名不带 `artifacts/` 前缀）。暂存目录规范布局如下：

- 后端（每版本、每架构一个）：
  - OpenWrt 25.12.x（apk）：`artifacts/giwifi-portal-1.0.0_rc1-r1-<ARCH_PACKAGES>.apk`
  - OpenWrt 24.10.x（opkg）：`artifacts/giwifi-portal_1.0.0_rc1-r1_<ARCH_PACKAGES>.ipk`
- LuCI 界面（两代格式各一个，均为 `noarch`）：
  - `artifacts/luci-app-giwifi-portal-1.0.0_rc1-r1.apk`（25.12）
  - `artifacts/luci-app-giwifi-portal_1.0.0_rc1-r1_all.ipk`（24.10）
- 中文翻译（两代格式各恰好一个）：`artifacts/luci-i18n-giwifi-portal-zh-cn-<PO版本>.apk` 与 `artifacts/luci-i18n-giwifi-portal-zh-cn_<PO版本>_all.ipk`（例如 `0.261220.61591`；在线安装脚本从 `SHA256SUMS` 中按当前格式的唯一匹配项读取实际版本，可用 `GIWIFI_I18N_VERSION` 显式覆盖）；发布门禁按同一规则拒绝缺项或同格式的多个版本残留；
- 源码包（共用）：`artifacts/luci-app-giwifi-portal-1.0.0_rc1.zip`。
- 原生签名材料：`artifacts/Packages`、`Packages.gz`、`Packages.sig`（opkg 已签索引）以及扁平安放的 `artifacts/giwifi-apk-public-key.pem`、`artifacts/giwifi-opkg-key-build.pub`；全部文件纳入 `artifacts/SHA256SUMS`。

说明：命名与 UA3F v3.7.0 的多架构发布方式保持一致：IPK 保留 OpenWrt 原生下划线文件名（如 `giwifi-portal_<版本>-r<发布号>_<架构>.ipk`），APK 为架构相关的后端包追加 `-<架构>` 后缀（如 `giwifi-portal-<版本>-r<发布号>-<架构>.apk`）；`noarch` 的 LuCI 与 i18n 包保留各自的原生格式命名（APK 用连字符、IPK 用下划线及 `_all`）。i18n 保留 feed 的实际 PO 版本。在线安装器强制从可信源的 `SHA256SUMS` 获取这组文件名并逐包核对，缺项或原生验签失败即中止。支持的十个 `<ARCH_PACKAGES>` 见 [CONFIGURATION.md](CONFIGURATION.md#支持架构)。不要生成 `giwifi-portal-*-all.apk` 或 `giwifi-portal-*-all.ipk`：1.0.0 后端是架构相关 ELF，不存在 `all`/`noarch` 后端包。

### 5.4 软件包签名

[scripts/sign_openwrt.py](../scripts/sign_openwrt.py) 将发布前的原生签名步骤固化为可复用命令，适用于 Linux/WSL 中由官方 SDK 或 CI 产出的真实 `.apk` / `.ipk` 软件包。它只用于构建/发布主机，不进入路由器运行时。两代包管理器采用不同的原生信任链：

- **OpenWrt 25.12.x（APK v3）**：使用 SDK 的 apk-tools 3.x 对每个 APK 副本执行 `adbsign --reset-signatures --sign-key`，以 ECDSA P-256 重新嵌入签名；`--allow-untrusted` 只用于读取并替换产物原有不可信临时签名。签后脚本比较 `adbdump --format json` 确认元数据与内容哈希未改变，再强制用项目公钥 `apk verify --keys-dir` 验签，失败立即中止。
- **OpenWrt 24.10.x（IPK/opkg）**：opkg 不支持在单个 IPK 中嵌入签名，脚本保持每个 IPK 的原始字节，生成与官方 `ipkg-make-index.sh` 格式一致的 `Packages`（钉住每个包的 `Filename`、`Size`、`SHA256sum`）和确定性 `Packages.gz`，再用 OpenWrt `usign` 的 Ed25519 签名生成 `Packages.sig`，并核对签名指纹与项目公钥一致。

#### 密钥边界

| 用途 | 私钥（仅保存在仓库外，权限 0600） | 公钥（可分发，已入库） | 私钥环境变量 |
| :--- | :--- | :--- | :--- |
| APK v3 | `$HOME/.config/giwifi-portal/signing/apk/private-key.pem` | [keys/apk/public-key.pem](../keys/apk/public-key.pem) | `GIWIFI_APK_SIGNING_KEY` |
| opkg 索引 | `$HOME/.config/giwifi-portal/signing/opkg/key-build` | [keys/opkg/key-build.pub](../keys/opkg/key-build.pub) | `GIWIFI_OPKG_SIGNING_KEY` |

`.gitignore` 只忽略本地私钥文件，公钥随仓库分发；`sign` 从不复制私钥到输出目录或打印私钥内容。生产私钥必须离线备份，不能作为参数写入脚本或提交。需要为新的维护周期生成密钥时，在可信环境执行：

```sh
umask 077
mkdir -p "$HOME/.config/giwifi-portal/signing/apk" "$HOME/.config/giwifi-portal/signing/opkg"
# APK：与 OpenWrt 构建系统相同的 ECDSA P-256 密钥格式
openssl ecparam -name prime256v1 -genkey -noout -out "$HOME/.config/giwifi-portal/signing/apk/private-key.pem"
openssl ec -in "$HOME/.config/giwifi-portal/signing/apk/private-key.pem" -pubout -out keys/apk/public-key.pem
# opkg：OpenWrt usign 密钥（需先准备 SDK 中的 usign）
usign -G -s "$HOME/.config/giwifi-portal/signing/opkg/key-build" -p keys/opkg/key-build.pub -c "GiWiFi Portal OpenWrt opkg feed signing key"
usign -F -p keys/opkg/key-build.pub   # 记录/核对稳定指纹
```

> 生成命令会写入或覆盖对应密钥文件；已有生产密钥时不要重新生成，否则已分发的公钥身份失效。

#### 签名与验签

`GIWIFI_APK_TOOL` 指向 apk-tools 3.x（如 SDK 的 `staging_dir/host/bin/apk`），`GIWIFI_USIGN` 指向 OpenWrt `usign`（如 24.10 SDK 的 `staging_dir/host/bin/usign`）。输入目录只读，输出目录必须尚不存在；工具先在输出父目录的临时目录完成签名与验签，全部成功后才发布，不会留下半成品。

```sh
export GIWIFI_APK_TOOL="$HOME/.cache/giwifi-openwrt-sdk/sdk-25.12.7/staging_dir/host/bin/apk"
export GIWIFI_USIGN="$HOME/.cache/giwifi-openwrt-sdk/sdk-24.10.8/staging_dir/host/bin/usign"

# OpenWrt 25.12.7：逐个重签并验签 APK，输出到新的目录
python3 scripts/sign_openwrt.py sign \
  --input-dir dist/openwrt-packages/25.12.7 \
  --output-dir dist/signed/25.12.7

# OpenWrt 24.10.8：复制 IPK 原字节并生成已签 opkg 软件源
python3 scripts/sign_openwrt.py sign \
  --input-dir dist/openwrt-packages/24.10.8 \
  --output-dir dist/signed/24.10.8

# 仅用公钥独立复验（不需要、也不会读取任何私钥）
python3 scripts/sign_openwrt.py verify --dir dist/signed/25.12.7
python3 scripts/sign_openwrt.py verify --dir dist/signed/24.10.8
```

若密钥不在默认目录，使用 `--apk-key` / `--opkg-key` 指定私钥，使用 `--apk-public-key` / `--opkg-public-key` 指定公钥；工具路径也可用 `--apk-tool` / `--usign` 覆盖。`verify` 对 APK 执行项目公钥信任验证，对 opkg 检查 `Packages.sig`、`Packages.gz` 与 `Packages` 一致性并逐一核对每个 IPK 的大小与 SHA-256。任何签名、索引或负载被替换都会返回非零退出码。

路由器信任与安装方式：OpenWrt 25.12 将 [APK 公钥](../keys/apk/public-key.pem) 放到 `/etc/apk/keys/` 后，匹配架构的已签 APK 可由 `apk add` 按原生信任链校验；OpenWrt 24.10 将 [usign 公钥](../keys/opkg/key-build.pub) 内容安装为 `/etc/opkg/keys/<usign 指纹>`，并让 opkg 使用包含 `Packages.sig` 的软件源。`dist/signed/` 与 `artifacts/` 都是被忽略的本地/CI 输出，签名后的发布资产仅作为 GitHub Release 附件上传；不要提交私钥、软件包、索引或本机构建目录。

实际发布时不再需要人工逐个改名或手工拼装：`scripts/install.sh` 默认从版本标签对应的 GitHub Release 附件地址 `https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/<标签>/<附件>` 逐项下载清单、两个项目公钥与签名材料并校验哈希；`GIWIFI_REF` 指定 Release 标签（默认 `v<GIWIFI_VERSION>`），`GIWIFI_BASE` 仅用于管理员显式指定可信 HTTPS 附件镜像根地址。安装器内置仓库两把项目公钥文件的 SHA-256 固定指纹，下载公钥后先校验该指纹，避免同时替换清单、公钥与包的自洽伪造。对 APK，安装器执行 `apk verify --keys-dir` 后在 `/etc/apk/keys/giwifi-portal.pem` 导入公钥，再以不带 `--allow-untrusted` 的 `apk add` 安装；对 opkg 先验证 `Packages.sig`，再逐包比对已签索引中的 `Filename`、`Size` 与 `SHA256sum`。在线安装器默认拒绝降级，仅在显式设置 `GIWIFI_ALLOW_DOWNGRADE=1` 时警告并继续。`artifacts/` 不是安装源，也不随源码分支分发。

#### 自动化验证与 GitHub Actions 注入

`python test/test_openwrt_signing.py` 默认运行合成 IPK 的格式与安全边界测试；CI 的 `openwrt-packages` 作业在真实 24.10.8 / 25.12.7 构建产物上，先用每次临时生成的测试密钥执行 `sign → verify → 篡改拒绝` 集成测试（`RealArtifactSigningTest`）。该测试在所有 PR 与分支运行，不读取仓库 Secrets。

生产签名密钥统一保存在 GitHub Actions 仓库级 Secrets：`main` 的既有 CI 打包作业用于签验产物，版本标签触发的 Release 作业则用同一对密钥构建并发布候选版或正式版资产（见第 6 节）。密钥只保存 Base64 文本：

| Actions Secret 名称 | 内容 | 使用场景 |
| :--- | :--- | :--- |
| `GIWIFI_APK_PRIVATE_KEY_B64` | `base64 -w0` 编码的 APK ECDSA P-256 私钥（默认路径 `apk/private-key.pem`），不含换行 | 仅 `matrix.version == '25.12.7'` 作业 |
| `GIWIFI_OPKG_PRIVATE_KEY_B64` | `base64 -w0` 编码的 usign Ed25519 私钥（默认路径 `opkg/key-build`），逐字节还原 204 字节文件 | 仅 `matrix.version == '24.10.8'` 作业 |

当 CI 事件为 `push`（`main`）或针对 `main` 的 `workflow_dispatch` 时，`openwrt-packages` 作业会执行以下发布前签名验证（正式的 GitHub Release 仍只由版本标签工作流构建并发布）：

1. 仅将对应格式的 Secret 经 `base64 --decode` 解码到 `$RUNNER_TEMP/giwifi-signing/<格式>/` 下权限为 `0600` 的私钥文件（目录以 `umask 077` 创建），并用 OpenSSL 或 usign 检查密钥可解析；
2. 调用 `python3 scripts/sign_openwrt.py sign --input-dir dist/openwrt-packages/<SDK版本> --output-dir dist/signed-packages/<SDK版本>`，使用 SDK 自带 apk-tools / usign 完成生产签名及项目公钥强制验签；
3. 上传 `openwrt-signed-packages-25.12.7`（三份已签 APK）或 `openwrt-signed-packages-24.10.8`（三份 IPK 与 `Packages`、`Packages.gz`、`Packages.sig`）Actions 制品；上传前已先验证签名的正确性；
4. 在 `always()` 清理步骤删除临时私钥目录。PR 不导入生产私钥、不执行正式签名，也不上传已签制品。

轮换生产密钥时，同时更新本地仓库外私钥、[公钥文件](../keys)、在线安装脚本 `scripts/install.sh` 中内置的两项公钥 SHA-256 固定指纹、本文档中的指纹与 GitHub Actions Secrets。可用 `base64 -w0 <私钥文件> | gh secret set GIWIFI_APK_PRIVATE_KEY_B64`（opkg 同理）从可信主机更新；不要把私钥内容粘贴到 Issue、提交信息或命令行历史。


## 6. 发布流程

### 6.1 本地或云端构建已签发布资产（禁止提交生成物）

[.github/scripts/build_release_artifacts.py](../.github/scripts/build_release_artifacts.py) 复用 `test_openwrt_packages.py` 的官方 SDK 校验与真实打包/校验流程，对两个 OpenWrt 版本（24.10.8 与 25.12.7）的十个 `ARCH_PACKAGES`（共 20 个后端包）逐一构建，再自动完成：汇总各架构后端包与两代 LuCI/i18n 包；对所有 APK 用项目 ECDSA P-256 密钥原位重签并逐包验签；为全部 IPK 生成并用项目 usign 密钥签署 `Packages`、`Packages.gz`、`Packages.sig`；生成排除 `dist/`、`.agents/`、缓存与未跟踪文件的确定性源码 zip；写入两个公钥、`SHA256SUMS` 与所有权标记，并强制用项目公钥重新验签后才原子替换输出目录。

GitHub 云端构建由 [.github/workflows/release.yml](../.github/workflows/release.yml) 在版本标签推送时自动完成，无需先在本机或 Actions 中保存、提交生成物。`.gitignore` 明确忽略 `artifacts/`，发布流程也不会执行 `git add`、`git commit` 或 `git push`；软件包、源码 zip、签名索引与哈希清单全部作为对应 GitHub Release 的附件发布。Pull Request 不读取生产 Secrets，只有受控的标签发布作业与既有 CI 签名校验使用仓库级 Secrets。

等价的本机 Linux/WSL 命令（私钥只在仓库外，需已安装 gcc/make/tar/zstd 及 Python 3（并确保 PATH 上的 python3 可 `import setuptools`）；setuptools 是部分目标 SDK 的 u-boot 主机工具 prereq 所需）。CI/Release 会向 SDK 的 GitHub 归档下载注入 `GITHUB_TOKEN` 以避开共享匿名 IP 的 API 限额；本地若受限，也可为本命令设置仅具公开仓库读取权限的 `GITHUB_TOKEN`。

```sh
python3 .github/scripts/build_release_artifacts.py \
  --jobs "$(nproc)" \
  --apk-key "$HOME/.config/giwifi-portal/signing/apk/private-key.pem" \
  --opkg-key "$HOME/.config/giwifi-portal/signing/opkg/key-build" \
  --apk-tool "$HOME/.cache/giwifi-openwrt-sdk/sdk-25.12.7/staging_dir/host/bin/apk" \
  --usign "$HOME/.cache/giwifi-openwrt-sdk/sdk-25.12.7/staging_dir/host/bin/usign"

# 仅用公钥复核现有 artifacts/（SHA256SUMS + APK/opkg 原生签名 + 清单覆盖范围）
python3 .github/scripts/build_release_artifacts.py --verify-only \
  --output-dir artifacts --apk-tool "$HOME/.cache/giwifi-openwrt-sdk/sdk-25.12.7/staging_dir/host/bin/apk" \
  --usign "$HOME/.cache/giwifi-openwrt-sdk/sdk-25.12.7/staging_dir/host/bin/usign"
```

`test_openwrt_packages.py --version <SDK版本> --arch <ARCH_PACKAGES>` 可单独构建任一架构用于开发校验；默认仍为 `x86_64`，非 x86 输出与日志分别位于 `dist/openwrt-packages/<版本>-<架构>/` 与 SDK 缓存的 `logs/<版本>-<架构>/`。脚本在各目标 SDK 上用 ELF 头校验后端字长、字节序和 `e_machine`，静态链接用 `file` 校验，仅 x86_64 在构建主机直接执行包内二进制 `--version`。

### 6.2 标签校验与发布

`.github/workflows/release.yml` 由推送 `v*` 标签触发（当前候选版为 `v1.0.0-rc1`，正式版则为 `v1.0.0`），在 `ubuntu-latest` 上直接从该标签对应的源码构建、签名、复核并发布 GitHub Release，不再读取源码树中预存的二进制。OpenWrt apk 包版本不接受连字符候选标识，因此仓库 `PKG_VERSION` 使用 `1.0.0_rc1`；工作流把 `_rcN` 显式映射为标签中的 `-rcN`（例如包版本 `1.0.0_rc1-r1` 对应标签 `v1.0.0-rc1`），安装器使用同一映射。工作流用 `contains(github.ref_name, '-')` 判断：版本标签带预发布后缀时自动标记为 GitHub Pre-release，不带连字符的正式标签按正式版发布：

**前置配置**：在仓库 Actions Secrets 中配置下表的 `GIWIFI_APK_PRIVATE_KEY_B64` 与 `GIWIFI_OPKG_PRIVATE_KEY_B64`；仓库公钥 `keys/apk/public-key.pem`、`keys/opkg/key-build.pub` 必须与生产私钥匹配，否则公钥复核步骤会失败并阻止发布。

1. 校验标签名等于 `v$PKG_VERSION`，并校验后端 Makefile、LuCI Makefile 与前端视图的 `VERSION` 三者一致且等于工作流中的 `PKG_VERSION`；同时校验 `go.mod` 的 Go 版本基线不高于 1.23；
2. 校验后端 Makefile 不含 `PKGARCH:=all` / `+python3-*` 依赖，包含 Go 打包标记；
3. 从 Actions Secrets 导入生产签名私钥到 `$RUNNER_TEMP/giwifi-signing/`（`umask 077`、私钥 0600，随后 `always()` 清理）；
4. 调用 `python3 .github/scripts/build_release_artifacts.py --jobs "$(nproc)" --apk-key ... --opkg-key ... --apk-tool ... --usign ...`：对 OpenWrt 24.10.8 与 25.12.7 的十个架构逐一下载校验官方 SDK、真实打包，重签并验签全部 APK，为全部 IPK 生成并签名 opkg 索引，生成公钥、源码 zip、`SHA256SUMS` 与所有权标记；脚本只输出到被忽略的本地 `artifacts/`，不写 Git 对象库或远端；
5. 再运行 `build_release_artifacts.py --verify-only`：仅使用仓库公钥复核 `SHA256SUMS` 覆盖范围与每一文件哈希、APK 原生验签、opkg `Packages.sig` 与全部 IPK 负载；任何签名、哈希或索引异常都会在发布前失败；
6. 清理临时私钥后检查发布矩阵：十个架构各自的后端 `.apk`/`.ipk` 共 20 个、两代 LuCI 包、两代各恰好一个 i18n 包、源码 zip 均存在且没有 `-all.apk`/`-all.ipk` 旧式后端；再执行 `sha256sum -c SHA256SUMS` 核对清单覆盖的全部附件；
7. 运行 `.github/scripts/generate_release_notes.py --artifacts-dir artifacts --output release-notes.md` 读取已准备的附件名并生成中文单语 `release-notes.md`（UTF-8、LF）。候选版包版本（如 `1.0.0_rc1`）的说明会显示 GitHub 标签 `v1.0.0-rc1`、包含 Pre-release 声明并提示仍需真实设备验收；正式版号（如 `1.0.0`）则生成正式发布说明。最后由 `softprops/action-gh-release@v3` 创建 GitHub Release：Release 名称只使用标签本身（如 `v1.0.0-rc1`），通过 `body_path` 读取该发布说明，设置 `prerelease` 标记，并上传全部后端包、LuCI/i18n、签名索引、公钥、源码 zip 与 `SHA256SUMS`（`fail_on_unmatched_files: true` 确保清单中的附件全部存在）。上传后附件可通过 `https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/<标签>/<附件>` 下载，也正是 `scripts/install.sh` 的默认来源。

发布说明生成脚本仅使用 Python 标准库，版式对齐参考项目 `zhz8888/dsh-android-emulator-helper` 的中文 Release 半边并**仅使用中文**：正文以 `## <标签> — <一句摘要>` 开篇，接一段概述与候选版声明（仅预发布），随后固定使用五个三级分区——`本版包含`（实际交付能力）、`相较上一版/初始实现的变化`、`安装`（OpenWrt 24.10.x opkg 与 25.12.x apk 的原生验签安装步骤和在线安装器）、`验证`（实际运行的门禁/复核结果与未验证的实机范围）、`发布产物`（后端多架构包、LuCI/i18n、索引、公钥、源码与校验和清单）。不生成英文镜像，也不添加 `---` 双语分隔线。传入 `--artifacts-dir artifacts` 时脚本从真实附件名写出精确的 i18n 包文件名并核对完整发布矩阵，附件缺失或多余时拒绝生成。脚本优先读取 `GIWIFI_PKG_VERSION`、`GIWIFI_PKG_RELEASE`、`GIWIFI_ARCH_LIST` 环境变量（与工作流共享同一组设置，并兼容旧的无前缀变量），未设置时版本与发布号回退到 `openwrt/Makefile`，架构列表回退到内置的受支持架构表。Release 工作流的环境变量统一加 `GIWIFI_` 前缀：通用名 `PKG_VERSION`/`PKG_RELEASE` 会被 OpenWrt SDK 的 make 子进程继承并覆盖 `csstidy` 等第三方包的版本，导致其源码归档文件名与固定哈希错配。本地可直接运行以下命令预览：

```sh
python3 .github/scripts/generate_release_notes.py
```

传入 `--artifacts-dir artifacts --output dist/release-notes.md` 可基于实际发布目录写入说明文件（自动创建父目录，输出 UTF-8 与 LF）；本地没有 `artifacts` 时省略该参数会以通配名展示 i18n 附件。

因此候选版发布可在冻结的 `main` 提交上推送匹配的预发布标签（如 `v1.0.0-rc1`），然后观察 **Actions → Release → Build, sign and publish release** 作业：所有构建、签名、公钥复核与上传均在标签工作流内自动完成，发布后自动标记为 Pre-release。候选版完成真实设备与真实校园网验收并修复全部阻断问题后，再更新版本基线并推送无预发布后缀的正式标签（如 `v1.0.0`）。若作业失败，修复后删除/重建尚未发布的标签或重跑工作流；不要改用提交二进制的方式绕过门禁。源码树与 Git 历史均不应包含 `dist/`、`artifacts/`、私钥或本机临时构建文件；公开的验证公钥仍保留在 `keys/` 并随源码提交。

### 版本同步清单

发版时同步检查以下位置（`test/test_luci_ui.py` 会检查多处一致性，发布工作流也会再次校验）：

| 位置 | 字段 |
|:---|:---|
| `scripts/build.py` | 默认 `PKG_VERSION`（可由同名环境变量覆盖） |
| `openwrt/Makefile` | `PKG_VERSION`、`PKG_RELEASE` |
| `openwrt/luci-app-giwifi-portal/Makefile` | `PKG_VERSION`、`PKG_RELEASE` |
| `openwrt/luci-app-giwifi-portal/htdocs/luci-static/resources/view/network/giwifi.js` | `const VERSION` |
| `scripts/install.sh` | `VERSION`、`RELEASE`、`I18N_VERSION`（按需） |
| `.github/workflows/release.yml` | `PKG_VERSION`、`PKG_RELEASE`；含连字符的标签/版本会发布为 Pre-release |

## 7. 开发约定

- 后端仅使用 Go 标准库，并保持 Go **1.23** 语言/标准库兼容（不要使用 1.24+ 才新增的 API）；CI 会分别以 Go 1.23 与 Go 1.26 运行测试。如需新增依赖需先评估静态构建、体积与 OpenWrt 可维护性；
- 修改协议/解析/调度行为前先补充或更新对应 Go 单测与 Python 端到端回归；`test/test_luci_ui.py` 负责版本、布局与 LuCI 静态约束，`test/test_repository_quality.py` 负责 YAML、拼写与工作流结构约束；
- 保持 CLI 子命令、返回码与 UCI 配置字段向后兼容；变更安装/构建/发布相关文件时同步更新 `docs/`；
- 仓库文本文件统一使用 UTF-8 无 BOM 与 **LF** 换行（由 `.gitattributes` 与 `.editorconfig` 强制；二进制资产在 `.gitattributes` 中标记为 `binary`）；
- 代码注释、文档与提交信息使用简体中文；提交前至少通过 `python3 scripts/build.py check`、相关 Python 回归与 `python test/test_repository_quality.py`。
