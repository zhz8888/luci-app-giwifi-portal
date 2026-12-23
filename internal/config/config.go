// Package config 解析 OpenWrt UCI 配置文件，并投影为 giwifi-portal 的全局配置与账号列表。
//
// UCI 解析语义与参考 Python 实现保持一致：支持单引号、双引号、裸值、空值、
// 匿名段（@type[n]）与转义；仅依赖 Go 标准库。
package config

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	// maxUCILineBytes 是单行读取上限（1 MiB）。超过上限的行整行忽略，
	// 读取端继续流式丢弃直到换行，避免恶意超长行耗尽内存。
	maxUCILineBytes = 1 << 20

	// defaultBaseURL 是配置未指定 Portal 地址时使用的默认基地址。
	defaultBaseURL = "http://10.189.1.3"
	// defaultReloginTriggerDir 是手动重登触发文件的默认目录。
	// 默认放在 root 可私有创建的运行时目录，避免 /tmp 预建链接攻击。
	defaultReloginTriggerDir = "/run/giwifi-portal/relogin"
	// envReloginTriggerDir 是覆盖重登触发目录的环境变量名。
	envReloginTriggerDir = "GIWIFI_RELOGIN_TRIGGER_DIR"
	// MaxPollInterval 是轮询间隔上限（24 小时），防止 time.Duration 乘法溢出。
	MaxPollInterval = 86400
)

// 以下正则与参考实现的 UCI 行匹配规则一致（作用于已去除行尾换行符的单行文本）。
var (
	// reNamedConfig 匹配带命名段的 config 行（config <类型> <段名>）。
	reNamedConfig = regexp.MustCompile("^\\s*config\\s+(\\S+)\\s+['\"]?(\\S+)['\"]?\\s*$")
	// reAnonConfig 匹配匿名段的 config 行（config <类型>）。
	reAnonConfig = regexp.MustCompile("^\\s*config\\s+(\\S+)\\s*$")
	// reOption 匹配 option 行，捕获选项名与原始值。
	reOption = regexp.MustCompile("^\\s*option\\s+([^\\s]+)\\s+(.*?)\\s*$")
)

// Section 表示一个 UCI 段（config 块）。
type Section struct {
	Name    string
	Type    string
	Options map[string]string
}

// Config 保存解析后的 UCI 配置。Sections 以段名为键，Order 记录段首次出现的顺序。
type Config struct {
	Sections map[string]*Section
	Order    []string
}

// newConfig 创建带已初始化 Sections 的空配置。
func newConfig() *Config {
	return &Config{Sections: make(map[string]*Section)}
}

// Lookup 按段名查找段；不存在或接收者为 nil 时返回 nil。
func (c *Config) Lookup(name string) *Section {
	if c == nil {
		return nil
	}
	return c.Sections[name]
}

// ensure 返回指定段名的段；不存在时创建并追加到 Order，已存在时更新类型并保留首次顺序。
func (c *Config) ensure(name, secType string) *Section {
	if c.Sections == nil {
		c.Sections = make(map[string]*Section)
	}
	if sec, ok := c.Sections[name]; ok {
		if sec == nil {
			sec = &Section{Name: name}
			c.Sections[name] = sec
		}
		sec.Type = secType
		if sec.Options == nil {
			sec.Options = make(map[string]string)
		}
		return sec
	}
	sec := &Section{
		Name:    name,
		Type:    secType,
		Options: make(map[string]string),
	}
	c.Sections[name] = sec
	c.Order = append(c.Order, name)
	return sec
}

// readBoundedLine 从 bufio.Reader 流式读取一行（以 \n 结尾或到达 EOF）。
// 单行超过 maxUCILineBytes 时丢弃整行并返回 tooLong=true，不分配与行等长的内存。
func readBoundedLine(br *bufio.Reader) (line []byte, tooLong bool, err error) {
	var buf []byte
	for {
		frag, e := br.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > maxUCILineBytes {
				tooLong = true
				buf = nil
			} else if len(frag) > 0 {
				buf = append(buf, frag...)
			}
		}
		if e == bufio.ErrBufferFull {
			continue
		}
		if e != nil {
			if e == io.EOF {
				if len(buf) == 0 && !tooLong {
					return nil, false, io.EOF
				}
				return buf, tooLong, nil
			}
			return nil, false, e
		}
		return buf, tooLong, nil
	}
}

