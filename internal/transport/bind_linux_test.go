//go:build linux

package transport

import (
	"context"
	"errors"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"
)

// fakeRawConn 是最小的 syscall.RawConn 实现，把给定的 fd 交给回调。
type fakeRawConn struct {
	fd uintptr
}

// Control 直接调用给定控制函数，模拟原始套接字选项处理。
func (f fakeRawConn) Control(fn func(fd uintptr)) error {
	fn(f.fd)
	return nil
}

// Read 直接返回，测试中不使用。
func (f fakeRawConn) Read(fn func(fd uintptr) (done bool)) error {
	fn(f.fd)
	return nil
}

// Write 直接返回，测试中不使用。
func (f fakeRawConn) Write(fn func(fd uintptr) (done bool)) error {
	fn(f.fd)
	return nil
}

// TestPlatformControlBindsValidDevice 验证合法设备名在真实 socket 上设置
// SO_BINDTODEVICE 不产生参数类错误（非 root 时可能因缺 CAP_NET_RAW 被拒绝）。
func TestPlatformControlBindsValidDevice(t *testing.T) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("创建 socket 失败: %v", err)
	}
	defer syscall.Close(fd)
	ctl := platformControl("lo")
	if ctl == nil {
		t.Fatal("platformControl(lo) 不应为 nil")
	}
	err = ctl("tcp4", "127.0.0.1:80", fakeRawConn{fd: uintptr(fd)})
	if err != nil {
		var be *BindError
		if !errors.As(err, &be) {
			t.Fatalf("错误类型 = %T，期望 *BindError", err)
		}
		if be.Interface != "lo" {
			t.Fatalf("BindError.Interface = %q", be.Interface)
		}
		// 容器/非 root 环境下可能因权限被拒，属预期。
		if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES) {
			t.Fatalf("意外错误: %v", err)
		}
	}
}

// TestPlatformControlUnknownDeviceFails 验证不存在的设备必须返回 BindError，
// 绝不静默成功（否则会回退默认路由）。
func TestPlatformControlUnknownDeviceFails(t *testing.T) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("创建 socket 失败: %v", err)
	}
	defer syscall.Close(fd)
	ctl := platformControl("giwifi-no-such-iface")
	err = ctl("tcp4", "127.0.0.1:80", fakeRawConn{fd: uintptr(fd)})
	if err == nil {
		t.Fatal("不存在的设备必须报错")
	}
	var be *BindError
	if !errors.As(err, &be) {
		t.Fatalf("错误类型 = %T，期望 *BindError", err)
	}
	// 无 CAP_NET_RAW 的环境只会得到 EPERM/EACCES，此时该用例无法验证设备名校验。
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("当前环境无权限校验未知设备名，底层错误: %v", err)
	}
	if !errors.Is(err, syscall.ENODEV) {
		t.Fatalf("未知设备必须返回 ENODEV，实际底层错误: %v", err)
	}
	if kind := New(Options{}).classify(err, "dial").Kind; kind != KindBind {
		t.Fatalf("分类 = %q，期望 %q", kind, KindBind)
	}
}

// TestPlatformControlEmptyIfaceIsNil 空接口名不做任何绑定。
func TestPlatformControlEmptyIfaceIsNil(t *testing.T) {
	if platformControl("") != nil {
		t.Fatal("空接口名应返回 nil 控制函数")
	}
}

// TestNewDialerBindsSourceIPv4 Linux 下应把注入的源 IPv4 写入 LocalAddr。
func TestNewDialerBindsSourceIPv4(t *testing.T) {
	c := New(Options{InterfaceIPv4: func(iface string) string {
		if iface == "lo" {
			return "127.0.0.1"
		}
		return ""
	}})
	d := c.newDialer("lo")
	if d.Control == nil {
		t.Fatal("Linux 上按接口拨号必须设置 Control")
	}
	tcpAddr, ok := d.LocalAddr.(*net.TCPAddr)
	if !ok {
		t.Fatalf("LocalAddr = %T，期望 *net.TCPAddr", d.LocalAddr)
	}
	if !tcpAddr.IP.Equal(net.ParseIP("127.0.0.1")) {
		t.Fatalf("源地址 = %v", tcpAddr.IP)
	}
	// 未绑定接口时不应设置 Control 或源地址。
	d2 := c.newDialer("")
	if d2.Control != nil || d2.LocalAddr != nil {
		t.Fatal("未绑定接口时不应设置 Control/LocalAddr")
	}
}

// TestDoBindsToLoopback 通过 lo 绑定访问本机测试服务器，验证端到端可用。
func TestDoBindsToLoopback(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("lo"))
	})
	// 某些系统给 lo 配了多个 IPv4（如 WSL 的 10.255.255.254）；固定回环源地址，
	// 避免源地址选择依赖 net.Interface.Addrs 的返回顺序。
	c := New(Options{InterfaceIPv4: func(iface string) string {
		if iface == "lo" {
			return "127.0.0.1"
		}
		return ""
	}})
	resp, err := c.Do(context.Background(), Request{URL: srv.URL, Interface: "lo", Timeout: 5 * time.Second})
	if err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skipf("当前环境无 CAP_NET_RAW，无法绑定 lo: %v", err)
		}
		t.Fatalf("绑定 lo 请求出现非权限类失败: %v", err)
	}
	if string(resp.Body) != "lo" {
		t.Fatalf("body = %q", resp.Body)
	}
}
