package netstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// call 记录一次外部命令调用的完整 argv 与超时。
type call struct {
	name    string
	args    []string
	timeout time.Duration
}

// fakeRunner 是可编程的 Runner 桩，记录调用并按 handler 返回结果。
type fakeRunner struct {
	mu    sync.Mutex
	calls []call
	h     func(name string, args []string) ([]byte, error)
}

// run 实现 Runner。
func (f *fakeRunner) run(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{name: name, args: append([]string(nil), args...), timeout: timeout})
	h := f.h
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h == nil {
		return nil, nil
	}
	return h(name, args)
}

// snapshot 返回当前记录的调用列表副本。
func (f *fakeRunner) snapshot() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

// argsOf 把调用格式化为 “name arg1 arg2 ...” 便于断言 argv 顺序。
func argsOf(c call) string {
	return strings.TrimSpace(c.name + " " + strings.Join(c.args, " "))
}

// newFakeNetState 构造注入桩的 NetState，并返回桩与临时 sysfs 目录。
func newFakeNetState(t *testing.T, h func(name string, args []string) ([]byte, error)) (*NetState, *fakeRunner, string) {
	t.Helper()
	dir := t.TempDir()
	r := &fakeRunner{h: h}
	n := NewWithEnv(Env{
		Runner:      r.run,
		SysClassNet: dir,
		IPv4:        func(string) string { return "10.50.0.2" },
		Sleep:       func(context.Context, time.Duration) {},
	})
	return n, r, dir
}

// makeIface 在临时 sysfs 目录下创建接口目录与 address 文件。
func makeIface(t *testing.T, dir, iface, mac string) {
	t.Helper()
	ifaceDir := filepath.Join(dir, iface)
	if err := os.MkdirAll(ifaceDir, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	if mac != "" {
		if err := os.WriteFile(filepath.Join(ifaceDir, "address"), []byte(mac+"\n"), 0o644); err != nil {
			t.Fatalf("写入 address 失败: %v", err)
		}
	}
}

// TestValidIfaceName 验证有效接口名称相关行为。
func TestValidIfaceName(t *testing.T) {
	valid := []string{"eth0", "wan", "mwan2", "br-lan", "eth0.2", "wlan0@ap", "a_b:c"}
	for _, name := range valid {
		if !ValidIfaceName(name) {
			t.Fatalf("%q 应合法", name)
		}
	}
	invalid := []string{"", ".", "..", "-eth0", "eth0;rm", "../etc", "eth 0", "a/b", "$(id)", strings.Repeat("a", 65)}
	for _, name := range invalid {
		if ValidIfaceName(name) {
			t.Fatalf("%q 应非法", name)
		}
	}
}

// TestIfaceMAC 验证接口MAC 地址相关行为。
func TestIfaceMAC(t *testing.T) {
	n, _, dir := newFakeNetState(t, nil)
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	makeIface(t, dir, "zero0", "00:00:00:00:00:00")
	makeIface(t, dir, "empty0", "")
	if got := n.IfaceMAC("mwan2"); got != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("MAC = %q", got)
	}
	if got := n.IfaceMAC("zero0"); got != "" {
		t.Fatalf("全零 MAC 应返回空串，实际 %q", got)
	}
	if got := n.IfaceMAC("empty0"); got != "" {
		t.Fatalf("空 address 应返回空串，实际 %q", got)
	}
	if got := n.IfaceMAC("giwifi-no-such-iface"); got != "" {
		t.Fatalf("不存在的接口应返回空串，实际 %q", got)
	}
	if got := n.IfaceMAC(""); got != "" {
		t.Fatalf("空接口名应返回空串，实际 %q", got)
	}
	if got := n.IfaceMAC("../etc"); got != "" {
		t.Fatalf("非法接口名应返回空串，实际 %q", got)
	}
}

// TestIfaceIPv4Injected 验证接口IPv4 地址注入相关行为。
func TestIfaceIPv4Injected(t *testing.T) {
	n, _, _ := newFakeNetState(t, nil)
	if got := n.IfaceIPv4("eth0"); got != "10.50.0.2" {
		t.Fatalf("IPv4 = %q", got)
	}
	if got := n.IfaceIPv4(""); got != "" {
		t.Fatalf("空接口名应返回空串，实际 %q", got)
	}
	if got := n.IfaceIPv4("bad/../iface"); got != "" {
		t.Fatalf("非法接口名应返回空串，实际 %q", got)
	}
}

// TestRouteDev 验证路由设备相关行为。
func TestRouteDev(t *testing.T) {
	var gotArgs []string
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		gotArgs = args
		return []byte("10.189.1.3 dev mwan2 src 10.50.0.2 uid 0\n    cache\n"), nil
	})
	dev, available := n.RouteDev(context.Background(), "10.189.1.3", "mwan2")
	if !available || dev != "mwan2" {
		t.Fatalf("RouteDev = (%q,%v)", dev, available)
	}
	want := "ip -4 route get 10.189.1.3 oif mwan2"
	if strings.Join(append([]string{"ip"}, gotArgs...), " ") != want {
		t.Fatalf("argv = %v，期望 %q", gotArgs, want)
	}
}

// TestRouteDevIPv6LiteralUsesIPv6 校验 IPv6 字面量 Portal 主机按 IPv6 路由表查询出接口。
func TestRouteDevIPv6LiteralUsesIPv6(t *testing.T) {
	var gotArgs []string
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		gotArgs = append([]string(nil), args...)
		return []byte("2001:db8::1 from :: dev mwan2 src 2001:db8::2 metric 1024\n"), nil
	})
	dev, available := n.RouteDev(context.Background(), "2001:db8::1", "mwan2")
	if !available || dev != "mwan2" {
		t.Fatalf("RouteDev IPv6 = (%q,%v)，期望 (mwan2,true)", dev, available)
	}
	want := "ip -6 route get 2001:db8::1 oif mwan2"
	if strings.Join(append([]string{"ip"}, gotArgs...), " ") != want {
		t.Fatalf("argv = %v，期望 %q", gotArgs, want)
	}
}

// TestIfaceReadyIPv6PortalLiteral 校验 IPv6 字面量 base_url 在 IPv6 路由存在时接口可判定就绪。
func TestIfaceReadyIPv6PortalLiteral(t *testing.T) {
	var queries []string
	n, _, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		joined := strings.Join(args, " ")
		queries = append(queries, joined)
		switch {
		case strings.HasPrefix(joined, "-6 route get 2001:db8::1 oif mwan2"):
			return []byte("2001:db8::1 from :: dev mwan2 src 2001:db8::2 metric 1024\n"), nil
		case strings.Contains(joined, "route show default"):
			return []byte("default via 10.50.0.1 dev mwan2\n"), nil
		case strings.Contains(joined, "neigh show dev mwan2"):
			return []byte("10.50.0.1 dev mwan2 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n"), nil
		case strings.HasPrefix(joined, "-4 route get "):
			t.Errorf("IPv6 字面量不应使用 IPv4 路由查询: %s", joined)
			return nil, errors.New("unexpected IPv4 route query")
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "https://[2001:db8::1]:8443")
	if !ready {
		t.Fatalf("IPv6 字面量 Portal 在存在 IPv6 路由时应就绪: why=%q queries=%v", why, queries)
	}
}

