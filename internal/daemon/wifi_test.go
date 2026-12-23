package daemon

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

	"github.com/zhz8888/luci-app-giwifi-portal/internal/wifimanage"
)

// fakeWifiManager 是守护/WiFi 专项测试使用的 WifiManager 桩，记录每次调用并支持回调注入。
type fakeWifiManager struct {
	mu            sync.Mutex
	scanResults   []wifimanage.ScanResult
	scanErr       error
	report        wifimanage.Report
	applyResults  []wifimanage.ApplyResult
	applyErr      error
	removeErr     error
	resolveFail   bool
	resolveDevice string
	resolveReason string
	recoverBusy   bool
	recoverErr    error
	applyCalls    []string
	removeCalls   []string
	resolveCalls  []string
	recoverCalls  []string
	scanCalls     []string
	onApply       func(name string)
	onRecover     func(name string)
	onStatus      func()
}

// Scan 返回预设扫描结果并记录目标 radio。
func (f *fakeWifiManager) Scan(ctx context.Context, radio string) ([]wifimanage.ScanResult, error) {
	f.mu.Lock()
	f.scanCalls = append(f.scanCalls, radio)
	results, err := append([]wifimanage.ScanResult(nil), f.scanResults...), f.scanErr
	f.mu.Unlock()
	return results, err
}

// Status 返回预设报告并触发状态回调。
func (f *fakeWifiManager) Status(ctx context.Context) wifimanage.Report {
	f.mu.Lock()
	cb := f.onStatus
	report := f.report
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return report
}

// Apply 记录目标上联并返回预设结果或错误。
func (f *fakeWifiManager) Apply(ctx context.Context, name, portalURL string) ([]wifimanage.ApplyResult, error) {
	f.mu.Lock()
	f.applyCalls = append(f.applyCalls, name)
	results, err, cb := append([]wifimanage.ApplyResult(nil), f.applyResults...), f.applyErr, f.onApply
	f.mu.Unlock()
	if cb != nil {
		cb(name)
	}
	return results, err
}

// Remove 记录要清理的 wifi_wan 名称并返回预设错误。
func (f *fakeWifiManager) Remove(ctx context.Context, name string) error {
	f.mu.Lock()
	f.removeCalls = append(f.removeCalls, name)
	err := f.removeErr
	f.mu.Unlock()
	return err
}

// Resolve 记录动态解析的 wifi_wan 名称并返回预设设备或失败原因。
func (f *fakeWifiManager) Resolve(ctx context.Context, wanName string) (string, string) {
	f.mu.Lock()
	f.resolveCalls = append(f.resolveCalls, wanName)
	fail, dev, reason := f.resolveFail, f.resolveDevice, f.resolveReason
	f.mu.Unlock()
	if dev == "" && !fail {
		dev = "phy0-sta0"
	}
	if fail {
		if reason == "" {
			reason = "WiFi uplink " + wanName + " is not connected yet"
		}
		return "", reason
	}
	return dev, reason
}

// Recover 记录恢复目标并在返回前执行 onRecover 回调。
func (f *fakeWifiManager) Recover(ctx context.Context, wanName string) (bool, error) {
	f.mu.Lock()
	f.recoverCalls = append(f.recoverCalls, wanName)
	busy, err, cb := f.recoverBusy, f.recoverErr, f.onRecover
	f.mu.Unlock()
	executed := !busy
	if cb != nil {
		cb(wanName)
	}
	return executed, err
}

// snapshot 返回桩记录的关键调用副本，便于并发测试后断言。
func (f *fakeWifiManager) snapshot() (apply, remove, resolve, recover, scan []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := func(in []string) []string { return append([]string(nil), in...) }
	return c(f.applyCalls), c(f.removeCalls), c(f.resolveCalls), c(f.recoverCalls), c(f.scanCalls)
}

// wifiWANSection 是测试用启用 wifi_wan 段（含敏感密钥，用于断言输出脱敏）。
const wifiWANSection = `config wifi_wan 'campus_5g'
	option enabled '1'
	option radio 'radio0'
	option ssid 'GiWiFi-5G'
	option bssid 'aa:bb:cc:dd:ee:01'
	option encryption 'psk2'
	option key 'wifi-secret-passphrase'
	option network 'giwifi_wwan_campus_5g'
`

// wifiAccountSection 是绑定 wifi_wan 的账号；静态 interface 故意保留以验证后端忽略它。
const wifiAccountSection = `config account 'wifi_user'
	option enabled '1'
	option interface 'eth0'
	option wifi_wan 'campus_5g'
	option username '13800001111'
	option password 'secret-pass'
	option device_type 'windows'
	option auto_rebind '0'
`

