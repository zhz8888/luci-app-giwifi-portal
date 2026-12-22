package transport

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newTestServer 起一个 httptest 服务器，handler 收到的请求都会通过 h 断言。
func newTestServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// doRequest 是传输层测试的统一请求封装，构造客户端并发送请求。
func doRequest(t *testing.T, c *Client, req Request) *Response {
	t.Helper()
	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do() 返回错误: %v", err)
	}
	return resp
}

// TestDoBasicGET 验证执行基本GET 相关行为。
func TestDoBasicGET(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("方法 = %q，期望 GET", r.Method)
		}
		if r.URL.Path != "/gportal/web/login" {
			t.Errorf("路径 = %q", r.URL.Path)
		}
		if r.URL.Query().Get("has_reload") != "1" {
			t.Errorf("query 丢失: %q", r.URL.RawQuery)
		}
		w.Header().Set("X-Portal", "giwifi")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>login</html>"))
	})
	c := New(Options{})
	resp := doRequest(t, c, Request{URL: srv.URL + "/gportal/web/login?has_reload=1"})
	if resp.StatusCode != 200 {
		t.Fatalf("状态码 = %d", resp.StatusCode)
	}
	if got := resp.GetHeader("x-portal"); got != "giwifi" {
		t.Fatalf("GetHeader 大小写不敏感失败: %q", got)
	}
	if string(resp.Body) != "<html>login</html>" {
		t.Fatalf("body = %q", resp.Body)
	}
}

// TestDoExplicitHeadersPreserved 验证执行显式请求头保留相关行为。
func TestDoExplicitHeadersPreserved(t *testing.T) {
	const ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/124.0.0.0"
	var gotUA, gotAccept, gotCookie, gotXHR, gotCT string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAccept = r.Header.Get("Accept")
		gotCookie = r.Header.Get("Cookie")
		gotXHR = r.Header.Get("X-Requested-With")
		gotCT = r.Header.Get("Content-Type")
		w.WriteHeader(200)
	})
	c := New(Options{})
	body := []byte("data=abc&iv=2b1df7114d9ea781")
	doRequest(t, c, Request{
		Method: "POST",
		URL:    srv.URL + "/gportal/web/authLogin?round=1",
		Headers: map[string]string{
			"User-Agent":       ua,
			"Accept":           "application/json, text/javascript, */*; q=0.01",
			"Cookie":           "PHPSESSID=abc123",
			"X-Requested-With": "XMLHttpRequest",
			"Content-Type":     "application/x-www-form-urlencoded; charset=UTF-8",
		},
		Body: body,
	})
	if gotUA != ua {
		t.Fatalf("UA 被改写: %q", gotUA)
	}
	if gotAccept == "" || gotCookie != "PHPSESSID=abc123" || gotXHR != "XMLHttpRequest" {
		t.Fatalf("显式头丢失: accept=%q cookie=%q xhr=%q", gotAccept, gotCookie, gotXHR)
	}
	if !strings.HasPrefix(gotCT, "application/x-www-form-urlencoded") {
		t.Fatalf("Content-Type = %q", gotCT)
	}
}

// TestDoNoAutomaticAcceptEncodingOrGzip 验证执行无自动Accept 编码或gzip 相关行为。
func TestDoNoAutomaticAcceptEncodingOrGzip(t *testing.T) {
	// 参考实现不自动加 Accept-Encoding，也不会自动解压 gzip 响应体。
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("Accept-Encoding"); v != "" {
			t.Errorf("出现自动 Accept-Encoding: %q", v)
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(200)
		_, _ = w.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00})
	})
	c := New(Options{})
	resp := doRequest(t, c, Request{URL: srv.URL})
	if got := resp.GetHeader("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q", got)
	}
	if len(resp.Body) != 8 || resp.Body[0] != 0x1f || resp.Body[1] != 0x8b {
		t.Fatalf("响应体被自动解压/改写: %v", resp.Body)
	}
}

