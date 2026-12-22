package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/transport"
)

// fakeNet 是测试用的可编程网络状态与恢复动作桩。
type fakeNet struct {
	mu                           sync.Mutex
	mac, ip                      string
	ready                        bool
	readyReason                  string
	ensureCalls, recovers, waits int
	waitReady                    bool
	waitReason                   string
	restarts                     []string
	recoverBusy                  bool
	recoverErr                   error
}

// IfaceMAC 返回测试预设的接口 MAC 地址。
func (f *fakeNet) IfaceMAC(string) string { return f.mac }

// IfaceIPv4 返回测试预设的接口 IPv4 地址。
func (f *fakeNet) IfaceIPv4(string) string { return f.ip }

// IfaceReady 返回预设的接口就绪状态与原因。
func (f *fakeNet) IfaceReady(ctx context.Context, iface, portalURL string) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ready, f.readyReason
}

// EnsureDefaultRoute 返回预设的默认路由确保结果。
func (f *fakeNet) EnsureDefaultRoute(ctx context.Context, iface string) bool {
	f.mu.Lock()
	f.ensureCalls++
	f.mu.Unlock()
	return f.ready
}

// RecoverInterface 记录被请求恢复的接口动作。
func (f *fakeNet) RecoverInterface(ctx context.Context, iface string) (bool, error) {
	f.mu.Lock()
	f.recovers++
	executed, err := !f.recoverBusy, f.recoverErr
	f.mu.Unlock()
	return executed, err
}

// WaitIfaceReady 返回预设的等待接口就绪结果。
func (f *fakeNet) WaitIfaceReady(ctx context.Context, iface, portalURL string, timeout time.Duration) (bool, string) {
	f.mu.Lock()
	f.waits++
	f.mu.Unlock()
	return f.waitReady, f.waitReason
}

// RestartLink 记录被请求重启的接口链路动作。
func (f *fakeNet) RestartLink(ctx context.Context, iface string) error {
	f.mu.Lock()
	f.restarts = append(f.restarts, iface)
	f.mu.Unlock()
	return nil
}

// stats 返回桩记录的接口恢复、等待与重启统计。
func (f *fakeNet) stats() (recovers, waits int, restarts []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.recovers, f.waits, append([]string(nil), f.restarts...)
}

// failAuthClient 在指定次数的 authLogin POST 上模拟网络异常，用于验证恢复后仅重试一次。
type failAuthClient struct {
	inner     HTTPClient
	mu        sync.Mutex
	remaining int
}

// Do 是 HTTPClient 桩方法，按测试脚本返回预设响应或错误。
func (c *failAuthClient) Do(ctx context.Context, req transport.Request) (*transport.Response, error) {
	if req.Method == "POST" && strings.Contains(req.URL, "/gportal/web/authLogin") {
		c.mu.Lock()
		if c.remaining > 0 {
			c.remaining--
			c.mu.Unlock()
			return nil, errors.New("simulated network down")
		}
		c.mu.Unlock()
	}
	return c.inner.Do(ctx, req)
}

// ProbeTCP 是 TCP 探活桩方法，记录请求并返回预设结果。
func (c *failAuthClient) ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error {
	return c.inner.ProbeTCP(ctx, address, iface, timeout)
}

