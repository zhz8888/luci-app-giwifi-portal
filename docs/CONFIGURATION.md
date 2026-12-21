# 安装、配置与使用

本文覆盖 OpenWrt 上的安装方式、LuCI 界面、UCI 配置参考、CLI 子命令、原生 ECMP 使用与升级卸载。架构原理见 [ARCHITECTURE.md](ARCHITECTURE.md)。

> 上游原始参考项目：[shihao618/openwrt-giwifi](https://github.com/shihao618/openwrt-giwifi)。本项目在协议、UCI 配置与 CLI 行为上参考该项目；该参考项目不是本项目的旧版本回退方案，本仓库不提供旧版本回退包或回退流程。

## 1. 适用环境与依赖

- **系统与包管理**：兼容 OpenWrt **24.10.x**（`opkg`，`.ipk` 包）与 **25.12.x**（`apk`，`.apk` 包）。当前安装脚本、软件包元数据和发布流程同时覆盖两代版本，脚本会自动识别设备上的包管理器并选择对应格式。
- **后端**：`giwifi-portal` 是 Go 静态二进制（`CGO_ENABLED=0`、`GOOS=linux`），Go 语言基线为 1.23（同时兼容 OpenWrt 24.10 的 Go 1.23 工具链与 25.12 的 Go 1.26 工具链），无需 Python、OpenSSL 或解释器。
- **后端运行期依赖**：
  - `ip-full`：提供支持 multipath/ECMP 的 `ip` 命令（BusyBox 自带 `ip` 不支持）；
  - `ca-bundle`：HTTPS Portal 的标准证书信任库（标准 rootfs 通常已包含，最小固件可能需补装）。
- **LuCI 界面依赖**：`luci-base`、`luci-mod-network` 与 `giwifi-portal`，由 `luci-app-giwifi-portal` 包自动声明。

### 支持架构

Go 静态二进制必须按目标架构编译，因此**每个受支持架构、每种包格式单独一个 `giwifi-portal` 架构包**（24.10.x 为 `.ipk`，25.12.x 为 `.apk`）；LuCI 与翻译包为 `noarch`。

| OpenWrt `ARCH_PACKAGES` | Go 目标 | 额外变量 | 说明 |
|:---|:---|:---|:---|
| `x86_64` | `GOARCH=amd64` | — | amd64 v1 基线 |
| `aarch64_generic` | `GOARCH=arm64` | — | ARMv8.0 基线（Cortex-A53 及以上） |
| `arm_cortex-a7_neon-vfpv4` | `GOARCH=arm` | `GOARM=7` | 32 位 ARMv7 + NEON/VFPv4 |
| `mipsel_24kc` | `GOARCH=mipsle` | `GOMIPS=softfloat` | MIPS 24Kc 小端，无 FPU |
| `mips64el_mips64r2` | `GOARCH=mips64le` | `GOMIPS64=hardfloat` | MIPS64r2 小端，带 FPU |

用 `cat /etc/openwrt_release`（查看 `DISTRIB_ARCH`）、`cat /etc/apk/arch`（25.12）或 `opkg print-architecture`（24.10）确认设备架构。不在上表的架构没有预编译包，可在对应架构、对应版本（24.10.x 或 25.12.x）的 OpenWrt SDK 中自行构建，或按 [BUILDING.md](BUILDING.md) 交叉编译静态 ELF 后按下方「方式三」手动部署。

## 2. 安装

### 方式一：安装 GitHub Release 发布包（推荐）

从 [Releases](https://github.com/zhz8888/luci-app-giwifi-portal/releases) 下载与设备架构、OpenWrt 版本匹配的发布包：

- **OpenWrt 25.12.x（apk）**：`giwifi-portal-<版本>-r<发布号>-<ARCH_PACKAGES>.apk`、`luci-app-giwifi-portal-<版本>-r<发布号>.apk`、`luci-i18n-giwifi-*.apk`
- **OpenWrt 24.10.x（opkg）**：`giwifi-portal-<版本>-r<发布号>-<ARCH_PACKAGES>.ipk`、`luci-app-giwifi-portal-<版本>-r<发布号>.ipk`、`luci-i18n-giwifi-*.ipk`

以 `1.0.0-r1`、`aarch64_generic` 为例：

```sh
# OpenWrt 25.12.x（apk）
cat /etc/apk/arch          # 确认架构，例如 aarch64_generic
apk add --allow-untrusted \
  giwifi-portal-1.0.0-r1-aarch64_generic.apk \
  luci-app-giwifi-portal-1.0.0-r1.apk \
  luci-i18n-giwifi-*.apk   # 简体中文界面；只需英文界面时可省略

# OpenWrt 24.10.x（opkg）
cat /etc/openwrt_release   # 查看 DISTRIB_ARCH
opkg install \
  ./giwifi-portal-1.0.0-r1-aarch64_generic.ipk \
  ./luci-app-giwifi-portal-1.0.0-r1.ipk \
  ./luci-i18n-giwifi-*.ipk
```

> 发布包不在官方 OpenWrt 软件源中：apk 系统安装时需 `--allow-untrusted`，opkg 系统可直接安装本地 `.ipk`（本地文件名前加 `./`）。若仓库尚未发布对应版本、架构或格式的产物，请从源码构建（见 [BUILDING.md](BUILDING.md)）。安装前可核对 Release 附带的 `SHA256SUMS`。

### 方式二：在线安装脚本

`scripts/install.sh` 同时支持 OpenWrt **24.10.x（opkg）**与 **25.12.x（apk）**：自动识别包管理器与设备架构，从 GitHub 原始内容地址的 `artifacts/` 目录（直连失败时自动回退到 `https://gh-proxy.com/` 加速链接，或使用 `GIWIFI_BASE` 指定镜像）下载对应格式的 `.ipk` 或 `.apk` 后端、LuCI 与中文翻译包，并分别调用 `opkg install` 或 `apk add`。**使用前需确认所选 Git 分支/标签的仓库中已有对应版本、架构与包格式的 `artifacts/` 产物**：

```sh
wget -qO- https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh
```

或：

```sh
curl -fsSL https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh
```

如无法直连 GitHub，请使用 GitHub 加速前缀 `https://gh-proxy.com/`：

```sh
wget -qO- 'https://gh-proxy.com/https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh' | sh
```

可选覆盖变量：

| 变量 | 说明 |
|:---|:---|
| `GIWIFI_REF` | 指定使用哪个 git 分支或标签的 `artifacts/`（默认 `main`） |
| `GIWIFI_BASE` | 指定包含 apk/ipk 文件的镜像/自定义下载前缀 |
| `GIWIFI_I18N_VERSION` | 覆盖中文翻译包版本（默认使用脚本内置版本） |
| `GIWIFI_ARCH` | 强制指定 OpenWrt `ARCH_PACKAGES` 值，跳过自动识别 |
| `GIWIFI_REPO` | 覆盖 GitHub 仓库（默认 `zhz8888/luci-app-giwifi-portal`） |
| `GIWIFI_VERSION` / `GIWIFI_RELEASE` | 覆盖脚本内置的包版本/发布号 |

脚本在直连失败时会自动回退到 GitHub 加速链接 `https://gh-proxy.com/` 下载安装包；若产物目录存在 `SHA256SUMS`，会逐项校验。未知架构会打印支持表并失败。执行前建议先下载并阅读脚本内容，**使用第三方加速服务时请自行确认其可信度**。

如果出现：

```text
SSL error: error:00000005:lib(0)::reason(5)
```

通常是 `raw.githubusercontent.com` 被当前网络阻断。可下载发布包手动安装，或改用 GitHub 加速前缀 `https://gh-proxy.com/`（请自行确认第三方加速服务可信）：

```sh
wget -qO- 'https://gh-proxy.com/https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh' \
  | GIWIFI_BASE='https://gh-proxy.com/https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/artifacts' sh
```

### 方式三：手动安装（离线/自编译）

仓库 `scripts/` 仅保留在线安装脚本 `install.sh`，不再提供本地/离线安装脚本。离线或使用自编译产物时请手动部署：

1. **使用软件包（推荐）**：从 Release 获取或按 [BUILDING.md](BUILDING.md) 自行构建与系统版本、架构匹配的 `.apk`/`.ipk`，以及同格式的 LuCI 界面包与 `luci-i18n-giwifi-zh-cn` 翻译包（若需要中文）；将文件复制到路由器后执行：

   ```sh
   # OpenWrt 25.12.x（apk）
   apk add --allow-untrusted ./giwifi-portal-1.0.0-r1-aarch64_generic.apk \
     ./luci-app-giwifi-portal-1.0.0-r1.apk ./luci-i18n-giwifi-*.apk

   # OpenWrt 24.10.x（opkg）
   opkg install ./giwifi-portal-1.0.0-r1-aarch64_generic.ipk \
     ./luci-app-giwifi-portal-1.0.0-r1.ipk ./luci-i18n-giwifi-*.ipk
   ```

   软件包会声明并安装 `ip-full`、`ca-bundle`、LuCI 依赖并部署服务/配置文件；请确保路由器软件源可用。

2. **仅使用交叉编译的静态 ELF**：按 [BUILDING.md](BUILDING.md) 构建匹配架构的静态 ELF 后，手动复制到 [ARCHITECTURE.md](ARCHITECTURE.md#6-日志与运行文件) 列出的路径：`/usr/bin/giwifi-portal`（0755）、`/etc/init.d/giwifi-portal`、`/usr/sbin/giwifi-policy`、`/etc/hotplug.d/iface/90-giwifi-policy`、`/etc/sysctl.d/99-giwifi-ecmp.conf`、`/etc/config/giwifi-portal`，以及 LuCI 视图/图标/菜单/ACL 文件；预先安装 `ip-full` 与 `ca-bundle`，然后执行 `/etc/init.d/giwifi-portal enable && /etc/init.d/giwifi-portal start`。该方式不会自动配置账号，也不会编译 `.po` 翻译文件，需要中文界面时请另装 `luci-i18n-giwifi-zh-cn` 包。

### 安装后检查

```sh
logread -f | grep giwifi-portal       # 查看 procd/守护日志
/usr/bin/giwifi-portal status         # 各账号在线状态与时长
/usr/bin/giwifi-portal log            # 最近认证日志（最新在上）
```

LuCI 菜单位于 **网络 → GiWiFi 认证**。若安装后菜单未出现，重启 Web 服务：`/etc/init.d/uhttpd restart`（必要时 `/etc/init.d/rpcd restart` 或重启路由器）。

## 3. UCI 配置参考

配置文件为 `/etc/config/giwifi-portal`，默认模板见 `configs/giwifi-portal`。`main` 段控制全局行为，每个 `account` 段对应一个账号；`config status 'status'` 与 `config log 'log'` 是 LuCI 页面使用的空占位段，无配置项。

### `main` 全局段

| 选项 | 类型/取值 | 默认 | 说明 |
|:---|:---|:---|:---|
| `enabled` | 布尔 `0/1` | `0` | 是否启用守护进程；新装默认不启动 |
| `base_url` | URL 字符串 | `http://10.189.1.3` | Portal 基地址；末尾 `/` 会被去除 |
| `interval` | 整数秒 | `30` | 正常轮询间隔；小于 10 按 10 处理，每次附加 0～20% 随机抖动 |
| `iface_restart_enabled` | 布尔 | `0` | 是否每日定时重启账号绑定接口 |
| `iface_restart_time` | `HH:MM` | `04:00` | 每日接口重启时间（本地时间） |
| `relogin_enabled` | 布尔 | `0` | 是否每日定时强制所有启用账号重登 |
| `relogin_time` | `HH:MM` | `04:30` | 每日定时重登时间 |
| `relogin_jitter` | 整数秒 | `8` | 账号间随机延迟上限，钳位到 `0..300` |
| `ua3f_sync_ua` | 字符串 | 空 | 同步给 UA3F 的终端类型；空表示不修改 |
| `ecmp_enabled` | 布尔 | `1` | 是否按健康账号接口自动构建原生 ECMP 默认路由；仅显式假值关闭 |

### `account` 账号段

可配置多个账号段（`config account '名称'` 或 LuCI 创建的匿名段）。默认值见 `internal/config/config.go`：

| 选项 | 类型/取值 | 默认 | 说明 |
|:---|:---|:---|:---|
| `enabled` | 布尔 | `1` | 是否启用该账号（账号级默认启用，但全局 `main.enabled` 默认关闭） |
| `interface` | Linux 网卡名 | 空 | 认证请求绑定出口的**网络设备名**（如 `wan`、`eth0`、`mwan1`），不是 UCI interface 段名；空表示走系统默认路由。非空时同接口仅允许一个账号绑定 |
| `username` | 字符串 | 空 | 校园网账号；用户名或密码为空时该账号被跳过 |
| `password` | 字符串 | 空 | 校园网密码，明文保存在 UCI 中 |
| `device_type` | `windows` / `ipad` / `iphone` / `android` | `windows` | 终端 UA 预设；未知值回退 Windows |
| `device_ua` | 字符串 | 空 | 自定义 User-Agent；非空时优先于 `device_type` |
| `auto_rebind` | 布尔 | `0` | 绑定冲突/设备数超限时自动换绑当前接口 MAC |
| `weight` | 整数 `1..100` | `1` | 启用 ECMP 时该账号绑定接口的路由权重；越界会被钳位/回退 |

最小示例：

```sh
config giwifi 'main'
	option enabled '1'
	option base_url 'http://10.189.1.3'
	option interval '30'
	option ecmp_enabled '1'

config account 'campus'
	option enabled '1'
	option interface 'wan'
	option username 'YOUR_USERNAME'
	option password 'YOUR_PASSWORD'
	option device_type 'windows'
	option auto_rebind '0'
```

修改后推荐在 LuCI 点击 **保存并应用**；procd 会触发 `/etc/init.d/giwifi-portal reload`。命令行操作会读取当前 UCI 配置。运行中实例的账号集合与开关在启动时加载，修改后建议重启服务：`/etc/init.d/giwifi-portal restart`。

## 4. LuCI 界面

安装 `luci-app-giwifi-portal` 后，在 LuCI 的 **网络 → GiWiFi 认证** 中管理：

- **运行状态**：插件版本、守护进程状态、全局开关、各账号在线状态与在线时长；
- **设置**：全局开关、Portal 地址、轮询间隔、原生 ECMP 开关、定时重启接口、定时强制重登、UA3F UA 同步；
- **账号**：账号列表展示绑定接口、用户名、终端类型与状态；支持添加/编辑/删除/启用或停用，以及行内 **登录**（在线时强制注销并重登）；
- **日志**：查看最近认证日志；
- **绑定接口选择**：下拉框列出 WAN 防火墙区域内的网络设备（不要求区域名必须叫 `wan`）；
- **保存与生效**：**保存** 仅提交配置；**保存并应用** 触发 procd reload，按新配置重启守护进程并尝试同步 UA3F UA；
- **界面语言**：视图使用英文 msgid，简体中文由 `po/zh_Hans/giwifi.po` 提供；英文环境显示英文。

## 5. 命令行用法

路由器上的后端位于 `/usr/bin/giwifi-portal`（默认不指定子命令等同 `run`）：

```sh
/usr/bin/giwifi-portal login [标识]       # 登录一次；标识可为 UCI 段名、用户名或绑定接口，省略=全部启用账号
/usr/bin/giwifi-portal logout [标识]      # 注销下线（同上）
/usr/bin/giwifi-portal status             # 显示各账号在线状态与在线时长
/usr/bin/giwifi-portal check              # 在线检查：0=全部在线，1=存在掉线/无账号，2=查询异常
/usr/bin/giwifi-portal log                # 查看最近认证日志（最新在上，最多 50 条）
/usr/bin/giwifi-portal sync-ua3f          # 将 main.ua3f_sync_ua 同步给已安装的 UA3F
/usr/bin/giwifi-portal check-config       # 检查重复接口绑定：0=通过，1=存在冲突
/usr/bin/giwifi-portal run                # procd 使用的常驻监控循环
/usr/bin/giwifi-portal --version          # 显示 giwifi-portal 1.0.0（亦支持 version/-version/-v）
```

- 未知子命令输出用法并返回退出码 `2`；
- `login`/`logout` 成功返回 `0`，业务失败返回非零；`logout` 对异常返回 `2`；
- 守护进程运行时，`login` 对已在线账号会排入强制重登队列，由对应账号监控协程处理；
- 账号标识优先按 UCI 段内部名匹配，其次用户名、绑定接口等（兼容 LuCI 匿名段）。

## 6. 原生 ECMP 多 WAN 使用说明

1. 至少两个账号分别绑定不同的 WAN 网络设备，并确保各接口已取得全局 IPv4 地址与可用网关；
2. 保持 `main.ecmp_enabled=1`；权重通过账号 `weight` 调整（1～100，默认 1）；
3. **停用 mwan3**：策略路由/fwmark 与原生 ECMP 冲突；检测到 mwan3 进程时本插件会跳过 ECMP；
4. 确保已安装 `ip-full`；`giwifi-policy` 在自有 ECMP 路由生效期间会自动设置 `net.ipv4.fib_multipath_hash_policy=1`，cleanup 或降到单 WAN 时恢复原值；
5. 保存并应用后由 hotplug/init/policy 脚本自动重建路由。

说明：

- ECMP 按 L4 哈希将**不同连接**分摊到多个 WAN，多连接下载可叠加总带宽；单个 TCP 连接仍固定走一条 WAN；
- `giwifi-policy` 只清理本插件生成的多路径默认路由，不删除 netifd 的普通默认路由；
- UA3F/TPROXY 的出站流量自动使用 main 表 ECMP，不再需要旧的 UA3F fwmark 旁路或每账号源地址规则；
- 详细排障见 [TROUBLESHOOTING.md](TROUBLESHOOTING.md#3-ecmp-与多-wan-问题)。

## 7. 升级与卸载

### 升级/卸载

`/etc/config/giwifi-portal` 已声明为 `conffiles`，`apk`（25.12）与 `opkg`（24.10）升级都不会覆盖配置；升级后若原先已启用且存在账号，会自动重建启用状态并重启服务。卸载前会先停止并禁用服务。手动卸载：

```sh
/etc/init.d/giwifi-portal stop
/etc/init.d/giwifi-portal disable
# OpenWrt 25.12（apk）
apk del giwifi-portal luci-app-giwifi-portal luci-i18n-giwifi-zh-cn  # 按实际安装的包名替换
# OpenWrt 24.10（opkg）
opkg remove giwifi-portal luci-app-giwifi-portal luci-i18n-giwifi-zh-cn
```

如需彻底清除配置：`rm -f /etc/config/giwifi-portal`。
