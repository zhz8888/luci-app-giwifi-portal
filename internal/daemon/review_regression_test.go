package daemon

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/transport"
)

// statusOverrideClient 拦截指定 URL 片段并返回预设 HTTP 状态，其余请求交给真实测试客户端。
type statusOverrideClient struct {
	inner    HTTPClient
	fragment string
	status   int
	body     string
	hits     int
}

// Do 实现 HTTPClient：命中片段时返回固定状态码响应。
func (c *statusOverrideClient) Do(ctx context.Context, req transport.Request) (*transport.Response, error) {
	if strings.Contains(req.URL, c.fragment) {
		c.hits++
		return &transport.Response{StatusCode: c.status, Body: []byte(c.body)}, nil
	}
	return c.inner.Do(ctx, req)
}

// ProbeTCP 透传给内部客户端。
func (c *statusOverrideClient) ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error {
	return c.inner.ProbeTCP(ctx, address, iface, timeout)
}

// logoutSequenceClient 为批量注销返回先异常后业务失败的响应序列。
type logoutSequenceClient struct {
	inner HTTPClient
	calls int
}

// Do 实现 HTTPClient：第一次 authLogout 返回非 JSON，第二次返回业务拒绝。
func (c *logoutSequenceClient) Do(ctx context.Context, req transport.Request) (*transport.Response, error) {
	if strings.Contains(req.URL, "/gportal/web/authLogout") {
		c.calls++
		if c.calls == 1 {
			return &transport.Response{StatusCode: 200, Body: []byte("not-json")}, nil
		}
		return &transport.Response{StatusCode: 200, Body: []byte(`{"status":0,"info":"注销被拒"}`)}, nil
	}
	return c.inner.Do(ctx, req)
}

// ProbeTCP 透传给内部客户端。
func (c *logoutSequenceClient) ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error {
	return c.inner.ProbeTCP(ctx, address, iface, timeout)
}

// TestIsRecoverableLoginErrorClassification 覆盖网络故障与协议/配置失败的恢复分类。
func TestIsRecoverableLoginErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"协议包装", protocolFailure(errors.New("登录请求失败 HTTP 503")), false},
		{"包装内依然可解包", protocolFailure(errors.New("x")), false},
		{"TLS", &transport.Error{Kind: transport.KindTLS, Err: errors.New("bad cert")}, false},
		{"非法URL", &transport.Error{Kind: transport.KindInvalidURL}, false},
		{"响应体过大", &transport.Error{Kind: transport.KindBodyTooLarge}, false},
		{"取消", &transport.Error{Kind: transport.KindCanceled}, false},
		{"context取消", context.Canceled, false},
		{"context超时", context.DeadlineExceeded, false},
		{"网络", &transport.Error{Kind: transport.KindNetwork}, true},
		{"超时", &transport.Error{Kind: transport.KindTimeout}, true},
		// 真实 http.Client 超时的 Err 保留 context.DeadlineExceeded；KindTimeout 仍应可恢复。
		{"包装 deadline 的真实超时", &transport.Error{Kind: transport.KindTimeout, Err: errors.Join(errors.New("request failed"), context.DeadlineExceeded)}, true},
		{"主机不可达", &transport.Error{Kind: transport.KindHostUnreach}, true},
		{"绑定失败", &transport.Error{Kind: transport.KindBind}, true},
		{"普通测试桩网络错误", errors.New("simulated network down"), true},
	}
	for _, tc := range cases {
		if got := isRecoverableLoginError(tc.err); got != tc.want {
			t.Errorf("%s: isRecoverableLoginError = %v，期望 %v", tc.name, got, tc.want)
		}
	}
}

// TestRealRequestTimeoutIsRecoverable 使用真实传输层与慢 HTTP 服务验证超时错误链。
func TestRealRequestTimeoutIsRecoverable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	client := transport.New(transport.Options{Timeout: 30 * time.Millisecond})
	ctx := context.Background()
	_, err := client.Do(ctx, transport.Request{URL: srv.URL, Timeout: 30 * time.Millisecond})
	if err == nil {
		t.Fatal("慢服务请求应超时")
	}
	if transport.KindOf(err) != transport.KindTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("真实超时错误链不符: kind=%q err=%v", transport.KindOf(err), err)
	}
	if !isRecoverableLoginError(err) {
		t.Fatalf("调用方上下文仍有效时，真实请求超时应可恢复: %v", err)
	}
}