// TestDoExplicitAcceptEncodingIsSent 验证执行显式Accept 编码已发送相关行为。
func TestDoExplicitAcceptEncodingIsSent(t *testing.T) {
	var got string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Accept-Encoding")
		w.WriteHeader(200)
	})
	c := New(Options{})
	doRequest(t, c, Request{URL: srv.URL, Headers: map[string]string{"Accept-Encoding": "identity"}})
	if got != "identity" {
		t.Fatalf("显式 Accept-Encoding = %q", got)
	}
}

// TestDoNoCookieJar 验证执行无Cookie 罐相关行为。
func TestDoNoCookieJar(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			w.Header().Set("Set-Cookie", "PHPSESSID=deadbeef; Path=/")
			w.WriteHeader(200)
			return
		}
		if got := r.Header.Get("Cookie"); got != "" {
			t.Errorf("第二次请求带了自动 cookie: %q", got)
		}
		w.WriteHeader(200)
	})
	c := New(Options{})
	doRequest(t, c, Request{URL: srv.URL + "/set"})
	doRequest(t, c, Request{URL: srv.URL + "/next"})
}

// TestDoDoesNotFollowRedirects 验证执行不会跟随重定向相关行为。
func TestDoDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var hits int
			srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/next" {
					hits++
					w.WriteHeader(200)
					return
				}
				w.Header().Set("Location", "/next")
				w.WriteHeader(code)
			})
			c := New(Options{})
			resp := doRequest(t, c, Request{URL: srv.URL + "/start"})
			if resp.StatusCode != code {
				t.Fatalf("状态码 = %d，期望 %d", resp.StatusCode, code)
			}
			if hits != 0 {
				t.Fatalf("发生了重定向跟随: %d 次", hits)
			}
		})
	}
}

// TestDoIgnoresEnvironmentProxy 验证执行忽略环境代理相关行为。
func TestDoIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("direct"))
	})
	c := New(Options{})
	resp := doRequest(t, c, Request{URL: srv.URL})
	if string(resp.Body) != "direct" {
		t.Fatalf("未直连: %q", resp.Body)
	}
}

// TestDoHTTP11Only 验证执行仅 HTTP/1.1相关行为。
func TestDoHTTP11Only(t *testing.T) {
	var proto string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto = r.Proto
		if r.ProtoMajor != 1 {
			t.Errorf("ProtoMajor = %d，期望 1", r.ProtoMajor)
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	c := New(Options{RootCAs: certPoolFor(t, srv)})
	resp := doRequest(t, c, Request{URL: srv.URL})
	if resp.StatusCode != 200 {
		t.Fatalf("状态码 = %d", resp.StatusCode)
	}
	if !strings.HasPrefix(proto, "HTTP/1.1") {
		t.Fatalf("协商到 %q，期望 HTTP/1.1", proto)
	}
}

// certPoolFor 把 httptest 自签服务器证书加入独立根证书池（保持标准校验）。
func certPoolFor(t *testing.T, srv *httptest.Server) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if srv.Certificate() == nil {
		t.Fatal("测试服务器没有证书")
	}
	pool.AddCert(srv.Certificate())
	return pool
}

// TestDoTLSValidAndInvalid 验证执行TLS 有效与非法相关行为。
func TestDoTLSValidAndInvalid(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("secure"))
	}))
	defer srv.Close()

	// 正例：注入测试 CA，标准校验通过。
	ok := New(Options{RootCAs: certPoolFor(t, srv)})
	resp := doRequest(t, ok, Request{URL: srv.URL})
	if string(resp.Body) != "secure" {
		t.Fatalf("body = %q", resp.Body)
	}

	// 负例：默认系统根证书不认识自签证书，必须是 tls 类错误而不是放行。
	bad := New(Options{})
	_, err := bad.Do(context.Background(), Request{URL: srv.URL})
	if err == nil {
		t.Fatal("自签证书未被拒绝")
	}
	if got := KindOf(err); got != KindTLS {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", got, KindTLS, err)
	}
}

