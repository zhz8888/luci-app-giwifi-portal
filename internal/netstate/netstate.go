package netstate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NetState 提供接口/路由/邻居状态查询与恢复能力。方法均可并发调用；
// 接口恢复由内部互斥锁串行化（与参考实现 _RECOVERY_LOCK 一致）。
type NetState struct {
	runner      Runner
	sysClassNet string
	ipv4        func(iface string) string
	sleep       func(ctx context.Context, d time.Duration)
	now         func() time.Time
	recoveryMu  sync.Mutex
}

// New 用默认依赖（os/exec、/sys/class/net、标准库 IPv4 读取）构造 NetState。
func New() *NetState {
	return NewWithEnv(Env{})
}

// NewWithEnv 用注入的依赖构造 NetState；未提供的字段使用默认实现。
func NewWithEnv(env Env) *NetState {
	n := &NetState{
		runner:      env.Runner,
		sysClassNet: env.SysClassNet,
		ipv4:        env.IPv4,
		sleep:       env.Sleep,
		now:         env.Now,
	}
	if n.runner == nil {
		n.runner = runCommand
	}
	if n.sysClassNet == "" {
		n.sysClassNet = defaultSysClassNet
	}
	if n.ipv4 == nil {
		n.ipv4 = defaultInterfaceIPv4
	}
	if n.sleep == nil {
		n.sleep = sleepContext
	}
	if n.now == nil {
		n.now = time.Now
	}
	return n
}

// ValidIfaceName 校验 Linux 接口名安全字符集（^[A-Za-z0-9_.:@-]+$，且不为 . / ..、不以 - 开头）。
// 该规则同时防止路径穿越与命令行选项注入。
func ValidIfaceName(iface string) bool {
	if iface == "" || iface == "." || iface == ".." || strings.HasPrefix(iface, "-") || len(iface) > 64 {
		return false
	}
	for _, r := range iface {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '.' || r == ':' || r == '@' || r == '-':
		default:
			return false
		}
	}
	return true
}

// IfaceMAC 读取 /sys/class/net/<iface>/address；接口名非法、文件缺失或全零返回空串。
func (n *NetState) IfaceMAC(iface string) string {
	if n == nil || !ValidIfaceName(iface) {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(n.sysClassNet, iface, "address"))
	if err != nil {
		return ""
	}
	mac := strings.TrimSpace(string(data))
	if mac == "" || strings.EqualFold(mac, "00:00:00:00:00:00") {
		return ""
	}
	return mac
}

// IfaceIPv4 返回接口当前 IPv4 地址；接口不存在或无地址返回空串。
func (n *NetState) IfaceIPv4(iface string) string {
	if n == nil || !ValidIfaceName(iface) {
		return ""
	}
	if n.ipv4 == nil {
		return ""
	}
	return n.ipv4(iface)
}

// RouteDev 返回到达 host 的出接口。
//   - available=false 表示 ip 命令不可用（无法判断，调用方应放行）；
//   - available=true 且 dev="" 表示没有路由；
//   - 否则 dev 为解析出的出接口。
//
// IPv4 与 IPv6 字面量 host 分别使用 ip -4 / ip -6 查询；普通域名沿用 IPv4 路由查询。
func (n *NetState) RouteDev(ctx context.Context, host, iface string) (string, bool) {
	if n == nil || host == "" {
		return "", true
	}
	if iface != "" && !ValidIfaceName(iface) {
		return "", true
	}
	family := "-4"
	if addr, err := netip.ParseAddr(host); err == nil && addr.Is6() {
		family = "-6"
	}
	args := []string{family, "route", "get", host}
	if iface != "" {
		args = append(args, "oif", iface)
	}
	out, err := n.runner(ctx, routeTimeout, "ip", args...)
	if err != nil {
		if commandMissing(err) {
			return "", false
		}
		return "", true
	}
	return parseField(string(out), "dev"), true
}

// multipathGatewayFor 从一行或多行 nexthop 描述中选出 dev==iface 的网关。
// 同时兼容 iproute2 把多个 nexthop 写在同一行或分行的输出。
func multipathGatewayFor(line, iface string) (string, bool) {
	normalized := " " + strings.Join(strings.Fields(line), " ") + " "
	groups := strings.Split(normalized, " nexthop ")
	for _, group := range groups[1:] {
		if parseField(group, "dev") == iface {
			return parseField(group, "via"), true
		}
	}
	return "", false
}

