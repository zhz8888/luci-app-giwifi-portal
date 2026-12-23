package wifimanage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
)

// recordedCall 是一次外部命令调用的记录；stdin 仅用于断言密码不进入 argv。
type recordedCall struct {
	name  string
	args  []string
	stdin string
}

// fakeRunner 是可编程 Runner 桩，记录每次调用的 argv 与 stdin。
type fakeRunner struct {
	mu      sync.Mutex
	calls   []recordedCall
	handler func(name string, args []string, stdin []byte) ([]byte, error)
}

// run 实现 Runner 接口并转发到测试处理函数。
func (f *fakeRunner) run(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{name: name, args: append([]string(nil), args...), stdin: string(stdin)})
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(name, args, stdin)
	}
	return nil, nil
}

// snapshot 返回当前记录的命令调用副本。
func (f *fakeRunner) snapshot() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedCall(nil), f.calls...)
}

// fakeClock 让等待循环在测试中瞬时推进虚拟时间。
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// Now 返回当前虚拟时间。
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Sleep 立即推进虚拟时钟并返回 nil（ctx 已取消时返回其错误）。
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

// newFakeClock 返回从固定起点开始的虚拟时钟。
func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1000, 0)} }

// readyFunc 把函数适配为 Readiness 接口。
type readyFunc func(ctx context.Context, iface, portalURL string) (bool, string)

// IfaceReady 实现 Readiness。
func (f readyFunc) IfaceReady(ctx context.Context, iface, portalURL string) (bool, string) {
	return f(ctx, iface, portalURL)
}

// mustWrite 写入测试 UCI/JSON 文件。
func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("写入 %s 失败: %v", path, err)
	}
}

// readText 读取测试文件文本。
func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	return string(b)
}

// newTestManager 用临时路径、假时钟与注入桩构造 Manager。
func newTestManager(t *testing.T, dir string, r *fakeRunner, ready Readiness, clk *fakeClock) *Manager {
	t.Helper()
	if ready == nil {
		ready = readyFunc(func(context.Context, string, string) (bool, string) { return true, "" })
	}
	return New(Options{
		UCIPath:      filepath.Join(dir, "giwifi-portal"),
		LockPath:     filepath.Join(dir, "wifi.lock"),
		Runner:       r.run,
		Readiness:    ready,
		Now:          clk.Now,
		Sleep:        clk.Sleep,
		WaitTimeout:  3 * time.Second,
		PollInterval: time.Second,
	})
}

// callSummary 把记录压成 "name args..." 便于断言调用顺序。
func callSummary(c recordedCall) string {
	return c.name + " " + strings.Join(c.args, " ")
}