// TestDoTLSHostnameMismatch 验证执行TLS 主机名不匹配相关行为。
func TestDoTLSHostnameMismatch(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()
	pool := certPoolFor(t, srv)
	// 用 127.0.0.1 访问但服务器证书只对 example.com 有效时必然失败；
	// httptest 证书包含 127.0.0.1，因此改用一个不匹配的主机名。
	u := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	c := New(Options{RootCAs: pool})
	_, err := c.Do(context.Background(), Request{URL: u})
	if err == nil {
		t.Fatal("主机名不匹配未被拒绝")
	}
	if got := KindOf(err); got != KindTLS {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", got, KindTLS, err)
	}
}

// TestDoTimeout 验证执行超时相关行为。
func TestDoTimeout(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(200)
	})
	c := New(Options{})
	start := time.Now()
	_, err := c.Do(context.Background(), Request{URL: srv.URL, Timeout: 50 * time.Millisecond})
	if err == nil {
		t.Fatal("期望超时错误")
	}
	if got := KindOf(err); got != KindTimeout {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", got, KindTimeout, err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时未生效，耗时 %v", elapsed)
	}
}

// TestDoContextCanceled 验证执行上下文取消相关行为。
func TestDoContextCanceled(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	})
	c := New(Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Do(ctx, Request{URL: srv.URL})
	if err == nil {
		t.Fatal("期望取消错误")
	}
	if got := KindOf(err); got != KindCanceled {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", got, KindCanceled, err)
	}
}

// TestDoBodyTooLarge 验证执行响应体过大相关行为。
func TestDoBodyTooLarge(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte(strings.Repeat("A", 64)))
	})
	c := New(Options{MaxBodyBytes: 16})
	_, err := c.Do(context.Background(), Request{URL: srv.URL})
	if err == nil {
		t.Fatal("期望 body_too_large")
	}
	if got := KindOf(err); got != KindBodyTooLarge {
		t.Fatalf("错误类别 = %q（err=%v）", got, err)
	}
	// 恰好等于上限应当成功。
	c2 := New(Options{MaxBodyBytes: 64})
	resp, err := c2.Do(context.Background(), Request{URL: srv.URL})
	if err != nil {
		t.Fatalf("等于上限应成功: %v", err)
	}
	if len(resp.Body) != 64 {
		t.Fatalf("body 长度 = %d", len(resp.Body))
	}
}

// TestDoNon2xxIsNotTransportError 验证执行非2xx已不TransportError相关行为。
func TestDoNon2xxIsNotTransportError(t *testing.T) {
	for _, code := range []int{400, 403, 404, 500, 502} {
		srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("err"))
		})
		c := New(Options{})
		resp, err := c.Do(context.Background(), Request{URL: srv.URL})
		if err != nil {
			t.Fatalf("HTTP %d 不应是传输错误: %v", code, err)
		}
		if resp.StatusCode != code {
			t.Fatalf("状态码 = %d，期望 %d", resp.StatusCode, code)
		}
		if string(resp.Body) != "err" {
			t.Fatalf("body = %q", resp.Body)
		}
	}
}

// TestDoInvalidURL 验证执行非法 URL相关行为。
func TestDoInvalidURL(t *testing.T) {
	c := New(Options{})
	for _, u := range []string{"", "://bad", "ftp://example.com/x", "http://", "not-a-url"} {
		_, err := c.Do(context.Background(), Request{URL: u})
		if err == nil {
			t.Fatalf("URL %q 应报错", u)
		}
		if got := KindOf(err); got != KindInvalidURL {
			t.Fatalf("URL %q 错误类别 = %q（err=%v）", u, got, err)
		}
	}
}

// TestDoConnectionRefusedIsNetworkError 验证执行ConnectionRefused已NetworkError相关行为。
func TestDoConnectionRefusedIsNetworkError(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {})
	addr := srv.URL
	srv.Close() // 关闭后端口不再监听，连接会被拒绝
	c := New(Options{})
	_, err := c.Do(context.Background(), Request{URL: addr, Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("期望连接失败")
	}
	if got := KindOf(err); got != KindNetwork {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", got, KindNetwork, err)
	}
}