// TestRouteDevNoRouteAndMissingCommand 验证路由设备无路由与缺失命令相关行为。
func TestRouteDevNoRouteAndMissingCommand(t *testing.T) {
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		return nil, &CmdError{Name: name, Args: args, Stderr: "Network is unreachable", Err: errors.New("exit status 2")}
	})
	dev, available := n.RouteDev(context.Background(), "10.189.1.3", "")
	if !available || dev != "" {
		t.Fatalf("无路由时 = (%q,%v)", dev, available)
	}
	n2, _, _ := newFakeNetState(t, func(string, []string) ([]byte, error) {
		return nil, &CmdError{Name: "ip", Err: exec.ErrNotFound}
	})
	if _, available := n2.RouteDev(context.Background(), "10.189.1.3", ""); available {
		t.Fatal("命令缺失时 available 必须为 false")
	}
	if dev, available := n2.RouteDev(context.Background(), "", ""); !available || dev != "" {
		t.Fatalf("空 host = (%q,%v)", dev, available)
	}
}

// TestIfaceGateway 验证接口网关相关行为。
func TestIfaceGateway(t *testing.T) {
	var got string
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		got = name + " " + strings.Join(args, " ")
		return []byte("default via 10.50.0.1 dev mwan2 proto static metric 10\n"), nil
	})
	if gw := n.IfaceGateway(context.Background(), "mwan2"); gw != "10.50.0.1" {
		t.Fatalf("网关 = %q", gw)
	}
	if want := "ip -4 route show default"; got != want {
		t.Fatalf("argv = %q，期望 %q", got, want)
	}
	n2, _, _ := newFakeNetState(t, func(string, []string) ([]byte, error) {
		return nil, errors.New("boom")
	})
	if gw := n2.IfaceGateway(context.Background(), "mwan2"); gw != "" {
		t.Fatalf("失败时应返回空串，实际 %q", gw)
	}
	r3 := &fakeRunner{}
	n3 := NewWithEnv(Env{Runner: r3.run, SysClassNet: t.TempDir()})
	if gw := n3.IfaceGateway(context.Background(), "-x"); gw != "" {
		t.Fatalf("非法接口名应返回空串，实际 %q", gw)
	}
	if len(r3.snapshot()) != 0 {
		t.Fatalf("非法接口名不应执行命令: %v", r3.snapshot())
	}
}

// TestNeighborState 验证邻居状态相关行为。
func TestNeighborState(t *testing.T) {
	output := strings.Join([]string{
		"10.50.0.1 dev mwan2 lladdr aa:bb:cc:dd:ee:ff REACHABLE",
		"10.50.0.9 dev mwan2 FAILED",
		"",
	}, "\n")
	n, _, _ := newFakeNetState(t, func(string, []string) ([]byte, error) {
		return []byte(output), nil
	})
	if state := n.NeighborState(context.Background(), "mwan2", "10.50.0.1"); state != "REACHABLE" {
		t.Fatalf("状态 = %q", state)
	}
	if state := n.NeighborState(context.Background(), "mwan2", "10.50.0.9"); state != "FAILED" {
		t.Fatalf("状态 = %q", state)
	}
	if state := n.NeighborState(context.Background(), "mwan2", "10.50.0.99"); state != "" {
		t.Fatalf("无邻居项应返回空串，实际 %q", state)
	}
	if state := n.NeighborState(context.Background(), "mwan2", ""); state != "" {
		t.Fatalf("空网关应返回空串，实际 %q", state)
	}
}

// TestIfaceReadyEmptyIface 验证接口就绪空接口相关行为。
func TestIfaceReadyEmptyIface(t *testing.T) {
	n, r, _ := newFakeNetState(t, nil)
	ready, why := n.IfaceReady(context.Background(), "", "http://10.189.1.3")
	if !ready || why != "" {
		t.Fatalf("未绑定接口应就绪，实际 (%v,%q)", ready, why)
	}
	if len(r.snapshot()) != 0 {
		t.Fatalf("未绑定接口不应执行命令: %v", r.snapshot())
	}
}

// TestIfaceReadyInvalidName 验证接口就绪非法名称相关行为。
func TestIfaceReadyInvalidName(t *testing.T) {
	n, r, _ := newFakeNetState(t, nil)
	ready, why := n.IfaceReady(context.Background(), "-eth0", "http://10.189.1.3")
	if ready || why != "invalid interface name" {
		t.Fatalf("= (%v,%q)", ready, why)
	}
	if len(r.snapshot()) != 0 {
		t.Fatalf("非法接口名不应执行命令")
	}
}

// TestIfaceReadyMissingIface 验证接口就绪缺失接口相关行为。
func TestIfaceReadyMissingIface(t *testing.T) {
	n, _, _ := newFakeNetState(t, nil)
	ready, why := n.IfaceReady(context.Background(), "lo", "http://10.189.1.3")
	if ready {
		t.Fatal("不存在的接口不应就绪")
	}
	if why != "interface lo does not exist" {
		t.Fatalf("原因 = %q，期望 %q", why, "interface lo does not exist")
	}
}

// TestIfaceReadyNoIPv4 验证接口就绪无IPv4 地址相关行为。
func TestIfaceReadyNoIPv4(t *testing.T) {
	dir := t.TempDir()
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	n := NewWithEnv(Env{Runner: (&fakeRunner{}).run, SysClassNet: dir, IPv4: func(string) string { return "" }})
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if ready || !strings.Contains(why, "has no IPv4 address") {
		t.Fatalf("= (%v,%q)", ready, why)
	}
}

// TestIfaceReadyRouteFailures 验证接口就绪路由失败相关行为。
func TestIfaceReadyRouteFailures(t *testing.T) {
	n, _, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "get" {
			return nil, &CmdError{Name: "ip", Args: args, Err: errors.New("exit status 2")}
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if ready || !strings.Contains(why, "has no route to Portal 10.189.1.3 yet") {
		t.Fatalf("= (%v,%q)", ready, why)
	}

	n2, _, dir2 := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "get" {
			return []byte("10.189.1.3 dev mwan3 src 10.60.0.2\n"), nil
		}
		return nil, nil
	})
	makeIface(t, dir2, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why = n2.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if ready || !strings.Contains(why, "not the bound interface mwan2") {
		t.Fatalf("= (%v,%q)", ready, why)
	}
}