// waitUntil 反复调用条件函数直到成功或测试超时。
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestForceReloginRecoversAndRetriesOnce 验证强制重登恢复与重试一次相关行为。
func TestForceReloginRecoversAndRetriesOnce(t *testing.T) {
	t.Run("retry_success", func(t *testing.T) {
		p := newMockPortal(t)
		policyCalls := 0
		app, out := newTestApp(t, p, defaultTestAccounts(), func(o *Options) {
			o.PolicyApply = func(ctx context.Context) { policyCalls++ }
		})
		fn := &fakeNet{ready: true, waitReady: true}
		app.Net = fn
		app.Client = &failAuthClient{inner: app.Client, remaining: 1}
		acct := firstLoadedAccount(t, app)
		ok, info := app.forceRelogin(context.Background(), app.loadGlobal().BaseURL, acct, nil)
		if !ok || !strings.Contains(info, "登录成功") {
			t.Fatalf("重试应成功: ok=%v info=%q 输出:\n%s", ok, info, out.String())
		}
		recovers, waits, _ := fn.stats()
		if recovers != 1 || waits != 1 || p.authCount != 1 || policyCalls != 1 {
			t.Fatalf("recovers=%d waits=%d auth=%d policy=%d，期望 1/1/1/1", recovers, waits, p.authCount, policyCalls)
		}
		outStr := out.String()
		if !strings.Contains(outStr, "Relogin failed (network error); restarting interface") || !strings.Contains(outStr, "Relogin succeeded") {
			t.Fatalf("强制重登恢复输出不符:\n%s", outStr)
		}
		lines, _ := app.Logger.ReadRecent(0)
		if len(lines) != 1 || !strings.Contains(lines[0], "[relogin]") || !strings.Contains(lines[0], "Success") {
			t.Fatalf("重登日志不符: %v", lines)
		}
	})

	t.Run("retry_fails_only_once", func(t *testing.T) {
		p := newMockPortal(t)
		policyCalls := 0
		app, out := newTestApp(t, p, defaultTestAccounts(), func(o *Options) {
			o.PolicyApply = func(ctx context.Context) { policyCalls++ }
		})
		fn := &fakeNet{ready: true, waitReady: true}
		app.Net = fn
		app.Client = &failAuthClient{inner: app.Client, remaining: 2}
		acct := firstLoadedAccount(t, app)
		ok, info := app.forceRelogin(context.Background(), app.loadGlobal().BaseURL, acct, nil)
		if ok || info != "network error" {
			t.Fatalf("两次均异常应失败且只重试一次: ok=%v info=%q", ok, info)
		}
		recovers, waits, _ := fn.stats()
		if recovers != 1 || waits != 1 || p.authCount != 0 || policyCalls != 0 {
			t.Fatalf("recovers=%d waits=%d auth=%d policy=%d，期望 1/1/0/0", recovers, waits, p.authCount, policyCalls)
		}
		if !strings.Contains(out.String(), "Relogin failed: network error") {
			t.Fatalf("输出缺少重登失败: 异常:\n%s", out.String())
		}
	})
}