// writeWifiUCI 写入带 main 与指定额外段的最小 giwifi-portal 配置，并返回路径与日志路径。
func writeWifiUCI(t *testing.T, baseURL, extra string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	uciPath := filepath.Join(dir, "giwifi-portal")
	lines := []string{
		"config giwifi 'main'",
		"\toption enabled '1'",
		"\toption base_url '" + uciQuote(baseURL) + "'",
		"\toption interval '10'",
		"\toption iface_restart_enabled '0'",
		"\toption iface_restart_time '04:00'",
		"\toption relogin_enabled '0'",
		"\toption relogin_time '04:30'",
		"\toption relogin_jitter '8'",
		"\toption ua3f_sync_ua ''",
		"\toption ecmp_enabled '1'",
		"",
		extra,
		"config status 'status'",
		"config log 'log'",
		"",
	}
	if err := os.WriteFile(uciPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("写入 WiFi 测试 UCI 失败: %v", err)
	}
	return uciPath, filepath.Join(dir, "giwifi-portal.log")
}

// recordingNet 包装 fakeNet，记录 IfaceReady 与 WaitIfaceReady 收到的接口名。
type recordingNet struct {
	*fakeNet
	mu       sync.Mutex
	readyIfs []string
	waitIfs  []string
}

// IfaceReady 记录接口名后委托给内嵌 fakeNet。
func (n *recordingNet) IfaceReady(ctx context.Context, iface, portalURL string) (bool, string) {
	n.mu.Lock()
	n.readyIfs = append(n.readyIfs, iface)
	n.mu.Unlock()
	return n.fakeNet.IfaceReady(ctx, iface, portalURL)
}

// WaitIfaceReady 记录接口名后委托给内嵌 fakeNet。
func (n *recordingNet) WaitIfaceReady(ctx context.Context, iface, portalURL string, timeout time.Duration) (bool, string) {
	n.mu.Lock()
	n.waitIfs = append(n.waitIfs, iface)
	n.mu.Unlock()
	return n.fakeNet.WaitIfaceReady(ctx, iface, portalURL, timeout)
}

// newWifiTestApp 构造注入 WiFi 桩、测试 HTTP 客户端和可控时钟的最小应用。
func newWifiTestApp(t *testing.T, p *mockPortal, extra string, fw *fakeWifiManager, net NetAPI) (*App, *safeBuffer, string) {
	t.Helper()
	baseURL := "http://127.0.0.1:80"
	if p != nil {
		baseURL = p.srv.URL
	}
	uciPath, logPath := writeWifiUCI(t, baseURL, extra)
	buf := &safeBuffer{}
	app := NewApp(Options{
		UCIPath:         uciPath,
		LogPath:         logPath,
		Out:             buf,
		Wifi:            fw,
		Net:             net,
		Client:          newTestHTTPClient(),
		Sleep:           func(ctx context.Context, d time.Duration) error { return nil },
		RandIntn:        func(n int) int { return 0 },
		IsDaemonRunning: func() bool { return false },
		StopService:     func(ctx context.Context) {},
		PolicyApply:     func(ctx context.Context) {},
	})
	return app, buf, uciPath
}