// stripUCIComment 去掉一行中位于引号外、未被转义的 # 注释，保留引号内的 #。
// libuci 在解析取值时遇到引号外的 # 即终止到行尾，单引号内反斜杠不转义，
// 双引号内反斜杠转义下一个字符。
func stripUCIComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		if quote == '"' {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == '"' {
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			if i+1 < len(line) {
				i++
			}
		case '\'', '"':
			quote = c
		case '#':
			return line[:i]
		}
	}
	return line
}

// ParseUCI 从 r 流式解析 UCI 文本并返回配置。
// 读取错误时返回非 nil 的空 Config 和错误；nil reader 返回空 Config。
func ParseUCI(r io.Reader) (*Config, error) {
	cfg := newConfig()
	if r == nil {
		return cfg, nil
	}
	br := bufio.NewReaderSize(r, 64*1024)
	// typeSeq 记录每种类型已经出现的全部段数（含命名段）；与 libuci 的
	// @type[n] 一样，n 是同类型全部段的序号，而不是仅匿名段的序号。
	typeSeq := make(map[string]int)
	var cur *Section
	for {
		raw, tooLong, err := readBoundedLine(br)
		if err != nil {
			if err == io.EOF {
				break
			}
			return newConfig(), err
		}
		if tooLong {
			continue // 超长行整行忽略，后续行照常解析
		}
		// 与 Python 文本模式的通用换行一致：先去掉行尾 \n 再去掉 \r。
		line := strings.TrimSuffix(string(raw), "\n")
		line = strings.TrimSuffix(line, "\r")
		line = strings.ToValidUTF8(line, "\uFFFD")
		line = stripUCIComment(line)

		// 命名段：config type 'name' / "name" / name，允许行尾空白。
		if m := reNamedConfig.FindStringSubmatch(line); m != nil {
			secType := strings.Trim(m[1], "'\"")
			name := strings.Trim(m[2], "'\"")
			if _, exists := cfg.Sections[name]; !exists {
				typeSeq[secType]++
			}
			cur = cfg.ensure(name, secType)
			continue
		}
		// 匿名段：config type，按 @type[n] 命名（n 为其在同类型全部段中的序号）；
		// 若已有同名键则递增序号跳过，避免覆盖命名段。
		if m := reAnonConfig.FindStringSubmatch(line); m != nil {
			secType := strings.Trim(m[1], "'\"")
			idx := typeSeq[secType]
			name := fmt.Sprintf("@%s[%d]", secType, idx)
			for {
				if _, exists := cfg.Sections[name]; !exists {
					break
				}
				idx++
				name = fmt.Sprintf("@%s[%d]", secType, idx)
			}
			typeSeq[secType] = idx + 1
			cur = cfg.ensure(name, secType)
			continue
		}
		// option 仅归属最近的 config 段；之前无段则忽略。
		if m := reOption.FindStringSubmatch(line); m != nil && cur != nil {
			key := m[1]
			val := strings.TrimSpace(m[2])
			if len(val) >= 2 && val[0] == val[len(val)-1] && (val[0] == '\'' || val[0] == '"') {
				quote := val[0]
				val = val[1 : len(val)-1]
				if quote == '\'' {
					// 单引号：'a'\''b' → a'b
					val = strings.ReplaceAll(val, "'\\''", "'")
				} else {
					// 双引号：先还原 \"，再还原 \\（与参考实现的替换顺序一致）。
					val = strings.ReplaceAll(val, "\\\"", "\"")
					val = strings.ReplaceAll(val, "\\\\", "\\")
				}
			}
			if cur.Options == nil {
				cur.Options = make(map[string]string)
			}
			cur.Options[key] = val
		}
	}
	return cfg, nil
}

// LoadUCI 读取并解析指定路径的 UCI 文件。
// 文件不存在或读取失败时返回非 nil 的空 Config 与错误，调用方可安全地按空配置处理。
func LoadUCI(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return newConfig(), err
	}
	defer f.Close()
	cfg, err := ParseUCI(f)
	if err != nil {
		return newConfig(), err
	}
	if cfg == nil {
		cfg = newConfig()
	}
	return cfg, nil
}

// Pick 从段中读取选项值；段不存在、键缺失或值为空串时返回 defaultValue。
func Pick(s *Section, key, defaultValue string) string {
	if s == nil || s.Options == nil {
		return defaultValue
	}
	v, ok := s.Options[key]
	if !ok || v == "" {
		return defaultValue
	}
	return v
}