// hasFieldToken 判断字段序列里是否含指定关键字。
func hasFieldToken(fields []string, token string) bool {
	for _, field := range fields {
		if field == token {
			return true
		}
	}
	return false
}

// defaultGatewayFor 从 `ip -4 route show default table main` 的完整输出中
// 解析指定接口的默认网关。多路径默认路由的首行只有 default/proto/metric，
// via 与 dev 位于后续 nexthop 行，必须按 dev 选择属于该接口的 nexthop，
// 不能把首行 via 为空误判为 PPPoE/WireGuard 式无网关默认路由。
func defaultGatewayFor(out, iface string) (gateway string, exists bool) {
	inMultipath := false
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "default" {
			inMultipath = false
			// 单行多路径输出含 nexthop 关键字，须先于单路径解析处理。
			if hasFieldToken(fields, "nexthop") {
				if gw, ok := multipathGatewayFor(line, iface); ok {
					exists = true
					if gw != "" {
						return gw, true
					}
				}
				continue
			}
			if dev := parseField(line, "dev"); dev != "" {
				if dev != iface {
					continue
				}
				exists = true
				if gw := parseField(line, "via"); gw != "" {
					return gw, true
				}
				continue
			}
			// 无 dev 且无内联 nexthop：多路径默认路由首行（via/dev 在后续 nexthop 行）。
			inMultipath = true
			continue
		}
		if fields[0] == "nexthop" && inMultipath {
			if gw, ok := multipathGatewayFor(line, iface); ok {
				exists = true
				if gw != "" {
					return gw, true
				}
			}
			continue
		}
		inMultipath = false
	}
	return "", exists
}

// ifaceDefaultRoute 返回接口默认路由的 via 地址及是否存在默认路由。
// 点对点接口（PPPoE/WireGuard 等）的默认路由为 "default dev X"，exists=true 且网关为空。
// 多路径场景不向 ip 传递 dev 过滤：不同 iproute2 版本对 multipath 的设备过滤行为
// 不一致，统一读取主表全部默认路由再按 nexthop 的 dev 精确匹配。
func (n *NetState) ifaceDefaultRoute(ctx context.Context, iface string) (gateway string, exists bool) {
	if n == nil || !ValidIfaceName(iface) {
		return "", false
	}
	out, err := n.runner(ctx, routeTimeout, "ip", "-4", "route", "show", "default")
	if err != nil {
		return "", false
	}
	return defaultGatewayFor(string(out), iface)
}

// IfaceGateway 返回接口当前默认网关；接口名非法、命令失败、没有网关或点对点默认路由返回空串。
func (n *NetState) IfaceGateway(ctx context.Context, iface string) string {
	gateway, _ := n.ifaceDefaultRoute(ctx, iface)
	return gateway
}

// NeighborState 返回指定接口上网关邻居项的状态（INCOMPLETE/FAILED/PERMANENT/
// REACHABLE/STALE/DELAY/PROBE）；没有邻居项或命令失败返回空串。
func (n *NetState) NeighborState(ctx context.Context, iface, gateway string) string {
	if n == nil || !ValidIfaceName(iface) || gateway == "" {
		return ""
	}
	out, err := n.runner(ctx, routeTimeout, "ip", "-4", "neigh", "show", "dev", iface)
	if err != nil {
		return ""
	}
	states := []string{"INCOMPLETE", "FAILED", "PERMANENT", "REACHABLE", "STALE", "DELAY", "PROBE"}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != gateway {
			continue
		}
		for _, state := range states {
			for _, f := range fields {
				if f == state {
					return state
				}
			}
		}
		return ""
	}
	return ""
}

