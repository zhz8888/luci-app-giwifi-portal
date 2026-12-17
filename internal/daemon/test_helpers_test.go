package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhz8888/luci-app-giwifi-portal/internal/transport"
)

// safeBuffer 是并发安全的测试输出缓冲。
type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

// Write 向安全缓冲追加字节并返回写入长度。
func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// String 返回安全缓冲当前内容的副本。
func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Reset 清空安全缓冲内容。
func (s *safeBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b = strings.Builder{}
}

// loginPageFixture 是测试用的最小登录页 HTML 夹具。
const loginPageFixture = `<html><body>` +
	`<form id="frmLogin" role="form">` +
	`<input type="hidden" name="nasName" value="LITBAS1"/>` +
	`<input type="hidden" name="nasIp" value=""/>` +
	`<input type="hidden" name="userIp" value="10.50.240.101"/>` +
	`<input type="hidden" name="userMac" value=""/>` +
	`<input type="hidden" name="ssid" value=""/>` +
	`<input type="hidden" name="apMac" value=""/>` +
	`<input type="hidden" name="pid" value="23"/>` +
	`<input type="hidden" name="vlan" value=""/>` +
	`<input type="hidden" name="sign" value="a/b+c="/>` +
	`<input type="hidden" name="iv" id="iv" value="0123456789abcdef"/>` +
	`<input type="hidden" name="redirectUrl" id="redirectUrl" value="http://1.2.3.4"/>` +
	`<input type="hidden" name="portalTemplateId" value="23"/>` +
	`<input type="hidden" name="account_type" value=""/>` +
	`<input name="name" type="text" value=""/>` +
	`<input type="password" name="password" value=""/>` +
	`<input id="remember" name="remember" type="checkbox" value="0">` +
	`</form><script>function login(){var msg=cryptoEncode($("#frmLogin").serialize());}</script>` +
	`</body></html>`

// mockPortal 是测试用的本地 mock Portal 服务器端。
type mockPortal struct {
	mu                                                      sync.Mutex
	srv                                                     *httptest.Server
	mode                                                    string
	online                                                  bool
	logoutMode                                              string
	rejectUA                                                string
	getCount, authCount, rebindCount, qasCount, logoutCount int
	gotPostBody, gotQASBody, gotLogoutBody                  string
	getUAs, postUAs, gotCookies, rounds                     []string
	lastUA, lastGetUA                                       string
}

// newMockPortal 创建并启动本地 mock Portal，释放时注册清理。
func newMockPortal(t *testing.T) *mockPortal {
	t.Helper()
	p := &mockPortal{mode: "ok", online: false, logoutMode: "ok"}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.handle(w, r) }))
	t.Cleanup(p.srv.Close)
	return p
}

// writeJSON 向 mock 响应写入 JSON 内容并设置响应头。
func (p *mockPortal) writeJSON(w http.ResponseWriter, v any) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(200)
	_, _ = w.Write(b)
}