// TestDoDefaultTimeoutAndBodyLimit 验证执行默认超时与请求体限制相关行为。
func TestDoDefaultTimeoutAndBodyLimit(t *testing.T) {
	c := New(Options{})
	if c.timeout != DefaultTimeout {
		t.Fatalf("默认超时 = %v", c.timeout)
	}
	if c.maxBodyBytes != DefaultMaxBodyBytes {
		t.Fatalf("默认 body 上限 = %d", c.maxBodyBytes)
	}
	if DefaultTimeout != 10*time.Second {
		t.Fatalf("默认超时必须是 10s（行为契约）")
	}
	if DefaultMaxBodyBytes != 4<<20 {
		t.Fatalf("默认 body 上限必须是 4MiB")
	}
}

// TestDoInterfaceIgnoredOnNonLinux 验证执行接口IgnoredOn非Linux相关行为。
func TestDoInterfaceIgnoredOnNonLinux(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux 会真实绑定接口，忽略接口的语义仅适用于非 Linux")
	}
	// 非 Linux 上 Interface 非空不得报错，也不得尝试绑定：现有 Python 端到端
	// 测试在 Windows 上用 interface=lo 访问 mock Portal。
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	c := New(Options{})
	if _, err := c.Do(context.Background(), Request{URL: srv.URL, Interface: "lo"}); err != nil {
		t.Fatalf("Interface=lo 不应报错: %v", err)
	}
	if err := c.ProbeTCP(context.Background(), srv.Listener.Addr().String(), "lo", 2*time.Second); err != nil {
		t.Fatalf("ProbeTCP 忽略接口时不应报错: %v", err)
	}
}

// TestProbeTCPSuccessAndFailure 验证TCP 探活成功与失败相关行为。
func TestProbeTCPSuccessAndFailure(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {})
	c := New(Options{})
	if err := c.ProbeTCP(context.Background(), srv.Listener.Addr().String(), "", 2*time.Second); err != nil {
		t.Fatalf("ProbeTCP 成功路径报错: %v", err)
	}
	srv.Close()
	err := c.ProbeTCP(context.Background(), srv.Listener.Addr().String(), "", 2*time.Second)
	if err == nil {
		t.Fatal("期望探测失败")
	}
	if got := KindOf(err); got != KindNetwork {
		t.Fatalf("错误类别 = %q（err=%v）", got, err)
	}
	if err := c.ProbeTCP(context.Background(), "bad-address", "", time.Second); KindOf(err) != KindInvalidURL {
		t.Fatalf("非法地址类别 = %q", KindOf(err))
	}
}

// TestProbeTCPTimeout 验证TCP 探活超时相关行为。
func TestProbeTCPTimeout(t *testing.T) {
	// 注入始终等到 ctx 结束的拨号桩，不依赖外网路由或防火墙行为。
	const timeout = 30 * time.Millisecond
	dialCalled := false
	c := New(Options{DialContext: func(dctx context.Context, network, address string) (net.Conn, error) {
		dialCalled = true
		<-dctx.Done()
		return nil, dctx.Err()
	}})
	start := time.Now()
	err := c.ProbeTCP(context.Background(), "192.0.2.1:80", "", timeout)
	if err == nil {
		t.Fatal("阻塞拨号应按超时返回错误")
	}
	if !dialCalled {
		t.Fatal("ProbeTCP 未调用注入的拨号函数")
	}
	if kind := KindOf(err); kind != KindTimeout {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", kind, KindTimeout, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("超时应保留 context.DeadlineExceeded 错误链: %v", err)
	}
	if elapsed := time.Since(start); elapsed < timeout/2 || elapsed > 2*time.Second {
		t.Fatalf("探测应在约 %v 超时，实际耗时 %v", timeout, elapsed)
	}
}

// TestDoCustomDialHook 验证执行自定义拨号钩子相关行为。
func TestDoCustomDialHook(t *testing.T) {
	// 注入拨号桩：验证 Interface 场景下仍可使用自定义拨号（测试可注入）。
	var used int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	c := New(Options{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		used++
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}})
	doRequest(t, c, Request{URL: srv.URL, Interface: "eth9"})
	if used == 0 {
		t.Fatal("自定义拨号未被调用")
	}
}