// ParseBool 解析 UCI 布尔值：1/true/yes/on（忽略大小写）为真，其余非空值为假；
// 空串返回 def。不做首尾空白裁剪，与参考实现的 ".lower() in (...)" 判定一致。
func ParseBool(value string, def bool) bool {
	if value == "" {
		return def
	}
	switch strings.ToLower(value) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// parseExplicitFalse 判断选项是否显式为假值（0/false/no/off，忽略大小写）。
// 用于默认开启的开关：缺失、空值或无法识别的取值都保持默认开启。
func parseExplicitFalse(value string) bool {
	switch strings.ToLower(value) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// ValidIfaceName 校验 Linux 接口名：非空、不为 . 或 ..、不以 - 开头、不超过 64 字节、仅含 [A-Za-z0-9_.:@-]。
// 用于拒绝路径穿越/选项注入类配置值。
func ValidIfaceName(iface string) bool {
	if iface == "" || iface == "." || iface == ".." || iface[0] == '-' || len(iface) > 64 {
		return false
	}
	for i := 0; i < len(iface); i++ {
		c := iface[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '_', '.', ':', '@', '-':
			continue
		}
		return false
	}
	return true
}

// GlobalConfig 是 main 段的全局配置投影。
type GlobalConfig struct {
	BaseURL             string
	Interval            int
	IfaceRestartEnabled bool
	IfaceRestartTime    string
	ReloginEnabled      bool
	ReloginTime         string
	ReloginJitter       int
	Enabled             bool
	UA3FSyncUA          string
	ECMPEnabled         bool
	ReloginTriggerDir   string
}

// DefaultGlobal 返回全部全局配置的默认值。
// ReloginTriggerDir 可由环境变量 GIWIFI_RELOGIN_TRIGGER_DIR 覆盖（测试用），空值回退默认路径。
func DefaultGlobal() GlobalConfig {
	triggerDir := defaultReloginTriggerDir
	if v := os.Getenv(envReloginTriggerDir); v != "" {
		triggerDir = v
	}
	return GlobalConfig{
		BaseURL:             defaultBaseURL,
		Interval:            30,
		IfaceRestartEnabled: false,
		IfaceRestartTime:    "04:00",
		ReloginEnabled:      false,
		ReloginTime:         "04:30",
		ReloginJitter:       8,
		Enabled:             false,
		UA3FSyncUA:          "",
		ECMPEnabled:         true,
		ReloginTriggerDir:   triggerDir,
	}
}

// atoiWithDefault 解析十进制整数（允许首尾空白，与 Python int() 的常见输入一致），失败返回 def。
func atoiWithDefault(value string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return def
	}
	return v
}

// LoadGlobal 从 UCI 文件投影 main 段全局配置；文件缺失/读取失败或选项非法时使用默认值。
func LoadGlobal(path string) GlobalConfig {
	g := DefaultGlobal()
	cfg, err := LoadUCI(path)
	if err != nil || cfg == nil {
		return g
	}
	main := cfg.Lookup("main")
	if main == nil {
		return g
	}

	g.BaseURL = strings.TrimRight(Pick(main, "base_url", defaultBaseURL), "/")

	g.Interval = atoiWithDefault(Pick(main, "interval", "30"), 30)
	if g.Interval < 10 {
		g.Interval = 10
	}
	if g.Interval > MaxPollInterval {
		g.Interval = MaxPollInterval
	}

	g.IfaceRestartEnabled = ParseBool(Pick(main, "iface_restart_enabled", "0"), false)
	g.IfaceRestartTime = Pick(main, "iface_restart_time", "04:00")
	g.ReloginEnabled = ParseBool(Pick(main, "relogin_enabled", "0"), false)
	g.ReloginTime = Pick(main, "relogin_time", "04:30")

	g.ReloginJitter = atoiWithDefault(Pick(main, "relogin_jitter", "8"), 8)
	if g.ReloginJitter < 0 {
		g.ReloginJitter = 0
	}
	if g.ReloginJitter > 300 {
		g.ReloginJitter = 300
	}

	g.Enabled = ParseBool(Pick(main, "enabled", "0"), false)
	g.UA3FSyncUA = Pick(main, "ua3f_sync_ua", "")
	// ECMP 默认开启：仅当 main.ecmp_enabled 显式为假值（0/false/no/off）时才关闭。
	g.ECMPEnabled = parseExplicitFalse(Pick(main, "ecmp_enabled", "1"))
	return g
}

// Account 是 account 段的账号配置投影。
type Account struct {
	Name       string
	Interface  string
	Username   string
	Password   string
	DeviceType string
	DeviceUA   string
	AutoRebind bool
	Enabled    bool
	Weight     int
	// WifiWAN 指向 wifi_wan 段名；非空时认证出接口由该无线上联当前的 l3_device 动态解析。
	WifiWAN string
}

// WifiWAN 是 wifi_wan 段的配置投影，描述一个由插件管理的无线客户端（STA）上联。
type WifiWAN struct {
	Name       string
	Enabled    bool
	Radio      string
	SSID       string
	BSSID      string
	Encryption string
	Key        string
	Network    string
}

// EffectiveNetwork 返回该无线上联使用的 netifd 逻辑接口名。
// 配置未指定 network 时默认 giwifi_wwan_<段名>，避免与用户自建 logical interface 冲突。
func (w WifiWAN) EffectiveNetwork() string {
	if w.Network != "" {
		return w.Network
	}
	return "giwifi_wwan_" + w.Name
}

// wifiWANSectionPattern 限定 wifi_wan 段名与引用值仅含字母、数字与下划线。
var wifiWANSectionPattern = regexp.MustCompile("^[A-Za-z0-9_]+$")

// ValidWifiWANSectionName 判断 wifi_wan 段名（以及 account.wifi_wan 引用）是否合法。
func ValidWifiWANSectionName(name string) bool {
	return name != "" && len(name) <= 64 && wifiWANSectionPattern.MatchString(name)
}

// LoadWifiWANsReport 按配置顺序加载 wifi_wan 段并返回告警列表。
// 段名非法（无法安全用于 uci 命令）的段被跳过并产生英文告警；字段是否完整由 wifimanage 校验。
func LoadWifiWANsReport(path string) ([]WifiWAN, []string) {
	wans := make([]WifiWAN, 0)
	warnings := make([]string, 0)
	cfg, err := LoadUCI(path)
	if err != nil || cfg == nil {
		return wans, warnings
	}
	for _, name := range cfg.Order {
		sec := cfg.Sections[name]
		if sec == nil || sec.Type != "wifi_wan" {
			continue
		}
		if !ValidWifiWANSectionName(name) {
			warnings = append(warnings, fmt.Sprintf("[giwifi-portal] Skipping wifi_wan %s: invalid section name", name))
			continue
		}
		wans = append(wans, WifiWAN{
			Name:       name,
			Enabled:    ParseBool(Pick(sec, "enabled", "1"), true),
			Radio:      Pick(sec, "radio", ""),
			SSID:       sec.Options["ssid"],
			BSSID:      strings.ToLower(Pick(sec, "bssid", "")),
			Encryption: strings.ToLower(Pick(sec, "encryption", "psk2")),
			Key:        sec.Options["key"],
			Network:    Pick(sec, "network", ""),
		})
	}
	return wans, warnings
}

// LoadWifiWANs 加载 wifi_wan 段并丢弃告警，等价于 LoadWifiWANsReport 的第一个返回值。
func LoadWifiWANs(path string) []WifiWAN {
	wans, _ := LoadWifiWANsReport(path)
	return wans
}

// parseWeight 解析账号权重：非数字或缺失回退 1，并钳位到 1..100。
func parseWeight(value string) int {
	v, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 1
	}
	if v < 1 {
		return 1
	}
	if v > 100 {
		return 100
	}
	return v
}

