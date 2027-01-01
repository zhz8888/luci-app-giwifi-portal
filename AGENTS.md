# AGENTS.md

本文件面向在本仓库工作的 AI 编码智能体。开始改动前先阅读本文件；架构细节见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，命令与测试细节见 [docs/BUILDING.md](docs/BUILDING.md)，配置与 CLI 契约见 [docs/CONFIGURATION.md](docs/CONFIGURATION.md)。若本文件与当前脚本、测试或代码冲突，以可执行事实为准并在同一改动中修正文档。

## 项目概览

- `luci-app-giwifi-portal` 是面向 OpenWrt 24.10.x（opkg/ipk）与 25.12.x（apk）的 GiWiFi 校园网认证插件：`giwifi-portal` Go 静态二进制负责认证与守护，`openwrt/files/giwifi-policy` 负责原生 ECMP 网络策略，`luci-app-giwifi-portal` 提供 LuCI 页面并依赖后端包。
- Go 后端仅使用标准库（`go.sum` 为空），必须保持 Go 1.23 语言/标准库兼容，不使用 1.24+ 才新增的 API；CI 同时验证 Go 1.23.x 与 1.26.x。Python 只用于开发期构建、测试、质量检查、签名与发布脚本，不进入路由器运行时。
- 仓库文本一律 UTF-8 无 BOM、LF 换行（`.gitattributes`、`.editorconfig` 强制）；文档、注释与提交说明使用简体中文，代码标识符、命令与协议字段使用英文；Go 端运行时日志文案使用英文（边界见下文）。

## 代码地图

- `main.go` → `cmd/root.go`：进程入口、信号处理，调用 `daemon.NewApp` 与 `App.Execute` 并返回退出码。
- `internal/config`：流式解析 UCI、投影全局/账号/`wifi_wan` 配置、检测重复接口与重复 `wifi_wan` 绑定；绑定 `wifi_wan` 引用非法/不存在/被禁用/重复时跳过账号并输出英文告警，此时忽略静态 `interface`；仅标准库，不调用 `uci` 解析配置。
- `internal/portal`：纯协议函数（不读写网络/文件）：登录页表单解析、AES-128-CBC/编码、认证/查询/注销/换绑响应解析、换绑判定、60 秒会话缓存。
- `internal/transport`：每次请求独立 HTTP/HTTPS 客户端，控制超时/响应体上限/TLS，Linux 下绑定出接口与源 IPv4；错误按类型分类。
- `internal/wifimanage`：插件内 WiFi 上联（STA）管理：扫描 radio、查询状态与关联/信号、将 `wifi_wan` 幂等生成/回滚/清理为 `wireless.giwifi_sta_*` 与 `network.giwifi_wwan*` 插件前缀段、解析当前 `l3_device`、经 `ifdown/ifup` 恢复逻辑接口。外部命令 argv 切片并带超时；WiFi 密码只经 `uci batch` 标准输入传递，不进 argv/日志/错误文本；失败/超时/取消按快照回滚 UCI 并重载。修改操作使用进程内互斥与 `/run/giwifi-portal-wifi.lock` 跨进程锁；`Recover` 不调用 `wifi reload`，避免影响同 radio 的 AP 客户端。
- `internal/netstate`：调用 `ip`、`ubus`、`ifdown/ifup`、`ping` 查询并恢复接口；argv 执行且逐条超时，接口名白名单校验。
- `internal/logfile`：认证日志的脱敏、净化、限长、追加、跨进程锁、原子裁剪与读取；固定 UTC+8、权限 0600，I/O 失败静默不影响认证。
- `internal/daemon`：CLI 子命令（含 `wifi scan|status|apply|connect|remove`）、Portal 登录/注销/查询协议编排、强制重登、换绑、退避、定时任务、重登队列与 watchdog、UA3F UA 同步；绑定 `wifi_wan` 的账号在每个检查周期与强登路径按 netifd 当前 `l3_device` 动态解析接口，解析失败 fail-closed（绝不回退静态接口或默认路由）；WiFi 账号不可用连续 3 次且距上次恢复 ≥300 秒通过 `Wifi.Recover` 恢复，强制重登可恢复故障重解析后仅重试一次，定时重启亦走 `Wifi.Recover`；`Run` 启动时会应用启用的 `wifi_wan`（全部禁用时清理遗留插件段，未配置则跳过）。
- `internal/version`：版本变量，由 `-ldflags` 注入；本地脚本默认 `1.0.0_rc1`，`--version` 输出 `giwifi-portal <版本>`。
- `configs/giwifi-portal`：默认 UCI 模板；其中 `status`、`wifi`、`log` 占位段供 LuCI 的 `DummyValue` 承载，后端忽略它们但不要删除；`wifi_wan` 示例以注释形式给出。
- `openwrt/Makefile` 与 `openwrt/files/`：后端 SDK 包定义、procd init、原生 ECMP 策略 `giwifi-policy`、hotplug 与 sysctl 模板。
- `openwrt/luci-app-giwifi-portal/`：LuCI 视图 `htdocs/luci-static/resources/view/network/giwifi.js`、菜单/ACL JSON、`po/` 翻译与包定义。
- `scripts/`：`build.py` 是唯一的本地/交叉构建与检查入口（仅依赖 Python 标准库，仅用于开发/CI，不进入路由器运行时），另有在线安装器 `install.sh`、OpenWrt 签名工具 `sign_openwrt.py`。仓库根没有 Makefile，不要重新添加或依赖它。
- `test/`：Go 单测在 `cmd/`、`internal/` 各包内；`test/` 存放 Python 静态检查、端到端回归与 `reference/giwifi-portal-legacy.py`（仅白盒回归夹具，不是运行时入口，不打包）。

