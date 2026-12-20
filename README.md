# luci-app-giwifi-portal

面向 OpenWrt 的 GiWiFi 校园网 Web Portal 自动认证插件：路由器登录校园网后，内网设备即可通过共享的 WAN 连接上网。后端使用 Go 静态二进制，带 LuCI 可视化管理、多账号独立认证与多 WAN 原生 ECMP 负载均衡。

## 主要特性

- **自动认证与掉线重登**：轮询在线状态，掉线后自动重新登录；连续失败采用指数退避，并支持热点共享/配额耗尽类提示的长退避。
- **多账号、多 WAN**：每个账号可绑定独立 WAN 设备，分别维护在线状态；支持原生 ECMP 默认路由，多连接总带宽可跨 WAN 聚合。
- **自动换绑**：可选在 Portal 绑定冲突/设备数超限时自动换绑到当前接口 MAC；不会对密码错误、风控或封禁类失败触发换绑。
- **终端标识控制**：支持 Windows / iPad / iPhone / Android 预设 UA 或自定义 UA，并可同步给 UA3F。
- **定时任务**：可按天定时强制重登（账号间随机抖动）或定时重启接口。
- **LuCI 图形管理**：运行状态、账号管理、在线登录/停止、定时设置与认证日志，保存并应用后由 procd 自动重载配置。
- **轻量部署**：后端仅使用 Go 标准库，不依赖 Python/OpenSSL；兼容 OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk），每个目标架构提供独立的 `.ipk` / `.apk` 包，本地/交叉构建由 `scripts/build.sh` 与 `scripts/build.ps1` 双脚本完成（OpenWrt SDK 打包仍使用包内 `Makefile` 配方）。发布维护者可用 `scripts/sign_openwrt.py` 与仓库外私钥完成 APK v3 重签、opkg 索引签名和公钥验签，详见 [构建文档](docs/BUILDING.md#54-软件包签名)。

## 支持环境

- **系统**：OpenWrt 24.10.x（`opkg`，`.ipk` 包）与 OpenWrt 25.12.x（`apk`，`.apk` 包）。安装脚本会自动识别包管理器，选择对应的包格式。
- **运行期依赖**：`ip-full`（原生 ECMP multipath）、`ca-bundle`（HTTPS Portal 证书校验）；标准 rootfs 通常已有，最小固件可能需补装。
- **LuCI 依赖**：`luci-base`、`luci-mod-network`、`giwifi-portal`（由界面包自动声明）。

后端是架构相关的静态二进制，当前发布矩阵如下；其他架构需自行交叉编译或通过 SDK 构建：

| OpenWrt `ARCH_PACKAGES`    | Go 目标      | 额外变量               |
| :--------------------------- | :----------- | :--------------------- |
| `x86_64`                   | `amd64`    | —                     |
| `aarch64_generic`          | `arm64`    | —                     |
| `arm_cortex-a7_neon-vfpv4` | `arm`      | `GOARM=7`            |
| `mipsel_24kc`              | `mipsle`   | `GOMIPS=softfloat`   |
| `mips64el_mips64r2`        | `mips64le` | `GOMIPS64=hardfloat` |

用 `cat /etc/openwrt_release`（查看 `DISTRIB_ARCH`）或 `cat /etc/apk/arch` 确认设备架构；24.10 也可使用 `opkg print-architecture`。LuCI 界面包与翻译包为 `noarch`，所有架构通用。

## 快速开始

### 1. 安装

**方式 A：下载 Release 发布包（推荐）**

从 [Releases](https://github.com/zhz8888/luci-app-giwifi-portal/releases) 下载与设备架构、OpenWrt 版本匹配的发布包：

- **OpenWrt 25.12.x（apk）**：`giwifi-portal-1.0.0-r1-<ARCH>.apk`、`luci-app-giwifi-portal-1.0.0-r1.apk`、`luci-i18n-giwifi-*.apk`
- **OpenWrt 24.10.x（opkg）**：`giwifi-portal-1.0.0-r1-<ARCH>.ipk`、`luci-app-giwifi-portal-1.0.0-r1.ipk`、`luci-i18n-giwifi-*.ipk`

```sh
# OpenWrt 25.12.x（apk），以 aarch64_generic 为例；请替换为设备实际架构
apk add --allow-untrusted \
  giwifi-portal-1.0.0-r1-aarch64_generic.apk \
  luci-app-giwifi-portal-1.0.0-r1.apk \
  luci-i18n-giwifi-*.apk

# OpenWrt 24.10.x（opkg），以 aarch64_generic 为例
opkg install \
  ./giwifi-portal-1.0.0-r1-aarch64_generic.ipk \
  ./luci-app-giwifi-portal-1.0.0-r1.ipk \
  ./luci-i18n-giwifi-*.ipk
```

> 这些包不在官方 OpenWrt 软件源中：apk 系统安装时需 `--allow-untrusted`。如果当前尚无对应版本或格式的 Release 产物，请使用方式 B，或按 [构建文档](docs/BUILDING.md) 自行构建后手动安装。

**方式 B：在线安装脚本**

`scripts/install.sh` 会自动识别包管理器（24.10 使用 `opkg`/`.ipk`，25.12 使用 `apk`/`.apk`）与设备架构，并从 GitHub 原始内容地址的 `artifacts/` 目录（直连失败时回退到 `https://gh-proxy.com/` 加速链接）下载对应安装包。**使用前请确认目标分支或标签下已有对应版本、架构与包格式的 `artifacts/` 产物**：

```sh
# 直连 GitHub
wget -qO- https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh

# 使用 GitHub 加速前缀 https://gh-proxy.com/
wget -qO- 'https://gh-proxy.com/https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh' | sh
```

可选通过 `GIWIFI_REF`（分支/标签）、`GIWIFI_ARCH`（强制架构）、`GIWIFI_BASE`（镜像前缀）覆盖默认行为；脚本在直连失败时会自动回退到 `https://gh-proxy.com/`；若 `artifacts/SHA256SUMS` 存在会进行校验。

**方式 C：手动安装（离线/自编译）**

仓库 `scripts/` **仅保留在线安装脚本 `install.sh`**，不再提供本地安装脚本。离线环境或部署自编译产物时，请使用 Release 下载或按 [构建文档](docs/BUILDING.md) 自行打包，再在路由器上通过 `apk add --allow-untrusted`（25.12）或 `opkg install`（24.10）安装匹配版本、架构的 `.apk` / `.ipk`（同时安装 LuCI 与中文翻译包）。静态 ELF 的手动部署步骤见 [安装、配置与使用](docs/CONFIGURATION.md#2-安装)。镜像用法、在线安装可选变量与安装后检查同样见该文档。

### 2. 配置账号

推荐在 LuCI 中进入 **网络 → GiWiFi 认证**，打开全局开关，添加账号并选择绑定的 WAN 设备，点击 **保存并应用**。

也可以直接编辑 `/etc/config/giwifi-portal`，最小示例如下（完整选项见 [配置参考](docs/CONFIGURATION.md#3-uci-配置参考)）：

```sh
config giwifi 'main'
	option enabled '1'
	option base_url 'http://10.189.1.3'
	option ecmp_enabled '1'

config account 'campus'
	option enabled '1'
	option interface 'wan'          # Linux 网卡名，例如 wan / eth0 / mwan1
	option username 'YOUR_USERNAME'
	option password 'YOUR_PASSWORD'
	option device_type 'windows'
```

保存后重启服务使配置生效：`/etc/init.d/giwifi-portal restart`。日志可用 `logread -f | grep giwifi-portal` 或 `/usr/bin/giwifi-portal log` 查看。

### 3. 常用命令

| 命令                            | 作用                                                 |
| :------------------------------ | :--------------------------------------------------- |
| `giwifi-portal login [标识]`  | 登录全部或指定账号（标识可为段名、用户名或绑定接口） |
| `giwifi-portal logout [标识]` | 注销全部或指定账号                                   |
| `giwifi-portal status`        | 查看各账号在线状态与在线时长                         |
| `giwifi-portal check`         | 在线检查：0=全部在线，1=存在掉线，2=查询异常         |
| `giwifi-portal log`           | 查看最近认证日志（最新在上，最多 50 条）             |
| `giwifi-portal check-config`  | 检查重复接口绑定：0=通过，1=冲突                     |
| `giwifi-portal run`           | 常驻监控循环（由 procd 启动）                        |

## 多 WAN 与原生 ECMP

启用多个账号并绑定不同 WAN 后，`giwifi-policy` 会根据已启用的健康接口生成一条带多个 nexthop 的原生 ECMP 默认路由；账号认证请求通过 `SO_BINDTODEVICE` 与源 IPv4 绑定各自接口发出。该方案**不使用 mwan3**，启用多 WAN 前请停用 mwan3，并确保已安装 `ip-full`、内核支持 multipath 且接口已获得 IPv4 与可用网关。

ECMP 按连接做哈希，因此多连接下载可以叠加总带宽，但单个 TCP 连接仍只使用一条 WAN。开关为 `main.ecmp_enabled`（默认开启），权重为账号 `weight`（1～100）。详细说明与排障见 [配置文档](docs/CONFIGURATION.md#6-原生-ecmp-多-wan-使用说明) 和 [排障指南](docs/TROUBLESHOOTING.md#3-ecmp-与多-wan-问题)。

## 文档

| 文档                                           | 内容                                                                        |
| :--------------------------------------------- | :-------------------------------------------------------------------------- |
| [架构与工作原理](docs/ARCHITECTURE.md)          | 组件职责、认证与在线查询流程、调度/退避、ECMP 策略原理                      |
| [安装、配置与使用](docs/CONFIGURATION.md)       | 安装方式、架构、UCI 配置项、LuCI 功能、CLI、ECMP 使用与升级卸载             |
| [构建、测试与发布](docs/BUILDING.md)            | shell 与 PowerShell 7 双构建脚本、测试、CI、OpenWrt SDK 打包与 Release 流程 |
| [故障排查、安全与限制](docs/TROUBLESHOOTING.md) | 常见故障、日志诊断、安全实践、已知限制与上游参考说明                        |

## 开发与测试

环境要求：Go 1.23+（CI 同时验证 Go 1.23 与 1.26，对应 OpenWrt 24.10 与 25.12 的工具链基线）；POSIX `sh` 或 PowerShell 7+（两套构建脚本行为等价，任选其一）；Python 3 用于回归测试、仓库质量检查、发布说明生成与 OpenWrt 软件包签名；完整的 OpenWrt 软件包构建校验需要 Linux x86_64 SDK 环境，软件包签名另需 SDK 主机工具 apk-tools 3.x（APK）和 usign（opkg）。

```sh
python -m pip install -r requirements-dev.txt   # YAML、拼写等质量检查的开发依赖（仅开发/CI）
sh scripts/build.sh check                  # 只读检查：gofmt、go vet、go test
sh scripts/build.sh build                  # 构建当前平台二进制到 dist/
pwsh scripts/build.ps1 check               # PowerShell 7 等价脚本（Windows/Linux/macOS）
pwsh scripts/build.ps1 build
python test/test_luci_ui.py                # LuCI 布局/版本/i18n/双版本兼容静态检查
python test/test_repository_quality.py    # YAML 语法/格式、拼写、工作流结构与开发依赖检查
python test/test_openwrt_signing.py        # 软件包签名工具单元测试（真实产物集成测试按环境变量启用）
GIWIFI_PORTAL_BIN="$PWD/dist/giwifi-portal" python test/test_openwrt_auth.py
# Linux x86_64 可选：在真实官方 SDK 中完整构建并校验 ipk/apk（首次较慢，详见构建文档）
python3 .github/scripts/test_openwrt_packages.py --version 24.10.8
```

交叉编译示例（例如 ARM64 静态 ELF；PowerShell 写法为设置同名 `$env:GOOS`、`$env:GOARCH`、`$env:OUT` 后运行 `pwsh scripts/build.ps1 build`）：

```sh
GOOS=linux GOARCH=arm64 OUT=dist/giwifi-portal-linux-arm64 sh scripts/build.sh build
```

构建脚本环境变量、各架构交叉编译、OpenWrt SDK 打包、CI 矩阵和发布校验详见 [构建、测试与发布](docs/BUILDING.md)。项目仅使用 Go 标准库；Python 回归测试与 Release 发布说明生成脚本仅使用 Python 标准库（`pytest` 为可选的测试运行器），仓库质量检查的第三方工具固定于 `requirements-dev.txt` 且不进入运行时；请勿提交 `dist/`、本地配置、真实账号凭据或测试抓包数据。

## 贡献

欢迎提交 Issue 与 Pull Request。参与贡献前请：

1. 将改动范围保持一致，遵循现有 Go/LuCI 代码风格与中文注释约定；文本文件统一使用 LF 换行（由 `.gitattributes` 强制）；
2. 为行为变更补充或更新对应测试，并至少运行 `sh scripts/build.sh check`（或 `pwsh scripts/build.ps1 check`）、相关 Python 回归与 `python test/test_repository_quality.py`；
3. 变更配置字段、CLI、打包或发布流程时同步更新 `docs/` 文档；
4. 提交信息建议使用 Conventional Commits（如 `fix(portal): ...`、`docs: ...`）。

## 安全提示

- GiWiFi Portal 交互基于明文 HTTP，表单 AES 密钥是前端公开的固定协议值，并非传输加密；请仅在本人或已获授权的账号及合规的校园网环境中使用，遵守学校网络管理规定。
- 账号密码以明文存储在 `/etc/config/giwifi-portal` 中，请限制路由器管理访问权限，不要公开配置文件、备份或日志。使用 HTTPS `base_url` 时后端会按 `ca-bundle` 校验证书链与主机名。
- 发现安全问题时请勿在公开 Issue 中粘贴真实凭据、Cookie 或完整抓包；请脱敏后反馈或通过 GitHub 私密漏洞报告联系维护者。更多说明见 [安全说明](docs/TROUBLESHOOTING.md#6-安全说明)。

## 许可证

本项目采用 MIT 许可证，版权归项目作者 **zhz8888** 所有，详见 [LICENSE](LICENSE)。许可证中保留了上游原始参考项目 `openwrt-giwifi`（`Copyright (c) 2026 xGiWifi`）与目录/构建参考项目 UA3F（`Copyright (C) 2007 Free Software Foundation, Inc.`）的版权声明。

## Credits

- [shihao618/openwrt-giwifi](https://github.com/shihao618/openwrt-giwifi)：**上游原始参考项目**，提供了 GiWiFi Web Portal 自动认证协议流程、早期 Python 实现与 UCI/CLI 行为参考；本项目在其基础上重构为 Go 实现，并保留其版权声明。
- [SunBK201/UA3F](https://github.com/SunBK201/UA3F)：目录布局、OpenWrt 打包与构建思路的参考；感谢上游作者的公开工作。