// TestIfaceReadyNoGateway 验证接口就绪无网关相关行为。
func TestIfaceReadyNoGateway(t *testing.T) {
	n, _, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "get" {
			return []byte("10.189.1.3 dev mwan2 src 10.50.0.2\n"), nil
		}
		if args[0] == "-4" && args[1] == "route" && args[2] == "show" {
			return []byte(""), nil
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if ready || why != "interface mwan2 has no default gateway" {
		t.Fatalf("= (%v,%q)", ready, why)
	}
}

// TestIfaceReadyPointToPointDefaultRoute 验证 PPPoE/WireGuard 等无 via 默认路由的点对点接口视为就绪。
func TestIfaceReadyPointToPointDefaultRoute(t *testing.T) {
	n, r, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "get" {
			return []byte("10.189.1.3 dev pppoe-wan src 10.50.0.2\n"), nil
		}
		if args[0] == "-4" && args[1] == "route" && args[2] == "show" {
			return []byte("default dev pppoe-wan scope link\n"), nil
		}
		return nil, nil
	})
	makeIface(t, dir, "pppoe-wan", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "pppoe-wan", "http://10.189.1.3")
	if !ready || why != "" {
		t.Fatalf("点对点默认路由应就绪，实际 (%v,%q)", ready, why)
	}
	for _, c := range r.snapshot() {
		if c.name == "ping" || len(c.args) >= 3 && c.args[2] == "neigh" {
			t.Fatalf("点对点接口不应做 ICMP/ARP 邻居检查: %v", r.snapshot())
		}
	}
}

// TestIfaceReadyARPRefreshThenSuccess 验证接口就绪ARP 刷新然后成功相关行为。
func TestIfaceReadyARPRefreshThenSuccess(t *testing.T) {
	var neighCalls int
	var pingArgs []string
	n, r, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		switch {
		case args[0] == "-4" && args[1] == "route" && args[2] == "get":
			return []byte("10.189.1.3 dev mwan2 src 10.50.0.2\n"), nil
		case args[0] == "-4" && args[1] == "route" && args[2] == "show":
			return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
		case args[0] == "-4" && args[1] == "neigh":
			neighCalls++
			if neighCalls == 1 {
				return []byte("10.50.0.1 dev mwan2  INCOMPLETE\n"), nil
			}
			return []byte("10.50.0.1 dev mwan2 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n"), nil
		case name == "ping":
			pingArgs = args
			return nil, nil
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if !ready || why != "" {
		t.Fatalf("刷新 ARP 后应就绪，实际 (%v,%q)", ready, why)
	}
	if want := "-c 1 -W 1 -I mwan2 10.50.0.1"; strings.Join(pingArgs, " ") != want {
		t.Fatalf("ping argv = %v，期望 %q", pingArgs, want)
	}
	for _, c := range r.snapshot() {
		if strings.ContainsAny(c.name, ";&|`$") {
			t.Fatalf("命令名疑似 shell 片段: %q", c.name)
		}
	}
}

// TestIfaceReadyARPStaysFailed 验证接口就绪ARP 保持失败相关行为。
func TestIfaceReadyARPStaysFailed(t *testing.T) {
	n, _, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		switch {
		case args[0] == "-4" && args[1] == "route" && args[2] == "get":
			return []byte("10.189.1.3 dev mwan2 src 10.50.0.2\n"), nil
		case args[0] == "-4" && args[1] == "route" && args[2] == "show":
			return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
		case args[0] == "-4" && args[1] == "neigh":
			return []byte("10.50.0.1 dev mwan2  FAILED\n"), nil
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if ready {
		t.Fatal("ARP FAILED 时不应就绪")
	}
	wantWhy := "gateway 10.50.0.1 on interface mwan2 has ARP state FAILED (check macvlan/VLAN/upstream port and the default route)"
	if why != wantWhy {
		t.Fatalf("原因 = %q，期望 %q", why, wantWhy)
	}
}

// TestIfaceReadyNoPortalHost 验证接口就绪无Portal 主机相关行为。
func TestIfaceReadyNoPortalHost(t *testing.T) {
	n, _, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "show" {
			return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
		}
		if args[0] == "-4" && args[1] == "neigh" {
			return []byte("10.50.0.1 dev mwan2 REACHABLE\n"), nil
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	if ready, why := n.IfaceReady(context.Background(), "mwan2", ""); !ready {
		t.Fatalf("应就绪，实际 why=%q", why)
	}
}

// TestEnsureDefaultRouteAlreadyPresent 验证确保默认路由已存在相关行为。
func TestEnsureDefaultRouteAlreadyPresent(t *testing.T) {
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "show" {
			return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
		}
		return nil, nil
	})
	if !n.EnsureDefaultRoute(context.Background(), "mwan2") {
		t.Fatal("已有网关应返回 true")
	}
	for _, c := range r.snapshot() {
		if strings.Contains(argsOf(c), "route add") || strings.Contains(argsOf(c), "route replace") {
			t.Fatalf("已有网关不应重复安装: %s", argsOf(c))
		}
	}
}

// TestEnsureDefaultRouteFromNetifd 验证确保默认路由来自netifd 相关行为。
func TestEnsureDefaultRouteFromNetifd(t *testing.T) {
	dump := `{"interface":[{"interface":"wan2","device":"mwan2","l3_device":"mwan2","route":[{"target":"0.0.0.0","nexthop":"10.50.0.1"}]}]}`
	var added int
	var gatewayInstalled bool
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		switch {
		case name == "ubus":
			return []byte(dump), nil
		case args[0] == "route" && args[1] == "add":
			added++
			gatewayInstalled = true
			return nil, nil
		case args[0] == "-4" && args[1] == "route" && args[2] == "show":
			if gatewayInstalled {
				return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
			}
			return nil, nil
		}
		return nil, nil
	})
	if !n.EnsureDefaultRoute(context.Background(), "mwan2") {
		t.Fatal("应成功恢复默认路由")
	}
	if added != 1 {
		t.Fatalf("ip route add 调用次数 = %d", added)
	}
	var found bool
	for _, c := range r.snapshot() {
		if argsOf(c) == "ip route add default via 10.50.0.1 dev mwan2 metric 10" {
			found = true
		}
	}
	if !found {
		t.Fatalf("未用空闲 metric 10 安全新增默认路由: %v", r.snapshot())
	}
}

// TestEnsureDefaultRouteUsesFreeMetricPastOtherWAN 模拟另一条 WAN 已占用 metric 10。
func TestEnsureDefaultRouteUsesFreeMetricPastOtherWAN(t *testing.T) {
	dump := `{"interface":[{"interface":"wan2","device":"mwan2","l3_device":"mwan2","route":[{"target":"0.0.0.0","nexthop":"10.50.0.1"}]}]}`
	installed := false
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		switch {
		case name == "ubus":
			return []byte(dump), nil
		case len(args) >= 2 && args[0] == "route" && args[1] == "replace":
			return nil, errors.New("不得执行会覆盖其他 WAN 的 route replace")
		case len(args) >= 2 && args[0] == "route" && args[1] == "add":
			installed = true
			return nil, nil
		case len(args) >= 3 && args[0] == "-4" && args[1] == "route" && args[2] == "show":
			out := "default via 10.40.0.1 dev mwan1 proto static metric 10\n"
			if installed {
				out += "default via 10.50.0.1 dev mwan2 metric 11\n"
			}
			return []byte(out), nil
		}
		return nil, nil
	})
	if !n.EnsureDefaultRoute(context.Background(), "mwan2") {
		t.Fatal("应为缺少路由的 mwan2 新增默认路由")
	}
	var found bool
	for _, c := range r.snapshot() {
		if argsOf(c) == "ip route add default via 10.50.0.1 dev mwan2 metric 11" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应为 mwan2 选择大于现有 metric 10 的空闲值 11: %v", r.snapshot())
	}
}

