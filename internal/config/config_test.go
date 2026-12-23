package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTemp 在 t.TempDir() 下写入 UCI 文本并返回路径。
func writeTemp(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "giwifi-portal")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatalf("写入临时 UCI 失败: %v", err)
	}
	return path
}

// optionMap 把配置投影成 {段名: {选项: 值}}，忽略段类型，便于与 Python 夹具对照。
func optionMap(cfg *Config) map[string]map[string]string {
	out := make(map[string]map[string]string, len(cfg.Sections))
	for name, sec := range cfg.Sections {
		opts := make(map[string]string, len(sec.Options))
		for k, v := range sec.Options {
			opts[k] = v
		}
		out[name] = opts
	}
	return out
}

// equalMap 判断两个二层字符串映射是否逐键相等。
func equalMap(a, b map[string]map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || len(av) != len(bv) {
			return false
		}
		for kk, vv := range av {
			if bv[kk] != vv {
				return false
			}
		}
	}
	return true
}

// TestParseUCIReferenceFixtures 覆盖参考 Python 测试 test_uci_parse 的 7 类夹具：
// 单引号、单引号内转义、双引号转义、裸值、空值、匿名段 0/1。
func TestParseUCIReferenceFixtures(t *testing.T) {
	cases := []struct {
		name string
		text string
		want map[string]map[string]string
	}{
		{
			name: "单引号",
			text: "config test 't'\noption username 'abc'",
			want: map[string]map[string]string{"t": {"username": "abc"}},
		},
		{
			name: "单引号内转义",
			text: "config test 't'\noption pass 'a'\\''b'",
			want: map[string]map[string]string{"t": {"pass": "a'b"}},
		},
		{
			name: "双引号转义",
			text: "config test 't'\noption p2 \"x\\\"y\"",
			want: map[string]map[string]string{"t": {"p2": "x\"y"}},
		},
		{
			name: "裸值",
			text: "config test 't'\noption p3 plain",
			want: map[string]map[string]string{"t": {"p3": "plain"}},
		},
		{
			name: "空值",
			text: "config test 't'\noption empty ''",
			want: map[string]map[string]string{"t": {"empty": ""}},
		},
		{
			name: "匿名段0",
			text: "config account\noption username 'u1'",
			want: map[string]map[string]string{"@account[0]": {"username": "u1"}},
		},
		{
			name: "匿名段0与1",
			text: "config account\noption username 'u1'\nconfig account\noption username 'u2'",
			want: map[string]map[string]string{
				"@account[0]": {"username": "u1"},
				"@account[1]": {"username": "u2"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseUCI(strings.NewReader(tc.text + "\n"))
			if err != nil {
				t.Fatalf("ParseUCI 返回错误: %v", err)
			}
			if got := optionMap(cfg); !equalMap(got, tc.want) {
				t.Fatalf("%q -> %v, 期望 %v", tc.text, got, tc.want)
			}
		})
	}
}

// TestParseUCIUnknownLinesIgnored 校验格式不匹配的行、注释与无段 option 均被忽略。
func TestParseUCIUnknownLinesIgnored(t *testing.T) {
	text := strings.Join([]string{
		"option orphan 'x'",
		"# 注释行",
		"config giwifi 'main'",
		"\toption enabled '1'",
		"\tlist foo 'bar'",
		"\tbroken line without keyword",
		"config",
		"\toption ignored 'v'",
		"",
	}, "\n")
	cfg, err := ParseUCI(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	if len(cfg.Sections) != 1 {
		t.Fatalf("期望只解析出 main 段，得到 %d 段: %v", len(cfg.Sections), cfg.Order)
	}
	main := cfg.Lookup("main")
	if main == nil || main.Type != "giwifi" {
		t.Fatalf("main 段解析错误: %+v", main)
	}
	if got := main.Options["enabled"]; got != "1" {
		t.Fatalf("main.enabled = %q, 期望 1", got)
	}
	if _, ok := main.Options["foo"]; ok {
		t.Fatalf("list 行不应被解析为 option: %v", main.Options)
	}
	// 裸 "config" 行不匹配任一 config 规则，不开启新段，后续 option 仍归属 main。
	if got := main.Options["ignored"]; got != "v" {
		t.Fatalf("裸 config 行后的 option 应归属 main，得到 %q", got)
	}
}

// TestParseUCIMixedAndDuplicateSections 校验匿名与命名混排、重复命名段合并并保留首次顺序。
func TestParseUCIMixedAndDuplicateSections(t *testing.T) {
	text := strings.Join([]string{
		"config giwifi 'main'",
		"\toption enabled '1'",
		"config account",
		"\toption username 'u1'",
		"config account 'eth0'",
		"\toption username 'u2'",
		"config account",
		"\toption username 'u3'",
		"config account 'eth0'",
		"\toption device_type 'ipad'",
		"",
	}, "\n")
	cfg, err := ParseUCI(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	// 匿名段序号与 libuci 一致：按同类型全部段（含命名段）计数，
	// 因此第二个匿名 account 在顺序上是第 3 个 account 段，即 @account[2]。
	wantOrder := []string{"main", "@account[0]", "eth0", "@account[2]"}
	if strings.Join(cfg.Order, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("段顺序 = %v, 期望 %v", cfg.Order, wantOrder)
	}
	eth0 := cfg.Lookup("eth0")
	if eth0 == nil {
		t.Fatalf("eth0 段缺失")
	}
	if eth0.Options["username"] != "u2" || eth0.Options["device_type"] != "ipad" {
		t.Fatalf("重复命名段应合并选项，得到 %v", eth0.Options)
	}
	if cfg.Lookup("@account[2]") == nil || cfg.Lookup("@account[2]").Options["username"] != "u3" {
		t.Fatalf("第三个 account 段应为 @account[2]，得到 %v", cfg.Order)
	}
}

// TestParseUCIAnonymousOrdinalIncludesNamed 校验命名段也计入 @type[n] 序号。
func TestParseUCIAnonymousOrdinalIncludesNamed(t *testing.T) {
	text := strings.Join([]string{
		"config account 'campus'",
		"\toption username 'named'",
		"config account",
		"\toption username 'anon'",
		"config giwifi 'main'",
		"\toption enabled '1'",
		"config status 'status'",
		"",
	}, "\n")
	cfg, err := ParseUCI(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	if strings.Join(cfg.Order, ",") != "campus,@account[1],main,status" {
		t.Fatalf("段顺序 = %v", cfg.Order)
	}
	if got := cfg.Lookup("@account[1]").Options["username"]; got != "anon" {
		t.Fatalf("@account[1].username = %q，期望 anon", got)
	}
	if cfg.Lookup("@account[0]") != nil {
		t.Fatal("@account[0] 指向命名段 campus，不应再生成同名匿名段")
	}
}

// TestParseUCIInlineComments 校验引号外行内注释被忽略、引号内 # 与转义 # 保留。
func TestParseUCIInlineComments(t *testing.T) {
	text := strings.Join([]string{
		"# 整行注释",
		"config giwifi 'main' # 段尾注释",
		"\toption enabled '1' # 开关",
		"config account 'campus' # 带注释的段",
		"\toption username 'user' # 行尾",
		"\toption password 'p#ss' # 单引号内的 # 保留",
		"\toption device_ua \"UA/1.0 # hash\" # 双引号内的 # 保留",
		"\toption interface eth0#注释",
		"\toption device_type 'ipad'\t# 制表符后的注释",
		"",
	}, "\n")
	cfg, err := ParseUCI(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	if len(cfg.Sections) != 2 {
		t.Fatalf("应解析 main 与 campus 两段，得到 %v", cfg.Order)
	}
	main := cfg.Lookup("main")
	if main == nil || main.Options["enabled"] != "1" {
		t.Fatalf("main 段解析错误: %+v", main)
	}
	campus := cfg.Lookup("campus")
	if campus == nil {
		t.Fatal("带行尾注释的 config account 未识别")
	}
	if campus.Type != "account" {
		t.Fatalf("campus 类型 = %q", campus.Type)
	}
	want := map[string]string{
		"username":    "user",
		"password":    "p#ss",
		"device_ua":   "UA/1.0 # hash",
		"interface":   "eth0",
		"device_type": "ipad",
	}
	for k, v := range want {
		if got := campus.Options[k]; got != v {
			t.Errorf("campus.%s = %q，期望 %q", k, got, v)
		}
	}
}

// TestParseUCIAnonymousSkipsExistingName 校验匿名段序号遇已有同名键时递增跳过。
func TestParseUCIAnonymousSkipsExistingName(t *testing.T) {
	text := strings.Join([]string{
		"config account '@account[0]'",
		"\toption username 'named'",
		"config account",
		"\toption username 'anon'",
		"",
	}, "\n")
	cfg, err := ParseUCI(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	if cfg.Lookup("@account[1]") == nil {
		t.Fatalf("匿名段应跳过已存在的 @account[0]，实际段: %v", cfg.Order)
	}
	if got := cfg.Lookup("@account[0]").Options["username"]; got != "named" {
		t.Fatalf("@account[0].username = %q, 期望 named（命名段不被覆盖）", got)
	}
	if got := cfg.Lookup("@account[1]").Options["username"]; got != "anon" {
		t.Fatalf("@account[1].username = %q, 期望 anon", got)
	}
}

// TestParseUCILongLineBounded 校验超长行不崩溃、不阻断后续解析。
func TestParseUCILongLineBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("config giwifi 'main'\n")
	b.WriteString("\toption enabled '1'\n")
	b.WriteString("\toption huge '")
	b.WriteString(strings.Repeat("A", 3<<20)) // 3 MiB，超过单行上限
	b.WriteString("'\n")
	b.WriteString("config account 'a1'\n")
	b.WriteString("\toption username 'u1'\n")
	b.WriteString("\toption password 'p1'\n")

	cfg, err := ParseUCI(strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("超长行不应导致解析错误: %v", err)
	}
	main := cfg.Lookup("main")
	if main == nil || main.Options["enabled"] != "1" {
		t.Fatalf("超长行前的配置应正常解析: %+v", main)
	}
	if _, ok := main.Options["huge"]; ok {
		t.Fatalf("超长行应被整行丢弃")
	}
	acc := cfg.Lookup("a1")
	if acc == nil || acc.Options["username"] != "u1" {
		t.Fatalf("超长行后的配置应继续解析: %+v", acc)
	}
}

// TestParseUCIInvalidUTF8 校验非法 UTF-8 字节被替换而不报错。
func TestParseUCIInvalidUTF8(t *testing.T) {
	raw := []byte("config test 't'\noption v 'a\xffb'\n")
	cfg, err := ParseUCI(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	got := cfg.Lookup("t").Options["v"]
	if !strings.HasPrefix(got, "a") || !strings.HasSuffix(got, "b") {
		t.Fatalf("非法字节应被替换后保留其余内容，得到 %q", got)
	}
}

// TestParseUCINilReader 校验 nil reader 返回空配置且不 panic。
func TestParseUCINilReader(t *testing.T) {
	cfg, err := ParseUCI(nil)
	if err != nil {
		t.Fatalf("nil reader 不应返回错误: %v", err)
	}
	if cfg == nil || len(cfg.Sections) != 0 {
		t.Fatalf("nil reader 应返回空配置: %+v", cfg)
	}
	if cfg.Lookup("missing") != nil {
		t.Fatalf("缺失段应返回 nil")
	}
}

// TestLoadUCIMissingOrUnreadable 校验文件不存在/不可读时返回空配置且不 panic。
func TestLoadUCIMissingOrUnreadable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	cfg, err := LoadUCI(missing)
	if err == nil {
		t.Fatalf("缺失文件应返回错误")
	}
	if cfg == nil || len(cfg.Sections) != 0 {
		t.Fatalf("缺失文件应返回非 nil 空配置: %+v", cfg)
	}
	// 目录路径：不同平台错误时机不同，但都必须返回空配置且不 panic。
	if cfg, _ := LoadUCI(t.TempDir()); cfg == nil || len(cfg.Sections) != 0 {
		t.Fatalf("目录路径应返回非 nil 空配置: %+v", cfg)
	}
}

// TestPickAndParseBool 校验取值回退与布尔解析。
func TestPickAndParseBool(t *testing.T) {
	sec := &Section{Name: "main", Type: "giwifi", Options: map[string]string{
		"enabled": "1",
		"empty":   "",
		"flag":    "true",
	}}
	if got := Pick(sec, "enabled", "0"); got != "1" {
		t.Fatalf("Pick(enabled) = %q", got)
	}
	if got := Pick(sec, "empty", "dflt"); got != "dflt" {
		t.Fatalf("空值应回退默认，得到 %q", got)
	}
	if got := Pick(sec, "missing", "dflt"); got != "dflt" {
		t.Fatalf("缺失键应回退默认，得到 %q", got)
	}
	if got := Pick(nil, "missing", "dflt"); got != "dflt" {
		t.Fatalf("nil 段应回退默认，得到 %q", got)
	}

	bools := []struct {
		in   string
		def  bool
		want bool
	}{
		{"1", false, true},
		{"true", false, true},
		{"TRUE", false, true},
		{"Yes", false, true},
		{"ON", false, true},
		{"0", true, false},
		{"off", true, false},
		{"random", true, false},
		{"", true, true},
		{"", false, false},
	}
	for _, tc := range bools {
		if got := ParseBool(tc.in, tc.def); got != tc.want {
			t.Fatalf("ParseBool(%q, %v) = %v, 期望 %v", tc.in, tc.def, got, tc.want)
		}
	}
}

// TestValidIfaceName 覆盖合法/非法接口名。
func TestValidIfaceName(t *testing.T) {
	valid := []string{"eth0", "br-lan", "wlan0.1", "pppoe-wan", "wg0@5", "A_b:c-d.e", "0"}
	for _, name := range valid {
		if !ValidIfaceName(name) {
			t.Fatalf("%q 应判定为合法接口名", name)
		}
	}
	invalid := []string{"", ".", "..", "-eth0", "--x", "eth0/1", "eth 0", "接口", "eth0;rm", "eth0|cat", "a\nb", "../etc", strings.Repeat("a", 65)}
	for _, name := range invalid {
		if ValidIfaceName(name) {
			t.Fatalf("%q 应判定为非法接口名", name)
		}
	}
}

// TestGlobalDefaults 校验缺失文件/缺失 main 段时的默认全局配置。
func TestGlobalDefaults(t *testing.T) {
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", "")
	want := GlobalConfig{
		BaseURL:             "http://10.189.1.3",
		Interval:            30,
		IfaceRestartEnabled: false,
		IfaceRestartTime:    "04:00",
		ReloginEnabled:      false,
		ReloginTime:         "04:30",
		ReloginJitter:       8,
		Enabled:             false,
		UA3FSyncUA:          "",
		ECMPEnabled:         true,
		ReloginTriggerDir:   "/run/giwifi-portal/relogin",
	}
	if got := DefaultGlobal(); got != want {
		t.Fatalf("DefaultGlobal() = %+v, 期望 %+v", got, want)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if got := LoadGlobal(missing); got != want {
		t.Fatalf("缺失文件 LoadGlobal = %+v, 期望默认值", got)
	}
	noMain := writeTemp(t, "config account 'a'\n\toption username 'u'\n")
	if got := LoadGlobal(noMain); got != want {
		t.Fatalf("无 main 段 LoadGlobal = %+v, 期望默认值", got)
	}
}

// TestGlobalOverrides 校验 main 段取值、去尾斜杠、空值回退与 ECMP 默认开启。
func TestGlobalOverrides(t *testing.T) {
	text := strings.Join([]string{
		"config giwifi 'main'",
		"\toption base_url 'http://1.2.3.4:8080///'",
		"\toption interval '60'",
		"\toption iface_restart_enabled '1'",
		"\toption iface_restart_time '05:10'",
		"\toption relogin_enabled 'yes'",
		"\toption relogin_time '03:15'",
		"\toption relogin_jitter '12'",
		"\toption enabled '1'",
		"\toption ua3f_sync_ua 'iphone'",
		"\toption ecmp_enabled '0'",
		"",
	}, "\n")
	g := LoadGlobal(writeTemp(t, text))
	if g.BaseURL != "http://1.2.3.4:8080" {
		t.Fatalf("BaseURL = %q, 期望去掉尾部斜杠", g.BaseURL)
	}
	if g.Interval != 60 {
		t.Fatalf("Interval = %d, 期望 60", g.Interval)
	}
	if !g.IfaceRestartEnabled || g.IfaceRestartTime != "05:10" {
		t.Fatalf("接口重启配置错误: %+v", g)
	}
	if !g.ReloginEnabled || g.ReloginTime != "03:15" || g.ReloginJitter != 12 {
		t.Fatalf("强制重登配置错误: %+v", g)
	}
	if !g.Enabled {
		t.Fatalf("Enabled 应为 true")
	}
	if g.UA3FSyncUA != "iphone" {
		t.Fatalf("UA3FSyncUA = %q", g.UA3FSyncUA)
	}
	if g.ECMPEnabled {
		t.Fatalf("ecmp_enabled='0' 时应关闭 ECMP")
	}

	// ECMP 缺省时必须为 true（仅显式假才关闭）。
	plain := writeTemp(t, "config giwifi 'main'\n\toption enabled '1'\n")
	if !LoadGlobal(plain).ECMPEnabled {
		t.Fatalf("未配置 ecmp_enabled 时 ECMP 应默认开启")
	}

	// 空值一律回退默认。
	empty := writeTemp(t, strings.Join([]string{
		"config giwifi 'main'",
		"\toption base_url ''",
		"\toption interval ''",
		"\toption iface_restart_time ''",
		"\toption relogin_time ''",
		"\toption ua3f_sync_ua ''",
		"",
	}, "\n"))
	g = LoadGlobal(empty)
	if g.BaseURL != "http://10.189.1.3" || g.Interval != 30 ||
		g.IfaceRestartTime != "04:00" || g.ReloginTime != "04:30" || g.UA3FSyncUA != "" {
		t.Fatalf("空值应回退默认，得到 %+v", g)
	}
}

// TestGlobalBoundaries 校验 interval 下限、relogin_jitter 钳位与非法数字回退。
func TestGlobalBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		interval string
		jitter   string
		wantInt  int
		wantJit  int
	}{
		{"下限钳位", "5", "8", 10, 8},
		{"零值钳位", "0", "8", 10, 8},
		{"负值钳位", "-30", "8", 10, 8},
		{"非法数字回退", "abc", "8", 30, 8},
		{"空值回退", "", "", 30, 8},
		{"抖动下限", "30", "-5", 30, 0},
		{"抖动上限", "30", "999", 30, 300},
		{"抖动非法", "30", "abc", 30, 8},
		{"抖动零", "30", "0", 30, 0},
		{"上限钳位", "100000", "8", 86400, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Join([]string{
				"config giwifi 'main'",
				"\toption interval '" + tc.interval + "'",
				"\toption relogin_jitter '" + tc.jitter + "'",
				"",
			}, "\n")
			g := LoadGlobal(writeTemp(t, text))
			if g.Interval != tc.wantInt {
				t.Fatalf("Interval = %d, 期望 %d", g.Interval, tc.wantInt)
			}
			if g.ReloginJitter != tc.wantJit {
				t.Fatalf("ReloginJitter = %d, 期望 %d", g.ReloginJitter, tc.wantJit)
			}
		})
	}
}

// TestGlobalTriggerDirEnv 校验触发目录环境变量覆盖与空值回退。
func TestGlobalTriggerDirEnv(t *testing.T) {
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", filepath.Join(t.TempDir(), "relogin"))
	if got := DefaultGlobal().ReloginTriggerDir; !strings.HasSuffix(got, "relogin") {
		t.Fatalf("环境变量未生效: %q", got)
	}
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", "")
	if got := DefaultGlobal().ReloginTriggerDir; got != "/run/giwifi-portal/relogin" {
		t.Fatalf("空环境变量应回退默认: %q", got)
	}
}

// TestLoadAccountsProjection 校验账号投影、默认值、跳过规则与配置顺序。
func TestLoadAccountsProjection(t *testing.T) {
	text := strings.Join([]string{
		"config giwifi 'main'",
		"\toption enabled '1'",
		"config account 'full'",
		"\toption interface 'eth0'",
		"\toption username '13800000001'",
		"\toption password 'p1'",
		"\toption device_type 'IPAD'",
		"\toption device_ua 'Custom UA/1.0'",
		"\toption auto_rebind '1'",
		"\toption weight '50'",
		"config account 'defaults'",
		"\toption interface 'eth1'",
		"\toption username '13800000002'",
		"\toption password 'p2'",
		"config account",
		"\toption interface 'eth2'",
		"\toption username '13800000003'",
		"\toption password 'p3'",
		"",
	}, "\n")
	accounts, warnings := LoadAccountsReport(writeTemp(t, text))
	if len(warnings) != 0 {
		t.Fatalf("不应产生告警: %v", warnings)
	}
	if len(accounts) != 3 {
		t.Fatalf("期望 3 个账号，得到 %d: %+v", len(accounts), accounts)
	}
	full := accounts[0]
	want := Account{
		Name:       "full",
		Interface:  "eth0",
		Username:   "13800000001",
		Password:   "p1",
		DeviceType: "ipad",
		DeviceUA:   "Custom UA/1.0",
		AutoRebind: true,
		Enabled:    true,
		Weight:     50,
	}
	if full != want {
		t.Fatalf("账号投影 = %+v, 期望 %+v", full, want)
	}
	def := accounts[1]
	if def.DeviceType != "windows" || def.DeviceUA != "" || def.AutoRebind || !def.Enabled || def.Weight != 1 {
		t.Fatalf("默认值错误: %+v", def)
	}
	if accounts[2].Name != "@account[2]" {
		t.Fatalf("匿名段命名错误: %q", accounts[2].Name)
	}
	if got := LoadAccounts(writeTemp(t, text)); len(got) != 3 {
		t.Fatalf("LoadAccounts 应返回同样的 3 个账号，得到 %d", len(got))
	}
}

// TestLoadAccountsSkips 校验禁用/不完整/非法接口/重复接口的跳过与告警文本。
func TestLoadAccountsSkips(t *testing.T) {
	text := strings.Join([]string{
		"config account 'disabled'",
		"\toption enabled '0'",
		"\toption interface 'eth9'",
		"\toption username 'u-disabled'",
		"\toption password 'p'",
		"config account 'no-user'",
		"\toption interface 'eth8'",
		"\toption password 'p'",
		"config account 'no-pass'",
		"\toption interface 'eth7'",
		"\toption username 'u-no-pass'",
		"config account 'bad-iface'",
		"\toption interface 'eth/0'",
		"\toption username 'u-bad'",
		"\toption password 'p'",
		"config account 'dup1'",
		"\toption interface 'eth0'",
		"\toption username 'u1'",
		"\toption password 'p1'",
		"config account 'dup2'",
		"\toption interface 'eth0'",
		"\toption username 'u2'",
		"\toption password 'p2'",
		"config account 'no-iface'",
		"\toption username 'u3'",
		"\toption password 'p3'",
		"",
	}, "\n")
	accounts, warnings := LoadAccountsReport(writeTemp(t, text))
	if len(accounts) != 2 {
		t.Fatalf("期望保留 2 个账号（dup1、no-iface），得到 %d: %+v", len(accounts), accounts)
	}
	if accounts[0].Name != "dup1" || accounts[1].Name != "no-iface" {
		t.Fatalf("保留账号顺序错误: %+v", accounts)
	}
	if accounts[1].Interface != "" {
		t.Fatalf("接口为空的账号应保留空接口: %+v", accounts[1])
	}
	wantWarnings := []string{
		"[giwifi-portal] Skipping account bad-iface: invalid interface name",
		"[giwifi-portal] Interface eth0 is already bound by account dup1; skipping account dup2 (the same interface cannot be bound by multiple accounts)",
	}
	if len(warnings) != len(wantWarnings) {
		t.Fatalf("告警数量 = %d, 期望 %d: %v", len(warnings), len(wantWarnings), warnings)
	}
	for i, want := range wantWarnings {
		if warnings[i] != want {
			t.Fatalf("告警[%d] = %q, 期望 %q", i, warnings[i], want)
		}
	}
	if got := LoadAccounts(writeTemp(t, text)); len(got) != 2 {
		t.Fatalf("LoadAccounts 应丢弃告警并返回 2 个账号，得到 %d", len(got))
	}
	missing := LoadAccounts(filepath.Join(t.TempDir(), "absent"))
	if missing == nil || len(missing) != 0 {
		t.Fatalf("缺失配置应返回非 nil 空切片: %#v", missing)
	}
}

// TestLoadAccountsWeight 校验 weight 解析、钳位与非数字回退。
func TestLoadAccountsWeight(t *testing.T) {
	cases := []struct {
		weight string
		want   int
	}{
		{"1", 1},
		{"100", 100},
		{"0", 1},
		{"-3", 1},
		{"101", 100},
		{"abc", 1},
		{"", 1},
	}
	for _, tc := range cases {
		text := strings.Join([]string{
			"config account 'a'",
			"\toption interface 'eth0'",
			"\toption username 'u'",
			"\toption password 'p'",
			"\toption weight '" + tc.weight + "'",
			"",
		}, "\n")
		accounts := LoadAccounts(writeTemp(t, text))
		if len(accounts) != 1 {
			t.Fatalf("weight=%q 时期望 1 个账号，得到 %d", tc.weight, len(accounts))
		}
		if accounts[0].Weight != tc.want {
			t.Fatalf("weight=%q 解析为 %d, 期望 %d", tc.weight, accounts[0].Weight, tc.want)
		}
	}
}

// TestCheckConfig 校验接口重复检测覆盖禁用/不完整/非法接口名的段。
func TestCheckConfig(t *testing.T) {
	text := strings.Join([]string{
		"config giwifi 'main'",
		"\toption interface 'eth0'",
		"config account 'a1'",
		"\toption interface 'eth0'",
		"\toption username 'u1'",
		"\toption password 'p1'",
		"config account 'a2'",
		"\toption enabled '0'",
		"\toption interface 'eth0'",
		"config account 'a3'",
		"\toption interface 'eth1'",
		"config account 'a4'",
		"\toption interface 'eth1'",
		"\toption username 'u4'",
		"config account 'a5'",
		"\toption interface 'bad/iface'",
		"config account 'a6'",
		"\toption interface 'bad/iface'",
		"config account 'a7'",
		"\toption interface ''",
		"config account 'a8'",
		"\toption interface 'eth2'",
		"\toption wifi_wan 'w1'",
		"config account 'a9'",
		"\toption interface 'eth2'",
		"\toption wifi_wan 'w2'",
		"",
	}, "\n")
	conflicts := CheckConfig(writeTemp(t, text))
	want := []Conflict{
		{Interface: "eth0", First: "a1", Second: "a2"},
		{Interface: "eth1", First: "a3", Second: "a4"},
		{Interface: "bad/iface", First: "a5", Second: "a6"},
	}
	if len(conflicts) != len(want) {
		t.Fatalf("冲突数量 = %d, 期望 %d: %+v", len(conflicts), len(want), conflicts)
	}
	for i, w := range want {
		if conflicts[i] != w {
			t.Fatalf("冲突[%d] = %+v, 期望 %+v", i, conflicts[i], w)
		}
	}
	if got := CheckConfig(filepath.Join(t.TempDir(), "absent")); got == nil || len(got) != 0 {
		t.Fatalf("缺失配置应返回非 nil 空切片: %#v", got)
	}
}

// TestResolveAccountsPriority 校验段名 → 接口 → 用户名优先级与全量返回。
func TestResolveAccountsPriority(t *testing.T) {
	nameWins := Account{Name: "eth0", Interface: "ethX", Username: "uX"}
	ifaceWins := Account{Name: "s1", Interface: "eth0", Username: "u1"}
	b := Account{Name: "s2", Interface: "eth1", Username: "u2"}
	c := Account{Name: "s3", Interface: "eth2", Username: "u2"}
	accounts := []Account{nameWins, ifaceWins, b, c}

	got := AccountsMatching(accounts, "eth0")
	if len(got) != 1 || got[0].Name != "eth0" {
		t.Fatalf("段名优先匹配失败: %+v", got)
	}
	got = AccountsMatching(accounts, "eth1")
	if len(got) != 1 || got[0].Name != "s2" {
		t.Fatalf("接口匹配失败: %+v", got)
	}
	got = AccountsMatching(accounts, "u2")
	if len(got) != 2 || got[0].Name != "s2" || got[1].Name != "s3" {
		t.Fatalf("用户名匹配应返回全部同账号: %+v", got)
	}
	if got := AccountsMatching(accounts, "nope"); len(got) != 0 {
		t.Fatalf("未命中应返回空切片: %+v", got)
	}
	// 显式选择器只匹配指定字段，不被其他账号的段名/接口/用户名碰撞遮蔽。
	if got := AccountsMatching(accounts, "@interface:eth0"); len(got) != 1 || got[0].Name != "s1" {
		t.Fatalf("显式接口选择器不应被同名段名遮蔽: %+v", got)
	}
	if got := AccountsMatching(accounts, "@section:eth0"); len(got) != 1 || got[0].Name != "eth0" {
		t.Fatalf("显式段名选择器失败: %+v", got)
	}
	if got := AccountsMatching(accounts, "@username:u2"); len(got) != 2 || got[0].Name != "s2" || got[1].Name != "s3" {
		t.Fatalf("显式用户名选择器应返回全部同名用户: %+v", got)
	}
	if got := AccountsMatching(accounts, "@username:eth0"); len(got) != 0 {
		t.Fatalf("显式用户名未命中不得回退到接口: %+v", got)
	}
	if got := AccountsMatching(accounts, "@interface:missing"); len(got) != 0 {
		t.Fatalf("显式接口未命中应返回空切片: %+v", got)
	}

	if got := ResolveAccounts(accounts, "s1", nil); len(got) != 1 || got[0].Name != "s1" {
		t.Fatalf("ResolveAccounts 段名匹配失败: %+v", got)
	}
	if got := ResolveAccounts(accounts, "nope", nil); len(got) != 0 {
		t.Fatalf("nil lookup 未命中应返回空切片: %+v", got)
	}
	lookup := func(sid string) (string, bool) {
		if sid == "cfg123456" {
			return "u2", true
		}
		return "", false
	}
	if got := ResolveAccounts(accounts, "cfg123456", lookup); len(got) != 2 {
		t.Fatalf("lookup 回退应返回 2 个账号: %+v", got)
	}
	emptyLookup := func(string) (string, bool) { return "", true }
	if got := ResolveAccounts(accounts, "cfg000000", emptyLookup); len(got) != 0 {
		t.Fatalf("空用户名应返回空切片: %+v", got)
	}
	if got := ResolveAccounts(accounts, "@interface:eth0", lookup); len(got) != 1 || got[0].Name != "s1" {
		t.Fatalf("显式接口选择器不应触发匿名段回退: %+v", got)
	}
	if got := ResolveAccounts(accounts, "@interface:missing", lookup); len(got) != 0 {
		t.Fatalf("显式接口未命中不得按用户名回退: %+v", got)
	}
	if got := ResolveAccounts(accounts, "@section:cfg123456", lookup); len(got) != 2 {
		t.Fatalf("显式匿名段选择器应通过 lookup 定位同用户名全部账号: %+v", got)
	}
}

// TestParseUCICRLF 校验 CRLF 行尾与 Python 通用换行语义一致。
func TestParseUCICRLF(t *testing.T) {
	text := "config giwifi 'main'\r\n\toption enabled '1'\r\nconfig account 'a1'\r\n\toption interface 'eth0'\r\n\toption username 'u1'\r\n\toption pass 'p1'\r\n"
	cfg, err := ParseUCI(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseUCI 返回错误: %v", err)
	}
	if got := cfg.Lookup("main"); got == nil || got.Options["enabled"] != "1" {
		t.Fatalf("CRLF 行尾解析错误: %+v", got)
	}
	acc := cfg.Lookup("a1")
	if acc == nil || acc.Options["interface"] != "eth0" || acc.Options["username"] != "u1" {
		t.Fatalf("CRLF 行尾账号解析错误: %+v", acc)
	}
}

// TestGlobalECMPExplicitFalse 校验 ECMP 仅在显式假值下关闭。
func TestGlobalECMPExplicitFalse(t *testing.T) {
	cases := []struct {
		value string
		want  bool
	}{
		{"1", true},
		{"0", false},
		{"true", true},
		{"false", false},
		{"yes", true},
		{"no", false},
		{"on", true},
		{"OFF", false},
		{"random", true},
		{"", true},
	}
	for _, tc := range cases {
		text := "config giwifi 'main'\n\toption ecmp_enabled '" + tc.value + "'\n"
		if got := LoadGlobal(writeTemp(t, text)).ECMPEnabled; got != tc.want {
			t.Fatalf("ecmp_enabled=%q -> %v, 期望 %v", tc.value, got, tc.want)
		}
	}
}

// TestLoadWifiWANsProjection 校验 wifi_wan 段的默认值、规范化与非法段名告警。
func TestLoadWifiWANsProjection(t *testing.T) {
	text := strings.Join([]string{
		"config wifi_wan 'campus_5g'",
		"\toption enabled '1'",
		"\toption radio 'radio0'",
		"\toption ssid 'GiWiFi-Campus 5G'",
		"\toption key 'secret-key'",
		"\toption encryption 'sae-mixed'",
		"\toption bssid 'AA:BB:CC:DD:EE:FF'",
		"config wifi_wan 'campus_2g'",
		"\toption enabled '0'",
		"\toption radio 'radio1'",
		"\toption ssid 'GiWiFi-2G'",
		"\toption network 'giwifi_wwan_legacy'",
		"config wifi_wan 'bad-name'",
		"\toption ssid 'ignored'",
		"config wifi_wan",
		"\toption ssid 'anonymous-wifi'",
		"",
	}, "\n")
	wans, warnings := LoadWifiWANsReport(writeTemp(t, text))
	if len(wans) != 2 {
		t.Fatalf("期望 2 个 wifi_wan，得到 %d: %+v", len(wans), wans)
	}
	first := wans[0]
	if first.Name != "campus_5g" || !first.Enabled || first.Radio != "radio0" ||
		first.SSID != "GiWiFi-Campus 5G" || first.Key != "secret-key" ||
		first.Encryption != "sae-mixed" || first.BSSID != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("首个 wifi_wan 投影错误: %+v", first)
	}
	if got := first.EffectiveNetwork(); got != "giwifi_wwan_campus_5g" {
		t.Fatalf("默认逻辑接口 = %q", got)
	}
	second := wans[1]
	if second.Enabled || second.Encryption != "psk2" || second.EffectiveNetwork() != "giwifi_wwan_legacy" {
		t.Fatalf("第二个 wifi_wan 默认值/显式网络错误: %+v (%q)", second, second.EffectiveNetwork())
	}
	if len(warnings) != 2 ||
		!strings.Contains(warnings[0], "Skipping wifi_wan bad-name: invalid section name") ||
		!strings.Contains(warnings[1], "Skipping wifi_wan @wifi_wan[3]: invalid section name") {
		t.Fatalf("非法 wifi_wan 段名告警不符: %v", warnings)
	}
	if got := LoadWifiWANs(writeTemp(t, text)); len(got) != 2 {
		t.Fatalf("LoadWifiWANs 应返回 2 个段，得到 %d", len(got))
	}
	if missing := LoadWifiWANs(filepath.Join(t.TempDir(), "absent")); missing == nil || len(missing) != 0 {
		t.Fatalf("缺失配置应返回非 nil 空切片: %#v", missing)
	}
}

// TestLoadAccountsWifiWANBinding 校验账号通过 wifi_wan 动态引用绑定上联的加载、告警与静态 interface 忽略规则。
func TestLoadAccountsWifiWANBinding(t *testing.T) {
	text := strings.Join([]string{
		"config wifi_wan 'wan_a'",
		"\toption enabled '1'",
		"\toption radio 'radio0'",
		"\toption ssid 'A'",
		"config wifi_wan 'wan_off'",
		"\toption enabled '0'",
		"\toption radio 'radio1'",
		"\toption ssid 'B'",
		"config account 'wifi1'",
		"\toption interface 'eth-legacy'",
		"\toption wifi_wan 'wan_a'",
		"\toption username 'u1'",
		"\toption password 'p1'",
		"\toption weight '7'",
		"config account 'dup'",
		"\toption wifi_wan 'wan_a'",
		"\toption username 'u2'",
		"\toption password 'p2'",
		"config account 'missing_ref'",
		"\toption wifi_wan 'no_such_wan'",
		"\toption username 'u3'",
		"\toption password 'p3'",
		"config account 'disabled_ref'",
		"\toption wifi_wan 'wan_off'",
		"\toption username 'u4'",
		"\toption password 'p4'",
		"config account 'bad_ref'",
		"\toption wifi_wan 'bad-ref'",
		"\toption username 'u5'",
		"\toption password 'p5'",
		"config account 'wired'",
		"\toption interface 'eth0'",
		"\toption username 'u6'",
		"\toption password 'p6'",
		"",
	}, "\n")
	accounts, warnings := LoadAccountsReport(writeTemp(t, text))
	if len(accounts) != 2 {
		t.Fatalf("期望保留 wifi1 与 wired 两个账号，得到 %d: %+v", len(accounts), accounts)
	}
	if accounts[0].Name != "wifi1" || accounts[0].WifiWAN != "wan_a" || accounts[0].Interface != "" || accounts[0].Weight != 7 {
		t.Fatalf("wifi 账号投影错误: %+v", accounts[0])
	}
	if accounts[1].Name != "wired" || accounts[1].WifiWAN != "" || accounts[1].Interface != "eth0" {
		t.Fatalf("有线账号投影错误: %+v", accounts[1])
	}
	for _, needle := range []string{
		"WiFi uplink wan_a is already bound by account wifi1; skipping account dup",
		"Skipping account missing_ref: wifi_wan no_such_wan does not exist",
		"Skipping account disabled_ref: wifi_wan wan_off is disabled",
		"Skipping account bad_ref: invalid wifi_wan reference",
	} {
		found := false
		for _, w := range warnings {
			if strings.Contains(w, needle) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("缺少告警 %q；实际 %v", needle, warnings)
		}
	}
	if len(warnings) != 4 {
		t.Fatalf("告警数量 = %d，期望 4: %v", len(warnings), warnings)
	}
}

// TestCheckWiFiWANConfig 校验重复 wifi_wan 引用检测覆盖禁用/不完整账号。
func TestCheckWiFiWANConfig(t *testing.T) {
	text := strings.Join([]string{
		"config account 'a1'",
		"\toption wifi_wan 'wan_a'",
		"config account 'a2'",
		"\toption enabled '0'",
		"\toption wifi_wan 'wan_a'",
		"config account 'a3'",
		"\toption wifi_wan 'wan_b'",
		"config account 'a4'",
		"\toption wifi_wan 'wan_b'",
		"config account 'a5'",
		"",
	}, "\n")
	got := CheckWiFiWANConfig(writeTemp(t, text))
	want := []WiFiConflict{
		{WiFiWAN: "wan_a", First: "a1", Second: "a2"},
		{WiFiWAN: "wan_b", First: "a3", Second: "a4"},
	}
	if len(got) != len(want) {
		t.Fatalf("冲突数量 = %d，期望 %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("冲突[%d] = %+v，期望 %+v", i, got[i], want[i])
		}
	}
	if missing := CheckWiFiWANConfig(filepath.Join(t.TempDir(), "absent")); missing == nil || len(missing) != 0 {
		t.Fatalf("缺失配置应返回非 nil 空切片: %#v", missing)
	}
}