// TestUCIQuoteAndValidateWAN 校验 UCI 值转义与 wifi_wan 字段验证矩阵。
func TestUCIQuoteAndValidateWAN(t *testing.T) {
	if got := uciQuote("abc"); got != "'abc'" {
		t.Fatalf("uciQuote(abc)=%q", got)
	}
	if got := uciQuote("it's a key"); got != "'it'\\''s a key'" {
		t.Fatalf("uciQuote 含单引号=%q", got)
	}
	base := config.WifiWAN{
		Name: "campus_5g", Enabled: true, Radio: "radio0", SSID: "GiWiFi-Campus",
		Encryption: "psk2", Key: "passphrase-1", BSSID: "aa:bb:cc:dd:ee:ff",
	}
	if err := validateWAN(base); err != nil {
		t.Fatalf("合法配置校验失败: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*config.WifiWAN)
		want   string
	}{
		{"invalid_name", func(w *config.WifiWAN) { w.Name = "bad-name" }, "invalid wifi_wan section name"},
		{"missing_radio", func(w *config.WifiWAN) { w.Radio = "" }, "invalid radio name"},
		{"radio_dash", func(w *config.WifiWAN) { w.Radio = "radio-0" }, "invalid radio name"},
		{"empty_ssid", func(w *config.WifiWAN) { w.SSID = "" }, "SSID is required"},
		{"long_ssid", func(w *config.WifiWAN) { w.SSID = strings.Repeat("a", 33) }, "at most 32 bytes"},
		{"ssid_control", func(w *config.WifiWAN) { w.SSID = "bad\nssid" }, "control characters"},
		{"unsupported_enc", func(w *config.WifiWAN) { w.Encryption = "wpa-eap" }, "unsupported encryption"},
		{"key_empty", func(w *config.WifiWAN) { w.Key = "" }, "8 to 63 characters"},
		{"key_short", func(w *config.WifiWAN) { w.Key = "1234567" }, "8 to 63 characters"},
		{"key_long", func(w *config.WifiWAN) { w.Key = strings.Repeat("k", 64) }, "8 to 63 characters"},
		{"key_control", func(w *config.WifiWAN) { w.Key = "abcdefg\th" }, "control characters"},
		{"key_for_none", func(w *config.WifiWAN) { w.Encryption = "none" }, "key must be empty"},
		{"bad_bssid", func(w *config.WifiWAN) { w.BSSID = "not-a-mac" }, "invalid BSSID"},
		{"foreign_network", func(w *config.WifiWAN) { w.Network = "wwan" }, "network must match giwifi_wwan"},
		{"explicit_network", func(w *config.WifiWAN) { w.Network = "giwifi_wwan0" }, ""},
		{"open_network", func(w *config.WifiWAN) { w.Encryption = "none"; w.Key = "" }, ""},
		{"sae", func(w *config.WifiWAN) { w.Encryption = "sae" }, ""},
		{"sae_mixed", func(w *config.WifiWAN) { w.Encryption = "sae-mixed" }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := base
			tc.mutate(&w)
			err := validateWAN(w)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("期望通过，得到错误: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误=%v，期望包含 %q", err, tc.want)
			}
		})
	}
	if got := (config.WifiWAN{Name: "x"}).EffectiveNetwork(); got != "giwifi_wwan_x" {
		t.Fatalf("默认网络名=%q", got)
	}
	if got := base.EffectiveNetwork(); got != "giwifi_wwan_campus_5g" {
		t.Fatalf("默认网络名=%q", got)
	}
}

// TestRadiosAndScan 校验 radio 列表、ubus JSON 扫描解析、信号排序与隐藏 SSID。
func TestRadiosAndScan(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "ubus call network.wireless status"):
			return []byte(`{"radio1":{"up":false,"disabled":true,"config":{"band":"2g","channel":"6"}},"radio0":{"up":true,"disabled":false,"config":{"band":"5g","channel":36},"interfaces":[{"ifname":"phy0-ap0","section":"default_radio0"}]}}`), nil
		case strings.HasPrefix(joined, "ubus call iwinfo scan"):
			if !strings.Contains(joined, `"device":"radio0"`) {
				return nil, errors.New("unexpected device")
			}
			return []byte(`{"results":[{"ssid":"GiWiFi-5G","bssid":"AA:BB:CC:DD:EE:01","channel":36,"signal":-48,"quality":65,"quality_max":70,"encryption":{"enabled":true,"description":"WPA2 PSK (CCMP)"}},{"ssid":"","bssid":"aa:bb:cc:dd:ee:02","channel":44,"signal":-72,"encryption":{"enabled":false}}]}`), nil
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}
	m := newTestManager(t, dir, fr, nil, newFakeClock())
	radios, err := m.Radios(context.Background())
	if err != nil {
		t.Fatalf("Radios 失败: %v", err)
	}
	if len(radios) != 2 || radios[0].Radio != "radio0" || !radios[0].Up || radios[0].Band != "5g" || radios[0].Channel != "36" ||
		len(radios[0].Ifnames) != 1 || radios[0].Ifnames[0] != "phy0-ap0" || !radios[1].Disabled {
		t.Fatalf("Radios 投影错误: %+v", radios)
	}
	results, err := m.Scan(context.Background(), "radio0")
	if err != nil {
		t.Fatalf("Scan 失败: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("扫描结果数量=%d，期望 2: %+v", len(results), results)
	}
	first := results[0]
	if first.Radio != "radio0" || first.SSID != "GiWiFi-5G" || first.BSSID != "aa:bb:cc:dd:ee:01" ||
		first.Signal != -48 || first.Channel != 36 || first.Encryption != "WPA2 PSK (CCMP)" || !first.EncryptionEnabled {
		t.Fatalf("首个扫描结果错误: %+v", first)
	}
	second := results[1]
	if !second.Hidden || second.Encryption != "none" || second.EncryptionEnabled {
		t.Fatalf("隐藏/开放网络投影错误: %+v", second)
	}
	if _, err := m.Scan(context.Background(), "bad-radio"); err == nil {
		t.Fatal("非法 radio 名应报错")
	}
	if _, err := m.Scan(context.Background(), "radio9"); err == nil || !strings.Contains(err.Error(), "radio9") {
		t.Fatalf("未知 radio 应返回明确错误，得到 %v", err)
	}
}

