package netstate

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"
)

// TestRawScalarKinds 验证 netifd target/nexthop 的字符串、数字与非法 JSON 类型归一化。
func TestRawScalarKinds(t *testing.T) {
	cases := []struct {
		name string
		in   json.RawMessage
		want string
	}{
		{"nil", nil, ""},
		{"空白", json.RawMessage("  "), ""},
		{"null", json.RawMessage("null"), ""},
		{"字符串", json.RawMessage(`"eth0"`), "eth0"},
		{"带转义字符串", json.RawMessage(`"a\nb"`), "a\nb"},
		{"损坏字符串", json.RawMessage(`"unterminated`), ""},
		{"整数带空白", json.RawMessage(" 42 "), "42"},
		{"负小数", json.RawMessage("-12.5"), "-12.5"},
		{"科学计数法保留原文", json.RawMessage("1e3"), "1e3"},
		{"布尔", json.RawMessage("true"), ""},
		{"对象", json.RawMessage("{}"), ""},
		{"数组", json.RawMessage("[]"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rawScalar(tc.in); got != tc.want {
				t.Fatalf("rawScalar(%s) = %q，期望 %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestSleepContextPaths 验证非正时长直接返回、取消立即返回与正常定时等待。
func TestSleepContextPaths(t *testing.T) {
	start := time.Now()
	sleepContext(context.Background(), 0)
	sleepContext(context.Background(), -time.Second)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("非正时长应立即返回，耗时 %v", elapsed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	sleepContext(ctx, time.Hour)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("已取消 context 应立即返回，耗时 %v", elapsed)
	}
	ctxDeadline, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(10*time.Millisecond))
	defer cancelDeadline()
	start = time.Now()
	sleepContext(ctxDeadline, time.Hour)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时 context 应及时结束睡眠，耗时 %v", elapsed)
	}
	start = time.Now()
	sleepContext(context.Background(), time.Millisecond)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("正常定时等待异常，耗时 %v", elapsed)
	}
}

// TestCmdErrorFormattingAndUnwrap 验证 CmdError 的 nil 安全、stderr 优先与错误链保留。
func TestCmdErrorFormattingAndUnwrap(t *testing.T) {
	var nilError *CmdError
	if got := nilError.Error(); got != "" {
		t.Fatalf("nil CmdError.Error() = %q，期望空串", got)
	}
	if got := nilError.Unwrap(); got != nil {
		t.Fatalf("nil CmdError.Unwrap() = %v，期望 nil", got)
	}
	root := errors.New("exit status 2")
	cases := []struct {
		name string
		err  *CmdError
		want string
	}{
		{"stderr优先", &CmdError{Name: "ip", Args: []string{"route", "show"}, Stderr: "device busy", Err: root}, "netstate: command ip route show failed: device busy"},
		{"回退底层错误", &CmdError{Name: "ubus", Args: []string{"call"}, Err: root}, "netstate: command ubus call failed: exit status 2"},
		{"无底层错误", &CmdError{Name: "ip"}, "netstate: command ip failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("CmdError.Error() = %q，期望 %q", got, tc.want)
			}
		})
	}
	withRoot := &CmdError{Name: "ip", Err: root}
	if withRoot.Unwrap() != root || !errors.Is(withRoot, root) {
		t.Fatalf("CmdError 错误链丢失底层错误: %v", withRoot)
	}
}

// TestApplyPolicyNilAndError 验证 nil NetState 返回 nil，以及策略命令失败时原样返回错误。
func TestApplyPolicyNilAndError(t *testing.T) {
	var nilState *NetState
	if err := nilState.ApplyPolicy(context.Background()); err != nil {
		t.Fatalf("nil NetState.ApplyPolicy = %v，期望 nil", err)
	}
	cause := errors.New("policy reload failed")
	n, runner, _ := newFakeNetState(t, func(name string, args []string) ([]byte, error) {
		return nil, &CmdError{Name: name, Args: args, Stderr: "syntax error", Err: cause}
	})
	err := n.ApplyPolicy(context.Background())
	if !errors.Is(err, cause) {
		t.Fatalf("ApplyPolicy 错误 = %v，应保留底层原因", err)
	}
	calls := runner.snapshot()
	if len(calls) != 1 || argsOf(calls[0]) != "/usr/sbin/giwifi-policy apply" {
		t.Fatalf("ApplyPolicy 命令调用错误: %v", calls)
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
		if !ValidIfaceName(iface.Name) {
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

// TestReadinessReasonClassification 验证网关/路由故障分类只匹配固定英文原因片段，不受接口名影响。
func TestReadinessReasonClassification(t *testing.T) {
	cases := []struct {
		name, reason              string
		missingGateway, linkError bool
	}{
		{"missing default gateway", "interface eth0 has no default gateway", true, true},
		{"gateway-named interface has no IPv4", "interface gateway has no IPv4 address yet (DHCP not completed or interface is down)", false, false},
		{"route-named interface does not exist", "interface route does not exist", false, false},
		{"no route to Portal", "interface gateway has no route to Portal 10.0.0.1 yet (check the WAN default gateway)", false, true},
		{"route exits via another interface", "route to Portal 10.0.0.1 exits via eth1, not the bound interface eth0", false, true},
		{"ARP state failed", "gateway 10.0.0.1 on interface eth0 has ARP state FAILED (check macvlan/VLAN/upstream port and the default route)", false, true},
		{"invalid interface name", "invalid interface name", false, false},
		{"interface not ready", "interface not ready", false, false},
		{"empty reason", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsMissingDefaultGateway(tc.reason); got != tc.missingGateway {
				t.Fatalf("IsMissingDefaultGateway(%q) = %v，期望 %v", tc.reason, got, tc.missingGateway)
			}
			if got := IsGatewayOrRouteFailure(tc.reason); got != tc.linkError {
				t.Fatalf("IsGatewayOrRouteFailure(%q) = %v，期望 %v", tc.reason, got, tc.linkError)
			}
		})
	}
}