// TestWiFiCommandsScanStatusApplyConnectRemove 覆盖 wifi 子命令的参数校验、JSON 输出、退出码与策略钩子。
func TestWiFiCommandsScanStatusApplyConnectRemove(t *testing.T) {
	ctx := context.Background()
	p := newMockPortal(t)
	fn := &fakeNet{ready: true}
	fw := &fakeWifiManager{
		scanResults:  []wifimanage.ScanResult{{Radio: "radio0", SSID: "GiWiFi-5G", BSSID: "aa:bb:cc:dd:ee:01", Channel: 36, Signal: -51, Encryption: "WPA2 PSK"}},
		applyResults: []wifimanage.ApplyResult{{Name: "campus_5g", Network: "giwifi_wwan_campus_5g", Device: "phy0-sta0", IPv4: "10.0.0.2", Gateway: "10.0.0.1", Changed: true}},
		report: wifimanage.Report{
			Radios:  []wifimanage.RadioStatus{{Radio: "radio0", Band: "5g", Channel: "36", Up: true}},
			Uplinks: []wifimanage.UplinkStatus{{Name: "campus_5g", Enabled: true, Radio: "radio0", SSID: "GiWiFi-5G", Encryption: "psk2", Network: "giwifi_wwan_campus_5g", State: "ready", Up: true, Associated: true, Device: "phy0-sta0", IPv4: "10.0.0.2", Gateway: "10.0.0.1", Signal: -51, Quality: 60, QualityMax: 70, ESSID: "GiWiFi-5G"}},
		},
	}
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fw, fn)
	policyCalls := 0
	app.PolicyApply = func(context.Context) { policyCalls++ }

	// 缺省参数、未知动作与多余参数都应返回用法错误（退出码 2）。
	for _, args := range [][]string{{"wifi"}, {"wifi", "bogus"}, {"wifi", "scan", "radio0", "extra"}, {"wifi", "status", "x"}, {"wifi", "apply", "a", "b"}, {"wifi", "connect"}, {"wifi", "connect", "a", "b"}, {"wifi", "remove"}} {
		out.Reset()
		if rc := app.Execute(ctx, args); rc != 2 || !strings.Contains(out.String(), "Usage: giwifi-portal wifi") {
			t.Fatalf("%v: rc=%d 输出=%q，期望退出码 2 与用法说明", args, rc, out.String())
		}
	}

	// scan 正常输出 JSON 数组并传递 radio 参数。
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "scan", "radio0"}); rc != 0 {
		t.Fatalf("wifi scan rc=%d 输出:\n%s", rc, out.String())
	}
	var scans []wifimanage.ScanResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &scans); err != nil || len(scans) != 1 || scans[0].SSID != "GiWiFi-5G" || scans[0].Signal != -51 {
		t.Fatalf("wifi scan JSON 不符: err=%v scans=%+v 输出:\n%s", err, scans, out.String())
	}
	fw.mu.Lock()
	fw.scanErr = errors.New("iwinfo scan is unavailable")
	fw.mu.Unlock()
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "scan"}); rc != 1 || !strings.Contains(out.String(), "WiFi scan failed: iwinfo scan is unavailable") {
		t.Fatalf("wifi scan 失败 rc=%d 输出=%q", rc, out.String())
	}
	fw.mu.Lock()
	fw.scanErr = nil
	fw.mu.Unlock()

	// status 为绑定的 ready 上联合并账号与在线状态，且不泄露 WiFi 密码或 Portal 密码。
	p.online = true
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "status"}); rc != 0 {
		t.Fatalf("wifi status rc=%d 输出:\n%s", rc, out.String())
	}
	var report wifimanage.Report
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &report); err != nil {
		t.Fatalf("wifi status JSON 解析失败: %v 输出:\n%s", err, out.String())
	}
	if len(report.Uplinks) != 1 || report.Uplinks[0].Account != "wifi_user" || report.Uplinks[0].AccountOnline == nil || !*report.Uplinks[0].AccountOnline {
		t.Fatalf("wifi status 绑定账号/在线状态错误: %+v", report.Uplinks)
	}
	if strings.Contains(out.String(), "wifi-secret-passphrase") || strings.Contains(out.String(), "secret-pass") {
		t.Fatalf("wifi status 输出泄露了密钥:\n%s", out.String())
	}

	// apply 成功时输出连接结果并调用策略钩子；失败时返回 1 且不调用策略。
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "apply", "campus_5g"}); rc != 0 {
		t.Fatalf("wifi apply rc=%d 输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "WiFi uplink campus_5g connected: device=phy0-sta0 ipv4=10.0.0.2 gateway=10.0.0.1") || policyCalls != 1 {
		t.Fatalf("wifi apply 输出或策略调用不符: policy=%d 输出:\n%s", policyCalls, out.String())
	}
	fw.mu.Lock()
	fw.applyErr = errors.New("boom")
	fw.mu.Unlock()
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "apply"}); rc != 1 || !strings.Contains(out.String(), "WiFi apply failed: boom") || policyCalls != 1 {
		t.Fatalf("wifi apply 失败 rc=%d policy=%d 输出=%q", rc, policyCalls, out.String())
	}

	// remove 成功清理生成段并重新同步策略；失败返回 1。
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "remove", "campus_5g"}); rc != 0 {
		t.Fatalf("wifi remove rc=%d 输出:\n%s", rc, out.String())
	}
	if policyCalls != 2 || !strings.Contains(out.String(), "disconnected") {
		t.Fatalf("wifi remove 输出或策略调用不符: policy=%d 输出:\n%s", policyCalls, out.String())
	}
	fw.mu.Lock()
	fw.removeErr = errors.New("remove failed")
	fw.mu.Unlock()
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "remove", "campus_5g"}); rc != 1 || !strings.Contains(out.String(), "WiFi remove failed: remove failed") {
		t.Fatalf("wifi remove 失败 rc=%d 输出=%q", rc, out.String())
	}
	fw.mu.Lock()
	fw.removeErr = nil
	fw.applyErr = nil
	fw.mu.Unlock()

	// connect 在绑定账号离线时复用登录流程完成认证；无绑定账号或 apply 失败返回 1。
	p.online = false
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "connect", "campus_5g"}); rc != 0 {
		t.Fatalf("wifi connect rc=%d 输出:\n%s", rc, out.String())
	}
	if p.authCount != 1 || !strings.Contains(out.String(), "Login succeeded") || !strings.Contains(out.String(), "WiFi uplink campus_5g connected") {
		t.Fatalf("wifi connect 未完成登录: authCount=%d 输出:\n%s", p.authCount, out.String())
	}
	if policyCalls < 3 {
		t.Fatalf("wifi connect 应至少触发链路就绪策略/登录后策略: policyCalls=%d", policyCalls)
	}
	app2, out2, _ := newWifiTestApp(t, p, wifiWANSection, fw, fn)
	if rc := app2.Execute(ctx, []string{"wifi", "connect", "campus_5g"}); rc != 1 || !strings.Contains(out2.String(), "no enabled account is bound") {
		t.Fatalf("无绑定账号 connect rc=%d 输出=%q", rc, out2.String())
	}
	fw.mu.Lock()
	fw.applyErr = errors.New("apply failed")
	fw.mu.Unlock()
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "connect", "campus_5g"}); rc != 1 || !strings.Contains(out.String(), "WiFi connect failed: apply failed") {
		t.Fatalf("connect apply 失败 rc=%d 输出=%q", rc, out.String())
	}
	fw.mu.Lock()
	fw.applyErr = nil
	fw.mu.Unlock()
	// WifiManager 缺失时所有子命令返回明确错误。
	app.Wifi = nil
	out.Reset()
	if rc := app.Execute(ctx, []string{"wifi", "status"}); rc != 1 || !strings.Contains(out.String(), "WiFi manager is unavailable") {
		t.Fatalf("Wifi 管理器缺失 rc=%d 输出=%q", rc, out.String())
	}
	apply, remove, resolve, recover, scan := fw.snapshot()
	if len(scan) != 2 || len(apply) != 5 || len(remove) != 2 || len(recover) != 0 || len(resolve) != 1 {
		t.Fatalf("WiFi 桩调用记录异常: apply=%v remove=%v resolve=%v recover=%v scan=%v", apply, remove, resolve, recover, scan)
	}
	if apply[0] != "campus_5g" || apply[1] != "" || apply[4] != "campus_5g" || remove[0] != "campus_5g" || resolve[0] != "campus_5g" {
		t.Fatalf("WiFi 桩调用参数异常: apply=%v remove=%v resolve=%v", apply, remove, resolve)
	}
}