// LoadAccounts 加载已启用账号并丢弃告警，等价于 LoadAccountsReport 的第一个返回值。
func LoadAccounts(path string) []Account {
	accounts, _ := LoadAccountsReport(path)
	return accounts
}

// LoadAccountsReport 按配置顺序加载账号并返回告警列表（每条不含换行符）。
//
// 仅返回启用、用户名/密码非空、绑定接口合法且接口未被先前账号占用的账号。
// 接口为空允许保留（由系统默认路由认证）；接口唯一性只比较非空接口。
func LoadAccountsReport(path string) ([]Account, []string) {
	accounts := make([]Account, 0)
	warnings := make([]string, 0)
	cfg, err := LoadUCI(path)
	if err != nil || cfg == nil {
		return accounts, warnings
	}
	// wifiWANs 记录可被账号引用的 wifi_wan 段名及其启用状态。
	wifiWANs := make(map[string]bool)
	for _, name := range cfg.Order {
		if sec := cfg.Sections[name]; sec != nil && sec.Type == "wifi_wan" {
			wifiWANs[name] = ParseBool(Pick(sec, "enabled", "1"), true)
		}
	}
	ifaceOwner := make(map[string]string)
	wifiWANOwner := make(map[string]string)
	for _, name := range cfg.Order {
		sec := cfg.Sections[name]
		if sec == nil || sec.Type != "account" {
			continue // 只处理 account 段（跳过 main 等非账号段）
		}
		if !ParseBool(Pick(sec, "enabled", "1"), true) {
			continue
		}
		wifiWAN := sec.Options["wifi_wan"]
		iface := sec.Options["interface"]
		username := sec.Options["username"]
		password := sec.Options["password"]
		if username == "" || password == "" {
			continue // 账号或密码不完整，静默跳过
		}
		if wifiWAN != "" {
			if !ValidWifiWANSectionName(wifiWAN) {
				warnings = append(warnings, fmt.Sprintf("[giwifi-portal] Skipping account %s: invalid wifi_wan reference", name))
				continue
			}
			enabled, exists := wifiWANs[wifiWAN]
			if !exists {
				warnings = append(warnings, fmt.Sprintf("[giwifi-portal] Skipping account %s: wifi_wan %s does not exist", name, wifiWAN))
				continue
			}
			if !enabled {
				warnings = append(warnings, fmt.Sprintf("[giwifi-portal] Skipping account %s: wifi_wan %s is disabled", name, wifiWAN))
				continue
			}
			if owner, taken := wifiWANOwner[wifiWAN]; taken {
				warnings = append(warnings, fmt.Sprintf(
					"[giwifi-portal] WiFi uplink %s is already bound by account %s; skipping account %s (the same wifi_wan cannot be bound by multiple accounts)",
					wifiWAN, owner, name))
				continue
			}
			wifiWANOwner[wifiWAN] = name
			// 静态 interface 对绑定 wifi_wan 的账号不生效，避免设备名变化后误绑到其他 WAN。
			iface = ""
			accounts = append(accounts, Account{
				Name:       name,
				Username:   username,
				Password:   password,
				DeviceType: strings.ToLower(Pick(sec, "device_type", "windows")),
				DeviceUA:   sec.Options["device_ua"],
				AutoRebind: ParseBool(Pick(sec, "auto_rebind", "0"), false),
				Enabled:    true,
				Weight:     parseWeight(Pick(sec, "weight", "1")),
				WifiWAN:    wifiWAN,
			})
			continue
		}
		if iface != "" && !ValidIfaceName(iface) {
			warnings = append(warnings, fmt.Sprintf("[giwifi-portal] Skipping account %s: invalid interface name", name))
			continue
		}
		if iface != "" {
			if owner, exists := ifaceOwner[iface]; exists {
				warnings = append(warnings, fmt.Sprintf(
					"[giwifi-portal] Interface %s is already bound by account %s; skipping account %s (the same interface cannot be bound by multiple accounts)",
					iface, owner, name))
				continue
			}
			ifaceOwner[iface] = name
		}
		accounts = append(accounts, Account{
			Name:       name,
			Interface:  iface,
			Username:   username,
			Password:   password,
			DeviceType: strings.ToLower(Pick(sec, "device_type", "windows")),
			DeviceUA:   sec.Options["device_ua"],
			AutoRebind: ParseBool(Pick(sec, "auto_rebind", "0"), false),
			Enabled:    true,
			Weight:     parseWeight(Pick(sec, "weight", "1")),
		})
	}
	return accounts, warnings
}