// IfaceReady 判断绑定接口是否可用于认证：存在、有 IPv4、有到 Portal 的路由、
// 有默认网关、网关邻居项不是 INCOMPLETE/FAILED。Portal URL 为 IPv6 字面量时按
// IPv6 路由表检查到 Portal 的路由，但接口本身仍须有 IPv4 地址与默认网关。
// 返回 (ready, reason)：ready=true 时 reason 为空串；否则 reason 为简短英文原因。
// iface 为空表示未绑定接口，视为就绪（沿用由系统默认出口发包的旧行为）。
//
// 原因文案为英文，daemon 层通过 IsMissingDefaultGateway 与 IsGatewayOrRouteFailure
// 判定原因类别，因此不要随意改写固定句式。
func (n *NetState) IfaceReady(ctx context.Context, iface, portalURL string) (bool, string) {
	if iface == "" {
		return true, ""
	}
	if n == nil || !ValidIfaceName(iface) {
		return false, "invalid interface name"
	}
	if _, err := os.Stat(filepath.Join(n.sysClassNet, iface)); err != nil {
		return false, fmt.Sprintf("interface %s does not exist", iface)
	}
	if n.IfaceIPv4(iface) == "" {
		return false, fmt.Sprintf("interface %s has no IPv4 address yet (DHCP not completed or interface is down)", iface)
	}
	if host := portalHost(portalURL); host != "" {
		dev, available := n.RouteDev(ctx, host, iface)
		if available && dev == "" {
			return false, fmt.Sprintf("interface %s has no route to Portal %s yet (check the WAN default gateway)", iface, host)
		}
		if dev != "" && dev != iface {
			return false, fmt.Sprintf("route to Portal %s exits via %s, not the bound interface %s", host, dev, iface)
		}
	}
	gateway, hasDefault := n.ifaceDefaultRoute(ctx, iface)
	if !hasDefault {
		return false, fmt.Sprintf("interface %s has no default gateway", iface)
	}
	if gateway == "" {
		// PPPoE/WireGuard 等点对点默认路由没有 via，也没有可校验的链路层邻居。
		return true, ""
	}
	// 不对网关做常规 ICMP 探测：校园网关常屏蔽 echo 却正常转发数据。
	// 只有邻居项处于 INCOMPLETE/FAILED 时才发一次短探测刷新 ARP。
	state := n.NeighborState(ctx, iface, gateway)
	if state == "INCOMPLETE" || state == "FAILED" {
		_, _ = n.runner(ctx, pingTimeout, "ping", "-c", "1", "-W", "1", "-I", iface, gateway)
		state = n.NeighborState(ctx, iface, gateway)
	}
	if state == "INCOMPLETE" || state == "FAILED" {
		return false, fmt.Sprintf("gateway %s on interface %s has ARP state %s (check macvlan/VLAN/upstream port and the default route)",
			gateway, iface, state)
	}
	return true, ""
}

// IsMissingDefaultGateway 判断 IfaceReady 的原因是否为缺少默认网关。
// 只匹配带前导空格的固定后缀，接口名本身包含 gateway 等词时不会误判。
func IsMissingDefaultGateway(reason string) bool {
	return strings.HasSuffix(reason, " has no default gateway")
}

// IsGatewayOrRouteFailure 判断 IfaceReady 的原因是否属于默认网关、路由或 ARP 类故障，
// 这类故障可能通过重启或恢复接口消除。匹配模式的词边界均含空格，而合法接口名不含空格。
func IsGatewayOrRouteFailure(reason string) bool {
	for _, pattern := range []string{
		" has no default gateway",
		" has no route to Portal ",
		" exits via ",
		" has ARP state ",
	} {
		if strings.Contains(reason, pattern) {
			return true
		}
	}
	return false
}

// EnsureDefaultRoute 在 netifd 报告了默认路由但内核缺失时显式补一条。
// 已有网关直接返回 true；否则从 netifd dump 取网关，以大于现有默认路由
// metric 的空闲值 add 一条，安装后再次确认网关存在。
func (n *NetState) EnsureDefaultRoute(ctx context.Context, iface string) bool {
	if n == nil || !ValidIfaceName(iface) {
		return false
	}
	if n.IfaceGateway(ctx, iface) != "" {
		return true
	}
	gateway := n.NetifdGatewayForDevice(ctx, iface)
	if gateway == "" {
		return false
	}
	// 不复用固定 metric 10：其他 WAN 往往也用 metric 10，盲目 replace 会把
	// 对方的默认路由改到本接口。基于主表全部默认路由选择一个更大的空闲值，
	// 再用 add 安装，绝不覆盖已有项；并发 add 冲突时下次重试再选。
	routeOut, err := n.runner(ctx, routeTimeout, "ip", "-4", "route", "show", "default")
	if err != nil {
		return false
	}
	metric := nextDefaultRouteMetric(string(routeOut))
	if metric <= 0 {
		return false
	}
	if _, err := n.runner(ctx, linkTimeout, "ip", "route", "add", "default",
		"via", gateway, "dev", iface, "metric", strconv.Itoa(metric)); err != nil {
		return false
	}
	return n.IfaceGateway(ctx, iface) != ""
}