// TestForceReloginOnlineLogsOutThenLogsIn 验证强制重登在线日志写出然后日志进入相关行为。
func TestForceReloginOnlineLogsOutThenLogsIn(t *testing.T) {
	p := newMockPortal(t)
	p.online = true
	policyCalls := 0
	app, out := newTestApp(t, p, defaultTestAccounts(), func(o *Options) {
		o.PolicyApply = func(ctx context.Context) { policyCalls++ }
	})
	app.Net = &fakeNet{ready: true}
	var sleeps []time.Duration
	app.Sleep = func(ctx context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	acct := firstLoadedAccount(t, app)
	ok, info := app.forceRelogin(context.Background(), app.loadGlobal().BaseURL, acct, nil)
	if !ok || !strings.Contains(info, "登录成功") {
		t.Fatalf("在线强制重登应成功: ok=%v info=%q 输出:\n%s", ok, info, out.String())
	}
	if p.logoutCount != 1 || p.authCount != 1 {
		t.Fatalf("在线重登应 logout 1 次、authLogin 1 次: logout=%d auth=%d", p.logoutCount, p.authCount)
	}
	if len(sleeps) != 1 || sleeps[0] != 3*time.Second {
		t.Fatalf("在线重登注销后应等待 3 秒: sleeps=%v", sleeps)
	}
	if policyCalls != 1 {
		t.Fatalf("重登成功应刷新策略一次: %d", policyCalls)
	}
	if !strings.Contains(out.String(), "Currently online; starting relogin") {
		t.Fatalf("输出缺少在线强制重登提示:\n%s", out.String())
	}
}

// TestEnqueueReloginAtomicAndValidation 验证入队重登原子与校验相关行为。
func TestEnqueueReloginAtomicAndValidation(t *testing.T) {
	p := newMockPortal(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
	app, _ := newTestApp(t, p, defaultTestAccounts(), nil)
	acct := firstLoadedAccount(t, app)
	emptyKey := accountQueueKey(acct.Name)
	if !app.enqueueRelogin(acct) {
		t.Fatal("无绑定接口账号应使用散列账号键入队")
	}
	if raw, err := os.ReadFile(filepath.Join(queueDir, emptyKey)); err != nil || string(raw) != emptyKey {
		t.Fatalf("账号键触发文件=%q err=%v", raw, err)
	}
	acct.Interface = "eth0"
	if !app.enqueueRelogin(acct) {
		t.Fatal("合法接口入队失败")
	}
	entries, err := os.ReadDir(queueDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("队列目录应含账号键与 eth0 两个文件: entries=%v err=%v", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(queueDir, "eth0"))
	if err != nil || string(raw) != "eth0" {
		t.Fatalf("触发文件内容=%q err=%v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(queueDir, "eth0.tmp")); err == nil {
		t.Fatal("原子替换后不应残留 .tmp")
	}
	for _, bad := range []string{"bad/path", "-eth0", "eth 0", ".", ".."} {
		acct.Interface = bad
		if app.enqueueRelogin(acct) {
			t.Errorf("非法接口 %q 不应入队", bad)
		}
	}
}

// TestWatchdogCleanupDispatchAndTmpSkip 验证看门狗清理分派与临时目录跳过相关行为。
func TestWatchdogCleanupDispatchAndTmpSkip(t *testing.T) {
	p := newMockPortal(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
	if err := os.MkdirAll(queueDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	foreign := filepath.Join(queueDir, "foreign file")
	_ = os.WriteFile(foreign, []byte("old"), 0o644)
	staleTmp := filepath.Join(queueDir, queueTempPrefix+"eth0=123456789")
	_ = os.WriteFile(staleTmp, []byte("tmp"), 0o644)
	old := time.Now().Add(-2 * queueTempStaleAfter)
	if err := os.Chtimes(staleTmp, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	app.WatchdogInterval = 20 * time.Millisecond
	ch := make(chan struct{}, 1)
	triggers := map[string]chan struct{}{"eth0": ch}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 1)
	go func() { app.runWatchdog(ctx, triggers); done <- struct{}{} }()

	if !waitUntil(t, 2*time.Second, func() bool {
		_, errTmp := os.Stat(filepath.Join(queueDir, queueTempPrefix+"eth0=123456789"))
		_, errForeign := os.Stat(foreign)
		return errTmp != nil && errForeign == nil
	}) {
		t.Fatal("watchdog 应只清本插件 .tmp，保留未知文件名")
	}

	// 真实触发文件应分发给对应 channel 并被消费删除。
	acct := firstLoadedAccount(t, app)
	acct.Interface = "eth0"
	if !app.enqueueRelogin(acct) {
		t.Fatal("入队失败")
	}
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog 未分发重登触发")
	}
	if !waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(queueDir, "eth0"))
		return err != nil
	}) {
		t.Fatal("watchdog 消费后未删除触发文件")
	}
	// 扫描阶段必须跳过本插件命名中的临时文件（保留给写入方 rename）。
	liveTmp := filepath.Join(queueDir, queueTempPrefix+"eth0=987654321")
	_ = os.WriteFile(liveTmp, []byte("tmp"), 0o644)
	time.Sleep(80 * time.Millisecond)
	if _, err := os.Stat(liveTmp); err != nil {
		t.Fatal("扫描期间应保留本插件临时文件")
	}
	_ = os.Remove(liveTmp)
	if !strings.Contains(out.String(), "[giwifi-portal] Relogin request received: eth0") {
		t.Fatalf("watchdog 输出缺少收到重登请求:\n%s", out.String())
	}

	// 未知账号文件名也应被消费删除，但不发信号、不打印收到请求。
	_ = os.WriteFile(filepath.Join(queueDir, "unknown"), []byte("x"), 0o644)
	if !waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(queueDir, "unknown"))
		return err != nil
	}) {
		t.Fatal("watchdog 未清理未知账号触发文件")
	}
	if strings.Contains(out.String(), "Relogin request received: unknown") {
		t.Fatalf("未知账号不应打印收到重登请求:\n%s", out.String())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog 未随 context 取消退出")
	}
}