// Conflict 描述同一接口被两个账号重复绑定的冲突：First 为首次绑定者，Second 为后来者。
type Conflict struct {
	Interface string
	First     string
	Second    string
}

// WiFiConflict 描述同一 wifi_wan 段被两个账号重复引用的冲突。
type WiFiConflict struct {
	WiFiWAN string
	First   string
	Second  string
}

// CheckWiFiWANConfig 遍历全部 account 段（无论是否启用、账号是否完整），
// 对非空 wifi_wan 引用做字符串级重复检测；引用是否存在由加载时校验。
func CheckWiFiWANConfig(path string) []WiFiConflict {
	conflicts := make([]WiFiConflict, 0)
	cfg, err := LoadUCI(path)
	if err != nil || cfg == nil {
		return conflicts
	}
	owner := make(map[string]string)
	for _, name := range cfg.Order {
		sec := cfg.Sections[name]
		if sec == nil || sec.Type != "account" {
			continue
		}
		wan := sec.Options["wifi_wan"]
		if wan == "" {
			continue
		}
		if first, exists := owner[wan]; exists {
			conflicts = append(conflicts, WiFiConflict{WiFiWAN: wan, First: first, Second: name})
			continue
		}
		owner[wan] = name
	}
	return conflicts
}

// CheckConfig 遍历全部 account 段（无论是否启用、账号是否完整），
// 对非空 interface 做字符串级重复检测。接口名是否合法不影响比较。
func CheckConfig(path string) []Conflict {
	conflicts := make([]Conflict, 0)
	cfg, err := LoadUCI(path)
	if err != nil || cfg == nil {
		return conflicts
	}
	ifaceOwner := make(map[string]string)
	for _, name := range cfg.Order {
		sec := cfg.Sections[name]
		if sec == nil || sec.Type != "account" {
			continue
		}
		// 绑定 wifi_wan 的账号忽略静态 interface，只参与 CheckWiFiWANConfig 的引用冲突检测。
		if sec.Options["wifi_wan"] != "" {
			continue
		}
		iface := sec.Options["interface"]
		if iface == "" {
			continue
		}
		if first, exists := ifaceOwner[iface]; exists {
			conflicts = append(conflicts, Conflict{Interface: iface, First: first, Second: name})
			continue
		}
		ifaceOwner[iface] = name
	}
	return conflicts
}