## 常用命令

以下命令默认在仓库根执行；构建与检查统一使用 Python 3 脚本（Unix 为 `python3 scripts/build.py`，Windows PowerShell 可使用 `python scripts/build.py`）。

| 目的 | 命令 |
|:---|:---|
| 只读 Go 质量检查 | `python3 scripts/build.py check`（先检查 `gofmt -l .` 无输出，再 `go vet ./...`、`go test ./... -count=1`） |
| 本机构建 | `python3 scripts/build.py build` → `dist/giwifi-portal[.exe]` |
| 其他构建动作 | `python3 scripts/build.py [动作 ...]`；可用动作：`build`、`fmt`、`vet`、`test`、`check`、`clean`；`fmt` 会执行 `gofmt -w .`，`clean` 会删除整个 `dist/` |
| 交叉编译示例 | `GOOS=linux GOARCH=amd64 OUT=dist/giwifi-portal-linux-amd64 python3 scripts/build.py build`；Windows PowerShell 设置 `$env:GOOS`、`$env:GOARCH`、`$env:OUT` 后运行 `python scripts/build.py build` |
| 包级快速测试 | `go test -count=1 ./internal/daemon ./internal/wifimanage ./internal/netstate`（按改动包替换路径） |
| 竞态检查（需 C 编译器） | `CGO_ENABLED=1 go test -race ./... -count=1`；不要改变发布构建的 `CGO_ENABLED=0` |
| LuCI 静态约束 | `python test/test_luci_ui.py` |
| 仓库质量检查 | 首次 `python -m pip install -r requirements-dev.txt`，然后 `python test/test_repository_quality.py`（PyYAML、yamllint、codespell 仅开发/CI） |
| 认证白盒 + 端到端回归 | 先构建，再 `GIWIFI_PORTAL_BIN="$PWD/dist/giwifi-portal" python test/test_openwrt_auth.py`；Windows 可用 `$env:GIWIFI_PORTAL_BIN = "$PWD\dist\giwifi-portal.exe"` 后运行 `python test/test_openwrt_auth.py` |
| 其他 Python / SDK 检查 | `python test/test_build.py`、`python test/test_openwrt_signing.py`、`python test/test_release_packaging.py`、`python3 .github/scripts/test_openwrt_packages.py --version 24.10.8`（最后一项需 Linux x86_64 SDK，较慢） |

构建脚本默认注入 `-trimpath -buildvcs=false -s -w -X .../internal/version.Version=<PKG_VERSION>`、`CGO_ENABLED=0`、`GOTOOLCHAIN=local`、`GOPROXY=off`、`GOWORK=off`、`TAGS="netgo osusergo"`，并输出构建环境、实际命令、阶段耗时、退出码与产物大小；`go build` 使用 `-v` 便于 CI 观测。可通过环境变量覆盖目标、版本或输出路径，完整变量表与架构矩阵见 [docs/BUILDING.md](docs/BUILDING.md)。

## 日志、输出与前端契约