// nextDefaultRouteMetric 返回严格大于当前所有默认路由 metric 的新值（至少 10）。
// 缺失 metric 的内核路线按 0 处理；输出异常或超出安全范围返回 0 表示放弃安装。
func nextDefaultRouteMetric(out string) int {
	maxMetric := 0
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "default" {
			continue
		}
		metric := 0
		if raw := parseField(line, "metric"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				return 0
			}
			metric = v
		}
		if metric > maxMetric {
			maxMetric = metric
		}
	}
	if maxMetric < 10 {
		return 10
	}
	// 限制在 32 位有符号整数范围，保证 32 位 OpenWrt 目标也能安全计算。
	const maxRouteMetric = 1<<31 - 1
	if maxMetric >= maxRouteMetric {
		return 0
	}
	return maxMetric + 1
}

// WaitIfaceReady 轮询直到接口就绪或超时（参考实现每 2s 重试）。
// 成功返回 (true,"")；超时返回 (false, 最后一次不可用原因)。
func (n *NetState) WaitIfaceReady(ctx context.Context, iface, portalURL string, timeout time.Duration) (bool, string) {
	if timeout < 0 {
		timeout = 0
	}
	if n == nil {
		return false, "interface not ready"
	}
	deadline := n.now().Add(timeout)
	why := "interface not ready"
	for {
		if err := ctx.Err(); err != nil {
			return false, why
		}
		ready, reason := n.IfaceReady(ctx, iface, portalURL)
		if ready {
			return true, ""
		}
		why = reason
		if !n.now().Before(deadline) {
			return false, why
		}
		n.sleep(ctx, waitInterval)
	}
}

// restoreLinkUp 在接口已成功置 down 后，用脱离调用方取消的独立超时恢复 up。
// 首次失败时短暂等待并重试一次；这样服务停止或命令超时也不会把 WAN 留在 down。
func (n *NetState) restoreLinkUp(ctx context.Context, timeout time.Duration, name string, args ...string) error {
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*timeout+time.Second)
	defer cancel()
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := n.runner(restoreCtx, timeout, name, args...); err == nil {
			return nil
		} else {
			last = err
		}
		if attempt == 0 {
			timer := time.NewTimer(200 * time.Millisecond)
			select {
			case <-restoreCtx.Done():
				timer.Stop()
				return last
			case <-timer.C:
			}
		}
	}
	return last
}

// RecoverInterface 在网关 ARP 连续失败后重置 WAN。
//
// 流程与参考实现一致：先清邻居缓存；netifd 认识该设备时优先 ifdown/ifup
// （会重跑 DHCP 并重装默认路由），否则退回 ip link down/up；随后补默认路由，
// 有网关时再 ping 一次。并发进入直接返回 (false,nil)，避免两条 WAN 同时消失；
// executed 表示本次调用是否真正持有恢复锁并执行，err 表示 down 后的 up 恢复失败。
func (n *NetState) RecoverInterface(ctx context.Context, iface string) (executed bool, err error) {
	if n == nil || !ValidIfaceName(iface) {
		return false, nil
	}
	if !n.recoveryMu.TryLock() {
		return false, nil
	}
	defer n.recoveryMu.Unlock()

	gateway := n.IfaceGateway(ctx, iface)
	netifdIface := n.NetifdInterfaceForDevice(ctx, iface)
	_, _ = n.runner(ctx, linkTimeout, "ip", "-4", "neigh", "flush", "dev", iface)
	if netifdIface != "" {
		_, downErr := n.runner(ctx, ifdownTimeout, "ifdown", netifdIface)
		if downErr != nil {
			// down 命令失败不等于接口仍为 up（可能已生效后超时）；无条件尽力拉起。
			if upErr := n.restoreLinkUp(ctx, ifdownTimeout, "ifup", netifdIface); upErr != nil {
				return true, fmt.Errorf("failed to recover interface %s: failed to bring it down (%v); failed to bring it up: %w", iface, downErr, upErr)
			}
			return true, fmt.Errorf("failed to recover interface %s: failed to bring it down: %w", iface, downErr)
		}
		n.sleep(ctx, time.Second)
		if upErr := n.restoreLinkUp(ctx, ifdownTimeout, "ifup", netifdIface); upErr != nil {
			return true, fmt.Errorf("failed to recover interface %s: failed to bring it up: %w", iface, upErr)
		}
		n.sleep(ctx, 3*time.Second)
	} else {
		_, downErr := n.runner(ctx, linkTimeout, "ip", "link", "set", iface, "down")
		if downErr != nil {
			if upErr := n.restoreLinkUp(ctx, linkTimeout, "ip", "link", "set", iface, "up"); upErr != nil {
				return true, fmt.Errorf("failed to recover interface %s: failed to bring it down (%v); failed to bring it up: %w", iface, downErr, upErr)
			}
			return true, fmt.Errorf("failed to recover interface %s: failed to bring it down: %w", iface, downErr)
		}
		n.sleep(ctx, 2*time.Second)
		if upErr := n.restoreLinkUp(ctx, linkTimeout, "ip", "link", "set", iface, "up"); upErr != nil {
			return true, fmt.Errorf("failed to recover interface %s: failed to bring it up: %w", iface, upErr)
		}
		n.sleep(ctx, 2*time.Second)
	}
	if ctx.Err() != nil {
		return true, nil
	}
	n.EnsureDefaultRoute(ctx, iface)
	if gateway != "" {
		_, _ = n.runner(ctx, pingTimeout, "ping", "-c", "1", "-W", "1", "-I", iface, gateway)
	}
	return true, nil
}