// TestWatchdogStartupCleansOnlyStaleTemp 验证并发入队新写的临时文件不会被启动清理删除。
func TestWatchdogStartupCleansOnlyStaleTemp(t *testing.T) {
	p := newMockPortal(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
	if err := os.MkdirAll(queueDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	stale := filepath.Join(queueDir, queueTempPrefix+"eth0=111111111")
	fresh := filepath.Join(queueDir, queueTempPrefix+"eth0=222222222")
	for _, path := range []string{stale, fresh} {
		if err := os.WriteFile(path, []byte("in-progress"), 0o644); err != nil {
			t.Fatalf("写入临时文件失败: %v", err)
		}
	}
	old := time.Now().Add(-2 * queueTempStaleAfter)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	app, _ := newTestApp(t, p, defaultTestAccounts(), nil)
	app.WatchdogInterval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 1)
	go func() { app.runWatchdog(ctx, map[string]chan struct{}{}); done <- struct{}{} }()
	if !waitUntil(t, 2*time.Second, func() bool {
		_, errStale := os.Stat(stale)
		return errStale != nil
	}) {
		cancel()
		<-done
		t.Fatal("启动清理应删除超过时限的孤儿临时文件")
	}
	if _, err := os.Stat(fresh); err != nil {
		cancel()
		<-done
		t.Fatalf("启动清理误删了刚创建的入队临时文件: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog 未随取消退出")
	}
}

// TestCLILoginAlreadyOnlineEnqueuesWhenDaemonRuns 验证CLI 登录已在线入队当守护进程运行相关行为。
func TestCLILoginAlreadyOnlineEnqueuesWhenDaemonRuns(t *testing.T) {
	p := newMockPortal(t)
	p.online = true
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
	accts := defaultTestAccounts()
	accts[0].iface = "eth0"
	app, out := newTestApp(t, p, accts, func(o *Options) {
		o.IsDaemonRunning = func() bool { return true }
	})
	app.Net = &fakeNet{ready: true}
	if rc := app.Execute(context.Background(), []string{"login"}); rc != 0 {
		t.Fatalf("在线登录提交重登任务 rc=%d 输出:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "Already online; relogin task submitted") {
		t.Fatalf("输出缺少提交重登任务:\n%s", out.String())
	}
	if p.logoutCount != 0 || p.authCount != 0 {
		t.Fatalf("应仅入队而不并发执行 logout/login: logout=%d auth=%d", p.logoutCount, p.authCount)
	}
	raw, err := os.ReadFile(filepath.Join(queueDir, "eth0"))
	if err != nil || string(raw) != "eth0" {
		t.Fatalf("队列触发文件不符: %q err=%v", raw, err)
	}
}

// TestCLILoginOfflineAndEnqueueFailureRespectDaemonOwnership 验证守护运行时 CLI 不并发认证。
func TestCLILoginOfflineAndEnqueueFailureRespectDaemonOwnership(t *testing.T) {
	t.Run("离线账号也入队", func(t *testing.T) {
		p := newMockPortal(t)
		p.online = false
		queueDir := filepath.Join(t.TempDir(), "queue")
		t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
		accts := defaultTestAccounts()
		accts[0].iface = "eth0"
		app, out := newTestApp(t, p, accts, func(o *Options) {
			o.IsDaemonRunning = func() bool { return true }
		})
		app.Net = &fakeNet{ready: true}
		if rc := app.Execute(context.Background(), []string{"login"}); rc != 0 {
			t.Fatalf("离线登录入队 rc=%d 输出:\n%s", rc, out.String())
		}
		if p.authCount != 0 || p.logoutCount != 0 {
			t.Fatalf("不应与守护并发认证: auth=%d logout=%d", p.authCount, p.logoutCount)
		}
		if !strings.Contains(out.String(), "Currently offline; relogin task submitted") {
			t.Fatalf("输出缺少入队结果:\n%s", out.String())
		}
		raw, err := os.ReadFile(filepath.Join(queueDir, "eth0"))
		if err != nil || string(raw) != "eth0" {
			t.Fatalf("离线账号触发文件不符: %q err=%v", raw, err)
		}
	})
	for _, online := range []bool{false, true} {
		name := "离线"
		if online {
			name = "在线"
		}
		t.Run("入队失败不本地认证-"+name, func(t *testing.T) {
			p := newMockPortal(t)
			p.online = online
			badQueue := filepath.Join(t.TempDir(), "blocked")
			if err := os.WriteFile(badQueue, []byte("not a directory"), 0o644); err != nil {
				t.Fatalf("准备阻塞路径失败: %v", err)
			}
			t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", badQueue)
			accts := defaultTestAccounts()
			accts[0].iface = "eth0"
			app, out := newTestApp(t, p, accts, func(o *Options) {
				o.IsDaemonRunning = func() bool { return true }
			})
			app.Net = &fakeNet{ready: true}
			if rc := app.Execute(context.Background(), []string{"login"}); rc == 0 {
				t.Fatalf("入队失败应返回非零；输出:\n%s", out.String())
			}
			if p.authCount != 0 || p.logoutCount != 0 {
				t.Fatalf("入队失败不得回退为并发认证: auth=%d logout=%d", p.authCount, p.logoutCount)
			}
			if !strings.Contains(out.String(), "Failed to submit relogin task") {
				t.Fatalf("输出缺少入队失败原因:\n%s", out.String())
			}
		})
	}
}

// TestDailyReloginScheduleOncePerDay 验证每日重登计划一次每天相关行为。
func TestDailyReloginScheduleOncePerDay(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	setMainOption(t, app, "relogin_enabled", "1")
	setMainOption(t, app, "relogin_time", "04:30")
	setMainOption(t, app, "relogin_jitter", "0")
	app.ReloginCheckPeriod = 20 * time.Millisecond
	loc := time.FixedZone("CST", 8*3600)
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 17, 4, 30, 10, 0, loc)
	app.Now = func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return now }
	setNow := func(v time.Time) { nowMu.Lock(); now = v; nowMu.Unlock() }
	ch := make(chan struct{}, 1)
	key, _ := reloginQueueKey(firstLoadedAccount(t, app))
	triggers := map[string]chan struct{}{key: ch}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 1)
	go func() { app.runReloginScheduleLoop(ctx, triggers); done <- struct{}{} }()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("定时重登未在目标分钟触发")
	}
	if !strings.Contains(out.String(), "[giwifi-portal] Scheduled relogin:") {
		t.Fatalf("输出缺少定时重登:\n%s", out.String())
	}
	time.Sleep(80 * time.Millisecond)
	select {
	case <-ch:
		t.Fatal("同一分钟重复触发定时重登")
	default:
	}
	setNow(time.Date(2026, 12, 18, 4, 30, 0, 0, loc))
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("次日目标分钟未再次触发定时重登")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("定时重登循环未随取消退出")
	}
}