- **Go 固定文案为英文**：CLI/守护日志、错误链、配置告警、同步提示、`reasoncode` 含义说明与认证日志固定文案均使用英文；认证日志成功/失败标记为 `Success`/`Failure`。新增或修改 Go 运行时字符串时保持英文，并同步更新对应测试；不要重新引入中文日志文案。
- **外部数据不翻译**：[internal/portal/auth.go](internal/portal/auth.go) 的 `BindHints`/`BanHints`、[internal/daemon/protocol.go](internal/daemon/protocol.go) 的限流提示匹配、[internal/daemon/schedule.go](internal/daemon/schedule.go) 的 `LongBackoffSeconds` 需要识别 Portal 原始中文 `info`；`reasoncode=55` 的英文兜底说明也必须继续触发 900 秒风控退避。Portal 原始 `info`、原始响应体与外部命令 `stderr` 属外部数据，按原文透传/记录，不要为了“全英文”改写协议识别词或原始响应。
- **原因分类保持结构化**：[internal/netstate/netstate.go](internal/netstate/netstate.go) 的 `IfaceReady` 英文原因由 `IsMissingDefaultGateway` 与 `IsGatewayOrRouteFailure` 分类；不要恢复宽泛的 `ARP`/`gateway`/`route` 子串判断（接口名本身可能包含这些词）。`internal/daemon/protocol.go` 中 `loginFailureNetwork`、`reloginFailureIfaceUnavailable` 仅是展示/日志文案；重登是否触发接口恢复由 `tryLogin`、`loginWithRetry`、`reloginOnce` 返回的独立可恢复标志决定，不得再用展示字符串比较判断业务/网络错误，也不得让 Portal 原始 `info` 文案碰撞内部状态。
- **LuCI 只做原始文本展示**：[giwifi.js](openwrt/luci-app-giwifi-portal/htdocs/luci-static/resources/view/network/giwifi.js) 的 `log`（页面加载）、`status`（状态区刷新）与 `login`（单账号登录弹窗）只直接消费原始英文文本，不解析“在线/掉线”等文字，只依赖 `fs.exec` 的 `code`/`stdout`/`stderr`、输出是否为空与退出码，并通过文本节点写入 `<pre>` 或 `dom.content`；原始命令输出不经过 LuCI 的 `_()` 翻译。WiFi 上联页签额外消费后端结构化 JSON：`wifi status`（radios/uplinks/state/l3_device/account_online 等固定字段）、`wifi scan`（结果数组）与 `wifi connect|remove` 的文本输出；只按固定字段键渲染文本节点，退出码非零或 JSON 非法时显示明确错误，不依赖自然语言；表单中的 WiFi 密码仅通过 LuCI UCI 流程保存，命令行只传递 `wifi_wan` 段名。
- 修改 LuCI 展示逻辑或可翻译字符串时，保持 `_()` 文案与动态文本节点约定，并同步 `openwrt/luci-app-giwifi-portal/po/zh_Hans/giwifi.po`（及 `openwrt/luci-app-giwifi-portal/po/templates/giwifi.pot`）；`test_luci_ui.py` 会校验 `_()` 覆盖、版本/layout/ACL、动态文本以文本节点渲染、错误回退等静态约束。

## 不可破坏的工程约束