// TestWiFiAccountResolutionFailClosed 验证 WiFi 账号动态解析成功时使用 l3_device，失败时绝不回退默认路由或静态接口。
func TestWiFiAccountResolutionFailClosed(t *testing.T) {
	ctx := context.Background()
	p := newMockPortal(t)
	baseNet := &fakeNet{ready: true}
	fn := &recordingNet{fakeNet: baseNet}
	fw := &fakeWifiManager{resolveFail: true, resolveReason: "WiFi uplink campus_5g is not connected yet (network interface giwifi_wwan_campus_5g is down)"}
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fw, fn)
	app.loadAccounts() // 触发加载告警不参与断言；账号本身应被接受。
	acc, reason, ok := app.resolveAccount(ctx, app.loadAccounts()[0])
	if ok || acc.Interface != "" || !strings.Contains(reason, "not connected yet") {
		t.Fatalf("解析失败应返回空接口与原因: acc=%+v reason=%q ok=%v", acc, reason, ok)
	}
	// 登录、查询与注销均不得在解析失败时发送任何请求或触碰默认路由。
	for _, tc := range []struct {
		args   []string
		rc     int
		marker string
	}{
		{[]string{"login"}, 1, "Warning: WiFi uplink campus_5g is not connected yet"},
		{[]string{"login", "@section:wifi_user"}, 1, "Warning: WiFi uplink campus_5g is not connected yet"},
		{[]string{"status"}, 1, "Status error: WiFi uplink campus_5g is not connected yet"},
		{[]string{"check"}, 1, "Offline (WiFi uplink campus_5g is not connected yet"},
		{[]string{"logout"}, 2, "Logout error: WiFi uplink campus_5g is not connected yet"},
	} {
		out.Reset()
		if rc := app.Execute(ctx, tc.args); rc != tc.rc || !strings.Contains(out.String(), tc.marker) {
			t.Fatalf("%v: rc=%d 输出=%q，期望 rc=%d 含 %q", tc.args, rc, out.String(), tc.rc, tc.marker)
		}
	}
	if p.getCount != 0 || p.authCount != 0 || p.qasCount != 0 || p.logoutCount != 0 || baseNet.ensureCalls != 0 || baseNet.recovers != 0 {
		t.Fatalf("解析失败不应发起认证或接口恢复: get=%d auth=%d qas=%d logout=%d ensure=%d recovers=%d", p.getCount, p.authCount, p.qasCount, p.logoutCount, baseNet.ensureCalls, baseNet.recovers)
	}
	fn.mu.Lock()
	readyBefore := len(fn.readyIfs)
	fn.mu.Unlock()
	if readyBefore != 0 {
		t.Fatalf("解析失败时不应调用 IfaceReady，实际收到接口: %v", fn.readyIfs)
	}

	// 解析成功后登录、状态查询与注销都针对动态 l3_device，而不是 UCI 中残留的静态 interface。
	fw.mu.Lock()
	fw.resolveFail = false
	fw.resolveDevice = "phy0-sta0"
	fw.mu.Unlock()
	p.online = false
	out.Reset()
	if rc := app.Execute(ctx, []string{"login"}); rc != 0 || p.authCount != 1 || !strings.Contains(out.String(), "Login succeeded") {
		t.Fatalf("解析成功 login rc=%d auth=%d 输出:\n%s", rc, p.authCount, out.String())
	}
	fn.mu.Lock()
	usedReady := append([]string(nil), fn.readyIfs...)
	fn.mu.Unlock()
	if len(usedReady) == 0 || usedReady[0] != "phy0-sta0" {
		t.Fatalf("IfaceReady 应使用动态 l3_device phy0-sta0，实际: %v", usedReady)
	}
	p.online = true
	out.Reset()
	if rc := app.Execute(ctx, []string{"status"}); rc != 0 || !strings.Contains(out.String(), "Online") || !strings.Contains(out.String(), "(phy0-sta0)") {
		t.Fatalf("解析成功 status rc=%d 输出:\n%s", rc, out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"check"}); rc != 0 || !strings.Contains(out.String(), "Online") {
		t.Fatalf("解析成功 check rc=%d 输出:\n%s", rc, out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"logout"}); rc != 0 || p.logoutCount != 1 {
		t.Fatalf("解析成功 logout rc=%d logoutCount=%d 输出:\n%s", rc, p.logoutCount, out.String())
	}
}