// RestartLink 按定时任务重启接口（ip link down → 等待 → up）。
// 接口名非法返回 ErrInvalidIface；命令失败返回带 stderr 的 *CmdError。
func (n *NetState) RestartLink(ctx context.Context, iface string) error {
	if n == nil || !ValidIfaceName(iface) {
		return ErrInvalidIface
	}
	// 与 RecoverInterface 共用同一把恢复锁，避免定时重启与 ARP 恢复交错操作同一接口。
	n.recoveryMu.Lock()
	defer n.recoveryMu.Unlock()
	if _, err := n.runner(ctx, restartTimeout, "ip", "link", "set", iface, "down"); err != nil {
		// down 返回错误不代表网卡仍为 up（可能在超时/退出前已生效）；
		// 与 RecoverInterface 一样，用独立取消的超时上下文尽力拉起。
		if upErr := n.restoreLinkUp(ctx, restartTimeout, "ip", "link", "set", iface, "up"); upErr != nil {
			return fmt.Errorf("failed to bring interface %s down (%v); failed to bring it back up: %w", iface, err, upErr)
		}
		return fmt.Errorf("failed to bring interface %s down: %w", iface, err)
	}
	n.sleep(ctx, 2*time.Second)
	if err := n.restoreLinkUp(ctx, restartTimeout, "ip", "link", "set", iface, "up"); err != nil {
		return fmt.Errorf("interface %s was taken down, but bringing it back up failed: %w", iface, err)
	}
	return nil
}

// ApplyPolicy 调用 giwifi-policy apply 重建 ECMP 默认路由（参考实现 _policy_apply）。
// 命令缺失或执行失败都只返回错误，由调用方决定是否忽略。
func (n *NetState) ApplyPolicy(ctx context.Context) error {
	if n == nil {
		return nil
	}
	_, err := n.runner(ctx, policyTimeout, n.policyPath(), "apply")
	return err
}

// policyTimeout 是 giwifi-policy 调用超时（参考实现 15s）。
const policyTimeout = 15 * time.Second

// policyPath 返回 giwifi-policy 路径。
func (n *NetState) policyPath() string {
	return "/usr/sbin/giwifi-policy"
}

// NetifdInterfaceForDevice 通过 ubus dump 解析设备所属的 netifd 逻辑接口。
func (n *NetState) NetifdInterfaceForDevice(ctx context.Context, device string) string {
	if n == nil || device == "" {
		return ""
	}
	dump := n.netifdDump(ctx)
	for _, item := range dump.Interface {
		if item.Device == device || item.L3Device == device {
			return item.Interface
		}
	}
	return ""
}