// TestDoClosesResponseBody 验证执行关闭响应体相关行为。
func TestDoClosesResponseBody(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "ok")
	})
	// 连续多次请求且每次新建 Transport，不应出现连接泄漏或挂起。
	c := New(Options{})
	for i := 0; i < 5; i++ {
		resp := doRequest(t, c, Request{URL: srv.URL})
		if string(resp.Body) != "ok" {
			t.Fatalf("第 %d 次 body = %q", i, resp.Body)
		}
	}
}

// TestDoNoImplicitUserAgent 验证执行无隐式 User-Agent相关行为。
func TestDoNoImplicitUserAgent(t *testing.T) {
	// 参考实现（http.client）在未显式给 UA 时不发送 User-Agent；Go 默认会补
	// "Go-http-client/1.1"，这里必须抑制，避免请求头与旧版不一致。
	var gotUA string
	var gotCount int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotCount = len(r.Header.Values("User-Agent"))
		w.WriteHeader(200)
	})
	c := New(Options{})
	doRequest(t, c, Request{URL: srv.URL})
	if gotCount != 0 {
		t.Fatalf("未显式指定 UA 时不应发送 User-Agent，实际 %d 个: %q", gotCount, gotUA)
	}
}

// TestDoRawRequestLine 验证执行原始请求行相关行为。
func TestDoRawRequestLine(t *testing.T) {
	// 用裸 socket 捕获实际字节，确认请求行与头部集合与旧版一致：
	// 不带 Accept-Encoding、不带 Go 默认 UA、不带 Connection: close。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	defer ln.Close()
	captured := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 4096)
		n, _ := conn.Read(buf)
		captured <- string(buf[:n])
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
	}()
	c := New(Options{})
	resp, err := c.Do(context.Background(), Request{URL: "http://" + ln.Addr().String() + "/gportal/web/login"})
	if err != nil {
		t.Fatalf("Do 报错: %v", err)
	}
	if string(resp.Body) != "ok" {
		t.Fatalf("body = %q", resp.Body)
	}
	raw := <-captured
	lines := strings.Split(raw, "\r\n")
	if len(lines) == 0 || lines[0] != "GET /gportal/web/login HTTP/1.1" {
		t.Fatalf("请求行 = %q", lines[0])
	}
	for _, line := range lines[1:] {
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "accept-encoding:"):
			t.Fatalf("出现了自动 Accept-Encoding: %q", line)
		case strings.HasPrefix(lower, "user-agent:"):
			t.Fatalf("出现了隐式 User-Agent: %q", line)
		case strings.HasPrefix(lower, "connection:"):
			t.Fatalf("出现了额外 Connection 头: %q", line)
		}
	}
}

// TestDoPOSTBodyAndContentLength 验证执行POST请求体与ContentLength相关行为。
func TestDoPOSTBodyAndContentLength(t *testing.T) {
	var gotBody string
	var gotLen string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		gotBody = string(data)
		gotLen = r.Header.Get("Content-Length")
		w.WriteHeader(200)
	})
	c := New(Options{})
	body := "data=abc&iv=2b1df7114d9ea781"
	doRequest(t, c, Request{
		Method:  "POST",
		URL:     srv.URL + "/gportal/web/authLogin?round=1",
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		Body:    []byte(body),
	})
	if gotBody != body {
		t.Fatalf("body = %q，期望 %q", gotBody, body)
	}
	if gotLen != fmt.Sprint(len(body)) {
		t.Fatalf("Content-Length = %q", gotLen)
	}
}

// TestDoExplicitHostHeader 验证执行显式 Host 请求头相关行为。
func TestDoExplicitHostHeader(t *testing.T) {
	var gotHost string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		w.WriteHeader(200)
	})
	c := New(Options{})
	doRequest(t, c, Request{URL: srv.URL, Headers: map[string]string{"Host": "portal.giwifi.example"}})
	if gotHost != "portal.giwifi.example" {
		t.Fatalf("Host = %q", gotHost)
	}
}

// TestDoReadsChunkedBody 验证执行读取分块响应体相关行为。
func TestDoReadsChunkedBody(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		bw := bufio.NewWriter(w)
		for i := 0; i < 3; i++ {
			_, _ = bw.WriteString("chunk")
			_ = bw.Flush()
		}
	})
	c := New(Options{})
	resp := doRequest(t, c, Request{URL: srv.URL})
	if string(resp.Body) != "chunkchunkchunk" {
		t.Fatalf("chunked body = %q", resp.Body)
	}
}