// TestScanFallbacksAndIwinfoText 校验 ubus 失败时的 ifname 候选与 iwinfo CLI 文本解析回退。
func TestScanFallbacksAndIwinfoText(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{}
	var tried []string
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		if strings.HasPrefix(joined, "ubus call network.wireless status") {
			return []byte(`{"radio0":{"up":true,"config":{"band":"5g"},"interfaces":[{"ifname":"phy0-ap0"}]}}`), nil
		}
		if strings.HasPrefix(joined, "ubus call iwinfo scan") {
			tried = append(tried, joined)
			if strings.Contains(joined, `"device":"radio0"`) {
				return nil, errors.New("iwinfo scan unsupported on radio name")
			}
			return []byte(`{"results":[{"ssid":"From-Ifname","bssid":"AA:BB:CC:DD:EE:11","channel":6,"signal":-60,"encryption":{"enabled":true,"description":"WPA3 SAE"}}]}`), nil
		}
		return nil, errors.New("unexpected " + joined)
	}
	m := newTestManager(t, dir, fr, nil, newFakeClock())
	results, err := m.Scan(context.Background(), "radio0")
	if err != nil {
		t.Fatalf("回退扫描失败: %v", err)
	}
	if len(results) != 1 || results[0].SSID != "From-Ifname" {
		t.Fatalf("ifname 回退结果错误: %+v", results)
	}
	if len(tried) < 2 || !strings.Contains(tried[0], `"device":"radio0"`) || !strings.Contains(tried[1], `"device":"phy0-ap0"`) {
		t.Fatalf("候选设备尝试顺序错误: %v", tried)
	}

	// ubus 与 iwinfo JSON 均不可用时，回退 iwinfo CLI 文本输出。
	fr2 := &fakeRunner{}
	fr2.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "ubus call network.wireless status"):
			return []byte("{}"), nil
		case strings.HasPrefix(joined, "ubus call iwinfo scan"):
			return nil, errors.New("ubus iwinfo unavailable")
		case joined == "iwinfo radio0 scan":
			return []byte("Cell 01 - Address: AA:BB:CC:DD:EE:21\n          ESSID: \"Open-Campus\"\n          Mode: Master  Channel: 1\n          Signal: -61 dBm  Quality: 45/70\n          Encryption: none\nCell 02 - Address: aa:bb:cc:dd:ee:22\n          ESSID: \"Secured\"\n          Mode: Master  Channel: 11\n          Signal: -40 dBm  Quality: 70/70\n          Encryption: WPA2 PSK (CCMP)\n"), nil
		default:
			return nil, errors.New("unexpected " + joined)
		}
	}
	m2 := newTestManager(t, dir, fr2, nil, newFakeClock())
	results, err = m2.Scan(context.Background(), "radio0")
	if err != nil {
		t.Fatalf("CLI 回退扫描失败: %v", err)
	}
	if len(results) != 2 || results[0].SSID != "Secured" || results[0].Signal != -40 || !results[0].EncryptionEnabled ||
		results[0].Channel != 11 || results[1].SSID != "Open-Campus" || results[1].EncryptionEnabled || results[1].BSSID != "aa:bb:cc:dd:ee:21" {
		t.Fatalf("iwinfo 文本解析错误: %+v", results)
	}
	// 两类扫描都不可用时返回明确英文错误。
	fr3 := &fakeRunner{handler: func(name string, args []string, stdin []byte) ([]byte, error) {
		return nil, errors.New("command not found")
	}}
	m3 := newTestManager(t, dir, fr3, nil, newFakeClock())
	if _, err := m3.Scan(context.Background(), "radio0"); err == nil || !strings.Contains(err.Error(), "WiFi scan failed") {
		t.Fatalf("扫描全部失败应报明确错误，得到 %v", err)
	}
}

