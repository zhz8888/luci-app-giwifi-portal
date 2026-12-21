package daemon

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/config"
	"github.com/zhz8888/luci-app-giwifi-portal/internal/logfile"
)

// TestSleepContextHelpers 验证非正时长、取消、超时与正常计时路径。
func TestSleepContextHelpers(t *testing.T) {
	if err := sleepContext(context.Background(), 0); err != nil {
		t.Fatalf("零时长返回 %v，期望 nil", err)
	}
	if err := sleepContext(context.Background(), -time.Second); err != nil {
		t.Fatalf("负时长返回 %v，期望 nil", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消 context 返回 %v，期望 context.Canceled", err)
	}
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(10*time.Millisecond))
	defer cancelDeadline()
	if err := sleepContext(deadlineCtx, time.Hour); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("超时 context 返回 %v，期望 context.DeadlineExceeded", err)
	}
	start := time.Now()
	if err := sleepContext(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("正常计时返回 %v，期望 nil", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("正常计时等待异常: %v", elapsed)
	}
}

// TestEnvOr 验证环境变量为空或未设置时回退默认值，非空时取环境值。
func TestEnvOr(t *testing.T) {
	const key = "GIWIFI_TEST_ENV_OR_HELPER"
	t.Setenv(key, "")
	if got := envOr(key, "fallback"); got != "fallback" {
		t.Fatalf("空环境变量 envOr = %q，期望 fallback", got)
	}
	t.Setenv(key, "from-env")
	if got := envOr(key, "fallback"); got != "from-env" {
		t.Fatalf("非空环境变量 envOr = %q，期望 from-env", got)
	}
}

// TestExitError 验证仅子进程退出错误（含包装）被识别，普通错误与 nil 不被误判。
func TestExitError(t *testing.T) {
	if exitError(nil) {
		t.Fatal("exitError(nil) 应为 false")
	}
	if exitError(errors.New("普通错误")) {
		t.Fatal("普通错误不应识别为 ExitError")
	}
	exit := &exec.ExitError{}
	if !exitError(exit) {
		t.Fatal("*exec.ExitError 应识别为退出错误")
	}
	if exitError(errors.New("wrapped: " + exit.Error())) {
		t.Fatal("仅拼接文本已丢失错误类型，不应识别为 ExitError")
	}
	if !exitError(errors.Join(errors.New("outer"), exit)) {
		t.Fatal("errors.Join 包装的 *exec.ExitError 应被识别")
	}
}

// TestContainsAny 验证子串匹配的命中、未命中、空候选与短字符串边界。
func TestContainsAny(t *testing.T) {
	cases := []struct {
		s    string
		subs []string
		want bool
	}{
		{"", nil, false},
		{"abc", nil, false},
		{"abc", []string{"x", "b"}, true},
		{"abc", []string{"x", "y"}, false},
		{"abc", []string{"", "z"}, true},
		{"", []string{"a"}, false},
	}
	for _, tc := range cases {
		if got := containsAny(tc.s, tc.subs...); got != tc.want {
			t.Fatalf("containsAny(%q, %v) = %v，期望 %v", tc.s, tc.subs, got, tc.want)
		}
	}
}

// TestNewAppDefaultsAndInjectedDependencies 验证 NewApp 的环境变量回退、默认周期、默认钩子及小型委托辅助函数。
func TestNewAppDefaultsAndInjectedDependencies(t *testing.T) {
	t.Setenv("GIWIFI_UCI_PATH", "/tmp/giwifi-test-uci")
	t.Setenv("GIWIFI_LOG_PATH", "/tmp/giwifi-test.log")
	var out bytes.Buffer
	netStub := &fakeNet{mac: "aa:bb:cc:dd:ee:ff", ready: true, readyReason: "ok"}
	app := NewApp(Options{Out: &out, Net: netStub, Client: &failAuthClient{}})
	if app.UCIPath != "/tmp/giwifi-test-uci" {
		t.Fatalf("UCIPath = %q，应读取 GIWIFI_UCI_PATH", app.UCIPath)
	}
	if app.Logger == nil || app.Logger.Path != "/tmp/giwifi-test.log" {
		t.Fatalf("Logger 未读取 GIWIFI_LOG_PATH: %#v", app.Logger)
	}
	if app.Out != &out {
		t.Fatal("注入的 Out 未被保留")
	}
	if app.Net != netStub {
		t.Fatal("注入的 Net 未被保留")
	}
	if app.Now == nil || app.Sleep == nil || app.RandIntn == nil || app.Exec == nil ||
		app.IsDaemonRunning == nil || app.StopService == nil || app.PolicyApply == nil {
		t.Fatal("NewApp 应填充全部默认依赖钩子")
	}
	if app.WatchdogInterval != time.Second || app.PolicyInterval != 30*time.Second ||
		app.RestartCheckPeriod != 30*time.Second || app.ReloginCheckPeriod != 20*time.Second {
		t.Fatalf("默认周期错误: watchdog=%v policy=%v restart=%v relogin=%v",
			app.WatchdogInterval, app.PolicyInterval, app.RestartCheckPeriod, app.ReloginCheckPeriod)
	}
	customLogger := logfile.New("custom-injected.log")
	appWithLogger := NewApp(Options{Logger: customLogger})
	if appWithLogger.Logger != customLogger {
		t.Fatal("NewApp 应保留 Options.Logger 注入的实例")
	}
	if got := accountLabel(config.Account{Username: "13800001111", Interface: "eth0"}); got != "138******** (eth0)" {
		t.Fatalf("accountLabel 应脱敏账号，得到 %q", got)
	}

	ctx := context.Background()
	if got := app.accountMAC(config.Account{Interface: "mwan2"}); got != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("accountMAC = %q，期望注入的 MAC", got)
	}
	ready, why := app.ifaceReady(ctx, "mwan2", "http://portal.test")
	if !ready || why != "ok" {
		t.Fatalf("ifaceReady = (%v, %q)，期望 (true, ok)", ready, why)
	}
	app.ensureDefaultRoute(ctx, "mwan2")
	app.ensureDefaultRoute(ctx, "")
	netStub.mu.Lock()
	ensureCalls := netStub.ensureCalls
	netStub.mu.Unlock()
	if ensureCalls != 1 {
		t.Fatalf("ensureDefaultRoute 调用次数 = %d，空接口名不应触发命令", ensureCalls)
	}
}