- **传输层回退禁止**：`internal/transport` 故意不跟随重定向、不读代理环境变量、不自动解压、不使用 cookie jar、不协商 HTTP/2，每次请求独立客户端。Linux 出接口/源 IPv4 绑定失败必须 fail closed，绝不能回退系统默认路由；`BindError` 与超时等分类由业务层恢复逻辑依赖，不要用默认 `http.Client` 简化。
- **Portal 协议兼容**：`internal/config` 的 UCI 解析与 `internal/portal` 的 HTML/数值判定、自动换绑条件必须保持与测试夹具语义一致；换绑仅用于绑定冲突/设备数超限类失败，密码错误/风控/封禁/手机号绑定等不得自动换绑；换绑成功后冷却 6 秒再认证。表单固定 AES 密钥只是协议编码常量，不是保密手段。
- **网络操作安全**：`internal/netstate` 外部命令必须用 argv 切片、禁止拼接 shell，接口名先校验；恢复流程的互斥锁、超时/取消语义、失败时尽力把接口重新拉起、只增不覆盖其它 WAN 默认路由的行为都不可退化。
- **WiFi 上联安全边界**：`wifimanage` 只允许操作 `giwifi_sta_*` 与 `giwifi_wwan*` 插件前缀 UCI 段，绝不删除/覆盖用户无线或网络段；`wifi_wan` 段名/radio/network/BSSID/加密/密钥须经白名单校验；生成/重载/等待失败的写入必须回滚快照并恢复运行配置；配置未变且接口未就绪时只能逻辑接口 `ifdown/ifup`，`Recover` 不得 `wifi reload`；WiFi 密码不得进入 argv、日志、错误文本或 JSON 输出；动态解析失败必须 fail-closed。`giwifi-policy` 对 `wifi_wan` 账号按当前 `l3_device` 解析并继续只读健康过滤，不扩大原有清理范围；其脚本继续用阻塞锁与私有状态目录。
- **WiFi 上联依赖能力**：后端使用 OpenWrt 标准 `ubus`/`uci`/netifd 命令与可选 `iwinfo`、`jsonfilter`（策略脚本在 jsonfilter 缺失时回退解析 ubus 文本输出中的 `l3_device`）；扫描/信号/策略解析缺少能力时返回明确错误或跳过，不伪造成功；不要硬加 `wpad-*` 依赖。真实无线驱动/wpad/iwinfo、STA+AP 同 radio 并发、IPv6-only 上游等尚未实机验证，文档与提交中不得写成已实测。
- **守护与重登所有权**：每个账号独立 goroutine/会话；同一接口只能绑定一个账号；守护运行时 CLI `login` 只能把重登请求写入私有队列（目录属主/权限校验、拒绝符号链接、原子 rename），不得与守护并发认证。强制重登首次遇到可恢复网络错误或接口未就绪时才允许恢复接口并重试一次，业务/协议失败不应触发 WAN 重启。
- **原生 ECMP 策略**：[openwrt/files/giwifi-policy](openwrt/files/giwifi-policy) 使用阻塞 `flock` 串行化 apply/cleanup，状态/锁固定在私有 `/run/giwifi-policy`（原子创建、校验属主与 0700、拒绝符号链接）；当前代只删除带自有 `proto 199` 标记的默认路由，保护原始默认路由与 `fib_multipath_hash_policy` 原值；`cleanup_all` 还会兼容清理旧代遗留的特定源规则/路由表与 `fwmark 0xc9` 规则、恢复原始策略并删除私有状态目录，不要扩大清理范围，也不与 mwan3 混用。修改前先看 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) 第 5 节与 `test_luci_ui.py` 中的 ECMP 约束测试。
- **日志隐私**：禁止输出完整手机号/用户名、密码、Cookie 等敏感值。`internal/logfile` 负责账号只保留前 3 个字符的脱敏、动态字段控制符净化与长度上限、0600 权限、最近 50 条/超过 100 条裁剪及固定 UTC+8 时间；日志写入失败必须不影响认证主流程。
- **构建与版本**：不要添加第三方 Go 模块或提高 `go.mod` 基线；`scripts/build.py` 是唯一的构建实现，动作、默认值、日志契约与发布参数必须保持一致。发版或改版本时同步检查 `scripts/build.py`、`openwrt/Makefile`、LuCI `Makefile`、`giwifi.js` 的 `const VERSION`、`scripts/install.sh`、`.github/workflows/release.yml` 及文档；`test_luci_ui.py` 会校验多处一致性。

## 提交信息格式规范