// TestNextDefaultRouteMetric 校验默认路由 metric 选择严格大于当前已有值且异常失败关闭。
func TestNextDefaultRouteMetric(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want int
	}{
		{"空输出", "", 10},
		{"没有 metric 按 0", "default via 10.50.0.1 dev mwan1\n", 10},
		{"已有 metric10", "default via 10.40.0.1 dev mwan1 metric 10\n", 11},
		{"多个 WAN 取最大值", "default via 10.40.0.1 dev mwan1 metric 10\ndefault via 10.60.0.1 dev mwan3 metric 20\n", 21},
		{"多路径首行 metric0", "default proto 199 metric 0\n\tnexthop via 10.40.0.1 dev mwan1 weight 1\n\tnexthop via 10.60.0.1 dev mwan3 weight 1\n", 10},
		{"非法 metric 失败关闭", "default via 10.40.0.1 dev mwan1 metric bad\n", 0},
		{"指标达到安全上限", "default via 10.40.0.1 dev mwan1 metric 2147483647\n", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextDefaultRouteMetric(tc.out); got != tc.want {
				t.Fatalf("nextDefaultRouteMetric(%q) = %d，期望 %d", tc.out, got, tc.want)
			}
		})
	}
}

// TestEnsureDefaultRouteNoNetifdGateway 验证确保默认路由无netifd 网关相关行为。
func TestEnsureDefaultRouteNoNetifdGateway(t *testing.T) {
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ubus" {
			return []byte(`{"interface":[]}`), nil
		}
		return nil, nil
	})
	if n.EnsureDefaultRoute(context.Background(), "mwan2") {
		t.Fatal("netifd 没有网关时应返回 false")
	}
}

// TestWaitIfaceReadyTimeout 验证等待接口就绪超时相关行为。
func TestWaitIfaceReadyTimeout(t *testing.T) {
	dir := t.TempDir()
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var sleeps int
	n := NewWithEnv(Env{
		Runner:      (&fakeRunner{}).run,
		SysClassNet: dir,
		IPv4:        func(string) string { return "" },
		Sleep: func(_ context.Context, d time.Duration) {
			sleeps++
			clock = clock.Add(d)
		},
		Now: func() time.Time { return clock },
	})
	ready, why := n.WaitIfaceReady(context.Background(), "mwan2", "http://10.189.1.3", 5*time.Second)
	if ready {
		t.Fatal("超时后不应就绪")
	}
	if !strings.Contains(why, "has no IPv4 address") {
		t.Fatalf("原因 = %q", why)
	}
	if sleeps < 2 {
		t.Fatalf("应按 2s 间隔重试，实际 sleeps=%d", sleeps)
	}
}

// TestWaitIfaceReadyEventuallyReady 验证等待接口就绪最终就绪相关行为。
func TestWaitIfaceReadyEventuallyReady(t *testing.T) {
	dir := t.TempDir()
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var attempts int
	router := &fakeRunner{h: func(name string, args []string) ([]byte, error) {
		if args[0] == "-4" && args[1] == "route" && args[2] == "show" {
			return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
		}
		if args[0] == "-4" && args[1] == "neigh" {
			return []byte("10.50.0.1 dev mwan2 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n"), nil
		}
		return nil, nil
	}}
	n := NewWithEnv(Env{
		Runner:      router.run,
		SysClassNet: dir,
		IPv4: func(string) string {
			attempts++
			if attempts < 3 {
				return ""
			}
			return "10.50.0.2"
		},
		Sleep: func(_ context.Context, d time.Duration) { clock = clock.Add(d) },
		Now:   func() time.Time { return clock },
	})
	ready, why := n.WaitIfaceReady(context.Background(), "mwan2", "", 30*time.Second)
	if !ready || why != "" {
		t.Fatalf("= (%v,%q)", ready, why)
	}
}

// TestWaitIfaceReadyContextCanceled 验证等待接口就绪上下文取消相关行为。
func TestWaitIfaceReadyContextCanceled(t *testing.T) {
	dir := t.TempDir()
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n := NewWithEnv(Env{
		Runner:      (&fakeRunner{}).run,
		SysClassNet: dir,
		IPv4:        func(string) string { return "" },
		Sleep:       func(context.Context, time.Duration) {},
	})
	if ready, _ := n.WaitIfaceReady(ctx, "mwan2", "", 30*time.Second); ready {
		t.Fatal("ctx 取消后不应就绪")
	}
}

// TestRecoverInterfaceWithNetifd 验证恢复接口使用netifd 相关行为。
func TestRecoverInterfaceWithNetifd(t *testing.T) {
	dump := `{"interface":[{"interface":"wan2","device":"mwan2","l3_device":"mwan2","route":[{"target":"0.0.0.0","nexthop":"10.50.0.1"}]}]}`
	var sleeps []time.Duration
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		switch {
		case name == "ubus":
			return []byte(dump), nil
		case args[0] == "-4" && args[1] == "route" && args[2] == "show":
			return []byte("default via 10.50.0.1 dev mwan2 metric 10\n"), nil
		}
		return nil, nil
	})
	n.sleep = func(_ context.Context, d time.Duration) { sleeps = append(sleeps, d) }
	n.RecoverInterface(context.Background(), "mwan2")
	got := make([]string, 0, len(r.snapshot()))
	for _, c := range r.snapshot() {
		got = append(got, argsOf(c))
	}
	want := []string{
		"ip -4 route show default",
		"ubus call network.interface dump",
		"ip -4 neigh flush dev mwan2",
		"ifdown wan2",
		"ifup wan2",
		"ip -4 route show default",
		"ping -c 1 -W 1 -I mwan2 10.50.0.1",
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Fatalf("argv 顺序不符:\n got = %v\nwant = %v", got, want)
	}
	if len(sleeps) != 2 || sleeps[0] != time.Second || sleeps[1] != 3*time.Second {
		t.Fatalf("sleep 序列 = %v", sleeps)
	}
}