// TestDailyIfaceRestartOncePerDay 验证每日接口重启一次每天相关行为。
func TestDailyIfaceRestartOncePerDay(t *testing.T) {
	p := newMockPortal(t)
	accts := defaultTestAccounts()
	accts[0].iface = "eth0"
	app, out := newTestApp(t, p, accts, nil)
	setMainOption(t, app, "iface_restart_enabled", "1")
	setMainOption(t, app, "iface_restart_time", "04:00")
	em := &fakeNet{ready: true}
	app.Net = em
	app.RestartCheckPeriod = 20 * time.Millisecond
	loc := time.FixedZone("CST", 8*3600)
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, loc)
	app.Now = func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return now }
	setNow := func(v time.Time) { nowMu.Lock(); now = v; nowMu.Unlock() }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 1)
	go func() { app.runIfaceRestartLoop(ctx); done <- struct{}{} }()
	if !waitUntil(t, 2*time.Second, func() bool { _, _, r := em.stats(); return len(r) >= 1 }) {
		t.Fatalf("定时重启接口未触发:\n%s", out.String())
	}
	time.Sleep(80 * time.Millisecond)
	if _, _, r := em.stats(); len(r) != 1 || r[0] != "eth0" {
		t.Fatalf("同一分钟重复重启或接口不正确: %v", r)
	}
	setNow(time.Date(2026, 12, 18, 4, 0, 0, 0, loc))
	if !waitUntil(t, 2*time.Second, func() bool { _, _, r := em.stats(); return len(r) >= 2 }) {
		t.Fatal("次日目标分钟未再次定时重启接口")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("定时接口重启循环未随取消退出")
	}
	if !strings.Contains(out.String(), "Scheduled interface restart: eth0") || !strings.Contains(out.String(), "Interface eth0 restarted") {
		t.Fatalf("输出缺少定时重启接口日志:\n%s", out.String())
	}
}