// TestDoBindFailureIsNotFallenBack 验证执行绑定失败已不FallenBack相关行为。
func TestDoBindFailureIsNotFallenBack(t *testing.T) {
	var reached bool
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(200)
	})
	c := New(Options{Control: func(network, address string, rc syscall.RawConn) error {
		return &BindError{Interface: "mwan2", Err: syscall.ENODEV}
	}})
	_, err := c.Do(context.Background(), Request{URL: srv.URL, Interface: "mwan2", Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("绑定失败必须返回错误")
	}
	if got := KindOf(err); got != KindBind {
		t.Fatalf("错误类别 = %q，期望 %q（err=%v）", got, KindBind, err)
	}
	var be *BindError
	if !errors.As(err, &be) || be.Interface != "mwan2" {
		t.Fatalf("错误链丢失 BindError: %v", err)
	}
	if !errors.Is(err, syscall.ENODEV) {
		t.Fatalf("错误链丢失底层 errno: %v", err)
	}
	if reached {
		t.Fatal("绑定失败后仍然发出了请求（发生默认路由回退）")
	}
}

// TestProbeTCPBindFailure 验证TCP 探活绑定失败相关行为。
func TestProbeTCPBindFailure(t *testing.T) {
	c := New(Options{Control: func(network, address string, rc syscall.RawConn) error {
		return &BindError{Interface: "mwan2", Err: syscall.ENODEV}
	}})
	err := c.ProbeTCP(context.Background(), "127.0.0.1:1", "mwan2", time.Second)
	if err == nil {
		t.Fatal("绑定失败必须返回错误")
	}
	if got := KindOf(err); got != KindBind {
		t.Fatalf("错误类别 = %q，期望 %q", got, KindBind)
	}
}

// TestKindOfNonTransportError 验证KindOf非TransportError相关行为。
func TestKindOfNonTransportError(t *testing.T) {
	if got := KindOf(errors.New("plain")); got != "" {
		t.Fatalf("普通错误类别 = %q，期望空串", got)
	}
	if got := KindOf(nil); got != "" {
		t.Fatalf("nil 类别 = %q", got)
	}
}

// TestIsLocalBindError 校验只有本地地址绑定类 errno 会被归入 KindBind。
func TestIsLocalBindError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("dial: %w", syscall.EADDRNOTAVAIL), true},
		{fmt.Errorf("dial: %w", syscall.EADDRINUSE), true},
		{fmt.Errorf("dial: %w", syscall.EINVAL), true},
		{fmt.Errorf("dial: %w", syscall.ECONNREFUSED), false},
		{fmt.Errorf("dial: %w", syscall.ETIMEDOUT), false},
		{errors.New("plain"), false},
	}
	for _, tc := range cases {
		if got := isLocalBindError(tc.err); got != tc.want {
			t.Errorf("isLocalBindError(%v) = %v，期望 %v", tc.err, got, tc.want)
		}
	}
}

// TestDoSourceIPv4BindFailureIsKindBind 校验 LocalAddr 源 IPv4 绑定失败返回 *BindError/KindBind。
func TestDoSourceIPv4BindFailureIsKindBind(t *testing.T) {
	c := New(Options{
		InterfaceIPv4: func(string) string { return "192.0.2.123" },
		// 注入无操作 Control，避免真实 SO_BINDTODEVICE 需要 root；只验证 LocalAddr 绑定路径。
		Control: func(string, string, syscall.RawConn) error { return nil },
		Timeout: time.Second,
	})
	_, err := c.Do(context.Background(), Request{URL: "http://127.0.0.1:1/", Interface: "mwan2", Timeout: time.Second})
	if err == nil {
		t.Skip("当前平台允许绑定 192.0.2.123，无法在无特权环境复现源地址绑定失败")
	}
	if got := KindOf(err); got != KindBind {
		t.Fatalf("源 IPv4 绑定失败类别 = %q，期望 %q（err=%v）", got, KindBind, err)
	}
	var be *BindError
	if !errors.As(err, &be) || be.Interface != "mwan2" {
		t.Fatalf("应保留 *BindError 及接口名: %v", err)
	}
}