// TestRecoverInterfaceLinkFallback 验证恢复接口链路回退相关行为。
func TestRecoverInterfaceLinkFallback(t *testing.T) {
	var sleeps []time.Duration
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ubus" {
			return []byte(`{"interface":[]}`), nil
		}
		return nil, nil
	})
	n.sleep = func(_ context.Context, d time.Duration) { sleeps = append(sleeps, d) }
	n.RecoverInterface(context.Background(), "mwan2")
	got := make([]string, 0, len(r.snapshot()))
	for _, c := range r.snapshot() {
		got = append(got, argsOf(c))
	}
	want := []string{
		"ip -4 route show default",
		"ubus call network.interface dump",
		"ip -4 neigh flush dev mwan2",
		"ip link set mwan2 down",
		"ip link set mwan2 up",
		// EnsureDefaultRoute：先查网关，再查 netifd dump（无网关即放弃）。
		"ip -4 route show default",
		"ubus call network.interface dump",
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Fatalf("argv 顺序不符:\n got = %v\nwant = %v", got, want)
	}
	if len(sleeps) != 2 || sleeps[0] != 2*time.Second || sleeps[1] != 2*time.Second {
		t.Fatalf("sleep 序列 = %v", sleeps)
	}
}

// TestRecoverInterfaceMutualExclusion 验证恢复接口相互互斥相关行为。
func TestRecoverInterfaceMutualExclusion(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ubus" {
			return []byte(`{"interface":[{"interface":"wan2","device":"mwan2"}]}`), nil
		}
		if name == "ifdown" {
			once.Do(func() { close(entered) })
			<-release
		}
		return nil, nil
	})
	n.sleep = func(context.Context, time.Duration) {}
	done := make(chan struct{})
	go func() {
		n.RecoverInterface(context.Background(), "mwan2")
		close(done)
	}()
	<-entered
	before := len(r.snapshot())
	start := time.Now()
	executed, err := n.RecoverInterface(context.Background(), "mwan2")
	if executed || err != nil {
		t.Fatalf("并发恢复应返回 executed=false,nil，得到 %v,%v", executed, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("并发恢复未立即返回: %v", elapsed)
	}
	if after := len(r.snapshot()); after != before {
		t.Fatalf("并发恢复仍执行了命令: %d -> %d", before, after)
	}
	close(release)
	<-done
}

// TestRecoverInterfaceInvalidNameNoop 验证恢复接口非法名称无操作相关行为。
func TestRecoverInterfaceInvalidNameNoop(t *testing.T) {
	n, r, _ := newFakeNetState(t, nil)
	n.RecoverInterface(context.Background(), "../etc")
	if len(r.snapshot()) != 0 {
		t.Fatalf("非法接口名不应执行命令: %v", r.snapshot())
	}
}

// TestRestartLink 验证重启链路相关行为。
func TestRestartLink(t *testing.T) {
	var sleeps []time.Duration
	n, r, _ := newFakeNetState(t, nil)
	n.sleep = func(_ context.Context, d time.Duration) { sleeps = append(sleeps, d) }
	if err := n.RestartLink(context.Background(), "mwan2"); err != nil {
		t.Fatalf("RestartLink 报错: %v", err)
	}
	got := make([]string, 0, len(r.snapshot()))
	for _, c := range r.snapshot() {
		got = append(got, argsOf(c))
	}
	want := []string{"ip link set mwan2 down", "ip link set mwan2 up"}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Fatalf("argv = %v", got)
	}
	if len(sleeps) != 1 || sleeps[0] != 2*time.Second {
		t.Fatalf("sleep = %v", sleeps)
	}
	if err := n.RestartLink(context.Background(), "-x"); !errors.Is(err, ErrInvalidIface) {
		t.Fatalf("错误 = %v，期望 ErrInvalidIface", err)
	}
	// down 命令报错也可能是在内核已置 down 后才超时；必须尽力执行 up。
	downCause := errors.New("down timeout after netlink applied")
	nDown, rDown, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ip" && len(args) == 4 && args[0] == "link" && args[2] == "mwan2" && args[3] == "down" {
			return nil, downCause
		}
		return nil, nil
	})
	nDown.sleep = func(context.Context, time.Duration) {}
	err := nDown.RestartLink(context.Background(), "mwan2")
	if err == nil || !errors.Is(err, downCause) || !strings.Contains(err.Error(), "failed to bring interface mwan2 down") {
		t.Fatalf("down 报错应保留底层错误并报告失败: %v", err)
	}
	gotDown := make([]string, 0, len(rDown.snapshot()))
	for _, c := range rDown.snapshot() {
		gotDown = append(gotDown, argsOf(c))
	}
	if strings.Join(gotDown, " | ") != "ip link set mwan2 down | ip link set mwan2 up" {
		t.Fatalf("down 报错后未尽力拉起接口: %v", gotDown)
	}
	n2, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		return nil, &CmdError{Name: name, Args: args, Stderr: "Cannot find device", Err: errors.New("exit status 1")}
	})
	n2.sleep = func(context.Context, time.Duration) {}
	err = n2.RestartLink(context.Background(), "mwan2")
	if err == nil || !strings.Contains(err.Error(), "Cannot find device") {
		t.Fatalf("错误 = %v，应包含 stderr", err)
	}
}

// TestNetifdMapping 验证netifd 映射相关行为。
func TestNetifdMapping(t *testing.T) {
	dump := `{"interface":[` +
		`{"interface":"wan2","device":"mwan2","l3_device":"mwan2","route":[{"target":"0.0.0.0","nexthop":"10.50.0.1"}]},` +
		`{"interface":"wan3","device":"mwan3","l3_device":"br-wan3","route":[{"target":"0","nexthop":"10.60.0.1"}]},` +
		`{"interface":"lan","device":"br-lan"},` +
		`{"interface":"bad","device":"mwan9","route":[{"target":"10.0.0.0","nexthop":"10.0.0.1"}]}` +
		`]}`
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		return []byte(dump), nil
	})
	ctx := context.Background()
	if got := n.NetifdInterfaceForDevice(ctx, "mwan2"); got != "wan2" {
		t.Fatalf("接口 = %q", got)
	}
	if got := n.NetifdInterfaceForDevice(ctx, "br-wan3"); got != "wan3" {
		t.Fatalf("l3_device 匹配失败: %q", got)
	}
	if got := n.NetifdInterfaceForDevice(ctx, "missing"); got != "" {
		t.Fatalf("不存在设备 = %q", got)
	}
	if got := n.NetifdGatewayForDevice(ctx, "mwan2"); got != "10.50.0.1" {
		t.Fatalf("网关 = %q", got)
	}
	if got := n.NetifdGatewayForDevice(ctx, "br-wan3"); got != "10.60.0.1" {
		t.Fatalf("数字 target 网关 = %q", got)
	}
	if got := n.NetifdGatewayForDevice(ctx, "mwan9"); got != "" {
		t.Fatalf("非默认路由不应作为网关: %q", got)
	}
	if got := n.NetifdGatewayForDevice(ctx, "missing"); got != "" {
		t.Fatalf("不存在设备网关 = %q", got)
	}
}