// TestStatusAndResolve 校验状态合并、信号/关联解析、禁用状态与 JSON 不泄漏密钥。
func TestStatusAndResolve(t *testing.T) {
	dir := t.TempDir()
	const uci = "config wifi_wan 'wan_a'\n\toption enabled '1'\n\toption radio 'radio0'\n\toption ssid 'GiWiFi-5G'\n\toption encryption 'psk2'\n\toption key 'top-secret-key'\nconfig wifi_wan 'wan_b'\n\toption enabled '0'\n\toption radio 'radio1'\n\toption ssid 'GiWiFi-2G'\n\toption encryption 'none'\nconfig account 'a1'\n\toption wifi_wan 'wan_a'\n\toption username 'u1'\n\toption password 'p1'\n"
	mustWrite(t, filepath.Join(dir, "giwifi-portal"), uci)
	fr := &fakeRunner{}
	fr.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		switch {
		case joined == "ubus call network.wireless status":
			return []byte(`{"radio0":{"up":true,"config":{"band":"5g","channel":36}}}`), nil
		case joined == "ubus call network.interface.giwifi_wwan_wan_a status":
			return []byte(`{"interface":"giwifi_wwan_wan_a","up":true,"device":"phy0-sta0","l3_device":"phy0-sta0","ipv4-address":[{"address":"10.0.0.5","mask":24}],"route":[{"target":"0.0.0.0","mask":0,"nexthop":"10.0.0.1"}]}`), nil
		case strings.HasPrefix(joined, "ubus call iwinfo info "):
			return []byte(`{"mode":"Client","ssid":"GiWiFi-5G","signal":-55,"quality":60,"quality_max":70}`), nil
		default:
			return nil, errors.New("unexpected " + joined)
		}
	}
	m := newTestManager(t, dir, fr, nil, newFakeClock())
	ctx := context.Background()
	dev, reason := m.Resolve(ctx, "wan_a")
	if dev != "phy0-sta0" || reason != "" {
		t.Fatalf("Resolve(wan_a)=(%q,%q)，期望 (phy0-sta0,空)", dev, reason)
	}
	for _, tc := range []struct {
		name   string
		reason string
	}{{"wan_b", "disabled"}, {"missing", "not configured"}, {"bad-name", "invalid"}} {
		if dev, reason := m.Resolve(ctx, tc.name); dev != "" || !strings.Contains(reason, tc.reason) {
			t.Fatalf("Resolve(%s)=(%q,%q)，期望空设备并含 %q", tc.name, dev, reason, tc.reason)
		}
	}
	report := m.Status(ctx)
	if len(report.Radios) != 1 || report.Radios[0].Radio != "radio0" {
		t.Fatalf("状态 radio 投影错误: %+v", report.Radios)
	}
	if len(report.Uplinks) != 2 {
		t.Fatalf("uplink 数量=%d，期望 2: %+v", len(report.Uplinks), report.Uplinks)
	}
	up := report.Uplinks[0]
	if up.Name != "wan_a" || up.State != "ready" || !up.Up || !up.Associated || up.Device != "phy0-sta0" ||
		up.IPv4 != "10.0.0.5" || up.Gateway != "10.0.0.1" || up.Signal != -55 || up.Quality != 60 ||
		up.QualityMax != 70 || up.ESSID != "GiWiFi-5G" || up.Account != "a1" {
		t.Fatalf("ready uplink 状态错误: %+v", up)
	}
	if report.Uplinks[1].Name != "wan_b" || report.Uplinks[1].State != "disabled" || report.Uplinks[1].Up || report.Uplinks[1].Device != "" {
		t.Fatalf("disabled uplink 状态错误: %+v", report.Uplinks[1])
	}
	raw, _ := json.Marshal(report)
	if strings.Contains(string(raw), "top-secret-key") || strings.Contains(string(raw), "p1") {
		t.Fatalf("status JSON 泄漏敏感值: %s", raw)
	}

	// 运行状态降级：无 IPv4、无默认网关、down 与接口不存在。
	for _, tc := range []struct {
		name   string
		status string
		err    error
		state  string
		ipv4   string
		gate   string
	}{
		{"no_ipv4", `{"interface":"giwifi_wwan_wan_a","up":true,"l3_device":"phy0-sta0","ipv4-address":[],"route":[]}`, nil, "no_ipv4", "", ""},
		{"no_gateway", `{"interface":"giwifi_wwan_wan_a","up":true,"l3_device":"phy0-sta0","ipv4-address":[{"address":"10.0.0.6"}],"route":[{"target":"10.0.0.0","mask":24,"gateway":"10.0.0.1"}]}`, nil, "no_gateway", "10.0.0.6", ""},
		{"down", `{"interface":"giwifi_wwan_wan_a","up":false,"l3_device":"phy0-sta0"}`, nil, "down", "", ""},
		{"absent", "", errors.New("not found"), "down", "", ""},
	} {
		fr2 := &fakeRunner{}
		fr2.handler = func(name string, args []string, stdin []byte) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case joined == "ubus call network.wireless status":
				return []byte("{}"), nil
			case joined == "ubus call network.interface.giwifi_wwan_wan_a status":
				if tc.err != nil {
					return nil, tc.err
				}
				return []byte(tc.status), nil
			case strings.HasPrefix(joined, "ubus call iwinfo info "):
				return []byte(`{"mode":"Client","signal":-60}`), nil
			default:
				return nil, errors.New("unexpected " + joined)
			}
		}
		m2 := newTestManager(t, dir, fr2, nil, newFakeClock())
		r := m2.Status(context.Background())
		got := r.Uplinks[0]
		if got.State != tc.state || got.IPv4 != tc.ipv4 || got.Gateway != tc.gate {
			t.Fatalf("%s: state=%s ipv4=%q gateway=%q，期望 %s/%q/%q (%+v)", tc.name, got.State, got.IPv4, got.Gateway, tc.state, tc.ipv4, tc.gate, got)
		}
	}
}