// TestCheckConfigDuplicateWiFiWAN 验证 check-config 对重复 wifi_wan 绑定给出固定英文冲突输出。
func TestCheckConfigDuplicateWiFiWAN(t *testing.T) {
	p := newMockPortal(t)
	second := `config account 'wifi_user2'
	option enabled '1'
	option wifi_wan 'campus_5g'
	option username '13800001111'
	option password 'secret-pass'
	option device_type 'windows'
	option auto_rebind '0'
	option interface 'eth1'
`
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection+second, &fakeWifiManager{}, &fakeNet{ready: true})
	if rc := app.Execute(context.Background(), []string{"check-config"}); rc != 1 {
		t.Fatalf("check-config rc=%d 期望 1，输出:\n%s", rc, out.String())
	}
	if strings.TrimSpace(out.String()) != "WiFi uplink campus_5g is bound by both accounts wifi_user and wifi_user2" {
		t.Fatalf("check-config 输出不符:\n%s", out.String())
	}
}

// TestWiFiAccountDaemonRecoveryAndScheduledRestart 验证 WiFi 账号连续不可用时通过 Wifi.Recover 恢复而非 Net.RecoverInterface，
// 且定时重启同样使用 WiFi 逻辑接口恢复且不调用 RestartLink。
func TestWiFiAccountDaemonRecoveryAndScheduledRestart(t *testing.T) {
	p := newMockPortal(t)
	fn := &recordingNet{fakeNet: &fakeNet{ready: false, readyReason: "interface phy0-sta0 has no IPv4 address yet"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fw := &fakeWifiManager{}
	fw.onRecover = func(name string) { cancel() }
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fw, fn)
	accounts := app.loadAccounts()
	if len(accounts) != 1 || accounts[0].WifiWAN != "campus_5g" || accounts[0].Interface != "" {
		t.Fatalf("WiFi 账号加载错误: %+v", accounts)
	}
	trigger := make(chan struct{}, 1)
	app.WaitTrigger = func(ctx context.Context, trigger chan struct{}, timeout time.Duration) (bool, bool) {
		return false, ctx.Err() != nil
	}
	app.runAccount(ctx, cancel, accounts[0], trigger)
	_, _, _, recoverCalls, _ := fw.snapshot()
	if len(recoverCalls) != 1 || recoverCalls[0] != "campus_5g" {
		t.Fatalf("连续失败后应调用一次 Wifi.Recover(campus_5g)，实际: %v", recoverCalls)
	}
	if fn.recovers != 0 || fn.ensureCalls != 0 {
		t.Fatalf("WiFi 账号不应调用 Net.RecoverInterface/EnsureDefaultRoute: recovers=%d ensure=%d", fn.recovers, fn.ensureCalls)
	}
	fn.mu.Lock()
	readyIfaces := append([]string(nil), fn.readyIfs...)
	fn.mu.Unlock()
	if len(readyIfaces) < 3 || readyIfaces[0] != "phy0-sta0" {
		t.Fatalf("IfaceReady 应不少于三次且使用动态 l3_device: %v", readyIfaces)
	}
	if !strings.Contains(out.String(), "WiFi uplink campus_5g unavailable 3 consecutive times") || !strings.Contains(out.String(), "attempting to restart its network interface") {
		t.Fatalf("缺少 WiFi 连续失败恢复日志:\n%s", out.String())
	}

	// 定时重启：到期后调用 Wifi.Recover，绝不调用 RestartLink 或 Net.RecoverInterface。
	base2 := newMockPortal(t)
	fn2 := &recordingNet{fakeNet: &fakeNet{ready: true}}
	fw2 := &fakeWifiManager{}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	fw2.onRecover = func(name string) { cancel2() }
	app2, out2, uciPath2 := newWifiTestApp(t, base2, wifiWANSection+wifiAccountSection, fw2, fn2)
	raw, err := os.ReadFile(uciPath2)
	if err != nil {
		t.Fatalf("读取 UCI 失败: %v", err)
	}
	updated := strings.Replace(string(raw), "option iface_restart_enabled '0'", "option iface_restart_enabled '1'", 1)
	if updated == string(raw) {
		t.Fatal("未找到 iface_restart_enabled 选项")
	}
	if err := os.WriteFile(uciPath2, []byte(updated), 0o644); err != nil {
		t.Fatalf("写入 UCI 失败: %v", err)
	}
	app2.Now = func() time.Time { return time.Date(2026, 12, 23, 4, 0, 5, 0, time.Local) }
	app2.RestartCheckPeriod = time.Hour
	app2.runIfaceRestartLoop(ctx2)
	_, _, _, recover2, _ := fw2.snapshot()
	if len(recover2) != 1 || recover2[0] != "campus_5g" {
		t.Fatalf("定时重启应调用 Wifi.Recover(campus_5g)，实际: %v", recover2)
	}
	fn2.mu.Lock()
	restarts := append([]string(nil), fn2.restarts...)
	fn2.mu.Unlock()
	if len(restarts) != 0 || fn2.recovers != 0 {
		t.Fatalf("WiFi 定时重启不应调用 RestartLink/RecoverInterface: restarts=%v recovers=%d", restarts, fn2.recovers)
	}
	if !strings.Contains(out2.String(), "Scheduled WiFi uplink restart: campus_5g") || !strings.Contains(out2.String(), "WiFi uplink campus_5g restarted") {
		t.Fatalf("缺少 WiFi 定时重启日志:\n%s", out2.String())
	}
}

// TestForceReloginWiFiUsesWifiRecover 验证 WiFi 账号强制重登遇到接口未就绪时通过 Wifi.Recover 重试一次并重新解析 l3_device。
func TestForceReloginWiFiUsesWifiRecover(t *testing.T) {
	p := newMockPortal(t)
	baseNet := &fakeNet{ready: false, readyReason: "interface phy0-sta0 has no IPv4 address yet", waitReady: true}
	fn := &recordingNet{fakeNet: baseNet}
	fw := &fakeWifiManager{}
	fw.onRecover = func(name string) {
		if name != "campus_5g" {
			t.Errorf("Wifi.Recover 目标 = %q，期望 campus_5g", name)
		}
		baseNet.mu.Lock()
		baseNet.ready = true
		baseNet.readyReason = ""
		baseNet.mu.Unlock()
	}
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fw, fn)
	raw := app.loadAccounts()[0]
	acct, reason, okResolve := app.resolveAccount(context.Background(), raw)
	if !okResolve || acct.Interface != "phy0-sta0" {
		t.Fatalf("预备解析失败: acct=%+v reason=%q ok=%v", acct, reason, okResolve)
	}
	ok, info := app.forceRelogin(context.Background(), p.srv.URL, acct, nil)
	if !ok || !strings.Contains(info, "登录成功") {
		t.Fatalf("WiFi 强制重登重试应成功: ok=%v info=%q 输出:\n%s", ok, info, out.String())
	}
	_, _, _, recoverCalls, _ := fw.snapshot()
	if len(recoverCalls) != 1 || recoverCalls[0] != "campus_5g" {
		t.Fatalf("应仅调用一次 Wifi.Recover(campus_5g): %v", recoverCalls)
	}
	if baseNet.recovers != 0 || baseNet.ensureCalls != 0 {
		t.Fatalf("WiFi 强制重登不应调用 Net.RecoverInterface/EnsureDefaultRoute: recovers=%d ensure=%d", baseNet.recovers, baseNet.ensureCalls)
	}
	fn.mu.Lock()
	waits := append([]string(nil), fn.waitIfs...)
	fn.mu.Unlock()
	if len(waits) != 1 || waits[0] != "phy0-sta0" {
		t.Fatalf("恢复后应等待解析出的 phy0-sta0: %v", waits)
	}
	if p.authCount != 1 || p.logoutCount != 0 {
		t.Fatalf("恢复后应只重登一次 auth=%d logout=%d", p.authCount, p.logoutCount)
	}
	if !strings.Contains(out.String(), "restarting WiFi uplink campus_5g and retrying") || !strings.Contains(out.String(), "Relogin succeeded") {
		t.Fatalf("缺少 WiFi 强制重登恢复日志:\n%s", out.String())
	}
}