// TestNetifdInvalidJSONAndMissingFields 验证netifd 非法JSON 与缺失字段相关行为。
func TestNetifdInvalidJSONAndMissingFields(t *testing.T) {
	ctx := context.Background()
	cases := []string{
		"",
		"not json",
		"{",
		`{"interface":null}`,
		`{"interface":[]}`,
		`{"other":1}`,
		`{"interface":[1,2,3]}`,
		`{"interface":[{"device":null,"route":[null]}]}`,
		strings.Repeat("x", maxCommandOutput+16),
	}
	for _, out := range cases {
		n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
			return []byte(out), nil
		})
		if got := n.NetifdInterfaceForDevice(ctx, "mwan2"); got != "" {
			t.Fatalf("输出 %q 映射 = %q，期望空串", out, got)
		}
		if got := n.NetifdGatewayForDevice(ctx, "mwan2"); got != "" {
			t.Fatalf("输出 %q 网关 = %q，期望空串", out, got)
		}
	}
	n, _, _ := newFakeNetState(t, func(string, []string) ([]byte, error) {
		return nil, &CmdError{Name: "ubus", Err: exec.ErrNotFound}
	})
	if got := n.NetifdInterfaceForDevice(ctx, "mwan2"); got != "" {
		t.Fatalf("命令缺失映射 = %q", got)
	}
}

// TestApplyPolicy 验证应用策略相关行为。
func TestApplyPolicy(t *testing.T) {
	n, r, _ := newFakeNetState(t, nil)
	if err := n.ApplyPolicy(context.Background()); err != nil {
		t.Fatalf("ApplyPolicy 报错: %v", err)
	}
	calls := r.snapshot()
	if len(calls) != 1 {
		t.Fatalf("调用次数 = %d", len(calls))
	}
	if got := argsOf(calls[0]); got != "/usr/sbin/giwifi-policy apply" {
		t.Fatalf("argv = %q", got)
	}
}

// TestIfaceReadyIPCommandMissing 验证接口就绪IP 命令缺失相关行为。
func TestIfaceReadyIPCommandMissing(t *testing.T) {
	// ip 命令缺失时无法判断路由，参考实现会跳过路由核对继续看网关。
	n, _, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ip" {
			return nil, &CmdError{Name: "ip", Args: args, Err: exec.ErrNotFound}
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	if ready || why != "interface mwan2 has no default gateway" {
		t.Fatalf("= (%v,%q)，应跳过路由核对后因无网关失败", ready, why)
	}
}

// TestRouteDevWithoutIface 验证路由设备无接口相关行为。
func TestRouteDevWithoutIface(t *testing.T) {
	var got []string
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		got = append([]string{name}, args...)
		return []byte("10.189.1.3 via 10.50.0.1 dev mwan2 src 10.50.0.2\n"), nil
	})
	dev, available := n.RouteDev(context.Background(), "10.189.1.3", "")
	if !available || dev != "mwan2" {
		t.Fatalf("= (%q,%v)", dev, available)
	}
	if want := "ip -4 route get 10.189.1.3"; strings.Join(got, " ") != want {
		t.Fatalf("argv = %v，期望 %q（未绑定接口时不得带 oif）", got, want)
	}
}

// TestNeighborStateStates 验证邻居状态状态相关行为。
func TestNeighborStateStates(t *testing.T) {
	for _, state := range []string{"INCOMPLETE", "FAILED", "PERMANENT", "REACHABLE", "STALE", "DELAY", "PROBE"} {
		n, _, _ := newFakeNetState(t, func(string, []string) ([]byte, error) {
			return []byte("10.50.0.1 dev mwan2 lladdr aa:bb:cc:dd:ee:ff " + state + "\n"), nil
		})
		if got := n.NeighborState(context.Background(), "mwan2", "10.50.0.1"); got != state {
			t.Fatalf("状态 = %q，期望 %q", got, state)
		}
	}
}

// TestIfaceMACViaSysfsPath 验证接口MAC 地址经由sysfs 路径相关行为。
func TestIfaceMACViaSysfsPath(t *testing.T) {
	// 注入自定义 sysfs 根目录时 IfaceMAC 必须读该路径（测试可模拟）。
	dir := t.TempDir()
	makeIface(t, dir, "mwan9", "11:22:33:44:55:66")
	n := NewWithEnv(Env{SysClassNet: dir})
	if got := n.IfaceMAC("mwan9"); got != "11:22:33:44:55:66" {
		t.Fatalf("MAC = %q", got)
	}
	// 默认实现读取 /sys/class/net（Windows 上不存在，必须安全返回空串）。
	if got := New().IfaceMAC("lo"); got != "" {
		t.Logf("默认 IfaceMAC(lo) = %q（非 Linux 环境为空串属预期）", got)
	}
}

// TestParseField 验证解析字段相关行为。
func TestParseField(t *testing.T) {
	if got := parseField("default via 10.50.0.1 dev mwan2 metric 10", "via"); got != "10.50.0.1" {
		t.Fatalf("via = %q", got)
	}
	if got := parseField("default via 10.50.0.1 dev mwan2", "dev"); got != "mwan2" {
		t.Fatalf("dev = %q", got)
	}
	if got := parseField("", "dev"); got != "" {
		t.Fatalf("空输出 = %q", got)
	}
	if got := parseField("via", "via"); got != "" {
		t.Fatalf("缺值 = %q", got)
	}
}

// TestCommandMissing 验证命令缺失相关行为。
func TestCommandMissing(t *testing.T) {
	if !commandMissing(&CmdError{Name: "ip", Err: exec.ErrNotFound}) {
		t.Fatal("exec.ErrNotFound 应判定为命令缺失")
	}
	if !commandMissing(fmt.Errorf("包装: %w", exec.ErrNotFound)) {
		t.Fatal("包装后的 exec.ErrNotFound 应判定为命令缺失")
	}
	if commandMissing(errors.New("exit status 1")) {
		t.Fatal("普通错误不应判定为命令缺失")
	}
	if commandMissing(nil) {
		t.Fatal("nil 不应判定为命令缺失")
	}
}

// TestRunCommandMissingBinary 验证运行命令缺失二进制相关行为。
func TestRunCommandMissingBinary(t *testing.T) {
	if _, err := runCommand(context.Background(), time.Second, "giwifi-no-such-binary-xyz"); err == nil {
		t.Fatal("不存在的命令应报错")
	} else if !commandMissing(err) {
		t.Fatalf("错误 = %v，应判定为命令缺失", err)
	}
}