- **提交前检查与范围**：仅当用户明确要求提交时再执行 `git commit`；先检查 `git status`、暂存区与 `git diff --cached`，将本次新建/修改的文件（用户明确不提交的除外）全部纳入暂存，确认提交范围完整且不混入无关改动、生成物或凭据；不绕过 hooks，未经明确要求不 `amend`、不重写已有历史、不推送远端。
- **标题格式**：`<type>(<scope>): <简体中文摘要>`。`type` 与 `scope` 必填且使用小写英文；摘要用简体中文具体说明改了什么，采用简洁祈使表述（如“修复…”“将…改为英文”“同步…说明”），必要技术标识符可保留英文，标题保持单行、不超过 72 字符、末尾不加句号。
- **type 取值**：`feat`（功能）、`fix`（缺陷修复）、`refactor`（重构）、`perf`（性能）、`docs`（文档）、`test`（测试）、`build`（构建/依赖）、`ci`（流水线）、`style`（格式）、`chore`（维护）、`revert`（回退）。同一提交不得混用 `feat` 与 `fix`。
- **scope 取值**：取本次改动的主领域小写英文标识，如 `daemon`、`portal`、`transport`、`netstate`、`config`、`logfile`、`luci`、`openwrt`、`release`、`logging`、`building`；跨模块改动按主要子系统或统一主题取一个 scope，不要堆叠路径。
- **正文与 footer**：标题后空一行可写正文（可选）；正文与说明性文字使用简体中文，写明改动内容、原因、关键行为/影响及验证结果，避免抽象空话、模板句或逐条复述 diff。破坏性变更在标题的 `type(scope)` 后加 `!`，和/或添加独立 footer `BREAKING CHANGE: <中文说明>`；标准 footer 关键字与 issue 编号保持英文（如 `Refs: #123`、`Closes: #123`），说明文字用中文。
- **禁止环境与审查标签**：提交标题、正文和 footer 不得出现本地实体机名称，也不得出现 WSL 发行版/实例名、LXC 等容器名称或其他本机/私有运行环境专有标识；不得出现代码审查中定义的严重等级名称（如 `P0`、`P1`、`L1`、`L2` 等）或审查编号。提交信息必须依据实际改动（`git diff`/暂存差异）撰写，具体说明真实改了什么、为什么改及影响与验证，不得照搬审查报告等级、照抄个人环境信息或套用与本提交无关的模板表述。
- **提交粒度**：一次提交只包含一个逻辑改动；实现与对应测试放在同一提交，纯文档更新单独提交，不把实现、测试、文档或无关清理混装；同一领域同一主题的相邻零碎提交可按顺序归并，但不得跨过无关提交。提交信息须准确覆盖该提交的全部实际变更。

## Release 与发布格式