// TestApplyWifiAtStartupAndRun 验证守护启动时仅在存在启用 wifi_wan 时调用 Apply（不使用真实命令），
// 失败只记录日志，并在 Run 中先于账号监控应用配置。
func TestApplyWifiAtStartupAndRun(t *testing.T) {
	ctx := context.Background()
	p := newMockPortal(t)
	// 没有 wifi_wan 段时直接跳过，不调用 Apply。
	fwEmpty := &fakeWifiManager{}
	appEmpty, outEmpty, _ := newWifiTestApp(t, p, "", fwEmpty, &fakeNet{ready: true})
	appEmpty.applyWifiAtStartup(ctx, p.srv.URL)
	if apply, _, _, _, _ := fwEmpty.snapshot(); len(apply) != 0 || outEmpty.String() != "" {
		t.Fatalf("无启用 wifi_wan 时不应调用 Apply: apply=%v 输出=%q", apply, outEmpty.String())
	}
	// 禁用 wifi_wan 时不调用 Apply，而是幂等清理可能遗留的插件段。
	disabledWAN := strings.Replace(wifiWANSection, "option enabled '1'", "option enabled '0'", 1)
	fwDisabled := &fakeWifiManager{}
	appDisabled, outDisabled, _ := newWifiTestApp(t, p, disabledWAN, fwDisabled, &fakeNet{ready: true})
	appDisabled.applyWifiAtStartup(ctx, p.srv.URL)
	if apply, remove, _, _, _ := fwDisabled.snapshot(); len(apply) != 0 || len(remove) != 1 || remove[0] != "campus_5g" {
		t.Fatalf("禁用 wifi_wan 时应只调用 Remove 清理: apply=%v remove=%v", apply, remove)
	}
	if !strings.Contains(outDisabled.String(), "No enabled WiFi uplinks; cleaned up stale managed configuration") {
		t.Fatalf("禁用清理缺少日志输出: %q", outDisabled.String())
	}
	// 启用时调用 Apply("", baseURL) 并记录就绪结果；失败只打印警告。
	fw := &fakeWifiManager{applyResults: []wifimanage.ApplyResult{{Name: "campus_5g", Network: "giwifi_wwan_campus_5g", Device: "phy0-sta0", IPv4: "10.0.0.2", Gateway: "10.0.0.1", Changed: true}}}
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fw, &fakeNet{ready: true})
	app.applyWifiAtStartup(ctx, p.srv.URL)
	if apply, _, _, _, _ := fw.snapshot(); len(apply) != 1 || apply[0] != "" {
		t.Fatalf("启动应用应调用 Apply 一次且 name 为空: %v", apply)
	}
	if !strings.Contains(out.String(), "Applying configured WiFi uplinks") || !strings.Contains(out.String(), "WiFi uplink campus_5g ready: device=phy0-sta0 ipv4=10.0.0.2 gateway=10.0.0.1") {
		t.Fatalf("启动应用输出不符:\n%s", out.String())
	}
	fw.mu.Lock()
	fw.applyErr = errors.New("no carrier")
	fw.mu.Unlock()
	out.Reset()
	app.applyWifiAtStartup(ctx, p.srv.URL)
	if !strings.Contains(out.String(), "WiFi uplink configuration failed: no carrier") {
		t.Fatalf("启动应用失败应记录日志:\n%s", out.String())
	}
	// Run 集成：启动时先调用 Apply；取消上下文后 Run 正常返回。
	fwRun := &fakeWifiManager{applyResults: []wifimanage.ApplyResult{{Name: "campus_5g", Network: "giwifi_wwan_campus_5g", Device: "phy0-sta0", IPv4: "10.0.0.2", Gateway: "10.0.0.1"}}}
	applied := make(chan struct{})
	fwRun.onApply = func(name string) { close(applied) }
	appRun, outRun, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fwRun, &fakeNet{ready: true})
	appRun.WatchdogInterval = 10 * time.Millisecond
	appRun.PolicyInterval = time.Hour
	appRun.RestartCheckPeriod = time.Hour
	appRun.ReloginCheckPeriod = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- appRun.Run(runCtx) }()
	select {
	case <-applied:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatalf("Run 未在启动时应用 WiFi 配置:\n%s", outRun.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run 返回错误: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run 未随取消退出")
	}
	if apply, _, _, _, _ := fwRun.snapshot(); len(apply) != 1 || apply[0] != "" {
		t.Fatalf("Run 启动应用调用异常: %v", apply)
	}
	if !strings.Contains(outRun.String(), "Applying configured WiFi uplinks") || !strings.Contains(outRun.String(), "WiFi uplink campus_5g ready") {
		t.Fatalf("Run 启动日志缺少 WiFi 应用结果:\n%s", outRun.String())
	}
}