// TestRunCommandCapturesStderr 验证运行命令捕获标准错误、退出码与错误包装。
func TestRunCommandCapturesStderr(t *testing.T) {
	// 同一测试二进制充当子进程：带标记环境变量时写入 stderr 后以非零退出。
	if os.Getenv("GIWIFI_NETSTATE_HELPER") == "1" {
		_, _ = fmt.Fprint(os.Stderr, "stderr-marker")
		os.Exit(7)
	}
	t.Setenv("GIWIFI_NETSTATE_HELPER", "1")
	_, err := runCommand(context.Background(), 30*time.Second, os.Args[0], "-test.run=^TestRunCommandCapturesStderr$")
	if err == nil {
		t.Fatal("辅助进程非零退出时 runCommand 必须返回错误")
	}
	var ce *CmdError
	if !errors.As(err, &ce) {
		t.Fatalf("错误类型 = %T，期望 *CmdError", err)
	}
	if ce.Name != os.Args[0] {
		t.Fatalf("CmdError.Name = %q，期望 %q", ce.Name, os.Args[0])
	}
	if !strings.Contains(ce.Stderr, "stderr-marker") {
		t.Fatalf("CmdError.Stderr = %q，缺少子进程 stderr 标记", ce.Stderr)
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("错误链应保留退出码 7 的 *exec.ExitError: %v", err)
	}
}

// TestLimitedWriter 验证有界写入器相关行为。
func TestLimitedWriter(t *testing.T) {
	var buf bytes.Buffer
	lw := &limitedWriter{w: &buf, remaining: 4}
	n, err := lw.Write([]byte("abcdef"))
	if err != nil {
		t.Fatalf("Write 报错: %v", err)
	}
	if n != 6 {
		t.Fatalf("Write 应返回原始入参长度 6（超出上限部分有意丢弃），实际 %d", n)
	}
	if buf.String() != "abcd" {
		t.Fatalf("缓冲 = %q", buf.String())
	}
	if _, err := lw.Write([]byte("x")); err != nil {
		t.Fatalf("超限后 Write 应静默丢弃: %v", err)
	}
	if buf.String() != "abcd" {
		t.Fatalf("超限后缓冲被改写: %q", buf.String())
	}
}

// TestRestartLinkRestoresUpAfterContextCancel 验证 down 成功后 ctx 取消仍会用独立上下文拉起接口。
func TestRestartLinkRestoresUpAfterContextCancel(t *testing.T) {
	n, r, _ := newFakeNetState(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	firstSleep := true
	n.sleep = func(context.Context, time.Duration) {
		if firstSleep {
			firstSleep = false
			cancel()
		}
	}
	if err := n.RestartLink(ctx, "mwan2"); err != nil {
		t.Fatalf("取消后仍应恢复 up: %v", err)
	}
	got := make([]string, 0, len(r.snapshot()))
	for _, c := range r.snapshot() {
		got = append(got, argsOf(c))
	}
	if strings.Join(got, " | ") != "ip link set mwan2 down | ip link set mwan2 up" {
		t.Fatalf("argv = %v", got)
	}
}

// TestRestartLinkRetriesFailedUp 验证首次 up 失败会有限重试而不是把接口留在 down。
func TestRestartLinkRetriesFailedUp(t *testing.T) {
	upAttempts := 0
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ip" && len(args) >= 4 && args[len(args)-1] == "up" {
			upAttempts++
			if upAttempts == 1 {
				return nil, errors.New("transient up failure")
			}
		}
		return nil, nil
	})
	n.sleep = func(context.Context, time.Duration) {}
	if err := n.RestartLink(context.Background(), "mwan2"); err != nil {
		t.Fatalf("第二次 up 应成功: %v", err)
	}
	if upAttempts != 2 || len(r.snapshot()) != 3 {
		t.Fatalf("upAttempts=%d calls=%v", upAttempts, r.snapshot())
	}
}

// TestRecoverInterfaceRestoresUpAfterContextCancel 验证 netifd 分支取消后仍恢复 ifup。
func TestRecoverInterfaceRestoresUpAfterContextCancel(t *testing.T) {
	dump := `{"interface":[{"interface":"wan2","device":"mwan2","l3_device":"mwan2"}]}`
	n, r, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ubus" {
			return []byte(dump), nil
		}
		return nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	firstSleep := true
	n.sleep = func(context.Context, time.Duration) {
		if firstSleep {
			firstSleep = false
			cancel()
		}
	}
	executed, err := n.RecoverInterface(ctx, "mwan2")
	if !executed || err != nil {
		t.Fatalf("executed=%v err=%v", executed, err)
	}
	got := make([]string, 0, len(r.snapshot()))
	for _, c := range r.snapshot() {
		got = append(got, argsOf(c))
	}
	if !strings.Contains(strings.Join(got, " | "), "ifup wan2") {
		t.Fatalf("取消后未执行 ifup: %v", got)
	}
}

// TestDefaultGatewayForMultipath 校验多路径默认路由按接口取对应 nexthop 网关，
// 不再把首行无 via 的 multipath 误判为无网关的点对点路由。
func TestDefaultGatewayForMultipath(t *testing.T) {
	out := strings.Join([]string{
		"default proto 199 metric 0",
		"\tnexthop via 10.50.0.1 dev mwan2 weight 2",
		"\tnexthop via 10.60.0.1 dev mwan3 weight 3",
		"default via 10.60.0.1 dev mwan3 metric 10",
		"",
	}, "\n")
	if gw, ok := defaultGatewayFor(out, "mwan2"); !ok || gw != "10.50.0.1" {
		t.Fatalf("mwan2 = (%q,%v)，期望 (10.50.0.1,true)", gw, ok)
	}
	if gw, ok := defaultGatewayFor(out, "mwan3"); !ok || gw != "10.60.0.1" {
		t.Fatalf("mwan3 = (%q,%v)，期望 (10.60.0.1,true)", gw, ok)
	}
	if gw, ok := defaultGatewayFor(out, "mwan4"); ok || gw != "" {
		t.Fatalf("未参与默认路由的接口应为 (\"\",false)，实际 (%q,%v)", gw, ok)
	}
	// 单行多路径（ip -o 风格）与无 via 的点对点/多路径成员也应正确区分。
	oneLine := "default proto 199 nexthop via 10.50.0.1 dev mwan2 weight 1 nexthop via 10.60.0.1 dev mwan3 weight 1\n"
	if gw, ok := defaultGatewayFor(oneLine, "mwan3"); !ok || gw != "10.60.0.1" {
		t.Fatalf("单行多路径 = (%q,%v)", gw, ok)
	}
	p2p := "default dev pppoe-wan scope link\n"
	if gw, ok := defaultGatewayFor(p2p, "pppoe-wan"); !ok || gw != "" {
		t.Fatalf("点对点默认路由 = (%q,%v)，期望 (\"\",true)", gw, ok)
	}
	if gw, ok := defaultGatewayFor("default via 10.50.0.1 dev mwan2 metric 10\n", "pppoe-wan"); ok || gw != "" {
		t.Fatalf("其他接口的默认路由不应计入: (%q,%v)", gw, ok)
	}
}

// TestIfaceDefaultRouteMultipathCommand 校验查询使用不带旧式 dev 过滤的完整默认路由输出。
func TestIfaceDefaultRouteMultipathCommand(t *testing.T) {
	var got string
	output := "default proto 199 \n\tnexthop via 10.50.0.1 dev mwan2 weight 2 \n\tnexthop via 10.60.0.1 dev mwan3 weight 3 \n"
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		got = name + " " + strings.Join(args, " ")
		return []byte(output), nil
	})
	if gw, exists := n.ifaceDefaultRoute(context.Background(), "mwan2"); !exists || gw != "10.50.0.1" {
		t.Fatalf("ifaceDefaultRoute = (%q,%v)", gw, exists)
	}
	if want := "ip -4 route show default"; got != want {
		t.Fatalf("argv = %q，期望 %q", got, want)
	}
}