// TestForceReloginHTTPErrorDoesNotRecoverInterface 校验 Portal HTTP 5xx 不再被折叠成网络异常并触发 WAN 闪断。
func TestForceReloginHTTPErrorDoesNotRecoverInterface(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	fn := &fakeNet{ready: true, waitReady: true}
	app.Net = fn
	client := &statusOverrideClient{inner: app.Client, fragment: "/gportal/web/authLogin", status: 503, body: "service unavailable"}
	app.Client = client
	acct := firstLoadedAccount(t, app)
	ok, info := app.forceRelogin(context.Background(), app.loadGlobal().BaseURL, acct, nil)
	if ok || info != "login request failed: HTTP 503" {
		t.Fatalf("强制重登应返回业务协议失败文本: ok=%v info=%q", ok, info)
	}
	recovers, waits, _ := fn.stats()
	if recovers != 0 || waits != 0 {
		t.Fatalf("Portal HTTP 503 不应重启 WAN: recovers=%d waits=%d", recovers, waits)
	}
	if client.hits != 1 || p.authCount != 0 {
		t.Fatalf("应只尝试一次认证且不触发业务重试: hits=%d authCount=%d", client.hits, p.authCount)
	}
	if !strings.Contains(out.String(), "Login error: login request failed: HTTP 503") {
		t.Fatalf("输出应保留真实协议失败原因:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Relogin failed: login request failed: HTTP 503") {
		t.Fatalf("重登失败输出应保留原因:\n%s", out.String())
	}
}

// TestCLILoginHTTP403ReportsUAHint 校验 CLI 登录 HTTP 403 时真实原因写入日志/输出并提示 UA。
func TestCLILoginHTTP403ReportsUAHint(t *testing.T) {
	p := newMockPortal(t)
	app, out := newTestApp(t, p, defaultTestAccounts(), nil)
	app.Net = &fakeNet{ready: true}
	app.Client = &statusOverrideClient{inner: app.Client, fragment: "/gportal/web/authLogin", status: 403, body: "forbidden"}
	if rc := app.Execute(context.Background(), []string{"login"}); rc != 1 {
		t.Fatalf("login rc=%d，期望 1；输出:\n%s", rc, out.String())
	}
	text := out.String()
	if !strings.Contains(text, "Login failed: login request failed: HTTP 403") || !strings.Contains(text, "Portal rejected the current User-Agent") {
		t.Fatalf("403 输出缺少真实原因或 UA 提示:\n%s", text)
	}
	lines, err := app.Logger.ReadRecent(0)
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "login request failed: HTTP 403") {
		t.Fatalf("认证日志应记录真实原因而非“异常”: %v err=%v", lines, err)
	}
}

// TestWatchdogStartupDeliversPendingTrigger 校验启动清理不删除已原子发布的合法队列项，而是正常投递。
func TestWatchdogStartupDeliversPendingTrigger(t *testing.T) {
	p := newMockPortal(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("GIWIFI_RELOGIN_TRIGGER_DIR", queueDir)
	if err := os.MkdirAll(queueDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(queueDir, "eth0"), []byte("eth0"), 0o644); err != nil {
		t.Fatalf("seed trigger: %v", err)
	}
	app, _ := newTestApp(t, p, defaultTestAccounts(), nil)
	app.WatchdogInterval = 20 * time.Millisecond
	ch := make(chan struct{}, 1)
	triggers := map[string]chan struct{}{"eth0": ch}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{}, 1)
	go func() { app.runWatchdog(ctx, triggers); done <- struct{}{} }()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatal("启动前已入队的合法重登触发被静默删除，未投递到账号 channel")
	}
	if !waitUntil(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(queueDir, "eth0"))
		return err != nil
	}) {
		t.Fatal("分发后应删除触发文件")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog 未随取消退出")
	}
}

