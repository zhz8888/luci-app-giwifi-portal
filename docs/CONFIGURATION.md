# 安装、配置与使用

本文覆盖 OpenWrt 上的安装方式、LuCI 界面、UCI 配置参考、CLI 子命令、插件内 WiFi 上联管理、原生 ECMP 使用与升级卸载。架构原理见 [ARCHITECTURE.md](ARCHITECTURE.md)。

> **候选版提示**：当前候选版的 GitHub 标签为 `v1.0.0-rc1`，OpenWrt 包版本为 `1.0.0_rc1-r1`（APK 规范要求候选标识使用下划线），不是正式稳定版。文中的包名与安装器默认值均对应当前候选版；正式版发布后请按实际版本标签替换。

> 上游原始参考项目：[shihao618/openwrt-giwifi](https://github.com/shihao618/openwrt-giwifi)。本项目在协议、UCI 配置与 CLI 行为上参考该项目；该参考项目不是本项目的旧版本回退方案，本仓库不提供旧版本回退包或回退流程。

## 1. 适用环境与依赖

- **系统与包管理**：兼容 OpenWrt **24.10.x**（`opkg`，`.ipk` 包）与 **25.12.x**（`apk`，`.apk` 包）。当前安装脚本、软件包元数据和发布流程同时覆盖两代版本，脚本会自动识别设备上的包管理器并选择对应格式。
- **后端**：`giwifi-portal` 是 Go 静态二进制（`CGO_ENABLED=0`、`GOOS=linux`），Go 语言基线为 1.23（同时兼容 OpenWrt 24.10 的 Go 1.23 工具链与 25.12 的 Go 1.26 工具链），无需 Python、OpenSSL 或解释器。
- **后端运行期依赖**：
  - `ip-full`：提供支持 multipath/ECMP 的 `ip` 命令（BusyBox 自带 `ip` 不支持）；
  - `ca-bundle`：HTTPS Portal 的标准证书信任库（标准 rootfs 通常已包含，最小固件可能需补装）；
  - **WiFi 上联管理**：使用 OpenWrt 基础组件 `uci`、`ubus` 与 netifd 的 `ifup`/`ifdown`/`wifi reload`；策略脚本优先用 `jsonfilter` 解析 netifd 的 `l3_device`，缺失时回退读取 ubus 文本输出。缺少无线扫描/信号查询能力时 `wifi scan` 或状态中的信号字段会返回/保持不可用，不会伪造结果。本插件不硬依赖特定 `wpad-*` 变体，能否使用 WPA2/WPA3 取决于设备无线栈。
- **LuCI 界面依赖**：`luci-base`、`luci-mod-network` 与 `giwifi-portal`，由 `luci-app-giwifi-portal` 包自动声明。

### 支持架构

Go 静态二进制必须按目标架构编译，因此**每个受支持架构、每种包格式单独一个 `giwifi-portal` 架构包**（24.10.x 为 `.ipk`，25.12.x 为 `.apk`）；LuCI 与翻译包为 `noarch`。

| OpenWrt `ARCH_PACKAGES` | Go 目标 | 额外变量 | 说明 |
|:---|:---|:---|:---|
| `x86_64` | `GOARCH=amd64` | — | amd64 v1 基线 |
| `aarch64_generic` | `GOARCH=arm64` | — | ARMv8.0 基线 |
| `aarch64_cortex-a53` | `GOARCH=arm64` | — | Cortex-A53 / ARMv8.0 |
| `aarch64_cortex-a72` | `GOARCH=arm64` | — | Cortex-A72 / ARMv8.0 |
| `aarch64_cortex-a76` | `GOARCH=arm64` | `GOARM64=v8.2` | Cortex-A76 / ARMv8.2 |
| `arm_cortex-a7_neon-vfpv4` | `GOARCH=arm` | `GOARM=7` | 32 位 ARMv7 + NEON/VFPv4 |
| `arm_cortex-a9_vfpv3-d16` | `GOARCH=arm` | `GOARM=7` | 32 位 ARMv7 + VFPv3-D16 |
| `arm_cortex-a15_neon-vfpv4` | `GOARCH=arm` | `GOARM=7` | 32 位 ARMv7 + NEON/VFPv4 |
| `mips_24kc` | `GOARCH=mips` | `GOMIPS=softfloat` | MIPS 24Kc 大端，无 FPU |
| `mipsel_24kc` | `GOARCH=mipsle` | `GOMIPS=softfloat` | MIPS 24Kc 小端，无 FPU |

用 `cat /etc/openwrt_release`（查看 `DISTRIB_ARCH`）、`cat /etc/apk/arch`（25.12）或 `opkg print-architecture`（24.10）确认设备架构。不在上表的架构没有预编译包，可在对应架构、对应版本（24.10.x 或 25.12.x）的 OpenWrt SDK 中自行构建，或按 [BUILDING.md](BUILDING.md) 交叉编译静态 ELF 后按下方「方式三」手动部署。

## 2. 安装

### 方式一：安装 GitHub Release 发布包（推荐）

从 [Releases](https://github.com/zhz8888/luci-app-giwifi-portal/releases) 下载与设备架构、OpenWrt 版本匹配的发布包：

- **OpenWrt 25.12.x（apk）**：`giwifi-portal-<版本>-r<发布号>-<ARCH_PACKAGES>.apk`、`luci-app-giwifi-portal-<版本>-r<发布号>.apk`、`luci-i18n-giwifi-portal-zh-cn-<PO版本>.apk`
- **OpenWrt 24.10.x（opkg）**：`giwifi-portal_<版本>-r<发布号>_<ARCH_PACKAGES>.ipk`、`luci-app-giwifi-portal_<版本>-r<发布号>_all.ipk`、`luci-i18n-giwifi-portal-zh-cn_<PO版本>_all.ipk`

以 `1.0.0_rc1-r1`、`aarch64_generic` 为例：

```sh
# OpenWrt 25.12.x（apk）
cat /etc/apk/arch          # 确认架构，例如 aarch64_generic
mkdir -p /etc/apk/keys
cp ./giwifi-apk-public-key.pem /etc/apk/keys/giwifi-portal.pem
apk add \
  ./giwifi-portal-1.0.0_rc1-r1-aarch64_generic.apk \
  ./luci-app-giwifi-portal-1.0.0_rc1-r1.apk \
  ./luci-i18n-giwifi-*.apk   # 简体中文界面；只需英文界面时可省略

# OpenWrt 24.10.x（opkg）
cat /etc/openwrt_release   # 查看 DISTRIB_ARCH
usign -V -m ./Packages -p ./giwifi-opkg-key-build.pub -x ./Packages.sig
opkg install \
  ./giwifi-portal_1.0.0_rc1-r1_aarch64_generic.ipk \
  ./luci-app-giwifi-portal_1.0.0_rc1-r1_all.ipk \
  ./luci-i18n-giwifi-*.ipk
```

> Release 发布包不在官方 OpenWrt 软件源中，但已由项目密钥原生签名：APK 导入随发布提供的 `giwifi-apk-public-key.pem` 后由 `apk` 校验，无需 `--allow-untrusted`；opkg 需使用 `usign` 与 `giwifi-opkg-key-build.pub` 验证 `Packages.sig`（建议同时核对 `usign -F -p` 指纹），并确认所装 IPK 的大小与 SHA256 与已签 `Packages` 索引一致。若路由器尚无 `usign`，先执行 `opkg update && opkg install usign`。若仓库尚未发布完整签名产物，请从源码构建（见 [BUILDING.md](BUILDING.md)）。下载后可先执行 `sha256sum -c SHA256SUMS`。

### 方式二：在线安装脚本

`scripts/install.sh` 同时支持 OpenWrt **24.10.x（opkg）**与 **25.12.x（apk）**：自动识别包管理器与设备架构，默认从官方 GitHub Release 的版本标签附件地址 `https://github.com/zhz8888/luci-app-giwifi-portal/releases/download/<标签>/<附件>` 下载对应格式的后端、LuCI、中文翻译包、项目公钥及已签索引（内置候选包版本 `1.0.0_rc1`，默认标签由安装器映射为 `v1.0.0-rc1`）；发布资产只作为 Release 附件与 CI 中间产物，不再提交到源码分支的 `artifacts/`。脚本先校验 `SHA256SUMS`，再用项目公钥验证每个 APK 的嵌入签名，或验证 opkg `Packages.sig` 并逐包比对已签索引的大小与 SHA256；全部通过后才调用 `opkg install` 或无 `--allow-untrusted` 的 `apk add`。**使用前需确认所选版本标签已由 Release 工作流成功构建、签名并发布，且其附件包含目标版本、架构与格式的软件包、公钥和签名索引**：

```sh
wget -qO- https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh
```

或：

```sh
curl -fsSL https://raw.githubusercontent.com/zhz8888/luci-app-giwifi-portal/main/scripts/install.sh | sh
```

可选覆盖变量：

| 变量 | 说明 |
|:---|:---|
| `GIWIFI_REF` | 指定下载哪个 GitHub Release 标签的附件（默认将 `GIWIFI_VERSION` 中的 `_rcN` 映射为 `-rcN` 后加 `v`；内置候选包版本 `1.0.0_rc1` 对应标签 `v1.0.0-rc1`）；安装正式版时可指定 `v1.0.0` 并同时设置 `GIWIFI_VERSION=1.0.0` |
| `GIWIFI_BASE` | 显式指定管理员确认可信的 HTTPS 附件镜像根地址，替代默认 GitHub Release 附件前缀（不自动回退第三方；镜像须保持 `<根地址>/<附件名>` 布局） |
| `GIWIFI_I18N_VERSION` | 覆盖中文翻译包版本（默认从 `SHA256SUMS` 读取实际版本） |
| `GIWIFI_ARCH` | 强制指定 OpenWrt `ARCH_PACKAGES` 值，跳过自动识别 |
| `GIWIFI_REPO` | 覆盖 GitHub 仓库（默认 `zhz8888/luci-app-giwifi-portal`） |
| `GIWIFI_VERSION` / `GIWIFI_RELEASE` | 覆盖脚本内置的包版本/发布号 |
| `GIWIFI_ALLOW_DOWNGRADE` | 默认 `0`：已装任一同名包版本高于目标时拒绝安装；仅显式设为 `1` 才允许降级并打印警告 |

脚本会先校验 `GIWIFI_REF` 标签仅含安全字符；若 Release 或 `SHA256SUMS` 尚未发布、下载返回失败，脚本会立即中止而不会回退到源码分支。安装前强制下载并解析 `SHA256SUMS`：三个包、公钥、`Packages` 与 `Packages.sig` 缺任一条目、校验工具缺失或哈希不匹配都会失败退出；随后先要求下载的 APK/opkg 公钥文件 SHA-256 与脚本内置的仓库公钥指纹一致，再执行原生签名验证（opkg 需要 `usign`，缺失时安全中止并提示先从官方源安装）。下载目录由 `mktemp -d` 创建为 root 私有的随机目录，最终只安装明确列出并经原生验签的三个文件。APK 会在 `/etc/apk/keys/giwifi-portal.pem` 安装项目公钥后按原生信任链安装。脚本默认拒绝已装版本高于目标版本的降级。`GIWIFI_I18N_VERSION` 默认由清单中唯一的 `luci-i18n-giwifi-portal-zh-cn-<版本>.<ext>` 条目推导。未知架构会打印支持表并失败。执行前建议先下载并阅读脚本内容；默认从 `github.com` 的 Release 地址下载，`GIWIFI_BASE` 只接受可信的 HTTPS 镜像，脚本会拒绝 `http://` 根地址。

如果出现：

```text
SSL error: error:00000005:lib(0)::reason(5)
```

通常是 `raw.githubusercontent.com`（安装脚本入口）或 `github.com` / Release 附件下载被当前网络阻断。请通过可正常访问的可信网络下载 Release 附件并核对 `SHA256SUMS` 后手动安装；脚本不再自动回退第三方代理。若部署环境已有管理员确认可信的 HTTPS 镜像，可从可信渠道取得安装脚本并显式设置 `GIWIFI_BASE` 为该镜像的附件根地址，脚本仍会强制要求完整的 `SHA256SUMS` 并逐包校验。

### 方式三：手动安装（离线/自编译）

仓库 `scripts/` 仅保留在线安装脚本 `install.sh`，不再提供本地/离线安装脚本。离线或使用自编译产物时请手动部署：

1. **使用 Release 已签软件包（推荐）**：从 Release 获取与系统版本、架构匹配的 `.apk`/`.ipk`、同格式 LuCI 与中文翻译包，以及项目公钥、`Packages*` 签名材料；复制到路由器同一目录后按「方式一」导入公钥/验证签名并安装。若使用按 [BUILDING.md](BUILDING.md) 自编译且未用项目生产密钥签名的产物，需自行签名并导入公钥；仅对明确信任的自编译 APK 可使用 `apk add --allow-untrusted`：

   ```sh
   # 未使用项目密钥签名的自编译 APK（仅限你信任的产物）
   apk add --allow-untrusted ./giwifi-portal-1.0.0_rc1-r1-aarch64_generic.apk \
     ./luci-app-giwifi-portal-1.0.0_rc1-r1.apk ./luci-i18n-giwifi-*.apk

   # 自编译 IPK（未纳入项目已签索引时）
   opkg install ./giwifi-portal_1.0.0_rc1-r1_aarch64_generic.ipk \
     ./luci-app-giwifi-portal_1.0.0_rc1-r1_all.ipk ./luci-i18n-giwifi-*.ipk
   ```

   软件包会声明并安装 `ip-full`、`ca-bundle`、LuCI 依赖并部署服务/配置文件；请确保路由器软件源可用。

2. **仅使用交叉编译的静态 ELF**：按 [BUILDING.md](BUILDING.md) 构建匹配架构的静态 ELF 后，手动复制到 [ARCHITECTURE.md](ARCHITECTURE.md#6-日志与运行文件) 列出的路径：`/usr/bin/giwifi-portal`（0755）、`/etc/init.d/giwifi-portal`、`/usr/sbin/giwifi-policy`、`/etc/hotplug.d/iface/90-giwifi-policy`、`/etc/sysctl.d/99-giwifi-ecmp.conf`、`/etc/config/giwifi-portal`，以及 LuCI 视图/图标/菜单/ACL 文件；预先安装 `ip-full` 与 `ca-bundle`，然后执行 `/etc/init.d/giwifi-portal enable && /etc/init.d/giwifi-portal start`。该方式不会自动配置账号，也不会编译 `.po` 翻译文件，需要中文界面时请另装 `luci-i18n-giwifi-portal-zh-cn` 包。

### 安装后检查

```sh
logread -f | grep giwifi-portal       # 查看 procd/守护日志
/usr/bin/giwifi-portal status         # 各账号在线状态与时长
/usr/bin/giwifi-portal log            # 最近认证日志（最新在上）
```

LuCI 菜单位于 **网络 → GiWiFi 认证**。若安装后菜单未出现，重启 Web 服务：`/etc/init.d/uhttpd restart`（必要时 `/etc/init.d/rpcd restart` 或重启路由器）。

## 3. UCI 配置参考

配置文件为 `/etc/config/giwifi-portal`，默认模板见 `configs/giwifi-portal`。`main` 段控制全局行为，每个 `account` 段对应一个账号，`wifi_wan` 段（可选、可多个）描述插件管理的无线 STA 上联；`config status 'status'`、`config wifi 'wifi'` 与 `config log 'log'` 是 LuCI 页面使用的空占位段，无配置项。`wifi_wan` 段名与 `account.wifi_wan` 引用值只能包含英文字母、数字与下划线，长度 1～64。

### `main` 全局段

| 选项 | 类型/取值 | 默认 | 说明 |
|:---|:---|:---|:---|
| `enabled` | 布尔 `0/1` | `0` | 是否启用守护进程；新装默认不创建守护实例（服务包装脚本与配置变更触发器已注册，首次在 LuCI 打开开关并保存应用即可启动） |
| `base_url` | URL 字符串 | `http://10.189.1.3` | Portal 基地址；末尾 `/` 会被去除。支持 IPv4 与 IPv6 字面量 URL；绑定接口仍需具备 IPv4 地址与 IPv4 默认网关，IPv6 字面量 Portal 会按 IPv6 路由表校验到 Portal 的出接口；DNS 仅解析到 AAAA 的域名不在当前自动认证支持范围 |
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
| `interface` | Linux 网卡名 | 空 | 认证请求绑定出口的**网络设备名**（如 `wan`、`eth0`、`mwan1`），不是 UCI interface 段名；空表示走系统默认路由。非空时同接口仅允许一个账号绑定。配置了非空 `wifi_wan` 时此静态字段被忽略，不参与绑定去重 |
| `username` | 字符串 | 空 | 校园网账号；用户名或密码为空时该账号被跳过 |
| `password` | 字符串 | 空 | 校园网密码，明文保存在 UCI 中 |
| `device_type` | `windows` / `ipad` / `iphone` / `android` | `windows` | 终端 UA 预设；未知值回退 Windows |
| `device_ua` | 字符串 | 空 | 自定义 User-Agent；非空时优先于 `device_type` |
| `auto_rebind` | 布尔 | `0` | 绑定冲突/设备数超限时自动换绑当前接口 MAC |
| `weight` | 整数 `1..100` | `1` | 启用 ECMP 时该账号绑定接口的路由权重；越界会被钳位/回退 |
| `wifi_wan` | `wifi_wan` 段名 | 空 | 可选。把账号绑定到插件内某个启用的 `wifi_wan` 上联，认证出接口在每个检查周期按该上联当前 netifd `l3_device` 动态解析；引用不存在、被禁用、格式非法或解析失败时跳过/拒绝认证，**不会回退到静态接口或默认路由**。同一个 `wifi_wan` 只允许一个启用且配置完整的账号绑定 |

### `wifi_wan` 无线上联段

`config wifi_wan '名称'` 只保存无线连接意图；启用后由 `giwifi-portal wifi apply`（及守护启动）生成插件前缀的 `/etc/config/wireless` 段 `giwifi_sta_<段名>` 与 `/etc/config/network` 逻辑接口（默认 `giwifi_wwan_<段名>`，`proto dhcp`），不修改用户已有的无线或网络段：

| 选项 | 类型/取值 | 默认 | 说明 |
|:---|:---|:---|:---|
| `enabled` | 布尔 | `1` | 是否启用该上联；禁用时其绑定账号会被跳过，生成的插件段在下次 apply 时清理（全部禁用且存在遗留插件段时 `wifi apply` 只做清理） |
| `radio` | 字母/数字/下划线 | 空（必填） | 发射 STA 的无线 radio 名称，例如 `radio0`；可与 AP 共用或使用独立 radio，取决于设备无线栈能力 |
| `ssid` | UTF-8 字符串，1～32 字节 | 空（必填） | 要关联的 WiFi SSID；不得包含控制字符 |
| `bssid` | MAC 地址 | 空 | 可选，锁定特定 AP 的 BSSID（`aa:bb:cc:dd:ee:ff`，写入前小写归一） |
| `encryption` | `none` / `psk2` / `sae` / `sae-mixed` | `psk2` | 加密方式；`none` 为开放网络且密钥必须为空 |
| `key` | 字符串 | 空 | WPA2/WPA3 预共享密钥，长度 8～63 字符，不得包含控制字符；密码通过 `uci batch` 标准输入写入，不进入命令行参数、日志或错误文本 |
| `network` | `giwifi_wwan[A-Za-z0-9_]*`，≤64 | `giwifi_wwan_<段名>` | 可选，自定义生成的 netifd 逻辑接口名；必须以 `giwifi_wwan` 开头，不能复用其他 wifi_wan 的名称 |

WiFi 上联示例（与静态 `interface` 账号二选一；绑定后无需填写 `interface`）：

```sh
config wifi_wan 'campus_5g'
	option enabled '1'
	option radio 'radio0'
	option ssid 'GiWiFi-5G'
	option encryption 'psk2'
	option key 'YOUR_WIFI_PASSWORD'
	# option bssid 'aa:bb:cc:dd:ee:ff'
	# option network 'giwifi_wwan_campus_5g'

config account 'campus_wifi'
	option enabled '1'
	option wifi_wan 'campus_5g'
	option username 'YOUR_USERNAME'
	option password 'YOUR_PORTAL_PASSWORD'
	option device_type 'windows'
```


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
- **WiFi 上联**：列出已配置 `wifi_wan` 的关联状态、信号、`l3_device`、IPv4、网关、逻辑接口、绑定账号与账号在线状态；支持 **扫描 WiFi**（展示 radio/SSID/BSSID/信道/信号/加密方式列表并从结果带入表单）、添加/编辑/删除多条 `wifi_wan` 配置、**连接并登录** 与 **断开连接**。连接表单通过 LuCI 的 UCI 流程保存，密码不经过命令参数；保存后需点击对应上联的 **连接并登录**（或重启守护）才会应用生成配置并复用账号认证流程验证；
- **日志**：查看最近认证日志；
- **绑定接口选择**：下拉框列出 WAN 防火墙区域内的网络设备（不要求区域名必须叫 `wan`）；PPPoE/WireGuard 等动态接口优先只列出承载 IPv4 与默认路由的 `l3_device`，不混入不可用的下层设备。账号编辑框另有 **WiFi 上联** 下拉项可绑定 `wifi_wan`，此时后端忽略静态 `interface` 并按当前 `l3_device` 动态解析；
- **保存与生效**：**保存** 仅提交配置；**保存并应用** 触发 procd reload，按新配置重启守护进程并尝试同步 UA3F UA；重启后的守护进程会在启动账号监控前应用已启用的 `wifi_wan` 配置（全部禁用时清理其遗留的插件自有 wireless/network 段；未配置 `wifi_wan` 时跳过）。WiFi 段首次应用或配置变化时可能等待最长约 45 秒完成关联/DHCP，超时或失败会回滚本次 UCI 文件修改并返回英文错误；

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
/usr/bin/giwifi-portal wifi scan [radio] # 扫描全部或指定 radio，输出 JSON 数组（SSID/BSSID/信道/信号/加密方式，按信号降序）
/usr/bin/giwifi-portal wifi status       # 输出 radios/uplinks 状态 JSON；ready 上联的首个绑定账号附带 account_online（探测失败为 null）
/usr/bin/giwifi-portal wifi apply [name] # 生成/同步启用 wifi_wan 对应的插件 wireless/network 段并等待就绪；name 仅限定等待目标
/usr/bin/giwifi-portal wifi connect <name> # apply 指定上联后对该上联绑定的启用账号执行登录/验证
/usr/bin/giwifi-portal wifi remove <name> # 仅删除该 wifi_wan 生成的插件 wireless/network 段并重载，保留 wifi_wan 配置
/usr/bin/giwifi-portal run                # procd 使用的常驻监控循环
/usr/bin/giwifi-portal --version          # 显示 giwifi-portal 1.0.0_rc1（亦支持 version/-version/-v）
```

- 未知子命令输出用法并返回退出码 `2`；`wifi` 缺省/未知动作/参数个数错误同样返回 `2`，执行失败或未就绪返回 `1`；
- `login`/`logout` 成功返回 `0`，业务失败返回非零；`logout` 对异常返回 `2`；
- 守护进程运行时，`login` 对已在线账号会排入强制重登队列，由对应账号监控协程处理；
- 账号标识优先按 UCI 段内部名匹配，其次用户名、绑定接口等（兼容 LuCI 匿名段）；绑定 `wifi_wan` 的账号按用户名/段标识匹配，不按静态接口匹配；
- `wifi apply`（不带 name）等待全部启用上联就绪，`wifi connect` 需要指定段名；`wifi status` 的 JSON 不包含 WiFi 密码或 Portal 密码；
- `wifi` 管理命令只操作 `giwifi_sta_*` 与 `giwifi_wwan*` 插件前缀段；配置变化经 `uci batch` 写入并 reload network/wireless，失败、被取消或等待就绪超时会恢复原文件并重载回滚。配置未变化且仅链路未就绪时只对逻辑接口执行 `ifdown`/`ifup`，不触发 `wifi reload`；`wifi remove` 不清除 `giwifi-portal` 中的 `wifi_wan` 段。

## 6. 原生 ECMP 多 WAN 使用说明

1. 至少两个账号分别绑定不同的 WAN 网络设备（静态 `interface` 或 `wifi_wan` 上联，后者按当前 netifd `l3_device` 动态参与），并确保各接口已取得全局 IPv4 地址与可用网关；
2. 保持 `main.ecmp_enabled=1`；权重通过账号 `weight` 调整（1～100，默认 1）；
3. **停用 mwan3**：策略路由/fwmark 与原生 ECMP 冲突；检测到 mwan3 进程时本插件会跳过 ECMP；
4. 确保已安装 `ip-full`；`giwifi-policy` 在自有 ECMP 路由生效期间会自动设置 `net.ipv4.fib_multipath_hash_policy=1`，cleanup 或降到单 WAN 时恢复原值；
5. 保存并应用后由 hotplug/init/policy 脚本自动重建路由。

说明：

- ECMP 按 L4 哈希将**不同连接**分摊到多个 WAN，多连接下载可叠加总带宽；单个 TCP 连接仍固定走一条 WAN；
- `giwifi-policy` 对绑定 `wifi_wan` 的账号通过 `config_get wifi_wan` 读取段名与可选 `network`，再用 `ubus call network.interface.<逻辑接口> status` 解析当前 `l3_device`（优先 `jsonfilter -e '@.l3_device'`，`jsonfilter` 缺失时回退从 ubus 文本输出提取），随后按既有 IPv4/默认网关/ARP 邻居健康规则加入或排除 ECMP；上联未关联、无 `l3_device`、无 IPv4/网关或 `wifi_wan` 被禁用时不会生成 nexthop；
- WiFi 上联用于承载 LAN/UA3F 上网流量时，请按需把生成的 `giwifi_wwan_*` 逻辑接口加入 WAN 防火墙区域（与普通 WAN 一样需要 NAT/转发）；插件不自动修改 `firewall` 配置；
- 插件不自动处理无线驱动/wpad 的 STA+AP 并发、同 radio 信道约束或固定 MAC 行为；某些驱动在同一 radio 上建 STA 会中断 AP 客户端，建议优先使用独立 radio，并在目标固件上实测。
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
apk del giwifi-portal luci-app-giwifi-portal luci-i18n-giwifi-portal-zh-cn  # 按实际安装的包名替换
# OpenWrt 24.10（opkg）
opkg remove giwifi-portal luci-app-giwifi-portal luci-i18n-giwifi-portal-zh-cn
```

如需彻底清除配置：`rm -f /etc/config/giwifi-portal`。
