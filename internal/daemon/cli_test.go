package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/portal"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/version"
)

// firstLoadedAccount 从加载配置中取出首个账号用于测试。
func firstLoadedAccount(t *testing.T, app *App) config.Account {
	t.Helper()
	accs, warnings := config.LoadAccountsReport(app.UCIPath)
	if len(accs) != 1 {
		t.Fatalf("期望 1 个账号，得到 %d（告警 %v）", len(accs), warnings)
	}
	return accs[0]
}

// setMainOption 修改 UCI 主段指定选项并提交，供 CLI 用例准备配置。
func setMainOption(t *testing.T, app *App, key, value string) {
	t.Helper()
	raw, err := os.ReadFile(app.UCIPath)
	if err != nil {
		t.Fatalf("读取 UCI 失败: %v", err)
	}
	lines := strings.Split(string(raw), "\n")
	prefix := "\toption " + key + " "
	found := false
	for i, line := range lines {
		if strings.HasPrefix(line, prefix) {
			lines[i] = prefix + "'" + uciQuote(value) + "'"
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("UCI 主段缺少选项 %s", key)
	}
	if err := os.WriteFile(app.UCIPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("写入 UCI 失败: %v", err)
	}
}

// TestCLILoginCheckStatusAndLog 验证CLI 登录检查状态与Log相关行为。
func TestCLILoginCheckStatusAndLog(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	ctx := context.Background()

	if rc := app.Execute(ctx, []string{"login"}); rc != 0 {
		t.Fatalf("login 退出码=%d，期望 0；输出:\n%s", rc, out.String())
	}
	if p.authCount != 1 || p.qasCount != 1 {
		t.Fatalf("请求次数 auth=%d qas=%d，期望 1/1", p.authCount, p.qasCount)
	}
	if !strings.HasPrefix(p.gotPostBody, "data=") || !strings.Contains(p.gotPostBody, "&iv=") {
		t.Fatalf("登录体不符合 data/iv 表单格式: %q", p.gotPostBody)
	}
	if len(p.rounds) != 1 || p.rounds[0] != "0" {
		t.Fatalf("authLogin round=%v，期望 [0]", p.rounds)
	}
	if p.lastUA != portal.UAPresets["windows"] {
		t.Fatalf("UA=%q，期望 Windows 预设", p.lastUA)
	}
	if len(p.gotCookies) == 0 || p.gotCookies[len(p.gotCookies)-1] != "PHPSESSID=testsid" {
		t.Fatalf("auth POST Cookie 未携带手动 PHPSESSID: %v", p.gotCookies)
	}
	if !strings.Contains(out.String(), "Login succeeded") {
		t.Fatalf("输出缺少登录成功:\n%s", out.String())
	}
	if strings.Contains(out.String(), "secret-pass") {
		t.Fatalf("输出泄漏密码:\n%s", out.String())
	}
	logRaw, err := os.ReadFile(app.Logger.Path)
	if err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	if strings.Contains(string(logRaw), "secret-pass") {
		t.Fatalf("日志泄漏密码: %s", logRaw)
	}
	if strings.Contains(string(logRaw), "13800001111") {
		t.Fatalf("日志泄漏完整账号: %s", logRaw)
	}
	lines, err := app.Logger.ReadRecent(0)
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "Success") || !strings.Contains(lines[0], "[login]") {
		t.Fatalf("日志写入不符合预期: %v err=%v", lines, err)
	}

	// check：在线 0，掉线 1，并验证 queryAuthState 表单顺序与 sign 编码。
	p.online = true
	out.Reset()
	if rc := app.Execute(ctx, []string{"check"}); rc != 0 {
		t.Fatalf("check 在线退出码=%d，输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Online") {
		t.Fatalf("check 在线输出缺少在线:\n%s", out.String())
	}
	if p.gotQASBody != "userIp=10.50.240.101&sign=a%2Fb%2Bc%3D" {
		t.Fatalf("queryAuthState body=%q", p.gotQASBody)
	}

	p.online = false
	out.Reset()
	if rc := app.Execute(ctx, []string{"check"}); rc != 1 {
		t.Fatalf("check 掉线退出码=%d，期望 1；输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Offline") {
		t.Fatalf("check 掉线输出缺少掉线:\n%s", out.String())
	}

	// status：在线时长 1234s -> 00:20:34。
	p.online = true
	out.Reset()
	if rc := app.Execute(ctx, []string{"status"}); rc != 0 {
		t.Fatalf("status 在线退出码=%d，输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Online, current online duration 00:20:34") {
		t.Fatalf("status 输出缺少在线时长:\n%s", out.String())
	}

	p.online = false
	out.Reset()
	if rc := app.Execute(ctx, []string{"status"}); rc != 1 {
		t.Fatalf("status 掉线退出码=%d，期望 1；输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Offline") {
		t.Fatalf("status 掉线输出:\n%s", out.String())
	}
}

// TestCLIEmptyAccountsUsageAndVersion 验证CLI 空账号用法与版本相关行为。
func TestCLIEmptyAccountsUsageAndVersion(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, nil, nil)
	ctx := context.Background()
	if rc := app.Execute(ctx, []string{"check"}); rc != 1 {
		t.Fatalf("无账号 check=%d 期望 1", rc)
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"unknown-command"}); rc != 2 {
		t.Fatalf("未知命令=%d 期望 2", rc)
	}
	if !strings.Contains(out.String(), "Usage: giwifi-portal") {
		t.Fatalf("未知命令未打印用法: %s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"login"}); rc != 3 {
		t.Fatalf("无账号 login=%d 期望 3", rc)
	}
	if !strings.Contains(out.String(), "Error: no enabled accounts with complete configuration") {
		t.Fatalf("无账号 login 输出:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"login", "nope"}); rc != 3 {
		t.Fatalf("指定不存在账号 login=%d 期望 3", rc)
	}
	if !strings.Contains(out.String(), "Error: account nope does not exist or is not enabled") {
		t.Fatalf("指定不存在输出:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"logout", "nope"}); rc != 1 {
		t.Fatalf("指定不存在账号 logout=%d 期望 1", rc)
	}
	if !strings.Contains(out.String(), "Account not found: nope") {
		t.Fatalf("logout 不存在输出:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"status"}); rc != 1 {
		t.Fatalf("无账号 status=%d 期望 1", rc)
	}
	if !strings.Contains(out.String(), "No enabled accounts") {
		t.Fatalf("无账号 status 输出:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"log"}); rc != 1 {
		t.Fatalf("无日志 log=%d 期望 1", rc)
	}
	if !strings.Contains(out.String(), "No authentication log entries") {
		t.Fatalf("无日志输出:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"--version"}); rc != 0 || !strings.Contains(out.String(), "giwifi-portal "+version.Version) {
		t.Fatalf("--version rc=%d 输出=%q", rc, out.String())
	}
}

// TestCLIAccountTargeting 验证CLI 账号定位相关行为。
func TestCLIAccountTargeting(t *testing.T) {
	p := newMockPortal(t)
	accounts := []testAccount{
		{name: "s1", iface: "", username: "user-one", password: "pass-one"},
		{name: "s2", iface: "eth9", username: "user-two", password: "pass-two"},
	}
	app, out := newTestApp(t, p, accounts, nil)
	ctx := context.Background()
	if rc := app.Execute(ctx, []string{"login", "user-two"}); rc != 0 {
		t.Fatalf("按用户名 login=%d 输出:\n%s", rc, out.String())
	}
	if p.authCount != 1 {
		t.Fatalf("指定单个账号却登录了 %d 个", p.authCount)
	}
	if !strings.Contains(out.String(), logfile.MaskAccount("user-two")) {
		t.Fatalf("标签未显示脱敏后的目标用户名:\n%s", out.String())
	}
	if strings.Contains(out.String(), "pass-two") || strings.Contains(out.String(), "pass-one") {
		t.Fatalf("输出泄漏密码:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"login", "s1"}); rc != 0 || p.authCount != 2 {
		t.Fatalf("按段名 login rc=%d auth=%d 输出:\n%s", rc, p.authCount, out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"login", "nope"}); rc != 3 {
		t.Fatalf("不存在账号 login=%d 期望 3", rc)
	}
}

// TestDoLoginRebindMatrix 验证执行登录换绑矩阵相关行为。
func TestDoLoginRebindMatrix(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		autoRebind string
		wantOK     bool
		wantAuth   int
		wantRebind int
		wantSleeps []time.Duration
		wantInfo   []string
	}{
		{"rebind_success", "rebind", "1", true, 2, 1, []time.Duration{6 * time.Second}, []string{"rebound and re-authenticated"}},
		{"rebind_fail", "rebind_fail", "1", false, 1, 1, nil, []string{"reBindMac rebind failed: 换绑拒绝", "original failure"}},
		{"rebind_reauth_fail", "rebind_reauth_fail", "1", false, 2, 1, []time.Duration{6 * time.Second}, []string{"Rebind succeeded but re-authentication failed: 重认证失败测试"}},
		{"missing_bindmac", "no_bindmac", "1", false, 1, 0, nil, []string{"Rebind failed: Portal did not return bindmac", "该账号已绑定过其他同类型设备"}},
		{"reason_41_no_rebind", "no_rebind", "1", false, 1, 0, nil, []string{"reasoncode=41", "Please bind a mobile phone number first"}},
		{"reason_55_no_rebind", "reason55", "1", false, 1, 0, nil, []string{"reasoncode=55", "Hotspot/tethering risk control triggered"}},
		{"ban_hint_no_rebind", "ban", "1", false, 1, 0, nil, []string{"封禁"}},
		{"auto_rebind_off", "rebind", "0", false, 1, 0, nil, []string{"该账号已绑定过其他同类型设备"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newMockPortal(t)
			p.mode = tc.mode
			accts := defaultTestAccounts()
			accts[0].autoRebind = tc.autoRebind
			app, _ := newTestApp(t, p, accts, nil)
			var sleeps []time.Duration
			app.Sleep = func(ctx context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			}
			acct := firstLoadedAccount(t, app)
			baseURL := app.loadGlobal().BaseURL
			ok, info, err := app.doLogin(context.Background(), baseURL, acct, nil)
			if err != nil {
				t.Fatalf("doLogin 返回异常: %v", err)
			}
			if ok != tc.wantOK || p.authCount != tc.wantAuth || p.rebindCount != tc.wantRebind {
				t.Fatalf("ok=%v info=%q auth=%d rebind=%d，期望 ok=%v auth=%d rebind=%d", ok, info, p.authCount, p.rebindCount, tc.wantOK, tc.wantAuth, tc.wantRebind)
			}
			for _, needle := range tc.wantInfo {
				if !strings.Contains(info, needle) {
					t.Errorf("info=%q 缺少 %q", info, needle)
				}
			}
			if len(sleeps) != len(tc.wantSleeps) {
				t.Fatalf("sleeps=%v，期望 %v", sleeps, tc.wantSleeps)
			}
			for i := range sleeps {
				if sleeps[i] != tc.wantSleeps[i] {
					t.Errorf("sleep[%d]=%v，期望 %v", i, sleeps[i], tc.wantSleeps[i])
				}
			}
		})
	}
}

// TestLoginFrequentRetryOnce 验证登录频繁重试一次相关行为。
func TestLoginFrequentRetryOnce(t *testing.T) {
	p := newMockPortal(t)
	p.mode = "frequent_once"
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	var sleeps []time.Duration
	app.Sleep = func(ctx context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	if rc := app.Execute(context.Background(), []string{"login"}); rc != 0 {
		t.Fatalf("频繁重试后 login rc=%d，输出:\n%s", rc, out.String())
	}
	if p.authCount != 2 {
		t.Fatalf("authCount=%d，期望 2", p.authCount)
	}
	if len(sleeps) != 1 || sleeps[0] != 6*time.Second {
		t.Fatalf("sleeps=%v，期望 [6s]", sleeps)
	}
	if !strings.Contains(out.String(), "Too many attempts; waiting 6 seconds before retrying authentication") {
		t.Fatalf("输出缺少限流重试提示:\n%s", out.String())
	}
}

// TestDeviceTypeUAAnd403Fallback 验证设备类型UA 与403 回退相关行为。
func TestDeviceTypeUAAnd403Fallback(t *testing.T) {
	cases := []struct {
		deviceType string
		deviceUA   string
		wantUA     string
	}{
		{"windows", "", portal.UAPresets["windows"]},
		{"android", "", portal.UAPresets["android"]},
		{"iphone", "", portal.UAPresets["iphone"]},
		{"ipad", "", portal.UAPresets["ipad"]},
		{"android", "Custom-UA/1.0", "Custom-UA/1.0"},
	}
	for _, tc := range cases {
		t.Run(tc.deviceType+"/"+tc.deviceUA, func(t *testing.T) {
			p := newMockPortal(t)
			accts := defaultTestAccounts()
			accts[0].deviceType = tc.deviceType
			accts[0].deviceUA = tc.deviceUA
			app, out := newTestApp(t, p, accts, nil)
			if rc := app.Execute(context.Background(), []string{"login"}); rc != 0 {
				t.Fatalf("login rc=%d 输出:\n%s", rc, out.String())
			}
			if p.lastGetUA != tc.wantUA || p.lastUA != tc.wantUA {
				t.Fatalf("GET UA=%q POST UA=%q，期望 %q", p.lastGetUA, p.lastUA, tc.wantUA)
			}
		})
	}

	t.Run("403_fallback_windows", func(t *testing.T) {
		p := newMockPortal(t)
		p.rejectUA = portal.UAPresets["windows"]
		accts := defaultTestAccounts()
		accts[0].deviceType = "android"
		app, out := newTestApp(t, p, accts, nil)
		if rc := app.Execute(context.Background(), []string{"login"}); rc != 0 {
			t.Fatalf("403 回退后 login rc=%d，输出:\n%s", rc, out.String())
		}
		if p.lastGetUA != portal.UAPresets["windows"] {
			t.Fatalf("GET 未回退 Windows UA: get=%q", p.lastGetUA)
		}
		// 参考实现只对登录页 GET 回退 Windows UA；authLogin POST 仍使用账号配置 UA。
		if p.lastUA != portal.UAPresets["android"] {
			t.Fatalf("authLogin POST UA 应保持账号配置 Android: %q", p.lastUA)
		}
		if p.getCount < 2 || p.authCount != 1 {
			t.Fatalf("回退请求次数不符合预期 get=%d auth=%d", p.getCount, p.authCount)
		}
	})
}

// TestCLILogoutSuccessFailureAndException 验证CLI 注销成功失败与异常相关行为。
func TestCLILogoutSuccessFailureAndException(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	ctx := context.Background()

	if rc := app.Execute(ctx, []string{"logout"}); rc != 0 {
		t.Fatalf("logout rc=%d 输出:\n%s", rc, out.String())
	}
	if p.logoutCount != 1 || !strings.Contains(out.String(), "Logged out") {
		t.Fatalf("logout 未成功: count=%d 输出:\n%s", p.logoutCount, out.String())
	}
	wantBody := "nasName=LITBAS1&nasIp=&userIp=10.50.240.101&userMac=&ssid=&apMac=&pid=23&vlan=&sign=a%2Fb%2Bc%3D&iv=0123456789abcdef&redirectUrl=http%3A%2F%2F1.2.3.4&portalTemplateId=23"
	if p.gotLogoutBody != wantBody {
		t.Fatalf("注销表单顺序/编码不符:\n got: %s\nwant: %s", p.gotLogoutBody, wantBody)
	}
	logLines, _ := app.Logger.ReadRecent(0)
	if len(logLines) != 1 || !strings.Contains(logLines[0], "Logged out") || !strings.Contains(logLines[0], "[logout]") {
		t.Fatalf("注销日志不符: %v", logLines)
	}

	p.logoutMode = "fail"
	out.Reset()
	if rc := app.Execute(ctx, []string{"logout"}); rc != 1 {
		t.Fatalf("logout 业务失败 rc=%d 期望 1，输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Logout failed: 注销被拒") {
		t.Fatalf("logout 失败输出:\n%s", out.String())
	}

	p.logoutMode = "invalid"
	out.Reset()
	if rc := app.Execute(ctx, []string{"logout"}); rc != 2 {
		t.Fatalf("logout 非 JSON rc=%d 期望 2，输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Logout error: logout returned non-JSON") {
		t.Fatalf("logout 异常输出:\n%s", out.String())
	}
	if strings.Contains(out.String(), "secret-pass") {
		t.Fatalf("logout 输出泄漏密码")
	}
}

// TestCLIStatusErrorsAndSessionLimited 验证CLI 状态错误与会话有界相关行为。
func TestCLIStatusErrorsAndSessionLimited(t *testing.T) {
	p := newMockPortal(t)
	p.mode = "qas_invalid"
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	ctx := context.Background()

	if rc := app.Execute(ctx, []string{"status"}); rc != 0 {
		t.Fatalf("status 会话查询受限但链路正常 rc=%d，输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Online (Portal session query limited; link is healthy)") {
		t.Fatalf("status 输出不符:\n%s", out.String())
	}
	out.Reset()
	if rc := app.Execute(ctx, []string{"check"}); rc != 2 {
		t.Fatalf("check 异常 rc=%d 期望 2，输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Check error: queryAuthState response is not JSON") {
		t.Fatalf("check 异常输出不符:\n%s", out.String())
	}
}

// TestCheckConfigConflicts 验证检查配置冲突相关行为。
func TestCheckConfigConflicts(t *testing.T) {
	p := newMockPortal(t)
	accounts := []testAccount{
		{name: "a1", iface: "eth0", username: "u1", password: "p1"},
		{name: "a2", iface: "eth0", username: "u2", password: "p2"},
		{name: "a3", iface: "", username: "u3", password: "p3"},
		{name: "a4", iface: "", username: "u4", password: "p4"},
	}
	app, out := newTestApp(t, p, accounts, nil)
	if rc := app.Execute(context.Background(), []string{"check-config"}); rc != 1 {
		t.Fatalf("check-config 冲突 rc=%d 期望 1，输出:\n%s", rc, out.String())
	}
	if strings.TrimSpace(out.String()) != "Interface eth0 is bound by both accounts a1 and a2" {
		t.Fatalf("check-config 输出不符:\n%s", out.String())
	}

	p2 := newMockPortal(t)
	okAccounts := []testAccount{
		{name: "a1", iface: "eth0", username: "u1", password: "p1"},
		{name: "a2", iface: "eth1", username: "u2", password: "p2"},
		{name: "a3", iface: "", username: "u3", password: "p3"},
		{name: "a4", iface: "", username: "u4", password: "p4"},
	}
	app2, out2 := newTestApp(t, p2, okAccounts, nil)
	if rc := app2.Execute(context.Background(), []string{"check-config"}); rc != 0 || out2.String() != "" {
		t.Fatalf("check-config 无冲突 rc=%d 输出=%q", rc, out2.String())
	}
}

// TestCLILogOrderAndLimit 验证CLI Log顺序与限制相关行为。
func TestCLILogOrderAndLimit(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, nil, nil)
	var b strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&b, "line-%03d\n", i)
	}
	if err := os.WriteFile(app.Logger.Path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("写日志失败: %v", err)
	}
	if rc := app.Execute(context.Background(), []string{"log"}); rc != 0 {
		t.Fatalf("log rc=%d 输出:\n%s", rc, out.String())
	}
	gotLines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(gotLines) != 50 {
		t.Fatalf("log 输出行数=%d 期望 50", len(gotLines))
	}
	if gotLines[0] != "line-060" || gotLines[49] != "line-011" {
		t.Fatalf("log 应最新在上且保留最近 50 条: first=%q last=%q", gotLines[0], gotLines[49])
	}
}

// TestSyncUA3F 验证同步UA 3F相关行为。
func TestSyncUA3F(t *testing.T) {
	t.Run("empty_noop", func(t *testing.T) {
		p := newMockPortal(t)
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		fx := &fakeExec{}
		app.Exec = fx.run
		if rc := app.Execute(context.Background(), []string{"sync-ua3f"}); rc != 0 || len(fx.cmds) != 0 || out.String() != "" {
			t.Fatalf("空值同步应完全不动 UA3F: rc=%d cmds=%v out=%q", rc, fx.cmds, out.String())
		}
	})

	t.Run("preset_maps_and_restarts", func(t *testing.T) {
		p := newMockPortal(t)
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		setMainOption(t, app, "ua3f_sync_ua", "android")
		fx := &fakeExec{respond: func(name string, args []string) ([]byte, error) {
			if name == "uci" && len(args) == 2 && args[0] == "get" {
				return []byte("old-ua\n"), nil
			}
			return nil, nil
		}}
		app.Exec = fx.run
		if rc := app.Execute(context.Background(), []string{"sync-ua3f"}); rc != 0 {
			t.Fatalf("sync-ua3f rc=%d", rc)
		}
		want := [][]string{
			{"uci", "get", "ua3f.main.ua"},
			{"uci", "set", "ua3f.main.ua=" + portal.UAPresets["android"]},
			{"uci", "commit", "ua3f"},
			{"/etc/init.d/ua3f", "restart"},
		}
		if fmt.Sprint(fx.cmds) != fmt.Sprint(want) {
			t.Fatalf("命令序列不符:\n got=%v\nwant=%v", fx.cmds, want)
		}
		if !strings.Contains(out.String(), "UA3F sync: UA updated to device type android") {
			t.Fatalf("输出不符: %q", out.String())
		}
	})

	t.Run("idempotent_no_write", func(t *testing.T) {
		p := newMockPortal(t)
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		setMainOption(t, app, "ua3f_sync_ua", "android")
		fx := &fakeExec{respond: func(name string, args []string) ([]byte, error) {
			return []byte(portal.UAPresets["android"] + "\n"), nil
		}}
		app.Exec = fx.run
		if rc := app.Execute(context.Background(), []string{"sync-ua3f"}); rc != 0 || len(fx.cmds) != 1 || out.String() != "" {
			t.Fatalf("已一致幂等: rc=%d cmds=%v out=%q", rc, fx.cmds, out.String())
		}
	})

	t.Run("ua3f_missing_skips", func(t *testing.T) {
		p := newMockPortal(t)
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		setMainOption(t, app, "ua3f_sync_ua", "android")
		fx := &fakeExec{respond: func(name string, args []string) ([]byte, error) {
			return nil, errors.New("exit status 1")
		}}
		app.Exec = fx.run
		if rc := app.Execute(context.Background(), []string{"sync-ua3f"}); rc != 0 || len(fx.cmds) != 1 || out.String() != "" {
			t.Fatalf("UA3F 未安装/未配置应跳过: rc=%d cmds=%v out=%q", rc, fx.cmds, out.String())
		}
	})

	t.Run("full_custom_ua", func(t *testing.T) {
		p := newMockPortal(t)
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		custom := "CustomUA/1.0 (Test)"
		setMainOption(t, app, "ua3f_sync_ua", custom)
		fx := &fakeExec{respond: func(name string, args []string) ([]byte, error) {
			if name == "uci" && len(args) == 2 && args[0] == "get" {
				return []byte("old\n"), nil
			}
			return nil, nil
		}}
		app.Exec = fx.run
		if rc := app.Execute(context.Background(), []string{"sync-ua3f"}); rc != 0 {
			t.Fatalf("sync-ua3f rc=%d", rc)
		}
		if len(fx.cmds) != 4 || fx.cmds[1][2] != "ua3f.main.ua="+custom {
			t.Fatalf("完整 UA 未被直接同步: %v", fx.cmds)
		}
		if strings.TrimSpace(out.String()) != "UA3F sync: UA updated" {
			t.Fatalf("完整 UA 输出不符: %q", out.String())
		}
	})

	t.Run("write_failure_returns_nonzero", func(t *testing.T) {
		p := newMockPortal(t)
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		setMainOption(t, app, "ua3f_sync_ua", "android")
		fx := &fakeExec{respond: func(name string, args []string) ([]byte, error) {
			if name == "uci" && len(args) == 2 && args[0] == "get" {
				return []byte("old\n"), nil
			}
			if name == "uci" && len(args) >= 1 && args[0] == "set" {
				return nil, errors.New("exit status 1")
			}
			return nil, nil
		}}
		app.Exec = fx.run
		if rc := app.Execute(context.Background(), []string{"sync-ua3f"}); rc != 1 {
			t.Fatalf("写入失败应返回 1，得到 %d", rc)
		}
		if len(fx.cmds) != 2 || !strings.Contains(out.String(), "UA3F sync failed") {
			t.Fatalf("写入失败不应继续 commit/restart: cmds=%v out=%q", fx.cmds, out.String())
		}
	})
}