// TestPlanBatchIdempotentAndOwnership 校验 batch 只改插件前缀段、幂等且正确转义选项值。
func TestPlanBatchIdempotentAndOwnership(t *testing.T) {
	wans := []config.WifiWAN{{Name: "campus_5g", Enabled: true, Radio: "radio0", SSID: "Campus '5G' WiFi", Encryption: "psk2", Key: "p'ass 123"}}
	desiredW, desiredN, _, err := desiredSections(wans)
	if err != nil {
		t.Fatalf("desiredSections 失败: %v", err)
	}
	lines, wChanged, nChanged := planBatch(desiredW, desiredN, desiredW, desiredN)
	if len(lines) != 0 || wChanged || nChanged {
		t.Fatalf("已同步配置不应产生变更: lines=%v w=%v n=%v", lines, wChanged, nChanged)
	}
	existingW := map[string]map[string]string{
		"giwifi_sta_old": {"device": "radio1"},
		"user_ap":        {"device": "radio0"},
	}
	existingN := map[string]map[string]string{
		"giwifi_wwan_old": {"proto": "dhcp"},
		"wan":             {"proto": "dhcp"},
	}
	lines, wChanged, nChanged = planBatch(existingW, existingN, desiredW, desiredN)
	if !wChanged || !nChanged {
		t.Fatalf("应检测到无线与网络变更: w=%v n=%v", wChanged, nChanged)
	}
	script := strings.Join(lines, "\n")
	for _, needle := range []string{
		"delete wireless.giwifi_sta_old",
		"delete network.giwifi_wwan_old",
		"set wireless.giwifi_sta_campus_5g=wifi-iface",
		"set wireless.giwifi_sta_campus_5g.ssid='Campus '\\''5G'\\'' WiFi'",
		"set wireless.giwifi_sta_campus_5g.key='p'\\''ass 123'",
		"set network.giwifi_wwan_campus_5g=interface",
		"set network.giwifi_wwan_campus_5g.proto='dhcp'",
		"commit wireless",
		"commit network",
	} {
		if !strings.Contains(script, needle) {
			t.Errorf("batch 缺少 %q；实际:\n%s", needle, script)
		}
	}
	if strings.Contains(script, "wireless.user_ap") || strings.Contains(script, "network.wan") {
		t.Fatalf("batch 不得触碰用户配置:\n%s", script)
	}
	if strings.Contains(script, "disabled='1'") {
		t.Fatal("启用的 wifi_wan 不应生成 disabled=1")
	}
	lines, wChanged, nChanged = planBatch(existingW, existingN, map[string]map[string]string{}, map[string]map[string]string{})
	if !wChanged || !nChanged || len(lines) != 4 {
		t.Fatalf("停用全部上联应删除 2 个插件段并提交: %v", lines)
	}
}