// TestWiFiResolveFailureNeverFallsBackToDefaultRoute 校验 WiFi 账号动态解析失败时，
// 即使失败原因偶然包含“缺默认网关”固定后缀，也不会用空接口重跑 IfaceReady 或退回默认路由认证。
func TestWiFiResolveFailureNeverFallsBackToDefaultRoute(t *testing.T) {
	p := newMockPortal(t)
	baseNet := &fakeNet{ready: true}
	fn := &recordingNet{fakeNet: baseNet}
	fw := &fakeWifiManager{resolveFail: true, resolveReason: "WiFi uplink campus_5g has no default gateway"}
	app, out, _ := newWifiTestApp(t, p, wifiWANSection+wifiAccountSection, fw, fn)
	accounts := app.loadAccounts()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.WaitTrigger = func(ctx context.Context, trigger chan struct{}, timeout time.Duration) (bool, bool) {
		return false, ctx.Err() != nil
	}
	fw.onRecover = func(string) { cancel() }
	app.runAccount(ctx, cancel, accounts[0], make(chan struct{}, 1))
	if p.authCount != 0 || p.qasCount != 0 || p.getCount != 0 {
		t.Fatalf("解析失败不应发起任何 Portal 请求: get=%d auth=%d qas=%d", p.getCount, p.authCount, p.qasCount)
	}
	fn.mu.Lock()
	readyIfaces := append([]string(nil), fn.readyIfs...)
	fn.mu.Unlock()
	if len(readyIfaces) != 0 {
		t.Fatalf("解析失败时不应调用 IfaceReady（尤其不能传空接口）: %v", readyIfaces)
	}
	baseNet.mu.Lock()
	ensureCalls := baseNet.ensureCalls
	baseNet.mu.Unlock()
	if ensureCalls != 0 {
		t.Fatalf("解析失败时不应调用 EnsureDefaultRoute: %d", ensureCalls)
	}
	if !strings.Contains(out.String(), "unavailable 3 consecutive times") || !strings.Contains(out.String(), "WiFi uplink campus_5g has no default gateway") {
		t.Fatalf("缺少 WiFi 不可用恢复日志:\n%s", out.String())
	}
	_, _, _, recoverCalls, _ := fw.snapshot()
	if len(recoverCalls) != 1 || recoverCalls[0] != "campus_5g" {
		t.Fatalf("连续三次不可用后应调用一次 Wifi.Recover: %v", recoverCalls)
	}
}
