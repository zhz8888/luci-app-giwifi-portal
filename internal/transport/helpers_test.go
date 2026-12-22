package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
)

// timeoutNetError 模拟实现 net.Error 且 Timeout 为真的底层网络错误。
type timeoutNetError struct{}

// Error 返回普通超时文案，不包含 TLS 或 x509 关键词。
func (timeoutNetError) Error() string { return "simulated i/o timeout" }

// Timeout 报告该错误为超时。
func (timeoutNetError) Timeout() bool { return true }

// Temporary 报告该错误不是临时性错误；仅用于满足 net.Error 接口。
func (timeoutNetError) Temporary() bool { return false }

// TestErrorTypesFormattingAndUnwrap 验证 transport.Error 与 BindError 的 nil 安全、文案和错误链。
func TestErrorTypesFormattingAndUnwrap(t *testing.T) {
	var nilError *Error
	if got := nilError.Error(); got != "" {
		t.Fatalf("nil Error.Error() = %q，期望空串", got)
	}
	if got := nilError.Unwrap(); got != nil {
		t.Fatalf("nil Error.Unwrap() = %v，期望 nil", got)
	}
	root := errors.New("connection refused")
	cases := []struct {
		name string
		err  *Error
		want string
	}{
		{"无操作与无底层错误", &Error{Kind: KindTimeout}, "transport: timeout"},
		{"带操作与底层错误", &Error{Kind: KindNetwork, Op: "GET", Err: root}, "transport: GET: network: connection refused"},
		{"带操作无底层错误", &Error{Kind: KindTLS, Op: "probe"}, "transport: probe: tls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("Error.Error() = %q，期望 %q", got, tc.want)
			}
		})
	}
	wrapped := &Error{Kind: KindNetwork, Op: "GET", Err: root}
	if !errors.Is(wrapped, root) {
		t.Fatalf("Error 错误链丢失底层错误: %v", wrapped)
	}
	if got := wrapped.Unwrap(); got != root {
		t.Fatalf("Unwrap() = %v，期望原始错误", got)
	}
	if got := KindOf(fmt.Errorf("outer: %w", wrapped)); got != KindNetwork {
		t.Fatalf("KindOf(wrapped) = %q，期望 %q", got, KindNetwork)
	}

	var nilBind *BindError
	if got := nilBind.Error(); got != "" {
		t.Fatalf("nil BindError.Error() = %q，期望空串", got)
	}
	if got := nilBind.Unwrap(); got != nil {
		t.Fatalf("nil BindError.Unwrap() = %v，期望 nil", got)
	}
	bindRoot := errors.New("permission denied")
	bindErr := &BindError{Interface: "mwan2", Err: bindRoot}
	if got, want := bindErr.Error(), "transport: failed to bind interface mwan2: permission denied"; got != want {
		t.Fatalf("BindError.Error() = %q，期望 %q", got, want)
	}
	if !errors.Is(bindErr, bindRoot) || bindErr.Unwrap() != bindRoot {
		t.Fatalf("BindError 错误链丢失底层错误: %v", bindErr)
	}
}

// TestResponseGetHeaderEdgeCases 验证 nil 接收者、空头集合、缺失头与多值合并。
func TestResponseGetHeaderEdgeCases(t *testing.T) {
	var nilResponse *Response
	if got := nilResponse.GetHeader("X-Portal"); got != "" {
		t.Fatalf("nil Response.GetHeader = %q，期望空串", got)
	}
	if got := (&Response{}).GetHeader("X-Portal"); got != "" {
		t.Fatalf("nil Headers.GetHeader = %q，期望空串", got)
	}
	headers := http.Header{}
	headers.Add("Set-Cookie", "a=1")
	headers.Add("Set-Cookie", "b=2")
	resp := &Response{Headers: headers}
	if got := resp.GetHeader("set-cookie"); got != "a=1, b=2" {
		t.Fatalf("多值头合并 = %q，期望 %q", got, "a=1, b=2")
	}
	if got := resp.GetHeader("X-Missing"); got != "" {
		t.Fatalf("缺失头 = %q，期望空串", got)
	}
}