GitHub Release 是面向用户的中文发布说明。版式对齐 [dsh-android-emulator-helper](https://github.com/zhz8888/dsh-android-emulator-helper) Release 的**中文半边**，但按本项目约定**只写中文**：不生成英文镜像，不添加 `---` 双语分隔线。技术标识符、包名、命令、链接与 `Pre-release` 等 GitHub 标记保留原文。

- **Release 名称**：只写标签本身，例如 `v1.0.0-rc1` 或 `v1.0.0`；不要添加产品名、“发布说明”“候选版”等前缀或后缀。
- **标题与摘要**：正文首行固定为 `## <标签> — <一句中文摘要>`（`—` 为 U+2014，两侧各一个空格），摘要点明本版最重要的功能或变化；空一行后用一段中文说明版本定位、支持环境与发布号。预发布另起候选版声明，明确尚需真实设备验收、不会被设为 Latest。
- **五个固定分区**：正文在概述（及预发布声明）之后只使用以下五个三级标题，按固定顺序出现：
  1. `### 本版包含`：本版实际交付的能力或修复；每条以加粗短句开头，再用具体事实解释。
  2. `### 相较 <上一版本标签> 的变化`：说明相对上一发布基线的变化；首个发布没有上一版时写 `### 相较初始实现的变化` 并据实说明没有更早的公开 Release。
  3. `### 安装`：给出与本项目发布产物相符的 OpenWrt 25.12.x（apk）与 24.10.x（opkg）步骤、项目公钥/签名索引校验和在线安装脚本说明。
  4. `### 验证`：写明本次实际运行过的门禁、复验或下载校验及其结果；真实设备与真实校园网未测试时必须明确列为未验证范围，禁止把未运行的检查写成已通过。
  5. `### 发布产物`：列出本 Release 实际发布的附件类别、包版本、架构矩阵和 i18n 精确文件名；发布产物目录存在时由生成器从实际文件核对，不用猜测的翻译版本。
- **唯一生成入口**：`.github/scripts/generate_release_notes.py` 按上述格式生成 `release-notes.md`；`.github/workflows/release.yml` 以 `--artifacts-dir artifacts --output release-notes.md` 调用它，并通过 `softprops/action-gh-release@v3` 的 `name: ${{ github.ref_name }}`、`body_path` 发布。修改版式、摘要或版本事实时，同时更新生成器、`test/test_luci_ui.py`、`docs/BUILDING.md` 及本规范，不得只在 GitHub 网页或本地临时文件里改正文而造成下次发布回退。
- **发布后回读**：推送标签后以 GitHub API 回读实际 Release，确认 `name` 等于标签、正文是中文单语五分区、`draft=false`、候选版 `prerelease=true`；若补充发布后独立复核结果，必须把可复用内容同步回生成器或按版本维护的正文来源。

## 注释规范

- **语言与总则**：Go、LuCI JS、Python、shell 等源码中的注释和文档字符串统一使用简体中文；代码标识符、命令、协议字段、类型名与必须保留的英文日志关键词保持英文。注释必须具体、清晰、客观，说明实际用途、行为约束、关键决策或兼容性原因，避免抽象评价、空话、逐行复述代码或照搬整段文档。
- **Go 文档注释**：包注释使用 `// Package <包名> ...`，每个包只保留一份；导出的常量、变量、类型、字段、函数与方法在声明前紧邻放置 `//` 文档注释，通常以被注释标识符名称开头，说明职责、参数与返回值语义、空值/零值/错误/副作用及必要的并发或幂等约束；承担关键行为的未导出函数、常量和字段也应有简洁说明。`//go:build`、`//go:embed` 等 Go 指令不得翻译或当作文案改写。
- **同步维护与准确性**：修改代码时同步更新受影响的文档注释和关键分支行内注释，尤其是改名/移动符号、修改错误文案或日志常量、调整协议关键词、配置/CLI/调度规则时；不得保留与当前实现不符的描述。注释只描述当前代码可验证的行为，不写无依据的承诺、过期 TODO、被注释掉的死代码或个人备忘；需要说明历史/兼容性原因时简述原因与约束，不引用易失效的文档章节号或行号。仅做注释维护的任务不得改动业务逻辑、签名或无关注释。
- **测试与脚本注释**：测试函数、辅助函数、fake/fixture 及非显然回归用例应在上方用中文说明验证场景、约束或陷阱，避免只重复测试名；`t.Fatalf` 等测试诊断使用中文并给出足够定位信息。LuCI JS 用 `//` 或 `/* ... */` 说明状态分支、输出处理和配置筛选原因；Python docstring 与 shell 注释说明入口、输入、边界条件及不显然的失败处理。
- **禁止事项**：注释不得包含真实账号、密码、Cookie、私有密钥、内网敏感信息或本机绝对路径；不要通过新增无关注释制造提交范围，也不要为了注释改变必须保持英文的标识符、日志文案或机器指令。

## 测试与工作流

- 改 Go 行为：先定位对应包与已有表驱动测试，补齐正常/边界/错误路径，再运行包级测试与 `python3 scripts/build.py check`。协议、登录/注销/重登、队列、退避、日志行为变化还应运行相关 Python 回归；`test/test_openwrt_auth.py` 的黑盒用例会执行实际 Go 二进制并启动本地 mock Portal，白盒/密码学用例只加载归档的 Python 参考实现。
- 改 LuCI/PO/菜单/ACL/打包或版本：运行 `python test/test_luci_ui.py`；改 YAML/工作流/开发依赖/英文拼写相关文本：安装 `requirements-dev.txt` 后运行 `python test/test_repository_quality.py`。`test/test_repository_quality.py` 会严格加载全部 YAML、跑 yamllint/codespell 并检查工作流。
- 改 CLI 子命令/返回码/UCI 字段/打包或发布流程：保持向后兼容，同步更新 `docs/` 对应文档；新增用户可见交付物时写清验证方式。
- 仓库存在被忽略的 `dist/`、`.work/`、`artifacts/`、`pytest-cache-*/` 及私有密钥路径；构建产物、测试日志、真实凭据、私有签名密钥（`/keys/apk/private-key*.pem`、`/keys/opkg/key-build`）绝不提交。仅 `keys/apk/public-key.pem`、`keys/opkg/key-build.pub` 是随仓库分发的公钥。若工作区已有未清理的 `dist/` 临时校验/打包副本或 `.work/` 等生成目录，全仓 `gofmt -l .`、`go test ./...`、仓库静态扫描可能扫到这些副本并报错；不要把它们当源码修改或提交，也不要删除不属于你的产物；必要时改为指定包测试/仅格式化改动文件并在结果中说明。
- 完成前自检：`git diff --check`、`gofmt -l`（改动文件无输出）、相关 Go/Python 测试结果，以及是否更新了测试、PO 与文档；当前仓库默认分支为 `main`。