// handle 根据请求路径分派 mock Portal 的登录页、认证与查询响应。
func (p *mockPortal) handle(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := r.URL.Path
	ua := r.Header.Get("User-Agent")
	switch {
	case path == "/gportal/web/login":
		p.getCount++
		p.lastGetUA = ua
		p.getUAs = append(p.getUAs, ua)
		if p.rejectUA != "" && ua != p.rejectUA {
			w.WriteHeader(403)
			_, _ = w.Write([]byte("forbidden"))
			return
		}
		w.Header().Set("Set-Cookie", "PHPSESSID=testsid; path=/")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(loginPageFixture))
	case strings.HasPrefix(path, "/gportal/web/authLogin"):
		p.authCount++
		body, _ := io.ReadAll(r.Body)
		p.gotPostBody = string(body)
		p.lastUA = ua
		p.postUAs = append(p.postUAs, ua)
		p.gotCookies = append(p.gotCookies, r.Header.Get("Cookie"))
		p.rounds = append(p.rounds, r.URL.Query().Get("round"))
		p.answerAuth(w)
	case strings.HasPrefix(path, "/gportal/web/queryAuthState"):
		p.qasCount++
		body, _ := io.ReadAll(r.Body)
		p.gotQASBody = string(body)
		p.lastUA = ua
		if p.mode == "qas_invalid" {
			w.WriteHeader(200)
			_, _ = w.Write([]byte("not json"))
			return
		}
		status := 0
		if p.online {
			status = 1
		}
		if p.online {
			p.writeJSON(w, map[string]any{"status": 1, "info": "", "data": map[string]any{"resultCode": 0, "data": map[string]any{"authState": 2, "onlineTime": 1234}}})
		} else {
			p.writeJSON(w, map[string]any{"status": status, "info": "", "data": map[string]any{"resultCode": 0}})
		}
	case strings.HasPrefix(path, "/gportal/web/reBindMac"):
		p.rebindCount++
		body, _ := io.ReadAll(r.Body)
		p.gotPostBody = string(body)
		if p.mode == "rebind_fail" {
			p.writeJSON(w, map[string]any{"status": 0, "data": 0, "info": "换绑拒绝"})
			return
		}
		p.writeJSON(w, map[string]any{"status": 1, "data": 1, "info": "已绑定成功,请重新点击认证"})
	case strings.HasPrefix(path, "/gportal/web/authLogout"):
		p.logoutCount++
		body, _ := io.ReadAll(r.Body)
		p.gotLogoutBody = string(body)
		if p.logoutMode == "invalid" {
			w.WriteHeader(200)
			_, _ = w.Write([]byte("not json"))
			return
		}
		if p.logoutMode == "fail" {
			p.writeJSON(w, map[string]any{"status": 0, "info": "注销被拒"})
			return
		}
		p.writeJSON(w, map[string]any{"status": 1, "info": "已下线"})
	default:
		p.writeJSON(w, map[string]any{"status": 0, "info": "not found"})
	}
}

// answerAuth 生成并写出认证响应 JSON，模拟 Portal 登录结果。
func (p *mockPortal) answerAuth(w http.ResponseWriter) {
	switch p.mode {
	case "fail":
		p.writeJSON(w, map[string]any{"status": 0, "info": "登录失败测试"})
	case "auth_invalid":
		w.WriteHeader(200)
		_, _ = w.Write([]byte("not json"))
	case "frequent_once":
		if p.authCount == 1 {
			p.writeJSON(w, map[string]any{"status": 0, "info": "操作过于频繁，请5秒后再试"})
			return
		}
		p.writeJSON(w, map[string]any{"status": 1, "info": "登录成功"})
	case "rebind", "rebind_fail", "rebind_reauth_fail", "no_bindmac":
		if p.authCount == 1 {
			data := map[string]any{"resultCode": 2, "reasoncode": 43}
			if p.mode != "no_bindmac" {
				data["bindmac"] = "aa:bb:cc:dd:ee:ff"
			}
			p.writeJSON(w, map[string]any{"status": 0, "data": data, "info": "该账号已绑定过其他同类型设备，是否重新绑定至当前设备？"})
			return
		}
		if p.mode == "rebind_reauth_fail" {
			p.writeJSON(w, map[string]any{"status": 0, "info": "重认证失败测试"})
			return
		}
		p.writeJSON(w, map[string]any{"status": 1, "info": "登录成功"})
	case "no_rebind":
		p.writeJSON(w, map[string]any{"status": 0, "data": map[string]any{"resultCode": 2, "reasoncode": 41}, "info": "需要先绑定手机号"})
	case "reason55":
		p.writeJSON(w, map[string]any{"status": 0, "data": map[string]any{"resultCode": 2, "reasoncode": 55}, "info": "热点/共享行为风控，请等待15分钟"})
	case "ban":
		p.writeJSON(w, map[string]any{"status": 0, "data": map[string]any{"resultCode": 2}, "info": "账号封禁，请勿换绑"})
	default:
		p.writeJSON(w, map[string]any{"status": 1, "info": "登录成功"})
	}
}

// testAccount 描述测试账号的输入配置。
type testAccount struct {
	name, iface, username, password, deviceType, deviceUA, autoRebind string
}

// uciQuote 把配置值转义为 UCI 单引号文本。
func uciQuote(v string) string {
	return strings.ReplaceAll(v, "'", "'\\''")
}

