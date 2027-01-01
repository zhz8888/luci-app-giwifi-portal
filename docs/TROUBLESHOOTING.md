# 故障排查、安全说明与已知限制

本文整理安装、认证、原生 ECMP 与 LuCI 使用中的常见问题。完整配置项见 [CONFIGURATION.md](CONFIGURATION.md)，实现原理见 [ARCHITECTURE.md](ARCHITECTURE.md)。

## 1. 快速定位

```sh
# 版本与基本状态
/usr/bin/giwifi-portal --version
/etc/init.d/giwifi-portal enabled && echo enabled || echo disabled
logread | grep -E 'giwifi-portal|giwifi-policy' | tail -n 50

# 配置与账号
uci show giwifi-portal
/usr/bin/giwifi-portal check-config
/usr/bin/giwifi-portal check

# 认证日志（最新在上，最多 50 条）
/usr/bin/giwifi-portal log
```

## 2. 安装问题

全新安装后 `giwifi-portal` 服务包装脚本已经启用并注册了配置变更触发器，但默认 `main.enabled=0`，因此不会运行守护实例；首次在 LuCI 打开“启用守护”并点击“保存并应用”后实例会自动启动，无需手工执行 `enable`。

### 提示架构不支持或找不到预编译包

- OpenWrt 24.10.x 使用 `opkg`，可运行 `opkg print-architecture` 或 `cat /etc/openwrt_release`（查看 `DISTRIB_ARCH`）确认 `ARCH_PACKAGES`；OpenWrt 25.12.x 使用 `apk`，可运行 `apk --print-arch` 或 `cat /etc/apk/arch`；当前预编译矩阵包含 `x86_64`、`aarch64_generic`、`aarch64_cortex-a53`、`aarch64_cortex-a72`、`aarch64_cortex-a76`、`arm_cortex-a7_neon-vfpv4`、`arm_cortex-a9_vfpv3-d16`、`arm_cortex-a15_neon-vfpv4`、`mips_24kc`、`mipsel_24kc`；
- `giwifi-portal` 是架构相关 Go 二进制，不能安装其他架构的包，也不能在 24.10 上安装 25.12 的 `.apk` 或反之：24.10.x 需使用 `.ipk`（经已签 `Packages` 核验后 `opkg install`），25.12.x 需使用已签 `.apk`（导入项目 `giwifi-apk-public-key.pem` 后 `apk add`，无需 `--allow-untrusted`）；LuCI 与 i18n 包才是 `noarch`；
- 其他架构请使用对应版本（24.10.x 或 25.12.x）与架构的 SDK 编译打包，或按 [BUILDING.md](BUILDING.md) 交叉编译静态 ELF，再按 [CONFIGURATION.md](CONFIGURATION.md#2-安装)「方式三：手动安装」部署。

### OpenWrt 24.10.x 无法使用 apk 安装 / 在线安装找不到 ipk

- 24.10.x 尚未切换到 apk，系统固件只提供 `opkg`，所以请从 GitHub Release 附件下载 `.ipk` 包，不要下载 `.apk`；
- 25.12.x 使用 `apk`，请使用 `.apk` 包；`scripts/install.sh` 会自动按系统上的 `apk` / `opkg` 命令选择格式与安装命令；
- 仓库 `scripts/` 仅提供在线安装脚本；若需离线安装，请从 Release 取得匹配版本、架构的 `.ipk`、`Packages`、`Packages.sig`、`giwifi-opkg-key-build.pub`，先用 `usign -V -m ./Packages -p ./giwifi-opkg-key-build.pub -x ./Packages.sig` 验签，再安装对应 IPK。若提示“opkg 原生验签需要 usign 工具”，执行 `opkg update && opkg install usign` 后重试；没有对应架构/格式的预编译包时，请在 SDK 中自行构建，或交叉编译静态 ELF 后按 [CONFIGURATION.md](CONFIGURATION.md#2-安装) 手动部署。

### 提示签名校验失败、缺少公钥或拒绝降级

- 在线安装器要求同一 GitHub Release 标签的附件提供 `SHA256SUMS`、`giwifi-apk-public-key.pem` 或 `giwifi-opkg-key-build.pub`、`Packages`、`Packages.sig`；任何一项缺失或哈希/原生签名不匹配都会在安装前中止，请使用该 Release 的完整附件，不要混用不同版本或自行改名的旧包，也不要依赖源码分支中的 `artifacts/`（该目录已被忽略，只在本地或 CI 生成）；
- 若设备已安装更高版本的 `giwifi-portal`、`luci-app-giwifi-portal` 或中文语言包，安装器默认拒绝降级；请发布更高版本，或仅在确认风险后显式设置 `GIWIFI_ALLOW_DOWNGRADE=1`；
- APK 验证使用路由器自带的 `apk verify`；opkg 的 Ed25519 验签由 `usign` 执行，需先在官方软件源安装该工具。

### 在线安装出现 SSL 错误或下载失败

出现类似 `SSL error: error:00000005:lib(0)::reason(5)` 时，通常是当前网络的 HTTPS 证书检查或对 `raw.githubusercontent.com`（安装脚本入口）、`github.com` / Release 附件下载的访问被阻断，而不是插件本身故障：

- 改用 GitHub Release 中对应格式（25.12 用 `.apk`，24.10 用 `.ipk`）的安装包手动安装，并按 Release 附带的 `SHA256SUMS` 校验；
- 安装器不再自动回退第三方加速镜像，避免 root 安装经不可信代理下载的包。若内网已有管理员确认可信的 HTTPS 镜像，可在取得可信脚本后显式设置 `GIWIFI_BASE`；`http://` 根地址会被直接拒绝，脚本仍要求 `SHA256SUMS` 完整覆盖安装包、公钥与签名索引并全部校验通过；
- 确认 `GIWIFI_REF` 指向的是已成功发布的**版本标签**（当前内置候选包版本为 `1.0.0_rc1`，安装器默认映射到标签 `v1.0.0-rc1`），且该 GitHub Release 的附件确实包含对应版本、架构与格式的已签 `.apk`/`.ipk`、两代 `Packages*`/公钥与 `SHA256SUMS`；清单缺失、缺条目、缺少 `sha256sum` 或签名不匹配都会按设计中止安装。若 Release 不存在或附件不全，请检查该标签的 Release 工作流日志；维护者重新运行发布流程后附件会发布到对应 Release，无需、也不应把产物提交回源码仓库。

### LuCI 菜单没有出现

- 确认已安装 `luci-app-giwifi-portal` 及其依赖 `luci-base`、`luci-mod-network`；
- 清理 LuCI 缓存并重启 Web 服务：`/etc/init.d/rpcd restart`、`/etc/init.d/uhttpd restart`，或重启路由器；
- 检查 ACL/菜单文件是否存在：`/usr/share/luci/menu.d/luci-app-giwifi-portal.json`、`/usr/share/rpcd/acl.d/luci-app-giwifi-portal.json`。

### 界面显示英文而不是中文

手动部署静态 ELF 时不会编译 `po/` 翻译；请安装对应的 `luci-i18n-giwifi-portal-zh-cn` 发布包（与系统匹配的 `.apk` 或 `.ipk`），或在已配置好 LuCI feed 的对应版本 SDK 中编译 i18n 包。浏览器/系统语言不在支持的中文区域时也可能回退英文。


## 3. ECMP 与多 WAN 问题

### 多线程下载只走一个 WAN / 带宽没有叠加

依次检查：

1. **是否只绑定了一个有效 WAN**：ECMP 需要至少两个已启用账号分别绑定不同的有效接口，且接口处于 up、拥有全局 IPv4 与可用网关；
2. **mwan3 是否仍在运行**：mwan3 与本插件原生 ECMP 不兼容。检测到 mwan3 进程时 `giwifi-policy` 会清理本插件路由并跳过配置，需停用 mwan3；
3. **`ip-full` 是否已安装**：BusyBox 的 `ip` 不支持 multipath，`ip route show default` 不会出现带 `nexthop` 的多路径路由；
4. **L4 哈希策略是否生效**：插件成功安装自有 ECMP 路由后，`sysctl net.ipv4.fib_multipath_hash_policy` 应为 `1`（由 `giwifi-policy` 动态设置并在 cleanup 时恢复原值）；为 `0` 时同一客户端到同一服务器的多条连接会按 L3 哈希到同一 WAN；
5. **账号健康状态**：网关 ARP 标记为 `FAILED`/`INCOMPLETE` 或接口未就绪的账号会被策略脚本暂时排除；认证恢复、DHCP/ARP 恢复后再次保存应用或等待策略自动重建；
6. **单连接不叠加是正常现象**：ECMP 按流/连接哈希，单条 TCP 连接只走一个 nexthop；需要多个并发连接才能分摊到多条 WAN。

可用以下命令核查：

```sh
ip route show default
ip -4 addr show
ip -4 neigh show
ps w | grep -E 'mwan3|mwan3track' | grep -v grep
sysctl net.ipv4.fib_multipath_hash_policy
```

### 保存后 ECMP 路由消失或只保留普通默认路由

- `main.ecmp_enabled` 为显式假值，或可用健康接口少于两个时会清理本插件创建的多路径默认路由；
- 接口 down、DHCP 未完成、网关邻居异常或 mwan3 运行会触发重建/跳过；
- `giwifi-policy` 会串行化 apply/cleanup，只删除 `nexthop` 形式的多路径默认路由，保留 netifd 的普通默认路由；若需要重新生成，可执行 `/usr/sbin/giwifi-policy apply` 后查看系统日志 `logread | grep giwifi-policy`。

### 账号认证请求出口不对

确认账号 `interface` 填的是 Linux 网络设备名（如 `wan`、`eth0`、`mwan1`），不是 UCI interface 段名；多 WAN 时每个账号应绑定各自 WAN 设备。Go 传输层在 Linux 上先 `SO_BINDTODEVICE` 再绑定该接口源 IPv4，绑定失败会直接报错而不会回退到默认路由。

绑定 `wifi_wan` 的账号不使用静态 `interface`：先看 `/usr/bin/giwifi-portal wifi status` 中该上联的 `state`、`l3_device`、`ipv4`、`gateway` 与 `account_online`；解析失败时账号会报 `WiFi uplink ... is not connected yet` 等错误并跳过认证，这是防止误用默认路由的预期 fail-closed 行为。

### WiFi 上联无法连接、扫描失败或账号离线

依次排查：

1. **查看结构化状态**：`/usr/bin/giwifi-portal wifi status`。`state=down` 表示未关联或逻辑接口未 up/无 `l3_device`；`no_ipv4` 表示 DHCP 未完成；`no_gateway` 表示 netifd 未报告默认网关；只有 `ready` 且绑定账号在线才可正常认证；
2. **确认配置与生成段**：`uci show giwifi-portal` 中 `wifi_wan` 段名与 `account.wifi_wan` 引用一致且未被禁用；`uci show wireless | grep giwifi_sta_` 与 `uci show network | grep giwifi_wwan` 应只见插件前缀段。配置改动后可执行 `/usr/bin/giwifi-portal wifi apply [name]`，或点 LuCI 对应上联 **连接并登录**；失败时查看英文错误（可能已回滚 UCI，避免留下半写入配置）；
3. **扫描为空或失败**：`/usr/bin/giwifi-portal wifi scan [radio]` 会先尝试 ubus `iwinfo`，再回退 `iwinfo <device> scan`；缺少 `iwinfo` 能力、radio 未启用/未 up 或驱动不支持扫描时返回明确错误。先确认 `ubus call network.wireless status` 中有可用 radio 与接口名；
4. **信号/关联字段缺失**：`wifi status` 的信号依赖 ubus `iwinfo` 或 `iwinfo <device> info`，不可用时保持 0/空但不影响 netifd 状态是否 ready；
5. **切换配置或恢复**：配置变化时 `wifi apply` 走 `network reload` + `wifi reload` + `ifup <逻辑接口>`；配置未变但链路未就绪只用 `ifdown/ifup <逻辑接口>`。守护对连续 3 次不可用的 WiFi 账号节流调用同样逻辑接口恢复。不要用 `ip link set <STA> down/up` 替代，它可能不会触发 wpa_supplicant 重关联，也可能影响同接口 AP；
6. **Portal 认证仍失败**：核对绑定账号是否启用且用户名/密码完整；WiFi 就绪仅保证 L3，Portal 业务失败仍按认证排障处理。若用 WiFi 上联给 LAN 设备共享上网，确认生成的 `giwifi_wwan_*` 已加入 WAN 防火墙区域并启用转发/NAT（插件不自动改 `firewall`）；
7. **WiFi 密码未泄露给进程表**：后端只通过 `uci batch` 标准输入传递密钥并脱敏错误；排查时不要将含 `key` 的 UCI 文件、LuCI 页面或抓包输出贴到公开 Issue。

## 4. 认证与在线状态问题

### 一直显示掉线 / 查询异常

- 运行 `/usr/bin/giwifi-portal check`：返回 `2` 表示查询过程出现网络或协议异常，返回 `1` 表示存在掉线/无账号；
- `logread | grep giwifi-portal` 查看是否有“无法到达 Portal”“HTTP 4xx/5xx”“非 JSON”等提示；
- 检查 `base_url` 是否正确、WAN 是否已获得默认网关、DNS/HTTPS（若使用 https）是否正常；
- 确认账号 `username`/`password` 已填写完整且 `enabled=1`；全局 `main.enabled` 必须为 `1` 才会启动守护。

### 密码错误、热点限制或封禁提示

- 密码错误、热点/共享风控、时长配额用尽、封禁等属于 Portal 业务拒绝，本插件不会绕过；
- 普通失败按 30→60→120→240→300 秒退避；热点/共享提示退避 900 秒，时长用尽退避 1800 秒；
- 请核对账号状态与学校网络使用规定，不要通过频繁重试绕过 Portal 限制。

### 自动换绑没有触发或频繁失败

- 仅当账号开启 `auto_rebind=1` 且失败为绑定冲突/设备数超限类错误时才会调用 `reBindMac`；密码错误、风险提示或封禁不会换绑；
- 换绑成功后需等待冷却再重新认证；若 Portal 持续拒绝，请检查绑定接口 MAC 是否可被 Portal 识别，以及学校是否允许多设备/自动换绑；
- 可在日志中查看 Portal 返回的原始失败原因。

### 修改了配置但未生效

- LuCI 中点击 **保存并应用**，或执行 `/etc/init.d/giwifi-portal restart`；仅修改文件而未触发 UCI commit/reload 时守护不会自动采用全部变更；
- 检查 `uci show giwifi-portal` 输出与 `/etc/config/giwifi-portal` 实际内容，确认没有多余的重复 `main` 或重复绑定同一接口的账号。

## 5. 日志与自检

```sh
/usr/bin/giwifi-portal log
logread -f | grep giwifi-portal
```

- 认证日志默认写入 `/var/log/giwifi-portal.log`，固定使用 UTC+8 时间，账号会脱敏；文件默认保留最新 50 条，达到 100 条时原子裁剪；
- 日志写入失败不影响认证主流程，但可能意味着 `/var/log` 不可写或存储已满；
- 测试环境可用环境变量 `GIWIFI_LOG_PATH` 覆盖日志路径，用 `GIWIFI_UCI_PATH` 覆盖 UCI 配置文件路径（生产环境一般不需要设置）。

## 6. 安全说明

- **协议本身不加密传输**：GiWiFi Web Portal 使用明文 HTTP，表单的 AES 密钥是 Portal 前端公开的固定值，仅用于协议字段编码，不是传输加密或身份验证机制；
- **凭据存储**：账号和密码以明文保存在路由器的 `/etc/config/giwifi-portal` 中。请妥善限制路由器管理权限，不要公开分享配置文件、备份、日志或包含凭据的截图；
- **使用 HTTPS Portal**：如所在学校提供 HTTPS 的 `base_url`，可配置为 `https://...`；后端使用标准库 TLS 并依赖 `ca-bundle` 校验证书链与主机名，不会跳过证书验证；绑定出接口时仍会在该接口上完成 TLS 握手；
- **最小权限与授权**：请只使用本人或已获授权的校园网账号，并遵守学校网络使用规定；本插件不修改 Portal 协议以绕过计费、限速或设备限制；
- **安全报告**：如发现安全问题，请避免在公开 Issue 中粘贴真实账号、密码、Cookie、完整抓包或内网配置；可先通过仓库的私密漏洞报告渠道联系维护者，或在脱敏后提交问题。

## 7. 已知限制

- **协议适用范围**：后端实现针对 Web `authLogin` 流程（GET 登录页 → 表单加密 → POST `/gportal/web/authLogin` → `queryAuthState` 在线查询）；不同学校/版本的 Portal 可能在端点、字段、提示文本或风控策略上存在差异，此时需检查并调整 `base_url` 或协议实现；
- **WAN 侧认证**：插件用于路由器接入校园网并在 WAN 侧完成 Portal 认证，从而让内网设备经路由上网；不适用于必须在每台终端浏览器中单独认证的场景；
- **平台与打包**：发布面同时覆盖 OpenWrt **24.10.x**（`opkg`，`.ipk`）与 **25.12.x**（`apk`，`.apk`）；Go 二进制按架构打包，不提供未列出架构的预构建包；其他 OpenWrt 版本未列入验证矩阵；
- **ECMP 行为**：只能对多连接进行哈希分摊，单连接仍使用单 WAN；ECMP 会保留自然的网关/接口健康要求，接口短暂异常时该 WAN 可能暂不参与；
- **WiFi 上联驱动/固件差异（尚未实机验证）**：不同无线驱动、wpad 变体与 OpenWrt 版本对 STA 扫描、WPA2/WPA3（`psk2`/`sae`/`sae-mixed`）、BSSID 锁定、同 radio STA+AP 并发、信道/ACS 约束及固定 MAC/`auto_rebind` 的实际行为可能不同；某些驱动在同一 radio 新建 STA 会中断 AP 客户端。当前仅通过 Go 单元/桩测试与脚本静态检查验证，未完成真实路由器/真实校园网 WiFi 的实机验收，部署前请在目标设备验证。若需要 `jsonfilter`/`ubus`/`iwinfo`，请通过 `opkg`/`apk` 安装对应基础工具；
- **上游依赖未就绪**：WiFi 上联就绪判定要求接口具备 IPv4 与默认网关；仅有 IPv6（IPv6-only）的上游不满足当前 `IfaceReady`/`Apply` 条件；
- **自动化验证范围**：仓库测试覆盖 Go 单测、mock Portal 端到端与脚本静态检查，不替代真实校园网环境、真实 OpenWrt 多 WAN 或无线设备的部署验证。

## 8. 上游原始参考项目

本项目参考上游原始参考项目 [shihao618/openwrt-giwifi](https://github.com/shihao618/openwrt-giwifi) 的协议流程与早期实现。该参考项目用于追溯协议与实现来源，**不是本项目的旧版本回退方案**；当前仓库只分发 1.0.0 系列的 Go 实现（当前候选包版本 `1.0.0_rc1`，GitHub 标签 `v1.0.0-rc1`），不提供旧版本回退包或回退流程。上游历史 Python 实现仅作为协议回归测试夹具保留在测试目录中，不会安装到路由器。