// newIPv6LoopbackServer 在 [::1] 启动测试 HTTP 服务；环境无 IPv6 环回时跳过用例。
func newIPv6LoopbackServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("当前环境无法监听 IPv6 环回: %v", err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// ipv6OnlyTestClient 构造接口有 IPv4 源地址但目标解析为 IPv6 的客户端；Control 为空操作避免 root 依赖。
func ipv6OnlyTestClient(lookup func(context.Context, string) ([]net.IPAddr, error)) *Client {
	return New(Options{
		InterfaceIPv4: func(string) string { return "127.0.0.1" },
		Control:       func(string, string, syscall.RawConn) error { return nil },
		LookupIPAddr:  lookup,
		Timeout:       3 * time.Second,
	})
}

// TestDoIPv6LiteralWithIPv4Interface 校验接口有 IPv4 时 IPv6 字面量 URL 仍可经 IPv6 拨号。
func TestDoIPv6LiteralWithIPv4Interface(t *testing.T) {
	var reached bool
	srv := newIPv6LoopbackServer(t, func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = io.WriteString(w, "v6-ok")
	})
	c := ipv6OnlyTestClient(func(context.Context, string) ([]net.IPAddr, error) {
		t.Error("IPv6 字面量不应触发域名解析回调")
		return nil, errors.New("unexpected lookup")
	})
	resp := doRequest(t, c, Request{URL: srv.URL, Interface: "mwan2"})
	if !reached || string(resp.Body) != "v6-ok" {
		t.Fatalf("IPv6 字面量请求失败: reached=%v body=%q", reached, resp.Body)
	}
}

// TestDoAAAAOnlyHostnameFallsBackToIPv6 校验仅有 AAAA 记录的域名不被强制 tcp4 拦截。
func TestDoAAAAOnlyHostnameFallsBackToIPv6(t *testing.T) {
	var reached bool
	srv := newIPv6LoopbackServer(t, func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = io.WriteString(w, "aaaa-ok")
	})
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("解析 IPv6 测试地址失败: %v", err)
	}
	const host = "portal.ipv6-only.test"
	target := "http://" + net.JoinHostPort(host, parsed.Port()) + "/"
	var lookedUp string
	c := ipv6OnlyTestClient(func(_ context.Context, name string) ([]net.IPAddr, error) {
		lookedUp = name
		return []net.IPAddr{{IP: net.IPv6loopback}}, nil
	})
	resp := doRequest(t, c, Request{URL: target, Interface: "mwan2"})
	if !reached || string(resp.Body) != "aaaa-ok" {
		t.Fatalf("仅 AAAA 域名请求失败: reached=%v body=%q", reached, resp.Body)
	}
	if lookedUp != host {
		t.Fatalf("解析主机名 = %q，期望 %q", lookedUp, host)
	}
}

// TestDoDualStackHostnameKeepsIPv4Binding 校验存在 A 记录时仍走带 IPv4 源地址的 tcp4 路径。
func TestDoDualStackHostnameKeepsIPv4Binding(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("无法监听 IPv4 环回: %v", err)
	}
	var reached bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = io.WriteString(w, "a-ok")
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Skip("IPv4 监听地址类型异常")
	}
	var lookedUp string
	c := ipv6OnlyTestClient(func(_ context.Context, name string) ([]net.IPAddr, error) {
		lookedUp = name
		return []net.IPAddr{{IP: net.IPv4(127, 0, 0, 1)}, {IP: net.IPv6loopback}}, nil
	})
	target := "http://" + net.JoinHostPort("localhost", strconv.Itoa(addr.Port)) + "/"
	resp := doRequest(t, c, Request{URL: target, Interface: "mwan2"})
	if !reached || string(resp.Body) != "a-ok" {
		t.Fatalf("双栈主机名应继续通过 IPv4 成功: reached=%v body=%q", reached, resp.Body)
	}
	if lookedUp != "localhost" {
		t.Fatalf("解析主机名 = %q，期望 localhost", lookedUp)
	}
}