// NetifdGatewayForDevice 返回 netifd 为该设备报告的默认路由下一跳。
func (n *NetState) NetifdGatewayForDevice(ctx context.Context, device string) string {
	if n == nil || device == "" {
		return ""
	}
	dump := n.netifdDump(ctx)
	for _, item := range dump.Interface {
		if item.Device != device && item.L3Device != device {
			continue
		}
		for _, route := range item.Route {
			target := route.targetString()
			nexthop := route.nexthopString()
			if (target == "0.0.0.0" || target == "0") && nexthop != "" {
				return nexthop
			}
		}
	}
	return ""
}

// netifdDump 是 ubus call network.interface dump 的受限投影。
type netifdDump struct {
	Interface []netifdInterface `json:"interface"`
}

// netifdInterface 是单个 netifd 逻辑接口的受限投影。
type netifdInterface struct {
	Interface string        `json:"interface"`
	Device    string        `json:"device"`
	L3Device  string        `json:"l3_device"`
	Route     []netifdRoute `json:"route"`
}

// netifdRoute 是 netifd 报告的一条路由；target/nexthop 兼容字符串与数字。
type netifdRoute struct {
	Target  json.RawMessage `json:"target"`
	Nexthop json.RawMessage `json:"nexthop"`
}

// targetString 把 target 归一化为字符串（缺失/非法返回空串）。
func (r netifdRoute) targetString() string {
	return rawScalar(r.Target)
}

// nexthopString 把 nexthop 归一化为字符串（缺失/非法返回空串）。
func (r netifdRoute) nexthopString() string {
	return rawScalar(r.Nexthop)
}

// rawScalar 把 JSON 字符串或数字解析为字符串；其他类型返回空串。
func rawScalar(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return ""
		}
		return s
	}
	if _, err := strconv.ParseFloat(trimmed, 64); err == nil {
		return trimmed
	}
	return ""
}

// netifdDump 执行 ubus 调用并解析；任何失败都返回零值（不 panic）。
func (n *NetState) netifdDump(ctx context.Context) netifdDump {
	out, err := n.runner(ctx, ubusTimeout, "ubus", "call", "network.interface", "dump")
	if err != nil || len(out) == 0 || len(out) > maxCommandOutput {
		return netifdDump{}
	}
	var dump netifdDump
	if err := json.Unmarshal(out, &dump); err != nil {
		return netifdDump{}
	}
	return dump
}

// parseField 从 “... key value ...” 形式的 ip 输出里取 key 后紧跟的字段。
func parseField(out, key string) string {
	fields := strings.Fields(out)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == key {
			return fields[i+1]
		}
	}
	return ""
}

// portalHost 从 Portal URL 中取出主机名；非法 URL 返回空串。
func portalHost(portalURL string) string {
	if portalURL == "" {
		return ""
	}
	u, err := url.Parse(portalURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// defaultInterfaceIPv4 用标准库读取接口第一个 IPv4 地址；失败返回空串。
func defaultInterfaceIPv4(iface string) string {
	if !ValidIfaceName(iface) {
		return ""
	}
	ni, err := net.InterfaceByName(iface)
	if err != nil {
		return ""
	}
	addrs, err := ni.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

// sleepContext 等待指定时长，ctx 取消时提前返回。
func sleepContext(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// runCommand 是默认 Runner：argv 切片执行、不拼 shell、捕获 stderr。
func runCommand(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, remaining: maxCommandOutput}
	cmd.Stderr = &limitedWriter{w: &stderr, remaining: 64 << 10}
	err := cmd.Run()
	if err != nil {
		return stdout.Bytes(), &CmdError{
			Name:   name,
			Args:   args,
			Stderr: strings.TrimSpace(stderr.String()),
			Err:    err,
		}
	}
	return stdout.Bytes(), nil
}

// limitedWriter 限制写入总量，避免异常输出撑爆内存。
type limitedWriter struct {
	w         *bytes.Buffer
	remaining int
}

// Write 实现 io.Writer，超过上限后丢弃后续内容。
func (l *limitedWriter) Write(p []byte) (int, error) {
	original := len(p)
	if l.remaining <= 0 {
		return original, nil
	}
	if len(p) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.w.Write(p)
	l.remaining -= n
	if err != nil {
		return n, err
	}
	// 超出上限的部分被有意丢弃；io.Writer 要求成功时返回原始入参长度，
	// 否则 os/exec 的 io.Copy 会把短写判为 io.ErrShortWrite，把成功命令误判失败。
	return original, nil
}