// TestDaemonProcessArgsExactCommand 校验守护判定只接受 basename=giwifi-portal 且显式 run 或无参默认 run 的进程。
func TestDaemonProcessArgsExactCommand(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"/usr/bin/giwifi-portal", "run"}, true},
		{[]string{"giwifi-portal", "run"}, true},
		{[]string{"/tmp/run/giwifi-portal", "run"}, true},
		{[]string{"/usr/bin/giwifi-portal", "login", "run"}, false},
		{[]string{"/tmp/run/giwifi-portal", "login"}, false},
		{[]string{"/usr/bin/giwifi-portal"}, true},
		{[]string{"giwifi-portal"}, true},
		{[]string{"/usr/bin/giwifi-portal", "--version"}, false},
		{[]string{"/bin/sh", "-c", "giwifi-portal", "run"}, false},
		{[]string{"/usr/bin/giwifi-portal-helper", "run"}, false},
		{[]string{"/usr/bin/giwifi-portal", "run"}, true},
	}
	for _, tc := range cases {
		if got := daemonProcessArgs(tc.args); got != tc.want {
			t.Errorf("daemonProcessArgs(%q) = %v，期望 %v", tc.args, got, tc.want)
		}
	}
}

// TestBatchLogoutKeepsExceptionExitCode 校验批量注销先异常(2)后业务失败(1)最终仍返回 2。
func TestBatchLogoutKeepsExceptionExitCode(t *testing.T) {
	p := newMockPortal(t)
	accounts := []testAccount{
		{name: "a1", iface: "eth0", username: "u1", password: "p1"},
		{name: "a2", iface: "eth1", username: "u2", password: "p2"},
	}
	app, out := newTestApp(t, p, accounts, nil)
	client := &logoutSequenceClient{inner: app.Client}
	app.Client = client
	if rc := app.Execute(context.Background(), []string{"logout"}); rc != 2 {
		t.Fatalf("logout rc=%d，期望保留异常码 2；输出:\n%s", rc, out.String())
	}
	if client.calls != 2 {
		t.Fatalf("应尝试注销两个账号，实际 authLogout 调用 %d 次", client.calls)
	}
	if text := out.String(); !strings.Contains(text, "Logout error") || !strings.Contains(text, "Logout failed: 注销被拒") {
		t.Fatalf("应先输出异常再继续注销第二个账号:\n%s", text)
	}
}

// probeSpy 记录 ProbeTCP 目标并让第一目标成功。
type probeSpy struct {
	inner   HTTPClient
	targets []string
}

// Do 透传给真实测试客户端。
func (p *probeSpy) Do(ctx context.Context, req transport.Request) (*transport.Response, error) {
	return p.inner.Do(ctx, req)
}

// ProbeTCP 记录目标；第一目标校验地址格式后成功，其余返回普通网络错误。
func (p *probeSpy) ProbeTCP(ctx context.Context, address, iface string, timeout time.Duration) error {
	p.targets = append(p.targets, address)
	if len(p.targets) == 1 {
		if _, _, err := net.SplitHostPort(address); err != nil {
			return &transport.Error{Kind: transport.KindInvalidURL, Op: "probe", Err: err}
		}
		return nil
	}
	return errors.New("unreachable")
}

// TestProbeConnectivityIPv6LiteralUsesBrackets 校验 IPv6 字面量 Portal 探测目标使用合法 host:port。
func TestProbeConnectivityIPv6LiteralUsesBrackets(t *testing.T) {
	p := newMockPortal(t)
	app, _ := newTestApp(t, p, defaultTestAccounts(), nil)
	spy := &probeSpy{inner: app.Client}
	app.Client = spy
	if !app.probeConnectivity(context.Background(), "https://[2001:db8::1]:8443", "") {
		t.Fatal("第一目标可达时应返回 true")
	}
	if len(spy.targets) != 1 || spy.targets[0] != "[2001:db8::1]:8443" {
		t.Fatalf("Portal 探测目标 = %v，期望 [2001:db8::1]:8443", spy.targets)
	}
}
