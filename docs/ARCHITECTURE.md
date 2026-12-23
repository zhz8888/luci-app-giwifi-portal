# 架构与工作原理

本文说明 `luci-app-giwifi-portal` 1.0.0 系列（当前候选包版本 `1.0.0_rc1`，GitHub 标签 `v1.0.0-rc1`）在 OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk）上的组件划分、认证流程、守护调度与原生 ECMP 设计。安装、配置项和命令用法见 [CONFIGURATION.md](CONFIGURATION.md)，构建与测试见 [BUILDING.md](BUILDING.md)。

## 1. 设计概览

- **OpenWrt 校园网认证插件**：让路由器以 WAN 侧客户端身份登录 GiWiFi Web Portal；认证成功后，经路由器转发的内网设备即可随 WAN 上网。
- **1.0.0 系列（当前候选包版本 `1.0.0_rc1`）后端为 Go 静态二进制**：`CGO_ENABLED=0`、`GOOS=linux`，仅使用 Go 标准库，不依赖 Python 解释器、OpenSSL 或第三方 Go 模块；Go 版本基线为 1.23，可同时由 OpenWrt 24.10.x 的 Go 1.23 与 25.12.x 的 Go 1.26 工具链构建。因此后端包与目标架构相关：24.10.x 为 `.ipk`（opkg），25.12.x 为 `.apk`（apk），每个受支持架构、每种包格式单独打包。
- **上游原始参考项目**：GiWiFi Web Portal 认证协议、UCI/CLI 行为及早期 Python 实现参考自 [shihao618/openwrt-giwifi](https://github.com/shihao618/openwrt-giwifi)。本项目是独立的 Go 重构实现；该参考项目用于追溯协议与实现来源，不是本项目的旧版本回退方案。
- **前后端分包**：`giwifi-portal` 提供守护进程、UCI 配置与网络策略脚本；`luci-app-giwifi-portal` 提供 LuCI 页面并依赖前者；两包均兼容 OpenWrt 24.10.x 的 opkg 与 25.12.x 的 apk。
- **无侵入的只读探测 + 明确出接口**：认证请求通过指定 Linux 网卡发出；多 WAN 场景中，账号认证使用 `SO_BINDTODEVICE` 加绑定该接口的源 IPv4，LAN 流量则由原生 ECMP 默认路由承载。
- **插件内 WiFi 上联**：`wifi_wan` 描述无线 STA 上联，`internal/wifimanage` 只生成/清理 `giwifi_sta_*` 与 `giwifi_wwan*` 插件前缀 UCI 段；绑定账号在每个检查周期由 netifd 当前 `l3_device` 动态解析出接口，解析失败即 fail-closed，不退回静态接口或系统默认路由。

## 2. 代码组织

```text
.
├── main.go                 # 进程入口，调用 cmd.Execute
├── cmd/root.go             # CLI 启动、信号与退出码
├── internal/
│   ├── config/             # UCI 解析、全局/账号配置投影、重复绑定校验
│   ├── portal/             # 登录页 HTML 解析、加密/编码、响应解析、会话缓存
│   ├── transport/          # HTTP/HTTPS 请求、TLS、Linux 出接口/源地址绑定
│   ├── netstate/           # 接口地址、默认路由、邻居与恢复操作
│   ├── logfile/            # 认证日志：追加、脱敏、裁剪、读取
│   ├── wifimanage/         # WiFi STA 上联：扫描、UCI 生成/回滚/清理、状态与逻辑接口恢复
│   ├── daemon/             # CLI 子命令、登录/注销/查询、调度与守护循环、wifi 子命令接入
│   └── version/            # 版本变量（由 -ldflags 注入）
├── configs/giwifi-portal   # 默认 UCI 配置模板
├── openwrt/
│   ├── Makefile            # OpenWrt 后端包定义（SDK 构建）
│   └── files/              # procd init、hotplug、ECMP 策略脚本、sysctl 模板
├── openwrt/luci-app-giwifi-portal/  # LuCI 包：视图、菜单、ACL、翻译、LICENSE
├── scripts/
│   ├── build.sh            # POSIX sh 本地/交叉构建与 fmt/vet/test/check/clean 脚本
│   ├── build.ps1           # PowerShell 7 等价构建脚本
│   └── install.sh   # 唯一保留的在线安装脚本
├── test/                   # Python 回归与归档参考夹具（仅测试运行）
└── docs/                   # 项目文档
```

各内部包职责如下：

| 包 | 主要职责 | 关键约束 |
|:---|:---|:---|
| `internal/config` | 解析 UCI 文本（引号、转义、匿名段、裸值），投影 `GlobalConfig` / `Account` / `WifiWAN`，校验静态接口与 `wifi_wan` 引用唯一性 | 仅依赖标准库，不调用 `uci` 命令解析配置；非法/被禁用/重复的 `wifi_wan` 绑定产生英文告警并跳过账号 |
| `internal/portal` | 解析登录页表单与隐藏字段；AES-128-CBC + ZeroPadding；`encodeURIComponent` 等价编码；解析认证/查询/注销/换绑响应；判定自动换绑；短时会话缓存 | 纯协议函数，不做网络或文件 I/O |
| `internal/transport` | 每次请求构建独立的 HTTP 客户端；可控 TLS、超时、响应体上限；Linux 绑定出接口与源地址 | 不跟随重定向、不读环境代理、不自动解压、不使用 cookie jar、不协商 HTTP/2；绑定失败不回退默认路由 |
| `internal/netstate` | 获取接口 MAC/IPv4、网关、路由设备和邻居状态；等待接口就绪；必要时刷新 ARP、恢复默认路由或重启接口 | 外部命令使用 argv 且逐条超时，接口名先做白名单校验 |
| `internal/logfile` | 固定 UTC+8 时间戳写入认证日志；账号脱敏；动态字段净化限长；跨进程锁下原子裁剪 | 默认保留最新 50 条，超过 100 条触发裁剪；日志权限 0600；日志失败不影响认证 |
| `internal/wifimanage` | 扫描 radio；幂等生成/同步/移除插件自有 wireless/network 段并 reload；查询 radios/uplinks 状态；解析 `wifi_wan` 当前 `l3_device`；`ifdown`/`ifup` 逻辑接口恢复 | 仅操作插件前缀段；`uci batch` 经 stdin 传密码，不进 argv/日志；失败/超时/取消回滚；同主机修改加跨进程锁；恢复不调用 `wifi reload` |
| `internal/daemon` | 实现 CLI；登录、注销、在线查询、强制重登、自动换绑；账号轮询、退避、定时任务、接口恢复、策略同步；`wifi` 子命令与动态出接口 | 每个账号独立协程；同一接口只允许一个账号；恢复动作互斥；WiFi 账号解析失败 fail-closed，不退化默认路由 |
| `internal/version` | 保存构建时注入的 `Version` | 本地构建由 `scripts/build.sh` / `scripts/build.ps1` 的 `PKG_VERSION` 注入；OpenWrt SDK 打包由 `openwrt/Makefile` 注入 |

## 3. 认证流程

以下流程对应 Web `authLogin` 协议实现，主要代码位于 `internal/portal` 与 `internal/daemon/protocol.go`：

1. **读取配置**：从 `/etc/config/giwifi-portal` 读取 `main` 全局段与已启用的 `account` 段；用户名/密码缺失、接口名非法、重复绑定同一接口/同一 `wifi_wan` 的账号会被跳过并输出告警。绑定 `wifi_wan` 的账号禁用静态 `interface`，其出接口交给 `wifimanage.Resolve` 动态解析。
2. **获取登录页**：按账号配置选择 User-Agent（自定义 `device_ua` 优先，否则按 `device_type` 查预设，未知类型回退 Windows），向 `base_url + /gportal/web/login?has_reload=1&pagetype=login&logintype=1` 发起 GET，提取页面隐藏字段、`iv`、账号/密码输入框及 `PHPSESSID`。若 Portal 拒绝请求，实现包含 UA 回退处理。
3. **构造表单**：按页面输入框顺序序列化 `#frmLogin`（或页面 `cryptoEncode(...)` 指定的表单），跳过按钮；未选中的 checkbox/radio 不提交；账号、密码字段替换为配置值，`userMac` 默认取绑定接口 MAC。
4. **加密并提交**：表单明文经 **AES-128-CBC + ZeroPadding** 加密为 Base64（`data`），连同 `iv` 通过 POST 发送到 `/gportal/web/authLogin?round=<随机数>`。固定 Web 密钥属于 Portal 协议常量，不构成保密手段，详见 [TROUBLESHOOTING.md](TROUBLESHOOTING.md#6-安全说明)。
5. **解析认证结果**：兼容顶层 `status` 与 `data` 数值表示成功、`resultCode`/`info` 表示失败的响应；认证失败信息用于日志与后续退避判断。
6. **自动换绑（可选）**：仅当账号开启 `auto_rebind` 且失败类型属于绑定冲突/设备数超限时，才调用 `/gportal/web/reBindMac` 换绑到当前设备 MAC，并在成功后冷却 6 秒重新认证。密码错误、热点共享风控、封禁等失败不会触发换绑。

### 在线查询与注销

- **在线查询**：向 `/gportal/web/queryAuthState` POST `userIp` 与 `sign`；`status == 1` 判定在线，`onlineTime`（秒）用于显示在线时长。会话缓存 `sign`/`userIp`/`PHPSESSID` 默认有效 60 秒，到期自动重新获取登录页。
- **注销**：读取登录页隐藏字段后向 `/gportal/web/authLogout` 提交表单，按 Portal 返回判定是否下线。
- **强制重登**：账号行「登录」在账号已在线时会入队强制重登事件，由守护进程中该账号自己的监控协程执行“注销 → 登录”，避免并发复用会话；遇到首次网络异常时会恢复对应 WAN 后重试一次。

## 4. 守护进程、调度与恢复

`/etc/init.d/giwifi-portal` 通过 procd 运行 `/usr/bin/giwifi-portal run`（默认子命令即 `run`）：

- 全局 `enabled=1` 且至少有一个已启用且填写用户名的账号时才启动实例；
- 启动前和接口状态变化时由 `giwifi-policy` 应用/重建网络策略；
- UCI 配置变化后 procd reload 触发 `reload_service`：先尝试同步 UA3F UA，再停止并重启守护实例；停止时清理插件生成的 ECMP 策略；
- `postinst` 在全新安装与升级时都启用服务包装脚本并调用 init，使 procd 配置变更触发器在首次使用前即已注册；默认 `enabled=0` 或没有完整账号时不会创建守护实例，升级时按原有配置状态重启，仅原先已启用且有账号才会运行。`prerm` 在卸载/升级前停止并禁用服务。

### 轮询与退避

| 机制 | 行为 |
|:---|:---|
| 正常轮询 | 基准 `interval` 秒（下限 10 秒），每次附加 0～20% 随机抖动（`0..max(1, interval/5)` 秒） |
| 普通失败退避 | 30 → 60 → 120 → 240 → 300 秒封顶 |
| 热点/共享风控 | Portal 提示含“热点”“共享”“15分钟”等关键词时退避 900 秒 |
| 配额用尽 | 提示含“时长已用完/时长用完”时退避 1800 秒 |
| 在线状态判定 | 查询失败（网络/协议异常）与明确离线分开处理；查询异常时辅以链路连通性探测，避免误判 |

### 接口就绪与恢复

认证前会检查绑定接口是否具备可用 IPv4、默认网关及可用邻居状态。接口异常时按需刷新 ARP、通过 netifd 重启逻辑接口（`ifdown`/`ifup`）或在无法解析逻辑接口时回退到链路 down/up，并确保默认路由存在；同一时刻只允许一个账号触发接口恢复，防止多个 WAN 同时闪断导致 ECMP 只剩单路径。

### 插件内 WiFi 上联生命周期与恢复

- **配置与生成**：`wifi_wan` 段保存 radio/SSID/BSSID/encryption/key/network 意图（字段校验见 [CONFIGURATION.md](CONFIGURATION.md#wifi_wan-无线上联段)）。`wifimanage.Apply` 将其投影为 `wireless.giwifi_sta_<段名>` 与 `network.<network>`（`proto dhcp`）；`uci batch` 通过标准输入传递，密码不进入进程参数表，错误文本对密码脱敏。应用前快照原文件，batch、reload 或等待就绪失败/超时/取消时恢复快照、`uci revert` 并重新 `network reload`/`wifi reload`；配置未变化但接口未就绪时只对逻辑接口 `ifdown`/`ifup`，避免 `wifi reload` 影响同 radio 的 AP 客户端。`Remove` 只删除该 `wifi_wan` 对应的插件段，幂等且保留 `giwifi-portal` 中的 `wifi_wan` 配置；`Recover` 仅在进程内互斥下对逻辑接口执行 `ifdown` → 等待 → `ifup`，返回 `executed=false` 告知已有恢复进行中。修改操作同时由进程内互斥与 `/run/giwifi-portal-wifi.lock` 跨进程锁串行化。
- **就绪判定**：`Apply` 与 `Resolve` 通过 `ubus call network.interface.<network> status` 读取 netifd 的 `up`、`l3_device`、IPv4 与默认网关；`Apply` 还复用既有 `netstate.IfaceReady`（含路由/邻居检查）确认可用后才报告成功。`Status` 额外通过 ubus `iwinfo`（不可用时回退 `iwinfo <device> info` 文本）补充关联 SSID、信号与质量；输出不含任何密码。
- **账号与守护**：绑定 `wifi_wan` 的账号在 `login/logout/status/check`、守护周期检查、强制重登与定时任务前都先动态解析出当前 `l3_device`；解析失败 (`Resolve` 报错) 一律视为不可用，绝不使用静态 `interface` 或默认路由。守护运行时 CLI 仍只把原始账号（稳定队列键）入队，认证仅由账号自己的监控协程执行；因 WiFi 上联失败的检查（未关联、无 `l3_device`、无 IPv4、无网关或邻居异常）都累计连续失败，连续 3 次且距上次恢复 ≥300 秒时调用 `Wifi.Recover` 重启逻辑接口，而非普通 WAN 的 `RecoverInterface`；定时重启同样走 `Wifi.Recover`。强制重登遇到 WiFi 可恢复故障时，通过 `Wifi.Recover` 重启上联、轮询重新解析出 `l3_device`、等待就绪后仅重试一次认证；业务/协议失败不触发恢复。
- **启动应用**：守护进程 `Run` 在启动账号监控协程前，对存在启用 `wifi_wan` 的配置调用一次 `Wifi.Apply(ctx, "", baseURL)`；全部禁用时对各上联调用幂等的 `Wifi.Remove(ctx, name)` 清理可能遗留的插件段；未配置任何 `wifi_wan` 时直接跳过。失败只记录英文日志，不阻塞其它账号；随后由账号循环动态解析与检查，保证重启路由器或 `giwifi-portal` 配置 reload 后上联配置自动生效。

### 定时与手动任务

- **每日定时强制重登**：`relogin_enabled`、`relogin_time` 控制，账号间附加 0～`relogin_jitter` 秒随机延迟（配置钳位 0～300 秒）；同一账号同一分钟只触发一次。
- **每日定时重启接口**：`iface_restart_enabled`、`iface_restart_time` 控制，按 HH:MM 本地时间执行。
- **手动重登队列**：位于 `/run/giwifi-portal/relogin`（可由内部环境变量覆盖，目录由当前用户私有创建并拒绝符号链接）；`login` 子命令在守护进程运行时将已在线账号（含无绑定接口账号）的强制重登请求交给对应监控协程处理。
- **UA3F UA 同步**：`ua3f_sync_ua` 非空时，`sync-ua3f` 将全局 UA 写入 UA3F 配置（若已安装且值变化）。

## 5. 多 WAN 原生 ECMP 负载均衡

启用多个账号并绑定不同 WAN 接口时，`/usr/sbin/giwifi-policy`（可执行脚本）读取 UCI 构造原生 ECMP 路由：

```text
default
    nexthop via <网关1> dev <接口1> weight <权重1>
    nexthop via <网关2> dev <接口2> weight <权重2>
```

- 只为已启用、账号/密码完整、绑定合法且当前具备全局 IPv4 与可用网关邻居的接口生成 nexthop；同一接口只计一次；
- 绑定 `wifi_wan` 的账号没有静态 `interface`，策略脚本经 `config_get wifi_wan` 读取段名与可选 `network`，校验插件前缀后以 `ubus call network.interface.<net> status` 解析当前 STA 的 `l3_device`（优先 `jsonfilter -e '@.l3_device'`，缺失时回退读取 ubus 文本输出中同一行的 `l3_device` 字段），再执行与静态接口相同的 IPv4/默认网关/ARP 邻居健康过滤；WiFi 逻辑接口未就绪、被禁用、缺少 `ubus` 或无法解析设备时不生成 nexthop；
- 账号认证套接字通过 `SO_BINDTODEVICE` 和源 IPv4 绑定直接出对应 WAN，不需要每账号路由表或源地址 `ip rule`；
- LAN 与 UA3F 代理流量走 main 表的原生 ECMP 默认路由；内核对每条新连接做哈希，因此收益是**多连接总带宽叠加**，单条 TCP 连接仍只走一条 WAN；
- `giwifi-policy` 仅在成功安装带 `proto 199` 标记的 ECMP 默认路由后临时设置 `net.ipv4.fib_multipath_hash_policy = 1`，让哈希包含 L4 端口；`/etc/sysctl.d/99-giwifi-ecmp.conf` 不再无条件覆盖全局 sysctl，cleanup/降到单 WAN 时会恢复原值；
- 接口 up/down、DHCP 租约变化、账号增删改、保存并应用等会触发重建；健康接口少于两个或 `ecmp_enabled=0` 时清理本插件生成的多路径默认路由；
- 与 mwan3 的策略路由/fwmark 规则不兼容：策略脚本检测到 mwan3 进程时会清理本插件路由并跳过 ECMP 配置。

策略逻辑要求 `ip-full`；脚本内部通过阻塞文件锁串行化 apply/cleanup，并兼容旧版本可能留下的规则/路由表清理。安装前快照原始默认路由，ECMP 生效期间若观察到同设备的新原始路由则刷新该设备快照；cleanup 只删除带自有协议标记的路由，并在校验旧网关仍属于接口当前全局 IPv4 的 on-link 子网后才补回缺失项，不接管其它工具的多路径默认路由。策略状态与锁位于脚本原子创建并校验属主/权限（当前用户、0700）的私有 `/run/giwifi-policy/`，拒绝符号链接或他人预置目录。

## 6. 日志与运行文件

| 路径 | 说明 |
|:---|:---|
| `/usr/bin/giwifi-portal` | Go 静态后端 ELF |
| `/etc/config/giwifi-portal` | UCI 配置（apk/ipk conffile，升级保留）；含 `wifi_wan`、`account` 等配置段与 LuCI 空占位段 |
| `/etc/config/wireless`、`/etc/config/network` | 仅由 `wifimanage` 追加/更新/删除 `giwifi_sta_*`、`giwifi_wwan*` 插件前缀段，不改动用户段；失败时按快照回滚 |
| `/run/giwifi-portal-wifi.lock` | WiFi 配置修改跨进程 `flock` 锁文件（`wifimanage` 与 CLI/守护共用） |
| `/etc/init.d/giwifi-portal` | procd 服务脚本 |
| `/usr/sbin/giwifi-policy` | 原生 ECMP 策略脚本 |
| `/etc/hotplug.d/iface/90-giwifi-policy` | 接口状态 hotplug，异步触发策略重建 |
| `/etc/sysctl.d/99-giwifi-ecmp.conf` | 说明性模板；L4 哈希由策略脚本在自有 ECMP 生效期间动态设置并恢复 |
| `/var/log/giwifi-portal.log` | 认证日志，固定 UTC+8，账号脱敏、权限 0600；默认保留最近 50 条、超过 100 条裁剪 |
| `/run/giwifi-portal/relogin` | 手动强制重登触发队列目录（私有运行时目录） |
| `/run/giwifi-policy/` | 策略脚本私有运行时目录（当前用户所有、0700）：状态、待应用状态与进程锁；拒绝符号链接或预置的非属主目录 |
| LuCI 路径 | `/www/luci-static/resources/view/network/giwifi.js`、图标、菜单与 ACL JSON |

日志写入失败会被忽略，不影响认证主流程；切换日志路径的内部环境变量为 `GIWIFI_LOG_PATH`（主要用于测试）。

Go 后端生成的 CLI 输出、守护日志、错误说明与认证日志固定文案均为英文，认证日志成功/失败标记为 `Success`/`Failure`。Portal 返回的 `info`、原始响应体以及外部命令的 stderr 属于外部数据，按原文记录，不做翻译。