// TestIfaceReadyMultipathDoesNotBypassARP 校验 ECMP 生效时仍检查网关邻居状态。
func TestIfaceReadyMultipathDoesNotBypassARP(t *testing.T) {
	multipath := "default proto 199 \n\tnexthop via 10.50.0.1 dev mwan2 weight 2 \n\tnexthop via 10.60.0.1 dev mwan3 weight 3 \n"
	neighFailed := "10.50.0.1 dev mwan2 FAILED\n"
	n, r, dir := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		switch {
		case name == "ip" && len(args) >= 3 && args[0] == "-4" && args[1] == "route" && args[2] == "get":
			return []byte("10.189.1.3 dev mwan2 src 10.50.0.2\n"), nil
		case name == "ip" && len(args) >= 3 && args[0] == "-4" && args[1] == "route" && args[2] == "show":
			return []byte(multipath), nil
		case name == "ip" && len(args) >= 3 && args[0] == "-4" && args[1] == "neigh" && args[2] == "show":
			return []byte(neighFailed), nil
		}
		return nil, nil
	})
	makeIface(t, dir, "mwan2", "aa:bb:cc:dd:ee:ff")
	ready, why := n.IfaceReady(context.Background(), "mwan2", "http://10.189.1.3")
	wantWhy := "gateway 10.50.0.1 on interface mwan2 has ARP state FAILED (check macvlan/VLAN/upstream port and the default route)"
	if ready || why != wantWhy {
		t.Fatalf("ECMP 成员网关邻居 FAILED 时应返回准确原因: (%v,%q)，期望 %q", ready, why, wantWhy)
	}
	joined := ""
	for _, c := range r.snapshot() {
		joined += argsOf(c) + " | "
	}
	if !strings.Contains(joined, "ping -c 1 -W 1 -I mwan2 10.50.0.1") {
		t.Fatalf("应针对解析出的网关刷新 ARP，实际命令: %s", joined)
	}
}

// TestEnsureDefaultRouteMultipathMember 校验已参与 ECMP 的接口不会额外安装单路径默认路由。
func TestEnsureDefaultRouteMultipathMember(t *testing.T) {
	multipath := "default proto 199 \n\tnexthop via 10.50.0.1 dev mwan2 weight 2 \n\tnexthop via 10.60.0.1 dev mwan3 weight 3 \n"
	n, r, _ := newFakeNetState(t, func(string, []string) ([]byte, error) {
		return []byte(multipath), nil
	})
	if !n.EnsureDefaultRoute(context.Background(), "mwan2") {
		t.Fatal("已参与多路径默认路由的接口应返回 true")
	}
	for _, c := range r.snapshot() {
		if strings.Contains(argsOf(c), "route add") || strings.Contains(argsOf(c), "route replace") {
			t.Fatalf("已有 ECMP 默认路由不应再安装单路径默认路由: %s", argsOf(c))
		}
	}
}

// TestRecoverInterfaceDownFailureReported 校验 down 命令失败时仍尝试拉起并返回错误。
func TestRecoverInterfaceDownFailureReported(t *testing.T) {
	dump := `{"interface":[{"interface":"wan2","device":"mwan2","l3_device":"mwan2"}]}`
	var got []string
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		got = append(got, name+" "+strings.Join(args, " "))
		if name == "ubus" {
			return []byte(dump), nil
		}
		if name == "ifdown" {
			return nil, errors.New("ifdown failed")
		}
		return nil, nil
	})
	n.sleep = func(context.Context, time.Duration) {}
	executed, err := n.RecoverInterface(context.Background(), "mwan2")
	if !executed || err == nil || !strings.Contains(err.Error(), "failed to bring it down") {
		t.Fatalf("down 失败应返回 executed=true 与非 nil 错误，实际 (%v,%v)", executed, err)
	}
	joined := strings.Join(got, " | ")
	if !strings.Contains(joined, "ifup wan2") {
		t.Fatalf("down 结果不确定时必须尽力 ifup 恢复，实际命令: %s", joined)
	}
	if strings.Contains(joined, "ping ") {
		t.Fatalf("复位失败不应继续把流程当作恢复成功: %s", joined)
	}
}

// TestRecoverInterfaceLinkDownFailureReported 校验无 netifd 映射时 down 失败同样报错并尝试拉起。
func TestRecoverInterfaceLinkDownFailureReported(t *testing.T) {
	var upCalls int
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		if name == "ubus" {
			return []byte(`{"interface":[]}`), nil
		}
		if name == "ip" && len(args) >= 4 && args[len(args)-1] == "down" {
			return nil, errors.New("down failed")
		}
		if name == "ip" && len(args) >= 4 && args[len(args)-1] == "up" {
			upCalls++
		}
		return nil, nil
	})
	n.sleep = func(context.Context, time.Duration) {}
	executed, err := n.RecoverInterface(context.Background(), "mwan2")
	if !executed || err == nil || !strings.Contains(err.Error(), "failed to bring it down") || upCalls != 1 {
		t.Fatalf("executed=%v err=%v upCalls=%d", executed, err, upCalls)
	}
}

// TestRestartLinkSerializedWithRecovery 校验定时重启与 ARP 恢复共用恢复锁，不会交错 down/up。
func TestRestartLinkSerializedWithRecovery(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var calls []string
	n, _, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, name+" "+strings.Join(args, " "))
		mu.Unlock()
		if name == "ubus" {
			return []byte(`{"interface":[{"interface":"wan2","device":"mwan2","l3_device":"mwan2"}]}`), nil
		}
		if name == "ifdown" {
			once.Do(func() { close(entered) })
			<-release
		}
		return nil, nil
	})
	n.sleep = func(context.Context, time.Duration) {}
	recoverDone := make(chan struct{})
	go func() {
		_, _ = n.RecoverInterface(context.Background(), "mwan2")
		close(recoverDone)
	}()
	<-entered
	restartDone := make(chan error, 1)
	go func() { restartDone <- n.RestartLink(context.Background(), "mwan2") }()
	select {
	case err := <-restartDone:
		t.Fatalf("恢复持锁期间 RestartLink 不应并发完成: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-restartDone; err != nil {
		t.Fatalf("RestartLink 报错: %v", err)
	}
	<-recoverDone
	mu.Lock()
	joined := strings.Join(calls, " | ")
	mu.Unlock()
	if strings.Index(joined, "ifup wan2") > strings.Index(joined, "ip link set mwan2 down") {
		t.Fatalf("RestartLink 必须在恢复流程完成后再执行 down/up: %s", joined)
	}
}