const (
	selectorInterface = "@interface:"
	selectorUsername  = "@username:"
	selectorSection   = "@section:"
)

// matchAccountsBy 返回满足字段精确匹配的全部账号。
func matchAccountsBy(accounts []Account, pred func(Account) bool) []Account {
	matched := make([]Account, 0)
	for _, a := range accounts {
		if pred(a) {
			matched = append(matched, a)
		}
	}
	return matched
}

// AccountsMatching 精确匹配账号：
//   - 显式类型选择器 @interface:<接口>、@username:<用户名>、@section:<段名>
//     只按对应字段匹配，避免不同字段同名时误操作其他账号；
//   - 旧式裸标识保留段名 → 接口 → 用户名的优先级，命中多个时全部返回。
//
// 均未命中返回空切片。
func AccountsMatching(accounts []Account, target string) []Account {
	if value, ok := strings.CutPrefix(target, selectorInterface); ok {
		return matchAccountsBy(accounts, func(a Account) bool { return a.Interface == value })
	}
	if value, ok := strings.CutPrefix(target, selectorUsername); ok {
		return matchAccountsBy(accounts, func(a Account) bool { return a.Username == value })
	}
	if value, ok := strings.CutPrefix(target, selectorSection); ok {
		return matchAccountsBy(accounts, func(a Account) bool { return a.Name == value })
	}
	if m := matchAccountsBy(accounts, func(a Account) bool { return a.Name == target }); len(m) > 0 {
		return m
	}
	if m := matchAccountsBy(accounts, func(a Account) bool { return a.Interface == target }); len(m) > 0 {
		return m
	}
	if m := matchAccountsBy(accounts, func(a Account) bool { return a.Username == target }); len(m) > 0 {
		return m
	}
	return []Account{}
}

// ResolveAccounts 先使用 AccountsMatching 的显式选择器或旧式优先级；
// @section:<匿名段ID> 或旧式裸标识未命中时，调用 lookup(target) 反查匿名段
// 用户名，再按 username 匹配全部同账号。lookup 可为 nil。
func ResolveAccounts(accounts []Account, target string, lookup func(sectionID string) (string, bool)) []Account {
	if matched := AccountsMatching(accounts, target); len(matched) > 0 {
		return matched
	}
	// 显式 @interface:/@username: 未命中不得再按其他字段回退；@section:
	// 允许查匿名段内部 ID，其余显式前缀直接视为无匹配。
	if strings.HasPrefix(target, "@") && !strings.HasPrefix(target, selectorSection) {
		return []Account{}
	}
	if lookup == nil {
		return []Account{}
	}
	target = strings.TrimPrefix(target, selectorSection)
	resolved, ok := lookup(target)
	if !ok || resolved == "" {
		return []Account{}
	}
	return matchAccountsBy(accounts, func(a Account) bool { return a.Username == resolved })
}