// TestValidIfaceNameBoundaries 验证接口名长度边界、允许字符与危险字符拒绝规则。
func TestValidIfaceNameBoundaries(t *testing.T) {
	valid := []string{"eth0", "wan", "mwan2", "br-lan", "eth0.2", "wlan0@ap", "a_b:c", "A-Z09", strings.Repeat("a", 64)}
	for _, name := range valid {
		if !validIfaceName(name) {
			t.Fatalf("validIfaceName(%q) = false，期望 true", name)
		}
	}
	invalid := []string{"", ".", "..", "-eth0", "eth 0", "a/b", "eth0;id", "eth0$", "中文", "a\tb", "a\nb", strings.Repeat("a", 65)}
	for _, name := range invalid {
		if validIfaceName(name) {
			t.Fatalf("validIfaceName(%q) = true，期望 false", name)
		}
	}
}

// firstIPv4OfInterface 返回测试接口的第一个 IPv4 地址，供标准库实现对照。
func firstIPv4OfInterface(iface net.Interface) string {
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if v4 := ip.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

// TestDefaultInterfaceIPv4FromSystem 验证非法/不存在接口返回空串，并在本机存在合规 IPv4 接口时结果与标准库一致。
func TestDefaultInterfaceIPv4FromSystem(t *testing.T) {
	for _, name := range []string{"", "-bad", "giwifi-no-such-iface"} {
		if got := defaultInterfaceIPv4(name); got != "" {
			t.Fatalf("defaultInterfaceIPv4(%q) = %q，期望空串", name, got)
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("net.Interfaces 失败: %v", err)
	}
	for _, iface := range interfaces {
		if !validIfaceName(iface.Name) {
			continue
		}
		want := firstIPv4OfInterface(iface)
		if want == "" {
			continue
		}
		if got := defaultInterfaceIPv4(iface.Name); got != want {
			t.Fatalf("defaultInterfaceIPv4(%q) = %q，期望 %q", iface.Name, got, want)
		}
		return
	}
	t.Skip("本机没有名称合规且带 IPv4 地址的网络接口")
}

// TestClassifyErrorKinds 验证底层错误到稳定错误类别的映射及原始错误保留。
func TestClassifyErrorKinds(t *testing.T) {
	c := New(Options{})
	if got := c.classify(nil, "do"); got != nil {
		t.Fatalf("classify(nil) = %v，期望 nil", got)
	}
	existing := &Error{Kind: KindTLS, Op: "orig", Err: errors.New("existing")}
	if got := c.classify(existing, "new"); got != existing {
		t.Fatalf("已有 *Error 应原样返回，得到 %p，期望 %p", got, existing)
	}
	bind := &BindError{Interface: "mwan2", Err: errors.New("bind denied")}
	classifiedBind := c.classify(bind, "dial")
	if classifiedBind.Kind != KindBind || !errors.Is(classifiedBind, bind) {
		t.Fatalf("BindError 分类 = %#v，期望 kind=%q 且保留错误链", classifiedBind, KindBind)
	}

	cases := []struct {
		name string
		err  error
		want string
	}{
		{"contextDeadline", context.DeadlineExceeded, KindTimeout},
		{"osDeadline", os.ErrDeadlineExceeded, KindTimeout},
		{"netTimeout", timeoutNetError{}, KindTimeout},
		{"wrappedTimeout", fmt.Errorf("wrapped: %w", timeoutNetError{}), KindTimeout},
		{"contextCanceled", context.Canceled, KindCanceled},
		{"hostUnreach", syscall.EHOSTUNREACH, KindHostUnreach},
		{"netUnreach", syscall.ENETUNREACH, KindHostUnreach},
		{"hostDown", syscall.EHOSTDOWN, KindHostUnreach},
		{"netDown", syscall.ENETDOWN, KindHostUnreach},
		{"tlsPrefix", errors.New("tls: handshake failure"), KindTLS},
		{"x509Prefix", errors.New("x509: unknown authority"), KindTLS},
		{"certificateText", errors.New("certificate verify failed"), KindTLS},
		{"genericNetwork", errors.New("boom"), KindNetwork},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := c.classify(tc.err, "test")
			if got == nil {
				t.Fatal("classify 返回 nil")
			}
			if got.Kind != tc.want || got.Op != "test" {
				t.Fatalf("分类 = (%q, %q)，期望 (%q, test)", got.Kind, got.Op, tc.want)
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("分类后的错误链丢失原始错误: %v", got)
			}
		})
	}
}