// writeTestUCI 为测试写入临时 UCI 配置文件并返回路径信息。
func writeTestUCI(t *testing.T, baseURL string, accounts []testAccount) (string, string) {
	t.Helper()
	dir := t.TempDir()
	uciPath := filepath.Join(dir, "giwifi-portal")
	lines := []string{"config giwifi 'main'", "\toption enabled '1'", "\toption base_url '" + uciQuote(baseURL) + "'", "\toption interval '10'", "\toption iface_restart_enabled '0'", "\toption iface_restart_time '04:00'", "\toption relogin_enabled '0'", "\toption relogin_time '04:30'", "\toption relogin_jitter '8'", "\toption ua3f_sync_ua ''", ""}
	for _, a := range accounts {
		if a.name != "" {
			lines = append(lines, "config account '"+uciQuote(a.name)+"'")
		} else {
			lines = append(lines, "config account")
		}
		dt := a.devicetype_fix()
		ar := a.autoRebind
		if ar == "" {
			ar = "0"
		}
		lines = append(lines,
			"\toption enabled '1'",
			"\toption interface '"+uciQuote(a.iface)+"'",
			"\toption username '"+uciQuote(a.username)+"'",
			"\toption password '"+uciQuote(a.password)+"'",
			"\toption device_type '"+dt+"'",
			"\toption device_ua '"+uciQuote(a.deviceUA_fix())+"'",
			"\toption auto_rebind '"+ar+"'",
			"",
		)
	}
	lines = append(lines, "config status 'status'", "config log 'log'", "")
	if err := os.WriteFile(uciPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("写入 UCI 失败: %v", err)
	}
	logPath := filepath.Join(dir, "giwifi-portal.log")
	return uciPath, logPath
}

// defaultTestAccounts 返回测试默认账号列表。
func defaultTestAccounts() []testAccount {
	return []testAccount{{name: "t1", iface: "", username: "13800001111", password: "secret-pass", deviceType: "windows"}}
}

// newTestApp 构造注入 mock 依赖、可快速退避的测试应用对象。
func newTestApp(t *testing.T, p *mockPortal, accounts []testAccount, tweak func(*Options)) (*App, *safeBuffer) {
	t.Helper()
	baseURL := "http://127.0.0.1:80"
	if p != nil {
		baseURL = p.srv.URL
	}
	uciPath, logPath := writeTestUCI(t, baseURL, accounts)
	buf := &safeBuffer{}
	opts := Options{
		UCIPath:         uciPath,
		LogPath:         logPath,
		Out:             buf,
		Sleep:           func(ctx context.Context, d time.Duration) error { return nil },
		RandIntn:        func(n int) int { return 0 },
		IsDaemonRunning: func() bool { return false },
		StopService:     func(ctx context.Context) {},
		PolicyApply:     func(ctx context.Context) {},
	}
	if tweak != nil {
		tweak(&opts)
	}
	if opts.Client == nil {
		opts.Client = newTestHTTPClient()
	}
	app := NewApp(opts)
	return app, buf
}

// newTestHTTPClient 构造忽略出接口绑定的测试 HTTP 客户端。
// 跨平台守护测试只验证协议与调度，不依赖真实网卡或 Linux SO_BINDTODEVICE 权限；
// 接口绑定、源地址选择与绑定失败路径由 transport 包使用可控 Dialer/Control 单独测试。
func newTestHTTPClient() HTTPClient {
	dialer := &net.Dialer{Timeout: transport.DefaultTimeout, KeepAlive: -1}
	return transport.New(transport.Options{DialContext: dialer.DialContext})
}

// 为避免工具层对某些字段名的替换，账号字段通过简单访问器读取。
func (a testAccount) devicetype_fix() string {
	if a.deviceType == "" {
		return "windows"
	}
	return a.deviceType
}

// deviceUA_fix 返回该测试账号的终端 UA 预设或自定义值。
func (a testAccount) deviceUA_fix() string { return a.deviceUA }

// 供 sync-ua3f 测试使用的命令执行模拟。
type fakeExec struct {
	mu      sync.Mutex
	cmds    [][]string
	respond func(name string, args []string) ([]byte, error)
}

// run 是子进程执行桩，按测试脚本返回预设命令输出。
func (f *fakeExec) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.cmds = append(f.cmds, append([]string{name}, args...))
	f.mu.Unlock()
	if f.respond != nil {
		return f.respond(name, args)
	}
	return nil, nil
}

// init 初始化测试辅助环境并关闭网络外部依赖。
func init() {
	_ = bufio.Reader{}
	_ = strconv.Itoa
}