// TestPolicySyncLoopPeriodic 验证策略同步循环周期相关行为。
func TestPolicySyncLoopPeriodic(t *testing.T) {
	p := newMockPortal(t)
	var mu sync.Mutex
	calls := 0
	app, _ := newTestApp(t, p, defaultTestAccounts(), func(o *Options) {
		o.PolicyApply = func(ctx context.Context) { mu.Lock(); calls++; mu.Unlock() }
	})
	app.PolicyInterval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 1)
	go func() { app.runPolicySyncLoop(ctx); done <- struct{}{} }()
	if !waitUntil(t, 2*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return calls >= 2 }) {
		t.Fatal("策略同步未按周期重复执行")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("策略同步循环未随取消退出")
	}
}

// TestRunLifecycleDisabledEmptyAndCancel 验证运行生命周期停用空与取消相关行为。
func TestRunLifecycleDisabledEmptyAndCancel(t *testing.T) {
	t.Run("disabled_stops", func(t *testing.T) {
		p := newMockPortal(t)
		stops := 0
		app, out := newTestApp(t, p, defaultTestAccounts(), nil)
		setMainOption(t, app, "enabled", "0")
		app.StopService = func(ctx context.Context) { stops++ }
		if err := app.Run(context.Background()); err != nil {
			t.Fatalf("Run disabled 返回错误: %v", err)
		}
		if stops != 1 || p.authCount != 0 {
			t.Fatalf("禁用应停止服务且不登录: flags=%d auth=%d", stops, p.authCount)
		}
		if !strings.Contains(out.String(), "Configuration disabled (enabled=0); stopping daemon") {
			t.Fatalf("输出缺少禁用停止提示:\n%s", out.String())
		}
	})

	t.Run("no_accounts_exits", func(t *testing.T) {
		p := newMockPortal(t)
		stops := 0
		app, out := newTestApp(t, p, nil, func(o *Options) {
			o.StopService = func(ctx context.Context) { stops++ }
		})
		if err := app.Run(context.Background()); err != nil {
			t.Fatalf("无账号 Run 返回错误: %v", err)
		}
		if stops != 0 || p.authCount != 0 {
			t.Fatalf("无账号不应停止服务/登录: flags=%d auth=%d", stops, p.authCount)
		}
		if !strings.Contains(out.String(), "No enabled accounts; exiting") {
			t.Fatalf("输出缺少无账号退出:\n%s", out.String())
		}
	})

	t.Run("context_cancel_stops_all_goroutines", func(t *testing.T) {
		p := newMockPortal(t)
		p.online = true
		var mu sync.Mutex
		policyCalls := 0
		app, out := newTestApp(t, p, defaultTestAccounts(), func(o *Options) {
			o.Sleep = nil
			o.PolicyApply = func(ctx context.Context) { mu.Lock(); policyCalls++; mu.Unlock() }
			o.WatchdogInterval = 20 * time.Millisecond
			o.PolicyInterval = 30 * time.Millisecond
			o.RestartCheckPeriod = 30 * time.Millisecond
			o.ReloginCheckPeriod = 30 * time.Millisecond
		})
		before := runtime.NumGoroutine()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- app.Run(ctx) }()
		if !waitUntil(t, 3*time.Second, func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.qasCount >= 1
		}) {
			cancel()
			<-done
			t.Fatalf("守护未开始轮询:\n%s", out.String())
		}
		time.Sleep(50 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run 取消后返回错误: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Run 未随 context 取消退出")
		}
		after := runtime.NumGoroutine()
		if after > before+1 {
			t.Errorf("Run 退出后 goroutine 可能泄漏: before=%d after=%d", before, after)
		}
		if !strings.Contains(out.String(), "Interrupt signal received; exiting") {
			t.Fatalf("取消时未打印中断退出:\n%s", out.String())
		}
		mu.Lock()
		pc := policyCalls
		mu.Unlock()
		if pc < 1 {
			t.Fatalf("守护周期策略同步未执行: %d", pc)
		}
	})
}
